package types

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/pkg/restic"
	"go.uber.org/zap"
)

type stubTaskRunner struct {
	tasks.TaskRunner
}

func (stubTaskRunner) Logger(ctx context.Context) *zap.Logger {
	return zap.NewNop()
}

func commandHook(tmpl string) *v1.Hook {
	return &v1.Hook{
		Action: &v1.Hook_ActionCommand{
			ActionCommand: &v1.Hook_Command{
				Command: tmpl,
			},
		},
	}
}

func extractOutputLines(log string) string {
	var out strings.Builder
	for _, line := range strings.Split(log, "\n") {
		if strings.HasPrefix(line, "[output] ") {
			out.WriteString(strings.TrimPrefix(line, "[output] "))
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func TestCommandHandlerBlocksShellInjection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX sh injection execution test on windows")
	}

	payloads := []struct {
		name  string
		build func(marker string) string
	}{
		{
			name: "command_substitution",
			build: func(marker string) string {
				return fmt.Sprintf("open /data/$(touch %s): permission denied", marker)
			},
		},
		{
			name: "backticks",
			build: func(marker string) string {
				return fmt.Sprintf("open /data/`touch %s`: permission denied", marker)
			},
		},
		{
			name: "semicolon",
			build: func(marker string) string {
				return fmt.Sprintf("open /data/file; touch %s #", marker)
			},
		},
		{
			name: "newline",
			build: func(marker string) string {
				return fmt.Sprintf("open /data/file\ntouch %s\nend", marker)
			},
		},
		{
			name: "single_quote_breakout",
			build: func(marker string) string {
				return fmt.Sprintf("open '/data/file'; touch %s; '", marker)
			},
		},
		{
			name: "single_quote_subshell",
			build: func(marker string) string {
				return fmt.Sprintf("open '$(touch %s)'", marker)
			},
		},
		{
			name: "double_quote_semicolon",
			build: func(marker string) string {
				return fmt.Sprintf("open \"/data/file\"; touch %s; \"", marker)
			},
		},
		{
			name: "pipe_and_and",
			build: func(marker string) string {
				return fmt.Sprintf("err | touch %s && touch %s", marker, marker)
			},
		},
		{
			name: "multiline_restic_output",
			build: func(marker string) string {
				return fmt.Sprintf("command \"restic backup\" failed: exit code 1\nOutput:\nopen /data/$(touch %s): permission denied", marker)
			},
		},
	}

	templates := []struct {
		name       string
		event      v1.Hook_Condition
		tmpl       string
		expectZero bool
		checkOut   func(t *testing.T, out string, rawErr string)
	}{
		{
			name:       "summary_default",
			event:      v1.Hook_CONDITION_SNAPSHOT_ERROR,
			tmpl:       "{{ .Summary }}",
			expectZero: false, // raw Summary lines ("Backrest Error", etc.) are not valid shell commands
		},
		{
			name:       "summary_snapshot_end",
			event:      v1.Hook_CONDITION_SNAPSHOT_END,
			tmpl:       "{{ .Summary }}",
			expectZero: false,
		},
		{
			name:       "echo_summary",
			event:      v1.Hook_CONDITION_ANY_ERROR,
			tmpl:       "echo {{ .Summary }}",
			expectZero: false,
		},
		{
			name:       "webui_default_shellescape_summary",
			event:      v1.Hook_CONDITION_SNAPSHOT_ERROR,
			tmpl:       "echo {{ .ShellEscape .Summary }}",
			expectZero: true,
			checkOut: func(t *testing.T, out string, _ string) {
				t.Helper()
				if !strings.Contains(out, "Backrest Error") {
					t.Errorf("expected summary output to contain 'Backrest Error', got %q", out)
				}
			},
		},
		{
			name:       "unquoted_error",
			event:      v1.Hook_CONDITION_SNAPSHOT_ERROR,
			tmpl:       "echo {{ .Error }}",
			expectZero: true,
			checkOut: func(t *testing.T, out string, rawErr string) {
				t.Helper()
				got := strings.TrimSuffix(out, "\n")
				if got != rawErr {
					t.Errorf("echo {{ .Error }} output = %q, want %q", got, rawErr)
				}
			},
		},
		{
			name:       "shellescape_error",
			event:      v1.Hook_CONDITION_SNAPSHOT_ERROR,
			tmpl:       "echo {{ .ShellEscape .Error }}",
			expectZero: true,
		},
		{
			name:       "shebang_sh_unquoted_error",
			event:      v1.Hook_CONDITION_SNAPSHOT_ERROR,
			tmpl:       "#!/bin/sh\necho {{ .Error }}",
			expectZero: true,
			checkOut: func(t *testing.T, out string, rawErr string) {
				t.Helper()
				got := strings.TrimSuffix(out, "\n")
				if got != rawErr {
					t.Errorf("shebang echo {{ .Error }} output = %q, want %q", got, rawErr)
				}
			},
		},
	}

	varForms := []struct {
		name string
		wrap func(v tasks.HookVars) interface{}
	}{
		{
			name: "value",
			wrap: func(v tasks.HookVars) interface{} { return v },
		},
		{
			name: "pointer",
			wrap: func(v tasks.HookVars) interface{} { return &v },
		},
		{
			name: "reflect_value",
			wrap: func(v tasks.HookVars) interface{} { return reflect.ValueOf(v) },
		},
	}

	handler := commandHandler{}

	for _, payload := range payloads {
		for _, tc := range templates {
			for _, vf := range varForms {
				name := fmt.Sprintf("%s/%s/%s", payload.name, tc.name, vf.name)
				t.Run(name, func(t *testing.T) {
					t.Parallel()

					marker := filepath.Join(t.TempDir(), "injected")
					rawErr := payload.build(marker)

					vars := tasks.HookVars{
						Task:       `backup for plan "test"`,
						Event:      tc.event,
						Repo:       &v1.Repo{Id: "test-repo"},
						Plan:       &v1.Plan{Id: "test-plan"},
						SnapshotId: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
						CurTime:    time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
						Error:      rawErr,
					}

					var logBuf bytes.Buffer
					ctx := logging.ContextWithWriter(context.Background(), &logBuf)
					wrapped := vf.wrap(vars)

					err := handler.Execute(ctx, commandHook(tc.tmpl), wrapped, nil, tc.event)
					if tc.expectZero && err != nil {
						t.Fatalf("Execute() unexpected error: %v\nlog:\n%s", err, logBuf.String())
					}

					if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
						t.Fatalf("shell injection executed! marker file %q exists (statErr=%v)\nlog:\n%s", marker, statErr, logBuf.String())
					}

					if ptr, ok := wrapped.(*tasks.HookVars); ok && ptr.Error != rawErr {
						t.Fatalf("caller HookVars.Error was mutated: got %q, want %q", ptr.Error, rawErr)
					}

					if tc.checkOut != nil {
						tc.checkOut(t, extractOutputLines(logBuf.String()), rawErr)
					}
				})
			}
		}
	}
}

