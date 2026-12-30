package dovela

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseOriginPattern(t *testing.T) {
	for entry, want := range map[string]originPattern{
		"https://*.example.com":       {"https://", ".example.com", ""},
		"http://*.example.com":        {"http://", ".example.com", ""},
		"  https://*.example.com\t":   {"https://", ".example.com", ""},
		"https://*.example.com:8443":  {"https://", ".example.com", "8443"},
		"https://*.example.com:1":     {"https://", ".example.com", "1"},
		"https://*.example.com:65535": {"https://", ".example.com", "65535"},
		// The default port of the scheme is no port, as browsers write origins.
		"https://*.example.com:443":                         {"https://", ".example.com", ""},
		"http://*.example.com:80":                           {"http://", ".example.com", ""},
		"https://*.example.com:80":                          {"https://", ".example.com", "80"},
		"http://*.example.com:443":                          {"http://", ".example.com", "443"},
		"https://*.apps.example.co.uk":                      {"https://", ".apps.example.co.uk", ""},
		"https://*.xn--bcher-kva.example":                   {"https://", ".xn--bcher-kva.example", ""},
		"https://*.1example.com":                            {"https://", ".1example.com", ""},
		"https://*." + strings.Repeat("a", 63) + ".example": {"https://", "." + strings.Repeat("a", 63) + ".example", ""},
	} {
		got, err := parseOriginPattern(entry)
		if err != nil || got != want {
			t.Errorf("%q: %+v, %v; want %+v", entry, got, err, want)
		}
	}
	long := strings.TrimSuffix(strings.Repeat(strings.Repeat("a", 62)+".", 4), ".") // 251 bytes
	for _, entry := range []string{
		"", " ", "*", "null", "https://", "https://*", "https://*.", "https://*.com", "https://*.localhost",
		"https://app.*.example.com", "https://*.*.example.com", "https://*example.com", "https://a*.example.com",
		"https://*a.example.com", "https://**.example.com", "https://*.example.*",
		"https://*.example.com/", "https://*.example.com/path", "https://*.example.com?x=1", "https://*.example.com#f",
		"https://user@*.example.com", "https://user:pw@*.example.com", `https://*.example.com\@evil.example`,
		"https://*.example.com:0", "https://*.example.com:65536", "https://*.example.com:080", "https://*.example.com:",
		"https://*.example.com:abc", "https://*.example.com:443:1", "https://*.example.com:-1", "https://*.example.com:+80",
		"ftp://*.example.com", "ws://*.example.com", "wss://*.example.com", "HTTPS://*.example.com", "//*.example.com", "*.example.com",
		"https://*.Example.com", "https://*.exa_mple.com", "https://*.example..com", "https://*.example.com.", "https://*..example.com",
		"https://*.168.1.1", "https://*.10.0.0.1", "https://*.example.123", "https://*.[::1]", "https://*.::1",
		"https://*.b\u00fccher.example", "https://*.example.com ok", "https://*.exam ple.com",
		"https://*." + strings.Repeat("a", 64) + ".example", "https://*." + long + ".example",
	} {
		if p, err := parseOriginPattern(entry); err == nil {
			t.Errorf("%q accepted as %+v", entry, p)
		} else if strings.ContainsAny(err.Error(), "\n\r") {
			t.Errorf("%q: the error has a line break", entry)
		}
	}
	// An IP address in brackets is refused as one, not for its port.
	for _, entry := range []string{"https://*.[::1]", "https://*.[::1]:8443", "https://*.[2001:db8::1]"} {
		if _, err := parseOriginPattern(entry); err == nil || !strings.Contains(err.Error(), "not an IP address") {
			t.Errorf("%q: %v", entry, err)
		}
	}
	// An origin without a wildcard belongs in the other list, and the error says so.
	if _, err := parseOriginPattern("https://app.example.com"); err == nil || !strings.Contains(err.Error(), "HTTP_CORS_ORIGINS") {
		t.Errorf("no wildcard: %v", err)
	}
}

