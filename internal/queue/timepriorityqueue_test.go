package queue

import (
	"context"
	"math/rand"
	"slices"
	"sync"
	"testing"
	"time"
)

// TestTPQEnqueue tests that enqueued elements are retruned highest priority first.
func TestTPQPriority(t *testing.T) {
	t.Parallel()
	tpq := NewTimePriorityQueue[val]()

	now := time.Now().Add(-time.Second)
	for i := 0; i < 100; i++ {
		tpq.Enqueue(now, i, val{i})
	}

	if tpq.Len() != 100 {
		t.Errorf("expected length to be 100, got %d", tpq.Len())
	}

	for i := 99; i >= 0; i-- {
		v := tpq.Dequeue(context.Background())
		if v.v != i {
			t.Errorf("expected %d, got %d", i, v)
		}
	}
}

func TestTPQMixedReadinessStates(t *testing.T) {
	t.Parallel()
	tpq := NewTimePriorityQueue[val]()

	now := time.Now()
	for i := 0; i < 100; i++ {
		tpq.Enqueue(now.Add(-100*time.Millisecond), i, val{i})
	}
	for i := 0; i < 100; i++ {
		tpq.Enqueue(now.Add(100*time.Millisecond), i, val{i})
	}

	if tpq.Len() != 200 {
		t.Errorf("expected length to be 100, got %d", tpq.Len())
	}

	for j := 0; j < 2; j++ {
		for i := 99; i >= 0; i-- {
			v := tpq.Dequeue(context.Background())
			if v.v != i {
				t.Errorf("pass %d expected %d, got %d", j, i, v)
			}
		}
	}
}

func TestTPQStress(t *testing.T) {
	t.Parallel()
	tpq := NewTimePriorityQueue[val]()
	start := time.Now()

	totalEnqueued := 0
	totalEnqueuedSum := 0

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithDeadline(context.Background(), start.Add(1*time.Second))
		defer cancel()
		for ctx.Err() == nil {
			v := rand.Intn(100) + 1
			tpq.Enqueue(time.Now().Add(time.Duration(rand.Intn(1000)-500)*time.Millisecond), rand.Intn(5), val{v})
			totalEnqueuedSum += v
			totalEnqueued++
		}
	}()

	ctx, cancel := context.WithDeadline(context.Background(), start.Add(3*time.Second))
	defer cancel()
	totalDequeued := 0
	sum := 0
	for ctx.Err() == nil {
		v := tpq.Dequeue(ctx)
		if v.v == 0 {
			break
		}
		totalDequeued++
		sum += v.v
	}
	wg.Wait()
	for tpq.Len() > 0 {
		v := tpq.Dequeue(context.Background())
		totalDequeued++
		sum += v.v
	}

	if totalDequeued != totalEnqueued {
		t.Errorf("expected totalDequeued to be %d, got %d", totalEnqueued, totalDequeued)
	}

	if sum != totalEnqueuedSum {
		t.Errorf("expected sum to be %d, got %d", totalEnqueuedSum, sum)
	}
}

func TestTPQRemove(t *testing.T) {
	t.Parallel()
	tpq := NewTimePriorityQueue[val]()

	now := time.Now().Add(-time.Second) // make sure the time is in the past
	for i := 0; i < 100; i++ {
		tpq.Enqueue(now, -i, val{i})
	}

	if tpq.Len() != 100 {
		t.Errorf("expected length to be 100, got %d", tpq.Len())
	}

	// remove all even numbers, dequeue the odd numbers
	for i := 0; i < 100; i += 2 {
		tpq.Remove(val{i})
		v := tpq.Dequeue(context.Background())
		if v.v != i+1 {
			t.Errorf("expected %d, got %d", i+1, v)
		}
	}

	if tpq.Len() != 0 {
		t.Errorf("expected length to be 0, got %d", tpq.Len())
	}
}

