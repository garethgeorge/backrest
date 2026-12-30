package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	syncapi "github.com/garethgeorge/backrest/internal/api/syncapi"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/env"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/internal/orchestrator"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/internal/testutil"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/hashicorp/go-multierror"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func createConfigManager(cfg *v1.Config) *config.ConfigManager {
	cfg.Version = migrations.CurrentVersion
	return &config.ConfigManager{
		Store: &config.MemoryStore{
			Config: cfg,
		},
	}
}

func TestUpdateConfig(t *testing.T) {
	t.Parallel()

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version: 4,
		Modno:   1234,
	}))

	tests := []struct {
		name    string
		req     *v1.Config
		wantErr bool
		res     *v1.Config
	}{
		{
			name: "bad modno",
			req: &v1.Config{
				Modno: 4321,
			},
			wantErr: true,
		},
		{
			name: "good modno",
			req: &v1.Config{
				Modno:    1234,
				Instance: "test",
			},
			wantErr: false,
			res: &v1.Config{
				Modno:    1235,
				Instance: "test",
			},
		},
		{
			name: "reject when validation fails",
			req: &v1.Config{
				Modno:    1235,
				Instance: "test",
				Repos: []*v1.Repo{
					{},
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			res, err := sut.handler.SetConfig(ctx, connect.NewRequest(tt.req))
			if (err != nil) != tt.wantErr {
				t.Errorf("SetConfig() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if err == nil && !proto.Equal(res.Msg, tt.res) {
				t.Errorf("SetConfig() got = %v, want %v", res, tt.res)
			}
		})
	}
}

func TestRemoveRepo(t *testing.T) {
	t.Parallel()

	mgr := createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
			},
		},
	})
	sut := createSystemUnderTest(t, mgr)

	// insert an operation that should get removed
	if _, err := sut.handler.RunCommand(context.Background(), connect.NewRequest(&v1.RunCommandRequest{
		RepoId:  "local",
		Command: "help",
	})); err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}

	// assert that the operation exists
	ops := getOperations(t, sut.oplog)
	if len(ops) != 1 {
		t.Fatalf("expected 1 operation, got %d", len(ops))
	}

	if _, err := sut.handler.RemoveRepo(context.Background(), connect.NewRequest(&v1.RemoveRepoRequest{
		RepoId: "local",
	})); err != nil {
		t.Fatalf("RemoveRepo() error = %v", err)
	}

	// assert that the operation has been removed
	ops = getOperations(t, sut.oplog)
	if len(ops) != 0 {
		t.Fatalf("expected 0 operations, got %d", len(ops))
	}
}

func TestBackup(t *testing.T) {
	t.Parallel()

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{"--no-cache"},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "test",
				Repo: "local",
				Paths: []string{
					t.TempDir(),
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 100},
				},
			},
		},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	go func() {
		sut.orch.Run(ctx)
	}()

	_, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "test"}))
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}

	// Wait for the backup to complete.
	if err := testutil.Retry(t, ctx, func() error {
		ops := getOperations(t, sut.oplog)
		if slices.IndexFunc(ops, func(op *v1.Operation) bool {
			_, ok := op.GetOp().(*v1.Operation_OperationBackup)
			return op.Status == v1.OperationStatus_STATUS_SUCCESS && ok
		}) == -1 {
			return fmt.Errorf("expected a backup operation, got %v", ops)
		}
		return nil
	}); err != nil {
		t.Fatalf("Couldn't find backup operation in oplog")
	}

	// Wait for the index snapshot operation to appear in the oplog.
	var snapshotOp *v1.Operation
	if err := testutil.Retry(t, ctx, func() error {
		operations := getOperations(t, sut.oplog)
		if index := slices.IndexFunc(operations, func(op *v1.Operation) bool {
			_, ok := op.GetOp().(*v1.Operation_OperationIndexSnapshot)
			return op.Status == v1.OperationStatus_STATUS_SUCCESS && ok
		}); index != -1 {
			snapshotOp = operations[index]
			return nil
		}
		return errors.New("snapshot not indexed")
	}); err != nil {
		t.Fatalf("Couldn't find snapshot in oplog")
	}

	if snapshotOp.SnapshotId == "" {
		t.Fatalf("snapshotId must be set")
	}

	// Wait for a forget operation to appear in the oplog.
	if err := testutil.Retry(t, ctx, func() error {
		operations := getOperations(t, sut.oplog)
		if index := slices.IndexFunc(operations, func(op *v1.Operation) bool {
			_, ok := op.GetOp().(*v1.Operation_OperationForget)
			return op.Status == v1.OperationStatus_STATUS_SUCCESS && ok
		}); index != -1 {
			op := operations[index]
			if op.FlowId != snapshotOp.FlowId {
				t.Fatalf("Flow ID mismatch on forget operation")
			}
			return nil
		}
		return errors.New("forget not indexed")
	}); err != nil {
		t.Fatalf("Couldn't find forget in oplog")
	}
}

func TestGetSummaryDashboard(t *testing.T) {
	t.Parallel()

	backupDataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(backupDataDir, "data.txt"), []byte("test data"), 0644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{"--no-cache"},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "test",
				Repo: "local",
				Paths: []string{
					backupDataDir,
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
			},
		},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	go func() {
		sut.orch.Run(ctx)
	}()

	if _, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "test"})); err != nil {
		t.Fatalf("Backup() error = %v", err)
	}

	// Wait for the backup to complete.
	if err := testutil.Retry(t, ctx, func() error {
		if slices.IndexFunc(getOperations(t, sut.oplog), func(op *v1.Operation) bool {
			_, ok := op.GetOp().(*v1.Operation_OperationBackup)
			return op.Status == v1.OperationStatus_STATUS_SUCCESS && ok
		}) == -1 {
			return errors.New("expected a successful backup operation")
		}
		return nil
	}); err != nil {
		t.Fatalf("Couldn't find backup operation in oplog")
	}

	resp, err := sut.uiHandler.GetSummaryDashboard(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard() error = %v", err)
	}

	if len(resp.Msg.PlanSummaries) != 1 {
		t.Fatalf("expected 1 plan summary, got %d", len(resp.Msg.PlanSummaries))
	}
	summary := resp.Msg.PlanSummaries[0]
	if summary.Id != "test" {
		t.Errorf("expected plan summary id %q, got %q", "test", summary.Id)
	}
	if summary.ProtectedBytes <= 0 {
		t.Errorf("expected protected_bytes > 0, got %d", summary.ProtectedBytes)
	}

	// The history strip should end on today's bucket carrying a successful backup.
	if len(summary.HistoryLast_30Days) == 0 {
		t.Fatalf("expected a non-empty history strip")
	}
	today := summary.HistoryLast_30Days[len(summary.HistoryLast_30Days)-1]
	var successCount int64
	for _, sc := range today.StatusCounts {
		if sc.Status == v1.OperationStatus_STATUS_SUCCESS {
			successCount = sc.Count
		}
	}
	if successCount == 0 {
		t.Errorf("expected today's bucket to record a successful backup, got %+v", today.StatusCounts)
	}
}

// TestGetSummaryDashboardHistory exercises the day-bucketing of GetSummaryDashboard by inserting
// synthetic backup operations at controlled timestamps directly into the oplog.
func TestGetSummaryDashboardHistory(t *testing.T) {
	t.Parallel()

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{Id: "local", Guid: repoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
		},
		Plans: []*v1.Plan{
			{Id: "test", Repo: "local", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}},
		},
	}))

	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	// A backup landing at midday of the day `daysAgo` before today.
	dayMs := func(daysAgo int) int64 { return midnight.AddDate(0, 0, -daysAgo).Add(12 * time.Hour).UnixMilli() }
	bucketMs := func(daysAgo int) int64 { return midnight.AddDate(0, 0, -daysAgo).UnixMilli() }

	var flowID int64
	addBackup := func(daysAgo int, status v1.OperationStatus, summary *v1.BackupProgressSummary) {
		flowID++
		start := dayMs(daysAgo)
		op := &v1.Operation{
			InstanceId:      "test",
			RepoId:          "local",
			RepoGuid:        repoGUID,
			PlanId:          "test",
			FlowId:          flowID,
			Status:          status,
			UnixTimeStartMs: start,
			UnixTimeEndMs:   start + 60*1000,
		}
		backup := &v1.OperationBackup{}
		if summary != nil {
			backup.LastStatus = &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{Summary: summary}}
		}
		op.Op = &v1.Operation_OperationBackup{OperationBackup: backup}
		if err := sut.oplog.Add(op); err != nil {
			t.Fatalf("failed to add operation: %v", err)
		}
	}

	// Window: today success, two backups two days ago (warning + success), an error five days ago
	// with no summary, and one backup beyond the 30-day window (which forces a full 30-day strip).
	addBackup(0, v1.OperationStatus_STATUS_SUCCESS, &v1.BackupProgressSummary{DataAdded: 100, TotalBytesProcessed: 1000})
	addBackup(2, v1.OperationStatus_STATUS_WARNING, &v1.BackupProgressSummary{DataAdded: 50, TotalBytesProcessed: 500})
	addBackup(2, v1.OperationStatus_STATUS_SUCCESS, &v1.BackupProgressSummary{DataAdded: 10, TotalBytesProcessed: 200})
	addBackup(5, v1.OperationStatus_STATUS_ERROR, nil)
	addBackup(40, v1.OperationStatus_STATUS_SUCCESS, &v1.BackupProgressSummary{DataAdded: 7, TotalBytesProcessed: 70})

	resp, err := sut.uiHandler.GetSummaryDashboard(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard() error = %v", err)
	}
	if len(resp.Msg.PlanSummaries) != 1 {
		t.Fatalf("expected 1 plan summary, got %d", len(resp.Msg.PlanSummaries))
	}
	summary := resp.Msg.PlanSummaries[0]

	// 30-day stats exclude the out-of-window backup.
	if summary.BackupsSuccessLast_30Days != 2 {
		t.Errorf("expected 2 successful backups, got %d", summary.BackupsSuccessLast_30Days)
	}
	if summary.BackupsWarningLast_30Days != 1 {
		t.Errorf("expected 1 warning backup, got %d", summary.BackupsWarningLast_30Days)
	}
	if summary.BackupsFailed_30Days != 1 {
		t.Errorf("expected 1 failed backup, got %d", summary.BackupsFailed_30Days)
	}
	if summary.BytesAddedLast_30Days != 160 {
		t.Errorf("expected 160 bytes added, got %d", summary.BytesAddedLast_30Days)
	}
	if summary.BytesScannedLast_30Days != 1700 {
		t.Errorf("expected 1700 bytes scanned, got %d", summary.BytesScannedLast_30Days)
	}
	// protected_bytes is the most recent good backup's total size (today's success).
	if summary.ProtectedBytes != 1000 {
		t.Errorf("expected protected_bytes 1000, got %d", summary.ProtectedBytes)
	}

	// Because a backup predates the window, the strip spans the full 30 days, oldest first.
	if len(summary.HistoryLast_30Days) != 30 {
		t.Fatalf("expected 30 history buckets, got %d", len(summary.HistoryLast_30Days))
	}
	bucketFor := func(daysAgo int) *v1.SummaryDashboardResponse_DayStatusBucket {
		want := bucketMs(daysAgo)
		for _, b := range summary.HistoryLast_30Days {
			if b.TimestampMs == want {
				return b
			}
		}
		t.Fatalf("no bucket for %d days ago (ts %d)", daysAgo, want)
		return nil
	}
	statusCount := func(b *v1.SummaryDashboardResponse_DayStatusBucket, status v1.OperationStatus) int64 {
		for _, sc := range b.StatusCounts {
			if sc.Status == status {
				return sc.Count
			}
		}
		return 0
	}

	// Buckets are emitted oldest-first ending on today.
	if got := summary.HistoryLast_30Days[29].TimestampMs; got != bucketMs(0) {
		t.Errorf("expected last bucket to be today (%d), got %d", bucketMs(0), got)
	}
	today := bucketFor(0)
	if c := statusCount(today, v1.OperationStatus_STATUS_SUCCESS); c != 1 {
		t.Errorf("expected today bucket success count 1, got %d", c)
	}
	// Two backups share the day-2 bucket, and their bytes accumulate.
	twoAgo := bucketFor(2)
	if c := statusCount(twoAgo, v1.OperationStatus_STATUS_SUCCESS); c != 1 {
		t.Errorf("expected day-2 success count 1, got %d", c)
	}
	if c := statusCount(twoAgo, v1.OperationStatus_STATUS_WARNING); c != 1 {
		t.Errorf("expected day-2 warning count 1, got %d", c)
	}
	if twoAgo.BytesAdded != 60 || twoAgo.BytesScanned != 700 {
		t.Errorf("expected day-2 bytes (60,700), got (%d,%d)", twoAgo.BytesAdded, twoAgo.BytesScanned)
	}
	// The error five days ago is recorded even though it carried no summary.
	fiveAgo := bucketFor(5)
	if c := statusCount(fiveAgo, v1.OperationStatus_STATUS_ERROR); c != 1 {
		t.Errorf("expected day-5 error count 1, got %d", c)
	}
	// A day with no backup (one day ago) is a gap-filled empty bucket rendered as "missed".
	if oneAgo := bucketFor(1); len(oneAgo.StatusCounts) != 0 {
		t.Errorf("expected day-1 bucket to be empty, got %+v", oneAgo.StatusCounts)
	}
}

// TestGetSummaryDashboardHistoryNoCutoff verifies the strip starts at the oldest backup day (rather
// than spanning a full 30 days) when no backups predate the window.
func TestGetSummaryDashboardHistoryNoCutoff(t *testing.T) {
	t.Parallel()

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{Id: "local", Guid: repoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
		},
		Plans: []*v1.Plan{
			{Id: "test", Repo: "local", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}},
		},
	}))

	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	addBackup := func(daysAgo int) {
		start := midnight.AddDate(0, 0, -daysAgo).Add(12 * time.Hour).UnixMilli()
		op := &v1.Operation{
			InstanceId:      "test",
			RepoId:          "local",
			RepoGuid:        repoGUID,
			PlanId:          "test",
			FlowId:          int64(daysAgo + 1),
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: start,
			UnixTimeEndMs:   start + 60*1000,
			Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{
				LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
					Summary: &v1.BackupProgressSummary{DataAdded: 1, TotalBytesProcessed: 2},
				}},
			}},
		}
		if err := sut.oplog.Add(op); err != nil {
			t.Fatalf("failed to add operation: %v", err)
		}
	}

	// Oldest backup is three days ago, so the strip should be exactly four buckets (days 3..0).
	addBackup(0)
	addBackup(3)

	resp, err := sut.uiHandler.GetSummaryDashboard(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard() error = %v", err)
	}
	summary := resp.Msg.PlanSummaries[0]
	if len(summary.HistoryLast_30Days) != 4 {
		t.Fatalf("expected 4 history buckets, got %d", len(summary.HistoryLast_30Days))
	}
	if got, want := summary.HistoryLast_30Days[0].TimestampMs, midnight.AddDate(0, 0, -3).UnixMilli(); got != want {
		t.Errorf("expected first bucket %d (3 days ago), got %d", want, got)
	}
	if got, want := summary.HistoryLast_30Days[3].TimestampMs, midnight.UnixMilli(); got != want {
		t.Errorf("expected last bucket %d (today), got %d", want, got)
	}
}

func TestMultipleBackup(t *testing.T) {
	t.Parallel()

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{"--no-cache"},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "test",
				Repo: "local",
				Paths: []string{
					t.TempDir(),
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepLastN{
						PolicyKeepLastN: 1,
					},
				},
			},
		},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()

	go func() {
		sut.orch.Run(ctx)
	}()

	for i := 0; i < 2; i++ {
		_, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "test"}))
		if err != nil {
			t.Fatalf("Backup() error = %v", err)
		}
	}

	// Wait for a forget that removed 1 snapshot to appear in the oplog
	if err := testutil.Retry(t, ctx, func() error {
		operations := getOperations(t, sut.oplog)
		if index := slices.IndexFunc(operations, func(op *v1.Operation) bool {
			forget, ok := op.GetOp().(*v1.Operation_OperationForget)
			return op.Status == v1.OperationStatus_STATUS_SUCCESS && ok && len(forget.OperationForget.Forget) > 0
		}); index == -1 {
			return errors.New("forget not indexed")
		} else if len(operations[index].GetOp().(*v1.Operation_OperationForget).OperationForget.Forget) != 1 {
			return fmt.Errorf("expected 1 item removed in the forget operation, got %d", len(operations[index].GetOp().(*v1.Operation_OperationForget).OperationForget.Forget))
		}
		return nil
	}); err != nil {
		t.Fatalf("Couldn't find forget with 1 item removed in the operation log")
	}
}

func TestHookExecution(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	hookOutputBefore := path.Join(dir, "before.txt")
	hookOutputAfter := path.Join(dir, "after.txt")

	commandBefore := fmt.Sprintf("echo before > %s", hookOutputBefore)
	commandAfter := fmt.Sprintf("echo after > %s", hookOutputAfter)
	if runtime.GOOS == "windows" {
		commandBefore = fmt.Sprintf("echo \"before\" | Out-File -FilePath %q", hookOutputBefore)
		commandAfter = fmt.Sprintf("echo \"after\" | Out-File -FilePath %q", hookOutputAfter)
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{"--no-cache"},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "test",
				Repo: "local",
				Paths: []string{
					t.TempDir(),
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_SNAPSHOT_START,
						},
						Action: &v1.Hook_ActionCommand{
							ActionCommand: &v1.Hook_Command{
								Command: commandBefore,
							},
						},
					},
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_SNAPSHOT_END,
						},
						Action: &v1.Hook_ActionCommand{
							ActionCommand: &v1.Hook_Command{
								Command: commandAfter,
							},
						},
					},
				},
			},
		},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	go func() {
		sut.orch.Run(ctx)
	}()

	_, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "test"}))
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}

	// Wait for two hook operations to appear in the oplog
	if err := testutil.Retry(t, ctx, func() error {
		hookOps := slices.DeleteFunc(getOperations(t, sut.oplog), func(op *v1.Operation) bool {
			_, ok := op.GetOp().(*v1.Operation_OperationRunHook)
			return !ok
		})

		if len(hookOps) == 2 {
			return nil
		}
		return fmt.Errorf("expected 2 hook operations, got %d", len(hookOps))
	}); err != nil {
		t.Fatalf("Couldn't find hooks in oplog: %v", err)
	}

	// expect the hook output files to exist
	if _, err := os.Stat(hookOutputBefore); err != nil {
		t.Fatalf("hook output file before not found")
	}

	if _, err := os.Stat(hookOutputAfter); err != nil {
		t.Fatalf("hook output file after not found")
	}
}

