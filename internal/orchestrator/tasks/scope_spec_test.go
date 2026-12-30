package tasks

import (
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
)

func TestAllTaskTypesMappedInSpec(t *testing.T) {
	cases := []struct {
		taskType string
		scope    v1.Hook_Scope
		hasFlow  bool
		hasTask  bool
	}{
		{TaskTypeBackup, v1.Hook_SCOPE_TASK_BACKUP, true, true},
		{TaskTypeForget, v1.Hook_SCOPE_TASK_FORGET, true, true},
		{TaskTypeScheduledForget, v1.Hook_SCOPE_TASK_FORGET, true, true},
		{TaskTypePrune, v1.Hook_SCOPE_TASK_PRUNE, true, true},
		{TaskTypeCheck, v1.Hook_SCOPE_TASK_CHECK, true, true},
		{TaskTypeRestore, v1.Hook_SCOPE_TASK_RESTORE, true, true},
		{TaskTypeForgetSnapshot, v1.Hook_SCOPE_TASK, true, true},
		{TaskTypeIndexSnapshots, v1.Hook_SCOPE_TASK, true, true},
		{TaskTypeStats, v1.Hook_SCOPE_TASK, true, true},
		{TaskTypeUnlock, v1.Hook_SCOPE_TASK, true, true},
		{TaskTypeInitialize, v1.Hook_SCOPE_TASK, true, true},
		{TaskTypeRunCommand, v1.Hook_SCOPE_TASK, false, true},
		{TaskTypeCollectGarbage, v1.Hook_SCOPE_UNSPECIFIED, false, false},
		{TaskTypeHook, v1.Hook_SCOPE_UNSPECIFIED, false, false},
	}

	for _, tc := range cases {
		scope, hasFlow, hasTask := spec.TaskTypeScope(tc.taskType)
		if scope != tc.scope || hasFlow != tc.hasFlow || hasTask != tc.hasTask {
			t.Errorf("TaskTypeScope(%q) = (%v, %v, %v), want (%v, %v, %v)",
				tc.taskType, scope, hasFlow, hasTask, tc.scope, tc.hasFlow, tc.hasTask)
		}
	}
}
