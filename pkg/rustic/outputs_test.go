package rustic

import (
	"bytes"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/garethgeorge/backrest/pkg/restic"
)

func TestBackupProgressParser(t *testing.T) {
	stdout := strings.Join([]string{
		`[WARN] failed to get system time zone`,
		`{"message_type":"status","seconds_elapsed":1,"percent_done":0.5,"total_bytes":100,"bytes_done":50,"error_count":0}`,
		`{"message_type":"summary","files_new":2,"files_changed":1,"files_unmodified":3,"dirs_new":1,"dirs_changed":0,"dirs_unmodified":1,"data_blobs":2,"tree_blobs":1,"data_added":512,"total_files_processed":6,"total_bytes_processed":100,"total_duration":1.2,"snapshot_id":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`,
	}, "\n")
	stderr := strings.Join([]string{
		`[INFO] starting backup`,
		`{"message_type":"error","error":{"message":"permission denied"},"during":"read","item":"/secret/file"}`,
		`{"message_type":"exit_error","code":3,"message":"Warning: at least one source file could not be read"}`,
	}, "\n")

	var events []*restic.BackupProgressEntry
	var logs bytes.Buffer
	p := newBackupProgressParser(&logs, func(e *restic.BackupProgressEntry) {
		copied := *e
		events = append(events, &copied)
	})
	if err := p.scanStream(strings.NewReader(stdout)); err != nil {
		t.Fatalf("scan stdout: %v", err)
	}
	if err := p.scanStream(strings.NewReader(stderr)); err != nil {
		t.Fatalf("scan stderr: %v", err)
	}

	if p.fatalErr != nil {
		t.Fatalf("expected exit_error code 3 not to set fatalErr, got %v", p.fatalErr)
	}
	if !p.gotSummary || p.summary == nil || p.summary.SnapshotId == "" {
		t.Fatalf("expected summary event, got %#v", p.summary)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 events (status, summary, error), got %d", len(events))
	}

	// Verify string error coercion or map error conversion works with protoutil.
	var errEntry *restic.BackupProgressEntry
	for _, ev := range events {
		if ev.MessageType == "error" {
			errEntry = ev
		}
	}
	if errEntry == nil {
		t.Fatalf("expected error event")
	}
	protoErr, err := protoutil.BackupProgressEntryToBackupError(errEntry)
	if err != nil {
		t.Fatalf("BackupProgressEntryToBackupError: %v", err)
	}
	if protoErr.Message != "permission denied" || protoErr.Item != "/secret/file" {
		t.Fatalf("unexpected protoErr: %+v", protoErr)
	}
}

func TestBackupProgressParser_DryRunMixedAndStringError(t *testing.T) {
	stdout := strings.Join([]string{
		`DEBUG non-json log line`,
		`{"message_type":"status","seconds_elapsed":0,"percent_done":1.0,"total_bytes":10,"bytes_done":10}`,
		`{"message_type":"summary","files_new":1,"total_files_processed":1,"total_bytes_processed":10}`,
	}, "\n")
	stderr := `{"message_type":"error","error":"io error","during":"archival","item":"/tmp/x"}` + "\n"

	p := newBackupProgressParser(nil, nil)
	if err := p.scanStream(strings.NewReader(stdout)); err != nil {
		t.Fatal(err)
	}
	if err := p.scanStream(strings.NewReader(stderr)); err != nil {
		t.Fatal(err)
	}
	if !p.gotSummary || p.summary == nil || p.summary.SnapshotId != "" {
		t.Fatalf("expected dry-run summary without snapshot_id, got %+v", p.summary)
	}
}

