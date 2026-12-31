package orchestrator

import (
	"context"
	"sync"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCancelTokenMultipleSubscribersAndIdempotency(t *testing.T) {
	t.Parallel()

	var reg cancelRegistry
	tok := reg.NewToken()

	ctx1, detach1 := tok.WithContext(context.Background())
	ctx2, detach2 := tok.WithContext(context.Background())
	ctx3, detach3 := tok.WithContext(context.Background())

	// Detaching one subscriber must not affect siblings or cancel the token.
	detach1()
	detach1() // idempotent
	assert.ErrorIs(t, ctx1.Err(), context.Canceled)
	assert.Equal(t, v1.OperationStatus_STATUS_UNKNOWN, cancelStatusFromContext(ctx1))
	assert.NoError(t, ctx2.Err())
	assert.NoError(t, ctx3.Err())
	assert.Equal(t, v1.OperationStatus_STATUS_UNKNOWN, tok.Status())

	// First cancel status wins; all remaining subscribers cancel synchronously.
	tok.Cancel(v1.OperationStatus_STATUS_USER_CANCELLED)
	tok.Cancel(v1.OperationStatus_STATUS_SYSTEM_CANCELLED) // idempotent; must not overwrite status

	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, tok.Status())
	assert.ErrorIs(t, ctx2.Err(), context.Canceled)
	assert.ErrorIs(t, ctx3.Err(), context.Canceled)
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, cancelStatusFromContext(ctx2))
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, cancelStatusFromContext(ctx3))

	// WithContext after Cancel returns an already-cancelled ctx with opCancelCause
	// even when derived from an already-cancelled parent.
	parentCtx, parentCancel := context.WithCancel(context.Background())
	parentCancel()
	ctx4, detach4 := tok.WithContext(parentCtx)
	assert.ErrorIs(t, ctx4.Err(), context.Canceled)
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, cancelStatusFromContext(ctx4))

	// SYSTEM_CANCELLED wins when recorded first and is not masked by cancelled parent.
	sysTok := reg.NewToken()
	sysTok.Cancel(v1.OperationStatus_STATUS_SYSTEM_CANCELLED)
	sysTok.Cancel(v1.OperationStatus_STATUS_USER_CANCELLED)
	assert.Equal(t, v1.OperationStatus_STATUS_SYSTEM_CANCELLED, sysTok.Status())
	ctx5, detach5 := sysTok.WithContext(parentCtx)
	assert.ErrorIs(t, ctx5.Err(), context.Canceled)
	assert.Equal(t, v1.OperationStatus_STATUS_SYSTEM_CANCELLED, cancelStatusFromContext(ctx5))

	detach2()
	detach3()
	detach4()
	detach5()
}

func TestCancelTokenConcurrentWithContextAndCancel(t *testing.T) {
	t.Parallel()

	var reg cancelRegistry
	tok := reg.NewToken()

	const n = 32
	var wg sync.WaitGroup
	wg.Add(n + 1)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			ctx, detach := tok.WithContext(context.Background())
			defer detach()
			<-ctx.Done()
			assert.Equal(t, v1.OperationStatus_STATUS_SYSTEM_CANCELLED, cancelStatusFromContext(ctx))
		}()
	}
	go func() {
		defer wg.Done()
		tok.Cancel(v1.OperationStatus_STATUS_SYSTEM_CANCELLED)
	}()
	wg.Wait()
}

func TestCancelTokenParentCancelDoesNotCancelToken(t *testing.T) {
	t.Parallel()

	var reg cancelRegistry
	tok := reg.NewToken()

	parentCtx, parentCancel := context.WithCancel(context.Background())
	ctx1, detach1 := tok.WithContext(parentCtx)
	parentCancel()

	assert.ErrorIs(t, ctx1.Err(), context.Canceled)
	assert.Equal(t, v1.OperationStatus_STATUS_UNKNOWN, cancelStatusFromContext(ctx1))
	assert.Equal(t, v1.OperationStatus_STATUS_UNKNOWN, tok.Status())
	detach1()

	// Subsequent attempt on same token with a live parent succeeds cleanly.
	ctx2, detach2 := tok.WithContext(context.Background())
	defer detach2()
	assert.NoError(t, ctx2.Err())
}

func TestCancelTokenDetachAllowsRetryAttempt(t *testing.T) {
	t.Parallel()

	var reg cancelRegistry
	tok := reg.NewToken()
	tok.Bind(42)

	attempt1, detach1 := tok.WithContext(context.Background())
	detach1()
	assert.ErrorIs(t, attempt1.Err(), context.Canceled)
	assert.Equal(t, v1.OperationStatus_STATUS_UNKNOWN, tok.Status())
	assert.True(t, reg.Has(42))

	attempt2, detach2 := tok.WithContext(context.Background())
	defer detach2()
	assert.NoError(t, attempt2.Err())

	reg.Cancel(42, v1.OperationStatus_STATUS_USER_CANCELLED)
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, cancelStatusFromContext(attempt2))
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, tok.Status())
}

