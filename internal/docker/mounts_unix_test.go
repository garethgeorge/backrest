//go:build unix

package docker

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestProbeReadableSkipsFIFOWithoutBlocking(t *testing.T) {
	fifoPath := filepath.Join(t.TempDir(), "pipe.fifo")
	if err := syscall.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	done := make(chan bool, 1)
	go func() {
		done <- ProbeReadable(fifoPath)
	}()

	select {
	case readable := <-done:
		if readable {
			t.Fatal("expected FIFO not to be treated as readable")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ProbeReadable blocked on FIFO")
	}
}
