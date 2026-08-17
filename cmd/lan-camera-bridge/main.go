package main

import (
	"flag"
	"os"
	"os/signal"
	"syscall"

	"github.com/lan-camera-bridge/internal/config"
	"github.com/lan-camera-bridge/internal/logging"
	"github.com/lan-camera-bridge/internal/server"
	"github.com/lan-camera-bridge/internal/ui"
)

func main() {
	debug := flag.Bool("debug", false, "enable console logging (debug build)")
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		// Missing or invalid config falls back to defaults.
		cfg = config.Default()
	}
	logger := logging.New(*debug)

	srv, err := server.New(cfg, logger)
	if err != nil {
		logger.Error("startup failed", "error", err.Error())
		os.Exit(1)
	}
	if err := srv.Start(); err != nil {
		logger.Error("could not start server", "error", err.Error())
		os.Exit(1)
	}

	logger.Info("BubbleloreCam ready", "phone_url", srv.PhoneURL())

	shutdown := make(chan struct{})
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sig:
			logger.Info("interrupt received, shutting down")
		case <-srv.Stopped():
		}
		close(shutdown)
	}()

	ui.Run(srv.DesktopURL(), *debug, shutdown)
	srv.Shutdown()
}
