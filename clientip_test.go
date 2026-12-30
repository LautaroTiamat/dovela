package dovela

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// proxyServer trusts 10.0.0.0/8 and fd00::/8 and reads the client from the
// header named.
func proxyServer(t *testing.T, header string, opts ...Option) *Server {
	t.Helper()
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{
		quiet(), withAPIKeys(testKey), withRateLimit(0, 0), withTrustedProxies("10.0.0.0/8", "fd00::/8"), withClientIPHeader(header),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// clientOf is the client address of a request from remote with the headers.
func clientOf(srv *Server, remote string, header ...string) string {
	r := httptest.NewRequest("GET", "/items", nil)
	r.RemoteAddr = remote
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	return srv.clientIP(r)
}

func TestClientIPHeaderSetting(t *testing.T) {
	for value, want := range map[string]string{
		"": "X-Forwarded-For", "X-Forwarded-For": "X-Forwarded-For", "x-forwarded-for": "X-Forwarded-For",
		"X-Real-IP": "X-Real-Ip", "x-real-ip": "X-Real-Ip", "X-REAL-IP": "X-Real-Ip", " X-Real-IP ": "X-Real-Ip",
		"Forwarded": "Forwarded", "forwarded": "Forwarded", "FORWARDED": "Forwarded",
	} {
		s := defaultSettings()
		withClientIPHeader(value)(&s)
		if len(s.errs) != 0 || s.clientIPHeader != want {
			t.Errorf("%q: %q, %v", value, s.clientIPHeader, s.errs)
		}
	}
	for _, value := range []string{"X-Client-IP", "CF-Connecting-IP", "X-Forwarded", "Forwarded-For", "X-Forwarded-For,X-Real-IP", "True-Client-IP", "x_real_ip"} {
		s := defaultSettings()
		withClientIPHeader(value)(&s)
		if len(s.errs) != 1 || !strings.Contains(s.errs[0].Error(), "HTTP_CLIENT_IP_HEADER must be X-Forwarded-For, X-Real-IP or Forwarded") {
			t.Errorf("%q: %v", value, s.errs)
		}
		// Through Settings: wrong only while a proxy is trusted.
		st := plainSettings()
		st.HTTP.ClientIPHeader = value
		if err := st.check(); err != nil {
			t.Errorf("%q without proxies: %v", value, err)
		}
		if _, err := resolve(st); err != nil {
			t.Errorf("%q without proxies: %v", value, err)
		}
		st.HTTP.TrustedProxies = []string{"10.0.0.0/8"}
		if err := st.check(); err == nil || !strings.Contains(err.Error(), "HTTP_CLIENT_IP_HEADER") {
			t.Errorf("%q with proxies: %v", value, err)
		}
		st.Language = "es"
		if err := st.check(); err == nil || !strings.Contains(err.Error(), "HTTP_CLIENT_IP_HEADER debe ser") {
			t.Errorf("%q in Spanish: %v", value, err)
		}
	}
}

// The default reads X-Forwarded-For as v1.2.0 did, and nothing else.
func TestClientIPDefaultHeader(t *testing.T) {
	for _, srv := range []*Server{proxyServer(t, ""), proxyServer(t, "X-Forwarded-For")} {
		for _, c := range []struct {
			remote string
			header []string
			want   string
		}{
			{"10.0.0.1:1000", []string{"X-Forwarded-For", "198.51.100.1, 203.0.113.7"}, "203.0.113.7"},
			{"10.0.0.1:1000", []string{"X-Forwarded-For", "203.0.113.7, 10.0.0.2"}, "203.0.113.7"},
			{"10.0.0.1:1000", []string{"X-Real-IP", "198.51.100.1"}, "10.0.0.1"},
			{"10.0.0.1:1000", []string{"Forwarded", "for=198.51.100.1"}, "10.0.0.1"},
			{"10.0.0.1:1000", []string{"X-Forwarded-For", "203.0.113.7", "X-Real-IP", "198.51.100.1", "Forwarded", "for=198.51.100.2"}, "203.0.113.7"},
			{"203.0.113.5:1000", []string{"X-Forwarded-For", "198.51.100.1", "X-Real-IP", "198.51.100.1", "Forwarded", "for=198.51.100.1"}, "203.0.113.5"},
		} {
			if got := clientOf(srv, c.remote, c.header...); got != c.want {
				t.Errorf("%s %v: %s, want %s", c.remote, c.header, got, c.want)
			}
		}
	}
}

func TestClientIPRealIP(t *testing.T) {
	srv := proxyServer(t, "X-Real-IP")
	const proxy = "10.0.0.1:1000"
	for _, c := range []struct {
		remote string
		header []string
		want   string
	}{
		{proxy, []string{"X-Real-IP", "203.0.113.7"}, "203.0.113.7"},
		{proxy, []string{"X-Real-IP", " 203.0.113.7 "}, "203.0.113.7"},
		{proxy, []string{"X-Real-IP", "203.0.113.7:4711"}, "203.0.113.7"},
		{proxy, []string{"X-Real-IP", "2001:db8::1"}, "2001:db8::1"},
		{proxy, []string{"X-Real-IP", "[2001:db8::1]:4711"}, "2001:db8::1"},
		{proxy, []string{"X-Real-IP", "::ffff:203.0.113.7"}, "203.0.113.7"},
		{"[fd00::5]:1000", []string{"X-Real-IP", "203.0.113.7"}, "203.0.113.7"},
		// Not one address: the client is the peer, as without the header.
		{proxy, nil, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", ""}, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", "203.0.113.7, 198.51.100.1"}, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", "203.0.113.7", "X-Real-IP", "203.0.113.7"}, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", "198.51.100.1", "X-Real-IP", "203.0.113.7"}, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", "unknown"}, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", "client.example"}, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", "203.0.113.7:port"}, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", "for=203.0.113.7"}, "10.0.0.1"},
		// A zone is free text of the machine that wrote it: not an address here.
		{proxy, []string{"X-Real-IP", "fe80::1%eth0"}, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", "fe80::1%<script>"}, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", "[fe80::1%eth0]:4711"}, "10.0.0.1"},
		// The other two headers are ignored completely: a proxy that sets
		// X-Real-IP and passes the others on from the client is not fooled.
		{proxy, []string{"X-Forwarded-For", "198.51.100.1"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=198.51.100.1"}, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", "203.0.113.7", "X-Forwarded-For", "198.51.100.1", "Forwarded", "for=198.51.100.2"}, "203.0.113.7"},
		// A peer that is not trusted names nobody.
		{"203.0.113.5:1000", []string{"X-Real-IP", "198.51.100.1"}, "203.0.113.5"},
		{"192.168.1.9:1000", []string{"X-Real-IP", "198.51.100.1"}, "192.168.1.9"},
	} {
		if got := clientOf(srv, c.remote, c.header...); got != c.want {
			t.Errorf("%s %v: %s, want %s", c.remote, c.header, got, c.want)
		}
	}
}

