package remote

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	chclient "github.com/jpillora/chisel/client"
)

// chiselTunnel runs the chisel reverse-tunnel client in-process. Chisel
// reconnects automatically with aggressive backoff, so a lost/recovered
// network heals by itself and the reverse ports are re-registered on every
// reconnect (no state is lost: URLs and ports stay the same).
type chiselTunnel struct {
	logger *slog.Logger
	cfg    Config
	cancel context.CancelFunc

	mu     sync.Mutex
	client *chclient.Client
}

func newChiselTunnel(logger *slog.Logger, cfg Config, cancel context.CancelFunc) *chiselTunnel {
	return &chiselTunnel{logger: logger, cfg: cfg, cancel: cancel}
}

func (t *chiselTunnel) Run(ctx context.Context) error {
	c, err := chclient.NewClient(&chclient.Config{
		Server:           t.cfg.Server,
		Auth:             "bubblelorecam:" + t.cfg.Auth,
		TLS:              chclient.TLSConfig{SkipVerify: true},
		KeepAlive:        10 * time.Second,
		MaxRetryCount:    -1, // -1 = retry forever
		MaxRetryInterval: 2 * time.Second,
		Remotes: []string{
			fmt.Sprintf("R:%d:127.0.0.1:%d", t.cfg.HTTPPort, t.cfg.HTTPLocal),
			fmt.Sprintf("R:%d:127.0.0.1:%d", t.cfg.MediaPort, t.cfg.MediaLocal),
		},
	})
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.client = c
	t.mu.Unlock()
	return c.Start(ctx)
}

func (t *chiselTunnel) Stop() {
	t.mu.Lock()
	c := t.client
	t.client = nil
	t.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
	if t.cancel != nil {
		t.cancel()
	}
}
