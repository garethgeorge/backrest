package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/pkg/restic"
	"google.golang.org/protobuf/types/known/emptypb"
)

func TestSummaryOverdueFlags(t *testing.T) {
	// Fixed UTC reference: "today" is Jun 30 2026; the window is the prior 9 days.
	day := func(n int) time.Time { return time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC).AddDate(0, 0, n) }
	at := func(n int, hour int) time.Time { return day(n).Add(time.Duration(hour) * time.Hour) }
	now := at(9, 12) // noon on the last day

	tests := []struct {
		name                     string
		lastOkBackupBeforeWindow time.Time
		okBackupDates            []time.Time
		allowedGap               time.Duration
		expected                 []int // indices of days expected to be flagged overdue
	}{
		{
			name:          "no backups ever means no expectation",
			okBackupDates: nil,
			allowedGap:    24 * time.Hour,
			expected:      nil,
		},
		{
			name:          "daily cadence kept",
			okBackupDates: []time.Time{at(0, 1), at(1, 1), at(2, 1), at(3, 1), at(4, 1), at(5, 1), at(6, 1), at(7, 1), at(8, 1), at(9, 1)},
			allowedGap:    30 * time.Hour, // 24h * 1.25 grace
			expected:      nil,
		},
		{
			name:          "daily cadence with one skipped day",
			okBackupDates: []time.Time{at(0, 1), at(1, 1), at(2, 1), at(4, 1), at(5, 1), at(6, 1), at(7, 1), at(8, 1), at(9, 1)},
			allowedGap:    30 * time.Hour,
			// At day3's close the day2 01:00 backup is 47h old; day4 recovers with a
			// backup of its own (and renders as backed-up, not overdue).
			expected: []int{3},
		},
		{
			name:          "weekly cadence never overdue within window",
			okBackupDates: []time.Time{at(1, 2), at(8, 2)},
			allowedGap:    8 * 24 * time.Hour,
			expected:      nil,
		},
		{
			name:          "stalled plan flags tail days",
			okBackupDates: []time.Time{at(0, 1), at(1, 1)},
			allowedGap:    30 * time.Hour,
			// At day2's close the day1 01:00 backup is 47h old, and it only ages from there.
			expected: []int{2, 3, 4, 5, 6, 7, 8, 9},
		},
		{
			name:                     "pre-window staleness resolved in window stays muted",
			lastOkBackupBeforeWindow: day(-5),
			okBackupDates:            []time.Time{at(3, 1), at(5, 1), at(7, 1), at(9, 1)},
			allowedGap:               48 * time.Hour,
			// The stale day(-5) anchor is ignored because the window has its own good
			// backups: the overdue stretch ended before day3 and is resolved history.
			expected: nil,
		},
		{
			name:                     "fully stalled plan flags every day",
			lastOkBackupBeforeWindow: day(-5),
			okBackupDates:            nil,
			allowedGap:               48 * time.Hour,
			// No good backup in the window: the anchor drives staleness, and every
			// day closes more than 48h past it.
			expected: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9},
		},
		{
			name:          "sub-daily schedule with a backup each day is never overdue",
			okBackupDates: []time.Time{at(0, 2), at(1, 2), at(2, 2), at(3, 2), at(4, 2), at(5, 2), at(6, 2), at(7, 2), at(8, 2), at(9, 2)},
			allowedGap:    75 * time.Minute, // hourly cadence * 1.25 grace
			// Every day has an OK backup at 02:00. Its close (midnight) is ~22h past
			// that, far beyond the gap, but a day that backed up is never overdue.
			expected: nil,
		},
		{
			name:          "sub-daily schedule flags a fully missed day",
			okBackupDates: []time.Time{at(0, 2), at(1, 2), at(3, 2), at(4, 2), at(5, 2), at(6, 2), at(7, 2), at(8, 2), at(9, 2)}, // day2 missing
			allowedGap:    75 * time.Minute,
			// Day 2 has no OK backup of its own and closes far past the allowed gap;
			// day 3 recovers with its own backup and stays backed-up.
			expected: []int{2},
		},
		{
			name:          "gap exactly at allowed staleness is not overdue",
			okBackupDates: []time.Time{at(0, 0), at(2, 0), at(4, 0), at(6, 0), at(8, 0)},
			allowedGap:    48 * time.Hour,
			// Every day's close lands at most exactly on a deadline, never past one.
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			acc := newSummaryAcc(day(0))
			acc.reachedCutoff = true // span the full window from day 0
			acc.okBackupDates = tt.okBackupDates
			acc.lastOkBackupBeforeWindow = tt.lastOkBackupBeforeWindow

			history := acc.finalize("test", now, tt.allowedGap).HistoryLast_30Days
			if len(history) != 10 {
				t.Fatalf("expected 10 day buckets, got %d", len(history))
			}
			expectedSet := make(map[int]bool)
			for _, i := range tt.expected {
				expectedSet[i] = true
			}
			for i, bucket := range history {
				if bucket.Overdue != expectedSet[i] {
					t.Errorf("day %d: overdue = %v, want %v", i, bucket.Overdue, expectedSet[i])
				}
			}
		})
	}
}

func TestSummaryAccPreWindowBackups(t *testing.T) {
	now := time.Date(2026, 6, 30, 12, 0, 0, 0, time.UTC)
	cutoff := localMidnight(now).AddDate(0, 0, -(summaryHistoryDays - 1))

	t.Run("ignores pre-window pending ops and dry-run protected_bytes", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		// In-window dry run (5 days ago): recorded in chart, does not set protected_bytes.
		acc.observeBackup(&v1.Operation{
			FlowId:          1,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: now.AddDate(0, 0, -5).UnixMilli(),
			UnixTimeEndMs:   now.AddDate(0, 0, -5).Add(time.Minute).UnixMilli(),
		}, &v1.OperationBackup{
			DryRun: true,
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 9999, DataAdded: 0},
			}},
		})
		// Stale pre-window pending op (35 days ago): ignored completely.
		acc.observeBackup(&v1.Operation{
			FlowId:          2,
			Status:          v1.OperationStatus_STATUS_PENDING,
			UnixTimeStartMs: now.AddDate(0, 0, -35).UnixMilli(),
		}, &v1.OperationBackup{})
		// Real pre-window OK backup (45 days ago): sets protected_bytes and appears in recent_backups.
		acc.observeBackup(&v1.Operation{
			FlowId:          3,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: now.AddDate(0, 0, -45).UnixMilli(),
			UnixTimeEndMs:   now.AddDate(0, 0, -45).Add(2 * time.Minute).UnixMilli(),
		}, &v1.OperationBackup{
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 4200, DataAdded: 123},
			}},
		})
		acc.resolve(nil)

		s := acc.finalize("plan", now, 0)
		if s.NextBackupTimeMs != 0 {
			t.Errorf("expected NextBackupTimeMs=0 for stale pre-window pending op, got %d", s.NextBackupTimeMs)
		}
		if s.ProtectedBytes != 4200 {
			t.Errorf("expected ProtectedBytes=4200, got %d", s.ProtectedBytes)
		}
		if s.BackupsSuccessLast_30Days != 0 || s.BytesScannedLast_30Days != 0 || s.BytesAddedLast_30Days != 0 {
			t.Errorf("expected dry-run excluded from 30d totals, got success=%d scanned=%d added=%d",
				s.BackupsSuccessLast_30Days, s.BytesScannedLast_30Days, s.BytesAddedLast_30Days)
		}
		if len(s.RecentBackups.FlowId) != 2 || s.RecentBackups.FlowId[0] != 1 || s.RecentBackups.FlowId[1] != 3 {
			t.Errorf("expected RecentBackups flow IDs [1, 3], got %v", s.RecentBackups.FlowId)
		}
	})

	t.Run("caps recent_backups at summaryChartBackups across pre-window ops", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		for i := 0; i < summaryChartBackups+10; i++ {
			ts := now.AddDate(0, 0, -(40 + i)).UnixMilli()
			acc.observeBackup(&v1.Operation{
				FlowId:          int64(i + 1),
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: ts,
				UnixTimeEndMs:   ts + 1000,
			}, &v1.OperationBackup{})
		}
		acc.resolve(nil)
		s := acc.finalize("plan", now, 0)
		if len(s.RecentBackups.TimestampMs) != summaryChartBackups {
			t.Errorf("expected %d recent_backups, got %d", summaryChartBackups, len(s.RecentBackups.TimestampMs))
		}
	})

	t.Run("retains day status and prevents overdue flags for forgotten-snapshot backups", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		// Simulate 10 daily backups (newest-first), where days 7..9 ago have SnapshotForgot=true.
		for daysAgo := 0; daysAgo < 10; daysAgo++ {
			ts := localMidnight(now).AddDate(0, 0, -daysAgo).Add(2 * time.Hour).UnixMilli()
			acc.observeBackup(&v1.Operation{
				FlowId:          int64(10 - daysAgo),
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: ts,
				UnixTimeEndMs:   ts + 60_000,
			}, &v1.OperationBackup{
				SnapshotForgot: daysAgo >= 7,
				LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
					Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 4096, DataAdded: 100},
				}},
			})
		}
		acc.resolve(nil)

		s := acc.finalize("daily-plan", now, 30*time.Hour)
		if s.BackupsSuccessLast_30Days != 10 {
			t.Errorf("expected BackupsSuccessLast_30Days=10, got %d", s.BackupsSuccessLast_30Days)
		}
		if len(s.HistoryLast_30Days) != 10 {
			t.Fatalf("expected 10 history buckets, got %d", len(s.HistoryLast_30Days))
		}
		for i, b := range s.HistoryLast_30Days {
			if b.Overdue {
				t.Errorf("day %d: expected Overdue=false, got true", i)
			}
			if len(b.StatusCounts) != 1 || b.StatusCounts[0].Status != v1.OperationStatus_STATUS_SUCCESS || b.StatusCounts[0].Count != 1 {
				t.Errorf("day %d: expected 1 STATUS_SUCCESS, got %+v", i, b.StatusCounts)
			}
		}
	})

	t.Run("multiple hourly backups within 30 days trigger no false overdue flags", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		// 5 days * 24 hourly backups = 120 backups, oldest 96 with SnapshotForgot=true.
		for h := 0; h < 120; h++ {
			ts := now.Add(-time.Duration(h) * time.Hour).UnixMilli()
			acc.observeBackup(&v1.Operation{
				FlowId:          int64(120 - h),
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: ts,
				UnixTimeEndMs:   ts + 1000,
			}, &v1.OperationBackup{
				SnapshotForgot: h >= 24,
			})
		}
		acc.resolve(nil)

		s := acc.finalize("hourly-plan", now, 75*time.Minute)
		if s.BackupsSuccessLast_30Days != 120 {
			t.Errorf("expected BackupsSuccessLast_30Days=120, got %d", s.BackupsSuccessLast_30Days)
		}
		for i, b := range s.HistoryLast_30Days {
			if b.Overdue {
				t.Errorf("day %d: unexpected Overdue=true for hourly plan", i)
			}
		}
	})
}

