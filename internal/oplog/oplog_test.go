package oplog_test

import (
	"sync"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
)

func makeTestOp(repoID, planID string) *v1.Operation {
	return &v1.Operation{
		InstanceId:      "inst1",
		RepoId:          repoID,
		RepoGuid:        "guid-" + repoID,
		PlanId:          planID,
		Status:          v1.OperationStatus_STATUS_PENDING,
		UnixTimeStartMs: 1000,
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}
}

func TestOpLogSubscriptions(t *testing.T) {
	t.Parallel()

	t.Run("preserves FIFO order across Add, Update, Set, and Delete and clones ops", func(t *testing.T) {
		t.Parallel()
		log, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}

		sub := log.Subscribe()
		defer log.Unsubscribe(sub)

		op := makeTestOp("repo1", "plan1")
		if err := log.Add(op); err != nil {
			t.Fatal(err)
		}
		// Mutating op after Add must not affect the already-emitted clone.
		op.DisplayMessage = "mutated-before-update"
		op.Status = v1.OperationStatus_STATUS_INPROGRESS
		if err := log.Update(op); err != nil {
			t.Fatal(err)
		}
		op.Status = v1.OperationStatus_STATUS_SUCCESS
		if err := log.Set(op); err != nil {
			t.Fatal(err)
		}
		if err := log.Delete(op.Id); err != nil {
			t.Fatal(err)
		}

		events := sub.Drain()
		wantEvents := []oplog.OperationEvent{
			oplog.OPERATION_ADDED,
			oplog.OPERATION_UPDATED,
			oplog.OPERATION_UPDATED,
			oplog.OPERATION_DELETED,
		}
		if len(events) != len(wantEvents) {
			t.Fatalf("got %d events, want %d", len(events), len(wantEvents))
		}
		for i, want := range wantEvents {
			if events[i].Event != want {
				t.Fatalf("event[%d] = %v, want %v", i, events[i].Event, want)
			}
		}
		if events[0].Ops[0].DisplayMessage != "" {
			t.Fatalf("emitted Add clone was mutated: DisplayMessage=%q", events[0].Ops[0].DisplayMessage)
		}
	})

	t.Run("SubscribeWithLimit evicts slow subscriber on overflow without affecting unbounded subscriber", func(t *testing.T) {
		t.Parallel()
		log, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}

		bounded := log.SubscribeWithLimit(2)
		unbounded := log.Subscribe()
		defer log.Unsubscribe(unbounded)

		for range 4 {
			if err := log.Add(makeTestOp("repo1", "plan1")); err != nil {
				t.Fatal(err)
			}
		}

		if !bounded.Overflowed() {
			t.Fatal("expected bounded subscription to overflow")
		}
		if got := len(unbounded.Drain()); got != 4 {
			t.Fatalf("unbounded drained %d events, want 4", got)
		}
	})

	t.Run("Set batches added and updated operations into separate notifications", func(t *testing.T) {
		t.Parallel()
		log, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}

		existing := makeTestOp("repo1", "plan1")
		if err := log.Add(existing); err != nil {
			t.Fatal(err)
		}

		sub := log.Subscribe()
		defer log.Unsubscribe(sub)

		existing.Status = v1.OperationStatus_STATUS_SUCCESS
		new1 := makeTestOp("repo1", "plan1")
		new2 := makeTestOp("repo1", "plan1")
		if err := log.Set(new1, existing, new2); err != nil {
			t.Fatal(err)
		}

		events := sub.Drain()
		if len(events) != 2 {
			t.Fatalf("got %d events, want 2 (1 added batch + 1 updated batch)", len(events))
		}
		if events[0].Event != oplog.OPERATION_ADDED || len(events[0].Ops) != 2 {
			t.Fatalf("event[0] = (%v, %d ops), want (ADDED, 2)", events[0].Event, len(events[0].Ops))
		}
		if events[1].Event != oplog.OPERATION_UPDATED || len(events[1].Ops) != 1 {
			t.Fatalf("event[1] = (%v, %d ops), want (UPDATED, 1)", events[1].Event, len(events[1].Ops))
		}
	})

	t.Run("Query.FilterEvents composes with sub.Events() to filter batches and supports early break", func(t *testing.T) {
		t.Parallel()
		log, err := oplog.NewOpLog(memstore.NewMemStore())
		if err != nil {
			t.Fatal(err)
		}

		sub1 := log.Subscribe()
		sub2 := log.Subscribe()

		opA1 := makeTestOp("repo1", "planA")
		opB1 := makeTestOp("repo1", "planB")
		opA2 := makeTestOp("repo1", "planA")
		if err := log.Add(opB1); err != nil {
			t.Fatal(err)
		}
		if err := log.Add(opA1, makeTestOp("repo1", "planB")); err != nil {
			t.Fatal(err)
		}
		if err := log.Add(opA2); err != nil {
			t.Fatal(err)
		}
		log.Unsubscribe(sub1)
		log.Unsubscribe(sub2)

		var gotIDs []int64
		for ev := range (oplog.Query{}).SetPlanID("planA").FilterEvents(sub1.Events()) {
			for _, op := range ev.Ops {
				gotIDs = append(gotIDs, op.Id)
			}
		}
		if len(gotIDs) != 2 || gotIDs[0] != opA1.Id || gotIDs[1] != opA2.Id {
			t.Fatalf("FilterEvents(planA) IDs = %v, want [%d %d]", gotIDs, opA1.Id, opA2.Id)
		}

		var earlyIDs []int64
		for ev := range (oplog.Query{}).SetOpIDs([]int64{opA1.Id, opA2.Id}).FilterEvents(sub2.Events()) {
			for _, op := range ev.Ops {
				earlyIDs = append(earlyIDs, op.Id)
			}
			break
		}
		if len(earlyIDs) != 1 || earlyIDs[0] != opA1.Id {
			t.Fatalf("FilterEvents(OpIDs, early break) IDs = %v, want [%d]", earlyIDs, opA1.Id)
		}
	})

	t.Run("serializes concurrent Add and Delete", func(t *testing.T) {
		log, _ := oplog.NewOpLog(memstore.NewMemStore())
		sub := log.Subscribe()
		var wg sync.WaitGroup
		wg.Go(func() {
			for range 50 {
				_ = log.Add(makeTestOp("r", "p"))
			}
		})
		wg.Go(func() {
			for del := 0; del < 50; {
				var ids []int64
				_ = log.QueryMetadata(oplog.SelectAll, func(m oplog.OpMetadata) error { ids = append(ids, m.ID); return nil })
				for _, id := range ids {
					_ = log.Delete(id)
					del++
				}
			}
		})
		wg.Wait()
		seen, total := map[int64]bool{}, 0
		for _, ev := range sub.Drain() {
			if ev.Event == oplog.OPERATION_ADDED {
				seen[ev.Ops[0].Id] = true
			} else if !seen[ev.Ops[0].Id] {
				t.Fatalf("DELETED %d before ADDED", ev.Ops[0].Id)
			}
			total++
		}
		if len(seen) != 50 || total != 100 {
			t.Fatalf("seen=%d total=%d, want 50/100", len(seen), total)
		}
	})
}
