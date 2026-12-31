package protoutil

import (
	"errors"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
)

func SnapshotToProto(s *restic.Snapshot) *v1.ResticSnapshot {
	return &v1.ResticSnapshot{
		Id:         s.Id,
		UnixTimeMs: s.UnixTimeMs(),
		Tree:       s.Tree,
		Paths:      s.Paths,
		Hostname:   s.Hostname,
		Username:   s.Username,
		Tags:       s.Tags,
		Parent:     s.Parent,
		Summary: &v1.SnapshotSummary{
			FilesNew:            int64(s.SnapshotSummary.FilesNew),
			FilesChanged:        int64(s.SnapshotSummary.FilesChanged),
			FilesUnmodified:     int64(s.SnapshotSummary.FilesUnmodified),
			DirsNew:             int64(s.SnapshotSummary.DirsNew),
			DirsChanged:         int64(s.SnapshotSummary.DirsChanged),
			DirsUnmodified:      int64(s.SnapshotSummary.DirsUnmodified),
			DataBlobs:           int64(s.SnapshotSummary.DataBlobs),
			TreeBlobs:           int64(s.SnapshotSummary.TreeBlobs),
			DataAdded:           int64(s.SnapshotSummary.DataAdded),
			TotalFilesProcessed: int64(s.SnapshotSummary.TotalFilesProcessed),
			TotalBytesProcessed: int64(s.SnapshotSummary.TotalBytesProcessed),
			TotalDuration:       float64(s.SnapshotSummary.DurationMs()) / 1000.0,
		},
	}
}

func LsEntryToProto(e *restic.LsEntry) *v1.LsEntry {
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

func BackupProgressEntryToProto(b *restic.BackupProgressEntry) *v1.BackupProgressEntry {
	switch b.MessageType {
	case "summary":
		return &v1.BackupProgressEntry{
			Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{
					FilesNew:            int64(b.FilesNew),
					FilesChanged:        int64(b.FilesChanged),
					FilesUnmodified:     int64(b.FilesUnmodified),
					DirsNew:             int64(b.DirsNew),
					DirsChanged:         int64(b.DirsChanged),
					DirsUnmodified:      int64(b.DirsUnmodified),
					DataBlobs:           int64(b.DataBlobs),
					TreeBlobs:           int64(b.TreeBlobs),
					DataAdded:           int64(b.DataAdded),
					TotalFilesProcessed: int64(b.TotalFilesProcessed),
					TotalBytesProcessed: int64(b.TotalBytesProcessed),
					TotalDuration:       float64(b.TotalDuration),
					SnapshotId:          b.SnapshotId,
				},
			},
		}
	case "status":
		return &v1.BackupProgressEntry{
			Entry: &v1.BackupProgressEntry_Status{
				Status: &v1.BackupProgressStatusEntry{
					PercentDone: b.PercentDone,
					TotalFiles:  int64(b.TotalFiles),
					FilesDone:   int64(b.FilesDone),
					TotalBytes:  int64(b.TotalBytes),
					BytesDone:   int64(b.BytesDone),
					CurrentFile: b.CurrentFiles,
				},
			},
		}
	default:
		return nil
	}
}

// BackupProgressEntryToBackupError converts a BackupProgressEntry to a BackupError if it's type is "error"
func BackupProgressEntryToBackupError(b *restic.BackupProgressEntry) (*v1.BackupProgressError, error) {
	if b.MessageType != "error" {
		return nil, errors.New("BackupProgressEntry is not of type error")
	}

	message := ""
	if errMap, ok := b.Error.(map[string]interface{}); ok {
		if msg, ok := errMap["message"].(string); ok {
			message = msg
		}
	}

	return &v1.BackupProgressError{
		Item:    b.Item,
		During:  b.During,
		Message: message,
	}, nil
}

func ValidateRetentionPolicy(p *v1.RetentionPolicy) error {
	if p == nil || p.Policy == nil {
		return errors.New("retention policy must specify a policy")
	}
	switch policy := p.GetPolicy().(type) {
	case *v1.RetentionPolicy_PolicyKeepAll:
		if policy == nil || !policy.PolicyKeepAll {
			return errors.New("policy_keep_all must be set to true")
		}
	case *v1.RetentionPolicy_PolicyKeepLastN:
		if policy == nil || policy.PolicyKeepLastN < 1 {
			return errors.New("policy_keep_last_n must be >= 1")
		}
	case *v1.RetentionPolicy_PolicyTimeBucketed:
		if policy == nil || policy.PolicyTimeBucketed == nil {
			return errors.New("time bucketed policy must specify a non-empty bucket")
		}
		tb := policy.PolicyTimeBucketed
		if tb.Hourly < 0 || tb.Daily < 0 || tb.Weekly < 0 || tb.Monthly < 0 || tb.Yearly < 0 || tb.KeepLastN < 0 {
			return errors.New("time bucketed policy counts must be non-negative")
		}
		if tb.Hourly == 0 && tb.Daily == 0 && tb.Weekly == 0 && tb.Monthly == 0 && tb.Yearly == 0 && tb.KeepLastN == 0 {
			return errors.New("time bucketed policy must specify a non-empty bucket")
		}
	default:
		return errors.New("retention policy must specify a policy")
	}
	return nil
}

// IsRetentionPolicyKeepAll reports whether p specifies the keep-all retention policy.
func IsRetentionPolicyKeepAll(p *v1.RetentionPolicy) bool {
	if p == nil {
		return false
	}
	keepAll, ok := p.GetPolicy().(*v1.RetentionPolicy_PolicyKeepAll)
	return ok && keepAll != nil && keepAll.PolicyKeepAll
}

func RetentionPolicyFromProto(p *v1.RetentionPolicy) *restic.RetentionPolicy {
	if ValidateRetentionPolicy(p) != nil {
		return nil
	}
	switch p := p.GetPolicy().(type) {
	case *v1.RetentionPolicy_PolicyKeepAll:
		return nil
	case *v1.RetentionPolicy_PolicyTimeBucketed:
		return &restic.RetentionPolicy{
			KeepDaily:   int(p.PolicyTimeBucketed.Daily),
			KeepHourly:  int(p.PolicyTimeBucketed.Hourly),
			KeepWeekly:  int(p.PolicyTimeBucketed.Weekly),
			KeepMonthly: int(p.PolicyTimeBucketed.Monthly),
			KeepYearly:  int(p.PolicyTimeBucketed.Yearly),
			KeepLastN:   int(p.PolicyTimeBucketed.KeepLastN),
		}
	case *v1.RetentionPolicy_PolicyKeepLastN:
		return &restic.RetentionPolicy{
			KeepLastN: int(p.PolicyKeepLastN),
		}
	default:
		return nil
	}
}

func RestoreProgressEntryToProto(p *restic.RestoreProgressEntry) *v1.RestoreProgressEntry {
	return &v1.RestoreProgressEntry{
		MessageType:   p.MessageType,
		TotalFiles:    int64(p.TotalFiles),
		FilesRestored: int64(p.FilesRestored),
		TotalBytes:    int64(p.TotalBytes),
		BytesRestored: int64(p.BytesRestored),
		PercentDone:   p.PercentDone,
	}
}

func RepoStatsToProto(s *restic.RepoStats) *v1.RepoStats {
	return &v1.RepoStats{
		TotalSize:             int64(s.TotalSize),
		TotalUncompressedSize: int64(s.TotalUncompressedSize),
		CompressionRatio:      s.CompressionRatio,
		TotalBlobCount:        int64(s.TotalBlobCount),
		SnapshotCount:         int64(s.SnapshotsCount),
	}
}
