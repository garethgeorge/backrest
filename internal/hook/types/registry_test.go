package types

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"google.golang.org/protobuf/proto"
)

func TestDefaultRegistryDescriptorsMatchSpec(t *testing.T) {
	got := DefaultRegistry().Descriptors()
	want := spec.BuiltinDescriptors()
	if runtime.GOOS == "windows" {
		filtered := want[:0]
		for _, d := range want {
			if d.ActionName != "actionBackgroundCommand" {
				filtered = append(filtered, d)
			}
		}
		want = filtered
	}
	if len(got) != len(want) {
		t.Fatalf("Descriptors() len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if !proto.Equal(got[i], want[i]) {
			t.Errorf("Descriptors()[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}

type testStatefulHandler struct {
	name string
}

func (h *testStatefulHandler) Name() string                       { return h.name }
func (h *testStatefulHandler) ActionType() reflect.Type           { return reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{}) }
func (h *testStatefulHandler) Descriptor() *v1.HookTypeDescriptor { return nil }
func (h *testStatefulHandler) Enter(context.Context, EdgeEvent, *v1.Hook) (int, error) {
	return 42, nil
}
func (h *testStatefulHandler) Exit(_ context.Context, _ EdgeEvent, _ *v1.Hook, st int) error {
	if st != 42 {
		return fmt.Errorf("got state %d, want 42", st)
	}
	return nil
}

func TestRegistryCloneAndStatefulOverride(t *testing.T) {
	orig := DefaultRegistry()
	cloned := orig.Clone()
	if cloned == orig {
		t.Fatal("Clone returned same pointer")
	}

	hook := &v1.Hook{Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true"}}}
	override := &testStatefulHandler{name: "override"}
	RegisterStateful(cloned, override)

	hCloned, err := cloned.GetScopedHandler(hook)
	if err != nil {
		t.Fatalf("cloned.GetScopedHandler: %v", err)
	}
	if hCloned.Name() != "override" {
		t.Fatalf("cloned handler = %q, want override", hCloned.Name())
	}

	hOrig, err := orig.GetScopedHandler(hook)
	if err != nil {
		t.Fatalf("orig.GetScopedHandler: %v", err)
	}
	if hOrig.Name() != "background_command" {
		t.Fatalf("orig handler mutated to %q, want background_command", hOrig.Name())
	}
}

func TestRegistryDualCommandRegistrationAndOverride(t *testing.T) {
	hook := &v1.Hook{Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "true"}}}
	if _, err := DefaultRegistry().GetHandler(hook); err != nil {
		t.Fatalf("expected stateless handler for actionCommand: %v", err)
	}
	if _, err := DefaultRegistry().GetScopedHandler(hook); err != nil {
		t.Fatalf("expected scoped handler for actionCommand: %v", err)
	}

	r := DefaultRegistry().Clone()
	cmdType := reflect.TypeOf(&v1.Hook_ActionCommand{})
	RegisterStateful(r, &testStatefulHandlerWithType{name: "override-scoped", actionType: cmdType})
	if _, err := r.GetHandler(hook); err == nil {
		t.Fatal("RegisterScoped should remove existing stateless handler for same action type")
	}
	if _, err := r.GetScopedHandler(hook); err != nil {
		t.Fatalf("expected scoped handler after override: %v", err)
	}
}

func TestRegistryNilHookAndCrossMapAndExtraDescriptorOrder(t *testing.T) {
	r := DefaultRegistry().Clone()
	if _, err := r.GetHandler(nil); err == nil {
		t.Fatal("expected error for GetHandler(nil)")
	}
	if _, err := r.GetScopedHandler(nil); err == nil {
		t.Fatal("expected error for GetScopedHandler(nil)")
	}

	hook := &v1.Hook{Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "true"}}}
	cmdType := reflect.TypeOf(&v1.Hook_ActionCommand{})
	RegisterStateful(r, &testStatefulHandlerWithType{name: "scoped-cmd", actionType: cmdType})
	if _, err := r.GetHandler(hook); err == nil {
		t.Fatal("RegisterScoped should remove existing stateless handler for same action type")
	}
	if _, err := r.GetScopedHandler(hook); err != nil {
		t.Fatalf("expected scoped handler after override: %v", err)
	}

	// Register two extra descriptors in reverse order; Descriptors() must sort them deterministically.
	RegisterStateful(r, &testStatefulHandlerWithType{
		name:       "z",
		actionType: reflect.TypeOf(&v1.Hook_ActionWebhook{}),
		desc:       &v1.HookTypeDescriptor{ActionName: "zetaAction"},
	})
	RegisterStateful(r, &testStatefulHandlerWithType{
		name:       "a",
		actionType: reflect.TypeOf(&v1.Hook_ActionDocker{}),
		desc:       &v1.HookTypeDescriptor{ActionName: "alphaAction"},
	})
	descs := r.Descriptors()
	n := len(descs)
	if n < 2 || descs[n-2].ActionName != "alphaAction" || descs[n-1].ActionName != "zetaAction" {
		t.Fatalf("expected sorted trailing descriptors [alphaAction, zetaAction], got %v", descs[max(0, n-2):])
	}
	// Mutating returned descriptor must not affect registry.
	descs[n-1].ActionName = "mutated"
	descs2 := r.Descriptors()
	if descs2[len(descs2)-1].ActionName != "zetaAction" {
		t.Fatal("Descriptors() did not defensively clone custom descriptor")
	}
}

