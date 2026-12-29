package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"go.uber.org/zap"
)

// TaskCancelledError is returned when a task is cancelled.
type TaskCancelledError struct {
	System bool
}

func (e TaskCancelledError) Error() string {
	return "task cancelled"
}

func (e TaskCancelledError) Is(err error) bool {
	if _, ok := err.(TaskCancelledError); ok {
		return true
	}
	_, ok := err.(*TaskCancelledError)
	return ok
}

type RetryBackoffPolicy = func(attempt int) time.Duration

// TaskRetryError is returned when a task should be retried after a specified backoff duration.
type TaskRetryError struct {
	Err     error
	Backoff RetryBackoffPolicy
}

func (e *TaskRetryError) Error() string {
	return fmt.Sprintf("retry: %v", e.Err.Error())
}

func (e *TaskRetryError) Unwrap() error {
	return e.Err
}

func isNonErrorExit(err error) bool {
	var retryErr *TaskRetryError
	return errors.Is(err, TaskCancelledError{}) || errors.As(err, &retryErr)
}

// NotifyError triggers the specific error conditions provided followed by ANY_ERROR.
// Cancellation and retry control errors do not trigger error hooks.
// It returns the original error for convenience in chaining.
func NotifyError(ctx context.Context, runner TaskRunner, taskName string, err error, conditions ...v1.Hook_Condition) error {
	return NotifyErrorWithVars(ctx, runner, HookVars{Task: taskName}, err, conditions...)
}

// NotifyErrorWithVars triggers error hooks with caller-supplied HookVars.
// Specific error conditions are evaluated before ANY_ERROR, and any non-error
// trailing conditions (such as CONDITION_SNAPSHOT_END) are placed after ANY_ERROR.
// On context cancellation, error hooks are suppressed while trailing non-error
// cleanup/end conditions still run with a bounded non-cancelled context.
// It returns the original error for convenience in chaining.
func NotifyErrorWithVars(ctx context.Context, runner TaskRunner, vars HookVars, err error, conditions ...v1.Hook_Condition) error {
	if err == nil {
		return nil
	}
	if isNonErrorExit(err) {
		return err
	}

	var errorConditions []v1.Hook_Condition
	var trailing []v1.Hook_Condition
	for _, c := range conditions {
		if protoutil.IsErrorCondition(c) {
			errorConditions = append(errorConditions, c)
		} else {
			trailing = append(trailing, c)
		}
	}

	vars.Error = err.Error()

	if errors.Is(ctx.Err(), context.Canceled) || (ctx.Err() != nil && errors.Is(err, context.Canceled)) {
		if len(trailing) > 0 {
			hookCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			_ = runner.ExecuteHooks(hookCtx, trailing, vars)
		}
		return err
	}

	allConditions := append(errorConditions, v1.Hook_CONDITION_ANY_ERROR)
	allConditions = append(allConditions, trailing...)

	hookCtx := ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		hookCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
	}

	// Log the error via hooks. We ignore the error from ExecuteHooks itself to avoid masking the original error.
	_ = runner.ExecuteHooks(hookCtx, allConditions, vars)
	return err
}

// PostCompletionHookError wraps a post-side-effect hook error while stripping any
// *TaskRetryError wrapper so the orchestrator never retries an already-committed
// operation (such as a completed backup, forget, or prune).
func PostCompletionHookError(logger *zap.Logger, msg string, err error) error {
	if err == nil {
		return nil
	}
	var retryErr *TaskRetryError
	if errors.As(err, &retryErr) {
		if logger != nil {
			logger.Warn("ignoring retry policy on post-completion hook; operation already committed",
				zap.String("hook_phase", msg),
				zap.Error(err),
			)
		}
		inner := retryErr.Err
		for errors.As(inner, &retryErr) {
			inner = retryErr.Err
		}
		if inner != nil {
			return fmt.Errorf("%s (retry disallowed after completion): %w", msg, inner)
		}
		return fmt.Errorf("%s (retry disallowed after completion): %v", msg, err)
	}
	return fmt.Errorf("%s: %w", msg, err)
}
