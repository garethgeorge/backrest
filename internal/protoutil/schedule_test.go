package protoutil_test

import (
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveSchedule(t *testing.T) {
	// Cron expressions are evaluated in the reference time's own zone, so use
	// Local here to match the CLOCK_LOCAL cases below.
	now := time.Date(2023, 10, 1, 10, 0, 0, 0, time.Local) // Sunday, Oct 1st 2023 10:00 Local

	tests := []struct {
		name        string
		schedule    *v1.Schedule
		lastRan     time.Time
		curTime     time.Time
		expected    time.Time
		expectError bool
	}{
		{
			name: "MaxFrequencyDays - 1 day",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_MaxFrequencyDays{
					MaxFrequencyDays: 1,
				},
			},
			lastRan:  now.Add(-24 * time.Hour),
			curTime:  now,
			expected: now.Add(24 * time.Hour),
		},
		{
			name: "Cron - Every minute",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_Cron{
					Cron: "* * * * *",
				},
			},
			lastRan:  now,
			curTime:  now,
			expected: now.Add(1 * time.Minute),
		},
		{
			name: "Cron - Sunday (0) - Should work",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_Cron{
					Cron: "0 10 * * 0", // 10:00 AM on Sunday
				},
			},
			lastRan: now.Add(-1 * time.Hour),
			curTime: now,
			// now is Sunday 10:00:00.
			// If we are exactly at scheduled time, Next() usually returns next slot?
			// Let's assume next slot is next week.
			expected: now.Add(7 * 24 * time.Hour),
		},
		{
			name: "Cron - First Monday of the month (#)",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_Cron{
					Cron: "0 0 * * 1#1",
				},
			},
			lastRan: now,
			curTime: now,
			// Oct 1st 2023 is a Sunday, so the first Monday is Oct 2nd.
			expected: time.Date(2023, 10, 2, 0, 0, 0, 0, time.Local),
		},
		{
			name: "Cron - Last day of the month (L)",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_Cron{
					Cron: "0 0 L * *",
				},
			},
			lastRan:  now,
			curTime:  now,
			expected: time.Date(2023, 10, 31, 0, 0, 0, 0, time.Local),
		},
		{
			name: "Cron - CLOCK_LAST_RUN_TIME with zero lastRan is due immediately",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
				Schedule: &v1.Schedule_Cron{
					Cron: "0 0 1 * *",
				},
			},
			lastRan:  time.Time{},
			curTime:  now,
			expected: now,
		},
		{
			name: "Cron - CLOCK_LAST_RUN_TIME with zero lastRan still rejects impossible cron",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
				Schedule: &v1.Schedule_Cron{
					Cron: "0 0 30 2 *",
				},
			},
			lastRan:     time.Time{},
			curTime:     now,
			expectError: true,
		},
		{
			name: "Cron - CLOCK_LAST_RUN_TIME with zero lastRan still rejects invalid cron",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
				Schedule: &v1.Schedule_Cron{
					Cron: "not a cron",
				},
			},
			lastRan:     time.Time{},
			curTime:     now,
			expectError: true,
		},
		{
			name: "Cron - CLOCK_LAST_RUN_TIME with non-zero lastRan",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
				Schedule: &v1.Schedule_Cron{
					Cron: "0 0 1 * *",
				},
			},
			lastRan:  time.Date(2023, 9, 15, 0, 0, 0, 0, time.Local),
			curTime:  now,
			expected: time.Date(2023, 10, 1, 0, 0, 0, 0, time.Local),
		},
		{
			name: "MaxFrequencyDays - CLOCK_LAST_RUN_TIME with zero lastRan is due immediately",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
				Schedule: &v1.Schedule_MaxFrequencyDays{
					MaxFrequencyDays: 7,
				},
			},
			lastRan:  time.Time{},
			curTime:  now,
			expected: now,
		},
		{
			name: "MaxFrequencyHours - CLOCK_LAST_RUN_TIME with zero lastRan is due immediately",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
				Schedule: &v1.Schedule_MaxFrequencyHours{
					MaxFrequencyHours: 1,
				},
			},
			lastRan:  time.Time{},
			curTime:  now,
			expected: now,
		},
		{
			name: "Disabled - CLOCK_LAST_RUN_TIME with zero lastRan returns error",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LAST_RUN_TIME,
				Schedule: &v1.Schedule_Disabled{
					Disabled: true,
				},
			},
			lastRan:     time.Time{},
			curTime:     now,
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := protoutil.ResolveSchedule(tt.schedule, tt.lastRan, tt.curTime)
			if tt.expectError {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.WithinDuration(t, tt.expected, got, 1*time.Second)
			}
		})
	}
}

