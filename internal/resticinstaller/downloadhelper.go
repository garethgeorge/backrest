package resticinstaller

import (
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/garethgeorge/backrest/internal/ioutil"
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

// getURL downloads the given url and returns the response body as a byte slice.
func getURL(url string) ([]byte, error) {
	resp, err := metadataHTTPClient.Get(url)
	if err != nil {
		return nil, fmt.Errorf("http GET %v: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http GET %v: %v", url, resp.Status)
	}

	var body bytes.Buffer
	if _, err := io.Copy(&ioutil.SizeLimitedWriter{SizeTrackingWriter: ioutil.SizeTrackingWriter{Writer: &body}, Limit: maxMetadataSizeBytes}, resp.Body); err != nil {
		return nil, fmt.Errorf("copy response body to buffer: %w", err)
	}
	return body.Bytes(), nil
}

// downloadFile downloads a file from the given url and saves it to the given path. The sha256 checksum of the file is returned on success.
func downloadFile(url string, downloadPath string) (string, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := downloadHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("http GET %v: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("http GET %v: %v", url, resp.Status)
	}

	var dst *os.File
	if err := os.MkdirAll(filepath.Dir(downloadPath), 0755); err != nil {
		return "", fmt.Errorf("create directory %v: %w", filepath.Dir(downloadPath), err)
	}
	dst, err = os.Create(downloadPath)
	if err != nil {
		return "", fmt.Errorf("create file %v: %w", downloadPath, err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = dst.Close()
		}
	}()

	shasum := sha256.New()
	reader := io.TeeReader(resp.Body, &ioutil.SizeLimitedWriter{SizeTrackingWriter: ioutil.SizeTrackingWriter{Writer: shasum}, Limit: maxDownloadSizeBytes})
	limitedDst := &ioutil.SizeLimitedWriter{SizeTrackingWriter: ioutil.SizeTrackingWriter{Writer: dst}, Limit: maxDownloadSizeBytes}

	if strings.HasSuffix(url, ".bz2") {
		if _, err := io.Copy(limitedDst, bzip2.NewReader(reader)); err != nil {
			return "", fmt.Errorf("copy bz2 response body to file %v: %w", downloadPath, err)
		}
	} else if strings.HasSuffix(url, ".zip") {
		var bodyBuf bytes.Buffer
		if _, err := io.Copy(&ioutil.SizeLimitedWriter{SizeTrackingWriter: ioutil.SizeTrackingWriter{Writer: &bodyBuf}, Limit: maxDownloadSizeBytes}, reader); err != nil {
			return "", fmt.Errorf("read response body: %w", err)
		}
		bodyBytes := bodyBuf.Bytes()
		zipReader, err := zip.NewReader(bytes.NewReader(bodyBytes), int64(len(bodyBytes)))
		if err != nil {
			return "", fmt.Errorf("read zip archive: %w", err)
		}
		if len(zipReader.File) != 1 {
			return "", fmt.Errorf("expected zip archive to contain exactly one file, got %v", len(zipReader.File))
		}
		f, err := zipReader.File[0].Open()
		if err != nil {
			return "", fmt.Errorf("open zip archive file %v: %w", zipReader.File[0].Name, err)
		}
		_, copyErr := io.Copy(limitedDst, f)
		f.Close()
		if copyErr != nil {
			return "", fmt.Errorf("copy zip archive file %v to file %v: %w", zipReader.File[0].Name, downloadPath, copyErr)
		}
	} else {
		if _, err := io.Copy(limitedDst, reader); err != nil {
			return "", fmt.Errorf("copy response body to file %v: %w", downloadPath, err)
		}
	}

	closed = true
	if err := dst.Close(); err != nil {
		return "", fmt.Errorf("close file %v: %w", downloadPath, err)
	}

	hash := shasum.Sum(nil)

	return hex.EncodeToString(hash[:]), nil
}