func TestHookOnErrorHandling(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("skipping test on windows")
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{"--no-cache"},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "test-cancel",
				Repo: "local",
				Paths: []string{
					t.TempDir(),
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_SNAPSHOT_START,
						},
						Action: &v1.Hook_ActionCommand{
							ActionCommand: &v1.Hook_Command{
								Command: "exit 123",
							},
						},
						OnError: v1.Hook_ON_ERROR_CANCEL,
					},
				},
			},
			{
				Id:   "test-error",
				Repo: "local",
				Paths: []string{
					t.TempDir(),
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_SNAPSHOT_START,
						},
						Action: &v1.Hook_ActionCommand{
							ActionCommand: &v1.Hook_Command{
								Command: "exit 123",
							},
						},
						OnError: v1.Hook_ON_ERROR_FATAL,
					},
				},
			},
			{
				Id:   "test-ignore",
				Repo: "local",
				Paths: []string{
					t.TempDir(),
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_SNAPSHOT_START,
						},
						Action: &v1.Hook_ActionCommand{
							ActionCommand: &v1.Hook_Command{
								Command: "exit 123",
							},
						},
						OnError: v1.Hook_ON_ERROR_IGNORE,
					},
				},
			},
			{
				Id:   "test-retry",
				Repo: "local",
				Paths: []string{
					t.TempDir(),
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_SNAPSHOT_START,
						},
						Action: &v1.Hook_ActionCommand{
							ActionCommand: &v1.Hook_Command{
								Command: "exit 123",
							},
						},
						OnError: v1.Hook_ON_ERROR_RETRY_10MINUTES,
					},
				},
			},
		},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	go func() {
		sut.orch.Run(ctx)
	}()

	tests := []struct {
		name             string
		plan             string
		wantHookStatus   v1.OperationStatus
		wantBackupStatus v1.OperationStatus
		wantBackupError  bool
		noWaitForBackup  bool
	}{
		{
			name:             "cancel",
			plan:             "test-cancel",
			wantHookStatus:   v1.OperationStatus_STATUS_ERROR,
			wantBackupStatus: v1.OperationStatus_STATUS_USER_CANCELLED,
			wantBackupError:  true,
		},
		{
			name:             "error",
			plan:             "test-error",
			wantHookStatus:   v1.OperationStatus_STATUS_ERROR,
			wantBackupStatus: v1.OperationStatus_STATUS_ERROR,
			wantBackupError:  true,
		},
		{
			name:             "ignore",
			plan:             "test-ignore",
			wantHookStatus:   v1.OperationStatus_STATUS_ERROR,
			wantBackupStatus: v1.OperationStatus_STATUS_SUCCESS,
			wantBackupError:  false,
		},
		{
			name:             "retry",
			plan:             "test-retry",
			wantHookStatus:   v1.OperationStatus_STATUS_ERROR,
			wantBackupStatus: v1.OperationStatus_STATUS_PENDING,
			wantBackupError:  false,
			noWaitForBackup:  true,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			sut.opstore.ResetForTest(t)

			var errgroup errgroup.Group

			errgroup.Go(func() error {
				_, err := sut.handler.Backup(context.Background(), connect.NewRequest(&v1.BackupRequest{Value: tc.plan}))
				if (err != nil) != tc.wantBackupError {
					return fmt.Errorf("Backup() error = %v, wantErr %v", err, tc.wantBackupError)
				}
				return nil
			})

			if !tc.noWaitForBackup {
				if err := errgroup.Wait(); err != nil {
					t.Fatalf("%s", err.Error())
				}
			}

			// Wait for hook operation to be attempted in the oplog
			if err := testutil.Retry(t, ctx, func() error {
				hookOps := slices.DeleteFunc(getOperations(t, sut.oplog), func(op *v1.Operation) bool {
					_, ok := op.GetOp().(*v1.Operation_OperationRunHook)
					return !ok
				})
				if len(hookOps) != 1 {
					return fmt.Errorf("expected 1 hook operations, got %d", len(hookOps))
				}
				if hookOps[0].Status != tc.wantHookStatus {
					return fmt.Errorf("expected hook operation error status, got %v", hookOps[0].Status)
				}
				return nil
			}); err != nil {
				t.Fatalf("Couldn't find hook operation in oplog: %v", err)
			}

			if err := testutil.Retry(t, ctx, func() error {
				backupOps := slices.DeleteFunc(getOperations(t, sut.oplog), func(op *v1.Operation) bool {
					_, ok := op.GetOp().(*v1.Operation_OperationBackup)
					return !ok
				})
				if len(backupOps) != 1 {
					return fmt.Errorf("expected 1 backup operation, got %d", len(backupOps))
				}
				if backupOps[0].Status != tc.wantBackupStatus {
					return fmt.Errorf("expected backup operation status %v, got %v", tc.wantBackupStatus, backupOps[0].Status)
				}
				return nil
			}); err != nil {
				t.Fatalf("Failed to verify backup operation: %v", err)
			}
		})
	}
}

func TestCancelBackup(t *testing.T) {
	t.Parallel()

	// a hook is used to make the backup operation wait long enough to be cancelled
	hookCmd := "sleep 2"
	if runtime.GOOS == "windows" {
		hookCmd = "Start-Sleep -Seconds 2"
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{"--no-cache"},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "test",
				Repo: "local",
				Paths: []string{
					t.TempDir(),
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepLastN{
						PolicyKeepLastN: 1,
					},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_SNAPSHOT_START,
						},
						Action: &v1.Hook_ActionCommand{
							ActionCommand: &v1.Hook_Command{
								Command: hookCmd,
							},
						},
					},
				},
			},
		},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	go func() {
		sut.orch.Run(ctx)
	}()

	go func() {
		backupReq := &v1.BackupRequest{Value: "test"}
		_, err := sut.handler.Backup(ctx, connect.NewRequest(backupReq))
		if err != nil {
			t.Logf("Backup() error = %v", err)
		}
	}()

	// Find the in-progress backup operation ID in the oplog, waits for the task to be in progress before attempting to cancel.
	var backupOpId int64
	if err := testutil.Retry(t, ctx, func() error {
		operations := getOperations(t, sut.oplog)
		for _, op := range operations {
			if op.GetOperationBackup() != nil && op.Status == v1.OperationStatus_STATUS_INPROGRESS {
				backupOpId = op.Id
				return nil
			}
		}
		return errors.New("backup operation not found")
	}); err != nil {
		t.Fatalf("Couldn't find backup operation in oplog")
	}

	if _, err := sut.handler.Cancel(context.Background(), connect.NewRequest(&v1.CancelOperationRequest{OperationId: backupOpId})); err != nil {
		t.Errorf("Cancel() error = %v, wantErr nil", err)
	}

	// A user-initiated cancel of a running operation must be recorded as
	// STATUS_USER_CANCELLED (not STATUS_ERROR) with a display message noting
	// the cancellation was requested by the user.
	if err := testutil.Retry(t, ctx, func() error {
		if slices.IndexFunc(getOperations(t, sut.oplog), func(op *v1.Operation) bool {
			_, ok := op.GetOp().(*v1.Operation_OperationBackup)
			return op.Status == v1.OperationStatus_STATUS_USER_CANCELLED && ok &&
				strings.Contains(op.DisplayMessage, "cancelled by user request")
		}) == -1 {
			return errors.New("user-cancelled backup operation not found")
		}
		return nil
	}); err != nil {
		t.Fatalf("Couldn't find user-cancelled backup operation in oplog")
	}
}

func TestShutdownCancellationRecordsError(t *testing.T) {
	t.Parallel()

	// a hook is used to make the backup operation wait long enough to be interrupted
	hookCmd := "sleep 2"
	if runtime.GOOS == "windows" {
		hookCmd = "Start-Sleep -Seconds 2"
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{"--no-cache"},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "test",
				Repo: "local",
				Paths: []string{
					t.TempDir(),
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepLastN{
						PolicyKeepLastN: 1,
					},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_SNAPSHOT_START,
						},
						Action: &v1.Hook_ActionCommand{
							ActionCommand: &v1.Hook_Command{
								Command: hookCmd,
							},
						},
					},
				},
			},
		},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()

	orchCtx, orchCancel := context.WithCancel(ctx)
	defer orchCancel()
	orchDone := make(chan struct{})
	go func() {
		sut.orch.Run(orchCtx)
		close(orchDone)
	}()

	go func() {
		backupReq := &v1.BackupRequest{Value: "test"}
		_, err := sut.handler.Backup(ctx, connect.NewRequest(backupReq))
		if err != nil {
			t.Logf("Backup() error = %v", err)
		}
	}()

	// Wait for the backup operation to be running before simulating a shutdown.
	if err := testutil.Retry(t, ctx, func() error {
		operations := getOperations(t, sut.oplog)
		for _, op := range operations {
			if op.GetOperationBackup() != nil && op.Status == v1.OperationStatus_STATUS_INPROGRESS {
				return nil
			}
		}
		return errors.New("backup operation not found")
	}); err != nil {
		t.Fatalf("Couldn't find backup operation in oplog")
	}

	// Cancel the orchestrator's context (shutdown-style cancellation, no user
	// cancel request for the operation).
	orchCancel()
	<-orchDone

	// A shutdown-style context cancellation must keep the existing semantics:
	// the operation is recorded as STATUS_ERROR with the interruption note.
	if err := testutil.Retry(t, ctx, func() error {
		if slices.IndexFunc(getOperations(t, sut.oplog), func(op *v1.Operation) bool {
			_, ok := op.GetOp().(*v1.Operation_OperationBackup)
			return op.Status == v1.OperationStatus_STATUS_ERROR && ok &&
				strings.Contains(op.DisplayMessage, "interrupted by context cancellation or instance shutdown")
		}) == -1 {
			return errors.New("interrupted backup operation not found")
		}
		return nil
	}); err != nil {
		t.Fatalf("Couldn't find interrupted backup operation in oplog")
	}
}

func TestRestore(t *testing.T) {
	t.Parallel()

	backupDataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(backupDataDir, "findme.txt"), []byte("test data"), 0644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{"--no-cache"},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "test",
				Repo: "local",
				Paths: []string{
					backupDataDir,
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true},
				},
			},
		},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	go func() {
		sut.orch.Run(ctx)
	}()

	_, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "test"}))
	if err != nil {
		t.Fatalf("Backup() error = %v", err)
	}

	// Wait for the backup to complete.
	if err := testutil.Retry(t, ctx, func() error {
		// Check that there is a successful backup recorded in the log.
		if slices.IndexFunc(getOperations(t, sut.oplog), func(op *v1.Operation) bool {
			_, ok := op.GetOp().(*v1.Operation_OperationBackup)
			return op.Status == v1.OperationStatus_STATUS_SUCCESS && ok
		}) == -1 {
			return errors.New("Expected a backup operation")
		}
		return nil
	}); err != nil {
		t.Fatalf("Couldn't find backup operation in oplog")
	}

	// Wait for the index snapshot operation to appear in the oplog.
	var snapshotOp *v1.Operation
	if err := testutil.Retry(t, ctx, func() error {
		operations := getOperations(t, sut.oplog)
		if index := slices.IndexFunc(operations, func(op *v1.Operation) bool {
			_, ok := op.GetOp().(*v1.Operation_OperationIndexSnapshot)
			return op.Status == v1.OperationStatus_STATUS_SUCCESS && ok
		}); index != -1 {
			snapshotOp = operations[index]
			return nil
		}
		return errors.New("snapshot not indexed")
	}); err != nil {
		t.Fatalf("Couldn't find snapshot in oplog")
	}

	if snapshotOp.SnapshotId == "" {
		t.Fatalf("snapshotId must be set")
	}

	restoreTarget := t.TempDir() + "/restore"

	_, err = sut.handler.Restore(ctx, connect.NewRequest(&v1.RestoreSnapshotRequest{
		SnapshotId: snapshotOp.SnapshotId,
		PlanId:     "test",
		RepoId:     "local",
		Target:     restoreTarget,
	}))
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}

	// Wait for a restore operation to appear in the oplog.
	if err := testutil.Retry(t, ctx, func() error {
		operations := getOperations(t, sut.oplog)
		if index := slices.IndexFunc(operations, func(op *v1.Operation) bool {
			_, ok := op.GetOp().(*v1.Operation_OperationRestore)
			return op.Status == v1.OperationStatus_STATUS_SUCCESS && ok
		}); index != -1 {
			op := operations[index]
			if op.SnapshotId != snapshotOp.SnapshotId {
				t.Errorf("Snapshot ID mismatch on restore operation")
			}
			return nil
		}
		return errors.New("restore not indexed")
	}); err != nil {
		t.Fatalf("Couldn't find restore in oplog")
	}

	// Check that the restore target contains the expected file.
	var files []string
	filepath.Walk(restoreTarget, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			t.Errorf("Walk() error = %v", err)
		}
		files = append(files, path)
		return nil
	})
	t.Logf("files: %v", files)
	if !slices.ContainsFunc(files, func(s string) bool {
		return strings.HasSuffix(s, "findme.txt")
	}) {
		t.Fatalf("Expected file not found in restore target")
	}
}

func TestResolveRestoreTarget(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 3, 11, 14, 5, 9, 0, time.UTC)
	unixHome := func() (string, error) { return "/home/alice", nil }
	winHome := func() (string, error) { return `C:\Users\Alice`, nil }
	errHome := func() (string, error) { return "", errors.New("home not set") }

	tests := []struct {
		name      string
		target    string
		isWindows bool
		getHome   func() (string, error)
		want      string
		wantCode  connect.Code
	}{
		{
			name:      "unix empty uses HOME Downloads",
			target:    "",
			isWindows: false,
			getHome:   unixHome,
			want:      "/home/alice/Downloads/restic-restore-2026-03-11T14-05-09",
		},
		{
			name:      "windows empty uses USERPROFILE Downloads",
			target:    "   ",
			isWindows: true,
			getHome:   winHome,
			want:      `C:\Users\Alice\Downloads\restic-restore-2026-03-11T14-05-09`,
		},
		{
			name:      "windows empty fails when home missing",
			target:    "",
			isWindows: true,
			getHome:   errHome,
			wantCode:  connect.CodeFailedPrecondition,
		},
		{
			name:      "unix preserves /A path without mangling",
			target:    "/A/[portable]/[Internet]/Firefox-backrest-restore-12345678",
			isWindows: false,
			getHome:   unixHome,
			want:      "/A/[portable]/[Internet]/Firefox-backrest-restore-12345678",
		},
		{
			name:      "windows denormalizes restic drive path",
			target:    "/A/[portable]/[Internet]/Firefox-backrest-restore-12345678",
			isWindows: true,
			getHome:   winHome,
			want:      `A:\[portable]\[Internet]\Firefox-backrest-restore-12345678`,
		},
		{
			name:      "windows denormalizes lowercase drive path",
			target:    "/a/foo/bar",
			isWindows: true,
			getHome:   winHome,
			want:      `A:\foo\bar`,
		},
		{
			name:      "windows accepts native drive path",
			target:    `A:\[portable]\[Internet]\Firefox-backrest-restore-12345678`,
			isWindows: true,
			getHome:   winHome,
			want:      `A:\[portable]\[Internet]\Firefox-backrest-restore-12345678`,
		},
		{
			name:      "windows normalizes forward slashes in drive path",
			target:    "C:/Users/Alice/restore",
			isWindows: true,
			getHome:   winHome,
			want:      `C:\Users\Alice\restore`,
		},
		{
			name:      "windows accepts UNC backslash path",
			target:    `\\fileserver\share\restore`,
			isWindows: true,
			getHome:   winHome,
			want:      `\\fileserver\share\restore`,
		},
		{
			name:      "windows accepts UNC forward slash path",
			target:    "//fileserver/share/restore",
			isWindows: true,
			getHome:   winHome,
			want:      `\\fileserver\share\restore`,
		},
		{
			name:      "windows rejects drive-relative path",
			target:    "C:foo",
			isWindows: true,
			getHome:   winHome,
			wantCode:  connect.CodeInvalidArgument,
		},
		{
			name:      "windows rejects bare drive colon",
			target:    "C:",
			isWindows: true,
			getHome:   winHome,
			wantCode:  connect.CodeInvalidArgument,
		},
		{
			name:      "windows rejects backslash current-drive rooted path",
			target:    `\A\foo`,
			isWindows: true,
			getHome:   winHome,
			wantCode:  connect.CodeInvalidArgument,
		},
		{
			name:      "windows rejects multi-char posix root path",
			target:    "/home/user/foo",
			isWindows: true,
			getHome:   winHome,
			wantCode:  connect.CodeInvalidArgument,
		},
		{
			name:      "windows rejects relative path",
			target:    `restore\out`,
			isWindows: true,
			getHome:   winHome,
			wantCode:  connect.CodeInvalidArgument,
		},
		{
			name:      "windows rejects incomplete UNC path",
			target:    `\\fileserver`,
			isWindows: true,
			getHome:   winHome,
			wantCode:  connect.CodeInvalidArgument,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveRestoreTarget(tc.target, tc.isWindows, tc.getHome, fixedNow)
			if tc.wantCode != 0 {
				if err == nil {
					t.Fatalf("expected error code %v, got nil (result %q)", tc.wantCode, got)
				}
				if connect.CodeOf(err) != tc.wantCode {
					t.Fatalf("error code = %v, want %v (err: %v)", connect.CodeOf(err), tc.wantCode, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("resolveRestoreTarget(%q) = %q, want %q", tc.target, got, tc.want)
			}
		})
	}
}

func TestRestoreDefaultDownloadsTarget(t *testing.T) {
	// Initialize SUT before overriding HOME/USERPROFILE so resticinstaller's
	// sync.Once resolves the persistent restic binary rather than a temp dir.
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{"--no-cache"},
			},
		},
	}))

	tempHome := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", tempHome)
	} else {
		t.Setenv("HOME", tempHome)
	}

	resp, err := sut.handler.Restore(context.Background(), connect.NewRequest(&v1.RestoreSnapshotRequest{
		RepoId:     "local",
		PlanId:     "test",
		SnapshotId: strings.Repeat("a", 64),
		Target:     "",
	}))
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}

	op, err := sut.oplog.Get(resp.Msg.OperationId)
	if err != nil {
		t.Fatalf("oplog.Get() error = %v", err)
	}
	restoreOp := op.GetOperationRestore()
	if restoreOp == nil {
		t.Fatalf("expected OperationRestore, got %T", op.Op)
	}
	wantPrefix := filepath.Join(tempHome, "Downloads", "restic-restore-")
	if !strings.HasPrefix(restoreOp.Target, wantPrefix) {
		t.Errorf("OperationRestore.Target = %q, want prefix %q", restoreOp.Target, wantPrefix)
	}
}

func TestRunCommand(t *testing.T) {
	testutil.InstallZapLogger(t)
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{"--no-cache"},
			},
		},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	go func() {
		sut.orch.Run(ctx)
	}()

	res, err := sut.handler.RunCommand(ctx, connect.NewRequest(&v1.RunCommandRequest{
		RepoId:  "local",
		Command: "help",
	}))
	if err != nil {
		t.Fatalf("RunCommand() error = %v", err)
	}
	op, err := sut.oplog.Get(res.Msg.OperationId)
	if err != nil {
		t.Fatalf("Failed to find runcommand operation: %v", err)
	}

	if op.Status != v1.OperationStatus_STATUS_SUCCESS {
		t.Fatalf("Expected runcommand operation to succeed")
	}

	cmdOp := op.GetOperationRunCommand()
	if cmdOp == nil {
		t.Fatalf("Expected runcommand operation to be of type OperationRunCommand")
	}
	if cmdOp.Command != "help" {
		t.Fatalf("Expected runcommand operation to have correct command")
	}
	if cmdOp.OutputLogref == "" {
		t.Fatalf("Expected runcommand operation to have output logref")
	}

	log, err := sut.logStore.Open(cmdOp.OutputLogref)
	if err != nil {
		t.Fatalf("Failed to open log: %v", err)
	}
	defer log.Close()

	data, err := io.ReadAll(log)
	if err != nil {
		t.Fatalf("Failed to read log: %v", err)
	}
	if !strings.Contains(string(data), "Usage") {
		t.Fatalf("Expected log output to contain help text")
	}
}

func TestMultihostIndexSnapshots(t *testing.T) {
	t.Parallel()
	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()

	emptyDir := t.TempDir()
	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)

	repo1 := &v1.Repo{
		Id:       "local1",
		Guid:     repoGUID,
		Uri:      t.TempDir(),
		Password: "test",
		Flags:    []string{"--no-cache"},
	}
	repo2 := proto.Clone(repo1).(*v1.Repo)
	repo2.Id = "local2"

	plan1 := &v1.Plan{
		Id:   "test1",
		Repo: "local1",
		Paths: []string{
			emptyDir,
		},
		Schedule: &v1.Schedule{
			Schedule: &v1.Schedule_Disabled{Disabled: true},
		},
	}
	plan2 := proto.Clone(plan1).(*v1.Plan)
	plan2.Id = "test2"
	plan2.Repo = "local2"

	host1 := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test1",
		Repos: []*v1.Repo{
			repo1,
		},
		Plans: []*v1.Plan{
			plan1,
		},
	}))
	go func() {
		host1.orch.Run(ctx)
	}()

	host2 := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test2",
		Repos: []*v1.Repo{
			repo2,
		},
		Plans: []*v1.Plan{
			plan2,
		},
	}))
	go func() {
		host2.orch.Run(ctx)
	}()

	host1.handler.Backup(context.Background(), connect.NewRequest(&v1.BackupRequest{Value: "test1"}))
	host2.handler.Backup(context.Background(), connect.NewRequest(&v1.BackupRequest{Value: "test2"}))

	for i := 0; i < 1; i++ {
		if _, err := host1.handler.DoRepoTask(context.Background(), connect.NewRequest(&v1.DoRepoTaskRequest{RepoId: "local1", Task: v1.DoRepoTaskRequest_TASK_INDEX_SNAPSHOTS})); err != nil {
			t.Errorf("local1 sut1 DoRepoTask(TASK_INDEX_SNAPSHOTS) error = %v", err)
		}
		if _, err := host2.handler.DoRepoTask(context.Background(), connect.NewRequest(&v1.DoRepoTaskRequest{RepoId: "local2", Task: v1.DoRepoTaskRequest_TASK_INDEX_SNAPSHOTS})); err != nil {
			t.Errorf("local2 sut2 DoRepoTask(TASK_INDEX_SNAPSHOTS) error = %v", err)
		}
	}

	findSnapshotsFromInstance := func(ops []*v1.Operation, inst string) []*v1.Operation {
		output := []*v1.Operation{}
		for _, op := range ops {
			if op.GetOperationIndexSnapshot() != nil && op.InstanceId == inst {
				output = append(output, op)
			}
		}
		return output
	}

	countSnapshotOperations := func(ops []*v1.Operation) int {
		count := 0
		for _, op := range ops {
			if op.GetOperationIndexSnapshot() != nil {
				count++
			}
		}
		return count
	}

	var ops []*v1.Operation
	var ops2 []*v1.Operation
	testutil.TryNonfatal(t, ctx, func() error {
		ops = getOperations(t, host1.oplog)
		ops2 = getOperations(t, host2.oplog)
		var err error
		for _, logOps := range []struct {
			ops      []*v1.Operation
			instance string
		}{
			{ops, "test1"},
			{ops, "test2"},
			{ops2, "test1"},
			{ops2, "test2"},
		} {
			snapshotOps := findSnapshotsFromInstance(logOps.ops, logOps.instance)
			if len(snapshotOps) != 1 {
				err = multierror.Append(err, fmt.Errorf("expected exactly 1 snapshot from %s, got %d", logOps.instance, len(snapshotOps)))
			}
		}
		return err
	})

	if countSnapshotOperations(ops) != 2 {
		t.Errorf("expected exactly 2 snapshot operation in sut1 log, got %d", countSnapshotOperations(ops))
	}
	if countSnapshotOperations(ops2) != 2 {
		t.Errorf("expected exactly 2 snapshot operation in sut2 log, got %d", countSnapshotOperations(ops2))
	}
}

