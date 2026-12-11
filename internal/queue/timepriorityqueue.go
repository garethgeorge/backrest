package queue

import (
	"container/heap"
	"context"
	"time"
)

// TimePriorityQueue is a priority queue that dequeues elements at (or after) a specified time, and prioritizes elements based on a priority value. It is safe for concurrent use.
type TimePriorityQueue[T equals[T]] struct {
	tqueue TimeQueue[priorityEntry[T]]
	ready  GenericHeap[priorityEntry[T]]
}

func NewTimePriorityQueue[T equals[T]]() *TimePriorityQueue[T] {
	return &TimePriorityQueue[T]{
		tqueue: TimeQueue[priorityEntry[T]]{},
		ready:  GenericHeap[priorityEntry[T]]{},
	}
}

func (t *TimePriorityQueue[T]) Len() int {
	t.tqueue.mu.Lock()
	defer t.tqueue.mu.Unlock()
	return t.tqueue.heap.Len() + t.ready.Len()
}

func (t *TimePriorityQueue[T]) Reset() []T {
	t.tqueue.mu.Lock()
	defer t.tqueue.mu.Unlock()
	var res []T
	for t.ready.Len() > 0 {
		res = append(res, heap.Pop(&t.ready).(priorityEntry[T]).v)
	}
	for t.tqueue.heap.Len() > 0 {
		res = append(res, heap.Pop(&t.tqueue.heap).(timeQueueEntry[priorityEntry[T]]).v.v)
	}
	return res
}

// Filter retains elements for which keep(&v) returns true (allowing in-place
// updates that do not alter priority or scheduled time) and removes all other
// elements, returning the removed elements.
func (t *TimePriorityQueue[T]) Filter(keep func(*T) bool) []T {
	t.tqueue.mu.Lock()
	defer t.tqueue.mu.Unlock()

	var removed []T

	keptReady := t.ready[:0]
	for i := range t.ready {
		if keep(&t.ready[i].v) {
			keptReady = append(keptReady, t.ready[i])
		} else {
			removed = append(removed, t.ready[i].v)
		}
	}
	clear(t.ready[len(keptReady):])
	t.ready = keptReady
	heap.Init(&t.ready)

	keptHeap := t.tqueue.heap[:0]
	for i := range t.tqueue.heap {
		if keep(&t.tqueue.heap[i].v.v) {
			keptHeap = append(keptHeap, t.tqueue.heap[i])
		} else {
			removed = append(removed, t.tqueue.heap[i].v.v)
		}
	}
	clear(t.tqueue.heap[len(keptHeap):])
	t.tqueue.heap = keptHeap
	heap.Init(&t.tqueue.heap)

	if len(removed) > 0 {
		t.tqueue.signalNotify()
	}

	return removed
}

func (t *TimePriorityQueue[T]) GetAll() []T {
	t.tqueue.mu.Lock()
	defer t.tqueue.mu.Unlock()
	res := make([]T, 0, t.tqueue.heap.Len()+t.ready.Len())
	for _, entry := range t.tqueue.heap {
		res = append(res, entry.v.v)
	}
	for _, entry := range t.ready {
		res = append(res, entry.v)
	}
	return res
}

func (t *TimePriorityQueue[T]) Remove(v T) {
	t.RemoveFunc(func(item T) bool {
		return item.Eq(v)
	})
}

// RemoveFunc removes and returns the first element matching match, if any.
func (t *TimePriorityQueue[T]) RemoveFunc(match func(T) bool) (T, bool) {
	t.tqueue.mu.Lock()
	defer t.tqueue.mu.Unlock()

	for idx := 0; idx < t.tqueue.heap.Len(); idx++ {
		if match(t.tqueue.heap[idx].v.v) {
			removed := heap.Remove(&t.tqueue.heap, idx).(timeQueueEntry[priorityEntry[T]]).v.v
			if idx == 0 {
				t.tqueue.signalNotify()
			}
			return removed, true
		}
	}

	for idx := 0; idx < t.ready.Len(); idx++ {
		if match(t.ready[idx].v) {
			removed := heap.Remove(&t.ready, idx).(priorityEntry[T]).v
			return removed, true
		}
	}

	var zero T
	return zero, false
}

func (t *TimePriorityQueue[T]) Enqueue(at time.Time, priority int, v T) {
	t.tqueue.Enqueue(at, priorityEntry[T]{at, priority, v})
}

func (t *TimePriorityQueue[T]) Dequeue(ctx context.Context) T {
	t.tqueue.dequeueMu.Lock()
	defer t.tqueue.dequeueMu.Unlock()

	notify := make(chan struct{}, 1)
	t.tqueue.notify.Store(&notify)
	defer t.tqueue.notify.Store(nil)

	t.tqueue.mu.Lock()
	for {
		if ctx.Err() != nil {
			t.tqueue.mu.Unlock()
			var zero T
			return zero
		}

		now := time.Now()
		for t.tqueue.heap.Len() > 0 {
			thead := t.tqueue.heap.Peek() // peek at the head of the time queue
			if !thead.at.After(now) {
				tqe := heap.Pop(&t.tqueue.heap).(timeQueueEntry[priorityEntry[T]])
				heap.Push(&t.ready, tqe.v)
			} else {
				break
			}
		}
		if t.ready.Len() > 0 {
			val := heap.Pop(&t.ready).(priorityEntry[T]).v
			t.tqueue.mu.Unlock()
			return val
		}

		var wait time.Duration
		if t.tqueue.heap.Len() > 0 {
			wait = t.tqueue.heap.Peek().at.Sub(now)
		}
		t.tqueue.mu.Unlock()

		if !t.tqueue.wait(ctx, notify, wait) {
			var zero T
			return zero
		}

		t.tqueue.mu.Lock()
	}
}

type priorityEntry[T equals[T]] struct {
	at       time.Time
	priority int
	v        T
}

func (t priorityEntry[T]) Less(other priorityEntry[T]) bool {
	return t.priority > other.priority
}

func (t priorityEntry[T]) Eq(other priorityEntry[T]) bool {
	return t.at == other.at && t.priority == other.priority && t.v.Eq(other.v)
}
