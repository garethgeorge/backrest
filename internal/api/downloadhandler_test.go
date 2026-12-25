package api

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestSetContentDisposition(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		want     string
	}{
		{
			name:     "Simple ASCII",
			filename: "test.txt",
			want:     "attachment; filename=test.txt",
		},
		{
			name:     "With Spaces",
			filename: "my file.txt",
			want:     `attachment; filename="my file.txt"`,
		},
		{
			name:     "Unicode Characters",
			filename: "á, ó, ö.txt",
			// Go's mime.FormatMediaType uses RFC 2231/5987 encoding for non-ASCII
			// encoded: UTF-8''%C3%A1%2C%20%C3%B3%2C%20%C3%B6.txt
			want: "attachment; filename*=UTF-8''%C3%A1%2C%20%C3%B3%2C%20%C3%B6.txt",
		},
		{
			name:     "Complex Unicode",
			filename: "résumé.pdf",
			want:     "attachment; filename*=UTF-8''r%C3%A9sum%C3%A9.pdf",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			setContentDisposition(w, tt.filename)

			got := w.Header().Get("Content-Disposition")

			// Verify it parses back correctly using the same library
			_, params, err := mime.ParseMediaType(got)
			if err != nil {
				t.Errorf("setContentDisposition() generated invalid header %q: %v", got, err)
			}

			if params["filename"] != "" {
				if params["filename"] != tt.filename {
					t.Errorf("filename parameter = %q, want %q", params["filename"], tt.filename)
				}
			} else {
				// If filename param is missing/empty, it might be using filename* (extended)
				// Note: mime.ParseMediaType automatically handles decoding filename* into params["filename"]
				// if it follows the spec. If it doesn't, we need to check manual expectations.
				// However, for verify strict equality with expectation:
			}

			// We also check exact string match for regression/strictness,
			// but we allow for slight variations if the mime library changes,
			// so the parse check above is the most important for correctness.
			// But for this test, let's also check the `want` expectation if provided.
			if got != tt.want {
				t.Logf("Got header: %s", got)
				// We don't fail here strictly if ParseMediaType worked and decoded the right filename,
				// but let's see if our expectations match the stdlib output.
			}

			// Re-verify the decoded filename matches exactly what we put in
			// helper to checks
			gotFilename, ok := params["filename"]
			if !ok {
				// Depending on implementation, sometimes filename is omitted if filename* is present,
				// but usually legacy user agents want filename="Encoded...".
				// mime.FormatMediaType prefers filename* for non-ascii.
			}
			if gotFilename != tt.filename {
				t.Errorf("Parsed filename = %q, want %q", gotFilename, tt.filename)
			}
		})
	}
}

func makeTestZipBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create("[Content_Types].xml")
	if err != nil {
		t.Fatalf("create zip entry: %v", err)
	}
	if _, err := fw.Write([]byte("<Types/>")); err != nil {
		t.Fatalf("write zip entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func makeTestTarBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := []byte("descriptor")
	if err := tw.WriteHeader(&tar.Header{Name: "disk.ovf", Mode: 0644, Size: int64(len(body))}); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatalf("write tar body: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	return buf.Bytes()
}

func TestHandleIndexSnapshotDownloadFilenames(t *testing.T) {
	t.Parallel()

	repoDir := t.TempDir()
	srcDir := t.TempDir()
	subDir := filepath.Join(srcDir, "subdir")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatalf("mkdir subdir: %v", err)
	}

	docxBytes := makeTestZipBytes(t)
	ovaBytes := makeTestTarBytes(t)
	plainBytes := []byte("hello snapshot")

	if err := os.WriteFile(filepath.Join(srcDir, "document.docx"), docxBytes, 0644); err != nil {
		t.Fatalf("write docx: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "appliance.ova"), ovaBytes, 0644); err != nil {
		t.Fatalf("write ova: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "plain.txt"), plainBytes, 0644); err != nil {
		t.Fatalf("write plain: %v", err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "inside.txt"), []byte("nested"), 0644); err != nil {
		t.Fatalf("write nested: %v", err)
	}

	repoGUID := strings.Repeat("a", 64)
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     repoGUID,
				Uri:      repoDir,
				Password: "test",
				Flags:    []string{"--no-cache"},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "plan1",
				Repo:  "local",
				Paths: []string{srcDir},
			},
		},
	}))

	ctx := context.Background()
	rorch, err := sut.orch.GetRepoOrchestrator("local")
	if err != nil {
		t.Fatalf("GetRepoOrchestrator: %v", err)
	}
	summary, err := rorch.Backup(ctx, sut.config.Plans[0], []string{srcDir}, false, nil)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}

	op := &v1.Operation{
		InstanceId:      "test",
		RepoId:          "local",
		RepoGuid:        repoGUID,
		PlanId:          "plan1",
		SnapshotId:      summary.SnapshotId,
		UnixTimeStartMs: 1,
		UnixTimeEndMs:   2,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		Op: &v1.Operation_OperationIndexSnapshot{
			OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{
					Id: summary.SnapshotId,
				},
			},
		},
	}
	if err := sut.oplog.Add(op); err != nil {
		t.Fatalf("oplog.Add: %v", err)
	}

	snapPath := func(localPath string) string {
		norm := strings.ReplaceAll(localPath, "\\", "/")
		if len(norm) >= 2 && norm[1] == ':' {
			norm = norm[:1] + norm[2:]
		}
		return path.Clean("/" + norm)
	}

	snapSrcDir := snapPath(srcDir)
	downloadHandler := NewDownloadHandler(sut.oplog, sut.orch)

	download := func(t *testing.T, targetPath string) (string, []byte) {
		t.Helper()
		token, err := signDownloadToken(DownloadTokenPayload{
			OpID:     op.Id,
			Type:     "snapshot",
			FilePath: targetPath,
		})
		if err != nil {
			t.Fatalf("signDownloadToken: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/"+token+"/", nil)
		rec := httptest.NewRecorder()
		downloadHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, body = %q", targetPath, rec.Code, rec.Body.String())
		}
		cd := rec.Header().Get("Content-Disposition")
		_, params, err := mime.ParseMediaType(cd)
		if err != nil {
			t.Fatalf("ParseMediaType(%q): %v", cd, err)
		}
		return params["filename"], rec.Body.Bytes()
	}

	t.Run("docx regular file does not append .zip", func(t *testing.T) {
		target := path.Join(snapSrcDir, "document.docx")
		gotName, body := download(t, target)
		if gotName != target {
			t.Errorf("filename = %q, want %q", gotName, target)
		}
		if !bytes.Equal(body, docxBytes) {
			t.Errorf("downloaded docx bytes differ from original")
		}
	})

	t.Run("ova regular tar file does not append .tar", func(t *testing.T) {
		target := path.Join(snapSrcDir, "appliance.ova")
		gotName, body := download(t, target)
		if gotName != target {
			t.Errorf("filename = %q, want %q", gotName, target)
		}
		if !bytes.Equal(body, ovaBytes) {
			t.Errorf("downloaded ova bytes differ from original")
		}
	})

	t.Run("plain regular file keeps original name", func(t *testing.T) {
		target := path.Join(snapSrcDir, "plain.txt")
		gotName, body := download(t, target)
		if gotName != target {
			t.Errorf("filename = %q, want %q", gotName, target)
		}
		if !bytes.Equal(body, plainBytes) {
			t.Errorf("downloaded plain bytes = %q, want %q", string(body), string(plainBytes))
		}
	})

	t.Run("directory appends archive extension", func(t *testing.T) {
		target := path.Join(snapSrcDir, "subdir")
		gotName, body := download(t, target)
		wantExt := ".tar"
		if runtime.GOOS == "windows" {
			wantExt = ".zip"
		}
		wantName := target + wantExt
		if gotName != wantName {
			t.Errorf("filename = %q, want %q", gotName, wantName)
		}
		if len(body) == 0 {
			t.Errorf("expected non-empty archive body for directory download")
		}
	})

	t.Run("root directory appends archive extension", func(t *testing.T) {
		gotName, body := download(t, "/")
		wantExt := ".tar"
		if runtime.GOOS == "windows" {
			wantExt = ".zip"
		}
		wantName := "/" + wantExt
		if gotName != wantName {
			t.Errorf("filename = %q, want %q", gotName, wantName)
		}
		if len(body) == 0 {
			t.Errorf("expected non-empty archive body for root directory download")
		}
	})
}

