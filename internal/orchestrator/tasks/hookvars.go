package tasks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"text/template"
	"time"

	"al.essio.dev/pkg/shellescape"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/garethgeorge/backrest/pkg/restic"
)

// HookVars is the set of variables that are available to a hook. Some of these are optional.
// NOTE: names of HookVars may change between versions of backrest. This is not a guaranteed stable API.
// when names change hooks will require updating.
type HookVars struct {
	Task          string                      // the name of the task that triggered the hook.
	Event         v1.Hook_Condition           // the legacy condition equivalent, if any.
	Scope         v1.Hook_Scope               // the scope that triggered the hook.
	Edge          v1.Hook_Edge                // the edge that triggered the hook.
	Instance      InstanceVars                // the backrest instance that triggered the hook.
	Repo          *v1.Repo                    // the v1.Repo that triggered the hook.
	Plan          *v1.Plan                    // the v1.Plan that triggered the hook.
	SnapshotId    string                      // the snapshot ID that triggered the hook.
	SnapshotStats *restic.BackupProgressEntry // the summary of the backup operation.
	CurTime       time.Time                   // the current time as time.Time
	Duration      time.Duration               // the duration of the operation that triggered the hook.
	Error         string                      // the error that caused the hook to run as a string.
}

// InstanceVars describes the backrest instance to a hook.
type InstanceVars struct {
	Id string // the instance ID from the config.
}

func (v HookVars) ScopeName(scope v1.Hook_Scope) string {
	switch scope {
	case v1.Hook_SCOPE_FLOW:
		return "flow"
	case v1.Hook_SCOPE_TASK:
		return "task"
	case v1.Hook_SCOPE_TASK_BACKUP:
		return "backup"
	case v1.Hook_SCOPE_TASK_FORGET:
		return "forget"
	case v1.Hook_SCOPE_TASK_PRUNE:
		return "prune"
	case v1.Hook_SCOPE_TASK_CHECK:
		return "check"
	case v1.Hook_SCOPE_TASK_RESTORE:
		return "restore"
	default:
		return "unknown"
	}
}

func (v HookVars) EdgeName(edge v1.Hook_Edge) string {
	switch edge {
	case v1.Hook_EDGE_ENTER:
		return "enter"
	case v1.Hook_EDGE_EXIT:
		return "exit"
	case v1.Hook_EDGE_EXIT_SUCCESS:
		return "success"
	case v1.Hook_EDGE_EXIT_WARNING:
		return "warning"
	case v1.Hook_EDGE_EXIT_ERROR:
		return "error"
	case v1.Hook_EDGE_EXIT_SKIPPED:
		return "skipped"
	default:
		return "unknown"
	}
}

func (v HookVars) EventLabel() string {
	if v.Event != v1.Hook_CONDITION_UNKNOWN {
		return v.EventName(v.Event)
	}
	if v.Scope != v1.Hook_SCOPE_UNSPECIFIED && v.Edge != v1.Hook_EDGE_UNSPECIFIED {
		return v.ScopeName(v.Scope) + " " + v.EdgeName(v.Edge)
	}
	if v.Edge != v1.Hook_EDGE_UNSPECIFIED {
		return v.EdgeName(v.Edge)
	}
	return "unknown"
}

func (v HookVars) IsEnterEdge(edge v1.Hook_Edge) bool {
	return edge == v1.Hook_EDGE_ENTER
}

func (v HookVars) IsExitEdge(edge v1.Hook_Edge) bool {
	switch edge {
	case v1.Hook_EDGE_EXIT,
		v1.Hook_EDGE_EXIT_SUCCESS,
		v1.Hook_EDGE_EXIT_WARNING,
		v1.Hook_EDGE_EXIT_ERROR,
		v1.Hook_EDGE_EXIT_SKIPPED:
		return true
	default:
		return false
	}
}

func (v HookVars) IsErrorEdge(edge v1.Hook_Edge) bool {
	return edge == v1.Hook_EDGE_EXIT_ERROR
}

func (v HookVars) EventName(cond v1.Hook_Condition) string {
	switch cond {
	case v1.Hook_CONDITION_SNAPSHOT_START:
		return "snapshot start"
	case v1.Hook_CONDITION_SNAPSHOT_END:
		return "snapshot end"
	case v1.Hook_CONDITION_ANY_ERROR:
		return "error"
	case v1.Hook_CONDITION_SNAPSHOT_ERROR:
		return "snapshot error"
	case v1.Hook_CONDITION_SNAPSHOT_WARNING:
		return "snapshot warning"
	case v1.Hook_CONDITION_SNAPSHOT_SUCCESS:
		return "snapshot success"
	case v1.Hook_CONDITION_SNAPSHOT_SKIPPED:
		return "snapshot skipped"
	case v1.Hook_CONDITION_CHECK_START:
		return "check start"
	case v1.Hook_CONDITION_CHECK_ERROR:
		return "check error"
	case v1.Hook_CONDITION_CHECK_SUCCESS:
		return "check success"
	case v1.Hook_CONDITION_PRUNE_START:
		return "prune start"
	case v1.Hook_CONDITION_PRUNE_ERROR:
		return "prune error"
	case v1.Hook_CONDITION_PRUNE_SUCCESS:
		return "prune success"
	case v1.Hook_CONDITION_FORGET_START:
		return "forget start"
	case v1.Hook_CONDITION_FORGET_ERROR:
		return "forget error"
	case v1.Hook_CONDITION_FORGET_SUCCESS:
		return "forget success"
	default:
		return "unknown"
	}
}

