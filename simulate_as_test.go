package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/sim"
)

// runAnswer is what the docs API answered to a simulation or a traced send:
// a refusal of the docs (Err) or the result of the run.
type runAnswer struct {
	Code   int    // the status of the answer of the docs
	Err    string // the code of a refusal of the docs
	Detail string
	Status int // the status of the response of the endpoint
	Header map[string]string
	Seen   consoleSeen
	Warn   []string
	Rolled bool
	Raw    string
	Out    http.Header // the headers of the answer of the docs
}

func runAnswerOf(w *httptest.ResponseRecorder) runAnswer {
	var m struct {
		Code     string            `json:"code"`
		Detail   string            `json:"detail"`
		Status   int               `json:"status"`
		Headers  map[string]string `json:"headers"`
		Body     json.RawMessage   `json:"body"`
		Warnings []string          `json:"warnings"`
		Rolled   bool              `json:"rolled_back"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	a := runAnswer{Code: w.Code, Err: m.Code, Detail: m.Detail, Status: m.Status, Header: m.Headers, Warn: m.Warnings, Rolled: m.Rolled, Raw: w.Body.String(), Out: w.Header()}
	_ = json.Unmarshal(m.Body, &a.Seen)
	return a
}

// consoleRun posts a simulation ("simulate") or a traced send ("send") of an
// endpoint with the session and the CSRF token of c.
func consoleRun(t *testing.T, c *client, kind, id, body string) runAnswer {
	t.Helper()
	return runAnswerOf(docsPost(t, c, "/_dovela/api/"+kind+"/"+id, body))
}

// asServer builds a server of consoleManifest whose docs have the access
// key and single sign-on, with the roles that may simulate and those that
// may choose the caller of a simulation.
func asServer(t *testing.T, simulate, as []string, opts ...Option) (http.Handler, *consoleApp, *fakeSignIn) {
	t.Helper()
	f := &fakeSignIn{}
	srv, app := consoleServer(t, append([]Option{withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: anyReader, SimulateRoles: simulate, SimulateAsRoles: as})}, opts...)...)
	return srv.Handler(), app, f
}

// readerOf signs a reader of single sign-on in.
func readerOf(t *testing.T, h http.Handler, f *fakeSignIn, subject string, roles ...string) *client {
	t.Helper()
	f.as(DocsReader{Subject: subject, Roles: roles})
	c := &client{h: h}
	c.sso(t, "/")
	return c
}

const asBody = `{"path":{"id":"7"},"as":{"subject":"user-42","scopes":["notes:read","notes:admin"],"claims":{"tenant":"acme","level":3}}}`

// TestSimulateAs: a reader of single sign-on who holds one of
// DOCS_SIMULATE_AS_ROLES chooses the subject, the scopes and the claims of
// the caller of a simulation. The scheme stays "simulation".
func TestSimulateAs(t *testing.T) {
	h, app, f := asServer(t, []string{"docs-sim"}, []string{"docs-as", "admin"})
	c := readerOf(t, h, f, "reader-1", "docs-sim", "docs-as")
	a := consoleRun(t, c, "simulate", "notes.get", asBody)
	seen := app.runs()
	if a.Code != 200 || a.Status != 200 || !a.Rolled || len(seen) != 1 {
		t.Fatalf("simulation: %d %s, %d runs", a.Code, a.Raw, len(seen))
	}
	s := seen[0]
	if !s.Principal || s.Scheme != "simulation" || s.Subject != "user-42" || !slices.Equal(s.Scopes, []string{"notes:read", "notes:admin"}) ||
		s.Claims["tenant"] != "acme" || s.Claims["level"] != float64(3) || len(s.Claims) != 2 || !s.Simulating {
		t.Errorf("the handler saw %+v", s)
	}
	if slices.Contains(a.Warn, sim.WarnAsIgnored) {
		t.Errorf("warnings %q", a.Warn)
	}
	page := c.do("GET", "/_dovela/endpoints/notes.get", nil, nil).Body.String()
	for _, want := range []string{`id="as-subject"`, `id="as-scopes"`, `id="as-claims"`, `<label for="as-subject">`, `"as":{`, `"send":"Nothing was sent.`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page of a reader who may lacks %q", want)
		}
	}
	checkNoInlineCode(t, "notes.get", page)
	// No limit that the browser would apply by cutting what is pasted.
	if m := regexp.MustCompile(`<input id="as-subject"[^>]*>`).FindString(page); m == "" || strings.Contains(m, "maxlength") {
		t.Errorf("the subject field: %q", m)
	}

	// A plain simulation of the same reader is the one of always.
	a = consoleRun(t, c, "simulate", "notes.get", `{"path":{"id":"7"}}`)
	if s := app.runs(); a.Code != 200 || len(s) != 1 || s[0].Scheme != "simulation" || s[0].Subject != "simulation" || !slices.Equal(s[0].Scopes, []string{"notes:read"}) || s[0].Claims != nil {
		t.Errorf("plain simulation: %d, the handler saw %+v", a.Code, s)
	}

	// May simulate, may not choose the caller: 403, and nothing runs.
	for name, roles := range map[string][]string{
		"the simulate role only":       {"docs-sim"},
		"a role named like the any":    {"docs-sim", "*"},
		"an empty role":                {"docs-sim", ""},
		"another letter case":          {"docs-sim", "Docs-As"},
		"the role with spaces":         {"docs-sim", " docs-as "},
		"both roles joined in a claim": {"docs-sim", "docs-as,admin"},
	} {
		viewer := readerOf(t, h, f, "viewer-1", roles...)
		a := consoleRun(t, viewer, "simulate", "notes.get", asBody)
		if a.Code != http.StatusForbidden || a.Err != "forbidden" || !strings.Contains(a.Detail, "cannot choose the caller") || len(app.runs()) != 0 {
			t.Errorf("%s: %d %s", name, a.Code, a.Raw)
		}
		if page := viewer.do("GET", "/_dovela/endpoints/notes.get", nil, nil).Body.String(); strings.Contains(page, `id="as-`) || strings.Contains(page, `"as":`) {
			t.Errorf("%s: the page has the fields", name)
		}
		// The plain simulation still runs.
		if a := consoleRun(t, viewer, "simulate", "notes.get", `{"path":{"id":"7"}}`); a.Code != 200 || len(app.runs()) != 1 {
			t.Errorf("%s: plain simulation %d", name, a.Code)
		}
	}
	// The role to choose the caller does not give the right to simulate.
	asOnly := readerOf(t, h, f, "as-only", "docs-as")
	if a := consoleRun(t, asOnly, "simulate", "notes.get", asBody); a.Code != http.StatusForbidden || len(app.runs()) != 0 {
		t.Errorf("without the simulate role: %d %s", a.Code, a.Raw)
	}
	if page := asOnly.do("GET", "/_dovela/endpoints/notes.get", nil, nil).Body.String(); strings.Contains(page, `id="as-`) {
		t.Error("a reader who may not simulate has the fields")
	}
	// The second listed role works too.
	admin := readerOf(t, h, f, "admin-1", "docs-sim", "admin")
	if a := consoleRun(t, admin, "simulate", "notes.get", asBody); a.Code != 200 || len(app.runs()) != 1 {
		t.Errorf("the second role: %d %s", a.Code, a.Raw)
	}
}

