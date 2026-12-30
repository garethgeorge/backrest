package types

import (
	"context"
	"errors"
	"fmt"
	"path"
	"reflect"
	"strings"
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

type dockerFlowState struct {
	stopped   []string
	paused    []string
	updatedAt time.Time
}

const dockerFlowStateTTL = 24 * time.Hour

type dockerHandler struct {
	clientMu sync.Mutex
	client   *docker.Client
	isSelf   func(docker.ContainerInspect) bool

	flowMu sync.Mutex
	flows  map[dockerFlowKey]*dockerFlowState
}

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

func (h *dockerHandler) Execute(ctx context.Context, hook *v1.Hook, vars interface{}, logger *zap.Logger, event v1.Hook_Condition) error {
	d := hook.GetActionDocker()
	if d == nil {
		return nil
	}
	if d.Action == v1.Hook_Docker_ACTION_UNKNOWN {
		return errors.New("docker hook action is required")
	}

	plan := extractPlanFromVars(vars)
	planID := plan.GetId()
	if planID == "" {
		planID = "_unknown_"
	}
	key := dockerFlowKey{
		planID: planID,
		flowID: FlowIDFromContext(ctx),
	}

	logWriter := logging.WriterFromContext(ctx)
	logger = hookLogger(logger)
	logf := func(format string, args ...any) {
		msg := fmt.Sprintf("[docker-hook] "+format, args...)
		if logWriter != nil {
			_, _ = fmt.Fprintln(logWriter, msg)
		}
		logger.Info(msg, zap.String("plan", planID), zap.Int64("flow_id", key.flowID))
	}

	client := h.getClient()
	targets, resolveErr := resolveDockerHookTargets(ctx, client, d, plan)
	if resolveErr != nil {
		return resolveErr
	}

	switch d.Action {
	case v1.Hook_Docker_ACTION_STOP:
		return h.executeStop(ctx, client, d, key, targets, logf)
	case v1.Hook_Docker_ACTION_START:
		return h.executeStart(ctx, client, d, key, targets, logf)
	case v1.Hook_Docker_ACTION_PAUSE:
		return h.executePause(ctx, client, key, targets, logf)
	case v1.Hook_Docker_ACTION_UNPAUSE:
		return h.executeUnpause(ctx, client, d, key, targets, logf)
	default:
		return fmt.Errorf("unsupported docker hook action %v", d.Action)
	}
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

// resolveDockerHookTargets returns the normalized, de-duplicated, exclusion-filtered
// container list for a hook execution.
//
// Targeting modes, in precedence order:
//   - all_running: every container running on the host at execution time (opt-in host-wide scope).
//   - explicit containers: the hook's own list.
//   - otherwise: containers configured on the plan.
//
// Exclusions (container-name or compose-project globs) are applied after targets are
// resolved, so excluded containers are never touched and are therefore never recorded in
// flow state; only_restore_affected leaves them untouched.
func resolveDockerHookTargets(ctx context.Context, client *docker.Client, d *v1.Hook_Docker, plan *v1.Plan) ([]string, error) {
	exclude := d.GetExclude()

	// A container listing is needed to enumerate host-wide targets and to learn compose
	// project labels for exclusion matching.
	var host []docker.ContainerSummary
	if d.GetAllRunning() || len(exclude) > 0 {
		summaries, err := client.ListContainers(ctx, true)
		if err != nil {
			return nil, fmt.Errorf("list containers for docker hook: %w", err)
		}
		host = summaries
	}

	projectByName := make(map[string]string, len(host))
	for _, s := range host {
		if name := docker.NormalizeContainerName(containerSummaryName(s)); name != "" {
			projectByName[name] = s.Labels["com.docker.compose.project"]
		}
	}

	var raw []string
	switch {
	case d.GetAllRunning():
		for _, s := range host {
			if name := docker.NormalizeContainerName(containerSummaryName(s)); name != "" && s.State == "running" {
				raw = append(raw, name)
			}
		}
	case len(d.GetContainers()) > 0:
		raw = d.GetContainers()
	default:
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
		if matchesDockerHookExclusion(exclude, name, projectByName[name]) {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out, nil
}

func containerSummaryName(s docker.ContainerSummary) string {
	if len(s.Names) > 0 {
		return s.Names[0]
	}
	return ""
}

// matchesDockerHookExclusion reports whether a container matches any exclusion pattern,
// matching either the container name or its compose project name using path.Match glob
// semantics (e.g. "immich*", "pg", "stack-?"). Empty patterns never match.
func matchesDockerHookExclusion(patterns []string, name, composeProject string) bool {
	for _, raw := range patterns {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if ok, err := path.Match(p, name); err == nil && ok {
			return true
		}
		if composeProject != "" {
			if ok, err := path.Match(p, composeProject); err == nil && ok {
				return true
			}
		}
	}
	return false
}

func (h *dockerHandler) recordBatch(key dockerFlowKey, stopped bool, refs []string) {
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
	if stopped {
		st.stopped = append(st.stopped, refs...)
	} else {
		st.paused = append(st.paused, refs...)
	}
}

func (h *dockerHandler) popBatch(key dockerFlowKey, stopped bool) []string {
	if key.flowID == 0 {
		return nil
	}
	h.flowMu.Lock()
	defer h.flowMu.Unlock()

	st, ok := h.flows[key]
	if !ok {
		return nil
	}
	var out []string
	if stopped {
		out = st.stopped
		st.stopped = nil
	} else {
		out = st.paused
		st.paused = nil
	}
	if len(st.stopped) == 0 && len(st.paused) == 0 {
		delete(h.flows, key)
	}
	return out
}

func (h *dockerHandler) executeStop(
	ctx context.Context,
	client *docker.Client,
	d *v1.Hook_Docker,
	key dockerFlowKey,
	targets []string,
	logf func(string, ...any),
) error {
	if len(targets) == 0 {
		logf("no target containers configured for ACTION_STOP")
		return nil
	}
	timeout := int(d.StopTimeoutSeconds)
	if timeout <= 0 {
		timeout = 10
	}

	var stopped []string
	rollback := func() {
		for i := len(stopped) - 1; i >= 0; i-- {
			logf("rolling back STOP for container %q", stopped[i])
			_ = client.StartContainer(ctx, stopped[i])
		}
	}

	for _, target := range targets {
		insp, err := client.InspectContainer(ctx, target)
		if err != nil {
			if errors.Is(err, docker.ErrContainerNotFound) {
				logf("skipping STOP for %q: container not found", target)
				continue
			}
			rollback()
			return fmt.Errorf("inspect container %q before STOP: %w", target, err)
		}
		if h.checkSelf(*insp) {
			logf("warning: skipping STOP for %q: refusing to stop Backrest's own container", target)
			continue
		}
		if !insp.State.Running {
			logf("skipping STOP for %q: already stopped (state=%s)", target, insp.State.Status)
			continue
		}
		logf("stopping container %q (timeout=%ds)", target, timeout)
		if err := client.StopContainer(ctx, insp.ID, timeout); err != nil {
			rollback()
			return fmt.Errorf("stop container %q: %w", target, err)
		}
		ref := docker.NormalizeContainerName(insp.Name)
		if ref == "" {
			ref = insp.ID
		}
		stopped = append(stopped, ref)
	}

	h.recordBatch(key, true, stopped)
	return nil
}

func (h *dockerHandler) executeStart(
	ctx context.Context,
	client *docker.Client,
	d *v1.Hook_Docker,
	key dockerFlowKey,
	targets []string,
	logf func(string, ...any),
) error {
	var toStart []string
	if d.OnlyRestoreAffected && key.flowID != 0 {
		popped := h.popBatch(key, true)
		if len(popped) == 0 {
			logf("no containers were stopped by this flow; nothing to START")
			return nil
		}
		for i := len(popped) - 1; i >= 0; i-- {
			toStart = append(toStart, popped[i])
		}
	} else {
		toStart = targets
	}

	if len(toStart) == 0 {
		return nil
	}

	var multiErr error
	for _, target := range toStart {
		logf("starting container %q", target)
		if err := client.StartContainer(ctx, target); err != nil {
			multiErr = multierror.Append(multiErr, fmt.Errorf("start container %q: %w", target, err))
		}
	}
	return multiErr
}

func (h *dockerHandler) executePause(
	ctx context.Context,
	client *docker.Client,
	key dockerFlowKey,
	targets []string,
	logf func(string, ...any),
) error {
	if len(targets) == 0 {
		logf("no target containers configured for ACTION_PAUSE")
		return nil
	}

	var paused []string
	rollback := func() {
		for i := len(paused) - 1; i >= 0; i-- {
			logf("rolling back PAUSE for container %q", paused[i])
			_ = client.UnpauseContainer(ctx, paused[i])
		}
	}

	for _, target := range targets {
		insp, err := client.InspectContainer(ctx, target)
		if err != nil {
			if errors.Is(err, docker.ErrContainerNotFound) {
				logf("skipping PAUSE for %q: container not found", target)
				continue
			}
			rollback()
			return fmt.Errorf("inspect container %q before PAUSE: %w", target, err)
		}
		if h.checkSelf(*insp) {
			logf("warning: skipping PAUSE for %q: refusing to pause Backrest's own container", target)
			continue
		}
		if !insp.State.Running || insp.State.Paused {
			logf("skipping PAUSE for %q (running=%v, paused=%v)", target, insp.State.Running, insp.State.Paused)
			continue
		}
		logf("pausing container %q", target)
		if err := client.PauseContainer(ctx, insp.ID); err != nil {
			rollback()
			return fmt.Errorf("pause container %q: %w", target, err)
		}
		ref := docker.NormalizeContainerName(insp.Name)
		if ref == "" {
			ref = insp.ID
		}
		paused = append(paused, ref)
	}

	h.recordBatch(key, false, paused)
	return nil
}

func (h *dockerHandler) executeUnpause(
	ctx context.Context,
	client *docker.Client,
	d *v1.Hook_Docker,
	key dockerFlowKey,
	targets []string,
	logf func(string, ...any),
) error {
	if d.OnlyRestoreAffected && key.flowID != 0 {
		popped := h.popBatch(key, false)
		if len(popped) == 0 {
			logf("no containers were paused by this flow; nothing to UNPAUSE")
			return nil
		}
		var multiErr error
		for i := len(popped) - 1; i >= 0; i-- {
			target := popped[i]
			logf("unpausing container %q", target)
			if err := client.UnpauseContainer(ctx, target); err != nil {
				multiErr = multierror.Append(multiErr, fmt.Errorf("unpause container %q: %w", target, err))
			}
		}
		return multiErr
	}

	var multiErr error
	for _, target := range targets {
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
		logf("unpausing container %q", target)
		if err := client.UnpauseContainer(ctx, insp.ID); err != nil {
			multiErr = multierror.Append(multiErr, fmt.Errorf("unpause container %q: %w", target, err))
		}
	}
	return multiErr
}

func init() {
	DefaultRegistry().RegisterHandler(NewDockerHandler(nil))
}
