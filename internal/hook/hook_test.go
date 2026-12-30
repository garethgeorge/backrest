package hook

import (
	"context"
	"errors"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

// TestApplyHookErrorPolicy tests that ApplyHookErrorPolicy is defined for all values of Hook_OnError.
func TestApplyHookErrorPolicy(t *testing.T) {
	values := v1.Hook_OnError(0).Descriptor().Values()
	for i := 0; i < values.Len(); i++ {
		ApplyHookErrorPolicy(v1.Hook_OnError(values.Get(i).Number()), errors.New("an error"))
	}
}

func TestApplyErrorPolicyForContextWithCancelledContext(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		onError     v1.Hook_OnError
		wantHalting bool
		wantFatal   bool
		wantCancel  bool
	}{
		{
			name:        "ON_ERROR_IGNORE returns non-halting context error",
			onError:     v1.Hook_ON_ERROR_IGNORE,
			wantHalting: false,
		},
		{
			name:        "ON_ERROR_FATAL wraps as HookErrorFatal",
			onError:     v1.Hook_ON_ERROR_FATAL,
			wantHalting: true,
			wantFatal:   true,
		},
		{
			name:        "ON_ERROR_CANCEL wraps as HookErrorRequestCancel",
			onError:     v1.Hook_ON_ERROR_CANCEL,
			wantHalting: true,
			wantCancel:  true,
		},
		{
			name:        "ON_ERROR_RETRY_1MINUTE downgrades to HookErrorRequestCancel",
			onError:     v1.Hook_ON_ERROR_RETRY_1MINUTE,
			wantHalting: true,
			wantCancel:  true,
		},
		{
			name:        "ON_ERROR_RETRY_10MINUTES downgrades to HookErrorRequestCancel",
			onError:     v1.Hook_ON_ERROR_RETRY_10MINUTES,
			wantHalting: true,
			wantCancel:  true,
		},
		{
			name:        "ON_ERROR_RETRY_EXPONENTIAL_BACKOFF downgrades to HookErrorRequestCancel",
			onError:     v1.Hook_ON_ERROR_RETRY_EXPONENTIAL_BACKOFF,
			wantHalting: true,
			wantCancel:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			runErr := ApplyErrorPolicyForContext(ctx, tc.onError, ctx.Err())
			if !errors.Is(runErr, context.Canceled) {
				t.Fatalf("error = %v, want wrapping context.Canceled", runErr)
			}
			if got := IsHaltingError(runErr); got != tc.wantHalting {
				t.Fatalf("IsHaltingError(%v) = %v, want %v", runErr, got, tc.wantHalting)
			}

			var retryErr *HookErrorRetry
			if errors.As(runErr, &retryErr) {
				t.Fatalf("cancelled hook must never return HookErrorRetry, got %v", runErr)
			}

			var fatalErr *HookErrorFatal
			if got := errors.As(runErr, &fatalErr); got != tc.wantFatal {
				t.Fatalf("errors.As(HookErrorFatal) = %v, want %v (err=%v)", got, tc.wantFatal, runErr)
			}

			var cancelErr *HookErrorRequestCancel
			if got := errors.As(runErr, &cancelErr); got != tc.wantCancel {
				t.Fatalf("errors.As(HookErrorRequestCancel) = %v, want %v (err=%v)", got, tc.wantCancel, runErr)
			}
		})
	}
}

func TestHookErrorHelpersAndPolicy(t *testing.T) {
	sentinel := errors.New("boom")
	fatal, cancel, retry := &HookErrorFatal{Err: sentinel}, &HookErrorRequestCancel{Err: sentinel}, &HookErrorRetry{Err: sentinel}
	if !errors.Is(retry, sentinel) || ApplyHookErrorPolicy(v1.Hook_ON_ERROR_CANCEL, fatal) != fatal || ApplyHookErrorPolicy(v1.Hook_ON_ERROR_FATAL, cancel) != cancel || ApplyHookErrorPolicy(v1.Hook_ON_ERROR_FATAL, retry) != retry {
		t.Fatal("unexpected HookErrorRetry unwrap or halting error policy behavior")
	}
	var retryErr *HookErrorRetry
	if !errors.As(ApplyHookErrorPolicy(v1.Hook_ON_ERROR_RETRY_EXPONENTIAL_BACKOFF, sentinel), &retryErr) ||
		retryErr.Backoff(0) != 10*time.Second || retryErr.Backoff(1) != 10*time.Second || retryErr.Backoff(31) != time.Hour || retryErr.Backoff(100) != time.Hour {
		t.Fatal("unexpected exponential backoff behavior")
	}

	cancelCtx, cancelCtxFn := context.WithCancel(context.Background())
	cancelCtxFn()
	var cancelErr *HookErrorRequestCancel
	if !errors.As(ApplyErrorPolicyForContext(cancelCtx, v1.Hook_ON_ERROR_RETRY_1MINUTE, sentinel), &cancelErr) {
		t.Fatal("expected HookErrorRequestCancel when retry policy runs under context.Canceled")
	}

	deadlineCtx, deadlineCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer deadlineCancel()
	var fatalErr *HookErrorFatal
	if !errors.As(ApplyErrorPolicyForContext(deadlineCtx, v1.Hook_ON_ERROR_RETRY_1MINUTE, sentinel), &fatalErr) {
		t.Fatal("expected HookErrorFatal when retry policy runs under context.DeadlineExceeded")
	}
}
