package session

import (
	"strings"
	"testing"
)

func TestNewTokenFormat(t *testing.T) {
	for i := 0; i < 100; i++ {
		tok := NewToken()
		if len(tok) != 9 {
			t.Fatalf("token %q has length %d, want 9", tok, len(tok))
		}
		parts := strings.Split(tok, "-")
		if len(parts) != 2 || len(parts[0]) != 4 || len(parts[1]) != 4 {
			t.Fatalf("token %q does not match XXXX-XXXX", tok)
		}
		for _, c := range tok {
			if c == '-' {
				continue
			}
			if !strings.ContainsRune("0123456789ABCDEF", c) {
				t.Fatalf("token %q contains invalid char %q", tok, c)
			}
		}
	}
}

func TestNewTokenUnique(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 1000; i++ {
		tok := NewToken()
		if seen[tok] {
			t.Fatalf("duplicate token %q", tok)
		}
		seen[tok] = true
	}
}
