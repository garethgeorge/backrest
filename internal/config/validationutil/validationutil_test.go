package validationutil

import (
	"errors"
	"strings"
	"testing"
)

func TestSanitizeID(t *testing.T) {
	tcs := []struct {
		name string
		id   string
		want string
	}{
		{
			name: "empty",
			id:   "",
			want: "",
		},
		{
			name: "no change",
			id:   "abc123",
			want: "abc123",
		},
		{
			name: "spaces",
			id:   "a b c 1 2 3",
			want: "a_b_c_1_2_3",
		},
		{
			name: "special characters",
			id:   "a!b@c#1$2%3",
			want: "a_b_c_1_2_3",
		},
		{
			name: "unicode",
			id:   "a👍b👍c👍1👍2👍3",
			want: "a_b_c_1_2_3",
		},
	}

	for _, tc := range tcs {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeID(tc.id)
			if got != tc.want {
				t.Errorf("SanitizeID(%q) = %q, want %q", tc.id, got, tc.want)
			}
		})
	}
}

func TestValidateID(t *testing.T) {
	tcs := []struct {
		name    string
		id      string
		maxLen  int
		wantErr error
		anyErr  bool
	}{
		{
			name:   "valid simple",
			id:     "my-repo_1.0",
			maxLen: IDMaxLen,
		},
		{
			name:    "empty",
			id:      "",
			maxLen:  IDMaxLen,
			wantErr: ErrEmpty,
		},
		{
			name:    "spaces rejected",
			id:      "my repo",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:    "dot rejected",
			id:      ".",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:    "dotdot rejected",
			id:      "..",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:   "reserved underscore prefix and suffix",
			id:     "_reserved_",
			maxLen: IDMaxLen,
			anyErr: true,
		},
		{
			name:    "too long",
			id:      strings.Repeat("a", IDMaxLen+1),
			maxLen:  IDMaxLen,
			wantErr: ErrTooLong,
		},
		{
			name:   "maxLen zero disables length check",
			id:     strings.Repeat("a", IDMaxLen+10),
			maxLen: 0,
		},
	}

	for _, tc := range tcs {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateID(tc.id, tc.maxLen)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("ValidateID(%q, %d) error = %v, want %v", tc.id, tc.maxLen, err, tc.wantErr)
				}
				return
			}
			if tc.anyErr {
				if err == nil {
					t.Errorf("ValidateID(%q, %d) error = nil, want non-nil error", tc.id, tc.maxLen)
				}
				return
			}
			if err != nil {
				t.Errorf("ValidateID(%q, %d) unexpected error: %v", tc.id, tc.maxLen, err)
			}
		})
	}
}

func TestValidateInstanceID(t *testing.T) {
	tcs := []struct {
		name    string
		id      string
		maxLen  int
		wantErr error
		anyErr  bool
	}{
		{
			name:   "valid with spaces",
			id:     "Unraid Backrest Server",
			maxLen: IDMaxLen,
		},
		{
			name:   "valid with allowed punctuation and spaces",
			id:     "Home-Lab_01.backup server",
			maxLen: IDMaxLen,
		},
		{
			name:    "empty",
			id:      "",
			maxLen:  IDMaxLen,
			wantErr: ErrEmpty,
		},
		{
			name:    "whitespace only",
			id:      "   ",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:    "tab rejected",
			id:      "Server\t1",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:    "newline rejected",
			id:      "Server\n1",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:    "comma rejected",
			id:      "Server,1",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:    "hash rejected",
			id:      "Server#1",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:    "slash rejected",
			id:      "Server/1",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:    "question mark rejected",
			id:      "Server?1",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:    "single quote rejected",
			id:      "Server'1",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:    "dot rejected",
			id:      ".",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:    "dotdot rejected",
			id:      "..",
			maxLen:  IDMaxLen,
			wantErr: ErrInvalidChars,
		},
		{
			name:   "reserved underscore prefix and suffix",
			id:     "_reserved_",
			maxLen: IDMaxLen,
			anyErr: true,
		},
		{
			name:    "too long",
			id:      strings.Repeat("a", IDMaxLen+1),
			maxLen:  IDMaxLen,
			wantErr: ErrTooLong,
		},
		{
			name:   "exact maxLen allowed",
			id:     strings.Repeat("a", IDMaxLen),
			maxLen: IDMaxLen,
		},
	}

	for _, tc := range tcs {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateInstanceID(tc.id, tc.maxLen)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("ValidateInstanceID(%q, %d) error = %v, want %v", tc.id, tc.maxLen, err, tc.wantErr)
				}
				return
			}
			if tc.anyErr {
				if err == nil {
					t.Errorf("ValidateInstanceID(%q, %d) error = nil, want non-nil error", tc.id, tc.maxLen)
				}
				return
			}
			if err != nil {
				t.Errorf("ValidateInstanceID(%q, %d) unexpected error: %v", tc.id, tc.maxLen, err)
			}
		})
	}
}
