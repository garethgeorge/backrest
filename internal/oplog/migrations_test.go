package oplog_test

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
)

type versionedMemStore struct {
	*memstore.MemStore
	version int64
}

func (v *versionedMemStore) Version() (int64, error) {
	return v.version, nil
}

func (v *versionedMemStore) SetVersion(version int64) error {
	v.version = version
	return nil
}

func TestMigration005DeduplicateIndexedSnapshotsByRepo(t *testing.T) {
	const snap1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	newLog := func(t *testing.T) (*oplog.OpLog, *versionedMemStore) {
		t.Helper()
		store := &versionedMemStore{
			MemStore: memstore.NewMemStore(),
			version:  oplog.CurrentVersion - 1,
		}
		log, err := oplog.NewOpLog(store)
		if err != nil {
			t.Fatalf("NewOpLog: %v", err)
		}
		return log, store
	}

	makeBackup := func(repoGUID, snapID, instID, origKey string, flowID int64) *v1.Operation {
		return &v1.Operation{
			FlowId:                flowID,
			RepoId:                "repo1",
			RepoGuid:              repoGUID,
			PlanId:                "plan1",
			InstanceId:            instID,
			OriginalInstanceKeyid: origKey,
			SnapshotId:            snapID,
			UnixTimeStartMs:       1000,
			Status:                v1.OperationStatus_STATUS_SUCCESS,
			Op:                    &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		}
	}

	makeIndex := func(repoGUID, snapID, topSnapID, instID, origKey, msg string, flowID int64) *v1.Operation {
		return &v1.Operation{
			FlowId:                flowID,
			RepoId:                "repo1",
			RepoGuid:              repoGUID,
			PlanId:                "plan1",
			InstanceId:            instID,
			OriginalInstanceKeyid: origKey,
			SnapshotId:            topSnapID,
			DisplayMessage:        msg,
			UnixTimeStartMs:       1000,
			Status:                v1.OperationStatus_STATUS_SUCCESS,
			Op: &v1.Operation_OperationIndexSnapshot{
				OperationIndexSnapshot: &v1.OperationIndexSnapshot{
					Snapshot: &v1.ResticSnapshot{Id: snapID},
				},
			},
		}
	}

	listAll := func(t *testing.T, log *oplog.OpLog) []*v1.Operation {
		t.Helper()
		var ops []*v1.Operation
		if err := log.Query(oplog.SelectAll, func(op *v1.Operation) error {
			ops = append(ops, op)
			return nil
		}); err != nil {
			t.Fatalf("Query: %v", err)
		}
		return ops
	}

	t.Run("keeps index snapshot attached to backup flow and deletes standalone duplicate", func(t *testing.T) {
		log, store := newLog(t)

		hubStandalone := makeIndex("guid-1", snap1, snap1, "spoke1", "", "hub-standalone", 0)
		spokeBackup := makeBackup("guid-1", snap1, "spoke1", "spoke-key", 0)
		if err := log.Add(hubStandalone, spokeBackup); err != nil {
			t.Fatalf("Add: %v", err)
		}
		spokeIndex := makeIndex("guid-1", snap1, "", "spoke1", "spoke-key", "spoke-index", spokeBackup.FlowId)
		if err := log.Add(spokeIndex); err != nil {
			t.Fatalf("Add spokeIndex: %v", err)
		}

		if err := oplog.ApplyMigrations(log); err != nil {
			t.Fatalf("ApplyMigrations: %v", err)
		}
		if store.version != oplog.CurrentVersion {
			t.Fatalf("got version %d, want %d", store.version, oplog.CurrentVersion)
		}

		ops := listAll(t, log)
		if len(ops) != 2 {
			t.Fatalf("expected 2 operations remaining (backup + spoke index), got %d: %+v", len(ops), ops)
		}
		for _, op := range ops {
			if op.Id == hubStandalone.Id {
				t.Fatalf("expected hub standalone index op %d to be deleted", hubStandalone.Id)
			}
		}
	})

	t.Run("prefers remote-synced index over hub standalone when neither has a backup", func(t *testing.T) {
		log, _ := newLog(t)

		hubStandalone := makeIndex("guid-1", snap1, snap1, "spoke1", "", "hub-standalone", 0)
		spokeIndex := makeIndex("guid-1", snap1, snap1, "spoke1", "spoke-key", "spoke-index", 0)
		if err := log.Add(hubStandalone, spokeIndex); err != nil {
			t.Fatalf("Add: %v", err)
		}

		if err := oplog.ApplyMigrations(log); err != nil {
			t.Fatalf("ApplyMigrations: %v", err)
		}

		ops := listAll(t, log)
		if len(ops) != 1 || ops[0].Id != spokeIndex.Id {
			t.Fatalf("expected only spoke index op %d to remain, got %+v", spokeIndex.Id, ops)
		}
	})

	t.Run("prefers backup flow over remote-synced copy in separate flow", func(t *testing.T) {
		log, _ := newLog(t)

		hubBackup := makeBackup("guid-1", snap1, "hub", "", 0)
		if err := log.Add(hubBackup); err != nil {
			t.Fatalf("Add hubBackup: %v", err)
		}
		hubIndex := makeIndex("guid-1", snap1, snap1, "hub", "", "hub-index", hubBackup.FlowId)
		spokeIndex := makeIndex("guid-1", snap1, snap1, "spoke1", "spoke-key", "spoke-index", 0)
		if err := log.Add(hubIndex, spokeIndex); err != nil {
			t.Fatalf("Add indexes: %v", err)
		}

		if err := oplog.ApplyMigrations(log); err != nil {
			t.Fatalf("ApplyMigrations: %v", err)
		}

		ops := listAll(t, log)
		if len(ops) != 2 {
			t.Fatalf("expected 2 operations remaining, got %d", len(ops))
		}
		for _, op := range ops {
			if op.Id == spokeIndex.Id {
				t.Fatalf("expected separate spoke index op %d to be deleted", spokeIndex.Id)
			}
		}
	})

	t.Run("does not deduplicate across different repo GUIDs", func(t *testing.T) {
		log, _ := newLog(t)

		repo1Idx := makeIndex("guid-1", snap1, snap1, "hub", "", "repo1", 0)
		repo2Idx := makeIndex("guid-2", snap1, snap1, "hub", "", "repo2", 0)
		if err := log.Add(repo1Idx, repo2Idx); err != nil {
			t.Fatalf("Add: %v", err)
		}

		if err := oplog.ApplyMigrations(log); err != nil {
			t.Fatalf("ApplyMigrations: %v", err)
		}

		ops := listAll(t, log)
		if len(ops) != 2 {
			t.Fatalf("expected 2 operations across distinct repos, got %d", len(ops))
		}
	})
}
