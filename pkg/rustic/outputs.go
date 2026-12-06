package rustic

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/garethgeorge/backrest/pkg/restic"
)

type rusticBackupJSONLine struct {
	restic.BackupProgressEntry
	Code int `json:"code"`
}

// backupProgressParser consumes stdout and stderr streams from
// `rustic backup --json-progress` and forwards status, error, and summary events.
type backupProgressParser struct {
	mu       sync.Mutex
	logger   io.Writer
	callback func(*restic.BackupProgressEntry)

	nonJSON    errorMessageCollector
	summary    *restic.BackupProgressEntry
	gotSummary bool
	fatalErr   error
}

func newBackupProgressParser(logger io.Writer, callback func(*restic.BackupProgressEntry)) *backupProgressParser {
	return &backupProgressParser{
		logger:   logger,
		callback: callback,
	}
}

func (p *backupProgressParser) scanStream(r io.Reader) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		p.processLine(line)
	}
	return scanner.Err()
}

func (p *backupProgressParser) processLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		p.recordNonJSON(line)
		return
	}

	var parsed rusticBackupJSONLine
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		p.recordNonJSON(line)
		return
	}

	switch parsed.MessageType {
	case "exit_error":
		// Exit code 3 indicates a partial backup (some source files unreadable);
		// rustic still emits a summary on stdout and Backup() maps exit code 3
		// to restic.ErrPartialBackup. Do not treat code 3 here as fatal.
		if parsed.Code == 3 {
			return
		}
		msg := parsed.Message
		if msg == "" {
			msg = fmt.Sprintf("rustic exited with code %d", parsed.Code)
		}
		p.mu.Lock()
		if p.fatalErr == nil {
			p.fatalErr = errors.New(msg)
		}
		p.mu.Unlock()
		return
	case "status", "summary", "verbose_status", "error":
		entry := parsed.BackupProgressEntry
		if entry.MessageType == "error" {
			// Ensure Error is a map with "message" so protoutil.BackupProgressEntryToBackupError works cleanly.
			if s, ok := entry.Error.(string); ok {
				entry.Error = map[string]any{"message": s}
			}
		}
		if err := entry.Validate(); err != nil {
			p.recordNonJSON(line)
			return
		}
		p.mu.Lock()
		if entry.MessageType == "summary" {
			copied := entry
			p.summary = &copied
			p.gotSummary = true
		}
		cb := p.callback
		p.mu.Unlock()
		if cb != nil {
			cb(&entry)
		}
	default:
		p.recordNonJSON(line)
	}
}

func (p *backupProgressParser) recordNonJSON(line []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = p.nonJSON.Write(line)
	_, _ = p.nonJSON.Write([]byte("\n"))
	if p.logger != nil {
		_, _ = p.logger.Write(line)
		_, _ = p.logger.Write([]byte("\n"))
	}
}

type rusticRestoreStatus struct {
	MessageType      string  `json:"message_type"`
	SecondsElapsed   float64 `json:"seconds_elapsed"`
	SecondsRemaining float64 `json:"seconds_remaining"`
	PercentDone      float64 `json:"percent_done"`
	TotalBytes       int64   `json:"total_bytes"`
	BytesDone        int64   `json:"bytes_done"`
	BytesRestored    int64   `json:"bytes_restored"`
	Code             int     `json:"code"`
	Message          string  `json:"message"`
}

var restoreFilesRe = regexp.MustCompile(`^Files:\s+(\d+)\s+to restore`)

// restoreProgressParser consumes stdout/stderr from `rustic restore --json-progress`
// and synthesizes a final summary entry because rustic omits one.
type restoreProgressParser struct {
	mu       sync.Mutex
	logger   io.Writer
	callback func(*restic.RestoreProgressEntry)

	nonJSON           errorMessageCollector
	totalFiles        int64
	totalBytes        int64
	bytesRestored     int64
	lastSecondsElapse float64
	explicitSummary   *restic.RestoreProgressEntry
	fatalErr          error
}

func newRestoreProgressParser(logger io.Writer, callback func(*restic.RestoreProgressEntry)) *restoreProgressParser {
	return &restoreProgressParser{
		logger:   logger,
		callback: callback,
	}
}

func (p *restoreProgressParser) scanStream(r io.Reader) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	for scanner.Scan() {
		p.processLine(scanner.Bytes())
	}
	return scanner.Err()
}

