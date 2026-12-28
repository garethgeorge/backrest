//go:build linux

package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/garethgeorge/backrest/internal/security"
	"go.uber.org/zap"
)

var linuxTray = flag.Bool("tray", false, "run with system tray applet")

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "--sandbox-exec" {
		if err := security.RunSandboxExec(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "backrest sandbox-exec: %v\n", err)
			os.Exit(1)
		}
	}
	flag.Parse()
	if *linuxTray {
		startTray()
	} else {
		runApp()
	}
}

func reportError(err error) {
	zap.S().Errorf("backrest error: %v", err)
}
