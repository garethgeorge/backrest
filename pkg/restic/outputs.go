package restic

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

type Snapshot struct {
	Id              string          `json:"id"`
	Time            string          `json:"time"`
	Tree            string          `json:"tree"`
	Paths           []string        `json:"paths"`
	Hostname        string          `json:"hostname"`
	Username        string          `json:"username"`
	Tags            []string        `json:"tags"`
	Parent          string          `json:"parent"`
	SnapshotSummary SnapshotSummary `json:"summary"`
	unixTimeMs      int64           `json:"-"`
}

func (s *Snapshot) UnixTimeMs() int64 {
	if s.unixTimeMs != 0 {
		return s.unixTimeMs
	}
	t, err := time.Parse(time.RFC3339Nano, s.Time)
	if err != nil {
		t = time.Unix(0, 0)
	}
	s.unixTimeMs = t.UnixMilli()
	return s.unixTimeMs
}

type SnapshotSummary struct {
	BackupStart         string `json:"backup_start"`
	BackupEnd           string `json:"backup_end"`
	FilesNew            int64  `json:"files_new"`
	FilesChanged        int64  `json:"files_changed"`
	FilesUnmodified     int64  `json:"files_unmodified"`
	DirsNew             int64  `json:"dirs_new"`
	DirsChanged         int64  `json:"dirs_changed"`
	DirsUnmodified      int64  `json:"dirs_unmodified"`
	DataBlobs           int64  `json:"data_blobs"`
	TreeBlobs           int64  `json:"tree_blobs"`
	DataAdded           int64  `json:"data_added"`
	DataAddedPacked     int64  `json:"data_added_packed"`
	TotalFilesProcessed int64  `json:"total_files_processed"`
	TotalBytesProcessed int64  `json:"total_bytes_processed"`
	unixDurationMs      int64  `json:"-"`
}

// Duration returns the duration of the snapshot in milliseconds.
func (s *SnapshotSummary) DurationMs() int64 {
	if s.unixDurationMs != 0 {
		return s.unixDurationMs
	}
	start, err := time.Parse(time.RFC3339Nano, s.BackupStart)
	if err != nil {
		return 0
	}
	end, err := time.Parse(time.RFC3339Nano, s.BackupEnd)
	if err != nil {
		return 0
	}
	s.unixDurationMs = end.Sub(start).Milliseconds()
	return s.unixDurationMs
}

func (s *Snapshot) Validate() error {
	if err := ValidateSnapshotId(s.Id); err != nil {
		return fmt.Errorf("snapshot.id invalid: %v", err)
	}
	if s.Time == "" || s.UnixTimeMs() == 0 {
		return fmt.Errorf("snapshot.time invalid: %v", s.Time)
	}
	return nil
}

