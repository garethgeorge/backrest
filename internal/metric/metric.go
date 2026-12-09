// Package metric exports backrest's Prometheus metrics, served at /metrics.
//
// All per-task and per-backup series carry repo_id and plan_id labels. Series
// for tasks backrest schedules automatically are pre-registered at zero via
// SyncTaskSeries so that counter increments (including the first run after a
// restart) are observable by rate()/increase(), and series belonging to repos
// or plans that are removed from the config are deleted.
package metric

import (
	"net/http"
	"slices"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// TaskStatus is the value of the status label on task metrics.
type TaskStatus string

const (
	TaskStatusSuccess TaskStatus = "success"
	TaskStatusFailed  TaskStatus = "failed"
	// TaskStatusCancelled is a run stopped by a user request or instance shutdown.
	TaskStatusCancelled TaskStatus = "cancelled"
	// TaskStatusRetrying is a failed attempt that will be retried.
	TaskStatusRetrying TaskStatus = "retrying"
)

// preRegisteredStatuses are initialized to zero for every known task so that
// alerting on success or failure works from the first run.
var preRegisteredStatuses = []TaskStatus{TaskStatusSuccess, TaskStatusFailed}

// unassociatedID replaces an empty repo or plan ID in label values.
const unassociatedID = "_unassociated_"

const (
	labelRepoID   = "repo_id"
	labelPlanID   = "plan_id"
	labelTaskType = "task_type"
	labelStatus   = "status"
)

var (
	repoPlanLabels   = []string{labelRepoID, labelPlanID}
	taskLabels       = []string{labelRepoID, labelPlanID, labelTaskType}
	taskStatusLabels = []string{labelRepoID, labelPlanID, labelTaskType, labelStatus}
	repoLabels       = []string{labelRepoID}
)

var globalRegistry = newRegistry()

// GetRegistry returns the process-wide metrics registry.
func GetRegistry() *Registry {
	return globalRegistry
}

// Registry holds backrest's Prometheus collectors.
type Registry struct {
	reg *prometheus.Registry

	tasksRun           *prometheus.CounterVec
	taskDuration       *prometheus.HistogramVec
	lastTaskStatus     *prometheus.GaugeVec
	lastTaskCompletion *prometheus.GaugeVec

	backupProcessedBytes *prometheus.GaugeVec
	backupAddedBytes     *prometheus.GaugeVec
	backupFileWarnings   *prometheus.GaugeVec

	repoSizeBytes             *prometheus.GaugeVec
	repoUncompressedSizeBytes *prometheus.GaugeVec
	repoSnapshots             *prometheus.GaugeVec

	buildInfo *prometheus.GaugeVec

	// Deprecated metrics, kept so existing dashboards keep working. They are
	// slated for removal in a future release.
	deprecatedTasksDuration        *prometheus.GaugeVec
	deprecatedBackupBytesProcessed *prometheus.GaugeVec
	deprecatedBackupBytesAdded     *prometheus.GaugeVec

	// mu guards seen and seenRepos, the label values that currently have
	// series, used to delete series for repos and plans removed from config.
	mu        sync.Mutex
	seen      map[repoPlan]struct{}
	seenRepos map[string]struct{}
}

type repoPlan struct{ repoID, planID string }

func newRegistry() *Registry {
	r := &Registry{
		reg:       prometheus.NewRegistry(),
		seen:      make(map[repoPlan]struct{}),
		seenRepos: make(map[string]struct{}),

		tasksRun: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "backrest_tasks_run_total",
			Help: "Total number of task runs, by outcome.",
		}, taskStatusLabels),
		taskDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "backrest_task_duration_seconds",
			Help: "Duration of task runs in seconds.",
			// 1s .. ~9h
			Buckets: prometheus.ExponentialBuckets(1, 4, 9),
		}, taskLabels),
		lastTaskStatus: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_last_task_status",
			Help: "Outcome of the most recent run of a task: 0 success, 1 failed, -1 cancelled or retrying. Only the latest status has a series.",
		}, taskStatusLabels),
		lastTaskCompletion: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_last_task_completion_timestamp_seconds",
			Help: "Unix timestamp of the most recent completion of a task, by outcome.",
		}, taskStatusLabels),

		backupProcessedBytes: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_backup_processed_bytes",
			Help: "Bytes processed by the most recent backup.",
		}, repoPlanLabels),
		backupAddedBytes: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_backup_added_bytes",
			Help: "Bytes added to the repo by the most recent backup.",
		}, repoPlanLabels),
		backupFileWarnings: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_backup_file_warnings",
			Help: "Files that could not be read during the most recent backup.",
		}, repoPlanLabels),

		repoSizeBytes: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_repo_size_bytes",
			Help: "Stored size of the repo as of the most recent stats run.",
		}, repoLabels),
		repoUncompressedSizeBytes: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_repo_uncompressed_size_bytes",
			Help: "Uncompressed size of the repo's data as of the most recent stats run.",
		}, repoLabels),
		repoSnapshots: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_repo_snapshots",
			Help: "Number of snapshots in the repo as of the most recent stats run.",
		}, repoLabels),

		buildInfo: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_build_info",
			Help: "Always 1; labelled with the running backrest version and commit.",
		}, []string{"version", "commit"}),

		deprecatedTasksDuration: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_tasks_duration_secs",
			Help: "Deprecated: use backrest_task_duration_seconds. Duration of the most recent task run in seconds.",
		}, taskLabels),
		deprecatedBackupBytesProcessed: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_backup_bytes_processed",
			Help: "Deprecated: use backrest_backup_processed_bytes.",
		}, repoPlanLabels),
		deprecatedBackupBytesAdded: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_backup_bytes_added",
			Help: "Deprecated: use backrest_backup_added_bytes.",
		}, repoPlanLabels),
	}

	r.reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		r.tasksRun,
		r.taskDuration,
		r.lastTaskStatus,
		r.lastTaskCompletion,
		r.backupProcessedBytes,
		r.backupAddedBytes,
		r.backupFileWarnings,
		r.repoSizeBytes,
		r.repoUncompressedSizeBytes,
		r.repoSnapshots,
		r.buildInfo,
		r.deprecatedTasksDuration,
		r.deprecatedBackupBytesProcessed,
		r.deprecatedBackupBytesAdded,
	)
	return r
}

