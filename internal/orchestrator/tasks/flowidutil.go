package tasks

import (
	"fmt"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"go.uber.org/zap"
)

// FlowIDForSnapshotID returns the flow ID associated with the backup task that created snapshot ID or 0 if not found.
func FlowIDForSnapshotID(runner ScheduleContext, repoGUID string, snapshotID string) (int64, error) {
	var flowID int64
	if err := runner.QueryOperations(oplog.Query{SnapshotID: &snapshotID}, func(op *v1.Operation) error {
		if op.RepoGuid != repoGUID {
			// ignore operations from other repos, done here instead of in the query
			// to encourage sqlite to make the right index choice. SnapshotID is vastly
			// more selective than RepoGUID.
			return nil
		}
		backup, ok := op.Op.(*v1.Operation_OperationBackup)
		if !ok || backup.OperationBackup.GetDryRun() {
			return nil
		}
		if flowID != 0 {
			if op.FlowId != flowID {
				zap.L().Warn("multiple backup flow IDs found for snapshot; keeping first",
					zap.String("snapshot_id", snapshotID),
					zap.Int64("kept_flow_id", flowID),
					zap.Int64("extra_flow_id", op.FlowId))
			}
			return nil
		}
		flowID = op.FlowId
		return nil
	}); err != nil {
		return 0, fmt.Errorf("get flow id for snapshot %q : %w", snapshotID, err)
	}
	return flowID, nil
}
