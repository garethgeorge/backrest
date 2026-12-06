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
	"runtime"
	"slices"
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

		for _, wrapped := range []interface{}{vars, &vars} {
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

		for _, wrapped := range []interface{}{vars, &vars} {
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
			if err := (healthchecksHandler{}).Execute(ctx, h, vars, runner, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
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
		if err := (discordHandler{}).Execute(ctx, h, vars, runner, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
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
		if err := (slackHandler{}).Execute(ctx, h, vars, runner, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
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
		if err := (gotifyHandler{}).Execute(ctx, h, vars, runner, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
			t.Fatalf("gotifyHandler.Execute() error: %v", err)
		}
		if !strings.Contains(message, "Error: "+rawErr) {
			t.Errorf("gotify message did not contain raw error:\ngot:  %q\nwant substring: %q", message, "Error: "+rawErr)
		}
	})
}

func TestQuotePowerShell(t *testing.T) {
	if got := quoteNonEmptyWith("", quotePowerShell); got != "" {
		t.Fatalf("quoteNonEmptyWith(\"\") = %q, want empty", got)
	}
	if got := quotePowerShell(""); got != "''" {
		t.Fatalf("quotePowerShell(\"\") = %q, want ''", got)
	}

	cases := []struct {
		in   string
		want string
	}{
		{in: "ok", want: "'ok'"},
		{in: "summary", want: "'summary'"},
		{in: "0123456789abcdef0123456789abcdef", want: "'0123456789abcdef0123456789abcdef'"},
		{in: "test-plan_v1.2", want: "'test-plan_v1.2'"},
		{in: "whoami", want: "'whoami'"},
		{in: "-Command", want: "'-Command'"},
		{in: "--%", want: "'--%'"},
		{in: "/etc/passwd", want: "'/etc/passwd'"},
		{in: ".hidden", want: "'.hidden'"},
		{in: "a'b", want: "'a''b'"},
		{in: "'''", want: "''''''''"},
		{in: "a\u2018b\u2019c\u201ad\u201be", want: "'a\u2018\u2018b\u2019\u2019c\u201a\u201ad\u201b\u201be'"},
		{in: "$(whoami)", want: "'$(whoami)'"},
		{in: "`calc`", want: "'`calc`'"},
		{in: "$env:SECRET", want: "'$env:SECRET'"},
		{in: "a; calc", want: "'a; calc'"},
		{in: "a,b", want: "'a,b'"},
		{in: "@splat", want: "'@splat'"},
		{in: "a | b & c", want: "'a | b & c'"},
		{in: "line1\nline2\r\nline3", want: "'line1\nline2\r\nline3'"},
		{in: `C:\path\file "quoted"`, want: `'C:\path\file "quoted"'`},
	}

	for _, tc := range cases {
		if got := quotePowerShell(tc.in); got != tc.want {
			t.Errorf("quotePowerShell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

type recordedCommandRun struct {
	args            []string
	hasStdin        bool
	stdinBody       string
	scriptFilePath  string
	scriptFileBytes []byte
}

func makeRecordingCommandHandler(goos string, runErr error) (*recordedCommandRun, commandHandler) {
	rec := &recordedCommandRun{}
	handler := commandHandler{
		goos: goos,
		runCmd: func(_ context.Context, args []string, stdin io.Reader, stdout, _ io.Writer) error {
			rec.args = append([]string(nil), args...)
			if stdin != nil {
				rec.hasStdin = true
				b, err := io.ReadAll(stdin)
				if err != nil {
					return err
				}
				rec.stdinBody = string(b)
			}
			if stdin == nil {
				for i := 0; i < len(args)-1; i++ {
					if args[i] == "-File" && strings.HasSuffix(args[i+1], ".ps1") {
						rec.scriptFilePath = args[i+1]
						b, err := os.ReadFile(args[i+1])
						if err != nil {
							return err
						}
						rec.scriptFileBytes = b
						break
					}
				}
			}
			_, _ = io.WriteString(stdout, "ok\n")
			return runErr
		},
	}
	return rec, handler
}

func TestCommandHandler_PowerShellTempFileExecution(t *testing.T) {
	t.Parallel()

	multilineIf := `$status = Invoke-RestMethod 192.168.0.102:5000/status/backup
echo $status.results
if (-not $status.results) {
  Invoke-RestMethod 192.168.0.102:5000/wol/backup
  sleep 10
} else {
  echo "online"
}`

	const utf8BOM = "\xef\xbb\xbf"

	t.Run("windows_default_multiline_if_no_trailing_newline", func(t *testing.T) {
		t.Parallel()
		rec, handler := makeRecordingCommandHandler("windows", nil)
		var logBuf bytes.Buffer
		ctx := logging.ContextWithWriter(context.Background(), &logBuf)

		if err := handler.Execute(ctx, commandHook(multilineIf), tasks.HookVars{}, nil, v1.Hook_CONDITION_SNAPSHOT_START); err != nil {
			t.Fatalf("Execute() error: %v", err)
		}
		if rec.hasStdin {
			t.Fatalf("expected stdin to be nil when running PowerShell -File, got %q", rec.stdinBody)
		}
		if rec.scriptFilePath == "" || !strings.HasSuffix(rec.scriptFilePath, ".ps1") {
			t.Fatalf("expected temporary .ps1 file path, got %q (args=%v)", rec.scriptFilePath, rec.args)
		}
		wantArgs := []string{"powershell", "-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", rec.scriptFilePath}
		if !slices.Equal(rec.args, wantArgs) {
			t.Fatalf("args = %v, want %v", rec.args, wantArgs)
		}
		if !bytes.HasPrefix(rec.scriptFileBytes, []byte(utf8BOM)) {
			t.Fatalf("expected UTF-8 BOM prefix on .ps1 file, got %x", rec.scriptFileBytes)
		}
		if gotBody := strings.TrimPrefix(string(rec.scriptFileBytes), utf8BOM); gotBody != multilineIf {
			t.Fatalf(".ps1 script body mismatch:\ngot:\n%s\nwant:\n%s", gotBody, multilineIf)
		}
		if _, err := os.Stat(rec.scriptFilePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected temporary script file %q to be deleted, stat err=%v", rec.scriptFilePath, err)
		}
	})

	t.Run("temp_file_cleaned_up_on_command_error", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("exit status 1")
		rec, handler := makeRecordingCommandHandler("windows", boom)
		err := handler.Execute(context.Background(), commandHook("Write-Error 'fail'; exit 1"), tasks.HookVars{}, nil, v1.Hook_CONDITION_ANY_ERROR)
		if !errors.Is(err, boom) {
			t.Fatalf("Execute() err = %v, want %v", err, boom)
		}
		if rec.scriptFilePath == "" {
			t.Fatalf("expected temporary .ps1 file path to be recorded")
		}
		if _, statErr := os.Stat(rec.scriptFilePath); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected temporary script file %q to be deleted after error, stat err=%v", rec.scriptFilePath, statErr)
		}
	})

	tempFileCases := []struct {
		name     string
		goos     string
		tmpl     string
		wantHead []string
		wantBody string
	}{
		{
			name:     "shebang_pwsh_on_linux",
			goos:     "linux",
			tmpl:     "#!pwsh\n" + multilineIf,
			wantHead: []string{"pwsh", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: multilineIf,
		},
		{
			name:     "shebang_powershell_on_linux",
			goos:     "linux",
			tmpl:     "#!powershell\necho hi",
			wantHead: []string{"powershell", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_pwsh_exe_with_flags",
			goos:     "windows",
			tmpl:     "#!pwsh.exe -NoLogo -NoProfile\necho hi",
			wantHead: []string{"pwsh.exe", "-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_powershell_exe_strips_command_dash",
			goos:     "windows",
			tmpl:     "#!powershell.exe -NoLogo -NoProfile -Command -\necho hi",
			wantHead: []string{"powershell.exe", "-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_pwsh_strips_short_c_dash",
			goos:     "linux",
			tmpl:     "#!pwsh -c -\necho hi",
			wantHead: []string{"pwsh", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_pwsh_strips_command_colon_dash",
			goos:     "linux",
			tmpl:     "#!pwsh -Command:-\necho hi",
			wantHead: []string{"pwsh", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_pwsh_preserves_explicit_execution_policy",
			goos:     "windows",
			tmpl:     "#!pwsh -ExecutionPolicy RemoteSigned -NoProfile\necho hi",
			wantHead: []string{"pwsh", "-ExecutionPolicy", "RemoteSigned", "-NoProfile", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_pwsh_preserves_ep_colon",
			goos:     "windows",
			tmpl:     "#!pwsh -ep:Unrestricted\necho hi",
			wantHead: []string{"pwsh", "-ep:Unrestricted", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_pwsh_working_directory",
			goos:     "linux",
			tmpl:     "#!pwsh -WorkingDirectory /tmp/work -NoProfile\necho hi",
			wantHead: []string{"pwsh", "-WorkingDirectory", "/tmp/work", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_windows_unquoted_backslash_path",
			goos:     "windows",
			tmpl:     `#!C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe -NoProfile` + "\necho hi",
			wantHead: []string{`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_windows_double_quoted_backslash_path",
			goos:     "windows",
			tmpl:     `#!"C:\Program Files\PowerShell\7\pwsh.exe" -NoProfile` + "\necho hi",
			wantHead: []string{`C:\Program Files\PowerShell\7\pwsh.exe`, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_windows_single_quoted_backslash_path",
			goos:     "windows",
			tmpl:     `#!'C:\Program Files\PowerShell\7\pwsh.exe' -NoProfile` + "\necho hi",
			wantHead: []string{`C:\Program Files\PowerShell\7\pwsh.exe`, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_windows_trailing_escaped_backslash_in_double_quotes",
			goos:     "windows",
			tmpl:     `#!pwsh -WorkingDirectory "C:\My Dir\\" -NoProfile` + "\necho hi",
			wantHead: []string{"pwsh", "-WorkingDirectory", `C:\My Dir\`, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_pwsh_abbreviated_value_and_version_flags",
			goos:     "windows",
			tmpl:     "#!pwsh -inp Text -o Text -wi Hidden -wo C:\\work -conf myep -configurationname cn -configurationfile cf -cu pipe -se sf -v 2.0 -NoLogo\necho hi",
			wantHead: []string{"pwsh", "-inp", "Text", "-o", "Text", "-wi", "Hidden", "-wo", `C:\work`, "-conf", "myep", "-configurationname", "cn", "-configurationfile", "cf", "-cu", "pipe", "-se", "sf", "-v", "2.0", "-NoLogo", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_pwsh_short_v_without_value_before_flag",
			goos:     "linux",
			tmpl:     "#!pwsh -ver -NoLogo\necho hi",
			wantHead: []string{"pwsh", "-ver", "-NoLogo", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_env_pwsh",
			goos:     "linux",
			tmpl:     "#!/usr/bin/env pwsh -NoProfile\necho hi",
			wantHead: []string{"/usr/bin/env", "pwsh", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_env_S_pwsh",
			goos:     "linux",
			tmpl:     "#!/usr/bin/env -S pwsh\necho hi",
			wantHead: []string{"/usr/bin/env", "pwsh", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_env_split_string_equals_pwsh",
			goos:     "linux",
			tmpl:     `#!/usr/bin/env --split-string="FOO=bar -- pwsh -NoProfile"` + "\necho hi",
			wantHead: []string{"/usr/bin/env", "FOO=bar", "--", "pwsh", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_env_double_dash_pwsh",
			goos:     "linux",
			tmpl:     "#!/usr/bin/env -- pwsh -NoProfile\necho hi",
			wantHead: []string{"/usr/bin/env", "--", "pwsh", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_env_S_quoted_pwsh_payload",
			goos:     "linux",
			tmpl:     `#!/usr/bin/env -S "pwsh -NoProfile -Command -"` + "\necho hi",
			wantHead: []string{"/usr/bin/env", "pwsh", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "shebang_env_var_pwsh",
			goos:     "linux",
			tmpl:     "#!/usr/bin/env FOO=bar pwsh\necho hi",
			wantHead: []string{"/usr/bin/env", "FOO=bar", "pwsh", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "crlf_shebang",
			goos:     "windows",
			tmpl:     "#!pwsh\r\necho hi",
			wantHead: []string{"pwsh", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "echo hi",
		},
		{
			name:     "single_line_shebang_no_newline_no_panic",
			goos:     "linux",
			tmpl:     "#!pwsh",
			wantHead: []string{"pwsh", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "",
		},
		{
			name:     "non_ascii_utf8_with_bom",
			goos:     "windows",
			tmpl:     "Write-Output 'Café — résumé 🚀'",
			wantHead: []string{"powershell", "-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
			wantBody: "Write-Output 'Café — résumé 🚀'",
		},
	}

	for _, tc := range tempFileCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, handler := makeRecordingCommandHandler(tc.goos, nil)
			if err := handler.Execute(context.Background(), commandHook(tc.tmpl), tasks.HookVars{}, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil {
				t.Fatalf("Execute() error: %v", err)
			}
			if rec.hasStdin {
				t.Fatalf("expected stdin to be nil, got %q", rec.stdinBody)
			}
			if rec.scriptFilePath == "" {
				t.Fatalf("expected temp .ps1 file path, args=%v", rec.args)
			}
			wantArgs := append(append([]string(nil), tc.wantHead...), rec.scriptFilePath)
			if !slices.Equal(rec.args, wantArgs) {
				t.Fatalf("args = %v, want %v", rec.args, wantArgs)
			}
			if gotBody := strings.TrimPrefix(string(rec.scriptFileBytes), utf8BOM); gotBody != tc.wantBody {
				t.Fatalf(".ps1 body = %q, want %q", gotBody, tc.wantBody)
			}
			if _, err := os.Stat(rec.scriptFilePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected temp file %q to be deleted", rec.scriptFilePath)
			}
		})
	}

	customStdinCases := []struct {
		name      string
		goos      string
		tmpl      string
		wantArgs  []string
		wantStdin string
	}{
		{
			name:      "custom_inline_command",
			goos:      "windows",
			tmpl:      `#!pwsh -Command "Write-Output ok"`,
			wantArgs:  []string{"pwsh", "-Command", "Write-Output ok"},
			wantStdin: "",
		},
		{
			name:      "custom_short_inline_command",
			goos:      "linux",
			tmpl:      `#!pwsh -c "echo 1"`,
			wantArgs:  []string{"pwsh", "-c", "echo 1"},
			wantStdin: "",
		},
		{
			name:      "custom_explicit_file_windows_style",
			goos:      "windows",
			tmpl:      "#!pwsh -File C:/hooks/custom.ps1\npayload",
			wantArgs:  []string{"pwsh", "-File", "C:/hooks/custom.ps1"},
			wantStdin: "payload",
		},
		{
			name:      "custom_explicit_file_windows_backslash",
			goos:      "windows",
			tmpl:      `#!pwsh -File C:\hooks\custom.ps1` + "\npayload",
			wantArgs:  []string{"pwsh", "-File", `C:\hooks\custom.ps1`},
			wantStdin: "payload",
		},
		{
			name:      "custom_explicit_file_unix_style",
			goos:      "linux",
			tmpl:      "#!pwsh -File /opt/hooks/custom.ps1\npayload",
			wantArgs:  []string{"pwsh", "-File", "/opt/hooks/custom.ps1"},
			wantStdin: "payload",
		},
		{
			name:      "custom_encoded_command",
			goos:      "windows",
			tmpl:      "#!pwsh -EncodedCommand ZQBjAGgAbwA=\n",
			wantArgs:  []string{"pwsh", "-EncodedCommand", "ZQBjAGgAbwA="},
			wantStdin: "",
		},
		{
			name:      "custom_encoded_command_en_prefix",
			goos:      "windows",
			tmpl:      "#!pwsh -en ZQBjAGgAbwA=\n",
			wantArgs:  []string{"pwsh", "-en", "ZQBjAGgAbwA="},
			wantStdin: "",
		},
		{
			name:      "custom_command_with_args_short",
			goos:      "linux",
			tmpl:      `#!pwsh -cwa "Write-Output $args" hello` + "\n",
			wantArgs:  []string{"pwsh", "-cwa", "Write-Output $args", "hello"},
			wantStdin: "",
		},
		{
			name:      "custom_command_with_args_long",
			goos:      "windows",
			tmpl:      `#!pwsh -CommandWithArgs "Write-Output $args" hello` + "\n",
			wantArgs:  []string{"pwsh", "-CommandWithArgs", "Write-Output $args", "hello"},
			wantStdin: "",
		},
		{
			name:      "custom_positional_script_path",
			goos:      "linux",
			tmpl:      "#!pwsh /opt/hooks/custom.ps1\nstdin-data",
			wantArgs:  []string{"pwsh", "/opt/hooks/custom.ps1"},
			wantStdin: "stdin-data",
		},
		{
			name:      "windows_with_posix_bash_shebang",
			goos:      "windows",
			tmpl:      "#!/bin/bash\necho {{ .Error }}",
			wantArgs:  []string{"/bin/bash"},
			wantStdin: `echo 'a'"'"'b'`,
		},
		{
			name:      "single_line_posix_shebang_no_panic",
			goos:      "linux",
			tmpl:      "#!/bin/sh",
			wantArgs:  []string{"/bin/sh"},
			wantStdin: "",
		},
	}

	for _, tc := range customStdinCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, handler := makeRecordingCommandHandler(tc.goos, nil)
			vars := tasks.HookVars{Error: "a'b"}
			if err := handler.Execute(context.Background(), commandHook(tc.tmpl), vars, nil, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
				t.Fatalf("Execute() error: %v", err)
			}
			if rec.scriptFilePath != "" {
				t.Fatalf("did not expect temporary .ps1 file for custom/POSIX execution, got %q", rec.scriptFilePath)
			}
			if !rec.hasStdin {
				t.Fatalf("expected stdin reader to be passed")
			}
			if !slices.Equal(rec.args, tc.wantArgs) {
				t.Fatalf("args = %v, want %v", rec.args, tc.wantArgs)
			}
			if rec.stdinBody != tc.wantStdin {
				t.Fatalf("stdin = %q, want %q", rec.stdinBody, tc.wantStdin)
			}
		})
	}

	t.Run("dynamic_template_shebang_re_renders_with_actual_shell_escaping", func(t *testing.T) {
		t.Parallel()
		tmpl := "{{ if .Error }}#!pwsh\n{{ else }}#!/bin/sh\n{{ end }}echo {{ .Error }}"

		recPS, handlerPS := makeRecordingCommandHandler("linux", nil)
		if err := handlerPS.Execute(context.Background(), commandHook(tmpl), tasks.HookVars{Error: "a'b"}, nil, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
			t.Fatalf("Execute() pwsh error: %v", err)
		}
		if got := strings.TrimPrefix(string(recPS.scriptFileBytes), utf8BOM); got != "echo 'a''b'" {
			t.Fatalf("dynamic pwsh script = %q, want %q", got, "echo 'a''b'")
		}

		recSH, handlerSH := makeRecordingCommandHandler("linux", nil)
		if err := handlerSH.Execute(context.Background(), commandHook(tmpl), tasks.HookVars{}, nil, v1.Hook_CONDITION_SNAPSHOT_END); err != nil {
			t.Fatalf("Execute() sh error: %v", err)
		}
		if !slices.Equal(recSH.args, []string{"/bin/sh"}) || recSH.stdinBody != "echo " {
			t.Fatalf("dynamic sh args=%v stdin=%q", recSH.args, recSH.stdinBody)
		}
	})

	t.Run("windows_unclosed_shebang_quote_returns_error", func(t *testing.T) {
		t.Parallel()
		_, handler := makeRecordingCommandHandler("windows", nil)
		if err := handler.Execute(context.Background(), commandHook(`#!"C:\Program Files\pwsh.exe`+"\necho hi"), tasks.HookVars{}, nil, v1.Hook_CONDITION_SNAPSHOT_END); err == nil {
			t.Fatalf("expected error for unclosed double quote in Windows shebang")
		}
		if err := handler.Execute(context.Background(), commandHook(`#!'C:\Program Files\pwsh.exe`+"\necho hi"), tasks.HookVars{}, nil, v1.Hook_CONDITION_SNAPSHOT_END); err == nil {
			t.Fatalf("expected error for unclosed single quote in Windows shebang")
		}
	})
}

func TestCommandHandler_PowerShellEscapingAndShellEscape(t *testing.T) {
	t.Parallel()

	const utf8BOM = "\xef\xbb\xbf"
	rawErr := "open 'file'\u2019s \u2018dir\u2018: $(calc); `id`\nline2 Café"
	validSnapID := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	varForms := []struct {
		name string
		wrap func(v tasks.HookVars) interface{}
	}{
		{name: "value", wrap: func(v tasks.HookVars) interface{} { return v }},
		{name: "pointer", wrap: func(v tasks.HookVars) interface{} { return &v }},
	}

	targets := []struct {
		name   string
		goos   string
		prefix string
	}{
		{name: "windows_default", goos: "windows", prefix: ""},
		{name: "shebang_pwsh_linux", goos: "linux", prefix: "#!pwsh\n"},
	}

	for _, target := range targets {
		for _, vf := range varForms {
			t.Run(target.name+"/"+vf.name, func(t *testing.T) {
				t.Parallel()

				vars := tasks.HookVars{
					Task:       `backup for plan "test"`,
					Event:      v1.Hook_CONDITION_SNAPSHOT_ERROR,
					Repo:       &v1.Repo{Id: "test-repo"},
					Plan:       &v1.Plan{Id: "test-plan"},
					SnapshotId: validSnapID,
					SnapshotStats: &restic.BackupProgressEntry{
						MessageType:  "summary",
						SnapshotId:   "snap'bad; $(calc)",
						CurrentFiles: []string{`C:\Users\O'Brien\file.txt`},
						Error:        map[string]any{"message": "nested 'err' $(pwn)"},
					},
					CurTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
					Error:   rawErr,
				}

				templates := []struct {
					name       string
					tmpl       string
					wantSubstr []string
					forbid     []string
				}{
					{
						name:       "unquoted_error",
						tmpl:       target.prefix + "echo {{ .Error }}",
						wantSubstr: []string{"echo 'open ''file''\u2019\u2019s \u2018\u2018dir\u2018\u2018: $(calc); `id`\nline2 Café'"},
						forbid:     []string{`'\''`, `'"'"'`},
					},
					{
						name: "webui_default_shellescape_summary",
						tmpl: target.prefix + "echo {{ .ShellEscape .Summary }}",
						wantSubstr: []string{
							"echo '",
							"Backrest Error",
							"Error: ''open ''''file''''\u2019\u2019\u2019\u2019s",
						},
						forbid: []string{`'\''`, `'"'"'`},
					},
					{
						name:       "shellescape_error",
						tmpl:       target.prefix + "echo {{ .ShellEscape .Error }}",
						wantSubstr: []string{"echo '''open ''''file''''"},
						forbid:     []string{`'\''`, `'"'"'`},
					},
					{
						name:       "snapshot_id_and_tainted_stats_always_quoted",
						tmpl:       target.prefix + "Write-Output {{ .SnapshotId }} {{ .SnapshotStats.SnapshotId }} {{ range .SnapshotStats.CurrentFiles }}{{ . }}{{ end }} {{ .SnapshotStats.Error.message }}",
						wantSubstr: []string{"'" + validSnapID + "'", "'snap''bad; $(calc)'", `'C:\Users\O''Brien\file.txt'`, "'nested ''err'' $(pwn)'"},
						forbid:     []string{`'\''`, `'"'"'`},
					},
					{
						name: "expression_mode_assignments_and_comparisons",
						tmpl: target.prefix + "$snap = {{ .SnapshotId }}\n$err = {{ .Error }}\n$msg = {{ .ShellEscape \"whoami\" }}\nif ({{ .Error }} -ne '') { Write-Output $snap }",
						wantSubstr: []string{
							"$snap = '" + validSnapID + "'",
							"$err = 'open ''file''",
							"$msg = 'whoami'",
							"if ('open ''file''",
						},
						forbid: []string{`'\''`, `'"'"'`},
					},
				}

				for _, tc := range templates {
					rec, handler := makeRecordingCommandHandler(target.goos, nil)
					wrapped := vf.wrap(vars)
					if err := handler.Execute(context.Background(), commandHook(tc.tmpl), wrapped, nil, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
						t.Fatalf("%s: Execute() error: %v", tc.name, err)
					}
					if ptr, ok := wrapped.(*tasks.HookVars); ok && ptr.Error != rawErr {
						t.Fatalf("%s: caller HookVars.Error mutated: got %q, want %q", tc.name, ptr.Error, rawErr)
					}
					body := strings.TrimPrefix(string(rec.scriptFileBytes), utf8BOM)
					for _, want := range tc.wantSubstr {
						if !strings.Contains(body, want) {
							t.Errorf("%s: script %q missing %q", tc.name, body, want)
						}
					}
					for _, bad := range tc.forbid {
						if strings.Contains(body, bad) {
							t.Errorf("%s: script %q unexpectedly contained POSIX escape %q", tc.name, body, bad)
						}
					}
				}
			})
		}
	}

	t.Run("empty_error_remains_falsy_in_powershell", func(t *testing.T) {
		t.Parallel()
		rec, handler := makeRecordingCommandHandler("windows", nil)
		vars := tasks.HookVars{
			Task:    "backup",
			Event:   v1.Hook_CONDITION_SNAPSHOT_SUCCESS,
			Repo:    &v1.Repo{Id: "repo1"},
			Plan:    &v1.Plan{Id: "plan1"},
			CurTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		}
		if err := handler.Execute(context.Background(), commandHook("{{ if .Error }}bad{{ else }}ok{{ end }}\n$empty = {{ .ShellEscape .Error }}\n{{ .Summary }}"), &vars, nil, v1.Hook_CONDITION_SNAPSHOT_SUCCESS); err != nil {
			t.Fatalf("Execute() error: %v", err)
		}
		body := strings.TrimPrefix(string(rec.scriptFileBytes), utf8BOM)
		if !strings.HasPrefix(body, "ok\n$empty = ''\n") || strings.Contains(body, "Error:") {
			t.Fatalf("expected empty Error branch, got:\n%s", body)
		}
	})
}

func TestCommandHandler_FakePwshEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake pwsh wrapper script test on windows")
	}

	tmpDir := t.TempDir()
	fakePwsh := filepath.Join(tmpDir, "pwsh")
	capturedScriptCopy := filepath.Join(tmpDir, "captured.ps1")

	script := fmt.Sprintf(`#!/bin/sh
set -eu
if [ "${1:-}" != "-ExecutionPolicy" ] || [ "${2:-}" != "Bypass" ] || [ "${3:-}" != "-File" ]; then
  echo "unexpected args: $*" >&2
  exit 2
fi
file="$4"
case "$file" in
  *.ps1) ;;
  *) echo "expected .ps1 extension, got $file" >&2; exit 3 ;;
esac
cp "$file" %q
cat "$file"
`, capturedScriptCopy)
	if err := os.WriteFile(fakePwsh, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake pwsh: %v", err)
	}

	vars := tasks.HookVars{
		Task:    "backup",
		Event:   v1.Hook_CONDITION_SNAPSHOT_ERROR,
		Repo:    &v1.Repo{Id: "repo1"},
		Plan:    &v1.Plan{Id: "plan1"},
		CurTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Error:   "open 'file'; $(touch /tmp/should-not-run)",
	}

	hookScript := fmt.Sprintf("#!%s\nif ($true) {\n  echo {{ .ShellEscape .Summary }}\n}", fakePwsh)
	var logBuf bytes.Buffer
	ctx := logging.ContextWithWriter(context.Background(), &logBuf)
	if err := (commandHandler{}).Execute(ctx, commandHook(hookScript), &vars, nil, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
		t.Fatalf("Execute() error: %v\nlog:\n%s", err, logBuf.String())
	}

	captured, err := os.ReadFile(capturedScriptCopy)
	if err != nil {
		t.Fatalf("read captured .ps1 copy: %v", err)
	}
	if !bytes.HasPrefix(captured, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("expected UTF-8 BOM in executed .ps1 file")
	}
	body := strings.TrimPrefix(string(captured), "\xef\xbb\xbf")
	if !strings.Contains(body, "if ($true) {") || !strings.Contains(body, "Error: ''open ''''file''''; $(touch /tmp/should-not-run)''") {
		t.Fatalf("unexpected captured script body:\n%s", body)
	}
	if strings.Contains(body, `'\''`) || strings.Contains(body, `'"'"'`) {
		t.Fatalf("captured script should not contain POSIX escapes:\n%s", body)
	}

	// Verify temporary .ps1 path logged in [script] was cleaned up.
	assertTempScriptCleaned(t, logBuf.String())

	// Also verify failing fake pwsh exits non-zero and still cleans up temp .ps1 file.
	failWrapper := filepath.Join(tmpDir, "failbin", "pwsh")
	if err := os.MkdirAll(filepath.Dir(failWrapper), 0o755); err != nil {
		t.Fatalf("mkdir failbin: %v", err)
	}
	if err := os.WriteFile(failWrapper, []byte("#!/bin/sh\nexit 17\n"), 0o755); err != nil {
		t.Fatalf("write failing pwsh: %v", err)
	}
	var failLog bytes.Buffer
	failCtx := logging.ContextWithWriter(context.Background(), &failLog)
	if err := (commandHandler{}).Execute(failCtx, commandHook(fmt.Sprintf("#!%s\necho hi", failWrapper)), &vars, nil, v1.Hook_CONDITION_SNAPSHOT_ERROR); err == nil {
		t.Fatalf("expected error from failing pwsh execution")
	}
	assertTempScriptCleaned(t, failLog.String())
}

func assertTempScriptCleaned(t *testing.T, logs string) {
	t.Helper()
	for _, line := range strings.Split(logs, "\n") {
		if !strings.HasPrefix(line, "[script] [") {
			continue
		}
		lineBody := strings.TrimSuffix(strings.TrimPrefix(line, "[script] ["), "]")
		idx := strings.LastIndex(lineBody, " -File ")
		if idx == -1 {
			continue
		}
		tmpPath := lineBody[idx+len(" -File "):]
		if !strings.HasSuffix(tmpPath, ".ps1") {
			continue
		}
		if _, statErr := os.Stat(tmpPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("temp file %q was not cleaned up (statErr=%v)", tmpPath, statErr)
		}
		return
	}
	t.Fatalf("did not find .ps1 path in [script] log:\n%s", logs)
}

func TestCommandHandler_ContextCancellationKillsProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX sh context cancellation test on windows")
	}

	t.Run("cancels running hook process", func(t *testing.T) {
		tmpDir := t.TempDir()
		readyFile := filepath.Join(tmpDir, "ready")
		afterFile := filepath.Join(tmpDir, "after")

		script := fmt.Sprintf("#!/bin/sh\ntouch %q\nexec sleep 30\ntouch %q\n", readyFile, afterFile)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		errCh := make(chan error, 1)
		go func() {
			errCh <- (commandHandler{}).Execute(ctx, commandHook(script), tasks.HookVars{}, nil, v1.Hook_CONDITION_SNAPSHOT_START)
		}()

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(readyFile); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := os.Stat(readyFile); err != nil {
			t.Fatalf("hook process did not signal ready: %v", err)
		}

		cancelStart := time.Now()
		cancel()

		select {
		case err := <-errCh:
			if err == nil {
				t.Fatal("expected error when cancelling running hook process, got nil")
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled error, got %v", err)
			}
			if elapsed := time.Since(cancelStart); elapsed > 2*time.Second {
				t.Fatalf("expected hook process to terminate promptly, took %v", elapsed)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for cancelled hook process to exit")
		}

		if _, err := os.Stat(afterFile); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected post-sleep marker %q not to exist, stat err=%v", afterFile, err)
		}
	})

	t.Run("already cancelled context does not run hook", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "ran")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := (commandHandler{}).Execute(ctx, commandHook(fmt.Sprintf("#!/bin/sh\ntouch %q\n", marker)), tasks.HookVars{}, nil, v1.Hook_CONDITION_SNAPSHOT_START)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected marker %q not to exist for pre-cancelled context, stat err=%v", marker, statErr)
		}
	})
}
