package types

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"unicode/utf8"

	"al.essio.dev/pkg/shellescape"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
	"github.com/garethgeorge/backrest/internal/ioutil"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/platformutil"
	"github.com/google/shlex"
)

type shellStyle int

const (
	shellStylePOSIX shellStyle = iota
	shellStylePowerShell
)

type commandExecFunc func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error

type commandHandler struct {
	goos   string
	runCmd commandExecFunc
}

func (commandHandler) Name() string {
	return "command"
}

func (h commandHandler) targetOS() string {
	if h.goos != "" {
		return h.goos
	}
	return runtime.GOOS
}

func (h commandHandler) Execute(ctx context.Context, hook *v1.Hook, vars interface{}, runner tasks.TaskRunner, event v1.Hook_Condition) error {
	rawTemplate := hook.GetActionCommand().GetCommand()
	goos := h.targetOS()

	initialStyle := detectInitialShellStyle(rawTemplate, goos)
	command, shell, err := renderAndParseCommand(rawTemplate, vars, goos, initialStyle)
	if err != nil {
		return err
	}

	if actualStyle := shellStyleForShell(shell); actualStyle != initialStyle {
		command, shell, err = renderAndParseCommand(rawTemplate, vars, goos, actualStyle)
		if err != nil {
			return err
		}
	}

	writer := logging.WriterFromContext(ctx)
	if writer == nil {
		writer = io.Discard
	}

	execArgs := shell
	var stdin io.Reader = strings.NewReader(command)

	if normalizedShell, psIdx := normalizePowerShellEnvShell(shell); psIdx >= 0 {
		if psArgs, useTempFile := preparePowerShellArgs(normalizedShell, psIdx); useTempFile {
			tmpPath, err := writePowerShellTempFile(command)
			if err != nil {
				return err
			}
			defer os.Remove(tmpPath)

			execArgs = append(psArgs, "-File", tmpPath)
			stdin = nil
		}
	}

	scriptWriter := &ioutil.LinePrefixer{W: writer, Prefix: []byte("[script] ")}
	fmt.Fprintf(scriptWriter, "%v\n%v\n", execArgs, command)
	scriptWriter.Close()
	outputWriter := &ioutil.LinePrefixer{W: writer, Prefix: []byte("[output] ")}
	defer outputWriter.Close()

	stdout := &ioutil.SynchronizedWriter{W: outputWriter}
	runCmd := h.runCmd
	if runCmd == nil {
		runCmd = runOSCommand
	}
	return runCmd(ctx, execArgs, stdin, stdout, stdout)
}

func runOSCommand(_ context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	execCmd := exec.Command(args[0], args[1:]...)
	platformutil.SetPlatformOptions(execCmd)
	execCmd.Stdin = stdin
	execCmd.Stderr = stderr
	execCmd.Stdout = stdout
	return execCmd.Run()
}

func defaultShellForOS(goos string) []string {
	if goos == "windows" {
		return []string{"powershell", "-NoLogo", "-NoProfile"}
	}
	return []string{"sh"}
}

func renderAndParseCommand(rawTemplate string, vars interface{}, goos string, style shellStyle) (string, []string, error) {
	escapedVars := escapeHookVarsForStyle(vars, style)
	command, err := hookutil.RenderTemplate(rawTemplate, escapedVars)
	if err != nil {
		return "", nil, fmt.Errorf("template rendering: %w", err)
	}

	shell := defaultShellForOS(goos)
	if parsedShell, body, hasShebang, err := parseShebang(command, goos); err != nil {
		return "", nil, err
	} else if hasShebang {
		shell = parsedShell
		command = body
	}
	return command, shell, nil
}

func detectInitialShellStyle(rawTemplate string, goos string) shellStyle {
	if len(rawTemplate) > 2 && strings.HasPrefix(rawTemplate, "#!") {
		nextLine := strings.IndexByte(rawTemplate, '\n')
		var line string
		if nextLine == -1 {
			line = rawTemplate[2:]
		} else {
			line = rawTemplate[2:nextLine]
		}
		if !strings.Contains(line, "{{") {
			if shell, err := splitShebang(line, goos); err == nil && len(shell) > 0 {
				return shellStyleForShell(shell)
			}
		}
	}
	return shellStyleForShell(defaultShellForOS(goos))
}

