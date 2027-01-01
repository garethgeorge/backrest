package restic

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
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

func makeExitError(t *testing.T, code int) error {
	t.Helper()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/c", fmt.Sprintf("exit %d", code))
	} else {
		cmd = exec.Command("sh", "-c", fmt.Sprintf("exit %d", code))
	}
	err := cmd.Run()
	if err == nil {
		t.Fatalf("expected non-zero exit for code %d", code)
	}
	return err
}

func TestParseErrorOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		raw      string
		wantCode int
		wantMsg  string
	}{
		{
			name:     "json exit_error with single Fatal prefix",
			raw:      `{"message_type":"exit_error","code":12,"message":"Fatal: wrong password or no key found"}` + "\n",
			wantCode: 12,
			wantMsg:  "wrong password or no key found",
		},
		{
			name:     "json exit_error with double Fatal prefix",
			raw:      `{"message_type":"exit_error","code":1,"message":"Fatal: Fatal: create repository at /bad failed: mkdir /bad: permission denied"}` + "\n",
			wantCode: 1,
			wantMsg:  "create repository at /bad failed: mkdir /bad: permission denied",
		},
		{
			name: "mixed SSH non-JSON and exit_error JSON preserves order",
			raw: strings.Join([]string{
				"Host key verification failed.",
				`{"message_type":"exit_error","code":1,"message":"Fatal: unable to open repository at sftp:nas:/repo: unable to start the sftp session"}`,
			}, "\n"),
			wantCode: 1,
			wantMsg:  "Host key verification failed.\nunable to open repository at sftp:nas:/repo: unable to start the sftp session",
		},
		{
			name:     "plain text cat config Fatal error",
			raw:      "Fatal: wrong password or no key found\n",
			wantCode: 0,
			wantMsg:  "wrong password or no key found",
		},
		{
			name: "deduplicates repeated lines while preserving arrival order",
			raw: strings.Join([]string{
				"Warning: retrying request",
				"Fatal: wrong password or no key found",
				`{"message_type":"exit_error","code":12,"message":"Fatal: wrong password or no key found"}`,
				"Warning: retrying request",
			}, "\n"),
			wantCode: 12,
			wantMsg:  "Warning: retrying request\nwrong password or no key found",
		},
		{
			name:     "exit_error with empty message captures code without emitting raw JSON",
			raw:      `{"message_type":"exit_error","code":10,"message":""}` + "\n",
			wantCode: 10,
			wantMsg:  "",
		},
		{
			name:     "non-restic JSON line is preserved",
			raw:      `{"error":"access denied"}` + "\n",
			wantCode: 0,
			wantMsg:  `{"error":"access denied"}`,
		},
		{
			name:     "empty input",
			raw:      "  \n\t\n",
			wantCode: 0,
			wantMsg:  "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotCode, gotMsg := ParseErrorOutput(tc.raw)
			if gotCode != tc.wantCode {
				t.Errorf("ParseErrorOutput() code = %d, want %d", gotCode, tc.wantCode)
			}
			if gotMsg != tc.wantMsg {
				t.Errorf("ParseErrorOutput() message = %q, want %q", gotMsg, tc.wantMsg)
			}
		})
	}
}

type fakeCommandOutputError struct {
	err error
	out string
}

func (e *fakeCommandOutputError) Error() string         { return e.err.Error() }
func (e *fakeCommandOutputError) Unwrap() error         { return e.err }
func (e *fakeCommandOutputError) CommandOutput() string { return e.out }

