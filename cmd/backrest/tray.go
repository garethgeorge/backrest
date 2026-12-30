//go:build tray

package main

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"runtime"
	"time"

	"fyne.io/systray"
	"github.com/garethgeorge/backrest/internal/env"
	"go.uber.org/zap"
)

func startTray() int {
	ctx, cancel := context.WithCancel(context.Background())
	status := newTrayStatus()
	// Observe oplog status in-process so the icon can reflect backup state.
	onOpLogReady = status.attach
	appErr := make(chan error, 1)
	go func() {
		appErr <- runApp(ctx)
		systray.Quit()
	}()
	systray.Run(func() { onReady(status) }, cancel)
	cancel()
	select {
	case err := <-appErr:
		if err != nil {
			return 1
		}
	case <-time.After(15 * time.Second):
		zap.L().Warn("timed out waiting for graceful shutdown, exiting tray")
	}
	return 0
}

var mStatusText *systray.MenuItem

func onReady(status *trayStatus) {
	systray.SetTooltip("Backrest")
	systray.SetIcon(icon)

	if runtime.GOOS == "darwin" {
		mStatusText = systray.AddMenuItem("", "")
		mStatusText.Disable()
		mStatusText.Hide()
	}

	mOpenUI := systray.AddMenuItem("Open WebUI", "Open the Backrest WebUI in your default browser")
	mOpenLog := systray.AddMenuItem("Open Log Dir", "Open the Backrest log directory")
	mQuit := systray.AddMenuItem("Quit", "Kills the backrest process and exits the tray app")
	if runtime.GOOS == "windows" {
		// Left-click opens the UI. Ignore a second tap in the double-click interval.
		systray.SetOnTapped(openWebUIHandler())
	}

	// The tray is live, so icon writes now take effect: start reflecting status.
	go status.run()

	go func() {
		for {
			select {
			case <-mOpenUI.ClickedCh:
				openWebUI()
			case <-mOpenLog.ClickedCh:
				openFileManager(env.LogsPath())
			case <-mQuit.ClickedCh:
				mQuit.Disable()
				systray.Quit()
				return
			}
		}
	}()
}

func webUIURL(bindaddr string) string {
	host, port, err := net.SplitHostPort(bindaddr)
	if err != nil {
		return "http://localhost:9898"
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func openWebUI() {
	if err := openBrowser(webUIURL(env.BindAddress())); err != nil {
		reportError(err)
	}
}

func openWebUIHandler() func() {
	var lastOpened time.Time
	return func() {
		if time.Since(lastOpened) < 500*time.Millisecond {
			return
		}
		lastOpened = time.Now()
		openWebUI()
	}
}

func openBrowser(url string) error {
	switch runtime.GOOS {
	case "linux":
		return exec.Command("xdg-open", url).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		return fmt.Errorf("unsupported platform")
	}
}

func openFileManager(dir string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer", dir)
	case "darwin":
		cmd = exec.Command("open", dir)
	case "linux":
		cmd = exec.Command("xdg-open", dir)
	default:
		return
	}
	if err := cmd.Start(); err != nil {
		reportError(err)
		return
	}
	go cmd.Wait()
}