// TestSimulateAsOffByDefault: without DOCS_SIMULATE_AS_ROLES nobody chooses
// the caller, whatever roles the reader holds, and no page has the fields.
func TestSimulateAsOffByDefault(t *testing.T) {
	for name, as := range map[string][]string{"unset": nil, "empty": {}} {
		h, app, f := asServer(t, nil, as)
		for _, c := range []*client{readerOf(t, h, f, "reader-1", "admin", "*", "docs-as", ""), readerOf(t, h, f, "reader-2")} {
			a := consoleRun(t, c, "simulate", "notes.get", asBody)
			if a.Code != http.StatusForbidden || a.Err != "forbidden" || len(app.runs()) != 0 {
				t.Errorf("%s: %d %s", name, a.Code, a.Raw)
			}
			if page := c.do("GET", "/_dovela/endpoints/notes.get", nil, nil).Body.String(); strings.Contains(page, `id="as-`) || strings.Contains(page, `"as":`) {
				t.Errorf("%s: the page has the fields", name)
			}
			if a := consoleRun(t, c, "simulate", "notes.get", `{"path":{"id":"7"}}`); a.Code != 200 || len(app.runs()) != 1 {
				t.Errorf("%s: plain simulation %d", name, a.Code)
			}
		}
	}
}

// TestSimulateAsNeverWithTheAccessKey: a session opened with the shared
// access key never chooses the caller, with the setting unset, with a role
// and with "*": its record could not say who chose. A reader of single
// sign-on does with "*".
func TestSimulateAsNeverWithTheAccessKey(t *testing.T) {
	for name, as := range map[string][]string{"unset": nil, "a role": {"docs-as"}, "any reader": {"*"}, "an empty role": {""}} {
		h, app, f := asServer(t, nil, as)
		key := &client{h: h}
		key.login(t)
		a := consoleRun(t, key, "simulate", "notes.get", asBody)
		if a.Code != http.StatusForbidden || a.Err != "forbidden" || len(app.runs()) != 0 {
			t.Errorf("%s: a key session chose the caller: %d %s", name, a.Code, a.Raw)
		}
		if page := key.do("GET", "/_dovela/endpoints/notes.get", nil, nil).Body.String(); strings.Contains(page, `id="as-`) || strings.Contains(page, `"as":`) {
			t.Errorf("%s: the page of a key session has the fields", name)
		}
		if a := consoleRun(t, key, "simulate", "notes.get", `{"path":{"id":"7"}}`); a.Code != 200 || len(app.runs()) != 1 {
			t.Errorf("%s: plain simulation of a key session: %d", name, a.Code)
		}
		// A reader without roles: only with "*".
		reader := readerOf(t, h, f, "reader-1")
		a = consoleRun(t, reader, "simulate", "notes.get", asBody)
		seen := app.runs()
		if name == "any reader" {
			if a.Code != 200 || len(seen) != 1 || seen[0].Subject != "user-42" || seen[0].Scheme != "simulation" {
				t.Errorf("%s: a single sign-on reader: %d %s", name, a.Code, a.Raw)
			}
		} else if a.Code != http.StatusForbidden || len(seen) != 0 {
			t.Errorf("%s: a single sign-on reader without roles: %d %s", name, a.Code, a.Raw)
		}
	}
	// Without single sign-on at all, the setting does nothing.
	srv, app := consoleServer(t, withDocs(docsConfig{AccessKey: docsKey, SimulateAsRoles: []string{"*"}}))
	key := &client{h: srv.Handler()}
	key.login(t)
	if a := consoleRun(t, key, "simulate", "notes.get", asBody); a.Code != http.StatusForbidden || len(app.runs()) != 0 {
		t.Errorf("without single sign-on: %d %s", a.Code, a.Raw)
	}
}

