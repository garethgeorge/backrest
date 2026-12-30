package eventemitter

import (
	"slices"
	"sync"
	"testing"
	"time"
)

func TestBufferedEventEmitter(t *testing.T) {
	t.Parallel()

	t.Run("unbounded subscription preserves FIFO order across bursts without blocking Emit", func(t *testing.T) {
		t.Parallel()
		var em BufferedEventEmitter[int]
		if em.HasSubscribers() {
			t.Fatal("expected HasSubscribers() == false initially")
		}

		sub := em.Subscribe()
		defer em.Unsubscribe(sub)
		if !em.HasSubscribers() {
			t.Fatal("expected HasSubscribers() == true after Subscribe")
		}

		const n = 500
		want := make([]int, n)
		for i := range n {
			want[i] = i
			em.Emit(i)
		}

		select {
		case _, ok := <-sub.Ready():
			if !ok {
				t.Fatal("Ready() unexpectedly closed")
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for Ready()")
		}

		got := sub.Drain()
		if !slices.Equal(got, want) {
			t.Fatalf("Drain() len=%d, want %d (first mismatch)", len(got), len(want))
		}
		if again := sub.Drain(); again != nil {
			t.Fatalf("second Drain() = %v, want nil", again)
		}
		if sub.Overflowed() {
			t.Fatal("unbounded subscription should not report Overflowed")
		}
	})

	t.Run("bounded subscription evicts and closes on overflow while isolating other subscribers", func(t *testing.T) {
		t.Parallel()
		var em BufferedEventEmitter[int]

		bounded := em.SubscribeWithLimit(2)
		unbounded := em.Subscribe()
		defer em.Unsubscribe(unbounded)

		em.Emit(1)
		em.Emit(2)
		if bounded.Overflowed() {
			t.Fatal("should not overflow at limit")
		}

		// 3rd emit exceeds limit=2 and evicts bounded without affecting unbounded.
		em.Emit(3)
		em.Emit(4)

		if !bounded.Overflowed() {
			t.Fatal("expected bounded subscription to report Overflowed")
		}
		// Unsubscribe after eviction must be a safe no-op.
		em.Unsubscribe(bounded)

		// Drain remaining buffered items and observe Ready() closure.
		var gotBounded []int
		for range bounded.Ready() {
			gotBounded = append(gotBounded, bounded.Drain()...)
		}
		if !slices.Equal(gotBounded, []int{1, 2}) {
			t.Fatalf("bounded drained = %v, want [1 2]", gotBounded)
		}

		gotUnbounded := unbounded.Drain()
		if !slices.Equal(gotUnbounded, []int{1, 2, 3, 4}) {
			t.Fatalf("unbounded drained = %v, want [1 2 3 4]", gotUnbounded)
		}
	})

	t.Run("Unsubscribe and Clear close Ready() without setting Overflowed", func(t *testing.T) {
		t.Parallel()
		var em BufferedEventEmitter[string]
		s1 := em.Subscribe()
		s2 := em.Subscribe()

		em.Unsubscribe(s1)
		em.Unsubscribe(s1) // idempotent
		if s1.Overflowed() {
			t.Fatal("Unsubscribe must not set Overflowed")
		}
		select {
		case _, ok := <-s1.Ready():
			if ok {
				t.Fatal("expected s1.Ready() closed after Unsubscribe")
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for s1.Ready() close")
		}

		em.Clear()
		if em.HasSubscribers() {
			t.Fatal("expected HasSubscribers() == false after Clear")
		}
		if s2.Overflowed() {
			t.Fatal("Clear must not set Overflowed")
		}
		select {
		case _, ok := <-s2.Ready():
			if ok {
				t.Fatal("expected s2.Ready() closed after Clear")
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for s2.Ready() close")
		}
	})

	t.Run("concurrent Emit, Drain, Subscribe, and Unsubscribe is race-free", func(t *testing.T) {
		t.Parallel()
		var em BufferedEventEmitter[int]
		sub := em.Subscribe()

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := range 200 {
				em.Emit(i)
			}
		}()
		var received []int
		go func() {
			defer wg.Done()
			for len(received) < 200 {
				<-sub.Ready()
				received = append(received, sub.Drain()...)
			}
		}()

		wg.Wait()
		em.Unsubscribe(sub)
		if len(received) != 200 {
			t.Fatalf("received %d events, want 200", len(received))
		}
		for i, v := range received {
			if v != i {
				t.Fatalf("received[%d] = %d, want %d (out of FIFO order)", i, v, i)
			}
		}
	})

	t.Run("Events iterator yields in FIFO order, stops on break, and exits on close", func(t *testing.T) {
		t.Parallel()
		var em BufferedEventEmitter[int]
		s1 := em.Subscribe()
		s2 := em.Subscribe()

		em.Emit(10)
		em.Emit(20)
		em.Emit(30)
		em.Unsubscribe(s1)
		em.Unsubscribe(s2)

		var gotAll []int
		for ev := range s1.Events() {
			gotAll = append(gotAll, ev)
		}
		if !slices.Equal(gotAll, []int{10, 20, 30}) {
			t.Fatalf("Events() yielded %v, want [10 20 30]", gotAll)
		}

		var gotEarly []int
		for ev := range s2.Events() {
			gotEarly = append(gotEarly, ev)
			if ev == 20 {
				break
			}
		}
		if !slices.Equal(gotEarly, []int{10, 20}) {
			t.Fatalf("Events() with early break yielded %v, want [10 20]", gotEarly)
		}
	})
}
