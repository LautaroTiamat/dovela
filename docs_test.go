package dovela

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const docsKey = "docs-access-key-0123456789abcdefghij"

func docsServer(t *testing.T) http.Handler {
	t.Helper()
	return newServer(t, withDocs(docsConfig{AccessKey: docsKey}))
}

// client keeps the docs session cookie between requests, like a browser.
type client struct {
	h       http.Handler
	cookies map[string]*http.Cookie
	ip      string
}

func (c *client) do(method, target string, form url.Values, header map[string]string) *httptest.ResponseRecorder {
	var r *http.Request
	if form != nil {
		r = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	if c.ip != "" {
		r.RemoteAddr = c.ip + ":5555"
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	for _, ck := range c.cookies {
		r.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	for _, ck := range w.Result().Cookies() {
		if c.cookies == nil {
			c.cookies = map[string]*http.Cookie{}
		}
		if ck.MaxAge < 0 {
			delete(c.cookies, ck.Name)
		} else {
			c.cookies[ck.Name] = ck
		}
	}
	return w
}

var sameSite = map[string]string{"Origin": "http://example.com", "Sec-Fetch-Site": "same-origin"}

func (c *client) login(t *testing.T) {
	t.Helper()
	w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSite)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
}

var csrfMeta = regexp.MustCompile(`<meta name="dovela-csrf" content="([^"]+)">`)

func (c *client) csrf(t *testing.T) string {
	t.Helper()
	w := c.do("GET", "/_dovela/", nil, nil)
	m := csrfMeta.FindStringSubmatch(w.Body.String())
	if m == nil {
		t.Fatalf("no CSRF token on the overview page (%d)", w.Code)
	}
	return m[1]
}

func TestDocsRequireLogin(t *testing.T) {
	c := &client{h: docsServer(t)}
	w := c.do("GET", "/_dovela/endpoints/items.get", nil, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_dovela/login?next=%2Fendpoints%2Fitems.get" {
		t.Errorf("anonymous page: %d Location=%q", w.Code, w.Header().Get("Location"))
	}
	for _, p := range []string{"/_dovela/openapi.json", "/_dovela/manifest.json", "/_dovela/diagrams/er.svg"} {
		if w := c.do("GET", p, nil, nil); w.Code != http.StatusSeeOther {
			t.Errorf("anonymous %s: %d", p, w.Code)
		}
	}
	if w := c.do("POST", "/_dovela/api/simulate/items.get", nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous simulate: %d", w.Code)
	}
	if w := c.do("GET", "/_dovela/login", nil, nil); w.Code != 200 {
		t.Errorf("login page: %d", w.Code)
	}
	if w := c.do("GET", "/_dovela/assets/app.css", nil, nil); w.Code != 200 {
		t.Errorf("assets: %d", w.Code)
	}
	if w := c.do("GET", "/_dovela/assets/diagram.css", nil, nil); w.Code != 200 || !strings.Contains(w.Body.String(), ".st-node") {
		t.Errorf("diagram stylesheet: %d", w.Code)
	}
	if w := c.do("GET", "/_dovela", nil, nil); w.Code != http.StatusSeeOther {
		t.Errorf("prefix without slash: %d", w.Code)
	}
}

func TestDocsLogin(t *testing.T) {
	c := &client{h: docsServer(t)}
	if w := c.do("POST", "/_dovela/login", url.Values{"key": {"wrong"}}, sameSite); w.Code != http.StatusUnauthorized || len(c.cookies) != 0 {
		t.Errorf("wrong key: %d, cookies %v", w.Code, c.cookies)
	}
	cross := map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}
	if w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, cross); w.Code != http.StatusForbidden || len(c.cookies) != 0 {
		t.Errorf("cross-site login: %d", w.Code)
	}
	sameSiteHost := map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "same-site"}
	if w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSiteHost); w.Code != http.StatusForbidden || len(c.cookies) != 0 {
		t.Errorf("login from a sibling site: %d", w.Code)
	}
	oldBrowser := map[string]string{"Origin": "https://evil.example"}
	if w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, oldBrowser); w.Code != http.StatusForbidden || len(c.cookies) != 0 {
		t.Errorf("login from another origin without Sec-Fetch-Site: %d", w.Code)
	}
	// Behind a proxy that rewrites Host, the Origin names the public host;
	// the browser's Sec-Fetch-Site still vouches for the request.
	proxied := &client{h: c.h, ip: "192.0.2.44"}
	if w := proxied.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, map[string]string{"Origin": "https://docs.example.com", "Sec-Fetch-Site": "same-origin"}); w.Code != http.StatusSeeOther {
		t.Errorf("login behind a Host-rewriting proxy: %d", w.Code)
	}
	w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}, "next": {"/model"}}, sameSite)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_dovela/model" {
		t.Fatalf("login: %d Location=%q", w.Code, w.Header().Get("Location"))
	}
	ck := c.cookies["dovela_docs"]
	if ck == nil || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/_dovela/" {
		t.Fatalf("session cookie %+v", ck)
	}
	if strings.Contains(ck.Value, docsKey) {
		t.Fatal("the access key is in the cookie")
	}
	for _, p := range []string{"/_dovela/", "/_dovela/endpoints/items.get", "/_dovela/model", "/_dovela/architecture", "/_dovela/errors", "/_dovela/openapi.json", "/_dovela/manifest.json", "/_dovela/diagrams/er.svg", "/_dovela/diagrams/flow-items.get.mmd"} {
		if w := c.do("GET", p, nil, nil); w.Code != 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if w := c.do("GET", "/_dovela/nope", nil, nil); w.Code != 404 {
		t.Errorf("unknown docs page: %d", w.Code)
	}
}

