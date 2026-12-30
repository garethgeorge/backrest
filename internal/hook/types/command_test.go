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
)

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

func TestCommandHandler_ExplicitShellEscapeAndRawDefaults(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX sh test on windows")
	}

	rawErr := `open 'file'; $(touch /tmp/should-not-run); "quoted"`

	t.Run("raw_fields_preserved_without_auto_quoting", func(t *testing.T) {
		t.Parallel()
		vars := tasks.HookVars{
			Task:  "backup",
			Event: v1.Hook_CONDITION_SNAPSHOT_ERROR,
			Error: "simple O'Brien error",
		}

		var logBuf bytes.Buffer
		ctx := logging.ContextWithWriter(context.Background(), &logBuf)
		if err := (commandHandler{}).Execute(ctx, EdgeEvent{Vars: vars, Edge: v1.Hook_EDGE_EXIT_ERROR}, commandHook(`printf '%s' "{{ .Error }}"`)); err != nil {
			t.Fatalf("Execute() error: %v", err)
		}
		if got := strings.TrimSpace(extractOutputLines(logBuf.String())); got != vars.Error {
			t.Fatalf("output = %q, want %q (double-quoted raw template must not get auto single-quoted)", got, vars.Error)
		}
	})

	t.Run("explicit_shell_escape_blocks_injection", func(t *testing.T) {
		t.Parallel()
		marker := filepath.Join(t.TempDir(), "injected")
		payload := fmt.Sprintf("open /data/$(touch %s); `touch %s`; 'breakout'", marker, marker)
		vars := tasks.HookVars{
			Task:       "backup",
			Event:      v1.Hook_CONDITION_SNAPSHOT_ERROR,
			Repo:       &v1.Repo{Id: "local"},
			Plan:       &v1.Plan{Id: "test"},
			SnapshotId: "0123456789abcdef",
			CurTime:    time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			Error:      payload,
		}

		var logBuf bytes.Buffer
		ctx := logging.ContextWithWriter(context.Background(), &logBuf)
		if err := (commandHandler{}).Execute(ctx, EdgeEvent{Vars: vars, Edge: v1.Hook_EDGE_EXIT_ERROR}, commandHook("printf '%s' {{ .ShellEscape .Error }}")); err != nil {
			t.Fatalf("Execute() error: %v\nlog:\n%s", err, logBuf.String())
		}
		if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("shell injection executed! marker file %q exists", marker)
		}
		if got := strings.TrimSpace(extractOutputLines(logBuf.String())); got != payload {
			t.Fatalf("output = %q, want %q", got, payload)
		}
		if vars.Error != payload {
			t.Fatalf("vars.Error was mutated: got %q, want %q", vars.Error, payload)
		}
	})

	t.Run("json_interpolation_with_raw_error", func(t *testing.T) {
		t.Parallel()
		rec, handler := makeRecordingCommandHandler("linux", nil)
		vars := tasks.HookVars{Error: "simple-err"}
		if err := handler.Execute(context.Background(), EdgeEvent{Vars: vars, Edge: v1.Hook_EDGE_EXIT_ERROR}, commandHook(`curl -d '{"err":"{{ .Error }}"}' http://example.com`)); err != nil {
			t.Fatalf("Execute() error: %v", err)
		}
		want := `curl -d '{"err":"simple-err"}' http://example.com`
		if rec.stdinBody != want {
			t.Fatalf("stdin = %q, want %q", rec.stdinBody, want)
		}
	})

	_ = rawErr
}

func TestCommandHandlerExecuteWithoutLogContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX sh test on windows")
	}

	err := (commandHandler{}).Execute(context.Background(), EdgeEvent{
		Edge: v1.Hook_EDGE_EXIT_ERROR,
		Vars: tasks.HookVars{Error: "simple error"},
	}, commandHook("echo {{ .ShellEscape .Error }}"))
	if err != nil {
		t.Fatalf("Execute() without logger in context returned error: %v", err)
	}
}

