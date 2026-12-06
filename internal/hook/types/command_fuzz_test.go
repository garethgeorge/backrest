package types

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

func isPowerShellSingleQuoteDelimiter(r rune) bool {
	switch r {
	case '\'', '\u2018', '\u2019', '\u201a', '\u201b':
		return true
	default:
		return false
	}
}

func assertBalancedPowerShellSingleQuotes(t *testing.T, raw, quoted string) {
	t.Helper()
	if len(quoted) < 2 || quoted[0] != '\'' || quoted[len(quoted)-1] != '\'' {
		t.Fatalf("quotePowerShell(%q) = %q missing outer single quotes", raw, quoted)
	}
	inner := quoted[1 : len(quoted)-1]
	for i := 0; i < len(inner); {
		r, size := utf8.DecodeRuneInString(inner[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		if isPowerShellSingleQuoteDelimiter(r) {
			next, nextSize := utf8.DecodeRuneInString(inner[i+size:])
			if next != r || (next == utf8.RuneError && nextSize == 1) {
				t.Fatalf("quotePowerShell(%q) = %q has unescaped internal delimiter %U at byte %d", raw, quoted, r, i+1)
			}
			i += size + nextSize
			continue
		}
		i += size
	}
}

func FuzzCommandHookParsingAndEscaping(f *testing.F) {
	type seed struct {
		shebang string
		body    string
		goos    string
		errMsg  string
	}
	seeds := []seed{
		{
			shebang: "#!pwsh",
			body:    "Write-Output {{ .ShellEscape .Error }}",
			goos:    "linux",
			errMsg:  "open 'file'\u2019s \u2018dir\u2018: $(calc); `id`",
		},
		{
			shebang: "#!/usr/bin/env pwsh -NoProfile",
			body:    "if ($true) {\n  echo {{ .ShellEscape .Summary }}\n}",
			goos:    "linux",
			errMsg:  "err\nline2\u201bquote",
		},
		{
			shebang: "#!powershell.exe -ep Bypass -NoLogo",
			body:    "echo {{ .Error }}",
			goos:    "windows",
			errMsg:  "msg \u2018a\u2019 \u201a \u201b",
		},
		{
			shebang: "#!/bin/sh",
			body:    "echo {{ .ShellEscape .Error }}",
			goos:    "linux",
			errMsg:  `posix $(touch /tmp/x) 'q' "dq"`,
		},
		{
			shebang: "#!",
			body:    "",
			goos:    "windows",
			errMsg:  "\xff\xfe'",
		},
		{
			shebang: "#!pwsh -c -",
			body:    "echo {{ .ShellEscape .Error }}",
			goos:    "linux",
			errMsg:  "'''\u2018\u2019\u201a\u201b",
		},
	}
	for _, s := range seeds {
		f.Add(s.shebang, s.body, s.goos, s.errMsg)
	}

	f.Fuzz(func(t *testing.T, shebang, body, goos, errMsg string) {
		targetOS := "linux"
		if strings.HasPrefix(strings.ToLower(goos), "w") || len(goos)%2 == 1 {
			targetOS = "windows"
		}

		rawScript := shebang
		if body != "" {
			rawScript = shebang + "\n" + body
		}

		isPS := initialShellIsPowerShell(rawScript, targetOS)
		if shell, _, hasShebang, err := parseShebang(rawScript); err == nil && hasShebang {
			if psIdx, ok := isPowerShellShell(shell); ok {
				if psIdx >= len(shell) {
					t.Fatalf("isPowerShellShell returned out-of-range psIdx=%d for len=%d (%#v)", psIdx, len(shell), shell)
				}
				psArgs, useTempFile := preparePowerShellArgs(shell, psIdx)
				if useTempFile && len(psArgs) <= psIdx {
					t.Fatalf("preparePowerShellArgs returned invalid psArgs=%#v for psIdx=%d", psArgs, psIdx)
				}
			}
		}

		assertBalancedPowerShellSingleQuotes(t, errMsg, quotePowerShell(errMsg))

		vars := tasks.HookVars{
			Task:    "backup",
			Event:   v1.Hook_CONDITION_SNAPSHOT_ERROR,
			Repo:    &v1.Repo{Id: "fuzz-repo"},
			Plan:    &v1.Plan{Id: "fuzz-plan"},
			CurTime: time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC),
			Error:   errMsg,
		}

		_, _, _ = renderAndParseCommand(rawScript, &vars, targetOS, isPS)
		if _, _, err := renderAndParseCommand("#!pwsh\nWrite-Output {{ .ShellEscape .Summary }}", &vars, targetOS, true); err != nil {
			t.Fatalf("renderAndParseCommand failed on valid PowerShell template: %v", err)
		}
	})
}
