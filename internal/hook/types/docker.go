package types

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/docker"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/hashicorp/go-multierror"
	"go.uber.org/zap"
)

type flowIDContextKey struct{}

// ContextWithFlowID attaches an operation flow ID to ctx so paired start/end hooks share state safely.
func ContextWithFlowID(ctx context.Context, flowID int64) context.Context {
	return context.WithValue(ctx, flowIDContextKey{}, flowID)
}

// FlowIDFromContext returns the operation flow ID from ctx, or 0 if unset.
func FlowIDFromContext(ctx context.Context) int64 {
	if v, ok := ctx.Value(flowIDContextKey{}).(int64); ok {
		return v
	}
	return 0
}

type dockerFlowKey struct {
	planID string
	flowID int64
}

type dockerFlowRef struct {
	ref    string
	target string
}

type dockerFlowState struct {
	stopped   []dockerFlowRef
	paused    []dockerFlowRef
	updatedAt time.Time
}

func (s *dockerFlowState) refs(stopped bool) *[]dockerFlowRef {
	if stopped {
		return &s.stopped
	}
	return &s.paused
}

const dockerFlowStateTTL = 24 * time.Hour

type dockerHandler struct {
	clientMu sync.Mutex
	client   *docker.Client
	isSelf   func(docker.ContainerInspect) bool

	flowMu sync.Mutex
	flows  map[dockerFlowKey]*dockerFlowState
}

var _ FlowRollbackHandler = (*dockerHandler)(nil)

// NewDockerHandler creates an isolated Docker hook handler using the given client
// (or a lazy env-configured client when client is nil).
func NewDockerHandler(client *docker.Client) Handler {
	return &dockerHandler{
		client: client,
		flows:  make(map[dockerFlowKey]*dockerFlowState),
	}
}

func (h *dockerHandler) getClient() *docker.Client {
	h.clientMu.Lock()
	defer h.clientMu.Unlock()
	if h.client == nil {
		h.client = docker.NewClientFromEnv()
	}
	return h.client
}

func (h *dockerHandler) checkSelf(insp docker.ContainerInspect) bool {
	h.clientMu.Lock()
	fn := h.isSelf
	h.clientMu.Unlock()
	if fn != nil {
		return fn(insp)
	}
	return docker.IsSelfContainer(insp)
}

func (h *dockerHandler) Name() string {
	return "docker"
}

func (h *dockerHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionDocker{})
}

func dockerHookLogger(ctx context.Context, logger *zap.Logger, planID string, flowID int64) (string, func(string, ...any)) {
	if planID == "" {
		planID = "_unknown_"
	}
	logWriter, l := logging.WriterFromContext(ctx), hookLogger(logger)
	return planID, func(format string, args ...any) {
		msg := fmt.Sprintf("[docker-hook] "+format, args...)
		if logWriter != nil {
			_, _ = fmt.Fprintln(logWriter, msg)
		}
		l.Info(msg, zap.String("plan", planID), zap.Int64("flow_id", flowID))
	}
}

func (h *dockerHandler) Execute(ctx context.Context, hook *v1.Hook, vars interface{}, logger *zap.Logger, event v1.Hook_Condition) error {
	d := hook.GetActionDocker()
	if d == nil {
		return nil
	}
	if d.Action == v1.Hook_Docker_ACTION_UNKNOWN {
		return errors.New("docker hook action is required")
	}

	plan := extractPlanFromVars(vars)
	flowID := FlowIDFromContext(ctx)
	planID, logf := dockerHookLogger(ctx, logger, plan.GetId(), flowID)
	key := dockerFlowKey{planID: planID, flowID: flowID}
	client := h.getClient()
	targets := resolveDockerHookTargets(d, plan)

	switch d.Action {
	case v1.Hook_Docker_ACTION_STOP, v1.Hook_Docker_ACTION_PAUSE:
		return h.executeQuiesce(ctx, client, d, key, d.Action == v1.Hook_Docker_ACTION_STOP, targets, logf)
	case v1.Hook_Docker_ACTION_START, v1.Hook_Docker_ACTION_UNPAUSE:
		return h.restoreAffected(ctx, client, d, key, d.Action == v1.Hook_Docker_ACTION_START, targets, logf)
	default:
		return fmt.Errorf("unsupported docker hook action %v", d.Action)
	}
}

