package types

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/validationutil"
	"github.com/garethgeorge/backrest/internal/docker"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/hashicorp/go-multierror"
	"go.uber.org/zap"
)

type dockerClientHolder struct {
	clientMu sync.Mutex
	client   *docker.Client
	isSelf   func(docker.ContainerInspect) bool
}

func (h *dockerClientHolder) getClient() *docker.Client {
	h.clientMu.Lock()
	defer h.clientMu.Unlock()
	if h.client == nil {
		h.client = docker.NewClientFromEnv()
	}
	return h.client
}

func (h *dockerClientHolder) checkSelf(insp docker.ContainerInspect) bool {
	h.clientMu.Lock()
	fn := h.isSelf
	h.clientMu.Unlock()
	if fn != nil {
		return fn(insp)
	}
	return docker.IsSelfContainer(insp)
}

func (h *dockerClientHolder) prepare(ctx context.Context, ev EdgeEvent, resolveTargets bool, explicit []string) (*docker.Client, []string, func(string, ...any)) {
	plan := ev.Vars.Plan
	planID := plan.GetId()
	if planID == "" {
		planID = "_unknown_"
	}
	logf := newDockerLogf(ctx, ev.Logger, planID)
	var targets []string
	if resolveTargets {
		targets = resolveDockerTargets(explicit, plan)
	}
	return h.getClient(), targets, logf
}

func newDockerLogf(ctx context.Context, logger *zap.Logger, planID string) func(string, ...any) {
	logWriter := logging.WriterFromContext(ctx)
	l := hookLogger(logger)
	return func(format string, args ...any) {
		msg := fmt.Sprintf("[docker-hook] "+format, args...)
		if logWriter != nil {
			_, _ = fmt.Fprintln(logWriter, msg)
		}
		l.Info(msg, zap.String("plan", planID))
	}
}

