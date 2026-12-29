package grpcdovela

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	healthgrpc "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/LautaroTiamat/dovela"
)

// logBook keeps what a logger writes.
type logBook struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBook) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBook) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *logBook) count(text string) int { return strings.Count(b.String(), text) }

func (b *logBook) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// mtls is a server with a certificate and two authorities of client
// certificates, each with the client certificate that it signs: the file of
// the client CA starts with the first.
type mtls struct {
	t                *testing.T
	cert, key, ca    string
	roots            *x509.CertPool
	first, second    tls.Certificate
	firstCA, otherCA []byte
}

func newMTLS(t *testing.T) *mtls {
	t.Helper()
	dir := t.TempDir()
	m := &mtls{t: t, roots: x509.NewCertPool()}
	m.cert, m.key = writeCert(t, dir, "server")
	b, err := os.ReadFile(m.cert)
	if err != nil {
		t.Fatal(err)
	}
	m.roots.AppendCertsFromPEM(b)
	load := func(name string) (tls.Certificate, []byte) {
		c, k := writeCert(t, dir, name)
		pair, err := tls.LoadX509KeyPair(c, k)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(c)
		if err != nil {
			t.Fatal(err)
		}
		return pair, b
	}
	m.first, m.firstCA = load("first")
	m.second, m.otherCA = load("second")
	m.ca = filepath.Join(dir, "clients.pem")
	m.write(m.firstCA)
	return m
}

// write replaces the CA file as an operator does: whole, with a rename.
func (m *mtls) write(b []byte) {
	m.t.Helper()
	tmp := m.ca + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		m.t.Fatal(err)
	}
	if err := os.Rename(tmp, m.ca); err != nil {
		m.t.Fatal(err)
	}
}

func (m *mtls) settings(reload time.Duration) Settings {
	return Settings{Port: 1, TLSCertFile: m.cert, TLSKeyFile: m.key, ClientCAFile: m.ca, ClientCAReload: reload}
}

// client is the TLS configuration of a client with certificate c.
func (m *mtls) client(c tls.Certificate) *tls.Config {
	return &tls.Config{RootCAs: m.roots, ServerName: "localhost", Certificates: []tls.Certificate{c}}
}

// serve starts a transport with settings s on a TCP port and returns its
// address.
func (m *mtls) serve(s Settings, log *slog.Logger) (*Transport, string) {
	m.t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		m.t.Fatal(err)
	}
	tr, err := New(s, WithListener(lis), WithLogger(log))
	if err != nil {
		m.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- tr.Serve(context.Background(), shopServer(m.t)) }()
	m.t.Cleanup(func() {
		_ = tr.Shutdown(context.Background())
		if err := <-done; err != nil {
			m.t.Errorf("serve: %v", err)
		}
	})
	waitServing(m.t, tr)
	return tr, lis.Addr().String()
}

// dial opens a client for addr. With TLS 1.3 a client learns that its
// certificate was refused only when it reads, so each attempt is a call.
func (m *mtls) dial(addr string, cfg *tls.Config) *grpc.ClientConn {
	m.t.Helper()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
	if err != nil {
		m.t.Fatal(err)
	}
	m.t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func check(t *testing.T, conn *grpc.ClientConn) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err := healthgrpc.NewHealthClient(conn).Check(ctx, &healthgrpc.HealthCheckRequest{})
	return err
}

// attempt makes one call on a connection of its own.
func (m *mtls) attempt(addr string, cfg *tls.Config) error {
	m.t.Helper()
	conn := m.dial(addr, cfg)
	defer conn.Close()
	return check(m.t, conn)
}

// Without GRPC_CLIENT_CA_RELOAD the file is read once, as in v1.2.0: the
// configuration, the keepalive parameters and who can connect do not change
// when the file does.
func TestClientCANotReloadedByDefault(t *testing.T) {
	m := newMTLS(t)
	cfg, err := tlsConfig(m.settings(0), quiet())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GetConfigForClient != nil || cfg.SessionTicketsDisabled || cfg.ClientAuth != tls.RequireAndVerifyClientCert || cfg.ClientCAs == nil {
		t.Fatalf("the configuration is not the one of v1.2.0: %+v", cfg)
	}
	tr, addr := m.serve(m.settings(0), quiet())
	if got := tr.keepalive(); got != (keepalive.ServerParameters{MaxConnectionIdle: 5 * time.Minute}) || tr.reloadsCAs {
		t.Fatalf("keepalive %+v", got)
	}
	if err := m.attempt(addr, m.client(m.first)); err != nil {
		t.Fatalf("the first authority: %v", err)
	}
	m.write(m.otherCA)
	time.Sleep(50 * time.Millisecond)
	if err := m.attempt(addr, m.client(m.first)); err != nil {
		t.Errorf("the first authority after the file changed: %v", err)
	}
	if err := m.attempt(addr, m.client(m.second)); status.Code(err) != codes.Unavailable {
		t.Errorf("the second authority was accepted without a reload: %v", err)
	}
}