func TestNotificationHooksReceiveUnescapedError(t *testing.T) {
	rawErr := `command "restic backup" failed: open /data/$(touch /tmp/should-not-run); ` + "`id`" + ` & 'quote': permission denied`
	vars := tasks.HookVars{
		Task:    `backup for plan "test"`,
		Event:   v1.Hook_CONDITION_SNAPSHOT_ERROR,
		Repo:    &v1.Repo{Id: "local"},
		Plan:    &v1.Plan{Id: "test"},
		CurTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Error:   rawErr,
	}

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
			if err := (healthchecksHandler{}).Execute(ctx, EdgeEvent{Vars: vars, Edge: v1.Hook_EDGE_EXIT_ERROR}, h); err != nil {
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
		if err := (discordHandler{}).Execute(ctx, EdgeEvent{Vars: vars, Edge: v1.Hook_EDGE_EXIT_ERROR}, h); err != nil {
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
		if err := (slackHandler{}).Execute(ctx, EdgeEvent{Vars: vars, Edge: v1.Hook_EDGE_EXIT_ERROR}, h); err != nil {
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
		if err := (gotifyHandler{}).Execute(ctx, EdgeEvent{Vars: vars, Edge: v1.Hook_EDGE_EXIT_ERROR}, h); err != nil {
			t.Fatalf("gotifyHandler.Execute() error: %v", err)
		}
		if !strings.Contains(message, "Error: "+rawErr) {
			t.Errorf("gotify message did not contain raw error:\ngot:  %q\nwant substring: %q", message, "Error: "+rawErr)
		}
	})
}

func TestQuotePowerShell(t *testing.T) {
	if got := quotePowerShell(""); got != "''" {
		t.Fatalf("quotePowerShell(\"\") = %q, want ''", got)
	}

	cases := []struct {
		in   string
		want string
	}{
		{in: "ok", want: "'ok'"},
		{in: "test-plan_v1.2", want: "'test-plan_v1.2'"},
		{in: "a'b", want: "'a''b'"},
		{in: "'''", want: "''''''''"},
		{in: "a\u2018b\u2019c\u201ad\u201be", want: "'a\u2018\u2018b\u2019\u2019c\u201a\u201ad\u201b\u201be'"},
		{in: "$(whoami)", want: "'$(whoami)'"},
		{in: "`calc`", want: "'`calc`'"},
		{in: "$env:SECRET", want: "'$env:SECRET'"},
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
	extraEnv        []string
	hasStdin        bool
	stdinBody       string
	scriptFilePath  string
	scriptFileBytes []byte
}

func makeRecordingCommandHandler(goos string, runErr error) (*recordedCommandRun, commandHandler) {
	rec := &recordedCommandRun{}
	handler := commandHandler{
		goos: goos,
		runCmd: func(_ context.Context, args []string, extraEnv []string, stdin io.Reader, stdout, _ io.Writer) error {
			rec.args = append([]string(nil), args...)
			rec.extraEnv = append([]string(nil), extraEnv...)
			if stdin != nil {
				rec.hasStdin = true
				b, err := io.ReadAll(stdin)
				if err != nil {
					return err
				}
				rec.stdinBody = string(b)
			} else {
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

		if err := handler.Execute(ctx, EdgeEvent{Edge: v1.Hook_EDGE_ENTER}, commandHook(multilineIf)); err != nil {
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
		err := handler.Execute(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_EXIT_ERROR}, commandHook("Write-Error 'fail'; exit 1"))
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
			name:     "shebang_env_pwsh",
			goos:     "linux",
			tmpl:     "#!/usr/bin/env pwsh -NoProfile\necho hi",
			wantHead: []string{"/usr/bin/env", "pwsh", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File"},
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
			if err := handler.Execute(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_EXIT}, commandHook(tc.tmpl)); err != nil {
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
			name:      "custom_explicit_file",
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
			name:      "custom_positional_script_path",
			goos:      "linux",
			tmpl:      "#!pwsh /opt/hooks/custom.ps1\nstdin-data",
			wantArgs:  []string{"pwsh", "/opt/hooks/custom.ps1"},
			wantStdin: "stdin-data",
		},
		{
			name:      "windows_with_posix_bash_shebang",
			goos:      "windows",
			tmpl:      "#!/bin/bash\necho {{ .ShellEscape .Error }}",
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
			if err := handler.Execute(context.Background(), EdgeEvent{Vars: vars, Edge: v1.Hook_EDGE_EXIT_ERROR}, commandHook(tc.tmpl)); err != nil {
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
		tmpl := "{{ if .Error }}#!pwsh\n{{ else }}#!/bin/sh\n{{ end }}echo {{ .ShellEscape .Error }}"

		recPS, handlerPS := makeRecordingCommandHandler("linux", nil)
		if err := handlerPS.Execute(context.Background(), EdgeEvent{Vars: tasks.HookVars{Error: "a'b"}, Edge: v1.Hook_EDGE_EXIT_ERROR}, commandHook(tmpl)); err != nil {
			t.Fatalf("Execute() pwsh error: %v", err)
		}
		if got := strings.TrimPrefix(string(recPS.scriptFileBytes), utf8BOM); got != "echo 'a''b'" {
			t.Fatalf("dynamic pwsh script = %q, want %q", got, "echo 'a''b'")
		}

		recSH, handlerSH := makeRecordingCommandHandler("linux", nil)
		if err := handlerSH.Execute(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_EXIT}, commandHook(tmpl)); err != nil {
			t.Fatalf("Execute() sh error: %v", err)
		}
		if !slices.Equal(recSH.args, []string{"/bin/sh"}) || recSH.stdinBody != "echo ''" {
			t.Fatalf("dynamic sh args=%v stdin=%q", recSH.args, recSH.stdinBody)
		}
	})

	t.Run("empty_shebang_returns_error", func(t *testing.T) {
		t.Parallel()
		_, handler := makeRecordingCommandHandler("linux", nil)
		if err := handler.Execute(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_EXIT}, commandHook("#!   \necho hi")); err == nil {
			t.Fatalf("expected error for empty shebang")
		}
	})
}

func TestCommandHandler_PowerShellShellEscape(t *testing.T) {
	t.Parallel()

	const utf8BOM = "\xef\xbb\xbf"
	rawErr := "open 'file'\u2019s \u2018dir\u2018: $(calc); `id`\nline2 Café"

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
					SnapshotId: "0123456789abcdef",
					CurTime:    time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
					Error:      rawErr,
				}

				rec, handler := makeRecordingCommandHandler(target.goos, nil)
				wrapped := vf.wrap(vars)
				tmpl := target.prefix + "$err = {{ .ShellEscape .Error }}\n$sum = {{ .ShellEscape .Summary }}"
				if vf.name == "value" {
					if err := handler.Execute(context.Background(), EdgeEvent{Vars: vars, Edge: v1.Hook_EDGE_EXIT_ERROR}, commandHook(tmpl)); err != nil {
						t.Fatalf("Execute() error: %v", err)
					}
				} else {
					command, _, err := renderAndParseCommand(tmpl, wrapped, target.goos, true)
					if err != nil {
						t.Fatalf("renderAndParseCommand() error: %v", err)
					}
					rec.scriptFileBytes = append([]byte(utf8BOM), command...)
				}
				body := strings.TrimPrefix(string(rec.scriptFileBytes), utf8BOM)
				if !strings.Contains(body, "$err = 'open ''file''\u2019\u2019s \u2018\u2018dir\u2018\u2018: $(calc); `id`\nline2 Café'") {
					t.Fatalf("unexpected PowerShell .ShellEscape .Error output:\n%s", body)
				}
				if !strings.Contains(body, "Error: open ''file''\u2019\u2019s") {
					t.Fatalf("unexpected PowerShell .ShellEscape .Summary output:\n%s", body)
				}
				if strings.Contains(body, `'\''`) || strings.Contains(body, `'"'"'`) {
					t.Fatalf("script unexpectedly contained POSIX escapes:\n%s", body)
				}
			})
		}
	}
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
	if err := (commandHandler{}).Execute(ctx, EdgeEvent{Vars: vars, Edge: v1.Hook_EDGE_EXIT_ERROR}, commandHook(hookScript)); err != nil {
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
	if !strings.Contains(body, "if ($true) {") || !strings.Contains(body, "Error: open ''file''; $(touch /tmp/should-not-run)") {
		t.Fatalf("unexpected captured script body:\n%s", body)
	}
	if strings.Contains(body, `'\''`) || strings.Contains(body, `'"'"'`) {
		t.Fatalf("captured script should not contain POSIX escapes:\n%s", body)
	}

	assertTempScriptCleaned(t, logBuf.String())

	failWrapper := filepath.Join(tmpDir, "failbin", "pwsh")
	if err := os.MkdirAll(filepath.Dir(failWrapper), 0o755); err != nil {
		t.Fatalf("mkdir failbin: %v", err)
	}
	if err := os.WriteFile(failWrapper, []byte("#!/bin/sh\nexit 17\n"), 0o755); err != nil {
		t.Fatalf("write failing pwsh: %v", err)
	}
	var failLog bytes.Buffer
	failCtx := logging.ContextWithWriter(context.Background(), &failLog)
	if err := (commandHandler{}).Execute(failCtx, EdgeEvent{Vars: vars, Edge: v1.Hook_EDGE_EXIT_ERROR}, commandHook(fmt.Sprintf("#!%s\necho hi", failWrapper))); err == nil {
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
			errCh <- (commandHandler{}).Execute(ctx, EdgeEvent{Edge: v1.Hook_EDGE_ENTER}, commandHook(script))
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

		err := (commandHandler{}).Execute(ctx, EdgeEvent{Edge: v1.Hook_EDGE_ENTER}, commandHook(fmt.Sprintf("#!/bin/sh\ntouch %q\n", marker)))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected marker %q not to exist for pre-cancelled context, stat err=%v", marker, statErr)
		}
	})
}

