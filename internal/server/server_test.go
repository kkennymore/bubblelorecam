package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLoadOrCreateTokenPersists(t *testing.T) {
	dir := t.TempDir()
	a := loadOrCreateToken(dir)
	if !tokenRe.MatchString(a) {
		t.Fatalf("token %q does not match format", a)
	}
	// Second load must return the same token (stable links across restarts).
	b := loadOrCreateToken(dir)
	if b != a {
		t.Fatalf("token changed across loads: %q -> %q", a, b)
	}
}

func TestQRHandlerWithDevice(t *testing.T) {
	s := newTestServer(t)
	s.token = "ABCD-EFGH"
	req := httptest.NewRequest(http.MethodGet, "/qr?token=ABCD-EFGH&device=dev-123", nil)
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

func TestTokenStoreUniquePerCamera(t *testing.T) {
	dir := t.TempDir()
	ts := loadTokenStore(dir)
	t1 := ts.get(1)
	t2 := ts.get(2)
	t3 := ts.get(1)
	if t1 == t2 {
		t.Fatalf("CAM 1 and CAM 2 share token %q", t1)
	}
	if t1 != t3 {
		t.Fatalf("CAM 1 token changed across calls: %q -> %q", t1, t3)
	}
	if idx, ok := ts.indexFor(t2); !ok || idx != 2 {
		t.Fatalf("token lookup wrong: idx=%d ok=%v", idx, ok)
	}
	if _, ok := ts.indexFor("0000-0000"); ok {
		t.Fatal("unknown token reported as valid")
	}
	// Persistence across reload.
	ts2 := loadTokenStore(dir)
	if got := ts2.get(1); got != t1 {
		t.Fatalf("token did not persist across reload: %q -> %q", t1, got)
	}
	// Rotating frees the index so a new token is issued.
	ts.rotate(1)
	if _, ok := ts.indexFor(t1); ok {
		t.Fatal("rotated token still valid")
	}
	if n := ts.get(1); n == t1 {
		t.Fatal("rotate did not issue a fresh token")
	}
}

func TestCheckTokenAcceptsCameraTokens(t *testing.T) {
	s := newTestServer(t)
	s.token = "ABCD-EFGH"
	camTok := s.tokens.get(7)
	r := httptest.NewRequest(http.MethodGet, "/?token="+camTok, nil)
	if !s.checkToken(r) {
		t.Error("camera token rejected")
	}
}

func TestObsWSRejectsTokenCameraMismatch(t *testing.T) {
	s := newTestServer(t)
	s.token = "ABCD-EFGH"
	camTok := s.tokens.get(1)
	req := httptest.NewRequest(http.MethodGet, "/ws/obs?token="+camTok+"&camera=2", nil)
	rec := httptest.NewRecorder()
	s.handleObsWS(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("mismatched token status = %d, want 403", rec.Code)
	}
}