// TestIndexDeduplicationForgetGCAndDashboardIntegration tests the end-to-end
// interaction across IndexSnapshotsTask (#1361 duplicate cleanup), retention
// forget, CollectGarbageTask (#1304 snapshot_forgot=true), re-indexing after GC,
// and GetSummaryDashboard 30-day history & overdue calculations against a real
// restic repository.
func TestIndexDeduplicationForgetGCAndDashboardIntegration(t *testing.T) {
	t.Parallel()

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	repoURI := t.TempDir()
	dataDir := t.TempDir()

	repoProto := &v1.Repo{
		Id:       "repo1",
		Guid:     repoGUID,
		Uri:      repoURI,
		Password: "secret",
		Flags:    []string{"--no-cache"},
	}
	planProto := &v1.Plan{
		Id:       "daily-plan",
		Repo:     "repo1",
		Paths:    []string{dataDir},
		Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1}},
		Retention: &v1.RetentionPolicy{
			Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 2},
		},
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1,
		Instance: "test",
		Repos:    []*v1.Repo{repoProto},
		Plans:    []*v1.Plan{planProto},
	}))

	ctx := context.Background()
	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("FindOrInstallResticBinary() error = %v", err)
	}
	resticRepo := restic.NewRepo(resticBin, repoURI,
		restic.WithEnv("RESTIC_PASSWORD=secret"),
		restic.WithFlags("--no-cache"),
	)

	now := time.Now()
	midnight := localMidnight(now)
	// Four backups spanning 5 days with a missed backup at day -2 (expected Overdue=true).
	// KeepLastN=2 forgets the oldest two snapshots (days -4 and -3).
	snapshotTimes := []time.Time{
		midnight.AddDate(0, 0, -4).Add(2 * time.Hour),
		midnight.AddDate(0, 0, -3).Add(2 * time.Hour),
		midnight.AddDate(0, 0, -1).Add(2 * time.Hour),
		now.Truncate(time.Second),
	}

	type snapInfo struct {
		id         string
		backupOpID int64
		flowID     int64
		totalBytes int64
		dataAdded  int64
		ts         time.Time
	}
	snaps := make([]snapInfo, 0, len(snapshotTimes))

	var totalScanned, totalAdded int64
	for i, ts := range snapshotTimes {
		payload := []byte(fmt.Sprintf("snapshot-%d-%d\n", i, ts.UnixNano()))
		if err := os.WriteFile(filepath.Join(dataDir, "data.txt"), payload, 0o644); err != nil {
			t.Fatalf("WriteFile(snapshot %d): %v", i, err)
		}
		summaryEntry, err := resticRepo.Backup(
			ctx,
			[]string{dataDir},
			nil,
			restic.WithFlags(
				"--tag", repo.TagForPlan("daily-plan"),
				"--tag", repo.TagForInstance("test"),
				"--time", ts.Format("2006-01-02 15:04:05"),
			),
		)
		if err != nil {
			t.Fatalf("resticRepo.Backup(%d) error = %v", i, err)
		}
		if summaryEntry == nil || summaryEntry.SnapshotId == "" {
			t.Fatalf("missing backup summary for snapshot %d: %+v", i, summaryEntry)
		}

		snapID := summaryEntry.SnapshotId
		scanned := summaryEntry.TotalBytesProcessed
		added := summaryEntry.DataAdded
		totalScanned += scanned
		totalAdded += added

		bOp := &v1.Operation{
			InstanceId:      "test",
			RepoId:          repoProto.Id,
			RepoGuid:        repoGUID,
			PlanId:          planProto.Id,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: ts.UnixMilli(),
			UnixTimeEndMs:   ts.UnixMilli() + 1000,
			SnapshotId:      snapID,
			Op: &v1.Operation_OperationBackup{
				OperationBackup: &v1.OperationBackup{
					LastStatus: &v1.BackupProgressEntry{
						Entry: &v1.BackupProgressEntry_Summary{
							Summary: &v1.BackupProgressSummary{
								SnapshotId:          snapID,
								TotalBytesProcessed: scanned,
								DataAdded:           added,
							},
						},
					},
				},
			},
		}
		if err := sut.oplog.Add(bOp); err != nil {
			t.Fatalf("oplog.Add(backup %d) error = %v", i, err)
		}

		snaps = append(snaps, snapInfo{
			id:         snapID,
			backupOpID: bOp.Id,
			flowID:     bOp.FlowId,
			totalBytes: scanned,
			dataAdded:  added,
			ts:         ts,
		})
	}

	addDuplicateIndexOp := func(s snapInfo, flowID int64) {
		if err := sut.oplog.Add(&v1.Operation{
			InstanceId:      "test",
			RepoId:          repoProto.Id,
			RepoGuid:        repoGUID,
			PlanId:          planProto.Id,
			FlowId:          flowID,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: s.ts.UnixMilli() + 1000,
			UnixTimeEndMs:   s.ts.UnixMilli() + 2000,
			SnapshotId:      s.id,
			Op: &v1.Operation_OperationIndexSnapshot{
				OperationIndexSnapshot: &v1.OperationIndexSnapshot{
					Snapshot: &v1.ResticSnapshot{
						Id:         s.id,
						UnixTimeMs: s.ts.UnixMilli(),
						Tags:       []string{repo.TagForPlan("daily-plan"), repo.TagForInstance("test")},
					},
				},
			},
		}); err != nil {
			t.Fatalf("add duplicate index op for %s: %v", s.id, err)
		}
	}

	// Seed #1361 duplicate OperationIndexSnapshot ops:
	// - snaps[0]: 2 orphans + 1 linked to backup flow
	// - snaps[1]: 2 unlinked orphans (will deduplicate and relink to backup flow)
	// - snaps[2]: 1 orphan + 1 linked
	// - snaps[3]: 0 (will be freshly created by IndexSnapshotsTask)
	addDuplicateIndexOp(snaps[0], 0)
	addDuplicateIndexOp(snaps[0], 0)
	addDuplicateIndexOp(snaps[0], snaps[0].flowID)
	addDuplicateIndexOp(snaps[1], 0)
	addDuplicateIndexOp(snaps[1], 0)
	addDuplicateIndexOp(snaps[2], 0)
	addDuplicateIndexOp(snaps[2], snaps[2].flowID)

	runTask := func(task tasks.Task) {
		t.Helper()
		st, err := sut.orch.CreateUnscheduledTask(task, now)
		if err != nil {
			t.Fatalf("CreateUnscheduledTask(%s) error = %v", task.Name(), err)
		}
		if err := sut.orch.RunTask(ctx, st); err != nil {
			t.Fatalf("RunTask(%s) error = %v", task.Name(), err)
		}
	}

	collectIndexOpsBySnap := func() map[string][]*v1.Operation {
		t.Helper()
		res := make(map[string][]*v1.Operation)
		for _, op := range getOperations(t, sut.oplog) {
			if op.GetOperationIndexSnapshot() != nil {
				res[op.SnapshotId] = append(res[op.SnapshotId], op)
			}
		}
		return res
	}

	// 1. Index snapshots: deduplicates #1361 duplicates down to 1 canonical op per snapshot.
	runTask(tasks.NewOneoffIndexSnapshotsTask(repoProto, now))
	idxBySnap := collectIndexOpsBySnap()
	if len(idxBySnap) != 4 {
		t.Fatalf("expected 4 unique indexed snapshots after dedup, got %d (%+v)", len(idxBySnap), idxBySnap)
	}
	for i, s := range snaps {
		ops := idxBySnap[s.id]
		if len(ops) != 1 {
			t.Fatalf("snap[%d] %s: expected 1 OperationIndexSnapshot after dedup, got %d", i, s.id, len(ops))
		}
		if ops[0].FlowId != s.flowID {
			t.Fatalf("snap[%d] %s: expected index op FlowId=%d, got %d", i, s.id, s.flowID, ops[0].FlowId)
		}
	}

	// 2. Retention forget (KeepLastN=2): forgets snaps[0] & snaps[1] in restic and marks index ops Forgot=true.
	runTask(tasks.NewOneoffForgetTask(repoProto, planProto.Id, 0, now))
	idxAfterForget := collectIndexOpsBySnap()
	for i, s := range snaps {
		ops := idxAfterForget[s.id]
		if len(ops) != 1 {
			t.Fatalf("snap[%d] after forget: expected 1 index op, got %d", i, len(ops))
		}
		wantForgot := i < 2
		if gotForgot := ops[0].GetOperationIndexSnapshot().GetForgot(); gotForgot != wantForgot {
			t.Fatalf("snap[%d] Forgot=%v, want %v", i, gotForgot, wantForgot)
		}
	}

	// 3. CollectGarbageTask (#1304): deletes forgotten OperationIndexSnapshot ops and marks
	// surviving OperationBackup ops with SnapshotForgot=true.
	runTask(tasks.NewCollectGarbageTask(sut.logStore))
	for i := 0; i < 2; i++ {
		if _, err := sut.oplog.Get(idxAfterForget[snaps[i].id][0].Id); !errors.Is(err, oplog.ErrNotExist) {
			t.Fatalf("snap[%d] forgotten index op %d should be deleted by GC, got err=%v", i, idxAfterForget[snaps[i].id][0].Id, err)
		}
	}
	idxAfterGC := collectIndexOpsBySnap()
	if len(idxAfterGC) != 2 {
		t.Fatalf("expected 2 remaining OperationIndexSnapshot ops after GC, got %d", len(idxAfterGC))
	}
	for i, s := range snaps {
		bOp, err := sut.oplog.Get(s.backupOpID)
		if err != nil {
			t.Fatalf("expected backup op for snap[%d] to survive GC: %v", i, err)
		}
		wantForgot := i < 2
		if got := bOp.GetOperationBackup().GetSnapshotForgot(); got != wantForgot {
			t.Fatalf("snap[%d] OperationBackup.SnapshotForgot=%v, want %v", i, got, wantForgot)
		}
		if wantForgot {
			if len(idxAfterGC[s.id]) != 0 {
				t.Fatalf("snap[%d] forgotten index op should have been deleted by GC", i)
			}
		} else if len(idxAfterGC[s.id]) != 1 {
			t.Fatalf("snap[%d] active index op should survive GC, got %d", i, len(idxAfterGC[s.id]))
		}
	}

	// 4. Re-running IndexSnapshotsTask must NOT recreate or inflate forgotten OperationIndexSnapshot ops.
	runTask(tasks.NewOneoffIndexSnapshotsTask(repoProto, now))
	idxAfterReindex := collectIndexOpsBySnap()
	if len(idxAfterReindex) != 2 || len(idxAfterReindex[snaps[0].id]) != 0 || len(idxAfterReindex[snaps[1].id]) != 0 {
		t.Fatalf("expected forgotten snapshots not to re-inflate OperationIndexSnapshot after re-index, got %+v", idxAfterReindex)
	}

	// 5. GetSummaryDashboard reflects all 4 backups across 30 days and flags day -2 as overdue.
	dashResp, err := sut.uiHandler.GetSummaryDashboard(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard() error = %v", err)
	}
	rolledOver := localMidnight(time.Now()).After(midnight)

	findSummary := func(list []*v1.SummaryDashboardResponse_Summary, id string) *v1.SummaryDashboardResponse_Summary {
		for _, item := range list {
			if item.Id == id {
				return item
			}
		}
		t.Fatalf("missing summary %q", id)
		return nil
	}

	for _, s := range []*v1.SummaryDashboardResponse_Summary{
		findSummary(dashResp.Msg.PlanSummaries, "daily-plan"),
		findSummary(dashResp.Msg.RepoSummaries, "repo1"),
	} {
		if s.BackupsSuccessLast_30Days != 4 || s.BackupsFailed_30Days != 0 {
			t.Errorf("%s: got success=%d failed=%d, want 4/0", s.Id, s.BackupsSuccessLast_30Days, s.BackupsFailed_30Days)
		}
		if s.BytesScannedLast_30Days != totalScanned || s.BytesAddedLast_30Days != totalAdded {
			t.Errorf("%s: got bytes scanned/added = %d/%d, want %d/%d", s.Id, s.BytesScannedLast_30Days, s.BytesAddedLast_30Days, totalScanned, totalAdded)
		}
		if s.ProtectedBytes != snaps[3].totalBytes {
			t.Errorf("%s: got ProtectedBytes=%d, want %d", s.Id, s.ProtectedBytes, snaps[3].totalBytes)
		}
		gotLen := len(s.HistoryLast_30Days)
		if gotLen != 5 && !(rolledOver && gotLen == 6) {
			t.Fatalf("%s: expected 5 day buckets (or 6 across midnight rollover), got %d", s.Id, gotLen)
		}
		byDay := make(map[int64]*v1.SummaryDashboardResponse_DayStatusBucket, gotLen)
		for _, b := range s.HistoryLast_30Days {
			byDay[b.TimestampMs] = b
		}
		// Offsets: -4 (forgotten), -3 (forgotten), -2 (missed -> overdue), -1 (active), 0 (today, active).
		for offset := -4; offset <= 0; offset++ {
			ts := midnight.AddDate(0, 0, offset).UnixMilli()
			b, ok := byDay[ts]
			if !ok {
				t.Fatalf("%s: missing history bucket for day offset %d (%d)", s.Id, offset, ts)
			}
			wantOverdue := offset == -2
			if b.Overdue != wantOverdue {
				t.Errorf("%s offset %d: Overdue=%v, want %v", s.Id, offset, b.Overdue, wantOverdue)
			}
			if offset == -2 {
				if len(b.StatusCounts) != 0 {
					t.Errorf("%s offset -2: expected 0 status counts on missed day, got %+v", s.Id, b.StatusCounts)
				}
			} else {
				if len(b.StatusCounts) != 1 || b.StatusCounts[0].Status != v1.OperationStatus_STATUS_SUCCESS || b.StatusCounts[0].Count != 1 {
					t.Errorf("%s offset %d: expected 1 STATUS_SUCCESS, got %+v", s.Id, offset, b.StatusCounts)
				}
			}
		}
		if rolledOver && gotLen == 6 {
			ts := midnight.AddDate(0, 0, 1).UnixMilli()
			b, ok := byDay[ts]
			if !ok {
				t.Fatalf("%s: missing rolled-over trailing bucket (%d)", s.Id, ts)
			}
			if b.Overdue || len(b.StatusCounts) != 0 {
				t.Errorf("%s rolled-over bucket: expected empty non-overdue bucket, got Overdue=%v StatusCounts=%+v", s.Id, b.Overdue, b.StatusCounts)
			}
		}
	}
}