func TestExtractErrorDetails(t *testing.T) {
	t.Parallel()

	t.Run("nil error", func(t *testing.T) {
		t.Parallel()
		code, msg := ExtractErrorDetails(nil)
		if code != 0 || msg != "" {
			t.Fatalf("ExtractErrorDetails(nil) = (%d, %q), want (0, \"\")", code, msg)
		}
	})

	t.Run("plain error without command output", func(t *testing.T) {
		t.Parallel()
		err := errors.New("repository not found at \"/srv/uninit\" (auto-initialize disabled)")
		code, msg := ExtractErrorDetails(err)
		if code != 0 || msg != err.Error() {
			t.Fatalf("ExtractErrorDetails() = (%d, %q), want (0, %q)", code, msg, err.Error())
		}
	})

	t.Run("plain text cat config exit 12", func(t *testing.T) {
		t.Parallel()
		exitErr := makeExitError(t, 12)
		err := fmt.Errorf("probe failed: %w", &ErrorWithOutput{
			Err:    exitErr,
			Output: "Fatal: wrong password or no key found\n",
		})
		code, msg := ExtractErrorDetails(err)
		if code != 12 || msg != "wrong password or no key found" {
			t.Fatalf("ExtractErrorDetails() = (%d, %q), want (12, %q)", code, msg, "wrong password or no key found")
		}
	})

	t.Run("prefers non-zero JSON exit_error code over process exit code", func(t *testing.T) {
		t.Parallel()
		exitErr := makeExitError(t, 1)
		err := &ErrorWithOutput{
			Err:    exitErr,
			Output: `{"message_type":"exit_error","code":10,"message":"Fatal: Fatal: repo missing"}` + "\n",
		}
		code, msg := ExtractErrorDetails(err)
		if code != 10 || msg != "repo missing" {
			t.Fatalf("ExtractErrorDetails() = (%d, %q), want (10, %q)", code, msg, "repo missing")
		}
	})

	t.Run("preserves structured Code on pre-parsed ErrorWithOutput", func(t *testing.T) {
		t.Parallel()
		exitErr := makeExitError(t, 1)
		err := &ErrorWithOutput{
			Err:    exitErr,
			Output: "repo missing",
			Code:   10,
		}
		code, msg := ExtractErrorDetails(err)
		if code != 10 || msg != "repo missing" {
			t.Fatalf("ExtractErrorDetails() = (%d, %q), want (10, %q)", code, msg, "repo missing")
		}
	})

	t.Run("falls back to err.Error when CommandOutput is empty", func(t *testing.T) {
		t.Parallel()
		exitErr := makeExitError(t, 3)
		err := &ErrorWithOutput{Err: exitErr, Output: ""}
		code, msg := ExtractErrorDetails(err)
		if code != 3 || msg != exitErr.Error() {
			t.Fatalf("ExtractErrorDetails() = (%d, %q), want (3, %q)", code, msg, exitErr.Error())
		}
	})

	t.Run("works with external engine CommandOutput interface", func(t *testing.T) {
		t.Parallel()
		exitErr := makeExitError(t, 1)
		err := fmt.Errorf("rustic failed: %w", &fakeCommandOutputError{
			err: exitErr,
			out: "error: wrong password\n",
		})
		code, msg := ExtractErrorDetails(err)
		if code != 1 || msg != "error: wrong password" {
			t.Fatalf("ExtractErrorDetails() = (%d, %q), want (1, %q)", code, msg, "error: wrong password")
		}
	})

	t.Run("signal-killed context-cancelled ExitError normalizes exit code -1 to 0", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("POSIX SIGKILL ExitCode == -1 test")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		err := exec.CommandContext(ctx, "sh", "-c", "sleep 30").Run()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("expected *exec.ExitError, got %T (%v)", err, err)
		}
		if exitErr.ExitCode() != -1 {
			t.Fatalf("expected signal-killed ExitCode() == -1, got %d", exitErr.ExitCode())
		}
		code, msg := ExtractErrorDetails(err)
		if code != 0 {
			t.Fatalf("ExtractErrorDetails() code = %d, want 0 for signal-killed process", code)
		}
		if msg == "" {
			t.Fatal("expected non-empty fallback message for signal-killed process")
		}
	})
}