func TestOriginPatternMatch(t *testing.T) {
	plain, _ := parseOriginPattern("https://*.example.com")
	port, _ := parseOriginPattern("https://*.example.com:8443")
	kite, _ := parseOriginPattern("https://*.kites.example")
	type row struct {
		p      originPattern
		origin string
		want   bool
	}
	rows := []row{
		{plain, "https://app.example.com", true},
		{plain, "https://APP.Example.COM", true},
		{plain, "https://a-b.example.com", true},
		{plain, "https://xn--bcher-kva.example.com", true},
		{plain, "https://" + strings.Repeat("a", 63) + ".example.com", true},
		{port, "https://app.example.com:8443", true},

		// One label, the scheme and the port of the pattern.
		{plain, "https://example.com", false},
		{plain, "https://.example.com", false},
		{plain, "https://a.b.example.com", false},
		{plain, "http://app.example.com", false},
		{plain, "HTTPS://app.example.com", false},
		{plain, "https://app.example.com:8443", false},
		{plain, "https://app.example.com:443", false},
		{plain, "https://app.example.com:", false},
		{port, "https://app.example.com", false},
		{port, "https://app.example.com:08443", false},
		{port, "https://app.example.com:84430", false},
		{port, "https://app.example.com:8443/", false},
		{plain, "https://" + strings.Repeat("a", 64) + ".example.com", false},

		// Suffix tricks.
		{plain, "https://evilexample.com", false},
		{plain, "https://example.com.evil.example", false},
		{plain, "https://app.example.com.evil.example", false},
		{plain, "https://app.example.com.", false},
		{plain, "https://evil.example#.example.com", false},
		{plain, "https://evil.example/.example.com", false},
		{plain, "https://evil.example?.example.com", false},
		{plain, `https://evil.example\.example.com`, false},
		{plain, "https://evil.example%2f.example.com", false},
		{plain, "https://evil.example%00.example.com", false},

		// Things a strict origin never holds.
		{plain, "https://app.example.com/", false},
		{plain, "https://app.example.com/path", false},
		{plain, "https://user@app.example.com", false},
		{plain, "https://user:pw@app.example.com", false},
		{plain, "https://app.example.com@evil.example", false},
		{plain, "https://[::1]", false},
		{plain, "https://[::1].example.com", false},
		{plain, "https://app.example.com ", false},
		{plain, " https://app.example.com", false},
		{plain, "https://app .example.com", false},
		{plain, "https://app\x00.example.com", false},
		{plain, "https://app\r\nX-Injected: 1.example.com", false},
		{plain, "https://\u00e4pp.example.com", false},
		{plain, "https://app_1.example.com", false},
		{plain, "https://*.example.com", false},
		{plain, "null", false},
		{plain, "", false},
		{plain, "https://", false},
		{plain, "https://" + strings.Repeat("a", 600) + ".example.com", false},
		{plain, "https://app.example.com" + strings.Repeat(" ", 600), false},

		// Only ASCII letters lose their case: the Kelvin sign is not a "k".
		{kite, "https://app.kites.example", true},
		{kite, "https://app.KITES.example", true},
		{kite, "https://app.\u212aites.example", false},
		{kite, "https://app.kite\u017f.example", false},
	}
	for _, r := range rows {
		if got := r.p.match(r.origin); got != r.want {
			t.Errorf("%+v match %q = %t", r.p, r.origin, got)
		}
	}
	// The length is bounded before anything is compared.
	if exact := "https://" + strings.Repeat("a", 63) + ".example.com"; len(exact) > maxOriginBytes {
		t.Fatal("the test origin is too long")
	}
	if matchOriginPatterns(nil, "https://app.example.com") {
		t.Error("no patterns matched")
	}
	if n := testing.AllocsPerRun(100, func() { plain.match("https://app.example.com") }); n != 0 {
		t.Errorf("match allocates %v times", n)
	}
}