func TestValidateSchedule(t *testing.T) {
	tests := []struct {
		name          string
		schedule      *v1.Schedule
		expectError   bool
		errorContains string
	}{
		{
			name: "Valid Cron (0)",
			schedule: &v1.Schedule{
				Schedule: &v1.Schedule_Cron{Cron: "0 10 * * 0"},
			},
			expectError: false,
		},
		{
			name: "Valid Cron (7) - Sunday, same as 0",
			schedule: &v1.Schedule{
				Schedule: &v1.Schedule_Cron{Cron: "0 10 * * 7"},
			},
			expectError: false,
		},
		{
			name: "Valid Frequency",
			schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1},
			},
			expectError: false,
		},
		// Extended (Quartz-style) syntax. cronstrue renders these in the WebUI, so
		// the backend must accept everything the schedule form is willing to show.
		{
			name:        "Nth weekday of month (#)",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 1#1"}},
			expectError: false,
		},
		{
			name:        "Nth weekday of month by name",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * MON#1"}},
			expectError: false,
		},
		{
			name:        "Last weekday of month (L)",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 5L"}},
			expectError: false,
		},
		{
			name:        "Last day of month (L)",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 L * *"}},
			expectError: false,
		},
		{
			name:        "Nearest weekday (W)",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 15W * *"}},
			expectError: false,
		},
		{
			name:        "Descriptor",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "@daily"}},
			expectError: false,
		},
		// Day-of-week ranges ending in 7 parse but never fire under the upstream
		// (archived) gorhill parser; the hashicorp fork resolves 7 to Sunday.
		{
			name:        "Day of week range ending in 7",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 1-7"}},
			expectError: false,
		},
		{
			name:        "Day of week range MON-SUN",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * MON-SUN"}},
			expectError: false,
		},
		{
			name:          "Nth weekday out of range",
			schedule:      &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 1#6"}},
			expectError:   true,
			errorContains: "invalid cron",
		},
		{
			name:          "Expression that never matches a real date",
			schedule:      &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 30 2 *"}},
			expectError:   true,
			errorContains: "never matches a real date",
		},
		{
			name:        "Step larger than the hour range (accepted before v1.15.0)",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "15 4/24 * * *"}},
			expectError: false,
		},
		{
			name:        "Wildcard step larger than the minute range",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "*/60 1 * * *"}},
			expectError: false,
		},
		{
			name:        "Range with a step larger than the hour range",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 2-23/24 * * *"}},
			expectError: false,
		},
		{
			name:          "Out-of-range end with an oversized step is rejected",
			schedule:      &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 2-24/24 * * *"}},
			expectError:   true,
			errorContains: "invalid cron",
		},
		{
			name:          "Out-of-range end in a list with an oversized step is rejected",
			schedule:      &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 1,2-24/24 * * *"}},
			expectError:   true,
			errorContains: "invalid cron",
		},
		{
			name:          "Out-of-range start with an oversized step is rejected",
			schedule:      &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 24/24 * * *"}},
			expectError:   true,
			errorContains: "invalid cron",
		},
		{
			name:          "Zero step is still rejected",
			schedule:      &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 4/0 * * *"}},
			expectError:   true,
			errorContains: "invalid cron",
		},
		{
			name:          "Empty cron",
			schedule:      &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: ""}},
			expectError:   true,
			errorContains: "empty cron expression",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := protoutil.ValidateSchedule(tt.schedule)
			if tt.expectError {
				assert.Error(t, err)
				if tt.errorContains != "" {
					assert.Contains(t, err.Error(), tt.errorContains)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestResolveScheduleClockZone pins down which zone a cron expression's
// wall-clock fields are interpreted in. The parser evaluates against the
// reference time's own location, and ResolveSchedule picks that location from
// the schedule's clock, so CLOCK_UTC fires on UTC wall-clock rather than the
// host's local wall-clock.
func TestResolveScheduleClockZone(t *testing.T) {
	curTime := time.Date(2023, 10, 1, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		name  string
		clock v1.Schedule_Clock
		zone  *time.Location
	}{
		{name: "UTC clock fires on UTC wall-clock", clock: v1.Schedule_CLOCK_UTC, zone: time.UTC},
		{name: "Local clock fires on local wall-clock", clock: v1.Schedule_CLOCK_LOCAL, zone: time.Local},
		{name: "Default clock fires on local wall-clock", clock: v1.Schedule_CLOCK_DEFAULT, zone: time.Local},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := protoutil.ResolveSchedule(&v1.Schedule{
				Clock:    tt.clock,
				Schedule: &v1.Schedule_Cron{Cron: "0 3 * * *"}, // 03:00 daily
			}, curTime, curTime)
			require.NoError(t, err)
			assert.Equal(t, 3, got.In(tt.zone).Hour(), "expected 03:00 in %v, got %v", tt.zone, got)
			assert.Equal(t, 0, got.In(tt.zone).Minute())
		})
	}
}

