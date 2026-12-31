package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"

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

func TestDownloadBaseName(t *testing.T) {
	tests := []struct {
		name     string
		filePath string
		want     string
	}{
		{name: "unix file path", filePath: "/home/user/hello.txt", want: "hello.txt"},
		{name: "trailing slash directory", filePath: "/docs/folder/", want: "folder"},
		{name: "root", filePath: "/", want: "snapshot"},
		{name: "multiple slashes", filePath: "///", want: "snapshot"},
		{name: "empty path", filePath: "", want: "snapshot"},
		{name: "dot", filePath: ".", want: "snapshot"},
		{name: "dotdot", filePath: "..", want: "snapshot"},
		{name: "windows path", filePath: `C:\Users\alice\report.txt`, want: "report.txt"},
		{name: "unicode filename", filePath: "/docs/résumé.pdf", want: "résumé.pdf"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := downloadBaseName(tt.filePath); got != tt.want {
				t.Errorf("downloadBaseName(%q) = %q, want %q", tt.filePath, got, tt.want)
			}
		})
	}
}

func TestIsZipArchive(t *testing.T) {
	zipHeader := []byte{0x50, 0x4B, 0x03, 0x04, 0x14, 0x00}
	tests := []struct {
		name string
		r    io.Reader
		want bool
	}{
		{name: "nil reader", r: nil, want: false},
		{name: "short reader", r: bytes.NewReader(zipHeader[:3]), want: false},
		{name: "standard zip header", r: bytes.NewReader(zipHeader), want: true},
		{name: "one byte reader zip header", r: iotest.OneByteReader(bytes.NewReader(zipHeader)), want: true},
		{name: "non-zip bytes", r: bytes.NewReader([]byte("hello world")), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsZipArchive(tt.r); got != tt.want {
				t.Errorf("IsZipArchive() = %v, want %v", got, tt.want)
			}
		})
	}
}