type systemUnderTest struct {
	handler   *BackrestHandler
	uiHandler *BackrestUIHandler
	oplog     *oplog.OpLog
	opstore   *sqlitestore.SqliteStore
	orch      *orchestrator.Orchestrator
	logStore  *logstore.LogStore
	config    *v1.Config
}

func createSystemUnderTest(t *testing.T, config *config.ConfigManager, opts ...HandlerOption) systemUnderTest {
	dir := t.TempDir()

	cfg, err := config.Get()
	if err != nil {
		t.Fatalf("Failed to get config: %v", err)
	}
	peerStateManager := syncapi.NewInMemoryPeerStateManager()
	resticBin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		t.Fatalf("Failed to find or install restic binary: %v", err)
	}
	opstore, err := sqlitestore.NewSqliteStore(filepath.Join(dir, "oplog.sqlite"))
	if err != nil {
		t.Fatalf("Failed to create opstore: %v", err)
	}
	t.Cleanup(func() { opstore.Close() })
	oplog, err := oplog.NewOpLog(opstore)
	if err != nil {
		t.Fatalf("Failed to create oplog: %v", err)
	}
	logStore, err := logstore.NewLogStore(filepath.Join(dir, "tasklogs"))
	if err != nil {
		t.Fatalf("Failed to create log store: %v", err)
	}
	t.Cleanup(func() { logStore.Close() })
	orch, err := orchestrator.NewOrchestrator(
		resticBin, config, oplog, logStore,
	)
	if err != nil {
		t.Fatalf("Failed to create orchestrator: %v", err)
	}

	for _, repo := range cfg.Repos {
		if repo.GetGuid() == "" {
			continue
		}
		rorch, err := orch.GetRepoOrchestrator(repo.Id)
		if err != nil {
			t.Fatalf("Failed to get repo %s: %v", repo.Id, err)
		}

		if err := rorch.Init(context.Background(), nil); err != nil {
			t.Fatalf("Failed to init repo %s: %v", repo.Id, err)
		}
	}

	h := NewBackrestHandler(config, peerStateManager, orch, oplog, logStore, opts...)
	uiH := NewBackrestUIHandler(config, orch, oplog, h.dockerProvider)

	return systemUnderTest{
		handler:   h,
		uiHandler: uiH,
		oplog:     oplog,
		opstore:   opstore,
		orch:      orch,
		logStore:  logStore,
		config:    cfg,
	}
}

func getOperations(t *testing.T, log *oplog.OpLog) []*v1.Operation {
	operations := []*v1.Operation{}
	if err := log.Query(oplog.SelectAll, func(op *v1.Operation) error {
		operations = append(operations, op)
		return nil
	}); err != nil {
		t.Fatalf("Failed to read oplog: %v", err)
	}
	return operations
}

func TestAddRepo_PreservesRepoFlags(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		flags []string
	}{
		{
			name:  "space-separated --option sftp.args with -i @ and spaced path",
			flags: []string{"--no-cache", `--option sftp.args='-oBatchMode=yes -i @"/tmp/my keys/id_ed25519"'`},
		},
		{
			name:  "equals --option=sftp.args with -i @ and unspaced double quote",
			flags: []string{"--no-cache", `--option=sftp.args='-oBatchMode=yes -i @/root/.ssh/id_ed25519"'`},
		},
		{
			name:  "short -o sftp.args with inner double quotes",
			flags: []string{"--no-cache", `-o sftp.args='-i "/path/key"'`},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
				Modno:    1,
				Instance: "test",
			}))

			repoDir := filepath.Join(t.TempDir(), "repo")
			reqRepo := &v1.Repo{
				Id:       "sftp-flags-repo",
				Uri:      repoDir,
				Password: "secret",
				Flags:    slices.Clone(tt.flags),
			}
			origRepo := proto.Clone(reqRepo).(*v1.Repo)

			cfgResp, err := sut.handler.AddRepo(context.Background(), connect.NewRequest(&v1.AddRepoRequest{
				Repo: reqRepo,
			}))
			if err != nil {
				t.Fatalf("AddRepo() error = %v", err)
			}
			if len(cfgResp.Msg.Repos) != 1 {
				t.Fatalf("expected 1 repo, got %d", len(cfgResp.Msg.Repos))
			}
			if !slices.Equal(cfgResp.Msg.Repos[0].Flags, tt.flags) {
				t.Fatalf("saved Flags = %#v, want %#v", cfgResp.Msg.Repos[0].Flags, tt.flags)
			}
			if !proto.Equal(reqRepo, origRepo) {
				t.Fatalf("AddRepo mutated caller req.Msg.Repo: got %+v, want %+v", reqRepo, origRepo)
			}
		})
	}
}

// TestAddRepo_BumpsModno verifies that AddRepo advances the config modno, both when
// it adds a repo and when it edits one. Otherwise a SetConfig that still carries the
// modno from before the AddRepo is accepted and silently drops the change.
func TestAddRepo_BumpsModno(t *testing.T) {
	t.Parallel()

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Modno:    1,
		Instance: "test",
	}))
	ctx := context.Background()

	// Another tab or API client loads the config before the repo is added.
	stale, err := sut.handler.GetConfig(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetConfig() error = %v", err)
	}

	repo := &v1.Repo{
		Id:       "local",
		Uri:      filepath.Join(t.TempDir(), "repo"),
		Password: "test",
	}
	added, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{Repo: repo}))
	if err != nil {
		t.Fatalf("AddRepo() error = %v", err)
	}
	if added.Msg.Modno <= stale.Msg.Modno {
		t.Errorf("AddRepo() modno = %d, want > %d", added.Msg.Modno, stale.Msg.Modno)
	}

	// Saving the stale copy must be rejected, like any other out-of-date SetConfig.
	_, err = sut.handler.SetConfig(ctx, connect.NewRequest(stale.Msg))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("SetConfig() with the pre-AddRepo modno: error = %v, want code %v", err, connect.CodeFailedPrecondition)
	}
	got, err := sut.handler.GetConfig(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetConfig() error = %v", err)
	}
	if len(got.Msg.Repos) != 1 {
		t.Fatalf("config has %d repos after the stale SetConfig, want 1", len(got.Msg.Repos))
	}

	// Editing the repo goes through AddRepo too and must bump the modno as well.
	edit := proto.Clone(repo).(*v1.Repo)
	edit.Flags = []string{"--no-cache"}
	edited, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{Repo: edit}))
	if err != nil {
		t.Fatalf("AddRepo() on the existing repo error = %v", err)
	}
	if edited.Msg.Modno <= got.Msg.Modno {
		t.Errorf("AddRepo() on the existing repo modno = %d, want > %d", edited.Msg.Modno, got.Msg.Modno)
	}
}

// TestGetSummaryDashboardOverdue verifies that day buckets are flagged overdue once the
// gap since the last good backup exceeds the plan schedule's nominal period plus grace.
func TestGetSummaryDashboardOverdue(t *testing.T) {
	t.Parallel()

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{Id: "local", Guid: repoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
		},
		Plans: []*v1.Plan{
			{Id: "test", Repo: "local", Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 7}}},
		},
	}))

	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	dayMs := func(daysAgo int) int64 { return midnight.AddDate(0, 0, -daysAgo).Add(12 * time.Hour).UnixMilli() }
	bucketMs := func(daysAgo int) int64 { return midnight.AddDate(0, 0, -daysAgo).UnixMilli() }

	// Weekly cadence kept between day-25 and day-18, then the plan stalls. Allowed
	// staleness is 7d * 1.25 = 8.75d, so the plan goes overdue during day-9 at 06:00.
	var flowID int64
	addBackup := func(daysAgo int) {
		flowID++
		start := dayMs(daysAgo)
		if err := sut.oplog.Add(&v1.Operation{
			InstanceId:      "test",
			RepoId:          "local",
			RepoGuid:        repoGUID,
			PlanId:          "test",
			FlowId:          flowID,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: start,
			UnixTimeEndMs:   start + 60*1000,
			Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		}); err != nil {
			t.Fatalf("failed to add operation: %v", err)
		}
	}
	addBackup(25)
	addBackup(18)

	resp, err := sut.uiHandler.GetSummaryDashboard(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard() error = %v", err)
	}
	if len(resp.Msg.PlanSummaries) != 1 {
		t.Fatalf("expected 1 plan summary, got %d", len(resp.Msg.PlanSummaries))
	}
	summary := resp.Msg.PlanSummaries[0]

	// The strip starts at the oldest backup day: 26 buckets from day-25 through today.
	if len(summary.HistoryLast_30Days) != 26 {
		t.Fatalf("expected 26 history buckets, got %d", len(summary.HistoryLast_30Days))
	}
	overdueFor := func(daysAgo int) bool {
		want := bucketMs(daysAgo)
		for _, b := range summary.HistoryLast_30Days {
			if b.TimestampMs == want {
				return b.Overdue
			}
		}
		t.Fatalf("no bucket for %d days ago (ts %d)", daysAgo, want)
		return false
	}

	for _, daysAgo := range []int{25, 18, 15, 10} {
		if overdueFor(daysAgo) {
			t.Errorf("day-%d should not be overdue", daysAgo)
		}
	}
	for _, daysAgo := range []int{9, 5, 0} {
		if !overdueFor(daysAgo) {
			t.Errorf("day-%d should be overdue", daysAgo)
		}
	}
}

// TestGetSummaryDashboardDispatch verifies the single-pass summary correctly routes
// interleaved operations from multiple plans: plan summaries stay isolated while the
// shared repo summary aggregates both.
func TestGetSummaryDashboardDispatch(t *testing.T) {
	t.Parallel()

	repoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{Id: "local", Guid: repoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
		},
		Plans: []*v1.Plan{
			{Id: "plan-a", Repo: "local", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}},
			{Id: "plan-b", Repo: "local", Paths: []string{t.TempDir()}, Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}},
		},
	}))

	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	dayMs := func(daysAgo int) int64 { return midnight.AddDate(0, 0, -daysAgo).Add(12 * time.Hour).UnixMilli() }

	var flowID int64
	addBackup := func(planID string, daysAgo int, status v1.OperationStatus, dataAdded int64) {
		flowID++
		start := dayMs(daysAgo)
		if err := sut.oplog.Add(&v1.Operation{
			InstanceId:      "test",
			RepoId:          "local",
			RepoGuid:        repoGUID,
			PlanId:          planID,
			FlowId:          flowID,
			Status:          status,
			UnixTimeStartMs: start,
			UnixTimeEndMs:   start + 60*1000,
			Op: &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{
				LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
					Summary: &v1.BackupProgressSummary{DataAdded: dataAdded, TotalBytesProcessed: dataAdded * 10},
				}},
			}},
		}); err != nil {
			t.Fatalf("failed to add operation: %v", err)
		}
	}
	// Interleave the two plans' backups.
	addBackup("plan-a", 3, v1.OperationStatus_STATUS_SUCCESS, 100)
	addBackup("plan-b", 2, v1.OperationStatus_STATUS_ERROR, 0)
	addBackup("plan-a", 1, v1.OperationStatus_STATUS_SUCCESS, 30)
	addBackup("plan-b", 0, v1.OperationStatus_STATUS_SUCCESS, 7)

	resp, err := sut.uiHandler.GetSummaryDashboard(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard() error = %v", err)
	}

	bySummaryID := func(summaries []*v1.SummaryDashboardResponse_Summary, id string) *v1.SummaryDashboardResponse_Summary {
		for _, s := range summaries {
			if s.Id == id {
				return s
			}
		}
		t.Fatalf("no summary with id %q", id)
		return nil
	}

	planA := bySummaryID(resp.Msg.PlanSummaries, "plan-a")
	if planA.BackupsSuccessLast_30Days != 2 || planA.BackupsFailed_30Days != 0 {
		t.Errorf("plan-a: expected 2 successes / 0 failures, got %d / %d",
			planA.BackupsSuccessLast_30Days, planA.BackupsFailed_30Days)
	}
	if planA.BytesAddedLast_30Days != 130 {
		t.Errorf("plan-a: expected 130 bytes added, got %d", planA.BytesAddedLast_30Days)
	}

	planB := bySummaryID(resp.Msg.PlanSummaries, "plan-b")
	if planB.BackupsSuccessLast_30Days != 1 || planB.BackupsFailed_30Days != 1 {
		t.Errorf("plan-b: expected 1 success / 1 failure, got %d / %d",
			planB.BackupsSuccessLast_30Days, planB.BackupsFailed_30Days)
	}

	// The shared repo aggregates both plans' backups.
	repo := bySummaryID(resp.Msg.RepoSummaries, "local")
	if repo.BackupsSuccessLast_30Days != 3 || repo.BackupsFailed_30Days != 1 {
		t.Errorf("repo: expected 3 successes / 1 failure, got %d / %d",
			repo.BackupsSuccessLast_30Days, repo.BackupsFailed_30Days)
	}
	if repo.BytesAddedLast_30Days != 137 {
		t.Errorf("repo: expected 137 bytes added, got %d", repo.BytesAddedLast_30Days)
	}
	// protected_bytes reflects the newest good backup seen by each summary.
	if planA.ProtectedBytes != 300 || repo.ProtectedBytes != 70 {
		t.Errorf("expected protected bytes plan-a=300 repo=70, got %d / %d",
			planA.ProtectedBytes, repo.ProtectedBytes)
	}
}

func TestForgetPolicyKeepAllEndToEnd(t *testing.T) {
	t.Parallel()

	hookSentinel := filepath.Join(t.TempDir(), "forget_error_hook.txt")
	errorCmd := fmt.Sprintf("echo err > %s", hookSentinel)
	if runtime.GOOS == "windows" {
		errorCmd = fmt.Sprintf("echo \"err\" | Out-File -FilePath %q", hookSentinel)
	}

	backupDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(backupDir, "data.txt"), []byte("hello"), 0644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id:       "local",
				Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
				Uri:      t.TempDir(),
				Password: "test",
				Flags:    []string{"--no-cache"},
				ForgetPolicy: &v1.ForgetPolicy{
					Schedule: &v1.Schedule{
						Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1},
					},
					Retention: &v1.RetentionPolicy{
						Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true},
					},
				},
				Hooks: []*v1.Hook{
					{
						Conditions: []v1.Hook_Condition{
							v1.Hook_CONDITION_FORGET_ERROR,
							v1.Hook_CONDITION_ANY_ERROR,
						},
						Action: &v1.Hook_ActionCommand{
							ActionCommand: &v1.Hook_Command{
								Command: errorCmd,
							},
						},
					},
				},
			},
		},
		Plans: []*v1.Plan{
			{
				Id:   "test",
				Repo: "local",
				Paths: []string{
					backupDir,
				},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
				Retention: &v1.RetentionPolicy{
					Policy: &v1.RetentionPolicy_PolicyKeepAll{PolicyKeepAll: true},
				},
			},
		},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()

	go func() {
		sut.orch.Run(ctx)
	}()

	// Create 2 snapshots so any non-keep-all forget would have snapshots to inspect.
	for i := 0; i < 2; i++ {
		if _, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "test"})); err != nil {
			t.Fatalf("Backup() %d error = %v", i, err)
		}
	}

	if err := testutil.Retry(t, ctx, func() error {
		var indexed int
		for _, op := range getOperations(t, sut.oplog) {
			if _, ok := op.GetOp().(*v1.Operation_OperationIndexSnapshot); ok && op.Status == v1.OperationStatus_STATUS_SUCCESS {
				indexed++
			}
		}
		if indexed < 2 {
			return fmt.Errorf("waiting for 2 indexed snapshots, got %d", indexed)
		}
		return nil
	}); err != nil {
		t.Fatalf("backups did not finish indexing: %v", err)
	}

	// Trigger repo-level forget (ScheduledForgetTask) and plan-level forget (OneoffForgetTask).
	repoForgetResp, err := sut.handler.DoRepoTask(ctx, connect.NewRequest(&v1.DoRepoTaskRequest{
		RepoId: "local",
		Task:   v1.DoRepoTaskRequest_TASK_FORGET,
	}))
	if err != nil {
		t.Fatalf("DoRepoTask(TASK_FORGET) error = %v", err)
	}

	planForgetResp, err := sut.handler.Forget(ctx, connect.NewRequest(&v1.ForgetRequest{
		RepoId: "local",
		PlanId: "test",
	}))
	if err != nil {
		t.Fatalf("Forget() error = %v", err)
	}

	waitSuccess := func(opID int64, label string) {
		if err := testutil.Retry(t, ctx, func() error {
			op, err := sut.oplog.Get(opID)
			if err != nil {
				return err
			}
			if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_INPROGRESS {
				return fmt.Errorf("%s operation %d still %v", label, opID, op.Status)
			}
			if op.Status != v1.OperationStatus_STATUS_SUCCESS {
				t.Fatalf("%s operation %d failed with status %v: %s", label, opID, op.Status, op.DisplayMessage)
			}
			forgetOp := op.GetOperationForget()
			if forgetOp == nil {
				t.Fatalf("%s operation %d missing OperationForget", label, opID)
			}
			if len(forgetOp.Forget) != 0 {
				t.Fatalf("%s removed %d snapshots, want 0", label, len(forgetOp.Forget))
			}
			return nil
		}); err != nil {
			t.Fatalf("waiting for %s operation %d: %v", label, opID, err)
		}
	}

	waitSuccess(repoForgetResp.Msg.OperationId, "repo forget")
	waitSuccess(planForgetResp.Msg.OperationId, "plan forget")

	if _, err := os.Stat(hookSentinel); err == nil {
		t.Fatalf("forget error hook fired unexpectedly (sentinel %q exists)", hookSentinel)
	} else if !os.IsNotExist(err) {
		t.Fatalf("stat hook sentinel: %v", err)
	}

	repoOrch, err := sut.orch.GetRepoOrchestrator("local")
	if err != nil {
		t.Fatalf("GetRepoOrchestrator() error = %v", err)
	}
	snaps, err := repoOrch.Snapshots(ctx)
	if err != nil {
		t.Fatalf("Snapshots() error = %v", err)
	}
	if len(snaps) != 2 {
		t.Fatalf("expected 2 snapshots preserved, got %d", len(snaps))
	}
}

