// Command frps runs the public frp server (frps) that BubbleloreCam connects
// to for remote streaming. It is compiled from the same frp source as the app
// (compiled in), so there is no separate third-party installation: copy this
// single binary to any public machine (a VPS), open the configured TCP port in
// its firewall, and BubbleloreCam's "Stream remotely" toggle (frp engine) will
// connect to it.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/fatedier/frp/pkg/config/v1"
	"github.com/fatedier/frp/server"
)

func main() {
	port := flag.Int("port", 7000, "port to listen on for client connections")
	token := flag.String("token", "", "shared secret, must match the app's Remote password (required)")
	flag.Parse()

	if *token == "" {
		fmt.Fprintln(os.Stderr, "frps: -token is required (use the same password you enter in the app's Stream remotely settings)")
		os.Exit(1)
	}

	cfg := &v1.ServerConfig{
		BindAddr: "0.0.0.0",
		BindPort: *port,
		Auth: v1.AuthServerConfig{
			Method: v1.AuthMethodToken,
			Token:  *token,
		},
		Log: v1.LogConfig{To: "console", Level: "info"},
	}
	if err := cfg.Complete(); err != nil {
		fmt.Fprintln(os.Stderr, "frps:", err)
		os.Exit(1)
	}
	svr, err := server.NewService(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "frps:", err)
		os.Exit(1)
	}

	fmt.Printf("frps listening on :%d\n", *port)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	svr.Run(ctx)
}
