package repo

import (
	"slices"
	"strings"
	"testing"
)

func FuzzPrepareResticFlags(f *testing.F) {
	seeds := []struct {
		uri   string
		flag1 string
		flag2 string
	}{
		{"sftp://user@host:22//repo", "--no-cache", ""},
		{"sftp:storagebox:dir", `-o sftp.args="-F /config/.ssh/config -o UserKnownHostsFile=/config/.ssh/known_hosts"`, ""},
		{"sftp:user@host:/repo", `-o cache.dir=/tmp,sftp.args='-i @/path'`, "--no-cache"},
		{"sftp:user@host:/repo", `--option=sftp.args='-oBatchMode=yes -i "C:\Users\Alice Smith\.ssh\id_ed25519" -oUserKnownHostsFile="C:\Users\Alice Smith\.ssh\known_hosts"'`, ""},
		{"sftp:user@host:/repo", `--option=cache.dir=/tmp,sftp.args='-i "/path with space/key"'`, `-o sftp.args='-p 2222'`},
		{"sftp:user@host:/repo", `-o sftp.command="ssh -i /path/key -s sftp"`, ""},
		{"sftp://user@host:22//repo", `-o cache.dir=/tmp,sftp.command="ssh -s sftp"`, `--option='"sftp.args=-oSendEnv=A,B"'`},
		{"/tmp/local-repo", "--no-cache", "-o pack-size=16"},
		{"sftp:host:/repo", `--option='"other.opt=a,sftp.args=b"'`, ""},
		{"sftp:host:/repo", `-osftp.args=-i\ /key`, "--option sftp.args="},
		{"sftp:host:/repo", `""`, `''`},
	}
	for _, s := range seeds {
		f.Add(s.uri, s.flag1, s.flag2)
	}

	f.Fuzz(func(t *testing.T, uri, flag1, flag2 string) {
		rawFlags := []string{flag1}
		if flag2 != "" {
			rawFlags = append(rawFlags, flag2)
		}
		orig := slices.Clone(rawFlags)

		got, err := prepareResticFlags(uri, "fuzz-repo", rawFlags)
		if !slices.Equal(rawFlags, orig) {
			t.Fatalf("prepareResticFlags mutated input slice: got %#v, want %#v", rawFlags, orig)
		}
		if err != nil {
			return
		}

		// Verify returned slice is inspectable and preserves SFTP BatchMode / command expectations.
		hasSftpDirective := false
		for _, arg := range got {
			if strings.Contains(arg, "sftp.args=") || strings.Contains(arg, "sftp.command=") {
				hasSftpDirective = true
			}
		}
		if strings.HasPrefix(uri, "sftp:") && !hasSftpDirective {
			t.Fatalf("expected sftp URI %q to yield sftp.args= or sftp.command= in %#v", uri, got)
		}
	})
}
