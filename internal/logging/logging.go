package logging

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
)

func New(debug bool) *slog.Logger {
	var w io.Writer = os.Stdout
	if !debug {
		// GUI (no console) build: discard stdout, file logging only.
		w = io.Discard
	}

	if dir, err := os.UserConfigDir(); err == nil {
		logDir := filepath.Join(dir, "LANCameraBridge", "logs")
		if err := os.MkdirAll(logDir, 0o755); err == nil {
			f, err := os.OpenFile(filepath.Join(logDir, "app.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			if err == nil {
				w = io.MultiWriter(w, f)
			}
		}
	}

	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
}
