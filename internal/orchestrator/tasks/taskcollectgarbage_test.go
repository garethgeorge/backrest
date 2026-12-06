package tasks

import (
	"context"
	"fmt"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func addFlowOp(t *testing.T, runner *testTaskRunner, op *v1.Operation) *v1.Operation {
	t.Helper()
	require.NoError(t, runner.CreateOperation(op))
	return op
}

func makeSnapshotID(seed int) string {
	return fmt.Sprintf("%064x", seed)
}

func TestCollectGarbagePreservesRecentForgottenBackupOps(t *testing.T) {
	now := time.Now()
	repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
	plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
	cfg := newTestConfig(repo, plan)
	ls, err := logstore.NewLogStore(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = ls.Close() })

	runner := setupTestRunner(t, cfg, &fakeRepoOrchestrator{})

	// Flow 1 (10 days ago): snapshot was forgotten under retention.
	ts10d := now.AddDate(0, 0, -10).UnixMilli()
	snap10d := makeSnapshotID(1)
	backup10d := addFlowOp(t, runner, &v1.Operation{
		RepoId:          repo.Id,
		RepoGuid:        repo.Guid,
		PlanId:          plan.Id,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: ts10d,
		UnixTimeEndMs:   ts10d + 60_000,
		SnapshotId:      snap10d,
		Op: &v1.Operation_OperationBackup{
			OperationBackup: &v1.OperationBackup{
				LastStatus: &v1.BackupProgressEntry{
					Entry: &v1.BackupProgressEntry_Summary{
						Summary: &v1.BackupProgressSummary{
							SnapshotId:          snap10d,
							TotalBytesProcessed: 5000,
							DataAdded:           500,
						},
					},
				},
			},
		},
	})
	idx10d := addFlowOp(t, runner, &v1.Operation{
		RepoId:          repo.Id,
		RepoGuid:        repo.Guid,
		PlanId:          plan.Id,
		FlowId:          backup10d.FlowId,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: ts10d + 61_000,
		UnixTimeEndMs:   ts10d + 62_000,
		SnapshotId:      snap10d,
		Op: &v1.Operation_OperationIndexSnapshot{
			OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{Id: snap10d, UnixTimeMs: ts10d},
				Forgot:   true,
			},
		},
	})
	forget10d := addFlowOp(t, runner, &v1.Operation{
		RepoId:          repo.Id,
		RepoGuid:        repo.Guid,
		PlanId:          plan.Id,
		FlowId:          backup10d.FlowId,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: ts10d + 63_000,
		UnixTimeEndMs:   ts10d + 64_000,
		Op:              &v1.Operation_OperationForget{OperationForget: &v1.OperationForget{}},
	})

	// Flow 2 (today): snapshot is still active.
	tsToday := now.Add(-1 * time.Hour).UnixMilli()
	snapToday := makeSnapshotID(2)
	backupToday := addFlowOp(t, runner, &v1.Operation{
		RepoId:          repo.Id,
		RepoGuid:        repo.Guid,
		PlanId:          plan.Id,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: tsToday,
		UnixTimeEndMs:   tsToday + 60_000,
		SnapshotId:      snapToday,
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	})
	idxToday := addFlowOp(t, runner, &v1.Operation{
		RepoId:          repo.Id,
		RepoGuid:        repo.Guid,
		PlanId:          plan.Id,
		FlowId:          backupToday.FlowId,
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: tsToday + 61_000,
		UnixTimeEndMs:   tsToday + 62_000,
		SnapshotId:      snapToday,
		Op: &v1.Operation_OperationIndexSnapshot{
			OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{Id: snapToday, UnixTimeMs: tsToday},
				Forgot:   false,
			},
		},
	})

	task := NewCollectGarbageTask(ls)
	require.NoError(t, task.gcOperations(runner))

	// Forgotten OperationIndexSnapshot metadata must be GC'd.
	_, err = runner.GetOperation(idx10d.Id)
	assert.ErrorIs(t, err, oplog.ErrNotExist)

	// 10-day-old OperationBackup must be preserved with SnapshotForgot=true.
	got10d, err := runner.GetOperation(backup10d.Id)
	require.NoError(t, err)
	assert.True(t, got10d.GetOperationBackup().GetSnapshotForgot())

	// Non-snapshot flow sibling (OperationForget) within 30d stays subject to its own GC settings.
	_, err = runner.GetOperation(forget10d.Id)
	assert.NoError(t, err)

	// Active flow operations stay intact with SnapshotForgot=false.
	gotToday, err := runner.GetOperation(backupToday.Id)
	require.NoError(t, err)
	assert.False(t, gotToday.GetOperationBackup().GetSnapshotForgot())
	_, err = runner.GetOperation(idxToday.Id)
	assert.NoError(t, err)

	// Second GC pass must be idempotent and keep the 10-day-old backup.
	require.NoError(t, task.gcOperations(runner))
	got10dAgain, err := runner.GetOperation(backup10d.Id)
	require.NoError(t, err)
	assert.True(t, got10dAgain.GetOperationBackup().GetSnapshotForgot())
}