// RollbackFlow restores containers recorded as stopped or paused for {planID, flowID}.
func (h *dockerHandler) RollbackFlow(ctx context.Context, planID string, flowID int64) error {
	if flowID == 0 {
		return nil
	}
	planID, logf := dockerHookLogger(ctx, zap.L(), planID, flowID)
	key := dockerFlowKey{planID: planID, flowID: flowID}
	paused, stopped := h.peekBatch(key, false, nil), h.peekBatch(key, true, nil)
	if len(paused) == 0 && len(stopped) == 0 {
		return nil
	}
	client := h.getClient()
	return multierror.Append(
		h.restoreFlowRefs(ctx, key, false, paused, true, logf, client.UnpauseContainer),
		h.restoreFlowRefs(ctx, key, true, stopped, true, logf, client.StartContainer),
	).ErrorOrNil()
}

func (h *dockerHandler) restoreFlowRefs(ctx context.Context, key dockerFlowKey, stopped bool, pending []dockerFlowRef, rollback bool, logf func(string, ...any), restore func(context.Context, string) error) error {
	if len(pending) == 0 {
		return nil
	}
	action, label, verb := "STOP", "starting", "start"
	if !stopped {
		action, label, verb = "PAUSE", "unpausing", "unpause"
	}
	if rollback {
		label, verb = "rolling back "+action+" for", "rollback "+action
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
	}
	var multiErr error
	var restored []string
	for i := len(pending) - 1; i >= 0; i-- {
		ref := pending[i].ref
		logf("%s container %q", label, ref)
		if err := restore(ctx, ref); err != nil {
			logf("warning: failed to %s container %q: %v", verb, ref, err)
			multiErr = multierror.Append(multiErr, fmt.Errorf("%s container %q: %w", verb, ref, err))
			continue
		}
		restored = append(restored, ref)
	}
	h.removeRefs(key, stopped, restored)
	return multiErr
}

func extractPlanFromVars(vars interface{}) *v1.Plan {
	switch v := vars.(type) {
	case tasks.HookVars:
		return v.Plan
	case *tasks.HookVars:
		if v != nil {
			return v.Plan
		}
	}
	return nil
}

