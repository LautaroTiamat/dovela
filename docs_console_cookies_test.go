package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

// cookieClient signs in with the access key a browser that also holds
// cookies of the application itself, some named like the cookies that the
// endpoints of consoleManifest read.
func cookieClient(t *testing.T, h http.Handler) *client {
	t.Helper()
	c := &client{h: h}
	c.login(t)
	for name, value := range map[string]string{"sid": "browser-session-zz", "theme": "browser-theme-zz", "app_session": "browser-app-zz"} {
		c.cookies[name] = &http.Cookie{Name: name, Value: value}
	}
	return c
}

// TestConsoleCookies: the console sends the cookies typed in its fields in
// the Cookie header of the request it runs, for a simulation and for a real
// request, and nothing else: not the cookies of the browser, not the session
// of the docs, not a Cookie header typed among the headers.
func TestConsoleCookies(t *testing.T) {
	srv, app := consoleServer(t, withDocs(docsConfig{AccessKey: docsKey}))
	c := cookieClient(t, srv.Handler())
	session := c.cookies["dovela_docs"].Value
	for _, kind := range []string{"simulate", "send"} {
		for _, tc := range []struct {
			name, id, body string
			want           []string
		}{
			{"two fields", "session.renew", `{"cookies":{"theme":"dark","sid":"abc123"}}`, []string{"sid=abc123; theme=dark"}},
			{"one field", "session.renew", `{"cookies":{"sid":"abc123"}}`, []string{"sid=abc123"}},
			{"an empty field is not sent", "session.renew", `{"cookies":{"sid":"","theme":"dark"}}`, []string{"theme=dark"}},
			{"only empty fields", "session.renew", `{"cookies":{"sid":"","theme":""}}`, nil},
			{"no fields", "session.renew", `{}`, nil},
			{"no fields, null", "session.renew", `{"cookies":null}`, nil},
			{"a typed Cookie header is dropped", "session.renew", `{"headers":{"Cookie":"sid=typed; admin=1","cookie":"x=1"},"cookies":{"sid":"field"}}`, []string{"sid=field"}},
			{"a typed Cookie header alone", "session.renew", `{"headers":{"Cookie":"sid=typed"}}`, nil},
			{"next to the whole header", "session.both", `{"cookies":{"sid":"abc123"}}`, []string{"sid=abc123"}},
			{"the whole header has no field", "session.raw", `{"headers":{"Cookie":"sid=typed"}}`, nil},
			{"every character a value may hold", "session.renew", `{"cookies":{"sid":"!#$%&'()*+-./09:<=>?@AZ[]^_` + "`" + `az{|}~"}}`, []string{"sid=!#$%&'()*+-./09:<=>?@AZ[]^_`az{|}~"}},
			{"4096 bytes", "session.renew", `{"cookies":{"sid":"` + strings.Repeat("v", 4096) + `"}}`, []string{"sid=" + strings.Repeat("v", 4096)}},
			{"the cookie next to those of the docs", "session.docs", `{"cookies":{"sid":"abc123"}}`, []string{"sid=abc123"}},
		} {
			a := consoleRun(t, c, kind, tc.id, tc.body)
			seen := app.runs()
			if a.Code != 200 || a.Status != 200 || len(seen) != 1 {
				t.Errorf("%s, %s: %d %.300s (%d runs)", kind, tc.name, a.Code, a.Raw, len(seen))
				continue
			}
			if !slices.Equal(seen[0].Cookie, tc.want) || seen[0].Simulating != (kind == "simulate") {
				t.Errorf("%s, %s: the handler saw the Cookie header %.200q, want %.200q", kind, tc.name, seen[0].Cookie, tc.want)
			}
			if got := strings.Join(seen[0].Cookie, "\n"); strings.Contains(got, "browser-") || strings.Contains(got, session) || strings.Contains(got, "dovela_docs") {
				t.Errorf("%s, %s: a cookie of the browser reached the endpoint: %q", kind, tc.name, got)
			}
			if a.Out.Get("Set-Cookie") != "" {
				t.Errorf("%s, %s: the docs set a cookie: %q", kind, tc.name, a.Out.Values("Set-Cookie"))
			}
		}
	}
}

