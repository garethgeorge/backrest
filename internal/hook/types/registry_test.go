package types

import (
	"context"
	"errors"
	"fmt"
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
	if runtime.GOOS == "windows" {
		wantNames = slices.DeleteFunc(wantNames, func(name string) bool {
			return name == "actionBackgroundCommand"
		})
	}

	gotNames := make([]string, len(got))
	for i, d := range got {
		gotNames[i] = d.ActionName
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

	// DescriptorForHook ignores Supported() so Windows still validates actionBackgroundCommand configs.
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
	if !slices.IsSortedFunc(descs, func(a, b *v1.HookTypeDescriptor) int {
		return strings.Compare(a.ActionName, b.ActionName)
	}) {
		t.Fatalf("Descriptors() not sorted by ActionName: %v", descs)
	}
	alphaIdx := slices.IndexFunc(descs, func(d *v1.HookTypeDescriptor) bool { return d.ActionName == "alphaAction" })
	zetaIdx := slices.IndexFunc(descs, func(d *v1.HookTypeDescriptor) bool { return d.ActionName == "zetaAction" })
	if alphaIdx < 0 || zetaIdx < 0 {
		t.Fatalf("expected custom descriptors alphaAction and zetaAction in %v", descs)
	}
	// Mutating returned descriptor must not affect registry.
	descs[zetaIdx].ActionName = "mutated"
	descs2 := r.Descriptors()
	if !slices.ContainsFunc(descs2, func(d *v1.HookTypeDescriptor) bool { return d.ActionName == "zetaAction" }) {
		t.Fatal("Descriptors() did not defensively clone custom descriptor")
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
		{
			name: "docker lifecycle valid bracket",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP}},
				Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}},
			},
		},
		{
			name: "docker lifecycle rejects explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionDockerLifecycle{ActionDockerLifecycle: &v1.Hook_DockerLifecycle{Mode: v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART}},
			},
			wantErr: true,
		},
		{
			name: "command rejects SCOPE_TASK in bracket mode",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK}},
				Action:   &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}},
			},
			wantErr: true,
		},
		{
			name: "background command rejects explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionBackgroundCommand{ActionBackgroundCommand: &v1.Hook_BackgroundCommand{Command: "true"}},
			},
			wantErr: true,
		},
		{
			name: "discord notification requires explicit edges",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: "https://discord.com"}},
			},
			wantErr: true,
		},
		{
			name: "healthchecks rejects legacy conditions",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				Action:     &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: "https://hc-ping.com/id"}},
			},
			wantErr: true,
		},
		{
			name: "legacy webhook allowed with conditions",
			hook: &v1.Hook{
				Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
				Action:     &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://example.com"}},
			},
		},
		{
			name: "legacy webhook rejects bracket trigger",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_FLOW}},
				Action:   &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: "https://example.com"}},
			},
			wantErr: true,
		},
		{
			name: "legacy actionDocker rejected",
			hook: &v1.Hook{
				Triggers: []*v1.Hook_ScopeTrigger{{Scope: v1.Hook_SCOPE_TASK_BACKUP, Edges: []v1.Hook_Edge{v1.Hook_EDGE_ENTER}}},
				Action:   &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Action: v1.Hook_Docker_ACTION_STOP}},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := spec.ValidateHook(tc.hook); (err != nil) != tc.wantErr {
				t.Fatalf("spec.ValidateHook() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
