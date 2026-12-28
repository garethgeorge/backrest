package restic

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestReadBackupProgressEntries(t *testing.T) {
	t.Parallel()
	testInput := `{"message_type":"status","percent_done":0,"total_files":1,"total_bytes":15}
	{"message_type":"summary","files_new":0,"files_changed":0,"files_unmodified":166,"dirs_new":0,"dirs_changed":0,"dirs_unmodified":128,"data_blobs":0,"tree_blobs":0,"data_added":0,"total_files_processed":166,"total_bytes_processed":16754463,"total_duration":0.235433378,"snapshot_id":"d4558b360cc1b7966e416e010382ab8feb49d14da7832266832d69a43af10147"}`

	b := bytes.NewBuffer([]byte(testInput))

	summary, err := processProgressOutput[*BackupProgressEntry](b, nil, func(event *BackupProgressEntry) {
		t.Logf("event: %v", event)
	})
	if err != nil {
		t.Fatalf("failed to read backup events: %v", err)
	}
	if summary == nil {
		t.Fatalf("wanted summary, got: nil")
	}
	if summary.TotalFilesProcessed != 166 {
		t.Errorf("wanted 166 files processed, got: %d", summary.TotalFilesProcessed)
	}
}

func TestReadVerboseBackupProgressEntries(t *testing.T) {
	t.Parallel()

	testInput := `{"message_type":"status","seconds_elapsed":8,"percent_done":0,"total_files":10,"files_done":1,"total_bytes":27557,"current_files":["/cur/file.txt"]}
{"message_type":"verbose_status","action":"modified","item":"/foo/bar.txt","duration":0.024449704,"data_size":0,"data_size_in_repo":0,"metadata_size":0,"metadata_size_in_repo":0,"total_files":0}
{"message_type":"exit_error","code":1,"message":"my sentinel error message"}`

	events := []BackupProgressEntry{}
	_, err := processProgressOutput[*BackupProgressEntry](bytes.NewBuffer([]byte(testInput)), nil, func(event *BackupProgressEntry) {
		events = append(events, *event)
	})
	if err == nil || !strings.Contains(err.Error(), "my sentinel error message") {
		t.Fatalf("wanted error containing 'my sentinel error message', got: %v", err)
	}
	// Assert that we get exactly the expected set of events.
	wantEvents := []BackupProgressEntry{
		{
			MessageType:  "status",
			PercentDone:  0,
			TotalFiles:   10,
			FilesDone:    1,
			TotalBytes:   27557,
			CurrentFiles: []string{"/cur/file.txt"},
		},
		{
			MessageType: "verbose_status",
			Action:      "modified",
			Item:        "/foo/bar.txt",
		},
	}

	if len(events) != len(wantEvents) {
		t.Fatalf("wanted %d events, got: %d", len(wantEvents), len(events))
	}

	for i, event := range events {
		if !reflect.DeepEqual(event, wantEvents[i]) {
			t.Errorf("event %d: wanted %v, got %v", i, wantEvents[i], event)
		}
	}
}