// TestSimulateAsNotOnSend: a real request never runs as a chosen caller.
func TestSimulateAsNotOnSend(t *testing.T) {
	h, app, f := asServer(t, nil, []string{"*"})
	c := readerOf(t, h, f, "reader-1")
	for _, body := range []string{
		asBody,
		`{"path":{"id":"7"},"headers":{"X-API-Key":"` + testKey + `"},"as":{"subject":"user-42"}}`,
		`{"path":{"id":"7"},"as":{}}`,
		`{"path":{"id":"7"},"as":{"subject":""}}`,
	} {
		a := consoleRun(t, c, "send", "notes.get", body)
		if a.Code != http.StatusBadRequest || a.Err != "invalid_request" || !strings.Contains(a.Detail, "only Simulate can") || len(app.runs()) != 0 {
			t.Errorf("send with a caller: %d %s", a.Code, a.Raw)
		}
	}
	// Without it the send is the one of always: the caller of its key.
	a := consoleRun(t, c, "send", "notes.get", `{"path":{"id":"7"},"headers":{"X-API-Key":"`+testKey+`"}}`)
	if s := app.runs(); a.Code != 200 || len(s) != 1 || s[0].Scheme != "apikey" || s[0].Simulating {
		t.Errorf("plain send: %d, the handler saw %+v", a.Code, s)
	}
}