func FuzzOriginPatternMatch(f *testing.F) {
	for _, s := range []string{"https://app.example.com", "https://example.com", "https://a.b.example.com", "https://evil.example#.example.com", "null", "https://APP.EXAMPLE.COM:8443", "https://app.example.com."} {
		f.Add("https://*.example.com", s)
		f.Add("https://*.example.com:8443", s)
	}
	f.Fuzz(func(t *testing.T, entry, origin string) {
		p, err := parseOriginPattern(entry)
		if err != nil {
			if p != (originPattern{}) {
				t.Fatalf("%q refused with a pattern", entry)
			}
			return
		}
		if !p.match(origin) {
			return
		}
		// What matched is scheme, one label, the domain and the port of the
		// pattern, and nothing else.
		rest, ok := strings.CutPrefix(origin, p.scheme)
		if !ok || len(origin) > maxOriginBytes {
			t.Fatalf("%q matched %+v", origin, p)
		}
		host := rest
		if p.port != "" {
			if host, ok = strings.CutSuffix(rest, ":"+p.port); !ok {
				t.Fatalf("%q matched %+v without its port", origin, p)
			}
		}
		lower := strings.ToLower(host)
		if !strings.HasSuffix(lower, p.suffix) || len(lower) != len(host) {
			t.Fatalf("%q matched %+v without its domain", origin, p)
		}
		label := host[:len(host)-len(p.suffix)]
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
			t.Fatalf("%q matched %+v with the label %q", origin, p, label)
		}
	})
}

func TestCORSPatternSettings(t *testing.T) {
	apply := func(opts ...Option) error {
		s := defaultSettings()
		for _, o := range opts {
			o(&s)
		}
		return errors.Join(s.errs...)
	}
	if err := apply(withCORSPatterns("https://*.example.com", "http://*.dev.example.com:3000")); err != nil {
		t.Error(err)
	}
	if err := apply(withCORSPatterns("https://*.example.com", "https://*.com")); err == nil || !strings.Contains(err.Error(), `"https://*.com"`) {
		t.Errorf("a bad entry: %v", err)
	}
	many := make([]string, maxOriginPatterns+1)
	for i := range many {
		many[i] = fmt.Sprintf("https://*.d%d.example.com", i)
	}
	if err := apply(withCORSPatterns(many...)); err == nil || !strings.Contains(err.Error(), "at most 64") {
		t.Errorf("65 entries: %v", err)
	}
	if err := apply(withCORSPatterns(many[:maxOriginPatterns]...)); err != nil {
		t.Errorf("64 entries: %v", err)
	}
	// Through Settings: the entry of v1.2.0 with a "*" stays accepted in
	// HTTP_CORS_ORIGINS, where it matches nothing and is warned about.
	s := plainSettings()
	s.HTTP.CORSOrigins = []string{"https://*.example.com", "https://shop.example"}
	var logs strings.Builder
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append(s.Options(), WithLogger(jsonLogger(&logs)), withAPIKeys(testKey))...)
	if err != nil {
		t.Fatal(err)
	}
	if got := srv.matchOrigin("https://app.example.com"); got != originNone {
		t.Errorf("an entry of HTTP_CORS_ORIGINS with a * matched: %v", got)
	}
	if n := strings.Count(logs.String(), "use HTTP_CORS_ORIGIN_PATTERNS"); n != 1 || !strings.Contains(logs.String(), `"origin":"https://*.example.com"`) {
		t.Errorf("%d warnings:\n%s", n, logs.String())
	}
	s.HTTP.CORSOrigins, s.HTTP.CORSOriginPatterns = []string{"*"}, []string{"https://*.example.com"}
	logs.Reset()
	if _, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append(s.Options(), WithLogger(jsonLogger(&logs)), withAPIKeys(testKey))...); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "HTTP_CORS_ORIGIN_PATTERNS") {
		t.Errorf("a warning for * alone:\n%s", logs.String())
	}
	s.HTTP.CORSOriginPatterns = []string{"https://app.example.com"}
	if _, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append(s.Options(), quiet(), withAPIKeys(testKey))...); err == nil {
		t.Error("a pattern without a wildcard was accepted")
	}
}

