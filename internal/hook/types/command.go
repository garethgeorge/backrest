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
	"slices"
	"strings"
	"time"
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

func runOSCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	execCmd := exec.CommandContext(ctx, args[0], args[1:]...)
	platformutil.SetPlatformOptions(execCmd)
	execCmd.WaitDelay = 5 * time.Second
	execCmd.Stdin = stdin
	execCmd.Stderr = stderr
	execCmd.Stdout = stdout
	if err := execCmd.Run(); err != nil {
		if ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
			return fmt.Errorf("%w: %w", ctx.Err(), err)
		}
		return err
	}
	return nil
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

func splitShebangLine(s string) (line, body string, ok bool) {
	if len(s) <= 2 || !strings.HasPrefix(s, "#!") {
		return "", s, false
	}
	if line, body, hasNL := strings.Cut(s[2:], "\n"); hasNL {
		return line, body, true
	}
	return s[2:], "", true
}

func detectInitialShellStyle(rawTemplate string, goos string) shellStyle {
	if line, _, ok := splitShebangLine(rawTemplate); ok && !strings.Contains(line, "{{") {
		if shell, err := splitShebang(line, goos); err == nil && len(shell) > 0 {
			return shellStyleForShell(shell)
		}
	}
	return shellStyleForShell(defaultShellForOS(goos))
}

