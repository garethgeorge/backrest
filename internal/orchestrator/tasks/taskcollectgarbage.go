package tasks

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"go.uber.org/zap"
)

type gcSettingsForType struct {
	maxAge  time.Duration
	keepMin int
	keepMax int
}

type groupByKey struct {
	RepoID     string
	RepoGUID   string
	PlanID     string
	InstanceID string
	Type       reflect.Type
}

const (
	gcStartupDelay = 1 * time.Second
	gcInterval     = 24 * time.Hour
)

var gcSettings = map[reflect.Type]gcSettingsForType{
	reflect.TypeOf(&v1.Operation_OperationStats{}): {
		maxAge:  365 * 24 * time.Hour,
		keepMin: 1,
		keepMax: 100,
	},
	reflect.TypeOf(&v1.Operation_OperationCheck{}): {
		maxAge:  365 * 24 * time.Hour,
		keepMin: 1,
		keepMax: 12,
	},
	reflect.TypeOf(&v1.Operation_OperationPrune{}): {
		maxAge:  365 * 24 * time.Hour,
		keepMin: 1,
		keepMax: 12,
	},
	reflect.TypeOf(&v1.Operation_OperationInitialize{}): {
		maxAge:  365 * 24 * time.Hour,
		keepMin: 1,
		keepMax: 12,
	},
	reflect.TypeOf(&v1.Operation_OperationUnlock{}): {
		maxAge:  30 * 24 * time.Hour,
		keepMin: 1,
		keepMax: 30,
	},
	reflect.TypeOf(&v1.Operation_OperationForget{}): {
		maxAge:  30 * 24 * time.Hour,
		keepMin: 1,
		keepMax: 30,
	},
	reflect.TypeOf(&v1.Operation_OperationBackup{}): {
		// Retain backup records across the 30-day dashboard window (with a 1-day
		// buffer for timezone/DST edges) regardless of cadence, while keeping at
		// least the newest backup for pre-window dashboard history.
		maxAge:  31 * 24 * time.Hour,
		keepMin: 1,
		keepMax: 0, // no count limit; bounded by maxAge
	},
}

var defaultGcSettings = gcSettingsForType{
	maxAge:  30 * 24 * time.Hour,
	keepMin: 1,
	keepMax: 100,
}

var pendingInitializeGcSettings = gcSettingsForType{
	maxAge:  7 * 24 * time.Hour,
	keepMin: 0,
	keepMax: 5,
}

type CollectGarbageTask struct {
	BaseTask
	ranOnce  atomic.Bool
	logstore *logstore.LogStore
}

func NewCollectGarbageTask(logstore *logstore.LogStore) *CollectGarbageTask {
	return &CollectGarbageTask{
		BaseTask: BaseTask{
			TaskType: TaskTypeCollectGarbage,
			TaskName: "collect garbage",
		},
		logstore: logstore,
	}
}

var _ Task = &CollectGarbageTask{}

func (t *CollectGarbageTask) Next(now time.Time, sctx ScheduleContext) (ScheduledTask, error) {
	if !t.ranOnce.Load() {
		return ScheduledTask{
			RunAt: now.Add(gcStartupDelay),
		}, nil
	}

	return ScheduledTask{
		RunAt: now.Add(gcInterval),
	}, nil
}

func (t *CollectGarbageTask) Run(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	t.ranOnce.Store(true)
	if err := t.gcOperations(runner); err != nil {
		return fmt.Errorf("collecting garbage: %w", err)
	}

	return nil
}