func parseShebang(script string, goos string) (shell []string, body string, hasShebang bool, err error) {
	if len(script) <= 2 || !strings.HasPrefix(script, "#!") {
		return nil, script, false, nil
	}
	nextLine := strings.IndexByte(script, '\n')
	var line string
	if nextLine == -1 {
		line = script[2:]
		body = ""
	} else {
		line = script[2:nextLine]
		body = script[nextLine+1:]
	}
	shell, err = splitShebang(line, goos)
	if err != nil {
		return nil, "", true, fmt.Errorf("parsing shell for command: %w", err)
	} else if len(shell) == 0 {
		return nil, "", true, errors.New("must specify shell for command")
	}
	return shell, body, true, nil
}

func splitShebang(line string, goos string) ([]string, error) {
	trimmed := strings.TrimSpace(line)
	if goos == "windows" {
		return splitWindowsShebang(trimmed)
	}
	return shlex.Split(trimmed)
}

// splitWindowsShebang tokenizes a Windows #! line without letting POSIX shlex
// treat unquoted or single-quoted path backslashes as escape characters.
// Double-quoted segments follow Windows CommandLineToArgvW backslash-before-quote rules.
func splitWindowsShebang(line string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inToken := false
	inSingle := false
	inDouble := false

	for i := 0; i < len(line); {
		c := line[i]

		if inSingle {
			if c == '\'' {
				inSingle = false
				i++
				continue
			}
			cur.WriteByte(c)
			i++
			continue
		}

		if c == '\\' {
			j := i
			for j < len(line) && line[j] == '\\' {
				j++
			}
			bsCount := j - i
			if j < len(line) && line[j] == '"' {
				for k := 0; k < bsCount/2; k++ {
					cur.WriteByte('\\')
				}
				inToken = true
				if bsCount%2 == 1 {
					cur.WriteByte('"')
					i = j + 1
					continue
				}
				inDouble = !inDouble
				i = j + 1
				continue
			}
			for k := 0; k < bsCount; k++ {
				cur.WriteByte('\\')
			}
			inToken = true
			i = j
			continue
		}

		if inDouble {
			if c == '"' {
				inDouble = false
				i++
				continue
			}
			cur.WriteByte(c)
			i++
			continue
		}

		switch c {
		case ' ', '\t', '\r', '\n':
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
			i++
		case '\'':
			inSingle = true
			inToken = true
			i++
		case '"':
			inDouble = true
			inToken = true
			i++
		default:
			cur.WriteByte(c)
			inToken = true
			i++
		}
	}

	if inSingle || inDouble {
		return nil, errors.New("EOF found when expecting closing quote")
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}

func executableBaseName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		p = p[i+1:]
	}
	p = strings.ToLower(p)
	return strings.TrimSuffix(p, ".exe")
}

func isPowerShellExecutable(p string) bool {
	base := executableBaseName(p)
	return base == "powershell" || base == "pwsh"
}

func findEnvTargetIndex(args []string) int {
	for i := 0; i < len(args); i++ {
		if strings.Contains(args[i], "=") {
			continue
		}
		if isPowerShellExecutable(args[i]) {
			return i
		}
		return -1
	}
	return -1
}

func normalizePowerShellEnvShell(shell []string) ([]string, int) {
	if len(shell) == 0 {
		return shell, -1
	}
	if isPowerShellExecutable(shell[0]) {
		return shell, 0
	}
	if executableBaseName(shell[0]) != "env" {
		return shell, -1
	}
	for i := 1; i < len(shell); i++ {
		arg := shell[i]
		if arg == "-u" || arg == "--unset" || arg == "-C" || arg == "--chdir" {
			i++
			continue
		}
		if arg == "-S" || arg == "--split-string" {
			if i+1 >= len(shell) {
				return shell, -1
			}
			sub, err := shlex.Split(shell[i+1])
			if err != nil || len(sub) == 0 {
				return shell, -1
			}
			if idx := findEnvTargetIndex(sub); idx >= 0 {
				if len(sub) == 1 {
					return shell, i + 1
				}
				expanded := make([]string, 0, len(shell)-2+len(sub))
				expanded = append(expanded, shell[:i]...)
				expanded = append(expanded, sub...)
				expanded = append(expanded, shell[i+2:]...)
				return expanded, i + idx
			}
			return shell, -1
		}
		if strings.HasPrefix(arg, "--split-string=") {
			sub, err := shlex.Split(strings.TrimPrefix(arg, "--split-string="))
			if err != nil || len(sub) == 0 {
				return shell, -1
			}
			if idx := findEnvTargetIndex(sub); idx >= 0 {
				expanded := make([]string, 0, len(shell)-1+len(sub))
				expanded = append(expanded, shell[:i]...)
				expanded = append(expanded, sub...)
				expanded = append(expanded, shell[i+1:]...)
				return expanded, i + idx
			}
			return shell, -1
		}
		if strings.HasPrefix(arg, "-") || strings.Contains(arg, "=") {
			continue
		}
		if isPowerShellExecutable(arg) {
			return shell, i
		}
		return shell, -1
	}
	return shell, -1
}

