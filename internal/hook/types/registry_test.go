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

type testStatefulHandlerWithType struct {
	name        string
	actionType  reflect.Type
	desc        *v1.HookTypeDescriptor
	validateErr error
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
func (h *testStatefulHandlerWithType) Validate(*v1.Hook) error { return h.validateErr }

func TestRegistryCloneOverrideAndBind(t *testing.T) {
	orig := DefaultRegistry()
	cloned := orig.Clone()
	if cloned == orig {
		t.Fatal("Clone returned same pointer")
	}

	bgHook := &v1.Hook{Action: &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true"}}}
	RegisterStateful(cloned, &testStatefulHandlerWithType{
		name:       "override",
		actionType: reflect.TypeOf(&v1.Hook_ActionBackgroundCommand{}),
	})
	if h, err := cloned.GetScopedHandler(bgHook); err != nil || h.Name() != "override" {
		t.Fatalf("cloned.GetScopedHandler = (%v, %v), want override", h, err)
	}
	if h, err := orig.GetScopedHandler(bgHook); err != nil || h.Name() != "background_command" {
		t.Fatalf("orig.GetScopedHandler mutated: (%v, %v)", h, err)
	}

	// Nil hook errors.
	if _, err := cloned.GetHandler(nil); err == nil {
		t.Fatal("expected error for GetHandler(nil)")
	}
	if _, err := cloned.GetScopedHandler(nil); err == nil {
		t.Fatal("expected error for GetScopedHandler(nil)")
	}
	if _, err := cloned.Bind(nil, nil); err == nil {
		t.Fatal("expected error for Bind(nil)")
	}

	// Dual command handler binds paired for bracket triggers and edge-reactive for explicit edges.
	cmdHook := &v1.Hook{Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "true"}}}
	if b, err := orig.Bind(cmdHook, []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}}); err != nil || !b.Paired {
		t.Fatalf("Bind(bracket cmd) = (%+v, %v), want Paired=true", b, err)
	}
	if b, err := orig.Bind(cmdHook, []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}}); err != nil || b.Paired {
		t.Fatalf("Bind(explicit cmd) = (%+v, %v), want Paired=false", b, err)
	}

	// Bracket-mode stateless handler (Healthchecks) generically expands empty edges to spec.AllEdges.
	hcHook := &v1.Hook{Action: &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{}}}
	hcBound, err := orig.Bind(hcHook, []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}})
	if err != nil || hcBound.Paired || len(hcBound.Triggers) != 1 || !slices.Equal(hcBound.Triggers[0].Edges, spec.AllEdges) {
		t.Fatalf("Bind(healthchecks) = (%+v, %v), want expanded AllEdges", hcBound, err)
	}
	// Mutating expanded slice must not affect spec.AllEdges.
	hcBound.Triggers[0].Edges[0] = v1.Hook_EDGE_UNSPECIFIED
	if spec.AllEdges[0] != v1.Hook_EDGE_ENTER {
		t.Fatalf("Bind aliased spec.AllEdges: %v", spec.AllEdges)
	}

	// Overriding dual handler with scoped-only removes stateless handler.
	cmdType := reflect.TypeOf(&v1.Hook_ActionCommand{})
	RegisterStateful(cloned, &testStatefulHandlerWithType{name: "override-scoped", actionType: cmdType})
	if _, err := cloned.GetHandler(cmdHook); err == nil {
		t.Fatal("RegisterScoped should remove existing stateless handler for same action type")
	}
	if _, err := cloned.GetScopedHandler(cmdHook); err != nil {
		t.Fatalf("expected scoped handler after override: %v", err)
	}

	// Register two extra descriptors in reverse order; Descriptors() sorts deterministically and clones.
	RegisterStateful(cloned, &testStatefulHandlerWithType{
		name:       "z",
		actionType: reflect.TypeOf(&v1.Hook_ActionWebhook{}),
		desc:       &v1.HookTypeDescriptor{ActionName: "zetaAction"},
	})
	RegisterStateful(cloned, &testStatefulHandlerWithType{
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

func TestCommandHandlerBracketWithoutExitReturnsNilExitFunc(t *testing.T) {
	_, h := makeRecordingCommandHandler("linux", nil)
	exitFn, err := h.Enter(context.Background(), EdgeEvent{Scope: v1.Hook_SCOPE_FLOW, Edge: v1.Hook_EDGE_ENTER}, &v1.Hook{
		Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}},
	})
	if err != nil {
		t.Fatalf("Enter: %v", err)
	}
	if exitFn != nil {
		t.Fatal("expected nil ExitFunc when exit_command is empty")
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
	RegisterStateful(r, &testStatefulHandlerWithType{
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
}