func TestSummaryIndexedSnapshotFallback(t *testing.T) {
	day := func(n int) time.Time {
		return time.Date(2026, 7, 16+n, 0, 0, 0, 0, time.Local)
	}
	atNoon := func(n int) time.Time { return day(n).Add(12 * time.Hour) }

	t.Run("deduplicates matched snapshots, preserves unmatched, ignores forgotten, and does not mutate on finalize", func(t *testing.T) {
		acc := newSummaryAcc(day(0))
		acc.observeIndexedSnapshot(&v1.Operation{
			PlanId:        "test-plan",
			FlowId:        101,
			UnixTimeEndMs: atNoon(1).Add(time.Minute).UnixMilli(),
		}, &v1.OperationIndexSnapshot{
			Snapshot: &v1.ResticSnapshot{
				Id:         "existing-backup",
				UnixTimeMs: atNoon(1).UnixMilli(),
			},
		})
		acc.observeBackup(&v1.Operation{
			PlanId:          "test-plan",
			FlowId:          101,
			SnapshotId:      "existing-backup",
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: atNoon(1).UnixMilli(),
			UnixTimeEndMs:   atNoon(1).Add(time.Minute).UnixMilli(),
		}, &v1.OperationBackup{})
		acc.observeIndexedSnapshot(&v1.Operation{
			PlanId:        "test-plan",
			FlowId:        100,
			UnixTimeEndMs: atNoon(0).Add(2 * time.Minute).UnixMilli(),
		}, &v1.OperationIndexSnapshot{
			Snapshot: &v1.ResticSnapshot{
				Id:         "fallback-snapshot",
				UnixTimeMs: atNoon(0).UnixMilli(),
				Summary: &v1.SnapshotSummary{
					DataAdded:           25,
					TotalBytesProcessed: 250,
				},
			},
		})
		acc.observeIndexedSnapshot(&v1.Operation{
			PlanId: "test-plan",
		}, &v1.OperationIndexSnapshot{
			Forgot: true,
			Snapshot: &v1.ResticSnapshot{
				Id:         "forgotten-snapshot",
				UnixTimeMs: atNoon(2).UnixMilli(),
			},
		})
		acc.resolve(nil)

		summary := acc.finalize("test", atNoon(2), 0)
		history := summary.HistoryLast_30Days
		statusCount := func(dayIndex int, status v1.OperationStatus) int64 {
			for _, sc := range history[dayIndex].StatusCounts {
				if sc.Status == status {
					return sc.Count
				}
			}
			return 0
		}

		if got := statusCount(0, v1.OperationStatus_STATUS_SUCCESS); got != 1 {
			t.Errorf("fallback day success count = %d, want 1", got)
		}
		if history[0].BytesAdded != 25 || history[0].BytesScanned != 250 {
			t.Errorf("fallback day bytes = (%d, %d), want (25, 250)",
				history[0].BytesAdded, history[0].BytesScanned)
		}
		if got := statusCount(1, v1.OperationStatus_STATUS_SUCCESS); got != 1 {
			t.Errorf("deduplicated day success count = %d, want 1", got)
		}
		if got := statusCount(2, v1.OperationStatus_STATUS_SUCCESS); got != 0 {
			t.Errorf("forgotten snapshot success count = %d, want 0", got)
		}
		if summary.BackupsSuccessLast_30Days != 2 {
			t.Errorf("success count = %d, want 2", summary.BackupsSuccessLast_30Days)
		}
		if summary.BytesAddedLast_30Days != 25 || summary.BytesScannedLast_30Days != 250 {
			t.Errorf("summary bytes = (%d, %d), want (25, 250)",
				summary.BytesAddedLast_30Days, summary.BytesScannedLast_30Days)
		}
		if summary.BytesAddedAvg != 12 || summary.BytesScannedAvg != 125 {
			t.Errorf("average bytes = (%d, %d), want (12, 125)",
				summary.BytesAddedAvg, summary.BytesScannedAvg)
		}
		if summary.ProtectedBytes != 250 {
			t.Errorf("protected bytes = %d, want 250", summary.ProtectedBytes)
		}
		if summary.TotalSnapshots != 2 {
			t.Errorf("total snapshots = %d, want 2", summary.TotalSnapshots)
		}
		if len(summary.RecentBackups.Status) != 2 ||
			summary.RecentBackups.Status[1] != v1.OperationStatus_STATUS_SUCCESS ||
			summary.RecentBackups.FlowId[1] != 100 ||
			summary.RecentBackups.BytesAdded[1] != 25 {
			t.Errorf("fallback chart entry = %+v, want successful flow 100 with 25 bytes added",
				summary.RecentBackups)
		}

		again := acc.finalize("test", atNoon(2), 0)
		if !reflect.DeepEqual(summary, again) {
			t.Error("finalize mutated the accumulator")
		}
	})

	t.Run("retains multiple unmatched snapshots per plan across failed backups and keeps newest-first order", func(t *testing.T) {
		acc := newSummaryAcc(day(0))

		// Failed backup with empty SnapshotId must NOT drop unmatched snapshots on the same plan.
		acc.observeBackup(&v1.Operation{
			PlanId:          "test-plan",
			FlowId:          3,
			Status:          v1.OperationStatus_STATUS_ERROR,
			UnixTimeStartMs: atNoon(3).UnixMilli(),
			UnixTimeEndMs:   atNoon(3).Add(time.Minute).UnixMilli(),
		}, &v1.OperationBackup{})
		// Older unmatched snapshot observed before newer unmatched snapshot (order-independent).
		acc.observeIndexedSnapshot(&v1.Operation{
			PlanId:        "test-plan",
			FlowId:        1,
			UnixTimeEndMs: atNoon(1).Add(time.Minute).UnixMilli(),
		}, &v1.OperationIndexSnapshot{
			Snapshot: &v1.ResticSnapshot{
				Id:         "ext-older",
				UnixTimeMs: atNoon(1).UnixMilli(),
				Summary:    &v1.SnapshotSummary{DataAdded: 10, TotalBytesProcessed: 100},
			},
		})
		acc.observeIndexedSnapshot(&v1.Operation{
			PlanId:        "test-plan",
			FlowId:        4,
			UnixTimeEndMs: atNoon(4).Add(time.Minute).UnixMilli(),
		}, &v1.OperationIndexSnapshot{
			Snapshot: &v1.ResticSnapshot{
				Id:         "ext-newer",
				UnixTimeMs: atNoon(4).UnixMilli(),
				Summary:    &v1.SnapshotSummary{DataAdded: 20, TotalBytesProcessed: 400},
			},
		})
		// Duplicate index op for ext-newer must not double count.
		acc.observeIndexedSnapshot(&v1.Operation{
			PlanId:        "test-plan",
			FlowId:        40,
			UnixTimeEndMs: atNoon(4).Add(time.Minute).UnixMilli(),
		}, &v1.OperationIndexSnapshot{
			Snapshot: &v1.ResticSnapshot{
				Id:         "ext-newer",
				UnixTimeMs: atNoon(4).UnixMilli(),
			},
		})
		acc.resolve(nil)

		summary := acc.finalize("test", atNoon(4), 0)
		if summary.BackupsSuccessLast_30Days != 2 || summary.BackupsFailed_30Days != 1 {
			t.Errorf("got success=%d failed=%d, want 2/1",
				summary.BackupsSuccessLast_30Days, summary.BackupsFailed_30Days)
		}
		if summary.TotalSnapshots != 2 || summary.ProtectedBytes != 400 {
			t.Errorf("got totalSnapshots=%d protectedBytes=%d, want 2/400",
				summary.TotalSnapshots, summary.ProtectedBytes)
		}
		if !reflect.DeepEqual(summary.RecentBackups.FlowId, []int64{4, 3, 1}) {
			t.Errorf("recent_backups flow order = %v, want [4 3 1]", summary.RecentBackups.FlowId)
		}
	})

	t.Run("caps recent_backups at summaryChartBackups and sorts newest-first with newer external snapshot", func(t *testing.T) {
		acc := newSummaryAcc(day(0))
		for i := 0; i < summaryChartBackups; i++ {
			ts := atNoon(2).Add(-time.Duration(i+1) * time.Hour).UnixMilli()
			acc.observeBackup(&v1.Operation{
				PlanId:          "test-plan",
				FlowId:          int64(i + 1),
				SnapshotId:      fmt.Sprintf("b-%d", i+1),
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: ts,
				UnixTimeEndMs:   ts + 1000,
			}, &v1.OperationBackup{})
		}
		// External snapshot is newer than all 60 Backrest backups.
		extTS := atNoon(5).UnixMilli()
		acc.observeIndexedSnapshot(&v1.Operation{
			PlanId:        "test-plan",
			FlowId:        999,
			UnixTimeEndMs: extTS + 1000,
		}, &v1.OperationIndexSnapshot{
			Snapshot: &v1.ResticSnapshot{
				Id:         "ext-newest",
				UnixTimeMs: extTS,
				Summary:    &v1.SnapshotSummary{TotalBytesProcessed: 777},
			},
		})
		acc.resolve(nil)

		s := acc.finalize("test", atNoon(5), 0)
		if len(s.RecentBackups.FlowId) != summaryChartBackups {
			t.Fatalf("expected %d chart entries, got %d", summaryChartBackups, len(s.RecentBackups.FlowId))
		}
		if s.RecentBackups.FlowId[0] != 999 || s.RecentBackups.TimestampMs[0] != extTS {
			t.Errorf("expected newest external snapshot first in RecentBackups, got flow=%d ts=%d",
				s.RecentBackups.FlowId[0], s.RecentBackups.TimestampMs[0])
		}
		if s.ProtectedBytes != 777 {
			t.Errorf("expected ProtectedBytes=777, got %d", s.ProtectedBytes)
		}
	})

	t.Run("tracks pre-window unmatched snapshot as newest staleness anchor regardless of order", func(t *testing.T) {
		cutoff := day(0)
		acc := newSummaryAcc(cutoff)
		// Pre-window Backrest backup at day(-10), observed first.
		acc.observeBackup(&v1.Operation{
			PlanId:          "test-plan",
			FlowId:          1,
			SnapshotId:      "old-b",
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: atNoon(-10).UnixMilli(),
			UnixTimeEndMs:   atNoon(-10).Add(time.Minute).UnixMilli(),
		}, &v1.OperationBackup{
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 100},
			}},
		})
		// Newer pre-window external snapshot at day(-2).
		acc.observeIndexedSnapshot(&v1.Operation{
			PlanId:        "test-plan",
			FlowId:        2,
			UnixTimeEndMs: atNoon(-2).Add(time.Minute).UnixMilli(),
		}, &v1.OperationIndexSnapshot{
			Snapshot: &v1.ResticSnapshot{
				Id:         "pre-ext",
				UnixTimeMs: atNoon(-2).UnixMilli(),
				Summary:    &v1.SnapshotSummary{TotalBytesProcessed: 555},
			},
		})
		acc.resolve(nil)

		// At day(0) 12:00, day(-2) 12:00 is 48h old -> within 72h allowed staleness, whereas day(-10) would be overdue.
		s := acc.finalize("test", atNoon(0), 72*time.Hour)
		if !acc.reachedCutoff {
			t.Fatal("expected reachedCutoff=true")
		}
		if s.ProtectedBytes != 555 {
			t.Errorf("expected ProtectedBytes=555 from newer pre-window snapshot, got %d", s.ProtectedBytes)
		}
		if s.HistoryLast_30Days[0].Overdue {
			t.Error("expected day(0) not overdue because newer pre-window snapshot at day(-2) is within 72h")
		}
	})
}