func TestClientIPForwarded(t *testing.T) {
	srv := proxyServer(t, "Forwarded")
	const proxy = "10.0.0.1:1000"
	many := func(n int) string { return "for=203.0.113.7" + strings.Repeat(", for=10.0.0.2", n) }
	for _, c := range []struct {
		remote string
		header []string
		want   string
	}{
		{proxy, []string{"Forwarded", "for=203.0.113.7"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "For=203.0.113.7"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "FOR=203.0.113.7;proto=https;by=10.0.0.1;host=api.example.com"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "by=10.0.0.1;for=203.0.113.7"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", `for="203.0.113.7"`}, "203.0.113.7"},
		{proxy, []string{"Forwarded", `for="203.0.113.7:4711"`}, "203.0.113.7"},
		{proxy, []string{"Forwarded", `for="203.0.113.7:_p9"`}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "for=203.0.113.7:4711"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", `for="[2001:db8::1]"`}, "2001:db8::1"},
		{proxy, []string{"Forwarded", `for="[2001:db8::1]:4711"`}, "2001:db8::1"},
		{proxy, []string{"Forwarded", `for="[::ffff:203.0.113.7]"`}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "for=2001:db8::1"}, "2001:db8::1"},
		{proxy, []string{"Forwarded", " for=203.0.113.7 ; proto=https "}, "203.0.113.7"},
		// A zone is free text of the machine that wrote it: no address.
		{proxy, []string{"Forwarded", `for="[fe80::1%eth0]"`}, "10.0.0.1"},
		{proxy, []string{"Forwarded", `for="[fe80::1%<script>]"`}, "10.0.0.1"},
		{proxy, []string{"Forwarded", `for="[fe80::1%eth0]:4711"`}, "10.0.0.1"},
		{proxy, []string{"Forwarded", `for=203.0.113.7, for="[fe80::1%eth0]"`}, "10.0.0.1"},
		// From the right: what a client wrote on the left is not believed.
		{proxy, []string{"Forwarded", "for=198.51.100.1, for=203.0.113.7"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "for=198.51.100.1,for=203.0.113.7,for=10.0.0.2"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "for=198.51.100.1, for=203.0.113.7, for=10.0.0.3, for=\"[fd00::9]\""}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "for=198.51.100.1", "Forwarded", "for=203.0.113.7"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "for=198.51.100.1", "Forwarded", "for=203.0.113.7, for=10.0.0.2"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "for=10.0.0.4, for=10.0.0.3"}, "10.0.0.4"}, // all trusted: the left-most
		// Text of the client cannot hide or change what the proxy appended.
		{proxy, []string{"Forwarded", `for="198.51.100.1, for=203.0.113.7`}, "203.0.113.7"},
		{proxy, []string{"Forwarded", `for="198.51.100.1, for=198.51.100.2", for=203.0.113.7`}, "203.0.113.7"},
		{proxy, []string{"Forwarded", `for="a\", for=198.51.100.1, for=203.0.113.7`}, "203.0.113.7"},
		{proxy, []string{"Forwarded", `for="198.51.100.1`, "Forwarded", "for=203.0.113.7"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", ";;;,,,===, for=203.0.113.7"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "for=203.0.113.7,"}, "203.0.113.7"},
		{proxy, []string{"Forwarded", "for=203.0.113.7, ,"}, "203.0.113.7"},
		// An element without an address ends the walk: the client is the
		// last trusted address found, or the peer.
		{proxy, nil, "10.0.0.1"},
		{proxy, []string{"Forwarded", ""}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=unknown"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=_hidden"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "by=10.0.0.1"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "proto=https"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=203.0.113.7, for=unknown"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=203.0.113.7, by=10.0.0.9"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=203.0.113.7, for=_secret, for=10.0.0.2"}, "10.0.0.2"},
		{proxy, []string{"Forwarded", "for=203.0.113.7, garbage, for=10.0.0.2"}, "10.0.0.2"},
		{proxy, []string{"Forwarded", "for=203.0.113.7;for=198.51.100.1"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=203.0.113.7;for=203.0.113.7"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for="}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "=203.0.113.7"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", `for="203.0.113.7`}, "10.0.0.1"},
		{proxy, []string{"Forwarded", `for=203.0.113.7"`}, "10.0.0.1"},
		{proxy, []string{"Forwarded", `for="203.0.113.7"x`}, "10.0.0.1"},
		{proxy, []string{"Forwarded", `for="203.0.\113.7"`}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=203.0.113.7:port"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=203.0.113.7:"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=[203.0.113.7]"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", `for="[2001:db8::1"`}, "10.0.0.1"},
		{proxy, []string{"Forwarded", `for="[2001:db8::1]4711"`}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=client.example"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=203.0.113.7 198.51.100.1"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "f\u00f6r=203.0.113.7"}, "10.0.0.1"},
		// At most 64 elements are examined.
		{proxy, []string{"Forwarded", many(63)}, "203.0.113.7"},
		{proxy, []string{"Forwarded", many(64)}, "10.0.0.2"},
		{proxy, []string{"Forwarded", many(5000)}, "10.0.0.2"},
		// The other two headers are ignored completely.
		{proxy, []string{"X-Forwarded-For", "198.51.100.1"}, "10.0.0.1"},
		{proxy, []string{"X-Real-IP", "198.51.100.1"}, "10.0.0.1"},
		{proxy, []string{"Forwarded", "for=203.0.113.7", "X-Forwarded-For", "198.51.100.1", "X-Real-IP", "198.51.100.2"}, "203.0.113.7"},
		// A peer that is not trusted names nobody.
		{"203.0.113.5:1000", []string{"Forwarded", "for=198.51.100.1"}, "203.0.113.5"},
		{"[2001:db8::5]:1000", []string{"Forwarded", "for=198.51.100.1"}, "2001:db8::5"},
	} {
		if got := clientOf(srv, c.remote, c.header...); got != c.want {
			t.Errorf("%s %q: %s, want %s", c.remote, c.header, got, c.want)
		}
	}
}

func TestParseForwarded(t *testing.T) {
	for _, c := range []struct {
		values []string
		want   []forwardedElem
	}{
		{nil, nil},
		{[]string{""}, nil},
		{[]string{" , ,"}, nil},
		{[]string{"for=192.0.2.43"}, []forwardedElem{{"192.0.2.43", ""}}},
		{[]string{`for="[2001:db8:cafe::17]:4711"`}, []forwardedElem{{"[2001:db8:cafe::17]:4711", ""}}},
		{[]string{"for=192.0.2.60;proto=http;by=203.0.113.43"}, []forwardedElem{{"192.0.2.60", "http"}}},
		{[]string{"for=192.0.2.43, for=198.51.100.17"}, []forwardedElem{{"192.0.2.43", ""}, {"198.51.100.17", ""}}},
		{[]string{"for=192.0.2.43", "for=198.51.100.17;PROTO=HTTPS"}, []forwardedElem{{"192.0.2.43", ""}, {"198.51.100.17", "HTTPS"}}},
		{[]string{`for=_gazonk;proto="https"`}, []forwardedElem{{"_gazonk", "https"}}},
		{[]string{`host="a,b";for=192.0.2.1`}, []forwardedElem{{"192.0.2.1", ""}}},
		{[]string{`host="a\"b,c";for=192.0.2.1`}, []forwardedElem{{"192.0.2.1", ""}}},
		{[]string{"proto=https"}, []forwardedElem{{"", "https"}}},
		{[]string{"nonsense, for=192.0.2.1"}, []forwardedElem{{}, {"192.0.2.1", ""}}},
		{[]string{`for="unterminated, for=192.0.2.1`}, []forwardedElem{{}, {"192.0.2.1", ""}}},
		{[]string{"for=a;for=b"}, []forwardedElem{{}}},
		{[]string{"proto=a;proto=b;for=192.0.2.1"}, []forwardedElem{{}}},
	} {
		if got := parseForwarded(c.values); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %+v, want %+v", c.values, got, c.want)
		}
	}
	if got := parseForwarded([]string{strings.Repeat("for=192.0.2.1,", 1000)}); len(got) != maxForwardedElements {
		t.Errorf("%d elements", len(got))
	}
}

func FuzzParseForwarded(f *testing.F) {
	for _, s := range []string{"for=192.0.2.43", `for="[2001:db8::1]:4711";proto=https, for=unknown`, `for="a\", for=1.2.3.4`, `"`, `,;=`, `for="`, "for=_hidden, for=10.0.0.1 , ", `a="\\", for=1.1.1.1`} {
		f.Add(s, "")
		f.Add(s, s)
	}
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withTrustedProxies("10.0.0.0/8"), withClientIPHeader("Forwarded"))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, first, second string) {
		for _, values := range [][]string{{first}, {first, second}} {
			elems := parseForwarded(values)
			if len(elems) > maxForwardedElements {
				t.Fatalf("%d elements", len(elems))
			}
			// Whatever a client sent, the element that the proxy appends,
			// on the same line or on a line of its own, is read as the last.
			for _, appended := range [][]string{
				append(append([]string{}, values...), "for=203.0.113.7;proto=https"),
				append(append([]string{}, values[:len(values)-1]...), values[len(values)-1]+", for=203.0.113.7;proto=https"),
			} {
				if strings.ContainsAny(appended[len(appended)-1], "\r\n") {
					continue // no header line holds a line break
				}
				got := parseForwarded(appended)
				if len(got) == 0 || got[len(got)-1] != (forwardedElem{"203.0.113.7", "https"}) {
					t.Fatalf("%q: the element of the proxy is not the last: %+v", appended, got)
				}
				r := httptest.NewRequest("GET", "/items", nil)
				r.RemoteAddr = "10.0.0.1:1000"
				r.Header["Forwarded"] = appended
				if ip := srv.clientIP(r); ip != "203.0.113.7" {
					t.Fatalf("%q: client %s", appended, ip)
				}
				if !srv.overHTTPS(r) {
					t.Fatalf("%q: the scheme of the proxy was not read", appended)
				}
			}
		}
	})
}

