package tasks

import (
	"context"
	"fmt"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIndexSnapshotsTaskRun(t *testing.T) {
	tests := []struct {
		name    string
		fake    *fakeRepoOrchestrator
		wantErr bool
	}{
		{
			name: "no snapshots",
			fake: &fakeRepoOrchestrator{
				snapshots: []*restic.Snapshot{},
			},
		},
		{
			name: "indexes new snapshots",
			fake: &fakeRepoOrchestrator{
				snapshots: []*restic.Snapshot{
					{
						Id:              testSnapshotID,
						Time:            time.Now().Format(time.RFC3339Nano),
						Tags:            []string{"plan:plan1", "created-by:test-instance"},
						SnapshotSummary: restic.SnapshotSummary{},
					},
				},
			},
		},
		{
			name:    "snapshots error",
			fake:    &fakeRepoOrchestrator{snapshotsErr: fmt.Errorf("snapshots failed")},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
			plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
			cfg := newTestConfig(repo, plan)
			runner := setupTestRunner(t, cfg, tc.fake)

			task := NewOneoffIndexSnapshotsTask(repo, time.Now())
			st := nextAndCreate(t, task, runner)

			err := task.Run(context.Background(), st, runner)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestIndexSnapshotsDeduplicationAndForget(t *testing.T) {
	const (
		snapID1 = "1111111111111111111111111111111111111111111111111111111111111111"
		snapID2 = "2222222222222222222222222222222222222222222222222222222222222222"
		snapID3 = "3333333333333333333333333333333333333333333333333333333333333333"
		snapID4 = "4444444444444444444444444444444444444444444444444444444444444444"
		snapID5 = "5555555555555555555555555555555555555555555555555555555555555555"
	)

	makeIndexOp := func(instID, origKeyID string, flowID int64, snapID string, tags []string) *v1.Operation {
		nowMs := time.Now().UnixMilli()
		return &v1.Operation{
			InstanceId:            instID,
			OriginalInstanceKeyid: origKeyID,
			RepoId:                "repo1",
			RepoGuid:              "guid1",
			PlanId:                "plan1",
			FlowId:                flowID,
			UnixTimeStartMs:       nowMs,
			UnixTimeEndMs:         nowMs + 100,
			Status:                v1.OperationStatus_STATUS_SUCCESS,
			SnapshotId:            snapID,
			Op: &v1.Operation_OperationIndexSnapshot{
				OperationIndexSnapshot: &v1.OperationIndexSnapshot{
					Snapshot: &v1.ResticSnapshot{
						Id:         snapID,
						UnixTimeMs: nowMs,
						Tags:       tags,
					},
				},
			},
		}
	}

	makeBackupOp := func(instID, origKeyID, snapID string) *v1.Operation {
		nowMs := time.Now().UnixMilli()
		return &v1.Operation{
			InstanceId:            instID,
			OriginalInstanceKeyid: origKeyID,
			RepoId:                "repo1",
			RepoGuid:              "guid1",
			PlanId:                "plan1",
			UnixTimeStartMs:       nowMs,
			UnixTimeEndMs:         nowMs + 100,
			Status:                v1.OperationStatus_STATUS_SUCCESS,
			SnapshotId:            snapID,
			Op: &v1.Operation_OperationBackup{
				OperationBackup: &v1.OperationBackup{},
			},
		}
	}

	t.Run("deduplicates local duplicates preferring backup flow and handles duplicate snapshots list", func(t *testing.T) {
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
		cfg := newTestConfig(repo, plan)
		nowStr := time.Now().Format(time.RFC3339Nano)
		fake := &fakeRepoOrchestrator{
			snapshots: []*restic.Snapshot{
				{Id: snapID1, Time: nowStr, Tags: []string{"plan:plan1", "created-by:test-instance"}},
				{Id: snapID2, Time: nowStr, Tags: []string{"plan:plan1", "created-by:test-instance"}},
				// Duplicate snapshot entry returned by restic Snapshots()
				{Id: snapID3, Time: nowStr, Tags: []string{"plan:plan1", "created-by:test-instance"}},
				{Id: snapID3, Time: nowStr, Tags: []string{"plan:plan1", "created-by:test-instance"}},
			},
		}
		runner := setupTestRunner(t, cfg, fake)

		backup1 := makeBackupOp("test-instance", "", snapID1)
		require.NoError(t, runner.oplog.Add(backup1))

		// Orphan index op created first, then one linked to backup1's flow.
		orphan1 := makeIndexOp("test-instance", "", 0, snapID1, []string{"plan:plan1", "created-by:test-instance"})
		linked1 := makeIndexOp("test-instance", "", backup1.FlowId, snapID1, []string{"plan:plan1", "created-by:test-instance"})
		require.NoError(t, runner.oplog.Add(orphan1, linked1))

		// Multiple unlinked duplicates without backup op: earliest op ID survives.
		dup2a := makeIndexOp("test-instance", "", 0, snapID2, []string{"plan:plan1", "created-by:test-instance"})
		dup2b := makeIndexOp("test-instance", "", 0, snapID2, []string{"plan:plan1", "created-by:test-instance"})
		dup2c := makeIndexOp("test-instance", "", 0, snapID2, []string{"plan:plan1", "created-by:test-instance"})
		require.NoError(t, runner.oplog.Add(dup2a, dup2b, dup2c))

		task := NewOneoffIndexSnapshotsTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)
		require.NoError(t, task.Run(context.Background(), st, runner))

		bySnap := map[string][]*v1.Operation{}
		var backups int
		require.NoError(t, runner.oplog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.GetOperationBackup() != nil {
				backups++
			}
			if op.GetOperationIndexSnapshot() != nil {
				bySnap[op.SnapshotId] = append(bySnap[op.SnapshotId], op)
			}
			return nil
		}))

		assert.Equal(t, 1, backups, "backup operation must never be deleted")
		require.Len(t, bySnap[snapID1], 1)
		assert.Equal(t, linked1.Id, bySnap[snapID1][0].Id)
		assert.Equal(t, backup1.FlowId, bySnap[snapID1][0].FlowId)

		require.Len(t, bySnap[snapID2], 1)
		assert.Equal(t, dup2a.Id, bySnap[snapID2][0].Id)

		require.Len(t, bySnap[snapID3], 1)
	})

	t.Run("multihost hub keeps owner peer op over local and foreign peer duplicates and relinks standalone op", func(t *testing.T) {
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
		cfg := &v1.Config{
			Instance: "hub",
			Repos:    []*v1.Repo{repo},
			Plans:    []*v1.Plan{plan},
			Multihost: &v1.Multihost{
				AuthorizedClients: []*v1.Multihost_Peer{
					{InstanceId: "client-a", Keyid: "key-a"},
					{InstanceId: "client-b", Keyid: "key-b"},
				},
			},
		}
		nowStr := time.Now().Format(time.RFC3339Nano)
		fake := &fakeRepoOrchestrator{
			snapshots: []*restic.Snapshot{
				{Id: snapID1, Time: nowStr, Tags: []string{"plan:plan1", "created-by:client-a"}},
				{Id: snapID2, Time: nowStr, Tags: []string{"plan:plan1", "created-by:hub"}},
				{Id: snapID3, Time: nowStr, Tags: []string{"plan:plan1", "created-by:client-a"}},
			},
		}
		runner := setupTestRunner(t, cfg, fake)

		// snapID1: client-a backed up and synced, hub also created a local duplicate, client-b sent an erroneous duplicate.
		backupA := makeBackupOp("client-a", "key-a", snapID1)
		require.NoError(t, runner.oplog.Add(backupA))
		hubDup := makeIndexOp("client-a", "", 0, snapID1, []string{"plan:plan1", "created-by:client-a"})
		clientBDup := makeIndexOp("client-a", "key-b", 0, snapID1, []string{"plan:plan1", "created-by:client-a"})
		clientAOwn := makeIndexOp("client-a", "key-a", backupA.FlowId, snapID1, []string{"plan:plan1", "created-by:client-a"})
		require.NoError(t, runner.oplog.Add(hubDup, clientBDup, clientAOwn))

		// snapID2: hub backed up locally; client-b sent an erroneous remote duplicate.
		backupHub := makeBackupOp("hub", "", snapID2)
		require.NoError(t, runner.oplog.Add(backupHub))
		clientBErr := makeIndexOp("hub", "key-b", 0, snapID2, []string{"plan:plan1", "created-by:hub"})
		hubOwn := makeIndexOp("hub", "", backupHub.FlowId, snapID2, []string{"plan:plan1", "created-by:hub"})
		require.NoError(t, runner.oplog.Add(clientBErr, hubOwn))

		// snapID3: hub created a standalone local index op before client-a synced its backup op.
		standaloneLocal := makeIndexOp("client-a", "", 0, snapID3, []string{"plan:plan1", "created-by:client-a"})
		backupA3 := makeBackupOp("client-a", "key-a", snapID3)
		require.NoError(t, runner.oplog.Add(standaloneLocal, backupA3))

		task := NewOneoffIndexSnapshotsTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)
		require.NoError(t, task.Run(context.Background(), st, runner))

		bySnap := map[string][]*v1.Operation{}
		require.NoError(t, runner.oplog.Query(oplog.SelectAll, func(op *v1.Operation) error {
			if op.GetOperationIndexSnapshot() != nil {
				bySnap[op.SnapshotId] = append(bySnap[op.SnapshotId], op)
			}
			return nil
		}))

		require.Len(t, bySnap[snapID1], 1)
		assert.Equal(t, clientAOwn.Id, bySnap[snapID1][0].Id)

		require.Len(t, bySnap[snapID2], 1)
		assert.Equal(t, hubOwn.Id, bySnap[snapID2][0].Id)

		require.Len(t, bySnap[snapID3], 1)
		assert.Equal(t, backupA3.FlowId, bySnap[snapID3][0].FlowId, "standalone local index op should be relinked to backup flow")
	})

	t.Run("marks all duplicate index ops forgotten when snapshot disappears from repo", func(t *testing.T) {
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		plan := &v1.Plan{Id: "plan1", Repo: "repo1"}
		cfg := newTestConfig(repo, plan)
		fake := &fakeRepoOrchestrator{
			snapshots: []*restic.Snapshot{}, // snapID4 & snapID5 are gone
		}
		runner := setupTestRunner(t, cfg, fake)

		opA := makeIndexOp("test-instance", "", 0, snapID4, []string{"plan:plan1"})
		opB := makeIndexOp("test-instance", "key-peer", 0, snapID4, []string{"plan:plan1"})
		// Also test nil Snapshot payload resilience in indexCurrentSnapshotIdsForRepo.
		nilPayload := &v1.Operation{
			InstanceId:      "test-instance",
			RepoId:          "repo1",
			RepoGuid:        "guid1",
			PlanId:          "plan1",
			UnixTimeStartMs: time.Now().UnixMilli(),
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			SnapshotId:      snapID5,
			Op: &v1.Operation_OperationIndexSnapshot{
				OperationIndexSnapshot: &v1.OperationIndexSnapshot{},
			},
		}
		nilOuterPayload := &v1.Operation{
			InstanceId:      "test-instance",
			RepoId:          "repo1",
			RepoGuid:        "guid1",
			PlanId:          "plan1",
			UnixTimeStartMs: time.Now().UnixMilli(),
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			SnapshotId:      snapID1,
			Op:              &v1.Operation_OperationIndexSnapshot{},
		}
		require.NoError(t, runner.oplog.Add(opA, opB, nilPayload, nilOuterPayload))

		task := NewOneoffIndexSnapshotsTask(repo, time.Now())
		st := nextAndCreate(t, task, runner)
		require.NoError(t, task.Run(context.Background(), st, runner))

		for _, id := range []int64{opA.Id, opB.Id, nilPayload.Id, nilOuterPayload.Id} {
			got, err := runner.GetOperation(id)
			require.NoError(t, err)
			assert.True(t, got.GetOperationIndexSnapshot().GetForgot(), "op %d should be marked forgot", id)
		}
	})

	t.Run("FlowIDForSnapshotID ignores dry runs and duplicate backup rows gracefully", func(t *testing.T) {
		repo := &v1.Repo{Id: "repo1", Guid: "guid1"}
		cfg := newTestConfig(repo)
		runner := setupTestRunner(t, cfg, &fakeRepoOrchestrator{})

		dryRun := makeBackupOp("test-instance", "", snapID1)
		dryRun.GetOperationBackup().DryRun = true
		realBackup1 := makeBackupOp("test-instance", "", snapID1)
		realBackup2 := makeBackupOp("test-instance", "", snapID1)
		require.NoError(t, runner.oplog.Add(dryRun, realBackup1, realBackup2))

		flowID, err := FlowIDForSnapshotID(runner, "guid1", snapID1)
		require.NoError(t, err)
		assert.Equal(t, realBackup1.FlowId, flowID)
	})
}
