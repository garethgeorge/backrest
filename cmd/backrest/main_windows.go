//go:build windows

package main

import (
	"context"
	"flag"
	"os"

	"github.com/ncruces/zenity"
)

var windowsTray = flag.Bool("windows-tray", true, "run the windows tray application")

func main() {
	flag.Parse()
	if *windowsTray {
		os.Exit(startTray())
	}
	if err := runApp(context.Background()); err != nil {
		os.Exit(1)
	}
}

func reportError(err error) {
	zenity.Error(err.Error(), zenity.Title("Backrest Error"))
}
