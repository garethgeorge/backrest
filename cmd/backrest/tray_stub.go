//go:build !tray

package main

import (
	"context"
	"fmt"
)

func startTray() int {
	fmt.Println("error: this binary was built without system tray support.")
	fmt.Println("Use the tray-enabled build, or run without the --tray flag.")
	if err := runApp(context.Background()); err != nil {
		return 1
	}
	return 0
}
