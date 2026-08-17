package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/lan-camera-bridge/internal/session"
)

// tokenStore maps camera indices to their own unique, persistent tokens.
// Every camera link (phone and OBS) uses the token for its camera index, so
// CAM 1, CAM 2, ... never share a token. Tokens survive restarts, so shared
// QR codes / OBS URLs stay valid until the camera is forgotten.
type tokenStore struct {
	mu     sync.Mutex
	path   string
	tokens map[int]string
}

func loadTokenStore(dir string) *tokenStore {
	ts := &tokenStore{
		path:   filepath.Join(dir, "camera_tokens.json"),
		tokens: make(map[int]string),
	}
	data, err := os.ReadFile(ts.path)
	if err != nil {
		return ts
	}
	var m map[int]string
	if err := json.Unmarshal(data, &m); err != nil {
		return ts
	}
	for k, v := range m {
		if tokenRe.MatchString(v) {
			ts.tokens[k] = v
		}
	}
	return ts
}

func (ts *tokenStore) save() {
	data, err := json.MarshalIndent(ts.tokens, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(ts.path), 0o755)
	_ = os.WriteFile(ts.path, data, 0o600)
}

// get returns the unique token for a camera index, creating one on first use.
func (ts *tokenStore) get(index int) string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if t, ok := ts.tokens[index]; ok {
		return t
	}
	t := session.NewToken()
	ts.tokens[index] = t
	ts.save()
	return t
}

// indexFor returns the camera index a token belongs to.
func (ts *tokenStore) indexFor(token string) (int, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for idx, t := range ts.tokens {
		if t == token {
			return idx, true
		}
	}
	return 0, false
}

func (ts *tokenStore) has(token string) bool {
	_, ok := ts.indexFor(token)
	return ok
}

// rotate removes the token for an index so the old links expire. Used when a
// device is forgotten: a future camera taking this index gets a fresh token.
func (ts *tokenStore) rotate(index int) {
	ts.mu.Lock()
	if _, ok := ts.tokens[index]; ok {
		delete(ts.tokens, index)
		ts.mu.Unlock()
		ts.save()
		return
	}
	ts.mu.Unlock()
}