func scheduleBlockingOrchestratorTask(t *testing.T, orch *orchestrator.Orchestrator, repo *v1.Repo) (started <-chan struct{}, release func()) {
	t.Helper()
	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var closeOnce sync.Once
	releaseFn := func() {
		closeOnce.Do(func() { close(releaseCh) })
	}

	blocker := &tasks.GenericOneoffTask{
		BaseTask: tasks.BaseTask{
			TaskType:   "blocker",
			TaskName:   "test blocker task",
			TaskRepo:   repo,
			TaskPlanID: tasks.PlanForSystemTasks,
		},
		RunAt: time.Now().Add(-time.Second),
		Do: func(ctx context.Context, st tasks.ScheduledTask, runner tasks.TaskRunner) error {
			close(startedCh)
			select {
			case <-releaseCh:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	if _, err := orch.ScheduleTask(blocker, tasks.TaskPriorityInteractive+100); err != nil {
		t.Fatalf("ScheduleTask(blocker): %v", err)
	}
	return startedCh, releaseFn
}

func waitForPendingBackupOpID(t *testing.T, ctx context.Context, log *oplog.OpLog, planID string) int64 {
	t.Helper()
	var opID int64
	if err := testutil.Retry(t, ctx, func() error {
		for _, op := range getOperations(t, log) {
			if op.GetOperationBackup() != nil && op.PlanId == planID && op.Status == v1.OperationStatus_STATUS_PENDING {
				opID = op.Id
				return nil
			}
		}
		return errors.New("pending backup operation not found")
	}); err != nil {
		t.Fatalf("timed out waiting for pending backup operation for plan %q: %v", planID, err)
	}
	return opID
}

func TestBackupSurvivesConfigChangeAndClockJump(t *testing.T) {
	t.Parallel()

	backupDataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(backupDataDir, "file.txt"), []byte("hello"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	repo := &v1.Repo{
		Id:       "local",
		Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
		Uri:      t.TempDir(),
		Password: "test",
		Flags:    []string{"--no-cache"},
	}
	planTest := &v1.Plan{
		Id:       "test",
		Repo:     "local",
		Paths:    []string{backupDataDir},
		Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
		Retention: &v1.RetentionPolicy{
			Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 10},
		},
	}
	planOther := &v1.Plan{
		Id:       "other",
		Repo:     "local",
		Paths:    []string{backupDataDir},
		Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24}},
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1,
		Instance: "test",
		Repos:    []*v1.Repo{repo},
		Plans:    []*v1.Plan{planTest, planOther},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	orchDone := make(chan struct{})
	go func() {
		defer close(orchDone)
		sut.orch.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-orchDone
	})

	started, release := scheduleBlockingOrchestratorTask(t, sut.orch, repo)
	defer release()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatalf("blocker task never started")
	}

	backupErrCh := make(chan error, 1)
	go func() {
		_, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "test"}))
		backupErrCh <- err
	}()

	backupOpID := waitForPendingBackupOpID(t, ctx, sut.oplog, "test")

	// Update config removing the unrelated "other" plan, then also trigger a queue reset
	// simulating a clock jump.
	cfgResp, err := sut.handler.GetConfig(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	updatedCfg := proto.Clone(cfgResp.Msg).(*v1.Config)
	updatedCfg.Plans = []*v1.Plan{planTest}
	if _, err := sut.handler.SetConfig(ctx, connect.NewRequest(updatedCfg)); err != nil {
		t.Fatalf("SetConfig: %v", err)
	}
	if err := testutil.Retry(t, ctx, func() error {
		if got := len(sut.orch.Config().GetPlans()); got != 1 {
			return fmt.Errorf("expected orchestrator config to have 1 plan, got %d", got)
		}
		return nil
	}); err != nil {
		t.Fatalf("timed out waiting for orchestrator to apply SetConfig: %v", err)
	}
	if err := sut.orch.ScheduleDefaultTasks(sut.orch.Config()); err != nil {
		t.Fatalf("ScheduleDefaultTasks: %v", err)
	}

	// Ensure the queued one-off backup op was not deleted.
	if op, err := sut.oplog.Get(backupOpID); err != nil {
		t.Fatalf("oplog.Get(%d): %v", backupOpID, err)
	} else if op.Status != v1.OperationStatus_STATUS_PENDING {
		t.Fatalf("expected pending backup op to remain STATUS_PENDING, got %v", op.Status)
	}

	// Unblock orchestrator and verify Backup RPC returns nil.
	release()
	select {
	case err := <-backupErrCh:
		if err != nil {
			t.Fatalf("Backup() error = %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for Backup() to return")
	}

	op, err := sut.oplog.Get(backupOpID)
	if err != nil {
		t.Fatalf("oplog.Get(%d): %v", backupOpID, err)
	}
	if op.Status != v1.OperationStatus_STATUS_SUCCESS {
		t.Fatalf("expected backup op %d to succeed, got %v", backupOpID, op.Status)
	}
}

func TestBackupReturnsErrorWhenPlanDeletedWhileQueued(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{
		Id:       "local",
		Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
		Uri:      t.TempDir(),
		Password: "test",
		Flags:    []string{"--no-cache"},
	}
	planTest := &v1.Plan{
		Id:       "test",
		Repo:     "local",
		Paths:    []string{t.TempDir()},
		Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1,
		Instance: "test",
		Repos:    []*v1.Repo{repo},
		Plans:    []*v1.Plan{planTest},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	orchDone := make(chan struct{})
	go func() {
		defer close(orchDone)
		sut.orch.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-orchDone
	})

	started, release := scheduleBlockingOrchestratorTask(t, sut.orch, repo)
	defer release()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatalf("blocker task never started")
	}

	backupErrCh := make(chan error, 1)
	go func() {
		_, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "test"}))
		backupErrCh <- err
	}()

	backupOpID := waitForPendingBackupOpID(t, ctx, sut.oplog, "test")

	// Delete plan "test" while the backup is still queued behind the blocker.
	cfgResp, err := sut.handler.GetConfig(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	updatedCfg := proto.Clone(cfgResp.Msg).(*v1.Config)
	updatedCfg.Plans = nil
	if _, err := sut.handler.SetConfig(ctx, connect.NewRequest(updatedCfg)); err != nil {
		t.Fatalf("SetConfig: %v", err)
	}

	// Backup RPC must return promptly without waiting for the blocker to finish.
	select {
	case err := <-backupErrCh:
		if err == nil {
			t.Fatalf("expected Backup() error when plan deleted, got nil")
		}
		if !errors.Is(err, tasks.TaskCancelledError{}) || !errors.Is(err, orchestrator.ErrPlanNotFound) {
			t.Fatalf("expected TaskCancelledError wrapping ErrPlanNotFound, got %v", err)
		}
		if code := connect.CodeOf(err); code != connect.CodeNotFound {
			t.Fatalf("expected connect.CodeNotFound, got %v", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Backup() hung instead of returning when queued plan was deleted")
	}

	op, err := sut.oplog.Get(backupOpID)
	if err != nil {
		t.Fatalf("oplog.Get(%d): %v", backupOpID, err)
	}
	if op.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
		t.Fatalf("expected STATUS_SYSTEM_CANCELLED, got %v", op.Status)
	}
}

func TestBackupReturnsPromptlyOnContextCancel(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{
		Id:       "local",
		Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
		Uri:      t.TempDir(),
		Password: "test",
		Flags:    []string{"--no-cache"},
	}
	planTest := &v1.Plan{
		Id:       "test",
		Repo:     "local",
		Paths:    []string{t.TempDir()},
		Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1,
		Instance: "test",
		Repos:    []*v1.Repo{repo},
		Plans:    []*v1.Plan{planTest},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	orchDone := make(chan struct{})
	go func() {
		defer close(orchDone)
		sut.orch.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-orchDone
	})

	started, release := scheduleBlockingOrchestratorTask(t, sut.orch, repo)
	defer release()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatalf("blocker task never started")
	}

	reqCtx, reqCancel := context.WithCancel(ctx)
	backupErrCh := make(chan error, 1)
	go func() {
		_, err := sut.handler.Backup(reqCtx, connect.NewRequest(&v1.BackupRequest{Value: "test"}))
		backupErrCh <- err
	}()

	backupOpID := waitForPendingBackupOpID(t, ctx, sut.oplog, "test")

	reqCancel()
	select {
	case err := <-backupErrCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Backup() hung after request context cancellation")
	}

	// Release blocker and ensure the late completion of the backup runs cleanly without blocking.
	release()
	if err := testutil.Retry(t, ctx, func() error {
		op, err := sut.oplog.Get(backupOpID)
		if err != nil {
			return err
		}
		if op.Status != v1.OperationStatus_STATUS_SUCCESS {
			return fmt.Errorf("expected STATUS_SUCCESS, got %v", op.Status)
		}
		return nil
	}); err != nil {
		t.Fatalf("expected background backup to complete cleanly: %v", err)
	}
}

func TestBackupReturnsPromptlyWhenQueuedTaskCancelled(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{
		Id:       "local",
		Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
		Uri:      t.TempDir(),
		Password: "test",
		Flags:    []string{"--no-cache"},
	}
	planTest := &v1.Plan{
		Id:       "test",
		Repo:     "local",
		Paths:    []string{t.TempDir()},
		Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1,
		Instance: "test",
		Repos:    []*v1.Repo{repo},
		Plans:    []*v1.Plan{planTest},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	orchDone := make(chan struct{})
	go func() {
		defer close(orchDone)
		sut.orch.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-orchDone
	})

	started, release := scheduleBlockingOrchestratorTask(t, sut.orch, repo)
	defer release()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatalf("blocker task never started")
	}

	backupErrCh := make(chan error, 1)
	go func() {
		_, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "test"}))
		backupErrCh <- err
	}()

	backupOpID := waitForPendingBackupOpID(t, ctx, sut.oplog, "test")

	if _, err := sut.handler.Cancel(ctx, connect.NewRequest(&v1.CancelOperationRequest{OperationId: backupOpID})); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	select {
	case err := <-backupErrCh:
		if !errors.Is(err, tasks.TaskCancelledError{}) {
			t.Fatalf("expected TaskCancelledError, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Backup() hung after Cancel of queued task")
	}

	op, err := sut.oplog.Get(backupOpID)
	if err != nil {
		t.Fatalf("oplog.Get(%d): %v", backupOpID, err)
	}
	if op.Status != v1.OperationStatus_STATUS_USER_CANCELLED {
		t.Fatalf("expected STATUS_USER_CANCELLED, got %v", op.Status)
	}
}

func TestBackupReturnsPromptlyOnOrchestratorShutdown(t *testing.T) {
	t.Parallel()

	repo := &v1.Repo{
		Id:       "local",
		Guid:     cryptoutil.MustRandomID(cryptoutil.DefaultIDBits),
		Uri:      t.TempDir(),
		Password: "test",
		Flags:    []string{"--no-cache"},
	}
	planTest := &v1.Plan{
		Id:       "test",
		Repo:     "local",
		Paths:    []string{t.TempDir()},
		Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1,
		Instance: "test",
		Repos:    []*v1.Repo{repo},
		Plans:    []*v1.Plan{planTest},
	}))

	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	orchCtx, orchCancel := context.WithCancel(ctx)
	defer orchCancel()

	orchDone := make(chan struct{})
	go func() {
		defer close(orchDone)
		sut.orch.Run(orchCtx)
	}()

	started, release := scheduleBlockingOrchestratorTask(t, sut.orch, repo)
	defer release()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatalf("blocker task never started")
	}

	backupErrCh := make(chan error, 1)
	go func() {
		// Use context.Background() so Backup only unblocks via orchestrator shutdown callback.
		_, err := sut.handler.Backup(context.Background(), connect.NewRequest(&v1.BackupRequest{Value: "test"}))
		backupErrCh <- err
	}()

	backupOpID := waitForPendingBackupOpID(t, ctx, sut.oplog, "test")

	// Shut down orchestrator while backupOpID is still queued behind the blocker.
	orchCancel()
	select {
	case <-orchDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("orchestrator Run did not exit on shutdown")
	}

	select {
	case err := <-backupErrCh:
		if !errors.Is(err, tasks.TaskCancelledError{}) || !errors.Is(err, orchestrator.ErrOrchestratorStopped) {
			t.Fatalf("expected TaskCancelledError wrapping ErrOrchestratorStopped, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Backup() hung after orchestrator shutdown")
	}

	op, err := sut.oplog.Get(backupOpID)
	if err != nil {
		t.Fatalf("oplog.Get(%d): %v", backupOpID, err)
	}
	if op.Status != v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
		t.Fatalf("expected STATUS_SYSTEM_CANCELLED, got %v", op.Status)
	}

	// Scheduling new Backup / Forget / DoRepoTask / Restore with a cancelled context fails promptly.
	cancelledCtx, cancelReq := context.WithCancel(context.Background())
	cancelReq()
	if _, err := sut.handler.Backup(cancelledCtx, connect.NewRequest(&v1.BackupRequest{Value: "test"})); !errors.Is(err, context.Canceled) {
		t.Fatalf("Backup(cancelledCtx): expected context.Canceled, got %v", err)
	}
	if _, err := sut.handler.Forget(cancelledCtx, connect.NewRequest(&v1.ForgetRequest{RepoId: "local", PlanId: "test"})); !errors.Is(err, context.Canceled) {
		t.Fatalf("Forget(cancelledCtx): expected context.Canceled, got %v", err)
	}
	if _, err := sut.handler.DoRepoTask(cancelledCtx, connect.NewRequest(&v1.DoRepoTaskRequest{RepoId: "local", Task: v1.DoRepoTaskRequest_TASK_CHECK})); !errors.Is(err, context.Canceled) {
		t.Fatalf("DoRepoTask(cancelledCtx): expected context.Canceled, got %v", err)
	}
	if _, err := sut.handler.Restore(cancelledCtx, connect.NewRequest(&v1.RestoreSnapshotRequest{RepoId: "local", PlanId: "test", SnapshotId: "abc", Target: filepath.Join(t.TempDir(), "out")})); !errors.Is(err, context.Canceled) {
		t.Fatalf("Restore(cancelledCtx): expected context.Canceled, got %v", err)
	}
}

func TestGeneratePairingToken(t *testing.T) {
	t.Parallel()

	identity, err := cryptoutil.GeneratePrivateKey()
	if err != nil {
		t.Fatalf("GeneratePrivateKey() error = %v", err)
	}

	tests := []struct {
		name        string
		permissions []*v1.Multihost_Permission
		wantCode    connect.Code
	}{
		{
			name:        "empty permissions allowed",
			permissions: nil,
		},
		{
			name: "receive shared repos with wildcard scope",
			permissions: []*v1.Multihost_Permission{
				{
					Type:   v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS,
					Scopes: []string{"*"},
				},
			},
		},
		{
			name: "receive shared repos with repo scope",
			permissions: []*v1.Multihost_Permission{
				{
					Type:   v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS,
					Scopes: []string{"repo:shared-nas", "!repo:excluded"},
				},
			},
		},
		{
			name: "read config permission",
			permissions: []*v1.Multihost_Permission{
				{
					Type:   v1.Multihost_Permission_PERMISSION_READ_CONFIG,
					Scopes: []string{"*"},
				},
			},
		},
		{
			name: "rejects unknown permission type",
			permissions: []*v1.Multihost_Permission{
				{
					Type:   v1.Multihost_Permission_PERMISSION_UNKNOWN,
					Scopes: []string{"*"},
				},
			},
			wantCode: connect.CodeInvalidArgument,
		},
		{
			name: "rejects invalid scope format",
			permissions: []*v1.Multihost_Permission{
				{
					Type:   v1.Multihost_Permission_PERMISSION_RECEIVE_SHARED_REPOS,
					Scopes: []string{"invalid-scope"},
				},
			},
			wantCode: connect.CodeInvalidArgument,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfgMgr := createConfigManager(&v1.Config{
				Version:  migrations.CurrentVersion,
				Modno:    1,
				Instance: "server-1",
				Multihost: &v1.Multihost{
					Identity: identity,
				},
			})
			sut := createSystemUnderTest(t, cfgMgr)

			resp, err := sut.handler.GeneratePairingToken(context.Background(), connect.NewRequest(&v1.GeneratePairingTokenRequest{
				Label:       "laptop",
				TtlSeconds:  3600,
				MaxUses:     1,
				Permissions: tc.permissions,
			}))
			if tc.wantCode != 0 {
				if err == nil {
					t.Fatalf("expected error with code %v, got nil", tc.wantCode)
				}
				if got := connect.CodeOf(err); got != tc.wantCode {
					t.Fatalf("expected error code %v, got %v (%v)", tc.wantCode, got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("GeneratePairingToken() error = %v", err)
			}

			parsed, err := cryptoutil.ParsePairingToken(resp.Msg.Token)
			if err != nil {
				t.Fatalf("ParsePairingToken() error = %v", err)
			}
			if parsed.KeyID != identity.Keyid || parsed.InstanceID != "server-1" {
				t.Errorf("parsed token mismatch: %+v", parsed)
			}

			cfg, err := cfgMgr.Get()
			if err != nil {
				t.Fatalf("cfgMgr.Get() error = %v", err)
			}
			if len(cfg.Multihost.PairingTokens) != 1 {
				t.Fatalf("expected 1 pairing token, got %d", len(cfg.Multihost.PairingTokens))
			}
			saved := cfg.Multihost.PairingTokens[0]
			if len(saved.Permissions) != len(tc.permissions) {
				t.Fatalf("saved permissions len = %d, want %d", len(saved.Permissions), len(tc.permissions))
			}
			for i := range tc.permissions {
				if !proto.Equal(saved.Permissions[i], tc.permissions[i]) {
					t.Errorf("saved permission[%d] = %v, want %v", i, saved.Permissions[i], tc.permissions[i])
				}
			}
		})
	}
}

func TestRepoProcessEnvPassword(t *testing.T) {
	// Cannot use t.Parallel() because subtests use t.Setenv.

	clearPasswordEnv := func(t *testing.T) {
		t.Helper()
		t.Setenv("RESTIC_PASSWORD", "")
		t.Setenv("RESTIC_PASSWORD_FILE", "")
		t.Setenv("RESTIC_PASSWORD_COMMAND", "")
	}

	t.Run("missing password everywhere fails CheckRepoExists and AddRepo", func(t *testing.T) {
		clearPasswordEnv(t)

		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
		}))

		repoDir := filepath.Join(t.TempDir(), "new-repo")
		candidate := &v1.Repo{
			Id:    "no-pw",
			Uri:   repoDir,
			Flags: []string{"--no-cache"},
		}

		ctx := context.Background()
		_, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		}))
		if err == nil {
			t.Fatalf("expected CheckRepoExists to fail when no password is configured")
		}
		if got := connect.CodeOf(err); got != connect.CodeInvalidArgument {
			t.Fatalf("CheckRepoExists code = %v, want %v (err=%v)", got, connect.CodeInvalidArgument, err)
		}
		if !strings.Contains(err.Error(), "missing repo password") {
			t.Fatalf("CheckRepoExists error = %q, expected missing repo password", err.Error())
		}

		_, err = sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		}))
		if err == nil {
			t.Fatalf("expected AddRepo to fail when no password is configured")
		}
		if got := connect.CodeOf(err); got != connect.CodeInvalidArgument {
			t.Fatalf("AddRepo code = %v, want %v (err=%v)", got, connect.CodeInvalidArgument, err)
		}
		if !strings.Contains(err.Error(), "missing repo password") {
			t.Fatalf("AddRepo error = %q, expected missing repo password", err.Error())
		}

		cfgResp, err := sut.handler.GetConfig(ctx, connect.NewRequest(&emptypb.Empty{}))
		if err != nil {
			t.Fatalf("GetConfig() error = %v", err)
		}
		if len(cfgResp.Msg.Repos) != 0 {
			t.Fatalf("expected 0 persisted repos, got %d", len(cfgResp.Msg.Repos))
		}
	})

	t.Run("RESTIC_PASSWORD in process env allows CheckRepoExists, AddRepo, and edit", func(t *testing.T) {
		clearPasswordEnv(t)
		t.Setenv("RESTIC_PASSWORD", "container-secret")

		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
		}))

		repoDir := t.TempDir()
		candidate := &v1.Repo{
			Id:    "env-repo",
			Uri:   repoDir,
			Flags: []string{"--no-cache"},
		}

		ctx := context.Background()
		existsBefore, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		}))
		if err != nil {
			t.Fatalf("CheckRepoExists() before init error = %v", err)
		}
		if existsBefore.Msg.Exists {
			t.Fatalf("expected Exists=false before init")
		}

		addedCfg, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		}))
		if err != nil {
			t.Fatalf("AddRepo() error = %v", err)
		}
		if len(addedCfg.Msg.Repos) != 1 {
			t.Fatalf("expected 1 repo after AddRepo, got %d", len(addedCfg.Msg.Repos))
		}
		saved := addedCfg.Msg.Repos[0]
		if saved.Password != "" {
			t.Errorf("expected saved repo Password to remain empty, got %q", saved.Password)
		}
		if len(saved.Guid) != 64 {
			t.Errorf("expected 64-char Guid, got %q", saved.Guid)
		}

		existsAfter, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(saved).(*v1.Repo),
		}))
		if err != nil {
			t.Fatalf("CheckRepoExists() after init error = %v", err)
		}
		if !existsAfter.Msg.Exists {
			t.Fatalf("expected Exists=true after init")
		}

		// Edit existing repo without setting an inline password.
		edited := proto.Clone(saved).(*v1.Repo)
		edited.AutoUnlock = true
		updatedCfg, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: edited,
		}))
		if err != nil {
			t.Fatalf("AddRepo() edit error = %v", err)
		}
		if !updatedCfg.Msg.Repos[0].AutoUnlock {
			t.Errorf("expected AutoUnlock=true after edit")
		}
		if updatedCfg.Msg.Repos[0].Password != "" {
			t.Errorf("expected Password to remain empty after edit, got %q", updatedCfg.Msg.Repos[0].Password)
		}

		// Wrong process env password against initialized repo must still fail CheckRepoExists.
		t.Setenv("RESTIC_PASSWORD", "wrong-secret")
		if _, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(saved).(*v1.Repo),
		})); err == nil {
			t.Fatalf("expected CheckRepoExists to fail with wrong RESTIC_PASSWORD")
		}
	})

	t.Run("RESTIC_PASSWORD_FILE in process env", func(t *testing.T) {
		clearPasswordEnv(t)
		pwFile := filepath.Join(t.TempDir(), "restic-pw")
		if err := os.WriteFile(pwFile, []byte("file-secret\n"), 0600); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		t.Setenv("RESTIC_PASSWORD_FILE", pwFile)

		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
		}))

		candidate := &v1.Repo{
			Id:    "file-env-repo",
			Uri:   t.TempDir(),
			Flags: []string{"--no-cache"},
		}
		ctx := context.Background()

		if resp, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		})); err != nil || resp.Msg.Exists {
			t.Fatalf("CheckRepoExists() before init = (%v, %v), want Exists=false, nil", resp, err)
		}
		if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		})); err != nil {
			t.Fatalf("AddRepo() error = %v", err)
		}
		if resp, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		})); err != nil || !resp.Msg.Exists {
			t.Fatalf("CheckRepoExists() after init = (%v, %v), want Exists=true, nil", resp, err)
		}
	})

	t.Run("RESTIC_PASSWORD_COMMAND in process env", func(t *testing.T) {
		clearPasswordEnv(t)
		t.Setenv("RESTIC_PASSWORD_COMMAND", "echo command-secret")

		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
		}))

		candidate := &v1.Repo{
			Id:    "cmd-env-repo",
			Uri:   t.TempDir(),
			Flags: []string{"--no-cache"},
		}
		ctx := context.Background()

		if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		})); err != nil {
			t.Fatalf("AddRepo() error = %v", err)
		}
		if resp, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		})); err != nil || !resp.Msg.Exists {
			t.Fatalf("CheckRepoExists() after init = (%v, %v), want Exists=true, nil", resp, err)
		}
	})

	t.Run("repo env clearing RESTIC_PASSWORD overrides process env", func(t *testing.T) {
		clearPasswordEnv(t)
		t.Setenv("RESTIC_PASSWORD", "container-secret")

		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
		}))

		candidate := &v1.Repo{
			Id:    "cleared-pw-repo",
			Uri:   t.TempDir(),
			Env:   []string{"RESTIC_PASSWORD="},
			Flags: []string{"--no-cache"},
		}
		ctx := context.Background()

		if _, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("expected CodeInvalidArgument from CheckRepoExists, got err=%v", err)
		}
		if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("expected CodeInvalidArgument from AddRepo, got err=%v", err)
		}
	})

	t.Run("insecure-no-password flag works without process env", func(t *testing.T) {
		clearPasswordEnv(t)

		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
		}))

		candidate := &v1.Repo{
			Id:    "nopw-flag-repo",
			Uri:   t.TempDir(),
			Flags: []string{"--no-cache", "--insecure-no-password"},
		}
		ctx := context.Background()

		if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		})); err != nil {
			t.Fatalf("AddRepo() error = %v", err)
		}
		if resp, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		})); err != nil || !resp.Msg.Exists {
			t.Fatalf("CheckRepoExists() after init = (%v, %v), want Exists=true, nil", resp, err)
		}
	})
}

