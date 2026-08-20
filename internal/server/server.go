package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base32"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/crypto/ssh"

	"github.com/lan-camera-bridge/internal/cert"
	"github.com/lan-camera-bridge/internal/config"
	"github.com/lan-camera-bridge/internal/network"
	"github.com/lan-camera-bridge/internal/relay"
	"github.com/lan-camera-bridge/internal/remote"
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
	mux      *http.ServeMux

	// running/startMu guard the stop/start toggle. The loopback management
	// server (localSrv) is started once and stays alive so the desktop window
	// survives Stop Server; only the LAN HTTPS server and remote tunnel are
	// toggled.
	running bool
	startMu sync.Mutex

	// Remote streaming state (chisel or frp engine).
	relayMgr        *relay.Manager
	remoteMgr       *remote.Manager
	mediaListener   net.Listener
	mediaCandidate  string
	remoteRelayOn   bool
	watchStop       chan struct{}
	remoteMu        sync.RWMutex
	remoteOn        bool
	publicURL       string
	remoteHost      string
	remoteHTTPPort  int
	remoteMediaPort int
	publicIPCache   string

	// Open-tunnel engine state (srv.us). tunnelCancel/tunnelConn are guarded
	// by startMu; the tunnel* fields below are guarded by remoteMu.
	tunnelCancel context.CancelFunc
	tunnelConn   *ssh.Client
	tunnelState  string
	tunnelErr    string
	tunnelURL    string

	// certMu guards certHolder, the live self-signed TLS certificate. It is
	// regenerated when the LAN interface changes so new connections pick up the
	// new IP immediately.
	certMu     sync.RWMutex
	certHolder *tls.Certificate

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
	s.remoteMgr = remote.NewManager(logger)
	s.relayMgr = relay.NewManager(logger)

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

	// A stable, auto-generated remote identity: the public URL is derived from
	// it and never changes across restarts.
	if cfg.RemoteID == "" {
		cfg.RemoteID = remote.NewID()
	}
	// A shared secret for the relay, generated once and auto-filled into the
	// settings UI.
	if cfg.RemoteAuth == "" {
		cfg.RemoteAuth = remote.NewToken()
	}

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
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if s.running {
		return nil
	}

	// Re-apply the configured interface so a Settings change (or a fresh
	// connection) takes effect on this Start without a full app restart.
	s.reloadInterface()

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
		if err := s.refreshCert(); err != nil {
			s.logger.Warn("certificate setup warning", "error", err)
		}
		tlsCfg.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			c := s.currentCert()
			if c == nil {
				return nil, errors.New("no certificate available")
			}
			return c, nil
		}
	}

	// HTTPS server bound to all interfaces so the phone can reach it.
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	s.mux = mux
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

	// Loopback-only HTTP server for the desktop management UI (no cert
	// warnings). Started once and kept alive across Stop/Start toggles so the
	// desktop window never goes blank.
	if s.localSrv == nil {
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
	}

	s.running = true
	s.logger.Info("server started", "interface", s.iface.Name, "ip", s.lanIP.String(),
		"port", s.lanPort, "phone_url", s.PhoneURL())
	s.logger.Info("if Windows Firewall asks, allow private/LAN network access")

	if s.cfg.RemoteEnabled {
		if err := s.startRemoteLocked(); err != nil {
			s.logger.Warn("remote streaming unavailable", "error", err.Error())
		}
	}
	return nil
}

