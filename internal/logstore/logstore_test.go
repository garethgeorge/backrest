package logstore

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3/vfs"
)

func TestReadWrite(t *testing.T) {
	t.Parallel()

	ls, err := NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("new log writer failed: %v", err)
	}
	defer ls.Close()

	w, err := ls.Create("test", 0, 0)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	if _, err := w.Write([]byte("hello, world")); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	// assert that the file is on disk at this point
	entries := getInprogressEntries(t, ls)
	if len(entries) != 1 {
		t.Fatalf("unexpected number of inprogress entries: %d", len(entries))
	}

	if err := w.Close(); err != nil {
		t.Fatalf("close writer failed: %v", err)
	}

	r, err := ls.Open("test")
	if err != nil {
		t.Fatalf("open failed: %v", err)
	}

	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if string(data) != "hello, world" {
		t.Fatalf("unexpected content: %s", data)
	}

	entries = getInprogressEntries(t, ls)
	if len(entries) != 0 {
		t.Fatalf("unexpected number of inprogress entries: %d", len(entries))
	}
}

func TestHugeReadWrite(t *testing.T) {
	t.Parallel()

	ls, err := NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("new log writer failed: %v", err)
	}
	defer ls.Close()

	w, err := ls.Create("test", 0, 0)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}

	data := bytes.Repeat([]byte("hello, world\n"), 1<<15)
	if _, err := w.Write(data); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close writer failed: %v", err)
	}

	r, err := ls.Open("test")
	if err != nil {
		t.Fatalf("open failed: %v", err)
	}

	readData := bytes.NewBuffer(nil)
	if _, err := io.Copy(readData, r); err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if !bytes.Equal(readData.Bytes(), data) {
		t.Fatalf("unexpected content")
	}

	if err := r.Close(); err != nil {
		t.Fatalf("close reader failed: %v", err)
	}
}

func TestReadWhileWrite(t *testing.T) {
	t.Parallel()

	ls, err := NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("new log writer failed: %v", err)
	}
	defer ls.Close()

	w, err := ls.Create("test", 0, 0)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	r, err := ls.Open("test")
	if err != nil {
		t.Fatalf("open failed: %v", err)
	}
	data := bytes.NewBuffer(nil)
	wantData := bytes.NewBuffer(nil)

	var wg sync.WaitGroup
	var readn int64
	var readerr error
	wg.Add(1)
	go func() {
		defer r.Close()
		readn, readerr = io.Copy(data, r)
		wg.Done()
	}()

	for i := 0; i < 100; i++ {
		str := fmt.Sprintf("hello, world %d\n", i)
		wantData.WriteString(str)

		if _, err := w.Write([]byte(str)); err != nil {
			t.Fatalf("write failed: %v", err)
		}

		if i%2 == 0 {
			time.Sleep(2 * time.Millisecond)
		}
	}

	fmt.Printf("trying to close writer from test...")
	if err := w.Close(); err != nil {
		t.Fatalf("close writer failed: %v", err)
	}

	wg.Wait()

	// check that the asynchronous read completed successfully
	if readerr != nil {
		t.Fatalf("read failed: %v", readerr)
	}
	if readn == 0 || readn != int64(wantData.Len()) {
		t.Fatalf("unexpected read length: %d", readn)
	}
	if !bytes.Equal(data.Bytes(), wantData.Bytes()) {
		t.Fatalf("unexpected content: %s", data.Bytes())
	}

	// check that the finalized data matches expectations
	var finalizedData bytes.Buffer
	r2, err := ls.Open("test")
	if err != nil {
		t.Fatalf("open failed: %v", err)
	}
	if _, err := io.Copy(&finalizedData, r2); err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if !bytes.Equal(finalizedData.Bytes(), wantData.Bytes()) {
		t.Fatalf("unexpected content: %s", finalizedData.Bytes())
	}

	if err := r2.Close(); err != nil {
		t.Fatalf("close reader failed: %v", err)
	}
}

