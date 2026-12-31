package secret

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

const maxSecretFileBytes = 1 << 20 // 1 MiB

var validVarNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Expand resolves ${VAR} environment variable references and ${file:/path}
// file references in s. Escape literal "${" sequences with "$${"; runs of "$"
// immediately before "{" escape in pairs ("$$" -> "$"), so "$$${VAR}" expands
// to a literal "$" followed by the value of VAR and "$$$${VAR}" produces a
// literal "$${VAR}". Standalone "$" runs not followed by "{" are untouched.
// Within ${file:...}, one level of ${VAR} expansion is supported in the path
// (e.g. "${file:${CREDENTIALS_DIRECTORY}/secret}").
//
// Variable names must match [A-Za-z_][A-Za-z0-9_]* and must be set in the
// environment (set-but-empty variables are allowed; unset variables return an
// error).
func Expand(s string) (string, error) {
	return expandString(s, true)
}

func expandString(s string, allowFile bool) (string, error) {
	if !strings.Contains(s, "$") {
		return s, nil
	}

	var out strings.Builder
	out.Grow(len(s))

	for i := 0; i < len(s); {
		if s[i] != '$' {
			out.WriteByte(s[i])
			i++
			continue
		}
		count, beforeBrace := ScanDollarRun(s, i)
		if !beforeBrace {
			out.WriteString(s[i : i+count])
			i += count
			continue
		}
		out.WriteString(strings.Repeat("$", count/2))
		if count%2 == 0 {
			out.WriteByte('{')
			i += count + 1
			continue
		}
		openBrace := i + count
		closeIdx, ok := findClosingBrace(s, openBrace)
		if !ok {
			return "", fmt.Errorf("unclosed secret reference starting at index %d", i+count-1)
		}
		expr := s[openBrace+1 : closeIdx]
		val, err := evalExpr(expr, allowFile)
		if err != nil {
			return "", err
		}
		out.WriteString(val)
		i = closeIdx + 1
	}

	return out.String(), nil
}

// ScanDollarRun counts consecutive '$' bytes at s[i] and reports whether '{' follows.
func ScanDollarRun(s string, i int) (count int, beforeBrace bool) {
	j := i
	for j < len(s) && s[j] == '$' {
		j++
	}
	return j - i, j < len(s) && s[j] == '{'
}

func evalExpr(expr string, allowFile bool) (string, error) {
	if expr == "" {
		return "", errors.New("empty secret reference ${}")
	}

	if strings.HasPrefix(expr, "file:") {
		if !allowFile {
			return "", errors.New("nested ${file:...} reference is not allowed")
		}
		rawPath := strings.TrimPrefix(expr, "file:")
		if rawPath == "" {
			return "", errors.New("empty path in ${file:...} secret reference")
		}
		resolvedPath, err := expandString(rawPath, false)
		if err != nil {
			return "", fmt.Errorf("resolve file secret path: %w", err)
		}
		if resolvedPath == "" {
			return "", fmt.Errorf("secret file path %q expanded to empty string", rawPath)
		}
		return readSecretFile(resolvedPath)
	}

	if !IsValidVarName(expr) {
		return "", fmt.Errorf("invalid secret variable reference %q", expr)
	}
	val, ok := os.LookupEnv(expr)
	if !ok {
		return "", fmt.Errorf("environment variable %q is not set", expr)
	}
	return val, nil
}

// IsValidVarName reports whether name is a valid environment variable
// identifier matching [A-Za-z_][A-Za-z0-9_]*.
func IsValidVarName(name string) bool {
	return validVarNameRe.MatchString(name)
}

func readSecretFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read secret file %q: %w", path, err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxSecretFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("read secret file %q: %w", path, err)
	}
	if len(data) > maxSecretFileBytes {
		return "", fmt.Errorf("secret file %q exceeds maximum size of %d bytes", path, maxSecretFileBytes)
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}

