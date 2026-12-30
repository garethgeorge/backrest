package repo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/ioutil"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/garethgeorge/backrest/test/helpers"
	test "github.com/garethgeorge/backrest/test/helpers"
	"golang.org/x/sync/errgroup"
)

var configForTest = &v1.Config{
	Instance: "test",
}

func TestBackup(t *testing.T) {
	t.Parallel()

	testData := test.CreateTestData(t)

	tcs := []struct {
		name        string
		repo        *v1.Repo
		plan        *v1.Plan
		excludeGoos []string
	}{
		{
			name: "backup",
			repo: &v1.Repo{
				Id:       "test",
				Uri:      t.TempDir(),
				Password: "test",
			},
			plan: &v1.Plan{
				Id:    "test",
				Repo:  "test",
				Paths: []string{testData},
			},
		},
		{
			name: "backup with ionice",
			repo: &v1.Repo{
				Id:       "test",
				Uri:      t.TempDir(),
				Password: "test",
				CommandPrefix: &v1.CommandPrefix{
					IoNice:  v1.CommandPrefix_IO_BEST_EFFORT_LOW,
					CpuNice: v1.CommandPrefix_CPU_LOW,
				},
			},
			plan: &v1.Plan{
				Id:    "test",
				Repo:  "test",
				Paths: []string{testData},
			},
			excludeGoos: []string{"windows", "darwin"},
		},
	}

	for _, tc := range tcs {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if slices.Contains(tc.excludeGoos, runtime.GOOS) {
				t.Skipf("skipping test on %s", runtime.GOOS)
			}

			orchestrator := initRepoHelper(t, configForTest, tc.repo)

			summary, err := orchestrator.Backup(context.Background(), tc.plan, tc.plan.Paths, false, nil)
			if err != nil {
				t.Fatalf("backup error: %v", err)
			}

			if summary.SnapshotId == "" {
				t.Fatal("expected snapshot id")
			}

			if summary.FilesNew != 100 {
				t.Fatalf("expected 100 new files, got %d", summary.FilesNew)
			}
		})
	}
}

func TestRestore(t *testing.T) {
	t.Parallel()

	// Use a filepath that exercises a few of the glob characters to test escaping.
	// On Windows, '*' and '?' are forbidden in filenames, so the messy name only
	// contains the brackets — '[' and ']' are legal in NTFS and are the chars
	// the Windows path of escapeGlob has to handle without backslash escape.
	messyFilePathToTestGlobs := "test*?[].txt"
	if runtime.GOOS == "windows" {
		messyFilePathToTestGlobs = "test[brackets].txt"
	}

	testFile := path.Join(t.TempDir(), messyFilePathToTestGlobs)
	if err := ioutil.WriteFile(testFile, []byte("lorum ipsum"), 0644); err != nil {
		t.Fatalf("failed to create test file: %v", err)
	}

	r := &v1.Repo{
		Id:       "test",
		Uri:      t.TempDir(),
		Password: "test",
		Flags:    []string{"--no-cache"},
	}

	plan := &v1.Plan{
		Id:    "test",
		Repo:  "test",
		Paths: []string{testFile},
	}

	orchestrator := initRepoHelper(t, configForTest, r)

	// Create a backup of the single file
	summary, err := orchestrator.Backup(context.Background(), plan, plan.Paths, false, nil)
	if err != nil {
		t.Fatalf("backup error: %v", err)
	}
	if summary.SnapshotId == "" {
		t.Fatal("expected snapshot id")
	}
	if summary.FilesNew != 1 {
		t.Fatalf("expected 1 new file, got %d", summary.FilesNew)
	}

	// Restore the file
	restoreDir := t.TempDir()
	snapshotPath := strings.ReplaceAll(testFile, ":", "") // remove the colon from the windows path e.g. C:\test.txt -> C\test.txt
	restoreSummary, err := orchestrator.Restore(context.Background(), summary.SnapshotId, snapshotPath, restoreDir, nil)
	if err != nil {
		t.Fatalf("restore error: %v", err)
	}
	t.Logf("restore summary: %+v", restoreSummary)

	if restoreSummary.FilesRestored != 1 {
		t.Errorf("expected 1 new file, got %d", restoreSummary.FilesRestored)
	}
	if restoreSummary.TotalFiles != 1 {
		t.Errorf("expected 1 total file, got %d", restoreSummary.TotalFiles)
	}

	// Check the restored file
	restoredFile := path.Join(restoreDir, messyFilePathToTestGlobs)
	if _, err := os.Stat(restoredFile); err != nil {
		t.Fatalf("failed to stat restored file: %v", err)
	}
	restoredData, err := os.ReadFile(restoredFile)
	if err != nil {
		t.Fatalf("failed to read restored file: %v", err)
	}
	if string(restoredData) != "lorum ipsum" {
		t.Fatalf("expected 'test', got '%s'", restoredData)
	}
}

