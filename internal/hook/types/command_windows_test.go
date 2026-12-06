//go:build windows

package types

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

func assertTempPS1Cleaned(t *testing.T, logs string) {
	t.Helper()
	for _, line := range strings.Split(logs, "\n") {
		if !strings.HasPrefix(line, "[script] [") {
			continue
		}
		fields := strings.Fields(strings.TrimSuffix(strings.TrimPrefix(line, "[script] ["), "]"))
		if len(fields) == 0 {
			continue
		}
		tmpPath := fields[len(fields)-1]
		if strings.HasSuffix(tmpPath, ".ps1") {
			if _, statErr := os.Stat(tmpPath); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("temporary PowerShell script %q was not cleaned up (statErr=%v)", tmpPath, statErr)
			}
			return
		}
	}
	t.Fatalf("did not find .ps1 temp path in [script] logs:\n%s", logs)
}

func TestCommandHandler_WindowsPowerShellLive(t *testing.T) {
	if _, err := exec.LookPath("powershell.exe"); err != nil {
		t.Fatalf("powershell.exe not found in PATH: %v", err)
	}

	t.Run("multiline_if_else_shebang_powershell", func(t *testing.T) {
		outFile := filepath.Join(t.TempDir(), "if-else-output.txt")
		// Intentionally omit trailing newline; stdin piping would hang/fail on '>>'.
		script := fmt.Sprintf(
			"#!powershell -NoProfile\n$cond = $false\nif ($cond) {\n  Write-Output \"branch=true\"\n} else {\n  Write-Output \"branch=else\"\n  [System.IO.File]::WriteAllText(%s, \"else-branch-ok\", (New-Object System.Text.UTF8Encoding($false)))\n}",
			quotePowerShell(outFile),
		)

		var logBuf bytes.Buffer
		ctx, cancel := context.WithTimeout(logging.ContextWithWriter(context.Background(), &logBuf), 30*time.Second)
		defer cancel()

		if err := (commandHandler{}).Execute(ctx, commandHook(script), tasks.HookVars{}, nil, v1.Hook_CONDITION_SNAPSHOT_START); err != nil {
			t.Fatalf("Execute() error = %v\nlogs:\n%s", err, logBuf.String())
		}

		assertTempPS1Cleaned(t, logBuf.String())

		out := extractOutputLines(logBuf.String())
		if !strings.Contains(out, "branch=else") || strings.Contains(out, "branch=true") {
			t.Fatalf("unexpected PowerShell output:\n%s", out)
		}

		gotFile, err := os.ReadFile(outFile)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", outFile, err)
		}
		if string(gotFile) != "else-branch-ok" {
			t.Fatalf("marker file content = %q, want %q", string(gotFile), "else-branch-ok")
		}
	})

	t.Run("multiline_summary_with_quotes_and_newlines_no_corruption", func(t *testing.T) {
		tmpDir := t.TempDir()
		summaryOut := filepath.Join(tmpDir, "summary.txt")
		errOut := filepath.Join(tmpDir, "err.txt")

		rawErr := "open 'C:\\Users\\O'Brien\\data'\u2019s \u2018dir\u2018: $(calc.exe); `whoami`; $env:COMPUTERNAME\nline2 with \"double quotes\" and 'single quotes'"
		vars := tasks.HookVars{
			Task:       `backup for plan "win-test"`,
			Event:      v1.Hook_CONDITION_SNAPSHOT_ERROR,
			Repo:       &v1.Repo{Id: "win-repo"},
			Plan:       &v1.Plan{Id: "win-plan"},
			SnapshotId: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			CurTime:    time.Date(2026, 6, 15, 12, 30, 0, 0, time.UTC),
			Error:      rawErr,
		}

		escapedVars, ok := escapeHookVarsForStyle(vars, shellStylePowerShell).(powershellHookVars)
		if !ok {
			t.Fatalf("expected powershellHookVars from escapeHookVarsForStyle")
		}
		wantSummary, err := escapedVars.Summary()
		if err != nil {
			t.Fatalf("escapedVars.Summary() error = %v", err)
		}

		script := fmt.Sprintf(
			"$summary = {{ .ShellEscape .Summary }}\n$errVal = {{ .Error }}\n[System.IO.File]::WriteAllText(%s, $summary, (New-Object System.Text.UTF8Encoding($false)))\n[System.IO.File]::WriteAllText(%s, $errVal, (New-Object System.Text.UTF8Encoding($false)))\nWrite-Output \"summary-ok\"",
			quotePowerShell(summaryOut),
			quotePowerShell(errOut),
		)

		var logBuf bytes.Buffer
		ctx, cancel := context.WithTimeout(logging.ContextWithWriter(context.Background(), &logBuf), 30*time.Second)
		defer cancel()

		if err := (commandHandler{}).Execute(ctx, commandHook(script), &vars, nil, v1.Hook_CONDITION_SNAPSHOT_ERROR); err != nil {
			t.Fatalf("Execute() error = %v\nlogs:\n%s", err, logBuf.String())
		}
		if vars.Error != rawErr {
			t.Fatalf("Execute() mutated caller vars.Error: got %q, want %q", vars.Error, rawErr)
		}

		assertTempPS1Cleaned(t, logBuf.String())

		if out := extractOutputLines(logBuf.String()); !strings.Contains(out, "summary-ok") {
			t.Fatalf("expected summary-ok in output, got:\n%s", out)
		}

		gotErrBytes, err := os.ReadFile(errOut)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", errOut, err)
		}
		if string(gotErrBytes) != rawErr {
			t.Fatalf("PowerShell .Error mismatch:\ngot:  %q\nwant: %q", string(gotErrBytes), rawErr)
		}

		gotSummaryBytes, err := os.ReadFile(summaryOut)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", summaryOut, err)
		}
		if string(gotSummaryBytes) != wantSummary {
			t.Fatalf("PowerShell .Summary mismatch:\ngot:  %q\nwant: %q", string(gotSummaryBytes), wantSummary)
		}
	})

	t.Run("nonzero_exit_propagates_and_cleans_temp_file", func(t *testing.T) {
		var logBuf bytes.Buffer
		ctx, cancel := context.WithTimeout(logging.ContextWithWriter(context.Background(), &logBuf), 30*time.Second)
		defer cancel()

		err := (commandHandler{}).Execute(ctx, commandHook("#!powershell\nif ($true) {\n  exit 42\n}"), tasks.HookVars{}, nil, v1.Hook_CONDITION_SNAPSHOT_START)
		if err == nil {
			t.Fatalf("expected non-zero exit error from PowerShell script")
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
			t.Fatalf("expected exit code 42, got err=%v", err)
		}
		assertTempPS1Cleaned(t, logBuf.String())
	})
}