// TestConsoleCookiesRefused: a cookie that the endpoint does not declare, a
// value that a cookie cannot hold or that would add a second cookie or a
// header, and cookies over the limits are refused with 400. Nothing runs
// and the answer does not repeat the value.
func TestConsoleCookiesRefused(t *testing.T) {
	srv, app := consoleServer(t, withDocs(docsConfig{AccessKey: docsKey}))
	c := cookieClient(t, srv.Handler())
	q := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	many := map[string]string{}
	for i := range 33 {
		many[fmt.Sprintf("c%d", i)] = "v"
	}
	const name, value, size = "only the cookies that this endpoint declares", "A cookie value cannot hold", "too long"
	for _, tc := range []struct{ title, id, cookies, detail string }{
		{"an undeclared cookie", "session.renew", `{"admin":"marker-zz"}`, name},
		{"an undeclared cookie next to a declared one", "session.renew", `{"sid":"ok","admin":"marker-zz"}`, name},
		{"an undeclared cookie with an empty value", "session.renew", `{"admin":""}`, name},
		{"another letter case", "session.renew", `{"SID":"marker-zz"}`, name},
		{"a header parameter", "session.renew", `{"X-Requested-With":"marker-zz"}`, name},
		{"the Cookie header", "session.both", `{"Cookie":"marker-zz"}`, name},
		{"an endpoint without cookies", "notes.list", `{"sid":"marker-zz"}`, name},
		{"the whole header only", "session.raw", `{"sid":"marker-zz"}`, name},
		{"a name with a second cookie", "session.renew", `{"sid=x; admin":"marker-zz"}`, name},
		{"the session cookie of the docs", "session.docs", `{"dovela_docs":"marker-zz"}`, name},
		{"the session cookie of the docs over HTTPS", "session.docs", `{"__Host-dovela_docs":"marker-zz"}`, name},
		{"the session cookie of the docs, empty", "session.docs", `{"dovela_docs":""}`, name},
		{"the session cookie of the docs, undeclared", "session.renew", `{"dovela_docs":"marker-zz"}`, name},
		{"a second cookie in the value", "session.renew", `{"sid":"marker-zz; admin=1"}`, value},
		{"a semicolon", "session.renew", `{"sid":"marker-zz;"}`, value},
		{"a space", "session.renew", `{"sid":"marker-zz x"}`, value},
		{"a comma", "session.renew", `{"sid":"marker-zz,x"}`, value},
		{"a quote", "session.renew", `{"sid":"\"marker-zz\""}`, value},
		{"a backslash", "session.renew", `{"sid":"marker-zz\\"}`, value},
		{"a header after a line break", "session.renew", `{"sid":"marker-zz\r\nX-Injected: 1"}`, value},
		{"a line feed", "session.renew", `{"sid":"marker-zz\nSet-Cookie: a=b"}`, value},
		{"a NUL", "session.renew", `{"sid":"marker-zz\u0000"}`, value},
		{"not ASCII", "session.renew", `{"sid":"marker-zz-ñ"}`, value},
		{"4097 bytes", "session.renew", `{"sid":` + q("marker-zz"+strings.Repeat("v", 4097-9)) + `}`, size},
		{"over 8 KiB together", "session.renew", `{"sid":` + q("marker-zz"+strings.Repeat("v", 4096-9)) + `,"theme":` + q(strings.Repeat("w", 4096)) + `}`, size},
		{"33 cookies", "session.renew", q(many), size},
		{"a value that is not text", "session.renew", `{"sid":1}`, ""},
		{"a list", "session.renew", `["sid=marker-zz"]`, ""},
		{"text", "session.renew", `"sid=marker-zz"`, ""},
	} {
		for _, kind := range []string{"simulate", "send"} {
			a := consoleRun(t, c, kind, tc.id, `{"cookies":`+tc.cookies+`}`)
			if a.Code != http.StatusBadRequest || a.Err != "invalid_request" || !strings.Contains(a.Detail, tc.detail) || len(app.runs()) != 0 {
				t.Errorf("%s, %s: %d %.300s", kind, tc.title, a.Code, a.Raw)
			}
			if strings.Contains(a.Raw, "marker") {
				t.Errorf("%s, %s: the answer repeats what was refused: %.300s", kind, tc.title, a.Raw)
			}
		}
	}
}

