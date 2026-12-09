package orchestrator

import (
	"testing"
	"time"
)

func TestPlanPauses(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	p := newPlanPauses()

	p.set("plan1", now.Add(time.Hour))
	p.set("plan2", now.Add(2*time.Hour))
	if got := p.pausedUntil("plan1", now); !got.Equal(now.Add(time.Hour)) {
		t.Fatalf("pausedUntil(plan1) = %v, want %v", got, now.Add(time.Hour))
	}
	if got := p.pausedUntil("other", now); !got.IsZero() {
		t.Fatalf("unpaused plan: pausedUntil = %v, want zero", got)
	}

	// Expired pauses disappear.
	later := now.Add(90 * time.Minute)
	if got := p.pausedUntil("plan1", later); !got.IsZero() {
		t.Fatalf("expired pause still active: %v", got)
	}
	if snap := p.snapshot(later); len(snap) != 1 || snap["plan2"] != now.Add(2*time.Hour).UnixMilli() {
		t.Fatalf("snapshot = %v, want only plan2", snap)
	}

	// Clearing with the zero time.
	p.set("plan2", time.Time{})
	if snap := p.snapshot(now); len(snap) != 0 {
		t.Fatalf("cleared pause still present: %v", snap)
	}

	// retain drops pauses of removed plans and reports the change.
	p.set("keep", now.Add(time.Hour))
	p.set("drop", now.Add(time.Hour))
	if !p.retain(now, func(id string) bool { return id == "keep" }) {
		t.Fatal("retain dropped a pause but reported no change")
	}
	if p.retain(now, func(string) bool { return true }) {
		t.Fatal("retain reported a change when nothing was dropped")
	}
	if snap := p.snapshot(now); len(snap) != 1 || snap["keep"] == 0 {
		t.Fatalf("after retain: %v, want only keep", snap)
	}
}
