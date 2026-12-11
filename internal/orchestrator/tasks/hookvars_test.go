package tasks

import (
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/pkg/restic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHookVarsEventName(t *testing.T) {
	// for every value of condition, check that the event name is correct
	values := v1.Hook_Condition(0).Descriptor().Values()
	for i := 0; i < values.Len(); i++ {
		condition := v1.Hook_Condition(values.Get(i).Number())
		if condition == v1.Hook_CONDITION_UNKNOWN {
			continue
		}

		vars := HookVars{}
		if vars.EventName(condition) == "unknown" {
			t.Errorf("unexpected event name for condition %v", condition)
		}
	}
}

func TestHookVarsFormatDuration(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{name: "zero", in: 0.0, want: "0s"},
		{name: "zero duration", in: time.Duration(0), want: "0s"},
		{name: "sub-millisecond rounds down to zero", in: 400 * time.Microsecond, want: "0s"},
		{name: "sub-millisecond rounds up to 1ms", in: 500 * time.Microsecond, want: "1ms"},
		{name: "short duration keeps milliseconds", in: 1234500 * time.Microsecond, want: "1.235s"},
		{name: "short duration in seconds keeps milliseconds", in: 1.2345, want: "1.235s"},
		{name: "just below 10s rounds to milliseconds", in: 9999400 * time.Microsecond, want: "9.999s"},
		{name: "9.9996s edge rounds up to 10s", in: 9999600 * time.Microsecond, want: "10s"},
		{name: "exactly 10s", in: 10 * time.Second, want: "10s"},
		{name: "just above 10s rounds to seconds", in: 10400 * time.Millisecond, want: "10s"},
		{name: "seconds only", in: 45.2, want: "45s"},
		{name: "3m30.4s rounds to seconds", in: 210400 * time.Millisecond, want: "3m30s"},
		{name: "raw float from issue", in: 200.71928629, want: "3m21s"},
		{name: "hours, minutes and seconds", in: 5025.0, want: "1h23m45s"},
		{name: "hours with fractional seconds", in: time.Hour + 23*time.Minute + 45500*time.Millisecond, want: "1h23m46s"},
		{name: "integer seconds", in: 90, want: "1m30s"},
		{name: "int64 seconds", in: int64(3600), want: "1h0m0s"},
		{name: "unsupported type", in: "200", want: ""},
		{name: "nil", in: nil, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, HookVars{}.FormatDuration(tc.in))
		})
	}
}

func TestSummaryFormatsTotalDuration(t *testing.T) {
	vars := HookVars{
		Event:         v1.Hook_CONDITION_SNAPSHOT_SUCCESS,
		SnapshotStats: &restic.BackupProgressEntry{TotalDuration: 200.71928629},
	}
	got, err := vars.Summary()
	require.NoError(t, err)
	assert.Contains(t, got, "- Total duration: 3m21s\n")
	assert.NotContains(t, got, "200.71928629")
}