type testStringer struct {
	msg string
}

func (s *testStringer) String() string {
	return s.msg
}

type testNestedErrDetail struct {
	Detail string
	Items  []string
	Ptr    *string
	Err    error
	hidden string
}

func TestCommandHandlerEscapesSnapshotFields(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX sh snapshot field test on windows")
	}

	handler := commandHandler{}

	t.Run("string_fields_and_reflect_ptr", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "injected-snapshot")
		badSnapshotID := fmt.Sprintf("$(touch %s); #", marker)
		badDuring := fmt.Sprintf("archival; touch %s #", marker)
		badAction := fmt.Sprintf("scan|touch %s", marker)
		badItem := fmt.Sprintf("/data/$(touch %s)", marker)
		badMessage := fmt.Sprintf("msg; touch %s #", marker)
		badExitErr := fmt.Sprintf("exit; touch %s #", marker)
		badCurrentFile := fmt.Sprintf("/data/`touch %s`", marker)
		badStatsErr := fmt.Sprintf("err; touch %s #", marker)

		vars := tasks.HookVars{
			Task:       `backup for plan "test"`,
			Event:      v1.Hook_CONDITION_SNAPSHOT_END,
			Repo:       &v1.Repo{Id: "test-repo"},
			Plan:       &v1.Plan{Id: "test-plan"},
			SnapshotId: badSnapshotID,
			SnapshotStats: &restic.BackupProgressEntry{
				MessageType:  "summary",
				SnapshotId:   badSnapshotID,
				During:       badDuring,
				Action:       badAction,
				Item:         badItem,
				Message:      badMessage,
				ExitError:    badExitErr,
				CurrentFiles: []string{badCurrentFile},
				Error:        badStatsErr,
			},
			CurTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		}

		templates := []struct {
			tmpl       string
			expectZero bool
		}{
			{tmpl: "{{ .Summary }}", expectZero: false},
			{tmpl: "echo {{ .SnapshotId }}", expectZero: true},
			{tmpl: "echo {{ .SnapshotStats.SnapshotId }}", expectZero: true},
			{tmpl: "echo {{ .SnapshotStats.During }}", expectZero: true},
			{tmpl: "echo {{ .SnapshotStats.Action }}", expectZero: true},
			{tmpl: "echo {{ .SnapshotStats.Item }}", expectZero: true},
			{tmpl: "echo {{ .SnapshotStats.Message }}", expectZero: true},
			{tmpl: "echo {{ .SnapshotStats.ExitError }}", expectZero: true},
			{tmpl: "echo {{ .SnapshotStats.Error }}", expectZero: true},
			{tmpl: "echo {{ range .SnapshotStats.CurrentFiles }}{{ . }}{{ end }}", expectZero: true},
		}

		for _, wrapped := range []interface{}{&vars, reflect.ValueOf(&vars)} {
			for i, tc := range templates {
				var logBuf bytes.Buffer
				ctx := logging.ContextWithWriter(context.Background(), &logBuf)
				err := handler.Execute(ctx, commandHook(tc.tmpl), wrapped, nil, v1.Hook_CONDITION_SNAPSHOT_END)
				if tc.expectZero && err != nil {
					t.Fatalf("template[%d] (%q) unexpected error: %v\nlog:\n%s", i, tc.tmpl, err, logBuf.String())
				}

				if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("template[%d] (%q) allowed shell injection; marker %q exists", i, tc.tmpl, marker)
				}
			}
		}

		if vars.SnapshotId != badSnapshotID {
			t.Fatalf("caller SnapshotId mutated: got %q, want %q", vars.SnapshotId, badSnapshotID)
		}
		if vars.SnapshotStats.During != badDuring {
			t.Fatalf("caller SnapshotStats.During mutated: got %q, want %q", vars.SnapshotStats.During, badDuring)
		}
		if vars.SnapshotStats.Action != badAction {
			t.Fatalf("caller SnapshotStats.Action mutated: got %q, want %q", vars.SnapshotStats.Action, badAction)
		}
		if vars.SnapshotStats.Item != badItem {
			t.Fatalf("caller SnapshotStats.Item mutated: got %q, want %q", vars.SnapshotStats.Item, badItem)
		}
		if vars.SnapshotStats.CurrentFiles[0] != badCurrentFile {
			t.Fatalf("caller SnapshotStats.CurrentFiles mutated: got %q, want %q", vars.SnapshotStats.CurrentFiles[0], badCurrentFile)
		}
	})

	t.Run("error_as_map_with_nested_containers", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "injected-map")
		badMsg := fmt.Sprintf("open /data/$(touch %s): permission denied", marker)
		badSliceItem := fmt.Sprintf("slice; touch %s #", marker)
		badKey := fmt.Sprintf("$(touch %s)", marker)
		badKeyVal := fmt.Sprintf("`touch %s`", marker)

		innerSlice := []any{badSliceItem}
		innerMap := map[string]any{
			badKey: badKeyVal,
		}
		errMap := map[string]any{
			"message": badMsg,
			"nested":  innerMap,
			"items":   innerSlice,
		}

		vars := tasks.HookVars{
			Task:  `backup for plan "test"`,
			Event: v1.Hook_CONDITION_SNAPSHOT_END,
			Repo:  &v1.Repo{Id: "test-repo"},
			Plan:  &v1.Plan{Id: "test-plan"},
			SnapshotStats: &restic.BackupProgressEntry{
				MessageType: "summary",
				Error:       errMap,
			},
			CurTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		}

		templates := []struct {
			tmpl     string
			wantOut  string
			exactOut bool
		}{
			{tmpl: "echo {{ .SnapshotStats.Error }}"},
			{tmpl: `echo {{ index .SnapshotStats.Error "message" }}`, wantOut: badMsg, exactOut: true},
			{tmpl: "echo {{ .SnapshotStats.Error.message }}", wantOut: badMsg, exactOut: true},
			{tmpl: "echo {{ index .SnapshotStats.Error.items 0 }}", wantOut: badSliceItem, exactOut: true},
		}

		for _, wrapped := range []interface{}{&vars, reflect.ValueOf(&vars)} {
			for i, tc := range templates {
				var logBuf bytes.Buffer
				ctx := logging.ContextWithWriter(context.Background(), &logBuf)
				err := handler.Execute(ctx, commandHook(tc.tmpl), wrapped, nil, v1.Hook_CONDITION_SNAPSHOT_END)
				if err != nil {
					t.Fatalf("template[%d] (%q) unexpected error: %v\nlog:\n%s", i, tc.tmpl, err, logBuf.String())
				}
				if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("template[%d] (%q) allowed shell injection; marker %q exists", i, tc.tmpl, marker)
				}
				if tc.exactOut {
					got := strings.TrimSuffix(extractOutputLines(logBuf.String()), "\n")
					if got != tc.wantOut {
						t.Errorf("template[%d] (%q) output = %q, want %q", i, tc.tmpl, got, tc.wantOut)
					}
				}
			}
		}

		// Confirm caller's original map, nested map, and nested slice were not mutated.
		if errMap["message"] != badMsg {
			t.Fatalf("caller errMap[\"message\"] mutated: got %q, want %q", errMap["message"], badMsg)
		}
		if innerMap[badKey] != badKeyVal {
			t.Fatalf("caller innerMap mutated: got %q, want %q", innerMap[badKey], badKeyVal)
		}
		if innerSlice[0] != badSliceItem {
			t.Fatalf("caller innerSlice[0] mutated: got %q, want %q", innerSlice[0], badSliceItem)
		}
	})

	t.Run("error_as_nested_struct_and_typed_nil", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "injected-struct")
		badDetail := fmt.Sprintf("detail $(touch %s)", marker)
		badSliceElem := fmt.Sprintf("item `touch %s`", marker)
		badPtrStr := fmt.Sprintf("ptr; touch %s #", marker)
		badInnerErr := fmt.Sprintf("inner && touch %s", marker)

		detail := testNestedErrDetail{
			Detail: badDetail,
			Items:  []string{badSliceElem},
			Ptr:    &badPtrStr,
			Err:    errors.New(badInnerErr),
			hidden: fmt.Sprintf("hidden $(touch %s)", marker),
		}

		vars := tasks.HookVars{
			Task:  `backup for plan "test"`,
			Event: v1.Hook_CONDITION_SNAPSHOT_END,
			Repo:  &v1.Repo{Id: "test-repo"},
			Plan:  &v1.Plan{Id: "test-plan"},
			SnapshotStats: &restic.BackupProgressEntry{
				MessageType: "summary",
				Error:       detail,
			},
			CurTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		}

		templates := []struct {
			tmpl     string
			wantOut  string
			exactOut bool
		}{
			{tmpl: "echo {{ .SnapshotStats.Error }}"},
			{tmpl: "echo {{ .SnapshotStats.Error.Detail }}", wantOut: badDetail, exactOut: true},
			{tmpl: "echo {{ index .SnapshotStats.Error.Items 0 }}", wantOut: badSliceElem, exactOut: true},
			{tmpl: "echo {{ .SnapshotStats.Error.Err }}", wantOut: badInnerErr, exactOut: true},
		}

		for i, tc := range templates {
			var logBuf bytes.Buffer
			ctx := logging.ContextWithWriter(context.Background(), &logBuf)
			err := handler.Execute(ctx, commandHook(tc.tmpl), &vars, nil, v1.Hook_CONDITION_SNAPSHOT_END)
			if err != nil {
				t.Fatalf("template[%d] (%q) unexpected error: %v\nlog:\n%s", i, tc.tmpl, err, logBuf.String())
			}
			if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("template[%d] (%q) allowed shell injection; marker %q exists", i, tc.tmpl, marker)
			}
			if tc.exactOut {
				got := strings.TrimSuffix(extractOutputLines(logBuf.String()), "\n")
				if got != tc.wantOut {
					t.Errorf("template[%d] (%q) output = %q, want %q", i, tc.tmpl, got, tc.wantOut)
				}
			}
		}

		if detail.Items[0] != badSliceElem || *detail.Ptr != badPtrStr {
			t.Fatalf("caller struct fields/pointers mutated")
		}

		// Typed-nil error must not panic and must evaluate falsy in templates.
		var typedNilErr *os.PathError
		nilVars := tasks.HookVars{
			Event: v1.Hook_CONDITION_SNAPSHOT_END,
			SnapshotStats: &restic.BackupProgressEntry{
				MessageType: "summary",
				Error:       typedNilErr,
			},
		}
		var logBuf bytes.Buffer
		ctx := logging.ContextWithWriter(context.Background(), &logBuf)
		if err := handler.Execute(ctx, commandHook("echo {{ if .SnapshotStats.Error }}has-err{{ else }}no-err{{ end }}"), &nilVars, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil {
			t.Fatalf("typed-nil error template execution failed: %v", err)
		}
		if got := strings.TrimSuffix(extractOutputLines(logBuf.String()), "\n"); got != "no-err" {
			t.Fatalf("typed-nil error output = %q, want %q", got, "no-err")
		}
	})
}