// TestSimulateAsBounds: what the reader chooses is bounded, and a refusal
// runs nothing, repeats nothing of what was refused, and records no subject.
func TestSimulateAsBounds(t *testing.T) {
	var logs bytes.Buffer
	h, app, f := asServer(t, nil, []string{"docs-as"}, WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	c := readerOf(t, h, f, "reader-1", "docs-as")
	q := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	scopes := make([]string, 51)
	for i := range scopes {
		scopes[i] = fmt.Sprintf("scope:%d", i)
	}
	cases := []struct{ name, as, detail string }{
		{"no subject", `{}`, "1 to 512 bytes"},
		{"an empty subject", `{"subject":""}`, "1 to 512 bytes"},
		{"scopes without a subject", `{"scopes":["a"]}`, "1 to 512 bytes"},
		{"513 bytes", `{"subject":` + q(strings.Repeat("s", 513)) + `}`, "1 to 512 bytes"},
		{"a line break", `{"subject":"marker-zz\nlevel=ERROR msg=forged"}`, "1 to 512 bytes"},
		{"a NUL", `{"subject":"marker-zz\u0000"}`, "1 to 512 bytes"},
		{"an escape", `{"subject":"marker-zz\u001b[31m"}`, "1 to 512 bytes"},
		{"a right-to-left override", `{"subject":"marker-zz\u202e"}`, "1 to 512 bytes"},
		{"a zero-width space", `{"subject":"marker\u200b-zz"}`, "1 to 512 bytes"},
		{"a space before", `{"subject":" marker-zz"}`, "1 to 512 bytes"},
		{"a space after", `{"subject":"marker-zz "}`, "1 to 512 bytes"},
		{"51 scopes", `{"subject":"marker-zz","scopes":` + q(scopes) + `}`, "at most 50"},
		{"a scope with a space", `{"subject":"marker-zz","scopes":["a b"]}`, "at most 50"},
		{"an empty scope", `{"subject":"marker-zz","scopes":[""]}`, "at most 50"},
		{"a scope with a quote", `{"subject":"marker-zz","scopes":["a\"b"]}`, "at most 50"},
		{"a scope that is not ASCII", `{"subject":"marker-zz","scopes":["ñ"]}`, "at most 50"},
		{"claims of 17 KiB", `{"subject":"marker-zz","claims":{"k":` + q(strings.Repeat("c", 17<<10)) + `}}`, "16 KiB"},
		{"claims that are a list", `{"subject":"marker-zz","claims":[1]}`, ""},
		{"claims that are text", `{"subject":"marker-zz","claims":"x"}`, ""},
		{"a subject that is a number", `{"subject":42}`, ""},
		{"an unknown field", `{"subject":"marker-zz","scheme":"bearer"}`, ""},
		{"roles", `{"subject":"marker-zz","roles":["admin"]}`, ""},
	}
	for _, tc := range cases {
		a := consoleRun(t, c, "simulate", "notes.get", `{"path":{"id":"7"},"as":`+tc.as+`}`)
		if a.Code != http.StatusBadRequest || a.Err != "invalid_request" || !strings.Contains(a.Detail, tc.detail) || len(app.runs()) != 0 {
			t.Errorf("%s: %d %s", tc.name, a.Code, a.Raw)
		}
		if strings.Contains(a.Raw, "marker") || strings.Contains(a.Raw, "scope:1") {
			t.Errorf("%s: the answer repeats what was refused: %s", tc.name, a.Raw)
		}
	}
	if strings.Contains(logs.String(), "marker") || strings.Contains(logs.String(), "simulated_as") || strings.Contains(logs.String(), "forged") {
		t.Errorf("a refused subject reached the log:\n%s", logs.String())
	}
	// The limits themselves are accepted.
	ok := `{"subject":` + q(strings.Repeat("s", 512)) + `,"scopes":` + q(scopes[:50]) + `,"claims":{"k":` + q(strings.Repeat("c", (16<<10)-len(`{"k":""}`))) + `}}`
	if a := consoleRun(t, c, "simulate", "notes.get", `{"path":{"id":"7"},"as":`+ok+`}`); a.Code != 200 || len(app.runs()) != 1 {
		t.Errorf("the limits: %d %.200s", a.Code, a.Raw)
	}
	// A reader who may not choose the caller is told so, not what is wrong
	// with the caller.
	viewer := readerOf(t, h, f, "viewer-1")
	if a := consoleRun(t, viewer, "simulate", "notes.get", `{"path":{"id":"7"},"as":{"subject":"a\nb"}}`); a.Code != http.StatusForbidden || len(app.runs()) != 0 {
		t.Errorf("an invalid caller of a reader without the role: %d %s", a.Code, a.Raw)
	}
}

// TestSimulateAsWithoutCaller: an endpoint without authentication has no
// caller. The choice is checked, ignored and said, and the page has no
// fields.
func TestSimulateAsWithoutCaller(t *testing.T) {
	var logs bytes.Buffer
	h, app, f := asServer(t, nil, []string{"docs-as"}, WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	c := readerOf(t, h, f, "reader-1", "docs-as")
	a := consoleRun(t, c, "simulate", "notes.list", `{"as":{"subject":"user-42","scopes":["x"]}}`)
	seen := app.runs()
	if a.Code != 200 || len(seen) != 1 || seen[0].Principal || seen[0].Subject != "" || !slices.Contains(a.Warn, sim.WarnAsIgnored) {
		t.Errorf("%d %s, the handler saw %+v", a.Code, a.Raw, seen)
	}
	if strings.Contains(logs.String(), "simulated_as") {
		t.Error("an ignored caller was recorded as the caller of the simulation")
	}
	if a := consoleRun(t, c, "simulate", "notes.list", `{"as":{"subject":"a\nb"}}`); a.Code != http.StatusBadRequest || len(app.runs()) != 0 {
		t.Errorf("an invalid caller on a public endpoint: %d", a.Code)
	}
	if a := consoleRun(t, c, "simulate", "notes.list", `{}`); slices.Contains(a.Warn, sim.WarnAsIgnored) {
		t.Error("a plain simulation warns about a caller")
	}
	for _, id := range []string{"notes.list", "notes.keep", "session.renew"} {
		if page := c.do("GET", "/_dovela/endpoints/"+id, nil, nil).Body.String(); strings.Contains(page, `id="as-`) || strings.Contains(page, `"as":`) {
			t.Errorf("%s has the fields", id)
		}
	}
}

// docsActions returns the "docs action" lines of logs.
func docsActions(logs string) []map[string]any {
	var got []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == "docs action" {
			got = append(got, rec)
		}
	}
	return got
}

// TestSimulateAsRecorded: the record of the simulation names the reader
// and the subject it ran as, also when the docs refused the choice (then
// with the reason "no_simulate_as_role"), and never the scopes or the
// claims. Nothing else in the logs names the chosen subject as an
// authenticated caller.
func TestSimulateAsRecorded(t *testing.T) {
	const body = `{"path":{"id":"7"},"as":{"subject":"user-42","scopes":["scope-zz"],"claims":{"k":"claim-zz"}}}`
	var logs bytes.Buffer
	h, app, f := asServer(t, nil, []string{"docs-as"}, WithLogger(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	c := readerOf(t, h, f, "reader-1", "docs-as")
	viewer := readerOf(t, h, f, "viewer-1")
	key := &client{h: h}
	key.login(t)
	logs.Reset()
	consoleRun(t, c, "simulate", "notes.get", body)
	consoleRun(t, c, "simulate", "notes.get", `{"path":{"id":"7"}}`)
	consoleRun(t, viewer, "simulate", "notes.get", body)
	consoleRun(t, key, "simulate", "notes.get", body)
	consoleRun(t, c, "send", "notes.get", body)
	if n := len(app.runs()); n != 2 {
		t.Fatalf("%d runs, want 2", n)
	}
	got := docsActions(logs.String())
	want := []struct {
		kind, method, subject string
		status                float64
		as, reason            any
	}{
		{"simulate", "sso", "reader-1", 200, "user-42", nil},
		{"simulate", "sso", "reader-1", 200, nil, nil},
		{"simulate", "sso", "viewer-1", 403, "user-42", "no_simulate_as_role"},
		{"simulate", "key", "", 403, "user-42", "no_simulate_as_role"},
		{"send", "sso", "reader-1", 400, nil, nil},
	}
	if len(got) != len(want) {
		t.Fatalf("%d docs actions, want %d:\n%s", len(got), len(want), logs.String())
	}
	for i, w := range want {
		g := got[i]
		if g["kind"] != w.kind || g["method"] != w.method || g["subject"] != w.subject || g["operation"] != "notes.get" || g["status"] != w.status || g["simulated_as"] != w.as || g["reason"] != w.reason {
			t.Errorf("action %d = %v, want %+v", i, g, w)
		}
	}
	for _, bad := range []string{"scope-zz", "claim-zz", `"auth":"apikey","subject":"user-42"`, `"subject":"user-42"`, `"actor":"user-42"`} {
		if strings.Contains(logs.String(), bad) {
			t.Errorf("the logs hold %q:\n%s", bad, logs.String())
		}
	}

	// With the audit log on, the action is an audit event of the reader.
	var mu sync.Mutex
	var events []AuditEvent
	sink := func(_ context.Context, e AuditEvent) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	}
	logs.Reset()
	h, app, f = asServer(t, nil, []string{"docs-as"}, WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), WithAuditSink(sink), withAudit())
	c = readerOf(t, h, f, "reader-1", "docs-as")
	viewer = readerOf(t, h, f, "viewer-1")
	mu.Lock()
	events = nil
	mu.Unlock()
	logs.Reset()
	consoleRun(t, c, "simulate", "notes.get", body)
	consoleRun(t, c, "simulate", "notes.get", `{"path":{"id":"7"}}`)
	consoleRun(t, viewer, "simulate", "notes.get", body)
	app.runs()
	mu.Lock()
	defer mu.Unlock()
	wantEvents := []struct {
		actor, as string
		status    int
		reason    string
	}{{"reader-1", "user-42", 200, ""}, {"reader-1", "", 200, ""}, {"viewer-1", "user-42", 403, "no_simulate_as_role"}}
	var sims []AuditEvent
	for _, e := range events {
		if e.Action == "docs.simulate" {
			sims = append(sims, e)
		} else if e.Actor == "user-42" || e.SimulatedAs != "" {
			t.Errorf("another audit event names the chosen subject: %+v", e)
		}
	}
	if len(sims) != len(wantEvents) {
		t.Fatalf("%d docs.simulate events, want %d: %+v", len(sims), len(wantEvents), events)
	}
	for i, w := range wantEvents {
		e := sims[i]
		if e.Actor != w.actor || e.Scheme != "docs-sso" || e.SimulatedAs != w.as || e.Status != w.status || e.Reason != w.reason || e.Operation != "notes.get" {
			t.Errorf("event %d = %+v, want %+v", i, e, w)
		}
		if s := fmt.Sprintf("%+v", e); strings.Contains(s, "scope-zz") || strings.Contains(s, "claim-zz") {
			t.Errorf("event %d holds the scopes or the claims: %s", i, s)
		}
	}
	// The audit line of the log has the field too, and only when chosen.
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == "audit" {
			if a, _ := rec["audit"].(map[string]any); a["action"] == "docs.simulate" {
				lines = append(lines, a)
			}
		}
	}
	if len(lines) != 3 || lines[0]["simulated_as"] != "user-42" || lines[0]["actor"] != "reader-1" || lines[1]["simulated_as"] != nil || lines[2]["simulated_as"] != "user-42" ||
		lines[0]["reason"] != nil || lines[1]["reason"] != nil || lines[2]["reason"] != "no_simulate_as_role" {
		t.Errorf("audit lines: %v", lines)
	}
	if strings.Contains(logs.String(), "scope-zz") || strings.Contains(logs.String(), "claim-zz") {
		t.Error("the audit log holds the scopes or the claims")
	}
}

