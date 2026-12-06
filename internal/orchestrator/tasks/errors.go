package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/protoutil"
)

// TaskCancelledError is returned when a task is cancelled.
type TaskCancelledError struct {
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

func (e TaskRetryError) Error() string {
	return fmt.Sprintf("retry: %v", e.Err.Error())
}

func (e TaskRetryError) Unwrap() error {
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
// It returns the original error for convenience in chaining.
func NotifyErrorWithVars(ctx context.Context, runner TaskRunner, vars HookVars, err error, conditions ...v1.Hook_Condition) error {
	if err == nil {
		return nil
	}
	if isNonErrorExit(err) {
		return err
	}

	var allConditions []v1.Hook_Condition
	var trailing []v1.Hook_Condition
	for _, c := range conditions {
		if protoutil.IsErrorCondition(c) {
			allConditions = append(allConditions, c)
		} else {
			trailing = append(trailing, c)
		}
	}
	allConditions = append(allConditions, v1.Hook_CONDITION_ANY_ERROR)
	allConditions = append(allConditions, trailing...)

	vars.Error = err.Error()
	// Log the error via hooks. We ignore the error from ExecuteHooks itself to avoid masking the original error.
	_ = runner.ExecuteHooks(ctx, allConditions, vars)
	return err
}