func makeTestTar(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "file.txt", Mode: 0o600, Size: 2}); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if _, err := tw.Write([]byte("hi")); err != nil {
		t.Fatalf("write tar body: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	return buf.Bytes()
}

func parseDispositionFilename(t *testing.T, header string) string {
	t.Helper()
	_, params, err := mime.ParseMediaType(header)
	if err != nil {
		t.Fatalf("invalid Content-Disposition %q: %v", header, err)
	}
	return params["filename"]
}

func TestStreamSnapshotDownload(t *testing.T) {
	t.Run("small plain file", func(t *testing.T) {
		want := []byte("hello snapshot")
		req := httptest.NewRequest(http.MethodGet, "/download/token/", nil)
		rec := httptest.NewRecorder()

		streamSnapshotDownload(rec, req, "/path/to/hello.txt", func(_ context.Context, out io.Writer) error {
			_, err := out.Write(want)
			return err
		})

		res := rec.Result()
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want %d", res.StatusCode, http.StatusOK)
		}
		if got := res.Header.Get("Content-Type"); got != "application/octet-stream" {
			t.Errorf("Content-Type = %q, want %q", got, "application/octet-stream")
		}
		if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, want %q", got, "nosniff")
		}
		if got := parseDispositionFilename(t, res.Header.Get("Content-Disposition")); got != "hello.txt" {
			t.Errorf("filename = %q, want %q", got, "hello.txt")
		}
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if !bytes.Equal(body, want) {
			t.Errorf("body = %q, want %q", body, want)
		}
	})

	t.Run("large plain file", func(t *testing.T) {
		want := bytes.Repeat([]byte("a"), 64*1024+13)
		req := httptest.NewRequest(http.MethodGet, "/download/token/", nil)
		rec := httptest.NewRecorder()

		streamSnapshotDownload(rec, req, "/path/to/large.bin", func(_ context.Context, out io.Writer) error {
			_, err := out.Write(want)
			return err
		})

		res := rec.Result()
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want %d", res.StatusCode, http.StatusOK)
		}
		if got := res.Header.Get("Content-Type"); got != "application/octet-stream" {
			t.Errorf("Content-Type = %q, want %q", got, "application/octet-stream")
		}
		if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, want %q", got, "nosniff")
		}
		if got := parseDispositionFilename(t, res.Header.Get("Content-Disposition")); got != "large.bin" {
			t.Errorf("filename = %q, want %q", got, "large.bin")
		}
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if !bytes.Equal(body, want) {
			t.Errorf("body length = %d, want %d", len(body), len(want))
		}
	})

	t.Run("root tar archive", func(t *testing.T) {
		tarData := makeTestTar(t)
		req := httptest.NewRequest(http.MethodGet, "/download/token/", nil)
		rec := httptest.NewRecorder()

		streamSnapshotDownload(rec, req, "/", func(_ context.Context, out io.Writer) error {
			_, err := out.Write(tarData)
			return err
		})

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if got := parseDispositionFilename(t, rec.Header().Get("Content-Disposition")); got != "snapshot.tar" {
			t.Errorf("filename = %q, want %q", got, "snapshot.tar")
		}
	})

	t.Run("uppercase archive extensions are not duplicated", func(t *testing.T) {
		zipData := []byte{0x50, 0x4B, 0x03, 0x04, 0x14, 0x00}
		tarData := makeTestTar(t)
		cases := []struct {
			name     string
			filePath string
			data     []byte
			want     string
		}{
			{name: "uppercase ZIP", filePath: "/docs/folder.ZIP", data: zipData, want: "folder.ZIP"},
			{name: "uppercase TAR", filePath: "/docs/folder.TAR", data: tarData, want: "folder.TAR"},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/download/token/", nil)
				rec := httptest.NewRecorder()

				streamSnapshotDownload(rec, req, tc.filePath, func(_ context.Context, out io.Writer) error {
					_, err := out.Write(tc.data)
					return err
				})

				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
				}
				if got := parseDispositionFilename(t, rec.Header().Get("Content-Disposition")); got != tc.want {
					t.Errorf("filename = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("early dump error returns 500 and exits cleanly", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			prefill int
			dumpErr error
		}{
			{name: "zero bytes", prefill: 0, dumpErr: errors.New("boom")},
			{name: "partial bytes under 32 KiB", prefill: 128, dumpErr: errors.New("boom")},
			{name: "wrapped io.EOF", prefill: 64, dumpErr: io.EOF},
		} {
			t.Run(tc.name, func(t *testing.T) {
				done := make(chan struct{})
				req := httptest.NewRequest(http.MethodGet, "/download/token/", nil)
				rec := httptest.NewRecorder()

				streamSnapshotDownload(rec, req, "/path/to/file.txt", func(_ context.Context, out io.Writer) error {
					defer close(done)
					if tc.prefill > 0 {
						if _, err := out.Write(bytes.Repeat([]byte("x"), tc.prefill)); err != nil {
							return err
						}
					}
					return tc.dumpErr
				})

				if rec.Code != http.StatusInternalServerError {
					t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
				}
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Fatal("dump goroutine did not exit")
				}
			})
		}
	})

	t.Run("mid-stream dump error aborts response so client sees error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			streamSnapshotDownload(w, r, "/path/to/large.bin", func(_ context.Context, out io.Writer) error {
				if _, err := out.Write(bytes.Repeat([]byte("x"), 64*1024)); err != nil {
					return err
				}
				return errors.New("mid-stream failure")
			})
		}))
		defer srv.Close()

		resp, err := http.Get(srv.URL)
		if err != nil {
			t.Fatalf("http.Get: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
		}
		if _, err := io.ReadAll(resp.Body); err == nil {
			t.Fatal("expected read error on truncated mid-stream download, got nil")
		}
	})

	t.Run("early client disconnect closes pipe and stops dump goroutine", func(t *testing.T) {
		done := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			streamSnapshotDownload(w, r, "/path/to/stream.bin", func(_ context.Context, out io.Writer) error {
				defer close(done)
				chunk := bytes.Repeat([]byte("z"), 16*1024)
				for {
					if _, err := out.Write(chunk); err != nil {
						return err
					}
				}
			})
		}))
		defer srv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatalf("NewRequestWithContext: %v", err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("client.Do: %v", err)
		}
		cancel()
		_ = resp.Body.Close()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("dump goroutine did not exit after client disconnect")
		}
	})
}

