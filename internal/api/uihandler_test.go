package api

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/garethgeorge/backrest/gen/go/types"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestPreviewSchedule(t *testing.T) {
	t.Parallel()
	h := NewBackrestUIHandler(nil, nil, nil, nil)
	ctx := context.Background()

	tests := []struct {
		name      string
		req       *v1.PreviewScheduleRequest
		wantValid bool
		wantCount int
		wantErr   bool
	}{
		{
			name:      "nil schedule",
			req:       &v1.PreviewScheduleRequest{},
			wantValid: false,
			wantErr:   true,
		},
		{
			name: "disabled schedule",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Disabled{Disabled: true},
				},
			},
			wantValid: true,
			wantCount: 0,
		},
		{
			name: "5-field cron defaults to 3 runs",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 2 * * *"},
					Clock:    v1.Schedule_CLOCK_LOCAL,
				},
			},
			wantValid: true,
			wantCount: 3,
		},
		{
			name: "6-field year-last cron",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 0 1 1 * 2030"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
				Count: 2,
			},
			wantValid: true,
			wantCount: 1,
		},
		{
			name: "7-field second-first year-last cron",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "30 0 2 * * MON-FRI 2030-2035"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
				Count: 3,
			},
			wantValid: true,
			wantCount: 3,
		},
		{
			name: "@daily alias",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "@daily"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			},
			wantValid: true,
			wantCount: 3,
		},
		{
			name: "nth weekday 1#1",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 0 * * 1#1"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			},
			wantValid: true,
			wantCount: 3,
		},
		{
			name: "last day L",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 0 L * *"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			},
			wantValid: true,
			wantCount: 3,
		},
		{
			name: "nearest weekday 15W",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 0 15W * *"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			},
			wantValid: true,
			wantCount: 3,
		},
		{
			name: "CLOCK_LAST_RUN_TIME returns concrete example runs",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 3 * * *"},
					Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
				},
			},
			wantValid: true,
			wantCount: 3,
		},
		{
			name: "count capped at 20",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
				Count: 50,
			},
			wantValid: true,
			wantCount: 20,
		},
		{
			name: "MaxFrequencyHours",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 6},
					Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
				},
				Count: 4,
			},
			wantValid: true,
			wantCount: 4,
		},
		{
			name: "invalid syntax hour 25",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 25 * * *"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			},
			wantValid: false,
			wantErr:   true,
		},
		{
			name: "impossible date Feb 30",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 0 30 2 *"},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			},
			wantValid: false,
			wantErr:   true,
		},
		{
			name: "empty cron",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: ""},
					Clock:    v1.Schedule_CLOCK_UTC,
				},
			},
			wantValid: false,
			wantErr:   true,
		},
		{
			name: "unknown clock enum",
			req: &v1.PreviewScheduleRequest{
				Schedule: &v1.Schedule{
					Schedule: &v1.Schedule_Cron{Cron: "0 2 * * *"},
					Clock:    v1.Schedule_Clock(99),
				},
			},
			wantValid: false,
			wantErr:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := h.PreviewSchedule(ctx, connect.NewRequest(tc.req))
			if err != nil {
				t.Fatalf("PreviewSchedule() returned unexpected connect error: %v", err)
			}
			if resp.Msg.Valid != tc.wantValid {
				t.Fatalf("Valid = %v, want %v (error=%q)", resp.Msg.Valid, tc.wantValid, resp.Msg.Error)
			}
			if tc.wantErr && resp.Msg.Error == "" {
				t.Fatalf("expected non-empty Error string")
			}
			if !tc.wantErr && resp.Msg.Error != "" {
				t.Fatalf("unexpected Error = %q", resp.Msg.Error)
			}
			if len(resp.Msg.NextRunTimesMs) != tc.wantCount {
				t.Fatalf("len(NextRunTimesMs) = %d, want %d", len(resp.Msg.NextRunTimesMs), tc.wantCount)
			}
			for i := 1; i < len(resp.Msg.NextRunTimesMs); i++ {
				if resp.Msg.NextRunTimesMs[i] <= resp.Msg.NextRunTimesMs[i-1] {
					t.Fatalf("run times not strictly increasing: %v", resp.Msg.NextRunTimesMs)
				}
			}
		})
	}
}

func TestPreviewScheduleClockSemantics(t *testing.T) {
	t.Parallel()
	h := NewBackrestUIHandler(nil, nil, nil, nil)
	ctx := context.Background()

	utcResp, err := h.PreviewSchedule(ctx, connect.NewRequest(&v1.PreviewScheduleRequest{
		Schedule: &v1.Schedule{
			Schedule: &v1.Schedule_Cron{Cron: "0 4 * * *"},
			Clock:    v1.Schedule_CLOCK_UTC,
		},
		Count: 2,
	}))
	if err != nil || !utcResp.Msg.Valid || len(utcResp.Msg.NextRunTimesMs) != 2 {
		t.Fatalf("UTC preview failed: resp=%v err=%v", utcResp, err)
	}
	for _, ms := range utcResp.Msg.NextRunTimesMs {
		tm := time.UnixMilli(ms).UTC()
		if tm.Hour() != 4 || tm.Minute() != 0 {
			t.Fatalf("expected UTC 04:00, got %v", tm)
		}
	}

	localResp, err := h.PreviewSchedule(ctx, connect.NewRequest(&v1.PreviewScheduleRequest{
		Schedule: &v1.Schedule{
			Schedule: &v1.Schedule_Cron{Cron: "0 4 * * *"},
			Clock:    v1.Schedule_CLOCK_LOCAL,
		},
		Count: 2,
	}))
	if err != nil || !localResp.Msg.Valid || len(localResp.Msg.NextRunTimesMs) != 2 {
		t.Fatalf("Local preview failed: resp=%v err=%v", localResp, err)
	}
	for _, ms := range localResp.Msg.NextRunTimesMs {
		tm := time.UnixMilli(ms).Local()
		if tm.Hour() != 4 || tm.Minute() != 0 {
			t.Fatalf("expected Local 04:00, got %v", tm)
		}
	}
}

func TestPathAutocomplete(t *testing.T) {
	t.Parallel()
	h := NewBackrestUIHandler(nil, nil, nil, nil)
	ctx := context.Background()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "alpha.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "beta"), 0o700); err != nil {
		t.Fatal(err)
	}

	resp, err := h.PathAutocomplete(ctx, connect.NewRequest(&types.StringValue{Value: dir}))
	if err != nil {
		t.Fatalf("PathAutocomplete() error = %v", err)
	}
	got := resp.Msg.GetValues()
	if !slices.Contains(got, "alpha.txt") || !slices.Contains(got, "beta") {
		t.Fatalf("PathAutocomplete() = %v, want alpha.txt and beta", got)
	}

	missing, err := h.PathAutocomplete(ctx, connect.NewRequest(&types.StringValue{Value: filepath.Join(dir, "does-not-exist")}))
	if err != nil {
		t.Fatalf("PathAutocomplete(missing) error = %v", err)
	}
	if len(missing.Msg.GetValues()) != 0 {
		t.Fatalf("expected empty list for missing path, got %v", missing.Msg.GetValues())
	}
}