// repoPlanVecs are the vectors labelled with repo_id and plan_id.
func (r *Registry) repoPlanVecs() []interface {
	DeletePartialMatch(prometheus.Labels) int
} {
	return []interface {
		DeletePartialMatch(prometheus.Labels) int
	}{
		r.tasksRun, r.taskDuration, r.lastTaskStatus, r.lastTaskCompletion,
		r.backupProcessedBytes, r.backupAddedBytes, r.backupFileWarnings,
		r.deprecatedTasksDuration, r.deprecatedBackupBytesProcessed, r.deprecatedBackupBytesAdded,
	}
}

func normalizeIDs(repoID, planID string) (string, string) {
	if repoID == "" {
		repoID = unassociatedID
	}
	if planID == "" {
		planID = unassociatedID
	}
	return repoID, planID
}

// track normalizes the IDs and records that series exist for the pair.
func (r *Registry) track(repoID, planID string) (string, string) {
	repoID, planID = normalizeIDs(repoID, planID)
	r.mu.Lock()
	r.seen[repoPlan{repoID, planID}] = struct{}{}
	r.mu.Unlock()
	return repoID, planID
}

func (r *Registry) Handler() http.Handler {
	return promhttp.HandlerFor(r.reg, promhttp.HandlerOpts{})
}

// SetBuildInfo publishes backrest_build_info for the running binary.
func (r *Registry) SetBuildInfo(version, commit string) {
	r.buildInfo.Reset()
	r.buildInfo.WithLabelValues(version, commit).Set(1)
}

// TaskSeries identifies a task that backrest expects to run.
type TaskSeries struct {
	RepoID   string
	PlanID   string
	TaskType string
}

