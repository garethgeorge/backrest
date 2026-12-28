package rustic_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/garethgeorge/backrest/pkg/rustic"
	"github.com/garethgeorge/backrest/test/helpers"
)

// canonicalTempDir expands symlinks and Windows 8.3 short names (e.g. RUNNER~1)
// so test source paths match the canonical paths recorded in snapshot trees.
func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return dir
	}
	return resolved
}

// toSnapshotPath converts a local filesystem directory path into the snapshot
// tree path format shared by restic and rustic (e.g. C:\foo -> /C/foo).
func toSnapshotPath(p string) string {
	slash := filepath.ToSlash(p)
	if runtime.GOOS == "windows" {
		return "/" + strings.TrimPrefix(strings.ReplaceAll(slash, ":", ""), "/")
	}
	return slash
}

func TestRusticLifecycleIntegration(t *testing.T) {
	bin := helpers.RusticBinary(t)
	tmp := canonicalTempDir(t)
	repoDir := filepath.Join(tmp, "repo")
	srcDir := filepath.Join(tmp, "src")
	snapSrcDir := toSnapshotPath(srcDir)
	if err := os.MkdirAll(filepath.Join(srcDir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}

	specialFileName := "test*?[].txt"
	if runtime.GOOS == "windows" {
		specialFileName = "test[].txt"
	}

	if err := os.WriteFile(filepath.Join(srcDir, "hello.txt"), []byte("hello rustic\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sub", "nested.txt"), []byte("nested data\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "ignored.log"), []byte("skip me\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "CaseSkip.TMP"), []byte("case skip\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, specialFileName), []byte("glob chars\n"), 0644); err != nil {
		t.Fatal(err)
	}

	repo := rustic.NewRepo(bin, repoDir, rustic.WithEnviron(), rustic.WithEnv("RUSTIC_PASSWORD=integration-secret"))
	ctx := context.Background()

	// 1. Exists before init -> ErrRepoNotFound.
	if err := repo.Exists(ctx); !errors.Is(err, restic.ErrRepoNotFound) {
		t.Fatalf("expected ErrRepoNotFound before Init, got %v", err)
	}

	// 2. Init & idempotent Init & Config.
	if err := repo.Init(ctx); err != nil {
		t.Fatalf("Init() failed: %v", err)
	}
	if err := repo.Init(ctx); err != nil {
		t.Fatalf("second Init() should be idempotent, got %v", err)
	}
	if err := repo.Exists(ctx); err != nil {
		t.Fatalf("Exists() after Init failed: %v", err)
	}
	cfg, err := repo.Config(ctx)
	if err != nil {
		t.Fatalf("Config() failed: %v", err)
	}
	if len(cfg.Id) != 64 {
		t.Fatalf("expected 64-char repo ID, got %q", cfg.Id)
	}

	// 3. Dry-run backup emits summary with empty SnapshotId and creates no snapshots.
	drySum, err := repo.Backup(ctx, []string{srcDir}, nil, rustic.WithFlags("--dry-run", "--log-level", "debug"))
	if err != nil {
		t.Fatalf("dry-run Backup() failed: %v", err)
	}
	if drySum == nil || drySum.SnapshotId != "" {
		t.Fatalf("expected dry-run summary without snapshot_id, got %+v", drySum)
	}

	// 4. Real backup with tags, excludes (--glob !...), and iexcludes (--iglob !...).
	var progressEvents int
	var backupLog bytes.Buffer
	logCtx := restic.ContextWithLogger(ctx, &backupLog)
	sum1, err := repo.Backup(
		logCtx,
		[]string{srcDir},
		func(e *restic.BackupProgressEntry) { progressEvents++ },
		rustic.WithFlags(
			"--tag", "plan:p1",
			"--tag", "created-by:inst1",
			"--glob", "!*.log",
			"--iglob", "!*.tmp",
		),
	)
	if err != nil {
		t.Fatalf("Backup() failed: %v\nLogs:\n%s", err, backupLog.String())
	}
	if sum1 == nil || len(sum1.SnapshotId) != 64 || progressEvents == 0 {
		t.Fatalf("unexpected backup summary=%+v events=%d", sum1, progressEvents)
	}

	// 5. Snapshots (all + filtered).
	snaps, err := repo.Snapshots(ctx)
	if err != nil || len(snaps) != 1 || snaps[0].Id != sum1.SnapshotId {
		t.Fatalf("Snapshots() failed: err=%v snaps=%+v", err, snaps)
	}
	filtered, err := repo.Snapshots(ctx, rustic.WithFlags("--filter-tags", "plan:p1,created-by:inst1"))
	if err != nil || len(filtered) != 1 {
		t.Fatalf("filtered Snapshots() failed: err=%v len=%d", err, len(filtered))
	}
	noMatch, err := repo.Snapshots(ctx, rustic.WithFlags("--filter-tags", "plan:other"))
	if err != nil || len(noMatch) != 0 {
		t.Fatalf("non-matching Snapshots() expected 0, got err=%v len=%d", err, len(noMatch))
	}

	// 6. ListDirectory (root & nested, non-recursive, excludes honored).
	_, rootEntries, err := repo.ListDirectory(ctx, sum1.SnapshotId, "/")
	if err != nil {
		t.Fatalf("ListDirectory(/) failed: %v", err)
	}
	if len(rootEntries) == 0 || !strings.HasPrefix(rootEntries[0].Path, "/") {
		t.Fatalf("unexpected root entries: %+v", rootEntries)
	}

	_, srcEntries, err := repo.ListDirectory(ctx, sum1.SnapshotId, snapSrcDir)
	if err != nil {
		t.Fatalf("ListDirectory(%s) failed: %v", snapSrcDir, err)
	}
	names := map[string]bool{}
	for _, e := range srcEntries {
		names[e.Name] = true
		if e.Name == "nested.txt" {
			t.Fatalf("ListDirectory should be non-recursive, saw nested.txt directly under srcDir")
		}
		if e.Name == "ignored.log" || e.Name == "CaseSkip.TMP" {
			t.Fatalf("excluded file %q appeared in snapshot", e.Name)
		}
	}
	if !names["hello.txt"] || !names["sub"] || !names[specialFileName] {
		t.Fatalf("missing expected entries in %+v", names)
	}

	// 7. Dump file (raw) and directory (tar).
	var fileDump bytes.Buffer
	if err := repo.Dump(ctx, sum1.SnapshotId, path.Join(snapSrcDir, "hello.txt"), &fileDump); err != nil {
		t.Fatalf("Dump(file) failed: %v", err)
	}
	if fileDump.String() != "hello rustic\n" {
		t.Fatalf("Dump(file) = %q, want %q", fileDump.String(), "hello rustic\n")
	}

	var dirDump bytes.Buffer
	if err := repo.Dump(ctx, sum1.SnapshotId, path.Join(snapSrcDir, "sub"), &dirDump); err != nil {
		t.Fatalf("Dump(dir) failed: %v", err)
	}
	tr := tar.NewReader(&dirDump)
	var tarFiles []string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("reading tar from Dump(dir): %v", err)
		}
		tarFiles = append(tarFiles, hdr.Name)
	}
	if len(tarFiles) == 0 {
		t.Fatalf("expected non-empty tar from Dump(dir)")
	}

	// 8. Restore: full snapshot, subdirectory, single file, and special glob filename.
	restoreFull := filepath.Join(tmp, "restore-full")
	var restoreEvents []*restic.RestoreProgressEntry
	rsum, err := repo.Restore(ctx, sum1.SnapshotId, restoreFull, func(e *restic.RestoreProgressEntry) {
		copied := *e
		restoreEvents = append(restoreEvents, &copied)
	})
	if err != nil {
		t.Fatalf("Restore(full) failed: %v", err)
	}
	if rsum == nil || rsum.MessageType != "summary" || rsum.TotalFiles < 3 || rsum.FilesRestored != rsum.TotalFiles {
		t.Fatalf("unexpected restore summary: %+v", rsum)
	}
	gotHello, err := os.ReadFile(filepath.Join(restoreFull, filepath.FromSlash(strings.TrimPrefix(snapSrcDir, "/")), "hello.txt"))
	if err != nil || string(gotHello) != "hello rustic\n" {
		t.Fatalf("restored hello.txt mismatch: err=%v content=%q", err, string(gotHello))
	}

	restoreSub := filepath.Join(tmp, "restore-sub", "sub")
	if err := os.MkdirAll(filepath.Dir(restoreSub), 0755); err != nil {
		t.Fatal(err)
	}
	subSpec := sum1.SnapshotId + ":" + strings.TrimPrefix(path.Join(snapSrcDir, "sub"), "/")
	if _, err := repo.Restore(ctx, subSpec, restoreSub, nil); err != nil {
		t.Fatalf("Restore(sub) failed: %v", err)
	}
	gotNested, err := os.ReadFile(filepath.Join(restoreSub, "nested.txt"))
	if err != nil || string(gotNested) != "nested data\n" {
		t.Fatalf("restored nested.txt mismatch: err=%v content=%q", err, string(gotNested))
	}

	restoreSpecialDir := filepath.Join(tmp, "restore-special")
	if err := os.MkdirAll(restoreSpecialDir, 0755); err != nil {
		t.Fatal(err)
	}
	specialSpec := sum1.SnapshotId + ":" + strings.TrimPrefix(path.Join(snapSrcDir, specialFileName), "/")
	specialDest := filepath.Join(restoreSpecialDir, specialFileName)
	if _, err := repo.Restore(ctx, specialSpec, specialDest, nil); err != nil {
		t.Fatalf("Restore(special file) failed: %v", err)
	}
	gotSpecial, err := os.ReadFile(specialDest)
	if err != nil || string(gotSpecial) != "glob chars\n" {
		t.Fatalf("restored special file mismatch: err=%v content=%q", err, string(gotSpecial))
	}

	// 9. AddTags.
	if err := repo.AddTags(ctx, []string{sum1.SnapshotId}, []string{"extra-tag"}); err != nil {
		t.Fatalf("AddTags() failed: %v", err)
	}
	tagged, err := repo.Snapshots(ctx, rustic.WithFlags("--filter-tags", "extra-tag"))
	if err != nil || len(tagged) != 1 {
		t.Fatalf("expected tagged snapshot after AddTags, got err=%v len=%d", err, len(tagged))
	}

	// 10. Second backup + Forget(keep-last 1) + Prune + Check + Stats + ForgetSnapshot + Unlock + GenericCommand.
	if err := os.WriteFile(filepath.Join(srcDir, "second.txt"), []byte("second backup\n"), 0644); err != nil {
		t.Fatal(err)
	}
	sum2, err := repo.Backup(ctx, []string{srcDir}, nil, rustic.WithFlags("--tag", "plan:p1"))
	if err != nil {
		t.Fatalf("second Backup() failed: %v", err)
	}

	forgetRes, err := repo.Forget(ctx, &restic.RetentionPolicy{KeepLastN: 1}, rustic.WithFlags("--filter-tags", "plan:p1", "--group-by", ""))
	if err != nil {
		t.Fatalf("Forget() failed: %v", err)
	}
	if len(forgetRes.Keep) != 1 || len(forgetRes.Remove) != 1 || forgetRes.Keep[0].Id != sum2.SnapshotId || forgetRes.Remove[0].Id != tagged[0].Id {
		t.Fatalf("unexpected Forget() result: %+v", forgetRes)
	}

	var pruneOut bytes.Buffer
	if err := repo.Prune(ctx, &pruneOut, rustic.WithFlags("--max-unused", "10%")); err != nil {
		t.Fatalf("Prune() failed: %v", err)
	}
	if pruneOut.Len() == 0 {
		t.Fatalf("expected non-empty Prune output captured from stderr/stdout")
	}

	var checkOut bytes.Buffer
	if err := repo.Check(ctx, &checkOut, rustic.WithFlags("--read-data", "--read-data-subset=50%")); err != nil {
		t.Fatalf("Check() failed: %v", err)
	}
	if checkOut.Len() == 0 {
		t.Fatalf("expected non-empty Check output")
	}

	stats, err := repo.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats() failed: %v", err)
	}
	if stats.SnapshotsCount != 1 || stats.TotalSize <= 0 || stats.TotalBlobCount <= 0 {
		t.Fatalf("unexpected Stats(): %+v", stats)
	}

	if err := repo.ForgetSnapshot(ctx, sum2.SnapshotId); err != nil {
		t.Fatalf("ForgetSnapshot() failed: %v", err)
	}
	afterForget, err := repo.Snapshots(ctx)
	if err != nil || len(afterForget) != 0 {
		t.Fatalf("expected 0 snapshots after ForgetSnapshot, got err=%v len=%d", err, len(afterForget))
	}

	if err := repo.Unlock(ctx); err != nil {
		t.Fatalf("Unlock() failed: %v", err)
	}

	var cmdOut bytes.Buffer
	cmdCtx := restic.ContextWithLogger(ctx, &cmdOut)
	if err := repo.GenericCommand(cmdCtx, []string{"key", "list"}); err != nil {
		t.Fatalf("GenericCommand(key list) failed: %v", err)
	}
	if !strings.Contains(strings.ToLower(cmdOut.String()), "id") {
		t.Fatalf("expected key table in GenericCommand output, got %q", cmdOut.String())
	}
}