// Server.Invoke keeps the header that names the client and drops the other
// two; it counts only from a trusted proxy, as over HTTP.
func TestInvokeClientIPHeader(t *testing.T) {
	headers := http.Header{"X-Api-Key": {testKey}, "X-Forwarded-For": {"203.0.113.1"}, "X-Real-Ip": {"203.0.113.2"}, "Forwarded": {"for=203.0.113.3;proto=https"}}
	for name, c := range map[string]struct {
		opts    []Option
		trusted string // the client seen from a trusted proxy
		kept    string
	}{
		"default":         {nil, "203.0.113.1", "X-Forwarded-For"},
		"X-Forwarded-For": {[]Option{withClientIPHeader("X-Forwarded-For")}, "203.0.113.1", "X-Forwarded-For"},
		"X-Real-IP":       {[]Option{withClientIPHeader("x-real-ip")}, "203.0.113.2", "X-Real-Ip"},
		"Forwarded":       {[]Option{withClientIPHeader("Forwarded")}, "203.0.113.3", "Forwarded"},
	} {
		var seen http.Header
		srv := notesServer(t, &seen, append([]Option{withTrustedProxies("10.0.0.0/8")}, c.opts...)...)
		for remote, want := range map[string]string{"10.0.0.5:4000": c.trusted, "198.51.100.1:4000": "198.51.100.1", "": ""} {
			r, err := srv.Invoke(t.Context(), Call{Operation: "notes.get", Path: map[string]string{"id": "1"}, RemoteAddr: remote, Header: headers.Clone()})
			if err != nil {
				t.Fatal(name, err)
			}
			var out map[string]any
			if err := json.Unmarshal(r.Body, &out); err != nil || out["ip"] != want {
				t.Errorf("%s from %q: ip %v, want %q", name, remote, out["ip"], want)
			}
			for _, h := range []string{"X-Forwarded-For", "X-Real-Ip", "Forwarded"} {
				if got := seen.Get(h) != ""; got != (h == c.kept) {
					t.Errorf("%s from %q: header %s kept %t", name, remote, h, got)
				}
			}
			// A call has no scheme: the "proto" of Forwarded, which passes
			// when it is the configured header, does not make it HTTPS.
			if hsts := r.Header.Get("Strict-Transport-Security"); hsts != "" {
				t.Errorf("%s from %q: Strict-Transport-Security %q", name, remote, hsts)
			}
		}
	}
	// Without the option at all (a server built in code): v1.2.0.
	var seen http.Header
	srv := notesServer(t, &seen)
	if _, err := srv.Invoke(t.Context(), Call{Operation: "notes.get", Path: map[string]string{"id": "1"}, Header: headers.Clone()}); err != nil {
		t.Fatal(err)
	}
	if seen.Get("X-Forwarded-For") == "" || seen.Get("X-Real-Ip") != "" || seen.Get("Forwarded") != "" {
		t.Errorf("headers of an invocation: %v", seen)
	}
}

