package dovela

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// forwardingServer answers /items/1 and logs to rec; 10.0.0.0/8 is trusted.
func forwardingServer(t *testing.T, rec *records) *Server {
	t.Helper()
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()},
		WithLogger(slog.New(slog.NewTextHandler(rec, nil))), withAPIKeys(testKey), withRateLimit(0, 0), withTrustedProxies("10.0.0.0/8"))
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func forwarded(h http.Handler, remote, xff string) {
	r := httptest.NewRequest("GET", "/items/1", nil)
	r.RemoteAddr = remote
	r.Header.Set("X-API-Key", testKey)
	if xff != "" {
		r.Header.Set("X-Forwarded-For", xff)
	}
	h.ServeHTTP(httptest.NewRecorder(), r)
}

// warnings counts the lines about a proxy that is not trusted.
func warnings(rec *records) int { return strings.Count(rec.logged(), "is not in HTTP_TRUSTED_PROXIES") }

// A peer with a private address that sends X-Forwarded-For without being
// trusted is most likely a proxy: the server says so, once. Public and
// trusted peers, and private ones without the header, are left alone. The
// header itself is never logged.
func TestUntrustedForwardingWarnsOnce(t *testing.T) {
	rec := &records{}
	h := forwardingServer(t, rec).Handler()
	forwarded(h, "203.0.113.5:1000", "198.51.100.1") // public peer
	forwarded(h, "10.0.0.2:1000", "198.51.100.1")    // trusted proxy
	forwarded(h, "172.18.0.5:1000", "")              // private, no header
	if n := warnings(rec); n != 0 {
		t.Fatalf("%d warnings:\n%s", n, rec.logged())
	}
	forwarded(h, "172.18.0.5:1000", "198.51.100.77")
	forwarded(h, "172.18.0.5:1000", "198.51.100.77")
	forwarded(h, "[fd00::5]:1000", "198.51.100.77")
	if n := warnings(rec); n != 1 {
		t.Fatalf("%d warnings, want 1:\n%s", n, rec.logged())
	}
	logged := rec.logged()
	if !strings.Contains(logged, "level=WARN") || !strings.Contains(logged, "peer=172.18.0.5") || strings.Contains(logged, "198.51.100.77") {
		t.Errorf("warning:\n%s", logged)
	}
}

// After an hour, the next case is logged again.
func TestUntrustedForwardingWarnsAgain(t *testing.T) {
	rec := &records{}
	srv := forwardingServer(t, rec)
	h := srv.Handler()
	forwarded(h, "127.0.0.1:1000", "198.51.100.1")
	srv.fwdWarned.Store(time.Now().Add(-fwdWarnEvery - time.Second).UnixNano())
	forwarded(h, "100.64.3.4:1000", "198.51.100.1") // carrier-grade NAT
	forwarded(h, "169.254.1.1:1000", "198.51.100.1")
	if n := warnings(rec); n != 2 {
		t.Fatalf("%d warnings, want 2:\n%s", n, rec.logged())
	}
	if !strings.Contains(rec.logged(), "peer=100.64.3.4") {
		t.Errorf("warning:\n%s", rec.logged())
	}
}