// HasReferences reports whether s contains at least one unescaped "${" secret reference.
func HasReferences(s string) bool {
	for i := 0; i < len(s); {
		if s[i] != '$' {
			i++
			continue
		}
		count, beforeBrace := ScanDollarRun(s, i)
		if !beforeBrace {
			i += count
			continue
		}
		if count%2 != 0 {
			return true
		}
		i += count + 1
	}
	return false
}

// IsPureReference reports whether s is a single syntactically valid secret reference
// with no surrounding literal text or escapes (e.g. "${VAR}" or "${file:/path}").
func IsPureReference(s string) bool {
	if !strings.HasPrefix(s, "${") {
		return false
	}
	closeIdx, ok := findClosingBrace(s, 1)
	if !ok || closeIdx != len(s)-1 {
		return false
	}
	return ValidateSyntax(s, false) == nil
}

// ValidateSyntax checks secret reference syntax without failing on unset
// environment variables. When checkFiles is true, it also verifies that any
// referenced secret files can be opened and are within the size limit.
func ValidateSyntax(s string, checkFiles bool) error {
	return validateSyntax(s, true, checkFiles)
}

func validateSyntax(s string, allowFile bool, checkFiles bool) error {
	for i := 0; i < len(s); {
		if s[i] != '$' {
			i++
			continue
		}
		count, beforeBrace := ScanDollarRun(s, i)
		if !beforeBrace {
			i += count
			continue
		}
		if count%2 == 0 {
			i += count + 1
			continue
		}
		openBrace := i + count
		closeIdx, ok := findClosingBrace(s, openBrace)
		if !ok {
			return fmt.Errorf("unclosed secret reference starting at index %d", i+count-1)
		}
		expr := s[openBrace+1 : closeIdx]
		if expr == "" {
			return errors.New("empty secret reference ${}")
		}
		if strings.HasPrefix(expr, "file:") {
			if !allowFile {
				return errors.New("nested ${file:...} reference is not allowed")
			}
			rawPath := strings.TrimPrefix(expr, "file:")
			if rawPath == "" {
				return errors.New("empty path in ${file:...} secret reference")
			}
			if err := validateSyntax(rawPath, false, false); err != nil {
				return fmt.Errorf("invalid path in ${file:...} reference: %w", err)
			}
			if checkFiles {
				resolvedPath, err := expandString(rawPath, false)
				if err != nil {
					return fmt.Errorf("resolve file secret path: %w", err)
				}
				if resolvedPath == "" {
					return fmt.Errorf("secret file path %q expanded to empty string", rawPath)
				}
				if _, err := readSecretFile(resolvedPath); err != nil {
					return err
				}
			}
		} else if !IsValidVarName(expr) {
			return fmt.Errorf("invalid secret variable reference %q", expr)
		}
		i = closeIdx + 1
	}
	return nil
}

func findClosingBrace(s string, openBraceIdx int) (int, bool) {
	depth := 1
	for j := openBraceIdx + 1; j < len(s); {
		if j+1 < len(s) && s[j] == '$' && s[j+1] == '{' {
			depth++
			j += 2
			continue
		}
		if s[j] == '}' {
			depth--
			if depth == 0 {
				return j, true
			}
		}
		j++
	}
	return -1, false
}

// RedactForLog returns rawTemplate instead of resolved whenever secret
// expansion modified the value so resolved secrets are omitted from logs.
func RedactForLog(rawTemplate, resolved string) string {
	if rawTemplate != resolved {
		return rawTemplate
	}
	return resolved
}

// SanitizeError scrubs secretValue out of err.Error() (replacing it with
// replacement) while preserving the underlying error chain for errors.Is / As.
func SanitizeError(err error, secretValue, replacement string) error {
	if err == nil || secretValue == "" || secretValue == replacement {
		return err
	}
	return &redactedError{
		err:         err,
		secretValue: secretValue,
		replacement: replacement,
	}
}

type redactedError struct {
	err         error
	secretValue string
	replacement string
}

func (e *redactedError) Error() string {
	return strings.ReplaceAll(e.err.Error(), e.secretValue, e.replacement)
}

func (e *redactedError) Unwrap() error {
	return e.err
}