func TestSnapshotParenting(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	testData := test.CreateTestData(t)

	// create a new repo with cache disabled for testing
	r := &v1.Repo{
		Id:       "test",
		Uri:      repo,
		Password: "test",
		Flags:    []string{"--no-cache"},
	}

	plans := []*v1.Plan{
		{
			Id:    "test",
			Repo:  "test",
			Paths: []string{testData},
		},
		{
			Id:    "test2",
			Repo:  "test",
			Paths: []string{testData},
		},
	}

	orchestrator := initRepoHelper(t, configForTest, r)

	var eg errgroup.Group
	for _, plan := range plans {
		eg.Go(func() error {
			for i := 0; i < 2; i++ {
				summary, err := orchestrator.Backup(context.Background(), plan, plan.Paths, false, nil)
				if err != nil {
					return fmt.Errorf("failed to backup plan %s: %v", plan.Id, err)
				}

				if summary.SnapshotId == "" {
					return errors.New("expected snapshot id")
				}

				if summary.TotalFilesProcessed != 100 {
					t.Logf("summary is: %+v", summary)
					return fmt.Errorf("expected 100 done files, got %d", summary.TotalFilesProcessed)
				}
			}
			return nil
		})
	}

	if err := eg.Wait(); err != nil {
		t.Fatal(err)
	}

	for _, plan := range plans {
		t.Run("verify_"+plan.Id, func(t *testing.T) {
			t.Parallel()
			snapshots, err := orchestrator.SnapshotsForPlan(context.Background(), plan)
			if err != nil {
				t.Errorf("failed to get snapshots for plan %s: %v", plan.Id, err)
				return
			}

			if len(snapshots) != 2 {
				t.Errorf("expected 4 snapshots, got %d", len(snapshots))
			}

			for i := 1; i < len(snapshots); i++ {
				prev := snapshots[i-1]
				curr := snapshots[i]

				if prev.UnixTimeMs() >= curr.UnixTimeMs() {
					t.Errorf("snapshots are out of order")
				}

				if prev.Id != curr.Parent {
					t.Errorf("expected snapshot %s to have parent %s, got %s", curr.Id, prev.Id, curr.Parent)
				}

				if !slices.Contains(curr.Tags, TagForPlan(plan.Id)) {
					t.Errorf("expected snapshot %s to have tag %s", curr.Id, TagForPlan(plan.Id))
				}
			}
		})
	}

	t.Run("verify_snapshot_count", func(t *testing.T) {
		t.Parallel()
		snapshots, err := orchestrator.Snapshots(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(snapshots) != 4 {
			t.Errorf("expected 4 snapshots, got %d", len(snapshots))
		}
	})
}

func TestEnvVarPropagation(t *testing.T) {
	repo := t.TempDir()

	// create a new repo with cache disabled for testing
	r := &v1.Repo{
		Id:    "test",
		Uri:   repo,
		Flags: []string{"--no-cache"},
		Env:   []string{"RESTIC_PASSWORD=${MY_FOO}"},
	}

	_, err := NewRepoOrchestrator(configForTest, r, helpers.ResticBinary(t))
	if err == nil || !strings.Contains(err.Error(), "MY_FOO") {
		t.Fatalf("expected error about unset MY_FOO, got: %v", err)
	}

	// set the env var
	os.Setenv("MY_FOO", "bar")
	defer os.Unsetenv("MY_FOO")
	orchestrator, err := NewRepoOrchestrator(configForTest, r, helpers.ResticBinary(t))
	if err != nil {
		t.Fatalf("failed to create repo orchestrator: %v", err)
	}

	err = orchestrator.Init(context.Background(), nil)
	if err != nil {
		t.Fatalf("backup error: %v", err)
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()

	tcs := []struct {
		name string
		repo *v1.Repo
	}{
		{
			name: "check structure",
			repo: &v1.Repo{
				Id:       "test",
				Uri:      t.TempDir(),
				Password: "test",
				CheckPolicy: &v1.CheckPolicy{
					Mode: nil,
				},
			},
		},
		{
			name: "read data percent",
			repo: &v1.Repo{
				Id:       "test",
				Uri:      t.TempDir(),
				Password: "test",
				CheckPolicy: &v1.CheckPolicy{
					Mode: &v1.CheckPolicy_ReadDataSubsetPercent{
						ReadDataSubsetPercent: 50,
					},
				},
			},
		},
	}

	for _, tc := range tcs {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			orchestrator := initRepoHelper(t, configForTest, tc.repo)
			buf := bytes.NewBuffer(nil)

			err := orchestrator.Init(context.Background(), nil)
			if err != nil {
				t.Fatalf("init error: %v", err)
			}

			err = orchestrator.Check(context.Background(), buf)
			if err != nil {
				t.Errorf("check error: %v", err)
			}
			t.Logf("check output: %s", buf.String())
		})
	}
}

func initRepoHelper(t *testing.T, config *v1.Config, repo *v1.Repo) *RepoOrchestrator {
	orchestrator, err := NewRepoOrchestrator(config, repo, helpers.ResticBinary(t))
	if err != nil {
		t.Fatalf("failed to create repo orchestrator: %v", err)
	}

	initBuf := bytes.NewBuffer(nil)
	err = orchestrator.Init(context.Background(), initBuf)
	if err != nil {
		t.Fatalf("init error: %v", err)
	}
	if initBuf.Len() != 0 {
		t.Fatalf("expected empty non-JSON Init() output for clean restic init, got: %q", initBuf.String())
	}

	return orchestrator
}

// TestConfigPasswordPrecedence verifies that a password set in the Backrest
// repo config takes precedence over RESTIC_PASSWORD (and related env vars) set
// in the process environment. This is a regression test for
// https://github.com/garethgeorge/backrest/issues/1139.
func TestConfigPasswordPrecedence(t *testing.T) {
	// Cannot use t.Parallel() because t.Setenv is used.

	repoDir := t.TempDir()
	configPassword := "config-password"
	wrongEnvPassword := "env-password-should-be-ignored"

	repo := &v1.Repo{
		Id:       "test",
		Uri:      repoDir,
		Password: configPassword,
		Flags:    []string{"--no-cache"},
	}

	// Initialize the repo using the config password.
	orchestrator := initRepoHelper(t, configForTest, repo)

	// Now set RESTIC_PASSWORD in the environment to a *different* value.
	// NewRepoOrchestrator should still use the config password, not this one.
	t.Setenv("RESTIC_PASSWORD", wrongEnvPassword)
	t.Setenv("RESTIC_PASSWORD_FILE", "")
	t.Setenv("RESTIC_PASSWORD_COMMAND", "")

	// Re-create the orchestrator so it picks up the current environment.
	orchestrator2, err := NewRepoOrchestrator(configForTest, repo, helpers.ResticBinary(t))
	if err != nil {
		t.Fatalf("failed to create repo orchestrator: %v", err)
	}

	// Listing snapshots exercises the repo unlock path and will fail with
	// "wrong password" if the env var is incorrectly taking precedence.
	if _, err := orchestrator2.Snapshots(context.Background()); err != nil {
		t.Fatalf("Snapshots() failed — config password did not take precedence over RESTIC_PASSWORD env var: %v", err)
	}

	_ = orchestrator // suppress unused warning
}