// TestConsoleCookiesReserved: a cookie parameter named like a session
// cookie of the docs has no field, and the page says so. The other cookies
// of the endpoint keep theirs.
func TestConsoleCookiesReserved(t *testing.T) {
	srv, _ := consoleServer(t, withDocs(docsConfig{AccessKey: docsKey}))
	c := cookieClient(t, srv.Handler())
	page := c.do("GET", "/_dovela/endpoints/session.docs", nil, nil).Body.String()
	if n := strings.Count(page, `data-in="cookie"`); n != 1 || !strings.Contains(page, `id="p-cookie-sid"`) {
		t.Errorf("%d cookie fields, want the one of sid", n)
	}
	for _, bad := range []string{`data-name="dovela_docs"`, `data-name="__Host-dovela_docs"`, `id="p-cookie-dovela_docs"`, `id="p-cookie-__Host-dovela_docs"`} {
		if strings.Contains(page, bad) {
			t.Errorf("the page has %q", bad)
		}
	}
	if !strings.Contains(page, "has the name of the session cookie of the docs") {
		t.Error("the page does not say why a cookie has no field")
	}
	if other := c.do("GET", "/_dovela/endpoints/session.renew", nil, nil).Body.String(); strings.Contains(other, "session cookie of the docs") {
		t.Error("another page talks about the session cookie of the docs")
	}
	// The value of the session of the reader is on no page.
	if strings.Contains(page, c.cookies["dovela_docs"].Value) {
		t.Error("the page holds the session of the reader")
	}
}

// TestConsoleCookiesHidden: the value of a cookie field is a credential.
// The result does not show it back when the response sets it again, the
// docs set no cookie, and it reaches no log and no audit record.
func TestConsoleCookiesHidden(t *testing.T) {
	const secret = "s3cr3t-cookie-value-zz"
	var logs bytes.Buffer
	var mu sync.Mutex
	var events []AuditEvent
	sink := func(_ context.Context, e AuditEvent) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	}
	srv, app := consoleServer(t, withDocs(docsConfig{AccessKey: docsKey}), withAudit(), WithAuditSink(sink),
		WithLogger(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	app.setCookie = "sid=" + secret + "; Path=/; HttpOnly"
	c := cookieClient(t, srv.Handler())
	for _, kind := range []string{"simulate", "send"} {
		a := consoleRun(t, c, kind, "session.renew", `{"cookies":{"sid":"`+secret+`","theme":"dark"}}`)
		seen := app.runs()
		if a.Code != 200 || len(seen) != 1 || !slices.Equal(seen[0].Cookie, []string{"sid=" + secret + "; theme=dark"}) {
			t.Fatalf("%s: %d %s", kind, a.Code, a.Raw)
		}
		if got := a.Header["Set-Cookie"]; got != "sid=••••••; Path=/; HttpOnly" {
			t.Errorf("%s: the result shows Set-Cookie as %q", kind, got)
		}
		if a.Out.Get("Set-Cookie") != "" {
			t.Errorf("%s: the docs set a cookie in the browser: %q", kind, a.Out.Values("Set-Cookie"))
		}
		// Refused values do not reach the log either.
		consoleRun(t, c, kind, "session.renew", `{"cookies":{"sid":"`+secret+` x"}}`)
		consoleRun(t, c, kind, "session.renew", `{"cookies":{"admin":"`+secret+`"}}`)
	}
	if strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), "browser-") {
		t.Errorf("a cookie value reached the log:\n%s", logs.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) == 0 {
		t.Fatal("no audit events")
	}
	for _, e := range events {
		if s := fmt.Sprintf("%+v", e); strings.Contains(s, secret) || strings.Contains(s, "browser-") {
			t.Errorf("a cookie value reached the audit log: %s", s)
		}
	}
}

// TestConsoleCookiesWithRoles: the cookie fields are part of Send and
// Simulate, so their roles guard them: a reader who may not send or simulate
// sends no cookie.
func TestConsoleCookiesWithRoles(t *testing.T) {
	f := &fakeSignIn{}
	srv, app := consoleServer(t, withDocs(docsConfig{SignIn: f, ReadRoles: anyReader, SendRoles: []string{"docs-send"}, SimulateRoles: []string{"docs-sim"}}))
	viewer := readerOf(t, srv.Handler(), f, "viewer-1")
	for _, kind := range []string{"simulate", "send"} {
		if a := consoleRun(t, viewer, kind, "session.renew", `{"cookies":{"sid":"abc"}}`); a.Code != http.StatusForbidden || len(app.runs()) != 0 {
			t.Errorf("%s without the role: %d %s", kind, a.Code, a.Raw)
		}
	}
}
