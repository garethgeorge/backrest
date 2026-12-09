package orchestrator

import (
	"context"
	"time"

	"go.uber.org/zap"
)

const (
	clockJumpCheckInterval = 5 * time.Minute
	clockJumpGrace         = 30 * time.Second
)

// watchClockJumps calls onJump whenever the wall clock (now) drifts from a
// ticker firing every interval by more than grace, e.g. after the system
// clock is set or the machine resumes from sleep. It returns when ctx ends.
func watchClockJumps(ctx context.Context, now func() time.Time, interval, grace time.Duration, onJump func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	last := now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Compare wall-clock times. time.Time.Sub would use the monotonic
			// clock readings, which don't move when the wall clock jumps.
			cur := now()
			drift := (time.Duration(cur.UnixMilli()-last.UnixMilli())*time.Millisecond - interval).Abs()
			last = cur
			if drift < grace {
				continue
			}
			zap.S().Warnf("detected a clock jump, watchdog timer is off from realtime by %v, rescheduling all tasks", drift)
			onJump()
		}
	}
}
