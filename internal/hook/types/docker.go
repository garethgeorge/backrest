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
	"github.com/garethgeorge/backrest/internal/docker"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/hashicorp/go-multierror"
	"go.uber.org/zap"
)

type dockerLifecycleHandler struct {
	clientMu sync.Mutex
	client   *docker.Client
	isSelf   func(docker.ContainerInspect) bool
}

func (h *dockerLifecycleHandler) getClient() *docker.Client {
	h.clientMu.Lock()
	defer h.clientMu.Unlock()
	if h.client == nil {
		h.client = docker.NewClientFromEnv()
	}
	return h.client
}

func (h *dockerLifecycleHandler) checkSelf(insp docker.ContainerInspect) bool {
	if h.isSelf != nil {
		return h.isSelf(insp)
	}
	return docker.IsSelfContainer(insp)
}

func (h *dockerLifecycleHandler) prepare(ctx context.Context, ev EdgeEvent) (*docker.Client, func(string, ...any)) {
	planID := ev.Vars.Plan.GetId()
	if planID == "" {
		planID = "_unknown_"
	}
	return h.getClient(), newDockerLogf(ctx, planID)
}

func newDockerLogf(ctx context.Context, planID string) func(string, ...any) {
	taskLogger := logging.LoggerFromContext(ctx)
	logWriter := logging.WriterFromContext(ctx)
	return func(format string, args ...any) {
		msg := fmt.Sprintf("[docker-hook] "+format, args...)
		if taskLogger != nil {
			taskLogger.Info(msg, zap.String("plan", planID))
			return
		}
		if logWriter != nil {
			_, _ = fmt.Fprintln(logWriter, msg)
		}
		zap.L().Info(msg, zap.String("plan", planID))
	}
}

func appendUnique(out []string, seen map[string]struct{}, name string) []string {
	if _, dup := seen[name]; dup {
		return out
	}
	seen[name] = struct{}{}
	return append(out, name)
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
		if name := docker.NormalizeContainerName(entry); name != "" {
			out = appendUnique(out, seen, name)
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
	return positiveOrDefault(seconds, 10)
}

func perContainerRollbackTimeout(stopTimeoutSeconds int) time.Duration {
	return max(time.Duration(stopTimeoutSeconds)*time.Second+15*time.Second, 30*time.Second)
}

func reversed(in []string) []string {
	out := slices.Clone(in)
	slices.Reverse(out)
	return out
}

type containerOp struct {
	label    string
	skipSelf bool
	eligible func(*docker.ContainerInspect) (bool, string)
	exec     func(context.Context, *docker.Client, string, int) error
}

var (
	opStop = containerOp{
		label:    "STOP",
		skipSelf: true,
		eligible: func(insp *docker.ContainerInspect) (bool, string) {
			if !insp.State.Running || insp.State.Paused {
				return false, fmt.Sprintf("state=%s, running=%v, paused=%v", insp.State.Status, insp.State.Running, insp.State.Paused)
			}
			return true, ""
		},
		exec: func(c context.Context, cl *docker.Client, ref string, timeout int) error {
			return cl.StopContainer(c, ref, timeout)
		},
	}
	opStart = containerOp{
		label: "START",
		eligible: func(insp *docker.ContainerInspect) (bool, string) {
			if insp.State.Running {
				return false, "already running"
			}
			return true, ""
		},
		exec: func(c context.Context, cl *docker.Client, ref string, _ int) error {
			return cl.StartContainer(c, ref)
		},
	}
	opPause = containerOp{
		label:    "PAUSE",
		skipSelf: true,
		eligible: func(insp *docker.ContainerInspect) (bool, string) {
			if !insp.State.Running || insp.State.Paused {
				return false, fmt.Sprintf("running=%v, paused=%v", insp.State.Running, insp.State.Paused)
			}
			return true, ""
		},
		exec: func(c context.Context, cl *docker.Client, ref string, _ int) error {
			return cl.PauseContainer(c, ref)
		},
	}
	opUnpause = containerOp{
		label: "UNPAUSE",
		eligible: func(insp *docker.ContainerInspect) (bool, string) {
			if !insp.State.Paused {
				return false, "not paused"
			}
			return true, ""
		},
		exec: func(c context.Context, cl *docker.Client, ref string, _ int) error {
			return cl.UnpauseContainer(c, ref)
		},
	}
)

type dockerModeSpec struct {
	enter containerOp
	exit  containerOp
}

// dockerLifecycleModes pairs each mode's enter transition with its inverse exit
// transition; Enter reuses mode.exit to roll back partial batches.
var dockerLifecycleModes = map[v1.Hook_DockerLifecycle_Mode]dockerModeSpec{
	v1.Hook_DockerLifecycle_MODE_STOP_AND_RESTART:  {enter: opStop, exit: opStart},
	v1.Hook_DockerLifecycle_MODE_PAUSE_AND_UNPAUSE: {enter: opPause, exit: opUnpause},
	v1.Hook_DockerLifecycle_MODE_START_AND_STOP:    {enter: opStart, exit: opStop},
}

// executeTargets inspects each target, skips missing/self/ineligible containers,
// and invokes op.exec. When rollbackOp is non-nil (Enter), the first error aborts
// and rolls back previously affected containers in reverse order. When rollbackOp
// is nil (Exit), errors are accumulated and execution continues best-effort.
func (h *dockerLifecycleHandler) executeTargets(
	ctx context.Context,
	client *docker.Client,
	targets []string,
	op containerOp,
	timeout int,
	logf func(string, ...any),
	rollbackOp *containerOp,
) ([]string, error) {
	if len(targets) == 0 {
		logf("no target containers configured for %s", op.label)
		return nil, nil
	}

	var (
		affected []string
		multiErr error
	)
	rollback := func(primaryErr error) error {
		baseCtx := ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		undoTimeout := perContainerRollbackTimeout(timeout)
		errOut := primaryErr
		for i := len(affected) - 1; i >= 0; i-- {
			logf("rolling back %s for container %q", op.label, affected[i])
			rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(baseCtx), undoTimeout)
			if err := rollbackOp.exec(rbCtx, client, affected[i], timeout); err != nil {
				logf("warning: rollback %s for container %q failed: %v", op.label, affected[i], err)
				errOut = multierror.Append(errOut, fmt.Errorf("rollback %s container %q: %w", op.label, affected[i], err))
			}
			rbCancel()
		}
		return errOut
	}

	for _, target := range targets {
		insp, err := client.InspectContainer(ctx, target)
		if err != nil {
			if errors.Is(err, docker.ErrContainerNotFound) {
				logf("skipping %s for %q: container not found", op.label, target)
				continue
			}
			wrapped := fmt.Errorf("inspect container %q before %s: %w", target, op.label, err)
			if rollbackOp != nil {
				return nil, rollback(wrapped)
			}
			multiErr = multierror.Append(multiErr, wrapped)
			continue
		}
		if op.skipSelf && h.checkSelf(*insp) {
			logf("warning: skipping %s for %q: refusing to %s Backrest's own container", op.label, target, strings.ToLower(op.label))
			continue
		}
		if ok, reason := op.eligible(insp); !ok {
			logf("skipping %s for %q: %s", op.label, target, reason)
			continue
		}
		ref := containerRef(insp)
		logf("%s container %q", op.label, target)
		if err := op.exec(ctx, client, ref, timeout); err != nil {
			wrapped := fmt.Errorf("%s container %q: %w", strings.ToLower(op.label), target, err)
			if rollbackOp != nil {
				return nil, rollback(wrapped)
			}
			multiErr = multierror.Append(multiErr, wrapped)
			continue
		}
		affected = append(affected, ref)
	}
	return affected, multiErr
}