func (p *restoreProgressParser) processLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}

	if m := restoreFilesRe.FindSubmatch(trimmed); len(m) == 2 {
		if n, err := strconv.ParseInt(string(m[1]), 10, 64); err == nil {
			p.mu.Lock()
			p.totalFiles = n
			p.mu.Unlock()
		}
		p.recordNonJSON(line)
		return
	}

	if trimmed[0] != '{' {
		p.recordNonJSON(line)
		return
	}

	var parsed rusticRestoreStatus
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		p.recordNonJSON(line)
		return
	}

	switch parsed.MessageType {
	case "exit_error":
		msg := parsed.Message
		if msg == "" {
			msg = fmt.Sprintf("rustic restore exited with code %d", parsed.Code)
		}
		p.mu.Lock()
		if p.fatalErr == nil {
			p.fatalErr = errors.New(msg)
		}
		p.mu.Unlock()
	case "status", "summary", "verbose_status", "error":
		restored := parsed.BytesDone
		if restored == 0 && parsed.BytesRestored > 0 {
			restored = parsed.BytesRestored
		}

		p.mu.Lock()
		if parsed.TotalBytes > p.totalBytes {
			p.totalBytes = parsed.TotalBytes
		}
		if restored > p.bytesRestored {
			p.bytesRestored = restored
		}
		if parsed.SecondsElapsed > p.lastSecondsElapse {
			p.lastSecondsElapse = parsed.SecondsElapsed
		}
		entry := restic.RestoreProgressEntry{
			MessageType:    parsed.MessageType,
			SecondsElapsed: parsed.SecondsElapsed,
			TotalBytes:     parsed.TotalBytes,
			BytesRestored:  restored,
			TotalFiles:     p.totalFiles,
			PercentDone:    parsed.PercentDone,
			Message:        parsed.Message,
		}
		if entry.MessageType == "summary" {
			copied := entry
			p.explicitSummary = &copied
		}
		cb := p.callback
		p.mu.Unlock()

		if cb != nil {
			cb(&entry)
		}
	default:
		p.recordNonJSON(line)
	}
}

func (p *restoreProgressParser) recordNonJSON(line []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = p.nonJSON.Write(line)
	_, _ = p.nonJSON.Write([]byte("\n"))
	if p.logger != nil {
		_, _ = p.logger.Write(line)
		_, _ = p.logger.Write([]byte("\n"))
	}
}

func (p *restoreProgressParser) synthesizedSummary(elapsed time.Duration) *restic.RestoreProgressEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.explicitSummary != nil {
		copied := *p.explicitSummary
		return &copied
	}
	totalBytes := max(p.totalBytes, p.bytesRestored)
	secs := p.lastSecondsElapse
	if secs == 0 {
		secs = elapsed.Seconds()
	}
	return &restic.RestoreProgressEntry{
		MessageType:    "summary",
		SecondsElapsed: secs,
		TotalBytes:     totalBytes,
		BytesRestored:  totalBytes,
		TotalFiles:     p.totalFiles,
		FilesRestored:  p.totalFiles,
		PercentDone:    1.0,
	}
}

type rusticForgetItem struct {
	Snapshot restic.Snapshot `json:"snapshot"`
	Keep     bool            `json:"keep"`
	Reasons  []string        `json:"reasons"`
}

type rusticForgetGroup struct {
	Items []rusticForgetItem `json:"items"`
}

// parseForgetOutput parses JSON output from `rustic forget --json`.
func parseForgetOutput(data []byte) (*restic.ForgetResult, error) {
	var groups []rusticForgetGroup
	if _, _, err := parseJSONSkippingWarnings(data, &groups); err != nil {
		return nil, fmt.Errorf("parse forget JSON: %w", err)
	}
	res := &restic.ForgetResult{}
	for _, g := range groups {
		for _, item := range g.Items {
			if err := restic.ValidateSnapshotId(item.Snapshot.Id); err != nil {
				return nil, fmt.Errorf("invalid snapshot in forget output: %w", err)
			}
			if item.Keep {
				res.Keep = append(res.Keep, item.Snapshot)
			} else {
				res.Remove = append(res.Remove, item.Snapshot)
			}
		}
	}
	return res, nil
}

type rusticLsNode struct {
	Path  string `json:"path"`
	Type  string `json:"type"`
	Uid   int64  `json:"uid"`
	Gid   int64  `json:"gid"`
	Size  int64  `json:"size"`
	Mode  int64  `json:"mode"`
	Mtime string `json:"mtime"`
	Atime string `json:"atime"`
	Ctime string `json:"ctime"`
}

func normalizeSnapshotDir(dirPath string) string {
	norm := strings.ReplaceAll(dirPath, "\\", "/")
	norm = strings.Trim(norm, "/")
	// Rustic stores Windows drive letters as top-level directories without ':' (e.g. C:\foo -> C/foo).
	if len(norm) >= 2 && ((norm[0] >= 'A' && norm[0] <= 'Z') || (norm[0] >= 'a' && norm[0] <= 'z')) && norm[1] == ':' {
		norm = norm[:1] + norm[2:]
		norm = strings.Trim(norm, "/")
	}
	return norm
}