// TestGetSummaryDashboardOldBackups verifies that plans and repos whose backups all predate
// the 30-day window keep 30-day totals at zero while still populating recent_backups and
// protected_bytes (as opposed to looking like they have no backups yet).
func TestGetSummaryDashboardOldBackups(t *testing.T) {
	t.Parallel()

	oldRepoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	mixedRepoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	emptyRepoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{Id: "repo-old", Guid: oldRepoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
			{Id: "repo-mixed", Guid: mixedRepoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
			{Id: "repo-empty", Guid: emptyRepoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
		},
		Plans: []*v1.Plan{
			{
				Id:       "old-unscheduled",
				Repo:     "repo-old",
				Paths:    []string{t.TempDir()},
				Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
			},
			{
				Id:       "old-then-failed",
				Repo:     "repo-mixed",
				Paths:    []string{t.TempDir()},
				Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
			},
			{
				Id:       "never-backed-up",
				Repo:     "repo-empty",
				Paths:    []string{t.TempDir()},
				Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
			},
		},
	}))

	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	dayMs := func(daysAgo int) int64 { return midnight.AddDate(0, 0, -daysAgo).Add(12 * time.Hour).UnixMilli() }

	var flowID int64
	addBackup := func(planID, repoID, repoGUID string, daysAgo int, status v1.OperationStatus, summary *v1.BackupProgressSummary) {
		flowID++
		start := dayMs(daysAgo)
		op := &v1.Operation{
			InstanceId:      "test",
			RepoId:          repoID,
			RepoGuid:        repoGUID,
			PlanId:          planID,
			FlowId:          flowID,
			Status:          status,
			UnixTimeStartMs: start,
			UnixTimeEndMs:   start + 60*1000,
		}
		backup := &v1.OperationBackup{}
		if summary != nil {
			backup.LastStatus = &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{Summary: summary}}
		}
		op.Op = &v1.Operation_OperationBackup{OperationBackup: backup}
		if err := sut.oplog.Add(op); err != nil {
			t.Fatalf("failed to add operation: %v", err)
		}
	}

	// Non-scheduled plan whose backups are all >30 days old.
	addBackup("old-unscheduled", "repo-old", oldRepoGUID, 45, v1.OperationStatus_STATUS_SUCCESS, &v1.BackupProgressSummary{DataAdded: 120, TotalBytesProcessed: 5000})
	addBackup("old-unscheduled", "repo-old", oldRepoGUID, 70, v1.OperationStatus_STATUS_SUCCESS, &v1.BackupProgressSummary{DataAdded: 300, TotalBytesProcessed: 4000})

	// Plan with a failed backup inside the 30-day window and its last good backup >30 days ago.
	addBackup("old-then-failed", "repo-mixed", mixedRepoGUID, 10, v1.OperationStatus_STATUS_ERROR, nil)
	addBackup("old-then-failed", "repo-mixed", mixedRepoGUID, 45, v1.OperationStatus_STATUS_SUCCESS, &v1.BackupProgressSummary{DataAdded: 50, TotalBytesProcessed: 2500})

	resp, err := sut.uiHandler.GetSummaryDashboard(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard() error = %v", err)
	}

	bySummaryID := func(summaries []*v1.SummaryDashboardResponse_Summary, id string) *v1.SummaryDashboardResponse_Summary {
		for _, s := range summaries {
			if s.Id == id {
				return s
			}
		}
		t.Fatalf("no summary with id %q", id)
		return nil
	}

	// old-unscheduled: 30d counts remain 0, recent_backups and protected_bytes reflect the 45d-ago backup.
	oldPlan := bySummaryID(resp.Msg.PlanSummaries, "old-unscheduled")
	if oldPlan.BackupsSuccessLast_30Days != 0 || oldPlan.BackupsFailed_30Days != 0 || oldPlan.BackupsWarningLast_30Days != 0 {
		t.Errorf("old-unscheduled: expected 0 30d counts, got success=%d failed=%d warn=%d",
			oldPlan.BackupsSuccessLast_30Days, oldPlan.BackupsFailed_30Days, oldPlan.BackupsWarningLast_30Days)
	}
	if oldPlan.BytesScannedLast_30Days != 0 || oldPlan.BytesAddedLast_30Days != 0 || oldPlan.BytesScannedAvg != 0 || oldPlan.BytesAddedAvg != 0 {
		t.Errorf("old-unscheduled: expected 0 30d byte metrics, got scanned=%d added=%d avgScanned=%d avgAdded=%d",
			oldPlan.BytesScannedLast_30Days, oldPlan.BytesAddedLast_30Days, oldPlan.BytesScannedAvg, oldPlan.BytesAddedAvg)
	}
	if oldPlan.ProtectedBytes != 5000 {
		t.Errorf("old-unscheduled: expected protected_bytes=5000, got %d", oldPlan.ProtectedBytes)
	}
	if got := len(oldPlan.RecentBackups.GetTimestampMs()); got != 2 {
		t.Fatalf("old-unscheduled: expected 2 recent_backups entries, got %d", got)
	}
	if oldPlan.RecentBackups.TimestampMs[0] != dayMs(45) || oldPlan.RecentBackups.TimestampMs[1] != dayMs(70) {
		t.Errorf("old-unscheduled: unexpected recent_backups timestamps %v", oldPlan.RecentBackups.TimestampMs)
	}
	if oldPlan.RecentBackups.Status[0] != v1.OperationStatus_STATUS_SUCCESS || oldPlan.RecentBackups.BytesAdded[0] != 120 {
		t.Errorf("old-unscheduled: unexpected latest backup status=%v bytesAdded=%d",
			oldPlan.RecentBackups.Status[0], oldPlan.RecentBackups.BytesAdded[0])
	}
	if len(oldPlan.HistoryLast_30Days) != 30 {
		t.Fatalf("old-unscheduled: expected 30 history buckets, got %d", len(oldPlan.HistoryLast_30Days))
	}
	for i, b := range oldPlan.HistoryLast_30Days {
		if len(b.StatusCounts) != 0 || b.Overdue {
			t.Errorf("old-unscheduled: expected empty non-overdue bucket[%d], got %+v", i, b)
		}
	}

	// repo-old shares the same pre-window backups.
	oldRepo := bySummaryID(resp.Msg.RepoSummaries, "repo-old")
	if oldRepo.ProtectedBytes != 5000 || len(oldRepo.RecentBackups.GetTimestampMs()) != 2 {
		t.Errorf("repo-old: expected protected_bytes=5000 and 2 recent_backups, got %d / %d",
			oldRepo.ProtectedBytes, len(oldRepo.RecentBackups.GetTimestampMs()))
	}
	if oldRepo.BackupsSuccessLast_30Days != 0 || len(oldRepo.HistoryLast_30Days) != 30 {
		t.Errorf("repo-old: expected 0 30d successes and 30 history buckets, got %d / %d",
			oldRepo.BackupsSuccessLast_30Days, len(oldRepo.HistoryLast_30Days))
	}

	// old-then-failed: latest status is ERROR (10d ago), protected_bytes still comes from 45d-ago OK backup.
	mixedPlan := bySummaryID(resp.Msg.PlanSummaries, "old-then-failed")
	if mixedPlan.BackupsFailed_30Days != 1 || mixedPlan.BackupsSuccessLast_30Days != 0 {
		t.Errorf("old-then-failed: expected 1 failure / 0 successes in 30d, got %d / %d",
			mixedPlan.BackupsFailed_30Days, mixedPlan.BackupsSuccessLast_30Days)
	}
	if mixedPlan.ProtectedBytes != 2500 {
		t.Errorf("old-then-failed: expected protected_bytes=2500 from pre-window backup, got %d", mixedPlan.ProtectedBytes)
	}
	if len(mixedPlan.RecentBackups.GetStatus()) != 2 || mixedPlan.RecentBackups.Status[0] != v1.OperationStatus_STATUS_ERROR {
		t.Errorf("old-then-failed: expected latest recent_backups status ERROR, got %v", mixedPlan.RecentBackups.GetStatus())
	}

	// never-backed-up: genuinely has no backups ever.
	emptyPlan := bySummaryID(resp.Msg.PlanSummaries, "never-backed-up")
	if emptyPlan.ProtectedBytes != 0 || len(emptyPlan.RecentBackups.GetTimestampMs()) != 0 {
		t.Errorf("never-backed-up: expected 0 protected_bytes and 0 recent_backups, got %d / %d",
			emptyPlan.ProtectedBytes, len(emptyPlan.RecentBackups.GetTimestampMs()))
	}
	if len(emptyPlan.HistoryLast_30Days) != 1 {
		t.Errorf("never-backed-up: expected 1 history bucket (today), got %d", len(emptyPlan.HistoryLast_30Days))
	}
}

// TestGetSummaryDashboardAfterForgottenSnapshotGC verifies end-to-end that running
// CollectGarbageTask after snapshots are forgotten under retention deletes the
// forgotten OperationIndexSnapshot metadata while retaining OperationBackup records
// across the 30-day window (including >100 hourly backups and the #1414 pre-window anchor).
func TestGetSummaryDashboardAfterForgottenSnapshotGC(t *testing.T) {
	t.Parallel()

	dailyRepoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	hourlyRepoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	archiveRepoGUID := cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Modno:    1234,
		Instance: "test",
		Repos: []*v1.Repo{
			{
				Id: "repo-daily", Guid: dailyRepoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"},
				ForgetPolicy: &v1.ForgetPolicy{
					Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1}},
					Retention: &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyTimeBucketed{
						PolicyTimeBucketed: &v1.RetentionPolicy_TimeBucketedCounts{Daily: 7},
					}},
				},
			},
			{Id: "repo-hourly", Guid: hourlyRepoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
			{Id: "repo-archive", Guid: archiveRepoGUID, Uri: t.TempDir(), Password: "test", Flags: []string{"--no-cache"}},
		},
		Plans: []*v1.Plan{
			{
				Id:       "daily-plan",
				Repo:     "repo-daily",
				Paths:    []string{t.TempDir()},
				Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1}},
			},
			{
				Id:       "hourly-plan",
				Repo:     "repo-hourly",
				Paths:    []string{t.TempDir()},
				Schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1}},
			},
			{
				Id:       "archive-plan",
				Repo:     "repo-archive",
				Paths:    []string{t.TempDir()},
				Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
			},
		},
	}))

	now := time.Now()
	midnight := localMidnight(now)

	var flowSeq int
	seedFlow := func(planID, repoID, repoGUID string, startMs int64, forgot bool, totalBytes int64) (int64, int64) {
		flowSeq++
		snapID := fmt.Sprintf("%064x", flowSeq)
		bOp := &v1.Operation{
			InstanceId:      "test",
			RepoId:          repoID,
			RepoGuid:        repoGUID,
			PlanId:          planID,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: startMs,
			UnixTimeEndMs:   startMs + 1000,
			SnapshotId:      snapID,
			Op: &v1.Operation_OperationBackup{
				OperationBackup: &v1.OperationBackup{
					LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
						Summary: &v1.BackupProgressSummary{
							SnapshotId:          snapID,
							TotalBytesProcessed: totalBytes,
							DataAdded:           100,
						},
					}},
				},
			},
		}
		if err := sut.oplog.Add(bOp); err != nil {
			t.Fatalf("add backup op: %v", err)
		}
		iOp := &v1.Operation{
			InstanceId:      "test",
			RepoId:          repoID,
			RepoGuid:        repoGUID,
			PlanId:          planID,
			FlowId:          bOp.FlowId,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: startMs + 1000,
			UnixTimeEndMs:   startMs + 2000,
			SnapshotId:      snapID,
			Op: &v1.Operation_OperationIndexSnapshot{
				OperationIndexSnapshot: &v1.OperationIndexSnapshot{
					Snapshot: &v1.ResticSnapshot{Id: snapID, UnixTimeMs: startMs},
					Forgot:   forgot,
				},
			},
		}
		if err := sut.oplog.Add(iOp); err != nil {
			t.Fatalf("add index snapshot op: %v", err)
		}
		return bOp.Id, iOp.Id
	}

	// Daily plan: 10 days ago through today (days 7..10 forgotten), plus a 35-day-old forgotten backup.
	oldDailyBackupID, oldDailyIdxID := seedFlow("daily-plan", "repo-daily", dailyRepoGUID, midnight.AddDate(0, 0, -35).Add(2*time.Hour).UnixMilli(), true, 1000)
	var recentDailyIdxIDs []int64
	var recentDailyForgottenBackupIDs []int64
	for daysAgo := 10; daysAgo >= 0; daysAgo-- {
		forgot := daysAgo >= 7
		bID, iID := seedFlow("daily-plan", "repo-daily", dailyRepoGUID, midnight.AddDate(0, 0, -daysAgo).Add(2*time.Hour).UnixMilli(), forgot, 2000)
		if forgot {
			recentDailyIdxIDs = append(recentDailyIdxIDs, iID)
			recentDailyForgottenBackupIDs = append(recentDailyForgottenBackupIDs, bID)
		}
	}

	// Hourly plan: 120 hourly backups (5 days), oldest 96 forgotten.
	for h := 119; h >= 0; h-- {
		ts := now.Add(-time.Duration(h) * time.Hour).UnixMilli()
		seedFlow("hourly-plan", "repo-hourly", hourlyRepoGUID, ts, h >= 24, 3000)
	}

	// Archive plan (#1414): only pre-window backups at 40d and 50d ago, both forgotten.
	archive40BackupID, archive40IdxID := seedFlow("archive-plan", "repo-archive", archiveRepoGUID, midnight.AddDate(0, 0, -40).Add(2*time.Hour).UnixMilli(), true, 4200)
	archive50BackupID, archive50IdxID := seedFlow("archive-plan", "repo-archive", archiveRepoGUID, midnight.AddDate(0, 0, -50).Add(2*time.Hour).UnixMilli(), true, 4100)

	// Run CollectGarbageTask.
	gcTask := tasks.NewCollectGarbageTask(sut.logStore)
	st, err := sut.orch.CreateUnscheduledTask(gcTask, now)
	if err != nil {
		t.Fatalf("CreateUnscheduledTask(gc): %v", err)
	}
	if err := sut.orch.RunTask(context.Background(), st); err != nil {
		t.Fatalf("RunTask(gc): %v", err)
	}

	// Verify GC outcomes in oplog.
	for _, id := range append([]int64{oldDailyBackupID, oldDailyIdxID, archive40IdxID, archive50BackupID, archive50IdxID}, recentDailyIdxIDs...) {
		if _, err := sut.oplog.Get(id); !errors.Is(err, oplog.ErrNotExist) {
			t.Errorf("expected op %d to be GC'd, got err=%v", id, err)
		}
	}
	for _, id := range recentDailyForgottenBackupIDs {
		op, err := sut.oplog.Get(id)
		if err != nil {
			t.Fatalf("expected recent forgotten backup %d to survive GC: %v", id, err)
		}
		if !op.GetOperationBackup().GetSnapshotForgot() {
			t.Errorf("expected backup %d to have SnapshotForgot=true", id)
		}
	}
	if op, err := sut.oplog.Get(archive40BackupID); err != nil || !op.GetOperationBackup().GetSnapshotForgot() {
		t.Fatalf("expected archive 40d anchor backup %d to survive with SnapshotForgot=true, op=%v err=%v", archive40BackupID, op, err)
	}

	// Call GetSummaryDashboard and verify plan & repo summaries.
	resp, err := sut.uiHandler.GetSummaryDashboard(context.Background(), connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard() error = %v", err)
	}

	findSummary := func(list []*v1.SummaryDashboardResponse_Summary, id string) *v1.SummaryDashboardResponse_Summary {
		for _, s := range list {
			if s.Id == id {
				return s
			}
		}
		t.Fatalf("missing summary %q", id)
		return nil
	}

	dailySummary := findSummary(resp.Msg.PlanSummaries, "daily-plan")
	if dailySummary.BackupsSuccessLast_30Days != 11 {
		t.Errorf("daily-plan: expected 11 30d successes, got %d", dailySummary.BackupsSuccessLast_30Days)
	}
	if len(dailySummary.HistoryLast_30Days) != 11 {
		t.Fatalf("daily-plan: expected 11 history buckets (since 35d-old backup was GC'd), got %d", len(dailySummary.HistoryLast_30Days))
	}
	for i, b := range dailySummary.HistoryLast_30Days {
		if b.Overdue {
			t.Errorf("daily-plan day %d: unexpected Overdue=true", i)
		}
		if len(b.StatusCounts) != 1 || b.StatusCounts[0].Status != v1.OperationStatus_STATUS_SUCCESS {
			t.Errorf("daily-plan day %d: expected STATUS_SUCCESS, got %+v", i, b.StatusCounts)
		}
	}

	dailyRepoSummary := findSummary(resp.Msg.RepoSummaries, "repo-daily")
	if dailyRepoSummary.BackupsSuccessLast_30Days != 11 {
		t.Errorf("repo-daily: expected 11 30d successes, got %d", dailyRepoSummary.BackupsSuccessLast_30Days)
	}
	for i, b := range dailyRepoSummary.HistoryLast_30Days {
		if b.Overdue {
			t.Errorf("repo-daily day %d: unexpected Overdue=true", i)
		}
	}

	hourlySummary := findSummary(resp.Msg.PlanSummaries, "hourly-plan")
	if hourlySummary.BackupsSuccessLast_30Days != 120 {
		t.Errorf("hourly-plan: expected 120 30d successes, got %d", hourlySummary.BackupsSuccessLast_30Days)
	}
	for i, b := range hourlySummary.HistoryLast_30Days {
		if b.Overdue {
			t.Errorf("hourly-plan day %d: unexpected Overdue=true", i)
		}
	}

	archiveSummary := findSummary(resp.Msg.PlanSummaries, "archive-plan")
	if archiveSummary.ProtectedBytes != 0 || archiveSummary.TotalSnapshots != 0 || archiveSummary.BackupsSuccessLast_30Days != 0 {
		t.Errorf("archive-plan: expected ProtectedBytes=0 TotalSnapshots=0 and 0 30d successes after all snapshots forgotten+GC'd, got %d / %d / %d",
			archiveSummary.ProtectedBytes, archiveSummary.TotalSnapshots, archiveSummary.BackupsSuccessLast_30Days)
	}
	if len(archiveSummary.RecentBackups.GetTimestampMs()) != 1 {
		t.Errorf("archive-plan: expected 1 recent_backups anchor, got %d", len(archiveSummary.RecentBackups.GetTimestampMs()))
	}
	if len(archiveSummary.HistoryLast_30Days) != 30 {
		t.Errorf("archive-plan: expected 30 history buckets from pre-window anchor, got %d", len(archiveSummary.HistoryLast_30Days))
	}
}

func TestAddRepo_PreValidationPreventsInit(t *testing.T) {
	t.Parallel()

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Modno:    1,
		Instance: "test",
	}))

	repoDir := filepath.Join(t.TempDir(), "should-not-exist")
	// Invalid config (e.g. Env missing '=') must fail validation BEFORE r.Init creates the repo directory.
	_, err := sut.handler.AddRepo(context.Background(), connect.NewRequest(&v1.AddRepoRequest{
		Repo: &v1.Repo{
			Id:       "_reserved_",
			Uri:      repoDir,
			Password: "secret",
			Env:      []string{"INVALID_ENV_NO_EQUALS"},
			Flags:    []string{"--no-cache"},
		},
	}))
	if err == nil {
		t.Fatal("expected AddRepo to fail for invalid repo ID")
	}
	if got := connect.CodeOf(err); got != connect.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument, got %v (err=%v)", got, err)
	}
	if _, statErr := os.Stat(repoDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected repoDir %s not to be initialized when validation fails (statErr=%v)", repoDir, statErr)
	}
}

