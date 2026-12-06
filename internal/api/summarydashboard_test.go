package api

import (
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestSummaryOverdueFlags(t *testing.T) {
	// Fixed UTC reference: "today" is Jun 30 2026; the window is the prior 9 days.
	day := func(n int) time.Time { return time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC).AddDate(0, 0, n) }
	at := func(n int, hour int) time.Time { return day(n).Add(time.Duration(hour) * time.Hour) }
	now := at(9, 12) // noon on the last day

	tests := []struct {
		name                     string
		lastOkBackupBeforeWindow time.Time
		okBackupDates            []time.Time
		allowedGap               time.Duration
		expected                 []int // indices of days expected to be flagged overdue
	}{
		{
			name:          "no backups ever means no expectation",
			okBackupDates: nil,
			allowedGap:    24 * time.Hour,
			expected:      nil,
		},
		{
			name:          "daily cadence kept",
			okBackupDates: []time.Time{at(0, 1), at(1, 1), at(2, 1), at(3, 1), at(4, 1), at(5, 1), at(6, 1), at(7, 1), at(8, 1), at(9, 1)},
			allowedGap:    30 * time.Hour, // 24h * 1.25 grace
			expected:      nil,
		},
		{
			name:          "daily cadence with one skipped day",
			okBackupDates: []time.Time{at(0, 1), at(1, 1), at(2, 1), at(4, 1), at(5, 1), at(6, 1), at(7, 1), at(8, 1), at(9, 1)},
			allowedGap:    30 * time.Hour,
			// At day3's close the day2 01:00 backup is 47h old; day4 recovers with a
			// backup of its own (and renders as backed-up, not overdue).
			expected: []int{3},
		},
		{
			name:          "weekly cadence never overdue within window",
			okBackupDates: []time.Time{at(1, 2), at(8, 2)},
			allowedGap:    8 * 24 * time.Hour,
			expected:      nil,
		},
		{
			name:          "stalled plan flags tail days",
			okBackupDates: []time.Time{at(0, 1), at(1, 1)},
			allowedGap:    30 * time.Hour,
			// At day2's close the day1 01:00 backup is 47h old, and it only ages from there.
			expected: []int{2, 3, 4, 5, 6, 7, 8, 9},
		},
		{
			name:                     "pre-window staleness resolved in window stays muted",
			lastOkBackupBeforeWindow: day(-5),
			okBackupDates:            []time.Time{at(3, 1), at(5, 1), at(7, 1), at(9, 1)},
			allowedGap:               48 * time.Hour,
			// The stale day(-5) anchor is ignored because the window has its own good
			// backups: the overdue stretch ended before day3 and is resolved history.
			expected: nil,
		},
		{
			name:                     "fully stalled plan flags every day",
			lastOkBackupBeforeWindow: day(-5),
			okBackupDates:            nil,
			allowedGap:               48 * time.Hour,
			// No good backup in the window: the anchor drives staleness, and every
			// day closes more than 48h past it.
			expected: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9},
		},
		{
			name:          "sub-daily schedule with a backup each day is never overdue",
			okBackupDates: []time.Time{at(0, 2), at(1, 2), at(2, 2), at(3, 2), at(4, 2), at(5, 2), at(6, 2), at(7, 2), at(8, 2), at(9, 2)},
			allowedGap:    75 * time.Minute, // hourly cadence * 1.25 grace
			// Every day has an OK backup at 02:00. Its close (midnight) is ~22h past
			// that, far beyond the gap, but a day that backed up is never overdue.
			expected: nil,
		},
		{
			name:          "sub-daily schedule flags a fully missed day",
			okBackupDates: []time.Time{at(0, 2), at(1, 2), at(3, 2), at(4, 2), at(5, 2), at(6, 2), at(7, 2), at(8, 2), at(9, 2)}, // day2 missing
			allowedGap:    75 * time.Minute,
			// Day 2 has no OK backup of its own and closes far past the allowed gap;
			// day 3 recovers with its own backup and stays backed-up.
			expected: []int{2},
		},
		{
			name:          "gap exactly at allowed staleness is not overdue",
			okBackupDates: []time.Time{at(0, 0), at(2, 0), at(4, 0), at(6, 0), at(8, 0)},
			allowedGap:    48 * time.Hour,
			// Every day's close lands at most exactly on a deadline, never past one.
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			acc := newSummaryAcc(day(0))
			acc.reachedCutoff = true // span the full window from day 0
			acc.okBackupDates = tt.okBackupDates
			acc.lastOkBackupBeforeWindow = tt.lastOkBackupBeforeWindow

			history := acc.finalize("test", now, tt.allowedGap).HistoryLast_30Days
			if len(history) != 10 {
				t.Fatalf("expected 10 day buckets, got %d", len(history))
			}
			expectedSet := make(map[int]bool)
			for _, i := range tt.expected {
				expectedSet[i] = true
			}
			for i, bucket := range history {
				if bucket.Overdue != expectedSet[i] {
					t.Errorf("day %d: overdue = %v, want %v", i, bucket.Overdue, expectedSet[i])
				}
			}
		})
	}
}

