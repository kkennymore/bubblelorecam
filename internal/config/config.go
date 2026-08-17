package config

import (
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
}

func Default() *Config {
	return &Config{
		PreferredPort:     8765,
		PreferredIface:    "",
		DefaultResolution: "1280x720",
		DefaultFPS:        30,
		URLMode:           "static",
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