// parseLsOutput parses JSON output from `rustic ls --json --long <snap>:<dir>`
// and reconstructs full paths and basenames expected by Backrest's SnapshotBrowser.
func parseLsOutput(data []byte, dirPath string) ([]*restic.LsEntry, error) {
	var nodes []rusticLsNode
	if _, _, err := parseJSONSkippingWarnings(data, &nodes); err != nil {
		return nil, fmt.Errorf("parse ls JSON: %w", err)
	}

	normBase := normalizeSnapshotDir(dirPath)
	cleanBase := path.Join("/", normBase)

	entries := make([]*restic.LsEntry, 0, len(nodes))
	for _, n := range nodes {
		rel := strings.TrimPrefix(strings.ReplaceAll(n.Path, "\\", "/"), "/")
		if rel == "" || rel == "." {
			continue
		}
		fullPath := path.Join(cleanBase, rel)
		if fullPath == cleanBase {
			continue
		}
		entries = append(entries, &restic.LsEntry{
			Name:  path.Base(fullPath),
			Type:  n.Type,
			Path:  fullPath,
			Uid:   n.Uid,
			Gid:   n.Gid,
			Size:  n.Size,
			Mode:  n.Mode,
			Mtime: n.Mtime,
			Atime: n.Atime,
			Ctime: n.Ctime,
		})
	}
	return entries, nil
}

type rusticRepoInfo struct {
	Files struct {
		Repo []struct {
			Type  string `json:"tpe"`
			Count int64  `json:"count"`
			Size  int64  `json:"size"`
		} `json:"repo"`
	} `json:"files"`
	Index struct {
		Blobs []struct {
			BlobType string `json:"blob_type"`
			Count    int64  `json:"count"`
			Size     int64  `json:"size"`
			DataSize int64  `json:"data_size"`
		} `json:"blobs"`
		BlobsDelete []struct {
			BlobType string `json:"blob_type"`
			Count    int64  `json:"count"`
			Size     int64  `json:"size"`
			DataSize int64  `json:"data_size"`
		} `json:"blobs_delete"`
	} `json:"index"`
}

// parseRepoInfoOutput computes restic.RepoStats from `rustic repoinfo --json`.
func parseRepoInfoOutput(data []byte) (*restic.RepoStats, error) {
	var info rusticRepoInfo
	if _, _, err := parseJSONSkippingWarnings(data, &info); err != nil {
		return nil, fmt.Errorf("parse repoinfo JSON: %w", err)
	}

	var totalRepoSize int64
	var snapshotsCount int64
	for _, rf := range info.Files.Repo {
		totalRepoSize += rf.Size
		if rf.Type == "snapshot" {
			snapshotsCount += rf.Count
		}
	}

	var totalBlobCount int64
	var totalUncompressed int64
	var totalCompressed int64
	for _, b := range info.Index.Blobs {
		totalBlobCount += b.Count
		totalCompressed += b.Size
		totalUncompressed += b.DataSize
	}
	for _, b := range info.Index.BlobsDelete {
		totalBlobCount += b.Count
		totalCompressed += b.Size
		totalUncompressed += b.DataSize
	}

	if totalRepoSize == 0 {
		totalRepoSize = totalCompressed
	}

	var ratio float64
	if totalCompressed > 0 && totalUncompressed > 0 {
		ratio = float64(totalUncompressed) / float64(totalCompressed)
	}
	var spaceSaving float64
	if totalUncompressed > 0 {
		spaceSaving = (1.0 - float64(totalCompressed)/float64(totalUncompressed)) * 100.0
	}

	return &restic.RepoStats{
		TotalSize:              totalRepoSize,
		TotalUncompressedSize:  totalUncompressed,
		CompressionRatio:       ratio,
		CompressionSpaceSaving: spaceSaving,
		TotalBlobCount:         totalBlobCount,
		SnapshotsCount:         snapshotsCount,
	}, nil
}

func parseJSONSkippingWarnings(stdOutBytes []byte, result any) ([]byte, bool, error) {
	firstErr := json.Unmarshal(stdOutBytes, result)
	if firstErr == nil {
		return stdOutBytes, false, nil
	}

	trimmed := bytes.TrimRightFunc(stdOutBytes, unicode.IsSpace)
	skipped := false
	for len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, result); err == nil {
			return trimmed, skipped, nil
		}

		newlineIdx := bytes.IndexByte(trimmed, '\n')
		if newlineIdx == -1 {
			break
		}
		trimmed = trimmed[newlineIdx+1:]
		skipped = true
	}

	return nil, skipped, firstErr
}