func (v HookVars) FormatTime(t time.Time) string {
	return t.Format(time.RFC3339)
}

// FormatDuration formats a duration as a compact human-readable string such as
// "1.235s", "45s", "3m30s", or "1h23m45s". Durations shorter than 10 seconds are
// rounded to the nearest millisecond so that very short run times remain visible;
// durations of 10 seconds or more are rounded to the nearest second.
//
// val may be a time.Duration or a number of seconds (e.g. SnapshotStats.TotalDuration,
// which is a float64). Values of any other type render as an empty string.
func (v HookVars) FormatDuration(val any) string {
	var d time.Duration
	switch n := val.(type) {
	case time.Duration:
		d = n
	case float64:
		d = time.Duration(n * float64(time.Second))
	case float32:
		d = time.Duration(float64(n) * float64(time.Second))
	case int:
		d = time.Duration(n) * time.Second
	case int32:
		d = time.Duration(n) * time.Second
	case int64:
		d = time.Duration(n) * time.Second
	default:
		return ""
	}

	abs := d
	if abs < 0 {
		abs = -abs
	}
	if abs < 10*time.Second {
		d = d.Round(time.Millisecond)
	} else {
		d = d.Round(time.Second)
	}
	return d.String()
}

func (v HookVars) number(n any) int {
	switch n := n.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	default:
		return 0
	}
}

func (v HookVars) FormatSizeBytes(val any) string {
	size := float64(v.number(val))
	sizes := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	i := 0
	for size > 1000 {
		size /= 1000
		i++
	}
	return fmt.Sprintf("%.3f %s", size, sizes[i])
}

func (v HookVars) IsError(cond v1.Hook_Condition) bool {
	return protoutil.IsErrorCondition(cond)
}

func (v HookVars) ShellEscape(s string) string {
	return shellescape.Quote(s)
}

func (v HookVars) JsonMarshal(s any) string {
	b, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	return string(b)
}

func (v HookVars) Summary() (string, error) {
	scope, edge := v.Scope, v.Edge
	if scope == v1.Hook_SCOPE_UNSPECIFIED && v.Event != v1.Hook_CONDITION_UNKNOWN {
		if s, e, ok := spec.ConditionToTrigger(v.Event); ok {
			scope, edge = s, e
		}
	}
	if scope == v1.Hook_SCOPE_TASK_BACKUP {
		switch edge {
		case v1.Hook_EDGE_ENTER:
			return v.renderTemplate(templateForSnapshotStart)
		case v1.Hook_EDGE_EXIT, v1.Hook_EDGE_EXIT_WARNING, v1.Hook_EDGE_EXIT_SUCCESS:
			return v.renderTemplate(templateForSnapshotEnd)
		}
	}
	return v.renderTemplate(templateDefault)
}

func (v HookVars) renderTemplate(templ string) (string, error) {
	t, err := template.New("t").Parse(templ)
	if err != nil {
		return "", err
	}

	var buf bytes.Buffer
	err = t.Execute(&buf, v)
	if err != nil {
		return "", err
	}
	return buf.String(), nil
}

var templateDefault = `
{{ if .Error -}}
Backrest Error
Task: {{ .Task }} at {{ .FormatTime .CurTime }}
Event: {{ .EventLabel }}
Repo: {{ .Repo.Id }}
Error: {{ .Error }}
{{ else -}}
Backrest Notification
Task: {{ .Task }} at {{ .FormatTime .CurTime }}
Event: {{ .EventLabel }}
{{ end }}
`

var templateForSnapshotEnd = `
Backrest Snapshot Notification
Task: {{ .Task }} at {{ .FormatTime .CurTime }}
Event: {{ .EventLabel }}
Snapshot: {{ .SnapshotId }}
{{ if .Error -}}
Error: {{ .Error }}
{{ else -}}
{{ if .SnapshotStats -}}

Overview:
- Data added: {{ .FormatSizeBytes .SnapshotStats.DataAdded }}
- Total files processed: {{ .SnapshotStats.TotalFilesProcessed }}
- Total bytes processed: {{ .FormatSizeBytes .SnapshotStats.TotalBytesProcessed }}

Backup Statistics:
- Files new: {{ .SnapshotStats.FilesNew }}
- Files changed: {{ .SnapshotStats.FilesChanged }}
- Files unmodified: {{ .SnapshotStats.FilesUnmodified }}
- Dirs new: {{ .SnapshotStats.DirsNew }}
- Dirs changed: {{ .SnapshotStats.DirsChanged }}
- Dirs unmodified: {{ .SnapshotStats.DirsUnmodified }}
- Data blobs: {{ .SnapshotStats.DataBlobs }}
- Tree blobs: {{ .SnapshotStats.TreeBlobs }}
- Total duration: {{ .FormatDuration .SnapshotStats.TotalDuration }}
{{ end }}
{{ end }}`

var templateForSnapshotStart = `
Backrest Notification for Snapshot Start
Task: "{{ .Task }}" at {{ .FormatTime .CurTime }}
Event: {{ .EventLabel }}
Repo: {{ .Repo.Id }} 
Plan: {{ .Plan.Id }} 
Paths: 
{{ range .Plan.Paths -}}
 - {{ . }}
{{ end }}`