func shellStyleForShell(shell []string) shellStyle {
	if _, idx := normalizePowerShellEnvShell(shell); idx >= 0 {
		return shellStylePowerShell
	}
	return shellStylePOSIX
}

func parsePowerShellFlag(arg string) (name, inlineVal string, hasColon, isFlag bool) {
	if strings.HasPrefix(arg, "-") && len(arg) > 1 {
		name, inlineVal, hasColon = strings.Cut(strings.ToLower(arg[1:]), ":")
		return name, inlineVal, hasColon, true
	}
	if strings.HasPrefix(arg, "/") && len(arg) > 1 && !strings.Contains(arg[1:], "/") && !strings.Contains(arg[1:], ".") {
		name, inlineVal, hasColon = strings.Cut(strings.ToLower(arg[1:]), ":")
		return name, inlineVal, hasColon, true
	}
	return "", "", false, false
}

func isPowerShellCommandFlag(name string) bool {
	return name == "c" || name == "cmd" || (len(name) >= 3 && strings.HasPrefix("command", name))
}

func isPowerShellCommandWithArgsFlag(name string) bool {
	return name == "cwa" || (len(name) >= 8 && strings.HasPrefix("commandwithargs", name))
}

func isPowerShellFileFlag(name string) bool {
	return len(name) >= 1 && strings.HasPrefix("file", name)
}

func isPowerShellEncodedCommandFlag(name string) bool {
	return name == "e" || name == "ec" || (len(name) >= 2 && strings.HasPrefix("encodedcommand", name))
}

func isPowerShellExecutionPolicyFlag(name string) bool {
	return name == "ep" || name == "ex" || (len(name) >= 3 && strings.HasPrefix("executionpolicy", name))
}

func isPowerShellVersionFlag(name string) bool {
	return len(name) >= 1 && strings.HasPrefix("version", name)
}

func isPowerShellValueFlag(name string) bool {
	switch {
	case name == "if" || (len(name) >= 3 && strings.HasPrefix("inputformat", name)):
		return true
	case name == "of" || (len(name) >= 1 && strings.HasPrefix("outputformat", name)):
		return true
	case name == "w" || (len(name) >= 2 && strings.HasPrefix("windowstyle", name)):
		return true
	case name == "wd" || (len(name) >= 2 && strings.HasPrefix("workingdirectory", name)):
		return true
	case name == "conf" || (len(name) >= 14 && strings.HasPrefix("configurationname", name)):
		return true
	case len(name) >= 14 && strings.HasPrefix("configurationfile", name):
		return true
	case len(name) >= 2 && strings.HasPrefix("custompipename", name):
		return true
	case len(name) >= 2 && strings.HasPrefix("settingsfile", name):
		return true
	default:
		return false
	}
}

// preparePowerShellArgs inspects flags after the PowerShell binary and returns
// the cleaned argument slice plus true when Backrest should execute the script
// via a temporary -File <.ps1> instead of piping over stdin.
// If the user explicitly supplied a non-stdin execution flag (-Command <inline>,
// -CommandWithArgs, -File <path>, -EncodedCommand <b64>, or a positional script path),
// it returns the original slice untouched and false.
func preparePowerShellArgs(shell []string, psIdx int) ([]string, bool) {
	out := make([]string, 0, len(shell)+4)
	out = append(out, shell[:psIdx+1]...)
	args := shell[psIdx+1:]
	hasExecutionPolicy := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return shell, false
		}
		name, inlineVal, hasColon, isFlag := parsePowerShellFlag(arg)
		if !isFlag {
			// Positional script path or command argument.
			return shell, false
		}

		switch {
		case isPowerShellCommandFlag(name) || isPowerShellFileFlag(name):
			if hasColon {
				if inlineVal == "-" {
					continue
				}
				return shell, false
			}
			if i+1 < len(args) && args[i+1] == "-" {
				i++
				continue
			}
			return shell, false

		case isPowerShellEncodedCommandFlag(name) || isPowerShellCommandWithArgsFlag(name):
			return shell, false

		case isPowerShellExecutionPolicyFlag(name):
			hasExecutionPolicy = true
			out = append(out, arg)
			if !hasColon && i+1 < len(args) {
				i++
				out = append(out, args[i])
			}

		case isPowerShellValueFlag(name):
			out = append(out, arg)
			if !hasColon && i+1 < len(args) {
				i++
				out = append(out, args[i])
			}

		case isPowerShellVersionFlag(name):
			out = append(out, arg)
			if !hasColon && i+1 < len(args) {
				if _, _, _, nextIsFlag := parsePowerShellFlag(args[i+1]); !nextIsFlag && args[i+1] != "--" {
					i++
					out = append(out, args[i])
				}
			}

		default:
			out = append(out, arg)
		}
	}

	if !hasExecutionPolicy {
		out = append(out, "-ExecutionPolicy", "Bypass")
	}
	return out, true
}