func TestScopedCommandHandler_TempDirLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX sh test on windows")
	}

	t.Run("creates BACKREST_HOOK_TMPDIR, shares across enter/exit, removes on exit", func(t *testing.T) {
		outFile := filepath.Join(t.TempDir(), "exit-read.txt")
		hook := &v1.Hook{
			Action: &v1.Hook_ActionScopedCommand{
				ActionScopedCommand: &v1.Hook_ScopedCommand{
					EnterCommand: `test "$BACKREST_HOOK_TMPDIR" = "{{ .HookTmpDir }}" && printf "hello-state" > "$BACKREST_HOOK_TMPDIR/state.txt"`,
					ExitCommand:  fmt.Sprintf(`test "$BACKREST_HOOK_TMPDIR" = "{{ .HookTmpDir }}" && cat "$BACKREST_HOOK_TMPDIR/state.txt" > %q`, outFile),
				},
			},
		}

		h := scopedCommandHandler{}
		st, err := h.Enter(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_ENTER}, hook)
		if err != nil {
			t.Fatalf("Enter: %v", err)
		}
		if st.TempDir == "" {
			t.Fatal("expected non-empty TempDir")
		}
		if _, statErr := os.Stat(st.TempDir); statErr != nil {
			t.Fatalf("expected TempDir to exist between Enter and Exit: %v", statErr)
		}

		if err := h.Exit(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_EXIT}, hook, st); err != nil {
			t.Fatalf("Exit: %v", err)
		}
		got, err := os.ReadFile(outFile)
		if err != nil {
			t.Fatalf("read exit output: %v", err)
		}
		if string(got) != "hello-state" {
			t.Fatalf("exit read %q, want hello-state", string(got))
		}
		if _, statErr := os.Stat(st.TempDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected TempDir %q to be deleted after Exit, err=%v", st.TempDir, statErr)
		}
	})

	t.Run("removes BACKREST_HOOK_TMPDIR on enter error", func(t *testing.T) {
		dirFile := filepath.Join(t.TempDir(), "tmpdir.txt")
		hook := &v1.Hook{
			Action: &v1.Hook_ActionScopedCommand{
				ActionScopedCommand: &v1.Hook_ScopedCommand{
					EnterCommand: fmt.Sprintf(`printf "%%s" "$BACKREST_HOOK_TMPDIR" > %q && exit 1`, dirFile),
				},
			},
		}
		h := scopedCommandHandler{}
		if _, err := h.Enter(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_ENTER}, hook); err == nil {
			t.Fatal("expected Enter error")
		}
		raw, err := os.ReadFile(dirFile)
		if err != nil {
			t.Fatalf("read dirFile: %v", err)
		}
		if _, statErr := os.Stat(string(raw)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected TempDir %q removed on Enter error, err=%v", string(raw), statErr)
		}
	})

	t.Run("empty enter or exit command and exit error still clean up tmpdir", func(t *testing.T) {
		// Empty enter, failing exit.
		hookExitFail := &v1.Hook{
			Action: &v1.Hook_ActionScopedCommand{
				ActionScopedCommand: &v1.Hook_ScopedCommand{
					ExitCommand: "exit 2",
				},
			},
		}
		h := scopedCommandHandler{}
		st, err := h.Enter(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_ENTER}, hookExitFail)
		if err != nil {
			t.Fatalf("Enter(empty): %v", err)
		}
		if st.TempDir == "" {
			t.Fatal("expected TempDir even when enter_command is empty")
		}
		if err := h.Exit(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_EXIT}, hookExitFail, st); err == nil {
			t.Fatal("expected Exit error")
		}
		if _, statErr := os.Stat(st.TempDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected TempDir %q removed after failing Exit, err=%v", st.TempDir, statErr)
		}

		// Non-empty enter, empty exit.
		hookEnterOnly := &v1.Hook{
			Action: &v1.Hook_ActionScopedCommand{
				ActionScopedCommand: &v1.Hook_ScopedCommand{
					EnterCommand: "true",
				},
			},
		}
		st2, err := h.Enter(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_ENTER}, hookEnterOnly)
		if err != nil {
			t.Fatalf("Enter(enter-only): %v", err)
		}
		if err := h.Exit(context.Background(), EdgeEvent{Edge: v1.Hook_EDGE_EXIT}, hookEnterOnly, st2); err != nil {
			t.Fatalf("Exit(empty): %v", err)
		}
		if _, statErr := os.Stat(st2.TempDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected TempDir %q removed after empty Exit, err=%v", st2.TempDir, statErr)
		}
	})
}

