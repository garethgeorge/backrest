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
	"unicode/utf8"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/ioutil"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/platformutil"
	"github.com/google/shlex"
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

func (commandHandler) Descriptor() *v1.HookTypeDescriptor {
	return &v1.HookTypeDescriptor{
		ActionName:       "actionCommand",
		TriggerMode:      v1.HookTypeDescriptor_TRIGGER_MODE_FLEXIBLE,
		AllowedScopes:    slices.Clone(spec.AllScopes),
		DefaultRepoScope: v1.Hook_SCOPE_TASK_BACKUP,
		DefaultPlanScope: v1.Hook_SCOPE_TASK_BACKUP,
		DefaultEdges:     []v1.Hook_Edge{v1.Hook_EDGE_ENTER},
	}
}

var _ Validator = commandHandler{}

func (commandHandler) Validate(h *v1.Hook) error {
	cmd := h.GetActionCommand()
	if cmd == nil {
		return nil
	}
	triggers := spec.EffectiveTriggers(h)
	isBracket := len(triggers) == 1 && triggers[0] != nil && len(triggers[0].Edges) == 0
	if strings.TrimSpace(cmd.ExitCommand) != "" && !isBracket {
		return errors.New("action_command.exit_command is only valid with bracketed triggers (empty edges)")
	}
	if isBracket && strings.TrimSpace(cmd.Command) == "" && strings.TrimSpace(cmd.ExitCommand) == "" {
		return errors.New("action_command in bracket mode requires command or exit_command")
	}
	return nil
}

func (h commandHandler) Execute(ctx context.Context, ev EdgeEvent, hook *v1.Hook) error {
	return h.executeScript(ctx, hook.GetActionCommand().GetCommand(), ev.Vars)
}

func (h commandHandler) Bind(hook *v1.Hook, triggers []*v1.Hook_ScopeTrigger) BoundHook {
	if !hasEmptyEdges(triggers) {
		return BoundHook{
			Name:     h.Name(),
			Triggers: triggers,
			Binding:  &statelessBinding{h: h, hook: hook},
		}
	}
	return BoundHook{
		Name:     h.Name(),
		Triggers: enterOnlyTriggers(triggers),
		Binding:  &commandBracketBinding{h: h, hook: hook},
	}
}

type commandBracketBinding struct {
	h       commandHandler
	hook    *v1.Hook
	entered bool
}

func (b *commandBracketBinding) OnEdge(ctx context.Context, ev EdgeEvent, ops OpRunner) error {
	if !ev.IsEnter() {
		return nil
	}
	script := b.hook.GetActionCommand().GetCommand()
	if strings.TrimSpace(script) == "" {
		b.entered = true
		return nil
	}
	err := RunOp(ctx, ops, ev, func(opCtx context.Context) error {
		return b.h.executeScript(opCtx, script, ev.Vars)
	})
	if err != nil {
		return err
	}
	b.entered = true
	return nil
}

func (b *commandBracketBinding) Teardown(ctx context.Context, ev EdgeEvent, ops OpRunner) error {
	exitScript := b.hook.GetActionCommand().GetExitCommand()
	if !b.entered || strings.TrimSpace(exitScript) == "" {
		return nil
	}
	return RunOp(ctx, ops, ev, func(opCtx context.Context) error {
		return b.h.executeScript(opCtx, exitScript, ev.Vars)
	})
}

func prepareCommandExec(rawTemplate string, vars tasks.HookVars, goos string) (execArgs []string, command string, stdin io.Reader, cleanup func(), err error) {
	initialIsPS := initialShellIsPowerShell(rawTemplate, goos)
	command, shell, err := renderAndParseCommand(rawTemplate, vars, goos, initialIsPS)
	if err != nil {
		return nil, "", nil, nil, err
	}

	if _, actualIsPS := isPowerShellShell(shell); actualIsPS != initialIsPS {
		command, shell, err = renderAndParseCommand(rawTemplate, vars, goos, actualIsPS)
		if err != nil {
			return nil, "", nil, nil, err
		}
	}

	execArgs = shell
	stdin = strings.NewReader(command)
	if psIdx, ok := isPowerShellShell(shell); ok {
		if psArgs, useTempFile := preparePowerShellArgs(shell, psIdx); useTempFile {
			tmpPath, err := writePowerShellTempFile(command)
			if err != nil {
				return nil, "", nil, nil, err
			}
			cleanup = func() { _ = os.Remove(tmpPath) }
			execArgs = append(psArgs, "-File", tmpPath)
			stdin = nil
		}
	}
	return execArgs, command, stdin, cleanup, nil
}

