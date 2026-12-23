package dovela

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/live"
)

// problemsManifest has endpoints that fail in the ways of release v1.1.0:
// an operation that is not offered (501), and errors with extensions.
const problemsManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Legacy", "version": "1.0.0", "module": "example.com/legacy"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "p.off", "method": "GET", "path": "/off", "summary": "Not offered.", "security": "none", "status": 200},
    {"id": "p.legacy", "method": "GET", "path": "/legacy", "summary": "Fails with an extension.", "security": "none", "status": 200},
    {"id": "p.plain", "method": "GET", "path": "/plain", "summary": "Fails without one.", "security": "none", "status": 200},
    {"id": "p.dropped", "method": "GET", "path": "/dropped", "summary": "Fails with an invalid extension.", "security": "none", "status": 200},
    {"id": "p.raw", "method": "GET", "path": "/raw", "summary": "Writes a 501 itself.", "security": "none", "status": 200}
  ]
}`

var errRuleFailed = fault.Unprocessable("rule_failed", "A business rule failed.")

func problemsServer(t *testing.T, opts ...Option) *Server {
	t.Helper()
	fail := func(err error) func(http.ResponseWriter, *http.Request) error {
		return func(http.ResponseWriter, *http.Request) error { return err }
	}
	srv, err := New(App{Manifest: []byte(problemsManifest), Routes: []Route{
		{ID: "p.off", Method: "GET", Path: "/off", Security: "none", Handle: fail(fault.NotImplemented("capacity_unavailable", "Capacity planning is not offered here.").Wrap(errors.New("relation capacity does not exist")))},
		{ID: "p.legacy", Method: "GET", Path: "/legacy", Security: "none", Handle: fail(errRuleFailed.WithExtension("legacy_code", "204").WithExtension("legacy_system", "ventas <v2>"))},
		{ID: "p.plain", Method: "GET", Path: "/plain", Security: "none", Handle: fail(errRuleFailed)},
		{ID: "p.dropped", Method: "GET", Path: "/dropped", Security: "none", Handle: fail(errRuleFailed.WithExtension("legacy_code", "1").WithExtension("Bad\u202eName", "2"))},
		{ID: "p.raw", Method: "GET", Path: "/raw", Security: "none", Handle: func(w http.ResponseWriter, _ *http.Request) error {
			w.WriteHeader(http.StatusNotImplemented)
			return nil
		}},
	}}, append([]Option{quiet(), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// logRecords returns the JSON records in logs.
func logRecords(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(logs, "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

// A 501 is a problem document like any error, logged as an answer of the
// application (WARN), never as a failure of the server (ERROR).
func TestNotImplementedProblem(t *testing.T) {
	var logs strings.Builder
	h := problemsServer(t, WithLogger(jsonLogger(&logs))).Handler()
	w := do(h, "GET", "/off", nil)
	p := problemOf(t, w)
	if w.Code != 501 || p.Status != 501 || p.Code != "capacity_unavailable" || p.Title != "Not Implemented" || p.Detail != "Capacity planning is not offered here." {
		t.Fatalf("%d %+v", w.Code, p)
	}
	if strings.Contains(w.Body.String(), "relation") {
		t.Error("the cause reached the client")
	}
	var access, debug map[string]any
	for _, r := range logRecords(t, logs.String()) {
		switch {
		case r["level"] == "ERROR":
			t.Errorf("a 501 was logged as an error: %v", r)
		case r["status"] == float64(501):
			access = r
		case r["msg"] == "dovela: operation not offered":
			debug = r
		}
	}
	if access == nil || access["level"] != "WARN" {
		t.Errorf("access record %v in:\n%s", access, logs.String())
	}
	if debug == nil || debug["level"] != "DEBUG" || !strings.Contains(debug["error"].(string), "relation capacity does not exist") || debug["code"] != "capacity_unavailable" {
		t.Errorf("debug record %v", debug)
	}

	es := problemsServer(t, withLanguage("es")).Handler()
	if p := problemOf(t, do(es, "GET", "/off", nil)); p.Title != "No implementado" {
		t.Errorf("Spanish title %q", p.Title)
	}
}

// Only a fault.KindNotImplemented error is logged at WARN: a 501 that a
// handler writes itself is still logged at ERROR, as in v1.0.
func TestRawNotImplementedLog(t *testing.T) {
	var logs strings.Builder
	h := problemsServer(t, WithLogger(jsonLogger(&logs))).Handler()
	if w := do(h, "GET", "/raw", nil); w.Code != 501 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var access map[string]any
	for _, r := range logRecords(t, logs.String()) {
		if r["status"] == float64(501) {
			access = r
		}
	}
	if access == nil || access["level"] != "ERROR" {
		t.Errorf("access record %v in:\n%s", access, logs.String())
	}
}

func TestNotImplementedNotStored(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(nil, 0))
	h := srv.Handler()
	for range 2 {
		if w := send(h, "POST", "/orders", `{"item":"off"}`, key("k-off")); w.Code != 501 || w.Header().Get("Idempotent-Replayed") != "" {
			t.Fatalf("%d %v", w.Code, w.Header())
		}
	}
	if o.runs.Load() != 2 {
		t.Errorf("a 501 was replayed: %d runs", o.runs.Load())
	}
}

func TestProblemExtensions(t *testing.T) {
	var logs strings.Builder
	srv := problemsServer(t, WithLogger(jsonLogger(&logs)))
	h := srv.Handler()
	hdr := map[string]string{"X-Request-Id": "rid-1"}

	// Without extensions, the document has the bytes of v1.0.
	if got, want := do(h, "GET", "/plain", hdr).Body.String(), `{"type":"about:blank","title":"Unprocessable Entity","status":422,"detail":"A business rule failed.","instance":"/plain","code":"rule_failed","request_id":"rid-1"}`+"\n"; got != want {
		t.Errorf("without extensions:\n got %s\nwant %s", got, want)
	}
	if got, want := do(h, "GET", "/legacy", hdr).Body.String(), `{"type":"about:blank","title":"Unprocessable Entity","status":422,"detail":"A business rule failed.","instance":"/legacy","code":"rule_failed","request_id":"rid-1","extensions":{"legacy_code":"204","legacy_system":"ventas \u003cv2\u003e"}}`+"\n"; got != want {
		t.Errorf("with extensions:\n got %s\nwant %s", got, want)
	}

	// Transports read them from the result.
	res, err := srv.Invoke(t.Context(), Call{Operation: "p.legacy", Transport: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if p := res.Problem(); p == nil || p.Code != "rule_failed" || len(p.Extensions) != 2 || p.Extensions["legacy_code"] != "204" {
		t.Fatalf("problem %+v", p)
	}
	res, _ = srv.Invoke(t.Context(), Call{Operation: "p.plain", Transport: "test"})
	if p := res.Problem(); p.Extensions != nil {
		t.Errorf("extensions without any: %v", p.Extensions)
	}

	// An extension that breaks the rules is left out, and its name logged
	// at DEBUG, cleaned.
	logs.Reset()
	w := do(h, "GET", "/dropped", hdr)
	if !strings.Contains(w.Body.String(), `"extensions":{"legacy_code":"1"}`) {
		t.Errorf("dropped: %s", w.Body)
	}
	var found map[string]any
	for _, r := range logRecords(t, logs.String()) {
		if r["msg"] == "dovela: error extensions left out" {
			found = r
		}
	}
	if names, _ := found["names"].([]any); found["level"] != "DEBUG" || found["code"] != "rule_failed" || len(names) != 1 || names[0] != "BadName" {
		t.Errorf("record %v in:\n%s", found, logs.String())
	}
}

// Event streams and WebSockets end or answer with the same document,
// extensions included.
func TestProblemExtensionsInStreams(t *testing.T) {
	legacy := errRuleFailed.WithExtension("legacy_code", "204")
	srv, _ := streamServer(t, func(context.Context) (live.Events[item], error) {
		return func(yield func(live.Event[item], error) bool) {
			_ = yield(live.Event[item]{Data: item{N: 1}}, nil) && yield(live.Event[item]{}, legacy)
		}, nil
	})
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	resp, _ := open(t, ts.URL+"/items/events")
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, "event: dovela.problem\ndata: {") || !strings.Contains(s, `"extensions":{"legacy_code":"204"}`) {
		t.Errorf("stream: %s", s)
	}

	ws, u, _ := socketServer(t, receiving(func(context.Context, item) error { return legacy }))
	c := dial(t, ws, u, "/items/desk")
	c.in <- `{"id":"1","data":{"n":1}}`
	if s := c.next(t); !strings.Contains(s, `"event":"dovela.problem"`) || !strings.Contains(s, `"extensions":{"legacy_code":"204"}`) {
		t.Errorf("socket: %s", s)
	}
}

// An idempotent replay of an error with extensions is the stored document.
func TestProblemExtensionsReplayed(t *testing.T) {
	srv, o := newOrders(t, WithIdempotency(nil, time.Hour))
	h := srv.Handler()
	first := send(h, "POST", "/orders", `{"item":"legacy"}`, key("k-legacy"))
	again := send(h, "POST", "/orders", `{"item":"legacy"}`, key("k-legacy"))
	if first.Code != 422 || again.Code != 422 || again.Header().Get("Idempotent-Replayed") != "true" || o.runs.Load() != 1 {
		t.Fatalf("%d %d %v runs %d", first.Code, again.Code, again.Header(), o.runs.Load())
	}
	if first.Body.String() != again.Body.String() || !strings.Contains(again.Body.String(), `"extensions":{"legacy_code":"204"}`) {
		t.Errorf("replay:\n%s\n%s", first.Body, again.Body)
	}
}
