package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/metric"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/garethgeorge/backrest/pkg/restic"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

var maxBackupErrorHistoryLength = 20 // arbitrary limit on the number of file read errors recorded in a backup operation to prevent it from growing too large.

// BackupTask is a scheduled backup operation.
type BackupTask struct {
	BaseTask
	force  bool
	dryRun bool
	didRun bool
}

var _ Task = &BackupTask{}

func NewScheduledBackupTask(repo *v1.Repo, plan *v1.Plan) *BackupTask {
	return &BackupTask{
		BaseTask: BaseTask{
			TaskType:   "backup",
			TaskName:   fmt.Sprintf("backup for plan %q", plan.Id),
			TaskRepo:   repo,
			TaskPlanID: plan.Id,
		},
	}
}

func NewOneoffBackupTask(repo *v1.Repo, plan *v1.Plan, at time.Time, dryRun bool) *BackupTask {
	return &BackupTask{
		BaseTask: BaseTask{
			TaskType:   "backup",
			TaskName:   fmt.Sprintf("backup for plan %q", plan.Id),
			TaskRepo:   repo,
			TaskPlanID: plan.Id,
		},
		force:  true,
		dryRun: dryRun,
	}
}

func (t *BackupTask) Next(now time.Time, runner TaskRunner) (ScheduledTask, error) {
	if t.force {
		if t.didRun {
			return NeverScheduledTask, nil
		}
		t.didRun = true
		return ScheduledTask{
			RunAt: now,
			Op: &v1.Operation{
				Op: &v1.Operation_OperationBackup{
					OperationBackup: &v1.OperationBackup{
						DryRun: t.dryRun,
					},
				},
			},
		}, nil
	}

	plan, err := runner.GetPlan(t.PlanID())
	if err != nil {
		return NeverScheduledTask, err
	}

	if plan.Schedule == nil {
		return NeverScheduledTask, nil
	}

	var lastRan time.Time
	if err := runner.QueryOperations(oplog.Query{}.
		SetInstanceID(runner.InstanceID()).
		SetRepoGUID(t.Repo().GetGuid()).
		SetPlanID(t.PlanID()).
		SetReversed(true), func(op *v1.Operation) error {
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
			return nil
		}
		if backup, ok := op.Op.(*v1.Operation_OperationBackup); ok && op.UnixTimeEndMs != 0 && !backup.OperationBackup.DryRun {
			lastRan = time.Unix(0, op.UnixTimeEndMs*int64(time.Millisecond))
			return oplog.ErrStopIteration
		}
		return nil
	}); err != nil {
		return NeverScheduledTask, fmt.Errorf("finding last backup run time: %w", err)
	} else if lastRan.IsZero() {
		lastRan = time.Now()
	}

	nextRun, err := protoutil.ResolveSchedule(plan.Schedule, lastRan, now)
	if errors.Is(err, protoutil.ErrScheduleDisabled) {
		return NeverScheduledTask, nil
	} else if err != nil {
		return NeverScheduledTask, fmt.Errorf("resolving schedule: %w", err)
	}

	if pauseProvider, ok := runner.(PlanPauseProvider); ok {
		if pausedUntil := pauseProvider.PlanPausedUntil(t.PlanID()); pausedUntil.After(nextRun) {
			if _, isCron := plan.Schedule.GetSchedule().(*v1.Schedule_Cron); isCron && plan.Schedule.GetClock() != v1.Schedule_CLOCK_LAST_RUN_TIME {
				nextRun, err = protoutil.ResolveSchedule(plan.Schedule, lastRan, pausedUntil)
				if err != nil {
					return NeverScheduledTask, fmt.Errorf("resolving schedule after pause: %w", err)
				}
			} else {
				nextRun = pausedUntil
			}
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
	l := runner.Logger(ctx)

	startTime := time.Now()
	op := st.Op
	backupOp := &v1.Operation_OperationBackup{
		OperationBackup: &v1.OperationBackup{
			DryRun: t.dryRun,
		},
	}
	op.Op = backupOp

	// Helper to notify of errors during backup execution.
	// Once snapshot start succeeds, also include CONDITION_SNAPSHOT_END so start/end hooks remain paired.
	started := false
	notifyError := func(err error, vars HookVars) error {
		vars.Task = t.Name()
		if started {
			if vars.SnapshotStats == nil {
				vars.SnapshotStats = &restic.BackupProgressEntry{}
			}
			return NotifyErrorWithVars(ctx, runner, vars, err, v1.Hook_CONDITION_SNAPSHOT_ERROR, v1.Hook_CONDITION_SNAPSHOT_END)
		}
		return NotifyErrorWithVars(ctx, runner, vars, err, v1.Hook_CONDITION_SNAPSHOT_ERROR)
	}

	repo, err := runner.GetRepoOrchestrator(t.RepoID())
	if err != nil {
		return notifyError(err, HookVars{})
	}

	plan, err := runner.GetPlan(t.PlanID())
	if err != nil {
		return notifyError(err, HookVars{})
	}

	if err := runner.ExecuteHooks(ctx, []v1.Hook_Condition{
		v1.Hook_CONDITION_SNAPSHOT_START,
	}, HookVars{}); err != nil {
		return notifyError(fmt.Errorf("snapshot start hook: %w", err), HookVars{})
	}
	started = true

	if err := repo.UnlockIfAutoEnabled(ctx); err != nil {
		return notifyError(fmt.Errorf("auto unlock repo %q: %w", t.RepoID(), err), HookVars{})
	}

	effectivePlan := plan
	var prepWarnings []string
	var prepCleanup func() error
	var cleanupOnce sync.Once
	var cleanupErr error
	runCleanup := func() {
		cleanupOnce.Do(func() {
			if prepCleanup != nil {
				cleanupErr = prepCleanup()
			}
		})
	}
	defer runCleanup()

	if provider, ok := runner.(BackupPreparerProvider); ok {
		if preparer := provider.BackupPreparer(); preparer != nil {
			prep, prepErr := preparer.PrepareBackup(ctx, plan, t.dryRun)
			if prepErr != nil {
				return notifyError(fmt.Errorf("prepare backup: %w", prepErr), HookVars{})
			}
			if prep != nil {
				prepWarnings = prep.Warnings
				prepCleanup = prep.Cleanup
				effectivePlan = proto.Clone(plan).(*v1.Plan)
				effectivePlan.Paths = prep.Paths
			}
		}
	}

	var sendWg sync.WaitGroup
	lastSent := time.Now() // debounce progress updates, these can endup being very frequent.
	var lastFiles []string
	fileErrorCount := 0
	summary, err := repo.Backup(ctx, effectivePlan, t.dryRun, func(entry *restic.BackupProgressEntry) {
		sendWg.Wait()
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
				return
			}
			if len(backupOp.OperationBackup.Errors) > maxBackupErrorHistoryLength ||
				slices.ContainsFunc(backupOp.OperationBackup.Errors, func(i *v1.BackupProgressError) bool {
					return i.Item == backupError.Item
				}) {
				return
			}
			backupOp.OperationBackup.Errors = append(backupOp.OperationBackup.Errors, backupError)
		} else if entry.MessageType != "summary" && entry.MessageType != "verbose_status" {
			zap.S().Warnf("unexpected message type %q in backup progress entry", entry.MessageType)
		}

		if time.Since(lastSent) <= 1000*time.Millisecond {
			return
		}
		lastSent = time.Now()

		sendWg.Add(1)
		go func() {
			if err := runner.UpdateOperation(op); err != nil {
				l.Sugar().Errorf("failed to update oplog with progress for backup: %v", err)
			}
			sendWg.Done()
		}()
	})
	sendWg.Wait()

	runCleanup()
	if cleanupErr != nil {
		l.Warn("backup preparation cleanup failed", zap.Error(cleanupErr))
	}

	if summary == nil {
		summary = &restic.BackupProgressEntry{}
	}

	vars := HookVars{
		Task:          t.Name(),
		SnapshotStats: summary,
		SnapshotId:    summary.SnapshotId,
	}

	var conditions []v1.Hook_Condition

	if err != nil {
		if !errors.Is(err, restic.ErrPartialBackup) {
			return notifyError(err, vars)
		}
		vars.Error = fmt.Sprintf("partial backup, %d files may not have been read completely.", len(backupOp.OperationBackup.Errors))
		op.Status = v1.OperationStatus_STATUS_WARNING
		op.DisplayMessage = "Partial backup, some files may not have been read completely."
	}

	op.SnapshotId = summary.SnapshotId
	backupOp.OperationBackup.LastStatus = protoutil.BackupProgressEntryToProto(summary)
	if backupOp.OperationBackup.LastStatus == nil {
		return notifyError(fmt.Errorf("expected a final backup progress entry, got nil"), vars)
	}

	l.Info("backup complete", zap.String("plan", plan.Id), zap.Duration("duration", time.Since(startTime)), zap.Any("summary", backupOp.OperationBackup.LastStatus))

	// Handle dry run - set display message and clear snapshot ID to prevent GC
	if t.dryRun {
		op.DisplayMessage = "Dry run backup, not saved in repo"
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
		op.DisplayMessage = "No snapshot added, possibly due to no changes in the source data."
		conditions = append(conditions, v1.Hook_CONDITION_SNAPSHOT_SKIPPED)
	}

	if !skipFollowUpTasks {
		// schedule followup tasks if a snapshot was added
		at := time.Now()
		// Skip per-plan forget only if the repo has an *active* scheduled forget
		// policy. A forgetPolicy with a disabled schedule (the WebUI's default for
		// new repos) must not suppress per-plan retention, otherwise no forget
		// runs at either level and snapshots are retained forever.
		repoConfig, _ := runner.GetRepo(t.RepoID())
		if !protoutil.ScheduleEnabled(repoConfig.GetForgetPolicy().GetSchedule()) {
			if plan.Retention != nil && !protoutil.IsRetentionPolicyKeepAll(plan.Retention) {
				if schedErr := runner.ScheduleTask(NewOneoffForgetTask(t.Repo(), t.PlanID(), op.FlowId, at), TaskPriorityForget); schedErr != nil {
					l.Error("failed to schedule forget task", zap.Error(schedErr))
				}
			}
		}
		if schedErr := runner.ScheduleTask(NewOneoffIndexSnapshotsTask(t.Repo(), at), TaskPriorityIndexSnapshots); schedErr != nil {
			l.Error("failed to schedule index snapshots task", zap.Error(schedErr))
		}
	}

	if len(prepWarnings) > 0 {
		var warnMsg string
		if len(prepWarnings) == 1 {
			warnMsg = prepWarnings[0]
		} else {
			warnMsg = fmt.Sprintf("Skipped %d unreadable mount(s):\n%s", len(prepWarnings), strings.Join(prepWarnings, "\n"))
		}
		op.Status = v1.OperationStatus_STATUS_WARNING
		if op.DisplayMessage != "" {
			op.DisplayMessage += "\n" + warnMsg
		} else {
			op.DisplayMessage = warnMsg
		}
		if vars.Error != "" {
			vars.Error += "; " + warnMsg
		} else {
			vars.Error = warnMsg
		}
	}

	if err == nil && len(prepWarnings) == 0 {
		conditions = append(conditions, v1.Hook_CONDITION_SNAPSHOT_SUCCESS)
	} else {
		conditions = append(conditions, v1.Hook_CONDITION_SNAPSHOT_WARNING)
	}
	conditions = append(conditions, v1.Hook_CONDITION_SNAPSHOT_END)
	if err := runner.ExecuteHooks(ctx, conditions, vars); err != nil {
		return PostCompletionHookError(l, "snapshot end hook", err)
	}

	return nil
}
