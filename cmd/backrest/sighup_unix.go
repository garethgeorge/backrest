//go:build !windows

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

func onReloadSignal(ctx context.Context, callback func()) {
	sigchan := make(chan os.Signal, 1)
	signal.Notify(sigchan, syscall.SIGHUP)
	defer signal.Stop(sigchan)
	for {
		select {
		case <-ctx.Done():
			return
		case <-sigchan:
			callback()
		}
	}
}
