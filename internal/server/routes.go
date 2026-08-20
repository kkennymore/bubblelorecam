package server

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"github.com/skip2/go-qrcode"

	"github.com/lan-camera-bridge/internal/config"
	"github.com/lan-camera-bridge/internal/network"
	"github.com/lan-camera-bridge/internal/remote"
	"github.com/lan-camera-bridge/internal/webrtc"
	webassets "github.com/lan-camera-bridge/web"
)

// CameraView augments a live camera with its own unique phone/OBS URLs.
type CameraView struct {
	webrtc.CameraStatus
	PhoneURL string `json:"phone_url"`
	ObsURL   string `json:"obs_url"`
	ViewURL  string `json:"view_url"`
}

type Status struct {
	Running     bool         `json:"running"`
	Remote      bool         `json:"remote"`
	RemoteURL   string       `json:"remote_url"`
	RemoteHost  string       `json:"remote_host"`
	RelayEngine string       `json:"relay_engine"`
	RelayState  string       `json:"relay_state"`
	RelayAddr   string       `json:"relay_addr"`
	RelayErr    string       `json:"relay_error,omitempty"`
	TunnelState string       `json:"tunnel_state"`
	TunnelURL   string       `json:"tunnel_url"`
	TunnelErr   string       `json:"tunnel_error,omitempty"`
	Interface   string       `json:"interface"`
	IP          string       `json:"ip"`
	LanIPs      []string     `json:"lan_ips"`
	Port        int          `json:"port"`
	LocalPort   int          `json:"local_port"`
	PhoneURL    string       `json:"phone_url"`
	ObsURL      string       `json:"obs_url"`
	Token       string       `json:"token"`
	Cameras     []CameraView `json:"cameras"`
}

func (s *Server) checkToken(r *http.Request) bool {
	want := s.token
	got := r.URL.Query().Get("token")
	if len(got) == len(want) && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1 {
		return true
	}
	// Per-camera tokens are valid too, so each CAM's own link works.
	_, isCamera := s.tokens.indexFor(got)
	return isCamera
}

func (s *Server) requireToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.checkToken(r) {
			http.Error(w, "camera session token missing or invalid", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func serveFileFS(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := webassets.FS.ReadFile(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType(path))
		_, _ = w.Write(data)
	}
}

func (s *Server) status() Status {
	cams := s.bridge.Cameras()
	views := make([]CameraView, 0, len(cams))
	for _, c := range cams {
		views = append(views, CameraView{
			CameraStatus: c,
			PhoneURL:     s.PhoneURLFor(c.Index),
			ObsURL:       s.ObsURL(c.Index),
			ViewURL:      s.ViewURL(c.Index),
		})
	}
	return Status{
		Running:     s.running,
		Remote:      s.remoteOn,
		RemoteURL:   s.remoteBase(),
		RemoteHost:  s.remoteHostName(),
		RelayEngine: s.cfg.RemoteEngine,
		RelayState:  s.relayMgr.State(),
		RelayAddr:   s.relayMgr.Addr(),
		RelayErr:    s.relayMgr.Err(),
		TunnelState: s.tunnelStateView(),
		TunnelURL:   s.tunnelURLView(),
		TunnelErr:   s.tunnelErrView(),
		Interface:   s.iface.Name,
		IP:          s.lanIP.String(),
		LanIPs:      s.lanIPs(),
		Port:        s.lanPort,
		LocalPort:   s.localPort,
		PhoneURL:    s.PhoneURL(),
		ObsURL:      s.ObsURL(1),
		Token:       s.token,
		Cameras:     views,
	}
}

// remoteHostName returns the host currently used in the remote URL.
func (s *Server) remoteHostName() string {
	s.remoteMu.RLock()
	defer s.remoteMu.RUnlock()
	return s.remoteHost
}

// tunnelStateView returns the open-tunnel engine state, falling back to
// "stopped".
func (s *Server) tunnelStateView() string {
	s.remoteMu.RLock()
	defer s.remoteMu.RUnlock()
	return s.tunnelState
}

func (s *Server) tunnelURLView() string {
	s.remoteMu.RLock()
	defer s.remoteMu.RUnlock()
	return s.tunnelURL
}

func (s *Server) tunnelErrView() string {
	s.remoteMu.RLock()
	defer s.remoteMu.RUnlock()
	return s.tunnelErr
}

func (s *Server) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/", s.requireToken(s.rootHandler))
	mux.HandleFunc("/camera", s.requireToken(serveFileFS("camera.html")))
	mux.HandleFunc("/obs", s.requireToken(serveFileFS("obs.html")))
	mux.HandleFunc("/ws/camera", s.requireToken(s.handleCameraWS))
	mux.HandleFunc("/ws/obs", s.requireToken(s.handleObsWS))
	mux.HandleFunc("/qr", s.requireToken(s.handleQR))
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServerFS(webassets.FS)))
}