func TestCreateMany(t *testing.T) {
	t.Parallel()

	ls, err := NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("new log writer failed: %v", err)
	}
	defer ls.Close()

	const n = 10
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("test%d", i)
		w, err := ls.Create(name, 0, 0)
		if err != nil {
			t.Fatalf("create %q failed: %v", name, err)
		}
		if _, err := w.Write([]byte(fmt.Sprintf("hello, world %d", i))); err != nil {
			t.Fatalf("write failed: %v", err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("close writer failed: %v", err)
		}
	}

	entries := getInprogressEntries(t, ls)
	if len(entries) != 0 {
		t.Fatalf("unexpected number of inprogress entries: %d", len(entries))
	}

	for i := 0; i < n; i++ {
		name := fmt.Sprintf("test%d", i)
		r, err := ls.Open(name)
		if err != nil {
			t.Fatalf("open %q failed: %v", name, err)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("read failed: %v", err)
		}
		if string(data) != fmt.Sprintf("hello, world %d", i) {
			t.Fatalf("unexpected content: %s", data)
		}
		if err := r.Close(); err != nil {
			t.Fatalf("close reader failed: %v", err)
		}
	}
}

func TestReopenStore(t *testing.T) {
	d := t.TempDir()
	{
		ls, err := NewLogStore(d)
		if err != nil {
			t.Fatalf("new log writer failed: %v", err)
		}

		w, err := ls.Create("test", 0, 0)
		if err != nil {
			t.Fatalf("create failed: %v", err)
		}

		if _, err := w.Write([]byte("hello, world")); err != nil {
			t.Fatalf("write failed: %v", err)
		}

		if err := w.Close(); err != nil {
			t.Fatalf("close writer failed: %v", err)
		}

		// confirm that the file is on disk
		r, err := ls.Open("test")
		if err != nil {
			t.Fatalf("open first store failed: %v", err)
		}
		r.Close()

		if err := ls.Close(); err != nil {
			t.Fatalf("close log store failed: %v", err)
		}

	}

	{
		ls, err := NewLogStore(d)
		if err != nil {
			t.Fatalf("new log writer failed: %v", err)
		}

		r, err := ls.Open("test")
		if err != nil {
			t.Fatalf("open failed: %v", err)
		}

		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("read failed: %v", err)
		}
		if string(data) != "hello, world" {
			t.Fatalf("unexpected content: %s", data)
		}
		if err := r.Close(); err != nil {
			t.Fatalf("close reader failed: %v", err)
		}

		if err := ls.Close(); err != nil {
			t.Fatalf("close log store failed: %v", err)
		}
	}
}

func TestFindLogsWithParent(t *testing.T) {
	t.Parallel()

	ls, err := NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("new log store failed: %v", err)
	}
	defer ls.Close()

	// Setup: Create logs with different parent operation IDs
	type logEntry struct {
		id       string
		parentID int64
		content  string
	}

	logs := []logEntry{
		{"log1", 100, "content for log1"},
		{"log2", 100, "content for log2"},
		{"log3", 100, "content for log3"},
		{"log4", 200, "content for log4"},
		{"log5", 200, "content for log5"},
		{"log6", 0, "content for log6"},
		{"log7", 300, "content for log7"},
	}

	// Create all the logs
	for _, entry := range logs {
		w, err := ls.Create(entry.id, entry.parentID, 0)
		if err != nil {
			t.Fatalf("create log %q failed: %v", entry.id, err)
		}
		if _, err := w.Write([]byte(entry.content)); err != nil {
			t.Fatalf("write to log %q failed: %v", entry.id, err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("close log %q failed: %v", entry.id, err)
		}
	}

	// Test cases
	tests := []struct {
		name         string
		parentOpID   int64
		expectedLogs []string
	}{
		{
			name:         "find logs for parent 100",
			parentOpID:   100,
			expectedLogs: []string{"log1", "log2", "log3"},
		},
		{
			name:         "find logs for parent 200",
			parentOpID:   200,
			expectedLogs: []string{"log4", "log5"},
		},
		{
			name:         "find logs for parent 0",
			parentOpID:   0,
			expectedLogs: []string{"log6"},
		},
		{
			name:         "find logs for parent 300",
			parentOpID:   300,
			expectedLogs: []string{"log7"},
		},
		{
			name:         "find logs for non-existent parent",
			parentOpID:   999,
			expectedLogs: []string{},
		},
		{
			name:         "find logs for negative parent ID",
			parentOpID:   -1,
			expectedLogs: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			foundLogs, err := ls.FindLogsWithParent(tt.parentOpID)
			if err != nil {
				t.Fatalf("FindLogsWithParent failed: %v", err)
			}

			if len(foundLogs) != len(tt.expectedLogs) {
				t.Fatalf("expected %d logs for parent %d, got %d", len(tt.expectedLogs), tt.parentOpID, len(foundLogs))
			}

			// Sort both slices for comparison
			slices.Sort(foundLogs)
			expectedSorted := make([]string, len(tt.expectedLogs))
			copy(expectedSorted, tt.expectedLogs)
			slices.Sort(expectedSorted)

			if !slices.Equal(foundLogs, expectedSorted) {
				t.Fatalf("expected logs %v for parent %d, got %v", expectedSorted, tt.parentOpID, foundLogs)
			}
		})
	}
}