func TestCollectGarbageOldOperationsAndPreWindowAnchor(t *testing.T) {
	now := time.Now()
	repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
	plan := &v1.Plan{Id: "plan1", Repo: "repo1"}

	t.Run("deletes forgotten backups older than 31 days when newer active backup exists", func(t *testing.T) {
		runner := setupTestRunner(t, newTestConfig(repo, plan), &fakeRepoOrchestrator{})

		// Old forgotten backup (40 days ago)
		ts40d := now.AddDate(0, 0, -40).UnixMilli()
		snapOld := makeSnapshotID(10)
		backupOld := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts40d, UnixTimeEndMs: ts40d + 1000,
			SnapshotId: snapOld, Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		})
		idxOld := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id, FlowId: backupOld.FlowId,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts40d + 1000, SnapshotId: snapOld,
			Op: &v1.Operation_OperationIndexSnapshot{OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{Id: snapOld, UnixTimeMs: ts40d}, Forgot: true,
			}},
		})

		// Recent active backup (2 days ago) satisfies keepMin=1.
		ts2d := now.AddDate(0, 0, -2).UnixMilli()
		snapNew := makeSnapshotID(11)
		backupNew := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts2d, UnixTimeEndMs: ts2d + 1000,
			SnapshotId: snapNew, Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		})
		idxNew := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id, FlowId: backupNew.FlowId,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts2d + 1000, SnapshotId: snapNew,
			Op: &v1.Operation_OperationIndexSnapshot{OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{Id: snapNew, UnixTimeMs: ts2d}, Forgot: false,
			}},
		})

		require.NoError(t, NewCollectGarbageTask(nil).gcOperations(runner))

		_, err := runner.GetOperation(idxOld.Id)
		assert.ErrorIs(t, err, oplog.ErrNotExist)
		_, err = runner.GetOperation(backupOld.Id)
		assert.ErrorIs(t, err, oplog.ErrNotExist)
		_, err = runner.GetOperation(backupNew.Id)
		assert.NoError(t, err)
		_, err = runner.GetOperation(idxNew.Id)
		assert.NoError(t, err)
	})

	t.Run("retains newest forgotten backup beyond 31 days via keepMin=1 for pre-window anchor", func(t *testing.T) {
		runner := setupTestRunner(t, newTestConfig(repo, plan), &fakeRepoOrchestrator{})

		// Two pre-window backups (40d and 50d ago), both forgotten, no newer backups.
		ts40d := now.AddDate(0, 0, -40).UnixMilli()
		snap40 := makeSnapshotID(20)
		backup40 := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts40d, UnixTimeEndMs: ts40d + 1000,
			SnapshotId: snap40, Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		})
		idx40 := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id, FlowId: backup40.FlowId,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts40d + 1000, SnapshotId: snap40,
			Op: &v1.Operation_OperationIndexSnapshot{OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{Id: snap40, UnixTimeMs: ts40d}, Forgot: true,
			}},
		})

		ts50d := now.AddDate(0, 0, -50).UnixMilli()
		snap50 := makeSnapshotID(21)
		backup50 := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts50d, UnixTimeEndMs: ts50d + 1000,
			SnapshotId: snap50, Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		})
		idx50 := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id, FlowId: backup50.FlowId,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts50d + 1000, SnapshotId: snap50,
			Op: &v1.Operation_OperationIndexSnapshot{OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{Id: snap50, UnixTimeMs: ts50d}, Forgot: true,
			}},
		})

		require.NoError(t, NewCollectGarbageTask(nil).gcOperations(runner))

		// Both forgotten index snapshots are deleted.
		_, err := runner.GetOperation(idx40.Id)
		assert.ErrorIs(t, err, oplog.ErrNotExist)
		_, err = runner.GetOperation(idx50.Id)
		assert.ErrorIs(t, err, oplog.ErrNotExist)

		// Newest pre-window backup survives via keepMin=1 with SnapshotForgot=true.
		got40, err := runner.GetOperation(backup40.Id)
		require.NoError(t, err)
		assert.True(t, got40.GetOperationBackup().GetSnapshotForgot())

		// Older pre-window backup is GC'd.
		_, err = runner.GetOperation(backup50.Id)
		assert.ErrorIs(t, err, oplog.ErrNotExist)
	})
}

