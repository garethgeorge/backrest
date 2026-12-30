//go:build unix

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDockerEntrypointExecReplacesProcessAndReceivesSIGTERM(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "docker-entrypoint")
	if out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput(); err != nil {
		t.Fatalf("build docker-entrypoint: %v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binPath, "sh", "-c", `trap 'echo GOT_SIGTERM; exit 0' TERM; printf '%s %s\n' "$$" "$BACKREST_PORT"; while :; do sleep 0.05; done`)
	cmd.Env, cmd.Stderr = []string{"PATH=" + os.Getenv("PATH")}, os.Stderr
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start entrypoint: %v", err)
	}
	reader := bufio.NewReader(stdoutPipe)
	line, err := reader.ReadString('\n')
	if want := fmt.Sprintf("%d 0.0.0.0:9898", cmd.Process.Pid); err != nil || strings.TrimSpace(line) != want {
		t.Fatalf("first line = %q (err=%v), want %q", line, err, want)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	rest, err := io.ReadAll(reader)
	if waitErr := cmd.Wait(); err != nil || waitErr != nil || !strings.Contains(string(rest), "GOT_SIGTERM") {
		t.Fatalf("read=%v wait=%v rest=%q", err, waitErr, rest)
	}
}
