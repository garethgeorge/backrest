package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"go.uber.org/zap"
)

type indexedSnapshotOp struct {
	id                    int64
	flowID                int64
	originalInstanceKeyid string
}

func NewOneoffIndexSnapshotsTask(repo *v1.Repo, at time.Time) Task {
	return &GenericOneoffTask{
		BaseTask: BaseTask{
			TaskType:   "index_snapshots",
			TaskName:   fmt.Sprintf("index snapshots for repo %q", repo.Id),
			TaskRepo:   repo,
			TaskPlanID: PlanForSystemTasks,
		},
		RunAt:   at,
		ProtoOp: nil,
		Do: func(ctx context.Context, st ScheduledTask, taskRunner TaskRunner) error {
			return NotifyError(ctx, taskRunner, st.Task.Name(), indexSnapshotsHelper(ctx, st, taskRunner))
		},
	}
}

// indexSnapshotsHelper indexes all snapshots for a repo.
//   - If the snapshot is already indexed, duplicate index operations are cleaned up and unlinked local ops are attached to their backup flow.
//   - If the snapshot is not indexed, an index snapshot operation with its metadata is added.
//   - If index snapshot operations are found for a snapshot that is not returned by the repo, all matching non-forgotten ops are marked as forgotten.
func indexSnapshotsHelper(ctx context.Context, st ScheduledTask, taskRunner TaskRunner) error {
	t := st.Task
	l := taskRunner.Logger(ctx)

	repoOrch, err := taskRunner.GetRepoOrchestrator(t.RepoID())
	if err != nil {
		return fmt.Errorf("couldn't get repo %q: %w", t.RepoID(), err)
	}

	// collect all tracked snapshots for the repo.
	snapshots, err := repoOrch.Snapshots(ctx)
	if err != nil {
		return fmt.Errorf("get snapshots for repo %q: %w", t.RepoID(), err)
	}

	// collect all current non-forgotten index operations grouped by snapshot ID.
	currentOps, err := indexCurrentSnapshotIdsForRepo(taskRunner, t.Repo().GetGuid())
	if err != nil {
		return fmt.Errorf("get known snapshot IDs for repo %q: %w", t.RepoID(), err)
	}

	peerKeyByInstance := make(map[string]string)
	if cfg := taskRunner.Config(); cfg != nil {
		for _, peer := range cfg.GetMultihost().GetAuthorizedClients() {
			if peer.GetInstanceId() != "" && peer.GetKeyid() != "" {
				peerKeyByInstance[peer.GetInstanceId()] = peer.GetKeyid()
			}
		}
	}
	localInstanceID := taskRunner.InstanceID()

	foundIds := make(map[string]struct{}, len(snapshots))
	var duplicateDeleteIDs []int64
	var indexOps []*v1.Operation

	for _, snapshot := range snapshots {
		if _, seen := foundIds[snapshot.Id]; seen {
			continue
		}
		foundIds[snapshot.Id] = struct{}{}

		if existingOps := currentOps[snapshot.Id]; len(existingOps) > 0 {
			keep := existingOps[0]
			var backupFlowID int64
			if len(existingOps) > 1 || (keep.originalInstanceKeyid == "" && keep.flowID == keep.id) {
				backupFlowID, err = FlowIDForSnapshotID(taskRunner, t.Repo().GetGuid(), snapshot.Id)
				if err != nil {
					return fmt.Errorf("get flow ID for snapshot %q: %w", snapshot.Id, err)
				}
			}
			if len(existingOps) > 1 {
				expectedInstance := repo.InstanceIDFromTags(snapshot.Tags)
				if expectedInstance == "" {
					expectedInstance = InstanceIDForUnassociatedOperations
				}
				keep = pickCanonicalIndexedSnapshot(existingOps, backupFlowID, expectedInstance, localInstanceID, peerKeyByInstance)
				for _, cand := range existingOps {
					if cand.id != keep.id {
						duplicateDeleteIDs = append(duplicateDeleteIDs, cand.id)
					}
				}
			}
			// If a standalone local index op predated its backup op (e.g. arrived via sync later),
			// attach it to the backup flow so the UI groups them together cleanly.
			if keep.originalInstanceKeyid == "" && keep.flowID == keep.id && backupFlowID != 0 && backupFlowID != keep.flowID {
				if sole, err := isSoleOpInFlow(taskRunner, keep.flowID); err != nil {
					return fmt.Errorf("check flow %d for snapshot %q: %w", keep.flowID, snapshot.Id, err)
				} else if sole {
					op, err := taskRunner.GetOperation(keep.id)
					if err != nil && !errors.Is(err, oplog.ErrNotExist) {
						return fmt.Errorf("get index snapshot operation %v: %w", keep.id, err)
					}
					if err == nil {
						op.FlowId = backupFlowID
						if err := taskRunner.UpdateOperation(op); err != nil {
							return fmt.Errorf("relink index snapshot operation %v to flow %v: %w", keep.id, backupFlowID, err)
						}
					}
				}
			}
			continue
		}

		snapshotProto := protoutil.SnapshotToProto(snapshot)
		flowID, err := FlowIDForSnapshotID(taskRunner, t.Repo().GetGuid(), snapshot.Id)
		if err != nil {
			return fmt.Errorf("get flow ID for snapshot %q: %w", snapshot.Id, err)
		}
		planId := planForSnapshot(snapshotProto)
		instanceID := instanceIDForSnapshot(snapshotProto)
		indexOps = append(indexOps, &v1.Operation{
			RepoId:          t.Repo().Id,
			RepoGuid:        t.Repo().Guid,
			PlanId:          planId,
			FlowId:          flowID,
			InstanceId:      instanceID,
			UnixTimeStartMs: snapshotProto.UnixTimeMs,
			UnixTimeEndMs:   snapshotProto.UnixTimeMs + snapshot.SnapshotSummary.DurationMs(),
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			SnapshotId:      snapshotProto.Id,
			Op: &v1.Operation_OperationIndexSnapshot{
				OperationIndexSnapshot: &v1.OperationIndexSnapshot{
					Snapshot: snapshotProto,
				},
			},
		})
	}

	if len(duplicateDeleteIDs) > 0 {
		l.Sugar().Debugf("removing %v duplicate snapshot index operations", len(duplicateDeleteIDs))
		if err := taskRunner.DeleteOperation(duplicateDeleteIDs...); err != nil {
			return fmt.Errorf("delete duplicate snapshot operations: %w", err)
		}
	}

	l.Sugar().Debugf("adding %v new snapshots to the oplog", len(indexOps))
	l.Sugar().Debugf("found %v snapshots already indexed", len(foundIds)-len(indexOps))

	if len(indexOps) > 0 {
		if err := taskRunner.CreateOperation(indexOps...); err != nil {
			return fmt.Errorf("Create snapshot operations: %w", err)
		}
	}

	// Mark missing operations as newly forgotten (all non-forgotten index ops for each missing snapshot).
	forgotCount := 0
	for id, ops := range currentOps {
		if _, ok := foundIds[id]; ok {
			// skip snapshots that were found.
			continue
		}

		for _, entry := range ops {
			op, err := taskRunner.GetOperation(entry.id)
			if err != nil {
				if errors.Is(err, oplog.ErrNotExist) {
					continue
				}
				return fmt.Errorf("get operation %v: %w", entry.id, err)
			}

			snapshotOp, ok := op.Op.(*v1.Operation_OperationIndexSnapshot)
			if !ok {
				return fmt.Errorf("operation %v is not an index snapshot operation", entry.id)
			}
			if snapshotOp.OperationIndexSnapshot == nil {
				snapshotOp.OperationIndexSnapshot = &v1.OperationIndexSnapshot{}
			}
			if snapshotOp.OperationIndexSnapshot.Forgot {
				continue
			}
			snapshotOp.OperationIndexSnapshot.Forgot = true

			if err := taskRunner.UpdateOperation(op); err != nil {
				return fmt.Errorf("mark index snapshot operation %v as forgotten: %w", entry.id, err)
			}
			forgotCount++
		}
	}

	l.Sugar().Debugf("marked %v snapshot index operations as forgotten", forgotCount)

	return nil
}

