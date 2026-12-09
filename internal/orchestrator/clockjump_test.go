package orchestrator

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestWatchClockJumps(t *testing.T) {
	var offset atomic.Int64 // nanoseconds the fake wall clock is ahead of real time.
	now := func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	jumps := make(chan struct{}, 10)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchClockJumps(ctx, now, 10*time.Millisecond, time.Second, func() { jumps <- struct{}{} })

	select {
	case <-jumps:
		t.Fatal("reported a jump while the clock was steady")
	case <-time.After(100 * time.Millisecond):
	}

	offset.Store(int64(time.Hour))
	select {
	case <-jumps:
	case <-time.After(time.Second):
		t.Fatal("did not report the clock jumping an hour ahead")
	}

	// The new time becomes the baseline: no repeated reports.
	time.Sleep(50 * time.Millisecond)
	for len(jumps) > 0 {
		<-jumps
	}
	select {
	case <-jumps:
		t.Fatal("kept reporting a jump after the clock settled")
	case <-time.After(100 * time.Millisecond):
	}
}