func TestDocsOpenRedirect(t *testing.T) {
	c := &client{h: docsServer(t)}
	for _, next := range []string{"//evil.example", "https://evil.example", `/\evil.example`, "evil", "/\t/evil.example", "/\x00x", "/a\x7f", "/%2e%2e/evil", "/.%2E/x", "/..#", "/..?x", "/%2e%2e%2F "} {
		w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}, "next": {next}}, sameSite)
		if loc := w.Header().Get("Location"); loc != "/_dovela/" {
			t.Errorf("next=%q redirected to %q", next, loc)
		}
	}
	// Dot segments are resolved inside the docs, never above them.
	for next, want := range map[string]string{"/../../evil": "/_dovela/evil", "/model/../errors": "/_dovela/errors", "/endpoints/x/": "/_dovela/endpoints/x/"} {
		w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}, "next": {next}}, sameSite)
		if loc := w.Header().Get("Location"); loc != want {
			t.Errorf("next=%q redirected to %q, want %q", next, loc, want)
		}
	}
}

func TestDocsLoginRateLimit(t *testing.T) {
	c := &client{h: docsServer(t), ip: "198.51.100.7"}
	for i := 0; i < 10; i++ {
		c.do("POST", "/_dovela/login", url.Values{"key": {"wrong"}}, sameSite)
	}
	w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSite)
	if w.Code != http.StatusTooManyRequests || len(c.cookies) != 0 {
		t.Errorf("after 10 failures the right key gave %d", w.Code)
	}
	other := &client{h: c.h, ip: "198.51.100.8"}
	other.login(t)

	// Rotating IPv6 addresses inside one /56, the block of a home connection,
	// does not reset the count, even across its /64s.
	for i := 0; i < 10; i++ {
		(&client{h: c.h, ip: fmt.Sprintf("2001:db8:1:%x::1", i+1)}).do("POST", "/_dovela/login", url.Values{"key": {"wrong"}}, sameSite)
	}
	if w := (&client{h: c.h, ip: "2001:db8:1:2::ff"}).do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, sameSite); w.Code != http.StatusTooManyRequests {
		t.Errorf("IPv6 rotation inside a /56 evaded the limit: %d", w.Code)
	}
	(&client{h: c.h, ip: "2001:db8:2::1"}).login(t) // another /56 is another client
}