func TestAddRepo_AutoInitializeAndNoMutation(t *testing.T) {
	t.Parallel()

	t.Run("AutoInitialize true succeeds, clears AutoInitialize, and does not mutate request", func(t *testing.T) {
		t.Parallel()

		cfgMgr := createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
		})
		sut := createSystemUnderTest(t, cfgMgr)

		repoDir := filepath.Join(t.TempDir(), "auto-init-repo")
		checkReqRepo := &v1.Repo{
			Id:             "auto-init-repo",
			Uri:            repoDir,
			Password:       "secret",
			AutoInitialize: true,
			Env:            []string{"Z_VAR=2", "A_VAR=1"},
			Flags:          []string{"--no-cache", `--option sftp.args='-i "/tmp/key"'`},
		}
		origCheckReq := proto.Clone(checkReqRepo).(*v1.Repo)

		existsResp, err := sut.handler.CheckRepoExists(context.Background(), connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: checkReqRepo,
		}))
		if err != nil {
			t.Fatalf("CheckRepoExists() error = %v", err)
		}
		if existsResp.Msg.Exists {
			t.Fatalf("expected Exists=false before init")
		}
		if !proto.Equal(checkReqRepo, origCheckReq) {
			t.Fatalf("CheckRepoExists mutated caller req.Msg.Repo: got %+v, want %+v", checkReqRepo, origCheckReq)
		}

		addReqRepo := proto.Clone(origCheckReq).(*v1.Repo)
		cfgResp, err := sut.handler.AddRepo(context.Background(), connect.NewRequest(&v1.AddRepoRequest{
			Repo: addReqRepo,
		}))
		if err != nil {
			t.Fatalf("AddRepo() error = %v", err)
		}
		if !proto.Equal(addReqRepo, origCheckReq) {
			t.Fatalf("AddRepo mutated caller req.Msg.Repo: got %+v, want %+v", addReqRepo, origCheckReq)
		}
		if len(cfgResp.Msg.Repos) != 1 {
			t.Fatalf("expected 1 repo, got %d", len(cfgResp.Msg.Repos))
		}
		saved := cfgResp.Msg.Repos[0]
		if len(saved.Guid) != 64 {
			t.Fatalf("expected 64-char Guid, got %q", saved.Guid)
		}
		if saved.AutoInitialize {
			t.Fatalf("expected saved AutoInitialize=false, got true")
		}

		persisted, err := cfgMgr.Get()
		if err != nil {
			t.Fatalf("cfgMgr.Get() error = %v", err)
		}
		if err := config.ValidateConfig(proto.Clone(persisted).(*v1.Config)); err != nil {
			t.Fatalf("persisted config failed ValidateConfig: %v", err)
		}
	})

	t.Run("AutoInitialize true with non-empty Guid passes validation and discovers real Guid", func(t *testing.T) {
		t.Parallel()

		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
		}))

		repoDir := filepath.Join(t.TempDir(), "pinned-and-auto-init")
		cfgResp, err := sut.handler.AddRepo(context.Background(), connect.NewRequest(&v1.AddRepoRequest{
			Repo: &v1.Repo{
				Id:             "pinned-auto-init",
				Uri:            repoDir,
				Password:       "secret",
				Guid:           strings.Repeat("a", 64),
				AutoInitialize: true,
				Flags:          []string{"--no-cache"},
			},
		}))
		if err != nil {
			t.Fatalf("expected AddRepo to succeed when both Guid and AutoInitialize are set, got: %v", err)
		}
		if len(cfgResp.Msg.Repos) != 1 || len(cfgResp.Msg.Repos[0].Guid) != 64 || cfgResp.Msg.Repos[0].AutoInitialize {
			t.Fatalf("unexpected saved repo: %+v", cfgResp.Msg.Repos)
		}
	})

	t.Run("handles nil orchestrator safely and edits pending AutoInitialize repo cleanly", func(t *testing.T) {
		t.Parallel()

		baseDir := t.TempDir()
		oldDir := filepath.Join(baseDir, "old-uninit")
		newDir := filepath.Join(baseDir, "new-init")

		cfgMgr := createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
			Repos: []*v1.Repo{
				{
					Id:             "pending-repo",
					Uri:            oldDir,
					Password:       "secret",
					AutoInitialize: true,
					Flags:          []string{"--no-cache"},
				},
			},
		})
		handler := NewBackrestHandler(cfgMgr, syncapi.NewInMemoryPeerStateManager(), nil, nil, nil)

		reqRepo := &v1.Repo{
			Id:             "pending-repo",
			Uri:            newDir,
			Password:       "secret",
			AutoInitialize: true,
			Flags:          []string{"--no-cache"},
		}
		origReq := proto.Clone(reqRepo).(*v1.Repo)

		cfgResp, err := handler.AddRepo(context.Background(), connect.NewRequest(&v1.AddRepoRequest{
			Repo: reqRepo,
		}))
		if err != nil {
			t.Fatalf("AddRepo() with nil orchestrator error = %v", err)
		}
		if !proto.Equal(reqRepo, origReq) {
			t.Fatalf("AddRepo mutated caller req.Msg.Repo: got %+v, want %+v", reqRepo, origReq)
		}
		if len(cfgResp.Msg.Repos) != 1 {
			t.Fatalf("expected 1 repo, got %d", len(cfgResp.Msg.Repos))
		}
		saved := cfgResp.Msg.Repos[0]
		if saved.Uri != newDir || len(saved.Guid) != 64 || saved.AutoInitialize {
			t.Fatalf("unexpected saved repo: %+v", saved)
		}
		if _, statErr := os.Stat(oldDir); !os.IsNotExist(statErr) {
			t.Fatalf("expected oldDir %s not to be initialized (statErr=%v)", oldDir, statErr)
		}
	})
}

func TestSetupSftp_RejectsInvalidHostPortBeforeKeyGen(t *testing.T) {
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Modno:    1,
		Instance: "test",
	}))

	root := t.TempDir()
	fakeHome := filepath.Join(root, "home")
	t.Setenv("HOME", fakeHome)
	t.Setenv(env.EnvVarConfigPath, filepath.Join(root, "config", "config.json"))

	cases := []struct {
		name string
		host string
		port string
	}{
		{name: "empty host", host: "", port: "22"},
		{name: "whitespace-only host", host: "   ", port: "22"},
		{name: "whitespace in host", host: "bad host", port: "22"},
		{name: "flag injection host", host: "-oProxyCommand=id", port: "22"},
		{name: "control char in host", host: "bad\nhost", port: "22"},
		{name: "port zero", host: "example.com", port: "0"},
		{name: "port out of range", host: "example.com", port: "65536"},
		{name: "negative port", host: "example.com", port: "-1"},
		{name: "non-numeric port", host: "example.com", port: "ssh"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := sut.handler.SetupSftp(context.Background(), connect.NewRequest(&v1.SetupSftpRequest{
				Host: tc.host,
				Port: tc.port,
			}))
			if err == nil {
				t.Fatalf("SetupSftp(%q, %q) expected error, got nil", tc.host, tc.port)
			}
			if got := connect.CodeOf(err); got != connect.CodeInvalidArgument {
				t.Fatalf("SetupSftp(%q, %q) code = %v, want %v (err=%v)", tc.host, tc.port, got, connect.CodeInvalidArgument, err)
			}
			entries, readErr := os.ReadDir(env.SSHDir())
			if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				t.Fatalf("ReadDir(%s) unexpected error = %v", env.SSHDir(), readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("expected no files created in %s on invalid input, found %d", env.SSHDir(), len(entries))
			}
		})
	}
}

func findHandlerTestBinary(name string) (string, bool) {
	if p, err := exec.LookPath(name); err == nil {
		return p, true
	}
	for _, dir := range []string{"/etc/current-system-sw/bin", "/run/current-system/sw/bin", "/usr/sbin", "/sbin", "/usr/local/sbin"} {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, true
		}
	}
	return "", false
}

func TestSetupSftp_AliasAndScanFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SetupSftp is unimplemented on Windows")
	}

	sshdBin, ok := findHandlerTestBinary("sshd")
	if !ok {
		t.Skip("sshd binary not found")
	}

	// Initialize sut BEFORE overriding HOME so resticinstaller caches the real
	// restic binary rather than downloading into fakeHome (which t.TempDir removes).
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Modno:    1,
		Instance: "test",
	}))

	root := t.TempDir()
	fakeHome := filepath.Join(root, "home")
	dotSSH := filepath.Join(fakeHome, ".ssh")
	if err := os.MkdirAll(dotSSH, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", fakeHome)
	t.Setenv(env.EnvVarConfigPath, filepath.Join(root, "config", "config.json"))

	hostKey := filepath.Join(root, "host_key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", hostKey).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen host_key: %v (%s)", err, string(out))
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprintf("%d", ln.Addr().(*net.TCPAddr).Port)
	ln.Close()

	authKeys := filepath.Join(root, "authorized_keys")
	if err := os.WriteFile(authKeys, []byte{}, 0600); err != nil {
		t.Fatal(err)
	}
	sshdCfg := filepath.Join(root, "sshd_config")
	cfgLines := []string{
		"Port " + port,
		"ListenAddress 127.0.0.1",
		"HostKey " + hostKey,
		"PidFile none",
		"PubkeyAuthentication yes",
		"PasswordAuthentication no",
		"UsePAM no",
		"StrictModes no",
		"AuthorizedKeysFile " + authKeys,
		"Subsystem sftp internal-sftp",
		"ForceCommand internal-sftp",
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

	sshCfg := fmt.Sprintf("Host my-sftp-box\n    HostName 127.0.0.1\n    Port %s\n", port)
	if err := os.WriteFile(filepath.Join(dotSSH, "config"), []byte(sshCfg), 0600); err != nil {
		t.Fatal(err)
	}

	t.Run("resolves ssh config alias when port is empty", func(t *testing.T) {
		resp, err := sut.handler.SetupSftp(context.Background(), connect.NewRequest(&v1.SetupSftpRequest{
			Host: "my-sftp-box",
			Port: "",
		}))
		if err != nil {
			t.Fatalf("SetupSftp() error = %v", err)
		}
		if resp.Msg.Error != "" {
			t.Fatalf("unexpected SetupSftp warning: %s", resp.Msg.Error)
		}
		if resp.Msg.KnownHostsPath == "" {
			t.Fatal("expected non-empty KnownHostsPath when scan succeeds")
		}
		if resp.Msg.KeyPath == "" || resp.Msg.PublicKey == "" {
			t.Fatal("expected keypair paths/public key to be returned")
		}
		spec := fmt.Sprintf("[127.0.0.1]:%s", port)
		if out, err := exec.Command("ssh-keygen", "-F", spec, "-f", resp.Msg.KnownHostsPath).CombinedOutput(); err != nil {
			t.Fatalf("expected scanned key for %s in %s: %v (%s)", spec, resp.Msg.KnownHostsPath, err, string(out))
		}
	})

	t.Run("returns empty KnownHostsPath when host key scan fails", func(t *testing.T) {
		resp, err := sut.handler.SetupSftp(context.Background(), connect.NewRequest(&v1.SetupSftpRequest{
			Host: "127.0.0.1",
			Port: "1", // privileged unreachable port
		}))
		if err != nil {
			t.Fatalf("SetupSftp() unexpected RPC error = %v", err)
		}
		if resp.Msg.Error == "" {
			t.Fatal("expected non-empty warning message when scan fails")
		}
		if resp.Msg.KnownHostsPath != "" {
			t.Errorf("expected empty KnownHostsPath on scan failure, got %q", resp.Msg.KnownHostsPath)
		}
		if resp.Msg.KeyPath == "" || resp.Msg.PublicKey == "" {
			t.Fatal("expected local keypair to still be generated on scan failure")
		}
	})
}

func TestIsHostKeyVerificationError(t *testing.T) {
	t.Parallel()

	if isHostKeyVerificationError(nil) {
		t.Fatal("expected false for nil error")
	}
	if isHostKeyVerificationError(errors.New("permission denied (publickey)")) {
		t.Fatal("expected false for unrelated auth error")
	}
	for _, msg := range []string{
		"subprocess ssh: Host key verification failed.",
		"WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!",
	} {
		if !isHostKeyVerificationError(fmt.Errorf("wrapped: %w", errors.New(msg))) {
			t.Errorf("expected true for %q", msg)
		}
	}
}

func TestCheckRepoExistsAndAddRepo_Sftp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("OpenSSH daemon integration test requires Unix")
	}

	sshdBin, ok := findHandlerTestBinary("sshd")
	if !ok {
		t.Skip("sshd binary not found")
	}

	root := t.TempDir()
	hostKey := filepath.Join(root, "host_key")
	clientKey := filepath.Join(root, "client_key")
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

	sshdCfg := filepath.Join(root, "sshd_config")
	cfgLines := []string{
		"Port " + port,
		"ListenAddress 127.0.0.1",
		"HostKey " + hostKey,
		"PidFile none",
		"PubkeyAuthentication yes",
		"PasswordAuthentication no",
		"UsePAM no",
		"StrictModes no",
		"AuthorizedKeysFile " + authKeys,
		"Subsystem sftp internal-sftp",
		"ForceCommand internal-sftp",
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

	goodKH := filepath.Join(root, "good_known_hosts")
	if err := os.WriteFile(goodKH, []byte(fmt.Sprintf("[127.0.0.1]:%s %s", port, string(hostPub))), 0600); err != nil {
		t.Fatal(err)
	}
	badKH := filepath.Join(root, "bad_known_hosts")
	if err := os.WriteFile(badKH, []byte(fmt.Sprintf("[127.0.0.1]:%s %s", port, string(clientPub))), 0600); err != nil {
		t.Fatal(err)
	}

	sshUser := os.Getenv("USER")
	if sshUser == "" {
		sshUser = "nobody"
	}
	sshClientCfg := filepath.Join(root, "ssh_config")
	if err := os.WriteFile(sshClientCfg, []byte(fmt.Sprintf(
		"Host sftp-alias\n    HostName 127.0.0.1\n    User %s\n    Port %s\n    IdentityFile %s\n    UserKnownHostsFile %s\n",
		sshUser, port, clientKey, goodKH,
	)), 0600); err != nil {
		t.Fatal(err)
	}

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Modno:    1,
		Instance: "test",
	}))
	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()
	go func() {
		sut.orch.Run(ctx)
	}()

	t.Run("untrusted host key reports HostKeyUntrusted without error", func(t *testing.T) {
		repoDir := filepath.Join(root, "repo-untrusted")
		resp, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: &v1.Repo{
				Id:       "sftp-untrusted",
				Uri:      fmt.Sprintf("sftp:%s@127.0.0.1:%s", sshUser, repoDir),
				Password: "test-password",
				Flags: []string{
					"--no-cache",
					fmt.Sprintf(`--option=sftp.args='-oBatchMode=yes -i %s -p %s -oUserKnownHostsFile=%s'`, clientKey, port, badKH),
				},
			},
		}))
		if err != nil {
			t.Fatalf("CheckRepoExists() error = %v", err)
		}
		if !resp.Msg.HostKeyUntrusted {
			t.Fatalf("expected HostKeyUntrusted=true, got %+v", resp.Msg)
		}
	})

	t.Run("AddRepo succeeds for ssh config alias with custom -o sftp.args without shell access", func(t *testing.T) {
		repoDir := filepath.Join(root, "repo-ok")
		if err := os.MkdirAll(repoDir, 0755); err != nil {
			t.Fatal(err)
		}
		candidate := &v1.Repo{
			Id:       "sftp-alias",
			Uri:      fmt.Sprintf("sftp:sftp-alias:%s", repoDir),
			Password: "test-password",
			Flags: []string{
				"--no-cache",
				fmt.Sprintf(`-o sftp.args="-F %s"`, sshClientCfg),
			},
		}
		existsBefore, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		}))
		if err != nil {
			t.Fatalf("CheckRepoExists() before init error = %v", err)
		}
		if existsBefore.Msg.Exists || existsBefore.Msg.HostKeyUntrusted {
			t.Fatalf("expected Exists=false, HostKeyUntrusted=false; got %+v", existsBefore.Msg)
		}

		cfgResp, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(candidate).(*v1.Repo),
		}))
		if err != nil {
			t.Fatalf("AddRepo() error = %v", err)
		}
		if len(cfgResp.Msg.Repos) != 1 || len(cfgResp.Msg.Repos[0].Guid) != 64 {
			t.Fatalf("unexpected repos after AddRepo: %+v", cfgResp.Msg.Repos)
		}
	})

	droppedErr := errors.New("Fatal: unable to open repository at sftp:user@host:/repo: unable to start the sftp session, error: error receiving version packet from server: server unexpectedly closed connection: unexpected EOF")
	newProbeOrch := func(t *testing.T, id string, flags []string) *repo.RepoOrchestrator {
		t.Helper()
		r, err := repo.NewRepoOrchestrator(&v1.Config{Instance: "test"}, &v1.Repo{
			Id:       id,
			Uri:      fmt.Sprintf("sftp:%s@127.0.0.1:%s", sshUser, filepath.Join(root, id)),
			Password: "test-password",
			Flags:    flags,
		}, "restic")
		if err != nil {
			t.Fatalf("NewRepoOrchestrator() error = %v", err)
		}
		return r
	}

	t.Run("dropped stderr with untrusted host key falls back to ssh probe", func(t *testing.T) {
		r := newProbeOrch(t, "sftp-probe-untrusted", []string{
			"--no-cache",
			fmt.Sprintf(`--option=sftp.args='-oBatchMode=yes -F /dev/null -i %s -p %s -oUserKnownHostsFile=%s'`, clientKey, port, badKH),
		})
		resp, err := classifyCheckRepoExistsError(ctx, r, "sftp-probe-untrusted", droppedErr)
		if err != nil {
			t.Fatalf("classifyCheckRepoExistsError() error = %v, want HostKeyUntrusted", err)
		}
		if resp == nil || !resp.HostKeyUntrusted {
			t.Fatalf("expected HostKeyUntrusted=true, got %+v", resp)
		}
	})

	t.Run("dropped stderr with auth failure enriches error with ssh stderr", func(t *testing.T) {
		r := newProbeOrch(t, "sftp-probe-auth-fail", []string{
			"--no-cache",
			fmt.Sprintf(`--option=sftp.args='-oBatchMode=yes -F /dev/null -oIdentitiesOnly=yes -i %s -p %s -oUserKnownHostsFile=%s'`, hostKey, port, goodKH),
		})
		resp, err := classifyCheckRepoExistsError(ctx, r, "sftp-probe-auth-fail", droppedErr)
		if err == nil {
			t.Fatalf("expected error on auth failure, got resp=%+v", resp)
		}
		if resp != nil {
			t.Fatalf("expected nil response on error, got %+v", resp)
		}
		lowerErr := strings.ToLower(err.Error())
		if !strings.Contains(lowerErr, "permission denied") || !strings.Contains(err.Error(), "ssh stderr:") {
			t.Fatalf("expected enriched error with permission denied and ssh stderr, got: %v", err)
		}
	})

	t.Run("dropped stderr probe does not hang when ssh succeeds", func(t *testing.T) {
		r := newProbeOrch(t, "sftp-probe-ok", []string{
			"--no-cache",
			fmt.Sprintf(`--option=sftp.args='-oBatchMode=yes -F /dev/null -i %s -p %s -oUserKnownHostsFile=%s'`, clientKey, port, goodKH),
		})
		probeCtx, probeCancel := context.WithTimeout(ctx, 3*time.Second)
		defer probeCancel()
		resp, err := classifyCheckRepoExistsError(probeCtx, r, "sftp-probe-ok", droppedErr)
		if resp != nil {
			t.Fatalf("expected nil response, got %+v", resp)
		}
		if !errors.Is(err, droppedErr) {
			t.Fatalf("expected wrapped droppedErr, got %v", err)
		}
	})
}

