package hook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/types"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"go.uber.org/zap"
)

type hookTestRunner struct {
	tasks.TaskRunner
}

func (hookTestRunner) Logger(ctx context.Context) *zap.Logger {
	return zap.NewNop()
}

// TestApplyHookErrorPolicy tests that applyHookErrorPolicy is defined for all values of Hook_OnError.
func TestApplyHookErrorPolicy(t *testing.T) {
	values := v1.Hook_OnError(0).Descriptor().Values()
	for i := 0; i < values.Len(); i++ {
		applyHookErrorPolicy(v1.Hook_OnError(values.Get(i).Number()), errors.New("an error"))
	}
}

func TestTasksTriggeredByEvent_CommandEscapesWhileNotificationRaw(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX sh integration test on windows")
	}

	tmpDir := t.TempDir()
	marker := filepath.Join(tmpDir, "injected")
	outFile := filepath.Join(tmpDir, "hook-output.txt")
	rawErr := fmt.Sprintf("open /data/$(touch %s); `id` & 'quote': permission denied", marker)

	var healthchecksBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		healthchecksBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &v1.Config{
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{
				Id: "repo1",
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_ERROR},
						Action: &v1.Hook_ActionCommand{
							ActionCommand: &v1.Hook_Command{
								Command: fmt.Sprintf("echo {{ .ShellEscape .Error }} > %s", outFile),
							},
						},
					},
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_ERROR},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL,
							},
						},
					},
				},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "plan1",
				Repo: "repo1",
			},
		},
	}

	vars := tasks.HookVars{
		Task:    `backup for plan "plan1"`,
		Repo:    cfg.Repos[0],
		Plan:    cfg.Plans[0],
		CurTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Error:   rawErr,
	}

	hookTasks, err := TasksTriggeredByEvent(cfg, "repo1", "plan1", &v1.Operation{Id: 1, FlowId: 1}, []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_ERROR}, vars)
	if err != nil {
		t.Fatalf("TasksTriggeredByEvent() error: %v", err)
	}
	if len(hookTasks) != 2 {
		t.Fatalf("expected 2 hook tasks, got %d", len(hookTasks))
	}

	runner := hookTestRunner{}
	for _, task := range hookTasks {
		var logBuf bytes.Buffer
		ctx := logging.ContextWithWriter(context.Background(), &logBuf)
		if err := task.Run(ctx, tasks.ScheduledTask{Task: task, Op: &v1.Operation{}}, runner); err != nil {
			t.Fatalf("hook task %q failed: %v\nlog:\n%s", task.Name(), err, logBuf.String())
		}
	}

	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("shell injection executed through TasksTriggeredByEvent! marker %q exists", marker)
	}

	gotOut, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read command hook output file: %v", err)
	}
	if strings.TrimSuffix(string(gotOut), "\n") != rawErr {
		t.Errorf("command hook output = %q, want %q", strings.TrimSuffix(string(gotOut), "\n"), rawErr)
	}

	if !strings.Contains(healthchecksBody, "Error: "+rawErr) {
		t.Errorf("healthchecks notification did not receive raw error:\ngot:  %q\nwant substring: %q", healthchecksBody, "Error: "+rawErr)
	}
}

