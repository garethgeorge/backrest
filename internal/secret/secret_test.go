package secret

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExpand(t *testing.T) {
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "pass")
	if err := os.WriteFile(pwFile, []byte("super-secret\r\n\n"), 0600); err != nil {
		t.Fatal(err)
	}
	credsDir := filepath.Join(dir, "creds")
	if err := os.MkdirAll(credsDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(credsDir, "token"), []byte("tok-123\n"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("BACKREST_TEST_VAR", "hello")
	t.Setenv("BACKREST_TEST_EMPTY", "")
	t.Setenv("BACKREST_TEST_CREDS", credsDir)

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{
			name:  "plain string without dollar",
			input: "https://example.com/hook",
			want:  "https://example.com/hook",
		},
		{
			name:  "raw bcrypt hash untouched",
			input: "$2b$10$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ01234",
			want:  "$2b$10$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ01234",
		},
		{
			name:  "env var expansion",
			input: "prefix-${BACKREST_TEST_VAR}-suffix",
			want:  "prefix-hello-suffix",
		},
		{
			name:  "set but empty env var expands to empty",
			input: "val=${BACKREST_TEST_EMPTY}",
			want:  "val=",
		},
		{
			name:    "unset env var returns error",
			input:   "val=${BACKREST_DEFINITELY_UNSET_XYZ}",
			wantErr: true,
		},
		{
			name:    "invalid var name with space returns error",
			input:   "p7#x${a b}9kL!",
			wantErr: true,
		},
		{
			name:    "invalid var name with punctuation returns error",
			input:   "p7#x${#!}9kL!",
			wantErr: true,
		},
		{
			name:    "invalid var name starting with digit returns error",
			input:   "${1ABC}",
			wantErr: true,
		},
		{
			name:  "file expansion trims trailing CRLF",
			input: "${file:" + pwFile + "}",
			want:  "super-secret",
		},
		{
			name:  "file expansion with nested env var in path",
			input: "Bearer ${file:${BACKREST_TEST_CREDS}/token}",
			want:  "Bearer tok-123",
		},
		{
			name:  "escaped $${...} produces literal ${...}",
			input: "$${BACKREST_TEST_VAR} and ${BACKREST_TEST_VAR}",
			want:  "${BACKREST_TEST_VAR} and hello",
		},
		{name: "triple dollar expands var after literal dollar", input: "$$${BACKREST_TEST_VAR}", want: "$hello"},
		{name: "quadruple dollar produces literal $${...}", input: "$$$${BACKREST_TEST_VAR}", want: "$${BACKREST_TEST_VAR}"},
		{name: "quintuple dollar expands var after two literal dollars", input: "$$$$${BACKREST_TEST_VAR}", want: "$$hello"},
		{name: "triple dollar expands file reference after literal dollar", input: "$$${file:" + pwFile + "}", want: "$super-secret"},
		{name: "double dollar not before brace stays literal", input: "pw$$123", want: "pw$$123"},
		{name: "triple dollar invalid var returns error", input: "$$${1ABC}", wantErr: true},
		{name: "triple dollar unclosed reference returns error", input: "$$${UNCLOSED", wantErr: true},
		{
			name:    "unclosed reference returns error",
			input:   "${BACKREST_TEST_VAR",
			wantErr: true,
		},
		{
			name:    "empty reference returns error",
			input:   "${}",
			wantErr: true,
		},
		{
			name:    "empty file path returns error",
			input:   "${file:}",
			wantErr: true,
		},
		{
			name:    "missing secret file returns error",
			input:   "${file:" + filepath.Join(dir, "missing") + "}",
			wantErr: true,
		},
		{
			name:    "nested file inside file rejected",
			input:   "${file:${file:" + pwFile + "}}",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Expand(tc.input)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Expand(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
			}
			if !tc.wantErr && got != tc.want {
				t.Fatalf("Expand(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestExpandRejectsOversizedFile(t *testing.T) {
	dir := t.TempDir()
	bigFile := filepath.Join(dir, "huge")
	if err := os.WriteFile(bigFile, make([]byte, maxSecretFileBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Expand("${file:" + bigFile + "}"); err == nil {
		t.Fatal("expected error for oversized secret file")
	}
}

func TestValidateSyntax(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "secret")
	if err := os.WriteFile(existing, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")

	// checkFiles=false allows non-existent paths (e.g. build-time validation)
	if err := ValidateSyntax("${file:"+missing+"}", false); err != nil {
		t.Fatalf("ValidateSyntax(checkFiles=false) unexpected error: %v", err)
	}
	// checkFiles=false allows unset env vars inside file path
	if err := ValidateSyntax("${file:${UNSET_CREDS_DIR}/secret}", false); err != nil {
		t.Fatalf("ValidateSyntax(checkFiles=false) with nested env unexpected error: %v", err)
	}
	// checkFiles=true validates file readability
	if err := ValidateSyntax("${file:"+existing+"}", true); err != nil {
		t.Fatalf("ValidateSyntax(checkFiles=true) existing file unexpected error: %v", err)
	}
	if err := ValidateSyntax("${file:"+missing+"}", true); err == nil {
		t.Fatal("ValidateSyntax(checkFiles=true) expected error for missing file")
	}
	if err := ValidateSyntax("$${file:"+missing+"}", true); err != nil {
		t.Fatalf("escaped $${file:...} should not fail checkFiles=true, got: %v", err)
	}
	if err := ValidateSyntax("$$$${file:"+missing+"}", true); err != nil {
		t.Fatalf("escaped $$$${file:...} should not fail checkFiles=true, got: %v", err)
	}
	if err := ValidateSyntax("$$${file:"+missing+"}", true); err == nil {
		t.Fatal("ValidateSyntax(checkFiles=true) expected error for missing $$${file:...}")
	}
	if err := ValidateSyntax("${file:$$${UNSET_CREDS_DIR}/secret}", false); err != nil {
		t.Fatalf("ValidateSyntax(checkFiles=false) with $$${VAR} inside file path unexpected error: %v", err)
	}
	for _, invalid := range []string{"${a b}", "${#!}", "${1ABC}", "${bad-var}", "$$${1ABC}"} {
		if err := ValidateSyntax(invalid, false); err == nil {
			t.Fatalf("ValidateSyntax(%q) expected error for invalid variable name", invalid)
		}
	}
	if err := ValidateSyntax("${_valid_Var_123}", false); err != nil {
		t.Fatalf("ValidateSyntax(${_valid_Var_123}) unexpected error: %v", err)
	}
}

func TestHasReferencesAndIsPureReference(t *testing.T) {
	tests := []struct {
		input    string
		wantRefs bool
		wantPure bool
	}{
		{input: "", wantRefs: false, wantPure: false},
		{input: "plain-secret", wantRefs: false, wantPure: false},
		{input: "$2b$10$abc", wantRefs: false, wantPure: false},
		{input: "$${VAR}", wantRefs: false, wantPure: false},
		{input: "$${VAR}$${OTHER}", wantRefs: false, wantPure: false},
		{input: "$$${VAR}", wantRefs: true, wantPure: false},
		{input: "$$$${VAR}", wantRefs: false, wantPure: false},
		{input: "$$$${ESC}${VAR}", wantRefs: true, wantPure: false},
		{input: "pw$$123", wantRefs: false, wantPure: false},
		{input: "${VAR}", wantRefs: true, wantPure: true},
		{input: "${file:/run/secrets/pw}", wantRefs: true, wantPure: true},
		{input: "${file:${CREDENTIALS_DIRECTORY}/pw}", wantRefs: true, wantPure: true},
		{input: "${file:$$${CREDENTIALS_DIRECTORY}/pw}", wantRefs: true, wantPure: true},
		{input: "${file:$${escaped}/pw}", wantRefs: true, wantPure: true},
		{input: "prefix-${VAR}", wantRefs: true, wantPure: false},
		{input: "${VAR}-suffix", wantRefs: true, wantPure: false},
		{input: "${A}${B}", wantRefs: true, wantPure: false},
		{input: "$${ESC}${VAR}", wantRefs: true, wantPure: false},
		{input: "${}", wantRefs: true, wantPure: false},
		{input: "${file:}", wantRefs: true, wantPure: false},
		{input: "${VAR", wantRefs: true, wantPure: false},
		{input: "${file:${file:/a}}", wantRefs: true, wantPure: false},
		{input: "${bad$var}", wantRefs: true, wantPure: false},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			if got := HasReferences(tc.input); got != tc.wantRefs {
				t.Errorf("HasReferences(%q) = %v, want %v", tc.input, got, tc.wantRefs)
			}
			if got := IsPureReference(tc.input); got != tc.wantPure {
				t.Errorf("IsPureReference(%q) = %v, want %v", tc.input, got, tc.wantPure)
			}
		})
	}
}

func TestRedactAndSanitizeError(t *testing.T) {
	raw := "https://hooks.example.com/${SECRET_PATH}"
	resolved := "https://hooks.example.com/top-secret-token"
	if got := RedactForLog(raw, resolved); got != raw {
		t.Fatalf("RedactForLog() = %q, want %q", got, raw)
	}
	if got := RedactForLog("https://plain.example.com", "https://plain.example.com"); got != "https://plain.example.com" {
		t.Fatalf("RedactForLog() modified plain value: %q", got)
	}

	baseErr := fmt.Errorf("post %s: %w", resolved, context.DeadlineExceeded)
	sanitized := SanitizeError(baseErr, resolved, raw)
	if strings.Contains(sanitized.Error(), "top-secret-token") {
		t.Fatalf("SanitizeError leaked secret: %q", sanitized.Error())
	}
	if !strings.Contains(sanitized.Error(), raw) {
		t.Fatalf("SanitizeError missing replacement: %q", sanitized.Error())
	}
	if !errors.Is(sanitized, context.DeadlineExceeded) {
		t.Fatal("SanitizeError broke errors.Is wrapping")
	}
}