func TestSummaryAllSnapshotsForgottenZeroesProtectedBytes(t *testing.T) {
	now := time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC)
	cutoff := localMidnight(now).AddDate(0, 0, -(summaryHistoryDays - 1))

	t.Run("all indexed snapshots forgotten zeroes ProtectedBytes and TotalSnapshots without resurrecting stats", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		for i, snapID := range []string{"s2", "s1"} {
			ts := now.AddDate(0, 0, -i).UnixMilli()
			acc.observeBackup(&v1.Operation{
				PlanId:          "p1",
				FlowId:          int64(2 - i),
				SnapshotId:      snapID,
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: ts,
				UnixTimeEndMs:   ts + 1000,
			}, &v1.OperationBackup{
				LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
					Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 8192, DataAdded: 512},
				}},
			})
			acc.observeIndexedSnapshot(&v1.Operation{
				PlanId:     "p1",
				SnapshotId: snapID,
			}, &v1.OperationIndexSnapshot{
				Forgot:   true,
				Snapshot: &v1.ResticSnapshot{Id: snapID, UnixTimeMs: ts},
			})
		}
		// Pass non-nil stale repoStats to verify it is NOT resurrected when all snapshots were forgotten.
		acc.resolve(&v1.RepoStats{TotalSize: 999999, SnapshotCount: 9})

		s := acc.finalize("repo1", now, 0)
		if s.ProtectedBytes != 0 {
			t.Errorf("ProtectedBytes = %d, want 0 when all snapshots are forgotten", s.ProtectedBytes)
		}
		if s.TotalSnapshots != 0 {
			t.Errorf("TotalSnapshots = %d, want 0 when all snapshots are forgotten", s.TotalSnapshots)
		}
		if s.BackupsSuccessLast_30Days != 2 {
			t.Errorf("BackupsSuccessLast_30Days = %d, want 2 (history preserved)", s.BackupsSuccessLast_30Days)
		}
		if len(s.RecentBackups.GetTimestampMs()) != 2 {
			t.Errorf("RecentBackups len = %d, want 2 (recent backups preserved)", len(s.RecentBackups.GetTimestampMs()))
		}
		if len(s.HistoryLast_30Days) != 2 {
			t.Errorf("HistoryLast_30Days len = %d, want 2", len(s.HistoryLast_30Days))
		}
	})

	t.Run("newest backup forgotten falls back to newest active snapshot for ProtectedBytes", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		// Newer backup (today): forgotten.
		acc.observeBackup(&v1.Operation{
			PlanId:          "p1",
			FlowId:          2,
			SnapshotId:      "snap-new",
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: now.UnixMilli(),
			UnixTimeEndMs:   now.UnixMilli() + 1000,
		}, &v1.OperationBackup{
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 9000},
			}},
		})
		acc.observeIndexedSnapshot(&v1.Operation{PlanId: "p1"}, &v1.OperationIndexSnapshot{
			Forgot:   true,
			Snapshot: &v1.ResticSnapshot{Id: "snap-new", UnixTimeMs: now.UnixMilli()},
		})
		// Duplicate non-forgotten index entry for the forgotten snap-new must remain forgotten.
		acc.observeIndexedSnapshot(&v1.Operation{PlanId: "p1"}, &v1.OperationIndexSnapshot{
			Forgot:   false,
			Snapshot: &v1.ResticSnapshot{Id: "snap-new", UnixTimeMs: now.UnixMilli()},
		})

		// Older backup (yesterday): still active.
		acc.observeBackup(&v1.Operation{
			PlanId:          "p1",
			FlowId:          1,
			SnapshotId:      "snap-old",
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: now.AddDate(0, 0, -1).UnixMilli(),
			UnixTimeEndMs:   now.AddDate(0, 0, -1).UnixMilli() + 1000,
		}, &v1.OperationBackup{
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 4500},
			}},
		})
		acc.observeIndexedSnapshot(&v1.Operation{PlanId: "p1"}, &v1.OperationIndexSnapshot{
			Forgot:   false,
			Snapshot: &v1.ResticSnapshot{Id: "snap-old", UnixTimeMs: now.AddDate(0, 0, -1).UnixMilli()},
		})
		acc.resolve(nil)

		s := acc.finalize("p1", now, 0)
		if s.TotalSnapshots != 1 {
			t.Errorf("TotalSnapshots = %d, want 1", s.TotalSnapshots)
		}
		if s.ProtectedBytes != 4500 {
			t.Errorf("ProtectedBytes = %d, want 4500 from newest active snapshot", s.ProtectedBytes)
		}
	})

	t.Run("active indexed snapshots without summary bytes fall back to repo stats TotalSize", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		acc.observeIndexedSnapshot(&v1.Operation{
			PlanId: "_unassociated_",
			FlowId: 1,
		}, &v1.OperationIndexSnapshot{
			Snapshot: &v1.ResticSnapshot{
				Id:         "legacy-ext-snap",
				UnixTimeMs: now.UnixMilli(),
			},
		})
		acc.resolve(&v1.RepoStats{TotalSize: 123456, SnapshotCount: 99})

		s := acc.finalize("repo1", now, 0)
		if s.TotalSnapshots != 1 {
			t.Errorf("TotalSnapshots = %d, want 1 from active indexed snapshots", s.TotalSnapshots)
		}
		if s.ProtectedBytes != 123456 {
			t.Errorf("ProtectedBytes = %d, want 123456 from repo stats fallback", s.ProtectedBytes)
		}
	})

	t.Run("post-GC all OperationBackup ops SnapshotForgot=true with zero index ops zeroes ProtectedBytes without resurrecting stats", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		for i := 0; i < 2; i++ {
			ts := now.AddDate(0, 0, -i).UnixMilli()
			acc.observeBackup(&v1.Operation{
				PlanId:          "p1",
				FlowId:          int64(2 - i),
				SnapshotId:      fmt.Sprintf("%064x", i+1),
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: ts,
				UnixTimeEndMs:   ts + 1000,
			}, &v1.OperationBackup{
				SnapshotForgot: true,
				LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
					Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 8192, DataAdded: 512},
				}},
			})
		}
		acc.resolve(&v1.RepoStats{TotalSize: 999999, SnapshotCount: 9})

		s := acc.finalize("repo1", now, 0)
		if s.ProtectedBytes != 0 || s.TotalSnapshots != 0 {
			t.Errorf("got ProtectedBytes=%d TotalSnapshots=%d, want 0/0 after post-GC full forget", s.ProtectedBytes, s.TotalSnapshots)
		}
		if s.BackupsSuccessLast_30Days != 2 {
			t.Errorf("BackupsSuccessLast_30Days = %d, want 2 (history preserved)", s.BackupsSuccessLast_30Days)
		}
		if len(s.RecentBackups.GetTimestampMs()) != 2 {
			t.Errorf("RecentBackups len = %d, want 2", len(s.RecentBackups.GetTimestampMs()))
		}
		if len(s.HistoryLast_30Days) != 2 {
			t.Errorf("HistoryLast_30Days len = %d, want 2", len(s.HistoryLast_30Days))
		}
	})

	t.Run("post-GC newer SnapshotForgot=true and older SnapshotForgot=false with zero index ops picks active backup", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		// Newer backup (today): forgotten & GC'd.
		acc.observeBackup(&v1.Operation{
			PlanId:          "p1",
			FlowId:          2,
			SnapshotId:      fmt.Sprintf("%064x", 2),
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: now.UnixMilli(),
			UnixTimeEndMs:   now.UnixMilli() + 1000,
		}, &v1.OperationBackup{
			SnapshotForgot: true,
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 9000},
			}},
		})
		// Older backup (yesterday): still active.
		acc.observeBackup(&v1.Operation{
			PlanId:          "p1",
			FlowId:          1,
			SnapshotId:      fmt.Sprintf("%064x", 1),
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: now.AddDate(0, 0, -1).UnixMilli(),
			UnixTimeEndMs:   now.AddDate(0, 0, -1).UnixMilli() + 1000,
		}, &v1.OperationBackup{
			SnapshotForgot: false,
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 3300},
			}},
		})
		acc.resolve(nil)

		s := acc.finalize("p1", now, 0)
		if s.ProtectedBytes != 3300 {
			t.Errorf("ProtectedBytes = %d, want 3300 from active backup", s.ProtectedBytes)
		}
	})
}