func getInprogressEntries(t *testing.T, ls *LogStore) []os.DirEntry {
	entries, err := os.ReadDir(ls.inprogressDir)
	if err != nil {
		t.Fatalf("read dir failed: %v", err)
	}

	entries = slices.DeleteFunc(entries, func(e os.DirEntry) bool { return e.IsDir() })
	return entries
}

func TestConcurrentWriterAndCloseEdgeCases(t *testing.T) {
	t.Parallel()
	ls, err := NewLogStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 15 {
				id := fmt.Sprintf("g%d-%d", g, i)
				w, err := ls.Create(id, int64(g+1), 0)
				if err != nil {
					t.Errorf("Create: %v", err)
					return
				}
				r, err := ls.Open(id)
				if err != nil {
					t.Errorf("Open: %v", err)
					return
				}
				_, _ = w.Write([]byte("payload"))
				if err := w.Close(); err != nil {
					t.Errorf("w.Close: %v", err)
				}
				_, _ = io.ReadAll(r)
				_ = r.Close()
			}
		})
	}
	wg.Wait()
	w, err := ls.Create("dup", 42, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ls.Create("dup", 42, 0); err == nil || len(getInprogressEntries(t, ls)) != 1 {
		t.Fatalf("dup Create leaked temp file: err=%v", err)
	}
	r, err := ls.Open("dup")
	if err != nil {
		t.Fatal(err)
	}
	if r.Close() != nil || r.Close() != nil {
		t.Fatal("reader Close not idempotent")
	}
	if n, err := r.Read(make([]byte, 8)); n != 0 || err != io.EOF {
		t.Fatalf("Read after Close = (%d, %v)", n, err)
	}
	if err := ls.DeleteWithParent(42); err != nil || w.Close() == nil || w.Close() != nil {
		t.Fatal("expected delete, finalize error, then idempotent Close")
	}
	if len(ls.refcount) != 0 || len(ls.subscribers) != 0 || len(getInprogressEntries(t, ls)) != 0 {
		t.Fatalf("leaked: ref=%d sub=%d files=%d", len(ls.refcount), len(ls.subscribers), len(getInprogressEntries(t, ls)))
	}
	fw, _ := ls.Create("fin", 0, 0)
	_, _ = fw.Write([]byte("hello"))
	_ = fw.Close()
	fr, _ := ls.Open("fin")
	wg.Go(func() { _ = fr.Close() })
	_, _ = io.ReadAll(fr)
	wg.Wait()
}

func TestLogStorePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permissions")
	}
	dir := filepath.Join(t.TempDir(), "tasklogs")
	ls, err := NewLogStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	w, err := ls.Create("perm-log", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	wantModes := map[string]os.FileMode{
		dir:                              0o700,
		ls.inprogressDir:                 0o700,
		filepath.Join(dir, "logs.sqlite"): 0o600,
	}
	if vfs.SupportsSharedMemory {
		wantModes[filepath.Join(dir, "logs.sqlite-wal")] = 0o600
		wantModes[filepath.Join(dir, "logs.sqlite-shm")] = 0o600
	}
	for p, want := range wantModes {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s mode = %v, err=%v, want %o", p, info, err, want)
		}
	}
	entries := getInprogressEntries(t, ls)
	if len(entries) != 1 {
		t.Fatalf("expected 1 inprogress file, got %d", len(entries))
	}
	if info, err := entries[0].Info(); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("inprogress log mode = %v, err=%v, want 600", info, err)
	}
}
