package tasks

import (
	"context"
	"errors"
)

// ScopeStatus represents the outcome of an execution scope ordered by roll-up
// priority: ERROR > CANCELLED > RETRYING > WARNING > SUCCESS > SKIPPED > UNSET.
type ScopeStatus int

const (
	ScopeStatusUnset ScopeStatus = iota
	ScopeStatusSkipped
	ScopeStatusSuccess
	ScopeStatusWarning
	ScopeStatusRetrying
	ScopeStatusCancelled
	ScopeStatusError
)

// Merge returns the higher-priority status in the roll-up lattice.
func (s ScopeStatus) Merge(other ScopeStatus) ScopeStatus {
	if other > s {
		return other
	}
	return s
}

// Resolve finalizes an unset status to ScopeStatusSuccess when a scope exits.
func (s ScopeStatus) Resolve() ScopeStatus {
	if s == ScopeStatusUnset {
		return ScopeStatusSuccess
	}
	return s
}

// ScopeResult captures a task or child scope's reported outcome for hook dispatch
// and parent roll-up. ExtraVars is strictly scope-local and is never propagated upward.
type ScopeResult struct {
	Status    ScopeStatus
	Err       error
	Warning   string
	ExtraVars func(*HookVars)
}

// Merge combines r with other using the ScopeStatus priority lattice and chains
// ExtraVars closures in registration order. Callers propagating results upward
// across scope boundaries must omit ExtraVars.
func (r *ScopeResult) Merge(other ScopeResult) {
	if other.Err != nil && (r.Err == nil || other.Status > r.Status) {
		r.Err = other.Err
	}
	r.Status = r.Status.Merge(other.Status)
	if other.Warning != "" {
		if r.Warning == "" {
			r.Warning = other.Warning
		} else {
			r.Warning += "; " + other.Warning
		}
	}
	if other.ExtraVars != nil {
		prev := r.ExtraVars
		next := other.ExtraVars
		if prev == nil {
			r.ExtraVars = next
		} else {
			r.ExtraVars = func(hv *HookVars) {
				prev(hv)
				next(hv)
			}
		}
	}
}

// ClassifyScopeError maps an execution error and context state to a ScopeStatus.
// Context deadline expiration still classifies as ScopeStatusError; only explicit
// cancellation or context.Canceled classifies as ScopeStatusCancelled.
func ClassifyScopeError(ctx context.Context, err error) ScopeStatus {
	if err == nil {
		return ScopeStatusUnset
	}
	var retryErr *TaskRetryError
	switch {
	case errors.Is(err, TaskCancelledError{}):
		return ScopeStatusCancelled
	case ctx != nil && (errors.Is(ctx.Err(), context.Canceled) || (ctx.Err() != nil && errors.Is(err, context.Canceled))):
		return ScopeStatusCancelled
	case errors.As(err, &retryErr):
		return ScopeStatusRetrying
	default:
		return ScopeStatusError
	}
}