func TestRestoreAmbiguity(t *testing.T) {
	t.Parallel()
	repoDir := t.TempDir()
	sourceDir := t.TempDir()

	targetDir := filepath.Join(sourceDir, "target")
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := ioutil.WriteFile(filepath.Join(targetDir, "target.txt"), []byte("content1"), 0644); err != nil {
		t.Fatal(err)
	}

	nestedTargetDir := filepath.Join(sourceDir, "nested", "target")
	if err := os.MkdirAll(nestedTargetDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := ioutil.WriteFile(filepath.Join(nestedTargetDir, "target.txt"), []byte("content2"), 0644); err != nil {
		t.Fatal(err)
	}

	r := &v1.Repo{
		Id:       "test-restore-ambiguity",
		Uri:      repoDir,
		Password: "test",
		Flags:    []string{"--no-cache"},
	}

	plan := &v1.Plan{
		Id:    "test-plan",
		Repo:  "test-restore-ambiguity",
		Paths: []string{sourceDir},
	}

	orchestrator := initRepoHelper(t, configForTest, r)

	summary, err := orchestrator.Backup(context.Background(), plan, plan.Paths, false, nil)
	if err != nil {
		t.Fatalf("backup error: %v", err)
	}

	// Restore "target"
	restoreDir := t.TempDir()

	// We pass the full path as it appears in the snapshot.
	// On Windows, absolute paths like C:\Users are stored as /C/Users.
	restorePath := sourceDir
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(restorePath)
		if vol != "" {
			restorePath = "/" + strings.TrimSuffix(vol, ":") + filepath.ToSlash(restorePath[len(vol):])
		} else {
			restorePath = filepath.ToSlash(restorePath)
		}
	}
	restorePath = path.Join(restorePath, "target")

	restoreSummary, err := orchestrator.Restore(context.Background(), summary.SnapshotId, restorePath, restoreDir, nil)
	if err != nil {
		t.Fatalf("restore error: %v", err)
	}

	t.Logf("Restore summary: %+v", restoreSummary)

	// Since we restored with a subtree root, the files are relative to that root.
	nestedFile := filepath.Join(restoreDir, "nested", "target", "target.txt")
	if _, err := os.Stat(nestedFile); err == nil {
		t.Errorf("FAIL: Found unexpected file from nested duplicate folder: %s", nestedFile)
	} else if !os.IsNotExist(err) {
		t.Errorf("Error checking for nested file: %v", err)
	}

	// Verify the correct one exists
	expectedFile := filepath.Join(restoreDir, "target", "target.txt")
	if _, err := os.Stat(expectedFile); err != nil {
		t.Errorf("FAIL: Expected main file missing: %s", expectedFile)
	}
}

func TestForgetKeepAllAndInvalidPolicies(t *testing.T) {
	t.Parallel()

	repoDir := t.TempDir()
	testData := test.CreateTestData(t)

	r := &v1.Repo{
		Id:       "test-forget-keepall",
		Uri:      repoDir,
		Password: "test",
		Flags:    []string{"--no-cache"},
	}

	plan := &v1.Plan{
		Id:    "test-plan",
		Repo:  r.Id,
		Paths: []string{testData},
	}

	orchestrator := initRepoHelper(t, configForTest, r)

	for i := 0; i < 2; i++ {
		if _, err := orchestrator.Backup(context.Background(), plan, plan.Paths, false, nil); err != nil {
			t.Fatalf("backup %d error: %v", i, err)
		}
	}

	// KeepAll must be a clean no-op: return no removed snapshots, no error, and preserve all snapshots.
	keepAll := &v1.RetentionPolicy{
		Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true},
	}
	forgotten, err := orchestrator.Forget(context.Background(), keepAll)
	if err != nil {
		t.Fatalf("Forget(PolicyKeepAll) unexpected error: %v", err)
	}
	if len(forgotten) != 0 {
		t.Fatalf("Forget(PolicyKeepAll) removed %d snapshots, want 0", len(forgotten))
	}

	snapshots, err := orchestrator.Snapshots(context.Background())
	if err != nil {
		t.Fatalf("Snapshots() error: %v", err)
	}
	if len(snapshots) != 2 {
		t.Fatalf("expected 2 snapshots preserved, got %d", len(snapshots))
	}

	// Also prove PolicyKeepAll never invokes the restic binary at all.
	noBinaryOrch, err := NewRepoOrchestrator(configForTest, r, "/nonexistent/restic")
	if err != nil {
		t.Fatalf("NewRepoOrchestrator() error: %v", err)
	}
	forgotten, err = noBinaryOrch.Forget(context.Background(), keepAll)
	if err != nil {
		t.Fatalf("noBinaryOrch.Forget(PolicyKeepAll) unexpected error: %v", err)
	}
	if len(forgotten) != 0 {
		t.Fatalf("noBinaryOrch.Forget(PolicyKeepAll) removed %d snapshots, want 0", len(forgotten))
	}

	// Nil and empty retention policies must return explicit errors without panicking or invoking restic.
	if _, err := noBinaryOrch.Forget(context.Background(), nil); err == nil {
		t.Fatal("expected error for nil retention policy, got nil")
	}
	if _, err := noBinaryOrch.Forget(context.Background(), &v1.RetentionPolicy{}); err == nil {
		t.Fatal("expected error for empty retention policy, got nil")
	}
}

