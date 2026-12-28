package protoutil

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"google.golang.org/protobuf/proto"
)

func TestOpSelectorToQuery(t *testing.T) {
	t.Parallel()

	t.Run("nil selector returns error", func(t *testing.T) {
		if _, err := OpSelectorToQuery(nil); err == nil {
			t.Fatal("expected error for nil selector")
		}
	})

	t.Run("pending repo selector maps instance_id, empty repo_guid, and repo_id", func(t *testing.T) {
		sel := &v1.OpSelector{
			InstanceId: proto.String("inst-1"),
			RepoGuid:   proto.String(""),
			RepoId:     proto.String("pending-repo-a"),
		}
		got, err := OpSelectorToQuery(sel)
		if err != nil {
			t.Fatalf("OpSelectorToQuery() error = %v", err)
		}
		want := oplog.Query{}.
			SetInstanceID("inst-1").
			SetRepoGUID("").
			SetRepoID("pending-repo-a")
		if diff := cmp.Diff(want, got, cmpopts.IgnoreUnexported(oplog.Query{})); diff != "" {
			t.Fatalf("OpSelectorToQuery() mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("all query fields map cleanly", func(t *testing.T) {
		sel := &v1.OpSelector{
			InstanceId:            proto.String("inst-1"),
			OriginalInstanceKeyid: proto.String("key-1"),
			RepoGuid:              proto.String("guid-1"),
			RepoId:                proto.String("repo-1"),
			PlanId:                proto.String("plan-1"),
			SnapshotId:            proto.String("snap-1"),
			FlowId:                proto.Int64(42),
			ModnoGte:              proto.Int64(99),
		}
		got, err := OpSelectorToQuery(sel)
		if err != nil {
			t.Fatalf("OpSelectorToQuery() error = %v", err)
		}
		want := oplog.Query{}.
			SetInstanceID("inst-1").
			SetOriginalInstanceKeyid("key-1").
			SetRepoGUID("guid-1").
			SetRepoID("repo-1").
			SetPlanID("plan-1").
			SetSnapshotID("snap-1").
			SetFlowID(42).
			SetModnoGte(99)
		if diff := cmp.Diff(want, got, cmpopts.IgnoreUnexported(oplog.Query{})); diff != "" {
			t.Fatalf("OpSelectorToQuery() mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("ids alone succeeds", func(t *testing.T) {
		sel := &v1.OpSelector{Ids: []int64{1, 2, 3}}
		got, err := OpSelectorToQuery(sel)
		if err != nil {
			t.Fatalf("OpSelectorToQuery() error = %v", err)
		}
		want := oplog.Query{}.SetOpIDs([]int64{1, 2, 3})
		if diff := cmp.Diff(want, got, cmpopts.IgnoreUnexported(oplog.Query{})); diff != "" {
			t.Fatalf("OpSelectorToQuery() mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("ids combined with repo_id returns error", func(t *testing.T) {
		sel := &v1.OpSelector{
			Ids:    []int64{1},
			RepoId: proto.String("repo-1"),
		}
		if _, err := OpSelectorToQuery(sel); err == nil {
			t.Fatal("expected error when both ids and repo_id are specified")
		}
	})
}
