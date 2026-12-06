package types

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"reflect"
	"runtime"
	"strings"

	"al.essio.dev/pkg/shellescape"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
	"github.com/garethgeorge/backrest/internal/ioutil"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/platformutil"
	"github.com/google/shlex"
)

type commandHandler struct{}

func (commandHandler) Name() string {
	return "command"
}

func (commandHandler) Execute(ctx context.Context, h *v1.Hook, vars interface{}, runner tasks.TaskRunner, event v1.Hook_Condition) error {
	escapedVars := escapeHookVarsForShell(vars)
	command, err := hookutil.RenderTemplate(h.GetActionCommand().GetCommand(), escapedVars)
	if err != nil {
		return fmt.Errorf("template rendering: %w", err)
	}

	writer := logging.WriterFromContext(ctx)
	if writer == nil {
		writer = io.Discard
	}

	// Parse out the shell to use if a #! prefix is present
	shell := []string{"sh"}
	if runtime.GOOS == "windows" {
		shell = []string{"powershell", "-NoLogo", "-NoProfile", "-Command", "-"}
	}

	if len(command) > 2 && command[0:2] == "#!" {
		nextLine := strings.Index(command, "\n")
		if nextLine == -1 {
			nextLine = len(command)
		}
		shell, err = shlex.Split(strings.Trim(command[2:nextLine], " "))
		if err != nil {
			return fmt.Errorf("parsing shell for command: %w", err)
		} else if len(shell) == 0 {
			return errors.New("must specify shell for command")
		}
		command = command[nextLine+1:]
	}

	scriptWriter := &ioutil.LinePrefixer{W: writer, Prefix: []byte("[script] ")}
	fmt.Fprintf(scriptWriter, "%v\n%v\n", shell, command)
	scriptWriter.Close()
	outputWriter := &ioutil.LinePrefixer{W: writer, Prefix: []byte("[output] ")}
	defer outputWriter.Close()

	// Run the command in the specified shell
	execCmd := exec.Command(shell[0], shell[1:]...)
	platformutil.SetPlatformOptions(execCmd)
	execCmd.Stdin = strings.NewReader(command)

	stdout := &ioutil.SynchronizedWriter{W: outputWriter}
	execCmd.Stderr = stdout
	execCmd.Stdout = stdout

	return execCmd.Run()
}

func (commandHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionCommand{})
}

// escapeHookVarsForShell returns a copy of vars with untrusted fields shell-escaped
// when vars is a tasks.HookVars (by value, pointer, or reflect.Value).
// The caller's data is never mutated so notification hooks continue to receive raw values.
func escapeHookVarsForShell(vars interface{}) interface{} {
	if vars == nil {
		return nil
	}
	if rv, ok := vars.(reflect.Value); ok {
		if !rv.IsValid() || !rv.CanInterface() {
			return vars
		}
		if rv.Kind() == reflect.Pointer && rv.IsNil() {
			return vars
		}
		vars = rv.Interface()
	}

	switch v := vars.(type) {
	case tasks.HookVars:
		return sanitizeHookVarsForShell(v)
	case *tasks.HookVars:
		if v == nil {
			return vars
		}
		escaped := sanitizeHookVarsForShell(*v)
		return &escaped
	default:
		return vars
	}
}

func quoteNonEmpty(s string) string {
	if s == "" {
		return ""
	}
	return shellescape.Quote(s)
}

func sanitizeHookVarsForShell(v tasks.HookVars) tasks.HookVars {
	v.Error = quoteNonEmpty(v.Error)
	v.SnapshotId = quoteNonEmpty(v.SnapshotId)

	if v.SnapshotStats != nil {
		stats := *v.SnapshotStats
		stats.MessageType = quoteNonEmpty(stats.MessageType)
		stats.During = quoteNonEmpty(stats.During)
		stats.Item = quoteNonEmpty(stats.Item)
		stats.SnapshotId = quoteNonEmpty(stats.SnapshotId)
		stats.Action = quoteNonEmpty(stats.Action)
		stats.ExitError = quoteNonEmpty(stats.ExitError)
		stats.Message = quoteNonEmpty(stats.Message)
		stats.Error = sanitizeAnyForShell(stats.Error)
		if len(stats.CurrentFiles) > 0 {
			files := make([]string, len(stats.CurrentFiles))
			for i, f := range stats.CurrentFiles {
				files[i] = quoteNonEmpty(f)
			}
			stats.CurrentFiles = files
		}
		v.SnapshotStats = &stats
	}

	return v
}

const maxSanitizeDepth = 32

type escapedString string

func (e escapedString) Error() string  { return string(e) }
func (e escapedString) String() string { return string(e) }

type sanitizeVisitKey struct {
	typ reflect.Type
	ptr uintptr
	len int
}

var (
	anyType         = reflect.TypeOf((*any)(nil)).Elem()
	stringType      = reflect.TypeOf("")
	escapedStrType  = reflect.TypeOf(escapedString(""))
	errorType       = reflect.TypeOf((*error)(nil)).Elem()
	fmtStringerType = reflect.TypeOf((*fmt.Stringer)(nil)).Elem()
)

func isNilableKind(k reflect.Kind) bool {
	switch k {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func:
		return true
	default:
		return false
	}
}