func TestDocsCSRF(t *testing.T) {
	c := &client{h: docsServer(t)}
	c.login(t)
	tok := c.csrf(t)
	w := c.do("POST", "/_dovela/api/simulate/items.get", nil, sameSite)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "csrf") {
		t.Errorf("simulate without token: %d %s", w.Code, w.Body)
	}
	h := map[string]string{"X-Dovela-CSRF": tok, "Origin": "https://evil.example"}
	if w := c.do("POST", "/_dovela/api/simulate/items.get", nil, h); w.Code != http.StatusForbidden {
		t.Errorf("simulate from another origin: %d", w.Code)
	}
	h = map[string]string{"X-Dovela-CSRF": tok + "x", "Sec-Fetch-Site": "same-origin"}
	if w := c.do("POST", "/_dovela/api/simulate/items.get", nil, h); w.Code != http.StatusForbidden {
		t.Errorf("simulate with a wrong token: %d", w.Code)
	}
	if w := c.do("POST", "/_dovela/logout", nil, sameSite); w.Code != http.StatusForbidden {
		t.Errorf("logout without token: %d", w.Code)
	}
	if w := c.do("POST", "/_dovela/logout", url.Values{"csrf": {tok}}, sameSite); w.Code != http.StatusSeeOther {
		t.Errorf("logout: %d %s", w.Code, w.Body)
	}
	if w := c.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusSeeOther {
		t.Errorf("after logout: %d", w.Code)
	}
}

func TestDocsSessionIsServerSide(t *testing.T) {
	c := &client{h: docsServer(t)}
	c.login(t)
	stolen := *c.cookies["dovela_docs"]
	tok := c.csrf(t)
	c.do("POST", "/_dovela/logout", url.Values{"csrf": {tok}}, sameSite)
	replay := &client{h: c.h, cookies: map[string]*http.Cookie{"dovela_docs": &stolen}}
	if w := replay.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusSeeOther {
		t.Errorf("a logged-out session cookie still works: %d", w.Code)
	}
	forged := &client{h: c.h, cookies: map[string]*http.Cookie{"dovela_docs": {Name: "dovela_docs", Value: strings.Repeat("A", 43)}}}
	if w := forged.do("GET", "/_dovela/", nil, nil); w.Code != http.StatusSeeOther {
		t.Errorf("a forged cookie works: %d", w.Code)
	}
}

func TestDocsHeaders(t *testing.T) {
	c := &client{h: docsServer(t)}
	c.login(t)
	w := c.do("GET", "/_dovela/", nil, nil)
	csp := w.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'", "form-action 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP allows inline code: %q", csp)
	}
	for _, k := range []string{"Cross-Origin-Opener-Policy", "X-Robots-Tag", "Permissions-Policy", "X-Frame-Options"} {
		if w.Header().Get(k) == "" {
			t.Errorf("%s missing", k)
		}
	}
	if got := w.Header().Get("Cross-Origin-Embedder-Policy"); got != "require-corp" {
		t.Errorf("Cross-Origin-Embedder-Policy = %q", got)
	}
	body := w.Body.String()
	checkNoInlineCode(t, "/_dovela/", body)
	if strings.Contains(body, docsKey) || strings.Contains(body, testKey) {
		t.Error("a key appears in the page")
	}
}

var (
	scriptTag   = regexp.MustCompile(`(?s)<script([^>]*)>(.*?)</script>`)
	inlineStyle = regexp.MustCompile(`<[^>]+\sstyle=`)
	inlineEvent = regexp.MustCompile(`<[^>]+\son[a-z]+=`)
)

// checkNoInlineCode fails if a page needs anything the docs CSP forbids:
// scripts other than external files and JSON data blocks, style attributes
// or inline event handlers.
func checkNoInlineCode(t *testing.T, name, body string) {
	t.Helper()
	for _, m := range scriptTag.FindAllStringSubmatch(body, -1) {
		attrs, content := m[1], m[2]
		if strings.Contains(attrs, `type="application/json"`) {
			if strings.Contains(content, "<") {
				t.Errorf("%s: a JSON data block contains an unescaped '<'", name)
			}
			continue
		}
		if !strings.Contains(attrs, " src=") || strings.TrimSpace(content) != "" {
			t.Errorf("%s: inline script <script%s>", name, attrs)
		}
	}
	if inlineStyle.MatchString(body) {
		t.Errorf("%s: the page has a style attribute", name)
	}
	if inlineEvent.MatchString(body) {
		t.Errorf("%s: the page has an inline event handler", name)
	}
}

