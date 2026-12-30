package rusticinstaller

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"time"

	"go.uber.org/zap"

	"github.com/garethgeorge/backrest/internal/platformutil"
)

const versionCmdTimeout = 10 * time.Second

var rusticVersionRe = regexp.MustCompile(`rustic\s+v?(\d+\.\d+\.\d+)`)

// GetRusticVersion returns the version reported by the rustic binary at binary.
func GetRusticVersion(binary string) (string, error) {
	return getRusticVersion(binary)
}

func getRusticVersion(binary string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), versionCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--version")
	platformutil.SetPlatformOptions(cmd)
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", ErrRusticNotFound
		}
		return "", fmt.Errorf("exec %v: %w", cmd.String(), err)
	}
	match := rusticVersionRe.FindSubmatch(out)
	if len(match) < 2 {
		return "", fmt.Errorf("could not find rustic version in output: %s", out)
	}
	return string(match[1]), nil
}

func assertRusticVersion(binary string, strict bool) error {
	if _, err := os.Stat(binary); err != nil {
		return fmt.Errorf("check if rustic binary exists: %w", err)
	}

	version, err := getRusticVersion(binary)
	if err != nil {
		return fmt.Errorf("determine rustic version: %w", err)
	}

	parsed, err := parseSemVer(version)
	if err != nil {
		return err
	}
	cmp := compareSemVer(parsed, requiredVersionSemver)
	if cmp < 0 {
		return fmt.Errorf("rustic version %v is less than required version %v", version, RequiredRusticVersion)
	} else if cmp > 0 && strict {
		return fmt.Errorf("rustic version %v is newer than required version %v, it may not be supported by backrest", version, RequiredRusticVersion)
	} else if cmp > 0 {
		zap.S().Warnf("rustic version %v is newer than required version %v, it may not be supported by backrest", version, RequiredRusticVersion)
	}
	return nil
}

func parseSemVer(version string) ([3]int, error) {
	var major, minor, patch int
	if _, err := fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch); err != nil {
		return [3]int{}, fmt.Errorf("invalid semantic version format: %w", err)
	}
	return [3]int{major, minor, patch}, nil
}

func mustParseSemVer(version string) [3]int {
	v, err := parseSemVer(version)
	if err != nil {
		panic(err)
	}
	return v
}

func compareSemVer(v1 [3]int, v2 [3]int) int {
	if v1[0] != v2[0] {
		return v1[0] - v2[0]
	}
	if v1[1] != v2[1] {
		return v1[1] - v2[1]
	}
	return v1[2] - v2[2]
}
