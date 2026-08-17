package cert

import (
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureGeneratesAndReuses(t *testing.T) {
	dir := t.TempDir()
	ips := []net.IP{net.ParseIP("192.168.1.50")}
	c1, k1, err := Ensure(dir, ips)
	if err != nil {
		t.Fatalf("first Ensure: %v", err)
	}
	if len(c1) == 0 || len(k1) == 0 {
		t.Fatal("empty cert/key")
	}
	// Same IPs -> same cert reused (no regeneration).
	c2, _, err := Ensure(dir, ips)
	if err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	if string(c1) != string(c2) {
		t.Fatal("cert regenerated despite unchanged IPs")
	}
}

func TestEnsureRegeneratesWhenIPChanges(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := Ensure(dir, []net.IP{net.ParseIP("192.168.1.50")}); err != nil {
		t.Fatal(err)
	}
	// A new LAN IP not covered by the existing cert must trigger regeneration.
	c2, _, err := Ensure(dir, []net.IP{net.ParseIP("10.0.0.7")})
	if err != nil {
		t.Fatalf("Ensure with new IP: %v", err)
	}
	block, _ := pem.Decode(c2)
	if block == nil {
		t.Fatal("bad cert pem")
	}
	if !coversIPs(c2, []net.IP{net.ParseIP("10.0.0.7")}) {
		t.Fatal("new cert does not cover the new IP")
	}
}

func TestEnsureWritesFiles(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := Ensure(dir, []net.IP{net.ParseIP("192.168.1.50")}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cert.pem", "key.pem"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
}
