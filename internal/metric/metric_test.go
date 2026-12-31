package metric

import (
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func value(t *testing.T, m prometheus.Metric) float64 {
	t.Helper()
	var out dto.Metric
	if err := m.Write(&out); err != nil {
		t.Fatalf("write metric: %v", err)
	}
	switch {
	case out.Counter != nil:
		return out.Counter.GetValue()
	case out.Gauge != nil:
		return out.Gauge.GetValue()
	}
	t.Fatalf("unsupported metric type")
	return 0
}

func countSeries(c prometheus.Collector) int {
	ch := make(chan prometheus.Metric, 100)
	c.Collect(ch)
	close(ch)
	return len(ch)
}

func TestSyncTaskSeriesRegistersZeroCounters(t *testing.T) {
	r := newRegistry()
	r.SyncTaskSeries([]string{"repo1"}, []string{"plan1"}, nil, []TaskSeries{{"repo1", "plan1", "backup"}})

	for _, status := range preRegisteredStatuses {
		if got := value(t, r.tasksRun.WithLabelValues("repo1", "plan1", "backup", string(status))); got != 0 {
			t.Errorf("status %q: want 0, got %v", status, got)
		}
	}
	if got := countSeries(r.tasksRun); got != len(preRegisteredStatuses) {
		t.Errorf("want %d series, got %d", len(preRegisteredStatuses), got)
	}

	// Re-syncing must not reset existing values.
	r.RecordTaskRun("repo1", "plan1", "backup", 1, TaskStatusSuccess)
	r.SyncTaskSeries([]string{"repo1"}, []string{"plan1"}, nil, []TaskSeries{{"repo1", "plan1", "backup"}})
	if got := value(t, r.tasksRun.WithLabelValues("repo1", "plan1", "backup", "success")); got != 1 {
		t.Errorf("want 1 after run + re-sync, got %v", got)
	}
	if ts := value(t, r.lastTaskCompletion.WithLabelValues("repo1", "plan1", "backup", "success")); ts <= 0 {
		t.Errorf("want completion timestamp set, got %v", ts)
	}
}

func TestSyncTaskSeriesDeletesRemovedConfig(t *testing.T) {
	r := newRegistry()
	r.SyncTaskSeries([]string{"repo1", "repo2"}, []string{"plan1", "plan2"}, []string{"_system_"}, []TaskSeries{
		{"repo1", "plan1", "backup"},
		{"repo2", "plan2", "backup"},
		{"repo2", "_system_", "prune"},
	})
	r.RecordBackupSummary("repo2", "plan2", 10, 5, 0)
	r.RecordRepoStats("repo2", 100, 200, 3)
	r.RecordTaskRun("", "", "stats", 1, TaskStatusSuccess) // unassociated is always kept

	// Remove plan2 but keep repo2: plan2's series go, repo2's system series stay.
	r.SyncTaskSeries([]string{"repo1", "repo2"}, []string{"plan1"}, []string{"_system_"}, []TaskSeries{
		{"repo1", "plan1", "backup"},
		{"repo2", "_system_", "prune"},
	})
	if got := countSeries(r.tasksRun); got != 2+2+1 {
		t.Errorf("after removing plan2: want 5 tasks_run series, got %d", got)
	}
	if got := countSeries(r.backupAddedBytes); got != 0 {
		t.Errorf("after removing plan2: want 0 backup series, got %d", got)
	}
	if got := countSeries(r.repoSnapshots); got != 1 {
		t.Errorf("repo2 still configured: want 1 repo series, got %d", got)
	}

	// Remove repo2 entirely.
	r.SyncTaskSeries([]string{"repo1"}, []string{"plan1"}, []string{"_system_"}, []TaskSeries{{"repo1", "plan1", "backup"}})
	if got := countSeries(r.tasksRun); got != 2+1 {
		t.Errorf("after removing repo2: want 3 tasks_run series, got %d", got)
	}
	if got := countSeries(r.repoSnapshots); got != 0 {
		t.Errorf("after removing repo2: want 0 repo series, got %d", got)
	}
}

func TestLastTaskStatusKeepsOnlyLatest(t *testing.T) {
	r := newRegistry()
	r.RecordTaskRun("repo1", "plan1", "backup", 1, TaskStatusFailed)
	r.RecordTaskRun("repo1", "plan1", "backup", 1, TaskStatusCancelled)
	if got := countSeries(r.lastTaskStatus); got != 1 {
		t.Fatalf("want 1 last_task_status series, got %d", got)
	}
	if got := value(t, r.lastTaskStatus.WithLabelValues("repo1", "plan1", "backup", "cancelled")); got != -1 {
		t.Errorf("cancelled: want -1, got %v", got)
	}
}

func TestRegistryConcurrentSyncAndRecord(t *testing.T) {
	r, stop := newRegistry(), make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				r.RecordTaskRun("repo-stale", "plan-stale", "backup", 1, TaskStatusSuccess)
				r.RecordBackupSummary("repo-stale", "plan-stale", 10, 5, 0)
				r.RecordRepoStats("repo-stale", 100, 200, 1)
			}
		}
	})
	syncKeep := func() {
		r.SyncTaskSeries([]string{"repo-keep"}, []string{"plan-keep"}, nil, []TaskSeries{{"repo-keep", "plan-keep", "backup"}})
	}
	for range 200 {
		syncKeep()
	}
	close(stop)
	wg.Wait()
	syncKeep()
	if countSeries(r.backupAddedBytes) != 0 || countSeries(r.repoSnapshots) != 0 || countSeries(r.tasksRun) != len(preRegisteredStatuses) {
		t.Fatalf("unexpected series counts: backup=%d repo=%d tasks=%d", countSeries(r.backupAddedBytes), countSeries(r.repoSnapshots), countSeries(r.tasksRun))
	}
}
