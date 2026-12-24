package dovela

import (
	"net/http"
	"strings"
	"testing"
)

// docsFor returns a docs client of a server with manifest, signed in and
// reading in lang.
func docsFor(t *testing.T, manifest string, routes []Route, lang string) *client {
	t.Helper()
	srv, err := New(App{Manifest: []byte(manifest), Routes: routes}, quiet(), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: docsKey}))
	if err != nil {
		t.Fatal(err)
	}
	c := &client{h: srv.Handler()}
	c.do("GET", "/_dovela/login?lang="+lang, nil, nil)
	c.login(t)
	return c
}

// The docs list cookie parameters in a table of their own, and the console,
// which never sends cookies, has no field for them and says so. "Copy as
// cURL" reads them from the environment.
func TestDocsCookies(t *testing.T) {
	_, s := newSessions(t)
	routes := []Route{
		{ID: "session.renew", Method: "POST", Path: "/renew", Security: "none", Handle: s.handle},
		{ID: "session.logout", Method: "POST", Path: "/logout", Security: "none", Handle: s.handle},
	}
	c := docsFor(t, cookieManifest, routes, "en")
	w := c.do("GET", "/_dovela/endpoints/session.renew", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{">Cookies<", "The console does not send cookies.", `data-in="header"`, "COOKIE_SID"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, bad := range []string{`data-in="cookie"`, "Ignores Idempotency-Key"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page has %q", bad)
		}
	}
	if body := c.do("GET", "/_dovela/endpoints/session.logout", nil, nil).Body.String(); !strings.Contains(body, "Ignores Idempotency-Key") {
		t.Error("the logout page lacks the chip")
	}
	// Only POST and PATCH show the chip.
	get := strings.Replace(cookieManifest, `"method": "POST", "path": "/logout"`, `"method": "GET", "path": "/logout"`, 1)
	routes[1].Method = "GET"
	c = docsFor(t, get, routes, "en")
	if body := c.do("GET", "/_dovela/endpoints/session.logout", nil, nil).Body.String(); strings.Contains(body, "Ignores Idempotency-Key") {
		t.Error("a GET shows the chip")
	}
	// In Spanish too.
	routes[1].Method = "POST"
	c = docsFor(t, cookieManifest, routes, "es")
	if body := c.do("GET", "/_dovela/endpoints/session.renew", nil, nil).Body.String(); !strings.Contains(body, "La consola no envía cookies") {
		t.Error("the Spanish page lacks the hint")
	}
}

// An endpoint that reads the whole Cookie header (header:"Cookie", in any
// letter case) is shown in the console like one that reads a cookie: no
// field for the header, whose value Send would drop and "Copy as cURL"
// would copy, the hint instead, and $COOKIE in the cURL command.
func TestDocsCookieHeader(t *testing.T) {
	c := docsFor(t, cookieHeaderManifest, cookieHeaderRoutes(&sessions{}), "en")
	for _, id := range []string{"raw.upper", "raw.lower", "raw.mixed", "raw.both"} {
		body := c.do("GET", "/_dovela/endpoints/"+id, nil, nil).Body.String()
		for _, want := range []string{"The console does not send cookies.", `"cookieHeader":true`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q", id, want)
			}
		}
		for _, bad := range []string{`data-name="Cookie"`, `data-name="cookie"`, `data-name=" cOOKIE "`, `data-in="cookie"`} {
			if strings.Contains(body, bad) {
				t.Errorf("%s has %q", id, bad)
			}
		}
	}
	// curl ignores -b next to a Cookie header, so on raw.both the command
	// reads sid from $COOKIE too and has no -b; raw.sid keeps its -b.
	if body := c.do("GET", "/_dovela/endpoints/raw.both", nil, nil).Body.String(); !strings.Contains(body, `"cookies":null`) || strings.Contains(body, "COOKIE_SID") {
		t.Error("raw.both: the cURL command has -b next to the Cookie header")
	}
	if body := c.do("GET", "/_dovela/endpoints/raw.sid", nil, nil).Body.String(); !strings.Contains(body, "$COOKIE_SID") || !strings.Contains(body, `"cookieHeader":false`) {
		t.Error("raw.sid: the cURL command lost -b for sid")
	}
	// Other headers keep their field, and a header named Cookies is one.
	body := c.do("GET", "/_dovela/endpoints/raw.plain", nil, nil).Body.String()
	for _, want := range []string{`data-name="X-Requested-With"`, `data-name="Cookies"`, `"cookieHeader":false`} {
		if !strings.Contains(body, want) {
			t.Errorf("raw.plain lacks %q", want)
		}
	}
	if strings.Contains(body, "The console does not send cookies.") {
		t.Error("raw.plain shows the cookie hint")
	}
}
