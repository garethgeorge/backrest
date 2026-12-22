package protoutil

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/hashicorp/cronexpr"
)

var ErrScheduleDisabled = errors.New("never")

// ScheduleEnabled returns true if the schedule is set and will actually fire,
// i.e. it is non-nil and its oneof case is not `disabled`. Use this (rather
// than a nil check) anywhere behavior branches on whether a scheduled policy
// is active: the WebUI serializes a {disabled: true} schedule for policies
// the user has turned off, so a non-nil schedule may still never run.
func ScheduleEnabled(sched *v1.Schedule) bool {
	if sched == nil {
		return false
	}
	switch sched.GetSchedule().(type) {
	case *v1.Schedule_Disabled, nil:
		return false
	default:
		return true
	}
}

// ResolveSchedule resolves a schedule to the next time it should run based on last execution.
// note that this is different from backup behavior which is always relative to the current time.
func ResolveSchedule(sched *v1.Schedule, lastRan time.Time, curTime time.Time) (time.Time, error) {
	var t time.Time
	neverRan := false
	switch sched.GetClock() {
	case v1.Schedule_CLOCK_DEFAULT, v1.Schedule_CLOCK_LOCAL:
		t = curTime.Local()
	case v1.Schedule_CLOCK_UTC:
		t = curTime.UTC()
	case v1.Schedule_CLOCK_LAST_RUN_TIME:
		t = lastRan
		neverRan = lastRan.IsZero()
	default:
		return time.Time{}, fmt.Errorf("unknown clock type: %v", sched.GetClock().String())
	}

	switch s := sched.GetSchedule().(type) {
	case *v1.Schedule_Disabled, nil:
		return time.Time{}, ErrScheduleDisabled
	case *v1.Schedule_MaxFrequencyDays:
		if neverRan && !curTime.IsZero() {
			return curTime, nil
		}
		return t.Add(time.Duration(s.MaxFrequencyDays) * 24 * time.Hour), nil
	case *v1.Schedule_MaxFrequencyHours:
		if neverRan && !curTime.IsZero() {
			return curTime, nil
		}
		return t.Add(time.Duration(s.MaxFrequencyHours) * time.Hour), nil
	case *v1.Schedule_Cron:
		cron, err := parseCron(s.Cron)
		if err != nil {
			return time.Time{}, fmt.Errorf("parse cron %q: %w", s.Cron, err)
		}
		if neverRan {
			// When no prior run exists, the task is immediately due; still validate
			// against curTime so impossible or expired expressions fail as usual.
			ref := curTime.Local()
			if next := cron.Next(ref); next.IsZero() || next.Before(ref) {
				return time.Time{}, fmt.Errorf("cron %q may be malformed, next scheduled time is in the past %v", s.Cron, ref)
			}
			return curTime, nil
		}
		// Next evaluates the expression against t's own location, so the clock
		// selection above (local / UTC / last run time) determines the zone the
		// cron's wall-clock fields are interpreted in.
		next := cron.Next(t)
		if next.IsZero() || next.Before(t) {
			return time.Time{}, fmt.Errorf("cron %q may be malformed, next scheduled time is in the past %v", s.Cron, t)
		}
		return next, nil
	default:
		return time.Time{}, fmt.Errorf("unknown schedule type: %T", s)
	}
}

// cronPeriodSamples is the number of consecutive fire-to-fire gaps sampled to
// estimate a cron schedule's nominal period; enough to span irregular patterns
// like weekdays-only (whose widest gap is the weekend).
const cronPeriodSamples = 8

// NominalPeriod returns the largest expected gap between consecutive runs of the
// schedule. It is a display-grade staleness bound, not a scheduling calculation.
func NominalPeriod(sched *v1.Schedule, from time.Time) (time.Duration, error) {
	switch s := sched.GetSchedule().(type) {
	case *v1.Schedule_Disabled, nil:
		return 0, ErrScheduleDisabled
	case *v1.Schedule_MaxFrequencyDays:
		return time.Duration(s.MaxFrequencyDays) * 24 * time.Hour, nil
	case *v1.Schedule_MaxFrequencyHours:
		return time.Duration(s.MaxFrequencyHours) * time.Hour, nil
	case *v1.Schedule_Cron:
		cron, err := parseCron(s.Cron)
		if err != nil {
			return 0, fmt.Errorf("parse cron %q: %w", s.Cron, err)
		}
		var maxGap time.Duration
		t := cron.Next(from)
		for i := 0; i < cronPeriodSamples; i++ {
			next := cron.Next(t)
			if next.IsZero() || !next.After(t) {
				return 0, fmt.Errorf("cron %q: could not compute consecutive run times", s.Cron)
			}
			if gap := next.Sub(t); gap > maxGap {
				maxGap = gap
			}
			t = next
		}
		return maxGap, nil
	default:
		return 0, fmt.Errorf("unknown schedule type: %T", s)
	}
}