func TestDocsPreferences(t *testing.T) {
	c := &client{h: docsServer(t)}
	// Preferences work before signing in, so the sign-in page can be read too.
	w := c.do("GET", "/_dovela/login?lang=es&next=%2Fmodel", nil, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_dovela/login?next=%2Fmodel" {
		t.Fatalf("?lang=es: %d Location=%q", w.Code, w.Header().Get("Location"))
	}
	lc := c.cookies["dovela_docs_lang"]
	if lc == nil || lc.Value != "es" || !lc.HttpOnly || lc.Path != "/_dovela/" || lc.SameSite != http.SameSiteLaxMode || lc.MaxAge <= 0 {
		t.Fatalf("language cookie: %+v", lc)
	}
	if body := c.do("GET", "/_dovela/login", nil, nil).Body.String(); !strings.Contains(body, `<html lang="es"`) || !strings.Contains(body, "Documentación de la API") {
		t.Error("the sign-in page is not in Spanish after ?lang=es")
	}

	c.do("GET", "/_dovela/login?theme=dark", nil, nil)
	tc := c.cookies["dovela_docs_theme"]
	if tc == nil || tc.Value != "dark" || tc.HttpOnly || tc.Path != "/_dovela/" {
		t.Fatalf("theme cookie: %+v", tc)
	}
	if body := c.do("GET", "/_dovela/login", nil, nil).Body.String(); !strings.Contains(body, `data-theme="dark"`) {
		t.Error("the theme cookie is ignored")
	}

	// Unknown values are dropped, never echoed.
	w = c.do("GET", "/_dovela/login?lang=xx&theme=%22%3E", nil, nil)
	if w.Code != http.StatusSeeOther || c.cookies["dovela_docs_lang"].Value != "es" || c.cookies["dovela_docs_theme"].Value != "dark" {
		t.Errorf("invalid preferences changed a cookie: %d", w.Code)
	}
	forged := &client{h: c.h, cookies: map[string]*http.Cookie{
		"dovela_docs_lang":  {Name: "dovela_docs_lang", Value: "xx"},
		"dovela_docs_theme": {Name: "dovela_docs_theme", Value: "<script>"},
	}}
	body := forged.do("GET", "/_dovela/login", nil, nil).Body.String()
	if !strings.Contains(body, `<html lang="en" data-theme="system"`) {
		t.Error("forged preference cookies are not replaced by the defaults")
	}

	// The redirect never leaves the docs.
	w = c.do("GET", "/_dovela//evil.example.com?lang=en", nil, nil)
	if loc := w.Header().Get("Location"); !strings.HasPrefix(loc, "/_dovela/") || strings.HasPrefix(loc, "/_dovela//") {
		t.Errorf("preference redirect to %q", loc)
	}
}

func TestDocsLanguageDefault(t *testing.T) {
	cases := []struct {
		name string
		opts []Option
		want string
	}{
		{"default", []Option{withDocs(docsConfig{AccessKey: docsKey})}, "en"},
		{"docs field", []Option{withDocs(docsConfig{AccessKey: docsKey, Language: "es"})}, "es"},
		{"API language", []Option{withLanguage("es"), withDocs(docsConfig{AccessKey: docsKey})}, "es"},
		{"docs field wins", []Option{withLanguage("es"), withDocs(docsConfig{AccessKey: docsKey, Language: "en"})}, "en"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &client{h: newServer(t, tc.opts...)}
			if body := c.do("GET", "/_dovela/login", nil, nil).Body.String(); !strings.Contains(body, `<html lang="`+tc.want+`"`) {
				t.Errorf("docs language is not %q", tc.want)
			}
		})
	}
	_, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: docsKey, Language: "fr"}))
	if err == nil || !strings.Contains(err.Error(), "docs language") {
		t.Errorf("an unsupported docs language was accepted: %v", err)
	}
}

// Every page renders in both languages, without template errors or untranslated keys.
func TestDocsPagesRender(t *testing.T) {
	pages := []string{"/_dovela/", "/_dovela/architecture", "/_dovela/model", "/_dovela/errors", "/_dovela/endpoints/items.get", "/_dovela/endpoints/items.list"}
	for _, l := range []string{"en", "es"} {
		c := &client{h: docsServer(t)}
		c.do("GET", "/_dovela/login?lang="+l, nil, nil)
		c.login(t)
		for _, p := range pages {
			w := c.do("GET", p, nil, nil)
			body := w.Body.String()
			if w.Code != http.StatusOK || !strings.Contains(body, "</html>") {
				t.Errorf("%s %s: %d", l, p, w.Code)
				continue
			}
			if !strings.Contains(body, `<html lang="`+l+`"`) {
				t.Errorf("%s %s: wrong language", l, p)
			}
			if m := regexp.MustCompile(`>\s*((?:nav|ep|try|col|err|arch|model|ov|stat|schema|layer|login|search|pref)\.[a-zA-Z.]+)\s*<`).FindStringSubmatch(body); m != nil {
				t.Errorf("%s %s: untranslated key %q", l, p, m[1])
			}
			checkNoInlineCode(t, l+" "+p, body)
		}
		if l == "es" {
			if body := c.do("GET", "/_dovela/", nil, nil).Body.String(); !strings.Contains(body, ">Inicio<") {
				t.Error("the Spanish overview is not translated")
			}
		}
		if w := c.do("GET", "/_dovela/endpoints/nope", nil, nil); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "404") {
			t.Errorf("%s unknown endpoint: %d", l, w.Code)
		}
	}
}