func TestEditRepoURI(t *testing.T) {
	t.Parallel()

	t.Run("moves existing repo URI, preserves GUID and history, and invalidates cached orchestrator", func(t *testing.T) {
		t.Parallel()

		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
		}))

		ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
		defer cancel()
		orchDone := make(chan struct{})
		go func() {
			defer close(orchDone)
			sut.orch.Run(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-orchDone
		})

		baseDir := t.TempDir()
		oldRepoDir := filepath.Join(baseDir, "repo-old")
		newRepoDir := filepath.Join(baseDir, "repo-new")
		backupDataDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(backupDataDir, "file1.txt"), []byte("hello"), 0644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}

		// 1. Create the repository via AddRepo and add a plan targeting it.
		addedCfg, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: &v1.Repo{
				Id:       "local",
				Uri:      oldRepoDir,
				Password: "test-password",
				Flags:    []string{"--no-cache"},
			},
		}))
		if err != nil {
			t.Fatalf("AddRepo(create) error = %v", err)
		}
		if len(addedCfg.Msg.Repos) != 1 {
			t.Fatalf("expected 1 repo, got %d", len(addedCfg.Msg.Repos))
		}
		origRepo := addedCfg.Msg.Repos[0]
		origGUID := origRepo.Guid
		if len(origGUID) != 64 {
			t.Fatalf("expected 64-char Guid, got %q", origGUID)
		}

		cfgToSet := proto.Clone(addedCfg.Msg).(*v1.Config)
		cfgToSet.Plans = []*v1.Plan{
			{
				Id:       "plan1",
				Repo:     "local",
				Paths:    []string{backupDataDir},
				Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
			},
		}
		if _, err := sut.handler.SetConfig(ctx, connect.NewRequest(cfgToSet)); err != nil {
			t.Fatalf("SetConfig() error = %v", err)
		}

		// 2. Run an initial backup, wait for snapshot indexing, and list snapshots so the orchestrator caches oldRepoDir.
		if _, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "plan1"})); err != nil {
			t.Fatalf("Backup(1) error = %v", err)
		}
		if err := testutil.Retry(t, ctx, func() error {
			for _, op := range getOperations(t, sut.oplog) {
				if op.GetOperationIndexSnapshot() != nil && op.Status == v1.OperationStatus_STATUS_SUCCESS {
					return nil
				}
			}
			return errors.New("initial snapshot not indexed yet")
		}); err != nil {
			t.Fatalf("waiting for initial snapshot index: %v", err)
		}
		snapsBefore, err := sut.handler.ListSnapshots(ctx, connect.NewRequest(&v1.ListSnapshotsRequest{RepoId: "local"}))
		if err != nil {
			t.Fatalf("ListSnapshots(before move) error = %v", err)
		}
		if len(snapsBefore.Msg.Snapshots) != 1 {
			t.Fatalf("expected 1 snapshot before move, got %d", len(snapsBefore.Msg.Snapshots))
		}
		firstSnapshotID := snapsBefore.Msg.Snapshots[0].Id

		// 3. Move the restic repo directory on disk so oldRepoDir no longer exists.
		if err := os.Rename(oldRepoDir, newRepoDir); err != nil {
			t.Fatalf("os.Rename() error = %v", err)
		}

		// CheckRepoExists against newRepoDir must succeed with no GUID mismatch error.
		edited := proto.Clone(origRepo).(*v1.Repo)
		edited.Uri = newRepoDir
		checkResp, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(edited).(*v1.Repo),
		}))
		if err != nil {
			t.Fatalf("CheckRepoExists(moved) error = %v", err)
		}
		if !checkResp.Msg.Exists || checkResp.Msg.Error != "" {
			t.Fatalf("CheckRepoExists(moved) = %+v, want Exists=true and empty Error", checkResp.Msg)
		}

		// 4. Update the repo URI via AddRepo.
		updatedCfg, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(edited).(*v1.Repo),
		}))
		if err != nil {
			t.Fatalf("AddRepo(update URI) error = %v", err)
		}
		if updatedCfg.Msg.Repos[0].Uri != newRepoDir {
			t.Fatalf("expected updated Uri %q, got %q", newRepoDir, updatedCfg.Msg.Repos[0].Uri)
		}
		if updatedCfg.Msg.Repos[0].Guid != origGUID {
			t.Fatalf("expected Guid %q to be preserved, got %q", origGUID, updatedCfg.Msg.Repos[0].Guid)
		}

		// Orchestrator's cached RepoOrchestrator must immediately reflect newRepoDir.
		rorch, err := sut.orch.GetRepoOrchestrator("local")
		if err != nil {
			t.Fatalf("GetRepoOrchestrator() error = %v", err)
		}
		if rorch.Config().GetUri() != newRepoDir {
			t.Fatalf("expected RepoOrchestrator URI %q, got %q", newRepoDir, rorch.Config().GetUri())
		}

		snapsAfterMove, err := sut.handler.ListSnapshots(ctx, connect.NewRequest(&v1.ListSnapshotsRequest{RepoId: "local"}))
		if err != nil {
			t.Fatalf("ListSnapshots(after move) error = %v", err)
		}
		if len(snapsAfterMove.Msg.Snapshots) != 1 || snapsAfterMove.Msg.Snapshots[0].Id != firstSnapshotID {
			t.Fatalf("expected existing snapshot %q after move, got %v", firstSnapshotID, snapsAfterMove.Msg.Snapshots)
		}

		// 5. Subsequent backup uses newRepoDir and appends history under the same GUID.
		if err := os.WriteFile(filepath.Join(backupDataDir, "file2.txt"), []byte("world"), 0644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		if _, err := sut.handler.Backup(ctx, connect.NewRequest(&v1.BackupRequest{Value: "plan1"})); err != nil {
			t.Fatalf("Backup(2) error = %v", err)
		}

		snapsAfterBackup2, err := sut.handler.ListSnapshots(ctx, connect.NewRequest(&v1.ListSnapshotsRequest{RepoId: "local"}))
		if err != nil {
			t.Fatalf("ListSnapshots(after backup 2) error = %v", err)
		}
		if len(snapsAfterBackup2.Msg.Snapshots) != 2 {
			t.Fatalf("expected 2 snapshots after post-move backup, got %d", len(snapsAfterBackup2.Msg.Snapshots))
		}

		// Verify oplog retained pre-move and post-move backup operations under origGUID.
		opsResp, err := sut.handler.GetOperations(ctx, connect.NewRequest(&v1.GetOperationsRequest{
			Selector: &v1.OpSelector{
				InstanceId: proto.String("test"),
				RepoGuid:   proto.String(origGUID),
			},
		}))
		if err != nil {
			t.Fatalf("GetOperations() error = %v", err)
		}
		backupSuccessCount := 0
		for _, op := range opsResp.Msg.Operations {
			if op.GetOperationBackup() != nil && op.Status == v1.OperationStatus_STATUS_SUCCESS {
				backupSuccessCount++
			}
		}
		if backupSuccessCount != 2 {
			t.Fatalf("expected 2 successful backup ops under Guid %q, got %d", origGUID, backupSuccessCount)
		}

		// 6. Reject updating URI to a different existing restic repository (mismatched GUID).
		resticBin, err := resticinstaller.FindOrInstallResticBinary()
		if err != nil {
			t.Fatalf("FindOrInstallResticBinary() error = %v", err)
		}
		otherRepoDir := filepath.Join(baseDir, "other-repo")
		otherRepo := restic.NewRepo(resticBin, otherRepoDir, restic.WithEnv("RESTIC_PASSWORD=test-password"), restic.WithFlags("--no-cache"))
		if err := otherRepo.Init(ctx); err != nil {
			t.Fatalf("otherRepo.Init() error = %v", err)
		}

		mismatchReq := proto.Clone(edited).(*v1.Repo)
		mismatchReq.Uri = otherRepoDir
		mismatchCheck, err := sut.handler.CheckRepoExists(ctx, connect.NewRequest(&v1.CheckRepoExistsRequest{
			Repo: proto.Clone(mismatchReq).(*v1.Repo),
		}))
		if err != nil {
			t.Fatalf("CheckRepoExists(mismatch) error = %v", err)
		}
		if !mismatchCheck.Msg.Exists || !strings.Contains(mismatchCheck.Msg.Error, "does not match existing repo") {
			t.Fatalf("expected Exists=true with GUID mismatch error, got %+v", mismatchCheck.Msg)
		}

		_, err = sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(mismatchReq).(*v1.Repo),
		}))
		if err == nil {
			t.Fatalf("expected AddRepo(mismatch GUID) to fail")
		}
		if got := connect.CodeOf(err); got != connect.CodeFailedPrecondition {
			t.Fatalf("AddRepo(mismatch GUID) code = %v, want %v (err=%v)", got, connect.CodeFailedPrecondition, err)
		}
		if !strings.Contains(err.Error(), "does not match existing repo") {
			t.Fatalf("AddRepo(mismatch GUID) error = %q, expected mismatch details", err.Error())
		}

		// 7. Reject updating URI to a non-existent path without creating a new empty repo there.
		missingRepoDir := filepath.Join(baseDir, "missing-repo")
		missingReq := proto.Clone(edited).(*v1.Repo)
		missingReq.Uri = missingRepoDir
		_, err = sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: proto.Clone(missingReq).(*v1.Repo),
		}))
		if err == nil {
			t.Fatalf("expected AddRepo(missing target URI) to fail")
		}
		if got := connect.CodeOf(err); got != connect.CodeFailedPrecondition {
			t.Fatalf("AddRepo(missing target URI) code = %v, want %v (err=%v)", got, connect.CodeFailedPrecondition, err)
		}
		if _, statErr := os.Stat(missingRepoDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected %q not to be initialized on disk, stat err = %v", missingRepoDir, statErr)
		}

		// Config must remain intact at newRepoDir with origGUID.
		cfgAfterErrors, err := sut.handler.GetConfig(ctx, connect.NewRequest(&emptypb.Empty{}))
		if err != nil {
			t.Fatalf("GetConfig() error = %v", err)
		}
		if cfgAfterErrors.Msg.Repos[0].Uri != newRepoDir || cfgAfterErrors.Msg.Repos[0].Guid != origGUID {
			t.Fatalf("config corrupted after rejected edits: got %+v", cfgAfterErrors.Msg.Repos[0])
		}
	})

	t.Run("migrates legacy sha256(id) placeholder GUID when moving repo URI", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		resticBin, err := resticinstaller.FindOrInstallResticBinary()
		if err != nil {
			t.Fatalf("FindOrInstallResticBinary() error = %v", err)
		}

		baseDir := t.TempDir()
		srcDir := filepath.Join(baseDir, "src")
		dstDir := filepath.Join(baseDir, "dst")
		r := restic.NewRepo(resticBin, srcDir, restic.WithEnv("RESTIC_PASSWORD=legacy-pw"), restic.WithFlags("--no-cache"))
		if err := r.Init(ctx); err != nil {
			t.Fatalf("r.Init() error = %v", err)
		}
		rcfg, err := r.Config(ctx)
		if err != nil {
			t.Fatalf("r.Config() error = %v", err)
		}
		wantRealGUID := cryptoutil.TruncateID(rcfg.Id, cryptoutil.DefaultIDBits)

		sum := sha256.Sum256([]byte("legacy-repo"))
		placeholderGUID := hex.EncodeToString(sum[:])

		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "test",
			Repos: []*v1.Repo{
				{
					Id:       "legacy-repo",
					Guid:     placeholderGUID,
					Uri:      srcDir,
					Password: "legacy-pw",
					Flags:    []string{"--no-cache"},
				},
			},
		}))

		if err := sut.oplog.Add(&v1.Operation{
			InstanceId:      "test",
			RepoId:          "legacy-repo",
			RepoGuid:        placeholderGUID,
			PlanId:          "legacy-plan",
			FlowId:          1,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: time.Now().UnixMilli(),
			UnixTimeEndMs:   time.Now().UnixMilli(),
			Op:              &v1.Operation_OperationBackup{OperationBackup: &v1.OperationBackup{}},
		}); err != nil {
			t.Fatalf("oplog.Add() error = %v", err)
		}

		if err := os.Rename(srcDir, dstDir); err != nil {
			t.Fatalf("os.Rename() error = %v", err)
		}

		updatedCfg, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
			Repo: &v1.Repo{
				Id:       "legacy-repo",
				Guid:     placeholderGUID,
				Uri:      dstDir,
				Password: "legacy-pw",
				Flags:    []string{"--no-cache"},
			},
		}))
		if err != nil {
			t.Fatalf("AddRepo(legacy URI move) error = %v", err)
		}
		if updatedCfg.Msg.Repos[0].Guid != wantRealGUID {
			t.Fatalf("expected real GUID %q, got %q", wantRealGUID, updatedCfg.Msg.Repos[0].Guid)
		}

		ops := getOperations(t, sut.oplog)
		if len(ops) != 1 || ops[0].RepoGuid != wantRealGUID {
			t.Fatalf("expected historical operation migrated to real GUID %q, got %+v", wantRealGUID, ops)
		}
	})
}

type fakeDockerProvider struct {
	resp     *v1.ListDockerContainersResponse
	gotForce bool
}

func (f *fakeDockerProvider) ListContainers(ctx context.Context, forceRefresh bool) *v1.ListDockerContainersResponse {
	f.gotForce = forceRefresh
	return f.resp
}

func TestListDockerContainersHandler(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Instance: "test",
	}))

	// Without a DockerProvider set, returns available=false cleanly.
	resp, err := sut.uiHandler.ListDockerContainers(ctx, connect.NewRequest(&v1.ListDockerContainersRequest{}))
	if err != nil {
		t.Fatalf("ListDockerContainers() without provider error = %v", err)
	}
	if resp.Msg.Available {
		t.Fatalf("expected Available=false when no DockerProvider is configured")
	}

	provider := &fakeDockerProvider{
		resp: &v1.ListDockerContainersResponse{
			Available:     true,
			ServerVersion: "29.0.0",
			Containers: []*v1.DockerContainer{
				{Id: "c1", Name: "postgres", IsDatabase: true},
			},
		},
	}
	sutWithProvider := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Instance: "test",
	}), WithDockerProvider(provider))

	resp2, err := sutWithProvider.uiHandler.ListDockerContainers(ctx, connect.NewRequest(&v1.ListDockerContainersRequest{ForceRefresh: true}))
	if err != nil {
		t.Fatalf("ListDockerContainers() with provider error = %v", err)
	}
	if !provider.gotForce || !resp2.Msg.Available || len(resp2.Msg.Containers) != 1 || resp2.Msg.Containers[0].Name != "postgres" {
		t.Fatalf("unexpected ListDockerContainers response: %+v", resp2.Msg)
	}
}

func TestExternalConfigCapabilitiesAndMutationGate(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("mutable config reports ConfigReadOnly=false", func(t *testing.T) {
		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Modno:    1,
			Instance: "mutable",
		}))
		caps, err := sut.uiHandler.GetCapabilities(ctx, connect.NewRequest(&emptypb.Empty{}))
		if err != nil {
			t.Fatalf("GetCapabilities: %v", err)
		}
		if caps.Msg.ConfigReadOnly {
			t.Fatal("expected ConfigReadOnly=false for normal ConfigManager")
		}
	})

	t.Run("external config reports ConfigReadOnly=true, blocks mutations, and allows operational RPCs", func(t *testing.T) {
		dir := t.TempDir()
		repoDir := filepath.Join(dir, "repo")
		srcDir := filepath.Join(dir, "src")
		if err := os.MkdirAll(srcDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "hello.txt"), []byte("hello"), 0644); err != nil {
			t.Fatal(err)
		}
		extPath := filepath.Join(dir, "external.json")
		cfgPath := filepath.Join(dir, "config.json")
		extJSON := fmt.Sprintf(`{
			"instance": "ext-inst",
			"repos": [
				{
					"id": "r1",
					"uri": %q,
					"password": "secret",
					"flags": ["--no-cache"],
					"autoInitialize": true
				}
			],
			"plans": [
				{
					"id": "p1",
					"repo": "r1",
					"paths": [%q],
					"schedule": {"disabled": true}
				}
			]
		}`, repoDir, srcDir)
		if err := os.WriteFile(extPath, []byte(extJSON), 0600); err != nil {
			t.Fatal(err)
		}

		cfgMgr := &config.ConfigManager{
			Store: config.NewExternalConfigStore(&config.JsonFileStore{Path: cfgPath}, extPath),
		}
		if _, err := cfgMgr.Reload(); err != nil {
			t.Fatalf("Reload: %v", err)
		}

		sut := createSystemUnderTest(t, cfgMgr)

		orchCtx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
		defer cancel()
		orchDone := make(chan struct{})
		go func() {
			defer close(orchDone)
			sut.orch.Run(orchCtx)
		}()
		t.Cleanup(func() {
			cancel()
			<-orchDone
		})

		caps, err := sut.uiHandler.GetCapabilities(ctx, connect.NewRequest(&emptypb.Empty{}))
		if err != nil {
			t.Fatalf("GetCapabilities: %v", err)
		}
		if !caps.Msg.ConfigReadOnly {
			t.Fatal("expected ConfigReadOnly=true in external config mode")
		}

		// Read RPCs work.
		cfgResp, err := sut.handler.GetConfig(ctx, connect.NewRequest(&emptypb.Empty{}))
		if err != nil || cfgResp.Msg.Instance != "ext-inst" {
			t.Fatalf("GetConfig: resp=%+v err=%v", cfgResp, err)
		}

		// All mutating config RPCs must be rejected with CodeFailedPrecondition.
		if _, err := sut.handler.SetConfig(ctx, connect.NewRequest(cfgResp.Msg)); connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("SetConfig: got code %v (err=%v), want CodeFailedPrecondition", connect.CodeOf(err), err)
		}
		if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{Repo: &v1.Repo{Id: "r2", Uri: t.TempDir()}})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("AddRepo: got code %v (err=%v), want CodeFailedPrecondition", connect.CodeOf(err), err)
		}
		if _, err := sut.handler.RemoveRepo(ctx, connect.NewRequest(&v1.RemoveRepoRequest{RepoId: "r1"})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("RemoveRepo: got code %v (err=%v), want CodeFailedPrecondition", connect.CodeOf(err), err)
		}
		if _, err := sut.handler.GeneratePairingToken(ctx, connect.NewRequest(&v1.GeneratePairingTokenRequest{Label: "tok"})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("GeneratePairingToken: got code %v (err=%v), want CodeFailedPrecondition", connect.CodeOf(err), err)
		}
		if _, err := sut.handler.SetupSftp(ctx, connect.NewRequest(&v1.SetupSftpRequest{Host: "example.com"})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("SetupSftp: got code %v (err=%v), want CodeFailedPrecondition", connect.CodeOf(err), err)
		}
		// TestHook executes a caller-supplied notification hook, so it is gated too.
		var testHookRequests atomic.Int32
		testHookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			testHookRequests.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer testHookSrv.Close()
		if _, err := sut.handler.TestHook(ctx, connect.NewRequest(&v1.Hook{
			Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_SUCCESS},
			Action:     &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: testHookSrv.URL}},
		})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("TestHook: got code %v (err=%v), want CodeFailedPrecondition", connect.CodeOf(err), err)
		}
		if got := testHookRequests.Load(); got != 0 {
			t.Fatalf("TestHook sent %d HTTP requests in external config mode, want 0", got)
		}

		// Wait for async InitializeTask to initialize r1 and activate p1.
		if err := testutil.Retry(t, orchCtx, func() error {
			if _, err := sut.orch.GetRepo("r1"); err != nil {
				return fmt.Errorf("waiting for r1 initialization: %w", err)
			}
			return nil
		}); err != nil {
			t.Fatalf("r1 did not finish initializing: %v", err)
		}

		// Operational RPCs (e.g. Backup, DoRepoTask, PausePlan) still work in external config mode.
		if _, err := sut.handler.Backup(orchCtx, connect.NewRequest(&v1.BackupRequest{Value: "p1"})); err != nil {
			t.Fatalf("Backup in external config mode failed: %v", err)
		}
		if _, err := sut.handler.DoRepoTask(orchCtx, connect.NewRequest(&v1.DoRepoTaskRequest{RepoId: "r1", Task: v1.DoRepoTaskRequest_TASK_INDEX_SNAPSHOTS})); err != nil {
			t.Fatalf("DoRepoTask in external config mode failed: %v", err)
		}

		// Timed in-memory plan pause & resume also work in read-only external config mode
		// without modifying config.json on disk.
		diskBeforePause, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("ReadFile(config.json): %v", err)
		}
		pauseResp, err := sut.handler.PausePlan(ctx, connect.NewRequest(&v1.PausePlanRequest{
			PlanId:          "p1",
			DurationSeconds: 3600,
		}))
		if err != nil {
			t.Fatalf("PausePlan in external config mode failed: %v", err)
		}
		if pauseResp.Msg.PausedPlansUntilMs["p1"] <= 0 {
			t.Fatalf("expected positive PausedPlansUntilMs for p1, got %v", pauseResp.Msg.PausedPlansUntilMs)
		}
		if pauseResp.Msg.ServerTimeMs <= 0 || pauseResp.Msg.ServerTimezone == "" {
			t.Fatalf("expected server clock & timezone metadata, got %+v", pauseResp.Msg)
		}
		statesResp, err := sut.handler.GetRuntimeState(ctx, connect.NewRequest(&emptypb.Empty{}))
		if err != nil || statesResp.Msg.PausedPlansUntilMs["p1"] != pauseResp.Msg.PausedPlansUntilMs["p1"] {
			t.Fatalf("GetRuntimeState: resp=%+v err=%v", statesResp, err)
		}
		if statesResp.Msg.ServerTimeMs <= 0 || statesResp.Msg.ServerTimezone == "" {
			t.Fatalf("expected server clock & timezone metadata in GetRuntimeState, got %+v", statesResp.Msg)
		}
		resumeResp, err := sut.handler.PausePlan(ctx, connect.NewRequest(&v1.PausePlanRequest{
			PlanId:          "p1",
			DurationSeconds: 0,
		}))
		if err != nil {
			t.Fatalf("PausePlan(resume) in external config mode failed: %v", err)
		}
		if _, stillPaused := resumeResp.Msg.PausedPlansUntilMs["p1"]; stillPaused {
			t.Fatalf("expected p1 resumed, got %v", resumeResp.Msg.PausedPlansUntilMs)
		}
		diskAfterPause, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("ReadFile(config.json) after pause: %v", err)
		}
		if string(diskBeforePause) != string(diskAfterPause) {
			t.Fatalf("PausePlan/Resume must not modify sparse config.json on disk")
		}
	})
}