func transactionalTimeEqual(t1, t2 time.Time) bool {
	return t1.Equal(t2)
}

func TestNominalPeriod(t *testing.T) {
	// Fixed reference time in UTC so DST transitions can't widen sampled cron gaps.
	from := time.Date(2023, 10, 1, 10, 0, 0, 0, time.UTC) // Sunday, Oct 1st 2023 10:00

	tests := []struct {
		name        string
		schedule    *v1.Schedule
		expected    time.Duration
		expectError bool
	}{
		{
			name:     "MaxFrequencyDays",
			schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 7}},
			expected: 7 * 24 * time.Hour,
		},
		{
			name:     "MaxFrequencyHours",
			schedule: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 6}},
			expected: 6 * time.Hour,
		},
		{
			name:     "Cron daily",
			schedule: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * *"}},
			expected: 24 * time.Hour,
		},
		{
			name:     "Cron weekly",
			schedule: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 0"}},
			expected: 7 * 24 * time.Hour,
		},
		{
			name: "Cron weekdays only uses widest gap",
			// 9am Mon-Fri: the widest quiet stretch is Friday 9am -> Monday 9am.
			schedule: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 9 * * 1-5"}},
			expected: 72 * time.Hour,
		},
		{
			name: "Cron first Monday of month uses widest gap",
			// First Mondays sit 28 or 35 days apart depending on the month.
			schedule: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 1#1"}},
			expected: 35 * 24 * time.Hour,
		},
		{
			name:        "Disabled",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}},
			expectError: true,
		},
		{
			name:        "Nil schedule",
			schedule:    &v1.Schedule{},
			expectError: true,
		},
		{
			name:        "Invalid cron",
			schedule:    &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "not a cron"}},
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := protoutil.NominalPeriod(tt.schedule, from)
			if tt.expectError {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.expected, got)
			}
		})
	}
}

// FuzzValidateSchedule guards the cron parser against panics on arbitrary
// expressions. Schedules come from the config file, so a panic here would take
// down the server rather than surface as a validation error.
func FuzzValidateSchedule(f *testing.F) {
	for _, seed := range []string{
		"* * * * *", "0 0 * * 1#1", "0 0 L * *", "0 0 15W * *", "@daily",
		"0 0 * * 1-7", "not a cron", "", "* * * * * * *", "0 0 30 2 *",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, cron string) {
		sched := &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: cron}}
		now := time.Now()
		if err := protoutil.ValidateSchedule(sched); err != nil {
			return
		}
		// Anything that validates must resolve without error or zero-time for standard
		// clocks and for CLOCK_LAST_RUN_TIME with both zero and non-zero lastRan.
		for _, tc := range []struct {
			clock   v1.Schedule_Clock
			lastRan time.Time
		}{
			{clock: v1.Schedule_CLOCK_DEFAULT, lastRan: now},
			{clock: v1.Schedule_CLOCK_LOCAL, lastRan: now},
			{clock: v1.Schedule_CLOCK_LAST_RUN_TIME, lastRan: now},
			{clock: v1.Schedule_CLOCK_LAST_RUN_TIME, lastRan: time.Time{}},
		} {
			next, err := protoutil.ResolveSchedule(&v1.Schedule{
				Clock:    tc.clock,
				Schedule: &v1.Schedule_Cron{Cron: cron},
			}, tc.lastRan, now)
			require.NoError(t, err, "cron %q clock %v lastRan=%v", cron, tc.clock, tc.lastRan)
			assert.False(t, next.IsZero(), "cron %q clock %v resolved to zero", cron, tc.clock)
		}
		// Exercise CLOCK_UTC and NominalPeriod to guard against panics; year-pinned or
		// zone-boundary crons may validly cross 2099 in UTC or have <8 occurrences.
		_, _ = protoutil.ResolveSchedule(&v1.Schedule{
			Clock:    v1.Schedule_CLOCK_UTC,
			Schedule: &v1.Schedule_Cron{Cron: cron},
		}, now, now)
		_, _ = protoutil.NominalPeriod(sched, now)
	})
}