func TestValidateRepoPassword(t *testing.T) {
	// Cannot use t.Parallel() because subtests use t.Setenv.

	tests := []struct {
		name        string
		repo        *v1.Repo
		processEnv  map[string]string
		wantErr     bool
		wantMissing bool
	}{
		{
			name:    "nil repo",
			repo:    nil,
			wantErr: true,
		},
		{
			name:        "no password anywhere",
			repo:        &v1.Repo{Id: "r", Uri: "/tmp/r"},
			wantErr:     true,
			wantMissing: true,
		},
		{
			name:    "inline repo password",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Password: "secret"},
			wantErr: false,
		},
		{
			name:       "RESTIC_PASSWORD in process env",
			repo:       &v1.Repo{Id: "r", Uri: "/tmp/r"},
			processEnv: map[string]string{"RESTIC_PASSWORD": "from-container"},
			wantErr:    false,
		},
		{
			name:       "RESTIC_PASSWORD_FILE in process env",
			repo:       &v1.Repo{Id: "r", Uri: "/tmp/r"},
			processEnv: map[string]string{"RESTIC_PASSWORD_FILE": "/run/secrets/pw"},
			wantErr:    false,
		},
		{
			name:       "RESTIC_PASSWORD_COMMAND in process env",
			repo:       &v1.Repo{Id: "r", Uri: "/tmp/r"},
			processEnv: map[string]string{"RESTIC_PASSWORD_COMMAND": "echo secret"},
			wantErr:    false,
		},
		{
			name:    "RESTIC_PASSWORD in repo env",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Env: []string{"RESTIC_PASSWORD=secret"}},
			wantErr: false,
		},
		{
			name:    "RESTIC_PASSWORD_FILE in repo env",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Env: []string{"RESTIC_PASSWORD_FILE=/tmp/pw"}},
			wantErr: false,
		},
		{
			name:    "RESTIC_PASSWORD_COMMAND in repo env",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Env: []string{"RESTIC_PASSWORD_COMMAND=cat /tmp/pw"}},
			wantErr: false,
		},
		{
			name:       "RESTIC_PASSWORD expanded from custom process env var",
			repo:       &v1.Repo{Id: "r", Uri: "/tmp/r", Env: []string{"RESTIC_PASSWORD=${MY_PW}"}},
			processEnv: map[string]string{"MY_PW": "secret"},
			wantErr:    false,
		},
		{
			name:    "RESTIC_PASSWORD expanded from unset process env var fails",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Env: []string{"RESTIC_PASSWORD=${UNSET_PW}"}},
			wantErr: true,
		},
		{
			name:        "empty RESTIC_PASSWORD in repo env overrides process env",
			repo:        &v1.Repo{Id: "r", Uri: "/tmp/r", Env: []string{"RESTIC_PASSWORD="}},
			processEnv:  map[string]string{"RESTIC_PASSWORD": "from-container"},
			wantErr:     true,
			wantMissing: true,
		},
		{
			name:       "empty RESTIC_PASSWORD in repo env still permits process RESTIC_PASSWORD_FILE",
			repo:       &v1.Repo{Id: "r", Uri: "/tmp/r", Env: []string{"RESTIC_PASSWORD="}},
			processEnv: map[string]string{"RESTIC_PASSWORD_FILE": "/run/secrets/pw"},
			wantErr:    false,
		},
		{
			name:    "--insecure-no-password flag",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Flags: []string{"--insecure-no-password"}},
			wantErr: false,
		},
		{
			name:    "--password-file= flag",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Flags: []string{"--password-file=/tmp/pw"}},
			wantErr: false,
		},
		{
			name:    "--password-file space flag",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Flags: []string{"--password-file /tmp/pw"}},
			wantErr: false,
		},
		{
			name:    "--password-file split items",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Flags: []string{"--password-file", "/tmp/pw"}},
			wantErr: false,
		},
		{
			name:    "-p flag",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Flags: []string{"-p /tmp/pw"}},
			wantErr: false,
		},
		{
			name:    "--password-command= flag",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Flags: []string{`--password-command="echo secret"`}},
			wantErr: false,
		},
		{
			name:       "--password-file with expanded env var",
			repo:       &v1.Repo{Id: "r", Uri: "/tmp/r", Flags: []string{"--password-file=${PW_FILE}"}},
			processEnv: map[string]string{"PW_FILE": "/tmp/pw"},
			wantErr:    false,
		},
		{
			name:        "--password-file= with empty value fails",
			repo:        &v1.Repo{Id: "r", Uri: "/tmp/r", Flags: []string{"--password-file="}},
			wantErr:     true,
			wantMissing: true,
		},
		{
			name:        "--password-file with missing arg fails",
			repo:        &v1.Repo{Id: "r", Uri: "/tmp/r", Flags: []string{"--password-file"}},
			wantErr:     true,
			wantMissing: true,
		},
		{
			name:    "malformed flag quote returns parse error",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Flags: []string{`--flag "unclosed`}},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range passwordEnvVars {
				t.Setenv(k, "")
			}
			for k, v := range tc.processEnv {
				t.Setenv(k, v)
			}

			err := ValidateRepoPassword(tc.repo)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateRepoPassword() error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantMissing && !errors.Is(err, ErrMissingRepoPassword) {
				t.Fatalf("expected ErrMissingRepoPassword, got %v", err)
			}
		})
	}
}

func TestUnlockReturnsErrorOnInaccessibleRepo(t *testing.T) {
	t.Parallel()

	r := &v1.Repo{
		Id:         "missing",
		Uri:        filepath.Join(t.TempDir(), "does-not-exist"),
		Password:   "test",
		AutoUnlock: true,
		Flags:      []string{"--no-cache"},
	}

	orch, err := NewRepoOrchestrator(configForTest, r, helpers.ResticBinary(t))
	if err != nil {
		t.Fatalf("NewRepoOrchestrator() error: %v", err)
	}

	unlockBuf := bytes.NewBuffer(nil)
	if err := orch.Unlock(context.Background(), unlockBuf); err == nil {
		t.Fatal("expected Unlock() to return error for inaccessible repo, got nil")
	}
	if unlockBuf.Len() == 0 {
		t.Fatal("expected Unlock() error output to be captured")
	}
	if err := orch.UnlockIfAutoEnabled(context.Background()); err == nil {
		t.Fatal("expected UnlockIfAutoEnabled() to return error for inaccessible repo, got nil")
	}
}