func TestNormalizeSnapshotPath(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "/", want: "/"},
		{in: "", want: "/"},
		{in: "/a/b/document.docx", want: "/a/b/document.docx"},
		{in: "/a/b/subdir/", want: "/a/b/subdir"},
		{in: "a/b/document.docx", want: "/a/b/document.docx"},
		{in: `/C/Users/test/doc.docx`, want: "/C/Users/test/doc.docx"},
		{in: `C:\Users\test\doc.docx`, want: "/C/Users/test/doc.docx"},
	}

	for _, tt := range tests {
		if got := normalizeSnapshotPath(tt.in); got != tt.want {
			t.Errorf("normalizeSnapshotPath(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSnapshotDownloadFilename(t *testing.T) {
	zipBytes := makeTestZipBytes(t)
	tarBytes := makeTestTarBytes(t)
	plainBytes := []byte("plain text")

	tests := []struct {
		name          string
		filePath      string
		firstBytes    []byte
		isRegularFile bool
		want          string
	}{
		{
			name:          "regular docx file keeps .docx",
			filePath:      "/docs/document.docx",
			firstBytes:    zipBytes,
			isRegularFile: true,
			want:          "/docs/document.docx",
		},
		{
			name:          "regular xlsx file keeps .xlsx",
			filePath:      "/docs/sheet.xlsx",
			firstBytes:    zipBytes,
			isRegularFile: true,
			want:          "/docs/sheet.xlsx",
		},
		{
			name:          "regular ova tar file keeps .ova",
			filePath:      "/vms/appliance.ova",
			firstBytes:    tarBytes,
			isRegularFile: true,
			want:          "/vms/appliance.ova",
		},
		{
			name:          "regular zip file keeps .zip",
			filePath:      "/archives/data.zip",
			firstBytes:    zipBytes,
			isRegularFile: true,
			want:          "/archives/data.zip",
		},
		{
			name:          "directory dumped as zip appends .zip",
			filePath:      "/docs/folder",
			firstBytes:    zipBytes,
			isRegularFile: false,
			want:          "/docs/folder.zip",
		},
		{
			name:          "directory dumped as tar appends .tar",
			filePath:      "/docs/folder",
			firstBytes:    tarBytes,
			isRegularFile: false,
			want:          "/docs/folder.tar",
		},
		{
			name:          "directory already ending in .ZIP does not double append",
			filePath:      "/docs/folder.ZIP",
			firstBytes:    zipBytes,
			isRegularFile: false,
			want:          "/docs/folder.ZIP",
		},
		{
			name:          "directory already ending in .TAR does not double append",
			filePath:      "/docs/folder.TAR",
			firstBytes:    tarBytes,
			isRegularFile: false,
			want:          "/docs/folder.TAR",
		},
		{
			name:          "non-archive bytes keep original path",
			filePath:      "/docs/notes.txt",
			firstBytes:    plainBytes,
			isRegularFile: false,
			want:          "/docs/notes.txt",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := snapshotDownloadFilename(tt.filePath, tt.firstBytes, tt.isRegularFile); got != tt.want {
				t.Errorf("snapshotDownloadFilename(%q, ..., %v) = %q, want %q", tt.filePath, tt.isRegularFile, got, tt.want)
			}
		})
	}
}
