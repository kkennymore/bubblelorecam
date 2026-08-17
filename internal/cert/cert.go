package cert

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const commonName = "LAN Camera Bridge"

// Ensure returns a persisted self-signed certificate/key pair for the given
// directory, generating (and installing on Windows) one if absent.
func Ensure(dir string, ips []net.IP) (certPEM, keyPEM []byte, err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	if c, e := os.ReadFile(certPath); e == nil {
		if k, ke := os.ReadFile(keyPath); ke == nil {
			if coversIPs(c, ips) {
				return c, k, nil
			}
		}
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}

	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject: pkix.Name{
			CommonName:   commonName,
			Organization: []string{"LAN Camera Bridge"},
		},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	tmpl.IPAddresses = append(tmpl.IPAddresses, net.ParseIP("127.0.0.1"), net.ParseIP("::1"))
	tmpl.DNSNames = append(tmpl.DNSNames, "localhost")
	for _, ip := range ips {
		if ip != nil && ip.To4() != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		}
	}

	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}

	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return nil, nil, err
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return nil, nil, err
	}

	if runtime.GOOS == "windows" {
		if err := installWindows(der); err != nil {
			return certPEM, keyPEM, fmt.Errorf("certificate installed warning: %w", err)
		}
	}
	return certPEM, keyPEM, nil
}

// installWindows adds the certificate to the CurrentUser root store so OBS
// Browser Source trusts it without warnings. No admin rights required for the
// per-user store. Only the exact certificate is installed (matched by SHA1
// thumbprint), so a freshly generated cert is always installed even if an
// older cert with the same name is still present.
func installWindows(der []byte) error {
	if isInstalled(der) {
		return nil
	}
	tmp, err := os.CreateTemp("", "lcb-*.cer")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if _, err := tmp.Write(pemBytes); err != nil {
		_ = tmp.Close()
		return err
	}
	_ = tmp.Close()
	out, err := exec.Command("certutil", "-user", "-addstore", "Root", tmp.Name()).CombinedOutput()
	if err != nil {
		return fmt.Errorf("certutil: %v: %s", err, string(out))
	}
	return nil
}

func isInstalled(der []byte) bool {
	sum := sha1.Sum(der)
	fp := strings.ToUpper(hex.EncodeToString(sum[:]))
	out, err := exec.Command("certutil", "-user", "-store", "Root").CombinedOutput()
	if err != nil {
		return false
	}
	return bytes.Contains(bytes.ToUpper(out), []byte(fp))
}

// coversIPs reports whether the given certificate PEM includes every requested
// LAN IP in its Subject Alternative Names (plus the loopback addresses).
func coversIPs(certPEM []byte, ips []net.IP) bool {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return false
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false
	}
	have := make(map[string]bool)
	for _, ip := range c.IPAddresses {
		have[ip.String()] = true
	}
	for _, ip := range ips {
		if ip != nil && ip.To4() != nil && !have[ip.String()] {
			return false
		}
	}
	return true
}
