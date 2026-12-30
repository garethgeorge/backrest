package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/garethgeorge/backrest/pkg/restic"
	"go.uber.org/zap"
)

var maxBackupErrorHistoryLength = 20 // arbitrary limit on the number of file read errors recorded in a backup operation to prevent it from growing too large.

// BackupTask is a scheduled backup operation.
type BackupTask struct {
	BaseTask
	force  bool
	dryRun bool
	didRun bool
	runAt  time.Time
}

var _ Task = &BackupTask{}

func NewScheduledBackupTask(repo *v1.Repo, plan *v1.Plan) *BackupTask {
	return &BackupTask{
		BaseTask: BaseTask{
			TaskType:   TaskTypeBackup,
			TaskName:   fmt.Sprintf("backup for plan %q", plan.Id),
			TaskRepo:   repo,
			TaskPlanID: plan.Id,
			TaskScope:  v1.Hook_SCOPE_TASK_BACKUP,
		},
	}
}

func NewOneoffBackupTask(repo *v1.Repo, plan *v1.Plan, at time.Time, dryRun bool) *BackupTask {
	return &BackupTask{
		BaseTask: BaseTask{
			TaskType:   TaskTypeBackup,
			TaskName:   fmt.Sprintf("backup for plan %q", plan.Id),
			TaskRepo:   repo,
			TaskPlanID: plan.Id,
			TaskScope:  v1.Hook_SCOPE_TASK_BACKUP,
		},
		force:  true,
		dryRun: dryRun,
		runAt:  at,
	}
}

func (t *BackupTask) Next(now time.Time, sctx ScheduleContext) (ScheduledTask, error) {
	if t.force {
		if t.didRun {
			return NeverScheduledTask, nil
		}
		t.didRun = true
		runAt := t.runAt
		if runAt.IsZero() {
			runAt = now
		}
		return ScheduledTask{
			RunAt: runAt,
			Op: &v1.Operation{
				Op: &v1.Operation_OperationBackup{
					OperationBackup: &v1.OperationBackup{
						DryRun: t.dryRun,
					},
				},
			},
		}, nil
	}

	plan, err := sctx.GetPlan(t.PlanID())
	if err != nil {
		return NeverScheduledTask, err
	}

	if plan.Schedule == nil {
		return NeverScheduledTask, nil
	}

	lastRan, err := findLastCompletedOpTime(sctx, oplog.Query{}.
		SetInstanceID(sctx.InstanceID()).
		SetRepoGUID(t.Repo().GetGuid()).
		SetPlanID(t.PlanID()),
		func(op *v1.Operation) bool {
			backup, ok := op.Op.(*v1.Operation_OperationBackup)
			return ok && !backup.OperationBackup.DryRun
		},
	)
	if err != nil {
		return NeverScheduledTask, fmt.Errorf("finding last backup run time: %w", err)
	}
	if lastRan.IsZero() {
		lastRan = now
	}
	if rescheduleAfter := sctx.RescheduleAfter(); !rescheduleAfter.IsZero() && rescheduleAfter.After(lastRan) {
		lastRan = rescheduleAfter
	}

	nextRun, err := protoutil.ResolveSchedule(plan.Schedule, lastRan, now)
	if errors.Is(err, protoutil.ErrScheduleDisabled) {
		return NeverScheduledTask, nil
	} else if err != nil {
		return NeverScheduledTask, fmt.Errorf("resolving schedule: %w", err)
	}

	if pausedUntil := sctx.PlanPausedUntil(t.PlanID()); pausedUntil.After(nextRun) {
		if _, isCron := plan.Schedule.GetSchedule().(*v1.Schedule_Cron); isCron && plan.Schedule.GetClock() != v1.Schedule_CLOCK_LAST_RUN_TIME {
			nextRun, err = protoutil.ResolveSchedule(plan.Schedule, lastRan, pausedUntil)
			if err != nil {
				return NeverScheduledTask, fmt.Errorf("resolving schedule after pause: %w", err)
			}
		} else {
			nextRun = pausedUntil
		}
	}

	return ScheduledTask{
		RunAt: nextRun,
		Op: &v1.Operation{
			Op: &v1.Operation_OperationBackup{
				OperationBackup: &v1.OperationBackup{
					DryRun: t.dryRun,
				},
			},
		},
	}, nil
}

