package rusticinstaller

import (
	"fmt"
	"runtime"
)

func rusticBinaryName() string {
	if runtime.GOOS == "windows" {
		return "rustic.exe"
	}
	return "rustic"
}

func rusticTargetTriple(goos, goarch string) (string, error) {
	switch goos {
	case "linux":
		switch goarch {
		case "amd64":
			return "x86_64-unknown-linux-musl", nil
		case "arm64":
			return "aarch64-unknown-linux-musl", nil
		case "arm":
			return "armv7-unknown-linux-gnueabihf", nil
		case "386":
			return "i686-unknown-linux-gnu", nil
		}
	case "darwin":
		switch goarch {
		case "amd64":
			return "x86_64-apple-darwin", nil
		case "arm64":
			return "aarch64-apple-darwin", nil
		}
	case "windows":
		switch goarch {
		case "amd64", "arm64":
			return "x86_64-pc-windows-msvc", nil
		}
	}
	return "", fmt.Errorf("no prebuilt rustic release binary for %s/%s; set BACKREST_RUSTIC_COMMAND or --rustic-cmd to a local rustic binary", goos, goarch)
}

func rusticDownloadURL(version string) (string, error) {
	triple, err := rusticTargetTriple(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("https://github.com/rustic-rs/rustic/releases/download/v%s/rustic-v%s-%s.tar.gz", version, version, triple), nil
}

func sha256DownloadURL(archiveURL string) string {
	return archiveURL + ".sha256"
}

func sigDownloadURL(archiveURL string) string {
	return archiveURL + ".sig"
}