// With the reload, a new connection is verified against the file as it is
// when the client connects. A connection that is open stays open.
func TestClientCAReload(t *testing.T) {
	m := newMTLS(t)
	var book logBook
	tr, addr := m.serve(m.settings(time.Second), book.logger())
	if got := tr.keepalive(); !tr.reloadsCAs || got != (keepalive.ServerParameters{MaxConnectionIdle: 5 * time.Minute, MaxConnectionAge: time.Hour, MaxConnectionAgeGrace: 30 * time.Second}) {
		t.Fatalf("keepalive %+v", got)
	}
	resuming := m.client(m.first)
	resuming.ClientSessionCache = tls.NewLRUClientSessionCache(8)
	open := m.dial(addr, m.client(m.first))
	for name, cfg := range map[string]*tls.Config{"first": m.client(m.first), "with a session cache": resuming} {
		if err := m.attempt(addr, cfg); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := check(t, open); err != nil {
		t.Fatal(err)
	}
	if err := m.attempt(addr, m.client(m.second)); status.Code(err) != codes.Unavailable {
		t.Fatalf("the second authority before the change: %v", err)
	}

	m.write(m.otherCA)
	time.Sleep(1100 * time.Millisecond)
	// Handshakes in parallel with the reload (for the race detector).
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := m.attempt(addr, m.client(m.second)); err != nil {
				t.Errorf("the second authority after the change: %v", err)
			}
		})
	}
	wg.Wait()
	if err := m.attempt(addr, m.client(m.first)); status.Code(err) != codes.Unavailable {
		t.Errorf("the first authority after the change: %v", err)
	}
	// A session of before the change is not resumed.
	if err := m.attempt(addr, resuming); status.Code(err) != codes.Unavailable {
		t.Errorf("a client with a session cache after the change: %v", err)
	}
	// The connection opened before is not verified again; its age bounds it.
	if err := check(t, open); err != nil {
		t.Errorf("the open connection: %v", err)
	}
	if n := book.count("grpcdovela: client CA reloaded"); n != 1 || !strings.Contains(book.String(), "certificates=1") {
		t.Errorf("%d reloads logged:\n%s", n, book.String())
	}
}

// With the reload, connections are closed after their age: the client of a
// removed authority cannot connect again.
func TestClientCAReloadClosesOldConnections(t *testing.T) {
	age, grace := clientCAConnAge, clientCAConnGrace
	clientCAConnAge, clientCAConnGrace = 300*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { clientCAConnAge, clientCAConnGrace = age, grace })
	m := newMTLS(t)
	_, addr := m.serve(m.settings(time.Second), quiet())
	conn := m.dial(addr, m.client(m.first))
	if err := check(t, conn); err != nil {
		t.Fatal(err)
	}
	m.write(m.otherCA)
	// Past the interval of the reload, and the age and the grace of the
	// connection (gRPC adds up to 10 % to the age).
	time.Sleep(2 * time.Second)
	if err := check(t, conn); status.Code(err) != codes.Unavailable {
		t.Fatalf("the connection of a removed authority still works: %v", err)
	}
}

