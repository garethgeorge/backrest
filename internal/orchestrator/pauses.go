package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

// planPauses holds in-memory pauses of plans' scheduled backups. A pause ends
// at its expiry time; expired pauses are dropped as they're noticed.
type planPauses struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func newPlanPauses() *planPauses {
	return &planPauses{until: make(map[string]time.Time)}
}

// set pauses planID until the given time; the zero time clears the pause.
func (p *planPauses) set(planID string, until time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if until.IsZero() {
		delete(p.until, planID)
	} else {
		p.until[planID] = until
	}
}

// pausedUntil returns when planID's pause ends, or the zero time if it isn't
// paused at now.
func (p *planPauses) pausedUntil(planID string, now time.Time) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	until, ok := p.until[planID]
	if !ok || !until.After(now) {
		delete(p.until, planID)
		return time.Time{}
	}
	return until
}

// snapshot returns the pauses active at now as plan ID -> end in unix ms.
func (p *planPauses) snapshot(now time.Time) map[string]int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropExpiredLocked(now)
	out := make(map[string]int64, len(p.until))
	for id, until := range p.until {
		out[id] = until.UnixMilli()
	}
	return out
}

// retain drops expired pauses and those of plans keep rejects. It reports
// whether any pause was dropped.
func (p *planPauses) retain(now time.Time, keep func(planID string) bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	before := len(p.until)
	p.dropExpiredLocked(now)
	for id := range p.until {
		if !keep(id) {
			delete(p.until, id)
		}
	}
	return len(p.until) != before
}

func (p *planPauses) dropExpiredLocked(now time.Time) {
	for id, until := range p.until {
		if !until.After(now) {
			delete(p.until, id)
		}
	}
}

// BuildRuntimeState snapshots ephemeral runtime state alongside server clock and timezone metadata.
func BuildRuntimeState(now time.Time, pausedPlans map[string]int64) *v1.RuntimeState {
	_, offset := now.Zone()
	return &v1.RuntimeState{
		PausedPlansUntilMs:          pausedPlans,
		ServerTimeMs:                now.UnixMilli(),
		ServerTimezone:              serverTimezoneName(now),
		ServerTimezoneOffsetSeconds: int32(offset),
	}
}

func serverTimezoneName(now time.Time) string {
	if loc := now.Location().String(); loc != "" && loc != "Local" {
		return loc
	}
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" {
		return strings.TrimPrefix(tz, ":")
	}
	if target, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, iana, ok := strings.Cut(filepath.ToSlash(target), "zoneinfo/"); ok && iana != "" {
			return iana
		}
	}
	name, _ := now.Zone()
	return name
}