func (t *CollectGarbageTask) gcOperations(runner TaskRunner) error {
	// snapshotForgottenForFlow records whether all indexed snapshots associated
	// with a flow have been forgotten.
	snapshotForgottenForFlow := make(map[int64]bool)
	if err := runner.QueryOperations(oplog.SelectAll, func(op *v1.Operation) error {
		if op.FlowId == 0 {
			return nil
		}
		if snapshotOp, ok := op.Op.(*v1.Operation_OperationIndexSnapshot); ok {
			if prev, exists := snapshotForgottenForFlow[op.FlowId]; !exists {
				snapshotForgottenForFlow[op.FlowId] = snapshotOp.OperationIndexSnapshot.Forgot
			} else {
				snapshotForgottenForFlow[op.FlowId] = prev && snapshotOp.OperationIndexSnapshot.Forgot
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("identifying forgotten snapshots: %w", err)
	}

	// cache known peer key ids, operations from unknown peers will be purged from the history as they can always be resync'd if the peer is readded.
	knownPeerKeyids := make(map[string]struct{})
	for _, peer := range runner.Config().GetMultihost().GetAuthorizedClients() {
		peerKeyid := peer.GetKeyid()
		if peerKeyid != "" {
			knownPeerKeyids[peerKeyid] = struct{}{}
		}
	}

	// keep track of IDs that are still valid and of the IDs that are being forgotten
	validIDs := make(map[int64]struct{})
	forgetIDs := []int64{}
	var updateOps []*v1.Operation
	curTime := time.Now().UnixMilli()

	var deletedByMaxAge, deletedByMaxCount, deletedByForgottenSnapshot, deletedByUnknownPeerKeyid, deletedBySystemCancelled int
	deletedByType := make(map[string]int)
	counts := make(map[groupByKey]int)
	recordDelete := func(op *v1.Operation, counter *int) {
		forgetIDs = append(forgetIDs, op.Id)
		*counter++
		deletedByType[opTypeName(op.Op)]++
	}

	if err := runner.QueryOperations(oplog.Query{}.SetReversed(true), func(op *v1.Operation) error {
		validIDs[op.Id] = struct{}{}

		// check if its a remote op, if it is forget it if its peer is forgotten. Elsewise use age.
		if op.OriginalInstanceKeyid != "" {
			_, ok := knownPeerKeyids[op.OriginalInstanceKeyid]
			if !ok {
				recordDelete(op, &deletedByUnknownPeerKeyid)
				return nil
			}
		}

		// Never delete active or scheduled operations, and do not count them
		// toward keepMin/keepMax retention budgets.
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_INPROGRESS {
			return nil
		}

		// System-cancelled operations are transient (hidden in the UI and scrubbed
		// on restart); never count them toward keepMin/keepMax, and delete them
		// directly once past a 1h grace window.
		if op.Status == v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
			opTime := op.UnixTimeStartMs
			if op.UnixTimeEndMs > 0 {
				opTime = op.UnixTimeEndMs
			}
			if curTime-opTime > time.Hour.Milliseconds() {
				recordDelete(op, &deletedBySystemCancelled)
			}
			return nil
		}

		forgot, hasSnapshot := snapshotForgottenForFlow[op.FlowId]
		_, isIndexSnapshot := op.Op.(*v1.Operation_OperationIndexSnapshot)

		// Delete forgotten snapshot metadata immediately, while allowing backup
		// operations (and non-snapshot flow siblings) to age out per type-based GC so
		// the 30-day dashboard retains accurate backup history.
		if hasSnapshot && forgot && isIndexSnapshot {
			recordDelete(op, &deletedByForgottenSnapshot)
			return nil
		}

		key := groupByKey{
			RepoGUID:   op.RepoGuid,
			RepoID:     op.RepoId,
			PlanID:     op.PlanId,
			InstanceID: op.InstanceId,
			Type:       reflect.TypeOf(op.Op),
		}

		st, ok := gcSettings[key.Type]
		if !ok {
			st = defaultGcSettings
		}
		if op.RepoGuid == "" && op.GetOperationInitialize() != nil {
			st = pendingInitializeGcSettings
		}

		counts[key]++
		count := counts[key]

		// Never delete operations belonging to a flow with an active (unforgotten)
		// snapshot; counting above ensures keepMin still applies across active and
		// forgotten backups alike.
		if hasSnapshot && !forgot {
			return nil
		}

		deleted := false
		if count > st.keepMin {
			if st.keepMax > 0 && count > st.keepMax {
				recordDelete(op, &deletedByMaxCount)
				deleted = true
			} else if curTime-op.UnixTimeStartMs > st.maxAge.Milliseconds() {
				recordDelete(op, &deletedByMaxAge)
				deleted = true
			}
		}

		// Preserve hidden status in the tree view after the forgotten
		// OperationIndexSnapshot is removed.
		if !deleted && hasSnapshot && forgot {
			if backupOp := op.GetOperationBackup(); backupOp != nil && !backupOp.SnapshotForgot {
				backupOp.SnapshotForgot = true
				updateOps = append(updateOps, op)
			}
		}

		return nil
	}); err != nil {
		return fmt.Errorf("identifying gc eligible operations: %w", err)
	}

	// Update surviving backups before deleting OperationIndexSnapshot so live
	// subscribers never observe a forgotten flow without either flag set.
	if len(updateOps) > 0 {
		if err := runner.UpdateOperation(updateOps...); err != nil {
			return fmt.Errorf("updating operations for forgotten snapshots: %w", err)
		}
	}

	if len(forgetIDs) > 0 {
		if err := runner.DeleteOperation(forgetIDs...); err != nil {
			return fmt.Errorf("removing gc eligible operations: %w", err)
		}
		for _, id := range forgetIDs { // update validIDs with respect to the just deleted operations
			delete(validIDs, id)
		}
	}

	zap.L().Info("collecting garbage operations",
		zap.Int("operations_removed", len(forgetIDs)),
		zap.Int("removed_by_age", deletedByMaxAge),
		zap.Int("removed_by_limit", deletedByMaxCount),
		zap.Int("removed_by_snapshot_forgotten", deletedByForgottenSnapshot),
		zap.Int("removed_by_system_cancelled", deletedBySystemCancelled),
		zap.Any("removed_by_type", deletedByType),
		zap.Any("removed_by_unknown_peer_keyid", deletedByUnknownPeerKeyid))

	// cleaning up logstore
	if t.logstore == nil {
		return nil
	}
	toDelete := make(map[string]int64)
	if err := t.logstore.SelectAll(func(id string, parentID int64) {
		if parentID == 0 {
			return
		}
		if _, ok := validIDs[parentID]; !ok {
			toDelete[id] = parentID // this logstore entry is orphaned, mark it for deletion
		}
	}); err != nil {
		return fmt.Errorf("selecting all logstore entries: %w", err)
	}
	for id, parentID := range toDelete {
		// Confirm that the ID is invalid by trying to get it from the oplog
		if _, err := runner.GetOperation(parentID); !errors.Is(err, oplog.ErrNotExist) {
			if err != nil {
				zap.L().Error("getting operation for logstore entry", zap.String("id", id), zap.Int64("parent_id", parentID), zap.Error(err))
				continue
			}
			zap.L().Debug("logstore entry is still valid, skipping deletion", zap.String("id", id), zap.Error(err))
			continue
		}

		// The logstore entry is orphaned, delete it
		if err := t.logstore.Delete(id); err != nil {
			zap.L().Error("deleting logstore entry", zap.String("id", id), zap.Error(err))
		}
	}
	zap.L().Info("collecting garbage logs", zap.Any("logs_removed", len(toDelete)))

	return nil
}

func opTypeName(op any) string {
	if op == nil {
		return "<nil>"
	}
	return reflect.TypeOf(op).String()
}
