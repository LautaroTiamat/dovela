package dovela

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/sim"
)

func TestParseHostRule(t *testing.T) {
	valid := map[string]hostRule{
		"api.example.com":       {host: "api.example.com"},
		" API.Example.COM. ":    {host: "api.example.com"},
		"api.example.com:8443":  {host: "api.example.com", port: "8443"},
		"*.example.com":         {host: ".example.com", wild: true},
		"*.example.com:443":     {host: ".example.com", port: "443", wild: true},
		"10.0.0.7":              {host: "10.0.0.7"},
		"10.0.0.7:8080":         {host: "10.0.0.7", port: "8080"},
		"[2001:DB8::1]":         {host: "2001:db8::1"},
		"[2001:db8::1]:8080":    {host: "2001:db8::1", port: "8080"},
		"::1":                   {host: "::1"},
		"localhost":             {host: "localhost"},
		"svc_internal.cluster1": {host: "svc_internal.cluster1"},
	}
	for in, want := range valid {
		got, err := parseHostRule(in)
		if err != nil || got != want {
			t.Errorf("parseHostRule(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "*", "*.com", "*.10.0.0.1", "a b", "http://example.com", "example.com:", "example.com:http",
		"example.com:123456", "[::1", "[::1]x", "a..b", "example.com/path", "*.*.example.com", "ex*ample.com"} {
		if _, err := parseHostRule(in); err == nil {
			t.Errorf("parseHostRule(%q) accepted", in)
		}
	}
}

func TestHostAllowed(t *testing.T) {
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey),
		withAllowedHosts("api.example.com", "*.example.org", "admin.example.net:8443", "10.0.0.7", "[2001:db8::1]", "shop.example.net:443"))
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{
		"shop.example.net:443":   true,
		"shop.example.net":       true, // as clients send it
		"shop.example.net:8443":  false,
		"api.example.com":        true,
		"API.EXAMPLE.COM":        true,
		"api.example.com.":       true,
		"api.example.com:8080":   true,
		"evil.com":               false,
		"api.example.com.evil":   false,
		"evilapi.example.com":    false,
		"a.example.org":          true,
		"a.b.example.org:443":    true,
		"example.org":            false,
		"xexample.org":           false,
		"admin.example.net:8443": true,
		"admin.example.net":      false,
		"admin.example.net:443":  false,
		"10.0.0.7:80":            true,
		"10.0.0.8":               false,
		"[2001:db8:0::1]:443":    true,
		"[2001:db8::2]":          false,
		"":                       false,
		":80":                    false,
		"[":                      false,
	} {
		if got := srv.hostAllowed(host); got != want {
			t.Errorf("hostAllowed(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestAllowedHostsMiddleware(t *testing.T) {
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withAllowedHosts("api.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	get := func(host, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := get("api.example.com", "/items"); w.Code != 200 {
		t.Fatalf("allowed host: %d", w.Code)
	}
	w := get("rebound.attacker.test", "/items")
	if w.Code != http.StatusMisdirectedRequest {
		t.Fatalf("other host: %d", w.Code)
	}
	if p := problemOf(t, w); p.Code != "misdirected_request" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("problem %+v", p)
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		if w := get("10.1.2.3:8080", path); w.Code != 200 {
			t.Errorf("%s on a pod IP: %d", path, w.Code)
		}
	}

	// Server.Invoke has no Host to check.
	res, err := srv.Invoke(t.Context(), Call{Operation: "items.list"})
	if err != nil || res.Status != 200 {
		t.Fatalf("invoke: %v %v", res, err)
	}

	// The docs UI's send is checked once, on the reader's request.
	outer := httptest.NewRequest("POST", "/_dovela/send", nil)
	outer.Host = "api.example.com"
	result, err := srv.sendFunc()(outer, "items.list", sim.Request{})
	if err != nil || result.Status != 200 {
		t.Fatalf("send: %+v %v", result, err)
	}

	// Spanish.
	es, _ := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withAllowedHosts("api.example.com"), withLanguage("es"))
	r := httptest.NewRequest("GET", "/items", nil)
	w = httptest.NewRecorder()
	es.Handler().ServeHTTP(w, r)
	if p := problemOf(t, w); p.Title != "Solicitud mal dirigida" || !strings.Contains(p.Detail, "no atiende") {
		t.Errorf("problem %+v", p)
	}

	if _, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withAllowedHosts("http://x")); err == nil {
		t.Error("an invalid host was accepted")
	}
}
