package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/acme/autocert"

	"github.com/lan-camera-bridge/internal/cert"
	"github.com/lan-camera-bridge/internal/config"
	"github.com/lan-camera-bridge/internal/network"
	"github.com/lan-camera-bridge/internal/session"
	"github.com/lan-camera-bridge/internal/webrtc"
)

type Server struct {
	cfg    *config.Config
	logger *slog.Logger
	bridge *webrtc.Bridge

	appDir  string
	devices *deviceRegistry
	tokens  *tokenStore
	domain  string

	iface     network.InterfaceInfo
	lanIP     net.IP
	lanPort   int
	localPort int
	token     string

	httpsSrv *http.Server
	localSrv *http.Server

	upgrader websocket.Upgrader
	stopped  chan struct{}
	stopOnce sync.Once
}

func New(cfg *config.Config, logger *slog.Logger) (*Server, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		cfgDir = "."
	}
	s := &Server{
		cfg:     cfg,
		logger:  logger,
		appDir:  filepath.Join(cfgDir, "LANCameraBridge"),
		domain:  cfg.Domain,
		devices: loadDeviceRegistry(filepath.Join(cfgDir, "LANCameraBridge")),
		tokens:  loadTokenStore(filepath.Join(cfgDir, "LANCameraBridge")),
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool { return true },
		},
		stopped: make(chan struct{}),
	}

	bridge, err := webrtc.NewBridge(logger)
	if err != nil {
		return nil, err
	}
	s.bridge = bridge

	ifaces, err := network.ListInterfaces()
	if err != nil {
		return nil, err
	}
	if len(ifaces) == 0 {
		return nil, errors.New("no suitable LAN network interface found; connect the computer to Wi-Fi or Ethernet and try again")
	}

	var ifc network.InterfaceInfo
	if cfg.PreferredIface != "" {
		if found, ok := network.FindInterfaceByName(cfg.PreferredIface, ifaces); ok {
			ifc = found
		}
	}
	if ifc.IP == nil {
		detected, err := network.Detect()
		if err != nil {
			return nil, err
		}
		ifc = detected
		if cfg.PreferredIface == "" {
			cfg.PreferredIface = ifc.Name
		}
	}
	s.iface = ifc
	s.lanIP = ifc.IP
	s.token = loadOrCreateToken(s.appDir)

	port := cfg.PreferredPort
	if port <= 0 {
		port = 8765
	}
	s.lanPort = network.FindAvailablePort(port)
	s.localPort = s.lanPort + 1

	return s, nil
}

// loadOrCreateToken returns the persisted session token so camera links stay
// stable across restarts. It is generated once and reused forever, so shared
// QR codes / OBS URLs keep working until the app data is cleared.
func loadOrCreateToken(appDir string) string {
	tokenPath := filepath.Join(appDir, "token.txt")
	if data, err := os.ReadFile(tokenPath); err == nil {
		t := strings.TrimSpace(string(data))
		if tokenRe.MatchString(t) {
			return t
		}
	}
	t := session.NewToken()
	if err := os.MkdirAll(appDir, 0o755); err == nil {
		_ = os.WriteFile(tokenPath, []byte(t), 0o600)
	}
	return t
}

var tokenRe = regexp.MustCompile(`^[0-9A-F]{4}-[0-9A-F]{4}$`)

