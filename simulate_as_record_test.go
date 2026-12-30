package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// simRecord is what a record of a simulation says, from an audit event or
// from a "docs action" line.
type simRecord struct {
	Actor, As, Reason string
	Status            int
}

// simRecords collects the records of simulations of a server, with the
// audit log on (events of a sink) or off (lines of the log).
type simRecords struct {
	mu     sync.Mutex
	events []AuditEvent
	logs   lockedBuffer
}

// lockedBuffer is a buffer that the logger and the test use at once.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.b.String()
	l.b.Reset()
	return s
}

func (s *simRecords) sink(_ context.Context, e AuditEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

// take returns the records of simulations since the last call: from the
// audit events when audit is on, from the "docs action" lines otherwise.
// Every other audit event must not name a chosen caller.
func (s *simRecords) take(t *testing.T, audit bool) []simRecord {
	t.Helper()
	var out []simRecord
	logs := s.logs.take()
	if !audit {
		for _, a := range docsActions(logs) {
			if a["kind"] == "simulate" {
				as, _ := a["simulated_as"].(string)
				reason, _ := a["reason"].(string)
				status, _ := a["status"].(float64)
				out = append(out, simRecord{Actor: a["subject"].(string), As: as, Reason: reason, Status: int(status)})
			}
		}
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.events {
		if e.Action == "docs.simulate" {
			out = append(out, simRecord{Actor: e.Actor, As: e.SimulatedAs, Reason: e.Reason, Status: e.Status})
		} else if e.SimulatedAs != "" || e.Actor == "user-42" {
			t.Errorf("another audit event names the chosen caller: %+v", e)
		}
	}
	s.events = nil
	// The line of the audit log says the same as the event.
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil || rec["msg"] != "audit" {
			continue
		}
		if a, _ := rec["audit"].(map[string]any); a["action"] == "docs.simulate" {
			as, _ := a["simulated_as"].(string)
			reason, _ := a["reason"].(string)
			if n >= len(out) || as != out[n].As || reason != out[n].Reason || a["actor"] != out[n].Actor || a["status"] != float64(out[n].Status) {
				t.Errorf("audit line %d = %v, events %+v", n, a, out)
			}
			n++
		}
	}
	if n != len(out) {
		t.Errorf("%d audit lines of simulations for %d events", n, len(out))
	}
	return out
}

// TestSimulateAsRecordedOnEveryExit: a simulation as a chosen caller is
// recorded once whatever way the handler ends: it returns, it panics, it
// aborts the request (http.ErrAbortHandler, which goes on as before), or the
// reader leaves while it runs. The record tells a 403 of the endpoint, which
// ran as the caller, from a 403 of the docs, which ran nothing; and a
// simulation that the docs answered without running names no caller.
func TestSimulateAsRecordedOnEveryExit(t *testing.T) {
	const body = `{"path":{"id":"7"},"as":{"subject":"user-42"}}`
	for _, audit := range []bool{false, true} {
		name := map[bool]string{false: "docs action", true: "audit log"}[audit]
		recs := &simRecords{}
		opts := []Option{WithLogger(slog.New(slog.NewJSONHandler(&recs.logs, nil)))}
		if audit {
			opts = append(opts, withAudit(), WithAuditSink(recs.sink))
		}
		h, app, f := asServer(t, nil, []string{"docs-as"}, opts...)
		c := readerOf(t, h, f, "reader-1", "docs-as")
		viewer := readerOf(t, h, f, "viewer-1")
		tok, viewerTok := c.csrf(t), viewer.csrf(t)
		recs.take(t, audit)

		// post runs a simulation and returns the answer of the docs (nil when
		// the handler of the docs did not return) and the panic that went on.
		post := func(who *client, tok string, ctx context.Context, body string) (w *httptest.ResponseRecorder, panicked any) {
			r := httptest.NewRequest("POST", "/_dovela/api/simulate/notes.get", strings.NewReader(body)).WithContext(ctx)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Dovela-CSRF", tok)
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			for _, ck := range who.cookies {
				r.AddCookie(ck)
			}
			rec := httptest.NewRecorder()
			defer func() {
				if panicked = recover(); panicked == nil {
					w = rec
				}
			}()
			h.ServeHTTP(rec, r)
			return nil, nil
		}
		set := func(then func(http.ResponseWriter, *http.Request) error) {
			app.mu.Lock()
			app.then = then
			app.mu.Unlock()
		}
		check := func(what string, want simRecord) {
			t.Helper()
			if got := recs.take(t, audit); len(got) != 1 || got[0] != want {
				t.Errorf("%s, %s: records %+v, want one %+v", name, what, got, want)
			}
		}
		ran := func(what string, n int) {
			t.Helper()
			seen := app.runs()
			if len(seen) != n {
				t.Errorf("%s, %s: %d runs, want %d", name, what, len(seen), n)
			}
			for _, s := range seen {
				if s.Subject != "user-42" || s.Scheme != "simulation" {
					t.Errorf("%s, %s: the handler saw %+v", name, what, s)
				}
			}
		}

		// The handler aborts the request: nothing is answered, the panic goes
		// on, and the record names the reader and the caller it ran as.
		set(func(http.ResponseWriter, *http.Request) error { panic(http.ErrAbortHandler) })
		w, p := post(c, tok, context.Background(), body)
		if err, _ := p.(error); !errors.Is(err, http.ErrAbortHandler) || w != nil {
			t.Errorf("%s: an aborted handler: panic %v, answer %v", name, p, w)
		}
		ran("abort", 1)
		check("abort", simRecord{Actor: "reader-1", As: "user-42", Status: 500})

		// Another panic is recovered by the server, as for every request: the
		// simulated response is a 500.
		set(func(http.ResponseWriter, *http.Request) error { panic("boom") })
		if w, p := post(c, tok, context.Background(), body); p != nil || w == nil || w.Code != 200 || runAnswerOf(w).Status != 500 {
			t.Errorf("%s: a handler that panics: panic %v, answer %v", name, p, w)
		}
		ran("panic", 1)
		check("panic", simRecord{Actor: "reader-1", As: "user-42", Status: 500})

		// The endpoint answers 403 itself (an ownership check, say): it ran.
		set(func(w http.ResponseWriter, _ *http.Request) error {
			w.WriteHeader(http.StatusForbidden)
			return nil
		})
		if w, _ := post(c, tok, context.Background(), body); w == nil || w.Code != 200 || runAnswerOf(w).Status != 403 {
			t.Errorf("%s: a 403 of the endpoint: %v", name, w)
		}
		ran("a 403 of the endpoint", 1)
		check("a 403 of the endpoint", simRecord{Actor: "reader-1", As: "user-42", Status: 403})

		// The docs refuse the choice: the same status, a reason, nothing ran.
		if w, _ := post(viewer, viewerTok, context.Background(), body); w == nil || w.Code != 403 {
			t.Errorf("%s: a 403 of the docs: %v", name, w)
		}
		ran("a 403 of the docs", 0)
		check("a 403 of the docs", simRecord{Actor: "viewer-1", As: "user-42", Reason: "no_simulate_as_role", Status: 403})

		// The reader leaves while the handler runs.
		ctx, cancel := context.WithCancel(context.Background())
		set(func(w http.ResponseWriter, r *http.Request) error {
			cancel()
			<-r.Context().Done()
			return r.Context().Err()
		})
		post(c, tok, ctx, body)
		ran("the reader left", 1)
		if got := recs.take(t, audit); len(got) != 1 || got[0].Actor != "reader-1" || got[0].As != "user-42" || got[0].Reason != "" {
			t.Errorf("%s, the reader left: records %+v", name, got)
		}

		// Answered by the docs without running: no caller in the record.
		set(nil)
		for what, bad := range map[string]string{
			"a cookie that the endpoint does not declare": `{"path":{"id":"7"},"as":{"subject":"user-42"},"cookies":{"sid":"abc"}}`,
			"a missing path parameter":                    `{"as":{"subject":"user-42"}}`,
			"a subject out of bounds":                     `{"path":{"id":"7"},"as":{"subject":" user-42"}}`,
		} {
			if w, _ := post(c, tok, context.Background(), bad); w == nil || w.Code != 400 {
				t.Errorf("%s, %s: %v", name, what, w)
			}
			ran(what, 0)
			check(what, simRecord{Actor: "reader-1", Status: 400})
		}
		// A reader without the simulate role is refused before the body is
		// read: the record has no caller and no reason.
		h2, app2, f2 := asServer(t, []string{"docs-sim"}, []string{"docs-as"}, opts...)
		asOnly := readerOf(t, h2, f2, "as-only", "docs-as")
		recs.take(t, audit)
		if a := consoleRun(t, asOnly, "simulate", "notes.get", body); a.Code != 403 || len(app2.runs()) != 0 {
			t.Errorf("%s, without the simulate role: %d", name, a.Code)
		}
		check("without the simulate role", simRecord{Actor: "as-only", Status: 403})
	}
}