func TestReadLs(t *testing.T) {
	testInput := `{"time":"2023-11-10T19:14:17.053824063-08:00","tree":"3e2918b261948e69602ee9504b8f475bcc7cdc4dcec0b3f34ecdb014287d07b2","paths":["/backrest"],"hostname":"pop-os","username":"dontpanic","uid":1000,"gid":1000,"id":"db155169d788e6e432e320aedbdff5a54cc439653093bb56944a67682528aa52","short_id":"db155169","struct_type":"snapshot"}
{"name":".git","type":"dir","path":"/.git","uid":1000,"gid":1000,"mode":2147484157,"mtime":"2023-11-10T18:32:38.156599473-08:00","atime":"2023-11-10T18:32:38.156599473-08:00","ctime":"2023-11-10T18:32:38.156599473-08:00","struct_type":"node"}
{"name":".gitignore","type":"file","path":"/.gitignore","uid":1000,"gid":1000,"size":22,"mode":436,"mtime":"2023-11-10T00:41:26.611346634-08:00","atime":"2023-11-10T00:41:26.611346634-08:00","ctime":"2023-11-10T00:41:26.611346634-08:00","struct_type":"node"}
{"name":"README.md","type":"file","path":"/README.md","uid":1000,"gid":1000,"size":762,"mode":436,"mtime":"2023-11-10T00:59:06.842538768-08:00","atime":"2023-11-10T00:59:06.842538768-08:00","ctime":"2023-11-10T00:59:06.842538768-08:00","struct_type":"node"}`

	b := bytes.NewBuffer([]byte(testInput))

	snapshot, entries, err := readLs(b)
	if err != nil {
		t.Fatalf("failed to read ls output: %v", err)
	}
	if snapshot == nil {
		t.Fatalf("wanted snapshot, got: nil")
	}
	if len(entries) != 3 {
		t.Errorf("wanted 3 entries, got: %d", len(entries))
	}
}

func TestValidateSnapshotId(t *testing.T) {
	t.Parallel()
	if err := ValidateSnapshotId(strings.Repeat("0123456789abcdef", 4)); err != nil {
		t.Fatalf("valid lowercase hex failed: %v", err)
	}
	if err := ValidateSnapshotId(strings.Repeat("0123456789ABCDEF", 4)); err != nil {
		t.Fatalf("valid uppercase hex failed: %v", err)
	}
	for _, bad := range []string{
		"",
		"abc",
		"--password-command=" + strings.Repeat("a", 45),
		strings.Repeat("g", 64),
	} {
		if err := ValidateSnapshotId(bad); err == nil {
			t.Errorf("expected ValidateSnapshotId(%q) to fail", bad)
		}
	}
}

func TestCommandWithPositionalArgsAndSnapshotValidation(t *testing.T) {
	t.Parallel()
	r := NewRepo("restic", "/tmp/repo", WithFlags("--no-lock"))
	cmd := r.commandWithPositionalArgs(t.Context(), []string{"ls", "--json"}, []string{"deadbeef", "/"}, WithFlags("--quiet"))
	got := strings.Join(cmd.Args, " ")
	want := "restic ls --json --no-lock --quiet -- deadbeef /"
	if got != want {
		t.Fatalf("cmd.Args = %q, want %q", got, want)
	}
	if err := r.ForgetSnapshot(t.Context(), "--password-command=id"); err == nil {
		t.Fatal("expected ForgetSnapshot to reject flag-like snapshot ID")
	}
	if _, _, err := r.ListDirectory(t.Context(), "--password-command=id", "/"); err == nil {
		t.Fatal("expected ListDirectory to reject flag-like snapshot ID")
	}
	if err := r.Dump(t.Context(), "-x", "/file", &bytes.Buffer{}); err == nil {
		t.Fatal("expected Dump to reject flag-like snapshot ID")
	}
	if _, err := r.Restore(t.Context(), "-x", nil); err == nil {
		t.Fatal("expected Restore to reject flag-like snapshot ID")
	}
	if err := r.AddTags(t.Context(), []string{"-x"}, []string{"tag1"}); err == nil {
		t.Fatal("expected AddTags to reject flag-like snapshot ID")
	}
}