// A file that cannot be used keeps the authorities in use, and says so: once
// for each version, and again after a time while it stays.
func TestClientCAReloadKeepsOnBadFile(t *testing.T) {
	m := newMTLS(t)
	var book logBook
	base, err := tlsConfig(m.settings(0), quiet())
	if err != nil {
		t.Fatal(err)
	}
	c := newClientCAs(m.ca, 0, book.logger(), base, m.firstCA, base.ClientCAs)
	get := func() *x509.CertPool {
		t.Helper()
		cfg, err := c.config(nil)
		if err != nil || cfg == nil || cfg.ClientCAs == nil {
			t.Fatalf("config: %v %v", cfg, err)
		}
		return cfg.ClientCAs
	}
	const failed = "grpcdovela: reloading the client CA failed; the current one stays in use"
	first := get()
	if first != base.ClientCAs || book.String() != "" {
		t.Fatalf("the first version: %s", book.String())
	}
	half := append(append([]byte{}, m.firstCA...), m.otherCA[:len(m.otherCA)/2]...)
	logged := 0
	for _, bad := range []struct {
		name  string
		write func()
		why   string
	}{
		{"empty", func() { m.write(nil) }, "no PEM certificate"},
		{"garbage", func() { m.write([]byte("TOP-SECRET-CONTENTS")) }, "no PEM certificate"},
		{"cut inside a block", func() { m.write(half) }, "not complete"},
		{"a certificate that does not parse", func() {
			m.write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("TOP-SECRET-CONTENTS")}))
		}, "certificate 1 of the file cannot be read"},
		{"missing", func() { _ = os.Remove(m.ca) }, "clients.pem"},
		{"over 1 MiB", func() { m.write(append(bytes.Repeat([]byte("#\n"), maxClientCABytes/2), m.otherCA...)) }, "over 1 MiB"},
	} {
		bad.write()
		for range 3 {
			if get() != first {
				t.Fatalf("%s: the authorities changed", bad.name)
			}
		}
		logged++
		if n := book.count(failed); n != logged || !strings.Contains(book.String()[strings.LastIndex(book.String(), failed):], bad.why) {
			t.Fatalf("%s: logged %d times, want %d:\n%s", bad.name, n, logged, book.String())
		}
	}
	// While the bad file stays, the error is repeated after a time.
	c.mu.Lock()
	c.logged = c.logged.Add(-clientCALogEvery)
	c.mu.Unlock()
	get()
	get()
	if n := book.count(failed); n != logged+1 {
		t.Fatalf("after the repeat time: logged %d times, want %d", n, logged+1)
	}
	if s := book.String(); strings.Contains(s, "TOP-SECRET") || strings.Contains(s, "level=INFO") || strings.Count(s, "level=ERROR") != logged+1 {
		t.Fatalf("the log:\n%s", s)
	}
	// The version in use, back on disk, is not an event.
	m.write(m.firstCA)
	if get() != first || book.count(failed) != logged+1 || book.count("reloaded") != 0 {
		t.Fatalf("the version in use came back:\n%s", book.String())
	}
	// A refused version is tried again when it comes back after another.
	m.write(nil)
	get()
	if n := book.count(failed); n != logged+2 {
		t.Fatalf("a refused version after a good one: logged %d times", n)
	}
	// The next good version is used at once.
	m.write(append(append([]byte("# two authorities\n"), m.firstCA...), m.otherCA...))
	second := get()
	if second == first || !strings.Contains(book.String(), "certificates=2") || book.count("grpcdovela: client CA reloaded") != 1 {
		t.Fatalf("the new version:\n%s", book.String())
	}
	if get() != second {
		t.Fatal("the configuration is not cached")
	}
}

