package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
		acc.observe(&v1.Operation{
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
		acc.observe(&v1.Operation{
			FlowId:          2,
			Status:          v1.OperationStatus_STATUS_PENDING,
			UnixTimeStartMs: now.AddDate(0, 0, -35).UnixMilli(),
		}, &v1.OperationBackup{})
		// Real pre-window OK backup (45 days ago): sets protected_bytes and appears in recent_backups.
		acc.observe(&v1.Operation{
			FlowId:          3,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: now.AddDate(0, 0, -45).UnixMilli(),
			UnixTimeEndMs:   now.AddDate(0, 0, -45).Add(2 * time.Minute).UnixMilli(),
		}, &v1.OperationBackup{
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 4200, DataAdded: 123},
			}},
		})

		s := acc.finalize("plan", now, 0)
		if s.NextBackupTimeMs != 0 {
			t.Errorf("expected NextBackupTimeMs=0 for stale pre-window pending op, got %d", s.NextBackupTimeMs)
		}
		if s.ProtectedBytes != 4200 {
			t.Errorf("expected ProtectedBytes=4200, got %d", s.ProtectedBytes)
		}
		if len(s.RecentBackups.FlowId) != 2 || s.RecentBackups.FlowId[0] != 1 || s.RecentBackups.FlowId[1] != 3 {
			t.Errorf("expected RecentBackups flow IDs [1, 3], got %v", s.RecentBackups.FlowId)
		}
	})

	t.Run("caps recent_backups at summaryChartBackups across pre-window ops", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		for i := 0; i < summaryChartBackups+10; i++ {
			ts := now.AddDate(0, 0, -(40 + i)).UnixMilli()
			acc.observe(&v1.Operation{
				FlowId:          int64(i + 1),
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: ts,
				UnixTimeEndMs:   ts + 1000,
			}, &v1.OperationBackup{})
		}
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
			acc.observe(&v1.Operation{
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
			acc.observe(&v1.Operation{
				FlowId:          int64(120 - h),
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: ts,
				UnixTimeEndMs:   ts + 1000,
			}, &v1.OperationBackup{
				SnapshotForgot: h >= 24,
			})
		}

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
		st, err := sut.orch.CreateUnscheduledTask(task, tasks.TaskPriorityDefault, now)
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
	dashResp, err := sut.handler.GetSummaryDashboard(ctx, connect.NewRequest(&emptypb.Empty{}))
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
