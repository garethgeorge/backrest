//go:build !no_auto_install

package rusticinstaller

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/garethgeorge/backrest/internal/env"
	"github.com/gofrs/flock"
	"go.uber.org/zap"
)

const autoInstallEnabled = true

func findDataDirOrInstallRustic() (string, error) {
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
