//go:build windows

// Package ui provides the application window. On Windows it embeds a WebView2
// instance so the app is fully self-contained (no external browser, no
// console). The window runs on the calling (main) goroutine.
package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	webview "github.com/jchv/go-webview2"
)

func openBrowser(url string) {
	_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

// Run opens the embedded application window pointing at url. It blocks until
// the window is closed by the user or shutdown is signalled. On platforms
// without WebView2 it falls back to opening the default browser.
func Run(url string, debug bool, shutdown <-chan struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	dataPath := ""
	if dir, err := os.UserConfigDir(); err == nil {
		dataPath = filepath.Join(dir, "LANCameraBridge", "webview2")
	}

	w := webview.NewWithOptions(webview.WebViewOptions{
		Debug:    debug,
		DataPath: dataPath,
		WindowOptions: webview.WindowOptions{
			Title:  "BubbleloreCam",
			Width:  1120,
			Height: 780,
			Center: true,
		},
	})
	if w == nil {
		openBrowser(url)
		<-shutdown
		return
	}

	w.SetSize(1120, 780, webview.HintNone)
	w.Navigate(url)

	done := make(chan struct{})
	go func() {
		select {
		case <-shutdown:
			// Terminate must run on the UI thread; Dispatch posts a
			// WM_APP message that Run() processes on the main thread.
			w.Dispatch(w.Terminate)
		case <-done:
		}
	}()

	w.Run()
	close(done)
	w.Destroy()
}