// With Forwarded chosen, the scheme comes from the last element of
// Forwarded and X-Forwarded-Proto says nothing; otherwise the reverse.
func TestForwardedProto(t *testing.T) {
	for _, c := range []struct {
		setting, remote string
		header          []string
		want            bool
	}{
		{"", "10.0.0.1:1", []string{"X-Forwarded-Proto", "https"}, true},
		{"", "10.0.0.1:1", []string{"X-Forwarded-Proto", "HTTPS"}, true},
		{"", "10.0.0.1:1", []string{"X-Forwarded-Proto", "http"}, false},
		{"", "10.0.0.1:1", []string{"Forwarded", "for=203.0.113.7;proto=https"}, false},
		{"", "203.0.113.5:1", []string{"X-Forwarded-Proto", "https"}, false},
		{"X-Real-IP", "10.0.0.1:1", []string{"X-Forwarded-Proto", "https"}, true},
		{"X-Real-IP", "10.0.0.1:1", []string{"Forwarded", "proto=https"}, false},
		{"Forwarded", "10.0.0.1:1", []string{"Forwarded", "for=203.0.113.7;proto=https"}, true},
		{"Forwarded", "10.0.0.1:1", []string{"Forwarded", `for=203.0.113.7;Proto="HTTPS"`}, true},
		{"Forwarded", "10.0.0.1:1", []string{"Forwarded", "proto=https"}, true},
		{"Forwarded", "10.0.0.1:1", []string{"Forwarded", "for=203.0.113.7;proto=http"}, false},
		{"Forwarded", "10.0.0.1:1", []string{"Forwarded", "for=203.0.113.7"}, false},
		{"Forwarded", "10.0.0.1:1", []string{"X-Forwarded-Proto", "https"}, false},
		{"Forwarded", "10.0.0.1:1", []string{"Forwarded", "for=203.0.113.7;proto=http", "X-Forwarded-Proto", "https"}, false},
		// The last element is the one of the nearest proxy.
		{"Forwarded", "10.0.0.1:1", []string{"Forwarded", "proto=https, for=203.0.113.7;proto=http"}, false},
		{"Forwarded", "10.0.0.1:1", []string{"Forwarded", "proto=http, for=203.0.113.7;proto=https"}, true},
		{"Forwarded", "10.0.0.1:1", []string{"Forwarded", "proto=https", "Forwarded", "proto=http"}, false},
		{"Forwarded", "10.0.0.1:1", []string{"Forwarded", "proto=https;proto=https"}, false},
		{"Forwarded", "203.0.113.5:1", []string{"Forwarded", "for=203.0.113.7;proto=https"}, false},
	} {
		srv := proxyServer(t, c.setting)
		r := httptest.NewRequest("GET", "/items", nil)
		r.RemoteAddr = c.remote
		for i := 0; i+1 < len(c.header); i += 2 {
			r.Header.Add(c.header[i], c.header[i+1])
		}
		if got := srv.overHTTPS(r); got != c.want {
			t.Errorf("%q from %s with %q: https %t", c.setting, c.remote, c.header, got)
		}
		if w := httptest.NewRecorder(); true {
			srv.Handler().ServeHTTP(w, r)
			if got := w.Header().Get("Strict-Transport-Security") != ""; got != c.want {
				t.Errorf("%q from %s with %q: HSTS %t", c.setting, c.remote, c.header, got)
			}
		}
	}
}