func resolveDockerTargets(explicit []string, plan *v1.Plan) []string {
	var raw []string
	if len(explicit) > 0 {
		raw = explicit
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

func containerRef(insp *docker.ContainerInspect) string {
	if ref := docker.NormalizeContainerName(insp.Name); ref != "" {
		return ref
	}
	return insp.ID
}

func effectiveStopTimeout(seconds int32) int {
	if seconds <= 0 {
		return 10
	}
	return int(seconds)
}

func perContainerRollbackTimeout(stopTimeoutSeconds int) time.Duration {
	if d := time.Duration(stopTimeoutSeconds)*time.Second + 15*time.Second; d > 30*time.Second {
		return d
	}
	return 30 * time.Second
}

func reversed(in []string) []string {
	out := slices.Clone(in)
	slices.Reverse(out)
	return out
}

// applyBatch applies fn to each running/eligible inspected container and rolls back
// previously affected containers in reverse order if any step fails.
func (h *dockerClientHolder) applyBatch(
	ctx context.Context,
	client *docker.Client,
	actionLabel string,
	targets []string,
	skipSelf bool,
	undoTimeout time.Duration,
	logf func(string, ...any),
	shouldApply func(*docker.ContainerInspect) (bool, string),
	apply func(context.Context, *docker.Client, *docker.ContainerInspect) error,
	undo func(context.Context, *docker.Client, string) error,
) ([]string, error) {
	if len(targets) == 0 {
		logf("no target containers configured for %s", actionLabel)
		return nil, nil
	}

	var affected []string
	rollback := func() {
		baseCtx := ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		for i := len(affected) - 1; i >= 0; i-- {
			logf("rolling back %s for container %q", actionLabel, affected[i])
			rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(baseCtx), undoTimeout)
			if err := undo(rbCtx, client, affected[i]); err != nil {
				logf("warning: rollback %s for container %q failed: %v", actionLabel, affected[i], err)
			}
			rbCancel()
		}
	}

	for _, target := range targets {
		insp, err := client.InspectContainer(ctx, target)
		if err != nil {
			if errors.Is(err, docker.ErrContainerNotFound) {
				logf("skipping %s for %q: container not found", actionLabel, target)
				continue
			}
			rollback()
			return nil, fmt.Errorf("inspect container %q before %s: %w", target, actionLabel, err)
		}
		if skipSelf && h.checkSelf(*insp) {
			logf("warning: skipping %s for %q: refusing to %s Backrest's own container", actionLabel, target, strings.ToLower(actionLabel))
			continue
		}
		if ok, reason := shouldApply(insp); !ok {
			logf("skipping %s for %q: %s", actionLabel, target, reason)
			continue
		}
		logf("%s container %q", actionLabel, target)
		if err := apply(ctx, client, insp); err != nil {
			rollback()
			return nil, fmt.Errorf("%s container %q: %w", actionLabel, target, err)
		}
		affected = append(affected, containerRef(insp))
	}
	return affected, nil
}

func (h *dockerClientHolder) stopContainers(ctx context.Context, client *docker.Client, targets []string, timeoutSeconds int32, logf func(string, ...any)) ([]string, error) {
	timeout := effectiveStopTimeout(timeoutSeconds)
	return h.applyBatch(
		ctx, client, "STOP", targets, true, perContainerRollbackTimeout(timeout), logf,
		func(insp *docker.ContainerInspect) (bool, string) {
			if !insp.State.Running {
				return false, fmt.Sprintf("already stopped (state=%s)", insp.State.Status)
			}
			return true, ""
		},
		func(c context.Context, cl *docker.Client, insp *docker.ContainerInspect) error {
			return cl.StopContainer(c, insp.ID, timeout)
		},
		func(c context.Context, cl *docker.Client, ref string) error {
			return cl.StartContainer(c, ref)
		},
	)
}

func (h *dockerClientHolder) pauseContainers(ctx context.Context, client *docker.Client, targets []string, logf func(string, ...any)) ([]string, error) {
	return h.applyBatch(
		ctx, client, "PAUSE", targets, true, 30*time.Second, logf,
		func(insp *docker.ContainerInspect) (bool, string) {
			if !insp.State.Running || insp.State.Paused {
				return false, fmt.Sprintf("running=%v, paused=%v", insp.State.Running, insp.State.Paused)
			}
			return true, ""
		},
		func(c context.Context, cl *docker.Client, insp *docker.ContainerInspect) error {
			return cl.PauseContainer(c, insp.ID)
		},
		func(c context.Context, cl *docker.Client, ref string) error {
			return cl.UnpauseContainer(c, ref)
		},
	)
}

func (h *dockerClientHolder) startStoppedContainers(ctx context.Context, client *docker.Client, targets []string, timeoutSeconds int32, logf func(string, ...any)) ([]string, error) {
	timeout := effectiveStopTimeout(timeoutSeconds)
	return h.applyBatch(
		ctx, client, "START", targets, false, perContainerRollbackTimeout(timeout), logf,
		func(insp *docker.ContainerInspect) (bool, string) {
			if insp.State.Running {
				return false, "already running"
			}
			return true, ""
		},
		func(c context.Context, cl *docker.Client, insp *docker.ContainerInspect) error {
			return cl.StartContainer(c, insp.ID)
		},
		func(c context.Context, cl *docker.Client, ref string) error {
			return cl.StopContainer(c, ref, timeout)
		},
	)
}

func applyRefs(ctx context.Context, refs []string, verb string, logf func(string, ...any), fn func(context.Context, string) error) error {
	var multiErr error
	for _, target := range refs {
		logf("%sing container %q", verb, target)
		if err := fn(ctx, target); err != nil {
			multiErr = multierror.Append(multiErr, fmt.Errorf("%s container %q: %w", verb, target, err))
		}
	}
	return multiErr
}

func (h *dockerClientHolder) applyInspectedBestEffort(
	ctx context.Context,
	client *docker.Client,
	actionLabel string,
	targets []string,
	skipSelf bool,
	logf func(string, ...any),
	shouldApply func(*docker.ContainerInspect) (bool, string),
	apply func(context.Context, *docker.Client, *docker.ContainerInspect) error,
) error {
	var multiErr error
	for _, target := range targets {
		insp, err := client.InspectContainer(ctx, target)
		if err != nil {
			if errors.Is(err, docker.ErrContainerNotFound) {
				logf("skipping %s for %q: container not found", actionLabel, target)
				continue
			}
			multiErr = multierror.Append(multiErr, fmt.Errorf("inspect container %q before %s: %w", target, actionLabel, err))
			continue
		}
		if skipSelf && h.checkSelf(*insp) {
			logf("warning: skipping %s for %q: refusing to %s Backrest's own container", actionLabel, target, strings.ToLower(actionLabel))
			continue
		}
		if ok, reason := shouldApply(insp); !ok {
			logf("skipping %s for %q: %s", actionLabel, target, reason)
			continue
		}
		logf("%s container %q", actionLabel, target)
		if err := apply(ctx, client, insp); err != nil {
			multiErr = multierror.Append(multiErr, fmt.Errorf("%s container %q: %w", strings.ToLower(actionLabel), target, err))
		}
	}
	return multiErr
}

func unpausePausedTargets(ctx context.Context, holder *dockerClientHolder, client *docker.Client, targets []string, logf func(string, ...any)) error {
	return holder.applyInspectedBestEffort(
		ctx, client, "UNPAUSE", targets, false, logf,
		func(insp *docker.ContainerInspect) (bool, string) {
			if !insp.State.Paused {
				return false, "not paused"
			}
			return true, ""
		},
		func(c context.Context, cl *docker.Client, insp *docker.ContainerInspect) error {
			return cl.UnpauseContainer(c, insp.ID)
		},
	)
}

func (h *dockerClientHolder) stopTargetsBestEffort(ctx context.Context, client *docker.Client, targets []string, timeoutSeconds int32, logf func(string, ...any)) error {
	timeout := effectiveStopTimeout(timeoutSeconds)
	return h.applyInspectedBestEffort(
		ctx, client, "STOP", targets, true, logf,
		func(insp *docker.ContainerInspect) (bool, string) {
			if !insp.State.Running {
				return false, fmt.Sprintf("already stopped (state=%s)", insp.State.Status)
			}
			return true, ""
		},
		func(c context.Context, cl *docker.Client, insp *docker.ContainerInspect) error {
			return cl.StopContainer(c, insp.ID, timeout)
		},
	)
}

// dockerHandler handles legacy unpaired Hook.ActionDocker hooks using ephemeral ev.LegacyDockerState.
type dockerHandler struct {
	dockerClientHolder
}

// NewDockerHandler creates a legacy unpaired Docker hook handler using the given client
// (or a lazy env-configured client when client is nil).
func NewDockerHandler(client *docker.Client) Handler {
	return &dockerHandler{dockerClientHolder: dockerClientHolder{client: client}}
}

func normalizeDockerContainerList(containers []string, field string) ([]string, error) {
	if len(containers) == 0 {
		return containers, nil
	}
	var err error
	seen := make(map[string]struct{}, len(containers))
	normalized := make([]string, 0, len(containers))
	for j, raw := range containers {
		name, nameErr := validationutil.ValidateContainerName(raw)
		if nameErr != nil {
			err = multierror.Append(err, fmt.Errorf("%s[%d]: %w", field, j, nameErr))
			continue
		}
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			normalized = append(normalized, name)
		}
	}
	return normalized, err
}

