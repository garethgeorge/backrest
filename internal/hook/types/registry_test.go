package types

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"google.golang.org/protobuf/proto"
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

func TestEdgeEventHelpers(t *testing.T) {
	if !(EdgeEvent{Edge: v1.Hook_EDGE_ENTER}).IsEnter() {
		t.Fatal("EDGE_ENTER.IsEnter() = false")
	}
	for _, e := range []v1.Hook_Edge{
		v1.Hook_EDGE_UNSPECIFIED,
		v1.Hook_EDGE_EXIT,
		v1.Hook_EDGE_EXIT_SUCCESS,
		v1.Hook_EDGE_EXIT_WARNING,
		v1.Hook_EDGE_EXIT_SKIPPED,
		v1.Hook_EDGE_EXIT_ERROR,
	} {
		if (EdgeEvent{Edge: e}).IsEnter() {
			t.Fatalf("%v.IsEnter() = true, want false", e)
		}
	}
}

func TestDefaultRegistryDescriptors(t *testing.T) {
	got := DefaultRegistry().Descriptors()
	wantNames := []string{
		"actionBackgroundCommand",
		"actionCommand",
		"actionDiscord",
		"actionDockerLifecycle",
		"actionGotify",
		"actionHealthchecks",
		"actionShoutrrr",
		"actionSlack",
		"actionTelegram",
	}

	gotNames := make([]string, len(got))
	for i, d := range got {
		gotNames[i] = d.ActionName
		wantAvail := !(d.ActionName == "actionBackgroundCommand" && runtime.GOOS == "windows")
		if d.Available != wantAvail {
			t.Errorf("descriptor %q Available = %v, want %v", d.ActionName, d.Available, wantAvail)
		}
	}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("Descriptors() names = %v, want %v", gotNames, wantNames)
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

	// DescriptorForHook defensively clones descriptors.
	bgHook := &v1.Hook{Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true"}}}
	bgDesc := DefaultRegistry().DescriptorForHook(bgHook)
	if bgDesc == nil || bgDesc.TriggerMode != v1.HookTypeDescriptor_TRIGGER_MODE_BRACKET {
		t.Fatalf("DescriptorForHook(backgroundCommand) = %v, want TRIGGER_MODE_BRACKET", bgDesc)
	}
	bgDesc.ActionName = "mutated"
	if again := DefaultRegistry().DescriptorForHook(bgHook); again == nil || again.ActionName != "actionBackgroundCommand" {
		t.Fatalf("DescriptorForHook did not defensively clone descriptor: %v", again)
	}
}

type testBindingHandler struct {
	name        string
	actionType  reflect.Type
	desc        *v1.HookTypeDescriptor
	validateErr error
}

func (h *testBindingHandler) Name() string                       { return h.name }
func (h *testBindingHandler) ActionType() reflect.Type           { return h.actionType }
func (h *testBindingHandler) Descriptor() *v1.HookTypeDescriptor { return h.desc }
func (h *testBindingHandler) Validate(*v1.Hook) error            { return h.validateErr }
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

	// Nil hook errors.
	if _, err := cloned.Get(nil); err == nil {
		t.Fatal("expected error for Get(nil)")
	}
	if _, err := cloned.Bind(nil, nil); err == nil {
		t.Fatal("expected error for Bind(nil)")
	}

	// Command handler binds bracketed triggers to commandBracketBinding
	// and explicit-edge triggers to statelessBinding.
	cmdHook := &v1.Hook{Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "true"}}}
	bracketBound, err := orig.Bind(cmdHook, []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}})
	if err != nil {
		t.Fatalf("Bind(bracket cmd) err = %v", err)
	}
	if _, ok := bracketBound.Binding.(*commandBracketBinding); !ok {
		t.Fatalf("Bind(bracket cmd) binding = %T, want *commandBracketBinding", bracketBound.Binding)
	}

	explicitEdges := []v1.Hook_Edge{v1.Hook_EDGE_ENTER}
	explicitBound, err := orig.Bind(cmdHook, []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: explicitEdges}})
	if err != nil {
		t.Fatalf("Bind(explicit cmd) err = %v", err)
	}
	if _, ok := explicitBound.Binding.(*statelessBinding); !ok {
		t.Fatalf("Bind(explicit cmd) binding = %T, want *statelessBinding", explicitBound.Binding)
	}

	// Healthchecks uses statelessBinding directly; ScopeStack matches empty edges unfiltered.
	hcHook := &v1.Hook{Action: &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{}}}
	hcBound, err := orig.Bind(hcHook, []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}})
	if err != nil {
		t.Fatalf("Bind(healthchecks) err = %v", err)
	}
	if _, ok := hcBound.Binding.(*statelessBinding); !ok {
		t.Fatalf("Bind(healthchecks) binding = %T, want *statelessBinding", hcBound.Binding)
	}

	// Register two extra descriptors in reverse order; Descriptors() sorts deterministically and clones.
	cloned.Register(&testBindingHandler{
		name:       "z",
		actionType: reflect.TypeOf(&v1.Hook_ActionWebhook{}),
		desc:       &v1.HookTypeDescriptor{ActionName: "zetaAction"},
	})
	cloned.Register(&testBindingHandler{
		name:       "a",
		actionType: reflect.TypeOf(&v1.Hook_ActionDocker{}),
		desc:       &v1.HookTypeDescriptor{ActionName: "alphaAction"},
	})
	descs := cloned.Descriptors()
	if !slices.IsSortedFunc(descs, func(a, b *v1.HookTypeDescriptor) int {
		return strings.Compare(a.ActionName, b.ActionName)
	}) {
		t.Fatalf("Descriptors() not sorted by ActionName: %v", descs)
	}
	zetaIdx := slices.IndexFunc(descs, func(d *v1.HookTypeDescriptor) bool { return d.ActionName == "zetaAction" })
	if zetaIdx < 0 {
		t.Fatalf("expected zetaAction in %v", descs)
	}
	descs[zetaIdx].ActionName = "mutated"
	if !slices.ContainsFunc(cloned.Descriptors(), func(d *v1.HookTypeDescriptor) bool { return d.ActionName == "zetaAction" }) {
		t.Fatal("Descriptors() did not defensively clone custom descriptor")
	}
}

