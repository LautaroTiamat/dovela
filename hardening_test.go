package dovela

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestContentEncodingRefused(t *testing.T) {
	h := newServer(t)
	cases := []struct {
		encoding []string
		status   int
	}{
		{nil, 200},
		{[]string{"identity"}, 200},
		{[]string{"IDENTITY, identity"}, 200},
		{[]string{"gzip"}, 415},
		{[]string{"identity, br"}, 415},
		{[]string{"identity", "deflate"}, 415},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/items/body", strings.NewReader("abc"))
		r.Header.Set("X-API-Key", testKey)
		r.Header["Content-Encoding"] = c.encoding
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.status {
			t.Errorf("%v: status %d, want %d", c.encoding, w.Code, c.status)
			continue
		}
		if c.status == 415 {
			if p := problemOf(t, w); p.Code != "unsupported_content_encoding" {
				t.Errorf("%v: code %q", c.encoding, p.Code)
			}
		}
	}
	// Without a body, the header does not matter.
	if w := do(h, "GET", "/items/1", map[string]string{"X-API-Key": testKey, "Content-Encoding": "gzip"}); w.Code != 200 {
		t.Errorf("no body: %d", w.Code)
	}

	// Server.Invoke behaves the same.
	srv := notesServer(t, nil)
	res, err := srv.Invoke(t.Context(), Call{Operation: "notes.create", Body: []byte(`{"title":"x"}`), Header: http.Header{"Content-Encoding": {"gzip"}}})
	if err != nil {
		t.Fatal(err)
	}
	if p := res.Problem(); p == nil || p.Status != 415 || p.Code != "unsupported_content_encoding" {
		t.Fatalf("invoke: %+v", p)
	}
}

func TestEncodedBody(t *testing.T) {
	for v, want := range map[string]bool{"": false, "identity": false, " Identity ": false, ",": false, "gzip": true, "x-gzip": true, "identity,gzip": true} {
		if got := encodedBody(http.Header{"Content-Encoding": {v}}); got != want {
			t.Errorf("%q: %v", v, got)
		}
	}
}

func TestProductionProxies(t *testing.T) {
	for _, c := range []struct {
		proxies string
		ok      bool
	}{
		{"10.0.0.0/8", true},
		{"10.0.0.5, 172.16.0.0/12, 2001:db8::/32, fd00::/16", true},
		{"0.0.0.0/0", false},
		{"10.0.0.0/8,::/0", false},
		{"128.0.0.0/1", false},
		{"2000::/3", false},
	} {
		code, _, stderr, _ := runWith(t, map[string]string{"APP_ENV": "production", "API_KEYS": runAPIKey, "HTTP_TRUSTED_PROXIES": c.proxies}, &Settings{}, testServer)
		if (code == 0) != c.ok {
			t.Errorf("%s: exit %d: %s", c.proxies, code, stderr)
		}
		if !c.ok && !strings.Contains(stderr, "HTTP_TRUSTED_PROXIES cannot contain") {
			t.Errorf("%s: %s", c.proxies, stderr)
		}
	}
	// Outside production they are accepted, with a warning.
	code, stdout, stderr, _ := runWith(t, map[string]string{"API_KEYS": runAPIKey, "DOCS_ENABLED": "false", "HTTP_TRUSTED_PROXIES": "0.0.0.0/0"}, &Settings{}, testServer)
	if code != 0 || !strings.Contains(stdout, "trusted proxy range covers a large part of the Internet") {
		t.Fatalf("exit %d: %s\n%s", code, stderr, stdout)
	}
	// Spanish.
	_, _, stderr, _ = runWith(t, map[string]string{"APP_ENV": "production", "APP_LANGUAGE": "es", "API_KEYS": runAPIKey, "HTTP_TRUSTED_PROXIES": "::/0"}, &Settings{}, testServer)
	if !strings.Contains(stderr, "en producción HTTP_TRUSTED_PROXIES no admite ::/0") {
		t.Errorf("%s", stderr)
	}
}

func TestProductionPlainTextWarning(t *testing.T) {
	code, stdout, stderr, _ := runWith(t, map[string]string{"APP_ENV": "production", "API_KEYS": runAPIKey}, &Settings{}, testServer)
	if code != 0 || !strings.Contains(stdout, "production without TLS") {
		t.Fatalf("exit %d: %s\n%s", code, stderr, stdout)
	}
	_, stdout, _, _ = runWith(t, map[string]string{"APP_ENV": "production", "API_KEYS": runAPIKey, "HTTP_TRUSTED_PROXIES": "10.0.0.0/8"}, &Settings{}, testServer)
	if strings.Contains(stdout, "production without TLS") {
		t.Fatal("warned behind a trusted proxy")
	}
	_, stdout, _, _ = runWith(t, map[string]string{"API_KEYS": runAPIKey, "DOCS_ENABLED": "false"}, &Settings{}, testServer)
	if strings.Contains(stdout, "production without TLS") {
		t.Fatal("warned outside production")
	}
}

func TestHardeningSettings(t *testing.T) {
	var cfg Settings
	code, _, stderr, _ := runWith(t, map[string]string{
		"API_KEYS": runAPIKey, "DOCS_ENABLED": "false", "AUDIT_LOG": "true",
		"HTTP_ALLOWED_HOSTS": "api.example.com, *.example.org", "HTTP_MAX_CONNECTIONS": "500",
	}, &cfg, testServer)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !cfg.Log.Audit || len(cfg.HTTP.AllowedHosts) != 2 || cfg.HTTP.MaxConnections != 500 {
		t.Fatalf("%+v", cfg)
	}
	st := defaultSettings()
	for _, o := range cfg.Options() {
		o(&st)
	}
	if len(st.errs) > 0 || !st.auditLog || len(st.allowedHosts) != 2 || st.maxConnections != 500 {
		t.Fatalf("options not applied: %+v", st)
	}

	// Off by default.
	def := DefaultSettings()
	if def.Log.Audit || def.HTTP.AllowedHosts != nil || def.HTTP.MaxConnections != 0 || def.HTTP.TLSCertFile != "" || def.APIKeysNamed != nil {
		t.Fatalf("defaults %+v", def)
	}

	code, _, stderr, _ = runWith(t, map[string]string{"API_KEYS": runAPIKey, "DOCS_ENABLED": "false", "APP_LANGUAGE": "es",
		"HTTP_ALLOWED_HOSTS": "http://x", "HTTP_MAX_CONNECTIONS": "-1"}, &Settings{}, testServer)
	if code != 1 || !strings.Contains(stderr, `HTTP_ALLOWED_HOSTS: "http://x" no es un nombre de host`) || !strings.Contains(stderr, "HTTP_MAX_CONNECTIONS") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}