func TestCollectGarbageRetainsMoreThan100HourlyBackupsWithinWindow(t *testing.T) {
	now := time.Now()
	repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
	plan := &v1.Plan{Id: "hourly-plan", Repo: "repo1"}
	runner := setupTestRunner(t, newTestConfig(repo, plan), &fakeRepoOrchestrator{})

	// 150 hourly backups over the past ~6.25 days; oldest 126 have forgotten snapshots,
	// newest 24 are active. All 150 are within 30 days (> defaultGcSettings.keepMax=100).
	const totalHours = 150
	backupIDs := make([]int64, totalHours)
	indexIDs := make([]int64, totalHours)
	for h := totalHours - 1; h >= 0; h-- {
		ts := now.Add(-time.Duration(h+1) * time.Hour).UnixMilli()
		snapID := makeSnapshotID(1000 + h)
		forgot := h >= 24

		bOp := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts, UnixTimeEndMs: ts + 1000,
			SnapshotId: snapID, Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		})
		iOp := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id, FlowId: bOp.FlowId,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts + 1000, SnapshotId: snapID,
			Op: &v1.Operation_OperationIndexSnapshot{OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{Id: snapID, UnixTimeMs: ts}, Forgot: forgot,
			}},
		})
		backupIDs[h] = bOp.Id
		indexIDs[h] = iOp.Id
	}

	require.NoError(t, NewCollectGarbageTask(nil).gcOperations(runner))

	for h := 0; h < totalHours; h++ {
		bOp, err := runner.GetOperation(backupIDs[h])
		require.NoErrorf(t, err, "expected hourly backup %d to be preserved within 30d window", h)
		if h >= 24 {
			assert.Truef(t, bOp.GetOperationBackup().GetSnapshotForgot(), "backup %d should have SnapshotForgot=true", h)
			_, err = runner.GetOperation(indexIDs[h])
			assert.Errorf(t, err, "forgotten index snapshot %d should be deleted", h)
		} else {
			assert.Falsef(t, bOp.GetOperationBackup().GetSnapshotForgot(), "active backup %d should have SnapshotForgot=false", h)
			_, err = runner.GetOperation(indexIDs[h])
			assert.NoErrorf(t, err, "active index snapshot %d should be retained", h)
		}
	}
}

func TestCollectGarbageRespectsUnknownPeersAndDefaultMaxCount(t *testing.T) {
	now := time.Now()
	repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
	plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
	cfg := newTestConfig(repo, plan)
	cfg.Multihost = &v1.Multihost{
		AuthorizedClients: []*v1.Multihost_Peer{{Keyid: "known-peer"}},
	}
	runner := setupTestRunner(t, cfg, &fakeRepoOrchestrator{})

	// Unknown peer operation should be deleted immediately even if recent.
	unknownOp := addFlowOp(t, runner, &v1.Operation{
		RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id,
		OriginalInstanceKeyid: "removed-peer",
		Status:                v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs:       now.Add(-1 * time.Hour).UnixMilli(),
		Op:                    &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	})

	// Known peer recent backup should be preserved.
	knownOp := addFlowOp(t, runner, &v1.Operation{
		RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id,
		OriginalInstanceKeyid: "known-peer",
		Status:                v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs:       now.Add(-2 * time.Hour).UnixMilli(),
		Op:                    &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	})

	// Non-backup ops (e.g. RunCommand) still respect defaultGcSettings.keepMax=100.
	var cmdIDs []int64
	for i := 0; i < 105; i++ {
		op := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: now.Add(-time.Duration(105-i) * time.Minute).UnixMilli(),
			Op:              &v1.Operation_OperationRunCommand{OperationRunCommand: &v1.OperationRunCommand{Command: "snapshots"}},
		})
		cmdIDs = append(cmdIDs, op.Id)
	}

	require.NoError(t, NewCollectGarbageTask(nil).gcOperations(runner))

	_, err := runner.GetOperation(unknownOp.Id)
	assert.ErrorIs(t, err, oplog.ErrNotExist)
	_, err = runner.GetOperation(knownOp.Id)
	assert.NoError(t, err)

	// Oldest 5 RunCommand ops exceeded keepMax=100 and must be deleted; newest 100 kept.
	for i, id := range cmdIDs {
		_, err := runner.GetOperation(id)
		if i < 5 {
			assert.ErrorIs(t, err, oplog.ErrNotExist)
		} else {
			assert.NoError(t, err)
		}
	}
}

