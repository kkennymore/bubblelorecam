// Package chisel runs a chisel reverse-tunnel client in-process. Chisel is
// compiled directly into the app binary (imported as a library), so no
// separate installation is needed on any platform. The app connects OUT to the
// user's public chisel server; the server side is provided by the bundled
// companion tool (cmd/chisel-server) which the user runs on a VPS or any other
// publicly reachable machine.
package chisel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/jpillora/chisel/client"
)

// Manager owns one chisel client connection and its reverse tunnels.
type Manager struct {
	logger *slog.Logger

	mu      sync.Mutex
	client  *chclient.Client
	cancel  context.CancelFunc
	started bool
}

// NewManager creates a chisel tunnel manager bound to the given logger.
func NewManager(logger *slog.Logger) *Manager {
	return &Manager{logger: logger}
}

// Start registers reverse tunnels through the public chisel server:
//   - httpRemote  -> 127.0.0.1:httpLocal   (the app's HTTPS pages + signaling WS)
//   - mediaRemote -> 127.0.0.1:mediaLocal  (the WebRTC TCP relay)
//
// publicHost is the hostname advertised in shareable URLs and ICE candidates
// (usually the chisel server's hostname). Start returns once the public HTTP
// port is reachable end-to-end, or an error if the server is unreachable, the
// auth is wrong, or the ports are blocked.
func (m *Manager) Start(ctx context.Context, serverAddr, publicHost, auth string, httpRemote, httpLocal, mediaRemote, mediaLocal int) error {
	serverAddr = strings.TrimSpace(serverAddr)
	if serverAddr == "" {
		return errors.New("chisel server address is empty")
	}
	if publicHost == "" {
		return errors.New("public host is empty")
	}
	if httpRemote <= 0 || httpLocal <= 0 || mediaRemote <= 0 || mediaLocal <= 0 {
		return errors.New("invalid chisel port")
	}

	cfg := &chclient.Config{
		Server:           serverAddr,
		Auth:             auth,
		TLS:              chclient.TLSConfig{SkipVerify: true},
		KeepAlive:        15 * time.Second,
		MaxRetryInterval: 10 * time.Second,
		Remotes: []string{
			fmt.Sprintf("R:%d:127.0.0.1:%d", httpRemote, httpLocal),
			fmt.Sprintf("R:%d:127.0.0.1:%d", mediaRemote, mediaLocal),
		},
	}
	c, err := chclient.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("chisel client config: %w", err)
	}

	cctx, cancel := context.WithCancel(ctx)
	go func() {
		err := c.Start(cctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			m.logger.Warn("chisel client stopped", "error", err.Error())
		}
	}()

	// Wait until the reverse HTTP tunnel is live end-to-end before declaring
	// the remote link usable (the chisel server must be up, the auth right,
	// and the reverse port actually registered).
	addr := fmt.Sprintf("%s:%d", publicHost, httpRemote)
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			cancel()
			_ = c.Close()
			return ctx.Err()
		}
		if reachable(addr, 3*time.Second) {
			m.mu.Lock()
			m.client = c
			m.cancel = cancel
			m.started = true
			m.mu.Unlock()
			m.logger.Info("chisel tunnel established", "server", serverAddr, "public", addr)
			return nil
		}
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
		}
	}
	cancel()
	_ = c.Close()
	return fmt.Errorf("chisel server unreachable at %s (is the server running, the auth correct, and TCP %d open?)", addr, httpRemote)
}

// Stop disconnects the tunnel and releases the reverse ports.
func (m *Manager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	c := m.client
	m.cancel = nil
	m.client = nil
	m.started = false
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if c != nil {
		_ = c.Close()
	}
	m.logger.Info("chisel tunnel stopped")
}

// Started reports whether the tunnel is connected.
func (m *Manager) Started() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.started
}

func reachable(addr string, timeout time.Duration) bool {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.Dial("tcp", addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
