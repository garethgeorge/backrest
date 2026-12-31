package protoutil

import (
	"errors"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestValidateOperation_RepoGuidForInitialize(t *testing.T) {
	base := func() *v1.Operation {
		return &v1.Operation{
			Id:              1,
			Modno:           1,
			FlowId:          1,
			RepoId:          "repo1",
			PlanId:          "_system_",
			InstanceId:      "inst1",
			UnixTimeStartMs: 1000,
		}
	}

	t.Run("initialize allows empty repo guid", func(t *testing.T) {
		op := base()
		op.Op = &v1.Operation_OperationInitialize{OperationInitialize: &v1.OperationInitialize{}}
		if err := ValidateOperation(op); err != nil {
			t.Fatalf("expected OperationInitialize with empty RepoGuid to pass, got: %v", err)
		}
	})

	t.Run("unlock requires repo guid", func(t *testing.T) {
		op := base()
		op.Op = &v1.Operation_OperationUnlock{OperationUnlock: &v1.OperationUnlock{}}
		if err := ValidateOperation(op); !errors.Is(err, errRepoGUIDRequired) {
			t.Fatalf("expected errRepoGUIDRequired for OperationUnlock with empty RepoGuid, got: %v", err)
		}
	})

	t.Run("check requires repo guid", func(t *testing.T) {
		op := base()
		op.Op = &v1.Operation_OperationCheck{OperationCheck: &v1.OperationCheck{}}
		if err := ValidateOperation(op); !errors.Is(err, errRepoGUIDRequired) {
			t.Fatalf("expected errRepoGUIDRequired for OperationCheck with empty RepoGuid, got: %v", err)
		}
	})
}
