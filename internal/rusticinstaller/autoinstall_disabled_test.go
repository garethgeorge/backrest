//go:build no_auto_install

package rusticinstaller

import (
	"strings"
	"testing"
)

func TestAutoInstallDisabled(t *testing.T) {
	_, err := findDataDirOrInstallRustic()
	if err == nil {
		t.Fatal("expected error when auto-install is disabled, got nil")
	}
	if !strings.Contains(err.Error(), "no_auto_install") {
		t.Fatalf("expected error mentioning no_auto_install, got: %v", err)
	}
}