// The configuration of a handshake with the reload is the one of the server:
// the same version floor, the same suites, the same certificate, also after
// the certificate is renewed.
func TestClientCAConfigInheritsBase(t *testing.T) {
	old := certReloadEvery
	certReloadEvery = 0
	t.Cleanup(func() { certReloadEvery = old })
	m := newMTLS(t)
	plain, err := tlsConfig(m.settings(0), quiet())
	if err != nil {
		t.Fatal(err)
	}
	reloading, err := tlsConfig(m.settings(time.Second), quiet())
	if err != nil {
		t.Fatal(err)
	}
	if reloading.GetConfigForClient == nil || reloading.ClientCAs == nil || reloading.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatal("the outer configuration does not require client certificates")
	}
	inner, err := reloading.GetConfigForClient(nil)
	if err != nil || inner == nil {
		t.Fatalf("GetConfigForClient: %v %v", inner, err)
	}
	if inner.GetConfigForClient != nil || !inner.SessionTicketsDisabled || inner.ClientCAs != reloading.ClientCAs ||
		inner.ClientAuth != plain.ClientAuth || inner.MinVersion != plain.MinVersion || inner.GetCertificate == nil ||
		len(inner.CipherSuites) != len(plain.CipherSuites) || len(inner.NextProtos) != len(plain.NextProtos) {
		t.Fatalf("the configuration of a handshake: %+v", inner)
	}

	// The same through the credentials that gRPC uses, which add their
	// defaults to the configuration that the callback returns.
	handshake := func(server *tls.Config, client *tls.Config) (tls.ConnectionState, string, error) {
		t.Helper()
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		type result struct {
			info credentials.AuthInfo
			err  error
		}
		done := make(chan result, 1)
		go func() {
			_ = b.SetDeadline(time.Now().Add(10 * time.Second))
			_, info, err := credentials.NewTLS(server).ServerHandshake(b)
			done <- result{info, err}
		}()
		_ = a.SetDeadline(time.Now().Add(10 * time.Second))
		conn := tls.Client(a, client)
		cerr := conn.Handshake()
		if cerr == nil {
			// With TLS 1.3 the server's verdict arrives with the first read.
			_ = a.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			if _, err := conn.Read(make([]byte, 1)); err != nil && !os.IsTimeout(err) {
				cerr = err
			}
		}
		r := <-done
		if r.err != nil {
			return tls.ConnectionState{}, "", r.err
		}
		if cerr != nil {
			return tls.ConnectionState{}, "", cerr
		}
		return r.info.(credentials.TLSInfo).State, conn.ConnectionState().PeerCertificates[0].Subject.CommonName, nil
	}
	client := func(change func(*tls.Config)) *tls.Config {
		cfg := m.client(m.first)
		cfg.NextProtos = []string{"h2"}
		if change != nil {
			change(cfg)
		}
		return cfg
	}
	compare := func(name string, change func(*tls.Config)) {
		t.Helper()
		want, wantCN, wantErr := handshake(plain, client(change))
		got, gotCN, gotErr := handshake(reloading, client(change))
		if (wantErr == nil) != (gotErr == nil) {
			t.Fatalf("%s: without the reload %v, with it %v", name, wantErr, gotErr)
		}
		if got.Version != want.Version || got.CipherSuite != want.CipherSuite || got.NegotiatedProtocol != want.NegotiatedProtocol || gotCN != wantCN || got.DidResume {
			t.Errorf("%s: version %x/%x suite %x/%x protocol %q/%q certificate %q/%q", name, got.Version, want.Version, got.CipherSuite, want.CipherSuite,
				got.NegotiatedProtocol, want.NegotiatedProtocol, gotCN, wantCN)
		}
		if wantErr == nil && (len(got.PeerCertificates) != 1 || len(got.VerifiedChains) == 0) {
			t.Errorf("%s: the client certificate was not verified", name)
		}
	}
	compare("defaults", nil)
	compare("TLS 1.2", func(c *tls.Config) { c.MaxVersion = tls.VersionTLS12 })
	compare("TLS 1.1 is under the floor", func(c *tls.Config) { c.MinVersion, c.MaxVersion = tls.VersionTLS10, tls.VersionTLS11 })
	compare("another authority", func(c *tls.Config) { c.Certificates = []tls.Certificate{m.second} })
	compare("no client certificate", func(c *tls.Config) { c.Certificates = nil })
	if _, _, err := handshake(reloading, client(func(c *tls.Config) { c.MinVersion, c.MaxVersion = tls.VersionTLS10, tls.VersionTLS11 })); err == nil {
		t.Error("TLS 1.1 accepted")
	}
	if _, _, err := handshake(reloading, client(func(c *tls.Config) { c.Certificates = nil })); err == nil {
		t.Error("a client without a certificate accepted")
	}

	// A renewed certificate of the server is served by both.
	renewed, renewedKey := writeCert(t, t.TempDir(), "renewed")
	for src, dst := range map[string]string{renewed: m.cert, renewedKey: m.key} {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if dst == m.cert {
			m.roots.AppendCertsFromPEM(b)
		}
	}
	compare("after the certificate is renewed", nil)
	if _, cn, err := handshake(reloading, client(nil)); err != nil || cn != "renewed" {
		t.Errorf("the renewed certificate: %q %v", cn, err)
	}
}