func TestPrepareResticFlags_Sftp(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		uri      string
		rawFlags []string
		want     []string
	}{
		{
			name:     "non-sftp uri does not inject sftp.args",
			uri:      "/tmp/local-repo",
			rawFlags: []string{"--no-cache"},
			want:     []string{"--no-cache"},
		},
		{
			name:     "sftp uri without sftp.args injects BatchMode=yes",
			uri:      "sftp:alias:/backups",
			rawFlags: []string{"--no-cache"},
			want:     []string{"--no-cache", "-o", "sftp.args=-oBatchMode=yes"},
		},
		{
			name:     "sftp uri with custom -o sftp.args preserves flags and prepends BatchMode=yes without duplicate",
			uri:      "sftp:storagebox:myDir1/myDir2",
			rawFlags: []string{`-o sftp.args="-F /config/.ssh/config -o UserKnownHostsFile=/config/.ssh/known_hosts"`},
			want:     []string{"-o", "sftp.args=-oBatchMode=yes -F /config/.ssh/config -o UserKnownHostsFile=/config/.ssh/known_hosts"},
		},
		{
			name:     "sftp uri with explicit BatchMode=no does not force BatchMode=yes",
			uri:      "sftp:user@host:/repo",
			rawFlags: []string{`-o sftp.args="-oBatchMode=no -i /path/key"`},
			want:     []string{"-o", "sftp.args=-oBatchMode=no -i /path/key"},
		},
		{
			name:     "sftp uri with sftp.command does not inject conflicting sftp.args",
			uri:      "sftp:user@host:/repo",
			rawFlags: []string{`-o sftp.command="ssh -i /path/key -s sftp"`},
			want:     []string{"-o", "sftp.command=ssh -i /path/key -s sftp"},
		},
		{
			name:     "legacy double-quoted paths with spaces and Windows backslashes convert to single quotes",
			uri:      "sftp:user@host:/repo",
			rawFlags: []string{`--option=sftp.args='-oBatchMode=yes -i "C:\Users\Alice Smith\.ssh\id_ed25519" -oUserKnownHostsFile="C:\Users\Alice Smith\.ssh\known_hosts"'`},
			want:     []string{`--option="sftp.args=-oBatchMode=yes -i 'C:\Users\Alice Smith\.ssh\id_ed25519' '-oUserKnownHostsFile=""C:\Users\Alice Smith\.ssh\known_hosts""'"`},
		},
		{
			name:     "sftp.args second in CSV option list gets BatchMode=yes",
			uri:      "sftp:user@host:/repo",
			rawFlags: []string{`-o cache.dir=/tmp,sftp.args="-i /k"`},
			want:     []string{"-o", "cache.dir=/tmp,sftp.args=-oBatchMode=yes -i /k"},
		},
		{
			name:     "sftp.args first in CSV option list preserves trailing option",
			uri:      "sftp:user@host:/repo",
			rawFlags: []string{`-o sftp.args="-i /k",cache.dir=/tmp`},
			want:     []string{"-o", "sftp.args=-oBatchMode=yes -i /k,cache.dir=/tmp"},
		},
		{
			name:     "CSV option with quoted sftp.args inside outer single quotes unwraps cleanly",
			uri:      "sftp:user@host:/repo",
			rawFlags: []string{`-o 'cache.dir=/tmp,sftp.args="-i /k"'`},
			want:     []string{"-o", "cache.dir=/tmp,sftp.args=-oBatchMode=yes -i /k"},
		},
		{
			name:     "CSV option with Windows spaced path only CSV-quotes sftp.args segment",
			uri:      "sftp:user@host:/repo",
			rawFlags: []string{`--option=cache.dir=/tmp,sftp.args='-i "C:\Users\Alice Smith\.ssh\id_ed25519" -oUserKnownHostsFile="C:\Users\Alice Smith\.ssh\known_hosts"'`},
			want:     []string{`--option=cache.dir=/tmp,"sftp.args=-oBatchMode=yes -i 'C:\Users\Alice Smith\.ssh\id_ed25519' '-oUserKnownHostsFile=""C:\Users\Alice Smith\.ssh\known_hosts""'"`},
		},
		{
			name:     "CSV-quoted sftp.args containing comma stays CSV-quoted after BatchMode injection",
			uri:      "sftp:user@host:/repo",
			rawFlags: []string{`--option='"sftp.args=-oSendEnv=A,B"'`},
			want:     []string{`--option="sftp.args=-oBatchMode=yes -oSendEnv=A,B"`},
		},
		{
			name:     "CSV-quoted unrelated option containing sftp.args= text does not suppress default BatchMode",
			uri:      "sftp:user@host:/repo",
			rawFlags: []string{`--option='"other.opt=a,sftp.args=b"'`},
			want:     []string{`--option="other.opt=a,sftp.args=b"`, "-o", "sftp.args=-oBatchMode=yes"},
		},
		{
			name:     "sftp.command in CSV option suppresses conflicting sftp.args",
			uri:      "sftp:user@host:/repo",
			rawFlags: []string{`-o cache.dir=/tmp,sftp.command="ssh -s sftp"`},
			want:     []string{"-o", "cache.dir=/tmp,sftp.command=ssh -s sftp"},
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := prepareResticFlags(tc.uri, "test-repo", tc.rawFlags)
			if err != nil {
				t.Fatalf("prepareResticFlags() error = %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("prepareResticFlags() = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func findTestSSHDBinary(t *testing.T) string {
	t.Helper()
	if p, err := exec.LookPath("sshd"); err == nil {
		return p
	}
	for _, dir := range []string{"/etc/current-system-sw/bin", "/run/current-system/sw/bin", "/usr/sbin", "/sbin", "/usr/local/sbin"} {
		candidate := filepath.Join(dir, "sshd")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	t.Skip("sshd binary not found; skipping SFTP integration test")
	return ""
}

func TestSftpOnlyRepoEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("OpenSSH daemon integration test requires Unix")
	}
	t.Parallel()

	sshdBin := findTestSSHDBinary(t)
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not found")
	}

	// Place keys/known_hosts in a directory containing spaces to verify quoting end-to-end.
	root := t.TempDir()
	spacedDir := filepath.Join(root, "ssh config dir")
	if err := os.MkdirAll(spacedDir, 0700); err != nil {
		t.Fatal(err)
	}

	hostKey := filepath.Join(root, "host_key")
	clientKey := filepath.Join(spacedDir, "client_key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", hostKey).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen host_key: %v (%s)", err, string(out))
	}
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", clientKey).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen client_key: %v (%s)", err, string(out))
	}
	hostPub, err := os.ReadFile(hostKey + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	clientPub, err := os.ReadFile(clientKey + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	authKeys := filepath.Join(root, "authorized_keys")
	if err := os.WriteFile(authKeys, clientPub, 0600); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprintf("%d", ln.Addr().(*net.TCPAddr).Port)
	ln.Close()

	// ForceCommand internal-sftp enforces SFTP-only access (no interactive SSH shell).
	// KexAlgorithms ecdh-sha2-nistp256 triggers OpenSSH's post-quantum stderr warning.
	sshdCfg := filepath.Join(root, "sshd_config")
	cfgLines := []string{
		"Port " + port,
		"ListenAddress 127.0.0.1",
		"HostKey " + hostKey,
		"PidFile none",
		"PubkeyAuthentication yes",
		"PasswordAuthentication no",
		"KbdInteractiveAuthentication no",
		"UsePAM no",
		"StrictModes no",
		"AuthorizedKeysFile " + authKeys,
		"Subsystem sftp internal-sftp",
		"ForceCommand internal-sftp",
		"KexAlgorithms ecdh-sha2-nistp256",
	}
	if err := os.WriteFile(sshdCfg, []byte(strings.Join(cfgLines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	sshdCmd := exec.Command(sshdBin, "-D", "-e", "-f", sshdCfg)
	var sshdLogs bytes.Buffer
	sshdCmd.Stdout = &sshdLogs
	sshdCmd.Stderr = &sshdLogs
	if err := sshdCmd.Start(); err != nil {
		t.Fatalf("start sshd: %v", err)
	}
	t.Cleanup(func() {
		_ = sshdCmd.Process.Kill()
		_ = sshdCmd.Wait()
	})

	ready := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			ready = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("sshd did not start:\n%s", sshdLogs.String())
	}

	knownHosts := filepath.Join(spacedDir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte(fmt.Sprintf("[127.0.0.1]:%s %s", port, string(hostPub))), 0600); err != nil {
		t.Fatal(err)
	}

	sshUser := os.Getenv("USER")
	if sshUser == "" {
		sshUser = "nobody"
	}
	sshClientCfg := filepath.Join(root, "ssh_config")
	clientCfgBody := fmt.Sprintf("Host storagebox-alias\n    HostName 127.0.0.1\n    User %s\n    Port %s\n    IdentityFile %q\n    UserKnownHostsFile %q\n",
		sshUser, port, clientKey, knownHosts)
	if err := os.WriteFile(sshClientCfg, []byte(clientCfgBody), 0600); err != nil {
		t.Fatal(err)
	}

	t.Run("ssh config alias with -o sftp.args=-F works without shell access", func(t *testing.T) {
		repoDir := filepath.Join(root, "repo-alias")
		if err := os.MkdirAll(repoDir, 0755); err != nil {
			t.Fatal(err)
		}
		r := &v1.Repo{
			Id:       "sftp-alias",
			Uri:      fmt.Sprintf("sftp:storagebox-alias:%s", repoDir),
			Password: "test-password",
			Flags: []string{
				"--no-cache",
				fmt.Sprintf(`-o sftp.args="-F %s"`, sshClientCfg),
			},
		}
		orch, err := NewRepoOrchestrator(configForTest, r, helpers.ResticBinary(t))
		if err != nil {
			t.Fatalf("NewRepoOrchestrator() error = %v", err)
		}
		if err := orch.Init(context.Background(), nil); err != nil {
			t.Fatalf("Init() over SFTP-only sshd failed: %v", err)
		}
		if _, err := orch.Snapshots(context.Background()); err != nil {
			t.Fatalf("Snapshots() over SFTP-only sshd failed: %v", err)
		}
	})

	t.Run("sftp.args with spaces in identity and known_hosts paths works", func(t *testing.T) {
		repoDir := filepath.Join(root, "repo-spaced")
		if err := os.MkdirAll(repoDir, 0755); err != nil {
			t.Fatal(err)
		}
		r := &v1.Repo{
			Id:       "sftp-spaced",
			Uri:      fmt.Sprintf("sftp:%s@127.0.0.1:%s", sshUser, repoDir),
			Password: "test-password",
			Flags: []string{
				"--no-cache",
				fmt.Sprintf(`--option=sftp.args='-oBatchMode=yes -i "%s" -p %s -oUserKnownHostsFile="%s"'`, clientKey, port, knownHosts),
			},
		}
		orch, err := NewRepoOrchestrator(configForTest, r, helpers.ResticBinary(t))
		if err != nil {
			t.Fatalf("NewRepoOrchestrator() error = %v", err)
		}
		if err := orch.Init(context.Background(), nil); err != nil {
			t.Fatalf("Init() with spaced paths failed: %v", err)
		}
		if err := orch.Exists(context.Background()); err != nil {
			t.Fatalf("Exists() with spaced paths failed: %v", err)
		}
	})
}

// TestSnapshotListingTakesNoLock asserts that both snapshot listing paths pass
// --no-lock. Restic is killed outright when the caller's context is cancelled,
// so a listing that takes a lock can leave one behind, blocking forget/prune.
//
// This stands a recording script in for restic rather than reproducing the
// kill, which would be timing dependent.
func TestSnapshotListingTakesNoLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test substitutes a shell script for the restic binary")
	}
	t.Parallel()

	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	resticShim := filepath.Join(dir, "restic")

	// Records the arguments of each invocation, then returns an empty snapshot
	// list so the caller parses it as valid JSON.
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\0' \"$@\" > %q\necho '[]'\n", argsFile)
	if err := os.WriteFile(resticShim, []byte(script), 0o700); err != nil {
		t.Fatalf("write restic shim: %v", err)
	}

	orchestrator, err := NewRepoOrchestrator(configForTest, &v1.Repo{
		Id:       "test",
		Uri:      t.TempDir(),
		Password: "test",
	}, resticShim)
	if err != nil {
		t.Fatalf("failed to create repo orchestrator: %v", err)
	}

	// The subtests share argsFile, so they must run sequentially — do not add
	// t.Parallel() inside t.Run.
	for _, tc := range []struct {
		name string
		call func() error
		// wantTag is the expected --tag value; empty means the listing must
		// carry no tag filter at all.
		wantTag string
	}{
		{
			name: "Snapshots",
			call: func() error {
				_, err := orchestrator.Snapshots(context.Background())
				return err
			},
		},
		{
			name: "SnapshotsForPlan",
			call: func() error {
				_, err := orchestrator.SnapshotsForPlan(context.Background(), &v1.Plan{
					Id: "test", Repo: "test",
				})
				return err
			},
			wantTag: "plan:test,created-by:test",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Remove(argsFile); err != nil && !os.IsNotExist(err) {
				t.Fatalf("remove recorded args: %v", err)
			}
			if err := tc.call(); err != nil {
				t.Fatalf("list snapshots: %v", err)
			}
			recorded, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatalf("read recorded args: %v", err)
			}
			args := strings.Split(strings.TrimSuffix(string(recorded), "\x00"), "\x00")
			if len(args) == 0 || args[0] != "snapshots" {
				t.Fatalf("expected snapshots command, got %q", args)
			}
			for _, flag := range []string{"--json", "--no-lock"} {
				if !slices.Contains(args, flag) {
					t.Errorf("missing %s argument: %q", flag, args)
				}
			}
			tagIndex := slices.Index(args, "--tag")
			if tc.wantTag == "" {
				if tagIndex >= 0 {
					t.Errorf("unexpected tag filter for repository listing: %q", args)
				}
			} else if tagIndex < 0 || tagIndex+1 >= len(args) || args[tagIndex+1] != tc.wantTag {
				t.Errorf("expected tag filter %q: %q", tc.wantTag, args)
			}
		})
	}
}

func TestDumpTakesNoLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test substitutes a shell script for the restic binary")
	}
	t.Parallel()

	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	resticShim := filepath.Join(dir, "restic")

	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\0' \"$@\" > %q\n", argsFile)
	if err := os.WriteFile(resticShim, []byte(script), 0o700); err != nil {
		t.Fatalf("write restic shim: %v", err)
	}

	orchestrator, err := NewRepoOrchestrator(configForTest, &v1.Repo{
		Id:       "test",
		Uri:      t.TempDir(),
		Password: "test",
	}, resticShim)
	if err != nil {
		t.Fatalf("failed to create repo orchestrator: %v", err)
	}

	var buf bytes.Buffer
	if err := orchestrator.Dump(context.Background(), "snap123", "/file.txt", &buf); err != nil {
		t.Fatalf("dump snapshot: %v", err)
	}
	recorded, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read recorded args: %v", err)
	}
	args := strings.Split(strings.TrimSuffix(string(recorded), "\x00"), "\x00")
	if len(args) == 0 || args[0] != "dump" {
		t.Fatalf("expected dump command, got %q", args)
	}
	if !slices.Contains(args, "--no-lock") {
		t.Errorf("missing --no-lock argument: %q", args)
	}
}

func TestSFTPProbeArgs(t *testing.T) {
	t.Parallel()

	tcs := []struct {
		name     string
		uri      string
		rawFlags []string
		wantArgs []string
		wantOK   bool
	}{
		{
			name:     "sftp url with user and port",
			uri:      "sftp://alice@example.com:2222//backups",
			wantArgs: []string{"-oBatchMode=yes", "-p", "2222", "-l", "alice", "-s", "--", "example.com", "sftp"},
			wantOK:   true,
		},
		{
			name:     "sftp url with ipv6 host and port",
			uri:      "sftp://[2001:db8::1]:2222/backups",
			wantArgs: []string{"-oBatchMode=yes", "-p", "2222", "-s", "--", "2001:db8::1", "sftp"},
			wantOK:   true,
		},
		{
			name: "sftp colon form with --option=sftp.args",
			uri:  "sftp:alice@127.0.0.1:/tmp/repo",
			rawFlags: []string{
				`--option=sftp.args='-oBatchMode=yes -i /tmp/k -p 2222 -oUserKnownHostsFile=/tmp/kh'`,
			},
			wantArgs: []string{"-oBatchMode=yes", "-l", "alice", "-i", "/tmp/k", "-p", "2222", "-oUserKnownHostsFile=/tmp/kh", "-s", "--", "127.0.0.1", "sftp"},
			wantOK:   true,
		},
		{
			name:     "username containing at-sign",
			uri:      "sftp:alice@corp@bastion:/repo",
			wantArgs: []string{"-oBatchMode=yes", "-l", "alice@corp", "-s", "--", "bastion", "sftp"},
			wantOK:   true,
		},
		{
			name:     "ssh config alias with -o sftp.args=-F",
			uri:      "sftp:sftp-alias:my/dir",
			rawFlags: []string{`-o sftp.args="-F /cfg"`},
			wantArgs: []string{"-oBatchMode=yes", "-F", "/cfg", "-s", "--", "sftp-alias", "sftp"},
			wantOK:   true,
		},
		{
			name:     "CSV option with quoted spaced path inside sftp.args",
			uri:      "sftp:alice@host:/repo",
			rawFlags: []string{`-o cache.dir=/tmp,sftp.args='-i "/path with space/key"'`},
			wantArgs: []string{"-oBatchMode=yes", "-l", "alice", "-i", "/path with space/key", "-s", "--", "host", "sftp"},
			wantOK:   true,
		},
		{
			name:     "custom sftp.command disables ssh probe",
			uri:      "sftp:alice@host:/repo",
			rawFlags: []string{`-o sftp.command="ssh -s sftp"`},
			wantOK:   false,
		},
		{
			name:   "non-sftp uri disables ssh probe",
			uri:    "/tmp/repo",
			wantOK: false,
		},
		{
			name:   "malformed sftp uri without colon",
			uri:    "sftp:nocolon",
			wantOK: false,
		},
		{
			name:   "leading-dash host rejected to prevent option injection",
			uri:    "sftp:-oProxyCommand=bad:/repo",
			wantOK: false,
		},
	}

	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotArgs, gotOK := sftpProbeArgs(tc.uri, "test-repo", tc.rawFlags)
			if gotOK != tc.wantOK {
				t.Fatalf("sftpProbeArgs(%q, %v) ok = %v, want %v (args=%q)", tc.uri, tc.rawFlags, gotOK, tc.wantOK, gotArgs)
			}
			if !slices.Equal(gotArgs, tc.wantArgs) {
				t.Fatalf("sftpProbeArgs(%q, %v) args = %q, want %q", tc.uri, tc.rawFlags, gotArgs, tc.wantArgs)
			}
		})
	}
}

