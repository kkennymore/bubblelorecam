//go:build !windows

// Package ui provides the application window. On platforms without WebView2
// (Linux) it opens the management UI in the default browser.
package ui

import (
	"os/exec"
	"runtime"
)

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

// Run opens the management UI in the default browser and blocks until
// shutdown is signalled.
func Run(url string, debug bool, shutdown <-chan struct{}) {
	openBrowser(url)
	<-shutdown
}
