package validationutil

import (
	"errors"
	"fmt"
	"strings"
)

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