// cronStepPattern matches a "*/N", "A/N" or "A-B/N" field with a numeric step.
var cronStepPattern = regexp.MustCompile(`^(\*|\d+)(-\d+)?/(\d+)$`)

// parseCron parses a cron expression with hashicorp/cronexpr, after rewriting
// steps larger than their field's range. Such steps were accepted by the parser
// backrest used before v1.15.0 (e.g. "30 1/24 * * *" runs at 01:30 daily) but are
// rejected by hashicorp/cronexpr with "invalid interval", which makes existing
// configs fail to load. A step larger than the field's maximum can only ever
// select the first value of the range, so the field is replaced with that value.
func parseCron(expr string) (*cronexpr.Expression, error) {
	fields := strings.Fields(expr)
	var maxes []int
	switch len(fields) {
	case 5: // minute hour day-of-month month day-of-week
		maxes = []int{59, 23, 31, 12, 6}
	case 6: // minute hour day-of-month month day-of-week year
		maxes = []int{59, 23, 31, 12, 6, 2099}
	case 7: // second minute hour day-of-month month day-of-week year
		maxes = []int{59, 59, 23, 31, 12, 6, 2099}
	}
	if maxes != nil {
		mins := []int{0, 0, 1, 1, 0, 1970}
		if len(fields) == 7 {
			mins = append([]int{0}, mins...)
		}
		changed := false
		// The same expression with only the oversized steps removed, so that the
		// parser still sees the range ends dropped by the rewrite below.
		unstepped := make([]string, len(fields))
		for i, field := range fields {
			parts := strings.Split(field, ",")
			unsteppedParts := strings.Split(field, ",")
			for j, part := range parts {
				m := cronStepPattern.FindStringSubmatch(part)
				if m == nil {
					continue
				}
				step, err := strconv.Atoi(m[3])
				if err != nil || step <= maxes[i] {
					continue
				}
				unsteppedParts[j] = m[1] + m[2]
				if m[1] == "*" {
					parts[j] = strconv.Itoa(mins[i])
				} else {
					parts[j] = m[1]
				}
				changed = true
			}
			fields[i] = strings.Join(parts, ",")
			unstepped[i] = strings.Join(unsteppedParts, ",")
		}
		if changed {
			if _, err := cronexpr.Parse(strings.Join(unstepped, " ")); err != nil {
				return nil, err
			}
			expr = strings.Join(fields, " ")
		}
	}
	return cronexpr.Parse(expr)
}

func ValidateSchedule(sched *v1.Schedule) error {
	switch s := sched.GetSchedule().(type) {
	case *v1.Schedule_MaxFrequencyDays:
		if s.MaxFrequencyDays < 1 {
			return errors.New("invalid max frequency days")
		}
	case *v1.Schedule_MaxFrequencyHours:
		if s.MaxFrequencyHours < 1 {
			return errors.New("invalid max frequency hours")
		}
	case *v1.Schedule_Cron:
		if s.Cron == "" {
			return errors.New("empty cron expression")
		}
		cron, err := parseCron(s.Cron)
		if err != nil {
			return fmt.Errorf("invalid cron %q: %w", s.Cron, err)
		}
		// A syntactically valid expression can still describe a date that never
		// occurs (e.g. "0 0 30 2 *"); Next reports that as the zero time rather
		// than an error, and such a schedule would silently never run.
		if next := cron.Next(time.Now()); next.IsZero() || next.Year() < 2000 {
			return fmt.Errorf("invalid cron %q: expression never matches a real date", s.Cron)
		}
	case nil:
		return nil
	case *v1.Schedule_Disabled:
		if !s.Disabled {
			return errors.New("disabled boolean must be set to true")
		}
	default:
		return fmt.Errorf("unknown schedule type: %T", s)
	}
	return nil
}