// startRemoteLocked connects the app to the relay and rewrites the shareable
// URLs to the internet. The bundled relay server (chisel or frp, whichever
// engine is selected) is started automatically in-process, so checking the
// "Stream remotely" toggle needs no manual setup. Best-effort: if the tunnel
// cannot come up the LAN-only server keeps running, and a background watcher
// brings the remote URL online automatically.
func (s *Server) startRemoteLocked() error {
	if s.cfg.RemoteEngine == "opentunnel" {
		return s.startOpenTunnelLocked()
	}
	s.startBundledRelay()
	cfg := s.cfg
	httpPort, mediaPort := remote.Ports(cfg.RemoteID)
	host := strings.TrimSpace(cfg.RemoteHost)
	if host == "" {
		// Use the machine's public IP so the remote URL is genuinely
		// internet-reachable (and visibly different from the LAN URL); fall
		// back to the LAN IP when it cannot be detected.
		host = s.publicIP()
	}
	if host == "" {
		host = s.lanIP.String()
	}

	// The in-process client dials the bundled relay via loopback; the
	// auto-filled remote_server is only a fallback for an external relay.
	relayAddr := s.relayMgr.Addr()
	if relayAddr == "" {
		relayAddr = strings.TrimSpace(cfg.RemoteServer)
	}
	if relayAddr == "" {
		return errors.New("relay server address is empty")
	}

	// Local loopback port that the relay forwards the public media port to;
	// the WebRTC TCP mux accepts relayed ICE/DTLS connections here.
	mediaLocal := network.FindAvailablePort(s.lanPort + 20)
	mln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", mediaLocal))
	if err != nil {
		return fmt.Errorf("media relay port %d unavailable: %w", mediaLocal, err)
	}
	s.mediaListener = mln
	s.mediaCandidate = fmt.Sprintf("candidate:1 1 tcp 2128606719 %s %d typ host tcptype active", host, mediaPort)
	s.remoteMu.Lock()
	s.remoteHost = host
	s.remoteHTTPPort = httpPort
	s.remoteMediaPort = mediaPort
	s.remoteOn = false
	s.remoteMu.Unlock()

	// Watch for the relay coming online (e.g. it was down at boot or the home
	// network dropped) so remote streaming turns on and off automatically.
	s.startRemoteWatch()

	if err := s.remoteMgr.Start(context.Background(), remote.Config{
		Engine:     cfg.RemoteEngine,
		Server:     relayAddr,
		Auth:       cfg.RemoteAuth,
		Host:       host,
		HTTPPort:   httpPort,
		MediaPort:  mediaPort,
		HTTPLocal:  s.lanPort,
		MediaLocal: mediaLocal,
	}); err != nil {
		return err
	}

	// The engine probe just verified the HTTP port; mark it online now.
	s.remoteMu.Lock()
	s.remoteOn = true
	s.publicURL = fmt.Sprintf("https://%s:%d", host, httpPort)
	s.remoteMu.Unlock()
	s.logger.Info("remote streaming enabled", "url", s.publicURL, "server", cfg.RemoteServer, "engine", cfg.RemoteEngine)

	// Advertise a TCP candidate pointing at the public relay and enable the
	// bridge's TCP mux once the media port is reachable end-to-end.
	if remote.WaitReachable(fmt.Sprintf("%s:%d", host, mediaPort), 6*time.Second) {
		if err := s.bridge.EnableRemoteTCP(mln, s.mediaCandidate); err != nil {
			s.logger.Warn("remote TCP relay failed", "error", err.Error())
		} else {
			s.remoteMu.Lock()
			s.remoteRelayOn = true
			s.remoteMu.Unlock()
		}
	} else {
		s.logger.Warn("remote media port not reachable yet; the relay will be enabled automatically once it is", "port", mediaPort)
	}
	return nil
}

// openTunnelHost is the default tunnel service address (srv.us) used by the
// "opentunnel" engine. It needs no account, token or port-forwarding: the
// client key is generated automatically, and srv.us terminates TLS at its
// edge and forwards plain HTTP into this app.
const openTunnelHost = "srv.us:22"

// openTunnelBindPort is the stable bind port requested from the tunnel
// service. It is part of the public-URL derivation, so it must never change
// once a key is in use.
const openTunnelBindPort = 8765