func TestRusticPartialBackupAndAmbientProfileIsolation(t *testing.T) {
	bin := helpers.RusticBinary(t)
	tmp := t.TempDir()

	// Write a broken rustic.toml in both cwd and XDG_CONFIG_HOME/rustic to verify isolation.
	cfgDir := filepath.Join(tmp, "xdg-cfg", "rustic")
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "rustic.toml"), []byte("[repository\nbroken toml = ["), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "xdg-cfg"))

	repoDir := filepath.Join(tmp, "repo")
	srcDir := filepath.Join(tmp, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "good.txt"), []byte("readable\n"), 0644); err != nil {
		t.Fatal(err)
	}
	badFile := filepath.Join(srcDir, "unreadable.txt")
	if err := os.WriteFile(badFile, []byte("secret\n"), 0600); err != nil {
		t.Fatal(err)
	}

	repo := rustic.NewRepo(bin, repoDir, rustic.WithEnviron(), rustic.WithEnv("RUSTIC_PASSWORD=iso-secret"))
	if err := repo.Init(context.Background()); err != nil {
		t.Fatalf("Init() with broken ambient rustic.toml should succeed: %v", err)
	}

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 0000 partial backup test requires non-root unix")
	}
	if err := os.Chmod(badFile, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(badFile, 0600) })

	var sawErrorEvent bool
	summary, err := repo.Backup(context.Background(), []string{srcDir}, func(e *restic.BackupProgressEntry) {
		if e.MessageType == "error" {
			sawErrorEvent = true
		}
	})
	if !errors.Is(err, restic.ErrPartialBackup) {
		t.Fatalf("expected restic.ErrPartialBackup, got %v", err)
	}
	if summary == nil || len(summary.SnapshotId) != 64 {
		t.Fatalf("expected valid summary on partial backup, got %+v", summary)
	}
	if !sawErrorEvent {
		t.Fatalf("expected error progress event on unreadable file")
	}
}