type BackupProgressEntry struct {
	// Common fields
	MessageType string `json:"message_type"` // "summary" or "status" or "error" or "verbose_status" or "exit_error"

	// Error fields
	Error  any    `json:"error"`
	During string `json:"during"`
	Item   string `json:"item"` // also present for verbose_status for some actions

	// Summary fields
	FilesNew            int64   `json:"files_new"`
	FilesChanged        int64   `json:"files_changed"`
	FilesUnmodified     int64   `json:"files_unmodified"`
	DirsNew             int64   `json:"dirs_new"`
	DirsChanged         int64   `json:"dirs_changed"`
	DirsUnmodified      int64   `json:"dirs_unmodified"`
	DataBlobs           int64   `json:"data_blobs"`
	TreeBlobs           int64   `json:"tree_blobs"`
	DataAdded           int64   `json:"data_added"`
	TotalFilesProcessed int64   `json:"total_files_processed"`
	TotalBytesProcessed int64   `json:"total_bytes_processed"`
	TotalDuration       float64 `json:"total_duration"`
	SnapshotId          string  `json:"snapshot_id"`

	// Status fields
	PercentDone  float64  `json:"percent_done"`
	TotalFiles   int64    `json:"total_files"`
	FilesDone    int64    `json:"files_done"`
	TotalBytes   int64    `json:"total_bytes"`
	BytesDone    int64    `json:"bytes_done"`
	CurrentFiles []string `json:"current_files"`

	// Verbose status fields
	Action string `json:"action"`

	// Exit error fields
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var validBackupMessageTypes = map[string]struct{}{
	"summary":        {},
	"status":         {},
	"verbose_status": {},
	"error":          {}, // Errors are not fatal, they are just logged.
}

func (b *BackupProgressEntry) Validate() error {
	if _, ok := validBackupMessageTypes[b.MessageType]; !ok {
		return fmt.Errorf("invalid message type: %v", b.MessageType)
	}

	if b.MessageType == "summary" && b.SnapshotId != "" {
		if err := ValidateSnapshotId(b.SnapshotId); err != nil {
			return err
		}
	}

	return nil
}

func exitErrorFromEntry(messageType string, code int, msg string) error {
	if messageType != "exit_error" {
		return nil
	}
	if msg == "" {
		msg = fmt.Sprintf("restic exited with code %d", code)
	}
	return &ErrorWithOutput{Err: errors.New(msg), Code: code}
}

func (b *BackupProgressEntry) IsFatalError() error {
	return exitErrorFromEntry(b.MessageType, b.Code, b.Message)
}

func (b *BackupProgressEntry) IsSummary() bool {
	return b.MessageType == "summary"
}

type RestoreProgressEntry struct {
	MessageType    string  `json:"message_type"` // "summary" or "status" or "verbose_status" or "error" or "exit_error"
	SecondsElapsed float64 `json:"seconds_elapsed"`
	TotalBytes     int64   `json:"total_bytes"`
	BytesRestored  int64   `json:"bytes_restored"`
	TotalFiles     int64   `json:"total_files"`
	FilesRestored  int64   `json:"files_restored"`
	PercentDone    float64 `json:"percent_done"`

	// Verbose status fields
	Action string `json:"action"`

	// Exit error fields
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var validRestoreMessageTypes = map[string]struct{}{
	"summary":        {},
	"status":         {},
	"verbose_status": {},
	"error":          {}, // Errors are not fatal, they are just logged.
}

func (e *RestoreProgressEntry) Validate() error {
	if _, ok := validRestoreMessageTypes[e.MessageType]; !ok {
		return fmt.Errorf("invalid message type: %v", e.MessageType)
	}
	return nil
}
func (e *RestoreProgressEntry) IsFatalError() error {
	return exitErrorFromEntry(e.MessageType, e.Code, e.Message)
}

func (r *RestoreProgressEntry) IsSummary() bool {
	return r.MessageType == "summary"
}

type ProgressEntryValidator interface {
	Validate() error
	IsFatalError() error
	IsSummary() bool
}

// MaxScannerBufferSize is the maximum line length supported when scanning CLI output.
const MaxScannerBufferSize = 10 * 1024 * 1024

// NewLineScanner returns a bufio.Scanner configured to split on lines with a
// maximum token size of MaxScannerBufferSize.
func NewLineScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, MaxScannerBufferSize)
	scanner.Split(bufio.ScanLines)
	return scanner
}

// processProgressOutput handles common JSON output processing logic with proper type safety
func processProgressOutput[T ProgressEntryValidator](
	output io.Reader,
	logger io.Writer,
	callback func(T)) (T, error) {

	scanner := NewLineScanner(output)

	nonJSONOutput := &ErrorMessageCollector{}
	var captureNonJSON io.Writer = nonJSONOutput
	if logger != nil {
		captureNonJSON = io.MultiWriter(nonJSONOutput, logger)
	}

	var summary T
	var gotSummary bool

	for scanner.Scan() {
		line := scanner.Bytes()
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			captureNonJSON.Write(line)
			captureNonJSON.Write([]byte("\n"))
			continue
		}

		var event T
		if err := json.Unmarshal(trimmed, &event); err != nil {
			captureNonJSON.Write(line)
			captureNonJSON.Write([]byte("\n"))
			continue
		}

		if err := event.IsFatalError(); err != nil {
			return summary, nonJSONOutput.AddOutputToError(err)
		}

		if err := event.Validate(); err != nil {
			captureNonJSON.Write(line)
			captureNonJSON.Write([]byte("\n"))
			continue
		}

		if event.IsSummary() {
			gotSummary = true
			summary = event
		}

		if callback != nil {
			callback(event)
		}
	}

	if err := scanner.Err(); err != nil {
		return summary, nonJSONOutput.AddOutputToError(err)
	}
	if !gotSummary {
		return summary, nonJSONOutput.AddOutputToError(errors.New("no summary event found"))
	}

	return summary, nil
}

type LsEntry struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Path  string `json:"path"`
	Uid   int64  `json:"uid"`
	Gid   int64  `json:"gid"`
	Size  int64  `json:"size"`
	Mode  int64  `json:"mode"`
	Mtime string `json:"mtime"`
	Atime string `json:"atime"`
	Ctime string `json:"ctime"`
}