func (t *BackupTask) Run(ctx context.Context, st ScheduledTask, runner TaskRunner) error {
	if err := runner.AssertInScope(v1.Hook_SCOPE_TASK_BACKUP); err != nil {
		return err
	}

	l := runner.Logger(ctx)

	startTime := time.Now()
	op := st.Op
	backupOp := &v1.Operation_OperationBackup{
		OperationBackup: &v1.OperationBackup{
			DryRun: t.dryRun,
		},
	}
	op.Op = backupOp

	// Keep SnapshotStats non-nil on early errors so backup exit templates never dereference nil.
	runner.ReportOutcome(ScopeResult{
		ExtraVars: func(hv *HookVars) {
			if hv.SnapshotStats == nil {
				hv.SnapshotStats = &restic.BackupProgressEntry{}
			}
		},
	})

	repo, err := runner.GetRepoOrchestrator(t.RepoID())
	if err != nil {
		return err
	}

	plan, err := runner.GetPlan(t.PlanID())
	if err != nil {
		return err
	}

	if err := repo.UnlockIfAutoEnabled(ctx); err != nil {
		return fmt.Errorf("auto unlock repo %q: %w", t.RepoID(), err)
	}

	paths, resolveWarnings, err := runner.ResolveBackupPaths(ctx, plan)
	if err != nil {
		return fmt.Errorf("resolve backup paths: %w", err)
	}

	updater := newDebouncedOpUpdater(time.Second, func() error {
		return runner.UpdateOperation(op)
	}, func(err error) {
		l.Sugar().Errorf("failed to update oplog with progress for backup: %v", err)
	})
	var lastFiles []string
	fileErrorCount := 0
	summary, err := repo.Backup(ctx, plan, paths, t.dryRun, func(entry *restic.BackupProgressEntry) {
		updater.Update(func() bool {
			if entry.MessageType == "status" {
				// prevents flickering output when a status entry omits the CurrentFiles property. Largely cosmetic.
				if len(entry.CurrentFiles) == 0 {
					entry.CurrentFiles = lastFiles
				} else {
					lastFiles = entry.CurrentFiles
				}

				backupOp.OperationBackup.LastStatus = protoutil.BackupProgressEntryToProto(entry)
			} else if entry.MessageType == "error" {
				l.Warn("error processing item", zap.String("item", entry.Item), zap.Any("error", entry.Error))
				fileErrorCount++
				backupError, err := protoutil.BackupProgressEntryToBackupError(entry)
				if err != nil {
					l.Error("failed to convert backup progress entry to backup error", zap.Error(err))
					return false
				}
				if len(backupOp.OperationBackup.Errors) >= maxBackupErrorHistoryLength ||
					slices.ContainsFunc(backupOp.OperationBackup.Errors, func(i *v1.BackupProgressError) bool {
						return i.Item == backupError.Item
					}) {
					return false
				}
				backupOp.OperationBackup.Errors = append(backupOp.OperationBackup.Errors, backupError)
			} else if entry.MessageType != "summary" && entry.MessageType != "verbose_status" {
				zap.S().Warnf("unexpected message type %q in backup progress entry", entry.MessageType)
			}

			return true
		})
	})
	updater.Wait()

	if summary == nil {
		summary = &restic.BackupProgressEntry{}
	}

	runner.ReportOutcome(ScopeResult{
		ExtraVars: func(hv *HookVars) {
			hv.SnapshotStats = summary
			hv.SnapshotId = summary.SnapshotId
		},
	})

	var warningMsg string
	if err != nil {
		if !errors.Is(err, restic.ErrPartialBackup) {
			return err
		}
		warningMsg = fmt.Sprintf("partial backup, %d files may not have been read completely.", fileErrorCount)
		op.Status = v1.OperationStatus_STATUS_WARNING
		op.DisplayMessage = "Partial backup, some files may not have been read completely."
	}

	op.SnapshotId = summary.SnapshotId
	backupOp.OperationBackup.LastStatus = protoutil.BackupProgressEntryToProto(summary)
	if backupOp.OperationBackup.LastStatus == nil {
		return fmt.Errorf("expected a final backup progress entry, got nil")
	}

	l.Info("backup complete", zap.String("plan", plan.Id), zap.Duration("duration", time.Since(startTime)), zap.Any("summary", backupOp.OperationBackup.LastStatus))

	appendDisplayMessage := func(msg string) {
		if op.DisplayMessage != "" {
			op.DisplayMessage += "\n" + msg
		} else {
			op.DisplayMessage = msg
		}
	}

	// Handle dry run - set display message and clear snapshot ID to prevent GC
	if t.dryRun {
		appendDisplayMessage("Dry run backup, not saved in repo")
		op.SnapshotId = ""
	}

	// Skip metrics for dry runs - no real data backed up
	if !t.dryRun {
		metric.GetRegistry().RecordBackupSummary(t.RepoID(), t.PlanID(), summary.TotalBytesProcessed, summary.DataAdded, int64(fileErrorCount))
	}

	// Determine if we should skip follow-up tasks
	skipFollowUpTasks := summary.SnapshotId == "" || t.dryRun

	if summary.SnapshotId == "" && !t.dryRun {
		// --skip-if-unchanged case: no changes in source data
		appendDisplayMessage("No snapshot added, possibly due to no changes in the source data.")
	}

	if !skipFollowUpTasks {
		// Add followup steps to the active flow with IndexSnapshots before OneoffForget.
		at := time.Now()
		if schedErr := runner.AddFlowStep(NewOneoffIndexSnapshotsTask(t.Repo(), at)); schedErr != nil {
			l.Error("failed to add index snapshots flow step", zap.Error(schedErr))
		}
		// Skip per-plan forget only if the repo has an *active* scheduled forget
		// policy. A forgetPolicy with a disabled schedule (the WebUI's default for
		// new repos) must not suppress per-plan retention, otherwise no forget
		// runs at either level and snapshots are retained forever.
		repoConfig, _ := runner.GetRepo(t.RepoID())
		if !protoutil.ScheduleEnabled(repoConfig.GetForgetPolicy().GetSchedule()) {
			if plan.Retention != nil && !protoutil.IsRetentionPolicyKeepAll(plan.Retention) {
				if schedErr := runner.AddFlowStep(NewOneoffForgetTask(t.Repo(), t.PlanID(), op.FlowId, at)); schedErr != nil {
					l.Error("failed to add forget flow step", zap.Error(schedErr))
				}
			}
		}
	}

	if len(resolveWarnings) > 0 {
		warnMsg := strings.Join(resolveWarnings, "\n")
		op.Status = v1.OperationStatus_STATUS_WARNING
		appendDisplayMessage(warnMsg)
		if warningMsg != "" {
			warningMsg += "; " + warnMsg
		} else {
			warningMsg = warnMsg
		}
	}

	switch {
	case err != nil || len(resolveWarnings) > 0:
		runner.ReportOutcome(ScopeResult{Status: ScopeStatusWarning, Warning: warningMsg})
	case summary.SnapshotId == "" && !t.dryRun:
		runner.ReportOutcome(ScopeResult{Status: ScopeStatusSkipped})
	default:
		runner.ReportOutcome(ScopeResult{Status: ScopeStatusSuccess})
	}

	return nil
}