// sanitizeAnyForShell returns a shell-escaped deep clone of val without mutating
// any caller-owned maps, slices, pointers, or structs.
func sanitizeAnyForShell(val any) any {
	if val == nil {
		return nil
	}
	v := reflect.ValueOf(val)
	if !v.IsValid() {
		return nil
	}
	sanitized := sanitizeValueForShell(v, anyType, 0, make(map[sanitizeVisitKey]reflect.Value))
	if !sanitized.IsValid() {
		return nil
	}
	return sanitized.Interface()
}

func sanitizeValueForShell(v reflect.Value, slotType reflect.Type, depth int, visited map[sanitizeVisitKey]reflect.Value) reflect.Value {
	for v.IsValid() && v.Kind() == reflect.Interface {
		if v.IsNil() {
			return reflect.Zero(slotType)
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		return reflect.Zero(slotType)
	}
	if isNilableKind(v.Kind()) && v.IsNil() {
		return reflect.Zero(slotType)
	}
	if depth >= maxSanitizeDepth {
		return reflect.Zero(slotType)
	}

	// Quote error and fmt.Stringer implementations before structural cloning so
	// {{ .SnapshotStats.Error }} evaluates to a single shell-safe string token,
	// when the target slot type accepts string or escapedString.
	if v.CanInterface() {
		vt := v.Type()
		if vt.Implements(errorType) {
			quoted := quoteNonEmpty(v.Interface().(error).Error())
			if stringType.AssignableTo(slotType) {
				return reflect.ValueOf(quoted)
			}
			if escapedStrType.AssignableTo(slotType) {
				return reflect.ValueOf(escapedString(quoted))
			}
		} else if vt.Implements(fmtStringerType) {
			quoted := quoteNonEmpty(v.Interface().(fmt.Stringer).String())
			if stringType.AssignableTo(slotType) {
				return reflect.ValueOf(quoted)
			}
			if escapedStrType.AssignableTo(slotType) {
				return reflect.ValueOf(escapedString(quoted))
			}
		}
	}

	switch v.Kind() {
	case reflect.String:
		quoted := quoteNonEmpty(v.String())
		if v.Type() == stringType {
			return reflect.ValueOf(quoted)
		}
		return reflect.ValueOf(quoted).Convert(v.Type())

	case reflect.Pointer:
		key := sanitizeVisitKey{typ: v.Type(), ptr: v.Pointer()}
		if cached, ok := visited[key]; ok {
			return cached
		}
		dst := reflect.New(v.Type().Elem())
		visited[key] = dst
		elem := sanitizeValueForShell(v.Elem(), v.Type().Elem(), depth+1, visited)
		if elem.IsValid() && elem.Type().AssignableTo(v.Type().Elem()) {
			dst.Elem().Set(elem)
		}
		return dst

	case reflect.Map:
		key := sanitizeVisitKey{typ: v.Type(), ptr: v.Pointer()}
		if cached, ok := visited[key]; ok {
			return cached
		}
		dst := reflect.MakeMapWithSize(v.Type(), v.Len())
		visited[key] = dst
		iter := v.MapRange()
		for iter.Next() {
			sk := sanitizeValueForShell(iter.Key(), v.Type().Key(), depth+1, visited)
			if !sk.IsValid() || !sk.Type().AssignableTo(v.Type().Key()) {
				sk = reflect.Zero(v.Type().Key())
			}
			sv := sanitizeValueForShell(iter.Value(), v.Type().Elem(), depth+1, visited)
			if !sv.IsValid() || !sv.Type().AssignableTo(v.Type().Elem()) {
				sv = reflect.Zero(v.Type().Elem())
			}
			dst.SetMapIndex(sk, sv)
		}
		return dst

	case reflect.Slice:
		key := sanitizeVisitKey{typ: v.Type(), ptr: v.Pointer(), len: v.Len()}
		if v.Len() > 0 {
			if cached, ok := visited[key]; ok {
				return cached
			}
		}
		dst := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		if v.Len() > 0 {
			visited[key] = dst
		}
		for i := 0; i < v.Len(); i++ {
			elem := sanitizeValueForShell(v.Index(i), v.Type().Elem(), depth+1, visited)
			if elem.IsValid() && elem.Type().AssignableTo(v.Type().Elem()) {
				dst.Index(i).Set(elem)
			}
		}
		return dst

	case reflect.Array:
		dst := reflect.New(v.Type()).Elem()
		for i := 0; i < v.Len(); i++ {
			elem := sanitizeValueForShell(v.Index(i), v.Type().Elem(), depth+1, visited)
			if elem.IsValid() && elem.Type().AssignableTo(v.Type().Elem()) {
				dst.Index(i).Set(elem)
			}
		}
		return dst

	case reflect.Struct:
		dst := reflect.New(v.Type()).Elem()
		vt := v.Type()
		for i := 0; i < v.NumField(); i++ {
			sf := vt.Field(i)
			if !sf.IsExported() {
				continue
			}
			elem := sanitizeValueForShell(v.Field(i), sf.Type, depth+1, visited)
			if elem.IsValid() && elem.Type().AssignableTo(sf.Type) {
				dst.Field(i).Set(elem)
			}
		}
		return dst

	default:
		return v
	}
}

func init() {
	DefaultRegistry().RegisterHandler(&commandHandler{})
}