func TestCancelRegistryMultiTokenFanoutAndWithOperationCancellation(t *testing.T) {
	t.Parallel()

	var reg cancelRegistry
	tok1 := reg.NewToken()
	tok2 := reg.NewToken()

	tok1.Bind(10)
	tok2.Bind(10)
	assert.True(t, reg.Has(10))

	// Unbinding tok1 leaves tok2 registered.
	tok1.Unbind(10)
	assert.True(t, reg.Has(10))

	// Re-bind tok1 and verify Cancel fans out to both tokens.
	tok1.Bind(10)
	reg.Cancel(10, v1.OperationStatus_STATUS_USER_CANCELLED)
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, tok1.Status())
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, tok2.Status())

	tok1.Unbind(10)
	assert.True(t, reg.Has(10))
	tok2.Unbind(10)
	assert.False(t, reg.Has(10))

	// Zero opID is ignored.
	tok1.Bind(0)
	assert.False(t, reg.Has(0))

	ctx, opTok, cleanup := reg.WithOperationCancellation(context.Background(), 99)
	require.NotNil(t, opTok)
	assert.True(t, reg.Has(99))
	reg.Cancel(99, v1.OperationStatus_STATUS_UNKNOWN) // defaults to USER_CANCELLED
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, opTok.Status())
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, cancelStatusFromContext(ctx))
	cleanup()
	assert.False(t, reg.Has(99))

	// WithOperationCancellation with nil and already-cancelled parents.
	nilCtx, _, nilCleanup := reg.WithOperationCancellation(nil, 100)
	assert.NoError(t, nilCtx.Err())
	nilCleanup()

	deadCtx, deadCancel := context.WithCancel(context.Background())
	deadCancel()
	deadOpCtx, _, deadCleanup := reg.WithOperationCancellation(deadCtx, 101)
	assert.ErrorIs(t, deadOpCtx.Err(), context.Canceled)
	assert.Equal(t, v1.OperationStatus_STATUS_UNKNOWN, cancelStatusFromContext(deadOpCtx))
	deadCleanup()
}

func TestCancelRegistryConcurrentStress(t *testing.T) {
	t.Parallel()

	var reg cancelRegistry
	const workers = 16
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		id := int64(i%4 + 1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				ctx, tok, cleanup := reg.WithOperationCancellation(context.Background(), id)
				_ = reg.Has(id)
				if j%3 == 0 {
					reg.Cancel(id, v1.OperationStatus_STATUS_USER_CANCELLED)
				}
				if j%5 == 0 {
					tok.Cancel(v1.OperationStatus_STATUS_SYSTEM_CANCELLED)
				}
				_ = ctx.Err()
				cleanup()
			}
		}()
	}
	wg.Wait()
	for id := int64(1); id <= 4; id++ {
		assert.False(t, reg.Has(id))
	}
}

func TestCancelNilReceiversAreSafe(t *testing.T) {
	t.Parallel()

	var nilReg *cancelRegistry
	assert.False(t, nilReg.Has(1))
	nilReg.Cancel(1, v1.OperationStatus_STATUS_USER_CANCELLED)
	tok := nilReg.NewToken()
	tok.Bind(1)
	tok.Unbind(1)
	assert.Equal(t, v1.OperationStatus_STATUS_UNKNOWN, tok.Status())

	ctx, opTok, cleanup := nilReg.WithOperationCancellation(context.Background(), 1)
	assert.NotNil(t, opTok)
	assert.NoError(t, ctx.Err())
	cleanup()

	var nilTok *cancelToken
	nilTok.Bind(1)
	nilTok.Unbind(1)
	nilTok.Release()
	nilTok.Cancel(v1.OperationStatus_STATUS_USER_CANCELLED)
	assert.Equal(t, v1.OperationStatus_STATUS_UNKNOWN, nilTok.Status())
	ctx2, detach := nilTok.WithContext(nil)
	assert.NoError(t, ctx2.Err())
	detach()
	assert.Equal(t, v1.OperationStatus_STATUS_UNKNOWN, cancelStatusFromContext(nil))
}

func TestCancelTokenRelease(t *testing.T) {
	t.Parallel()
	var reg cancelRegistry
	tok := reg.NewToken()
	tok.Bind(11)
	tok.Bind(11) // duplicate bind must not leak on Release
	tok.Bind(22)
	assert.True(t, reg.Has(11))
	assert.True(t, reg.Has(22))

	reg.Cancel(11, v1.OperationStatus_STATUS_USER_CANCELLED)
	tok.Release()
	tok.Release() // idempotent
	assert.False(t, reg.Has(11))
	assert.False(t, reg.Has(22))
	assert.Equal(t, v1.OperationStatus_STATUS_USER_CANCELLED, tok.Status())
}