// startOpenTunnelLocked exposes the app through the open-source srv.us tunnel
// service: it opens an SSH reverse tunnel and gets a public HTTPS domain
// (https://<id>.srv.us) that is reachable from anywhere. There is no local
// relay and no port-forwarding involved; srv.us terminates TLS at its edge and
// forwards traffic into this app, so the app mux is served directly over the
// tunnel as plain HTTP. The URL is derived from the auto-generated client key,
// so it never changes across restarts. WebRTC media has no TCP tunnel here
// and falls back to peer-to-peer. Callers must hold startMu.
func (s *Server) startOpenTunnelLocked() error {
	if s.mux == nil {
		s.setTunnel("error", "server is not running")
		return errors.New("open tunnel needs the server running first")
	}
	if _, err := s.ensureTunnelKey(); err != nil {
		s.setTunnel("error", err.Error())
		return fmt.Errorf("open tunnel key: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.tunnelCancel = cancel
	s.setTunnel("starting", "")

	// The SSH session blocks while dialing/forwarding (it also retries with
	// backoff), so it must not run on the startMu critical path — otherwise a
	// stop/engine-switch would hang behind it.
	go s.openTunnelConnect(ctx)

	// If the tunnel takes too long (no internet, service down), surface a hint
	// while the reconnect loop keeps retrying in the background.
	go func() {
		time.Sleep(60 * time.Second)
		s.remoteMu.RLock()
		still := s.tunnelState == "starting"
		s.remoteMu.RUnlock()
		if still {
			s.remoteMu.Lock()
			s.tunnelErr = "still connecting to the tunnel service — check your internet connection"
			s.remoteMu.Unlock()
		}
	}()
	return nil
}

// openTunnelConnect runs the SSH reverse tunnel to srv.us in the background,
// reconnecting with backoff until ctx is canceled (teardown).
func (s *Server) openTunnelConnect(ctx context.Context) {
	backoff := 2 * time.Second
	for {
		err := s.openTunnelOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		s.logger.Warn("open tunnel disconnected", "error", err.Error())
		s.setTunnel("error", err.Error())
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// openTunnelOnce establishes one tunnel session: dials the service, requests
// the reverse forward, serves the app mux over forwarded connections and
// announces the public URL. It returns when the session ends or ctx is
// canceled.
func (s *Server) openTunnelOnce(ctx context.Context) error {
	signer, err := s.ensureTunnelKey()
	if err != nil {
		return err
	}
	host := strings.TrimSpace(s.cfg.RemoteTunnelHost)
	if host == "" {
		host = openTunnelHost
	}
	cfg := &ssh.ClientConfig{
		User:            "nomatch",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         15 * time.Second,
	}
	conn, err := ssh.Dial("tcp", host, cfg)
	if err != nil {
		return err
	}
	s.remoteMu.Lock()
	s.tunnelConn = conn
	s.remoteMu.Unlock()
	defer func() {
		_ = conn.Close()
		s.remoteMu.Lock()
		if s.tunnelConn == conn {
			s.tunnelConn = nil
		}
		s.remoteMu.Unlock()
	}()

	// Accept forwarded connections and serve the app mux over them as plain
	// HTTP (srv.us terminates TLS at its edge). The accept loop also doubles as
	// the connection-liveness signal: it only ends when the underlying SSH
	// connection dies, which is what lets the reconnect loop fire when srv.us
	// drops the session (sess.Wait can't be used here — the session never
	// starts a command, so it returns "session not started" immediately).
	connDone := make(chan struct{})
	tunnelLn := newTunnelListener(ctx)
	defer tunnelLn.Close()
	go func() {
		if err := http.Serve(tunnelLn, s.mux); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Warn("open tunnel http serve stopped", "error", err.Error())
		}
	}()
	go func() {
		defer close(connDone)
		for nc := range conn.HandleChannelOpen("forwarded-tcpip") {
			ch, reqs, err := nc.Accept()
			if err != nil {
				continue
			}
			go func() {
				for r := range reqs {
					if r.WantReply {
						_ = r.Reply(false, nil)
					}
				}
			}()
			tunnelLn.serve(newChannelConn(ch))
		}
	}()

	// Open a session and request the reverse forward. The service writes the
	// assigned public URL to the session output; the same URL is derived from
	// the client key below, so both paths are cross-checked.
	sess, err := conn.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	out, _ := sess.StdoutPipe()
	go func() {
		buf := make([]byte, 4096)
		acc := ""
		for {
			n, rerr := out.Read(buf)
			if n > 0 {
				acc += string(buf[:n])
				if u := parseTunnelURL(acc); u != "" {
					s.setTunnelReady(u)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	payload := struct {
		Addr string
		Port uint32
	}{"localhost", openTunnelBindPort}
	ok, _, err := conn.SendRequest("tcpip-forward", true, ssh.Marshal(payload))
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("tunnel service refused the remote forward")
	}

	// Derive the expected URL from the key (stable across reconnects) and
	// announce it immediately; the service's own message confirms it.
	if u := s.tunnelURLFromKey(signer); u != "" {
		s.setTunnelReady(u)
	}

	// Block until teardown or the SSH connection dying (connDone closes when
	// the forwarded-channel accept loop ends). Without this a dropped srv.us
	// session would leave this function blocked on ctx.Done() forever and the
	// reconnect loop would never fire, taking every tunneled phone/viewer
	// connection down with it.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-connDone:
		return io.EOF
	}
}

// ensureTunnelKey returns the tunnel client key, creating and persisting one
// the first time (no account or manual setup involved).
func (s *Server) ensureTunnelKey() (ssh.Signer, error) {
	if s.cfg.RemoteTunnelKey != "" {
		return ssh.ParsePrivateKey([]byte(s.cfg.RemoteTunnelKey))
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	s.cfg.RemoteTunnelKey = string(pemBytes)
	if err := s.cfg.Save(); err != nil {
		return nil, err
	}
	return ssh.ParsePrivateKey(pemBytes)
}

// tunnelURLFromKey computes the public URL the srv.us service assigns for the
// given client key and bind port (their backend derives it deterministically
// as base32(sha256(pubkey || 0 || port))[:16]). It returns "" if the service
// ever changes that scheme, in which case the session-output parse is the
// fallback.
func (s *Server) tunnelURLFromKey(signer ssh.Signer) string {
	pub := signer.PublicKey()
	if pub == nil {
		return ""
	}
	h := sha256.New()
	h.Write(pub.Marshal())
	h.Write([]byte{0})
	h.Write([]byte(strconv.Itoa(openTunnelBindPort)))
	id := base32Lower.EncodeToString(h.Sum(nil)[:16])
	if id == "" {
		return ""
	}
	return "https://" + id + ".srv.us"
}

var base32Lower = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// parseTunnelURL extracts the public https URL from the tunnel service's
// session output line like "8765: https://<id>.srv.us/".
func parseTunnelURL(output string) string {
	m := openTunnelURLRe.FindStringSubmatch(output)
	if len(m) > 1 {
		return strings.TrimRight(m[1], "/")
	}
	return ""
}

var openTunnelURLRe = regexp.MustCompile(`https://[a-z0-9]{26}\.srv\.us/?`)

// setTunnelReady flips remote streaming on once the public URL is known.
func (s *Server) setTunnelReady(url string) {
	s.remoteMu.Lock()
	s.remoteOn = true
	s.publicURL = url
	s.remoteHost = strings.TrimPrefix(strings.TrimPrefix(url, "https://"), "http://")
	s.tunnelState = "ready"
	s.tunnelErr = ""
	s.tunnelURL = url
	s.remoteMu.Unlock()
	s.logger.Info("remote streaming enabled via open tunnel", "url", url)
}

// setTunnel records the open-tunnel engine state exposed to the desktop UI.
func (s *Server) setTunnel(state, errStr string, urls ...string) {
	s.remoteMu.Lock()
	s.tunnelState = state
	s.tunnelErr = errStr
	if len(urls) > 0 && urls[0] != "" {
		s.tunnelURL = urls[0]
	}
	s.remoteMu.Unlock()
}

// teardownOpenTunnel disconnects the open tunnel session. Callers must hold
// startMu.
func (s *Server) teardownOpenTunnel() {
	if s.tunnelCancel != nil {
		s.tunnelCancel()
		s.tunnelCancel = nil
	}
	s.remoteMu.Lock()
	if s.tunnelConn != nil {
		_ = s.tunnelConn.Close()
		s.tunnelConn = nil
	}
	s.remoteMu.Unlock()
}

// tunnelListener adapts forwarded-tcpip channels into a net.Listener so the
// app mux can be served directly over the tunnel as plain HTTP.
type tunnelListener struct {
	ctx     context.Context
	conns   chan net.Conn
	closeMu sync.Once
	closed  chan struct{}
}

func newTunnelListener(ctx context.Context) *tunnelListener {
	return &tunnelListener{
		ctx:    ctx,
		conns:  make(chan net.Conn),
		closed: make(chan struct{}),
	}
}

func (l *tunnelListener) serve(c net.Conn) {
	select {
	case l.conns <- c:
	case <-l.closed:
		_ = c.Close()
	case <-l.ctx.Done():
		_ = c.Close()
	}
}

func (l *tunnelListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, io.EOF
	case <-l.ctx.Done():
		return nil, io.EOF
	}
}

func (l *tunnelListener) Close() error {
	l.closeMu.Do(func() { close(l.closed) })
	return nil
}

func (l *tunnelListener) Addr() net.Addr { return tunnelAddr{} }

type tunnelAddr struct{}

func (tunnelAddr) Network() string { return "tcp" }
func (tunnelAddr) String() string  { return "tunnel" }

// channelConn adapts an ssh.Channel into a net.Conn with working deadlines.
// An SSH channel has no deadline support, so channel data is pumped through
// one end of a net.Pipe (whose other end backs the net.Conn methods). This
// matters in practice: http.Server's hijack path interrupts an in-flight
// background read with SetReadDeadline, and without it a WebSocket upgrade
// over the tunnel would hang until the peer closes the connection.
type channelConn struct {
	local net.Conn
	ch    ssh.Channel
}

func newChannelConn(ch ssh.Channel) *channelConn {
	local, remote := net.Pipe()
	cc := &channelConn{local: local, ch: ch}
	go func() {
		_, _ = io.Copy(remote, ch)
		_ = remote.Close()
	}()
	return cc
}

func (c *channelConn) Read(p []byte) (int, error)         { return c.local.Read(p) }
func (c *channelConn) Write(p []byte) (int, error)        { return c.ch.Write(p) }
func (c *channelConn) Close() error                       { _ = c.ch.Close(); return c.local.Close() }
func (c *channelConn) CloseWrite() error                  { return c.ch.CloseWrite() }
func (c *channelConn) LocalAddr() net.Addr                { return c.local.LocalAddr() }
func (c *channelConn) RemoteAddr() net.Addr               { return c.local.RemoteAddr() }
func (c *channelConn) SetDeadline(t time.Time) error      { return c.local.SetDeadline(t) }
func (c *channelConn) SetReadDeadline(t time.Time) error  { return c.local.SetReadDeadline(t) }
func (c *channelConn) SetWriteDeadline(t time.Time) error { return c.local.SetWriteDeadline(t) }

// publicIP returns the machine's public address, cached after the first
// successful detection (it changes rarely).
func (s *Server) publicIP() string {
	if s.publicIPCache != "" {
		return s.publicIPCache
	}
	s.publicIPCache = remote.PublicIP(2 * time.Second)
	return s.publicIPCache
}

// reloadInterface re-applies the configured preferred interface so a Settings
// change takes effect immediately: the advertised LAN IP and the self-signed
// certificate are regenerated for the new interface. No-op when the preferred
// interface is unchanged or no longer present.
func (s *Server) reloadInterface() {
	if s.cfg.PreferredIface == "" {
		return
	}
	ifaces, err := network.ListInterfaces()
	if err != nil {
		return
	}
	found, ok := network.FindInterfaceByName(s.cfg.PreferredIface, ifaces)
	if !ok || found.IP == nil {
		s.logger.Warn("preferred interface not found, keeping current", "iface", s.cfg.PreferredIface)
		return
	}
	if found.IP.Equal(s.lanIP) {
		return
	}
	s.iface = found
	s.lanIP = found.IP
	s.logger.Info("LAN interface updated", "interface", found.Name, "ip", found.IP.String())
	if err := s.refreshCert(); err != nil {
		s.logger.Warn("certificate refresh failed", "error", err)
	}
}

// refreshCert (re)generates the self-signed certificate for the current LAN IP
// and stores it for the TLS listener.
func (s *Server) refreshCert() error {
	certPEM, keyPEM, err := cert.Ensure(s.appDir, []net.IP{s.lanIP})
	if err != nil {
		return err
	}
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return err
	}
	s.certMu.Lock()
	s.certHolder = &tlsCert
	s.certMu.Unlock()
	return nil
}

// currentCert returns the cached TLS certificate (refreshed on interface
// change), or nil before the first refresh.
func (s *Server) currentCert() *tls.Certificate {
	s.certMu.RLock()
	defer s.certMu.RUnlock()
	return s.certHolder
}

// lanIPs returns the IPv4 addresses of every usable LAN interface, so the UI
// can show which address the phone should actually connect to.
func (s *Server) lanIPs() []string {
	ifaces, err := network.ListInterfaces()
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(ifaces))
	for _, ifc := range ifaces {
		if ifc.IP != nil {
			out = append(out, ifc.IP.String())
		}
	}
	return out
}

// startBundledRelay starts (or restarts) the in-process relay server for the
// configured engine. Switching the engine stops the old one and starts the
// new one automatically.
func (s *Server) startBundledRelay() {
	if s.relayMgr.Engine() == s.cfg.RemoteEngine && s.relayMgr.State() == relay.StateReady {
		return
	}
	port := s.ensureRelayPort()
	s.relayMgr.Start(s.cfg.RemoteEngine, s.cfg.RemoteAuth, port)
}

// ensureRelayPort picks a stable relay port (per-engine default, or the
// persisted value) and persists it once chosen.
func (s *Server) ensureRelayPort() int {
	cfg := s.cfg
	def := relay.DefaultChiselPort
	if cfg.RemoteEngine == "frp" {
		def = relay.DefaultFrpPort
	}
	p := cfg.RemoteRelayPort
	if p <= 0 {
		p = def
	}
	avail := network.FindAvailablePort(p)
	if avail != cfg.RemoteRelayPort {
		cfg.RemoteRelayPort = avail
		_ = cfg.Save()
	}
	return avail
}

// startRemoteWatch polls the relay and toggles remote streaming + the TCP
// relay on and off as connectivity changes (auto-reconnect without state
// loss: URLs and ports never change).
func (s *Server) startRemoteWatch() {
	s.stopRemoteWatch()
	s.watchStop = make(chan struct{})
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.remoteTick()
			case <-s.watchStop:
				return
			}
		}
	}()
}