// By name wins over a pattern, and a pattern over "*", whatever the order of
// the lists.
func TestMatchOrigin(t *testing.T) {
	const named, sub, other = "https://app.example.com", "https://beta.example.com", "https://evil.example"
	for name, c := range map[string]struct {
		origins, patterns   []string
		named, sub, another originMatch
	}{
		"nothing":              {nil, nil, originNone, originNone, originNone},
		"name":                 {[]string{named}, nil, originNamed, originNone, originNone},
		"any":                  {[]string{"*"}, nil, originAny, originAny, originAny},
		"pattern":              {nil, []string{"https://*.example.com"}, originByPattern, originByPattern, originNone},
		"name, any":            {[]string{named, "*"}, nil, originNamed, originAny, originAny},
		"any, name":            {[]string{"*", named}, nil, originNamed, originAny, originAny},
		"name, pattern":        {[]string{named}, []string{"https://*.example.com"}, originNamed, originByPattern, originNone},
		"any, pattern":         {[]string{"*"}, []string{"https://*.example.com"}, originByPattern, originByPattern, originAny},
		"any, name, pattern":   {[]string{"*", named}, []string{"https://*.example.com"}, originNamed, originByPattern, originAny},
		"name, any, pattern":   {[]string{named, "*"}, []string{"https://*.example.com"}, originNamed, originByPattern, originAny},
		"other pattern":        {nil, []string{"https://*.example.org", "http://*.example.com"}, originNone, originNone, originNone},
		"dead entry with star": {[]string{"https://*.example.com"}, nil, originNone, originNone, originNone},
	} {
		for _, patternsFirst := range []bool{false, true} {
			opts := []Option{quiet(), withAPIKeys(testKey)}
			cors, patterns := withCORS(c.origins...), withCORSPatterns(c.patterns...)
			if patternsFirst {
				opts = append(opts, patterns, cors)
			} else {
				opts = append(opts, cors, patterns)
			}
			srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, opts...)
			if err != nil {
				t.Fatal(name, err)
			}
			if a, b, o := srv.matchOrigin(named), srv.matchOrigin(sub), srv.matchOrigin(other); a != c.named || b != c.sub || o != c.another {
				t.Errorf("%s (patterns first %t): %d %d %d, want %d %d %d", name, patternsFirst, a, b, o, c.named, c.sub, c.another)
			}
			if srv.matchOrigin("") != originNone {
				t.Errorf("%s: no origin is allowed", name)
			}
			if c.named == originNamed && srv.matchOrigin(strings.ToUpper(named)) != originNamed {
				t.Errorf("%s: a named origin in upper case", name)
			}
		}
	}
	if !(originNone < originAny && originAny < originByPattern && originByPattern < originNamed) {
		t.Error("the answers are not ordered from the weakest")
	}
}

// corsHeaders are the headers that CORS sets, as one text.
func corsHeadersOf(w *httptest.ResponseRecorder) string {
	var b strings.Builder
	for _, k := range []string{"Access-Control-Allow-Origin", "Access-Control-Expose-Headers", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers",
		"Access-Control-Max-Age", "Access-Control-Allow-Credentials", "Access-Control-Allow-Private-Network", "Vary"} {
		fmt.Fprintf(&b, "%s=%q\n", k, w.Header().Values(k))
	}
	return fmt.Sprintf("%d\n%s", w.Code, b.String())
}

// An origin that a pattern allows gets what an origin listed by name gets.
// A pattern written with the default port of its scheme allows the origin as
// browsers send it, which never has that port.
func TestCORSPatternDefaultPort(t *testing.T) {
	h := newServer(t, withCORSPatterns("https://*.example.com:443", "http://*.example.org:80", "https://*.example.net:8443"))
	for origin, allowed := range map[string]bool{
		"https://app.example.com":      true,
		"http://app.example.org":       true,
		"https://app.example.net:8443": true,
		"https://app.example.com:443":  false, // no browser writes it
		"http://app.example.org:80":    false,
		"http://app.example.com":       false,
		"https://app.example.org":      false,
		"https://app.example.com:80":   false,
		"https://app.example.net":      false,
		"https://app.example.net:443":  false,
	} {
		w := do(h, "GET", "/items", map[string]string{"Origin": origin})
		if got := w.Header().Get("Access-Control-Allow-Origin"); (got == origin) != allowed || (got != "" && got != origin) {
			t.Errorf("%s: Access-Control-Allow-Origin %q, allowed %t", origin, got, allowed)
		}
	}
}