func TestBackupProgressParser_FractionalSeconds(t *testing.T) {
	stdout := strings.Join([]string{
		`{"message_type":"status","seconds_elapsed":1.5,"seconds_remaining":12.4,"percent_done":0.5,"total_bytes":100,"bytes_done":50,"error_count":0}`,
		`{"message_type":"summary","files_new":1,"total_files_processed":1,"total_bytes_processed":100}`,
	}, "\n")

	var events []*restic.BackupProgressEntry
	var logs bytes.Buffer
	p := newBackupProgressParser(&logs, func(e *restic.BackupProgressEntry) {
		copied := *e
		events = append(events, &copied)
	})
	if err := p.scanStream(strings.NewReader(stdout)); err != nil {
		t.Fatalf("scan stdout: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events (status, summary), got %d (nonJSON=%q)", len(events), p.nonJSON.Output.String())
	}
	if events[0].MessageType != "status" || events[0].SecondsElapsed != 1.5 || events[0].SecondsRemaining != 12.4 {
		t.Fatalf("unexpected status event: %+v", events[0])
	}
	if events[0].BytesDone != 50 || events[0].TotalBytes != 100 {
		t.Fatalf("expected byte progress preserved, got %+v", events[0])
	}
}

func TestRestoreProgressParser(t *testing.T) {
	stdout := strings.Join([]string{
		`Files:  4 to restore, 0 unchanged, 0 verified, 0 to modify, 0 additional`,
		`Dirs:   1 to restore, 0 to modify, 0 additional`,
		`{"message_type":"status","seconds_elapsed":1.5,"percent_done":0.5,"total_bytes":200,"bytes_done":100,"error_count":0}`,
		`{"message_type":"status","seconds_elapsed":2.5,"percent_done":1.0,"total_bytes":200,"bytes_done":200,"error_count":0}`,
		`restore done.`,
	}, "\n")

	var events []*restic.RestoreProgressEntry
	p := newRestoreProgressParser(nil, func(e *restic.RestoreProgressEntry) {
		copied := *e
		events = append(events, &copied)
	})
	if err := p.scanStream(strings.NewReader(stdout)); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 status events, got %d", len(events))
	}
	if events[0].TotalFiles != 4 || events[0].BytesRestored != 100 || events[0].TotalBytes != 200 {
		t.Fatalf("unexpected first status event: %+v", events[0])
	}

	summary := p.synthesizedSummary(3 * time.Second)
	if summary.MessageType != "summary" || summary.TotalFiles != 4 || summary.FilesRestored != 4 || summary.BytesRestored != 200 || summary.TotalBytes != 200 {
		t.Fatalf("unexpected synthesized summary: %+v", summary)
	}
}

func TestParseForgetOutput(t *testing.T) {
	id1 := strings.Repeat("a", 64)
	id2 := strings.Repeat("b", 64)
	id3 := strings.Repeat("c", 64)

	emptyRes, err := parseForgetOutput([]byte(`[]`))
	if err != nil {
		t.Fatalf("empty forget output failed: %v", err)
	}
	if len(emptyRes.Keep) != 0 || len(emptyRes.Remove) != 0 {
		t.Fatalf("expected empty Keep/Remove, got %+v", emptyRes)
	}

	payload := `[
		{"group_key": {"hostname": "h1"}, "items": [
			{"snapshot": {"id": "` + id1 + `", "time": "2026-01-01T00:00:00Z"}, "keep": true, "reasons": ["last"]},
			{"snapshot": {"id": "` + id2 + `", "time": "2025-12-31T00:00:00Z"}, "keep": false, "reasons": []}
		]},
		{"group_key": {"hostname": "h2"}, "items": [
			{"snapshot": {"id": "` + id3 + `", "time": "2026-01-01T00:00:00Z"}, "keep": true, "reasons": ["last"]}
		]}
	]`
	res, err := parseForgetOutput([]byte(payload))
	if err != nil {
		t.Fatalf("parseForgetOutput failed: %v", err)
	}
	if len(res.Keep) != 2 || len(res.Remove) != 1 || res.Remove[0].Id != id2 {
		t.Fatalf("unexpected forget result: %+v", res)
	}
}