func pickCanonicalIndexedSnapshot(
	ops []indexedSnapshotOp,
	backupFlowID int64,
	expectedInstance string,
	localInstanceID string,
	peerKeyByInstance map[string]string,
) indexedSnapshotOp {
	score := func(c indexedSnapshotOp) int {
		s := 0
		if backupFlowID != 0 && c.flowID == backupFlowID {
			s += 4
		}
		if expectedInstance == localInstanceID {
			if c.originalInstanceKeyid == "" {
				s += 2
			}
		} else if ownerKey, ok := peerKeyByInstance[expectedInstance]; ok {
			if c.originalInstanceKeyid == ownerKey {
				s += 2
			}
		} else if c.originalInstanceKeyid != "" {
			s += 2
		}
		if c.originalInstanceKeyid != "" {
			s += 1
		}
		return s
	}

	best := ops[0]
	bestScore := score(best)
	for _, cand := range ops[1:] {
		candScore := score(cand)
		if candScore > bestScore || (candScore == bestScore && cand.id < best.id) {
			best = cand
			bestScore = candScore
		}
	}
	return best
}

func isSoleOpInFlow(taskRunner TaskRunner, flowID int64) (bool, error) {
	count := 0
	if err := taskRunner.QueryOperations(oplog.Query{FlowID: &flowID}, func(op *v1.Operation) error {
		count++
		if count > 1 {
			return oplog.ErrStopIteration
		}
		return nil
	}); err != nil {
		return false, err
	}
	return count == 1, nil
}

