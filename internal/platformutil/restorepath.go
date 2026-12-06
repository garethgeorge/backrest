package platformutil

import "strings"

func isASCIILetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// DenormalizeWindowsPath converts a restic-normalized Windows drive path
// (e.g. "/A", "/A/", "/A/foo/bar", "/a/foo/bar") into a native Windows drive
// path (e.g. "A:\\", "A:\\foo\\bar").
//
// Non-drive POSIX paths (e.g. "/home/user/foo"), UNC paths ("//server/share"),
// backslash paths ("\A\foo"), drive-relative paths ("C:foo"), and non-letter
// prefixes ("/1/foo", "/@/...") are returned unchanged.
func DenormalizeWindowsPath(snapshotPath string) string {
	if len(snapshotPath) < 2 || snapshotPath[0] != '/' || !isASCIILetter(snapshotPath[1]) {
		return snapshotPath
	}
	if len(snapshotPath) > 2 && snapshotPath[2] != '/' {
		return snapshotPath
	}

	drive := strings.ToUpper(snapshotPath[1:2])
	if len(snapshotPath) == 2 {
		return drive + `:\`
	}

	rest := strings.Trim(snapshotPath[3:], `/`)
	if rest == "" {
		return drive + `:\`
	}
	return drive + `:\` + strings.ReplaceAll(rest, `/`, `\`)
}

// IsWindowsAbsPath reports whether p is an absolute Windows filesystem path
// with an explicit drive root (e.g. "C:\foo", "C:/foo") or a valid UNC/device
// namespace path (e.g. "\\server\share\foo", "//server/share/foo", "\\?\C:\foo").
//
// Relative paths ("foo"), drive-relative paths ("C:foo", "C:"), and
// current-drive-rooted paths ("\foo", "/foo", "/C/foo") return false.
func IsWindowsAbsPath(p string) bool {
	if len(p) >= 3 && isASCIILetter(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	if len(p) >= 2 && (p[0] == '\\' || p[0] == '/') && (p[1] == '\\' || p[1] == '/') {
		return isValidWindowsUNCOrDevice(p[2:])
	}
	return false
}

func isValidWindowsUNCOrDevice(rest string) bool {
	segs := strings.Split(strings.ReplaceAll(rest, "/", `\`), `\`)
	if len(segs) < 2 {
		return false
	}

	// Device namespaces (\\?\... and \\.\...)
	if segs[0] == "?" || segs[0] == "." {
		if strings.EqualFold(segs[1], "UNC") {
			return len(segs) >= 4 && isValidSegment(segs[2]) && isValidSegment(segs[3])
		}
		if len(segs[1]) == 2 && isASCIILetter(segs[1][0]) && segs[1][1] == ':' {
			return len(segs) >= 3
		}
		return isValidSegment(segs[1])
	}

	return isValidSegment(segs[0]) && isValidSegment(segs[1])
}

func isValidSegment(s string) bool {
	return s != "" && s != "." && s != ".."
}