func TestTasksTriggeredByEvent_DefaultsEmptyPlanIDAndAvoidsDuplicates(t *testing.T) {
	cfg := &v1.Config{
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{
				Id: "repo1",
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_ANY_ERROR,
							v1.Hook_CONDITION_SNAPSHOT_ERROR,
							v1.Hook_CONDITION_SNAPSHOT_END,
						},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: "https://example.invalid/repo",
							},
						},
					},
				},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "plan1",
				Repo: "repo1",
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_ANY_ERROR,
							v1.Hook_CONDITION_SNAPSHOT_END,
						},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: "https://example.invalid/plan",
							},
						},
					},
				},
			},
		},
	}

	// Empty planID (e.g. index_snapshots) defaults hook task PlanID to PlanForSystemTasks.
	hookTasks, err := TasksTriggeredByEvent(cfg, "repo1", "", nil, []v1.Hook_Condition{v1.Hook_CONDITION_ANY_ERROR}, tasks.HookVars{})
	if err != nil {
		t.Fatalf("TasksTriggeredByEvent(empty plan) error: %v", err)
	}
	if len(hookTasks) != 1 {
		t.Fatalf("expected 1 repo hook task, got %d", len(hookTasks))
	}
	if hookTasks[0].PlanID() != tasks.PlanForSystemTasks {
		t.Errorf("PlanID() = %q, want %q", hookTasks[0].PlanID(), tasks.PlanForSystemTasks)
	}

	// When both repo and plan hooks subscribe to multiple conditions, each hook runs once
	// and matches the highest-priority condition in events.
	events := []v1.Hook_Condition{
		v1.Hook_CONDITION_SNAPSHOT_ERROR,
		v1.Hook_CONDITION_ANY_ERROR,
		v1.Hook_CONDITION_SNAPSHOT_END,
	}
	hookTasks, err = TasksTriggeredByEvent(cfg, "repo1", "plan1", &v1.Operation{Id: 1, FlowId: 1}, events, tasks.HookVars{})
	if err != nil {
		t.Fatalf("TasksTriggeredByEvent(repo+plan) error: %v", err)
	}
	if len(hookTasks) != 2 {
		t.Fatalf("expected 2 hook tasks (1 repo + 1 plan), got %d", len(hookTasks))
	}
	st0, err := hookTasks[0].Next(time.Now(), nil)
	if err != nil {
		t.Fatalf("repo hook Next() error: %v", err)
	}
	if got := st0.Op.GetOperationRunHook().GetCondition(); got != v1.Hook_CONDITION_SNAPSHOT_ERROR {
		t.Errorf("repo hook condition = %v, want CONDITION_SNAPSHOT_ERROR", got)
	}
	st1, err := hookTasks[1].Next(time.Now(), nil)
	if err != nil {
		t.Fatalf("plan hook Next() error: %v", err)
	}
	if got := st1.Op.GetOperationRunHook().GetCondition(); got != v1.Hook_CONDITION_ANY_ERROR {
		t.Errorf("plan hook condition = %v, want CONDITION_ANY_ERROR", got)
	}
}

func TestCloneVarsWithEvent(t *testing.T) {
	if got := cloneVarsWithEvent(nil, v1.Hook_CONDITION_SNAPSHOT_END); got != nil {
		t.Fatalf("cloneVarsWithEvent(nil) = %v, want nil", got)
	}

	var nilPtr *tasks.HookVars
	if got := cloneVarsWithEvent(nilPtr, v1.Hook_CONDITION_SNAPSHOT_END); got != nilPtr {
		t.Fatalf("cloneVarsWithEvent((*HookVars)(nil)) = %v, want nil pointer", got)
	}

	orig := tasks.HookVars{
		Task:  "backup",
		Event: v1.Hook_CONDITION_UNKNOWN,
	}
	clonedPtr := cloneVarsWithEvent(&orig, v1.Hook_CONDITION_SNAPSHOT_ERROR).(*tasks.HookVars)
	if clonedPtr == &orig {
		t.Fatal("expected pointer clone to allocate a new HookVars")
	}
	if clonedPtr.Event != v1.Hook_CONDITION_SNAPSHOT_ERROR {
		t.Fatalf("clonedPtr.Event = %v, want CONDITION_SNAPSHOT_ERROR", clonedPtr.Event)
	}
	if orig.Event != v1.Hook_CONDITION_UNKNOWN {
		t.Fatalf("caller HookVars.Event mutated to %v", orig.Event)
	}

	type customStruct struct {
		Event v1.Hook_Condition
		Msg   string
	}
	custom := customStruct{Msg: "hi"}
	clonedCustom := cloneVarsWithEvent(&custom, v1.Hook_CONDITION_CHECK_ERROR).(*customStruct)
	if clonedCustom.Event != v1.Hook_CONDITION_CHECK_ERROR || clonedCustom.Msg != "hi" {
		t.Fatalf("unexpected custom struct clone: %+v", clonedCustom)
	}
	if custom.Event != v1.Hook_CONDITION_UNKNOWN {
		t.Fatalf("caller custom struct Event mutated to %v", custom.Event)
	}

	if got := cloneVarsWithEvent("raw-string", v1.Hook_CONDITION_ANY_ERROR); got != "raw-string" {
		t.Fatalf("cloneVarsWithEvent(string) = %v, want raw-string", got)
	}
	if rv, ok := cloneVarsWithEvent(orig, v1.Hook_CONDITION_SNAPSHOT_END).(reflect.Value); ok {
		t.Fatalf("cloneVarsWithEvent leaked reflect.Value: %v", rv)
	}
}

