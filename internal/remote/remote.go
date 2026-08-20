// Package remote runs the "Stream remotely" feature: it exposes the local LAN
// server and the WebRTC TCP relay through a public relay server using either
// the chisel or the frp engine, both compiled into the app binary (no separate
// installation on any platform). The app always connects OUT; the relay server
// side is provided by the bundled companion tools (cmd/chisel-server,
// cmd/frps) which the user runs on a VPS or any publicly reachable machine.
package remote

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Config carries everything a tunnel engine needs to expose the local LAN
// server and the WebRTC TCP relay through the public relay server.
type Config struct {
	Engine     string // "chisel" or "frp"
	Server     string // public relay address "host:port"
	Auth       string // shared secret token
	Host       string // public hostname used in URLs and ICE candidates
	HTTPPort   int    // public reverse port for HTTPS pages + signaling
	MediaPort  int    // public reverse port for the WebRTC TCP relay
	HTTPLocal  int    // local LAN HTTPS port
	MediaLocal int    // local loopback TCP relay port
}

// Tunnel is a tunnel engine client.
type Tunnel interface {
	// Run starts the tunnel and blocks until ctx is canceled.
	Run(ctx context.Context) error
	// Stop tears the tunnel down.
	Stop()
}

// Manager owns the active tunnel engine and reports reachability.
type Manager struct {
	logger *slog.Logger

	mu     sync.Mutex
	engine Tunnel
}

// NewManager creates a remote tunnel manager bound to the given logger.
func NewManager(logger *slog.Logger) *Manager {
	return &Manager{logger: logger}
}

// Start switches to the configured engine and brings the tunnel up. It
// returns once the public HTTP port is reachable end-to-end. On failure the
// engine keeps retrying in the background (auto-reconnect on lost network),
// so the server's remote watcher can bring the URL online later.
func (m *Manager) Start(ctx context.Context, cfg Config) error {
	m.mu.Lock()
	if m.engine != nil {
		m.engine.Stop()
		m.engine = nil
	}
	ctx, cancel := context.WithCancel(ctx)
	var e Tunnel
	switch cfg.Engine {
	case "frp":
		e = newFRPTunnel(m.logger, cfg, cancel)
	default:
		e = newChiselTunnel(m.logger, cfg, cancel)
	}
	m.engine = e
	m.mu.Unlock()

	go func() {
		err := e.Run(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			m.logger.Warn("remote tunnel stopped", "engine", cfg.Engine, "error", err.Error())
		}
	}()

	// The relay runs in-process on this machine, so the public reverse port
	// is always reachable via loopback — probing localhost confirms the
	// tunnel is established without depending on router hairpin NAT.
	addr := fmt.Sprintf("127.0.0.1:%d", cfg.HTTPPort)
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if Reachable(addr, 3*time.Second) {
			m.logger.Info("remote tunnel established", "engine", cfg.Engine, "public", fmt.Sprintf("%s:%d", cfg.Host, cfg.HTTPPort))
			return nil
		}
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
		}
	}
	return fmt.Errorf("remote relay unreachable at %s (is the relay server running, the auth correct, and TCP %d open?)", addr, cfg.HTTPPort)
}

// Stop tears down the active tunnel.
func (m *Manager) Stop() {
	m.mu.Lock()
	e := m.engine
	m.engine = nil
	m.mu.Unlock()
	if e != nil {
		e.Stop()
		m.logger.Info("remote tunnel stopped")
	}
}

// Started reports whether a tunnel engine is running (regardless of whether
// the relay is currently reachable; the watcher probes reachability).
func (m *Manager) Started() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.engine != nil
}

// NewID generates a stable random tunnel identity. It is persisted in the
// config once and never changes, so the public URL stays the same forever.
func NewID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewToken generates a fresh shared secret for the relay server and tunnel.
// It is generated once, persisted, and auto-filled into the settings UI.
func NewToken() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Ports derives the stable public reverse ports from the tunnel identity.
// The same identity always yields the same ports, so URLs survive restarts,
// and different devices on a shared relay rarely collide.
func Ports(id string) (httpPort, mediaPort int) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	v := h.Sum32()
	httpPort = 12000 + int(v&0x1FFF)
	mediaPort = 14000 + int((v>>13)&0x1FFF)
	return httpPort, mediaPort
}

// HostOf extracts the hostname from a relay address, tolerating a missing
// port (which chisel defaults to 80 and frp to 7000).
func HostOf(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

// SplitHostPort splits "host:port" returning the port or the given fallback.
func SplitHostPort(addr string, defPort int) (host string, port int) {
	addr = strings.TrimSpace(addr)
	if h, p, err := net.SplitHostPort(addr); err == nil {
		if v, err2 := net.LookupPort("tcp", p); err2 == nil {
			return h, v
		}
	}
	return addr, defPort
}

// Reachable reports whether a TCP connection to addr succeeds.
func Reachable(addr string, timeout time.Duration) bool {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.Dial("tcp", addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// WaitReachable polls addr until it becomes reachable or timeout elapses.
func WaitReachable(addr string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if Reachable(addr, time.Second) {
			return true
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

// PublicIP returns the machine's public IPv4 address as reported by public
// echo services, or "" when it cannot be determined. Best-effort: providers
// are tried in order and only the first success is used.
func PublicIP(timeout time.Duration) string {
	providers := []string{
		"https://api.ipify.org",
		"https://icanhazip.com",
		"https://ifconfig.me/ip",
	}
	client := &http.Client{Timeout: timeout}
	for _, u := range providers {
		resp, err := client.Get(u)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
		resp.Body.Close()
		ip := net.ParseIP(strings.TrimSpace(string(b)))
		if ip == nil {
			continue
		}
		if v4 := ip.To4(); v4 != nil {
			return v4.String()
		}
		return ip.String()
	}
	return ""
}