func TestTPQReset(t *testing.T) {
	t.Parallel()
	tpq := NewTimePriorityQueue[val]()

	now := time.Now() // make sure the time is in the past
	for i := 0; i < 50; i++ {
		tpq.Enqueue(now.Add(time.Second), i, val{i})
	}
	for i := 50; i < 100; i++ {
		tpq.Enqueue(now.Add(-time.Second), i, val{i})
	}

	if tpq.Len() != 100 {
		t.Errorf("expected length to be 100, got %d", tpq.Len())
	}

	dv := tpq.Dequeue(context.Background())
	if dv.v != 99 {
		t.Errorf("expected 99, got %d", dv.v)
	}

	vals := tpq.Reset()

	if len(vals) != 99 {
		t.Errorf("expected length to be 100, got %d", len(vals))
	}

	slices.SortFunc(vals, func(i, j val) int {
		if i.v > j.v {
			return 1
		}
		return -1
	})

	for i := 0; i < 99; i++ {
		if vals[i].v != i {
			t.Errorf("expected %d, got %d", i, vals[i].v)
		}
	}

	if tpq.Len() != 0 {
		t.Errorf("expected length to be 0, got %d", tpq.Len())
	}
}

func TestTPQGetAll(t *testing.T) {
	t.Parallel()
	tpq := NewTimePriorityQueue[val]()
	now := time.Now()

	for i := 0; i < 100; i++ {
		tpq.Enqueue(now.Add(time.Second), i, val{i})
	}

	if tpq.Len() != 100 {
		t.Errorf("expected length to be 100, got %d", tpq.Len())
	}

	vals := tpq.GetAll()

	if len(vals) != 100 {
		t.Errorf("expected length to be 100, got %d", len(vals))
	}

	slices.SortFunc(vals, func(i, j val) int {
		if i.v > j.v {
			return 1
		}
		return -1
	})

	for i := 0; i < 100; i++ {
		if vals[i].v != i {
			t.Errorf("expected %d, got %d", i, vals[i].v)
		}
	}
}

type taggedVal struct {
	id  int
	tag string
}

func (v taggedVal) Eq(other taggedVal) bool {
	return v.id == other.id
}

