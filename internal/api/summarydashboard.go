package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/env"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"go.uber.org/zap"
	"google.golang.org/protobuf/types/known/emptypb"
)

const (
	// summaryHistoryDays is the dashboard window: today plus the prior N-1 days.
	summaryHistoryDays = 30

	// summaryChartBackups caps how many recent backups each summary's chart includes.
	summaryChartBackups = 60

	// overdueGraceFactor pads a schedule's nominal period before a day is flagged
	// overdue, tolerating scheduler jitter and backup run time.
	overdueGraceFactor = 1.25
)

func (s *BackrestUIHandler) GetSummaryDashboard(ctx context.Context, req *connect.Request[emptypb.Empty]) (*connect.Response[v1.SummaryDashboardResponse], error) {
	cfg, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}

	now := time.Now()
	cutoffMidnight := localStartOfDay(calendarDay(now).AddDate(0, 0, -(summaryHistoryDays-1)), now.Location())

	// One accumulator per repo and per plan; each operation in the pass below is
	// dispatched to at most one of each. Key repos by repo.Id so multiple pending
	// repos (Guid == "") never collide on the empty string key.
	repoAccs := make(map[string]*summaryAcc, len(cfg.Repos))   // keyed by repo ID
	repoIDsByGUID := make(map[string][]string, len(cfg.Repos)) // non-empty repo GUID -> repo IDs
	planAccs := make(map[string]*summaryAcc, len(cfg.Plans))   // keyed by plan ID
	for _, repo := range cfg.Repos {
		repoAccs[repo.Id] = newSummaryAcc(cutoffMidnight)
		if guid := repo.GetGuid(); guid != "" {
			repoIDsByGUID[guid] = append(repoIDsByGUID[guid], repo.Id)
		}
	}
	for _, plan := range cfg.Plans {
		planAccs[plan.Id] = newSummaryAcc(cutoffMidnight)
	}
	// Track the most recent successful stats operation per repo; used as a
	// fallback for repos whose backups are managed outside Backrest.
	repoLatestStats := make(map[string]*v1.RepoStats) // keyed by repo ID

	// Walk every operation for this instance, newest to oldest, dispatching backup,
	// indexed-snapshot, and repo-stats evidence to the relevant accumulators.
	if err := s.oplog.Query(oplog.Query{}.SetInstanceID(cfg.Instance).SetReversed(true), func(op *v1.Operation) error {
		if backupOp := op.GetOperationBackup(); backupOp != nil {
			if acc, ok := planAccs[op.PlanId]; ok {
				acc.observeBackup(op, backupOp)
			}
			for _, repoID := range repoIDsByGUID[op.RepoGuid] {
				repoAccs[repoID].observeBackup(op, backupOp)
			}
			return nil
		}
		if indexOp := op.GetOperationIndexSnapshot(); indexOp != nil {
			if acc, ok := planAccs[op.PlanId]; ok {
				acc.observeIndexedSnapshot(op, indexOp)
			}
			for _, repoID := range repoIDsByGUID[op.RepoGuid] {
				repoAccs[repoID].observeIndexedSnapshot(op, indexOp)
			}
			return nil
		}
		if statsOp := op.GetOperationStats(); statsOp != nil && statsOp.Stats != nil && op.Status == v1.OperationStatus_STATUS_SUCCESS {
			for _, repoID := range repoIDsByGUID[op.RepoGuid] {
				if _, exists := repoLatestStats[repoID]; !exists {
					repoLatestStats[repoID] = statsOp.Stats
				}
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("failed to query operations: %w", err)
	}

	response := &v1.SummaryDashboardResponse{
		ConfigPath: env.ConfigFilePath(),
		DataPath:   env.DataDir(),
	}
	for _, repo := range cfg.Repos {
		acc := repoAccs[repo.Id]
		acc.resolve(repoLatestStats[repo.Id])
		response.RepoSummaries = append(response.RepoSummaries,
			acc.finalize(repo.Id, now, repoAllowedStaleness(cfg, repo.Id, now)))
	}
	for _, plan := range cfg.Plans {
		acc := planAccs[plan.Id]
		acc.resolve(nil)
		response.PlanSummaries = append(response.PlanSummaries,
			acc.finalize(plan.Id, now, allowedStaleness(plan.Schedule, now)))
	}

	return connect.NewResponse(response), nil
}

// allowedStaleness converts a schedule to the maximum acceptable gap between
// OK backups, or 0 when there is no expectation (disabled or unparseable).
func allowedStaleness(sched *v1.Schedule, now time.Time) time.Duration {
	period, err := protoutil.NominalPeriod(sched, now)
	if err != nil {
		if !errors.Is(err, protoutil.ErrScheduleDisabled) {
			zap.S().Warnf("summary dashboard: nominal period: %v", err)
		}
		return 0
	}
	return time.Duration(float64(period) * overdueGraceFactor)
}

// repoAllowedStaleness is the widest allowed staleness among plans targeting
// the repo: a repo day is overdue only when even the slowest plan should have run.
func repoAllowedStaleness(cfg *v1.Config, repoID string, now time.Time) time.Duration {
	var widest time.Duration
	for _, plan := range cfg.Plans {
		if plan.Repo != repoID {
			continue
		}
		if a := allowedStaleness(plan.Schedule, now); a > widest {
			widest = a
		}
	}
	return widest
}

// calendarDay maps t's local date to UTC midnight so day keys ignore DST.
func calendarDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// localStartOfDay returns loc midnight for utcDay, or 01:00 if 00:00 is skipped by DST.
func localStartOfDay(utcDay time.Time, loc *time.Location) time.Time {
	if t := time.Date(utcDay.Year(), utcDay.Month(), utcDay.Day(), 0, 0, 0, 0, loc); calendarDay(t).Equal(utcDay) {
		return t
	}
	return time.Date(utcDay.Year(), utcDay.Month(), utcDay.Day(), 1, 0, 0, 0, loc)
}

// localMidnight truncates t to the start of its local calendar day.
func localMidnight(t time.Time) time.Time {
	return localStartOfDay(calendarDay(t), t.Location())
}

// summaryDayAcc accumulates per-day backup stats for the dashboard history strip.
type summaryDayAcc struct {
	bytesAdded   int64
	bytesScanned int64
	statusCounts map[v1.OperationStatus]int64
}

type chartEntry struct {
	flowID      int64
	timestampMs int64
	durationMs  int64
	status      v1.OperationStatus
	bytesAdded  int64
}

type okBackupCandidate struct {
	startTime           time.Time
	snapshotID          string
	snapshotForgot      bool
	totalBytesProcessed int64
}

type indexedSnapshotEvidence struct {
	snapshotID string
	flowID     int64
	startTime  time.Time
	endTimeMs  int64
	summary    *v1.SnapshotSummary
}

type backupSummary interface {
	GetDataAdded() int64
	GetTotalBytesProcessed() int64
}

// summaryAcc accumulates the backup and indexed-snapshot operations for one
// plan or repo into a dashboard summary.
type summaryAcc struct {
	loc       *time.Location
	cutoffDay time.Time

	backupsExamined  int64
	bytesScanned30   int64
	bytesAdded30     int64
	backupsFailed30  int64
	backupsSuccess30 int64
	backupsWarning30 int64
	nextBackupTime   int64
	protectedBytes   int64
	totalSnapshots   int64
	chartEntries     []chartEntry

	// Per-day accumulators keyed by the day's UTC-midnight unix millis. oldestDay
	// tracks the earliest in-window day with a backup; reachedCutoff means backups
	// exist beyond the window, so the history strip spans the full window.
	perDay        map[int64]*summaryDayAcc
	oldestDay     time.Time
	reachedCutoff bool

	// Times of in-window OK backups (success or warning, not a dry run), which
	// reset the staleness clock, plus the most recent OK backup before the window.
	okBackupDates            []time.Time
	lastOkBackupBeforeWindow time.Time

	// Tracking across the full oplog pass so unmatched indexed snapshots (#1307),
	// all-forgotten snapshot states (#1379), and stats-only repos (#1257) resolve
	// accurately regardless of oplog entry ordering.
	seenBackupSnapshotIDs map[string]struct{}
	okBackups             []okBackupCandidate
	sawAnyIndexSnapshot   bool
	activeSnapshotIDs     map[string]struct{}
	forgottenSnapshotIDs  map[string]struct{}
	indexedSnapshotsByID  map[string]indexedSnapshotEvidence
	resolved              bool
}

func newSummaryAcc(cutoffMidnight time.Time) *summaryAcc {
	return &summaryAcc{
		loc:                   cutoffMidnight.Location(),
		cutoffDay:             calendarDay(cutoffMidnight),
		perDay:                make(map[int64]*summaryDayAcc),
		seenBackupSnapshotIDs: make(map[string]struct{}),
		activeSnapshotIDs:     make(map[string]struct{}),
		forgottenSnapshotIDs:  make(map[string]struct{}),
		indexedSnapshotsByID:  make(map[string]indexedSnapshotEvidence),
	}
}

func (a *summaryAcc) observeBackup(op *v1.Operation, backupOp *v1.OperationBackup) {
	startTime := time.UnixMilli(op.UnixTimeStartMs).In(a.loc)
	opDay := calendarDay(startTime)
	if op.GetStatus() == v1.OperationStatus_STATUS_PENDING {
		if !opDay.Before(a.cutoffDay) && (a.nextBackupTime == 0 || op.UnixTimeStartMs < a.nextBackupTime) {
			a.nextBackupTime = op.UnixTimeStartMs
		}
		return
	}

	rawSummary := backupOp.GetLastStatus().GetSummary()
	snapID := op.SnapshotId
	if snapID == "" && !backupOp.DryRun {
		snapID = rawSummary.GetSnapshotId()
	}
	if snapID != "" && !backupOp.DryRun {
		a.seenBackupSnapshotIDs[snapID] = struct{}{}
	}

	// Dry runs don't reset the staleness clock, matching the scheduler's view.
	isOkBackup := (op.Status == v1.OperationStatus_STATUS_SUCCESS ||
		op.Status == v1.OperationStatus_STATUS_WARNING) && !backupOp.DryRun

	var summary backupSummary
	if rawSummary != nil {
		summary = rawSummary
	}
	a.observeCompletedBackup(startTime, op.UnixTimeEndMs, op.FlowId, op.Status, isOkBackup, backupOp.DryRun, summary)

	if isOkBackup {
		a.okBackups = append(a.okBackups, okBackupCandidate{
			startTime:           startTime,
			snapshotID:          snapID,
			snapshotForgot:      backupOp.SnapshotForgot,
			totalBytesProcessed: rawSummary.GetTotalBytesProcessed(),
		})
	}
}

func (a *summaryAcc) observeIndexedSnapshot(op *v1.Operation, indexOp *v1.OperationIndexSnapshot) {
	snap := indexOp.GetSnapshot()
	snapID := snap.GetId()
	if snapID == "" {
		snapID = op.GetSnapshotId()
	}
	if snapID == "" {
		return
	}
	a.sawAnyIndexSnapshot = true

	if indexOp.Forgot {
		a.forgottenSnapshotIDs[snapID] = struct{}{}
		delete(a.activeSnapshotIDs, snapID)
		delete(a.indexedSnapshotsByID, snapID)
		return
	}

	if _, forgotten := a.forgottenSnapshotIDs[snapID]; forgotten {
		return
	}

	a.activeSnapshotIDs[snapID] = struct{}{}

	if snap == nil {
		return
	}
	startMs := snap.UnixTimeMs
	if startMs == 0 {
		startMs = op.UnixTimeStartMs
	}
	ev := indexedSnapshotEvidence{
		snapshotID: snapID,
		flowID:     op.FlowId,
		startTime:  time.UnixMilli(startMs).In(a.loc),
		endTimeMs:  op.UnixTimeEndMs,
		summary:    snap.Summary,
	}
	if existing, exists := a.indexedSnapshotsByID[snapID]; !exists || (existing.summary == nil && snap.Summary != nil) {
		a.indexedSnapshotsByID[snapID] = ev
	}
}

func (a *summaryAcc) observeCompletedBackup(
	startTime time.Time,
	endTimeMs int64,
	flowID int64,
	status v1.OperationStatus,
	isOkBackup bool,
	isDryRun bool,
	summary backupSummary,
) {
	var bytesAdded int64
	if summary != nil {
		bytesAdded = summary.GetDataAdded()
	}
	a.chartEntries = append(a.chartEntries, chartEntry{
		flowID: flowID, timestampMs: startTime.UnixMilli(), durationMs: max(endTimeMs-startTime.UnixMilli(), 1000), status: status, bytesAdded: bytesAdded,
	})
	if isDryRun {
		return
	}

	opDay := calendarDay(startTime.In(a.loc))

	// Backups older than the 30-day window don't affect 30-day totals or day buckets,
	// but still supply the staleness anchor, protected_bytes, and recent_backups so
	// plans whose backups all predate the window don't appear as having no backups yet.
	if opDay.Before(a.cutoffDay) {
		a.reachedCutoff = true
		if isOkBackup && (a.lastOkBackupBeforeWindow.IsZero() || startTime.After(a.lastOkBackupBeforeWindow)) {
			a.lastOkBackupBeforeWindow = startTime
		}
	} else {
		a.backupsExamined++

		switch status {
		case v1.OperationStatus_STATUS_SUCCESS:
			a.backupsSuccess30++
		case v1.OperationStatus_STATUS_ERROR:
			a.backupsFailed30++
		case v1.OperationStatus_STATUS_WARNING:
			a.backupsWarning30++
		}

		if isOkBackup {
			a.okBackupDates = append(a.okBackupDates, startTime)
		}

		if summary != nil {
			a.bytesScanned30 += summary.GetTotalBytesProcessed()
			a.bytesAdded30 += summary.GetDataAdded()
		}

		// Update the per-day aggregate for this backup's day.
		dayMs := opDay.UnixMilli()
		acc := a.perDay[dayMs]
		if acc == nil {
			acc = &summaryDayAcc{statusCounts: make(map[v1.OperationStatus]int64)}
			a.perDay[dayMs] = acc
		}
		acc.statusCounts[status]++
		if summary != nil {
			acc.bytesAdded += summary.GetDataAdded()
			acc.bytesScanned += summary.GetTotalBytesProcessed()
		}
		if a.oldestDay.IsZero() || opDay.Before(a.oldestDay) {
			a.oldestDay = opDay
		}
	}
}

// resolve integrates unmatched non-forgotten indexed snapshots (#1307) and computes
// protectedBytes and totalSnapshots (#1379, #1257) after the full oplog pass.
func (a *summaryAcc) resolve(repoStats *v1.RepoStats) {
	if a.resolved {
		return
	}
	a.resolved = true

	compareEvidenceNewestFirst := func(x, y indexedSnapshotEvidence) int {
		if c := y.startTime.Compare(x.startTime); c != 0 {
			return c
		}
		return cmp.Compare(x.snapshotID, y.snapshotID)
	}

	// 1. Feed unmatched non-forgotten indexed snapshots as backup evidence.
	// observeIndexedSnapshot already excludes entries present in forgottenSnapshotIDs.
	unmatched := make([]indexedSnapshotEvidence, 0, len(a.indexedSnapshotsByID))
	for snapID, ev := range a.indexedSnapshotsByID {
		if _, seen := a.seenBackupSnapshotIDs[snapID]; !seen {
			unmatched = append(unmatched, ev)
		}
	}
	slices.SortStableFunc(unmatched, compareEvidenceNewestFirst)
	for _, ev := range unmatched {
		var summary backupSummary
		if ev.summary != nil {
			summary = ev.summary
		}
		a.observeCompletedBackup(ev.startTime, ev.endTimeMs, ev.flowID, v1.OperationStatus_STATUS_SUCCESS, true, false, summary)
		a.okBackups = append(a.okBackups, okBackupCandidate{
			startTime:           ev.startTime,
			snapshotID:          ev.snapshotID,
			totalBytesProcessed: ev.summary.GetTotalBytesProcessed(),
		})
	}

	slices.SortStableFunc(a.okBackups, func(x, y okBackupCandidate) int {
		return y.startTime.Compare(x.startTime)
	})

	// 2. If all snapshots were forgotten (either via OperationIndexSnapshot
	// Forgot=true or post-GC OperationBackup SnapshotForgot=true), zero
	// protectedBytes and totalSnapshots without resurrecting repo stats.
	allForgotten := false
	if a.sawAnyIndexSnapshot {
		allForgotten = len(a.activeSnapshotIDs) == 0
	} else if len(a.okBackups) > 0 {
		allForgotten = !slices.ContainsFunc(a.okBackups, func(b okBackupCandidate) bool {
			return !b.snapshotForgot
		})
	}
	if allForgotten {
		a.protectedBytes = 0
		a.totalSnapshots = 0
		return
	}

	if a.sawAnyIndexSnapshot {
		a.totalSnapshots = int64(len(a.activeSnapshotIDs))
	}

	// 3. Resolve ProtectedBytes from the newest non-forgotten OK backup, falling
	// back to active indexed snapshots and then repo stats.
	for _, b := range a.okBackups {
		if b.snapshotForgot {
			continue
		}
		if b.snapshotID != "" {
			if _, forgotten := a.forgottenSnapshotIDs[b.snapshotID]; forgotten {
				continue
			}
		}
		if b.totalBytesProcessed > 0 {
			a.protectedBytes = b.totalBytesProcessed
			break
		}
	}

	if a.protectedBytes == 0 && a.sawAnyIndexSnapshot {
		active := make([]indexedSnapshotEvidence, 0, len(a.indexedSnapshotsByID))
		for _, ev := range a.indexedSnapshotsByID {
			active = append(active, ev)
		}
		slices.SortStableFunc(active, compareEvidenceNewestFirst)
		for _, ev := range active {
			if bytes := ev.summary.GetTotalBytesProcessed(); bytes > 0 {
				a.protectedBytes = bytes
				break
			}
		}
	}

	if a.protectedBytes == 0 && repoStats != nil {
		a.protectedBytes = repoStats.TotalSize
		if !a.sawAnyIndexSnapshot {
			a.totalSnapshots = repoStats.SnapshotCount
		}
	}
}

// finalize builds the summary proto. allowedStaleness > 0 enables overdue
// detection on the day history. finalize does not mutate the accumulator.
func (a *summaryAcc) finalize(id string, now time.Time, allowedStaleness time.Duration) *v1.SummaryDashboardResponse_Summary {
	loc := now.Location()
	today := calendarDay(now)

	backupsExamined := a.backupsExamined
	if backupsExamined == 0 {
		backupsExamined = 1 // prevent division by zero for avg calculations
	}

	// OK backups ascending: these reset the staleness clock. The pre-window
	// anchor counts only when the window has no OK backup of its own, so a fully
	// stalled plan still flags every day, while an overdue stretch that ended
	// before the window's first OK backup is resolved history and stays muted.
	okBackupDates := slices.Clone(a.okBackupDates)
	if len(okBackupDates) == 0 && !a.lastOkBackupBeforeWindow.IsZero() {
		okBackupDates = append(okBackupDates, a.lastOkBackupBeforeWindow)
	}
	slices.SortFunc(okBackupDates, func(x, y time.Time) int { return x.Compare(y) })

	// Flatten the per-day map into buckets ordered oldest-first, one per consecutive day
	// from the oldest active day (or the window start, if older backups exist) through
	// today; absent days get empty buckets. The client matches buckets to days by their
	// distance from the newest bucket, and renders days before the span as "before start".
	start := today
	if a.reachedCutoff {
		start = a.cutoffDay
	} else if !a.oldestDay.IsZero() {
		start = a.oldestDay
	}
	var history []*v1.SummaryDashboardResponse_DayStatusBucket
	var lastOkBackup time.Time
	nextOkBackup := 0
	for day := start; !day.After(today); day = day.AddDate(0, 0, 1) {
		dayStart := localStartOfDay(day, loc)
		bucket := &v1.SummaryDashboardResponse_DayStatusBucket{
			TimestampMs: dayStart.UnixMilli(),
		}
		if acc := a.perDay[day.UnixMilli()]; acc != nil {
			bucket.BytesAdded = acc.bytesAdded
			bucket.BytesScanned = acc.bytesScanned
			for status, count := range acc.statusCounts {
				bucket.StatusCounts = append(bucket.StatusCounts, &v1.SummaryDashboardResponse_StatusAndCount{
					Status: status,
					Count:  count,
				})
			}
		}

		// A day is overdue when, at its close (clamped to now for today), the newest
		// OK backup is older than the allowed staleness AND the day had no OK backup
		// of its own. Days before the first OK backup ever are exempt: the scheduler
		// anchors to the first real run. Requiring the day itself to be empty keeps
		// sub-daily schedules honest: an hourly plan whose last run was at noon still
		// backed the day up even though midnight is well past the allowed gap, so the
		// day must render as backed-up, not overdue.
		if allowedStaleness > 0 {
			checkpoint := localStartOfDay(day.AddDate(0, 0, 1), loc)
			if checkpoint.After(now) {
				checkpoint = now
			}
			for nextOkBackup < len(okBackupDates) && !okBackupDates[nextOkBackup].After(checkpoint) {
				lastOkBackup = okBackupDates[nextOkBackup]
				nextOkBackup++
			}
			// lastOkBackup <= checkpoint <= day+1, so lastOkBackup.Before(day) is
			// exactly "the newest OK backup landed on an earlier day" — this day had none.
			bucket.Overdue = !lastOkBackup.IsZero() &&
				lastOkBackup.Before(dayStart) &&
				checkpoint.Sub(lastOkBackup) > allowedStaleness
		}

		history = append(history, bucket)
	}

	entries := slices.Clone(a.chartEntries)
	slices.SortStableFunc(entries, func(x, y chartEntry) int {
		return cmp.Compare(y.timestampMs, x.timestampMs)
	})
	if len(entries) > summaryChartBackups {
		entries = entries[:summaryChartBackups]
	}
	chart := &v1.SummaryDashboardResponse_BackupChart{}
	if len(entries) > 0 {
		chart.FlowId = make([]int64, len(entries))
		chart.TimestampMs = make([]int64, len(entries))
		chart.DurationMs = make([]int64, len(entries))
		chart.Status = make([]v1.OperationStatus, len(entries))
		chart.BytesAdded = make([]int64, len(entries))
		for i, e := range entries {
			chart.FlowId[i] = e.flowID
			chart.TimestampMs[i] = e.timestampMs
			chart.DurationMs[i] = e.durationMs
			chart.Status[i] = e.status
			chart.BytesAdded[i] = e.bytesAdded
		}
	}

	return &v1.SummaryDashboardResponse_Summary{
		Id:                        id,
		BytesScannedLast_30Days:   a.bytesScanned30,
		BytesAddedLast_30Days:     a.bytesAdded30,
		BackupsFailed_30Days:      a.backupsFailed30,
		BackupsWarningLast_30Days: a.backupsWarning30,
		BackupsSuccessLast_30Days: a.backupsSuccess30,
		BytesScannedAvg:           a.bytesScanned30 / backupsExamined,
		BytesAddedAvg:             a.bytesAdded30 / backupsExamined,
		NextBackupTimeMs:          a.nextBackupTime,
		RecentBackups:             chart,
		ProtectedBytes:            a.protectedBytes,
		TotalSnapshots:            a.totalSnapshots,
		HistoryLast_30Days:        history,
	}
}
