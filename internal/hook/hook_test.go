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
	"runtime"
	"strings"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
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
								Command: fmt.Sprintf("echo {{ .Error }} > %s", outFile),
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
