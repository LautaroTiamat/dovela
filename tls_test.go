package dovela

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// writeCert writes a self-signed certificate for 127.0.0.1 and its key, and
// returns the certificate.
func writeCert(t *testing.T, certFile, keyFile string, serial int64, notAfter time.Time) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "dovela test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// serveOn starts srv on a local port and returns its address; the server
// stops with the test.
func serveOn(t *testing.T, srv *Server) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return l.Addr().String()
}

func TestTLS(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	first := writeCert(t, certFile, keyFile, 1, time.Now().Add(90*24*time.Hour))
	var logs strings.Builder
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, WithLogger(jsonLogger(&logs)), withAPIKeys(testKey), withTLS(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	addr := serveOn(t, srv)

	pool := x509.NewCertPool()
	pool.AddCert(first)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true,
	}}
	defer client.CloseIdleConnections()
	resp, err := client.Get("https://" + addr + "/items")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || resp.ProtoMajor != 2 || resp.Header.Get("Strict-Transport-Security") == "" {
		t.Fatalf("status %d, proto %s, HSTS %q", resp.StatusCode, resp.Proto, resp.Header.Get("Strict-Transport-Security"))
	}

	// TLS 1.1 and CBC suites are refused.
	// #nosec G402 -- the test checks that these are refused.
	old := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}
	cbc := &tls.Config{RootCAs: pool, MaxVersion: tls.VersionTLS12, CipherSuites: []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA}}
	for name, cfg := range map[string]*tls.Config{"TLS 1.1": old, "CBC": cbc} {
		if c, err := tls.Dial("tcp", addr, cfg); err == nil {
			_ = c.Close()
			t.Errorf("%s accepted", name)
		}
	}

	// A renewed certificate is served without a restart.
	writeCert(t, certFile, keyFile, 2, time.Now().Add(5*24*time.Hour))
	srv.certs.next.Store(0)
	if got := handshake(t, addr); got.SerialNumber.Int64() != 2 {
		t.Fatalf("serial %d after renewal", got.SerialNumber.Int64())
	}
	if !strings.Contains(logs.String(), "TLS certificate reloaded") || !strings.Contains(logs.String(), "expires soon") {
		t.Errorf("logs:\n%s", logs.String())
	}

	// A broken pair keeps the current certificate.
	if err := os.WriteFile(keyFile, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.certs.next.Store(0)
	if got := handshake(t, addr); got.SerialNumber.Int64() != 2 {
		t.Fatalf("serial %d after a failed reload", got.SerialNumber.Int64())
	}
	if !strings.Contains(logs.String(), "reloading the TLS certificate failed") {
		t.Errorf("logs:\n%s", logs.String())
	}
}

// handshake returns the certificate the server at addr presents.
func handshake(t *testing.T, addr string) *x509.Certificate {
	t.Helper()
	c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) // #nosec G402 -- the test reads the certificate
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	return c.ConnectionState().PeerCertificates[0]
}

// A file rewritten with the same size and modification time is a new version:
// filesystems keep coarse times, so a renewal can land in the same tick as the
// previous read. This made TestTLS fail now and then.
func TestFileStampSeesContent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("aaaa")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	stampOf := func(path string) (fileStamp, error) {
		b, err := os.ReadFile(path)
		return stampOfBytes(b), err
	}
	a, err := stampOf(p)
	if err != nil {
		t.Fatal(err)
	}
	write("bbbb")
	if err := os.Chtimes(p, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	b, err := stampOf(p)
	if err != nil {
		t.Fatal(err)
	}
	if a.same(b) {
		t.Error("new contents with the same size and time look unchanged")
	}
	if c, err := stampOf(p); err != nil || !b.same(c) {
		t.Errorf("the same contents look changed: %v", err)
	}
}

func TestTLSFailsClosed(t *testing.T) {
	app := App{Manifest: []byte(testManifest), Routes: testRoutes()}
	dir := t.TempDir()
	if _, err := New(app, quiet(), withAPIKeys(testKey), withTLS(filepath.Join(dir, "missing.crt"), filepath.Join(dir, "missing.key"))); err == nil ||
		!strings.Contains(err.Error(), "loading the TLS certificate") {
		t.Fatalf("err %v", err)
	}
	if _, err := New(app, quiet(), withAPIKeys(testKey), withTLS("cert.pem", "")); err == nil {
		t.Fatal("a certificate without a key was accepted")
	}
	code, _, stderr, _ := runWith(t, map[string]string{"API_KEYS": runAPIKey, "DOCS_ENABLED": "false", "HTTP_TLS_CERT_FILE": "/tls/cert.pem"}, &Settings{}, testServer)
	if code != 1 || !strings.Contains(stderr, "HTTP_TLS_CERT_FILE and HTTP_TLS_KEY_FILE must be set together") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}