func TestValidateResolveScheduleContractAndBoundaries(t *testing.T) {
	t.Run("validator_resolver_nominal_period_matrix", func(t *testing.T) {
		now := time.Date(2025, 6, 15, 10, 0, 0, 0, time.Local)
		lastRuns := []struct {
			name    string
			lastRan time.Time
		}{
			{name: "zero_last_ran", lastRan: time.Time{}},
			{name: "prior_last_ran", lastRan: now.Add(-2 * time.Hour)},
		}
		clocks := []v1.Schedule_Clock{
			v1.Schedule_CLOCK_DEFAULT,
			v1.Schedule_CLOCK_LOCAL,
			v1.Schedule_CLOCK_UTC,
			v1.Schedule_CLOCK_LAST_RUN_TIME,
		}
		schedules := []struct {
			name  string
			sched *v1.Schedule
		}{
			{name: "MaxFrequencyHours_1", sched: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1}}},
			{name: "MaxFrequencyHours_24", sched: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 24}}},
			{name: "MaxFrequencyDays_1", sched: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1}}},
			{name: "MaxFrequencyDays_30", sched: &v1.Schedule{Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 30}}},
			{name: "Cron_every_minute", sched: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "* * * * *"}}},
			{name: "Cron_daily", sched: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * *"}}},
			{name: "Cron_monthly", sched: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 1 * *"}}},
			{name: "Cron_dow_0", sched: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 0"}}},
			{name: "Cron_dow_7", sched: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 7"}}},
			{name: "Cron_dow_range_1_7", sched: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 1-7"}}},
			{name: "Cron_nth_weekday", sched: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 1#1"}}},
			{name: "Cron_last_dom", sched: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 L * *"}}},
			{name: "Cron_nearest_weekday", sched: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "0 0 15W * *"}}},
			{name: "Cron_alias_daily", sched: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "@daily"}}},
			{name: "Cron_alias_monthly", sched: &v1.Schedule{Schedule: &v1.Schedule_Cron{Cron: "@monthly"}}},
		}

		for _, s := range schedules {
			for _, clock := range clocks {
				for _, lr := range lastRuns {
					sched := &v1.Schedule{
						Clock:    clock,
						Schedule: s.sched.Schedule,
					}
					require.NoError(t, protoutil.ValidateSchedule(sched), "%s/%v/%s", s.name, clock, lr.name)

					next, err := protoutil.ResolveSchedule(sched, lr.lastRan, now)
					require.NoError(t, err, "%s/%v/%s", s.name, clock, lr.name)
					assert.False(t, next.IsZero(), "%s/%v/%s resolved to zero", s.name, clock, lr.name)
					assert.NotZero(t, next.UnixMilli(), "%s/%v/%s resolved to Unix epoch 0", s.name, clock, lr.name)

					period, err := protoutil.NominalPeriod(sched, now)
					require.NoError(t, err, "%s/%v/%s nominal period", s.name, clock, lr.name)
					assert.Greater(t, period, time.Duration(0), "%s/%v/%s period", s.name, clock, lr.name)
				}
			}
		}
	})

	t.Run("boundary_inputs", func(t *testing.T) {
		for _, clock := range []v1.Schedule_Clock{
			v1.Schedule_CLOCK_LOCAL,
			v1.Schedule_CLOCK_UTC,
			v1.Schedule_CLOCK_LAST_RUN_TIME,
		} {
			_, err := protoutil.ResolveSchedule(&v1.Schedule{
				Clock:    clock,
				Schedule: &v1.Schedule_Cron{Cron: "0 0 1 * *"},
			}, time.Time{}, time.Time{})
			assert.Error(t, err, "zero curTime should fail under %v", clock)
		}

		laLoc, err := time.LoadLocation("America/Los_Angeles")
		if err != nil {
			t.Skipf("America/Los_Angeles timezone unavailable: %v", err)
		}

		for _, tc := range []struct {
			name        string
			clock       v1.Schedule_Clock
			cron        string
			lastRan     time.Time
			curTime     time.Time
			wantNonZero bool
		}{
			{
				name:        "unix_epoch_utc_monthly",
				clock:       v1.Schedule_CLOCK_UTC,
				cron:        "0 0 1 * *",
				lastRan:     time.Unix(0, 0).UTC(),
				curTime:     time.Unix(0, 0).UTC(),
				wantNonZero: true,
			},
			{
				name:        "unix_epoch_utc_every_minute",
				clock:       v1.Schedule_CLOCK_UTC,
				cron:        "* * * * *",
				lastRan:     time.Unix(0, 0).UTC(),
				curTime:     time.Unix(0, 0).UTC(),
				wantNonZero: true,
			},
			{
				name:        "unix_epoch_la_last_run_monthly",
				clock:       v1.Schedule_CLOCK_LAST_RUN_TIME,
				cron:        "0 0 1 * *",
				lastRan:     time.Unix(0, 0).In(laLoc),
				curTime:     time.Unix(0, 0).In(laLoc),
				wantNonZero: true,
			},
			{
				name:        "unix_epoch_la_last_run_every_minute",
				clock:       v1.Schedule_CLOCK_LAST_RUN_TIME,
				cron:        "* * * * *",
				lastRan:     time.Unix(0, 0).In(laLoc),
				curTime:     time.Unix(0, 0).In(laLoc),
				wantNonZero: true,
			},
			{
				name:    "pre_1970_last_run_time",
				clock:   v1.Schedule_CLOCK_LAST_RUN_TIME,
				cron:    "0 0 1 * *",
				lastRan: time.Date(1960, 6, 15, 12, 0, 0, 0, time.UTC),
				curTime: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
			},
		} {
			next, err := protoutil.ResolveSchedule(&v1.Schedule{
				Clock:    tc.clock,
				Schedule: &v1.Schedule_Cron{Cron: tc.cron},
			}, tc.lastRan, tc.curTime)
			require.NoError(t, err, tc.name)
			assert.False(t, next.IsZero(), tc.name)
			if tc.wantNonZero {
				assert.NotZero(t, next.UnixMilli(), tc.name)
			}
		}

		// Leap day: Feb 29, 2024 and skipping to Feb 29, 2028.
		nextLeap, err := protoutil.ResolveSchedule(&v1.Schedule{
			Clock:    v1.Schedule_CLOCK_UTC,
			Schedule: &v1.Schedule_Cron{Cron: "0 0 29 2 *"},
		}, time.Time{}, time.Date(2024, 2, 28, 0, 0, 0, 0, time.UTC))
		require.NoError(t, err)
		assert.Equal(t, time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC), nextLeap)

		nextLeap2, err := protoutil.ResolveSchedule(&v1.Schedule{
			Clock:    v1.Schedule_CLOCK_UTC,
			Schedule: &v1.Schedule_Cron{Cron: "0 0 29 2 *"},
		}, time.Time{}, time.Date(2024, 2, 29, 1, 0, 0, 0, time.UTC))
		require.NoError(t, err)
		assert.Equal(t, time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC), nextLeap2)

		// DST transitions in America/Los_Angeles (2024-03-10 spring forward, 2024-11-03 fall back).
		springFrom := time.Date(2024, 3, 10, 1, 0, 0, 0, laLoc)
		for _, cron := range []string{"30 2 * * *", "0 3 * * *"} {
			next, err := protoutil.ResolveSchedule(&v1.Schedule{
				Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
				Schedule: &v1.Schedule_Cron{Cron: cron},
			}, springFrom, springFrom)
			require.NoError(t, err, "spring forward %s", cron)
			assert.True(t, next.After(springFrom), "spring forward %s: %v <= %v", cron, next, springFrom)
		}

		fallFrom := time.Date(2024, 11, 3, 0, 30, 0, 0, laLoc)
		fallNext, err := protoutil.ResolveSchedule(&v1.Schedule{
			Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
			Schedule: &v1.Schedule_Cron{Cron: "30 1 * * *"},
		}, fallFrom, fallFrom)
		require.NoError(t, err)
		assert.True(t, fallNext.After(fallFrom), "fall back: %v <= %v", fallNext, fallFrom)
	})
}