func TestTPQFilter(t *testing.T) {
	t.Parallel()
	tpq := NewTimePriorityQueue[taggedVal]()
	now := time.Now()

	// Past items (will move into `ready` on first Dequeue) and future items (stay in `tqueue.heap`).
	tpq.Enqueue(now.Add(-time.Second), 100, taggedVal{id: 1, tag: "drop"})
	tpq.Enqueue(now.Add(-time.Second), 50, taggedVal{id: 2, tag: "keep"})
	tpq.Enqueue(now.Add(-time.Second), 40, taggedVal{id: 3, tag: "drop"})
	tpq.Enqueue(now.Add(-time.Second), 30, taggedVal{id: 4, tag: "keep"})
	tpq.Enqueue(now.Add(50*time.Millisecond), 20, taggedVal{id: 5, tag: "drop"})
	tpq.Enqueue(now.Add(50*time.Millisecond), 10, taggedVal{id: 6, tag: "keep"})

	// Dequeue the highest-priority past item so ids 2, 3, 4 move into `ready`.
	first := tpq.Dequeue(context.Background())
	if first.id != 1 {
		t.Fatalf("expected id 1 first, got %d", first.id)
	}

	removed := tpq.Filter(func(v *taggedVal) bool {
		if v.tag == "keep" {
			v.tag = "updated"
			return true
		}
		return false
	})

	if len(removed) != 2 {
		t.Fatalf("expected 2 removed items (ids 3 and 5), got %d: %+v", len(removed), removed)
	}
	slices.SortFunc(removed, func(a, b taggedVal) int { return a.id - b.id })
	if removed[0].id != 3 || removed[1].id != 5 {
		t.Fatalf("unexpected removed items: %+v", removed)
	}

	if tpq.Len() != 3 {
		t.Fatalf("expected 3 remaining items, got %d", tpq.Len())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	for _, wantID := range []int{2, 4, 6} {
		got := tpq.Dequeue(ctx)
		if got.id != wantID || got.tag != "updated" {
			t.Fatalf("expected {id:%d tag:updated}, got %+v", wantID, got)
		}
	}
}

func TestTPQRemoveFunc(t *testing.T) {
	t.Parallel()
	tpq := NewTimePriorityQueue[taggedVal]()
	now := time.Now()

	tpq.Enqueue(now.Add(-time.Second), 30, taggedVal{id: 1, tag: "first"})
	tpq.Enqueue(now.Add(-time.Second), 20, taggedVal{id: 2, tag: "in-ready"})
	tpq.Enqueue(now.Add(50*time.Millisecond), 10, taggedVal{id: 3, tag: "in-heap"})

	// Trigger Dequeue of id 1 so id 2 sits in `ready`.
	if got := tpq.Dequeue(context.Background()); got.id != 1 {
		t.Fatalf("expected id 1, got %d", got.id)
	}

	if got, ok := tpq.RemoveFunc(func(v taggedVal) bool { return v.id == 2 }); !ok || got.tag != "in-ready" {
		t.Fatalf("expected to remove id 2 from ready, got (%+v, %v)", got, ok)
	}
	if got, ok := tpq.RemoveFunc(func(v taggedVal) bool { return v.id == 3 }); !ok || got.tag != "in-heap" {
		t.Fatalf("expected to remove id 3 from heap, got (%+v, %v)", got, ok)
	}
	if _, ok := tpq.RemoveFunc(func(v taggedVal) bool { return v.id == 999 }); ok {
		t.Fatalf("expected missing item removal to return false")
	}
	if tpq.Len() != 0 {
		t.Fatalf("expected empty queue, got len=%d", tpq.Len())
	}
}

func TestTPQCancelledContextDoesNotPushZeroToReady(t *testing.T) {
	t.Parallel()
	tpq := NewTimePriorityQueue[val]()

	// Case 1: waiting on a future element when ctx cancels.
	future := time.Now().Add(time.Hour)
	tpq.Enqueue(future, 10, val{42})

	waitCtx, cancelWait := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelWait()
	if got := tpq.Dequeue(waitCtx); got.v != 0 {
		t.Fatalf("expected zero val on timeout, got %+v", got)
	}
	if tpq.Len() != 1 {
		t.Fatalf("expected Len() == 1 after cancelled wait, got %d", tpq.Len())
	}

	// Case 2: already-cancelled ctx with ready items still returns zero immediately without modifying ready heap.
	tpq.Enqueue(time.Now().Add(-time.Second), 5, val{7})
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := tpq.Dequeue(cancelledCtx); got.v != 0 {
		t.Fatalf("expected zero val on cancelled ctx, got %+v", got)
	}
	if tpq.Len() != 2 {
		t.Fatalf("expected Len() == 2 after cancelled Dequeue, got %d", tpq.Len())
	}

	// Reset must return only the 2 real items, with no phantom zero priority-0 item.
	items := tpq.Reset()
	if len(items) != 2 {
		t.Fatalf("expected 2 items from Reset, got %d: %+v", len(items), items)
	}
	slices.SortFunc(items, func(a, b val) int { return a.v - b.v })
	if items[0].v != 7 || items[1].v != 42 {
		t.Fatalf("unexpected items from Reset: %+v", items)
	}
}

func TestTPQConcurrentDequeueFilterRemoveReset(t *testing.T) {
	t.Parallel()
	tpq := NewTimePriorityQueue[taggedVal]()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	var mu sync.Mutex
	accounted := make(map[int]int)
	record := func(id int) {
		mu.Lock()
		accounted[id]++
		mu.Unlock()
	}

	const total = 200
	var wg sync.WaitGroup

	// Producer
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 1; i <= total; i++ {
			delay := time.Duration(i%5) * time.Millisecond
			tpq.Enqueue(time.Now().Add(delay), i%7, taggedVal{id: i, tag: "live"})
			if i%20 == 0 {
				time.Sleep(time.Millisecond)
			}
		}
	}()

	// Consumer
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ctx.Err() == nil {
			v := tpq.Dequeue(ctx)
			if v.id != 0 {
				record(v.id)
			}
		}
	}()

	// Concurrent Filter & RemoveFunc mutators
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ctx.Err() == nil {
			removed := tpq.Filter(func(v *taggedVal) bool {
				return v.id%3 != 0
			})
			for _, v := range removed {
				record(v.id)
			}
			if v, ok := tpq.RemoveFunc(func(v taggedVal) bool { return v.id%5 == 0 }); ok {
				record(v.id)
			}
			time.Sleep(time.Millisecond)
		}
	}()

	wg.Wait()
	for _, v := range tpq.Reset() {
		record(v.id)
	}

	if len(accounted) != total {
		t.Fatalf("expected %d unique items accounted for, got %d", total, len(accounted))
	}
	for id := 1; id <= total; id++ {
		if accounted[id] != 1 {
			t.Fatalf("item %d accounted %d times, want 1", id, accounted[id])
		}
	}
}
