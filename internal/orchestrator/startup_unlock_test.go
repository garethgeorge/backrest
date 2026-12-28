package orchestrator

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/internal/testutil"
	"github.com/garethgeorge/backrest/pkg/restic"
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

func TestStartupIncompleteOpSchedulesUnlockTask(t *testing.T) {
	t.Parallel()

	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("failed to find or install restic binary: %v", err)
	}

	repoDir := t.TempDir()
	flags := []string{"--no-cache", "--insecure-no-password"}
	r := restic.NewRepo(resticBin, repoDir, restic.WithFlags(flags...))
	if err := r.Init(context.Background()); err != nil {
		t.Fatalf("r.Init: %v", err)
	}
	rcfg, err := r.Config(context.Background())
	if err != nil {
		t.Fatalf("r.Config: %v", err)
	}
	repoGUID := cryptoutil.TruncateID(rcfg.Id, cryptoutil.DefaultIDBits)

	cfg := &v1.Config{
		Version:  migrations.CurrentVersion,
		Instance: "test-instance",
		Repos: []*v1.Repo{
			{Id: "repo1", Guid: repoGUID, Uri: repoDir, Flags: flags},
		},
	}
	cfgMgr := &config.ConfigManager{Store: &config.MemoryStore{Config: cfg}}
	opLog, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatalf("NewOpLog: %v", err)
	}
	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewLogStore: %v", err)
	}
	t.Cleanup(func() { _ = ls.Close() })

	// Seed an in-progress op so startup marks it failed and queues an unlock task.
	incompleteOp := &v1.Operation{
		InstanceId:      cfg.Instance,
		RepoId:          "repo1",
		RepoGuid:        repoGUID,
		PlanId:          "plan1",
		Status:          v1.OperationStatus_STATUS_INPROGRESS,
		UnixTimeStartMs: time.Now().Add(-time.Minute).UnixMilli(),
		Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
	}
	if err := opLog.Add(incompleteOp); err != nil {
		t.Fatalf("opLog.Add: %v", err)
	}

	orch, err := NewOrchestrator(resticBin, cfgMgr, opLog, ls)
	if err != nil {
		t.Fatalf("NewOrchestrator: %v", err)
	}

	gotIncomplete, err := opLog.Get(incompleteOp.Id)
	if err != nil {
		t.Fatalf("opLog.Get(incomplete): %v", err)
	}
	if gotIncomplete.Status != v1.OperationStatus_STATUS_ERROR {
		t.Fatalf("expected incomplete op marked STATUS_ERROR, got %v", gotIncomplete.Status)
	}

	var unlockOpID int64
	if err := opLog.Query(oplog.Query{}.SetRepoGUID(repoGUID), func(op *v1.Operation) error {
		if op.GetOperationUnlock() != nil {
			if op.Status != v1.OperationStatus_STATUS_PENDING {
				t.Fatalf("expected startup unlock op to be STATUS_PENDING before Run, got %v", op.Status)
			}
			unlockOpID = op.Id
		}
		return nil
	}); err != nil {
		t.Fatalf("opLog.Query: %v", err)
	}
	if unlockOpID == 0 {
		t.Fatal("expected startup to schedule a pending OperationUnlock")
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		orch.Run(ctx)
	}()
	defer func() {
		cancel()
		wg.Wait()
	}()

	testutil.Try(t, context.Background(), func() error {
		op, err := opLog.Get(unlockOpID)
		if err != nil {
			return err
		}
		if op.Status != v1.OperationStatus_STATUS_SUCCESS {
			return fmt.Errorf("unlock op status = %v, want STATUS_SUCCESS (msg=%q)", op.Status, op.DisplayMessage)
		}
		if op.GetOperationUnlock().GetOutputLogref() != "" {
			return fmt.Errorf("expected empty OutputLogref when unlock emits no output, got %q", op.GetOperationUnlock().GetOutputLogref())
		}
		return nil
	})
}