func TestGetSummaryDashboardExternalStatsForgottenAndUnmatchedIntegration(t *testing.T) {
	t.Parallel()

	extRepoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	mixedRepoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	prunedRepoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1,
		Instance: "test",
		Repos: []*v1.Repo{
			{Id: "external-only", Guid: extRepoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
			{Id: "mixed-repo", Guid: mixedRepoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
			{Id: "pruned-repo", Guid: prunedRepoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
		},
		Plans: []*v1.Plan{
			{Id: "active-plan", Repo: "mixed-repo", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}},
			{Id: "pruned-plan", Repo: "pruned-repo", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}},
		},
	}))

	now := time.Now()
	midnight := localMidnight(now)

	// 1. external-only (#1257): older successful stats (5MB, 42 snaps), followed by a newer failed stats op,
	// plus check/prune/forget ops. Only the newest successful stats op should be used, and maintenance ops
	// must NOT populate 30d backup history.
	addOp := func(op *v1.Operation) {
		t.Helper()
		if err := sut.oplog.Add(op); err != nil {
			t.Fatalf("oplog.Add() error = %v", err)
		}
	}
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "external-only",
		RepoGuid:        extRepoGUID,
		PlanId:          "_system_",
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-2 * time.Hour).UnixMilli(),
		UnixTimeEndMs:   now.Add(-2*time.Hour + 5*time.Second).UnixMilli(),
		Op: &v1.Operation_OperationStats{OperationStats: &v1.OperationStats{
			Stats: &v1.RepoStats{TotalSize: 5_000_000, SnapshotCount: 42},
		}},
	})
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "external-only",
		RepoGuid:        extRepoGUID,
		PlanId:          "_system_",
		Status:          v1.OperationStatus_STATUS_ERROR,
		UnixTimeStartMs: now.Add(-1 * time.Hour).UnixMilli(),
		UnixTimeEndMs:   now.Add(-1*time.Hour + 5*time.Second).UnixMilli(),
		Op: &v1.Operation_OperationStats{OperationStats: &v1.OperationStats{
			Stats: &v1.RepoStats{TotalSize: 1, SnapshotCount: 1},
		}},
	})
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "external-only",
		RepoGuid:        extRepoGUID,
		PlanId:          "_system_",
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-30 * time.Minute).UnixMilli(),
		UnixTimeEndMs:   now.Add(-29 * time.Minute).UnixMilli(),
		Op:              &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}},
	})
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "external-only",
		RepoGuid:        extRepoGUID,
		PlanId:          "_system_",
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-20 * time.Minute).UnixMilli(),
		UnixTimeEndMs:   now.Add(-19 * time.Minute).UnixMilli(),
		Op:              &v1.Operation_OperationPrune{OperationPrune: &v1.OperationPrune{}},
	})

	// 2. mixed-repo (#1307): Backrest backup for active-plan + untagged external snapshot on mixed-repo.
	planSnap1 := fmt.Sprintf("%064x", 1)
	extSnap2 := fmt.Sprintf("%064x", 2)
	prunedSnap := fmt.Sprintf("%064x", 3)

	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "mixed-repo",
		RepoGuid:        mixedRepoGUID,
		PlanId:          "active-plan",
		FlowId:          10,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: midnight.Add(-22 * time.Hour).UnixMilli(),
		UnixTimeEndMs:   midnight.Add(-22*time.Hour + time.Minute).UnixMilli(),
		SnapshotId:      planSnap1,
		Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{SnapshotId: planSnap1, TotalBytesProcessed: 2000, DataAdded: 200},
			}},
		}},
	})
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "mixed-repo",
		RepoGuid:        mixedRepoGUID,
		PlanId:          "active-plan",
		FlowId:          10,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: midnight.Add(-22 * time.Hour).UnixMilli(),
		UnixTimeEndMs:   midnight.Add(-22*time.Hour + time.Minute).UnixMilli(),
		SnapshotId:      planSnap1,
		Op: &v1.Operation_OperationIndexSnapshot{OperationIndexSnapshot: &v1.OperationIndexSnapshot{
			Snapshot: &v1.ResticSnapshot{Id: planSnap1, UnixTimeMs: midnight.Add(-22 * time.Hour).UnixMilli()},
		}},
	})
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "mixed-repo",
		RepoGuid:        mixedRepoGUID,
		PlanId:          "_unassociated_",
		FlowId:          11,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: midnight.Add(3 * time.Hour).UnixMilli(),
		UnixTimeEndMs:   midnight.Add(3*time.Hour + time.Minute).UnixMilli(),
		SnapshotId:      extSnap2,
		Op: &v1.Operation_OperationIndexSnapshot{OperationIndexSnapshot: &v1.OperationIndexSnapshot{
			Snapshot: &v1.ResticSnapshot{
				Id:         extSnap2,
				UnixTimeMs: midnight.Add(3 * time.Hour).UnixMilli(),
				Summary:    &v1.SnapshotSummary{TotalBytesProcessed: 3500, DataAdded: 350},
			},
		}},
	})

	// 3. pruned-repo / pruned-plan (#1379): backup + forgotten index op + stale stats op.
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "pruned-repo",
		RepoGuid:        prunedRepoGUID,
		PlanId:          "pruned-plan",
		FlowId:          20,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-3 * time.Hour).UnixMilli(),
		UnixTimeEndMs:   now.Add(-3*time.Hour + time.Minute).UnixMilli(),
		SnapshotId:      prunedSnap,
		Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{SnapshotId: prunedSnap, TotalBytesProcessed: 9000, DataAdded: 900},
			}},
		}},
	})
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "pruned-repo",
		RepoGuid:        prunedRepoGUID,
		PlanId:          "pruned-plan",
		FlowId:          20,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-2 * time.Hour).UnixMilli(),
		UnixTimeEndMs:   now.Add(-2 * time.Hour).UnixMilli(),
		SnapshotId:      prunedSnap,
		Op: &v1.Operation_OperationIndexSnapshot{OperationIndexSnapshot: &v1.OperationIndexSnapshot{
			Forgot:   true,
			Snapshot: &v1.ResticSnapshot{Id: prunedSnap, UnixTimeMs: now.Add(-3 * time.Hour).UnixMilli()},
		}},
	})
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "pruned-repo",
		RepoGuid:        prunedRepoGUID,
		PlanId:          "_system_",
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-1 * time.Hour).UnixMilli(),
		UnixTimeEndMs:   now.Add(-1 * time.Hour).UnixMilli(),
		Op: &v1.Operation_OperationStats{OperationStats: &v1.OperationStats{
			Stats: &v1.RepoStats{TotalSize: 9000, SnapshotCount: 1},
		}},
	})

	resp, err := sut.uiHandler.GetSummaryDashboard(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard() error = %v", err)
	}

	findSummary := func(list []*v1.SummaryDashboardResponse_Summary, id string) *v1.SummaryDashboardResponse_Summary {
		for _, s := range list {
			if s.Id == id {
				return s
			}
		}
		t.Fatalf("missing summary %q", id)
		return nil
	}

	extRepo := findSummary(resp.Msg.RepoSummaries, "external-only")
	if extRepo.ProtectedBytes != 5_000_000 || extRepo.TotalSnapshots != 42 {
		t.Errorf("external-only: got ProtectedBytes=%d TotalSnapshots=%d, want 5000000/42",
			extRepo.ProtectedBytes, extRepo.TotalSnapshots)
	}
	if len(extRepo.RecentBackups.GetTimestampMs()) != 0 {
		t.Errorf("external-only: expected 0 RecentBackups, got %d", len(extRepo.RecentBackups.GetTimestampMs()))
	}
	for i, b := range extRepo.HistoryLast_30Days {
		if len(b.StatusCounts) != 0 {
			t.Errorf("external-only day %d: maintenance ops must not populate status counts, got %+v", i, b.StatusCounts)
		}
	}

	mixedRepo := findSummary(resp.Msg.RepoSummaries, "mixed-repo")
	if mixedRepo.BackupsSuccessLast_30Days != 2 || mixedRepo.TotalSnapshots != 2 || mixedRepo.ProtectedBytes != 3500 {
		t.Errorf("mixed-repo: got success=%d snaps=%d protected=%d, want 2/2/3500",
			mixedRepo.BackupsSuccessLast_30Days, mixedRepo.TotalSnapshots, mixedRepo.ProtectedBytes)
	}
	activePlan := findSummary(resp.Msg.PlanSummaries, "active-plan")
	if activePlan.BackupsSuccessLast_30Days != 1 || activePlan.TotalSnapshots != 1 || activePlan.ProtectedBytes != 2000 {
		t.Errorf("active-plan: got success=%d snaps=%d protected=%d, want 1/1/2000",
			activePlan.BackupsSuccessLast_30Days, activePlan.TotalSnapshots, activePlan.ProtectedBytes)
	}

	for _, s := range []*v1.SummaryDashboardResponse_Summary{
		findSummary(resp.Msg.PlanSummaries, "pruned-plan"),
		findSummary(resp.Msg.RepoSummaries, "pruned-repo"),
	} {
		if s.ProtectedBytes != 0 || s.TotalSnapshots != 0 {
			t.Errorf("%s: got ProtectedBytes=%d TotalSnapshots=%d, want 0/0", s.Id, s.ProtectedBytes, s.TotalSnapshots)
		}
		if s.BackupsSuccessLast_30Days != 1 || len(s.RecentBackups.GetTimestampMs()) != 1 {
			t.Errorf("%s: expected 1 30d success and 1 recent backup preserved, got %d/%d",
				s.Id, s.BackupsSuccessLast_30Days, len(s.RecentBackups.GetTimestampMs()))
		}
	}
}