func TestScheduledForgetThenCollectGarbage(t *testing.T) {
	now := time.Now()
	repo := &v1.Repo{
		Id:   "repo1",
		Guid: "guid1",
		ForgetPolicy: &v1.ForgetPolicy{
			Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1}},
			Retention: &v1.RetentionPolicy{
				Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
					PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{Daily: 7},
				},
			},
		},
	}
	plan := &v1.Plan{Id: "plan1", Repo: repo.Id}

	var forgotResults []*v1.ResticSnapshot
	for daysAgo := 10; daysAgo >= 8; daysAgo-- {
		forgotResults = append(forgotResults, &v1.ResticSnapshot{
			Id:         makeSnapshotID(daysAgo),
			UnixTimeMs: now.AddDate(0, 0, -daysAgo).UnixMilli(),
		})
	}
	fake := &fakeRepoOrchestrator{forgetResult: forgotResults}
	runner := setupTestRunner(t, newTestConfig(repo, plan), fake)

	backups := make(map[int]int64)
	indexes := make(map[int]int64)
	for daysAgo := 10; daysAgo >= 0; daysAgo-- {
		ts := now.AddDate(0, 0, -daysAgo).UnixMilli()
		snapID := makeSnapshotID(daysAgo)
		b := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts, UnixTimeEndMs: ts + 1000,
			SnapshotId: snapID, Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		})
		idx := addFlowOp(t, runner, &v1.Operation{
			RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: plan.Id, FlowId: b.FlowId,
			Status: v1.OperationStatus_STATUS_SUCCESS, UnixTimeStartMs: ts + 1000, SnapshotId: snapID,
			Op: &v1.Operation_OperationIndexSnapshot{OperationIndexSnapshot: &v1.OperationIndexSnapshot{
				Snapshot: &v1.ResticSnapshot{Id: snapID, UnixTimeMs: ts},
			}},
		})
		backups[daysAgo] = b.Id
		indexes[daysAgo] = idx.Id
	}

	// Run repo-level scheduled forget, then GC.
	forgetTask := NewScheduledForgetTask(repo, PlanForSystemTasks, true)
	st := nextAndCreate(t, forgetTask, runner)
	require.NoError(t, forgetTask.Run(context.Background(), st, runner))
	require.NoError(t, NewCollectGarbageTask(nil).gcOperations(runner))

	for daysAgo := 10; daysAgo >= 0; daysAgo-- {
		bOp, err := runner.GetOperation(backups[daysAgo])
		require.NoErrorf(t, err, "backup %d days ago must survive GC", daysAgo)
		if daysAgo >= 8 {
			assert.True(t, bOp.GetOperationBackup().GetSnapshotForgot())
			_, err = runner.GetOperation(indexes[daysAgo])
			assert.ErrorIs(t, err, oplog.ErrNotExist)
		} else {
			assert.False(t, bOp.GetOperationBackup().GetSnapshotForgot())
			_, err = runner.GetOperation(indexes[daysAgo])
			assert.NoError(t, err)
		}
	}
}

func TestCollectGarbageHandlesNilOpPayload(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
	runner := setupTestRunner(t, newTestConfig(repo), &fakeRepoOrchestrator{})

	// Add an operation with nil Op payload from an unknown peer and one aged-out nil-Op op.
	unknownPeerOp := addFlowOp(t, runner, &v1.Operation{
		RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: "plan1",
		Status:                v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs:       time.Now().UnixMilli(),
		OriginalInstanceKeyid: "removed-peer-key",
		Op:                    nil,
	})
	oldKeepOp := addFlowOp(t, runner, &v1.Operation{
		RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: "plan1",
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: time.Now().UnixMilli(),
		Op:              nil,
	})
	oldDeleteOp := addFlowOp(t, runner, &v1.Operation{
		RepoId: repo.Id, RepoGuid: repo.Guid, PlanId: "plan1",
		Status:          v1.OperationStatus_STATUS_SUCCESS,
		UnixTimeStartMs: time.Now().Add(-40 * 24 * time.Hour).UnixMilli(),
		Op:              nil,
	})

	require.NoError(t, NewCollectGarbageTask(nil).gcOperations(runner))

	_, err := runner.GetOperation(unknownPeerOp.Id)
	assert.ErrorIs(t, err, oplog.ErrNotExist)
	_, err = runner.GetOperation(oldDeleteOp.Id)
	assert.ErrorIs(t, err, oplog.ErrNotExist)
	_, err = runner.GetOperation(oldKeepOp.Id)
	assert.NoError(t, err)
}