func (s *Server) Start() error {
	// A configured public domain uses a real Let's Encrypt certificate that
	// autocert obtains and renews automatically. Otherwise fall back to the
	// self-signed cert (installed in the Windows user root store).
	var certManager *autocert.Manager
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if s.domain != "" {
		certManager = &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(s.domain),
			Cache:      autocert.DirCache(filepath.Join(s.appDir, "acme")),
		}
		tlsCfg.GetCertificate = certManager.GetCertificate
		// HTTP-01 challenge server on port 80 (must be reachable from the
		// internet and DNS must point this domain at the machine's public IP).
		go func() {
			acmeSrv := &http.Server{Addr: ":80", Handler: certManager.HTTPHandler(nil)}
			if err := acmeSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.logger.Warn("Let's Encrypt HTTP-01 server on port 80 unavailable", "error", err,
					"hint", "open inbound TCP 80 and point DNS for "+s.domain+" at this machine")
			}
		}()
		s.logger.Info("using Let's Encrypt certificate", "domain", s.domain)
	} else {
		certPEM, keyPEM, err := cert.Ensure(s.appDir, []net.IP{s.lanIP})
		if err != nil {
			s.logger.Warn("certificate setup warning", "error", err)
		}
		tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return err
		}
		tlsCfg.Certificates = []tls.Certificate{tlsCert}
	}

	// HTTPS server bound to all interfaces so the phone can reach it.
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	s.httpsSrv = &http.Server{
		Addr:              fmt.Sprintf(":%d", s.lanPort),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, err := net.Listen("tcp", s.httpsSrv.Addr)
	if err != nil {
		s.logger.Warn("preferred port unavailable, trying next", "port", s.lanPort, "error", err)
		s.lanPort = network.FindAvailablePort(s.lanPort + 1)
		s.localPort = s.lanPort + 1
		s.httpsSrv.Addr = fmt.Sprintf(":%d", s.lanPort)
		ln, err = net.Listen("tcp", s.httpsSrv.Addr)
		if err != nil {
			return fmt.Errorf("unable to start server on port %d: %w", s.lanPort, err)
		}
	}
	tlsLn := tls.NewListener(ln, tlsCfg)
	go func() {
		if err := s.httpsSrv.Serve(tlsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Error("LAN server stopped unexpectedly", "error", err)
		}
	}()

	// Loopback-only HTTP server for the desktop management UI (no cert warnings).
	lmux := http.NewServeMux()
	s.registerLocalRoutes(lmux)
	s.localSrv = &http.Server{
		Addr:              fmt.Sprintf("127.0.0.1:%d", s.localPort),
		Handler:           lmux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	lln, err := net.Listen("tcp", s.localSrv.Addr)
	if err != nil {
		return fmt.Errorf("unable to start local UI on port %d: %w", s.localPort, err)
	}
	go func() {
		if err := s.localSrv.Serve(lln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Error("local UI stopped unexpectedly", "error", err)
		}
	}()

	s.logger.Info("server started", "interface", s.iface.Name, "ip", s.lanIP.String(),
		"port", s.lanPort, "phone_url", s.PhoneURL())
	s.logger.Info("if Windows Firewall asks, allow private/LAN network access")
	return nil
}

func (s *Server) PhoneURL() string {
	if s.domain != "" {
		return fmt.Sprintf("https://%s:%d/?token=%s", s.domain, s.lanPort, s.token)
	}
	return fmt.Sprintf("https://%s:%d/?token=%s", s.lanIP.String(), s.lanPort, s.token)
}

// cameraToken returns the unique persistent token for a camera index.
func (s *Server) cameraToken(index int) string {
	return s.tokens.get(index)
}

// tokenIndex maps a camera token back to its camera index.
func (s *Server) tokenIndex(token string) (int, bool) {
	return s.tokens.indexFor(token)
}

// PhoneURLFor is the phone URL bound to one specific camera: it carries that
// camera's own token, so it always reconnects as the same CAM.
func (s *Server) PhoneURLFor(index int) string {
	if s.domain != "" {
		return fmt.Sprintf("https://%s:%d/?token=%s", s.domain, s.lanPort, s.cameraToken(index))
	}
	return fmt.Sprintf("https://%s:%d/?token=%s", s.lanIP.String(), s.lanPort, s.cameraToken(index))
}

// ObsURL points at the loopback HTTP server. Chromium (which OBS Browser
// Source embeds) treats http://127.0.0.1 as a secure context, so WebRTC works
// there with no certificate involved — no SSL errors possible in OBS.
func (s *Server) ObsURL(index int) string {
	return fmt.Sprintf("http://127.0.0.1:%d/obs?token=%s&camera=%d", s.localPort, s.cameraToken(index), index)
}

// ViewURL is the shareable viewer link for a camera. Unlike ObsURL it points
// at the LAN HTTPS server, so ANY device on the network (phone, laptop, second
// PC) can open it in a browser or in OBS Browser Source and watch the live
// stream. The self-signed certificate warning appears once per device.
func (s *Server) ViewURL(index int) string {
	if s.domain != "" {
		return fmt.Sprintf("https://%s:%d/obs?token=%s&camera=%d", s.domain, s.lanPort, s.cameraToken(index), index)
	}
	return fmt.Sprintf("https://%s:%d/obs?token=%s&camera=%d", s.lanIP.String(), s.lanPort, s.cameraToken(index), index)
}

func (s *Server) DesktopURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d/", s.localPort)
}

// urlStatic reports whether camera links are pinned per device (static mode)
// or reassigned on every connection (dynamic mode).
func (s *Server) urlStatic() bool {
	return s.cfg.URLMode != "dynamic"
}

func (s *Server) Stopped() <-chan struct{} { return s.stopped }

func (s *Server) openExternalBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "linux":
		cmd = exec.Command("xdg-open", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		return
	}
	if err := cmd.Start(); err != nil {
		s.logger.Warn("could not open browser", "error", err)
	}
}

func (s *Server) requestShutdown() {
	s.stopOnce.Do(func() {
		s.logger.Info("shutdown requested")
		close(s.stopped)
	})
}

func (s *Server) Shutdown() {
	s.logger.Info("shutting down")
	s.bridge.Shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if s.httpsSrv != nil {
		_ = s.httpsSrv.Shutdown(ctx)
	}
	if s.localSrv != nil {
		_ = s.localSrv.Shutdown(ctx)
	}
	_ = s.cfg.Save()
	s.devices.save()
	s.logger.Info("shutdown complete")
}
