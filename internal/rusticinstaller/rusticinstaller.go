package rusticinstaller

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"

	"github.com/garethgeorge/backrest/internal/env"
	"go.uber.org/zap"
)

var (
	ErrRusticNotFound = errors.New("no rustic binary")
)

var (
	// RequiredRusticVersion is the rustic release managed and downloaded by Backrest.
	// v0.12.0 is required for exit code 3 on unreadable backup sources and `ls --json --long`.
	RequiredRusticVersion = "0.12.0"

	requiredVersionSemver = mustParseSemVer(RequiredRusticVersion)

	tryFindRustic   sync.Once
	findRusticErr   error
	foundRusticPath string
)

// FindOrInstallRusticBinary tries to locate an explicit rustic override or matching binary in PATH,
// or downloads and verifies the Backrest-managed rustic release into DataDir.
func FindOrInstallRusticBinary() (string, error) {
	tryFindRustic.Do(func() {
		foundRusticPath, findRusticErr = findHelper()
	})

	if findRusticErr != nil {
		return "", findRusticErr
	}
	if foundRusticPath == "" {
		return "", ErrRusticNotFound
	}
	return foundRusticPath, nil
}

func findHelper() (string, error) {
	if rusticBinOverride := env.RusticBinPath(); rusticBinOverride != "" {
		if err := assertRusticVersion(rusticBinOverride, false /* strict */); err != nil {
			zap.S().Warnf("rustic binary %q may not be supported by backrest: %v", rusticBinOverride, err)
		}

		if _, err := os.Stat(rusticBinOverride); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("check if rustic binary exists at %v: %v", rusticBinOverride, err)
			}
			return "", fmt.Errorf("no rustic binary found at %v", rusticBinOverride)
		}
		return rusticBinOverride, nil
	}

	if binPath, err := exec.LookPath("rustic"); err == nil {
		if err := assertRusticVersion(binPath, false /* strict */); err == nil {
			zap.S().Infof("rustic binary %q in $PATH matches required version %v, it will be used for backrest commands", binPath, RequiredRusticVersion)
			return binPath, nil
		} else {
			zap.S().Infof("rustic binary %q in $PATH is not being used, it may not be supported by backrest: %v", binPath, err)
		}
	}

	return findDataDirOrInstallRustic()
}
