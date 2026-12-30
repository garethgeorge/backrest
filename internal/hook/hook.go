package hook

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	cfg "github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

func TasksTriggeredByEvent(config *v1.Config, repoID string, planID string, parentOp *v1.Operation, events []v1.Hook_Condition, vars interface{}) ([]tasks.Task, error) {
	return TasksTriggeredByEventWithRegistry(nil, config, repoID, planID, parentOp, events, vars)
}

func TasksTriggeredByEventWithRegistry(registry *types.HandlerRegistry, config *v1.Config, repoID string, planID string, parentOp *v1.Operation, events []v1.Hook_Condition, vars interface{}) ([]tasks.Task, error) {
	if registry == nil {
		registry = types.DefaultRegistry()
	}

	var taskSet []tasks.Task

	repo := cfg.FindRepo(config, repoID)
	if repo == nil {
		return nil, fmt.Errorf("repo %v not found", repoID)
	}
	plan := cfg.FindPlan(config, planID)

	for idx, hook := range repo.GetHooks() {
		event := firstMatchingCondition(hook, events)
		if event == v1.Hook_CONDITION_UNKNOWN {
			continue
		}

		name := fmt.Sprintf("repo/%v/hook/%v", repo.Id, idx)
		task, err := newOneoffRunHookTask(registry, name, config.Instance, repo, planID, parentOp, time.Now(), hook, event, vars)
		if err != nil {
			return nil, err
		}
		taskSet = append(taskSet, task)
	}

	for idx, hook := range plan.GetHooks() {
		event := firstMatchingCondition(hook, events)
		if event == v1.Hook_CONDITION_UNKNOWN {
			continue
		}

		name := fmt.Sprintf("plan/%v/hook/%v", plan.Id, idx)
		task, err := newOneoffRunHookTask(registry, name, config.Instance, repo, planID, parentOp, time.Now(), hook, event, vars)
		if err != nil {
			return nil, err
		}
		taskSet = append(taskSet, task)
	}

	return taskSet, nil
}

func newOneoffRunHookTask(registry *types.HandlerRegistry, title, instanceID string, repo *v1.Repo, planID string, parentOp *v1.Operation, at time.Time, hook *v1.Hook, event v1.Hook_Condition, vars interface{}) (tasks.Task, error) {
	h, err := registry.GetHandler(hook)
	if err != nil {
		return nil, fmt.Errorf("no handler for hook type %T", hook.Action)
	}

	title = h.Name() + " hook " + title
	if planID == "" {
		planID = tasks.PlanForSystemTasks
	}

	return &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   tasks.TaskTypeHook,
			TaskName:   fmt.Sprintf("run hook %v", title),
			TaskRepo:   repo,
			TaskPlanID: planID,
		},
		FlowID: parentOp.GetFlowId(),
		RunAt:  at,
		ProtoOp: &v1.Operation{
			DisplayMessage: fmt.Sprintf("running %v triggered by %v", title, event.String()),
			Op: &v1.Operation_OperationRunHook{
				OperationRunHook: &v1.OperationRunHook{
					Name:      title,
					Condition: event,
					ParentOp:  parentOp.GetId(),
				},
			},
		},
		Do: func(ctx context.Context, st tasks.ScheduledTask, taskRunner tasks.TaskRunner) error {
			ctx = types.ContextWithFlowID(ctx, st.Op.GetFlowId())
			clonedVars := cloneVarsWithEvent(vars, event)
			if err := h.Execute(ctx, hook, clonedVars, taskRunner.Logger(ctx), event); err != nil {
				err = applyHookErrorPolicy(hook.OnError, err)
				if ctx.Err() != nil {
					var retryErr *HookErrorRetry
					if errors.As(err, &retryErr) {
						return &HookErrorRequestCancel{Err: retryErr.Err}
					}
				}
				return err
			}
			return nil
		},
	}, nil
}

// cloneVarsWithEvent returns a shallow copy of vars with any exported Event field
// set to event, avoiding caller mutation while safely handling nil, pointers, and non-structs.
func cloneVarsWithEvent(vars interface{}, event v1.Hook_Condition) interface{} {
	if vars == nil {
		return nil
	}
	switch v := vars.(type) {
	case tasks.HookVars:
		v.Event = event
		return v
	case *tasks.HookVars:
		if v == nil {
			return v
		}
		cloned := *v
		cloned.Event = event
		return &cloned
	}

	rv := reflect.ValueOf(vars)
	isPtr := rv.Kind() == reflect.Pointer
	if isPtr {
		if rv.IsNil() {
			return vars
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return vars
	}

	clone := reflect.New(rv.Type()).Elem()
	clone.Set(rv)
	if field := clone.FieldByName("Event"); field.IsValid() && field.CanSet() && reflect.TypeOf(event).AssignableTo(field.Type()) {
		field.Set(reflect.ValueOf(event))
	}
	if isPtr {
		ptr := reflect.New(rv.Type())
		ptr.Elem().Set(clone)
		return ptr.Interface()
	}
	return clone.Interface()
}

func firstMatchingCondition(hook *v1.Hook, events []v1.Hook_Condition) v1.Hook_Condition {
	for _, event := range events {
		if slices.Contains(hook.Conditions, event) {
			return event
		}
	}
	return v1.Hook_CONDITION_UNKNOWN
}

func applyHookErrorPolicy(onError v1.Hook_OnError, err error) error {
	if err == nil || IsHaltingError(err) {
		return err
	}

	switch onError {
	case v1.Hook_ON_ERROR_CANCEL:
		return &HookErrorRequestCancel{Err: err}
	case v1.Hook_ON_ERROR_FATAL:
		return &HookErrorFatal{Err: err}
	case v1.Hook_ON_ERROR_RETRY_1MINUTE:
		return &HookErrorRetry{Err: err, Backoff: func(attempt int) time.Duration {
			return 1 * time.Minute
		}}
	case v1.Hook_ON_ERROR_RETRY_10MINUTES:
		return &HookErrorRetry{Err: err, Backoff: func(attempt int) time.Duration {
			return 10 * time.Minute
		}}
	case v1.Hook_ON_ERROR_RETRY_EXPONENTIAL_BACKOFF:
		return &HookErrorRetry{Err: err, Backoff: func(attempt int) time.Duration {
			attempt = min(max(attempt, 1), 10)
			return min(time.Duration(1<<(attempt-1))*10*time.Second, time.Hour)
		}}
	case v1.Hook_ON_ERROR_IGNORE:
		return err
	default:
		panic(fmt.Sprintf("unknown on_error policy %v", onError))
	}
}

// RollbackFlow restores any flow-scoped hook side effects (such as stopped or paused
// Docker containers) recorded for {planID, flowID} in registry (or DefaultRegistry when nil).
func RollbackFlow(ctx context.Context, registry *types.HandlerRegistry, planID string, flowID int64) error {
	if registry == nil {
		registry = types.DefaultRegistry()
	}
	return registry.RollbackFlow(ctx, planID, flowID)
}

// IsHaltingError returns true if the error is a fatal error or a request to cancel the operation
func IsHaltingError(err error) bool {
	var fatalErr *HookErrorFatal
	var cancelErr *HookErrorRequestCancel
	var retryErr *HookErrorRetry
	return errors.As(err, &fatalErr) || errors.As(err, &cancelErr) || errors.As(err, &retryErr)
}
