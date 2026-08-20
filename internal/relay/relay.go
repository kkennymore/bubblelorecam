// Package relay runs the bundled relay server (chisel or frp) in-process so
// "Stream remotely" needs no separate server and no manual setup: checking
// the toggle starts the relay for the selected engine, and switching the
// engine stops the old one and starts the new one. The relay binds 0.0.0.0
// so it is reachable from the LAN (and from the internet if the machine's
// router forwards the relay + reverse ports to it).
package relay

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"

	"github.com/fatedier/frp/pkg/config/v1"
	frpserver "github.com/fatedier/frp/server"
	chserver "github.com/jpillora/chisel/server"
)

// Default ports the bundled relay servers bind, per engine.
const (
	DefaultChiselPort = 8080
	DefaultFrpPort    = 7000
)

// Relay server states, surfaced to the UI as progress.
const (
	StateStopped  = "stopped"
	StateStarting = "starting"
	StateReady    = "ready"
	StateError    = "error"
)

// Manager runs the bundled relay server for the selected engine.
type Manager struct {
	logger *slog.Logger

	mu     sync.Mutex
	engine string
	addr   string
	state  string
	err    string
	cancel context.CancelFunc
}

// NewManager creates a relay manager bound to the given logger.
func NewManager(logger *slog.Logger) *Manager {
	return &Manager{logger: logger, state: StateStopped}
}

// Start launches (or restarts) the relay server for the given engine and
// shared token, binding the given concrete port. It returns immediately;
// State reports "starting" until the port accepts connections, then "ready".
func (m *Manager) Start(engine, token string, port int) {
	m.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	m.engine = engine
	m.addr = fmt.Sprintf("127.0.0.1:%d", port)
	m.state = StateStarting
	m.err = ""
	m.cancel = cancel
	m.mu.Unlock()
	go m.run(ctx, engine, token, port)
}

func (m *Manager) run(ctx context.Context, engine, token string, port int) {
	var err error
	switch engine {
	case "frp":
		err = m.runFRP(ctx, token, port)
	default:
		err = m.runChisel(ctx, token, port)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel == nil {
		// Stop() already ran; leave the stopped state alone.
		return
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		m.state = StateError
		m.err = err.Error()
		m.logger.Warn("bundled relay failed", "engine", engine, "error", err)
	} else {
		m.state = StateStopped
	}
}

func (m *Manager) runChisel(ctx context.Context, token string, port int) error {
	s, err := chserver.NewServer(&chserver.Config{
		Auth:    "bubblelorecam:" + token,
		Reverse: true,
		KeySeed: "bubblelorecam-chisel-server",
	})
	if err != nil {
		return err
	}
	// StartContext binds the port synchronously, so after it returns the
	// relay is accepting connections.
	if err := s.StartContext(ctx, "0.0.0.0", strconv.Itoa(port)); err != nil {
		return err
	}
	m.setReady()
	return s.Wait()
}

func (m *Manager) runFRP(ctx context.Context, token string, port int) error {
	cfg := &v1.ServerConfig{
		BindAddr: "0.0.0.0",
		BindPort: port,
		Auth: v1.AuthServerConfig{
			Method: v1.AuthMethodToken,
			Token:  token,
		},
		Log: v1.LogConfig{To: "console", Level: "warn"},
	}
	if err := cfg.Complete(); err != nil {
		return err
	}
	svr, err := frpserver.NewService(cfg)
	if err != nil {
		return err
	}
	// NewService binds the port synchronously, so the relay is ready now.
	m.setReady()

	done := make(chan error, 1)
	go func() {
		svr.Run(ctx)
		done <- nil
	}()
	// frp's Run only closes the server after its accept loop returns (which
	// never happens by itself), so tear it down directly when the context is
	// canceled to release the bound ports.
	go func() {
		<-ctx.Done()
		_ = svr.Close()
	}()
	return <-done
}

func (m *Manager) setReady() {
	m.mu.Lock()
	m.state = StateReady
	m.err = ""
	m.mu.Unlock()
	m.logger.Info("bundled relay ready", "engine", m.engine, "addr", m.addr)
}

func (m *Manager) setError(msg string) {
	m.mu.Lock()
	m.state = StateError
	m.err = msg
	m.mu.Unlock()
	m.logger.Warn("bundled relay failed", "error", msg)
}

// Stop tears down the relay server.
func (m *Manager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.engine = ""
	m.addr = ""
	m.state = StateStopped
	m.err = ""
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Engine returns the engine of the running relay, or "" when stopped.
func (m *Manager) Engine() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.engine
}

// Addr returns the loopback address the in-process client dials.
func (m *Manager) Addr() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addr
}

// State returns one of the State* constants.
func (m *Manager) State() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// Err returns the last relay startup error, if any.
func (m *Manager) Err() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.err
}
