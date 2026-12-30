//go:build linux

package main

import (
	"context"
	"flag"
	"os"

	"go.uber.org/zap"
)

var linuxTray = flag.Bool("tray", false, "run with system tray applet")

func main() {
	flag.Parse()
	if *linuxTray {
		os.Exit(startTray())
	}
	if err := runApp(context.Background()); err != nil {
		os.Exit(1)
	}
}

func reportError(err error) {
	zap.S().Errorf("backrest error: %v", err)
}
