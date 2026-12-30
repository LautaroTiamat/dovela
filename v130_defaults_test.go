package dovela

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The settings structs that could be compared in v1.2.0 can still be: an
// application may use them as map keys or compare them with ==.
var (
	_ = map[BreakerSettings]bool{}
	_ = map[MemorySettings]bool{}
	_ = map[LogSettings]bool{}
)

// plainSettings are the default settings with the docs off, for servers
// that tests build from Settings.
func plainSettings() Settings {
	s := DefaultSettings()
	off := false
	s.Docs.Enabled = &off
	return s
}

// resolve applies the options of s, as New does.
func resolve(s Settings, more ...Option) (settings, error) {
	st := defaultSettings()
	for _, o := range append(s.Options(), more...) {
		o(&st)
	}
	st.checkIdempotencyCap()
	return st, errors.Join(st.errs...)
}

// settingsServer builds a server of the test routes from s.
func settingsServer(t *testing.T, s Settings, more ...Option) (*Server, error) {
	t.Helper()
	return New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append(append(s.Options(), quiet(), withAPIKeys(testKey)), more...)...)
}

// before130 returns s as code written for v1.2.0 builds it by hand: every
// field that v1.3.0 added has its zero value.
func before130(s Settings) Settings {
	h := &s.HTTP
	h.CORSOriginPatterns, h.CORSMaxAge, h.CORSPrivateNetwork = nil, 0, false
	h.MaxHeaderBytes, h.H2MaxConcurrentStreams, h.H2C = 0, 0, false
	h.ClientIPHeader = ""
	h.TLSClientCAFile, h.TLSClientAuth, h.TLSClientCAReload = "", "", 0
	h.IdempotencyMaxBytes = 0
	h.ReadyTimeout, h.ReadyCache = 0, 0
	h.StreamRecheck, h.StreamWriteTimeout, h.StreamPendingBytes = 0, 0, 0
	return s
}

// With no variable set, and with settings built by hand for v1.2.0, every
// value that v1.3.0 made a setting is the constant it replaced.
func TestV130Defaults(t *testing.T) {
	d := DefaultSettings().HTTP
	if d.CORSMaxAge != 10*time.Minute || len(d.CORSOriginPatterns) != 0 || d.CORSPrivateNetwork || d.MaxHeaderBytes != 32768 ||
		d.H2MaxConcurrentStreams != 100 || d.H2C || d.ClientIPHeader != "X-Forwarded-For" || d.TLSClientCAFile != "" || d.TLSClientAuth != "" ||
		d.TLSClientCAReload != 0 || d.IdempotencyMaxBytes != 1<<20 || d.ReadyTimeout != 3*time.Second || d.ReadyCache != time.Second ||
		d.StreamRecheck != 30*time.Second || d.StreamWriteTimeout != 15*time.Second || d.StreamPendingBytes != 65536 || DefaultSettings().Breakers.Ports != "" {
		t.Errorf("defaults of HTTPSettings: %+v", d)
	}
	fakeCgroup(t, "0::/\n", map[string]string{"cgroup.controllers": "cpu memory", "memory.max": "268435456\n", "memory.current": "1\n"})
	keepGoLimit(t)
	for name, s := range map[string]Settings{"no variable": plainSettings(), "built for v1.2.0": before130(plainSettings())} {
		st, err := resolve(s)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if st.maxHeaderBytes != 32768 || st.h2Streams != 100 || st.h2c || st.corsMaxAge != "600" || len(st.corsPatterns) != 0 || st.corsPrivateNetwork ||
			st.clientIPHeader != "X-Forwarded-For" || st.clientCA != "" || st.clientAuthOptional || st.clientCAReload != 0 || st.clientCAReloadUnused ||
			st.idempotencyCap() != 1<<20 || st.idempotency != nil || len(st.breakerPorts) != 0 {
			t.Errorf("%s: %+v", name, st)
		}
		if st.connShare() != 2<<20 || st.connShare() != memPerConnection {
			t.Errorf("%s: each connection takes %d bytes of the limit", name, st.connShare())
		}
		// The plan of v1.2.0 for a container of 256 MiB.
		if p := st.planMemory(); p.limit != 256*mib || p.conns != 128 || p.body != 32*mib || p.socket != 64<<10 {
			t.Errorf("%s: the memory plan: %+v", name, p)
		}
		if want := (streamSettings{max: 1000, perClient: 100, maxDuration: time.Hour, heartbeat: 15 * time.Second,
			recheck: 30 * time.Second, writeTimeout: 15 * time.Second, pending: 64 << 10}); st.streams != want {
			t.Errorf("%s: streams: %+v", name, st.streams)
		}
		srv, err := settingsServer(t, s)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if srv.readyTimeout() != 3*time.Second || srv.readyCache() != time.Second || srv.clientCAs != nil {
			t.Errorf("%s: readiness %s, %s", name, srv.readyTimeout(), srv.readyCache())
		}
		hs := srv.httpServer(t.Context())
		if hs.MaxHeaderBytes != 32<<10 || hs.HTTP2.MaxConcurrentStreams != 100 || hs.Protocols != nil || hs.TLSConfig != nil || hs.ConnContext != nil {
			t.Errorf("%s: the HTTP server: header %d, streams %d, protocols %v", name, hs.MaxHeaderBytes, hs.HTTP2.MaxConcurrentStreams, hs.Protocols)
		}
	}
	// A server built without Settings at all.
	st := defaultSettings()
	WithIdempotency(nil, 0)(&st)
	if st.maxHeaderBytes != 32768 || st.h2Streams != 100 || st.corsMaxAge != "600" || st.clientIPHeader != "X-Forwarded-For" ||
		st.idempotencyCap() != maxIdempotentResponseBytes || st.connShare() != memPerConnection {
		t.Errorf("without Settings: %+v", st)
	}
	if maxIdempotentResponseBytes != 1<<20 || maxIdempotentErrorBytes != 64<<10 || checkTimeout != 3*time.Second || readyFor != time.Second {
		t.Error("a constant of v1.2.0 changed")
	}
}

