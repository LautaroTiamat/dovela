package redisopt

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// caFile writes a self-signed certificate authority and returns its path.
func caFile(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "redisopt test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOptions(t *testing.T) {
	o, err := Options("redis://cache:6379/2", "")
	if err != nil {
		t.Fatal(err)
	}
	if o.Addr != "cache:6379" || o.DB != 2 || o.TLSConfig != nil || !o.ContextTimeoutEnabled {
		t.Errorf("options %+v", o)
	}
}

func TestInvalid(t *testing.T) {
	notPEM := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(notPEM, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ url, ca, want string }{
		"url":         {"http://cache:6379", "", "not a valid"},
		"missing CA":  {"rediss://cache:6380", filepath.Join(t.TempDir(), "none.pem"), "reading REDIS_CA_FILE"},
		"CA, not PEM": {"rediss://cache:6380", notPEM, "no PEM certificate"},
	} {
		if _, err := Options(c.url, c.ca); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// The certificate authorities of the file apply to rediss:// and, when the URL
// asks for no TLS, they turn it on with TLS 1.2 at least.
func TestCAFile(t *testing.T) {
	ca := caFile(t)
	for _, url := range []string{"rediss://cache:6380", "redis://cache:6379"} {
		o, err := Options(url, ca)
		if err != nil {
			t.Fatalf("%s: %v", url, err)
		}
		if o.TLSConfig == nil || o.TLSConfig.RootCAs == nil || o.TLSConfig.MinVersion < tls.VersionTLS12 {
			t.Errorf("%s: TLS %+v", url, o.TLSConfig)
		}
	}
}