func TestReadLsLargeSnapshotLine(t *testing.T) {
	t.Parallel()

	// Build a snapshot line exceeding bufio.MaxScanTokenSize (64 KiB) with many paths (issue #1481).
	paths := make([]string, 0, 2000)
	for i := 0; i < 2000; i++ {
		paths = append(paths, fmt.Sprintf("/very/long/backup/source/directory/path/number/%06d", i))
	}
	snapJSON, err := json.Marshal(Snapshot{
		Id:       "db155169d788e6e432e320aedbdff5a54cc439653093bb56944a67682528aa52",
		Time:     "2023-11-10T19:14:17.053824063-08:00",
		Tree:     "3e2918b261948e69602ee9504b8f475bcc7cdc4dcec0b3f34ecdb014287d07b2",
		Paths:    paths,
		Hostname: "host",
		Username: "user",
	})
	if err != nil {
		t.Fatalf("failed to marshal snapshot: %v", err)
	}
	if len(snapJSON) <= bufio.MaxScanTokenSize {
		t.Fatalf("expected snapshot JSON > %d bytes, got %d", bufio.MaxScanTokenSize, len(snapJSON))
	}

	input := string(snapJSON) + "\n" + `{"name":"file.txt","type":"file","path":"/file.txt","uid":1000,"gid":1000,"size":42,"mode":420}`
	snapshot, entries, err := readLs(strings.NewReader(input))
	if err != nil {
		t.Fatalf("expected large snapshot line to succeed, got: %v", err)
	}
	if snapshot == nil || len(snapshot.Paths) != len(paths) {
		t.Fatalf("expected %d snapshot paths, got: %+v", len(paths), snapshot)
	}
	if len(entries) != 1 || entries[0].Name != "file.txt" {
		t.Fatalf("expected 1 entry 'file.txt', got: %+v", entries)
	}
}

func TestReadLsLargeEntryLine(t *testing.T) {
	t.Parallel()

	longName := strings.Repeat("a", bufio.MaxScanTokenSize+1024)
	entryJSON, err := json.Marshal(LsEntry{
		Name: longName,
		Type: "file",
		Path: "/" + longName,
		Size: 123,
	})
	if err != nil {
		t.Fatalf("failed to marshal entry: %v", err)
	}
	snapLine := `{"id":"db155169d788e6e432e320aedbdff5a54cc439653093bb56944a67682528aa52","time":"2023-11-10T19:14:17.053824063-08:00","paths":["/"]}`

	snapshot, entries, err := readLs(strings.NewReader(snapLine + "\n" + string(entryJSON)))
	if err != nil {
		t.Fatalf("expected large entry line to succeed, got: %v", err)
	}
	if snapshot == nil {
		t.Fatalf("expected snapshot, got nil")
	}
	if len(entries) != 1 || entries[0].Name != longName {
		t.Fatalf("expected 1 entry with long name, got %d entries", len(entries))
	}
}

func TestReadLsEmptyEOF(t *testing.T) {
	t.Parallel()

	_, _, err := readLs(strings.NewReader(""))
	if err == nil {
		t.Fatal("expected error for empty input, got nil")
	}
	if !strings.Contains(err.Error(), "failed to read first line, expected snapshot info") {
		t.Fatalf("expected EOF first-line error message, got: %v", err)
	}
	if errors.Is(err, bufio.ErrTooLong) {
		t.Fatalf("did not expect bufio.ErrTooLong for empty input, got: %v", err)
	}
}

func TestReadLsLineExceedsMaxBuffer(t *testing.T) {
	t.Parallel()

	oversized := strings.Repeat("x", MaxScannerBufferSize+1)

	t.Run("first line", func(t *testing.T) {
		t.Parallel()
		_, _, err := readLs(strings.NewReader(oversized))
		if !errors.Is(err, bufio.ErrTooLong) {
			t.Fatalf("expected bufio.ErrTooLong, got: %v", err)
		}
		if strings.Contains(err.Error(), "expected snapshot info") {
			t.Fatalf("error should not report misleading EOF message: %v", err)
		}
	})

	t.Run("entry line", func(t *testing.T) {
		t.Parallel()
		snapLine := `{"id":"db155169d788e6e432e320aedbdff5a54cc439653093bb56944a67682528aa52","time":"2023-11-10T19:14:17.053824063-08:00","paths":["/"]}`
		_, _, err := readLs(strings.NewReader(snapLine + "\n" + oversized))
		if !errors.Is(err, bufio.ErrTooLong) {
			t.Fatalf("expected bufio.ErrTooLong, got: %v", err)
		}
	})
}
