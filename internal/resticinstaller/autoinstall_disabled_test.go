//go:build !windows && no_auto_install

package resticinstaller

import (
	"strings"
	"testing"
)

func TestAutoInstallDisabled(t *testing.T) {
	_, err := findDataDirOrInstallRestic()
	if err == nil {
		t.Fatal("expected error when auto-install is disabled, got nil")
	}
	if !strings.Contains(err.Error(), "no_auto_install") {
		t.Fatalf("expected error mentioning no_auto_install, got: %v", err)
	}
}