func TestResticRusticCrossCompatibility(t *testing.T) {
	resticBin := helpers.ResticBinary(t)
	rusticBin := helpers.RusticBinary(t)
	tmp := canonicalTempDir(t)
	ctx := context.Background()

	// Case A: Repo created & backed up with restic, read & restored with rustic.
	t.Run("restic write -> rustic read", func(t *testing.T) {
		repoDir := filepath.Join(tmp, "repo-restic")
		srcDir := filepath.Join(tmp, "src-a")
		snapSrcDir := toSnapshotPath(srcDir)
		if err := os.MkdirAll(srcDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "file.txt"), []byte("from restic\n"), 0644); err != nil {
			t.Fatal(err)
		}

		rr := restic.NewRepo(resticBin, repoDir, restic.WithEnviron(), restic.WithEnv("RESTIC_PASSWORD=cross-pw"))
		if err := rr.Init(ctx); err != nil {
			t.Fatal(err)
		}
		sum, err := rr.Backup(ctx, []string{srcDir}, nil)
		if err != nil {
			t.Fatal(err)
		}

		ru := rustic.NewRepo(rusticBin, repoDir, rustic.WithEnviron(), rustic.WithEnv("RUSTIC_PASSWORD=cross-pw"))
		if err := ru.Exists(ctx); err != nil {
			t.Fatalf("rustic Exists() on restic repo failed: %v", err)
		}
		snaps, err := ru.Snapshots(ctx)
		if err != nil || len(snaps) != 1 || snaps[0].Id != sum.SnapshotId {
			t.Fatalf("rustic Snapshots() on restic repo failed: err=%v snaps=%+v", err, snaps)
		}
		_, entries, err := ru.ListDirectory(ctx, sum.SnapshotId, snapSrcDir)
		if err != nil || len(entries) != 1 || entries[0].Name != "file.txt" {
			t.Fatalf("rustic ListDirectory() on restic repo failed: err=%v entries=%+v", err, entries)
		}
		var dumped bytes.Buffer
		if err := ru.Dump(ctx, sum.SnapshotId, path.Join(snapSrcDir, "file.txt"), &dumped); err != nil || dumped.String() != "from restic\n" {
			t.Fatalf("rustic Dump() failed: err=%v got=%q", err, dumped.String())
		}
	})

	// Case B: Repo created & backed up with rustic, read with restic.
	t.Run("rustic write -> restic read", func(t *testing.T) {
		repoDir := filepath.Join(tmp, "repo-rustic")
		srcDir := filepath.Join(tmp, "src-b")
		if err := os.MkdirAll(srcDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "file.txt"), []byte("from rustic\n"), 0644); err != nil {
			t.Fatal(err)
		}

		ru := rustic.NewRepo(rusticBin, repoDir, rustic.WithEnviron(), rustic.WithEnv("RUSTIC_PASSWORD=cross-pw"))
		if err := ru.Init(ctx); err != nil {
			t.Fatal(err)
		}
		sum, err := ru.Backup(ctx, []string{srcDir}, nil)
		if err != nil {
			t.Fatal(err)
		}

		rr := restic.NewRepo(resticBin, repoDir, restic.WithEnviron(), restic.WithEnv("RESTIC_PASSWORD=cross-pw"))
		if err := rr.Exists(ctx); err != nil {
			t.Fatalf("restic Exists() on rustic repo failed: %v", err)
		}
		snaps, err := rr.Snapshots(ctx)
		if err != nil || len(snaps) != 1 || snaps[0].Id != sum.SnapshotId {
			t.Fatalf("restic Snapshots() on rustic repo failed: err=%v snaps=%+v", err, snaps)
		}
	})
}

