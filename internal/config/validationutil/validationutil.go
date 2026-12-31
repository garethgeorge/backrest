package validationutil

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	IDMaxLen        = 50                                         // maximum length of an ID
	sanitizeIDRegex = regexp.MustCompile(`[^a-zA-Z0-9_\-\.]+`)   // matches invalid characters in an ID
	idRegex         = regexp.MustCompile(`^[a-zA-Z0-9_\-\.]*$`)  // matches a valid ID (including empty string)
	instanceIDRegex = regexp.MustCompile(`^[a-zA-Z0-9_\-\. ]*$`) // matches a valid instance ID (allows ASCII spaces, including empty string)
)

var (
	ErrEmpty        = errors.New("empty")
	ErrTooLong      = errors.New("too long")
	ErrInvalidChars = errors.New("contains invalid characters")
)

func SanitizeID(id string) string {
	return sanitizeIDRegex.ReplaceAllString(id, "_")
}

// ValidateID checks if an ID is valid.
// It returns an error if the ID contains invalid characters, is empty, or is too long.
// The maxLen parameter is the maximum length of the ID. If maxLen is 0, the ID length is not checked.
func ValidateID(id string, maxLen int) error {
	if id == "." || id == ".." {
		return ErrInvalidChars
	}
	if strings.HasPrefix(id, "_") && strings.HasSuffix(id, "_") {
		return errors.New("IDs starting and ending with '_' are reserved by backrest")
	}
	if !idRegex.MatchString(id) {
		return ErrInvalidChars
	}
	if len(id) == 0 {
		return ErrEmpty
	}
	if maxLen > 0 && len(id) > maxLen {
		return fmt.Errorf("(> %d chars): %w", maxLen, ErrTooLong)
	}
	return nil
}

// ValidateInstanceID checks if an instance ID is valid.
// It allows ASCII spaces in addition to the characters allowed by ValidateID,
// and returns an error if the ID is empty, whitespace-only, contains invalid characters, or is too long.
// The maxLen parameter is the maximum length of the ID. If maxLen is 0, the ID length is not checked.
func ValidateInstanceID(id string, maxLen int) error {
	if len(id) == 0 {
		return ErrEmpty
	}
	if strings.TrimSpace(id) == "" {
		return ErrInvalidChars
	}
	if id == "." || id == ".." {
		return ErrInvalidChars
	}
	if strings.HasPrefix(id, "_") && strings.HasSuffix(id, "_") {
		return errors.New("IDs starting and ending with '_' are reserved by backrest")
	}
	if !instanceIDRegex.MatchString(id) {
		return ErrInvalidChars
	}
	if maxLen > 0 && len(id) > maxLen {
		return fmt.Errorf("(> %d chars): %w", maxLen, ErrTooLong)
	}
	return nil
}

// NormalizeContainerName trims surrounding whitespace and strips any leading '/' characters
// from a Docker container name.
func NormalizeContainerName(name string) string {
	return strings.TrimLeft(strings.TrimSpace(name), "/")
}

// ValidateContainerName normalizes raw and rejects empty names, path traversal segments,
// whitespace, and path separators.
func ValidateContainerName(raw string) (string, error) {
	name := NormalizeContainerName(raw)
	if name == "" {
		return "", errors.New("container_name is required")
	}
	if name == "." || name == ".." || strings.ContainsAny(name, "/\\ \t\r\n") {
		return "", fmt.Errorf("invalid docker container name %q", raw)
	}
	return name, nil
}
