package eventemitter

import (
	"iter"
	"sync"
)

// BufferedEventEmitter delivers emitted events in strict FIFO order to each
// subscriber without blocking Emit or spawning goroutines. Each subscriber
// maintains its own buffer and drains events on its own goroutine via Ready()
// and Drain().
type BufferedEventEmitter[T any] struct {
	mu            sync.Mutex
	subscribers   map[*BufferedSubscription[T]]struct{}
	DefaultMaxLen int // default max unread queue length per subscriber; 0 means unbounded
}

// BufferedSubscription receives events emitted by a BufferedEventEmitter.
// Consumers wait on Ready() (compatible with select) and call Drain() to pop
// all currently buffered events in FIFO order.
type BufferedSubscription[T any] struct {
	mu         sync.Mutex
	queue      []T
	notify     chan struct{} // buffered(1), closed on Unsubscribe, Clear, or overflow
	maxLen     int
	closed     bool
	overflowed bool
}

// Subscribe creates a subscription using the emitter's DefaultMaxLen (0 = unbounded).
func (e *BufferedEventEmitter[T]) Subscribe() *BufferedSubscription[T] {
	return e.SubscribeWithLimit(e.DefaultMaxLen)
}

// SubscribeWithLimit creates a subscription that evicts and closes itself if
// its unread buffer reaches maxLen (0 = unbounded).
func (e *BufferedEventEmitter[T]) SubscribeWithLimit(maxLen int) *BufferedSubscription[T] {
	sub := &BufferedSubscription[T]{
		notify: make(chan struct{}, 1),
		maxLen: maxLen,
	}
	e.mu.Lock()
	if e.subscribers == nil {
		e.subscribers = make(map[*BufferedSubscription[T]]struct{})
	}
	e.subscribers[sub] = struct{}{}
	e.mu.Unlock()
	return sub
}

// Unsubscribe removes sub from the emitter and closes its Ready() channel.
// Calling Unsubscribe more than once or after overflow eviction is a no-op.
func (e *BufferedEventEmitter[T]) Unsubscribe(sub *BufferedSubscription[T]) {
	if sub == nil {
		return
	}
	e.mu.Lock()
	_, exists := e.subscribers[sub]
	delete(e.subscribers, sub)
	e.mu.Unlock()
	if exists {
		sub.close(false)
	}
}

// HasSubscribers reports whether at least one active subscriber is registered.
func (e *BufferedEventEmitter[T]) HasSubscribers() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.subscribers) > 0
}

// Emit enqueues event to every active subscriber without blocking. Any
// subscriber whose unread buffer has reached its maxLen is evicted and closed.
func (e *BufferedEventEmitter[T]) Emit(event T) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for sub := range e.subscribers {
		if sub.push(event) {
			delete(e.subscribers, sub)
		}
	}
}

// Clear closes and removes all active subscribers.
func (e *BufferedEventEmitter[T]) Clear() {
	e.mu.Lock()
	subs := e.subscribers
	e.subscribers = nil
	e.mu.Unlock()
	for sub := range subs {
		sub.close(false)
	}
}

func (s *BufferedSubscription[T]) push(event T) (overflowed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if s.maxLen > 0 && len(s.queue) >= s.maxLen {
		s.closed = true
		s.overflowed = true
		close(s.notify)
		return true
	}
	s.queue = append(s.queue, event)
	select {
	case s.notify <- struct{}{}:
	default:
	}
	return false
}

func (s *BufferedSubscription[T]) close(overflowed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	s.overflowed = overflowed
	close(s.notify)
}

// Ready returns a channel that receives a signal whenever one or more events
// are queued, and is closed when the subscription is unsubscribed, cleared, or
// evicted on overflow.
func (s *BufferedSubscription[T]) Ready() <-chan struct{} {
	return s.notify
}

// Drain removes and returns all currently buffered events in FIFO order.
func (s *BufferedSubscription[T]) Drain() []T {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return nil
	}
	out := s.queue
	s.queue = nil
	return out
}

// Overflowed reports whether the subscription was closed because its unread
// buffer reached its configured limit.
func (s *BufferedSubscription[T]) Overflowed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.overflowed
}

// Events returns an iterator that yields buffered events in FIFO order until
// the subscription is closed (via Unsubscribe, Clear, or overflow) or the
// caller breaks out of the loop.
func (s *BufferedSubscription[T]) Events() iter.Seq[T] {
	return func(yield func(T) bool) {
		for range s.Ready() {
			for _, ev := range s.Drain() {
				if !yield(ev) {
					return
				}
			}
		}
	}
}