// The CSRF token changes on every page (so it can be compressed safely) and
// every copy of it is accepted.
func TestDocsMaskedCSRF(t *testing.T) {
	c := &client{h: docsServer(t)}
	c.login(t)
	a, b := c.csrf(t), c.csrf(t)
	if a == b {
		t.Fatal("the CSRF token is the same on two responses")
	}
	for _, tok := range []string{a, b} {
		w := c.do("POST", "/_dovela/api/simulate/items.get", nil, map[string]string{"X-Dovela-CSRF": tok, "Sec-Fetch-Site": "same-origin"})
		if w.Code == http.StatusForbidden {
			t.Errorf("a masked token was rejected: %s", w.Body)
		}
	}
	// Another first character: its six bits are all part of the token, so
	// the tampered one always differs. (The last characters also carry bits
	// that are not, and replacing them left the token as it was once in
	// 1024 runs.)
	first := "A"
	if a[0] == 'A' {
		first = "B"
	}
	w := c.do("POST", "/_dovela/api/simulate/items.get", nil, map[string]string{"X-Dovela-CSRF": first + a[1:], "Sec-Fetch-Site": "same-origin"})
	if w.Code != http.StatusForbidden {
		t.Errorf("a tampered token was accepted: %d", w.Code)
	}
}

func TestDocsCompressionAndCaching(t *testing.T) {
	c := &client{h: docsServer(t)}
	c.login(t)
	w := c.do("GET", "/_dovela/", nil, map[string]string{"Accept-Encoding": "gzip, br"})
	if w.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("page not compressed: %v", w.Header())
	}
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("a signed-in page is cacheable: %q", cc)
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	page, err := io.ReadAll(zr)
	if err != nil || !strings.Contains(string(page), "<!doctype html>") {
		t.Fatalf("compressed page: %v", err)
	}

	m := regexp.MustCompile(`href="(/_dovela/assets/app\.css\?v=[^"]+)"`).FindStringSubmatch(string(page))
	if m == nil {
		t.Fatal("no versioned stylesheet link")
	}
	w = c.do("GET", m[1], nil, map[string]string{"Accept-Encoding": "gzip"})
	if w.Code != 200 || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") || w.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("versioned asset: %d %v", w.Code, w.Header())
	}
	w = c.do("GET", "/_dovela/assets/app.js", nil, nil)
	etag := w.Header().Get("ETag")
	if w.Code != 200 || etag == "" || !strings.Contains(w.Header().Get("Cache-Control"), "no-cache") || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("unversioned asset: %d %v", w.Code, w.Header())
	}
	if w := c.do("GET", "/_dovela/assets/app.js", nil, map[string]string{"If-None-Match": etag}); w.Code != http.StatusNotModified {
		t.Errorf("revalidation: %d", w.Code)
	}
	if n := w.Header().Get("Content-Length"); n != strconv.Itoa(w.Body.Len()) {
		t.Errorf("Content-Length %q for %d bytes", n, w.Body.Len())
	}
	// Each encoding has an entity tag of its own, and either revalidates;
	// so does *.
	gz := c.do("GET", "/_dovela/assets/app.js", nil, map[string]string{"Accept-Encoding": "gzip"})
	if gz.Header().Get("Content-Encoding") != "gzip" || gz.Header().Get("ETag") == etag || gz.Header().Get("Content-Length") != strconv.Itoa(gz.Body.Len()) {
		t.Errorf("gzip representation: %v", gz.Header())
	}
	for _, m := range []string{gz.Header().Get("ETag"), "W/" + etag, "*", `"other", ` + etag} {
		if w := c.do("GET", "/_dovela/assets/app.js", nil, map[string]string{"If-None-Match": m}); w.Code != http.StatusNotModified {
			t.Errorf("If-None-Match %s: %d", m, w.Code)
		}
	}
	if w := c.do("GET", "/_dovela/assets/app.js", nil, map[string]string{"If-None-Match": `"other"`}); w.Code != http.StatusOK {
		t.Errorf("another version: %d", w.Code)
	}
	if w := c.do("HEAD", "/_dovela/assets/app.js", nil, nil); w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Content-Length") == "" {
		t.Errorf("HEAD: %d, %d bytes, %v", w.Code, w.Body.Len(), w.Header())
	}
	if w := c.do("GET", "/_dovela/assets/nope.js", nil, nil); w.Code != http.StatusNotFound {
		t.Errorf("unknown asset: %d", w.Code)
	}
}