func TestHealthcheckTLS(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	writeCert(t, certFile, keyFile, 1, time.Now().Add(90*24*time.Hour))
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withTLS(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(serveOn(t, srv))
	if code := healthcheck(envOf(map[string]string{"HTTP_PORT": port, "HTTP_TLS_CERT_FILE": certFile}), nil); code != 0 {
		t.Fatalf("healthcheck over TLS: %d", code)
	}
	if code := healthcheck(envOf(map[string]string{"HTTP_PORT": port}), nil); code == 0 {
		t.Fatal("plain HTTP to a TLS port passed")
	}
	if code := healthcheck(envOf(map[string]string{"HTTP_PORT": port}), &Settings{HTTP: HTTPSettings{TLSCertFile: certFile}}); code != 0 {
		t.Fatalf("healthcheck over TLS with the certificate set in code: %d", code)
	}
}

func TestServeProtocol(t *testing.T) {
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withCORS("https://app.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	hs := srv.httpServer(t.Context())
	if !hs.DisableGeneralOptionsHandler || hs.HTTP2 == nil || hs.HTTP2.MaxConcurrentStreams != 100 || hs.MaxHeaderBytes != 32<<10 || hs.TLSConfig != nil {
		t.Fatalf("http.Server %+v", hs)
	}
	addr := serveOn(t, srv)

	raw := func(req string) *http.Response {
		t.Helper()
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if _, err := io.WriteString(c, req); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}
	// OPTIONS * goes through the middleware.
	resp := raw("OPTIONS * HTTP/1.1\r\nHost: x\r\n\r\n")
	if resp.StatusCode != 204 || resp.Header.Get("Allow") == "" || resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("X-Request-Id") == "" {
		t.Fatalf("OPTIONS *: %d %v", resp.StatusCode, resp.Header)
	}
	if resp := raw("GET * HTTP/1.1\r\nHost: x\r\n\r\n"); resp.StatusCode != 404 && resp.StatusCode != 400 {
		t.Fatalf("GET *: %d", resp.StatusCode)
	}
	// CORS preflights still work.
	resp = raw("OPTIONS /items/1 HTTP/1.1\r\nHost: x\r\nOrigin: https://app.example.com\r\nAccess-Control-Request-Method: GET\r\n\r\n")
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Fatalf("preflight: %d %v", resp.StatusCode, resp.Header)
	}
	resp = raw("OPTIONS /items/1 HTTP/1.1\r\nHost: x\r\nOrigin: https://evil.example\r\nAccess-Control-Request-Method: GET\r\n\r\n")
	if resp.StatusCode != 403 {
		t.Fatalf("refused preflight: %d", resp.StatusCode)
	}
	// Plain HTTP gets no HSTS.
	if resp := raw("GET /items HTTP/1.1\r\nHost: x\r\n\r\n"); resp.StatusCode != 200 || resp.Header.Get("Strict-Transport-Security") != "" {
		t.Fatalf("GET /items: %d %v", resp.StatusCode, resp.Header)
	}
}

func TestServeNilListener(t *testing.T) {
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey))
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Serve(t.Context(), nil); err == nil {
		t.Fatal("nil listener accepted")
	}
}

func TestLimitListener(t *testing.T) {
	base, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := limitListen(base, 1)
	defer func() { _ = l.Close() }()
	dial := func() net.Conn {
		c, err := net.Dial("tcp", base.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	dial()
	dial()
	first, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			accepted <- c
		}
		close(accepted)
	}()
	select {
	case <-accepted:
		t.Fatal("a second connection was accepted over the limit")
	case <-time.After(100 * time.Millisecond):
	}
	_ = first.Close()
	_ = first.Close() // a second Close does not free another slot
	select {
	case c := <-accepted:
		if c == nil {
			t.Fatal("accept failed")
		}
		_ = c.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("the slot was not freed")
	}

	// Close wakes an Accept that waits for a slot.
	l2 := limitListen(mustListen(t), 1)
	go func() { _, _ = net.Dial("tcp", l2.Addr().String()) }()
	held, err := l2.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	errc := make(chan error, 1)
	go func() { _, err := l2.Accept(); errc <- err }()
	time.Sleep(20 * time.Millisecond)
	_ = l2.Close()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("accept after close succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not wake Accept")
	}

	if _, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withMaxConnections(-1)); err == nil {
		t.Fatal("a negative limit was accepted")
	}
}

func mustListen(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestServeMaxConnections(t *testing.T) {
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, WithLogger(slog.New(slog.DiscardHandler)), withAPIKeys(testKey), withMaxConnections(2))
	if err != nil {
		t.Fatal(err)
	}
	addr := serveOn(t, srv)
	c := &http.Client{Timeout: 5 * time.Second}
	for i := range 5 {
		resp, err := c.Get("http://" + addr + "/items?i=" + strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
}