func TestCORSPatternHeaders(t *testing.T) {
	const origin = "https://app.example.com"
	byName := newServer(t, withCORS(origin))
	byPattern := newServer(t, withCORSPatterns("https://*.example.com"))
	preflight := map[string]string{"Origin": origin, "Access-Control-Request-Method": "GET"}
	for name, send := range map[string]func(h http.Handler) *httptest.ResponseRecorder{
		"preflight": func(h http.Handler) *httptest.ResponseRecorder { return do(h, "OPTIONS", "/items", preflight) },
		"simple": func(h http.Handler) *httptest.ResponseRecorder {
			return do(h, "GET", "/items", map[string]string{"Origin": origin})
		},
		"error": func(h http.Handler) *httptest.ResponseRecorder {
			return do(h, "GET", "/items/1", map[string]string{"Origin": origin})
		},
		"no origin": func(h http.Handler) *httptest.ResponseRecorder { return do(h, "GET", "/items", nil) },
	} {
		a, b := corsHeadersOf(send(byName)), corsHeadersOf(send(byPattern))
		if a != b {
			t.Errorf("%s: by name\n%s\nby pattern\n%s", name, a, b)
		}
		if name == "preflight" && (!strings.Contains(b, `Access-Control-Allow-Origin=["`+origin+`"]`) || !strings.HasPrefix(b, "204\n") || !strings.Contains(b, `Access-Control-Max-Age=["600"]`)) {
			t.Errorf("preflight:\n%s", b)
		}
		if name == "no origin" && !strings.Contains(b, `Vary=["Origin"]`) {
			t.Errorf("no Vary with patterns alone:\n%s", b)
		}
	}
	// The origin is echoed as the browser sent it, and only when it matched.
	if got := do(byPattern, "GET", "/items", map[string]string{"Origin": "https://APP.example.com"}).Header().Get("Access-Control-Allow-Origin"); got != "https://APP.example.com" {
		t.Errorf("echo: %q", got)
	}
	for _, o := range []string{"https://evil.example", "https://example.com", "https://a.b.example.com", "http://app.example.com", "https://app.example.com:8443",
		"https://app.example.com.evil.example", "https://evilexample.com", "null", "https://app.example.com/", "https://" + strings.Repeat("a", 600) + ".example.com"} {
		if w := do(byPattern, "GET", "/items", map[string]string{"Origin": o}); w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%q: %d %q", o, w.Code, w.Header().Get("Access-Control-Allow-Origin"))
		}
		w := do(byPattern, "OPTIONS", "/items", map[string]string{"Origin": o, "Access-Control-Request-Method": "GET"})
		if w.Code != 403 || !strings.Contains(w.Body.String(), "cors_origin_not_allowed") || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("preflight of %q: %d %s", o, w.Code, w.Body)
		}
	}
	// With "*" listed, the answer stays the one of v1.2.0.
	both := newServer(t, withCORS("*"), withCORSPatterns("https://*.example.com"))
	if got := do(both, "GET", "/items", map[string]string{"Origin": origin}).Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("with *: %q", got)
	}
}