func TestClientCAParse(t *testing.T) {
	m := newMTLS(t)
	key, err := os.ReadFile(m.key)
	if err != nil {
		t.Fatal(err)
	}
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	withHeader := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED"}, Bytes: []byte("x")})
	for _, tc := range []struct {
		name string
		data []byte
		want int // certificates; 0: refused
	}{
		{"one", m.firstCA, 1},
		{"two", join(m.firstCA, m.otherCA), 2},
		{"the same twice", join(m.firstCA, m.firstCA), 2},
		{"text around the blocks", join([]byte("# clients\n\n"), m.firstCA, []byte("\n# end\n")), 1},
		{"CRLF", bytes.ReplaceAll(m.firstCA, []byte("\n"), []byte("\r\n")), 1},
		{"other blocks are skipped", join(key, m.firstCA), 1},
		{"a certificate with headers is skipped", join(withHeader, m.firstCA), 1},
		{"empty", nil, 0},
		{"text", []byte("not a certificate"), 0},
		{"only a key", key, 0},
		{"only a certificate with headers", withHeader, 0},
		{"cut in the last block", join(m.firstCA, m.otherCA[:len(m.otherCA)-30]), 0},
		{"cut in the first block", join(m.firstCA[:len(m.firstCA)/2], m.otherCA), 0},
		{"only the first line of a block", join(m.firstCA, []byte("-----BEGIN CERTIFICATE-----\n")), 0},
		{"a block that is not base64", join(m.firstCA, []byte("-----BEGIN CERTIFICATE-----\n!!!\n-----END CERTIFICATE-----\n")), 0},
		{"a certificate that does not parse", join(m.firstCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("junk")})), 0},
	} {
		pool, n, err := parseCAs(tc.data)
		switch {
		case tc.want == 0:
			if err == nil || pool != nil || n != 0 {
				t.Errorf("%s: accepted with %d certificates", tc.name, n)
			} else if strings.Contains(err.Error(), "MII") || len(err.Error()) > 200 {
				t.Errorf("%s: the error may hold contents: %v", tc.name, err)
			}
		case err != nil || n != tc.want || pool == nil:
			t.Errorf("%s: %d certificates, %v; want %d", tc.name, n, err, tc.want)
		}
	}
}

func FuzzClientCAParse(f *testing.F) {
	const cert = "-----BEGIN CERTIFICATE-----\nMIIBhTCCASugAwIBAgIQIRi6zePL6mKjOipn+dNuaTAKBggqhkjOPQQDAjASMRAw\nDgYDVQQKEwdBY21lIENvMB4XDTE3MTAyMDE5NDMwNloXDTE4MTAyMDE5NDMwNlow\nEjEQMA4GA1UEChMHQWNtZSBDbzBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABD0d\n7VNhbWvZLWPuj/RtHFjvtJBEwOkhbN/BnnE8rnZR8+sbwnc/KhCk3FhnpHZnQz7B\n5aETbbIgmuvewdjvSBSjYzBhMA4GA1UdDwEB/wQEAwICpDATBgNVHSUEDDAKBggr\nBgEFBQcDATAPBgNVHRMBAf8EBTADAQH/MCkGA1UdEQQiMCCCDmxvY2FsaG9zdDo1\nNDUzgg4xMjcuMC4wLjE6NTQ1MzAKBggqhkjOPQQDAgNIADBFAiEA2zpJEPQyz6/l\nWf86aX6PepsntZv2GYlA5UpabfT2EZICICpJ5h/iI+i341gBmLiAFQOyTDT+/wQc\n6MF9+Yw1Yy0t\n-----END CERTIFICATE-----\n"
	f.Add([]byte(cert))
	f.Add([]byte(cert + cert[:200]))
	f.Add([]byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"))
	f.Add([]byte("-----BEGIN X-----\n-----END X-----\n" + cert))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		pool, n, err := parseCAs(data)
		if err != nil {
			if pool != nil || n != 0 {
				t.Fatalf("an error with a pool of %d", n)
			}
			return
		}
		// A version is used only with certificates, each one whole.
		if pool == nil || n == 0 || bytes.Count(data, pemBegin) < n {
			t.Fatalf("accepted with %d certificates", n)
		}
	})
}

