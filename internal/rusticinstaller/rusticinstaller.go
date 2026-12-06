package rusticinstaller

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"github.com/garethgeorge/backrest/internal/env"
	"github.com/gofrs/flock"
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

	rusticInstallPath := filepath.Join(env.DataDir(), rusticBinaryName())

	if err := os.MkdirAll(filepath.Dir(rusticInstallPath), 0700); err != nil {
		return "", fmt.Errorf("create rustic install directory %v: %w", filepath.Dir(rusticInstallPath), err)
	}

	if err := findOrDownloadRustic(rusticInstallPath); err != nil {
		return "", fmt.Errorf("find or download rustic: %w", err)
	}

	zap.S().Infof("rustic binary %q in data dir matches required version %v, it will be used for backrest commands", rusticInstallPath, RequiredRusticVersion)
	return rusticInstallPath, nil
}

func findOrDownloadRustic(installPath string) error {
	if err := assertRusticVersion(installPath, true /* strict */); err == nil {
		return nil
	}

	lock := flock.New(filepath.Join(filepath.Dir(installPath), "rustic-install.lock"))
	if err := lock.Lock(); err != nil {
		return fmt.Errorf("acquire lock on rustic install dir %v: %v", lock.Path(), err)
	}
	defer lock.Unlock()

	if err := assertRusticVersion(installPath, true /* strict */); err == nil {
		return nil
	} else {
		zap.S().Infof("rustic binary %v failed version validation: %v", installPath, err)
	}

	zap.S().Infof("installing rustic v%s to %v", RequiredRusticVersion, installPath)
	archiveURL, err := rusticDownloadURL(RequiredRusticVersion)
	if err != nil {
		return err
	}
	if err := downloadAndVerifyArchive(archiveURL, installPath); err != nil {
		return fmt.Errorf("install rustic: %w", err)
	}
	return nil
}
