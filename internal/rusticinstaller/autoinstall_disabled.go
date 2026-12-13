//go:build no_auto_install

package rusticinstaller

import (
	"fmt"

	"github.com/garethgeorge/backrest/internal/env"
)

const autoInstallEnabled = false

func findDataDirOrInstallRustic() (string, error) {
	return "", fmt.Errorf(
		"rustic binary not found (auto-download disabled by no_auto_install build tag; install rustic >= %s via your package manager or set %s)",
		RequiredRusticVersion,
		env.EnvVarRusticBinPath,
	)
}
