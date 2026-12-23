package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const notesManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Notes", "version": "1.0.0", "module": "example.com/notes"},
  "security": {"api_key_header": "X-API-Key"},
  "schemas": [
    {"name": "Note", "type": "object", "required": ["title"], "properties": [
      {"name": "id", "schema": {"type": "integer", "format": "int64"}},
      {"name": "title", "schema": {"type": "string", "description": "Shown in lists."}},
      {"name": "parent", "schema": {"ref": "Note", "nullable": true}},
      {"name": "author", "schema": {"ref": "Author"}},
      {"name": "tags", "schema": {"type": "array", "items": {"type": "string"}}},
      {"name": "meta", "schema": {"type": "object", "additional_properties": {"type": "string"}}},
      {"name": "state", "schema": {"type": "string", "enum": ["draft", "published"]}}
    ]},
    {"name": "Author", "type": "object", "properties": [{"name": "name", "schema": {"type": "string"}}]}
  ],
  "endpoints": [
    {"id": "notes.get", "method": "GET", "path": "/notes/{id}", "summary": "Returns a note.", "tag": "notes", "security": "apikey", "status": 200,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}],
     "output": {"name": "Note", "go_type": "notes.Note", "schema": {"ref": "Note"}}, "errors": ["note_not_found"]},
    {"id": "notes.special", "method": "GET", "path": "/special", "summary": "A fixed note.", "security": "none", "status": 200},
    {"id": "notes.create", "method": "POST", "path": "/notes", "summary": "Creates a note.", "security": "none", "status": 201, "scopes": ["notes:write"],
     "body": {"name": "Note", "go_type": "notes.Note", "schema": {"ref": "Note"}},
     "output": {"name": "Note", "go_type": "notes.Note", "schema": {"ref": "Note"}}},
    {"id": "notes.search", "method": "GET", "path": "/notes", "summary": "Searches.", "security": "none", "status": 200, "deprecated": true,
     "params": [{"name": "q", "in": "query", "field": "Q", "schema": {"type": "string"}},
                {"name": "X-Tenant", "in": "header", "field": "Tenant", "schema": {"type": "string"}}],
     "output": {"go_type": "[]notes.Note", "schema": {"type": "array", "items": {"ref": "Note"}}}},
    {"id": "notes.busy", "method": "DELETE", "path": "/busy", "summary": "Always busy.", "security": "none", "status": 204}
  ]
}`

func notesRoutes(seen *http.Header) []Route {
	echo := func(w http.ResponseWriter, v any) error {
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(v)
	}
	return []Route{
		{ID: "notes.get", Method: "GET", Path: "/notes/{id}", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			if seen != nil {
				*seen = r.Header.Clone()
			}
			if r.PathValue("id") == "missing" {
				return errItemNotFound.WithDetail("no such note")
			}
			return echo(w, map[string]any{"id": r.PathValue("id"), "ip": ClientIP(r.Context())})
		}},
		{ID: "notes.special", Method: "GET", Path: "/special", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return echo(w, map[string]any{"special": true})
		}},
		{ID: "notes.create", Method: "POST", Path: "/notes", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			var in map[string]any
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				return err
			}
			w.Header().Set("Location", "/notes/7")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			return json.NewEncoder(w).Encode(in)
		}},
		{ID: "notes.search", Method: "GET", Path: "/notes", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return echo(w, map[string]any{"q": r.URL.Query().Get("q"), "tenant": r.Header.Get("X-Tenant"), "lang": r.Header.Get("Accept-Language")})
		}},
		{ID: "notes.busy", Method: "DELETE", Path: "/busy", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return ErrOverloaded
		}},
	}
}

func notesServer(t *testing.T, seen *http.Header, opts ...Option) *Server {
	t.Helper()
	srv, err := New(App{Manifest: []byte(notesManifest), Routes: notesRoutes(seen)},
		append([]Option{quiet(), withAPIKeys(testKey)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func TestOperations(t *testing.T) {
	srv := notesServer(t, nil)
	if a := srv.App(); a.Name != "Notes" || a.Version != "1.0.0" || a.Module != "example.com/notes" {
		t.Fatalf("app: %+v", a)
	}
	ops := srv.Operations()
	if len(ops) != 5 {
		t.Fatalf("got %d operations", len(ops))
	}
	get, ok := srv.Operation("notes.get")
	if !ok || get.Method != "GET" || get.Path != "/notes/{id}" || get.Security != "apikey" || get.Tag != "notes" || !get.Idempotent || get.Body != nil {
		t.Fatalf("notes.get: %+v", get)
	}
	if len(get.Params) != 1 || get.Params[0].Name != "id" || get.Params[0].In != "path" || !get.Params[0].Required || get.Params[0].Schema.Type != "string" {
		t.Fatalf("params: %+v", get.Params)
	}
	if len(get.Errors) != 1 || get.Errors[0] != "note_not_found" {
		t.Fatalf("errors: %v", get.Errors)
	}
	note := get.Output
	if note == nil || note.Name != "Note" || note.Type != "object" || len(note.Properties) != 7 || note.Required[0] != "title" {
		t.Fatalf("output: %+v", note)
	}
	props := map[string]*Schema{}
	for _, p := range note.Properties {
		props[p.Name] = p.Schema
	}
	if props["id"].Format != "int64" || props["title"].Description != "Shown in lists." {
		t.Fatalf("fields: %+v %+v", props["id"], props["title"])
	}
	// A nullable reference to the type itself: a copy of the complete type.
	if p := props["parent"]; p.Name != "Note" || !p.Nullable || len(p.Properties) != 7 || p == note {
		t.Fatalf("parent: %+v", p)
	}
	if a := props["author"]; a.Name != "Author" || len(a.Properties) != 1 {
		t.Fatalf("author: %+v", a)
	}
	if props["tags"].Items.Type != "string" || props["meta"].AdditionalProperties.Type != "string" || len(props["state"].Enum) != 2 {
		t.Fatal("tags, meta or state")
	}

	create, _ := srv.Operation("notes.create")
	if create.Body != note || create.Output != note || create.Idempotent || create.Status != 201 || create.Scopes[0] != "notes:write" {
		t.Fatalf("notes.create: %+v", create)
	}
	search, _ := srv.Operation("notes.search")
	if !search.Deprecated || search.Output.Type != "array" || search.Output.Items != note || search.Params[1].In != "header" {
		t.Fatalf("notes.search: %+v", search)
	}
	if _, ok := srv.Operation("nope"); ok {
		t.Fatal("unknown operation found")
	}
	// Callers get copies of the list.
	ops[0].ID = "changed"
	if srv.Operations()[0].ID != "notes.get" {
		t.Fatal("Operations returned the server's own slice")
	}
}

func TestInvoke(t *testing.T) {
	var seen http.Header
	srv := notesServer(t, &seen)
	ctx := t.Context()

	r, err := srv.Invoke(ctx, Call{Operation: "notes.get", Path: map[string]string{"id": "a/b c"}, Header: http.Header{
		"X-Api-Key": {testKey}, "Cookie": {"session=1"}, "X-Forwarded-For": {"203.0.113.9"}, "X-Forwarded-Proto": {"https"}, "Host": {"evil"},
		"X-Request-Id": {"req-42"},
	}})
	if err != nil || r.Status != 200 || !r.OK() || r.Problem() != nil {
		t.Fatalf("get: %v %+v %s", err, r, r.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(r.Body, &out); err != nil || out["id"] != "a/b c" || out["ip"] != "" {
		t.Fatalf("body %s", r.Body)
	}
	if seen.Get("Cookie") != "" || seen.Get("X-Forwarded-Proto") != "" || seen.Get("X-Api-Key") != testKey {
		t.Fatalf("headers the handler saw: %v", seen)
	}
	if r.Header.Get("X-Request-Id") != "req-42" {
		t.Fatalf("request id %q", r.Header.Get("X-Request-Id"))
	}

	// X-Forwarded-For gives the client address only from a trusted proxy.
	proxied := notesServer(t, nil, withTrustedProxies("10.0.0.0/8"))
	for remote, want := range map[string]string{"10.0.0.5:4000": "203.0.113.9", "198.51.100.1:4000": "198.51.100.1", "": ""} {
		r, err := proxied.Invoke(ctx, Call{Operation: "notes.get", Path: map[string]string{"id": "1"}, RemoteAddr: remote,
			Header: http.Header{"X-Api-Key": {testKey}, "X-Forwarded-For": {"203.0.113.9"}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(r.Body, &out); err != nil || out["ip"] != want {
			t.Fatalf("from %q: ip %v, want %q", remote, out["ip"], want)
		}
	}

	// Authentication applies.
	r, _ = srv.Invoke(ctx, Call{Operation: "notes.get", Path: map[string]string{"id": "1"}})
	if p := r.Problem(); r.Status != 401 || p == nil || p.Code == "" || p.RequestID == "" {
		t.Fatalf("no key: %d %+v", r.Status, p)
	}
	// Errors of the handler come back as problems.
	r, _ = srv.Invoke(ctx, Call{Operation: "notes.get", Path: map[string]string{"id": "missing"}, Header: http.Header{"X-Api-Key": {testKey}}})
	if p := r.Problem(); r.Status != 404 || p.Code != "item_not_found" || !strings.Contains(p.Detail, "no such note") || !strings.Contains(p.Error(), "no such note") {
		t.Fatalf("missing: %d %+v", r.Status, p)
	}
	// A value holding the text of a wildcard arrives as it is.
	for _, id := range []string{"a{id...}b", "{id}", "x{id...}/y"} {
		r, err := srv.Invoke(ctx, Call{Operation: "notes.get", Path: map[string]string{"id": id}, Header: http.Header{"X-Api-Key": {testKey}}})
		if err != nil || r.Status != 200 {
			t.Fatalf("id %q: %v %+v", id, err, r)
		}
		if err := json.Unmarshal(r.Body, &out); err != nil || out["id"] != id {
			t.Fatalf("id %q arrived as %s", id, r.Body)
		}
	}
	// Dot segments would make net/http clean the path and redirect.
	for _, id := range []string{".", ".."} {
		if _, err := srv.Invoke(ctx, Call{Operation: "notes.get", Path: map[string]string{"id": id}}); err == nil {
			t.Fatalf("path value %q accepted", id)
		}
	}

	// Body, status and headers.
	r, _ = srv.Invoke(ctx, Call{Operation: "notes.create", Body: []byte(`{"title":"hi"}`)})
	if r.Status != 201 || r.Header.Get("Location") != "/notes/7" || !bytes.Contains(r.Body, []byte(`"title":"hi"`)) {
		t.Fatalf("create: %d %v %s", r.Status, r.Header, r.Body)
	}
	// Query and header parameters.
	r, _ = srv.Invoke(ctx, Call{Operation: "notes.search", Query: url.Values{"q": {"a&b"}}, Header: http.Header{"X-Tenant": {"acme"}, "Accept-Language": {"es"}}, Body: []byte(`ignored`)})
	if err := json.Unmarshal(r.Body, &out); err != nil || out["q"] != "a&b" || out["tenant"] != "acme" || out["lang"] != "es" {
		t.Fatalf("search: %s", r.Body)
	}
	// Retry-After reaches the problem.
	r, _ = srv.Invoke(ctx, Call{Operation: "notes.busy"})
	if p := r.Problem(); r.Status != 503 || p.Code != "overloaded" || p.RetryAfter != time.Second {
		t.Fatalf("busy: %d %+v", r.Status, p)
	}

	if _, err := srv.Invoke(ctx, Call{Operation: "nope"}); !errors.Is(err, ErrUnknownOperation) {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := srv.Invoke(ctx, Call{Operation: "notes.get"}); err == nil || !strings.Contains(err.Error(), `"id"`) {
		t.Fatalf("missing path parameter: %v", err)
	}
}

func TestFillPath(t *testing.T) {
	values := map[string]string{"a": "{b}", "b": "x y", "rest": "{a}/{rest...}"}
	for pattern, want := range map[string]string{
		"/p/{a}/{b}":       "/p/%7Bb%7D/x%20y",
		"/p/{b}/{rest...}": "/p/x%20y/%7Ba%7D%2F%7Brest...%7D",
		"/p/{a}/{$}":       "/p/%7Bb%7D/{$}",
		"/p/{other}":       "/p/{other}",
		"/p/{a":            "/p/{a",
		"/static":          "/static",
	} {
		if got := fillPath(pattern, values, url.PathEscape); got != want {
			t.Errorf("fillPath(%q) = %q, want %q", pattern, got, want)
		}
	}
	if got := fillPath("/p/{a}/{b}", values, func(v string) string { return v }); got != "/p/{b}/x y" {
		t.Errorf("raw: %q", got)
	}
}

func TestResultProblemWithoutDocument(t *testing.T) {
	r := &Result{Status: 502, Header: http.Header{"X-Request-Id": {"r1"}, "Retry-After": {"7"}}, Body: []byte("bad gateway")}
	p := r.Problem()
	if p.Code != "http_502" || p.Title != "Bad Gateway" || p.RequestID != "r1" || p.RetryAfter != 7*time.Second || p.Error() != "http_502: Bad Gateway" {
		t.Fatalf("%+v", p)
	}
	if (&Result{Status: 304}).Problem() != nil {
		t.Fatal("304 is not a problem")
	}
}

// A problem document that a handler writes itself keeps its code, detail and
// field errors when its extensions member holds values other than strings.
func TestResultProblemForeignExtensions(t *testing.T) {
	for _, tc := range []struct {
		ext  string
		want map[string]string
	}{
		{`{"left":3,"ok":"x","nested":{"a":"b"}}`, map[string]string{"ok": "x"}},
		{`{"left":3}`, nil},
		{`[1,2]`, nil},
		{`7`, nil},
		{`null`, nil},
		{`{"a":"b"}`, map[string]string{"a": "b"}},
	} {
		body := `{"type":"about:blank","title":"Conflict","status":409,"code":"stock_conflict","detail":"none left","request_id":"r9",` +
			`"errors":[{"field":"qty","rule":"max","message":"too many"}],"extensions":` + tc.ext + "}"
		p := (&Result{Status: 409, Header: http.Header{}, Body: []byte(body)}).Problem()
		if p.Code != "stock_conflict" || p.Detail != "none left" || p.RequestID != "r9" || len(p.Errors) != 1 || p.Errors[0].Field != "qty" {
			t.Errorf("%s: %+v", tc.ext, p)
		}
		if !reflect.DeepEqual(p.Extensions, tc.want) {
			t.Errorf("%s: extensions %v, want %v", tc.ext, p.Extensions, tc.want)
		}
	}
}

func TestInvokeRateLimitAndLogs(t *testing.T) {
	var logs bytes.Buffer
	var events []RequestEvent
	var mu sync.Mutex
	srv := notesServer(t, nil, withRateLimit(0.001, 1),
		WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
		WithObserver(Observer{RequestEnd: func(_ context.Context, e RequestEvent) {
			mu.Lock()
			events = append(events, e)
			mu.Unlock()
		}}))
	ctx := t.Context()
	call := Call{Operation: "notes.special", Transport: "grpc"}
	// No network peer: not limited per IP.
	for range 3 {
		if r, _ := srv.Invoke(ctx, call); r.Status != 200 {
			t.Fatalf("internal call limited: %d", r.Status)
		}
	}
	// With a peer address, the limit per IP applies.
	call.RemoteAddr = "198.51.100.4:5000"
	if r, _ := srv.Invoke(ctx, call); r.Status != 200 {
		t.Fatalf("first: %d", r.Status)
	}
	r, _ := srv.Invoke(ctx, call)
	if p := r.Problem(); r.Status != 429 || p.RetryAfter <= 0 {
		t.Fatalf("second: %d %+v", r.Status, p)
	}
	if !strings.Contains(logs.String(), `"transport":"grpc"`) || !strings.Contains(logs.String(), `"ip":"198.51.100.4"`) {
		t.Fatalf("logs: %s", logs.String())
	}
	mu.Lock()
	if len(events) != 5 || events[0].Transport != "grpc" || events[0].Endpoint != "notes.special" {
		t.Fatalf("events: %+v", events)
	}
	mu.Unlock()

	// HTTP requests have no transport in logs or events.
	logs.Reset()
	do(srv.Handler(), "GET", "/special", nil)
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(logs.String(), "transport") || events[len(events)-1].Transport != "" {
		t.Fatalf("http logs: %s", logs.String())
	}
}

// TestInvokeRunsOnlyItsTarget checks the guards behind Invoke: the URL it
// builds can only reach the operation asked for, never another route, the
// health checks or the docs.
func TestInvokeRunsOnlyItsTarget(t *testing.T) {
	srv := notesServer(t, nil)
	for _, target := range []string{"/special", "/readyz", "/healthz"} {
		req, _ := http.NewRequestWithContext(context.WithValue(t.Context(), invocationKey{}, &invocation{target: "notes.get", internal: true}), "GET", "http://dovela.invoke"+target, nil)
		w := &resultWriter{header: http.Header{}, status: 200}
		srv.handler.ServeHTTP(w, req)
		if w.status != 404 || !bytes.Contains(w.body.Bytes(), []byte("route_not_found")) {
			t.Fatalf("%s through Invoke: %d %s", target, w.status, w.body.Bytes())
		}
	}
}

func TestReady(t *testing.T) {
	srv := notesServer(t, nil, WithHealthCheck("db", func(context.Context) error { return errors.New("down") }), WithHealthCheck("cache", func(context.Context) error { return nil }))
	if err := srv.Ready(t.Context()); err == nil || err.Error() != "db: down" {
		t.Fatalf("ready: %v", err)
	}
	if err := notesServer(t, nil).Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// fakeTransport serves until shut down, or fails at once.
type fakeTransport struct {
	fail     error
	stubborn bool // ignores Shutdown
	served   chan *Server
	stop     chan struct{}
	once     sync.Once
	shutdown bool
}

func newFakeTransport() *fakeTransport {
	return &fakeTransport{served: make(chan *Server, 1), stop: make(chan struct{})}
}

func (f *fakeTransport) Name() string { return "fake" }

func (f *fakeTransport) Serve(ctx context.Context, s *Server) error {
	f.served <- s
	if f.fail != nil {
		return f.fail
	}
	if f.stubborn {
		select {}
	}
	<-f.stop
	if ctx.Err() != nil {
		return errors.New("serve context canceled at shutdown")
	}
	return nil
}

func (f *fakeTransport) Shutdown(context.Context) error {
	f.shutdown = true
	f.once.Do(func() { close(f.stop) })
	return nil
}

func TestWithTransport(t *testing.T) {
	if _, err := New(App{Manifest: []byte(notesManifest), Routes: notesRoutes(nil)}, quiet(), withAPIKeys(testKey), WithTransport(nil)); err == nil {
		t.Fatal("nil transport accepted")
	}

	t.Run("stops with the server", func(t *testing.T) {
		ft := newFakeTransport()
		srv := notesServer(t, nil, WithTransport(ft))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- srv.ListenAndServe(ctx, "127.0.0.1:0") }()
		if got := <-ft.served; got != srv {
			t.Fatal("transport got another server")
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !ft.shutdown {
			t.Fatal("transport not shut down")
		}
	})

	t.Run("a failure stops everything", func(t *testing.T) {
		ft, other := newFakeTransport(), newFakeTransport()
		ft.fail = errors.New("port taken")
		srv := notesServer(t, nil, WithTransport(ft), WithTransport(other))
		err := srv.ListenAndServe(t.Context(), "127.0.0.1:0")
		if err == nil || !strings.Contains(err.Error(), "transport fake: port taken") {
			t.Fatalf("err %v", err)
		}
		if !other.shutdown {
			t.Fatal("the other transport kept running")
		}
	})

	t.Run("an HTTP failure stops the transports", func(t *testing.T) {
		ft := newFakeTransport()
		srv := notesServer(t, nil, WithTransport(ft))
		err := srv.ListenAndServe(t.Context(), "bad address")
		if err == nil || !ft.shutdown {
			t.Fatalf("err %v, shut down %v", err, ft.shutdown)
		}
	})

	t.Run("a transport that does not stop", func(t *testing.T) {
		ft := newFakeTransport()
		ft.stubborn = true
		srv := notesServer(t, nil, WithTransport(ft), withTimeouts(requestTimeouts{Shutdown: 50 * time.Millisecond}))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- srv.ListenAndServe(ctx, "127.0.0.1:0") }()
		<-ft.served
		cancel()
		if err := <-done; err == nil || !strings.Contains(err.Error(), "did not stop in time") {
			t.Fatalf("err %v", err)
		}
	})
}

// TestInvokeExactSlash: "{$}" is part of the pattern, not of the URL.
func TestInvokeExactSlash(t *testing.T) {
	m := `{"schema":1,"generator":"t","app":{"name":"N","version":"1.0.0","module":"x/y"},"security":{"api_key_header":"X-API-Key"},
	"endpoints":[{"id":"notes.root","method":"GET","path":"/notes/{id}/{$}","summary":"s","security":"none","status":200,
	"params":[{"name":"id","in":"path","field":"ID","schema":{"type":"string"},"required":true}]}]}`
	srv, err := New(App{Manifest: []byte(m), Routes: []Route{{ID: "notes.root", Method: "GET", Path: "/notes/{id}/{$}", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error {
			_, err := io.WriteString(w, `"`+r.PathValue("id")+`"`)
			return err
		}}}}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	r, err := srv.Invoke(t.Context(), Call{Operation: "notes.root", Path: map[string]string{"id": "a b"}})
	if err != nil || r.Status != 200 || string(r.Body) != `"a b"` {
		t.Errorf("%+v %v", r, err)
	}
}
