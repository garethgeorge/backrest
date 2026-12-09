package orchestrator

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"google.golang.org/protobuf/proto"
)

func TestTaskRunnerExecuteHooksUsesLiveConfig(t *testing.T) {
	t.Parallel()

	var hitOld, hitNew atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/old/start":
			hitOld.Add(1)
		case "/new/start":
			hitNew.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	guid := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "inst1",
		Repos: []*v1.Repo{
			{
				Id:   "repo1",
				Guid: guid,
				Uri:  t.TempDir(),
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_CHECK_START},
						Action: &v1.Hook_ActionHealthchecks{
							ActionHealthchecks: &v1.Hook_Healthchecks{WebhookUrl: srv.URL + "/old"},
						},
					},
				},
			},
		},
	}
	orch, _, cfgMgr := newTestOrch(t, cfg, "")

	task := tasks.NewOneoffCheckTask(cfg.Repos[0], time.Now())
	runner := newTaskRunnerImpl(orch, task, nil)

	// Update orchestrator config AFTER runner was created.
	newCfg := proto.Clone(cfg).(*v1.Config)
	newCfg.Repos[0].Hooks[0].GetActionHealthchecks().WebhookUrl = srv.URL + "/new"
	newCfg.Modno++
	if err := cfgMgr.Update(newCfg); err != nil {
		t.Fatalf("cfgMgr.Update: %v", err)
	}
	if err := orch.RefreshConfig(); err != nil {
		t.Fatalf("RefreshConfig: %v", err)
	}

	if err := runner.ExecuteHooks(context.Background(), []v1.Hook_Condition{v1.Hook_CONDITION_CHECK_START}, tasks.HookVars{}); err != nil {
		t.Fatalf("ExecuteHooks: %v", err)
	}
	if hitOld.Load() != 0 || hitNew.Load() != 1 {
		t.Fatalf("expected live config hook (/new) to run once and /old 0 times; got old=%d new=%d", hitOld.Load(), hitNew.Load())
	}
}