func TestValidateHookActionRules(t *testing.T) {
	flowBracket := []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}}
	backupBracket := []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}}
	backupEnter := []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}}

	tests := []struct {
		name    string
		hook    *v1.Hook
		wantErr bool
		check   func(t *testing.T, h *v1.Hook)
	}{
		{"command exit_command with explicit edges", &v1.Hook{Triggers: backupEnter, Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}}}, true, nil},
		{"command exit_command without triggers", &v1.Hook{Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi", ExitCommand: "echo bye"}}}, true, nil},
		{"command bracket requires script", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "  "}}}, true, nil},
		{"command bracket exit_command only", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{ExitCommand: "echo done"}}}, false, nil},
		{"background requires command", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "  "}}}, true, nil},
		{"background negative ready timeout", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true", ReadyTimeoutSeconds: -1}}}, true, nil},
		{"background negative stop timeout", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true", StopTimeoutSeconds: -1}}}, true, nil},
		{"background valid", &v1.Hook{Triggers: flowBracket, Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true", ReadyTimeoutSeconds: 15, StopTimeoutSeconds: 5}}}, false, nil},
		{"docker lifecycle missing mode", &v1.Hook{Triggers: backupBracket, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{}}}, true, nil},
		{"docker lifecycle negative timeout", &v1.Hook{Triggers: backupBracket, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, StopTimeoutSeconds: -1}}}, true, nil},
		{"docker lifecycle invalid container", &v1.Hook{Triggers: backupBracket, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, Containers: []string{"a/b"}}}}, true, nil},
		{
			"docker lifecycle normalizes containers",
			&v1.Hook{Triggers: backupBracket, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART, Containers: []string{"/redis", "redis"}}}},
			false,
			func(t *testing.T, h *v1.Hook) {
				if got := h.GetActionDockerLifecycle().GetContainers(); !slices.Equal(got, []string{"redis"}) {
					t.Fatalf("containers = %v, want [redis]", got)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := DefaultRegistry().ValidateHook(proto.Clone(tc.hook).(*v1.Hook)); (err != nil) != tc.wantErr {
				t.Fatalf("DefaultRegistry().ValidateHook() err = %v, wantErr %v", err, tc.wantErr)
			}
			err := spec.ValidateHook(tc.hook)
			if (err != nil) != tc.wantErr {
				t.Fatalf("spec.ValidateHook() err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.check != nil && err == nil {
				tc.check(t, tc.hook)
			}
		})
	}

	r := DefaultRegistry().Clone()
	sentinel := errors.New("custom invalid")
	r.Register(&testBindingHandler{
		name:        "custom",
		actionType:  reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{}),
		validateErr: sentinel,
	})
	if err := r.ValidateHook(&v1.Hook{Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{}}}); !errors.Is(err, sentinel) {
		t.Fatalf("custom ValidateHook() err = %v, want %v", err, sentinel)
	}
}