func TestGetSummaryDashboardSharedRepoPostGCPlanIsolation(t *testing.T) {
	t.Parallel()

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1,
		Instance: "test",
		Repos: []*v1.Repo{
			{Id: "shared-repo", Guid: repoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
		},
		Plans: []*v1.Plan{
			{Id: "plan-a", Repo: "shared-repo", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}},
			{Id: "plan-b", Repo: "shared-repo", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}},
		},
	}))

	now := time.Now()
	addOp := func(op *v1.Operation) {
		t.Helper()
		if err := sut.oplog.Add(op); err != nil {
			t.Fatalf("oplog.Add() error = %v", err)
		}
	}

	snapA := fmt.Sprintf("%064x", 101)
	snapB := fmt.Sprintf("%064x", 102)

	// plan-b: active snapshot from 2 hours ago.
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "shared-repo",
		RepoGuid:        repoGUID,
		PlanId:          "plan-b",
		FlowId:          1,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-2 * time.Hour).UnixMilli(),
		UnixTimeEndMs:   now.Add(-2*time.Hour + time.Minute).UnixMilli(),
		SnapshotId:      snapB,
		Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{SnapshotId: snapB, TotalBytesProcessed: 4200, DataAdded: 400},
			}},
		}},
	})
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "shared-repo",
		RepoGuid:        repoGUID,
		PlanId:          "plan-b",
		FlowId:          1,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-2 * time.Hour).UnixMilli(),
		UnixTimeEndMs:   now.Add(-2*time.Hour + time.Minute).UnixMilli(),
		SnapshotId:      snapB,
		Op: &v1.Operation_OperationIndexSnapshot{OperationIndexSnapshot: &v1.OperationIndexSnapshot{
			Snapshot: &v1.ResticSnapshot{Id: snapB, UnixTimeMs: now.Add(-2 * time.Hour).UnixMilli()},
		}},
	})

	// plan-a: newer backup (1 hour ago) whose snapshot was forgotten AND GC'd (no index op remains).
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "shared-repo",
		RepoGuid:        repoGUID,
		PlanId:          "plan-a",
		FlowId:          2,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-1 * time.Hour).UnixMilli(),
		UnixTimeEndMs:   now.Add(-1*time.Hour + time.Minute).UnixMilli(),
		SnapshotId:      snapA,
		Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{
			SnapshotForgot: true,
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{SnapshotId: snapA, TotalBytesProcessed: 9900, DataAdded: 900},
			}},
		}},
	})

	// Stale stats op on shared-repo must not resurrect plan-a or override plan-b.
	addOp(&v1.Operation{
		InstanceId:      "test",
		RepoId:          "shared-repo",
		RepoGuid:        repoGUID,
		PlanId:          "_system_",
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-30 * time.Minute).UnixMilli(),
		UnixTimeEndMs:   now.Add(-30 * time.Minute).UnixMilli(),
		Op: &v1.Operation_OperationStats{OperationStats: &v1.OperationStats{
			Stats: &v1.RepoStats{TotalSize: 9900, SnapshotCount: 2},
		}},
	})

	resp, err := sut.uiHandler.GetSummaryDashboard(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard() error = %v", err)
	}

	findSummary := func(list []*v1.SummaryDashboardResponse_Summary, id string) *v1.SummaryDashboardResponse_Summary {
		for _, s := range list {
			if s.Id == id {
				return s
			}
		}
		t.Fatalf("missing summary %q", id)
		return nil
	}

	planA := findSummary(resp.Msg.PlanSummaries, "plan-a")
	if planA.ProtectedBytes != 0 || planA.TotalSnapshots != 0 {
		t.Errorf("plan-a: expected ProtectedBytes=0 TotalSnapshots=0 after forget+GC, got %d/%d",
			planA.ProtectedBytes, planA.TotalSnapshots)
	}
	if planA.BackupsSuccessLast_30Days != 1 || len(planA.RecentBackups.GetTimestampMs()) != 1 {
		t.Errorf("plan-a: expected 30d history preserved (1/1), got %d/%d",
			planA.BackupsSuccessLast_30Days, len(planA.RecentBackups.GetTimestampMs()))
	}

	planB := findSummary(resp.Msg.PlanSummaries, "plan-b")
	if planB.ProtectedBytes != 4200 || planB.TotalSnapshots != 1 {
		t.Errorf("plan-b: expected ProtectedBytes=4200 TotalSnapshots=1, got %d/%d",
			planB.ProtectedBytes, planB.TotalSnapshots)
	}

	repo := findSummary(resp.Msg.RepoSummaries, "shared-repo")
	if repo.ProtectedBytes != 4200 || repo.TotalSnapshots != 1 {
		t.Errorf("shared-repo: expected ProtectedBytes=4200 TotalSnapshots=1, got %d/%d",
			repo.ProtectedBytes, repo.TotalSnapshots)
	}
}

