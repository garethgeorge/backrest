package api

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

type fakeSnapshotFileLister struct {
	entries  []*v1.LsEntry
	err      error
	listPath string
}

func (f *fakeSnapshotFileLister) ListSnapshotFiles(_ context.Context, _, listPath string) ([]*v1.LsEntry, error) {
	f.listPath = listPath
	return f.entries, f.err
}

func TestSnapshotPathIsDirectory(t *testing.T) {
	tests := []struct {
		name     string
		filePath string
		entries  []*v1.LsEntry
		listPath string
		wantDir  bool
		wantErr  bool
	}{
		{
			name:     "root is a directory",
			filePath: "/",
			wantDir:  true,
		},
		{
			name:     "regular office file",
			filePath: "/documents/report.docx",
			entries:  []*v1.LsEntry{{Path: "/documents/report.docx", Type: "file"}},
			listPath: "/documents/",
			wantDir:  false,
		},
		{
			name:     "directory",
			filePath: "/documents/archive",
			entries:  []*v1.LsEntry{{Path: "/documents/archive/", Type: "dir"}},
			listPath: "/documents/",
			wantDir:  true,
		},
		{
			name:     "relative path is normalized",
			filePath: "documents/archive/",
			entries:  []*v1.LsEntry{{Path: "/documents/archive", Type: "directory"}},
			listPath: "/documents/",
			wantDir:  true,
		},
		{
			name:     "missing path",
			filePath: "/documents/missing",
			entries:  []*v1.LsEntry{},
			listPath: "/documents/",
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lister := &fakeSnapshotFileLister{entries: tt.entries}
			got, err := snapshotPathIsDirectory(context.Background(), lister, "snapshot-id", tt.filePath)
			if (err != nil) != tt.wantErr {
				t.Fatalf("snapshotPathIsDirectory() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.wantDir {
				t.Fatalf("snapshotPathIsDirectory() = %v, want %v", got, tt.wantDir)
			}
			if lister.listPath != tt.listPath {
				t.Fatalf("listed path = %q, want %q", lister.listPath, tt.listPath)
			}
		})
	}
}

func TestSnapshotPathIsDirectoryPropagatesListingErrors(t *testing.T) {
	wantErr := errors.New("repository unavailable")
	lister := &fakeSnapshotFileLister{err: wantErr}

	_, err := snapshotPathIsDirectory(context.Background(), lister, "snapshot-id", "/documents/report.docx")
	if !errors.Is(err, wantErr) {
		t.Fatalf("snapshotPathIsDirectory() error = %v, want %v", err, wantErr)
	}
}

func TestSnapshotDownloadFilename(t *testing.T) {
	zipData := newZipArchive(t)
	tarData := newTarArchive(t)
	tests := []struct {
		name        string
		filePath    string
		isDirectory bool
		data        []byte
		want        string
	}{
		{name: "docx is a regular zip file", filePath: "/docs/report.docx", data: zipData, want: "/docs/report.docx"},
		{name: "xlsx is a regular zip file", filePath: "/docs/sheet.xlsx", data: zipData, want: "/docs/sheet.xlsx"},
		{name: "tar is a regular file", filePath: "/docs/archive", data: tarData, want: "/docs/archive"},
		{name: "zip directory gets an archive suffix", filePath: "/docs/folder", isDirectory: true, data: zipData, want: "/docs/folder.zip"},
		{name: "tar directory gets an archive suffix", filePath: "/docs/folder", isDirectory: true, data: tarData, want: "/docs/folder.tar"},
		{name: "existing zip directory suffix is preserved", filePath: "/docs/folder.zip", isDirectory: true, data: zipData, want: "/docs/folder.zip"},
		{name: "existing tar directory suffix is preserved", filePath: "/docs/folder.tar", isDirectory: true, data: tarData, want: "/docs/folder.tar"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := snapshotDownloadFilename(tt.filePath, tt.isDirectory, tt.data)
			if got != tt.want {
				t.Fatalf("snapshotDownloadFilename() = %q, want %q", got, tt.want)
			}
		})
	}
}

func newZipArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	file, err := w.Create("[Content_Types].xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, "<Types/>"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newTarArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	if err := w.WriteHeader(&tar.Header{Name: "file.txt", Mode: 0600, Size: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