func TestPausePlanValidationAndSummaryDashboard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	guid := strings.Repeat("a", 64)
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Instance: "pause-api-test",
		Repos: []*v1.Repo{
			{
				Id:       "r1",
				Guid:     guid,
				Uri:      t.TempDir(),
				Password: "pw",
			},
		},
		Plans: []*v1.Plan{
			{
				Id:    "p1",
				Repo:  "r1",
				Paths: []string{t.TempDir()},
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "*/5 * * * *"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			},
		},
	}))

	// Empty plan_id -> InvalidArgument.
	if _, err := sut.handler.PausePlan(ctx, connect.NewRequest(&v1.PausePlanRequest{PlanId: "  ", DurationSeconds: 60})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("empty plan_id: got code %v (err=%v), want CodeInvalidArgument", connect.CodeOf(err), err)
	}
	// Excessive duration (> 30 days) -> InvalidArgument.
	if _, err := sut.handler.PausePlan(ctx, connect.NewRequest(&v1.PausePlanRequest{PlanId: "p1", DurationSeconds: 31 * 24 * 3600})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("excessive duration: got code %v (err=%v), want CodeInvalidArgument", connect.CodeOf(err), err)
	}
	// Unknown plan -> NotFound.
	if _, err := sut.handler.PausePlan(ctx, connect.NewRequest(&v1.PausePlanRequest{PlanId: "missing", DurationSeconds: 60})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("missing plan: got code %v (err=%v), want CodeNotFound", connect.CodeOf(err), err)
	}

	// Capture unpaused next backup timestamp, pause for 2 hours, verify RuntimeState + delayed next run.
	beforeSummary, err := sut.uiHandler.GetSummaryDashboard(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard before pause: %v", err)
	}
	if len(beforeSummary.Msg.PlanSummaries) != 1 {
		t.Fatalf("unexpected initial plan summary: %+v", beforeSummary.Msg.PlanSummaries)
	}
	beforeNextMs := beforeSummary.Msg.PlanSummaries[0].NextBackupTimeMs

	pauseResp, err := sut.handler.PausePlan(ctx, connect.NewRequest(&v1.PausePlanRequest{
		PlanId:          "p1",
		DurationSeconds: 7200,
	}))
	if err != nil {
		t.Fatalf("PausePlan: %v", err)
	}
	pausedUntilMs := pauseResp.Msg.PausedPlansUntilMs["p1"]
	if pausedUntilMs <= time.Now().UnixMilli() {
		t.Fatalf("expected pausedUntilMs in future, got %d", pausedUntilMs)
	}
	if pauseResp.Msg.ServerTimeMs <= 0 || pauseResp.Msg.ServerTimezone == "" {
		t.Fatalf("expected ServerTimeMs and ServerTimezone, got %+v", pauseResp.Msg)
	}

	rtResp, err := sut.handler.GetRuntimeState(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetRuntimeState: %v", err)
	}
	if rtResp.Msg.PausedPlansUntilMs["p1"] != pausedUntilMs {
		t.Fatalf("expected GetRuntimeState PausedPlansUntilMs[p1]=%d, got %d", pausedUntilMs, rtResp.Msg.PausedPlansUntilMs["p1"])
	}

	pausedSummary, err := sut.uiHandler.GetSummaryDashboard(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard while paused: %v", err)
	}
	ps := pausedSummary.Msg.PlanSummaries[0]
	if ps.NextBackupTimeMs < pausedUntilMs || ps.NextBackupTimeMs <= beforeNextMs {
		t.Fatalf("expected delayed NextBackupTimeMs >= %d and > %d, got %d", pausedUntilMs, beforeNextMs, ps.NextBackupTimeMs)
	}

	// Resume clears RuntimeState pause and restores earlier next backup time.
	if _, err := sut.handler.PausePlan(ctx, connect.NewRequest(&v1.PausePlanRequest{
		PlanId:          "p1",
		DurationSeconds: 0,
	})); err != nil {
		t.Fatalf("PausePlan(resume): %v", err)
	}
	resumedSummary, err := sut.uiHandler.GetSummaryDashboard(ctx, connect.NewRequest(&emptypb.Empty{}))
	if err != nil {
		t.Fatalf("GetSummaryDashboard after resume: %v", err)
	}
	rs := resumedSummary.Msg.PlanSummaries[0]
	if rs.NextBackupTimeMs >= pausedUntilMs {
		t.Fatalf("expected resumed summary with earlier NextBackupTimeMs (< %d), got %+v", pausedUntilMs, rs)
	}
}

func TestTestHook(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Modno:    1,
		Instance: "test",
	}))

	// Discord success, template field access (.SnapshotStats, .SnapshotId, .Plan.Paths),
	// and zero oplog / logstore side effects.
	var discordBody struct {
		Content string `json:"content"`
	}
	var discordHits atomic.Int32
	discordSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		discordHits.Add(1)
		if err := json.NewDecoder(r.Body).Decode(&discordBody); err != nil {
			t.Errorf("decode discord request: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer discordSrv.Close()

	if _, err := sut.handler.TestHook(ctx, connect.NewRequest(&v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_SUCCESS},
		Action: &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{
			WebhookUrl: discordSrv.URL,
			Template:   "id={{ .SnapshotId }} data={{ .SnapshotStats.DataAdded }} paths={{ range .Plan.Paths }}{{ . }}{{ end }}",
		}},
	})); err != nil {
		t.Fatalf("TestHook(discord): %v", err)
	}
	if got := discordHits.Load(); got != 1 {
		t.Fatalf("discord webhook hits = %d, want 1", got)
	}
	if want := "id=00000000 data=0 paths=/test/path"; discordBody.Content != want {
		t.Fatalf("discord content = %q, want %q", discordBody.Content, want)
	}

	var opCount int
	if err := sut.oplog.Query(oplog.Query{}, func(*v1.Operation) error {
		opCount++
		return nil
	}); err != nil {
		t.Fatalf("oplog.Query: %v", err)
	}
	if opCount != 0 {
		t.Fatalf("oplog entries = %d, want 0", opCount)
	}

	var logCount int
	if err := sut.logStore.SelectAll(func(string, int64) {
		logCount++
	}); err != nil {
		t.Fatalf("logStore.SelectAll: %v", err)
	}
	if logCount != 0 {
		t.Fatalf("logStore entries = %d, want 0", logCount)
	}

	// Error condition populates .Error for templates.
	discordBody.Content = ""
	if _, err := sut.handler.TestHook(ctx, connect.NewRequest(&v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_ERROR},
		Action: &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{
			WebhookUrl: discordSrv.URL,
			Template:   "err={{ .Error }}",
		}},
	})); err != nil {
		t.Fatalf("TestHook(discord error condition): %v", err)
	}
	if want := "err=test error"; discordBody.Content != want {
		t.Fatalf("discord error-condition content = %q, want %q", discordBody.Content, want)
	}

	// HTTP 500 from webhook endpoint propagates as an error.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer errSrv.Close()
	if _, err := sut.handler.TestHook(ctx, connect.NewRequest(&v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_SUCCESS},
		Action:     &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: errSrv.URL}},
	})); err == nil {
		t.Fatal("TestHook(discord 500): expected error, got nil")
	}

	// Healthchecks hook configured with an error condition must ping /log, never /fail.
	var hcPath atomic.Value
	hcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hcPath.Store(r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer hcSrv.Close()
	if _, err := sut.handler.TestHook(ctx, connect.NewRequest(&v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_ERROR},
		Action: &v1.Hook_ActionHealthchecks{ActionHealthchecks: &v1.Hook_Healthchecks{
			WebhookUrl: hcSrv.URL + "/ping",
		}},
	})); err != nil {
		t.Fatalf("TestHook(healthchecks): %v", err)
	}
	if got, _ := hcPath.Load().(string); got != "/ping/log" {
		t.Fatalf("healthchecks path = %q, want /ping/log", got)
	}

	// Disallowed hook types, nil action, nil hook, and CONDITION_UNKNOWN are rejected.
	invalidCases := []struct {
		name string
		hook *v1.Hook
	}{
		{name: "nil hook", hook: nil},
		{name: "nil action", hook: &v1.Hook{}},
		{name: "docker", hook: &v1.Hook{Action: &v1.Hook_ActionDocker{ActionDocker: &v1.Hook_Docker{Containers: []string{"db"}}}}},
		{name: "command", hook: &v1.Hook{Action: &v1.Hook_ActionCommand{ActionCommand: &v1.Hook_Command{Command: "echo hi"}}}},
		{name: "webhook", hook: &v1.Hook{Action: &v1.Hook_ActionWebhook{ActionWebhook: &v1.Hook_Webhook{WebhookUrl: discordSrv.URL}}}},
		{name: "unknown condition", hook: &v1.Hook{
			Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_UNKNOWN},
			Action:     &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: discordSrv.URL}},
		}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sut.handler.TestHook(ctx, connect.NewRequest(tc.hook)); connect.CodeOf(err) != connect.CodeInvalidArgument {
				t.Fatalf("TestHook(%s): got code %v (err=%v), want CodeInvalidArgument", tc.name, connect.CodeOf(err), err)
			}
		})
	}

	// Uninitialized orchestrator returns CodeFailedPrecondition.
	noOrchHandler := NewBackrestHandler(
		createConfigManager(&v1.Config{Modno: 1, Instance: "test"}),
		syncapi.NewInMemoryPeerStateManager(),
		nil,
		nil,
		nil,
	)
	if _, err := noOrchHandler.TestHook(ctx, connect.NewRequest(&v1.Hook{
		Conditions: []v1.Hook_Condition{v1.Hook_CONDITION_SNAPSHOT_SUCCESS},
		Action:     &v1.Hook_ActionDiscord{ActionDiscord: &v1.Hook_Discord{WebhookUrl: discordSrv.URL}},
	})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("TestHook(nil orchestrator): got code %v (err=%v), want CodeFailedPrecondition", connect.CodeOf(err), err)
	}
}

func TestDoRepoTask_UnlockQueuesOperationAndRecordsOutput(t *testing.T) {
	t.Parallel()
	ctx, cancel := testutil.WithDeadlineFromTest(t, context.Background())
	defer cancel()

	repoDir := filepath.Join(t.TempDir(), "repo")
	flags := []string{"--no-cache", "--insecure-no-password"}
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Instance: "unlock-api-test",
	}))

	orchDone := make(chan struct{})
	go func() {
		defer close(orchDone)
		sut.orch.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-orchDone
	})

	if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
		Repo: &v1.Repo{
			Id:    "r1",
			Uri:   repoDir,
			Flags: flags,
		},
	})); err != nil {
		t.Fatalf("AddRepo() error = %v", err)
	}

	resp, err := sut.handler.DoRepoTask(ctx, connect.NewRequest(&v1.DoRepoTaskRequest{
		RepoId: "r1",
		Task:   v1.DoRepoTaskRequest_TASK_UNLOCK,
	}))
	if err != nil {
		t.Fatalf("DoRepoTask(TASK_UNLOCK) error = %v", err)
	}
	if resp.Msg.OperationId == 0 {
		t.Fatal("expected non-zero OperationId for queued TASK_UNLOCK")
	}

	if err := testutil.Retry(t, ctx, func() error {
		op, err := sut.oplog.Get(resp.Msg.OperationId)
		if err != nil {
			return err
		}
		if op.GetOperationUnlock() == nil {
			return fmt.Errorf("expected OperationUnlock, got %T", op.Op)
		}
		if op.Status != v1.OperationStatus_STATUS_SUCCESS {
			return fmt.Errorf("unlock op status = %v, want STATUS_SUCCESS (msg=%q)", op.Status, op.DisplayMessage)
		}
		if op.GetOperationUnlock().GetOutputLogref() != "" {
			return fmt.Errorf("expected empty OutputLogref when unlock emits no output, got %q", op.GetOperationUnlock().GetOutputLogref())
		}
		return nil
	}); err != nil {
		t.Fatalf("waiting for unlock op completion: %v", err)
	}
}

func TestAddRepo_RecordsOperationInitializeOnlyWhenCreating(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	repoDir := filepath.Join(t.TempDir(), "new-repo")
	flags := []string{"--no-cache", "--insecure-no-password"}
	sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
		Version:  4,
		Instance: "init-api-test",
	}))

	// Seed an earlier failed OperationInitialize with empty RepoGuid; AddRepo's
	// RefreshConfig() should automatically backfill it via the orchestrator.
	priorFailedInit := &v1.Operation{
		InstanceId:      "init-api-test",
		RepoId:          "r1",
		RepoGuid:        "",
		PlanId:          tasks.PlanForSystemTasks,
		Status:          v1.OperationStatus_STATUS_ERROR,
		UnixTimeStartMs: time.Now().Add(-time.Minute).UnixMilli(),
		UnixTimeEndMs:   time.Now().Add(-time.Minute).UnixMilli(),
		Op:              &v1.Operation_OperationInitialize{OperationInitialize: &v1.OperationInitialize{}},
	}
	if err := sut.oplog.Add(priorFailedInit); err != nil {
		t.Fatalf("oplog.Add(priorFailedInit) error = %v", err)
	}

	added, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
		Repo: &v1.Repo{
			Id:    "r1",
			Uri:   repoDir,
			Flags: flags,
		},
	}))
	if err != nil {
		t.Fatalf("AddRepo(create) error = %v", err)
	}
	repoGUID := added.Msg.Repos[0].Guid

	backfilled, err := sut.oplog.Get(priorFailedInit.Id)
	if err != nil {
		t.Fatalf("oplog.Get(priorFailedInit) error = %v", err)
	}
	if backfilled.RepoGuid != repoGUID {
		t.Fatalf("expected prior failed init op RepoGuid backfilled to %q, got %q", repoGUID, backfilled.RepoGuid)
	}

	countInitOps := func() []*v1.Operation {
		var found []*v1.Operation
		for _, op := range getOperations(t, sut.oplog) {
			if op.GetOperationInitialize() != nil {
				found = append(found, op)
			}
		}
		return found
	}

	var succeeded []*v1.Operation
	for _, op := range countInitOps() {
		if op.Id != priorFailedInit.Id {
			succeeded = append(succeeded, op)
		}
	}
	if len(succeeded) != 1 {
		t.Fatalf("expected 1 new OperationInitialize after creating repo, got %d", len(succeeded))
	}
	if succeeded[0].Status != v1.OperationStatus_STATUS_SUCCESS {
		t.Fatalf("expected STATUS_SUCCESS, got %v", succeeded[0].Status)
	}
	if succeeded[0].RepoGuid != repoGUID {
		t.Fatalf("expected RepoGuid %q, got %q", repoGUID, succeeded[0].RepoGuid)
	}
	if succeeded[0].DisplayMessage != "" {
		t.Fatalf("expected empty DisplayMessage, got %q", succeeded[0].DisplayMessage)
	}
	initOp := succeeded[0].GetOperationInitialize()
	if initOp.GetAction() != v1.OperationInitialize_ACTION_INITIALIZED {
		t.Fatalf("expected ACTION_INITIALIZED, got %v", initOp.GetAction())
	}
	if initOp.GetRepositoryId() != repoGUID {
		t.Fatalf("expected RepositoryId %q, got %q", repoGUID, initOp.GetRepositoryId())
	}
	if initOp.GetRepositoryUri() != repoDir {
		t.Fatalf("expected RepositoryUri %q, got %q", repoDir, initOp.GetRepositoryUri())
	}
	if initOp.GetErrorCode() != 0 || initOp.GetErrorMessage() != "" {
		t.Fatalf("expected cleared error fields, got code=%d msg=%q", initOp.GetErrorCode(), initOp.GetErrorMessage())
	}
	if initOp.GetOutputLogref() != "" {
		t.Fatalf("expected empty OutputLogref for clean restic JSON init, got %q", initOp.GetOutputLogref())
	}

	// Editing an existing repo via AddRepo must not create another OperationInitialize.
	edited := proto.Clone(added.Msg.Repos[0]).(*v1.Repo)
	edited.AutoUnlock = true
	if _, err := sut.handler.AddRepo(ctx, connect.NewRequest(&v1.AddRepoRequest{
		Repo: edited,
	})); err != nil {
		t.Fatalf("AddRepo(edit) error = %v", err)
	}
	if got := len(countInitOps()); got != 2 {
		t.Fatalf("expected still 2 total OperationInitialize ops after editing existing repo, got %d", got)
	}
}

type rcFunc struct {
	read  func([]byte) (int, error)
	close func() error
}

func (f *rcFunc) Read(p []byte) (int, error) { return f.read(p) }
func (f *rcFunc) Close() error {
	if f.close != nil {
		return f.close()
	}
	return nil
}

func TestStreamLogReader(t *testing.T) {
	t.Parallel()
	t.Run("preserves order and flushes partial bytes on read error", func(t *testing.T) {
		t.Parallel()
		payload := bytes.Repeat([]byte("0123456789abcdef"), 25*1024) // 400 KiB
		var pos int
		var closed atomic.Bool
		var got bytes.Buffer
		err := streamLogReader(context.Background(), &rcFunc{
			read: func(p []byte) (int, error) {
				if pos >= len(payload) {
					return 0, io.EOF
				}
				n := copy(p, payload[pos:])
				pos += n
				return n, nil
			},
			close: func() error { closed.Store(true); return nil },
		}, func(b []byte) error { got.Write(b); return nil })
		if err != nil || !bytes.Equal(got.Bytes(), payload) || !closed.Load() {
			t.Fatalf("err=%v len=%d want=%d closed=%v", err, got.Len(), len(payload), closed.Load())
		}
		readErr := errors.New("disk read failed")
		for _, n := range []int{0, 16} {
			got.Reset()
			err := streamLogReader(context.Background(), &rcFunc{
				read: func(p []byte) (int, error) { return copy(p, bytes.Repeat([]byte("a"), n)), readErr },
			}, func(b []byte) error { got.Write(b); return nil })
			if !errors.Is(err, readErr) || got.Len() != n {
				t.Fatalf("n=%d: err=%v got=%d, want %v and %d bytes", n, err, got.Len(), readErr, n)
			}
		}
	})
	t.Run("send error and context cancel close reader cleanly", func(t *testing.T) {
		t.Parallel()
		sendErr := errors.New("client disconnected")
		var closed atomic.Bool
		err := streamLogReader(context.Background(), &rcFunc{
			read:  func(p []byte) (int, error) { return copy(p, bytes.Repeat([]byte("x"), 4*1024)), nil },
			close: func() error { closed.Store(true); return nil },
		}, func([]byte) error { return sendErr })
		if !errors.Is(err, sendErr) || !closed.Load() {
			t.Fatalf("send error: err=%v closed=%v", err, closed.Load())
		}
		ctx, cancel := context.WithCancel(context.Background())
		closeCh, reading := make(chan struct{}), make(chan struct{})
		closeOnce, readOnce := sync.OnceFunc(func() { close(closeCh) }), sync.OnceFunc(func() { close(reading) })
		go func() { <-reading; cancel() }()
		if err := streamLogReader(ctx, &rcFunc{
			read:  func([]byte) (int, error) { readOnce(); <-closeCh; return 0, os.ErrClosed },
			close: func() error { closeOnce(); return nil },
		}, func([]byte) error { return nil }); err != nil {
			t.Fatalf("after cancel: err=%v, want nil", err)
		}
	})
}

func TestDoRepoTask_ForgetPolicyPreconditions(t *testing.T) {
	t.Parallel()
	for _, fp := range []*v1.ForgetPolicy{
		nil,
		{Schedule: &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}, Retention: &v1.RetentionPolicy{Policy: &v1.RetentionPolicy_PolicyKeepLastN{PolicyKeepLastN: 5}}},
		{Schedule: &v1.Schedule{}},
	} {
		sut := createSystemUnderTest(t, createConfigManager(&v1.Config{
			Version: migrations.CurrentVersion, Modno: 1, Instance: "test",
			Repos: []*v1.Repo{{Id: "local", Guid: cryptoutil.MustRandomID(cryptoutil.DefaultIDBits), Uri: t.TempDir(), Password: "test", ForgetPolicy: fp}},
		}))
		_, err := sut.handler.DoRepoTask(context.Background(), connect.NewRequest(&v1.DoRepoTaskRequest{RepoId: "local", Task: v1.DoRepoTaskRequest_TASK_FORGET}))
		if connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("fp=%v: code=%v (err=%v), want FailedPrecondition", fp, connect.CodeOf(err), err)
		}
	}
}