func TestSummaryAccPreWindowBackups(t *testing.T) {
	now := time.Date(2026, 6, 30, 12, 0, 0, 0, time.UTC)
	cutoff := localMidnight(now).AddDate(0, 0, -(summaryHistoryDays - 1))

	t.Run("ignores pre-window pending ops and dry-run protected_bytes", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		// In-window dry run (5 days ago): recorded in chart, does not set protected_bytes.
		acc.observe(&v1.Operation{
			FlowId:          1,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: now.AddDate(0, 0, -5).UnixMilli(),
			UnixTimeEndMs:   now.AddDate(0, 0, -5).Add(time.Minute).UnixMilli(),
		}, &v1.OperationBackup{
			DryRun: true,
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 9999, DataAdded: 0},
			}},
		})
		// Stale pre-window pending op (35 days ago): ignored completely.
		acc.observe(&v1.Operation{
			FlowId:          2,
			Status:          v1.OperationStatus_STATUS_PENDING,
			UnixTimeStartMs: now.AddDate(0, 0, -35).UnixMilli(),
		}, &v1.OperationBackup{})
		// Real pre-window OK backup (45 days ago): sets protected_bytes and appears in recent_backups.
		acc.observe(&v1.Operation{
			FlowId:          3,
			Status:          v1.OperationStatus_STATUS_SUCCESS,
			UnixTimeStartMs: now.AddDate(0, 0, -45).UnixMilli(),
			UnixTimeEndMs:   now.AddDate(0, 0, -45).Add(2 * time.Minute).UnixMilli(),
		}, &v1.OperationBackup{
			LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
				Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 4200, DataAdded: 123},
			}},
		})

		s := acc.finalize("plan", now, 0)
		if s.NextBackupTimeMs != 0 {
			t.Errorf("expected NextBackupTimeMs=0 for stale pre-window pending op, got %d", s.NextBackupTimeMs)
		}
		if s.ProtectedBytes != 4200 {
			t.Errorf("expected ProtectedBytes=4200, got %d", s.ProtectedBytes)
		}
		if len(s.RecentBackups.FlowId) != 2 || s.RecentBackups.FlowId[0] != 1 || s.RecentBackups.FlowId[1] != 3 {
			t.Errorf("expected RecentBackups flow IDs [1, 3], got %v", s.RecentBackups.FlowId)
		}
	})

	t.Run("caps recent_backups at summaryChartBackups across pre-window ops", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		for i := 0; i < summaryChartBackups+10; i++ {
			ts := now.AddDate(0, 0, -(40 + i)).UnixMilli()
			acc.observe(&v1.Operation{
				FlowId:          int64(i + 1),
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: ts,
				UnixTimeEndMs:   ts + 1000,
			}, &v1.OperationBackup{})
		}
		s := acc.finalize("plan", now, 0)
		if len(s.RecentBackups.TimestampMs) != summaryChartBackups {
			t.Errorf("expected %d recent_backups, got %d", summaryChartBackups, len(s.RecentBackups.TimestampMs))
		}
	})

	t.Run("retains day status and prevents overdue flags for forgotten-snapshot backups", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		// Simulate 10 daily backups (newest-first), where days 7..9 ago have SnapshotForgot=true.
		for daysAgo := 0; daysAgo < 10; daysAgo++ {
			ts := localMidnight(now).AddDate(0, 0, -daysAgo).Add(2 * time.Hour).UnixMilli()
			acc.observe(&v1.Operation{
				FlowId:          int64(10 - daysAgo),
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: ts,
				UnixTimeEndMs:   ts + 60_000,
			}, &v1.OperationBackup{
				SnapshotForgot: daysAgo >= 7,
				LastStatus: &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{
					Summary: &v1.BackupProgressSummary{TotalBytesProcessed: 4096, DataAdded: 100},
				}},
			})
		}

		s := acc.finalize("daily-plan", now, 30*time.Hour)
		if s.BackupsSuccessLast_30Days != 10 {
			t.Errorf("expected BackupsSuccessLast_30Days=10, got %d", s.BackupsSuccessLast_30Days)
		}
		if len(s.HistoryLast_30Days) != 10 {
			t.Fatalf("expected 10 history buckets, got %d", len(s.HistoryLast_30Days))
		}
		for i, b := range s.HistoryLast_30Days {
			if b.Overdue {
				t.Errorf("day %d: expected Overdue=false, got true", i)
			}
			if len(b.StatusCounts) != 1 || b.StatusCounts[0].Status != v1.OperationStatus_STATUS_SUCCESS || b.StatusCounts[0].Count != 1 {
				t.Errorf("day %d: expected 1 STATUS_SUCCESS, got %+v", i, b.StatusCounts)
			}
		}
	})

	t.Run("multiple hourly backups within 30 days trigger no false overdue flags", func(t *testing.T) {
		acc := newSummaryAcc(cutoff)
		// 5 days * 24 hourly backups = 120 backups, oldest 96 with SnapshotForgot=true.
		for h := 0; h < 120; h++ {
			ts := now.Add(-time.Duration(h) * time.Hour).UnixMilli()
			acc.observe(&v1.Operation{
				FlowId:          int64(120 - h),
				Status:          v1.OperationStatus_STATUS_SUCCESS,
				UnixTimeStartMs: ts,
				UnixTimeEndMs:   ts + 1000,
			}, &v1.OperationBackup{
				SnapshotForgot: h >= 24,
			})
		}

		s := acc.finalize("hourly-plan", now, 75*time.Minute)
		if s.BackupsSuccessLast_30Days != 120 {
			t.Errorf("expected BackupsSuccessLast_30Days=120, got %d", s.BackupsSuccessLast_30Days)
		}
		for i, b := range s.HistoryLast_30Days {
			if b.Overdue {
				t.Errorf("day %d: unexpected Overdue=true for hourly plan", i)
			}
		}
	})
}
