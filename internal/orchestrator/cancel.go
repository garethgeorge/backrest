package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

func newTaskCancelledError(status v1.OperationStatus) tasks.TaskCancelledError {
	return tasks.TaskCancelledError{System: status == v1.OperationStatus_STATUS_SYSTEM_CANCELLED}
}

// opCancelCause is attached via context.WithCancelCause whenever CancelOperation
// or SchedulePendingInitialize explicitly cancels an execution. Plain parentCtx
// shutdown carries context.Canceled (not opCancelCause), preserving STATUS_ERROR
// with the shutdown note.
type opCancelCause struct {
	status v1.OperationStatus
}

func (c opCancelCause) Error() string {
	return fmt.Sprintf("operation cancelled (%v)", c.status)
}

func cancelStatusFromContext(ctx context.Context) v1.OperationStatus {
	if ctx == nil {
		return v1.OperationStatus_STATUS_UNKNOWN
	}
	var cause opCancelCause
	if errors.As(context.Cause(ctx), &cause) {
		return cause.status
	}
	return v1.OperationStatus_STATUS_UNKNOWN
}

// cancelRegistry maps active operation IDs to sets of cancelTokens so multiple
// tokens bound to the same opID never clobber each other and Cancel fans out
// to every bound token. Zero-value and nil-receiver safe.
// Lock order: Orchestrator.mu -> cancelRegistry.mu -> cancelToken.mu (never reversed).
type cancelRegistry struct {
	mu  sync.Mutex
	ops map[int64]map[*cancelToken]struct{}
}

func (r *cancelRegistry) NewToken() *cancelToken {
	return &cancelToken{reg: r}
}

func (r *cancelRegistry) Has(opID int64) bool {
	if r == nil || opID == 0 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.ops[opID]) > 0
}

func (r *cancelRegistry) Cancel(opID int64, status v1.OperationStatus) {
	if r == nil || opID == 0 {
		return
	}
	r.mu.Lock()
	set := r.ops[opID]
	if len(set) == 0 {
		r.mu.Unlock()
		return
	}
	tokens := make([]*cancelToken, 0, len(set))
	for tok := range set {
		tokens = append(tokens, tok)
	}
	r.mu.Unlock()

	for _, tok := range tokens {
		tok.Cancel(status)
	}
}

// WithOperationCancellation creates a single-op cancelToken, binds opID to it,
// composes parent with the token's cancellation signal, and returns
// (ctx, tok, cleanup) where cleanup releases all bindings and detaches ctx.
func (r *cancelRegistry) WithOperationCancellation(parent context.Context, opID int64) (context.Context, *cancelToken, func()) {
	tok := r.NewToken()
	tok.Bind(opID)
	ctx, detach := tok.WithContext(parent)
	return ctx, tok, func() {
		tok.Release()
		detach()
	}
}

// cancelToken represents the cancellation state of one logical execution
// (a queued flow or a ScopeFrame hook binding). Stores NO context.Context.
// Safe for concurrent use across multiple WithContext subscribers.
type cancelToken struct {
	reg    *cancelRegistry
	opIDs  []int64 // guarded by reg.mu
	mu     sync.Mutex
	status v1.OperationStatus
	nextID uint64
	subs   map[uint64]context.CancelCauseFunc
}

func (t *cancelToken) Bind(opID int64) {
	if t == nil || t.reg == nil || opID == 0 {
		return
	}
	t.reg.mu.Lock()
	if t.reg.ops == nil {
		t.reg.ops = make(map[int64]map[*cancelToken]struct{})
	}
	set := t.reg.ops[opID]
	if set == nil {
		set = make(map[*cancelToken]struct{}, 1)
		t.reg.ops[opID] = set
	}
	if _, exists := set[t]; !exists {
		set[t] = struct{}{}
		t.opIDs = append(t.opIDs, opID)
	}
	t.reg.mu.Unlock()
}

func (t *cancelToken) Unbind(opID int64) {
	if t == nil || t.reg == nil || opID == 0 {
		return
	}
	t.reg.mu.Lock()
	if set := t.reg.ops[opID]; set != nil {
		delete(set, t)
		if len(set) == 0 {
			delete(t.reg.ops, opID)
		}
	}
	for i, id := range t.opIDs {
		if id == opID {
			last := len(t.opIDs) - 1
			t.opIDs[i] = t.opIDs[last]
			t.opIDs = t.opIDs[:last]
			break
		}
	}
	t.reg.mu.Unlock()
}

// Release unbinds every opID currently bound to this token from its registry
// without cancelling the token or clearing its Status. Idempotent and nil-safe.
func (t *cancelToken) Release() {
	if t == nil || t.reg == nil {
		return
	}
	t.reg.mu.Lock()
	for _, opID := range t.opIDs {
		if set := t.reg.ops[opID]; set != nil {
			delete(set, t)
			if len(set) == 0 {
				delete(t.reg.ops, opID)
			}
		}
	}
	t.opIDs = nil
	t.reg.mu.Unlock()
}

// Cancel records the first cancellation status and synchronously cancels all
// subscribed contexts with opCancelCause{status} before releasing t.mu, so
// any observer seeing Status() != STATUS_UNKNOWN also sees ctx.Err() != nil.
// Safe under t.mu: stdlib CancelCauseFunc never runs user callbacks synchronously.
// Idempotent.
func (t *cancelToken) Cancel(status v1.OperationStatus) {
	if t == nil {
		return
	}
	if status == v1.OperationStatus_STATUS_UNKNOWN {
		status = v1.OperationStatus_STATUS_USER_CANCELLED
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.status == v1.OperationStatus_STATUS_UNKNOWN {
		t.status = status
	}
	cause := opCancelCause{status: t.status}
	subs := t.subs
	t.subs = nil
	for _, fn := range subs {
		fn(cause)
	}
}

func (t *cancelToken) Status() v1.OperationStatus {
	if t == nil {
		return v1.OperationStatus_STATUS_UNKNOWN
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// WithContext composes parent with this token's cancellation signal.
// Calling detach() removes only this subscriber and releases ctx WITHOUT
// cancelling the token (so retries can compose a fresh context on the same token).
func (t *cancelToken) WithContext(parent context.Context) (context.Context, func()) {
	if parent == nil {
		parent = context.Background()
	}
	if t == nil {
		ctx, cancel := context.WithCancelCause(parent)
		return ctx, func() { cancel(nil) }
	}
	t.mu.Lock()
	if t.status != v1.OperationStatus_STATUS_UNKNOWN {
		// Derive from WithoutCancel(parent) so an already-cancelled parent cannot
		// mask this token's explicit opCancelCause with plain context.Canceled.
		cause := opCancelCause{status: t.status}
		t.mu.Unlock()
		ctx, cancel := context.WithCancelCause(context.WithoutCancel(parent))
		cancel(cause)
		return ctx, func() { cancel(nil) }
	}
	ctx, cancel := context.WithCancelCause(parent)
	t.nextID++
	id := t.nextID
	if t.subs == nil {
		t.subs = make(map[uint64]context.CancelCauseFunc, 1)
	}
	t.subs[id] = cancel
	t.mu.Unlock()

	return ctx, func() {
		t.mu.Lock()
		delete(t.subs, id)
		t.mu.Unlock()
		cancel(nil)
	}
}