func writePowerShellTempFile(command string) (string, error) {
	tmpFile, err := os.CreateTemp("", "backrest-hook-*.ps1")
	if err != nil {
		return "", fmt.Errorf("creating temporary powershell script: %w", err)
	}
	tmpPath := tmpFile.Name()

	cleanupOnErr := func(err error) (string, error) {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}

	// Windows PowerShell 5.1 reads UTF-8 .ps1 scripts as ANSI without a BOM;
	// pwsh (Core) strips the UTF-8 BOM cleanly on all platforms.
	if !strings.HasPrefix(command, "\xef\xbb\xbf") {
		if _, err := tmpFile.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
			return cleanupOnErr(fmt.Errorf("writing temporary powershell script BOM: %w", err))
		}
	}
	if _, err := io.WriteString(tmpFile, command); err != nil {
		return cleanupOnErr(fmt.Errorf("writing temporary powershell script: %w", err))
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("closing temporary powershell script: %w", err)
	}
	return tmpPath, nil
}

func (commandHandler) ActionType() reflect.Type {
	return reflect.TypeOf(&v1.Hook_ActionCommand{})
}

type powershellHookVars struct {
	tasks.HookVars
}

func (v powershellHookVars) ShellEscape(s string) string {
	return quotePowerShell(s)
}

func quotePowerShell(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('\'')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteByte(s[i])
			i++
			continue
		}
		switch r {
		// PowerShell treats both ASCII ' and Unicode curly single quotes as string delimiters.
		case '\'', '\u2018', '\u2019', '\u201a', '\u201b':
			b.WriteRune(r)
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
		i += size
	}
	b.WriteByte('\'')
	return b.String()
}

// escapeHookVarsForShell returns a copy of vars with untrusted fields POSIX shell-escaped
// when vars is a tasks.HookVars (by value, pointer, or reflect.Value).
// The caller's data is never mutated so notification hooks continue to receive raw values.
func escapeHookVarsForShell(vars interface{}) interface{} {
	return escapeHookVarsForStyle(vars, shellStylePOSIX)
}

func escapeHookVarsForStyle(vars interface{}, style shellStyle) interface{} {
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

	quoteFn := shellescape.Quote
	if style == shellStylePowerShell {
		quoteFn = quotePowerShell
	}

	switch v := vars.(type) {
	case tasks.HookVars:
		escaped := sanitizeHookVarsWith(v, quoteFn)
		if style == shellStylePowerShell {
			return powershellHookVars{HookVars: escaped}
		}
		return escaped
	case *tasks.HookVars:
		if v == nil {
			return vars
		}
		escaped := sanitizeHookVarsWith(*v, quoteFn)
		if style == shellStylePowerShell {
			return &powershellHookVars{HookVars: escaped}
		}
		return &escaped
	default:
		return vars
	}
}

func quoteNonEmptyWith(s string, quoteFn func(string) string) string {
	if s == "" {
		return ""
	}
	return quoteFn(s)
}

