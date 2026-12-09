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

func TestHookVarsFormatDurationSeconds(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{name: "zero", in: 0.0, want: "0s"},
		{name: "sub-second rounds down", in: 0.4, want: "0s"},
		{name: "sub-second rounds up", in: 0.6, want: "1s"},
		{name: "seconds only", in: 45.2, want: "45s"},
		{name: "raw float from issue", in: 200.71928629, want: "3m21s"},
		{name: "minutes and seconds", in: 200.2, want: "3m20s"},
		{name: "hours, minutes and seconds", in: 5025.0, want: "1h23m45s"},
		{name: "integer seconds", in: 90, want: "1m30s"},
		{name: "int64 seconds", in: int64(3600), want: "1h0m0s"},
		{name: "time.Duration", in: 200*time.Second + 719*time.Millisecond, want: "3m21s"},
		{name: "unsupported type", in: "200", want: ""},
		{name: "nil", in: nil, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, HookVars{}.FormatDurationSeconds(tc.in))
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
