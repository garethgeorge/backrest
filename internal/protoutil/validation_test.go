package protoutil

import (
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestValidateOperation_NestedSnapshotID(t *testing.T) {
	t.Parallel()
	validID := strings.Repeat("a1", 32)

	baseOp := func(nestedID string) *v1.Operation {
		return &v1.Operation{
			Id:              1,
			Modno:           1,
			FlowId:          1,
			RepoId:          "repo",
			RepoGuid:        strings.Repeat("b", 64),
			PlanId:          "plan",
			InstanceId:      "inst",
			UnixTimeStartMs: 1000,
			Op: &v1.Operation_OperationIndexSnapshot{
				OperationIndexSnapshot: &v1.OperationIndexSnapshot{
					Snapshot: &v1.ResticSnapshot{
						Id:         nestedID,
						UnixTimeMs: 1000,
					},
				},
			},
		}
	}

	if err := ValidateOperation(baseOp(validID)); err != nil {
		t.Fatalf("expected valid nested snapshot ID to pass, got: %v", err)
	}
	if err := ValidateOperation(baseOp("--password-command=id")); err == nil {
		t.Fatal("expected flag-like nested snapshot ID to fail validation")
	}
	if err := ValidateOperation(baseOp(strings.Repeat("z", 64))); err == nil {
		t.Fatal("expected non-hex 64-char nested snapshot ID to fail validation")
	}
}