// TestSimulateAsWarnings: the start-up says when DOCS_SIMULATE_AS_ROLES
// does nothing and when it lets every reader choose.
func TestSimulateAsWarnings(t *testing.T) {
	const noSSO, any = "DOCS_SIMULATE_AS_ROLES has no effect without single sign-on", "DOCS_SIMULATE_AS_ROLES is *"
	for name, tc := range map[string]struct {
		cfg  docsConfig
		want string
	}{
		"unset":                       {docsConfig{AccessKey: docsKey}, ""},
		"unset with sign-on":          {docsConfig{SignIn: &fakeSignIn{}, ReadRoles: anyReader}, ""},
		"a role without sign-on":      {docsConfig{AccessKey: docsKey, SimulateAsRoles: []string{"docs-as"}}, noSSO},
		"any reader without sign-on":  {docsConfig{AccessKey: docsKey, SimulateAsRoles: []string{"*"}}, noSSO},
		"a role with sign-on":         {docsConfig{SignIn: &fakeSignIn{}, ReadRoles: anyReader, SimulateAsRoles: []string{"docs-as"}}, ""},
		"any reader with sign-on":     {docsConfig{SignIn: &fakeSignIn{}, ReadRoles: anyReader, SimulateAsRoles: []string{"docs-as", "*"}}, any},
		"any reader, key and sign-on": {docsConfig{AccessKey: docsKey, SignIn: &fakeSignIn{}, ReadRoles: anyReader, SimulateAsRoles: []string{"*"}}, any},
	} {
		var logs bytes.Buffer
		consoleServer(t, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))), withDocs(tc.cfg))
		for _, w := range []string{noSSO, any} {
			if got := strings.Contains(logs.String(), w); got != (w == tc.want) {
				t.Errorf("%s: warning %q: %v\n%s", name, w, got, logs.String())
			}
		}
	}
}

