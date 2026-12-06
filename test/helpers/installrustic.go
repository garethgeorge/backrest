package helpers

import (
	"testing"

	"github.com/garethgeorge/backrest/internal/rusticinstaller"
)

func RusticBinary(t testing.TB) string {
	binPath, err := rusticinstaller.FindOrInstallRusticBinary()
	if err != nil {
		t.Fatalf("find rustic binary: %v", err)
	}
	return binPath
}
