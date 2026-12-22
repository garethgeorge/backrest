//go:build !windows && no_auto_install

package resticinstaller

import (
	"fmt"

	"github.com/garethgeorge/backrest/internal/env"
)

const autoInstallEnabled = false

func findDataDirOrInstallRestic() (string, error) {
	return "", fmt.Errorf(
		"restic binary not found (auto-download disabled by no_auto_install build tag; install restic >= %s via your package manager or set %s)",
		RequiredResticVersion,
		env.EnvVarBinPath,
	)
}
