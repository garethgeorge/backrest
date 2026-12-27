package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestStartupUnlocksReposWithIncompleteOperationsInQueue(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping POSIX fake restic script test on windows")
	}

	dir := t.TempDir()
	callsFile := filepath.Join(dir, "calls")
	fakeRestic := filepath.Join(dir, "restic")
	require.NoError(t, os.WriteFile(fakeRestic, []byte("#!/bin/sh\necho \"$1\" >> \""+callsFile+"\"\necho '[]'\n"), 0o755))

	resticCalls := func() []string {
		calls, err := os.ReadFile(callsFile)
		if !errors.Is(err, os.ErrNotExist) {
			require.NoError(t, err)
		}
		return strings.Fields(string(calls))
	}

	repo := makeTestRepo(t, "repo1")
	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "test-instance",
		Repos:    []*v1.Repo{repo},
		Plans: []*v1.Plan{{
			Id:       "plan1",
			Repo:     repo.Id,
			Paths:    []string{t.TempDir()},
			Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1}},
		}},
	}

	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	require.NoError(t, err)
	started := time.Now().Add(-2 * time.Hour).UnixMilli()
	require.NoError(t, opLog.Add(&v1.Operation{
		InstanceId:      cfg.Instance,
		RepoId:          repo.Id,
		RepoGuid:        repo.Guid,
		PlanId:          "plan1",
		Status:          v1.OperationStatus_STATUS_INPROGRESS,
		UnixTimeStartMs: started,
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}))
	logStore, err := logstore.NewLogStore(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = logStore.Close() })

	orch, err := NewOrchestrator(fakeRestic, &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}, opLog, logStore)
	require.NoError(t, err)
	require.Empty(t, resticCalls(), "startup must not wait for the repo")

	_, err = orch.ScheduleTask(tasks.NewOneoffBackupTask(repo, cfg.Plans[0], time.Now(), false), tasks.TaskPriorityInteractive)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	var wg sync.WaitGroup
	wg.Go(func() { orch.Run(ctx) })
	defer wg.Wait()
	defer cancel()

	testutil.Try(t, ctx, func() error {
		if !slices.Contains(resticCalls(), "backup") {
			return errors.New("backup did not run yet")
		}
		return nil
	})
	require.Equal(t, "unlock", resticCalls()[0], "the repo must be unlocked before its backup starts")
}