func resolveDockerMode(hook *v1.Hook) (*v1.Hook_DockerLifecycle, dockerModeSpec, bool, error) {
	d := hook.GetActionDockerLifecycle()
	if d == nil {
		return nil, dockerModeSpec{}, false, nil
	}
	mode, ok := dockerLifecycleModes[d.Mode]
	if !ok {
		return nil, dockerModeSpec{}, false, fmt.Errorf("unsupported docker lifecycle mode %v", d.Mode)
	}
	return d, mode, true, nil
}

// NewDockerLifecycleHandler creates a Docker lifecycle hook handler using the given client.
func NewDockerLifecycleHandler(client *docker.Client) Handler {
	return &dockerLifecycleHandler{client: client}
}

func (h *dockerLifecycleHandler) Bind(hook *v1.Hook, _ []*v1.Hook_ScopeTrigger) BoundHook {
	var affected []string
	return BoundHook{
		Name: h.Name(),
		Binding: &bracketBinding{
			onEnter: func(opCtx context.Context, ev EdgeEvent) error {
				var err error
				affected, err = h.enter(opCtx, ev, hook)
				return err
			},
			onExit: func(opCtx context.Context, ev EdgeEvent) error {
				return h.exit(opCtx, ev, hook, affected)
			},
		},
	}
}

func (h *dockerLifecycleHandler) Name() string             { return "docker_lifecycle" }
func (h *dockerLifecycleHandler) ActionType() reflect.Type { return reflect.TypeOf(&v1.Hook_ActionDockerLifecycle{}) }

func (h *dockerLifecycleHandler) enter(ctx context.Context, ev EdgeEvent, hook *v1.Hook) ([]string, error) {
	d, mode, ok, err := resolveDockerMode(hook)
	if err != nil || !ok {
		return nil, err
	}
	client, logf := h.prepare(ctx, ev)
	targets := resolveDockerTargets(d.GetContainers(), ev.Vars.Plan)
	return h.executeTargets(ctx, client, targets, mode.enter, effectiveStopTimeout(d.StopTimeoutSeconds), logf, &mode.exit)
}

func (h *dockerLifecycleHandler) exit(ctx context.Context, ev EdgeEvent, hook *v1.Hook, affected []string) error {
	d, mode, ok, err := resolveDockerMode(hook)
	if err != nil || !ok {
		return err
	}
	client, logf := h.prepare(ctx, ev)

	var toRestore []string
	if d.OnlyRestoreAffected {
		if len(affected) == 0 {
			logf("no containers were affected by this scope; nothing to restore")
			return nil
		}
		toRestore = reversed(affected)
	} else {
		toRestore = reversed(resolveDockerTargets(d.GetContainers(), ev.Vars.Plan))
	}

	_, err = h.executeTargets(ctx, client, toRestore, mode.exit, effectiveStopTimeout(d.StopTimeoutSeconds), logf, nil)
	return err
}

func init() {
	DefaultRegistry().Register(NewDockerLifecycleHandler(nil))
}