func TestSanitizeAnyForShell_EdgeCases(t *testing.T) {
	if got := sanitizeAnyForShell(nil); got != nil {
		t.Fatalf("sanitizeAnyForShell(nil) = %v, want nil", got)
	}

	var typedNilErr *os.PathError
	if got := sanitizeAnyForShell(typedNilErr); got != nil {
		t.Fatalf("sanitizeAnyForShell((*os.PathError)(nil)) = %v, want nil", got)
	}

	var typedNilStringer *testStringer
	if got := sanitizeAnyForShell(typedNilStringer); got != nil {
		t.Fatalf("sanitizeAnyForShell((*testStringer)(nil)) = %v, want nil", got)
	}

	if got := sanitizeAnyForShell(&testStringer{msg: "hi $(id)"}); got != "'hi $(id)'" {
		t.Fatalf("sanitizeAnyForShell(non-nil Stringer) = %q, want %q", got, "'hi $(id)'")
	}

	// Pointer to string is cloned and original is unmutated.
	origStr := "hello; id"
	sanitizedPtr := sanitizeAnyForShell(&origStr).(*string)
	if *sanitizedPtr != "'hello; id'" {
		t.Fatalf("sanitized *string = %q, want %q", *sanitizedPtr, "'hello; id'")
	}
	if origStr != "hello; id" {
		t.Fatalf("origStr mutated: %q", origStr)
	}

	// Map with nil value preserves the key with nil value and escapes bad keys.
	origMap := map[string]any{"k1": nil, "bad key": "a b"}
	sanitizedMap := sanitizeAnyForShell(origMap).(map[string]any)
	if _, ok := sanitizedMap["k1"]; !ok || sanitizedMap["k1"] != nil {
		t.Fatalf("expected k1=nil preserved in sanitizedMap, got %v", sanitizedMap)
	}
	if got := sanitizedMap["'bad key'"]; got != "'a b'" {
		t.Fatalf("expected escaped key/value, got %v", sanitizedMap)
	}
	if _, ok := origMap["'bad key'"]; ok {
		t.Fatalf("origMap was mutated")
	}

	// Fixed-size array.
	arr := [2]string{"ok", "$(pwn)"}
	sanitizedArr := sanitizeAnyForShell(arr).([2]string)
	if sanitizedArr[0] != "ok" || sanitizedArr[1] != "'$(pwn)'" {
		t.Fatalf("sanitized array = %v", sanitizedArr)
	}

	// Cyclic map and cyclic pointer struct must terminate without stack overflow.
	cyclicMap := map[string]any{"msg": "a; b"}
	cyclicMap["self"] = cyclicMap
	sanitizedCyclicMap := sanitizeAnyForShell(cyclicMap).(map[string]any)
	if sanitizedCyclicMap["msg"] != "'a; b'" {
		t.Fatalf("cyclicMap msg = %v", sanitizedCyclicMap["msg"])
	}
	if sanitizedCyclicMap["self"] == nil {
		t.Fatalf("expected cyclic reference preserved")
	}

	type cyclicNode struct {
		Val  string
		Next *cyclicNode
	}
	node := &cyclicNode{Val: "$(id)"}
	node.Next = node
	sanitizedNode := sanitizeAnyForShell(node).(*cyclicNode)
	if sanitizedNode.Val != "'$(id)'" {
		t.Fatalf("sanitizedNode.Val = %q", sanitizedNode.Val)
	}
	if sanitizedNode.Next != sanitizedNode {
		t.Fatalf("expected sanitized cycle to point to cloned node")
	}
	if node.Val != "$(id)" {
		t.Fatalf("original cyclic node was mutated")
	}

	// Deeply nested structure past maxSanitizeDepth stops safely without returning unescaped data.
	var deep any = "leaf $(pwn)"
	for i := 0; i < maxSanitizeDepth+5; i++ {
		deep = map[string]any{"child": deep}
	}
	sanitizedDeep := sanitizeAnyForShell(deep)
	cur := sanitizedDeep
	for i := 0; i < maxSanitizeDepth; i++ {
		m, ok := cur.(map[string]any)
		if !ok {
			break
		}
		cur = m["child"]
	}
	if s, ok := cur.(string); ok && s == "leaf $(pwn)" {
		t.Fatalf("depth limit leaked unescaped leaf string")
	}
}

func TestCommandHandlerExecuteWithoutLogContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX sh test on windows")
	}

	err := (commandHandler{}).Execute(context.Background(), commandHook("echo {{ .Error }}"), tasks.HookVars{
		Error: "simple error",
	}, nil, v1.Hook_CONDITION_ANY_ERROR)
	if err != nil {
		t.Fatalf("Execute() without logger in context returned error: %v", err)
	}
}

func TestEscapeHookVarsForShell_PreservesEmptyAndSafeValues(t *testing.T) {
	validSnapID := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	orig := tasks.HookVars{
		Task:       `backup for plan "my plan"`,
		Event:      v1.Hook_CONDITION_SNAPSHOT_SUCCESS,
		Repo:       &v1.Repo{Id: "local repo"},
		Plan:       &v1.Plan{Id: "my plan", Paths: []string{"/home/user/My Documents"}},
		SnapshotId: validSnapID,
		SnapshotStats: &restic.BackupProgressEntry{
			MessageType:         "summary",
			SnapshotId:          validSnapID,
			TotalFilesProcessed: 42,
		},
		CurTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Error:   "",
	}

	escaped := escapeHookVarsForShell(orig).(tasks.HookVars)
	if escaped.Error != "" {
		t.Fatalf("empty Error must remain empty, got %q", escaped.Error)
	}
	if escaped.SnapshotId != validSnapID {
		t.Fatalf("valid hex SnapshotId changed: got %q, want %q", escaped.SnapshotId, validSnapID)
	}
	if escaped.Task != orig.Task {
		t.Fatalf("Task should remain unescaped: got %q, want %q", escaped.Task, orig.Task)
	}
	if escaped.Plan.Paths[0] != "/home/user/My Documents" {
		t.Fatalf("Plan.Paths should remain unescaped: got %q", escaped.Plan.Paths[0])
	}
	if escaped.JsonMarshal(escaped.SnapshotStats) != orig.JsonMarshal(orig.SnapshotStats) {
		t.Fatalf("JsonMarshal(SnapshotStats) changed:\ngot:  %s\nwant: %s",
			escaped.JsonMarshal(escaped.SnapshotStats),
			orig.JsonMarshal(orig.SnapshotStats))
	}

	summary, err := escaped.Summary()
	if err != nil {
		t.Fatalf("Summary() error: %v", err)
	}
	if strings.Contains(summary, "Error:") {
		t.Fatalf("Summary() should not enter Error branch when Error is empty, got:\n%s", summary)
	}

	// Verify nil and non-HookVars edge cases do not panic.
	if got := escapeHookVarsForShell(nil); got != nil {
		t.Fatalf("escapeHookVarsForShell(nil) = %v, want nil", got)
	}
	var nilPtr *tasks.HookVars
	if got := escapeHookVarsForShell(nilPtr); got != nilPtr {
		t.Fatalf("escapeHookVarsForShell((*HookVars)(nil)) = %v, want nil pointer", got)
	}
	if got := escapeHookVarsForShell(reflect.Value{}); !reflect.ValueOf(got).IsZero() {
		t.Fatalf("unexpected non-zero result for invalid reflect.Value")
	}
	if got := escapeHookVarsForShell(reflect.ValueOf(nilPtr)); got == nil {
		t.Fatalf("expected typed nil pointer reflect.Value to pass through")
	}
	if got := escapeHookVarsForShell("custom-vars"); got != "custom-vars" {
		t.Fatalf("non-HookVars should pass through unchanged, got %v", got)
	}
}