// TestSimulateAsNotInProduction: production has no simulations, so nothing
// of this exists there: the docs answer 501 before reading the caller, the
// page has no fields, and a simulator is refused.
func TestSimulateAsNotInProduction(t *testing.T) {
	s := DefaultSettings()
	s.Env = "production"
	on := true
	s.Docs.Enabled = &on
	s.Docs.ReadRoles, s.Docs.SimulateAsRoles = []string{"*"}, []string{"*"}
	f := &fakeSignIn{}
	app := &consoleApp{}
	opts := append(s.Options(), quiet(), withAPIKeys(testKey), withRateLimit(0, 0), WithDocsSignIn(f))
	srv, err := New(App{Manifest: []byte(consoleManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: consoleRoutes(app)}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if !srv.settings.production || !slices.Equal(srv.settings.docs.SimulateAsRoles, []string{"*"}) {
		t.Fatalf("production %v, roles %q", srv.settings.production, srv.settings.docs.SimulateAsRoles)
	}
	c := readerOf(t, srv.Handler(), f, "reader-1", "admin")
	a := consoleRun(t, c, "simulate", "notes.get", asBody)
	if a.Code != http.StatusNotImplemented || a.Err != "simulation_unavailable" || len(app.runs()) != 0 {
		t.Errorf("simulate as in production: %d %s", a.Code, a.Raw)
	}
	if a := consoleRun(t, c, "send", "notes.get", asBody); a.Code != http.StatusBadRequest || len(app.runs()) != 0 {
		t.Errorf("send with a caller in production: %d %s", a.Code, a.Raw)
	}
	page := c.do("GET", "/_dovela/endpoints/notes.get", nil, nil)
	if page.Code != 200 || strings.Contains(page.Body.String(), `id="as-`) || strings.Contains(page.Body.String(), `"as":`) || strings.Contains(page.Body.String(), `data-action="simulate"`) {
		t.Errorf("the page in production (%d) has the fields or Simulate", page.Code)
	}
	if _, err := New(App{Manifest: []byte(consoleManifest), Routes: consoleRoutes(app)}, append(opts, WithSimulator(&rollbackSim{}))...); err == nil || !strings.Contains(err.Error(), "not allowed in production") {
		t.Errorf("a simulator in production: %v", err)
	}
	// And the settings refuse DOCS_SIMULATION there, with or without roles.
	yes := true
	s.Docs.Simulation = &yes
	if err := s.check(); err == nil || !strings.Contains(err.Error(), "DOCS_SIMULATION") {
		t.Errorf("DOCS_SIMULATION in production: %v", err)
	}
}

// post sends a POST of the docs API with exactly the given headers and the
// cookies of c.
func (c *client) post(path, body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	for k, v := range header {
		r.Header.Set(k, v)
	}
	for _, ck := range c.cookies {
		r.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	return w
}

// TestSimulateAsCSRF: the new fields are behind the protections of every
// POST of the docs: the session, its CSRF token and the same origin. Another
// site cannot make a reader simulate as someone, nor send cookies.
func TestSimulateAsCSRF(t *testing.T) {
	h, app, f := asServer(t, nil, []string{"*"})
	c := readerOf(t, h, f, "reader-1")
	tok := c.csrf(t)
	const cookies = `{"cookies":{"sid":"abc"}}`
	const ct = "application/json"
	for name, tc := range map[string]struct {
		header map[string]string
		anon   bool
	}{
		"no token":                      {map[string]string{"Content-Type": ct, "Sec-Fetch-Site": "same-origin"}, false},
		"a wrong token":                 {map[string]string{"Content-Type": ct, "Sec-Fetch-Site": "same-origin", "X-Dovela-CSRF": strings.Repeat("A", len(tok))}, false},
		"another site":                  {map[string]string{"Content-Type": ct, "Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example", "X-Dovela-CSRF": tok}, false},
		"another site, a form":          {map[string]string{"Content-Type": "text/plain", "Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, false},
		"another origin by Origin":      {map[string]string{"Content-Type": ct, "Origin": "https://evil.example", "X-Dovela-CSRF": tok}, false},
		"a sibling site":                {map[string]string{"Content-Type": ct, "Sec-Fetch-Site": "same-site", "Origin": "https://other.example.com", "X-Dovela-CSRF": tok}, false},
		"the token without the session": {map[string]string{"Content-Type": ct, "Sec-Fetch-Site": "same-origin", "X-Dovela-CSRF": tok}, true},
	} {
		who := c
		if tc.anon {
			who = &client{h: h}
		}
		for path, body := range map[string]string{
			"/_dovela/api/simulate/notes.get":     asBody,
			"/_dovela/api/simulate/session.renew": cookies,
			"/_dovela/api/send/session.renew":     cookies,
		} {
			w := who.post(path, body, tc.header)
			if (w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized) || len(app.runs()) != 0 {
				t.Errorf("%s: %s answered %d %s", name, path, w.Code, w.Body)
			}
		}
	}
	// A GET never simulates.
	if w := c.do("GET", "/_dovela/api/simulate/notes.get?as=user-42&subject=user-42", nil, map[string]string{"X-Dovela-CSRF": tok, "Sec-Fetch-Site": "same-origin"}); w.Code == 200 || len(app.runs()) != 0 {
		t.Errorf("GET simulate: %d", w.Code)
	}
	// With everything in place it runs.
	if w := c.post("/_dovela/api/simulate/notes.get", asBody, map[string]string{"Content-Type": ct, "Sec-Fetch-Site": "same-origin", "X-Dovela-CSRF": tok}); w.Code != 200 || len(app.runs()) != 1 {
		t.Errorf("a same-origin simulation with the token: %d %s", w.Code, w.Body)
	}
}

// TestSimulateAsNotFromTheAPI: nothing in a request to the API itself
// chooses a caller or starts a simulation: no header, no query parameter,
// no body, no cookie, and not the session of the docs. The chosen subject is
// not a credential.
func TestSimulateAsNotFromTheAPI(t *testing.T) {
	h, app, f := asServer(t, nil, []string{"*"})
	c := readerOf(t, h, f, "reader-1")
	tok := c.csrf(t)
	forged := map[string]string{
		"X-Dovela-CSRF": tok, "Sec-Fetch-Site": "same-origin", "Content-Type": "application/json",
		"X-Simulate-As": "user-42", "X-Dovela-Simulate-As": "user-42", "X-Dovela-Simulation": "true", "As": "user-42",
		"Simulate-As": `{"subject":"user-42"}`, "X-Simulation": "1", "X-Subject": "user-42", "X-Dovela-Subject": "user-42",
	}
	target := "/notes/7?as=user-42&subject=user-42&simulate=true&as[subject]=user-42"
	send := func(extra map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", target, strings.NewReader(asBody))
		for k, v := range forged {
			r.Header.Set(k, v)
		}
		for k, v := range extra {
			r.Header.Set(k, v)
		}
		for _, ck := range c.cookies {
			r.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := send(nil); w.Code != http.StatusUnauthorized || len(app.runs()) != 0 {
		t.Errorf("without a key: %d %s", w.Code, w.Body)
	}
	for _, cred := range []map[string]string{
		{"X-API-Key": "user-42"}, {"X-API-Key": "simulation"}, {"Authorization": "Bearer user-42"},
		{"Authorization": "Simulation user-42"}, {"Authorization": "Bearer simulation"},
	} {
		if w := send(cred); w.Code != http.StatusUnauthorized || len(app.runs()) != 0 {
			t.Errorf("%v: %d %s", cred, w.Code, w.Body)
		}
	}
	w := send(map[string]string{"X-API-Key": testKey})
	seen := app.runs()
	if w.Code != 200 || len(seen) != 1 || seen[0].Scheme != "apikey" || seen[0].Subject != "apikey:1" || seen[0].Simulating || seen[0].Claims != nil {
		t.Errorf("with the key: %d, the handler saw %+v", w.Code, seen)
	}
}

// TestSimulateAsSkipsCallerLimits: a simulation is not counted against the
// limit per caller, whatever subject it runs as, and does not use up the
// budget of that subject.
func TestSimulateAsSkipsCallerLimits(t *testing.T) {
	h, app, f := asServer(t, nil, []string{"*"}, withCallerRateLimit(1, 1))
	c := readerOf(t, h, f, "reader-1")
	for i := range 5 {
		if a := consoleRun(t, c, "simulate", "notes.get", `{"path":{"id":"7"},"as":{"subject":"apikey:1"}}`); a.Code != 200 || a.Status != 200 {
			t.Fatalf("simulation %d: %d %d %s", i, a.Code, a.Status, a.Raw)
		}
	}
	if n := len(app.runs()); n != 5 {
		t.Fatalf("%d runs", n)
	}
	// The real caller named apikey:1 still has its whole budget.
	if w := do(h, "GET", "/notes/7", map[string]string{"X-API-Key": testKey}); w.Code != 200 {
		t.Errorf("the first real request of the caller: %d", w.Code)
	}
	if w := do(h, "GET", "/notes/7", map[string]string{"X-API-Key": testKey}); w.Code != http.StatusTooManyRequests {
		t.Errorf("the second real request of the caller: %d", w.Code)
	}
}

// TestSimulateAsSettings: DOCS_SIMULATE_AS_ROLES reaches the docs, and
// without it nobody is allowed: from the environment, from DefaultSettings
// and from settings built by hand.
func TestSimulateAsSettings(t *testing.T) {
	docsOf := func(s Settings) *docsConfig {
		st := defaultSettings()
		for _, o := range s.Options() {
			o(&st)
		}
		return st.docs
	}
	s, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if s.Docs.SimulateAsRoles != nil || docsOf(s).SimulateAsRoles != nil {
		t.Errorf("without the variable: %q", s.Docs.SimulateAsRoles)
	}
	if d := docsOf(DefaultSettings()); d == nil || d.SimulateAsRoles != nil {
		t.Errorf("DefaultSettings: %+v", d)
	}
	on := true
	if d := docsOf(Settings{Docs: DocsSettings{Enabled: &on, SimulateRoles: []string{"docs-sim"}}}); d == nil || d.SimulateAsRoles != nil {
		t.Errorf("settings built by hand: %+v", d)
	}
	t.Setenv("DOCS_SIMULATE_AS_ROLES", "docs-as, admin")
	t.Setenv("DOCS_SIMULATE_ROLES", "docs-sim")
	if s, err = LoadSettings(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Docs.SimulateAsRoles, []string{"docs-as", "admin"}) || !slices.Equal(docsOf(s).SimulateAsRoles, []string{"docs-as", "admin"}) || !slices.Equal(docsOf(s).SimulateRoles, []string{"docs-sim"}) {
		t.Errorf("with the variable: %q, docs %+v", s.Docs.SimulateAsRoles, docsOf(s))
	}
}

// The console of a reader who may choose the caller, in both languages.
// The console of the readers who may not is pinned by TestDocsConsoleGolden,
// with the files recorded before the fields existed.
func TestSimulateAsConsoleGolden(t *testing.T) {
	f := &fakeSignIn{}
	srv, _ := consoleServer(t, withDocs(docsConfig{SignIn: f, ReadRoles: anyReader, SimulateRoles: []string{"docs-sim"}, SimulateAsRoles: []string{"docs-as"}}))
	checkConsoleGolden(t, srv.Handler(), f, []consolePage{
		{"sso-as.en.notes.get", []string{"docs-sim", "docs-as"}, "en", "notes.get"},
		{"sso-as.es.notes.get", []string{"docs-sim", "docs-as"}, "es", "notes.get"},
	})
}

// A simulation holds the scopes of its route and only the first of the
// alternatives, never the later ones, which may be more privileged.
func TestSimulationPrincipalAnyScopes(t *testing.T) {
	a := &routeAuth{scopes: []string{"orders"}, anyScopes: []string{"orders:read", "orders:admin"}}
	p := simulationPrincipal(a)
	if !slices.Equal(p.Scopes, []string{"orders", "orders:read"}) || !a.grantsAny(p) {
		t.Errorf("scopes %v", p.Scopes)
	}
	if !slices.Equal(a.scopes, []string{"orders"}) {
		t.Errorf("the scopes of the route changed: %v", a.scopes)
	}
	if p := simulationPrincipal(&routeAuth{}); len(p.Scopes) != 0 {
		t.Errorf("scopes %v on a route without them", p.Scopes)
	}
}