func (s *Server) stopRemoteWatch() {
	if s.watchStop != nil {
		close(s.watchStop)
		s.watchStop = nil
	}
}

func (s *Server) remoteTick() {
	s.remoteMu.RLock()
	host := s.remoteHost
	httpPort := s.remoteHTTPPort
	mediaPort := s.remoteMediaPort
	cand := s.mediaCandidate
	ln := s.mediaListener
	relayOn := s.remoteRelayOn
	on := s.remoteOn
	s.remoteMu.RUnlock()

	if host == "" || ln == nil || !s.remoteMgr.Started() {
		return
	}
	// The relay is in-process, so the public reverse ports are always
	// reachable via loopback regardless of router hairpin NAT.
	httpAddr := fmt.Sprintf("127.0.0.1:%d", httpPort)
	if !remote.Reachable(httpAddr, 2*time.Second) {
		return
	}
	if !on {
		s.remoteMu.Lock()
		s.remoteOn = true
		s.publicURL = fmt.Sprintf("https://%s:%d", host, httpPort)
		s.remoteMu.Unlock()
		s.logger.Info("remote streaming connected", "url", s.publicURL)
	}
	if !relayOn && remote.Reachable(fmt.Sprintf("127.0.0.1:%d", mediaPort), 2*time.Second) {
		if err := s.bridge.EnableRemoteTCP(ln, cand); err != nil {
			s.logger.Warn("remote TCP relay failed", "error", err.Error())
		} else {
			s.remoteMu.Lock()
			s.remoteRelayOn = true
			s.remoteMu.Unlock()
			s.logger.Info("remote TCP relay enabled")
		}
	}
}