// The zero value of a new setting never fails, alone or with the features
// that read it turned on.
func TestV130ZeroValues(t *testing.T) {
	s := before130(plainSettings())
	s.HTTP.CORSOrigins = []string{"https://app.example.com"}
	s.HTTP.TrustedProxies = []string{"10.0.0.0/8"}
	s.HTTP.Idempotency = true
	st, err := resolve(s)
	if err != nil {
		t.Fatal(err)
	}
	if st.corsMaxAge != "600" || st.clientIPHeader != "X-Forwarded-For" || st.idempotencyCap() != 1<<20 {
		t.Errorf("%+v", st)
	}
}

// A setting that nothing reads never stops the service, whatever it holds.
func TestV130UnusedSettingsNeverFail(t *testing.T) {
	s := plainSettings()
	h := &s.HTTP
	h.CORSMaxAge = 100 * time.Hour         // no origin
	h.ClientIPHeader = "X-Client"          // no trusted proxy
	h.TLSClientAuth = "sometimes"          // no client CA
	h.TLSClientCAReload = time.Millisecond // no client CA
	h.IdempotencyMaxBytes = 5              // idempotency off
	h.H2C = true                           // without TLS: on, and no error with it either
	if err := s.check(); err != nil {
		t.Fatal(err)
	}
	st, err := resolve(s)
	if err != nil {
		t.Fatal(err)
	}
	if !st.clientCAReloadUnused || st.clientCA != "" || st.corsMaxAge != "600" || st.clientIPHeader != "X-Forwarded-For" {
		t.Errorf("%+v", st)
	}
	if _, err := settingsServer(t, s); err != nil {
		t.Fatal(err)
	}
	// Each one is checked as soon as what reads it is on.
	for name, change := range map[string]func(h *HTTPSettings){
		"HTTP_CORS_MAX_AGE":          func(h *HTTPSettings) { h.CORSOrigins = []string{"https://app.example.com"} },
		"HTTP_CLIENT_IP_HEADER":      func(h *HTTPSettings) { h.TrustedProxies = []string{"10.0.0.0/8"} },
		"HTTP_IDEMPOTENCY_MAX_BYTES": func(h *HTTPSettings) { h.Idempotency = true },
		"HTTP_TLS_CLIENT_AUTH":       func(h *HTTPSettings) { h.TLSClientCAFile, h.TLSCertFile, h.TLSKeyFile = "ca.pem", "tls.crt", "tls.key" },
		"HTTP_TLS_CLIENT_CA_RELOAD":  func(h *HTTPSettings) { h.TLSClientCAFile, h.TLSCertFile, h.TLSKeyFile = "ca.pem", "tls.crt", "tls.key" },
	} {
		on := s
		change(&on.HTTP)
		if err := on.check(); err == nil || !containsLine(err, name) {
			t.Errorf("%s is not checked: %v", name, err)
		}
		if _, err := resolve(on); err == nil || !containsLine(err, name) {
			t.Errorf("%s is not checked by its option: %v", name, err)
		}
	}
	// Idempotency turned on in code reads the size too.
	if _, err := resolve(s, WithIdempotency(nil, 0)); err == nil || !containsLine(err, "HTTP_IDEMPOTENCY_MAX_BYTES") {
		t.Errorf("WithIdempotency: %v", err)
	}
}