func (s *Server) rootHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	serveFileFS("camera.html")(w, r)
}

func (s *Server) handleQR(w http.ResponseWriter, r *http.Request) {
	qrURL := s.PhoneURL()
	if device := r.URL.Query().Get("device"); device != "" {
		// A known device's QR points at its own camera link (unique token),
		// so scanning it reconnects the phone to the same CAM.
		if idx := s.devices.indexFor(device); idx > 0 {
			qrURL = s.PhoneURLFor(idx)
		}
		qrURL += "&device=" + url.QueryEscape(device)
	}
	png, err := qrcode.Encode(qrURL, qrcode.Medium, 320)
	if err != nil {
		http.Error(w, "qr generation failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(png)
}

func (s *Server) registerLocalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/", serveFileFS("desktop.html"))
	mux.HandleFunc("/help", serveFileFS("help.html"))
	mux.HandleFunc("/obs", s.requireToken(serveFileFS("obs.html")))
	mux.HandleFunc("/ws/obs", s.requireToken(s.handleObsWS))
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/interfaces", s.handleInterfaces)
	mux.HandleFunc("/api/devices", s.handleDevices)
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/stop", s.handleStop)
	mux.HandleFunc("/api/start", s.handleStart)
	mux.HandleFunc("/api/open", s.handleOpen)
	mux.HandleFunc("/qr", s.handleQR)
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServerFS(webassets.FS)))
}

// handleDevices lists recently-seen phones (with online status) and lets the
// user forget one from the history.
func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, "id parameter required", http.StatusBadRequest)
			return
		}
		// Free the camera's unique token so its old links expire.
		if idx := s.devices.indexFor(id); idx > 0 {
			s.tokens.rotate(idx)
		}
		s.devices.remove(id)
		writeJSON(w, map[string]any{"ok": true})
		return
	case http.MethodGet:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	active := make(map[int]bool)
	for _, c := range s.bridge.Cameras() {
		active[c.Index] = true
	}
	type deviceView struct {
		DeviceEntry
		Online   bool   `json:"online"`
		PhoneURL string `json:"phone_url"`
		ObsURL   string `json:"obs_url"`
	}
	out := make([]deviceView, 0)
	for _, d := range s.devices.list() {
		v := deviceView{DeviceEntry: *d, Online: active[d.Index]}
		if s.urlStatic() && d.Index > 0 {
			v.PhoneURL = s.PhoneURLFor(d.Index)
			v.ObsURL = s.ObsURL(d.Index)
		} else {
			// Dynamic mode: no stable link, don't show a stale index.
			v.Index = 0
		}
		out = append(out, v)
	}
	writeJSON(w, map[string]any{"devices": out})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.status())
}

func (s *Server) handleInterfaces(w http.ResponseWriter, r *http.Request) {
	ifaces, err := network.ListInterfaces()
	if err != nil {
		writeJSON(w, map[string]any{"interfaces": []network.InterfaceInfo{}})
		return
	}
	writeJSON(w, map[string]any{"interfaces": ifaces})
}

