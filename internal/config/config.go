package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
)

type Config struct {
	PreferredPort     int    `json:"preferred_port"`
	PreferredIface    string `json:"preferred_interface"`
	DefaultResolution string `json:"default_resolution"`
	DefaultFPS        int    `json:"default_fps"`
	// URLMode controls camera links. "static" keeps a unique OBS URL per
	// device forever (until the device is forgotten); "dynamic" assigns a
	// fresh camera index on every connection.
	URLMode string `json:"url_mode"`
	// Domain enables a real Let's Encrypt certificate (auto-renewed) instead
	// of the self-signed one. Requires a public DNS record pointing at this
	// machine and inbound TCP 80 (HTTP-01 challenge).
	Domain string `json:"domain"`
	// RemoteEnabled enables the "Stream remotely" feature (chisel or frp).
	RemoteEnabled bool `json:"remote_enabled"`
	// RemoteEngine selects the active tunnel engine: "chisel" or "frp".
	RemoteEngine string `json:"remote_engine"`
	// RemoteID is the stable, auto-generated tunnel identity. It is created
	// once and persisted; the public URL and ports are derived from it and
	// never change across restarts.
	RemoteID string `json:"remote_id"`
	// RemoteServer is the relay server address (host:port). Auto-filled with the
	// bundled in-process relay; kept editable for an external relay.
	RemoteServer string `json:"remote_server"`
	// RemoteHost is the hostname advertised in shareable URLs and ICE
	// candidates. Auto-filled with this machine's LAN IP when empty.
	RemoteHost string `json:"remote_host"`
	// RemoteAuth is the shared secret (token) both sides must match. Generated
	// once and auto-filled into the settings UI.
	RemoteAuth string `json:"remote_auth"`
	// RemoteRelayPort is the port the bundled relay server binds. Picked once
	// (per engine default) and persisted so it stays stable across restarts.
	RemoteRelayPort int `json:"remote_relay_port"`
	// RemoteTunnelKey is the auto-generated ed25519 private key (PEM) used by
	// the "opentunnel" engine to authenticate with the free, fully-open-source
	// srv.us tunnel service. It is created once automatically (no account,
	// token or manual setup) and persisted; the public URL is derived from it
	// and never changes across restarts.
	RemoteTunnelKey string `json:"remote_tunnel_key"`
	// RemoteTunnelHost is the tunnel service address (host:port) used by the
	// "opentunnel" engine. Defaults to the public srv.us service; only override
	// it to use your own srv.us-compatible server. The public URL is derived
	// from the key, not from this address.
	RemoteTunnelHost string `json:"remote_tunnel_host"`
}

func Default() *Config {
	return &Config{
		PreferredPort:     8765,
		PreferredIface:    "",
		DefaultResolution: "1280x720",
		DefaultFPS:        30,
		URLMode:           "static",
		RemoteEngine:      "chisel",
		RemoteTunnelHost:  "srv.us:22",
	}
}

func Path() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "LANCameraBridge", "config.json")
}

func Load() (*Config, error) {
	cfg := Default()
	data, err := os.ReadFile(Path())
	if err != nil {
		return cfg, err
	}
	// Windows editors and tools commonly save UTF-8 with a byte-order mark,
	// which encoding/json rejects; strip it so the config still loads.
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if err := json.Unmarshal(data, cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (c *Config) Save() error {
	dir := filepath.Dir(Path())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(Path(), data, 0o644)
}