func TestGetSummaryDashboard_MultiplePendingReposIsolated(t *testing.T) {
	t.Parallel()

	activeGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Modno:    1,
		Instance: "dash-pending-test",
		Repos: []*v1.Repo{
			{Id: "pending-a", Uri: filepath.Join(t.TempDir(), "pending-a"), Guid: "", Password: "pw", Flags: []string{"--no-cache"}},
			{Id: "pending-b", Uri: filepath.Join(t.TempDir(), "pending-b"), Guid: "", Password: "pw", Flags: []string{"--no-cache"}},
			{Id: "active-r", Uri: filepath.Join(t.TempDir(), "active-r"), Guid: activeGUID, Password: "pw", Flags: []string{"--no-cache"}},
		},
		Plans: []*v1.Plan{
			{Id: "plan-pending-a", Repo: "pending-a", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}},
			{Id: "plan-pending-b", Repo: "pending-b", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}},
			{Id: "plan-active", Repo: "active-r", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}},
		},
	}))

	now := time.Now()
	addOp := func(op *v1.Operation) {
		t.Helper()
		if err := sut.oplog.Add(op); err != nil {
			t.Fatalf("oplog.Add: %v", err)
		}
	}

	// Seed empty-GUID OperationInitialize ops for both pending repos.
	for _, repoID := range []string{"pending-a", "pending-b"} {
		addOp(&v1.Operation{
			InstanceId:      "dash-pending-test",
			RepoId:          repoID,
			RepoGuid:        "",
			PlanId:          tasks.PlanForSystemTasks,
			Status:          v1.OperationStatus_STATUS_ERROR,
			UnixTimeStartMs: now.Add(-10 * time.Minute).UnixMilli(),
			UnixTimeEndMs:   now.Add(-10 * time.Minute).UnixMilli(),
			Op:              &v1.Operation_OperationInitialize{OperationInitialize: &v1.OperationInitialize{}},
		})
	}

	// Seed real backup + stats operations on active-r.
	snapID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	addOp(&v1.Operation{
		InstanceId:      "dash-pending-test",
		RepoId:          "active-r",
		RepoGuid:        activeGUID,
		PlanId:          "plan-active",
		FlowId:          1,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-time.Hour).UnixMilli(),
		UnixTimeEndMs:   now.Add(-time.Hour + time.Minute).UnixMilli(),
		SnapshotId:      snapID,
		Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{SnapshotId: snapID, TotalBytesProcessed: 8192, DataAdded: 1024},
			}},
		}},
	})
	addOp(&v1.Operation{
		InstanceId:      "dash-pending-test",
		RepoId:          "active-r",
		RepoGuid:        activeGUID,
		PlanId:          tasks.PlanForSystemTasks,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: now.Add(-30 * time.Minute).UnixMilli(),
		UnixTimeEndMs:   now.Add(-30 * time.Minute).UnixMilli(),
		Op: &v1.Operation_OperationStats{OperationStats: &v1.OperationStats{
			Stats: &v1.RepoStats{TotalSize: 8192, SnapshotCount: 1},
		}},
	})

	resp, err := sut.uiHandler.GetSummaryDashboard(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard() error = %v", err)
	}
	if len(resp.Msg.RepoSummaries) != 3 {
		t.Fatalf("expected 3 repo summaries, got %d", len(resp.Msg.RepoSummaries))
	}

	byID := make(map[string]*v1.SummaryDashboardResponse_Summary, len(resp.Msg.RepoSummaries))
	for _, s := range resp.Msg.RepoSummaries {
		byID[s.Id] = s
	}
	for _, pendingID := range []string{"pending-a", "pending-b"} {
		s := byID[pendingID]
		if s == nil {
			t.Fatalf("missing summary for %q", pendingID)
		}
		if s.ProtectedBytes != 0 || s.TotalSnapshots != 0 || s.BackupsSuccessLast_30Days != 0 || s.BackupsFailed_30Days != 0 {
			t.Errorf("%s: expected zeroed summary, got %+v", pendingID, s)
		}
	}
	active := byID["active-r"]
	if active == nil {
		t.Fatal("missing summary for active-r")
	}
	if active.ProtectedBytes != 8192 || active.BackupsSuccessLast_30Days != 1 {
		t.Errorf("active-r: expected ProtectedBytes=8192 BackupsSuccess=1, got %+v", active)
	}
}

