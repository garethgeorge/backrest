package protoutil

import (
	"reflect"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
	"google.golang.org/protobuf/proto"
)

func TestSnapshotToProto(t *testing.T) {
	snapshot := &restic.Snapshot{
		Id:       "db155169d788e6e432e320aedbdff5a54cc439653093bb56944a67682528aa52",
		Time:     "2023-11-10T19:14:17.053824063-08:00",
		Tree:     "3e2918b261948e69602ee9504b8f475bcc7cdc4dcec0b3f34ecdb014287d07b2",
		Paths:    []string{"/backrest"},
		Hostname: "pop-os",
		Username: "dontpanic",
		Tags:     []string{},
		Parent:   "",
		SnapshotSummary: restic.SnapshotSummary{
			FilesNew:            1,
			FilesChanged:        2,
			FilesUnmodified:     3,
			DirsNew:             4,
			DirsChanged:         5,
			DirsUnmodified:      6,
			DataBlobs:           7,
			TreeBlobs:           8,
			DataAdded:           9,
			TotalFilesProcessed: 10,
			TotalBytesProcessed: 11,
			BackupStart:         "2023-11-10T19:14:17.053824063-08:00",
			BackupEnd:           "2023-11-10T19:15:17.053824063-08:00",
		},
	}

	want := &v1.ResticSnapshot{
		Id:         "db155169d788e6e432e320aedbdff5a54cc439653093bb56944a67682528aa52",
		UnixTimeMs: 1699672457053,
		Tree:       "3e2918b261948e69602ee9504b8f475bcc7cdc4dcec0b3f34ecdb014287d07b2",
		Paths:      []string{"/backrest"},
		Hostname:   "pop-os",
		Username:   "dontpanic",
		Tags:       []string{},
		Parent:     "",
		Summary: &v1.SnapshotSummary{
			FilesNew:            1,
			FilesChanged:        2,
			FilesUnmodified:     3,
			DirsNew:             4,
			DirsChanged:         5,
			DirsUnmodified:      6,
			DataBlobs:           7,
			TreeBlobs:           8,
			DataAdded:           9,
			TotalFilesProcessed: 10,
			TotalBytesProcessed: 11,
			TotalDuration:       60.0,
		},
	}

	got := SnapshotToProto(snapshot)

	if !proto.Equal(want, got) {
		t.Errorf("wanted %+v, got: %+v", want, got)
	}
}

func TestBackupProgressEntryToProto(t *testing.T) {
	cases := []struct {
		name  string
		entry *restic.BackupProgressEntry
		want  *v1.BackupProgressEntry
	}{
		{
			name: "summary",
			entry: &restic.BackupProgressEntry{
				MessageType:         "summary",
				FilesNew:            1,
				FilesChanged:        2,
				FilesUnmodified:     3,
				DirsNew:             4,
				DirsChanged:         5,
				DirsUnmodified:      6,
				DataBlobs:           7,
				TreeBlobs:           8,
				DataAdded:           9,
				TotalFilesProcessed: 10,
				TotalBytesProcessed: 11,
				TotalDuration:       12.0,
				SnapshotId:          "db155169d788e6e432e320aedbdff5a54cc439653093bb56944a67682528aa52",
				PercentDone:         13.0, // should be ignored.
			},
			want: &v1.BackupProgressEntry{
				Entry: &v1.BackupProgressEntry_Summary{
					Summary: &v1.BackupProgressSummary{
						FilesNew:            1,
						FilesChanged:        2,
						FilesUnmodified:     3,
						DirsNew:             4,
						DirsChanged:         5,
						DirsUnmodified:      6,
						DataBlobs:           7,
						TreeBlobs:           8,
						DataAdded:           9,
						TotalFilesProcessed: 10,
						TotalBytesProcessed: 11,
						TotalDuration:       12.0,
						SnapshotId:          "db155169d788e6e432e320aedbdff5a54cc439653093bb56944a67682528aa52",
					},
				},
			},
		},
		{
			name: "status",
			entry: &restic.BackupProgressEntry{
				MessageType: "status",
				PercentDone: 13.0,
				TotalFiles:  14,
				FilesDone:   15,
				TotalBytes:  16,
				BytesDone:   17,
			},
			want: &v1.BackupProgressEntry{
				Entry: &v1.BackupProgressEntry_Status{
					Status: &v1.BackupProgressStatusEntry{
						PercentDone: 13.0,
						TotalFiles:  14,
						FilesDone:   15,
						TotalBytes:  16,
						BytesDone:   17,
					},
				},
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := BackupProgressEntryToProto(c.entry)
			if !proto.Equal(got, c.want) {
				t.Errorf("wanted: %+v, got: %+v", c.want, got)
			}
		})
	}
}

