package queue

import (
	"container/heap"
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// TimeQueue is a priority queue that dequeues elements at (or after) a specified time. It is safe for concurrent use.
type TimeQueue[T equals[T]] struct {
	heap GenericHeap[timeQueueEntry[T]]

	dequeueMu sync.Mutex
	mu        sync.Mutex
	notify    atomic.Pointer[chan struct{}]
}

func NewTimeQueue[T equals[T]]() *TimeQueue[T] {
	return &TimeQueue[T]{
		heap: GenericHeap[timeQueueEntry[T]]{},
	}
}

func (t *TimeQueue[T]) signalNotify() {
	if n := t.notify.Load(); n != nil {
		select {
		case *n <- struct{}{}:
		default:
		}
	}
}

func (t *TimeQueue[T]) Enqueue(at time.Time, v T) {
	t.mu.Lock()
	heap.Push(&t.heap, timeQueueEntry[T]{at, v})
	t.mu.Unlock()
	t.signalNotify()
}

func (t *TimeQueue[T]) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.heap.Len()
}

func (t *TimeQueue[T]) Peek() T {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.heap.Len() == 0 {
		var zero T
		return zero
	}
	return t.heap.Peek().v
}

func (t *TimeQueue[T]) Reset() []T {
	t.mu.Lock()
	defer t.mu.Unlock()

	var res []T
	for t.heap.Len() > 0 {
		res = append(res, heap.Pop(&t.heap).(timeQueueEntry[T]).v)
	}
	return res
}

func (t *TimeQueue[T]) Remove(v T) {
	t.mu.Lock()
	defer t.mu.Unlock()

	for idx := 0; idx < t.heap.Len(); idx++ {
		if t.heap[idx].v.Eq(v) {
			heap.Remove(&t.heap, idx)
			return
		}
	}
}

func (t *TimeQueue[T]) GetAll() []T {
	t.mu.Lock()
	defer t.mu.Unlock()

	res := make([]T, 0, t.heap.Len())
	for _, entry := range t.heap {
		res = append(res, entry.v)
	}
	return res
}

func (t *TimeQueue[T]) Dequeue(ctx context.Context) T {
	t.dequeueMu.Lock()
	defer t.dequeueMu.Unlock()

	notify := make(chan struct{}, 1)
	t.notify.Store(&notify)
	defer t.notify.Store(nil)

	t.mu.Lock()
	for {
		if ctx.Err() != nil {
			t.mu.Unlock()
			var zero T
			return zero
		}

		var wait time.Duration
		if t.heap.Len() > 0 {
			val := t.heap.Peek()
			wait = time.Until(val.at)
			if wait <= 0 {
				item := heap.Pop(&t.heap).(timeQueueEntry[T]).v
				t.mu.Unlock()
				return item
			}
		}
		t.mu.Unlock()

		if !t.wait(ctx, notify, wait) {
			var zero T
			return zero
		}

		t.mu.Lock()
	}
}

// wait blocks until wait elapses (capped at 3m), notify fires, or ctx is cancelled.
// It returns false if ctx was cancelled.
func (t *TimeQueue[T]) wait(ctx context.Context, notify <-chan struct{}, wait time.Duration) bool {
	if wait <= 0 || wait > 3*time.Minute {
		wait = 3 * time.Minute
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-notify: // new task was added or queue changed; re-evaluate earliest task.
		return true
	case <-ctx.Done():
		return false
	}
}

type timeQueueEntry[T any] struct {
	at time.Time
	v  T
}

func (t timeQueueEntry[T]) Less(other timeQueueEntry[T]) bool {
	return t.at.Before(other.at)
}

func (t timeQueueEntry[T]) Eq(other timeQueueEntry[T]) bool {
	return t.at.Equal(other.at)
}

type equals[T any] interface {
	Eq(other T) bool
}
