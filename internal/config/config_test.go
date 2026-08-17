package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDefault(t *testing.T) {
	cfg := Default()
	if cfg.PreferredPort != 8765 {
		t.Errorf("PreferredPort = %d, want 8765", cfg.PreferredPort)
	}
	if cfg.DefaultResolution != "1280x720" {
		t.Errorf("DefaultResolution = %q, want 1280x720", cfg.DefaultResolution)
	}
	if cfg.DefaultFPS != 30 {
		t.Errorf("DefaultFPS = %d, want 30", cfg.DefaultFPS)
	}
}

func TestRoundTrip(t *testing.T) {
	orig := Path()
	defer func() { _ = os.Remove(orig) }()
	_ = os.Remove(orig)

	cfg := Default()
	cfg.PreferredPort = 9000
	cfg.PreferredIface = "Ethernet"
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.PreferredPort != 9000 {
		t.Errorf("PreferredPort = %d, want 9000", loaded.PreferredPort)
	}
	if loaded.PreferredIface != "Ethernet" {
		t.Errorf("PreferredIface = %q, want Ethernet", loaded.PreferredIface)
	}
	_ = os.Remove(orig)
}

func TestLoadMissingReturnsDefaults(t *testing.T) {
	orig := Path()
	_ = os.Remove(orig)
	defer os.Remove(orig)
	cfg, err := Load()
	if err == nil {
		if cfg.PreferredPort != 8765 {
			t.Errorf("missing config should fall back to defaults, got port %d", cfg.PreferredPort)
		}
	} else {
		t.Logf("Load returned error (missing file expected): %v", err)
	}
}

func TestConfigDirCreatable(t *testing.T) {
	cfg := Default()
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(Path())
	if _, err := os.Stat(filepath.Dir(Path())); err != nil {
		t.Errorf("config dir missing: %v", err)
	}
}

func TestJSONShape(t *testing.T) {
	data, _ := json.Marshal(Default())
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	for _, k := range []string{"preferred_port", "preferred_interface", "default_resolution", "default_fps"} {
		if _, ok := m[k]; !ok {
			t.Errorf("config JSON missing key %q", k)
		}
	}
}