func sanitizeHookVarsWith(v tasks.HookVars, quoteFn func(string) string) tasks.HookVars {
	v.Error = quoteNonEmptyWith(v.Error, quoteFn)
	v.SnapshotId = quoteNonEmptyWith(v.SnapshotId, quoteFn)

	if v.SnapshotStats != nil {
		stats := *v.SnapshotStats
		stats.MessageType = quoteNonEmptyWith(stats.MessageType, quoteFn)
		stats.During = quoteNonEmptyWith(stats.During, quoteFn)
		stats.Item = quoteNonEmptyWith(stats.Item, quoteFn)
		stats.SnapshotId = quoteNonEmptyWith(stats.SnapshotId, quoteFn)
		stats.Action = quoteNonEmptyWith(stats.Action, quoteFn)
		stats.ExitError = quoteNonEmptyWith(stats.ExitError, quoteFn)
		stats.Message = quoteNonEmptyWith(stats.Message, quoteFn)
		stats.Error = sanitizeAnyWith(stats.Error, quoteFn)
		if len(stats.CurrentFiles) > 0 {
			files := make([]string, len(stats.CurrentFiles))
			for i, f := range stats.CurrentFiles {
				files[i] = quoteNonEmptyWith(f, quoteFn)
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

// sanitizeAnyForShell returns a POSIX shell-escaped deep clone of val without mutating
// any caller-owned maps, slices, pointers, or structs.
func sanitizeAnyForShell(val any) any {
	return sanitizeAnyWith(val, shellescape.Quote)
}

func sanitizeAnyWith(val any, quoteFn func(string) string) any {
	if val == nil {
		return nil
	}
	v := reflect.ValueOf(val)
	if !v.IsValid() {
		return nil
	}
	sanitized := sanitizeValueWith(v, anyType, 0, make(map[sanitizeVisitKey]reflect.Value), quoteFn)
	if !sanitized.IsValid() {
		return nil
	}
	return sanitized.Interface()
}

func isTemplateIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		if i == 0 {
			if !isAlpha {
				return false
			}
			continue
		}
		if !isAlpha && !(c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// sanitizeMapKey preserves plain identifier keys so Go template field/index
// lookups such as {{ .SnapshotStats.Error.message }} continue to work while
// still escaping keys containing spaces or shell metacharacters.
func sanitizeMapKey(k reflect.Value, keyType reflect.Type, depth int, visited map[sanitizeVisitKey]reflect.Value, quoteFn func(string) string) reflect.Value {
	unwrapped := k
	for unwrapped.IsValid() && unwrapped.Kind() == reflect.Interface {
		if unwrapped.IsNil() {
			return reflect.Zero(keyType)
		}
		unwrapped = unwrapped.Elem()
	}
	if unwrapped.IsValid() && unwrapped.Kind() == reflect.String && isTemplateIdentifier(unwrapped.String()) {
		return k
	}
	return sanitizeValueWith(k, keyType, depth, visited, quoteFn)
}

func sanitizeValueWith(v reflect.Value, slotType reflect.Type, depth int, visited map[sanitizeVisitKey]reflect.Value, quoteFn func(string) string) reflect.Value {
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
			quoted := quoteNonEmptyWith(v.Interface().(error).Error(), quoteFn)
			if stringType.AssignableTo(slotType) {
				return reflect.ValueOf(quoted)
			}
			if escapedStrType.AssignableTo(slotType) {
				return reflect.ValueOf(escapedString(quoted))
			}
		} else if vt.Implements(fmtStringerType) {
			quoted := quoteNonEmptyWith(v.Interface().(fmt.Stringer).String(), quoteFn)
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
		quoted := quoteNonEmptyWith(v.String(), quoteFn)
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
		elem := sanitizeValueWith(v.Elem(), v.Type().Elem(), depth+1, visited, quoteFn)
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
			sk := sanitizeMapKey(iter.Key(), v.Type().Key(), depth+1, visited, quoteFn)
			if !sk.IsValid() || !sk.Type().AssignableTo(v.Type().Key()) {
				sk = reflect.Zero(v.Type().Key())
			}
			sv := sanitizeValueWith(iter.Value(), v.Type().Elem(), depth+1, visited, quoteFn)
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
			elem := sanitizeValueWith(v.Index(i), v.Type().Elem(), depth+1, visited, quoteFn)
			if elem.IsValid() && elem.Type().AssignableTo(v.Type().Elem()) {
				dst.Index(i).Set(elem)
			}
		}
		return dst

	case reflect.Array:
		dst := reflect.New(v.Type()).Elem()
		for i := 0; i < v.Len(); i++ {
			elem := sanitizeValueWith(v.Index(i), v.Type().Elem(), depth+1, visited, quoteFn)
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
			elem := sanitizeValueWith(v.Field(i), sf.Type, depth+1, visited, quoteFn)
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