// indexCurrentSnapshotIdsForRepo returns all non-forgotten index snapshot operations for the repo keyed by snapshot ID.
func indexCurrentSnapshotIdsForRepo(taskRunner TaskRunner, repoGUID string) (map[string][]indexedSnapshotOp, error) {
	knownOps := make(map[string][]indexedSnapshotOp)

	startTime := time.Now()
	if err := taskRunner.QueryOperations(oplog.Query{}.
		SetRepoGUID(repoGUID),
		func(op *v1.Operation) error {
			if snapshotOp, ok := op.Op.(*v1.Operation_OperationIndexSnapshot); ok {
				if !snapshotOp.OperationIndexSnapshot.GetForgot() {
					snapshotID := snapshotOp.OperationIndexSnapshot.GetSnapshot().GetId()
					if snapshotID == "" {
						snapshotID = op.GetSnapshotId()
					}
					if snapshotID == "" {
						return nil
					}
					knownOps[snapshotID] = append(knownOps[snapshotID], indexedSnapshotOp{
						id:                    op.Id,
						flowID:                op.FlowId,
						originalInstanceKeyid: op.OriginalInstanceKeyid,
					})
				}
			}
			return nil
		}); err != nil {
		return nil, err
	}
	zap.S().Debugf("found %v known snapshot IDs for repo %v in %v", len(knownOps), repoGUID, time.Since(startTime))
	return knownOps, nil
}

func planForSnapshot(snapshot *v1.ResticSnapshot) string {
	p := repo.PlanFromTags(snapshot.Tags)
	if p != "" {
		return p
	}
	return PlanForUnassociatedOperations
}

func instanceIDForSnapshot(snapshot *v1.ResticSnapshot) string {
	id := repo.InstanceIDFromTags(snapshot.Tags)
	if id != "" {
		return id
	}
	return InstanceIDForUnassociatedOperations
}
