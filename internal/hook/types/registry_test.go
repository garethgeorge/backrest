package types

import (
	"context"
	"reflect"
	"runtime"
	"slices"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
)

type testOp struct {
	ctx       context.Context
	finished  bool
	finishErr error
}

func (o *testOp) Ctx() context.Context { return o.ctx }

func (o *testOp) Finish(err error) error {
	o.finished = true
	o.finishErr = err
	return err
}

type testOpRunner struct {
	edges []v1.Hook_Edge
	op    *testOp
}

func (r *testOpRunner) StartOp(ctx context.Context, ev EdgeEvent) (Op, error) {
	r.edges = append(r.edges, ev.Edge)
	if r.op != nil && !r.op.finished {
		return r.op, nil
	}
	op := &testOp{ctx: ctx}
	r.op = op
	return op, nil
}

func TestDefaultRegistryDescriptorsAndSpecBijection(t *testing.T) {
	got := DefaultRegistry().Descriptors()
	specDescs := spec.AllDescriptors()
	if len(got) != len(specDescs) {
		t.Fatalf("DefaultRegistry().Descriptors() len = %d, spec.AllDescriptors() len = %d", len(got), len(specDescs))
	}

	gotNames := make([]string, len(got))
	specNames := make([]string, len(specDescs))
	for i, d := range got {
		gotNames[i] = d.ActionName
		specNames[i] = specDescs[i].ActionName
		wantAvail := !(d.ActionName == "actionBackgroundCommand" && runtime.GOOS == "windows")
		if d.Available != wantAvail {
			t.Errorf("descriptor %q Available = %v, want %v", d.ActionName, d.Available, wantAvail)
		}
	}
	if !slices.Equal(gotNames, specNames) {
		t.Fatalf("registry descriptors %v != spec descriptors %v", gotNames, specNames)
	}

	validJSONNames := make(map[string]bool)
	fields := (&v1.Hook{}).ProtoReflect().Descriptor().Oneofs().ByName("action").Fields()
	for i := 0; i < fields.Len(); i++ {
		validJSONNames[fields.Get(i).JSONName()] = true
	}
	for _, d := range got {
		if !validJSONNames[d.ActionName] {
			t.Errorf("Descriptors() entry %q does not match any Hook.action oneof field JSONName", d.ActionName)
		}
	}

	// Ensure dockerLifecycleModes covers every defined non-unspecified enum value.
	for val, name := range v1.Hook_DockerLifecycle_Mode_name {
		mode := v1.Hook_DockerLifecycle_Mode(val)
		if mode == v1.Hook_DockerLifecycle_MODE_UNSPECIFIED {
			continue
		}
		if _, ok := dockerLifecycleModes[mode]; !ok {
			t.Errorf("dockerLifecycleModes missing %s", name)
		}
	}
}

type testBindingHandler struct {
	name       string
	actionType reflect.Type
}

func (h *testBindingHandler) Name() string             { return h.name }
func (h *testBindingHandler) ActionType() reflect.Type { return h.actionType }
func (h *testBindingHandler) Bind(_ *v1.Hook, _ []*v1.Hook_ScopeTrigger) BoundHook {
	return BoundHook{
		Name:    h.name,
		Binding: noopBinding{},
	}
}

type noopBinding struct{}

func (noopBinding) OnEdge(context.Context, EdgeEvent, OpRunner) error   { return nil }
func (noopBinding) Teardown(context.Context, EdgeEvent, OpRunner) error { return nil }

func TestRegistryCloneOverrideAndBind(t *testing.T) {
	orig := DefaultRegistry()
	cloned := orig.Clone()
	if cloned == orig {
		t.Fatal("Clone returned same pointer")
	}

	bgHook := &v1.Hook{Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true"}}}
	cloned.Register(&testBindingHandler{
		name:       "override",
		actionType: reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{}),
	})
	if h, err := cloned.Get(bgHook); err != nil || h.Name() != "override" {
		t.Fatalf("cloned.Get = (%v, %v), want override", h, err)
	}
	if h, err := orig.Get(bgHook); err != nil || h.Name() != "background_command" {
		t.Fatalf("orig.Get mutated: (%v, %v)", h, err)
	}

	if _, err := cloned.Get(nil); err == nil {
		t.Fatal("expected error for Get(nil)")
	}
	if _, err := cloned.Bind(nil, nil); err == nil {
		t.Fatal("expected error for Bind(nil)")
	}

	cmdHook := &v1.Hook{Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "true"}}}
	bracketBound, err := orig.Bind(cmdHook, []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}})
	if err != nil {
		t.Fatalf("Bind(bracket cmd) err = %v", err)
	}
	if _, ok := bracketBound.Binding.(*bracketBinding); !ok {
		t.Fatalf("Bind(bracket cmd) binding = %T, want *bracketBinding", bracketBound.Binding)
	}

	explicitBound, err := orig.Bind(cmdHook, []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}})
	if err != nil {
		t.Fatalf("Bind(explicit cmd) err = %v", err)
	}
	if _, ok := explicitBound.Binding.(*statelessBinding); !ok {
		t.Fatalf("Bind(explicit cmd) binding = %T, want *statelessBinding", explicitBound.Binding)
	}

	hcHook := &v1.Hook{Action: &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{}}}
	hcBound, err := orig.Bind(hcHook, []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}})
	if err != nil {
		t.Fatalf("Bind(healthchecks) err = %v", err)
	}
	if _, ok := hcBound.Binding.(*statelessBinding); !ok {
		t.Fatalf("Bind(healthchecks) binding = %T, want *statelessBinding", hcBound.Binding)
	}
}

func TestNotificationDescriptorDefaults(t *testing.T) {
	wantEdges := []v1.Hook_Edge{v1.Hook_EDGE_EXIT}
	byAction := make(map[string]*v1.HookTypeDescriptor)
	for _, d := range DefaultRegistry().Descriptors() {
		byAction[d.ActionName] = d
	}
	for _, name := range []string{
		"actionShoutrrr",
		"actionDiscord",
		"actionGotify",
		"actionSlack",
		"actionTelegram",
	} {
		d := byAction[name]
		if d == nil {
			t.Fatalf("DefaultRegistry().Descriptors() missing %q", name)
		}
		if d.DefaultRepoScope != v1.Hook_SCOPE_TASK_BACKUP {
			t.Errorf("%s DefaultRepoScope = %v, want SCOPE_TASK_BACKUP", name, d.DefaultRepoScope)
		}
		if d.DefaultPlanScope != v1.Hook_SCOPE_TASK_BACKUP {
			t.Errorf("%s DefaultPlanScope = %v, want SCOPE_TASK_BACKUP", name, d.DefaultPlanScope)
		}
		if !slices.Equal(d.DefaultEdges, wantEdges) {
			t.Errorf("%s DefaultEdges = %v, want %v", name, d.DefaultEdges, wantEdges)
		}
	}
}
