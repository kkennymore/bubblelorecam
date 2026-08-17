package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lan-camera-bridge/internal/config"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.Default()
	logger := slog.New(slog.NewTextHandler(discardWriter{}, nil))
	s, err := New(cfg, logger)
	if err != nil {
		t.Skipf("no LAN interface available: %v", err)
	}
	return s
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

func TestCheckToken(t *testing.T) {
	s := newTestServer(t)
	s.token = "ABCD-EFGH"
	r := httptest.NewRequest(http.MethodGet, "/?token=ABCD-EFGH", nil)
	if !s.checkToken(r) {
		t.Error("valid token rejected")
	}
	r = httptest.NewRequest(http.MethodGet, "/?token=wrong", nil)
	if s.checkToken(r) {
		t.Error("invalid token accepted")
	}
	r = httptest.NewRequest(http.MethodGet, "/", nil)
	if s.checkToken(r) {
		t.Error("missing token accepted")
	}
}

func TestQRHandler(t *testing.T) {
	s := newTestServer(t)
	s.token = "ABCD-EFGH"
	req := httptest.NewRequest(http.MethodGet, "/qr?token=ABCD-EFGH", nil)
	rec := httptest.NewRecorder()
	s.handleQR(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("content-type = %q, want image/png", ct)
	}
	if rec.Body.Len() == 0 {
		t.Error("empty QR body")
	}
}

func TestRequireTokenMiddleware(t *testing.T) {
	s := newTestServer(t)
	s.token = "ABCD-EFGH"
	h := s.requireToken(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/camera?token=BAD", nil)
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("bad token status = %d, want 403", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/camera?token=ABCD-EFGH", nil)
	rec = httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("good token status = %d, want 200", rec.Code)
	}
}

func TestStatusJSON(t *testing.T) {
	s := newTestServer(t)
	st := s.status()
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"running", "interface", "ip", "port", "phone_url", "token", "cameras"} {
		if _, ok := m[k]; !ok {
			t.Errorf("status JSON missing key %q", k)
		}
	}
}

func TestDeviceRegistryReusesIndex(t *testing.T) {
	dir := t.TempDir()
	r := loadDeviceRegistry(dir)

	idx := r.allocateIndex()
	if idx != 1 {
		t.Fatalf("first allocation = %d, want 1", idx)
	}
	r.touch("devA", idx, "")
	if got := r.indexFor("devA"); got != 1 {
		t.Fatalf("indexFor(devA) = %d, want 1", got)
	}
	r.touch("devB", r.allocateIndex(), "")
	if got := r.allocateIndex(); got != 3 {
		t.Fatalf("next allocation = %d, want 3 (skips claimed 1,2)", got)
	}
	// Reconnecting a known device returns its stored index.
	if got := r.indexFor("devA"); got != 1 {
		t.Fatalf("reconnect index = %d, want 1", got)
	}
	// Name is remembered and updated.
	r.setName("devA", "Rear Camera")
	list := r.list()
	if len(list) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(list))
	}
	// Persistence round-trip.
	r2 := loadDeviceRegistry(dir)
	if got := r2.indexFor("devB"); got != 2 {
		t.Fatalf("after reload indexFor(devB) = %d, want 2", got)
	}
	r2.remove("devB")
	if got := r2.indexFor("devB"); got != 0 {
		t.Fatalf("removed device still has index %d", got)
	}
}

func TestDeviceRegistryMarkSeenKeepsNoIndex(t *testing.T) {
	dir := t.TempDir()
	r := loadDeviceRegistry(dir)
	r.touch("devA", 3, "Rear Camera")
	r.markSeen("devA")
	if got := r.indexFor("devA"); got != 3 {
		t.Fatalf("markSeen changed stored index to %d, want 3", got)
	}
	// A brand-new device seen in dynamic mode gets no index.
	r.markSeen("devB")
	if got := r.indexFor("devB"); got != 0 {
		t.Fatalf("dynamic device should have no index, got %d", got)
	}
	list := r.list()
	if len(list) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(list))
	}
}