func TestCORSMaxAge(t *testing.T) {
	const origin = "https://app.example.com"
	age := func(opts ...Option) string {
		t.Helper()
		h := newServer(t, append([]Option{withCORS(origin)}, opts...)...)
		return do(h, "OPTIONS", "/items", map[string]string{"Origin": origin, "Access-Control-Request-Method": "GET"}).Header().Get("Access-Control-Max-Age")
	}
	for want, opts := range map[string][]Option{
		"600":   nil,
		"90":    {withCORSMaxAge(90 * time.Second)},
		"1":     {withCORSMaxAge(time.Second + 999*time.Millisecond)}, // rounded down
		"86400": {withCORSMaxAge(24 * time.Hour)},
	} {
		if got := age(opts...); got != want {
			t.Errorf("max age %q, want %q", got, want)
		}
	}
	if got := age(withCORSMaxAge(0)); got != "600" {
		t.Errorf("0 by hand: %q", got)
	}

	// Through Settings: the bounds count only while CORS is on.
	load := func(change func(*HTTPSettings)) (settings, error) {
		s := DefaultSettings()
		change(&s.HTTP)
		st := defaultSettings()
		for _, o := range s.Options() {
			o(&st)
		}
		return st, errors.Join(st.errs...)
	}
	for _, d := range []time.Duration{25 * time.Hour, 500 * time.Millisecond, -time.Second} {
		if _, err := load(func(h *HTTPSettings) { h.CORSMaxAge = d }); err != nil {
			t.Errorf("%s without CORS: %v", d, err)
		}
		for name, change := range map[string]func(h *HTTPSettings){
			"origin":  func(h *HTTPSettings) { h.CORSOrigins, h.CORSMaxAge = []string{origin}, d },
			"pattern": func(h *HTTPSettings) { h.CORSOriginPatterns, h.CORSMaxAge = []string{"https://*.example.com"}, d },
		} {
			if _, err := load(change); err == nil || !strings.Contains(err.Error(), "HTTP_CORS_MAX_AGE must be from 1s to 24h") {
				t.Errorf("%s with an %s: %v", d, name, err)
			}
		}
	}
	st, err := load(func(h *HTTPSettings) { h.CORSOrigins, h.CORSMaxAge = []string{origin}, 0 })
	if err != nil || st.corsMaxAge != "600" {
		t.Errorf("0 by hand through Settings: %q, %v", st.corsMaxAge, err)
	}
	if st, err = load(func(h *HTTPSettings) { h.CORSOrigins, h.CORSMaxAge = []string{origin}, 2*time.Hour }); err != nil || st.corsMaxAge != "7200" {
		t.Errorf("2h: %q, %v", st.corsMaxAge, err)
	}
	// In Spanish too.
	s := DefaultSettings()
	s.Language, s.HTTP.CORSOrigins, s.HTTP.CORSMaxAge = "es", []string{origin}, 48*time.Hour
	if err := s.check(); err == nil || !strings.Contains(err.Error(), "HTTP_CORS_MAX_AGE debe estar entre 1s y 24h") {
		t.Errorf("es: %v", err)
	}
}