func openCommandLogWriters(ctx context.Context, execArgs []string, command string) (*ioutil.LinePrefixer, io.Writer) {
	writer := logging.WriterFromContext(ctx)
	if writer == nil {
		writer = io.Discard
	}
	scriptWriter := &ioutil.LinePrefixer{W: writer, Prefix: []byte("[script] ")}
	fmt.Fprintf(scriptWriter, "%v\n%v\n", execArgs, command)
	scriptWriter.Close()
	outputWriter := &ioutil.LinePrefixer{W: writer, Prefix: []byte("[output] ")}
	return outputWriter, &ioutil.SynchronizedWriter{W: outputWriter}
}

func (h commandHandler) executeScript(ctx context.Context, rawTemplate string, vars tasks.HookVars) error {
	execArgs, command, stdin, cleanup, err := prepareCommandExec(rawTemplate, vars, h.targetOS())
	if err != nil {
		return err
	}
	if cleanup != nil {
		defer cleanup()
	}

	outputWriter, stdout := openCommandLogWriters(ctx, execArgs, command)
	defer outputWriter.Close()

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
	platformutil.SetPlatformOptionsKillGroup(execCmd)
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

func renderAndParseCommand(rawTemplate string, vars interface{}, goos string, isPS bool) (string, []string, error) {
	command, err := hookutil.RenderTemplate(rawTemplate, wrapVarsForShell(vars, isPS))
	if err != nil {
		return "", nil, fmt.Errorf("template rendering: %w", err)
	}

	shell := defaultShellForOS(goos)
	if parsedShell, body, hasShebang, err := parseShebang(command); err != nil {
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

func initialShellIsPowerShell(rawTemplate string, goos string) bool {
	if line, _, ok := splitShebangLine(rawTemplate); ok && !strings.Contains(line, "{{") {
		if shell, err := shlex.Split(strings.TrimSpace(line)); err == nil && len(shell) > 0 {
			_, isPS := isPowerShellShell(shell)
			return isPS
		}
	}
	_, isPS := isPowerShellShell(defaultShellForOS(goos))
	return isPS
}

func parseShebang(script string) (shell []string, body string, hasShebang bool, err error) {
	line, body, ok := splitShebangLine(script)
	if !ok {
		return nil, script, false, nil
	}
	shell, err = shlex.Split(strings.TrimSpace(line))
	if err != nil {
		return nil, "", true, fmt.Errorf("parsing shell for command: %w", err)
	}
	if len(shell) == 0 {
		return nil, "", true, errors.New("must specify shell for command")
	}
	return shell, body, true, nil
}

func executableBaseName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		p = p[i+1:]
	}
	return strings.TrimSuffix(strings.ToLower(p), ".exe")
}

func isPowerShellExecutable(p string) bool {
	base := executableBaseName(p)
	return base == "powershell" || base == "pwsh"
}

func isPowerShellShell(shell []string) (int, bool) {
	if len(shell) == 0 {
		return -1, false
	}
	if isPowerShellExecutable(shell[0]) {
		return 0, true
	}
	if executableBaseName(shell[0]) == "env" && len(shell) >= 2 && isPowerShellExecutable(shell[1]) {
		return 1, true
	}
	return -1, false
}

// preparePowerShellArgs inspects flags after the PowerShell binary and returns
// the cleaned argument slice plus true when Backrest should execute the script
// via a temporary -File <.ps1> instead of piping over stdin.
func preparePowerShellArgs(shell []string, psIdx int) ([]string, bool) {
	out := make([]string, 0, len(shell)+3)
	out = append(out, shell[:psIdx+1]...)
	args := shell[psIdx+1:]
	hasExecutionPolicy := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || !strings.HasPrefix(arg, "-") || len(arg) <= 1 {
			return shell, false
		}
		name, inlineVal, hasColon := strings.Cut(strings.ToLower(arg[1:]), ":")
		switch name {
		case "command", "c", "file", "f":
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
		case "encodedcommand", "e", "ec":
			return shell, false
		case "executionpolicy", "ep":
			hasExecutionPolicy = true
			fallthrough
		case "windowstyle", "w", "outputformat", "of", "o", "inputformat", "if", "i",
			"workingdirectory", "wd", "configurationname", "config", "settingsfile",
			"version", "v", "psconsolefile", "custompipename":
			out = append(out, arg)
			if !hasColon && i+1 < len(args) {
				i++
				out = append(out, args[i])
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

func wrapVarsForShell(vars interface{}, isPS bool) interface{} {
	if !isPS || vars == nil {
		return vars
	}
	switch v := vars.(type) {
	case tasks.HookVars:
		return powershellHookVars{HookVars: v}
	case *tasks.HookVars:
		if v == nil {
			return vars
		}
		return &powershellHookVars{HookVars: *v}
	default:
		return vars
	}
}

func init() {
	DefaultRegistry().Register(&commandHandler{})
}