// containsLine reports whether err names the setting.
func containsLine(err error, setting string) bool {
	return err != nil && strings.Contains(err.Error(), setting)
}

// Values that are always in use keep their bounds, in the options too.
func TestV130Bounds(t *testing.T) {
	for name, c := range map[string]struct {
		change func(h *HTTPSettings)
		ok     bool
	}{
		"header 4096":      {func(h *HTTPSettings) { h.MaxHeaderBytes = 4096 }, true},
		"header 4095":      {func(h *HTTPSettings) { h.MaxHeaderBytes = 4095 }, false},
		"header 262145":    {func(h *HTTPSettings) { h.MaxHeaderBytes = 262145 }, false},
		"header negative":  {func(h *HTTPSettings) { h.MaxHeaderBytes = -1 }, false},
		"streams 1":        {func(h *HTTPSettings) { h.H2MaxConcurrentStreams = 1 }, true},
		"streams 100":      {func(h *HTTPSettings) { h.H2MaxConcurrentStreams = 100 }, true},
		"streams 251":      {func(h *HTTPSettings) { h.H2MaxConcurrentStreams = 251 }, false},
		"streams negative": {func(h *HTTPSettings) { h.H2MaxConcurrentStreams = -1 }, false},
		"ready 100ms":      {func(h *HTTPSettings) { h.ReadyTimeout, h.ReadyCache = 100*time.Millisecond, 100*time.Millisecond }, true},
		"ready 5m, 1m": {func(h *HTTPSettings) {
			h.ReadyTimeout, h.ReadyCache, h.WriteTimeout = 5*time.Minute, time.Minute, 6*time.Minute
		}, true},
		"ready 5m alone": {func(h *HTTPSettings) { h.ReadyTimeout = 5 * time.Minute }, false}, // over HTTP_WRITE_TIMEOUT
		"ready 99ms":     {func(h *HTTPSettings) { h.ReadyTimeout = 99 * time.Millisecond }, false},
		"ready 6m":       {func(h *HTTPSettings) { h.ReadyTimeout = 6 * time.Minute }, false},
		"cache 99ms":     {func(h *HTTPSettings) { h.ReadyCache = 99 * time.Millisecond }, false},
		"cache 2m":       {func(h *HTTPSettings) { h.ReadyCache = 2 * time.Minute }, false},
	} {
		s := plainSettings()
		c.change(&s.HTTP)
		if _, err := resolve(s); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The same bounds when the variables are read.
	for name, value := range map[string]string{
		"HTTP_MAX_HEADER_BYTES": "4095", "HTTP_H2_MAX_CONCURRENT_STREAMS": "251", "HTTP_READY_TIMEOUT": "50ms", "HTTP_READY_CACHE": "2m",
	} {
		t.Setenv(name, value)
		if _, err := LoadSettings(); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s=%s: %v", name, value, err)
		}
		t.Setenv(name, "")
	}
	// The new settings are the same fields that the variables fill.
	for name, value := range map[string]string{
		"HTTP_CORS_ORIGIN_PATTERNS": "https://*.example.com, https://*.example.org", "HTTP_CORS_MAX_AGE": "30m", "HTTP_CORS_PRIVATE_NETWORK": "true",
		"HTTP_MAX_HEADER_BYTES": "65536", "HTTP_H2_MAX_CONCURRENT_STREAMS": "200", "HTTP_H2C": "true", "HTTP_CLIENT_IP_HEADER": "Forwarded",
		"HTTP_TLS_CLIENT_CA_FILE": "/etc/ca.pem", "HTTP_TLS_CLIENT_AUTH": "optional", "HTTP_TLS_CLIENT_CA_RELOAD": "1m",
		"HTTP_IDEMPOTENCY_MAX_BYTES": "2097152", "HTTP_READY_TIMEOUT": "10s", "HTTP_READY_CACHE": "5s",
		"HTTP_TLS_CERT_FILE": "/etc/tls.crt", "HTTP_TLS_KEY_FILE": "/etc/tls.key",
	} {
		t.Setenv(name, value)
	}
	s, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	want := HTTPSettings{
		CORSOriginPatterns: []string{"https://*.example.com", "https://*.example.org"}, CORSMaxAge: 30 * time.Minute, CORSPrivateNetwork: true,
		MaxHeaderBytes: 65536, H2MaxConcurrentStreams: 200, H2C: true, ClientIPHeader: "Forwarded",
		TLSClientCAFile: "/etc/ca.pem", TLSClientAuth: "optional", TLSClientCAReload: time.Minute,
		IdempotencyMaxBytes: 2 << 20, ReadyTimeout: 10 * time.Second, ReadyCache: 5 * time.Second,
	}
	got := s.HTTP
	if !reflect.DeepEqual(got.CORSOriginPatterns, want.CORSOriginPatterns) || got.CORSMaxAge != want.CORSMaxAge || got.CORSPrivateNetwork != want.CORSPrivateNetwork ||
		got.MaxHeaderBytes != want.MaxHeaderBytes || got.H2MaxConcurrentStreams != want.H2MaxConcurrentStreams || got.H2C != want.H2C ||
		got.ClientIPHeader != want.ClientIPHeader || got.TLSClientCAFile != want.TLSClientCAFile || got.TLSClientAuth != want.TLSClientAuth ||
		got.TLSClientCAReload != want.TLSClientCAReload || got.IdempotencyMaxBytes != want.IdempotencyMaxBytes || got.ReadyTimeout != want.ReadyTimeout || got.ReadyCache != want.ReadyCache {
		t.Errorf("read from the environment: %+v", got)
	}
}

// A request with 40 KiB of headers is refused by default, as in v1.2.0, and
// accepted once the size is raised.
func TestMaxHeaderBytes(t *testing.T) {
	big := make([]byte, 40<<10)
	for i := range big {
		big[i] = 'a'
	}
	for name, c := range map[string]struct {
		opts   []Option
		status int
	}{
		"default": {nil, http.StatusRequestHeaderFieldsTooLarge},
		"65536":   {[]Option{withMaxHeaderBytes(65536), withMaxConnections(100)}, http.StatusOK},
		"4096":    {[]Option{withMaxHeaderBytes(4096)}, http.StatusRequestHeaderFieldsTooLarge},
	} {
		srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{quiet(), withAPIKeys(testKey)}, c.opts...)...)
		if err != nil {
			t.Fatal(name, err)
		}
		addr := serveOn(t, srv)
		req, _ := http.NewRequest("GET", "http://"+addr+"/items", nil)
		req.Header.Set("X-Filler", string(big))
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(name, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != c.status {
			t.Errorf("%s: %d, want %d", name, resp.StatusCode, c.status)
		}
	}
}