func TestErrorMessageCollector_TruncatesWithoutShortWrite(t *testing.T) {
	t.Parallel()
	var c ErrorMessageCollector
	first := bytes.Repeat([]byte("a"), outputBufferLimit-10)
	if n, err := c.Write(first); err != nil || n != len(first) {
		t.Fatalf("first Write = (%d, %v)", n, err)
	}
	second := bytes.Repeat([]byte("b"), 25)
	if n, err := c.Write(second); err != nil || n != len(second) || c.Output.Len() != outputBufferLimit || c.DroppedBytes != 15 {
		t.Fatalf("second Write = (%d, %v) len=%d dropped=%d", n, err, c.Output.Len(), c.DroppedBytes)
	}
	var c2 ErrorMessageCollector
	var sink bytes.Buffer
	payload := bytes.Repeat([]byte("x"), outputBufferLimit*3+123)
	if n, err := io.Copy(io.MultiWriter(&c2, &sink), bytes.NewReader(payload)); err != nil || n != int64(len(payload)) || sink.Len() != len(payload) || c2.DroppedBytes != len(payload)-outputBufferLimit {
		t.Fatalf("io.Copy = (%d, %v) sink=%d dropped=%d", n, err, sink.Len(), c2.DroppedBytes)
	}
}

func TestErrorMessageCollector_ValidUTF8(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		output string
		want   string
	}{
		{
			name:   "character split by truncation",
			output: strings.Repeat("a", outputBufferLimit-1) + "拒否",
			want:   strings.Repeat("a", outputBufferLimit-1) + "\uFFFD\n... 5 bytes truncated ...",
		},
		{
			name:   "output in another encoding",
			output: "caf\xe9: permission denied",
			want:   "caf\uFFFD: permission denied",
		},
		{
			name:   "valid output is unchanged",
			output: "書類: アクセスが拒否されました。",
			want:   "書類: アクセスが拒否されました。",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var c ErrorMessageCollector
			if _, err := io.WriteString(&c, tc.output); err != nil {
				t.Fatalf("Write: %v", err)
			}
			var got *ErrorWithOutput
			if err := c.AddOutputToError(errors.New("exit status 1")); !errors.As(err, &got) {
				t.Fatalf("AddOutputToError() = %v, want *ErrorWithOutput", err)
			}
			if got.Output != tc.want {
				t.Errorf("Output = %q, want %q", got.Output, tc.want)
			}
		})
	}
}

func TestJSONNullAndExitErrorCode(t *testing.T) {
	t.Parallel()
	in := "null\n" + `{"message_type":"summary","files_new":1,"total_files_processed":1,"snapshot_id":"d4558b360cc1b7966e416e010382ab8feb49d14da7832266832d69a43af10147"}`
	if s, err := processProgressOutput[*BackupProgressEntry](strings.NewReader(in), nil, nil); err != nil || s == nil || s.FilesNew != 1 {
		t.Fatalf("null progress = (%+v, %v)", s, err)
	}
	snap := `{"id":"db155169d788e6e432e320aedbdff5a54cc439653093bb56944a67682528aa52","time":"2023-11-10T19:14:17.053824063-08:00"}`
	if _, _, e1 := readLs(strings.NewReader("null\n")); e1 == nil {
		t.Fatal("expected error for null snapshot")
	}
	if _, _, e2 := readLs(strings.NewReader(snap + "\nnull\n")); e2 == nil {
		t.Fatal("expected error for null ls entry")
	}
	_, bErr := processProgressOutput[*BackupProgressEntry](strings.NewReader("warn\n"+`{"message_type":"exit_error","code":12,"message":""}`+"\n"), nil, nil)
	if c, _ := ExtractErrorDetails(&ErrorWithOutput{Err: bErr, Code: 0}); c != 12 || !strings.Contains(bErr.Error(), "code 12") {
		t.Fatalf("backup exit_error code=%d err=%v", c, bErr)
	}
	_, rErr := processProgressOutput[*RestoreProgressEntry](strings.NewReader(`{"message_type":"exit_error","code":10,"message":"repo missing"}`+"\n"), nil, nil)
	if c, msg := ExtractErrorDetails(rErr); c != 10 || !strings.Contains(msg, "repo missing") {
		t.Fatalf("restore exit_error = (%d, %q)", c, msg)
	}
}