func (h *dockerHandler) Name() string                       { return "docker" }
func (h *dockerHandler) ActionType() reflect.Type           { return reflect.TypeOf(&v1.Hook_ActionDocker{}) }
func (h *dockerHandler) Descriptor() *v1.HookTypeDescriptor { return nil }

var _ Validator = (*dockerHandler)(nil)

func (h *dockerHandler) Validate(hook *v1.Hook) error {
	d := hook.GetActionDocker()
	if d == nil || d.Action == v1.Hook_Docker_ACTION_UNKNOWN {
		return errors.New("action_docker.action is required")
	}
	if d.StopTimeoutSeconds < 0 {
		return errors.New("action_docker.stop_timeout_seconds must be >= 0")
	}
	normalized, err := normalizeDockerContainerList(d.Containers, "action_docker.containers")
	if err != nil {
		return err
	}
	d.Containers = normalized
	return nil
}

func restoreLegacyAffected(ctx context.Context, state *LegacyDockerFlowState, stopped bool, pastVerb, actionLabel, verb string, logf func(string, ...any), fn func(context.Context, string) error) error {
	popped := state.pop(stopped)
	if len(popped) == 0 {
		logf("no containers were %s by this flow; nothing to %s", pastVerb, actionLabel)
		return nil
	}
	return applyRefs(ctx, reversed(popped), verb, logf, fn)
}

func (h *dockerHandler) Execute(ctx context.Context, ev EdgeEvent, hook *v1.Hook) error {
	d := hook.GetActionDocker()
	if d == nil {
		return nil
	}
	if d.Action == v1.Hook_Docker_ACTION_UNKNOWN {
		return errors.New("docker hook action is required")
	}

	client, targets, logf := h.prepare(ctx, ev, true, d.GetContainers())

	switch d.Action {
	case v1.Hook_Docker_ACTION_STOP:
		stopped, err := h.stopContainers(ctx, client, targets, d.StopTimeoutSeconds, logf)
		if err != nil {
			return err
		}
		ev.LegacyDockerState.record(true, stopped)
		return nil
	case v1.Hook_Docker_ACTION_START:
		if d.OnlyRestoreAffected {
			return restoreLegacyAffected(ctx, ev.LegacyDockerState, true, "stopped", "START", "start", logf, client.StartContainer)
		}
		return applyRefs(ctx, targets, "start", logf, client.StartContainer)
	case v1.Hook_Docker_ACTION_PAUSE:
		paused, err := h.pauseContainers(ctx, client, targets, logf)
		if err != nil {
			return err
		}
		ev.LegacyDockerState.record(false, paused)
		return nil
	case v1.Hook_Docker_ACTION_UNPAUSE:
		if d.OnlyRestoreAffected {
			return restoreLegacyAffected(ctx, ev.LegacyDockerState, false, "paused", "UNPAUSE", "unpause", logf, client.UnpauseContainer)
		}
		return unpausePausedTargets(ctx, &h.dockerClientHolder, client, targets, logf)
	default:
		return fmt.Errorf("unsupported docker hook action %v", d.Action)
	}
}

