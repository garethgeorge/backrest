package repo

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/garethgeorge/backrest/test/helpers"
)

func TestValidateRepoPassword_Rustic(t *testing.T) {
	// Ensure ambient env does not pollute subtests.
	for _, k := range append(append([]string(nil), passwordEnvVars...), rusticPasswordEnvVars...) {
		t.Setenv(k, "")
	}

	cases := []struct {
		name    string
		env     map[string]string
		repo    *v1.Repo
		wantErr bool
	}{
		{
			name: "inline password",
			repo: &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC, Password: "secret"},
		},
		{
			name: "RUSTIC_PASSWORD in repo env",
			repo: &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC, Env: []string{"RUSTIC_PASSWORD=secret"}},
		},
		{
			name: "RUSTIC_PASSWORD_FILE in process env",
			env:  map[string]string{"RUSTIC_PASSWORD_FILE": "/tmp/pw"},
			repo: &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC},
		},
		{
			name: "RUSTIC_KEY_COMMAND in repo env",
			repo: &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC, Env: []string{"RUSTIC_KEY_COMMAND=cat /key"}},
		},
		{
			name: "RUSTIC_USE_PROFILE in repo env",
			repo: &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC, Env: []string{"RUSTIC_USE_PROFILE=/etc/rustic.toml"}},
		},
		{
			name: "flag -p",
			repo: &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC, Flags: []string{"-p /tmp/pw"}},
		},
		{
			name: "flag --key-file",
			repo: &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC, Flags: []string{"--key-file=/tmp/key"}},
		},
		{
			name: "flag -P profile",
			repo: &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC, Flags: []string{"-P", "myprofile"}},
		},
		{
			name:    "rejects empty credentials",
			repo:    &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC},
			wantErr: true,
		},
		{
			name:    "rejects RESTIC_PASSWORD fallback in repo env",
			repo:    &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC, Env: []string{"RESTIC_PASSWORD=secret"}},
			wantErr: true,
		},
		{
			name:    "rejects RESTIC_PASSWORD fallback in process env",
			env:     map[string]string{"RESTIC_PASSWORD": "secret"},
			repo:    &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC},
			wantErr: true,
		},
		{
			name:    "rejects --insecure-no-password",
			repo:    &v1.Repo{Id: "r", Engine: v1.Repo_ENGINE_RUSTIC, Flags: []string{"--insecure-no-password"}},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			err := ValidateRepoPassword(tc.repo)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateRepoPassword() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestRepoOrchestrator_RusticLifecycle(t *testing.T) {
	bin := helpers.RusticBinary(t)
	tmp := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = resolved
	}
	repoDir := filepath.Join(tmp, "repo")
	srcDir := filepath.Join(tmp, "src")
	snapSrcDir := filepath.ToSlash(srcDir)
	if runtime.GOOS == "windows" {
		snapSrcDir = "/" + strings.TrimPrefix(strings.ReplaceAll(snapSrcDir, ":", ""), "/")
	}
	if err := os.MkdirAll(filepath.Join(srcDir, "target"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, "nested", "target"), 0755); err != nil {
		t.Fatal(err)
	}

	specialFile := "test*?[].txt"
	if runtime.GOOS == "windows" {
		specialFile = "test[brackets].txt"
	}
	if err := os.WriteFile(filepath.Join(srcDir, "target", "target.txt"), []byte("primary target\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "nested", "target", "target.txt"), []byte("nested target\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, specialFile), []byte("glob payload\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "skip.log"), []byte("ignored\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &v1.Config{Instance: "test-inst"}
	repoProto := &v1.Repo{
		Id:         "rustic-test",
		Engine:     v1.Repo_ENGINE_RUSTIC,
		Uri:        repoDir,
		Password:   "rustic-pass",
		AutoUnlock: true,
		Flags:      []string{"--no-cache"},
		PrunePolicy: &v1.PrunePolicy{
			MaxUnusedPercent: 10.4, // exercises integer rounding for rustic
		},
		CheckPolicy: &v1.CheckPolicy{
			Mode: &v1.CheckPolicy_ReadDataSubsetPercent{ReadDataSubsetPercent: 25},
		},
	}

	rorch, err := NewRepoOrchestratorWithEngine(cfg, repoProto, EngineRustic, bin)
	if err != nil {
		t.Fatalf("NewRepoOrchestratorWithEngine() error = %v", err)
	}
	if rorch.Engine() != EngineRustic {
		t.Fatalf("Engine() = %q, want %q", rorch.Engine(), EngineRustic)
	}

	ctx := context.Background()
	if err := rorch.Exists(ctx); !errors.Is(err, restic.ErrRepoNotFound) {
		t.Fatalf("Exists() before Init = %v, want ErrRepoNotFound", err)
	}
	if err := rorch.Init(ctx, nil); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	if err := rorch.Exists(ctx); err != nil {
		t.Fatalf("Exists() after Init error = %v", err)
	}
	guid, err := rorch.RepoGUID()
	if err != nil || len(guid) != 64 {
		t.Fatalf("RepoGUID() = (%q, %v), want 64-char hex", guid, err)
	}

	// Unlock should be a safe no-op for rustic.
	if err := rorch.UnlockIfAutoEnabled(ctx); err != nil {
		t.Fatalf("UnlockIfAutoEnabled() error = %v", err)
	}
	var unlockOut bytes.Buffer
	if err := rorch.Unlock(ctx, &unlockOut); err != nil {
		t.Fatalf("Unlock() error = %v", err)
	}
	if !strings.Contains(unlockOut.String(), "lock-free") {
		t.Fatalf("expected rustic Unlock() output to mention lock-free, got %q", unlockOut.String())
	}

	plan := &v1.Plan{
		Id:       "plan1",
		Repo:     repoProto.Id,
		Paths:    []string{srcDir},
		Excludes: []string{"*.log"},
	}

	drySum, err := rorch.Backup(ctx, plan, plan.Paths, true, nil)
	if err != nil {
		t.Fatalf("dry-run Backup() error = %v", err)
	}
	if drySum.SnapshotId != "" {
		t.Fatalf("expected dry-run SnapshotId empty, got %q", drySum.SnapshotId)
	}

	sum1, err := rorch.Backup(ctx, plan, plan.Paths, false, nil)
	if err != nil || sum1.SnapshotId == "" {
		t.Fatalf("Backup() failed: sum=%+v err=%v", sum1, err)
	}

	snaps, err := rorch.SnapshotsForPlan(ctx, plan)
	if err != nil || len(snaps) != 1 || snaps[0].Id != sum1.SnapshotId {
		t.Fatalf("SnapshotsForPlan() failed: err=%v snaps=%+v", err, snaps)
	}

	entries, err := rorch.ListSnapshotFiles(ctx, sum1.SnapshotId, snapSrcDir)
	if err != nil {
		t.Fatalf("ListSnapshotFiles() error = %v", err)
	}
	for _, e := range entries {
		if e.Name == "skip.log" {
			t.Fatalf("excluded skip.log found in snapshot")
		}
	}

	// Dump raw file.
	var dumpBuf bytes.Buffer
	if err := rorch.Dump(ctx, sum1.SnapshotId, path.Join(snapSrcDir, specialFile), &dumpBuf); err != nil {
		t.Fatalf("Dump() error = %v", err)
	}
	if dumpBuf.String() != "glob payload\n" {
		t.Fatalf("Dump() = %q, want %q", dumpBuf.String(), "glob payload\n")
	}

	// Restore ambiguous "target" subdir without picking up "nested/target".
	restoreSubDir := filepath.Join(tmp, "restore-ambig")
	restoreTargetPath := path.Join(snapSrcDir, "target")
	if _, err := rorch.Restore(ctx, sum1.SnapshotId, restoreTargetPath, restoreSubDir, nil); err != nil {
		t.Fatalf("Restore(subdir) error = %v", err)
	}
	gotPrimary, err := os.ReadFile(filepath.Join(restoreSubDir, "target", "target.txt"))
	if err != nil || string(gotPrimary) != "primary target\n" {
		t.Fatalf("restored target.txt mismatch: err=%v got=%q", err, string(gotPrimary))
	}
	if _, err := os.Stat(filepath.Join(restoreSubDir, "nested")); !os.IsNotExist(err) {
		t.Fatalf("unexpected nested directory restored: err=%v", err)
	}

	// Restore special glob filename.
	restoreFileDir := filepath.Join(tmp, "restore-glob")
	if _, err := rorch.Restore(ctx, sum1.SnapshotId, path.Join(snapSrcDir, specialFile), restoreFileDir, nil); err != nil {
		t.Fatalf("Restore(special file) error = %v", err)
	}
	gotSpecial, err := os.ReadFile(filepath.Join(restoreFileDir, specialFile))
	if err != nil || string(gotSpecial) != "glob payload\n" {
		t.Fatalf("restored special file mismatch: err=%v got=%q", err, string(gotSpecial))
	}

	// Add second backup then Forget, Prune, Check, Stats, RunCommand.
	if err := os.WriteFile(filepath.Join(srcDir, "new.txt"), []byte("two\n"), 0644); err != nil {
		t.Fatal(err)
	}
	sum2, err := rorch.Backup(ctx, plan, plan.Paths, false, nil)
	if err != nil {
		t.Fatalf("second Backup() error = %v", err)
	}

	forgot, err := rorch.Forget(
		ctx,
		&v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 1}},
		WithTags(TagForPlan(plan.Id), TagForInstance(cfg.Instance)),
		WithGroupBy(""),
	)
	if err != nil {
		t.Fatalf("Forget() error = %v", err)
	}
	if len(forgot) != 1 || forgot[0].Id != sum1.SnapshotId {
		t.Fatalf("expected sum1 forgotten, got %+v", forgot)
	}

	var pruneOut bytes.Buffer
	if err := rorch.Prune(ctx, &pruneOut); err != nil {
		t.Fatalf("Prune() error = %v", err)
	}
	if pruneOut.Len() == 0 {
		t.Fatalf("expected non-empty Prune output")
	}

	var checkOut bytes.Buffer
	if err := rorch.Check(ctx, &checkOut); err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if checkOut.Len() == 0 {
		t.Fatalf("expected non-empty Check output")
	}

	stats, err := rorch.Stats(ctx)
	if err != nil || stats.SnapshotCount != 1 {
		t.Fatalf("Stats() = (%+v, %v), want 1 snapshot", stats, err)
	}

	if err := rorch.AddTags(ctx, []string{sum2.SnapshotId}, []string{"tagged"}); err != nil {
		t.Fatalf("AddTags() error = %v", err)
	}

	var cmdOut bytes.Buffer
	if err := rorch.RunCommand(ctx, "repoinfo --json", &cmdOut); err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}
	if !strings.Contains(cmdOut.String(), "blobs") {
		t.Fatalf("unexpected RunCommand output: %s", cmdOut.String())
	}
}