func TestTasksTriggeredByEvent_NilAndPointerVarsDoNotPanic(t *testing.T) {
	var seenBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seenBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &v1.Config{
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{
				Id: "repo1",
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{
								WebhookUrl: srv.URL,
								Template:   "event={{ .Event }}",
							},
						},
					},
				},
			},
		},
	}

	vars := tasks.HookVars{Task: "backup", Event: v1.Hook_CONDITION_UNKNOWN}
	hookTasks, err := TasksTriggeredByEvent(cfg, "repo1", "", nil, []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END}, &vars)
	if err != nil {
		t.Fatalf("TasksTriggeredByEvent(&vars) error: %v", err)
	}
	runner := hookTestRunner{}
	ctx := logging.ContextWithWriter(context.Background(), io.Discard)
	if err := hookTasks[0].Run(ctx, tasks.ScheduledTask{Task: hookTasks[0], Op: &v1.Operation{}}, runner); err != nil {
		t.Fatalf("Run(&vars) error: %v", err)
	}
	if vars.Event != v1.Hook_CONDITION_UNKNOWN {
		t.Fatalf("caller vars.Event mutated: got %v", vars.Event)
	}
	if want := "event=" + v1.Hook_CONDITION_SNAPSHOT_END.String(); seenBody != want {
		t.Fatalf("rendered body = %q, want %q", seenBody, want)
	}

	// Nil vars should not panic when running a static template.
	cfg.Repos[0].Hooks[0].Action.(*v1.Hook_ActionHealthchecks).ActionHealthchecks.Template = "static"
	hookTasks, err = TasksTriggeredByEvent(cfg, "repo1", "", nil, []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_END}, nil)
	if err != nil {
		t.Fatalf("TasksTriggeredByEvent(nil) error: %v", err)
	}
	if err := hookTasks[0].Run(ctx, tasks.ScheduledTask{Task: hookTasks[0], Op: &v1.Operation{}}, runner); err != nil {
		t.Fatalf("Run(nil) error: %v", err)
	}
	if seenBody != "static" {
		t.Fatalf("seenBody = %q, want static", seenBody)
	}
}

type funcHookHandler struct {
	name       string
	actionType reflect.Type
	fn         func(ctx context.Context, hook *v1.Hook, vars interface{}, logger *zap.Logger, event v1.Hook_Condition) error
}

func (f *funcHookHandler) Name() string             { return f.name }
func (f *funcHookHandler) ActionType() reflect.Type { return f.actionType }
func (f *funcHookHandler) Execute(ctx context.Context, hook *v1.Hook, vars interface{}, logger *zap.Logger, event v1.Hook_Condition) error {
	return f.fn(ctx, hook, vars, logger, event)
}