type dockerLifecycleState struct {
	Affected []string
}

// dockerLifecycleHandler handles paired Hook.ActionDockerLifecycle hooks with type-safe per-scope state.
type dockerLifecycleHandler struct {
	dockerClientHolder
}

// NewDockerLifecycleHandler creates a paired Docker lifecycle hook handler using the given client.
func NewDockerLifecycleHandler(client *docker.Client) StatefulHandler[dockerLifecycleState] {
	return &dockerLifecycleHandler{dockerClientHolder: dockerClientHolder{client: client}}
}

func (h *dockerLifecycleHandler) Name() string             { return "docker_lifecycle" }
func (h *dockerLifecycleHandler) ActionType() reflect.Type { return reflect.TypeOf(&v1.Hook_ActionDockerLifecycle{}) }
func (h *dockerLifecycleHandler) Descriptor() *v1.HookTypeDescriptor {
	return spec.DescriptorForAction("actionDockerLifecycle")
}

var _ Validator = (*dockerLifecycleHandler)(nil)

func (h *dockerLifecycleHandler) Validate(hook *v1.Hook) error {
	d := hook.GetActionDockerLifecycle()
	if d == nil || d.Mode == v1.Hook_DockerLifecycle_MODE_UNSPECIFIED {
		return errors.New("action_docker_lifecycle.mode is required")
	}
	if d.StopTimeoutSeconds < 0 {
		return errors.New("action_docker_lifecycle.stop_timeout_seconds must be >= 0")
	}
	normalized, err := normalizeDockerContainerList(d.Containers, "action_docker_lifecycle.containers")
	if err != nil {
		return err
	}
	d.Containers = normalized
	return nil
}

func (h *dockerLifecycleHandler) Enter(ctx context.Context, ev EdgeEvent, hook *v1.Hook) (dockerLifecycleState, error) {
	d := hook.GetActionDockerLifecycle()
	if d == nil {
		return dockerLifecycleState{}, nil
	}
	client, targets, logf := h.prepare(ctx, ev, true, d.GetContainers())

	var (
		affected []string
		err      error
	)
	switch d.Mode {
	case v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART:
		affected, err = h.stopContainers(ctx, client, targets, d.StopTimeoutSeconds, logf)
	case v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE:
		affected, err = h.pauseContainers(ctx, client, targets, logf)
	case v1.Hook_DockerLifecycle_MODE_START_AND_STOP:
		affected, err = h.startStoppedContainers(ctx, client, targets, d.StopTimeoutSeconds, logf)
	default:
		return dockerLifecycleState{}, fmt.Errorf("unsupported docker lifecycle mode %v", d.Mode)
	}
	if err != nil {
		return dockerLifecycleState{}, err
	}
	return dockerLifecycleState{Affected: affected}, nil
}

func (h *dockerLifecycleHandler) Exit(ctx context.Context, ev EdgeEvent, hook *v1.Hook, st dockerLifecycleState) error {
	d := hook.GetActionDockerLifecycle()
	if d == nil {
		return nil
	}
	client, _, logf := h.prepare(ctx, ev, false, nil)

	var toRestore []string
	if d.OnlyRestoreAffected {
		if len(st.Affected) == 0 {
			logf("no containers were affected by this scope; nothing to restore")
			return nil
		}
		toRestore = reversed(st.Affected)
	} else {
		toRestore = reversed(resolveDockerTargets(d.GetContainers(), ev.Vars.Plan))
	}

	switch d.Mode {
	case v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART:
		return applyRefs(ctx, toRestore, "start", logf, client.StartContainer)
	case v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE:
		if d.OnlyRestoreAffected {
			return applyRefs(ctx, toRestore, "unpause", logf, client.UnpauseContainer)
		}
		return unpausePausedTargets(ctx, &h.dockerClientHolder, client, toRestore, logf)
	case v1.Hook_DockerLifecycle_MODE_START_AND_STOP:
		return h.stopTargetsBestEffort(ctx, client, toRestore, d.StopTimeoutSeconds, logf)
	default:
		return fmt.Errorf("unsupported docker lifecycle mode %v", d.Mode)
	}
}

// RegisterDockerHandlers registers both legacy action_docker and paired action_docker_lifecycle
// handlers sharing client on r.
func RegisterDockerHandlers(r *HandlerRegistry, client *docker.Client) {
	r.RegisterHandler(NewDockerHandler(client))
	RegisterStateful(r, NewDockerLifecycleHandler(client))
}

func init() {
	RegisterDockerHandlers(DefaultRegistry(), nil)
}