func TestRepoOrchestrator_RusticNegatedExcludes(t *testing.T) {
	bin := helpers.RusticBinary(t)

	cases := []struct {
		name string
		plan *v1.Plan
	}{
		{
			name: "excludes",
			plan: &v1.Plan{Id: "plan1", Excludes: []string{"*.log", "!keep.log"}},
		},
		{
			name: "iexcludes",
			plan: &v1.Plan{Id: "plan1", Iexcludes: []string{"*.LOG", "!KEEP.LOG"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			// Expand symlinks and Windows 8.3 short names (e.g. RUNNER~1) so
			// snapSrcDir matches the canonical path rustic records in the tree.
			if resolved, err := filepath.EvalSymlinks(tmp); err == nil {
				tmp = resolved
			}
			srcDir := filepath.Join(tmp, "src")
			if err := os.MkdirAll(srcDir, 0755); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"report.txt", "drop.log", "keep.log"} {
				if err := os.WriteFile(filepath.Join(srcDir, name), []byte(name), 0644); err != nil {
					t.Fatal(err)
				}
			}
			snapSrcDir := filepath.ToSlash(srcDir)
			if runtime.GOOS == "windows" {
				snapSrcDir = "/" + strings.TrimPrefix(strings.ReplaceAll(snapSrcDir, ":", ""), "/")
			}

			rorch, err := NewRepoOrchestratorWithEngine(&v1.Config{Instance: "test-inst"}, &v1.Repo{
				Id:       "rustic-test",
				Engine:   v1.Repo_ENGINE_RUSTIC,
				Uri:      filepath.Join(tmp, "repo"),
				Password: "rustic-pass",
				Flags:    []string{"--no-cache"},
			}, EngineRustic, bin)
			if err != nil {
				t.Fatalf("NewRepoOrchestratorWithEngine() error = %v", err)
			}
			ctx := context.Background()
			if err := rorch.Init(ctx, nil); err != nil {
				t.Fatalf("Init() error = %v", err)
			}

			sum, err := rorch.Backup(ctx, tc.plan, []string{srcDir}, false, nil)
			if err != nil {
				t.Fatalf("Backup() error = %v", err)
			}
			entries, err := rorch.ListSnapshotFiles(ctx, sum.SnapshotId, snapSrcDir)
			if err != nil {
				t.Fatalf("ListSnapshotFiles() error = %v", err)
			}
			var got []string
			for _, e := range entries {
				if e.Type == "file" {
					got = append(got, e.Name)
				}
			}
			slices.Sort(got)
			if want := []string{"keep.log", "report.txt"}; !slices.Equal(got, want) {
				t.Fatalf("files in snapshot = %v, want %v", got, want)
			}
		})
	}
}