func TestValidateHookWithBuiltinHandlers(t *testing.T) {
	tests := []struct {
		name    string
		hook    *v1.Hook
		wantErr bool
	}{
		{"docker lifecycle valid bracket", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}}, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}}}, false},
		{"docker lifecycle rejects explicit edges", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}}, Action: &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}}}, true},
		{"command rejects SCOPE_TASK in bracket mode", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK}}, Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}}}, true},
		{"background command rejects explicit edges", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}}, Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true"}}}, true},
		{"discord notification requires explicit edges", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}}, Action: &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://discord.com"}}}, true},
		{"healthchecks rejects legacy conditions", &v1.Hook{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START}, Action: &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc-ping.com/id"}}}, true},
		{"legacy webhook allowed with conditions", &v1.Hook{Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END}, Action: &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://example.com"}}}, false},
		{"legacy webhook rejects bracket trigger", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}}, Action: &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://example.com"}}}, true},
		{"legacy actionDocker rejected", &v1.Hook{Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}}, Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}}}, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := spec.ValidateHook(tc.hook); (err != nil) != tc.wantErr {
				t.Fatalf("spec.ValidateHook() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}

	// Verify AllowedPlanScopes excludes repo-only prune/check while keeping restore.
	for _, d := range DefaultRegistry().Descriptors() {
		if slices.Contains(d.AllowedScopes, v1.Hook_SCOPE_TASK_PRUNE) && slices.Contains(d.AllowedPlanScopes, v1.Hook_SCOPE_TASK_PRUNE) {
			t.Fatalf("%s AllowedPlanScopes must exclude SCOPE_TASK_PRUNE", d.ActionName)
		}
		if slices.Contains(d.AllowedScopes, v1.Hook_SCOPE_TASK_CHECK) && slices.Contains(d.AllowedPlanScopes, v1.Hook_SCOPE_TASK_CHECK) {
			t.Fatalf("%s AllowedPlanScopes must exclude SCOPE_TASK_CHECK", d.ActionName)
		}
		if slices.Contains(d.AllowedScopes, v1.Hook_SCOPE_TASK_RESTORE) && !slices.Contains(d.AllowedPlanScopes, v1.Hook_SCOPE_TASK_RESTORE) {
			t.Fatalf("%s AllowedPlanScopes must preserve SCOPE_TASK_RESTORE", d.ActionName)
		}
	}

	// Verify healthchecksHandler.NormalizeLegacyConditions runs via spec.NormalizeHook.
	hc := &v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START, v1.Hook_CONDITION_SNAPSHOT_END},
		Action:     &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{}},
	}
	if err := spec.NormalizeHook(hc); err != nil {
		t.Fatalf("spec.NormalizeHook(healthchecks): %v", err)
	}
	if len(hc.Conditions) != 0 || len(hc.Triggers) != 1 || hc.Triggers[0].Scope != v1.Hook_SCOPE_TASK_BACKUP || len(hc.Triggers[0].Edges) != 0 {
		t.Fatalf("unexpected normalized healthchecks hook: %+v", hc)
	}
}