func TestRemoveTempDirSameFSRespectsMountBoundariesAndSymlinks(t *testing.T) {
	root := t.TempDir()
	mountDir := filepath.Join(root, "mnt")
	mountFile := filepath.Join(mountDir, "important.bak")
	siblingDir := filepath.Join(root, "scratch")
	siblingFile := filepath.Join(siblingDir, "tmp.txt")
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.txt")
	symlinkPath := filepath.Join(root, "link-to-outside")

	for _, dir := range []string{mountDir, siblingDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range map[string]string{
		mountFile:   "do-not-delete",
		siblingFile: "ok-to-delete",
		outsideFile: "outside-safe",
	} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outsideDir, symlinkPath); err != nil {
		t.Fatal(err)
	}

	absMount, err := filepath.Abs(mountDir)
	if err != nil {
		t.Fatal(err)
	}
	devID := func(info os.FileInfo) (uint64, bool) {
		if info.Name() == filepath.Base(absMount) && info.IsDir() {
			return 2, true
		}
		return 1, true
	}

	skipped, err := removeTempDirSameFSWithDev(root, devID)
	if err != nil {
		t.Fatalf("removeTempDirSameFSWithDev: %v", err)
	}
	if !slices.Equal(skipped, []string{mountDir}) {
		t.Fatalf("skipped = %v, want [%s]", skipped, mountDir)
	}
	if _, err := os.Stat(mountFile); err != nil {
		t.Fatalf("file inside mount boundary must be preserved: %v", err)
	}
	if _, err := os.Stat(siblingDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("same-fs sibling dir should be deleted, err=%v", err)
	}
	if _, err := os.Lstat(symlinkPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlink itself should be removed, err=%v", err)
	}
	if _, err := os.Stat(outsideFile); err != nil {
		t.Fatalf("symlink target contents must be preserved: %v", err)
	}
}
