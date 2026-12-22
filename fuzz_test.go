package dovela

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	httpToken   = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	headerValue = regexp.MustCompile("^[^\x00-\x08\x0a-\x1f\x7f]*$")
)

// FuzzServe sends arbitrary requests through the whole server (API and docs)
// and checks what must hold for every response: no panic, security headers,
// errors as problem documents, no leaked internals, no redirect to another
// host, and nothing from the docs without a session.
func FuzzServe(f *testing.F) {
	seeds := []struct{ method, target, hname, hval, body string }{
		{"GET", "/items/1", "X-API-Key", testKey, ""},
		{"GET", "/items/boom", "X-API-Key", testKey, ""},
		{"GET", "/items/panic", "X-API-Key", testKey, ""},
		{"POST", "/items/body", "X-API-Key", testKey, `{"a":1}`},
		{"GET", "/items/1", "X-API-Key", "wrong", ""},
		{"GET", "//evil.example/..", "", "", ""},
		{"GET", "/items/../../etc/passwd", "", "", ""},
		{"DELETE", "/items", "", "", ""},
		{"OPTIONS", "/items", "Origin", "https://evil.example", ""},
		{"GET", "/_dovela/", "", "", ""},
		{"GET", "/_dovela/manifest.json", "Cookie", "dovela_docs=x", ""},
		{"GET", "/_dovela/login?next=//evil.example", "", "", ""},
		{"POST", "/_dovela/login", "Content-Type", "application/x-www-form-urlencoded", "key=x&next=/%2e%2e/x"},
		{"POST", "/_dovela/api/simulate/items.get", "X-Dovela-CSRF", "AAAA", `{}`},
		{"GET", "/_dovela/assets/..%2f..%2fdovela.go", "", "", ""},
		{"GET", "/_dovela//evil.example", "", "", ""},
	}
	for _, s := range seeds {
		f.Add(s.method, s.target, s.hname, s.hval, s.body)
	}
	f.Fuzz(func(t *testing.T, method, target, hname, hval, body string) {
		if !httpToken.MatchString(method) || !strings.HasPrefix(target, "/") || !headerValue.MatchString(hval) {
			return
		}
		u, err := url.ParseRequestURI(target)
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		r := (&http.Request{
			Method: method, URL: u, RequestURI: target, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
			Header: http.Header{}, Host: "app.example", RemoteAddr: "203.0.113.9:1234",
			Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)),
		}).WithContext(ctx)
		if hname != "" {
			if !httpToken.MatchString(hname) {
				return
			}
			r.Header.Set(hname, hval)
		}
		w := httptest.NewRecorder()
		fuzzHandler.ServeHTTP(w, r)

		// The request target is echoed back (problem "instance"); only what
		// the client did not send can leak.
		out := strings.ReplaceAll(w.Body.String(), u.Path, "")
		for _, vs := range u.Query() {
			for _, v := range vs {
				if v != "" {
					out = strings.ReplaceAll(out, v, "")
				}
			}
		}
		for _, secret := range []string{"hunter2", "kaboom", docsKey, "goroutine "} {
			if strings.Contains(out, secret) {
				t.Fatalf("%s %s leaked %q: %s", method, target, secret, out)
			}
		}
		if loc := w.Header().Get("Location"); loc != "" {
			base, _ := url.Parse("https://app.example" + u.EscapedPath())
			if to, err := base.Parse(loc); err == nil && to.Host != "app.example" {
				t.Fatalf("%s %s redirects off-site to %q", method, target, loc)
			}
		}
		docs := u.Path == "/_dovela" || strings.HasPrefix(u.Path, "/_dovela/")
		if docs {
			// No session: nothing about the API may come back.
			for _, inside := range []string{"items.get", "Returns one item.", "X-API-Key"} {
				if strings.Contains(out, inside) {
					t.Fatalf("%s %s without a session returned %q (status %d)", method, target, inside, w.Code)
				}
			}
			return
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("X-Request-Id") == "" {
			t.Fatalf("%s %s: missing security headers %v", method, target, w.Header())
		}
		if w.Code >= 400 && method != "HEAD" {
			if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
				t.Fatalf("%s %s: status %d with content type %q", method, target, w.Code, ct)
			}
			var p problem
			if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || p.Status != w.Code || p.Code == "" {
				t.Fatalf("%s %s: bad problem document %q", method, target, out)
			}
		}
	})
}

var fuzzHandler http.Handler

func init() {
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: testRoutes()},
		quiet(), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: docsKey}), withRateLimit(0, 0))
	if err != nil {
		panic(err)
	}
	fuzzHandler = srv.Handler()
}

// FuzzClientIP: behind trusted proxies the client address comes from
// X-Forwarded-For; from anywhere else the header is ignored.
func FuzzClientIP(f *testing.F) {
	f.Add("203.0.113.5:1000", "198.51.100.1")
	f.Add("10.0.0.2:1000", "6.6.6.6, 198.51.100.1, 10.0.0.9")
	f.Add("[::ffff:10.0.0.2]:1", "::ffff:1.2.3.4")
	f.Add("garbage", "1.1.1.1")
	srv, err := New(App{Manifest: []byte(`{"schema":1}`)}, quiet(), withTrustedProxies("10.0.0.0/8"))
	if err != nil {
		f.Fatal(err)
	}
	trusted := netip.MustParsePrefix("10.0.0.0/8")
	f.Fuzz(func(t *testing.T, remote, xff string) {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		r.Header["X-Forwarded-For"] = []string{xff}
		got := srv.clientIP(r)
		host := remote
		if h, _, err := net.SplitHostPort(remote); err == nil {
			host = h
		}
		peer, err := netip.ParseAddr(host)
		if err != nil {
			if got != host {
				t.Fatalf("unparsable peer %q gave %q", remote, got)
			}
			return
		}
		ip, err := netip.ParseAddr(got)
		if err != nil {
			t.Fatalf("peer %q, XFF %q: %q is not an address", remote, xff, got)
		}
		if !trusted.Contains(peer.Unmap()) {
			if ip != peer.Unmap() {
				t.Fatalf("untrusted peer %q could choose its address via XFF %q: %q", remote, xff, got)
			}
			return
		}
		// From a trusted peer, X-Forwarded-For is read from the right, as far
		// as its entries are addresses (with or without a port): the client
		// is the first untrusted one or, when all are trusted, the left-most
		// (docs/SECURITY.md, "Client IP"). Without any, it is the peer.
		want := peer.Unmap()
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			part := strings.TrimSpace(parts[i])
			a, err := netip.ParseAddr(part)
			if err != nil {
				ap, err := netip.ParseAddrPort(part)
				if err != nil {
					break
				}
				a = ap.Addr()
			}
			want = a.Unmap()
			if !trusted.Contains(want.WithZone("")) {
				break
			}
		}
		if ip != want {
			t.Fatalf("peer %q, XFF %q: got %q, want %q", remote, xff, got, want)
		}
	})
}