type testStatefulHandlerWithType struct {
	name       string
	actionType reflect.Type
	desc       *v1.HookTypeDescriptor
}

func (h *testStatefulHandlerWithType) Name() string                       { return h.name }
func (h *testStatefulHandlerWithType) ActionType() reflect.Type           { return h.actionType }
func (h *testStatefulHandlerWithType) Descriptor() *v1.HookTypeDescriptor { return h.desc }
func (h *testStatefulHandlerWithType) Enter(context.Context, EdgeEvent, *v1.Hook) (int, error) {
	return 0, nil
}
func (h *testStatefulHandlerWithType) Exit(context.Context, EdgeEvent, *v1.Hook, int) error {
	return nil
}

type validatingStatelessHandler struct {
	actionType reflect.Type
	calls      int
	err        error
}

func (h *validatingStatelessHandler) Name() string                       { return "validating-stateless" }
func (h *validatingStatelessHandler) ActionType() reflect.Type           { return h.actionType }
func (h *validatingStatelessHandler) Descriptor() *v1.HookTypeDescriptor { return nil }
func (h *validatingStatelessHandler) Execute(context.Context, EdgeEvent, *v1.Hook) error {
	return nil
}
func (h *validatingStatelessHandler) Validate(*v1.Hook) error {
	h.calls++
	return h.err
}

type validatingStatefulHandler struct {
	actionType reflect.Type
	calls      int
	err        error
}

func (h *validatingStatefulHandler) Name() string                       { return "validating-stateful" }
func (h *validatingStatefulHandler) ActionType() reflect.Type           { return h.actionType }
func (h *validatingStatefulHandler) Descriptor() *v1.HookTypeDescriptor { return nil }
func (h *validatingStatefulHandler) Enter(context.Context, EdgeEvent, *v1.Hook) (int, error) {
	return 0, nil
}
func (h *validatingStatefulHandler) Exit(context.Context, EdgeEvent, *v1.Hook, int) error {
	return nil
}
func (h *validatingStatefulHandler) Validate(*v1.Hook) error {
	h.calls++
	return h.err
}