func TestRunHookTaskOnErrorWithCancelledContext(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		onError     v1.Hook_OnError
		wantHalting bool
		wantFatal   bool
		wantCancel  bool
	}{
		{
			name:        "ON_ERROR_IGNORE returns non-halting context error",
			onError:     v1.Hook_ON_ERROR_IGNORE,
			wantHalting: false,
		},
		{
			name:        "ON_ERROR_FATAL wraps as HookErrorFatal",
			onError:     v1.Hook_ON_ERROR_FATAL,
			wantHalting: true,
			wantFatal:   true,
		},
		{
			name:        "ON_ERROR_CANCEL wraps as HookErrorRequestCancel",
			onError:     v1.Hook_ON_ERROR_CANCEL,
			wantHalting: true,
			wantCancel:  true,
		},
		{
			name:        "ON_ERROR_RETRY_1MINUTE downgrades to HookErrorRequestCancel",
			onError:     v1.Hook_ON_ERROR_RETRY_1MINUTE,
			wantHalting: true,
			wantCancel:  true,
		},
		{
			name:        "ON_ERROR_RETRY_10MINUTES downgrades to HookErrorRequestCancel",
			onError:     v1.Hook_ON_ERROR_RETRY_10MINUTES,
			wantHalting: true,
			wantCancel:  true,
		},
		{
			name:        "ON_ERROR_RETRY_EXPONENTIAL_BACKOFF downgrades to HookErrorRequestCancel",
			onError:     v1.Hook_ON_ERROR_RETRY_EXPONENTIAL_BACKOFF,
			wantHalting: true,
			wantCancel:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reg := types.DefaultRegistry().Clone()
			reg.RegisterHandler(&funcHookHandler{
				name:       "fake-cmd",
				actionType: reflect.TypeOf(&v1.Hook_ActionCommand{}),
				fn: func(ctx context.Context, _ *v1.Hook, _ interface{}, _ *zap.Logger, _ v1.Hook_Condition) error {
					return ctx.Err()
				},
			})

			cfg := &v1.Config{
				Instance: "test-instance",
				Repos: []*v1.Repo{
					{
						Id: "repo1",
						Hooks: []*v1.Hook{
							{
								Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
								OnError:    tc.onError,
								Action: &v1.Hook_ActionCommand{
									ActionCommand: &v1.Hook_Command{Command: "noop"},
								},
							},
						},
					},
				},
			}

			hookTasks, err := TasksTriggeredByEventWithRegistry(
				reg, cfg, "repo1", "plan1",
				&v1.Operation{Id: 1, FlowId: 1},
				[]v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_START},
				tasks.HookVars{},
			)
			if err != nil || len(hookTasks) != 1 {
				t.Fatalf("TasksTriggeredByEventWithRegistry = (%d tasks, %v), want 1 task", len(hookTasks), err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			runErr := hookTasks[0].Run(ctx, tasks.ScheduledTask{Task: hookTasks[0], Op: &v1.Operation{}}, hookTestRunner{})
			if !errors.Is(runErr, context.Canceled) {
				t.Fatalf("Run error = %v, want wrapping context.Canceled", runErr)
			}
			if got := IsHaltingError(runErr); got != tc.wantHalting {
				t.Fatalf("IsHaltingError(%v) = %v, want %v", runErr, got, tc.wantHalting)
			}

			var retryErr *HookErrorRetry
			if errors.As(runErr, &retryErr) {
				t.Fatalf("cancelled hook must never return HookErrorRetry, got %v", runErr)
			}

			var fatalErr *HookErrorFatal
			if got := errors.As(runErr, &fatalErr); got != tc.wantFatal {
				t.Fatalf("errors.As(HookErrorFatal) = %v, want %v (err=%v)", got, tc.wantFatal, runErr)
			}

			var cancelErr *HookErrorRequestCancel
			if got := errors.As(runErr, &cancelErr); got != tc.wantCancel {
				t.Fatalf("errors.As(HookErrorRequestCancel) = %v, want %v (err=%v)", got, tc.wantCancel, runErr)
			}
		})
	}
}

func TestHookErrorHelpersAndPolicy(t *testing.T) {
	sentinel := errors.New("boom")
	fatal, cancel, retry := &HookErrorFatal{Err: sentinel}, &HookErrorRequestCancel{Err: sentinel}, &HookErrorRetry{Err: sentinel}
	if !errors.Is(retry, sentinel) || applyHookErrorPolicy(v1.Hook_ON_ERROR_CANCEL, fatal) != fatal || applyHookErrorPolicy(v1.Hook_ON_ERROR_FATAL, cancel) != cancel || applyHookErrorPolicy(v1.Hook_ON_ERROR_FATAL, retry) != retry {
		t.Fatal("unexpected HookErrorRetry unwrap or halting error policy behavior")
	}
	var retryErr *HookErrorRetry
	if !errors.As(applyHookErrorPolicy(v1.Hook_ON_ERROR_RETRY_EXPONENTIAL_BACKOFF, sentinel), &retryErr) ||
		retryErr.Backoff(0) != 10*time.Second || retryErr.Backoff(1) != 10*time.Second || retryErr.Backoff(31) != time.Hour || retryErr.Backoff(100) != time.Hour {
		t.Fatal("unexpected exponential backoff behavior")
	}
}

type rollbackRecordingHandler struct {
	funcHookHandler
	gotPlanID string
	gotFlowID int64
	err       error
}

func (r *rollbackRecordingHandler) RollbackFlow(_ context.Context, planID string, flowID int64) error {
	r.gotPlanID, r.gotFlowID = planID, flowID
	return r.err
}

func TestRollbackFlow(t *testing.T) {
	reg := types.DefaultRegistry().Clone()
	rec := &rollbackRecordingHandler{funcHookHandler: funcHookHandler{name: "fake-rollback", actionType: reflect.TypeOf(&v1.Hook_ActionDocker{})}}
	reg.RegisterHandler(rec)
	if err := RollbackFlow(context.Background(), reg, "plan-a", 77); err != nil || rec.gotPlanID != "plan-a" || rec.gotFlowID != 77 {
		t.Fatalf("RollbackFlow err=%v got=(%q,%d)", err, rec.gotPlanID, rec.gotFlowID)
	}
	rec.err = errors.New("restore failed")
	if err := RollbackFlow(context.Background(), reg, "plan-a", 77); !errors.Is(err, rec.err) {
		t.Fatalf("RollbackFlow err=%v, want %v", err, rec.err)
	}
}