func TestDocsSearchIndex(t *testing.T) {
	c := &client{h: docsServer(t)}
	w := c.do("GET", "/_dovela/search.json", nil, nil)
	if w.Code != http.StatusUnauthorized || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Errorf("anonymous search index: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	c.login(t)
	w = c.do("GET", "/_dovela/search.json", nil, nil)
	var items []map[string]string // k: kind, t: title, u: URL, m: method
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
		t.Fatalf("search index: %v (%d)", err, w.Code)
	}
	found := false
	for _, it := range items {
		if it["k"] == "endpoint" && it["t"] == "/items/{id}" && it["u"] == "/_dovela/endpoints/items.get" && it["m"] == "GET" {
			found = true
		}
		if !strings.HasPrefix(it["u"], "/_dovela/") {
			t.Errorf("search result outside the docs: %q", it["u"])
		}
	}
	if !found {
		t.Errorf("the search index lacks items.get: %s", w.Body)
	}
}

func TestDocsSimulationUnavailableWithoutSimulator(t *testing.T) {
	c := &client{h: docsServer(t)}
	c.login(t)
	tok := c.csrf(t)
	w := c.do("POST", "/_dovela/api/simulate/items.get", nil, map[string]string{"X-Dovela-CSRF": tok, "Sec-Fetch-Site": "same-origin"})
	if w.Code < 400 || w.Code == http.StatusForbidden {
		t.Errorf("simulate without a simulator: %d %s", w.Code, w.Body)
	}
}

// A traced send is a real request: the API key is checked, errors come back
// as the API wrote them, nothing is rolled back, and forwarding headers in the
// request cannot change the client address the server sees.
func TestDocsSend(t *testing.T) {
	c := &client{h: docsServer(t)}
	c.login(t)
	tok := c.csrf(t)
	send := func(id, body string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest("POST", "/_dovela/api/send/"+id, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Dovela-CSRF", tok)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		for _, ck := range c.cookies {
			r.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		c.h.ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	code, res := send("items.get", `{"path":{"id":"1"},"headers":{"X-API-Key":"`+testKey+`"}}`)
	if code != http.StatusOK || res["status"] != float64(200) || res["rolled_back"] != false {
		t.Fatalf("send with the key: %d %v", code, res)
	}
	if body, _ := res["body"].(map[string]any); body["id"] != float64(1) {
		t.Errorf("body = %v", res["body"])
	}
	if hdrs, _ := res["headers"].(map[string]any); hdrs["X-Request-Id"] == nil {
		t.Errorf("the request skipped the middleware: headers %v", res["headers"])
	}
	if _, res = send("items.get", `{"path":{"id":"1"}}`); res["status"] != float64(401) {
		t.Errorf("send without the key: API status %v, want 401", res["status"])
	}
	if _, res = send("items.get", `{"path":{"id":"7"},"headers":{"X-API-Key":"`+testKey+`","X-Forwarded-For":"203.0.113.9"}}`); res["status"] != float64(404) {
		t.Errorf("send of a missing item: API status %v, want 404", res["status"])
	}
	if code, _ = send("items.nope", `{}`); code != http.StatusNotFound {
		t.Errorf("send to an unknown endpoint: %d", code)
	}
	if code, _ = send("items.get", `{"path":{"id":"1"},"secret":1}`); code != http.StatusBadRequest {
		t.Errorf("send with unknown fields: %d", code)
	}
	w := c.do("POST", "/_dovela/api/send/items.get", nil, map[string]string{"Sec-Fetch-Site": "same-origin"})
	if w.Code != http.StatusForbidden {
		t.Errorf("send without CSRF: %d", w.Code)
	}
}

// Browsers send "Origin: null" on form posts when the page's referrer policy
// is strict. Sign-in must still work from the docs' own login page, and only
// the browser's Sec-Fetch-Site may vouch for an opaque origin.
func TestDocsLoginOpaqueOrigin(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"same-origin", map[string]string{"Origin": "null", "Sec-Fetch-Site": "same-origin"}, http.StatusSeeOther},
		{"cross-site", map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"no fetch metadata", map[string]string{"Origin": "null"}, http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cl := &client{h: docsServer(t)}
			if w := cl.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, c.headers); w.Code != c.want {
				t.Errorf("login = %d, want %d", w.Code, c.want)
			}
		})
	}
	w := (&client{h: docsServer(t)}).do("GET", "/_dovela/login", nil, nil)
	if got := w.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Errorf("docs Referrer-Policy = %q, want same-origin", got)
	}
}