func TestRusticDiffIntegration(t *testing.T) {
	bin := helpers.RusticBinary(t)
	tmp := canonicalTempDir(t)
	srcDir := filepath.Join(tmp, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(srcDir, name), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("keep.txt", "unchanged")
	write("gone.txt", "removed later")
	write("edit.txt", "v1")

	repo := rustic.NewRepo(bin, filepath.Join(tmp, "repo"), rustic.WithEnviron(), rustic.WithEnv("RUSTIC_PASSWORD=integration-secret"))
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatalf("init: %v", err)
	}
	first, err := repo.Backup(ctx, []string{srcDir}, nil)
	if err != nil {
		t.Fatalf("first backup: %v", err)
	}

	if err := os.Remove(filepath.Join(srcDir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	write("edit.txt", "v2 with different content")
	write(`new "file".txt`, "added")
	second, err := repo.Backup(ctx, []string{srcDir}, nil)
	if err != nil {
		t.Fatalf("second backup: %v", err)
	}

	got := map[string]string{}
	if err := repo.Diff(ctx, first.SnapshotId, second.SnapshotId, func(c restic.DiffChange) { got[c.Path] = c.Modifier }); err != nil {
		t.Fatalf("diff: %v", err)
	}
	snapSrc := toSnapshotPath(srcDir)
	for p, mod := range map[string]string{
		snapSrc + "/gone.txt":       "-",
		snapSrc + "/edit.txt":       "M",
		snapSrc + `/new "file".txt`: "+",
	} {
		if got[p] != mod {
			t.Errorf("%s: got modifier %q, want %q (all changes: %v)", p, got[p], mod, got)
		}
	}
	if _, ok := got[snapSrc+"/keep.txt"]; ok {
		t.Errorf("unchanged keep.txt reported as changed")
	}
}