func TestParseLsOutput(t *testing.T) {
	raw := `[{"path":"a.txt","type":"file","mode":420,"size":12,"uid":1000,"gid":100},{"path":"sub","type":"dir","mode":2147484141,"uid":1000,"gid":100}]`

	entriesRoot, err := parseLsOutput([]byte(raw), "/")
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesRoot) != 2 || entriesRoot[0].Path != "/a.txt" || entriesRoot[0].Name != "a.txt" || entriesRoot[1].Path != "/sub" || entriesRoot[1].Type != "dir" {
		t.Fatalf("unexpected root ls entries: %+v", entriesRoot)
	}

	entriesNested, err := parseLsOutput([]byte(raw), "/tmp/src")
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesNested) != 2 || entriesNested[0].Path != "/tmp/src/a.txt" || entriesNested[0].Name != "a.txt" || entriesNested[1].Path != "/tmp/src/sub" {
		t.Fatalf("unexpected nested ls entries: %+v", entriesNested)
	}

	entriesWindows, err := parseLsOutput([]byte(raw), `C:\Users\alice\docs`)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesWindows) != 2 || entriesWindows[0].Path != "/C/Users/alice/docs/a.txt" || entriesWindows[0].Name != "a.txt" || entriesWindows[1].Path != "/C/Users/alice/docs/sub" {
		t.Fatalf("unexpected windows ls entries: %+v", entriesWindows)
	}
}

func TestParseRepoInfoOutput(t *testing.T) {
	raw := `{
		"files": {
			"repo": [
				{"tpe": "key", "count": 1, "size": 300},
				{"tpe": "snapshot", "count": 3, "size": 1500},
				{"tpe": "pack", "count": 2, "size": 4200}
			]
		},
		"index": {
			"blobs": [
				{"blob_type": "tree", "count": 4, "size": 1000, "data_size": 2000},
				{"blob_type": "data", "count": 6, "size": 3000, "data_size": 6000}
			],
			"blobs_delete": [
				{"blob_type": "data", "count": 0, "size": 0, "data_size": 0}
			]
		}
	}`
	stats, err := parseRepoInfoOutput([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if stats.TotalSize != 6000 || stats.SnapshotsCount != 3 || stats.TotalBlobCount != 10 || stats.TotalUncompressedSize != 8000 {
		t.Fatalf("unexpected RepoStats: %+v", stats)
	}
	if math.Abs(stats.CompressionRatio-2.0) > 1e-6 || math.Abs(stats.CompressionSpaceSaving-50.0) > 1e-6 {
		t.Fatalf("unexpected compression stats: %+v", stats)
	}
}

func TestErrorMessageCollector_TruncatesWithoutShortWrite(t *testing.T) {
	var c errorMessageCollector

	first := bytes.Repeat([]byte("a"), outputBufferLimit-10)
	n, err := c.Write(first)
	if err != nil || n != len(first) {
		t.Fatalf("first Write() = (%d, %v), want (%d, nil)", n, err, len(first))
	}

	// Straddle outputBufferLimit: must capture remaining 10 bytes and report full len written.
	second := bytes.Repeat([]byte("b"), 25)
	n, err = c.Write(second)
	if err != nil || n != len(second) {
		t.Fatalf("second Write() = (%d, %v), want (%d, nil)", n, err, len(second))
	}
	if c.Output.Len() != outputBufferLimit {
		t.Fatalf("Output.Len() = %d, want %d", c.Output.Len(), outputBufferLimit)
	}
	if c.DroppedBytes != 15 {
		t.Fatalf("DroppedBytes = %d, want 15", c.DroppedBytes)
	}

	// Simulate MultiWriter + io.Copy piping >3x outputBufferLimit (as exec.Cmd stderr does).
	var c2 errorMessageCollector
	var sink bytes.Buffer
	payload := bytes.Repeat([]byte("x"), outputBufferLimit*3+123)
	written, err := io.Copy(io.MultiWriter(&c2, &sink), bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("io.Copy(MultiWriter) failed (short write regression?): %v", err)
	}
	if written != int64(len(payload)) || sink.Len() != len(payload) {
		t.Fatalf("io.Copy copied %d (sink=%d), want %d", written, sink.Len(), len(payload))
	}
	if c2.Output.Len() != outputBufferLimit || c2.DroppedBytes != len(payload)-outputBufferLimit {
		t.Fatalf("unexpected truncated stats: len=%d dropped=%d", c2.Output.Len(), c2.DroppedBytes)
	}
}
