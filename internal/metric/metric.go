package metric

import (
	"net/http"
	"slices"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	globalRegistry = initRegistry()
)

func initRegistry() *Registry {

	commonDims := []string{"repo_id", "plan_id"}

	registry := &Registry{
		reg: prometheus.NewRegistry(),
		backupBytesProcessed: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_backup_bytes_processed",
			Help: "The total number of bytes processed during a backup",
		}, commonDims),
		backupBytesAdded: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_backup_bytes_added",
			Help: "The total number of bytes added during a backup",
		}, commonDims),
		backupFileWarnings: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_backup_file_warnings",
			Help: "The total number of file warnings during a backup",
		}, commonDims),
		tasksDuration: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_tasks_duration_secs",
			Help: "The duration of a task in seconds",
		}, append(slices.Clone(commonDims), "task_type")),
		tasksRun: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "backrest_tasks_run_total",
			Help: "The total number of tasks run",
		}, append(slices.Clone(commonDims), "task_type", "status")),
		lastTaskStatus: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_last_task_status",
			Help: "The status of the last task",
		}, append(slices.Clone(commonDims), "task_type", "status")),
		lastTaskCompletion: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "backrest_last_task_completion_timestamp_seconds",
			Help: "Unix timestamp of the last completion of a task, by status",
		}, append(slices.Clone(commonDims), "task_type", "status")),
	}

	registry.reg.MustRegister(registry.backupBytesProcessed)
	registry.reg.MustRegister(registry.backupBytesAdded)
	registry.reg.MustRegister(registry.backupFileWarnings)
	registry.reg.MustRegister(registry.tasksDuration)
	registry.reg.MustRegister(registry.tasksRun)
	registry.reg.MustRegister(registry.lastTaskStatus)
	registry.reg.MustRegister(registry.lastTaskCompletion)

	return registry
}

func GetRegistry() *Registry {
	return globalRegistry
}

type Registry struct {
	reg                  *prometheus.Registry
	backupBytesProcessed *prometheus.GaugeVec
	backupBytesAdded     *prometheus.GaugeVec
	backupFileWarnings   *prometheus.GaugeVec
	tasksDuration        *prometheus.GaugeVec
	tasksRun             *prometheus.CounterVec
	lastTaskStatus       *prometheus.GaugeVec
	lastTaskCompletion   *prometheus.GaugeVec
}

// taskStatuses are the status label values recorded by RecordTaskRun.
var taskStatuses = []string{"success", "failed"}

func normalizeIDs(repoID, planID string) (string, string) {
	if repoID == "" {
		repoID = "_unassociated_"
	}
	if planID == "" {
		planID = "_unassociated_"
	}
	return repoID, planID
}

// InitTaskSeries pre-registers the backrest_tasks_run_total series for the given
// repo, plan and task type at zero for every status. Without this a counter
// series only appears after its first increment (already at 1), so scrapers that
// compute deltas cannot observe that first run (e.g. the first backup after a
// restart). It is safe to call repeatedly; existing values are left untouched.
func (r *Registry) InitTaskSeries(repoID, planID, taskType string) {
	repoID, planID = normalizeIDs(repoID, planID)
	for _, status := range taskStatuses {
		r.tasksRun.WithLabelValues(repoID, planID, taskType, status)
	}
}

func (r *Registry) Handler() http.Handler {
	return promhttp.HandlerFor(r.reg, promhttp.HandlerOpts{})
}

func (r *Registry) RecordTaskRun(repoID, planID, taskType string, duration_secs float64, status string) {
	repoID, planID = normalizeIDs(repoID, planID)
	r.lastTaskStatus.DeletePartialMatch(prometheus.Labels{"repo_id": repoID, "plan_id": planID, "task_type": taskType})
	if status == "success" {
		r.lastTaskStatus.WithLabelValues(repoID, planID, taskType, status).Set(0)
	} else if status == "failed" {
		r.lastTaskStatus.WithLabelValues(repoID, planID, taskType, status).Set(1)
	} else {
		r.lastTaskStatus.WithLabelValues(repoID, planID, taskType, status).Set(-1)
	}
	r.tasksRun.WithLabelValues(repoID, planID, taskType, status).Inc()
	r.tasksDuration.WithLabelValues(repoID, planID, taskType).Set(duration_secs)
	r.lastTaskCompletion.WithLabelValues(repoID, planID, taskType, status).SetToCurrentTime()
}

func (r *Registry) RecordBackupSummary(repoID, planID string, bytesProcessed, bytesAdded int64, fileWarnings int64) {
	r.backupBytesProcessed.WithLabelValues(repoID, planID).Set(float64(bytesProcessed))
	r.backupBytesAdded.WithLabelValues(repoID, planID).Set(float64(bytesAdded))
	r.backupFileWarnings.WithLabelValues(repoID, planID).Set(float64(fileWarnings))
}
