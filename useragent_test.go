package dovela

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// uaManifest has endpoints that answer with what they see as the User-Agent.
const uaManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Agents", "version": "1.0.0", "module": "example.com/agents"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "ua.get", "method": "GET", "path": "/ua", "summary": "Shows the User-Agent.", "security": "none", "status": 200, "simulable": true,
     "params": [{"name": "User-Agent", "in": "header", "field": "Agent", "schema": {"type": "string"}}]},
    {"id": "ua.post", "method": "POST", "path": "/ua", "summary": "Records the User-Agent.", "security": "none", "status": 200}
  ],
  "simulation": {"safe": true}
}`

// seenAgent is what the endpoints of uaManifest answer: the User-Agent that
// UserAgent reports, and the header as the handler reads it.
type seenAgent struct {
	UA     string `json:"ua"`
	Header string `json:"header"`
}

func uaRoutes() []Route {
	h := func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(seenAgent{UA: UserAgent(r.Context()), Header: r.Header.Get("User-Agent")})
	}
	return []Route{
		{ID: "ua.get", Method: "GET", Path: "/ua", Security: "none", Handle: h},
		{ID: "ua.post", Method: "POST", Path: "/ua", Security: "none", Handle: h},
	}
}

func uaServer(t *testing.T, opts ...Option) *Server {
	t.Helper()
	srv, err := New(App{Manifest: []byte(uaManifest), Routes: uaRoutes()}, append([]Option{quiet(), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func seenOf(t *testing.T, b []byte) seenAgent {
	t.Helper()
	var s seenAgent
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return s
}

func TestCleanUserAgent(t *testing.T) {
	for in, want := range map[string]string{
		"Mozilla/5.0 (X11; Linux x86_64)":    "Mozilla/5.0 (X11; Linux x86_64)",
		"  curl/8.5.0  ":                     "curl/8.5.0",
		"a\x00b\x1bc\x7fd\te":                "abcde",
		"a\xffb":                             "ab",
		"a\u202eb\u2066c":                    "abc",
		"a\u200bb\ufeffc\u2060d":             "abcd",
		"a\U000E0041\U000E0042b":             "ab",
		"a\u2028b\u2029c":                    "abc",
		"\u200b curl/8 \u200b":               "curl/8",
		"ñandú":                              "ñandú",
		strings.Repeat("x", 600):             strings.Repeat("x", 512),
		strings.Repeat("é", 300):             strings.Repeat("é", 256),
		strings.Repeat("x", 511) + "é":       strings.Repeat("x", 511),
		"":                                   "",
		"level=ERROR msg=\"forged\"\nnext=1": "level=ERROR msg=\"forged\"next=1",
	} {
		if got := cleanUserAgent(in); got != want {
			t.Errorf("cleanUserAgent(%q) = %q, want %q", in, got, want)
		}
	}
	chrome := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	if n := testing.AllocsPerRun(100, func() { _ = cleanUserAgent(chrome) }); n != 0 {
		t.Errorf("cleaning a browser User-Agent allocates %v times", n)
	}
}

func TestUserAgentOfRequest(t *testing.T) {
	h := uaServer(t).Handler()
	get := func(agents ...string) seenAgent {
		t.Helper()
		r := httptest.NewRequest("GET", "/ua", nil)
		for _, a := range agents {
			r.Header.Add("User-Agent", a)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return seenOf(t, w.Body.Bytes())
	}
	if s := get("app/1.0"); s.UA != "app/1.0" {
		t.Errorf("one header: %+v", s)
	}
	if s := get(); s.UA != "" {
		t.Errorf("no header: %+v", s)
	}
	if s := get("first/1", "second/2"); s.UA != "first/1" {
		t.Errorf("two headers: %+v", s)
	}
	if s := get("a\u202eb\x00c"); s.UA != "abc" || s.Header != "a\u202eb\x00c" {
		t.Errorf("a dirty header is cleaned for UserAgent only: %+v", s)
	}
	if UserAgent(context.Background()) != "" {
		t.Error("a context without a request has a User-Agent")
	}
}

func TestUserAgentOfInvoke(t *testing.T) {
	srv := uaServer(t)
	for agent, want := range map[string]string{"cli/1": "cli/1", "": ""} {
		c := Call{Operation: "ua.get", Transport: "test"}
		if agent != "" {
			c.Header = http.Header{"User-Agent": {agent}}
		}
		res, err := srv.Invoke(t.Context(), c)
		if err != nil || res.Status != 200 {
			t.Fatalf("%v %+v", err, res)
		}
		if s := seenOf(t, res.Body); s.UA != want {
			t.Errorf("User-Agent %q: the operation saw %q", agent, s.UA)
		}
	}
}

// The messages of a WebSocket have the User-Agent of the handshake.
func TestUserAgentOfSocketMessages(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv, u, _ := socketServer(t, receiving(func(ctx context.Context, _ item) error {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, UserAgent(ctx))
		return nil
	}))
	c := dial(t, srv, u, "/items/desk", "User-Agent", "ua-1")
	for _, id := range []string{"1", "2"} {
		c.in <- `{"id":"` + id + `","data":{"n":1}}`
		if a := answerOf(t, c.next(t)); a.Event != "dovela.ok" {
			t.Fatalf("%+v", a)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != "ua-1" || seen[1] != "ua-1" {
		t.Errorf("the messages saw %q", seen)
	}
}

// docsRun signs in to the docs of srv and posts body to the docs API path
// (send or simulate), with the reader's browser User-Agent "browser/1".
func docsRun(t *testing.T, h http.Handler, path, body string) map[string]any {
	t.Helper()
	c := &client{h: h}
	c.login(t)
	tok := c.csrf(t)
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Dovela-CSRF", tok)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("User-Agent", "browser/1")
	for _, ck := range c.cookies {
		r.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// bodyAgent returns what the endpoint answered in a docs result.
func bodyAgent(t *testing.T, res map[string]any) seenAgent {
	t.Helper()
	b, _ := json.Marshal(res["body"])
	return seenOf(t, b)
}

// A request sent from the docs has the reader's browser as its User-Agent,
// never the one the reader typed; the handler still reads the typed header.
func TestUserAgentOfDocsSend(t *testing.T) {
	h := uaServer(t, withDocs(docsConfig{AccessKey: docsKey})).Handler()
	res := docsRun(t, h, "/_dovela/api/send/ua.get", `{"headers":{"User-Agent":"forged/1"}}`)
	if s := bodyAgent(t, res); s.UA != "browser/1" || s.Header != "forged/1" {
		t.Errorf("send: %+v (%v)", s, res)
	}
}

func TestUserAgentOfSimulation(t *testing.T) {
	h := uaServer(t, withDocs(docsConfig{AccessKey: docsKey}), WithSimulator(&rollbackSim{})).Handler()
	res := docsRun(t, h, "/_dovela/api/simulate/ua.get", `{"headers":{"User-Agent":"forged/1"}}`)
	if s := bodyAgent(t, res); s.UA != "browser/1" || s.Header != "forged/1" {
		t.Errorf("simulation: %+v (%v)", s, res)
	}
}

// The reader's User-Agent belongs to the request sent from the docs alone: a
// Server.Invoke made with its context has the User-Agent of its Call.Header,
// as every Invoke does. (A simulation never runs another operation, so an
// Invoke from a simulated request is refused as simulation_mismatch.)
func TestUserAgentOfInvokeFromDocs(t *testing.T) {
	manifest := strings.Replace(uaManifest, `"endpoints": [`, `"endpoints": [
    {"id": "ua.nested", "method": "GET", "path": "/ua/nested", "summary": "Invokes ua.get.", "security": "none", "status": 200},`, 1)
	var srv *Server
	nested := func(w http.ResponseWriter, r *http.Request) error {
		res, err := srv.Invoke(r.Context(), Call{Operation: "ua.get", Header: http.Header{"User-Agent": {"cli/1"}}, Transport: "test"})
		if err != nil {
			return err
		}
		if res.Status != http.StatusOK {
			return fmt.Errorf("invoke: %d %s", res.Status, res.Body)
		}
		inner := seenOf(t, res.Body)
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(seenAgent{UA: UserAgent(r.Context()), Header: inner.UA})
	}
	routes := append(uaRoutes(), Route{ID: "ua.nested", Method: "GET", Path: "/ua/nested", Security: "none", Handle: nested})
	var err error
	srv, err = New(App{Manifest: []byte(manifest), Routes: routes}, quiet(), withRateLimit(0, 0), withDocs(docsConfig{AccessKey: docsKey}))
	if err != nil {
		t.Fatal(err)
	}
	res := docsRun(t, srv.Handler(), "/_dovela/api/send/ua.nested", `{"headers":{"User-Agent":"forged/1"}}`)
	// UA is what the sent request saw, Header what the Invoke saw.
	if s := bodyAgent(t, res); s.UA != "browser/1" || s.Header != "cli/1" {
		t.Errorf("send: %+v (%v)", s, res)
	}
}

// auditRecords returns the "audit" groups of the JSON records in logs.
func auditRecords(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(logs, "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["msg"] == "audit" {
			a, _ := m["audit"].(map[string]any)
			out = append(out, a)
		}
	}
	return out
}

// By default, audit records hold no User-Agent.
func TestAuditUserAgentOff(t *testing.T) {
	var logs strings.Builder
	rec := &auditRecorder{}
	h := uaServer(t, WithLogger(jsonLogger(&logs)), withAudit(), WithAuditSink(rec.sink)).Handler()
	do(h, "POST", "/ua", map[string]string{"User-Agent": "marker-ua/1"})
	got := rec.take()
	if len(got) != 1 || got[0].UserAgent != "" {
		t.Fatalf("events %+v", got)
	}
	if strings.Contains(logs.String(), "marker-ua") || strings.Contains(logs.String(), "user_agent") {
		t.Errorf("the User-Agent reached the logs:\n%s", logs.String())
	}
}

// With AUDIT_USER_AGENT, the records of requests, docs actions and WebSocket
// messages hold the User-Agent of their request, cleaned.
func TestAuditUserAgentOn(t *testing.T) {
	t.Setenv("AUDIT_LOG", "true")
	t.Setenv("AUDIT_USER_AGENT", "true")
	st, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if !st.Log.AuditUserAgent {
		t.Fatal("AUDIT_USER_AGENT was not read")
	}
	var logs strings.Builder
	rec := &auditRecorder{}
	opts := append(st.Options(), WithLogger(jsonLogger(&logs)), WithAuditSink(rec.sink), withRateLimit(0, 0), withDocs(docsConfig{AccessKey: docsKey}))
	srv, err := New(App{Manifest: []byte(uaManifest), Routes: uaRoutes()}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	do(h, "POST", "/ua", map[string]string{"User-Agent": "marker-ua/1\u202e\x00"})
	got := rec.take()
	if len(got) != 1 || got[0].UserAgent != "marker-ua/1" {
		t.Fatalf("request events %+v", got)
	}
	records := auditRecords(t, logs.String())
	if len(records) != 1 || records[0]["user_agent"] != "marker-ua/1" {
		t.Fatalf("records %v", records)
	}

	// A docs sign-in has the reader's browser.
	c := &client{h: h}
	w := c.do("POST", "/_dovela/login", url.Values{"key": {docsKey}}, map[string]string{"Origin": "http://example.com", "Sec-Fetch-Site": "same-origin", "User-Agent": "reader-browser/2"})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("login: %d", w.Code)
	}
	// The sign-in, and the request that carried it (a POST).
	got = rec.take()
	if len(got) != 2 {
		t.Fatalf("docs events %+v", got)
	}
	for _, e := range got {
		if e.Action != "docs.signin" && e.Action != "request" || e.UserAgent != "reader-browser/2" {
			t.Errorf("docs event %+v", e)
		}
	}
}

func TestAuditUserAgentOfSocketMessages(t *testing.T) {
	rec := &auditRecorder{}
	srv, u, _ := socketServer(t, receiving(func(context.Context, item) error { return nil }), WithAuditSink(rec.sink),
		func(s *settings) { s.auditUserAgent = true })
	c := dial(t, srv, u, "/items/secret", "Authorization", "Bearer good", "User-Agent", "socket-ua/3")
	c.in <- `{"id":"1","data":{"n":1}}`
	if a := answerOf(t, c.next(t)); a.Event != "dovela.ok" {
		t.Fatalf("%+v", a)
	}
	got := rec.take()
	if len(got) != 1 || got[0].Transport != "websocket" || got[0].UserAgent != "socket-ua/3" {
		t.Fatalf("events %+v", got)
	}
}

// AUDIT_USER_AGENT without an audit log does nothing, and says so.
func TestAuditUserAgentWithoutAudit(t *testing.T) {
	var logs strings.Builder
	st := DefaultSettings()
	st.Log.AuditUserAgent = true
	off := false
	st.Docs.Enabled = &off
	if _, err := New(App{Manifest: []byte(uaManifest), Routes: uaRoutes()}, append(st.Options(), WithLogger(jsonLogger(&logs)))...); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "AUDIT_USER_AGENT is set, but the audit log is off") {
		t.Errorf("no warning in:\n%s", logs.String())
	}
}