func TestRepoSecretFileExpansion(t *testing.T) {
	dir := t.TempDir()
	pwFile := filepath.Join(dir, "repo-pass")
	if err := os.WriteFile(pwFile, []byte("file-secret-pw\n"), 0600); err != nil {
		t.Fatal(err)
	}
	repoDir := filepath.Join(dir, "repo-data")
	if err := os.MkdirAll(repoDir, 0755); err != nil {
		t.Fatal(err)
	}
	uriFile := filepath.Join(dir, "repo-uri")
	if err := os.WriteFile(uriFile, []byte(repoDir+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Run("ValidateRepoPassword supports file secret in password", func(t *testing.T) {
		for _, k := range passwordEnvVars {
			t.Setenv(k, "")
		}
		if err := ValidateRepoPassword(&v1.Repo{
			Id:       "r",
			Uri:      repoDir,
			Password: "${file:" + pwFile + "}",
		}); err != nil {
			t.Fatalf("ValidateRepoPassword unexpected error: %v", err)
		}
		if err := ValidateRepoPassword(&v1.Repo{
			Id:       "r",
			Uri:      repoDir,
			Password: "${file:" + filepath.Join(dir, "missing") + "}",
		}); err == nil {
			t.Fatal("expected error for missing password secret file")
		}
	})

	t.Run("NewRepoOrchestrator expands file secrets in password and uri", func(t *testing.T) {
		r := &v1.Repo{
			Id:       "r",
			Uri:      "${file:" + uriFile + "}",
			Password: "${file:" + pwFile + "}",
			Flags:    []string{"--no-cache"},
		}
		orch, err := NewRepoOrchestrator(configForTest, r, helpers.ResticBinary(t))
		if err != nil {
			t.Fatalf("NewRepoOrchestrator: %v", err)
		}
		if err := orch.Init(context.Background(), nil); err != nil {
			t.Fatalf("Init: %v", err)
		}
		if err := orch.Exists(context.Background()); err != nil {
			t.Fatalf("Exists: %v", err)
		}
	})

	t.Run("Rustic engine expands file secrets in ValidateRepoPassword and NewRepoOrchestratorWithEngine", func(t *testing.T) {
		for _, k := range rusticPasswordEnvVars {
			t.Setenv(k, "")
		}
		if err := ValidateRepoPassword(&v1.Repo{
			Id:       "rustic-r",
			Engine:   v1.Repo_ENGINE_RUSTIC,
			Uri:      repoDir,
			Password: "${file:" + pwFile + "}",
		}); err != nil {
			t.Fatalf("ValidateRepoPassword(rustic) unexpected error: %v", err)
		}
		if err := ValidateRepoPassword(&v1.Repo{
			Id:       "rustic-r",
			Engine:   v1.Repo_ENGINE_RUSTIC,
			Uri:      repoDir,
			Password: "${file:" + filepath.Join(dir, "missing") + "}",
		}); err == nil {
			t.Fatal("expected error for missing password secret file on rustic repo")
		}

		if _, err := NewRepoOrchestratorWithEngine(configForTest, &v1.Repo{
			Id:       "rustic-r",
			Engine:   v1.Repo_ENGINE_RUSTIC,
			Uri:      "${file:" + uriFile + "}",
			Password: "${file:" + pwFile + "}",
		}, EngineRustic, "/nonexistent/rustic"); err != nil {
			t.Fatalf("NewRepoOrchestratorWithEngine(rustic) with valid file secrets unexpected error: %v", err)
		}

		if _, err := NewRepoOrchestratorWithEngine(configForTest, &v1.Repo{
			Id:       "rustic-r",
			Engine:   v1.Repo_ENGINE_RUSTIC,
			Uri:      "${file:" + filepath.Join(dir, "missing-uri") + "}",
			Password: "pw",
		}, EngineRustic, "/nonexistent/rustic"); err == nil {
			t.Fatal("expected error for missing uri secret file on rustic repo")
		}
	})
}

func TestValidateRepoPasswordSyntax(t *testing.T) {
	for _, k := range passwordEnvVars {
		t.Setenv(k, "")
	}
	for _, k := range rusticPasswordEnvVars {
		t.Setenv(k, "")
	}
	t.Setenv("TEST_EMPTY_PW", "")

	missingFile := filepath.Join(t.TempDir(), "does-not-exist.txt")

	cases := []struct {
		name    string
		repo    *v1.Repo
		wantErr bool
	}{
		{
			name: "allows unmounted file secret in Password",
			repo: &v1.Repo{Id: "r", Uri: "/tmp/r", Password: "${file:" + missingFile + "}"},
		},
		{
			name: "allows unset env secret in Password",
			repo: &v1.Repo{Id: "r", Uri: "/tmp/r", Password: "${UNSET_PW_VAR}"},
		},
		{
			name: "allows unset env secret in RESTIC_PASSWORD env",
			repo: &v1.Repo{Id: "r", Uri: "/tmp/r", Env: []string{"RESTIC_PASSWORD=${UNSET_PW_VAR}"}},
		},
		{
			name: "allows plaintext password when URI has unmounted secret",
			repo: &v1.Repo{Id: "r", Uri: "s3:${UNSET_HOST}/b", Password: "pw"},
		},
		{
			name:    "rejects missing password even when URI has unmounted secret",
			repo:    &v1.Repo{Id: "r", Uri: "s3:${UNSET_HOST}/b"},
			wantErr: true,
		},
		{
			name:    "rejects explicitly empty resolved env var in Password",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Password: "${TEST_EMPTY_PW}"},
			wantErr: true,
		},
		{
			name:    "rejects malformed secret syntax in Password",
			repo:    &v1.Repo{Id: "r", Uri: "/tmp/r", Password: "${bad-var}"},
			wantErr: true,
		},
		{
			name:    "rejects rustic insecure-no-password even with unmounted secret",
			repo:    &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC, Uri: "s3:${UNSET_HOST}/b", Flags: []string{"--insecure-no-password"}},
			wantErr: true,
		},
		{
			name: "allows rustic unmounted secret password",
			repo: &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC, Uri: "s3:${UNSET_HOST}/b", Password: "${file:" + missingFile + "}"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRepoPasswordSyntax(tc.repo)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateRepoPasswordSyntax() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

type closeableTestBuffer struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	closed bool
}

func (b *closeableTestBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return 0, os.ErrClosed
	}
	return b.buf.Write(p)
}

func (b *closeableTestBuffer) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return nil
}