func TestNotificationHooksReceiveUnescapedError(t *testing.T) {
	rawErr := "command \"restic backup\" failed: open /data/$(touch /tmp/pwned); `id` & 'quote': permission denied"
	vars := tasks.HookVars{
		Task:    `backup for plan "test"`,
		Event:   v1.Hook_CONDITION_SNAPSHOT_ERROR,
		Repo:    &v1.Repo{Id: "local"},
		Plan:    &v1.Plan{Id: "test"},
		CurTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Error:   rawErr,
	}

	// Execute commandHandler first with &vars to confirm it doesn't pollute vars
	// for subsequent notification hooks.
	if runtime.GOOS != "windows" {
		var logBuf bytes.Buffer
		ctx := logging.ContextWithWriter(context.Background(), &logBuf)
		if err := (commandHandler{}).Execute(ctx, commandHook("echo {{ .Error }}"), &vars, nil, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
			t.Fatalf("commandHandler.Execute() failed: %v", err)
		}
		if vars.Error != rawErr {
			t.Fatalf("commandHandler mutated vars.Error: got %q, want %q", vars.Error, rawErr)
		}
	}

	runner := stubTaskRunner{}
	ctx := context.Background()

	t.Run("healthchecks_summary_and_custom_error", func(t *testing.T) {
		var bodies []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(b))
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		for _, tmpl := range []string{"", "{{ .Error }}"} {
			h := &v1.Hook{
				Action: &v1.Hook_ActionHealthchecks{
					ActionHealthchecks: &v1.Hook_Healthchecks{
						WebhookUrl: srv.URL,
						Template:   tmpl,
					},
				},
			}
			if err := (healthchecksHandler{}).Execute(ctx, h, reflect.ValueOf(vars), runner, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
				t.Fatalf("healthchecksHandler.Execute() error: %v", err)
			}
		}

		if len(bodies) != 2 {
			t.Fatalf("expected 2 requests, got %d", len(bodies))
		}
		if !strings.Contains(bodies[0], "Error: "+rawErr) {
			t.Errorf("healthchecks summary body lost raw error:\ngot:  %q\nwant substring: %q", bodies[0], "Error: "+rawErr)
		}
		if bodies[1] != rawErr {
			t.Errorf("healthchecks custom {{ .Error }} = %q, want %q", bodies[1], rawErr)
		}
	})

	t.Run("discord", func(t *testing.T) {
		var content string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var msg struct {
				Content string `json:"content"`
			}
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Errorf("decode discord JSON: %v", err)
			}
			content = msg.Content
			w.WriteHeader(http.StatusNoContent)
		}))
		defer srv.Close()

		h := &v1.Hook{
			Action: &v1.Hook_ActionDiscord{
				ActionDiscord: &v1.Hook_Discord{
					WebhookUrl: srv.URL,
				},
			},
		}
		if err := (discordHandler{}).Execute(ctx, h, reflect.ValueOf(vars), runner, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
			t.Fatalf("discordHandler.Execute() error: %v", err)
		}
		if !strings.Contains(content, "Error: "+rawErr) {
			t.Errorf("discord content did not contain raw error:\ngot:  %q\nwant substring: %q", content, "Error: "+rawErr)
		}
	})

	t.Run("slack", func(t *testing.T) {
		var text string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var msg struct {
				Text string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Errorf("decode slack JSON: %v", err)
			}
			text = msg.Text
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		h := &v1.Hook{
			Action: &v1.Hook_ActionSlack{
				ActionSlack: &v1.Hook_Slack{
					WebhookUrl: srv.URL,
				},
			},
		}
		if err := (slackHandler{}).Execute(ctx, h, reflect.ValueOf(vars), runner, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
			t.Fatalf("slackHandler.Execute() error: %v", err)
		}
		if !strings.Contains(text, "Error: "+rawErr) {
			t.Errorf("slack text did not contain raw error:\ngot:  %q\nwant substring: %q", text, "Error: "+rawErr)
		}
	})

	t.Run("gotify", func(t *testing.T) {
		var message string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var msg struct {
				Message string `json:"message"`
			}
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Errorf("decode gotify JSON: %v", err)
			}
			message = msg.Message
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		h := &v1.Hook{
			Action: &v1.Hook_ActionGotify{
				ActionGotify: &v1.Hook_Gotify{
					BaseUrl: srv.URL,
					Token:   "tok",
				},
			},
		}
		if err := (gotifyHandler{}).Execute(ctx, h, reflect.ValueOf(vars), runner, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
			t.Fatalf("gotifyHandler.Execute() error: %v", err)
		}
		if !strings.Contains(message, "Error: "+rawErr) {
			t.Errorf("gotify message did not contain raw error:\ngot:  %q\nwant substring: %q", message, "Error: "+rawErr)
		}
	})
}