// Private Network Access is answered for origins listed by name, never for
// "*" or a pattern alone.
func TestCORSPrivateNetwork(t *testing.T) {
	const named, sub = "https://app.example.com", "https://beta.example.com"
	pna := func(h http.Handler, origin, requested string) (allow string, vary []string) {
		header := map[string]string{"Origin": origin, "Access-Control-Request-Method": "GET"}
		if requested != "" {
			header["Access-Control-Request-Private-Network"] = requested
		}
		w := do(h, "OPTIONS", "/items", header)
		return w.Header().Get("Access-Control-Allow-Private-Network"), w.Header().Values("Vary")
	}
	on := withCORSPrivateNetwork()
	for name, c := range map[string]struct {
		opts              []Option
		origin, requested string
		want              string
	}{
		"named":                  {[]Option{withCORS(named), on}, named, "true", "true"},
		"named, other case":      {[]Option{withCORS(named), on}, "https://APP.example.com", "true", "true"},
		"pattern alone":          {[]Option{withCORSPatterns("https://*.example.com"), on}, named, "true", ""},
		"any alone":              {[]Option{withCORS("*"), on}, named, "true", ""},
		"any and pattern":        {[]Option{withCORS("*"), withCORSPatterns("https://*.example.com"), on}, named, "true", ""},
		"any, then name":         {[]Option{withCORS("*", named), on}, named, "true", "true"},
		"name, then any":         {[]Option{withCORS(named, "*"), on}, named, "true", "true"},
		"any and name, another":  {[]Option{withCORS("*", named), on}, sub, "true", ""},
		"name and pattern, sub":  {[]Option{withCORS(named), withCORSPatterns("https://*.example.com"), on}, sub, "true", ""},
		"name and pattern, name": {[]Option{withCORS(named), withCORSPatterns("https://*.example.com"), on}, named, "true", "true"},
		"off":                    {[]Option{withCORS(named)}, named, "true", ""},
		"not requested":          {[]Option{withCORS(named), on}, named, "", ""},
		"requested false":        {[]Option{withCORS(named), on}, named, "false", ""},
		"requested TRUE":         {[]Option{withCORS(named), on}, named, "TRUE", ""},
	} {
		h := newServer(t, c.opts...)
		allow, vary := pna(h, c.origin, c.requested)
		if allow != c.want {
			t.Errorf("%s: Access-Control-Allow-Private-Network %q, want %q", name, allow, c.want)
		}
		if has := strings.Contains(strings.Join(vary, ","), "Access-Control-Request-Private-Network"); has != (name != "off") {
			t.Errorf("%s: Vary %q", name, vary)
		}
	}
	// Only preflights: nothing changes on other requests, also when a
	// client sends the request header on one.
	h := newServer(t, withCORS(named), on)
	w := do(h, "GET", "/items", map[string]string{"Origin": named, "Access-Control-Request-Private-Network": "true"})
	if w.Header().Get("Access-Control-Allow-Private-Network") != "" || strings.Contains(strings.Join(w.Header().Values("Vary"), ","), "Private-Network") {
		t.Errorf("a simple request: %v", w.Header())
	}
	// An origin that is not allowed gets the refusal, without the header.
	w = do(h, "OPTIONS", "/items", map[string]string{"Origin": "https://evil.example", "Access-Control-Request-Method": "GET", "Access-Control-Request-Private-Network": "true"})
	if w.Code != 403 || w.Header().Get("Access-Control-Allow-Private-Network") != "" {
		t.Errorf("another origin: %d %v", w.Code, w.Header())
	}
}

// A pattern counts like "*" for a WebSocket: it opens the socket to its
// subdomains only when the handshake carries no cookie.
func TestSocketOriginPattern(t *testing.T) {
	for _, cookies := range []bool{false, true} {
		manifest := socketManifest
		if cookies {
			manifest = strings.Replace(socketManifest, `"status": 101, "stream": true, "message": {"name": "Item"}, "simulable": true}`,
				`"status": 101, "stream": true, "message": {"name": "Item"}, "simulable": true, "params": [{"name": "sid", "in": "cookie", "field": "S", "schema": {"type": "string"}}]}`, 1)
			if manifest == socketManifest {
				t.Fatal("the manifest did not change")
			}
		}
		u := &wires{opened: make(chan *wire, 100)}
		srv, err := New(App{Manifest: []byte(manifest), Routes: deskRoutes(receiving(func(context.Context, item) error { return nil }))},
			quiet(), withRateLimit(0, 0), withAPIKeys(socketKey1), WithWebSockets(u, WebSocketOptions{}),
			withCORS("https://shop.example"), withCORSPatterns("https://*.example.com"),
			WithBearer(func(context.Context, string) (Principal, error) { return Principal{}, fmt.Errorf("no tokens here") }))
		if err != nil {
			t.Fatal(err)
		}
		sub := 101
		if cookies {
			sub = 403
		}
		for origin, status := range map[string]int{
			"":                             101,
			"http://example.com":           101, // the same host
			"https://shop.example":         101, // by name
			"https://app.example.com":      sub,
			"https://APP.EXAMPLE.COM":      sub,
			"https://a.b.example.com":      403,
			"https://example.com.evil.dev": 403,
			"http://app.example.com":       403,
			"https://evil.example":         403,
			"null":                         403,
		} {
			header := []string{}
			if origin != "" {
				header = append(header, "Origin", origin)
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				srv.Handler().ServeHTTP(w, upgradeRequest("/items/desk", header...))
				done <- w
			}()
			var w *httptest.ResponseRecorder
			select {
			case conn := <-u.opened:
				close(conn.in)
				w = <-done
			case w = <-done:
			}
			if w.Code != status {
				t.Errorf("cookies %t, origin %q: %d, want %d", cookies, origin, w.Code, status)
			}
		}
	}
}