// The docs session behind a proxy that sends Forwarded is the one of HTTPS.
func TestDocsSessionOverForwardedProto(t *testing.T) {
	h := newServer(t, withDocs(docsConfig{AccessKey: docsKey}), withTrustedProxies("192.0.2.0/24"), withClientIPHeader("Forwarded"))
	login := func(ip string, header map[string]string) *http.Cookie {
		c := &client{h: h, ip: ip}
		header["Sec-Fetch-Site"] = "same-origin"
		w := c.do("POST", "/_dovela/login", map[string][]string{"key": {docsKey}}, header)
		if ck := w.Result().Cookies(); w.Code == http.StatusSeeOther && len(ck) == 1 {
			return ck[0]
		}
		t.Fatalf("login from %s: %d", ip, w.Code)
		return nil
	}
	if ck := login("192.0.2.10", map[string]string{"Forwarded": "for=203.0.113.7;proto=https"}); ck.Name != "__Host-dovela_docs" || !ck.Secure {
		t.Errorf("behind the proxy: %+v", ck)
	}
	if ck := login("192.0.2.10", map[string]string{"X-Forwarded-Proto": "https"}); ck.Name != "dovela_docs" {
		t.Errorf("X-Forwarded-Proto with Forwarded chosen: %+v", ck)
	}
	if ck := login("203.0.113.5", map[string]string{"Forwarded": "for=203.0.113.7;proto=https"}); ck.Name != "dovela_docs" {
		t.Errorf("from a peer that is not trusted: %+v", ck)
	}
}