func parseShebang(script string, goos string) (shell []string, body string, hasShebang bool, err error) {
	line, body, ok := splitShebangLine(script)
	if !ok {
		return nil, script, false, nil
	}
	shell, err = splitShebang(line, goos)
	if err != nil {
		return nil, "", true, fmt.Errorf("parsing shell for command: %w", err)
	}
	if len(shell) == 0 {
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
	endOfOpts := false
	for i := 0; i < len(args); i++ {
		if !endOfOpts && args[i] == "--" {
			endOfOpts = true
			continue
		}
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
	endOfOpts := false
	for i := 1; i < len(shell); i++ {
		arg := shell[i]
		if !endOfOpts {
			if arg == "--" {
				endOfOpts = true
				continue
			}
			if arg == "-u" || arg == "--unset" || arg == "-C" || arg == "--chdir" {
				i++
				continue
			}
			var splitPayload string
			consume := 0
			if arg == "-S" || arg == "--split-string" {
				if i+1 >= len(shell) {
					return shell, -1
				}
				splitPayload = shell[i+1]
				consume = 2
			} else if payload, ok := strings.CutPrefix(arg, "--split-string="); ok {
				splitPayload = payload
				consume = 1
			}
			if consume > 0 {
				sub, err := shlex.Split(splitPayload)
				if err != nil || len(sub) == 0 {
					return shell, -1
				}
				if idx := findEnvTargetIndex(sub); idx >= 0 {
					expanded := make([]string, 0, len(shell)-consume+len(sub))
					expanded = append(expanded, shell[:i]...)
					expanded = append(expanded, sub...)
					expanded = append(expanded, shell[i+consume:]...)
					return expanded, i + idx
				}
				return shell, -1
			}
			if strings.HasPrefix(arg, "-") {
				continue
			}
		}
		if strings.Contains(arg, "=") {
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

type psFlagKind uint8

const (
	psFlagOther psFlagKind = iota
	psFlagStdinOrInline
	psFlagCustomExec
	psFlagExecutionPolicy
	psFlagValue
	psFlagVersion
)

type psFlagSpec struct {
	kind    psFlagKind
	full    string
	minLen  int
	aliases []string
}

var powerShellFlagSpecs = []psFlagSpec{
	{kind: psFlagStdinOrInline, full: "command", minLen: 3, aliases: []string{"c", "cmd"}},
	{kind: psFlagStdinOrInline, full: "file", minLen: 1},
	{kind: psFlagCustomExec, full: "commandwithargs", minLen: 8, aliases: []string{"cwa"}},
	{kind: psFlagCustomExec, full: "encodedcommand", minLen: 2, aliases: []string{"e", "ec"}},
	{kind: psFlagExecutionPolicy, full: "executionpolicy", minLen: 3, aliases: []string{"ep", "ex"}},
	{kind: psFlagValue, full: "inputformat", minLen: 3, aliases: []string{"if"}},
	{kind: psFlagValue, full: "outputformat", minLen: 1, aliases: []string{"of"}},
	{kind: psFlagValue, full: "windowstyle", minLen: 2, aliases: []string{"w"}},
	{kind: psFlagValue, full: "workingdirectory", minLen: 2, aliases: []string{"wd"}},
	{kind: psFlagValue, full: "configurationname", minLen: 14, aliases: []string{"conf"}},
	{kind: psFlagValue, full: "configurationfile", minLen: 14},
	{kind: psFlagValue, full: "custompipename", minLen: 2},
	{kind: psFlagValue, full: "settingsfile", minLen: 2},
	{kind: psFlagVersion, full: "version", minLen: 1},
}

func classifyPowerShellFlag(name string) psFlagKind {
	for _, spec := range powerShellFlagSpecs {
		if slices.Contains(spec.aliases, name) || (len(name) >= spec.minLen && strings.HasPrefix(spec.full, name)) {
			return spec.kind
		}
	}
	return psFlagOther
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

		switch kind := classifyPowerShellFlag(name); kind {
		case psFlagStdinOrInline:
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

		case psFlagCustomExec:
			return shell, false

		case psFlagExecutionPolicy, psFlagValue:
			if kind == psFlagExecutionPolicy {
				hasExecutionPolicy = true
			}
			out = append(out, arg)
			if !hasColon && i+1 < len(args) {
				i++
				out = append(out, args[i])
			}

		case psFlagVersion:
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
// when vars is a tasks.HookVars (by value or pointer).
// The caller's data is never mutated so notification hooks continue to receive raw values.
func escapeHookVarsForShell(vars interface{}) interface{} {
	return escapeHookVarsForStyle(vars, shellStylePOSIX)
}

func escapeHookVarsForStyle(vars interface{}, style shellStyle) interface{} {
	if vars == nil {
		return nil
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
		for _, field := range []*string{
			&stats.MessageType,
			&stats.During,
			&stats.Item,
			&stats.SnapshotId,
			&stats.Action,
			&stats.ExitError,
			&stats.Message,
		} {
			*field = quoteNonEmptyWith(*field, quoteFn)
		}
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
	anyType        = reflect.TypeOf((*any)(nil)).Elem()
	stringType     = reflect.TypeOf("")
	escapedStrType = reflect.TypeOf(escapedString(""))
)

// sanitizeAnyForShell returns a POSIX shell-escaped deep clone of val without mutating
// any caller-owned maps, slices, pointers, or structs.
func sanitizeAnyForShell(val any) any {
	return sanitizeAnyWith(val, shellescape.Quote)
}

func sanitizeAnyWith(val any, quoteFn func(string) string) any {
	if val == nil {
		return nil
	}
	if s, ok := val.(string); ok {
		return quoteNonEmptyWith(s, quoteFn)
	}
	sanitizer := valueSanitizer{
		visited: make(map[sanitizeVisitKey]reflect.Value),
		quoteFn: quoteFn,
	}
	sanitized := sanitizer.sanitizeValueWith(reflect.ValueOf(val), anyType, 0)
	if !sanitized.IsValid() {
		return nil
	}
	return sanitized.Interface()
}

type valueSanitizer struct {
	visited map[sanitizeVisitKey]reflect.Value
	quoteFn func(string) string
}

func unwrapInterface(v reflect.Value) (reflect.Value, bool) {
	for v.IsValid() && v.Kind() == reflect.Interface {
		if v.IsNil() {
			return reflect.Value{}, false
		}
		v = v.Elem()
	}
	return v, v.IsValid()
}

func setIfAssignable(dst, val reflect.Value) {
	if val.IsValid() && val.Type().AssignableTo(dst.Type()) {
		dst.Set(val)
	}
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
func (s *valueSanitizer) sanitizeMapKey(k reflect.Value, keyType reflect.Type, depth int) reflect.Value {
	u, ok := unwrapInterface(k)
	if !ok {
		return reflect.Zero(keyType)
	}
	if u.Kind() == reflect.String && isTemplateIdentifier(u.String()) {
		return k
	}
	return s.sanitizeValueWith(u, keyType, depth)
}

// quoteErrorOrStringer quotes error and fmt.Stringer implementations before structural
// cloning so {{ .SnapshotStats.Error }} evaluates to a single shell-safe string token
// when slotType accepts string or escapedString.
func (s *valueSanitizer) quoteErrorOrStringer(v reflect.Value, slotType reflect.Type) (reflect.Value, bool) {
	if !v.CanInterface() {
		return reflect.Value{}, false
	}
	var raw string
	switch x := v.Interface().(type) {
	case error:
		raw = x.Error()
	case fmt.Stringer:
		raw = x.String()
	default:
		return reflect.Value{}, false
	}
	quoted := quoteNonEmptyWith(raw, s.quoteFn)
	if stringType.AssignableTo(slotType) {
		return reflect.ValueOf(quoted), true
	}
	if escapedStrType.AssignableTo(slotType) {
		return reflect.ValueOf(escapedString(quoted)), true
	}
	return reflect.Value{}, false
}

func (s *valueSanitizer) sanitizeValueWith(v reflect.Value, slotType reflect.Type, depth int) reflect.Value {
	v, ok := unwrapInterface(v)
	if !ok {
		return reflect.Zero(slotType)
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func:
		if v.IsNil() {
			return reflect.Zero(slotType)
		}
	}
	if depth >= maxSanitizeDepth {
		return reflect.Zero(slotType)
	}

	if quotedVal, ok := s.quoteErrorOrStringer(v, slotType); ok {
		return quotedVal
	}

	switch v.Kind() {
	case reflect.String:
		quoted := quoteNonEmptyWith(v.String(), s.quoteFn)
		if v.Type() == stringType {
			return reflect.ValueOf(quoted)
		}
		return reflect.ValueOf(quoted).Convert(v.Type())

	case reflect.Pointer:
		key := sanitizeVisitKey{typ: v.Type(), ptr: v.Pointer()}
		if cached, ok := s.visited[key]; ok {
			return cached
		}
		dst := reflect.New(v.Type().Elem())
		s.visited[key] = dst
		setIfAssignable(dst.Elem(), s.sanitizeValueWith(v.Elem(), v.Type().Elem(), depth+1))
		return dst

	case reflect.Map:
		key := sanitizeVisitKey{typ: v.Type(), ptr: v.Pointer()}
		if cached, ok := s.visited[key]; ok {
			return cached
		}
		dst := reflect.MakeMapWithSize(v.Type(), v.Len())
		s.visited[key] = dst
		iter := v.MapRange()
		for iter.Next() {
			sk := s.sanitizeMapKey(iter.Key(), v.Type().Key(), depth+1)
			if !sk.IsValid() || !sk.Type().AssignableTo(v.Type().Key()) {
				sk = reflect.Zero(v.Type().Key())
			}
			sv := s.sanitizeValueWith(iter.Value(), v.Type().Elem(), depth+1)
			if !sv.IsValid() || !sv.Type().AssignableTo(v.Type().Elem()) {
				sv = reflect.Zero(v.Type().Elem())
			}
			dst.SetMapIndex(sk, sv)
		}
		return dst

	case reflect.Slice, reflect.Array:
		var dst reflect.Value
		if v.Kind() == reflect.Slice {
			key := sanitizeVisitKey{typ: v.Type(), ptr: v.Pointer(), len: v.Len()}
			if v.Len() > 0 {
				if cached, ok := s.visited[key]; ok {
					return cached
				}
			}
			dst = reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			if v.Len() > 0 {
				s.visited[key] = dst
			}
		} else {
			dst = reflect.New(v.Type()).Elem()
		}
		elemType := v.Type().Elem()
		for i := 0; i < v.Len(); i++ {
			setIfAssignable(dst.Index(i), s.sanitizeValueWith(v.Index(i), elemType, depth+1))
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
			setIfAssignable(dst.Field(i), s.sanitizeValueWith(v.Field(i), sf.Type, depth+1))
		}
		return dst

	default:
		return v
	}
}

func init() {
	DefaultRegistry().RegisterHandler(&commandHandler{})
}