func TestRepoStatsToProto(t *testing.T) {
	cases := []struct {
		name  string
		stats *restic.RepoStats
		want  *v1.RepoStats
	}{
		{
			name:  "no stats",
			stats: &restic.RepoStats{},
			want:  &v1.RepoStats{},
		},
		{
			name: "with stats",
			stats: &restic.RepoStats{
				TotalSize:              1,
				TotalUncompressedSize:  2,
				CompressionRatio:       3,
				TotalBlobCount:         5,
				CompressionProgress:    6,
				CompressionSpaceSaving: 7,
				SnapshotsCount:         8,
			},
			want: &v1.RepoStats{
				TotalSize:             1,
				TotalUncompressedSize: 2,
				CompressionRatio:      3,
				TotalBlobCount:        5,
				SnapshotCount:         8,
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := RepoStatsToProto(c.stats)
			if !proto.Equal(got, c.want) {
				t.Errorf("wanted: %+v, got: %+v", c.want, got)
			}
		})
	}
}

func TestRetentionPolicyConversionAndKeepAll(t *testing.T) {
	cases := []struct {
		name        string
		policy      *v1.RetentionPolicy
		want        *restic.RetentionPolicy
		wantKeepAll bool
	}{
		{
			name:        "nil policy",
			policy:      nil,
			want:        nil,
			wantKeepAll: false,
		},
		{
			name:        "empty policy",
			policy:      &v1.RetentionPolicy{},
			want:        nil,
			wantKeepAll: false,
		},
		{
			name: "keep all",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true},
			},
			want:        nil,
			wantKeepAll: true,
		},
		{
			name: "keep last n",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5},
			},
			want:        &restic.RetentionPolicy{KeepLastN: 5},
			wantKeepAll: false,
		},
		{
			name: "time bucketed",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
					PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{
						Hourly:    24,
						Daily:     7,
						Weekly:    4,
						Monthly:   12,
						Yearly:    2,
						KeepLastN: 3,
					},
				},
			},
			want: &restic.RetentionPolicy{
				KeepHourly:  24,
				KeepDaily:   7,
				KeepWeekly:  4,
				KeepMonthly: 12,
				KeepYearly:  2,
				KeepLastN:   3,
			},
			wantKeepAll: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if gotKeepAll := IsRetentionPolicyKeepAll(c.policy); gotKeepAll != c.wantKeepAll {
				t.Errorf("IsRetentionPolicyKeepAll() = %v, want %v", gotKeepAll, c.wantKeepAll)
			}
			if got := RetentionPolicyFromProto(c.policy); !reflect.DeepEqual(got, c.want) {
				t.Errorf("RetentionPolicyFromProto() = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestValidateRetentionPolicy(t *testing.T) {
	cases := []struct {
		name    string
		policy  *v1.RetentionPolicy
		wantErr bool
	}{
		{
			name:    "nil policy",
			policy:  nil,
			wantErr: true,
		},
		{
			name:    "empty policy",
			policy:  &v1.RetentionPolicy{},
			wantErr: true,
		},
		{
			name: "keep all",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true},
			},
			wantErr: false,
		},
		{
			name: "keep last n positive 1",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1},
			},
			wantErr: false,
		},
		{
			name: "keep last n positive 5",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5},
			},
			wantErr: false,
		},
		{
			name: "keep last n zero",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 0},
			},
			wantErr: true,
		},
		{
			name: "keep last n negative -1",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: -1},
			},
			wantErr: true,
		},
		{
			name: "keep last n negative -15",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: -15},
			},
			wantErr: true,
		},
		{
			name: "time bucketed nil counts",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyTimeBucketed{PolicyTimeBucketed: nil},
			},
			wantErr: true,
		},
		{
			name: "time bucketed all zero",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
					PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{},
				},
			},
			wantErr: true,
		},
		{
			name: "time bucketed valid",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
					PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{
						Hourly:    24,
						Daily:     7,
						Weekly:    4,
						Monthly:   12,
						Yearly:    2,
						KeepLastN: 3,
					},
				},
			},
			wantErr: false,
		},
		{
			name: "time bucketed negative hourly with positive daily",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
					PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{
						Hourly: -15,
						Daily:  90,
					},
				},
			},
			wantErr: true,
		},
		{
			name: "time bucketed negative daily",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
					PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{
						Daily: -1,
					},
				},
			},
			wantErr: true,
		},
		{
			name: "time bucketed negative weekly",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
					PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{
						Weekly: -1,
					},
				},
			},
			wantErr: true,
		},
		{
			name: "time bucketed negative monthly",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
					PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{
						Monthly: -1,
					},
				},
			},
			wantErr: true,
		},
		{
			name: "time bucketed negative yearly",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
					PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{
						Yearly: -1,
					},
				},
			},
			wantErr: true,
		},
		{
			name: "time bucketed negative keep last n",
			policy: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
					PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{
						KeepLastN: -1,
					},
				},
			},
			wantErr: true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateRetentionPolicy(c.policy)
			if (err != nil) != c.wantErr {
				t.Errorf("ValidateRetentionPolicy() error = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
}