// remoteBase returns the public internet base URL while the remote tunnel is
// online, or "" when streaming is LAN-only.
func (s *Server) remoteBase() string {
	s.remoteMu.RLock()
	defer s.remoteMu.RUnlock()
	if s.remoteOn {
		return s.publicURL
	}
	return ""
}

func (s *Server) PhoneURL() string {
	if base := s.remoteBase(); base != "" {
		return base + "/?token=" + s.token
	}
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
	if base := s.remoteBase(); base != "" {
		return fmt.Sprintf("%s/?token=%s", base, s.cameraToken(index))
	}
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
	if base := s.remoteBase(); base != "" {
		return fmt.Sprintf("%s/obs?token=%s&camera=%d", base, s.cameraToken(index), index)
	}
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

// Stop stops the LAN HTTPS server and any remote tunnel but keeps the desktop
// management UI (and the app itself) running so it can be started again with
// Start. Used by the Stop Server / Start Server toggle.
func (s *Server) Stop() {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if !s.running {
		return
	}
	s.logger.Info("stopping server")
	s.stopRemoteLocked()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if s.httpsSrv != nil {
		_ = s.httpsSrv.Shutdown(ctx)
	}
	s.running = false
	s.logger.Info("server stopped")
}

// stopRemoteLocked tears down the remote tunnel, the WebRTC TCP relay and the
// bundled relay server. Callers must hold startMu.
func (s *Server) stopRemoteLocked() {
	s.stopRemoteWatch()
	s.teardownOpenTunnel()
	s.remoteMgr.Stop()
	s.relayMgr.Stop()
	if s.mediaListener != nil {
		_ = s.mediaListener.Close()
		s.mediaListener = nil
	}
	s.bridge.DisableRemoteTCP()
	s.remoteMu.Lock()
	s.remoteOn = false
	s.publicURL = ""
	s.remoteHost = ""
	s.remoteHTTPPort = 0
	s.remoteMediaPort = 0
	s.mediaCandidate = ""
	s.remoteRelayOn = false
	s.tunnelState = "stopped"
	s.tunnelErr = ""
	s.tunnelURL = ""
	s.remoteMu.Unlock()
}

// applyRemoteConfig reconfigures remote streaming after a settings change.
// Enabling/disabling it, switching the relay engine or changing the shared
// secret take effect immediately on the running server (no restart needed).
func (s *Server) applyRemoteConfig() {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if !s.cfg.RemoteEnabled {
		s.stopRemoteLocked()
		return
	}
	if s.running {
		s.stopRemoteLocked()
		if err := s.startRemoteLocked(); err != nil {
			s.logger.Warn("remote streaming unavailable", "error", err.Error())
		}
	}
}

func (s *Server) Shutdown() {
	s.logger.Info("shutting down")
	s.Stop()
	s.bridge.Shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if s.localSrv != nil {
		_ = s.localSrv.Shutdown(ctx)
	}
	_ = s.cfg.Save()
	s.devices.save()
	s.logger.Info("shutdown complete")
}
