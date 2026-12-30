package tasks

import (
	"errors"
	"fmt"
	"time"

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