func (b *closeableTestBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestForwardResticLogsFlushesBeforeReturn(t *testing.T) {
	t.Parallel()

	for i := 0; i < 20; i++ {
		buf := &closeableTestBuffer{}
		ctx, flush := forwardResticLogs(logging.ContextWithWriter(context.Background(), buf))
		logger := restic.LoggerFromContext(ctx)
		if logger == nil {
			t.Fatal("expected restic logger in context")
		}
		if _, err := fmt.Fprintln(logger, `{"message_type":"exit_error","code":1,"message":"boom"}`); err != nil {
			t.Fatalf("write to restic logger: %v", err)
		}
		flush()
		if err := buf.Close(); err != nil {
			t.Fatalf("close buffer: %v", err)
		}
		if got := buf.String(); !strings.Contains(got, `"message_type":"exit_error"`) {
			t.Fatalf("iteration %d: expected flushed restic log line before writer close, got %q", i, got)
		}
	}
}

func TestResticRestoreSpec(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, spec, inc string }{
		{"", "snap1", ""}, {"/", "snap1", ""}, {"///", "snap1", ""}, {`\`, "snap1", ""},
		{"/foo/bar", "snap1:/foo", "/bar"}, {"/foo/bar/", "snap1:/foo", "/bar"},
		{"/foo/bar///", "snap1:/foo", "/bar"}, {"/foo/", "snap1:/", "/foo"},
		{`C:\foo\bar\`, "snap1:C:/foo", "/bar"},
	} {
		if gs, gi := resticRestoreSpec("snap1", tc.in); gs != tc.spec || gi != tc.inc {
			t.Fatalf("resticRestoreSpec(%q) = (%q, %q), want (%q, %q)", tc.in, gs, gi, tc.spec, tc.inc)
		}
	}
}