// A private peer that sends the configured header without being trusted is
// reported, with the name of that header.
func TestUntrustedForwardingNamesHeader(t *testing.T) {
	for setting, c := range map[string]struct{ header, value, label, rule string }{
		"":          {"X-Forwarded-For", "198.51.100.77", "sent X-Forwarded-For but", "overwrites or appends X-Forwarded-For"},
		"X-Real-IP": {"X-Real-IP", "198.51.100.77", "sent X-Real-IP but", "overwrites X-Real-IP (HTTP_CLIENT_IP_HEADER)"},
		"Forwarded": {"Forwarded", "for=198.51.100.77", "sent Forwarded but", "overwrites or appends Forwarded (HTTP_CLIENT_IP_HEADER)"},
	} {
		rec := &records{}
		srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()},
			WithLogger(slog.New(slog.NewTextHandler(rec, nil))), withAPIKeys(testKey), withRateLimit(0, 0), withTrustedProxies("10.0.0.0/8"), withClientIPHeader(setting))
		if err != nil {
			t.Fatal(err)
		}
		clientOf(srv, "172.18.0.5:1000")
		clientOf(srv, "10.0.0.2:1000", c.header, c.value)
		if n := warnings(rec); n != 0 {
			t.Fatalf("%q: %d warnings:\n%s", setting, n, rec.logged())
		}
		clientOf(srv, "172.18.0.5:1000", c.header, c.value)
		clientOf(srv, "172.18.0.5:1000", c.header, c.value)
		logged := rec.logged()
		if warnings(rec) != 1 || !strings.Contains(logged, c.label) || !strings.Contains(logged, c.rule) || strings.Contains(logged, "198.51.100.77") {
			t.Errorf("%q:\n%s", setting, logged)
		}
		// X-Forwarded-For from such a peer is reported with every setting:
		// a proxy in front most likely sends it.
		rec2 := &records{}
		srv2, _ := New(App{Manifest: []byte(testManifest), Routes: testRoutes()},
			WithLogger(slog.New(slog.NewTextHandler(rec2, nil))), withAPIKeys(testKey), withRateLimit(0, 0), withTrustedProxies("10.0.0.0/8"), withClientIPHeader(setting))
		clientOf(srv2, "172.18.0.5:1000", "X-Forwarded-For", "198.51.100.77")
		if warnings(rec2) != 1 || !strings.Contains(rec2.logged(), "sent X-Forwarded-For but") {
			t.Errorf("%q, X-Forwarded-For:\n%s", setting, rec2.logged())
		}
	}
}
