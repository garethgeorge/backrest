package hook

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

// NewRunHookTask constructs a one-off Task wrapping a single hook edge invocation
// recorded as an OperationRunHook in OpLog.
func NewRunHookTask(
	title string,
	repo *v1.Repo,
	planID string,
	flowID int64,
	parentOpID int64,
	hook *v1.Hook,
	scope v1.Hook_Scope,
	edge v1.Hook_Edge,
	legacyCond v1.Hook_Condition,
	run func(ctx context.Context, taskRunner tasks.TaskRunner) error,
) tasks.Task {
	if planID == "" {
		planID = tasks.PlanForSystemTasks
	}
	triggerLabel := edge.String()
	if legacyCond != v1.Hook_CONDITION_UNKNOWN {
		triggerLabel = legacyCond.String()
	} else if scope != v1.Hook_SCOPE_UNSPECIFIED {
		triggerLabel = fmt.Sprintf("%s:%s", scope, edge)
	}
	return &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeHook,
			TaskName:   fmt.Sprintf("run hook %v", title),
			TaskRepo:   repo,
			TaskPlanID: planID,
		},
		FlowID: flowID,
		RunAt:  time.Now(),
		ProtoOp: &v1.Operation{
			DisplayMessage: fmt.Sprintf("running %v triggered by %v", title, triggerLabel),
			Op: &v1.Operation_OperationRunHook{
				OperationRunHook: &v1.OperationRunHook{
					Name:      title,
					Condition: legacyCond,
					Scope:     scope,
					Edge:      edge,
					ParentOp:  parentOpID,
				},
			},
		},
		Do: func(ctx context.Context, st tasks.ScheduledTask, taskRunner tasks.TaskRunner) error {
			if run == nil {
				return nil
			}
			if err := run(ctx, taskRunner); err != nil {
				return ApplyErrorPolicyForContext(ctx, hook.GetOnError(), err)
			}
			return nil
		},
	}
}

// ApplyErrorPolicyForContext applies onError and downgrades HookErrorRetry when
// ctx is already cancelled or expired: context.Canceled becomes
// HookErrorRequestCancel, while deadline expiration becomes HookErrorFatal so
// timeouts are never misclassified as cancellations or silently ignored on exit.
func ApplyErrorPolicyForContext(ctx context.Context, onError v1.Hook_OnError, err error) error {
	if err == nil {
		return nil
	}
	err = ApplyHookErrorPolicy(onError, err)
	if ctx != nil && ctx.Err() != nil {
		var retryErr *HookErrorRetry
		if errors.As(err, &retryErr) {
			if errors.Is(ctx.Err(), context.Canceled) {
				return &HookErrorRequestCancel{Err: retryErr.Err}
			}
			return &HookErrorFatal{Err: retryErr.Err}
		}
	}
	return err
}

// ApplyHookErrorPolicy wraps err according to onError.
func ApplyHookErrorPolicy(onError v1.Hook_OnError, err error) error {
	if err == nil || IsHaltingError(err) {
		return err
	}

	switch onError {
	case v1.Hook_ON_ERROR_CANCEL:
		return &HookErrorRequestCancel{Err: err}
	case v1.Hook_ON_ERROR_FATAL:
		return &HookErrorFatal{Err: err}
	case v1.Hook_ON_ERROR_RETRY_1MINUTE:
		return &HookErrorRetry{Err: err, Backoff: func(attempt int) time.Duration {
			return 1 * time.Minute
		}}
	case v1.Hook_ON_ERROR_RETRY_10MINUTES:
		return &HookErrorRetry{Err: err, Backoff: func(attempt int) time.Duration {
			return 10 * time.Minute
		}}
	case v1.Hook_ON_ERROR_RETRY_EXPONENTIAL_BACKOFF:
		return &HookErrorRetry{Err: err, Backoff: func(attempt int) time.Duration {
			attempt = min(max(attempt, 1), 10)
			return min(time.Duration(1<<(attempt-1))*10*time.Second, time.Hour)
		}}
	case v1.Hook_ON_ERROR_IGNORE:
		return err
	default:
		panic(fmt.Sprintf("unknown on_error policy %v", onError))
	}
}

// IsHaltingError returns true if the error is a fatal error or a request to cancel or retry the operation.
func IsHaltingError(err error) bool {
	var fatalErr *HookErrorFatal
	var cancelErr *HookErrorRequestCancel
	var retryErr *HookErrorRetry
	return errors.As(err, &fatalErr) || errors.As(err, &cancelErr) || errors.As(err, &retryErr)
}