func resolveDockerHookTargets(d *v1.Hook_Docker, plan *v1.Plan) []string {
	var raw []string
	if len(d.GetContainers()) > 0 {
		raw = d.GetContainers()
	} else {
		for _, target := range plan.GetDocker().GetContainers() {
			if target != nil {
				raw = append(raw, target.ContainerName)
			}
		}
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		name := docker.NormalizeContainerName(entry)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	return out
}

func (h *dockerHandler) recordBatch(key dockerFlowKey, stopped bool, refs []dockerFlowRef) {
	if key.flowID == 0 || len(refs) == 0 {
		return
	}
	now := time.Now()
	h.flowMu.Lock()
	defer h.flowMu.Unlock()

	for k, st := range h.flows {
		if now.Sub(st.updatedAt) > dockerFlowStateTTL {
			delete(h.flows, k)
		}
	}
	st, ok := h.flows[key]
	if !ok {
		st = &dockerFlowState{}
		h.flows[key] = st
	}
	st.updatedAt = now
	*st.refs(stopped) = append(*st.refs(stopped), refs...)
}

func (h *dockerHandler) peekBatch(key dockerFlowKey, stopped bool, targets []string) []dockerFlowRef {
	if key.flowID == 0 {
		return nil
	}
	h.flowMu.Lock()
	defer h.flowMu.Unlock()

	st, ok := h.flows[key]
	if !ok {
		return nil
	}
	src := *st.refs(stopped)
	if len(targets) == 0 {
		return slices.Clone(src)
	}
	var out []dockerFlowRef
	for _, item := range src {
		if slices.Contains(targets, item.ref) || (item.target != "" && slices.Contains(targets, item.target)) {
			out = append(out, item)
		}
	}
	return out
}

func (h *dockerHandler) removeRefs(key dockerFlowKey, stopped bool, refs []string) {
	if key.flowID == 0 || len(refs) == 0 {
		return
	}
	h.flowMu.Lock()
	defer h.flowMu.Unlock()

	st, ok := h.flows[key]
	if !ok {
		return
	}
	*st.refs(stopped) = slices.DeleteFunc(*st.refs(stopped), func(item dockerFlowRef) bool {
		return slices.Contains(refs, item.ref)
	})
	if len(st.stopped) == 0 && len(st.paused) == 0 {
		delete(h.flows, key)
	}
}

func (h *dockerHandler) executeQuiesce(ctx context.Context, client *docker.Client, d *v1.Hook_Docker, key dockerFlowKey, stopped bool, targets []string, logf func(string, ...any)) error {
	action, verb, restore := "STOP", "stop", client.StartContainer
	quiesce := func(id string) error {
		timeout := int(d.StopTimeoutSeconds)
		if timeout <= 0 {
			timeout = 10
		}
		return client.StopContainer(ctx, id, timeout)
	}
	if !stopped {
		action, verb, restore = "PAUSE", "pause", client.UnpauseContainer
		quiesce = func(id string) error { return client.PauseContainer(ctx, id) }
	}
	if len(targets) == 0 {
		logf("no target containers configured for ACTION_%s", action)
		return nil
	}

	var affected []dockerFlowRef
	rollback := func(primaryErr error) error {
		h.recordBatch(key, stopped, affected)
		return multierror.Append(primaryErr, h.restoreFlowRefs(ctx, key, stopped, affected, true, logf, restore)).ErrorOrNil()
	}

	for _, target := range targets {
		insp, err := client.InspectContainer(ctx, target)
		if err != nil {
			if errors.Is(err, docker.ErrContainerNotFound) {
				logf("skipping %s for %q: container not found", action, target)
				continue
			}
			return rollback(fmt.Errorf("inspect container %q before %s: %w", target, action, err))
		}
		if h.checkSelf(*insp) {
			logf("warning: skipping %s for %q: refusing to %s Backrest's own container", action, target, verb)
			continue
		}
		if !insp.State.Running || insp.State.Paused {
			logf("skipping %s for %q (state=%s, running=%v, paused=%v)", action, target, insp.State.Status, insp.State.Running, insp.State.Paused)
			continue
		}
		logf("%s container %q", verb, target)
		if err := quiesce(insp.ID); err != nil {
			return rollback(fmt.Errorf("%s container %q: %w", verb, target, err))
		}
		ref := docker.NormalizeContainerName(insp.Name)
		if ref == "" {
			ref = insp.ID
		}
		affected = append(affected, dockerFlowRef{ref: ref, target: target})
	}

	h.recordBatch(key, stopped, affected)
	return nil
}

func (h *dockerHandler) restoreAffected(ctx context.Context, client *docker.Client, d *v1.Hook_Docker, key dockerFlowKey, stopped bool, targets []string, logf func(string, ...any)) error {
	action, verb, restore := "START", "start", client.StartContainer
	if !stopped {
		action, verb, restore = "UNPAUSE", "unpause", client.UnpauseContainer
	}
	if d.OnlyRestoreAffected {
		if key.flowID == 0 {
			logf("warning: skipping %s with only_restore_affected because operation has no flow ID", action)
			return nil
		}
		if len(d.GetContainers()) == 0 {
			targets = nil
		}
		pending := h.peekBatch(key, stopped, targets)
		if len(pending) == 0 {
			logf("no containers were affected by this flow; nothing to %s", action)
			return nil
		}
		return h.restoreFlowRefs(ctx, key, stopped, pending, false, logf, restore)
	}

	var multiErr error
	for _, target := range targets {
		if !stopped {
			insp, err := client.InspectContainer(ctx, target)
			if err != nil {
				if errors.Is(err, docker.ErrContainerNotFound) {
					logf("skipping UNPAUSE for %q: container not found", target)
					continue
				}
				multiErr = multierror.Append(multiErr, fmt.Errorf("inspect container %q before UNPAUSE: %w", target, err))
				continue
			}
			if !insp.State.Paused {
				logf("skipping UNPAUSE for %q: not paused", target)
				continue
			}
			target = insp.ID
		}
		logf("%s container %q", verb, target)
		if err := restore(ctx, target); err != nil {
			multiErr = multierror.Append(multiErr, fmt.Errorf("%s container %q: %w", verb, target, err))
		}
	}
	return multiErr
}

func init() {
	DefaultRegistry().RegisterHandler(NewDockerHandler(nil))
}
