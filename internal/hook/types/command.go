package types

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/hook/hookutil"
	"github.com/garethgeorge/backrest/internal/hook/spec"
	"github.com/garethgeorge/backrest/internal/ioutil"
	"github.com/garethgeorge/backrest/internal/orchestrator/logging"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/platformutil"
	"github.com/google/shlex"
	"go.uber.org/zap"
)

type commandExecFunc func(ctx context.Context, args []string, extraEnv []string, stdin io.Reader, stdout, stderr io.Writer) error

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
	return spec.DescriptorForAction("actionCommand")
}

func (h commandHandler) Execute(ctx context.Context, ev EdgeEvent, hook *v1.Hook) error {
	return h.executeScript(ctx, hook.GetActionCommand().GetCommand(), ev.Vars, nil)
}

func (h commandHandler) executeScript(ctx context.Context, rawTemplate string, vars tasks.HookVars, extraEnv []string) error {
	goos := h.targetOS()

	initialIsPS := initialShellIsPowerShell(rawTemplate, goos)
	command, shell, err := renderAndParseCommand(rawTemplate, vars, goos, initialIsPS)
	if err != nil {
		return err
	}

	if _, actualIsPS := isPowerShellShell(shell); actualIsPS != initialIsPS {
		command, shell, err = renderAndParseCommand(rawTemplate, vars, goos, actualIsPS)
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

	if psIdx, ok := isPowerShellShell(shell); ok {
		if psArgs, useTempFile := preparePowerShellArgs(shell, psIdx); useTempFile {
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
	return runCmd(ctx, execArgs, extraEnv, stdin, stdout, stdout)
}

func runOSCommand(ctx context.Context, args []string, extraEnv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	execCmd := exec.CommandContext(ctx, args[0], args[1:]...)
	platformutil.SetPlatformOptions(execCmd)
	execCmd.WaitDelay = 5 * time.Second
	if len(extraEnv) > 0 {
		execCmd.Env = append(os.Environ(), extraEnv...)
	}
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

type scopedCommandState struct {
	TempDir string
}

// scopedCommandHandler runs paired enter_command and exit_command scripts sharing
// an ephemeral BACKREST_HOOK_TMPDIR directory deleted on Enter error or on Exit.
type scopedCommandHandler struct {
	commandHandler
}

func (scopedCommandHandler) Name() string             { return "scoped_command" }
func (scopedCommandHandler) ActionType() reflect.Type { return reflect.TypeOf(&v1.Hook_ActionScopedCommand{}) }
func (scopedCommandHandler) Descriptor() *v1.HookTypeDescriptor {
	return spec.DescriptorForAction("actionScopedCommand")
}

func (h scopedCommandHandler) runWithTmpDir(ctx context.Context, script string, vars tasks.HookVars, tmpDir string) error {
	var extraEnv []string
	if tmpDir != "" {
		vars.HookTmpDir = tmpDir
		extraEnv = []string{"BACKREST_HOOK_TMPDIR=" + tmpDir}
	}
	return h.executeScript(ctx, script, vars, extraEnv)
}

// removeTempDirSameFS removes root without crossing filesystem/mount boundaries
// or following symlinks, preventing data loss if a hook leaves a mountpoint
// active inside BACKREST_HOOK_TMPDIR.
func removeTempDirSameFS(root string, logger *zap.Logger) {
	if root == "" {
		return
	}
	skipped, err := removeTempDirSameFSWithDev(root, fileDeviceID)
	l := hookLogger(logger)
	for _, p := range skipped {
		l.Warn("skipping BACKREST_HOOK_TMPDIR entry on a different filesystem during cleanup", zap.String("path", p))
	}
	if err != nil {
		l.Warn("failed to clean up BACKREST_HOOK_TMPDIR", zap.String("path", root), zap.Error(err))
	}
}

func removeTempDirSameFSWithDev(root string, devID func(os.FileInfo) (uint64, bool)) ([]string, error) {
	rootInfo, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !rootInfo.IsDir() {
		return nil, os.Remove(root)
	}
	rootDev, hasRootDev := devID(rootInfo)
	var skipped []string
	var firstErr error
	recordErr := func(e error) {
		if e != nil && firstErr == nil {
			firstErr = e
		}
	}

	var walk func(dir string, isRoot bool) bool
	walk = func(dir string, isRoot bool) bool {
		if !isRoot && hasRootDev {
			info, err := os.Lstat(dir)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					recordErr(err)
					return true
				}
				return false
			}
			if dev, ok := devID(info); ok && dev != rootDev {
				skipped = append(skipped, dir)
				return true
			}
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				recordErr(err)
				return true
			}
			return false
		}

		kept := false
		for _, entry := range entries {
			child := filepath.Join(dir, entry.Name())
			info, err := os.Lstat(child)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					recordErr(err)
					kept = true
				}
				continue
			}
			if info.IsDir() {
				if walk(child, false) {
					kept = true
				}
				continue
			}
			if err := os.Remove(child); err != nil && !errors.Is(err, os.ErrNotExist) {
				recordErr(err)
				kept = true
			}
		}
		if kept {
			return true
		}
		if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
			recordErr(err)
			return true
		}
		return false
	}

	walk(root, true)
	return skipped, firstErr
}

func (h scopedCommandHandler) Enter(ctx context.Context, ev EdgeEvent, hook *v1.Hook) (scopedCommandState, error) {
	sc := hook.GetActionScopedCommand()
	if sc == nil {
		return scopedCommandState{}, nil
	}
	tmpDir, err := os.MkdirTemp("", "backrest-hook-*")
	if err != nil {
		return scopedCommandState{}, fmt.Errorf("create BACKREST_HOOK_TMPDIR: %w", err)
	}
	if strings.TrimSpace(sc.EnterCommand) == "" {
		return scopedCommandState{TempDir: tmpDir}, nil
	}
	if err := h.runWithTmpDir(ctx, sc.EnterCommand, ev.Vars, tmpDir); err != nil {
		removeTempDirSameFS(tmpDir, ev.Logger)
		return scopedCommandState{}, err
	}
	return scopedCommandState{TempDir: tmpDir}, nil
}

func (h scopedCommandHandler) Exit(ctx context.Context, ev EdgeEvent, hook *v1.Hook, st scopedCommandState) error {
	if st.TempDir != "" {
		defer removeTempDirSameFS(st.TempDir, ev.Logger)
	}
	sc := hook.GetActionScopedCommand()
	if sc == nil || strings.TrimSpace(sc.ExitCommand) == "" {
		return nil
	}
	return h.runWithTmpDir(ctx, sc.ExitCommand, ev.Vars, st.TempDir)
}

func init() {
	DefaultRegistry().RegisterHandler(&commandHandler{})
	RegisterStateful(DefaultRegistry(), &scopedCommandHandler{})
}