// The settings of the reload: an interval under a second is refused only when
// the file is set, and an interval without a use is a warning.
func TestClientCASettings(t *testing.T) {
	m := newMTLS(t)
	for lang, want := range map[string]string{
		"en": "GRPC_CLIENT_CA_RELOAD must be 0 (off) or at least 1s",
		"es": "GRPC_CLIENT_CA_RELOAD debe ser 0 (apagado) o al menos 1s",
	} {
		for _, d := range []time.Duration{time.Millisecond, 999 * time.Millisecond, -time.Second} {
			err := m.settings(d).Check(dovela.Settings{Env: "development", Language: lang})
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s, %s: %v", lang, d, err)
			}
		}
	}
	for _, d := range []time.Duration{0, time.Second, time.Hour} {
		if err := m.settings(d).Check(dovela.Settings{Env: "development"}); err != nil {
			t.Errorf("%s: %v", d, err)
		}
	}
	// Without the file the interval is not used: a warning, never an error.
	for _, d := range []time.Duration{time.Second, time.Millisecond} {
		var book logBook
		if _, err := New(Settings{Port: 1, ClientCAReload: d}, WithLogger(book.logger())); err != nil {
			t.Errorf("%s without a CA file: %v", d, err)
		}
		if book.count("level=WARN") != 1 || book.count("grpcdovela: GRPC_CLIENT_CA_RELOAD has no effect without GRPC_CLIENT_CA_FILE") != 1 {
			t.Errorf("%s without a CA file:\n%s", d, book.String())
		}
	}
	// WithTLSConfig takes the place of the files, and of their reload.
	var book logBook
	tr, err := New(m.settings(time.Second), WithTLSConfig(&tls.Config{}), WithLogger(book.logger()))
	if err != nil || tr.reloadsCAs || tr.keepalive().MaxConnectionAge != 0 {
		t.Fatalf("WithTLSConfig: %v", err)
	}
	if book.count("level=WARN") != 1 || book.count("grpcdovela: GRPC_CLIENT_CA_RELOAD has no effect with WithTLSConfig") != 1 {
		t.Errorf("WithTLSConfig:\n%s", book.String())
	}
	// No warning without the setting, and none when it is in use.
	for _, s := range []Settings{{Port: 1}, m.settings(0), m.settings(time.Second)} {
		var book logBook
		if _, err := New(s, WithListener(bufconn.Listen(1<<10)), WithLogger(book.logger())); err != nil || book.String() != "" {
			t.Errorf("%+v: %v\n%s", s, err, book.String())
		}
	}
	// A file that the reload could not read is refused at startup, when the
	// operator sees it.
	m.write(append(bytes.Repeat([]byte("#\n"), maxClientCABytes/2), m.firstCA...))
	if _, err := tlsConfig(m.settings(0), quiet()); err != nil {
		t.Errorf("a large file without the reload: %v", err)
	}
	if _, err := tlsConfig(m.settings(time.Second), quiet()); err == nil || !strings.Contains(err.Error(), "over 1 MiB") {
		t.Errorf("a large file with the reload: %v", err)
	}
}

// With the reload on, the file that starts the server is read as every reload
// reads it. A file that a reload would refuse stops the startup: started with
// it, the server would refuse every later version that still holds the same
// block or text, and an authority taken out of the file would stay trusted.
// Without the reload, the startup is the one of v1.2.0 and accepts them.
func TestClientCAStartupAsStrictAsReload(t *testing.T) {
	m := newMTLS(t)
	damaged := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("TOP-SECRET-CONTENTS")})
	for name, tc := range map[string]struct {
		file []byte
		why  string
	}{
		"a block that does not parse": {append(slices.Clone(m.firstCA), damaged...), "certificate 2 of the file cannot be read"},
		"the marker in a comment":     {append([]byte("# copied from -----BEGIN to END\n"), m.firstCA...), "-----BEGIN outside a block"},
		"a block cut short":           {append(slices.Clone(m.firstCA), m.otherCA[:len(m.otherCA)/2]...), "not complete"},
		"over 1 MiB":                  {append(bytes.Repeat([]byte("#\n"), maxClientCABytes/2), m.firstCA...), "over 1 MiB"},
	} {
		m.write(tc.file)
		// As v1.2.0 without the reload: the file starts the server.
		if cfg, err := tlsConfig(m.settings(0), quiet()); err != nil || cfg.GetConfigForClient != nil {
			t.Errorf("%s, without the reload: %v", name, err)
		}
		if _, err := New(m.settings(0), WithLogger(quiet())); err != nil {
			t.Errorf("%s, New without the reload: %v", name, err)
		}
		_, err := New(m.settings(time.Second), WithLogger(quiet()))
		if err == nil || !strings.Contains(err.Error(), tc.why) || !strings.Contains(err.Error(), "GRPC_CLIENT_CA_RELOAD") ||
			!strings.Contains(err.Error(), "clients.pem") || strings.Contains(err.Error(), "TOP-SECRET") {
			t.Errorf("%s, with the reload: %v", name, err)
		}
	}
	// What both accept and both refuse.
	m.write(append(append([]byte("# two authorities\n"), m.firstCA...), m.otherCA...))
	if cfg, err := tlsConfig(m.settings(time.Second), quiet()); err != nil || cfg.GetConfigForClient == nil || cfg.ClientAuth != tls.RequireAndVerifyClientCert || cfg.ClientCAs == nil {
		t.Errorf("a good file with the reload: %v", err)
	}
	for _, reload := range []time.Duration{0, time.Second} {
		m.write([]byte("no certificates here"))
		if _, err := New(m.settings(reload), WithLogger(quiet())); err == nil || !strings.Contains(err.Error(), "holds no PEM certificate") {
			t.Errorf("reload %s, no certificate: %v", reload, err)
		}
		_ = os.Remove(m.ca)
		if _, err := New(m.settings(reload), WithLogger(quiet())); err == nil || !strings.Contains(err.Error(), "clients.pem") {
			t.Errorf("reload %s, no file: %v", reload, err)
		}
	}
}