func TestSummaryAccMidnightDSTAndNextBackupMin(t *testing.T) {
	t.Parallel()
	for _, z := range []struct {
		tz   string
		y, d int
		m    time.Month
	}{
		{"Africa/Cairo", 2026, 28, time.April},
		{"America/Havana", 2026, 12, time.March},
	} {
		loc, err := time.LoadLocation(z.tz)
		if err != nil {
			t.Skipf("timezone %s unavailable: %v", z.tz, err)
		}
		now := time.Date(z.y, z.m, z.d, 15, 0, 0, 0, loc)
		cutoffDay := calendarDay(now).AddDate(0, 0, -(summaryHistoryDays - 1))
		acc := newSummaryAcc(localStartOfDay(cutoffDay, loc))
		acc.reachedCutoff = true
		for d := cutoffDay; !d.After(calendarDay(now)); d = d.AddDate(0, 0, 1) {
			noon := time.Date(d.Year(), d.Month(), d.Day(), 12, 0, 0, 0, loc)
			acc.observeBackup(&v1.Operation{FlowId: noon.Unix(), Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: noon.UnixMilli(), UnixTimeEndMs: noon.Add(time.Minute).UnixMilli()}, &v1.OperationBackup{LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 100, DataAdded: 10}}}})
		}
		acc.resolve(nil)
		s := acc.finalize("plan-dst", now, 30*time.Hour)
		if len(s.HistoryLast_30Days) != summaryHistoryDays {
			t.Fatalf("%s: got %d buckets, want %d", z.tz, len(s.HistoryLast_30Days), summaryHistoryDays)
		}
		seen := make(map[int64]bool, summaryHistoryDays)
		for i, b := range s.HistoryLast_30Days {
			if seen[b.TimestampMs] || b.Overdue || len(b.StatusCounts) != 1 || b.StatusCounts[0].Status != v1.OperationStatus_STATUS_SUCCESS {
				t.Fatalf("%s day %d: ts=%d overdue=%v counts=%+v", z.tz, i, b.TimestampMs, b.Overdue, b.StatusCounts)
			}
			seen[b.TimestampMs] = true
		}
	}
	now := time.Date(2026, 6, 30, 12, 0, 0, 0, time.UTC)
	acc := newSummaryAcc(calendarDay(now).AddDate(0, 0, -(summaryHistoryDays - 1)))
	earlier, later := now.Add(time.Hour).UnixMilli(), now.Add(3*time.Hour).UnixMilli()
	acc.observeBackup(&v1.Operation{Status: v1.OperationStatus_STATUS_PENDING, UnixTimeStartMs: earlier}, &v1.OperationBackup{})
	acc.observeBackup(&v1.Operation{Status: v1.OperationStatus_STATUS_PENDING, UnixTimeStartMs: later}, &v1.OperationBackup{})
	if got := acc.finalize("plan", now, 0).NextBackupTimeMs; got != earlier {
		t.Fatalf("NextBackupTimeMs=%d, want %d", got, earlier)
	}
}