func TestValidateHookActionRules(t *testing.T) {
	tests := []struct {
		name    string
		hook    *v1.Hook
		wantErr bool
		check   func(t *testing.T, h *v1.Hook)
	}{
		{
			name: "command rejects exit_command with explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}},
			},
			wantErr: true,
		},
		{
			name: "command rejects exit_command with legacy conditions",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}},
			},
			wantErr: true,
		},
		{
			name: "command rejects exit_command with unknown condition",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_UNKNOWN},
				Action:     &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}},
			},
			wantErr: true,
		},
		{
			name: "command rejects exit_command without triggers",
			hook: &v1.Hook{
				Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}},
			},
			wantErr: true,
		},
		{
			name: "command bracket mode requires command or exit_command",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "  ", ExitCommand: ""}},
			},
			wantErr: true,
		},
		{
			name: "command bracket mode valid with exit_command only",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{ExitCommand: "echo done"}},
			},
		},
		{
			name: "background command requires command",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "  "}},
			},
			wantErr: true,
		},
		{
			name: "background command rejects negative ready timeout",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true", ReadyTimeoutSeconds: -1}},
			},
			wantErr: true,
		},
		{
			name: "background command rejects negative stop timeout",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true", StopTimeoutSeconds: -1}},
			},
			wantErr: true,
		},
		{
			name: "background command valid",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true", ReadyTimeoutSeconds: 15, StopTimeoutSeconds: 5}},
			},
		},
		{
			name: "docker requires action",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{}},
			},
			wantErr: true,
		},
		{
			name: "docker rejects negative timeout",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, StopTimeoutSeconds: -1}},
			},
			wantErr: true,
		},
		{
			name: "docker rejects invalid container name",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, Containers: []string{".."}}},
			},
			wantErr: true,
		},
		{
			name: "docker normalizes and deduplicates containers",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP, Containers: []string{"/postgres", "postgres"}}},
			},
			check: func(t *testing.T, h *v1.Hook) {
				if got := h.GetActionDocker().GetContainers(); !slices.Equal(got, []string{"postgres"}) {
					t.Fatalf("containers = %v, want [postgres]", got)
				}
			},
		},
		{
			name: "docker lifecycle requires mode",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{}},
			},
			wantErr: true,
		},
		{
			name: "docker lifecycle rejects negative timeout",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, StopTimeoutSeconds: -1}},
			},
			wantErr: true,
		},
		{
			name: "docker lifecycle rejects invalid container name",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, Containers: []string{"a/b"}}},
			},
			wantErr: true,
		},
		{
			name: "docker lifecycle normalizes and deduplicates containers",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, Containers: []string{"/redis", "redis"}}},
			},
			check: func(t *testing.T, h *v1.Hook) {
				if got := h.GetActionDockerLifecycle().GetContainers(); !slices.Equal(got, []string{"redis"}) {
					t.Fatalf("containers = %v, want [redis]", got)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			directErr := DefaultRegistry().ValidateHook(proto.Clone(tc.hook).(*v1.Hook))
			if (directErr != nil) != tc.wantErr {
				t.Fatalf("DefaultRegistry().ValidateHook() err = %v, wantErr %v", directErr, tc.wantErr)
			}
			specErr := spec.ValidateHook(tc.hook)
			if (specErr != nil) != tc.wantErr {
				t.Fatalf("spec.ValidateHook() err = %v, wantErr %v", specErr, tc.wantErr)
			}
			if tc.check != nil && specErr == nil {
				tc.check(t, tc.hook)
			}
		})
	}

	// Custom Validator overrides on a cloned registry for both Handler and StatefulHandler.
	r := DefaultRegistry().Clone()
	statelessErr := errors.New("stateless invalid")
	statefulErr := errors.New("stateful invalid")
	sh := &validatingStatelessHandler{actionType: reflect.TypeOf(&v1.Hook_ActionDiscord{}), err: statelessErr}
	st := &validatingStatefulHandler{actionType: reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{}), err: statefulErr}
	r.RegisterHandler(sh)
	RegisterStateful(r, st)

	if err := r.ValidateHook(&v1.Hook{Action: &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{}}}); !errors.Is(err, statelessErr) {
		t.Fatalf("stateless ValidateHook() err = %v, want %v", err, statelessErr)
	}
	if sh.calls != 1 {
		t.Fatalf("stateless Validate called %d times, want 1", sh.calls)
	}
	if err := r.ValidateHook(&v1.Hook{Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{}}}); !errors.Is(err, statefulErr) {
		t.Fatalf("stateful ValidateHook() err = %v, want %v", err, statefulErr)
	}
	if st.calls != 1 {
		t.Fatalf("stateful Validate called %d times, want 1", st.calls)
	}
}