// The file is read without the lock of the handshakes. A read that does not
// return delays the handshakes that arrive in its first moments, for a
// bounded time, and none after that: they use the authorities in use, and
// the log says that the file is not being read.
func TestClientCAReadThatHangs(t *testing.T) {
	m := newMTLS(t)
	var book logBook
	base, err := tlsConfig(m.settings(0), quiet())
	if err != nil {
		t.Fatal(err)
	}
	defer func(read func(string) ([]byte, error), wait time.Duration) {
		readClientCAs, clientCACheckWait = read, wait
	}(readClientCAs, clientCACheckWait)
	clientCACheckWait = 300 * time.Millisecond
	entered, release := make(chan struct{}, 1), make(chan struct{})
	readClientCAs = func(name string) ([]byte, error) {
		entered <- struct{}{}
		<-release
		return readCAs(name)
	}
	c := newClientCAs(m.ca, 0, book.logger(), base, m.firstCA, base.ClientCAs)
	m.write(m.otherCA)
	type answer struct {
		pool *x509.CertPool
		took time.Duration
	}
	get := func() chan answer {
		out := make(chan answer, 1)
		go func() {
			began := time.Now()
			cfg, err := c.config(nil)
			if err != nil || cfg == nil {
				t.Errorf("config: %v %v", cfg, err)
				return
			}
			out <- answer{cfg.ClientCAs, time.Since(began)}
		}()
		return out
	}
	reader := get()
	<-entered
	const slow = "grpcdovela: reading the client CA file has not ended; the current one stays in use"
	// A handshake that arrives now waits for the read, but not for ever.
	select {
	case a := <-get():
		if a.pool != base.ClientCAs || a.took < 100*time.Millisecond {
			t.Errorf("a handshake during the read: other authorities %v, after %s", a.pool != base.ClientCAs, a.took)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a handshake waits for the read of the file without a bound: every handshake of the server would")
	}
	// Later ones do not wait at all, and only one read is in progress.
	for range 3 {
		select {
		case a := <-get():
			if a.pool != base.ClientCAs || a.took > 200*time.Millisecond {
				t.Errorf("a later handshake: other authorities %v, after %s", a.pool != base.ClientCAs, a.took)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a later handshake waits for the read of the file")
		}
	}
	if len(entered) != 0 {
		t.Error("a second read began while the first was in progress")
	}
	if n := book.count(slow); n != 1 || !strings.Contains(book.String(), "level=ERROR") {
		t.Errorf("logged %d times:\n%s", n, book.String())
	}
	// The read returns: the handshake that made it has the new authorities,
	// and so do the next ones.
	close(release)
	a := <-reader
	if a.pool == base.ClientCAs || book.count("grpcdovela: client CA reloaded") != 1 {
		t.Errorf("after the read returned:\n%s", book.String())
	}
	if b := <-get(); b.pool != a.pool {
		t.Error("the next handshake does not have the new authorities")
	}
	// Handshakes that wait for a read that returns in time get what it read.
	release = make(chan struct{})
	m.write(append(slices.Clone(m.firstCA), m.otherCA...))
	reader = get()
	<-entered
	waiter := get()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if a, b := <-reader, <-waiter; a.pool != b.pool || b.pool == base.ClientCAs || book.count("grpcdovela: client CA reloaded") != 2 || book.count(slow) != 1 {
		t.Errorf("a handshake that waited for a read in time:\n%s", book.String())
	}
}
