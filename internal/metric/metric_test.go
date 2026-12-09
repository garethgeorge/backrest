package metric

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func gaugeOrCounterValue(t *testing.T, m prometheus.Metric) float64 {
	t.Helper()
	var out dto.Metric
	if err := m.Write(&out); err != nil {
		t.Fatalf("write metric: %v", err)
	}
	if out.Counter != nil {
		return out.Counter.GetValue()
	}
	return out.Gauge.GetValue()
}

func countSeries(c prometheus.Collector) int {
	ch := make(chan prometheus.Metric, 100)
	c.Collect(ch)
	close(ch)
	return len(ch)
}

func TestInitTaskSeriesRegistersZeroCounters(t *testing.T) {
	r := initRegistry()
	r.InitTaskSeries("repo1", "plan1", "backup")

	for _, status := range taskStatuses {
		c, err := r.tasksRun.GetMetricWithLabelValues("repo1", "plan1", "backup", status)
		if err != nil {
			t.Fatalf("get counter: %v", err)
		}
		if got := gaugeOrCounterValue(t, c); got != 0 {
			t.Errorf("status %q: want 0, got %v", status, got)
		}
	}
	if got := countSeries(r.tasksRun); got != len(taskStatuses) {
		t.Errorf("want %d series, got %d", len(taskStatuses), got)
	}

	// Re-initializing must not reset existing values.
	r.RecordTaskRun("repo1", "plan1", "backup", 1, "success")
	r.InitTaskSeries("repo1", "plan1", "backup")
	if got := gaugeOrCounterValue(t, r.tasksRun.WithLabelValues("repo1", "plan1", "backup", "success")); got != 1 {
		t.Errorf("want 1 after run + re-init, got %v", got)
	}
	if ts := gaugeOrCounterValue(t, r.lastTaskCompletion.WithLabelValues("repo1", "plan1", "backup", "success")); ts <= 0 {
		t.Errorf("want completion timestamp set, got %v", ts)
	}
}
