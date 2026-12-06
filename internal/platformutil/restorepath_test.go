package platformutil

import "testing"

func TestDenormalizeWindowsPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "root slash", in: "/", want: "/"},
		{name: "uppercase drive root", in: "/A", want: `A:\`},
		{name: "lowercase drive root", in: "/a", want: `A:\`},
		{name: "drive root trailing slash", in: "/A/", want: `A:\`},
		{name: "drive root extra trailing slashes", in: "/A///", want: `A:\`},
		{name: "issue 1115 path", in: "/A/[portable]/[Internet]/Firefox/Data/profile", want: `A:\[portable]\[Internet]\Firefox\Data\profile`},
		{name: "lowercase drive subpath", in: "/a/foo/bar", want: `A:\foo\bar`},
		{name: "subpath with trailing slash", in: "/C/Users/Alice/", want: `C:\Users\Alice`},
		{name: "subpath with repeated slash", in: "/C//Users/Alice", want: `C:\Users\Alice`},
		{name: "posix multi-char top dir", in: "/home/user/docs", want: "/home/user/docs"},
		{name: "posix tmp dir", in: "/tmp/restore", want: "/tmp/restore"},
		{name: "unc forward slashes", in: "//server/share/folder", want: "//server/share/folder"},
		{name: "at prefix", in: "/@/server/share", want: "/@/server/share"},
		{name: "numeric prefix", in: "/1/foo", want: "/1/foo"},
		{name: "backslash rooted path unchanged", in: `\A\foo`, want: `\A\foo`},
		{name: "drive relative unchanged", in: "C:foo", want: "C:foo"},
		{name: "native windows path unchanged", in: `C:\Users\Alice`, want: `C:\Users\Alice`},
		{name: "single letter backslash after slash unchanged", in: `/A\foo`, want: `/A\foo`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := DenormalizeWindowsPath(tc.in); got != tc.want {
				t.Errorf("DenormalizeWindowsPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestIsWindowsAbsPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want bool
	}{
		{name: "empty", in: "", want: false},
		{name: "drive root backslash", in: `C:\`, want: true},
		{name: "drive root forward slash", in: "C:/", want: true},
		{name: "drive subpath backslash", in: `A:\[portable]\Firefox`, want: true},
		{name: "drive subpath forward slash", in: "a:/foo/bar", want: true},
		{name: "drive relative no slash", in: "C:foo", want: false},
		{name: "drive colon only", in: "C:", want: false},
		{name: "numeric volume", in: `1:\foo`, want: false},
		{name: "current-drive rooted backslash", in: `\A\foo`, want: false},
		{name: "current-drive rooted forward slash", in: "/A/foo", want: false},
		{name: "posix path", in: "/home/user/foo", want: false},
		{name: "single backslash", in: `\`, want: false},
		{name: "single forward slash", in: "/", want: false},
		{name: "relative path", in: `restore\out`, want: false},
		{name: "dot relative", in: ".", want: false},
		{name: "unc backslash", in: `\\server\share`, want: true},
		{name: "unc subpath backslash", in: `\\server\share\dir`, want: true},
		{name: "unc subpath forward slash", in: "//server/share/dir", want: true},
		{name: "unc incomplete server only", in: `\\server`, want: false},
		{name: "unc incomplete trailing slash", in: `\\server\`, want: false},
		{name: "unc dot share", in: `\\server\.`, want: false},
		{name: "unc dotdot share", in: `\\server\..`, want: false},
		{name: "triple slash", in: "///foo/bar", want: false},
		{name: "extended drive path", in: `\\?\C:\very\long\path`, want: true},
		{name: "extended drive root", in: `\\?\C:\`, want: true},
		{name: "extended drive without slash", in: `\\?\C:`, want: false},
		{name: "extended unc", in: `\\?\UNC\server\share`, want: true},
		{name: "extended unc incomplete", in: `\\?\UNC\server`, want: false},
		{name: "device pipe", in: `\\.\pipe\backrest`, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsWindowsAbsPath(tc.in); got != tc.want {
				t.Errorf("IsWindowsAbsPath(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}