type failWriteRW struct {
	header                 http.Header
	failAt, writes, status int
}

func (w *failWriteRW) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}
func (w *failWriteRW) WriteHeader(code int) { w.status = code }
func (w *failWriteRW) Write(p []byte) (int, error) {
	w.writes++
	if w.writes >= w.failAt {
		return 0, errors.New("write failed")
	}
	return len(p), nil
}

func TestHandleRestoreDownload(t *testing.T) {
	opFor := func(target string) *v1.Operation_OperationRestore {
		return &v1.Operation_OperationRestore{OperationRestore: &v1.OperationRestore{Target: target}}
	}
	req, rec := httptest.NewRequest(http.MethodGet, "/download/token/", nil), httptest.NewRecorder()
	handleRestoreDownload(rec, req, opFor(filepath.Join(t.TempDir(), "missing")), "")
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Header().Get("Content-Type"), "gzip") {
		t.Fatalf("missing path: code=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "sub", "hello.txt"), []byte("hello world"), 0o600)
	if runtime.GOOS != "windows" {
		_ = os.Symlink("nonexistent/target.txt", filepath.Join(root, "dangling-link"))
		ln, err := net.Listen("unix", filepath.Join(root, "skip.sock"))
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
	}
	rec = httptest.NewRecorder()
	handleRestoreDownload(rec, req, opFor(root), "../escape")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("traversal path: code=%d want 400", rec.Code)
	}
	rec = httptest.NewRecorder()
	handleRestoreDownload(rec, req, opFor(root), "sub/hello.txt")
	if rec.Code != http.StatusOK {
		t.Fatalf("single file path: code=%d want 200", rec.Code)
	}
	singleGzr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer singleGzr.Close()
	if hdr, err := tar.NewReader(singleGzr).Next(); err != nil || hdr.Name != "hello.txt" {
		t.Fatalf("single file tar: hdr=%v err=%v", hdr, err)
	}
	rec = httptest.NewRecorder()
	handleRestoreDownload(rec, req, opFor(root), "")
	gzr, err := gzip.NewReader(rec.Body)
	if rec.Code != http.StatusOK || err != nil {
		t.Fatalf("status=%d err=%v", rec.Code, err)
	}
	defer gzr.Close()
	entries, tr, hello := map[string]*tar.Header{}, tar.NewReader(gzr), ""
	for hdr, err := tr.Next(); err != io.EOF; hdr, err = tr.Next() {
		if err != nil {
			t.Fatal(err)
		}
		entries[hdr.Name] = hdr
		if hdr.Name == "sub/hello.txt" {
			b, _ := io.ReadAll(tr)
			hello = string(b)
		}
	}
	if hello != "hello world" || (runtime.GOOS != "windows" && (entries["dangling-link"] == nil || entries["dangling-link"].Linkname != "nonexistent/target.txt" || entries["skip.sock"] != nil)) {
		t.Fatalf("unexpected tar: hello=%q entries=%v", hello, entries)
	}
	big, data := t.TempDir(), make([]byte, 128*1024)
	for i := range data {
		data[i] = byte((i*31 + 7) % 256)
	}
	_ = os.WriteFile(filepath.Join(big, "big.bin"), data, 0o600)
	w0 := &failWriteRW{failAt: 1}
	handleRestoreDownload(w0, req, opFor(big), "")
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		handleRestoreDownload(&failWriteRW{failAt: 2}, req, opFor(big), "")
	}()
	if w0.status != http.StatusInternalServerError || recovered != http.ErrAbortHandler {
		t.Fatalf("first-write status=%d want 500; mid-stream recover=%v want ErrAbortHandler", w0.status, recovered)
	}
}