// handleOpen opens one of the application's own URLs in the system browser
// (used by the embedded window so links leave the app).
func (s *Server) handleOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var target string
	switch r.URL.Query().Get("target") {
	case "phone":
		cam := 0
		if c := r.URL.Query().Get("camera"); c != "" {
			if v, err := strconv.Atoi(c); err == nil {
				cam = v
			}
		}
		if cam >= 1 {
			target = s.PhoneURLFor(cam)
		} else {
			target = s.PhoneURL()
		}
	case "obs":
		cam := 0
		if c := r.URL.Query().Get("camera"); c != "" {
			if v, err := strconv.Atoi(c); err == nil {
				cam = v
			}
		}
		if cam < 1 {
			cam = 1
		}
		target = s.ObsURL(cam)
	default:
		http.Error(w, "unknown target", http.StatusBadRequest)
		return
	}
	s.openExternalBrowser(target)
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfgView := struct {
			config.Config
			RemoteHTTPPort  int `json:"remote_http_port"`
			RemoteMediaPort int `json:"remote_media_port"`
		}{Config: *s.cfg}
		if s.cfg.RemoteID != "" {
			cfgView.RemoteHTTPPort, cfgView.RemoteMediaPort = remote.Ports(s.cfg.RemoteID)
		}
		writeJSON(w, cfgView)
	case http.MethodPost:
		var body config.Config
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if body.PreferredPort <= 0 {
			body.PreferredPort = 8765
		}
		if body.DefaultResolution == "" {
			body.DefaultResolution = "1280x720"
		}
		if body.DefaultFPS <= 0 {
			body.DefaultFPS = 30
		}
		if body.URLMode != "dynamic" {
			body.URLMode = "static"
		}
		if body.RemoteEngine != "frp" && body.RemoteEngine != "opentunnel" {
			body.RemoteEngine = "chisel"
		}
		// Auto-generated fields are kept across config saves (the UI does not
		// send them back): the tunnel identity, the shared secret, the chosen
		// relay port and the open-tunnel client key must stay stable.
		if body.RemoteID == "" {
			body.RemoteID = s.cfg.RemoteID
		}
		if body.RemoteAuth == "" {
			body.RemoteAuth = s.cfg.RemoteAuth
		}
		if body.RemoteRelayPort <= 0 {
			body.RemoteRelayPort = s.cfg.RemoteRelayPort
		}
		if body.RemoteTunnelKey == "" {
			body.RemoteTunnelKey = s.cfg.RemoteTunnelKey
		}
		if body.RemoteTunnelHost == "" {
			body.RemoteTunnelHost = s.cfg.RemoteTunnelHost
		}
		changed := remoteConfigChanged(s.cfg, &body)
		ifaceChanged := body.PreferredIface != "" && body.PreferredIface != s.cfg.PreferredIface
		s.cfg = &body
		if err := s.cfg.Save(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if ifaceChanged {
			// Re-detect the LAN IP + regenerate the cert for the chosen
			// interface so the phone URL is immediately reachable.
			s.reloadInterface()
		}
		if changed {
			// Apply remote changes live (start/stop bundled relay, switch
			// engine) without blocking this request.
			go s.applyRemoteConfig()
		}
		writeJSON(w, map[string]any{"ok": true})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// remoteConfigChanged reports whether the remote-streaming settings that take
// effect live (enable/disable, engine, relay address/host/secret/port)
// changed between two configs.
func remoteConfigChanged(a, b *config.Config) bool {
	return a.RemoteEnabled != b.RemoteEnabled ||
		a.RemoteEngine != b.RemoteEngine ||
		a.RemoteServer != b.RemoteServer ||
		a.RemoteHost != b.RemoteHost ||
		a.RemoteAuth != b.RemoteAuth ||
		a.RemoteRelayPort != b.RemoteRelayPort ||
		a.RemoteTunnelKey != b.RemoteTunnelKey ||
		a.RemoteTunnelHost != b.RemoteTunnelHost
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
	go s.Stop()
}

func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
	go s.Start()
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func contentType(path string) string {
	switch {
	case len(path) > 5 && path[len(path)-5:] == ".html":
		return "text/html; charset=utf-8"
	case len(path) > 4 && path[len(path)-4:] == ".css":
		return "text/css; charset=utf-8"
	case len(path) > 3 && path[len(path)-3:] == ".js":
		return "text/javascript; charset=utf-8"
	case len(path) > 4 && path[len(path)-4:] == ".png":
		return "image/png"
	default:
		return "application/octet-stream"
	}
}