func (e *LsEntry) ToProto() *v1.LsEntry {
	return &v1.LsEntry{
		Name:  e.Name,
		Type:  e.Type,
		Path:  e.Path,
		Uid:   int64(e.Uid),
		Gid:   int64(e.Gid),
		Size:  int64(e.Size),
		Mode:  int64(e.Mode),
		Mtime: e.Mtime,
		Atime: e.Atime,
		Ctime: e.Ctime,
	}
}

func readLs(output io.Reader) (*Snapshot, []*LsEntry, error) {
	scanner := NewLineScanner(output)

	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return nil, nil, fmt.Errorf("failed to read first line: %w", err)
		}
		return nil, nil, fmt.Errorf("failed to read first line, expected snapshot info")
	}

	var snapshot *Snapshot
	if err := json.Unmarshal(scanner.Bytes(), &snapshot); err != nil || snapshot == nil {
		if err == nil {
			err = errors.New("expected snapshot object, got null")
		}
		return nil, nil, fmt.Errorf("failed to parse JSON: %w", err)
	}

	var entries []*LsEntry
	for scanner.Scan() {
		var entry *LsEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil || entry == nil {
			if err == nil {
				err = errors.New("expected ls entry object, got null")
			}
			return nil, nil, fmt.Errorf("failed to parse JSON: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, fmt.Errorf("failed to read ls output: %w", err)
	}
	return snapshot, entries, nil
}

type ForgetResult struct {
	Keep   []Snapshot `json:"keep"`
	Remove []Snapshot `json:"remove"`
}

func (r *ForgetResult) Validate() error {
	for _, s := range r.Keep {
		if err := ValidateSnapshotId(s.Id); err != nil {
			return err
		}
	}
	for _, s := range r.Remove {
		if err := ValidateSnapshotId(s.Id); err != nil {
			return err
		}
	}
	return nil
}

func ValidateSnapshotId(id string) error {
	if len(id) != 64 {
		return fmt.Errorf("restic may be out of date (check with `restic self-upgrade`): snapshot ID must be 64 chars, got %v chars", len(id))
	}
	return nil
}

type RepoStats struct {
	TotalSize              int64   `json:"total_size"`
	TotalUncompressedSize  int64   `json:"total_uncompressed_size"`
	CompressionRatio       float64 `json:"compression_ratio"`
	CompressionProgress    float64 `json:"compression_progress"`
	CompressionSpaceSaving float64 `json:"compression_space_saving"`
	TotalBlobCount         int64   `json:"total_blob_count"`
	SnapshotsCount         int64   `json:"snapshots_count"`
}

type RepoConfig struct {
	Version           int    `json:"version"`
	Id                string `json:"id"`
	ChunkerPolynomial string `json:"chunker_polynomial"`
}

// ExitErrorMessage represents a restic JSON exit_error message emitted with --json.
type ExitErrorMessage struct {
	MessageType string `json:"message_type"`
	Code        int    `json:"code"`
	Message     string `json:"message"`
}

func stripFatalPrefix(s string) string {
	s = strings.TrimSpace(s)
	for {
		trimmed, ok := strings.CutPrefix(s, "Fatal:")
		if !ok {
			break
		}
		s = strings.TrimSpace(trimmed)
	}
	return s
}

// ParseErrorOutput parses CLI error output that may contain restic JSON
// exit_error lines mixed with non-JSON diagnostics (e.g. SSH host-key errors
// or backend warnings). It extracts any non-zero exit_error code, normalizes
// repeated leading "Fatal: " prefixes, preserves non-JSON lines in order, and
// joins deduplicated non-empty lines with "\n".
func ParseErrorOutput(raw string) (code int, message string) {
	var lines []string
	seen := make(map[string]struct{})
	addLine := func(s string) {
		cleaned := stripFatalPrefix(s)
		if cleaned == "" {
			return
		}
		if _, ok := seen[cleaned]; ok {
			return
		}
		seen[cleaned] = struct{}{}
		lines = append(lines, cleaned)
	}

	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "{") {
			var msg ExitErrorMessage
			if err := json.Unmarshal([]byte(trimmed), &msg); err == nil && msg.MessageType == "exit_error" {
				if msg.Code > 0 {
					code = msg.Code
				}
				if msg.Message != "" {
					addLine(msg.Message)
				}
				continue
			}
		}
		addLine(trimmed)
	}

	return code, strings.Join(lines, "\n")
}

func isResticInitJSONLine(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var header struct {
		MessageType string `json:"message_type"`
	}
	if err := json.Unmarshal([]byte(trimmed), &header); err != nil {
		return false
	}
	return header.MessageType == "initialized" || header.MessageType == "exit_error"
}

func extractNonJSONInitOutput(raw string) string {
	var lines []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || isResticInitJSONLine(trimmed) {
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}
