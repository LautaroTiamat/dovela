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
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/clientkey"
	"github.com/LautaroTiamat/dovela/live"
)

// testCA is an authority that signs the client certificates of a test.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	der  []byte
	pem  []byte
}

var certSerial atomic.Int64

func newTestCA(t *testing.T, name string, parent ...*testCA) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(certSerial.Add(1) + 1000), Subject: pkix.Name{CommonName: name, Organization: []string{"dovela test"}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, BasicConstraintsValid: true, IsCA: true,
	}
	signer, signerKey := tmpl, key
	if len(parent) == 1 {
		signer, signerKey = parent[0].cert, parent[0].key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{cert: cert, key: key, der: der, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// client issues a client certificate for cn; change may alter it first.
func (ca *testCA) client(t *testing.T, cn string, change ...func(*x509.Certificate)) *tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(certSerial.Add(1) + 1000), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	for _, f := range change {
		f(tmpl)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

// state is the TLS state of a connection that presented cert and that the
// handshake verified against ca, for requests given straight to a handler.
func (ca *testCA) state(cert *tls.Certificate) *tls.ConnectionState {
	return &tls.ConnectionState{
		HandshakeComplete: true, Version: tls.VersionTLS13,
		PeerCertificates: []*x509.Certificate{cert.Leaf}, VerifiedChains: [][]*x509.Certificate{{cert.Leaf, ca.cert}},
	}
}

const vaultManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Vault", "version": "1.0.0", "module": "example.com/vault"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "vault.who", "method": "GET", "path": "/who", "summary": "Names the caller.", "security": "none", "status": 200},
    {"id": "vault.put", "method": "POST", "path": "/secrets", "summary": "Stores a secret.", "security": "none", "status": 201},
    {"id": "vault.keyed", "method": "POST", "path": "/keyed", "summary": "Stores a secret.", "security": "apikey", "status": 201},
    {"id": "vault.watch", "method": "GET", "path": "/watch", "summary": "Sends items.", "security": "none", "status": 200, "stream": true}
  ]
}`

// vault is a server that asks its clients for certificates.
type vault struct {
	srv    *Server
	addr   string
	server *x509.Certificate // of the server, for the clients to trust
	cert   string            // its files
	key    string
	caFile string
	log    *records
	runs   atomic.Int64
	mu     sync.Mutex
	caller string // "scheme:subject" of the last authenticated caller
}

func certName(ctx context.Context) string {
	if c := ClientCertificate(ctx); c != nil {
		return c.Subject.CommonName
	}
	return "none"
}

// newVault builds the server, with the authorities of cas in its file; mode
// and reload are HTTP_TLS_CLIENT_AUTH and HTTP_TLS_CLIENT_CA_RELOAD.
func newVault(t *testing.T, mode string, reload time.Duration, cas []*testCA, opts ...Option) *vault {
	t.Helper()
	dir := t.TempDir()
	v := &vault{cert: filepath.Join(dir, "tls.crt"), key: filepath.Join(dir, "tls.key"), caFile: filepath.Join(dir, "ca.pem"), log: &records{}}
	v.server = writeCert(t, v.cert, v.key, 1, time.Now().Add(90*24*time.Hour))
	v.writeCAs(t, cas...)
	store := func(w http.ResponseWriter, r *http.Request) error {
		if p, ok := PrincipalFrom(r.Context()); ok {
			v.mu.Lock()
			v.caller = p.Scheme + ":" + p.Subject
			v.mu.Unlock()
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusCreated)
		_, err := fmt.Fprintf(w, "run=%d cert=%s", v.runs.Add(1), certName(r.Context()))
		return err
	}
	routes := []Route{
		{ID: "vault.who", Method: "GET", Path: "/who", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			_, err := io.WriteString(w, "cert="+certName(r.Context()))
			return err
		}},
		{ID: "vault.put", Method: "POST", Path: "/secrets", Security: "none", Handle: store},
		{ID: "vault.keyed", Method: "POST", Path: "/keyed", Security: "apikey", Handle: store},
		{ID: "vault.watch", Method: "GET", Path: "/watch", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			name := certName(r.Context())
			return ServeEvents(w, r, live.Events[item](func(yield func(live.Event[item], error) bool) {
				if yield(live.Event[item]{Data: item{Text: name}}, nil) {
					<-r.Context().Done()
				}
			}))
		}},
	}
	var err error
	v.srv, err = New(App{Manifest: []byte(vaultManifest), Routes: routes}, append([]Option{
		WithLogger(slog.New(slog.NewJSONHandler(v.log, nil))), withAPIKeys(testKey), withRateLimit(0, 0),
		withTLS(v.cert, v.key), withClientCA(v.caFile, mode, reload),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (v *vault) writeCAs(t *testing.T, cas ...*testCA) {
	t.Helper()
	var b []byte
	for _, ca := range cas {
		b = append(b, ca.pem...)
	}
	v.write(t, b)
}

// write replaces the file of authorities as an operator should: at once.
func (v *vault) write(t *testing.T, b []byte) {
	t.Helper()
	tmp := v.caFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, v.caFile); err != nil {
		t.Fatal(err)
	}
}

// due makes the next handshake or request check the file of authorities.
func (v *vault) due() { v.srv.clientCAs.next.Store(0) }

func (v *vault) serve(t *testing.T) *vault {
	t.Helper()
	v.addr = serveOn(t, v.srv)
	return v
}

// tlsConfig is the configuration of a client that presents cert (nil: none).
// It presents it whatever authorities the server names, as a client that
// tries its luck does; crypto/tls would otherwise send none.
func (v *vault) tlsConfig(cert *tls.Certificate) *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(v.server)
	return insist(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, cert)
}

func insist(cfg *tls.Config, cert *tls.Certificate) *tls.Config {
	if cert != nil {
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return cert, nil }
	}
	return cfg
}

// client is an HTTP client that presents cert; h2 chooses HTTP/2 or 1.1.
func (v *vault) client(t *testing.T, cert *tls.Certificate, h2 bool) *http.Client {
	t.Helper()
	tr := &http.Transport{TLSClientConfig: v.tlsConfig(cert), ForceAttemptHTTP2: h2}
	if !h2 {
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Timeout: 5 * time.Second, Transport: tr}
}

type reply struct {
	status int
	body   string
	close  bool // the server closes the connection
	reused bool // the request went on a connection used before
	header http.Header
}

func (v *vault) do(c *http.Client, method, path string, header ...string) (reply, error) {
	var a reply
	trace := &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { a.reused = i.Reused }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), method, "https://"+v.addr+path, nil)
	if err != nil {
		return a, err
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := c.Do(req)
	if err != nil {
		return a, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	a.status, a.body, a.close, a.header = resp.StatusCode, string(b), resp.Close, resp.Header
	return a, nil
}

func (v *vault) get(t *testing.T, c *http.Client, path string) reply {
	t.Helper()
	a, err := v.do(c, "GET", path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return a
}

// refused reports that a client could not get an answer: the server ended
// the handshake.
func (v *vault) refused(t *testing.T, cert *tls.Certificate) bool {
	t.Helper()
	for _, h2 := range []bool{false, true} {
		if a, err := v.do(v.client(t, cert, h2), "GET", "/who"); err == nil {
			t.Logf("answered %d %s", a.status, a.body)
			return false
		}
	}
	return true
}

func TestClientCertRequired(t *testing.T) {
	ca, strangers := newTestCA(t, "clients"), newTestCA(t, "strangers")
	v := newVault(t, "", 0, []*testCA{ca}).serve(t)
	alice := ca.client(t, "alice")

	for _, h2 := range []bool{false, true} {
		a := v.get(t, v.client(t, alice, h2), "/who")
		if a.status != 200 || a.body != "cert=alice" {
			t.Errorf("with a certificate (h2 %t): %d %s", h2, a.status, a.body)
		}
		// Without one, the handshake completes and the request is refused.
		a = v.get(t, v.client(t, nil, h2), "/who")
		if a.status != 403 || !strings.Contains(a.body, `"code":"client_certificate_required"`) || !strings.Contains(a.body, "A client certificate is required.") ||
			a.header.Get("Content-Type") != "application/problem+json" {
			t.Errorf("without a certificate (h2 %t): %d %s", h2, a.status, a.body)
		}
		if !h2 && !a.close {
			t.Error("the connection of a client without a certificate stays open")
		}
	}
	// Health checks need none, so that the orchestrator can probe.
	plain := v.client(t, nil, false)
	for _, probe := range []struct{ method, path string }{{"GET", "/healthz"}, {"HEAD", "/healthz"}, {"GET", "/readyz"}, {"HEAD", "/readyz"}} {
		if a, err := v.do(plain, probe.method, probe.path); err != nil || a.status != 200 {
			t.Errorf("%s %s without a certificate: %d %v", probe.method, probe.path, a.status, err)
		}
	}
	_, port, _ := net.SplitHostPort(v.addr)
	if code := healthcheck(envOf(map[string]string{"HTTP_PORT": port, "HTTP_TLS_CERT_FILE": v.cert}), nil); code != 0 {
		t.Errorf("the healthcheck command: %d", code)
	}
	// And nothing else, whatever the method or the path.
	for _, probe := range []struct{ method, path string }{
		{"POST", "/healthz"}, {"DELETE", "/readyz"}, {"GET", "/healthz/"}, {"GET", "/readyz/x"}, {"GET", "/HEALTHZ"}, {"GET", "/missing"},
		{"POST", "/secrets"}, {"OPTIONS", "/who"}, {"GET", "/watch"}, {"GET", "/_dovela/"},
	} {
		if a, err := v.do(plain, probe.method, probe.path); err != nil || a.status != 403 || (probe.method != "HEAD" && !strings.Contains(a.body, "client_certificate_required")) {
			t.Errorf("%s %s without a certificate: %d %s %v", probe.method, probe.path, a.status, a.body, err)
		}
	}
	// A certificate that the handshake cannot verify ends the handshake.
	for name, cert := range map[string]*tls.Certificate{
		"another authority": strangers.client(t, "mallory"),
		"expired":           ca.client(t, "old", func(c *x509.Certificate) { c.NotAfter = time.Now().Add(-time.Minute) }),
		"not yet valid": ca.client(t, "early", func(c *x509.Certificate) {
			c.NotBefore = time.Now().Add(time.Hour)
			c.NotAfter = time.Now().Add(2 * time.Hour)
		}),
		"for servers only":  ca.client(t, "server", func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth} }),
		"self-signed alice": newTestCA(t, "alice").client(t, "alice"),
	} {
		if !v.refused(t, cert) {
			t.Errorf("a certificate %s was accepted", name)
		}
	}
	// Calls made in the process are not requests of a connection.
	if r, err := v.srv.Invoke(t.Context(), Call{Operation: "vault.who"}); err != nil || r.Status != 200 || string(r.Body) != "cert=none" {
		t.Errorf("Invoke: %v %+v", err, r)
	}
	// The access log names the certificate, and only a verified one.
	withCert, without := 0, 0
	for _, rec := range logRecords(t, v.log.logged()) {
		if rec["msg"] != "request" {
			continue
		}
		switch rec["client_cert"] {
		case "CN=alice":
			withCert++
			if rec["status"] != float64(200) {
				t.Errorf("%v", rec)
			}
		case nil:
			without++
		default:
			t.Errorf("client_cert %v", rec["client_cert"])
		}
	}
	if withCert != 2 || without == 0 {
		t.Errorf("%d records with client_cert, %d without", withCert, without)
	}
	if strings.Contains(v.log.logged(), "mallory") {
		t.Error("the log names a certificate that was not verified")
	}
}

func TestClientCertLanguage(t *testing.T) {
	ca := newTestCA(t, "clients")
	v := newVault(t, "required", 0, []*testCA{ca}, withLanguage("es")).serve(t)
	a := v.get(t, v.client(t, nil, false), "/who")
	if a.status != 403 || !strings.Contains(a.body, "Se requiere un certificado de cliente.") || !strings.Contains(a.body, `"code":"client_certificate_required"`) {
		t.Errorf("%d %s", a.status, a.body)
	}
}

func TestClientCertOptional(t *testing.T) {
	ca, strangers := newTestCA(t, "clients"), newTestCA(t, "strangers")
	v := newVault(t, "optional", 0, []*testCA{ca}).serve(t)
	for _, h2 := range []bool{false, true} {
		if a := v.get(t, v.client(t, ca.client(t, "alice"), h2), "/who"); a.status != 200 || a.body != "cert=alice" {
			t.Errorf("with a certificate: %d %s", a.status, a.body)
		}
		if a := v.get(t, v.client(t, nil, h2), "/who"); a.status != 200 || a.body != "cert=none" || a.close {
			t.Errorf("without a certificate: %+v", a)
		}
	}
	// Optional is about having one: a wrong one is still refused.
	if !v.refused(t, strangers.client(t, "mallory")) {
		t.Error("a certificate of another authority was accepted")
	}
}

// With required and a listener that speaks no TLS, everything but the
// health checks is refused: the setting fails closed.
func TestClientCertRequiredOverPlainHTTP(t *testing.T) {
	ca := newTestCA(t, "clients")
	v := newVault(t, "", 0, []*testCA{ca})
	h := v.srv.Handler()
	if w := do(h, "GET", "/who", nil); w.Code != 403 || !strings.Contains(w.Body.String(), "client_certificate_required") || w.Header().Get("Connection") != "close" {
		t.Errorf("plain: %d %s %v", w.Code, w.Body, w.Header())
	}
	if w := do(h, "GET", "/healthz", nil); w.Code != 200 {
		t.Errorf("healthz: %d", w.Code)
	}
	// A certificate that was presented but not verified is none.
	r := httptest.NewRequest("GET", "/who", nil)
	r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{ca.client(t, "alice").Leaf}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("not verified: %d %s", w.Code, w.Body)
	}
}

func TestClientCertSettings(t *testing.T) {
	ca := newTestCA(t, "clients")
	dir := t.TempDir()
	certFile, keyFile, caFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"), filepath.Join(dir, "ca.pem")
	writeCert(t, certFile, keyFile, 1, time.Now().Add(time.Hour))
	if err := os.WriteFile(caFile, ca.pem, 0o600); err != nil {
		t.Fatal(err)
	}
	build := func(opts ...Option) error {
		_, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{quiet(), withAPIKeys(testKey)}, opts...)...)
		return err
	}
	tlsOn := withTLS(certFile, keyFile)
	if err := build(tlsOn, withClientCA(caFile, "", 0)); err != nil {
		t.Fatal(err)
	}
	if err := build(tlsOn, withClientCA(caFile, "optional", time.Second)); err != nil {
		t.Fatal(err)
	}
	keyOnly, _ := os.ReadFile(keyFile)
	files := map[string][]byte{
		"empty": nil, "garbage": []byte("SECRET-MARKER not a certificate"), "a key": keyOnly,
		"cut":       ca.pem[:len(ca.pem)/2],
		"then cut":  append(slices.Clone(ca.pem), ca.pem[:len(ca.pem)/2]...),
		"bad block": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("SECRET-MARKER")}),
		"too large": append(slices.Clone(ca.pem), make([]byte, maxCABytes)...),
	}
	for name, content := range files {
		bad := filepath.Join(dir, "bad.pem")
		if err := os.WriteFile(bad, content, 0o600); err != nil {
			t.Fatal(err)
		}
		err := build(tlsOn, withClientCA(bad, "", 0))
		if err == nil || !strings.Contains(err.Error(), "HTTP_TLS_CLIENT_CA_FILE") || strings.Contains(err.Error(), "SECRET-MARKER") {
			t.Errorf("a file that is %s: %v", name, err)
		}
	}
	for name, c := range map[string]struct {
		opts []Option
		want string
	}{
		"no TLS":       {[]Option{withClientCA(caFile, "", 0)}, "HTTP_TLS_CLIENT_CA_FILE needs HTTP_TLS_CERT_FILE and HTTP_TLS_KEY_FILE"},
		"missing file": {[]Option{tlsOn, withClientCA(filepath.Join(dir, "none.pem"), "", 0)}, "loading the client CA"},
		"no file":      {[]Option{tlsOn, withClientCA("", "", 0)}, "HTTP_TLS_CLIENT_CA_FILE must name a file"},
		"mode":         {[]Option{tlsOn, withClientCA(caFile, "sometimes", 0)}, "HTTP_TLS_CLIENT_AUTH must be required or optional"},
		"mode case":    {[]Option{tlsOn, withClientCA(caFile, "Required", 0)}, "HTTP_TLS_CLIENT_AUTH must be required or optional"},
		"reload":       {[]Option{tlsOn, withClientCA(caFile, "", 500*time.Millisecond)}, "HTTP_TLS_CLIENT_CA_RELOAD must be 0 (off) or at least 1s"},
		"reload < 0":   {[]Option{tlsOn, withClientCA(caFile, "", -time.Second)}, "HTTP_TLS_CLIENT_CA_RELOAD must be 0 (off) or at least 1s"},
	} {
		if err := build(c.opts...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Through Settings, in both languages.
	s := plainSettings()
	s.HTTP.TLSClientCAFile = caFile
	for lang, want := range map[string]string{"": "HTTP_TLS_CLIENT_CA_FILE needs HTTP_TLS_CERT_FILE and HTTP_TLS_KEY_FILE", "es": "HTTP_TLS_CLIENT_CA_FILE necesita HTTP_TLS_CERT_FILE y HTTP_TLS_KEY_FILE"} {
		s.Language = lang
		if err := s.check(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no TLS (%q): %v", lang, err)
		}
	}
	s.Language = ""
	s.HTTP.TLSCertFile, s.HTTP.TLSKeyFile = certFile, keyFile
	s.HTTP.TLSClientAuth, s.HTTP.TLSClientCAReload = "optional", time.Minute
	st, err := resolve(s)
	if err != nil || st.clientCA != caFile || !st.clientAuthOptional || st.clientCAReload != time.Minute || st.clientCAReloadUnused {
		t.Errorf("%+v, %v", st, err)
	}
	srv, err := settingsServer(t, s)
	if err != nil || srv.clientCAs == nil || !srv.clientCAs.optional || srv.clientCAs.every != time.Minute {
		t.Fatalf("%v", err)
	}
	// A reload interval without a file works, with a warning.
	s = plainSettings()
	s.HTTP.TLSClientCAReload = time.Minute
	rec := &records{}
	if srv, err = settingsServer(t, s, WithLogger(slog.New(slog.NewTextHandler(rec, nil)))); err != nil || srv.clientCAs != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.logged(), "HTTP_TLS_CLIENT_CA_RELOAD has no effect without HTTP_TLS_CLIENT_CA_FILE") {
		t.Errorf("no warning:\n%s", rec.logged())
	}
}

// certRequest is a request for the handler as one of a connection that
// presented cert.
func certRequest(ca *testCA, cert *tls.Certificate, method, target string, header ...string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader("{}"))
	r.RemoteAddr = "198.51.100.7:4000"
	if cert != nil {
		r.TLS = ca.state(cert)
	} else {
		r.TLS = &tls.ConnectionState{HandshakeComplete: true, Version: tls.VersionTLS13}
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	return r
}

func serveRequest(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// A browser attaches the certificate to requests that another site starts:
// those that change something are refused.
func TestClientCertCrossSite(t *testing.T) {
	ca := newTestCA(t, "clients")
	alice := ca.client(t, "alice")
	v := newVault(t, "optional", 0, []*testCA{ca}, withCORS("https://app.example", "*"), withCORSPatterns("https://*.trusted.example"))
	h := v.srv.Handler()
	for _, c := range []struct {
		method, path string
		header       []string
		status       int
	}{
		{"POST", "/secrets", nil, 201},
		{"POST", "/secrets", []string{"Origin", "https://example.com"}, 201},     // the origin of the request
		{"POST", "/secrets", []string{"Origin", "https://EXAMPLE.com"}, 201},     // the origin of the request
		{"POST", "/secrets", []string{"Origin", "HTTPS://example.com"}, 201},     // the origin of the request
		{"POST", "/secrets", []string{"Origin", "https://example.com:443"}, 201}, // with its port written
		// The same name over another scheme or port is another origin: a
		// connection with a certificate is always https.
		{"POST", "/secrets", []string{"Origin", "http://example.com"}, 403},
		{"POST", "/secrets", []string{"Origin", "http://example.com:443"}, 403},
		{"POST", "/secrets", []string{"Origin", "ftp://example.com"}, 403},
		{"POST", "/secrets", []string{"Origin", "wss://example.com"}, 403},
		{"POST", "/secrets", []string{"Origin", "//example.com"}, 403},
		{"POST", "/secrets", []string{"Origin", "example.com"}, 403},
		{"POST", "/secrets", []string{"Origin", "https://example.com:8443"}, 403},
		{"POST", "/secrets", []string{"Origin", "https://example.com:80"}, 403},
		{"DELETE", "/secrets", []string{"Origin", "http://example.com"}, 403},
		{"POST", "/secrets", []string{"Origin", "https://app.example"}, 201}, // by name
		{"POST", "/secrets", []string{"Origin", "https://x.trusted.example"}, 201},
		{"POST", "/secrets", []string{"Origin", "https://evil.example"}, 403}, // only "*" allows it
		{"POST", "/secrets", []string{"Origin", "https://a.b.trusted.example"}, 403},
		{"POST", "/secrets", []string{"Origin", "https://example.com.evil.example"}, 403},
		{"POST", "/secrets", []string{"Origin", "null"}, 403},
		{"POST", "/secrets", []string{"Origin", ""}, 403},
		{"POST", "/secrets", []string{"Origin", "https://app.example", "Origin", "https://evil.example"}, 403},
		{"POST", "/secrets", []string{"Sec-Fetch-Site", "cross-site"}, 403},
		{"POST", "/secrets", []string{"Sec-Fetch-Site", "Cross-Site"}, 403},
		{"POST", "/secrets", []string{"Sec-Fetch-Site", "same-origin"}, 201},
		{"POST", "/secrets", []string{"Sec-Fetch-Site", "same-site"}, 201},
		{"POST", "/secrets", []string{"Sec-Fetch-Site", "none"}, 201},
		{"POST", "/secrets", []string{"Origin", "https://app.example", "Sec-Fetch-Site", "cross-site"}, 201},
		{"DELETE", "/secrets", []string{"Origin", "https://evil.example"}, 403},
		{"PUT", "/secrets", []string{"Origin", "https://evil.example"}, 403},
		{"PATCH", "/secrets", []string{"Origin", "https://evil.example"}, 403},
		// Reading is left to CORS, which sends no credentials header.
		{"GET", "/who", []string{"Origin", "https://evil.example"}, 200},
		{"HEAD", "/who", []string{"Origin", "https://evil.example"}, 200},
		{"GET", "/who", []string{"Sec-Fetch-Site", "cross-site"}, 200},
		{"OPTIONS", "/secrets", []string{"Origin", "https://evil.example", "Access-Control-Request-Method", "POST"}, 204},
	} {
		w := serveRequest(h, certRequest(ca, alice, c.method, c.path, c.header...))
		if w.Code != c.status {
			t.Errorf("%s %s %q: %d %s, want %d", c.method, c.path, c.header, w.Code, w.Body, c.status)
		}
		if c.status == 403 && !strings.Contains(w.Body.String(), `"code":"cors_origin_not_allowed"`) {
			t.Errorf("%s %s %q: %s", c.method, c.path, c.header, w.Body)
		}
		// The same request on a connection without a certificate is not
		// affected: there is nothing that the browser attached.
		if w := serveRequest(h, certRequest(ca, nil, c.method, c.path, c.header...)); c.status == 403 && w.Code == 403 {
			t.Errorf("without a certificate, %s %s %q: %d", c.method, c.path, c.header, w.Code)
		}
	}
	if !strings.Contains(serveRequest(h, certRequest(ca, alice, "POST", "/secrets")).Body.String(), "cert=alice") {
		t.Error("the handler does not see the certificate")
	}
	if v.runs.Load() == 0 {
		t.Fatal("no request ran")
	}
	// A refused request never reached the handler.
	before := v.runs.Load()
	serveRequest(h, certRequest(ca, alice, "POST", "/secrets", "Origin", "https://evil.example"))
	if v.runs.Load() != before {
		t.Error("a cross-site request ran")
	}
}

// An application that serves the handler behind its own TLS configuration,
// without HTTP_TLS_CLIENT_CA_FILE, keeps the behaviour of v1.2.0 for the
// connections with a certificate that it accepts.
func TestClientCertRulesNeedTheSetting(t *testing.T) {
	ca := newTestCA(t, "clients")
	alice := ca.client(t, "alice")
	store := &keyRecorder{IdempotencyStore: NewMemoryIdempotencyStore(0, 0)}
	srv, o := newOrders(t, WithIdempotency(store, 0), withCORS("*"))
	h := srv.Handler()
	r := certRequest(ca, alice, "POST", "/quotes", "Origin", "https://evil.example", "Idempotency-Key", "k")
	r.Header.Set("Content-Type", "application/json")
	if w := serveRequest(h, r); w.Code != 201 || o.runs.Load() != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got, want := store.last(), v111Key("anonymous:"+clientkey.Of("198.51.100.7"), "POST", "orders.quote", "k", nil); got != want {
		t.Errorf("key %q, want the one of v1.2.0 %q", got, want)
	}
	seen := ""
	var logs strings.Builder
	srv2, err := New(App{Manifest: []byte(testManifest), Routes: []Route{
		{ID: "items.get", Method: "GET", Path: "/items/{id}", Security: "apikey", Handle: func(http.ResponseWriter, *http.Request) error { return nil }},
		{ID: "items.list", Method: "GET", Path: "/items", Security: "none", Handle: func(_ http.ResponseWriter, r *http.Request) error {
			seen = certName(r.Context())
			return nil
		}},
	}}, WithLogger(jsonLogger(&logs)), withAPIKeys(testKey))
	if err != nil {
		t.Fatal(err)
	}
	serveRequest(srv2.Handler(), certRequest(ca, alice, "GET", "/items"))
	if seen != "none" || strings.Contains(logs.String(), "client_cert") {
		t.Errorf("ClientCertificate without the setting: %s\n%s", seen, logs.String())
	}
	// A WebSocket from another origin opens with "*", as it did.
	sockets, u, _ := socketServer(t, func(context.Context) (live.Socket[item, item], error) {
		return live.Socket[item, item]{Receive: func(context.Context, item) error { return nil }}, nil
	}, withCORS("*"))
	r = upgradeRequest("/items/desk", "Origin", "https://evil.example")
	r.TLS = ca.state(alice)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- serveRequest(sockets.Handler(), r) }()
	select {
	case conn := <-u.opened:
		close(conn.in)
		<-done
	case w := <-done:
		t.Errorf("a socket with a certificate that the server did not ask for: %d", w.Code)
	}
}

// A connection whose certificate stopped chaining to the authorities stays
// refused, also when its authority comes back: the client connects again.
func TestClientCARefusedConnectionStaysRefused(t *testing.T) {
	old, fresh := newTestCA(t, "old"), newTestCA(t, "new")
	alice := old.client(t, "alice")
	v := newVault(t, "optional", time.Hour, []*testCA{old})
	ca := v.srv.clientCAs
	conn := new(connTrust)
	conn.version.Store(ca.state.Load().version)
	r := certRequest(old, alice, "GET", "/who")
	r = r.WithContext(context.WithValue(r.Context(), connTrustKey{}, conn))
	other := certRequest(old, alice, "GET", "/who")
	other = other.WithContext(context.WithValue(other.Context(), connTrustKey{}, new(connTrust)))
	if !ca.trusts(r) {
		t.Fatal("refused before any change")
	}
	v.writeCAs(t, fresh)
	v.due()
	if ca.trusts(r) || !conn.denied.Load() {
		t.Fatal("trusted after its authority left the file")
	}
	v.writeCAs(t, fresh, old)
	v.due()
	if ca.trusts(r) {
		t.Error("trusted again without a new handshake")
	}
	// A connection that was not refused is verified against the new file.
	if !ca.trusts(other) {
		t.Error("a connection of an authority that is in the file is refused")
	}
	// Without the reload nothing is checked again.
	fixed := newVault(t, "optional", 0, []*testCA{fresh})
	if !fixed.srv.clientCAs.trusts(r) {
		t.Error("checked again without a reload interval")
	}
}

// Two holders of certificates behind one address that choose the same
// Idempotency-Key never share a stored response.
func TestClientCertIdempotencyKey(t *testing.T) {
	ca := newTestCA(t, "clients")
	alice, bob := ca.client(t, "alice"), ca.client(t, "bob")
	store := &keyRecorder{IdempotencyStore: NewMemoryIdempotencyStore(0, 0)}
	v := newVault(t, "optional", 0, []*testCA{ca}, WithIdempotency(store, 0))
	h := v.srv.Handler()
	post := func(cert *tls.Certificate, path string, header ...string) (string, bool, string) {
		t.Helper()
		w := serveRequest(h, certRequest(ca, cert, "POST", path, append([]string{"Idempotency-Key", "k-1", "Content-Type", "application/json"}, header...)...))
		if w.Code != 201 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w.Body.String(), w.Header().Get("Idempotent-Replayed") == "true", store.last()
	}
	first, replayed, aliceKey := post(alice, "/secrets")
	if first != "run=1 cert=alice" || replayed {
		t.Fatalf("first: %s %t", first, replayed)
	}
	second, replayed, bobKey := post(bob, "/secrets")
	if second != "run=2 cert=bob" || replayed {
		t.Errorf("another certificate got %q (replayed %t)", second, replayed)
	}
	if again, replayed, k := post(alice, "/secrets"); again != first || !replayed || k != aliceKey {
		t.Errorf("the retry of alice: %q %t", again, replayed)
	}
	third, replayed, plainKey := post(nil, "/secrets")
	if third != "run=3 cert=none" || replayed {
		t.Errorf("no certificate got %q (replayed %t)", third, replayed)
	}
	// Without a certificate the key is the one of v1.2.0; the certificate
	// changes the digest and never the scope, which is the caller's room in
	// the store.
	anonymous := "anonymous:" + clientkey.Of("198.51.100.7")
	if want := v111Key(anonymous, "POST", "vault.put", "k-1", nil); plainKey != want {
		t.Errorf("without a certificate: %q, want %q", plainKey, want)
	}
	if aliceKey == bobKey || aliceKey == plainKey || bobKey == plainKey || scopeOf(aliceKey) != scopeOf(plainKey) || scopeOf(bobKey) != scopeOf(plainKey) || len(aliceKey) != 64 {
		t.Errorf("keys %q %q %q", aliceKey, bobKey, plainKey)
	}
	// An authenticated caller is told apart already: its key ignores the
	// certificate and stays the one of v1.2.0.
	_, _, withCert := post(alice, "/keyed", "X-API-Key", testKey)
	_, replayed, without := post(nil, "/keyed", "X-API-Key", testKey)
	v.mu.Lock()
	caller := v.caller
	v.mu.Unlock()
	if want := v111Key(caller, "POST", "vault.keyed", "k-1", nil); caller == "" || withCert != want || without != want || !replayed {
		t.Errorf("authenticated (%s): %q and %q, want %q; replayed %t", caller, withCert, without, want, replayed)
	}
}

// A WebSocket handshake carries the certificate and has no preflight: "*"
// and patterns do not open it to another origin.
func TestClientCertSocketOrigin(t *testing.T) {
	ca := newTestCA(t, "clients")
	alice := ca.client(t, "alice")
	dir := t.TempDir()
	certFile, keyFile, caFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"), filepath.Join(dir, "ca.pem")
	writeCert(t, certFile, keyFile, 1, time.Now().Add(time.Hour))
	if err := os.WriteFile(caFile, ca.pem, 0o600); err != nil {
		t.Fatal(err)
	}
	var seen atomic.Value
	srv, u, _ := socketServer(t, func(ctx context.Context) (live.Socket[item, item], error) {
		seen.Store(certName(ctx))
		return live.Socket[item, item]{Receive: func(ctx context.Context, _ item) error {
			seen.Store("message:" + certName(ctx))
			return nil
		}}, nil
	}, withTLS(certFile, keyFile), withClientCA(caFile, "optional", 0), withCORS("*", "https://shop.example"), withCORSPatterns("https://*.trusted.example"))
	for _, c := range []struct {
		cert   *tls.Certificate
		origin string
		status int
	}{
		{alice, "", 101},
		{alice, "http://example.com", 101},
		{alice, "https://shop.example", 101},
		{alice, "https://evil.example", 403},
		{alice, "https://x.trusted.example", 403},
		{alice, "null", 403},
		{nil, "https://evil.example", 101},
		{nil, "https://x.trusted.example", 101},
	} {
		header := []string{}
		if c.origin != "" {
			header = append(header, "Origin", c.origin)
		}
		r := upgradeRequest("/items/desk", header...)
		if c.cert != nil {
			r.TLS = ca.state(c.cert)
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- serveRequest(srv.Handler(), r) }()
		var w *httptest.ResponseRecorder
		select {
		case conn := <-u.opened:
			if c.cert != nil {
				// Each message has the certificate of its connection.
				conn.in <- `{"id":"1","data":{"n":1}}`
				<-conn.out
				if got := seen.Load(); got != "message:alice" {
					t.Errorf("a message saw %v", got)
				}
			}
			close(conn.in)
			w = <-done
		case w = <-done:
		}
		if w.Code != c.status {
			t.Errorf("certificate %t, origin %q: %d, want %d", c.cert != nil, c.origin, w.Code, c.status)
		}
	}
}

// Without a reload interval the file is read once: the handshake keeps the
// authorities of the start, and the configuration has no callback.
func TestClientCAReadOnce(t *testing.T) {
	old, fresh := newTestCA(t, "old"), newTestCA(t, "new")
	v := newVault(t, "", 0, []*testCA{old}).serve(t)
	cfg := v.srv.tlsConfig()
	if cfg.GetConfigForClient != nil || cfg.ClientAuth != tls.VerifyClientCertIfGiven || cfg.ClientCAs == nil || cfg.SessionTicketsDisabled {
		t.Errorf("the configuration: %+v", cfg)
	}
	if hs := v.srv.httpServer(t.Context()); hs.ConnContext != nil {
		t.Error("connections are tracked without a reload")
	}
	alice, bob := old.client(t, "alice"), fresh.client(t, "bob")
	keep := v.client(t, alice, false)
	if a := v.get(t, keep, "/who"); a.status != 200 {
		t.Fatal(a)
	}
	v.writeCAs(t, fresh)
	v.due()
	if !v.refused(t, bob) {
		t.Error("a certificate of the new file was accepted without a reload")
	}
	for _, h2 := range []bool{false, true} {
		if a := v.get(t, v.client(t, alice, h2), "/who"); a.status != 200 || a.body != "cert=alice" {
			t.Errorf("the authority of the start: %+v", a)
		}
	}
	if a := v.get(t, keep, "/who"); a.status != 200 || !a.reused {
		t.Errorf("the open connection: %+v", a)
	}
	if strings.Contains(v.log.logged(), "client CA") {
		t.Errorf("the log:\n%s", v.log.logged())
	}
}

func TestClientCAReload(t *testing.T) {
	old, fresh := newTestCA(t, "old"), newTestCA(t, "new")
	v := newVault(t, "", time.Hour, []*testCA{old}).serve(t)
	alice, bob := old.client(t, "alice"), fresh.client(t, "bob")
	if !v.refused(t, bob) {
		t.Fatal("bob was accepted before the swap")
	}
	keep1, keep2 := v.client(t, alice, false), v.client(t, alice, true)
	for _, c := range []*http.Client{keep1, keep2} {
		if a := v.get(t, c, "/who"); a.status != 200 || a.body != "cert=alice" {
			t.Fatal(a)
		}
	}
	// A client that kept the session of its first connection.
	cached := v.tlsConfig(alice)
	cached.ClientSessionCache = tls.NewLRUClientSessionCache(8)
	resume := &http.Transport{TLSClientConfig: cached}
	defer resume.CloseIdleConnections()
	if a, err := v.do(&http.Client{Transport: resume, Timeout: 5 * time.Second}, "GET", "/who"); err != nil || a.status != 200 {
		t.Fatal(a, err)
	}
	resume.CloseIdleConnections()

	// The file is not read before its interval.
	v.writeCAs(t, fresh)
	if a := v.get(t, v.client(t, alice, false), "/who"); a.status != 200 {
		t.Errorf("before the interval: %+v", a)
	}
	if !v.refused(t, bob) {
		t.Error("the file was read before its interval")
	}

	v.due()
	// The request of an open connection checks the file itself, and the
	// connection ends: its certificate no longer chains to the authorities.
	a := v.get(t, keep1, "/who")
	if a.status != 403 || !strings.Contains(a.body, "client_certificate_required") || !a.close || !a.reused {
		t.Errorf("the connection opened before the swap (HTTP/1.1): %+v", a)
	}
	a = v.get(t, keep2, "/who")
	if a.status != 403 || !strings.Contains(a.body, "client_certificate_required") || !a.reused {
		t.Errorf("the connection opened before the swap (HTTP/2): %+v", a)
	}
	// The health checks still answer on it, without a certificate that counts.
	// New connections: the old authority fails the handshake, the new one works.
	if !v.refused(t, alice) {
		t.Error("the old authority is accepted after the swap")
	}
	for _, h2 := range []bool{false, true} {
		if a := v.get(t, v.client(t, bob, h2), "/who"); a.status != 200 || a.body != "cert=bob" {
			t.Errorf("the new authority (h2 %t): %+v", h2, a)
		}
	}
	// No session is resumed: the cached one does not skip the verification.
	if a, err := v.do(&http.Client{Transport: resume, Timeout: 5 * time.Second}, "GET", "/who"); err == nil {
		t.Errorf("a resumed session was accepted: %+v", a)
	}
	logged := v.log.logged()
	if strings.Count(logged, `"msg":"dovela: client CA reloaded"`) != 1 || !strings.Contains(logged, `"certificates":1`) || !strings.Contains(logged, `"level":"INFO","msg":"dovela: client CA reloaded"`) {
		t.Errorf("the log:\n%s", logged)
	}
	if strings.Contains(logged, "reloading the client CA failed") {
		t.Errorf("a failure was logged:\n%s", logged)
	}
}

// A reload that keeps the authority of an open connection leaves it open,
// also when the certificate came with an intermediate.
func TestClientCAReloadKeepsTrusted(t *testing.T) {
	root, other := newTestCA(t, "root"), newTestCA(t, "other")
	inter := newTestCA(t, "intermediate", root)
	leaf := inter.client(t, "alice")
	leaf.Certificate = append(leaf.Certificate, inter.der)
	v := newVault(t, "", time.Hour, []*testCA{root}).serve(t)
	for _, h2 := range []bool{false, true} {
		keep := v.client(t, leaf, h2)
		if a := v.get(t, keep, "/who"); a.status != 200 || a.body != "cert=alice" {
			t.Fatal(a)
		}
		for i, cas := range [][]*testCA{{root, other}, {other, root}, {root}} {
			v.writeCAs(t, cas...)
			v.due()
			if a := v.get(t, keep, "/who"); a.status != 200 || !a.reused {
				t.Errorf("h2 %t, reload %d: %+v", h2, i, a)
			}
		}
	}
	if n := strings.Count(v.log.logged(), "client CA reloaded"); n != 6 {
		t.Errorf("%d reloads:\n%s", n, v.log.logged())
	}
	// Once refused, a connection stays refused when the authority returns.
	keep := v.client(t, leaf, false)
	v.get(t, keep, "/who")
	v.writeCAs(t, other)
	v.due()
	tr := keep.Transport.(*http.Transport)
	tr.DisableKeepAlives = false
	if a := v.get(t, keep, "/who"); a.status != 403 {
		t.Errorf("after the authority left: %+v", a)
	}
}

// An open event stream ends when the authority of its certificate leaves.
func TestClientCAReloadEndsStreams(t *testing.T) {
	old, fresh := newTestCA(t, "old"), newTestCA(t, "new")
	dir := t.TempDir()
	certFile, keyFile, caFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"), filepath.Join(dir, "ca.pem")
	server := writeCert(t, certFile, keyFile, 1, time.Now().Add(time.Hour))
	if err := os.WriteFile(caFile, old.pem, 0o600); err != nil {
		t.Fatal(err)
	}
	srv, rec := streamServer(t, forever(1), tune(func(s *streamSettings) { s.recheck = 30 * time.Millisecond }),
		withTLS(certFile, keyFile), withClientCA(caFile, "optional", time.Hour))
	addr := serveOn(t, srv)
	pool := x509.NewCertPool()
	pool.AddCert(server)
	watch := func(cert *tls.Certificate, h2 bool) *bufio.Reader {
		t.Helper()
		tr := &http.Transport{TLSClientConfig: insist(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, cert), ForceAttemptHTTP2: h2}
		t.Cleanup(tr.CloseIdleConnections)
		req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://"+addr+"/items/events", nil)
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		r := bufio.NewReader(resp.Body)
		block(t, r)
		block(t, r)
		return r
	}
	with1, with2, without := watch(old.client(t, "alice"), false), watch(old.client(t, "carol"), true), watch(nil, false)
	time.Sleep(100 * time.Millisecond) // rechecks with the authority in place end nothing
	rec.mu.Lock()
	early := len(rec.ended)
	rec.mu.Unlock()
	if early != 0 {
		t.Fatalf("%d streams ended with their authority in place", early)
	}
	if err := os.WriteFile(caFile, fresh.pem, 0o600); err != nil {
		t.Fatal(err)
	}
	srv.clientCAs.next.Store(0)
	for _, r := range []*bufio.Reader{with1, with2} {
		if b := block(t, r); !strings.HasPrefix(b, "event: dovela.problem\n") || !strings.Contains(b, `"status":403`) || !strings.Contains(b, "client_certificate_required") {
			t.Error(b)
		}
		if e := rec.reason(t); e.Reason != "credentials" {
			t.Errorf("%+v", e)
		}
	}
	// The stream of a connection without a certificate goes on.
	time.Sleep(100 * time.Millisecond)
	rec.mu.Lock()
	ended := len(rec.ended)
	rec.mu.Unlock()
	if ended != 0 {
		t.Errorf("the stream without a certificate ended")
	}
	_ = without
}

// A file that cannot be used keeps the authorities in use, and says so
// without its contents: at once, then again while it stays wrong.
// The file is read by one check at a time: while a read does not return, the
// checks after it go on with the authorities in use and do not wait.
func TestClientCAReloadOneReaderAtATime(t *testing.T) {
	old, fresh := newTestCA(t, "old"), newTestCA(t, "new")
	v := newVault(t, "", time.Hour, []*testCA{old}).serve(t)
	ca := v.srv.clientCAs
	v.writeCAs(t, fresh)
	ca.reading.Store(true) // a read in progress
	done := make(chan struct{})
	go func() {
		defer close(done)
		ca.reload()
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a check waits for the read in progress")
	}
	if got := ca.state.Load().version; got != 1 {
		t.Fatalf("version %d: two checks read the file at once", got)
	}
	ca.reading.Store(false)
	ca.reload()
	if got := ca.state.Load().version; got != 2 || ca.reading.Load() {
		t.Errorf("version %d after the read ended, reading %t", got, ca.reading.Load())
	}
}

func TestClientCAReloadBadFiles(t *testing.T) {
	old, fresh := newTestCA(t, "old"), newTestCA(t, "new")
	v := newVault(t, "", time.Hour, []*testCA{old}).serve(t)
	alice := old.client(t, "alice")
	ca := v.srv.clientCAs
	failures := func() int {
		return strings.Count(v.log.logged(), `"msg":"dovela: reloading the client CA failed; the current one stays in use"`)
	}
	check := func(name string, want int) {
		t.Helper()
		v.due()
		if a := v.get(t, v.client(t, alice, false), "/who"); a.status != 200 || a.body != "cert=alice" {
			t.Fatalf("%s: the authorities in use were lost: %+v", name, a)
		}
		if got := failures(); got != want {
			t.Fatalf("%s: %d failures logged, want %d:\n%s", name, got, want, v.log.logged())
		}
	}
	keyPEM, _ := os.ReadFile(v.key)
	n := 0
	for _, c := range []struct {
		name    string
		content []byte
	}{
		{"empty", nil},
		{"garbage", []byte("SECRET-MARKER is not a certificate")},
		{"a key", keyPEM},
		{"cut inside a block", fresh.pem[:len(fresh.pem)/2]},
		{"a second block cut", append(slices.Clone(fresh.pem), fresh.pem[:len(fresh.pem)-20]...)},
		{"a block that is no certificate", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("SECRET-MARKER")})},
		{"one good, one bad", append(slices.Clone(fresh.pem), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("SECRET-MARKER")})...)},
		{"over 1 MiB", append(slices.Clone(fresh.pem), []byte(strings.Repeat("# SECRET-MARKER\n", maxCABytes/16))...)},
	} {
		v.write(t, c.content)
		n++
		check(c.name, n) // a version not seen before is logged at once
		check(c.name, n) // and not again at every check
		check(c.name, n)
	}
	// While the file stays wrong, the line comes back after the interval.
	ca.mu.Lock()
	ca.lastErr = time.Now().Add(-caErrorEvery - time.Second)
	ca.mu.Unlock()
	n++
	check("after the repeat interval", n)
	check("after the repeat interval", n)
	// A file that is gone: another reason, said at once and then as rarely.
	if err := os.Remove(v.caFile); err != nil {
		t.Fatal(err)
	}
	n++
	check("missing", n)
	check("missing", n)
	ca.mu.Lock()
	ca.lastErr = time.Now().Add(-ca.repeat - time.Second)
	ca.mu.Unlock()
	n++
	check("missing, after the repeat interval", n)
	logged := v.log.logged()
	if strings.Contains(logged, "SECRET-MARKER") || strings.Contains(logged, "BEGIN") || strings.Contains(logged, "client CA reloaded") {
		t.Errorf("the log:\n%s", logged)
	}
	for _, rec := range logRecords(t, logged) {
		if rec["msg"] == "dovela: reloading the client CA failed; the current one stays in use" && (rec["level"] != "ERROR" || rec["file"] != v.caFile || rec["error"] == "") {
			t.Errorf("%v", rec)
		}
	}
	// The file of the start again: nothing to say. Then a good new one.
	v.writeCAs(t, old)
	check("the first file again", n)
	v.writeCAs(t, old, fresh)
	check("a good file", n)
	if a := v.get(t, v.client(t, fresh.client(t, "bob"), false), "/who"); a.status != 200 {
		t.Errorf("the new authority: %+v", a)
	}
	if !strings.Contains(v.log.logged(), `"certificates":2`) {
		t.Errorf("the log:\n%s", v.log.logged())
	}
}

// What a client negotiates is the same with and without client
// certificates, and with and without their reload: the protocol, the oldest
// TLS version, the cipher suites and the certificate of the server.
func TestClientCAKeepsTLSParameters(t *testing.T) {
	ca := newTestCA(t, "clients")
	for name, build := range map[string]func() *vault{
		"read once": func() *vault { return newVault(t, "optional", 0, []*testCA{ca}) },
		"reloaded":  func() *vault { return newVault(t, "optional", time.Hour, []*testCA{ca}) },
	} {
		v := build().serve(t)
		outer := v.srv.tlsConfig()
		inner := outer
		if name == "reloaded" {
			if outer.GetConfigForClient == nil || !outer.SessionTicketsDisabled || outer.ClientCAs == nil || outer.ClientAuth != tls.VerifyClientCertIfGiven {
				t.Fatalf("%s: the outer configuration: %+v", name, outer)
			}
			var err error
			if inner, err = outer.GetConfigForClient(&tls.ClientHelloInfo{}); err != nil || inner == nil {
				t.Fatalf("%s: %v", name, err)
			}
			if again, _ := outer.GetConfigForClient(&tls.ClientHelloInfo{}); again != inner {
				t.Errorf("%s: the configuration is built at every handshake", name)
			}
			if inner.GetConfigForClient != nil || !inner.SessionTicketsDisabled || !slices.Equal(inner.NextProtos, []string{"h2", "http/1.1"}) {
				t.Errorf("%s: the inner configuration: %+v", name, inner)
			}
		}
		if inner.MinVersion != tls.VersionTLS12 || !slices.Equal(inner.CipherSuites, tlsCipherSuites) || inner.GetCertificate == nil ||
			inner.ClientAuth != tls.VerifyClientCertIfGiven || inner.ClientCAs == nil || inner.MaxVersion != 0 || len(inner.Certificates) != 0 {
			t.Errorf("%s: the configuration of a handshake: %+v", name, inner)
		}
		cfg := v.tlsConfig(ca.client(t, "alice"))
		cfg.NextProtos = []string{"h2", "http/1.1"}
		conn, err := tls.Dial("tcp", v.addr, cfg)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		state := conn.ConnectionState()
		_ = conn.Close()
		if state.NegotiatedProtocol != "h2" || state.Version != tls.VersionTLS13 || state.PeerCertificates[0].SerialNumber.Int64() != 1 {
			t.Errorf("%s: protocol %q, version %x", name, state.NegotiatedProtocol, state.Version)
		}
		// #nosec G402 -- the test checks that these are refused.
		old := v.tlsConfig(nil)
		old.MinVersion, old.MaxVersion = tls.VersionTLS10, tls.VersionTLS11
		cbc := v.tlsConfig(nil)
		cbc.MaxVersion, cbc.CipherSuites = tls.VersionTLS12, []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA}
		for what, c := range map[string]*tls.Config{"TLS 1.1": old, "CBC": cbc} {
			if conn, err := tls.Dial("tcp", v.addr, c); err == nil {
				_ = conn.Close()
				t.Errorf("%s: %s accepted", name, what)
			}
		}
		tls12 := v.tlsConfig(ca.client(t, "alice"))
		tls12.MaxVersion = tls.VersionTLS12
		conn, err = tls.Dial("tcp", v.addr, tls12)
		if err != nil {
			t.Fatalf("%s: TLS 1.2: %v", name, err)
		}
		if suite := conn.ConnectionState().CipherSuite; !slices.Contains(tlsCipherSuites, suite) {
			t.Errorf("%s: cipher suite %x", name, suite)
		}
		_ = conn.Close()
		// A renewed certificate of the server is served all the same.
		writeCert(t, v.cert, v.key, 2, time.Now().Add(5*24*time.Hour))
		v.srv.certs.next.Store(0)
		renewed := v.tlsConfig(nil)
		renewed.InsecureSkipVerify = true // #nosec G402 -- the test reads the certificate served
		for range 2 {
			conn, err = tls.Dial("tcp", v.addr, renewed)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			state = conn.ConnectionState()
			_ = conn.Close()
		}
		if state.PeerCertificates[0].SerialNumber.Int64() != 2 {
			t.Errorf("%s: the renewed certificate is not served", name)
		}
	}
}

// Without a client CA, the TLS configuration asks clients for nothing.
func TestNoClientCA(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	writeCert(t, certFile, keyFile, 1, time.Now().Add(time.Hour))
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withTLS(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	cfg := srv.tlsConfig()
	if cfg.ClientAuth != tls.NoClientCert || cfg.ClientCAs != nil || cfg.GetConfigForClient != nil || cfg.SessionTicketsDisabled || srv.clientCAs != nil {
		t.Errorf("%+v", cfg)
	}
	if hs := srv.httpServer(t.Context()); hs.ConnContext != nil {
		t.Error("connections are tracked")
	}
}

func TestParseCAs(t *testing.T) {
	a, b := newTestCA(t, "a"), newTestCA(t, "b")
	key := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: []byte("not a key")})
	join := func(parts ...[]byte) []byte { return slices.Concat(parts...) }
	for name, c := range map[string]struct {
		in []byte
		n  int
	}{
		"one":            {a.pem, 1},
		"two":            {join(a.pem, b.pem), 2},
		"the same twice": {join(a.pem, a.pem), 2},
		"comments":       {join([]byte("# clients\n"), a.pem, []byte("\n# partners\n"), b.pem, []byte("# end\n")), 2},
		"CRLF":           {[]byte(strings.ReplaceAll(string(a.pem), "\n", "\r\n")), 1},
		"another block":  {join(key, a.pem), 1},
		"no line break":  {a.pem[:len(a.pem)-1], 1},
		"a leaf":         {pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.client(t, "leaf").Certificate[0]}), 1},
	} {
		pool, n, err := parseCAs(c.in)
		if err != nil || n != c.n || pool == nil {
			t.Errorf("%s: %d, %v", name, n, err)
		}
	}
	for name, in := range map[string][]byte{
		"empty":             nil,
		"spaces":            []byte(" \n\t\n"),
		"garbage":           []byte("SECRET-MARKER"),
		"only a key":        key,
		"DER":               a.der,
		"cut":               a.pem[:len(a.pem)/2],
		"cut in the footer": a.pem[:len(a.pem)-12],
		"second cut":        join(a.pem, b.pem[:len(b.pem)/2]),
		"second header":     join(a.pem, []byte("-----BEGIN CERTIFICATE-----\n")),
		"second BEGIN only": join(a.pem, []byte("-----BEGIN")),
		"bad certificate":   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("SECRET-MARKER")}),
		"good then bad":     join(a.pem, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.der[:len(a.der)-3]})),
		"bad then good":     join(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1, 2, 3}}), a.pem),
		"wrong type name":   pem.EncodeToMemory(&pem.Block{Type: "TRUSTED CERTIFICATE", Bytes: a.der}),
	} {
		pool, n, err := parseCAs(in)
		if err == nil || pool != nil || n != 0 {
			t.Errorf("%s: accepted with %d certificates", name, n)
		} else if strings.Contains(err.Error(), "SECRET-MARKER") || strings.Contains(err.Error(), "BEGIN") {
			t.Errorf("%s: the error holds contents of the file: %v", name, err)
		}
	}
}

func FuzzParseCAs(f *testing.F) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		f.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fuzz"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		f.Fatal(err)
	}
	good := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	for _, s := range [][]byte{good, good[:len(good)/2], append(slices.Clone(good), good...), []byte("-----BEGIN CERTIFICATE-----\n-----END CERTIFICATE-----\n"), nil, []byte("-----BEGIN")} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		pool, n, err := parseCAs(b)
		if (err == nil) != (pool != nil) || (err == nil) != (n > 0) {
			t.Fatalf("pool %t, %d certificates, error %v", pool != nil, n, err)
		}
		if err == nil && strings.Contains(string(b[strings.LastIndex(string(b), "-----END")+1:]), "-----BEGIN") {
			t.Fatalf("accepted a file that ends inside a block")
		}
	})
}

// Handshakes and requests while the file changes: for the race detector, and
// no request is ever answered with the certificate of an authority that the
// file in use does not hold... which a client can tell by its own answer.
func TestClientCAReloadConcurrently(t *testing.T) {
	old, fresh := newTestCA(t, "old"), newTestCA(t, "new")
	v := newVault(t, "", time.Second, []*testCA{old, fresh})
	v.srv.clientCAs.every = time.Millisecond // before any connection
	v.due()
	v.serve(t)
	alice, bob := old.client(t, "alice"), fresh.client(t, "bob")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var served, denied atomic.Int64
	for i := range 8 {
		cert, name := alice, "cert=alice"
		if i%2 == 1 {
			cert, name = bob, "cert=bob"
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				c := v.client(t, cert, i%4 < 2)
				for range 5 {
					a, err := v.do(c, "GET", "/who")
					switch {
					case err != nil:
						denied.Add(1) // the handshake of a client whose authority is out
					case a.status == 200 && a.body == name:
						served.Add(1)
					case a.status == 403 && strings.Contains(a.body, "client_certificate_required"):
						denied.Add(1)
					default:
						t.Errorf("%d %s", a.status, a.body)
					}
				}
				c.CloseIdleConnections()
			}
		}()
	}
	for i := range 60 {
		switch i % 3 {
		case 0:
			v.writeCAs(t, old)
		case 1:
			v.writeCAs(t, fresh)
		case 2:
			v.writeCAs(t, old, fresh)
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	if served.Load() == 0 || denied.Load() == 0 {
		t.Errorf("%d served, %d denied", served.Load(), denied.Load())
	}
	if strings.Contains(v.log.logged(), "reloading the client CA failed") {
		t.Errorf("a failure was logged:\n%s", v.log.logged())
	}
}
