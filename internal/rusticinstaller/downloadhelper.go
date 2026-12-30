package rusticinstaller

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/garethgeorge/backrest/internal/ioutil"
	"golang.org/x/crypto/blake2b"
)

const (
	metadataHTTPTimeout  = 30 * time.Second
	downloadHTTPTimeout  = 5 * time.Minute
	maxMetadataSizeBytes = 10 * 1024 * 1024  // 10 MiB
	maxDownloadSizeBytes = 256 * 1024 * 1024 // 256 MiB
)

var (
	metadataHTTPClient = &http.Client{Timeout: metadataHTTPTimeout}
	downloadHTTPClient = &http.Client{Timeout: downloadHTTPTimeout}
)

func getURL(url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := metadataHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("http GET %v: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http GET %v: %v", url, resp.Status)
	}

	var body bytes.Buffer
	if _, err := io.Copy(&ioutil.SizeLimitedWriter{SizeTrackingWriter: ioutil.SizeTrackingWriter{Writer: &body}, Limit: maxMetadataSizeBytes}, resp.Body); err != nil {
		return nil, fmt.Errorf("copy response body: %w", err)
	}
	return body.Bytes(), nil
}

func downloadAndVerifyArchive(archiveURL string, targetPath string) error {
	archiveTmp := targetPath + ".tar.gz.tmp"
	defer os.Remove(archiveTmp)

	sha256Hex, blakeSum, err := downloadFileWithHashes(archiveURL, archiveTmp)
	if err != nil {
		return fmt.Errorf("downloading archive: %w", err)
	}

	sha256Data, err := getURL(sha256DownloadURL(archiveURL))
	if err != nil {
		return fmt.Errorf("downloading sha256: %w", err)
	}
	if err := verifySHA256(sha256Hex, sha256Data); err != nil {
		return fmt.Errorf("verifying sha256: %w", err)
	}

	sigData, err := getURL(sigDownloadURL(archiveURL))
	if err != nil {
		return fmt.Errorf("downloading signature: %w", err)
	}
	if err := verifyMinisign(rusticMinisignPubKey, blakeSum, sigData); err != nil {
		return fmt.Errorf("verifying minisign signature: %w", err)
	}

	binaryTmp := targetPath + ".tmp"
	if runtime.GOOS == "windows" {
		binaryTmp = strings.TrimSuffix(targetPath, ".exe") + ".tmp.exe"
	}
	defer os.Remove(binaryTmp)

	if err := extractBinaryFromTarGz(archiveTmp, rusticBinaryName(), binaryTmp); err != nil {
		return fmt.Errorf("extracting binary: %w", err)
	}

	if runtime.GOOS != "windows" {
		if err := os.Chmod(binaryTmp, 0755); err != nil {
			return fmt.Errorf("chmod %v: %w", binaryTmp, err)
		}
	}

	if err := assertRusticVersion(binaryTmp, true /* strict */); err != nil {
		return fmt.Errorf("verifying extracted binary version: %w", err)
	}

	if err := os.Rename(binaryTmp, targetPath); err != nil {
		return fmt.Errorf("renaming %v: %w", targetPath, err)
	}

	return nil
}

func downloadFileWithHashes(url string, downloadPath string) (string, []byte, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := downloadHTTPClient.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("http GET %v: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("http GET %v: %v", url, resp.Status)
	}

	if err := os.MkdirAll(filepath.Dir(downloadPath), 0755); err != nil {
		return "", nil, fmt.Errorf("create directory %v: %w", filepath.Dir(downloadPath), err)
	}
	dst, err := os.Create(downloadPath)
	if err != nil {
		return "", nil, fmt.Errorf("create file %v: %w", downloadPath, err)
	}

	shasum := sha256.New()
	b2sum, err := blake2b.New512(nil)
	if err != nil {
		dst.Close()
		return "", nil, fmt.Errorf("init blake2b: %w", err)
	}

	reader := io.TeeReader(resp.Body, io.MultiWriter(shasum, b2sum))
	if _, err := io.Copy(&ioutil.SizeLimitedWriter{SizeTrackingWriter: ioutil.SizeTrackingWriter{Writer: dst}, Limit: maxDownloadSizeBytes}, reader); err != nil {
		dst.Close()
		return "", nil, fmt.Errorf("copy response body to %v: %w", downloadPath, err)
	}
	if err := dst.Close(); err != nil {
		return "", nil, fmt.Errorf("close %v: %w", downloadPath, err)
	}

	return hex.EncodeToString(shasum.Sum(nil)), b2sum.Sum(nil), nil
}

func extractBinaryFromTarGz(archivePath string, binName string, destPath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("gzip reader: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if filepath.Base(hdr.Name) != binName {
			continue
		}

		dst, err := os.Create(destPath)
		if err != nil {
			return fmt.Errorf("create %v: %w", destPath, err)
		}
		if _, err := io.Copy(&ioutil.SizeLimitedWriter{SizeTrackingWriter: ioutil.SizeTrackingWriter{Writer: dst}, Limit: maxDownloadSizeBytes}, tr); err != nil {
			dst.Close()
			return fmt.Errorf("write %v: %w", destPath, err)
		}
		if err := dst.Close(); err != nil {
			return fmt.Errorf("close %v: %w", destPath, err)
		}
		return nil
	}

	return fmt.Errorf("binary %q not found in archive %s", binName, archivePath)
}