// TestDocsDeclaredResponses: an endpoint page lists the statuses and response
// headers declared with //dovela:response and //dovela:header.
func TestDocsDeclaredResponses(t *testing.T) {
	manifest := strings.Replace(testManifest, `"security": "none", "status": 200}`, `"security": "none", "status": 200, "responses": [`+
		`{"status": 200, "description": "The items.", "headers": [{"name": "ETag", "description": "Version of the list."}]},`+
		`{"status": 304, "description": "The client already has them.", "headers": [{"name": "ETag", "description": "Version of the list."}]}]}`, 1)
	srv, err := New(App{Manifest: []byte(manifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: docsKey}))
	if err != nil {
		t.Fatal(err)
	}
	for l, label := range map[string]string{"en": ">Headers<", "es": ">Cabeceras<"} {
		c := &client{h: srv.Handler()}
		c.do("GET", "/_dovela/login?lang="+l, nil, nil)
		c.login(t)
		body := c.do("GET", "/_dovela/endpoints/items.list", nil, nil).Body.String()
		for _, want := range []string{label, "<code>ETag</code>", "Version of the list.", ">304<", "The client already has them."} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the page lacks %q", l, want)
			}
		}
		if strings.Count(body, "<code>ETag</code>") != 2 {
			t.Errorf("%s: ETag should be listed under both responses", l)
		}
	}
}

// A route under a custom docs prefix would never run: New refuses it.
func TestDocsPrefixShadowsRoute(t *testing.T) {
	for _, prefix := range []string{"/items", "items/"} {
		_, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: testRoutes()},
			quiet(), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: docsKey, Prefix: prefix}))
		if err == nil || !strings.Contains(err.Error(), "docs prefix") {
			t.Errorf("prefix %q: error %v, want a docs prefix error", prefix, err)
		}
	}
	if _, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: testRoutes()},
		quiet(), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: docsKey, Prefix: "/item"})); err != nil {
		t.Errorf("prefix /item: %v", err)
	}
}

// TestDocsLogoutExpired: signing out after the session expired clears the
// stale cookie and leads to the sign-in page, instead of a JSON error.
func TestDocsLogoutExpired(t *testing.T) {
	c := &client{h: docsServer(t), cookies: map[string]*http.Cookie{}}
	c.cookies["stale"] = &http.Cookie{Name: "dovela_docs", Value: "expired-session"}
	w := c.do("POST", "/_dovela/logout", nil, sameSite)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_dovela/login" {
		t.Fatalf("%d %q %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	cleared := false
	for _, ck := range w.Result().Cookies() {
		cleared = cleared || (ck.Name == "dovela_docs" && ck.MaxAge < 0)
	}
	if !cleared {
		t.Error("the stale cookie was not cleared")
	}
}

// A form on another site reaches sign-out without the Strict cookie, so it
// looks like an expired session: its answer must not clear the live one.
func TestLogoutFromAnotherSite(t *testing.T) {
	h := newServer(t, withDocs(docsConfig{AccessKey: docsKey}))
	for site, clears := range map[string]bool{"cross-site": false, "same-site": false, "same-origin": true} {
		w := do(h, "POST", "/_dovela/logout", map[string]string{"Sec-Fetch-Site": site})
		if w.Code != http.StatusSeeOther || len(w.Header().Values("Set-Cookie")) > 0 != clears {
			t.Errorf("%s: %d, cookies %q", site, w.Code, w.Header().Values("Set-Cookie"))
		}
	}
}
