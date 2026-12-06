package types

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/pkg/restic"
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
		shebang  string
		body     string
		goos     string
		errMsg   string
		snapID   string
		filePath string
		mapKey   string
		mapVal   string
	}
	seeds := []seed{
		{
			shebang:  "#!pwsh",
			body:     "Write-Output {{ .Error }}",
			goos:     "linux",
			errMsg:   "open 'file'\u2019s \u2018dir\u2018: $(calc); `id`",
			snapID:   "0123456789abcdef",
			filePath: `C:\Users\O'Brien\file.txt`,
			mapKey:   "message",
			mapVal:   "nested 'err' $(pwn)",
		},
		{
			shebang:  "#!/usr/bin/env -S pwsh -NoProfile",
			body:     "if ($true) {\n  echo {{ .ShellEscape .Summary }}\n}",
			goos:     "linux",
			errMsg:   "err\nline2\u201bquote",
			snapID:   "snap'1",
			filePath: `D:\Backups\My Data\a.txt`,
			mapKey:   "bad key; calc",
			mapVal:   `val 'x' "y"`,
		},
		{
			shebang:  "#!/usr/bin/env -- pwsh -ep Bypass",
			body:     "",
			goos:     "linux",
			errMsg:   "",
			snapID:   "",
			filePath: "",
			mapKey:   "detail",
			mapVal:   `a'b"c`,
		},
		{
			shebang:  "#!powershell.exe -ex Bypass -NoLogo",
			body:     "echo {{ .SnapshotStats.SnapshotId }}",
			goos:     "windows",
			errMsg:   "msg \u2018a\u2019 \u201a \u201b",
			snapID:   "snap;id",
			filePath: `\\server\share\path's`,
			mapKey:   "k",
			mapVal:   "v",
		},
		{
			shebang:  `#!"C:\Program Files\PowerShell\7\pwsh.exe" -wd "C:\Work Dir" -c -`,
			body:     "Write-Host 'hi'",
			goos:     "windows",
			errMsg:   "quote'''test",
			snapID:   "id",
			filePath: `C:\temp\file`,
			mapKey:   "key",
			mapVal:   "value",
		},
		{
			shebang:  `#!/usr/bin/env -S -- "/opt/microsoft/powershell/pwsh" -NoExit`,
			body:     "echo ok",
			goos:     "linux",
			errMsg:   "plain",
			snapID:   "abc",
			filePath: "/tmp/a b",
			mapKey:   "m",
			mapVal:   "n",
		},
		{
			shebang:  "",
			body:     "if ($a) {\n  echo {{ .Error }}\n} else {\n  echo done\n}",
			goos:     "windows",
			errMsg:   "line1\r\nline2",
			snapID:   "s",
			filePath: `C:\a\b\`,
			mapKey:   "x",
			mapVal:   "y",
		},
		{
			shebang:  "#!/bin/sh",
			body:     "echo {{ .Error }} {{ .SnapshotStats.Error.message }}",
			goos:     "linux",
			errMsg:   `posix $(touch /tmp/x) 'q' "dq"`,
			snapID:   "snap",
			filePath: "/var/log/a'b",
			mapKey:   "message",
			mapVal:   "inner $(id)",
		},
		{
			shebang:  "#!",
			body:     "",
			goos:     "windows",
			errMsg:   "\xff\xfe'",
			snapID:   "",
			filePath: "",
			mapKey:   "",
			mapVal:   "",
		},
		{
			shebang:  "#!pwsh -f -",
			body:     "echo {{ .ShellEscape .Error }}",
			goos:     "linux",
			errMsg:   "'''\u2018\u2019\u201a\u201b",
			snapID:   "id",
			filePath: "path",
			mapKey:   "a",
			mapVal:   "b",
		},
	}
	for _, s := range seeds {
		f.Add(s.shebang, s.body, s.goos, s.errMsg, s.snapID, s.filePath, s.mapKey, s.mapVal)
	}

	f.Fuzz(func(t *testing.T, shebang, body, goos, errMsg, snapID, filePath, mapKey, mapVal string) {
		targetOS := "linux"
		if strings.HasPrefix(strings.ToLower(goos), "w") || len(goos)%2 == 1 {
			targetOS = "windows"
		}

		rawScript := shebang
		if body != "" {
			rawScript = shebang + "\n" + body
		}

		style := detectInitialShellStyle(rawScript, targetOS)
		_, _ = splitWindowsShebang(shebang)

		if shell, _, hasShebang, err := parseShebang(rawScript, targetOS); err == nil && hasShebang {
			normalized, psIdx := normalizePowerShellEnvShell(shell)
			if psIdx >= 0 {
				if psIdx >= len(normalized) {
					t.Fatalf("normalizePowerShellEnvShell returned out-of-range psIdx=%d for len=%d (%#v)", psIdx, len(normalized), normalized)
				}
				psArgs, useTempFile := preparePowerShellArgs(normalized, psIdx)
				if useTempFile && len(psArgs) <= psIdx {
					t.Fatalf("preparePowerShellArgs returned invalid psArgs=%#v for psIdx=%d", psArgs, psIdx)
				}
			}
		}

		for _, s := range []string{errMsg, snapID, filePath, mapVal} {
			assertBalancedPowerShellSingleQuotes(t, s, quotePowerShell(s))
		}

		vars := tasks.HookVars{
			Task:       "backup",
			Event:      v1.Hook_CONDITION_SNAPSHOT_ERROR,
			Repo:       &v1.Repo{Id: "fuzz-repo"},
			Plan:       &v1.Plan{Id: "fuzz-plan"},
			SnapshotId: snapID,
			SnapshotStats: &restic.BackupProgressEntry{
				MessageType:  "summary",
				SnapshotId:   snapID,
				CurrentFiles: []string{filePath},
				Error: map[string]any{
					"message": mapVal,
					mapKey:    mapVal,
					"nested":  struct{ Path string }{Path: filePath},
				},
			},
			CurTime: time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC),
			Error:   errMsg,
		}

		_ = escapeHookVarsForStyle(vars, shellStylePOSIX)
		_ = escapeHookVarsForStyle(&vars, shellStylePowerShell)
		if vars.Error != errMsg {
			t.Fatalf("escapeHookVarsForStyle mutated caller vars.Error: got %q, want %q", vars.Error, errMsg)
		}
		if vars.SnapshotStats.CurrentFiles[0] != filePath {
			t.Fatalf("escapeHookVarsForStyle mutated caller CurrentFiles: got %q, want %q", vars.SnapshotStats.CurrentFiles[0], filePath)
		}

		_, _, _ = renderAndParseCommand(rawScript, &vars, targetOS, style)
		if _, _, err := renderAndParseCommand("#!pwsh\nWrite-Output {{ .Error }} {{ .ShellEscape .Summary }}", &vars, targetOS, shellStylePowerShell); err != nil {
			t.Fatalf("renderAndParseCommand failed on valid PowerShell template: %v", err)
		}
	})
}