// SyncTaskSeries brings the exported series in line with the current config.
//
// Every entry in expected gets its backrest_tasks_run_total series created at
// zero (existing values are left untouched). Series whose repo is not in
// repoIDs, or whose plan is not in planIDs or keepPlanIDs (for example the
// plan used for system tasks), are deleted, as are repo-level series for repos
// not in repoIDs.
func (r *Registry) SyncTaskSeries(repoIDs, planIDs, keepPlanIDs []string, expected []TaskSeries) {
	for _, s := range expected {
		repoID, planID := r.track(s.RepoID, s.PlanID)
		for _, status := range preRegisteredStatuses {
			r.tasksRun.WithLabelValues(repoID, planID, s.TaskType, string(status))
		}
	}

	keepPlan := func(planID string) bool {
		return planID == unassociatedID || slices.Contains(planIDs, planID) || slices.Contains(keepPlanIDs, planID)
	}

	r.mu.Lock()
	var stale []repoPlan
	for k := range r.seen {
		if (k.repoID != unassociatedID && !slices.Contains(repoIDs, k.repoID)) || !keepPlan(k.planID) {
			stale = append(stale, k)
			delete(r.seen, k)
		}
	}
	r.mu.Unlock()

	for _, k := range stale {
		labels := prometheus.Labels{labelRepoID: k.repoID, labelPlanID: k.planID}
		for _, v := range r.repoPlanVecs() {
			v.DeletePartialMatch(labels)
		}
	}

	r.mu.Lock()
	var staleRepos []string
	for repoID := range r.seenRepos {
		if !slices.Contains(repoIDs, repoID) {
			staleRepos = append(staleRepos, repoID)
			delete(r.seenRepos, repoID)
		}
	}
	r.mu.Unlock()
	for _, repoID := range staleRepos {
		for _, v := range []*prometheus.GaugeVec{r.repoSizeBytes, r.repoUncompressedSizeBytes, r.repoSnapshots} {
			v.DeleteLabelValues(repoID)
		}
	}
}

// RecordTaskRun records the outcome of a single task run.
func (r *Registry) RecordTaskRun(repoID, planID, taskType string, durationSecs float64, status TaskStatus) {
	repoID, planID = r.track(repoID, planID)

	r.lastTaskStatus.DeletePartialMatch(prometheus.Labels{labelRepoID: repoID, labelPlanID: planID, labelTaskType: taskType})
	statusValue := -1.0
	switch status {
	case TaskStatusSuccess:
		statusValue = 0
	case TaskStatusFailed:
		statusValue = 1
	}
	r.lastTaskStatus.WithLabelValues(repoID, planID, taskType, string(status)).Set(statusValue)

	r.tasksRun.WithLabelValues(repoID, planID, taskType, string(status)).Inc()
	r.lastTaskCompletion.WithLabelValues(repoID, planID, taskType, string(status)).SetToCurrentTime()
	r.taskDuration.WithLabelValues(repoID, planID, taskType).Observe(durationSecs)
	r.deprecatedTasksDuration.WithLabelValues(repoID, planID, taskType).Set(durationSecs)
}

// RecordBackupSummary records the summary of a completed backup.
func (r *Registry) RecordBackupSummary(repoID, planID string, bytesProcessed, bytesAdded int64, fileWarnings int64) {
	repoID, planID = r.track(repoID, planID)
	r.backupProcessedBytes.WithLabelValues(repoID, planID).Set(float64(bytesProcessed))
	r.backupAddedBytes.WithLabelValues(repoID, planID).Set(float64(bytesAdded))
	r.backupFileWarnings.WithLabelValues(repoID, planID).Set(float64(fileWarnings))
	r.deprecatedBackupBytesProcessed.WithLabelValues(repoID, planID).Set(float64(bytesProcessed))
	r.deprecatedBackupBytesAdded.WithLabelValues(repoID, planID).Set(float64(bytesAdded))
}

// RecordRepoStats records the result of a repo stats run.
func (r *Registry) RecordRepoStats(repoID string, sizeBytes, uncompressedSizeBytes, snapshots int64) {
	repoID, _ = normalizeIDs(repoID, "")
	r.mu.Lock()
	r.seenRepos[repoID] = struct{}{}
	r.mu.Unlock()
	r.repoSizeBytes.WithLabelValues(repoID).Set(float64(sizeBytes))
	r.repoUncompressedSizeBytes.WithLabelValues(repoID).Set(float64(uncompressedSizeBytes))
	r.repoSnapshots.WithLabelValues(repoID).Set(float64(snapshots))
}
