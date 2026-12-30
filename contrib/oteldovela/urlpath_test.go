package oteldovela

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/env"
	"github.com/LautaroTiamat/dovela/live"
)

// Config stays comparable: an application may compare two of them or use
// one as the key of a map.
var _ = map[Config]bool{}

func hasAttr(s sdktrace.ReadOnlySpan, key string) bool {
	for _, a := range s.Attributes() {
		if string(a.Key) == key {
			return true
		}
	}
	return false
}

// holds reports where the text shows in the spans: a name, an attribute, an
// event or the description of a status.
func holds(spans []sdktrace.ReadOnlySpan, text string) []string {
	var where []string
	for _, s := range spans {
		if strings.Contains(s.Name(), text) {
			where = append(where, "name of "+s.Name())
		}
		if strings.Contains(s.Status().Description, text) {
			where = append(where, "status of "+s.Name())
		}
		for _, a := range s.Attributes() {
			if strings.Contains(a.Value.String(), text) {
				where = append(where, string(a.Key)+" of "+s.Name())
			}
		}
		for _, e := range s.Events() {
			if strings.Contains(e.Name, text) {
				where = append(where, "event of "+s.Name())
			}
			for _, a := range e.Attributes {
				if strings.Contains(a.Value.String(), text) {
					where = append(where, string(a.Key)+" of an event of "+s.Name())
				}
			}
		}
	}
	return where
}

// requestSpans are the server spans among spans, in the order they ended.
func requestSpans(spans []sdktrace.ReadOnlySpan) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range spans {
		if s.SpanKind().String() == "server" {
			out = append(out, s)
		}
	}
	return out
}

func TestOmitURLPath(t *testing.T) {
	f := newFixture(t, Config{Propagator: Propagator("tracecontext"), SQLText: true, OmitURLPath: true})
	if code := f.get("/items/1", nil); code != 200 {
		t.Fatalf("status %d", code)
	}
	if code := f.get("/items/boom", nil); code != 500 {
		t.Fatalf("status %d", code)
	}
	if code := f.get("/customers/4521/invoices", nil); code != 404 {
		t.Fatalf("status %d", code)
	}
	spans := f.spans.Ended()
	for _, s := range spans {
		if hasAttr(s, "url.path") {
			t.Errorf("span %s has url.path = %q", s.Name(), attr(s, "url.path"))
		}
	}
	for _, path := range []string{"/items/1", "/items/boom", "/customers", "4521"} {
		if where := holds(spans, path); len(where) > 0 {
			t.Errorf("%s is in the spans: %v", path, where)
		}
	}
	reqs := requestSpans(spans)
	if len(reqs) != 3 {
		t.Fatalf("%d request spans", len(reqs))
	}
	// Everything else of the span stays: its name, the route pattern, the
	// scheme, the method and the status.
	for i, want := range []map[string]string{
		{"http.route": "/items/{id}", "http.response.status_code": "200", "dovela.endpoint": "items.get"},
		{"http.route": "/items/{id}", "http.response.status_code": "500", "dovela.endpoint": "items.get", "error.type": "internal_error"},
		{"http.response.status_code": "404"},
	} {
		s := reqs[i]
		want["http.request.method"], want["url.scheme"] = "GET", "http"
		for k, v := range want {
			if got := attr(s, k); got != v {
				t.Errorf("request %d: %s = %q, want %q", i, k, got, v)
			}
		}
		name := "GET"
		if want["http.route"] != "" {
			name = "GET /items/{id}"
		}
		if s.Name() != name {
			t.Errorf("request %d: name %q, want %q", i, s.Name(), name)
		}
	}
	// A request that matched no route has no path of any kind.
	if s := reqs[2]; hasAttr(s, "http.route") || hasAttr(s, "dovela.endpoint") {
		t.Errorf("the span of a request without a route: %v", s.Attributes())
	}
	// The logs are the application's and keep the path, with the trace ID.
	if logs := f.logs.String(); !strings.Contains(logs, `"path":"/items/1"`) || !strings.Contains(logs, `"trace_id":"`+reqs[0].SpanContext().TraceID().String()+`"`) {
		t.Errorf("the access log changed: %s", logs)
	}
}

// Without the option the path is exported as in v1.2.0, cut at 512 bytes,
// by NewObserver and by Setup with settings built in code or loaded.
func TestURLPathIsExportedByDefault(t *testing.T) {
	long := "/items/" + strings.Repeat("a", 600)
	check := func(name string, spans []sdktrace.ReadOnlySpan) {
		t.Helper()
		reqs := requestSpans(spans)
		if len(reqs) != 3 {
			t.Fatalf("%s: %d request spans", name, len(reqs))
		}
		for i, want := range []string{"/items/1", long[:512] + "…", "/customers/4521/invoices"} {
			if got := attr(reqs[i], "url.path"); got != want {
				t.Errorf("%s: url.path = %q, want %q", name, got, want)
			}
			if a := reqs[i].Attributes(); len(a) < 3 || a[0].Key != "http.request.method" || a[1].Key != "url.path" || a[2].Key != "url.scheme" {
				t.Errorf("%s: the first attributes are %v", name, a)
			}
		}
	}
	f := newFixture(t, Config{})
	for _, target := range []string{"/items/1", long, "/customers/4521/invoices"} {
		f.get(target, nil)
	}
	check("zero Config", f.spans.Ended())

	var loaded struct{ Telemetry Settings }
	if err := env.Load(&loaded, env.WithLookup(func(string) (string, bool) { return "", false })); err != nil {
		t.Fatal(err)
	}
	if loaded.Telemetry.OmitURLPath {
		t.Fatal("OTEL_DOVELA_OMIT_URL_PATH is on by default")
	}
	for name, s := range map[string]Settings{"settings built in code": {}, "settings loaded": loaded.Telemetry} {
		svc, spans := setupTraces(t, s)
		for _, target := range []string{"/items/1", long, "/customers/4521/invoices"} {
			served(t, svc, target, nil, nil)
		}
		check(name, spans.Ended())
	}
}

func TestOmitURLPathFromTheEnvironment(t *testing.T) {
	var cfg struct{ Telemetry Settings }
	vars := map[string]string{"OTEL_DOVELA_OMIT_URL_PATH": "true"}
	if err := env.Load(&cfg, env.WithLookup(func(k string) (string, bool) { v, ok := vars[k]; return v, ok })); err != nil {
		t.Fatal(err)
	}
	if !cfg.Telemetry.OmitURLPath {
		t.Fatal("OTEL_DOVELA_OMIT_URL_PATH=true was not read")
	}
	if err := cfg.Telemetry.Check(dovela.Settings{}); err != nil {
		t.Fatal(err)
	}
	svc, spans := setupTraces(t, cfg.Telemetry)
	if code := served(t, svc, "/items/1", nil, nil); code != 200 {
		t.Fatalf("status %d", code)
	}
	served(t, svc, "/customers/4521/invoices", nil, nil)
	reqs := requestSpans(spans.Ended())
	if len(reqs) != 2 {
		t.Fatalf("%d request spans", len(reqs))
	}
	for _, s := range reqs {
		if hasAttr(s, "url.path") {
			t.Errorf("span %s has url.path = %q", s.Name(), attr(s, "url.path"))
		}
	}
	if reqs[0].Name() != "GET /items/{id}" || attr(reqs[0], "http.route") != "/items/{id}" || attr(reqs[0], "url.scheme") != "http" {
		t.Errorf("the span lost more than its path: %s %v", reqs[0].Name(), reqs[0].Attributes())
	}
	if where := holds(spans.Ended(), "/items/1"); len(where) > 0 {
		t.Errorf("the path is in the spans: %v", where)
	}
	if where := holds(spans.Ended(), "4521"); len(where) > 0 {
		t.Errorf("the path is in the spans: %v", where)
	}
}

// Calls of other transports reach the observer as requests whose path holds
// the path parameters: the option covers them too.
func TestOmitURLPathOtherTransports(t *testing.T) {
	for _, omit := range []bool{false, true} {
		f := newFixture(t, Config{OmitURLPath: omit})
		res, err := f.srv.Invoke(t.Context(), dovela.Call{Operation: "items.get", Path: map[string]string{"id": "1"}, Transport: "grpc",
			Header: http.Header{"X-Api-Key": {testKey}}})
		if err != nil || res.Status != 200 {
			t.Fatalf("invoke: %v %v", res, err)
		}
		reqs := requestSpans(f.spans.Ended())
		if len(reqs) != 1 || attr(reqs[0], "dovela.transport") != "grpc" || attr(reqs[0], "http.route") != "/items/{id}" || reqs[0].Name() != "GET /items/{id}" {
			t.Fatalf("omit %v: request spans %v", omit, reqs)
		}
		if got := attr(reqs[0], "url.path"); hasAttr(reqs[0], "url.path") == omit || !omit && got != "/items/1" {
			t.Errorf("omit %v: url.path = %q", omit, got)
		}
		if where := holds(f.spans.Ended(), "/items/1"); omit && len(where) > 0 {
			t.Errorf("the path is in the spans: %v", where)
		}
	}
}

// The metrics never held the path, with the option or without it.
func TestMetricsHoldNoPath(t *testing.T) {
	for _, omit := range []bool{false, true} {
		f := newFixture(t, Config{OmitURLPath: omit})
		f.get("/items/1", nil)
		f.get("/customers/4521/invoices", nil)
		var rm metricdata.ResourceMetrics
		if err := f.reader.Collect(context.Background(), &rm); err != nil {
			t.Fatal(err)
		}
		points := 0
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				var sets []string
				switch d := m.Data.(type) {
				case metricdata.Histogram[float64]:
					for _, dp := range d.DataPoints {
						sets = append(sets, dp.Attributes.Encoded(nil))
					}
				case metricdata.Sum[int64]:
					for _, dp := range d.DataPoints {
						sets = append(sets, dp.Attributes.Encoded(nil))
					}
				default:
					t.Fatalf("metric %s is a %T", m.Name, m.Data)
				}
				for _, set := range sets {
					points++
					if strings.Contains(set, "/items/1") || strings.Contains(set, "4521") || strings.Contains(set, "url.path") {
						t.Errorf("omit %v: metric %s has %s", omit, m.Name, set)
					}
				}
			}
		}
		if points < 4 {
			t.Errorf("omit %v: %d data points", omit, points)
		}
	}
}

// pathSampler notes what a sampler of the application is given.
type pathSampler struct {
	seen *[]sdktrace.SamplingParameters
}

func (s pathSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	*s.seen = append(*s.seen, p)
	return sdktrace.AlwaysSample().ShouldSample(p)
}

func (pathSampler) Description() string { return "pathSampler" }

// The sampler sees the request before anything else does: without the option
// it gets the path as in v1.2.0, with it no path at all.
func TestOmitURLPathSampler(t *testing.T) {
	for _, omit := range []bool{false, true} {
		var seen []sdktrace.SamplingParameters
		tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(pathSampler{&seen}))
		f := newFixture(t, Config{TracerProvider: tp, OmitURLPath: omit})
		if code := f.get("/items/1", nil); code != 200 {
			t.Fatalf("status %d", code)
		}
		if len(seen) == 0 || seen[0].Name != "GET" || seen[0].Kind.String() != "server" {
			t.Fatalf("omit %v: the sampler saw %+v", omit, seen)
		}
		path := ""
		for _, p := range seen {
			if strings.Contains(p.Name, "/items/1") {
				t.Errorf("omit %v: the sampler got the path in the name %q", omit, p.Name)
			}
			for _, a := range p.Attributes {
				if strings.Contains(a.Value.String(), "/items/1") {
					path += string(a.Key)
				}
			}
		}
		if want := map[bool]string{false: "url.path", true: ""}[omit]; path != want {
			t.Errorf("omit %v: the sampler got the path in %q, want %q", omit, path, want)
		}
	}
}

const liveManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "items.watch", "method": "GET", "path": "/items/{id}/events", "summary": "Sends the changes of one item.", "security": "none", "status": 200, "stream": true,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}]},
    {"id": "items.desk", "method": "GET", "path": "/items/{id}/desk", "summary": "Talks about one item.", "security": "none", "status": 101, "stream": true, "message": {"name": "Change"},
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}]}
  ],
  "schemas": [{"name": "Change", "type": "object", "properties": [{"name": "n", "type": "integer"}]}]
}`

type change struct {
	N int `json:"n"`
}

// pipe is the connection of a WebSocket client, without the protocol.
type pipe struct {
	in     chan string // closed when the client leaves
	out    chan string
	closed chan struct{}
	once   sync.Once
}

func (c *pipe) Read(context.Context) ([]byte, error) {
	select {
	case m, ok := <-c.in:
		if !ok {
			return nil, errors.New("the client left")
		}
		return []byte(m), nil
	case <-c.closed:
		return nil, errors.New("closed")
	}
}

func (c *pipe) Write(_ context.Context, m []byte) error {
	c.out <- string(m)
	return nil
}

func (c *pipe) Ping(context.Context) error { return nil }

func (c *pipe) Close(int, string) error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

// pipes opens a pipe for each WebSocket, as contrib/wsdovela opens a
// connection.
type pipes chan *pipe

func (u pipes) Upgrade(w http.ResponseWriter, _ *http.Request, _ string) (dovela.WebSocketConn, error) {
	w.WriteHeader(http.StatusSwitchingProtocols)
	c := &pipe{in: make(chan string), out: make(chan string, 100), closed: make(chan struct{})}
	u <- c
	return c, nil
}

// An event stream and a WebSocket are requests whose path holds the path
// parameters, and each message of a WebSocket is one more with the path of
// its connection: the option covers the three spans.
func TestOmitURLPathStreams(t *testing.T) {
	for _, omit := range []bool{false, true} {
		spans, reader := tracetest.NewSpanRecorder(), sdkmetric.NewManualReader()
		obs, err := NewObserver(Config{
			TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)),
			MeterProvider:  sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
			OmitURLPath:    omit,
		})
		if err != nil {
			t.Fatal(err)
		}
		received := make(chan string, 1)
		opened := make(pipes, 1)
		st := testSettings(testKey)
		st.HTTP.RateLimitRPS = 0
		srv, err := dovela.New(dovela.App{Manifest: []byte(liveManifest), OpenAPI: []byte(`{}`), Routes: []dovela.Route{
			{ID: "items.watch", Method: "GET", Path: "/items/{id}/events", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
				id := r.PathValue("id")
				return dovela.ServeEvents(w, r, live.Events[change](func(yield func(live.Event[change], error) bool) {
					_ = yield(live.Event[change]{Name: "item-" + id, Data: change{N: 1}}, nil)
				}))
			}},
			{ID: "items.desk", Method: "GET", Path: "/items/{id}/desk", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
				id := r.PathValue("id")
				return dovela.ServeSocket(w, r, "Desk message", live.Socket[change, change]{
					Receive: func(context.Context, change) error { received <- id; return nil },
				}, func(_ *http.Request, message []byte, in *change) error { return json.Unmarshal(message, in) })
			}},
		}}, append(st.Options(), dovela.WithLogger(quiet), dovela.WithObserver(obs), dovela.WithWebSockets(opened, dovela.WebSocketOptions{}))...)
		if err != nil {
			t.Fatal(err)
		}

		// The event stream, over a real connection.
		ts := httptest.NewServer(srv.Handler())
		resp, err := http.Get(ts.URL + "/items/4521/events")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || !strings.Contains(string(body), "event: item-4521\ndata: {\"n\":1}\n") {
			t.Fatalf("omit %v: the stream sent %d %q: %v", omit, resp.StatusCode, body, err)
		}

		// The WebSocket: one message, answered, and the client leaves.
		done := make(chan int, 1)
		go func() {
			r := httptest.NewRequest("GET", "/items/4521/desk", http.NoBody)
			for k, v := range map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="} {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, r)
			done <- w.Code
		}()
		var c *pipe
		select {
		case c = <-opened:
		case code := <-done:
			t.Fatalf("omit %v: the WebSocket was not opened: %d", omit, code)
		case <-time.After(10 * time.Second):
			t.Fatalf("omit %v: the WebSocket was not opened", omit)
		}
		c.in <- `{"id":"m1","data":{"n":7}}`
		select {
		case answer := <-c.out:
			if !strings.Contains(answer, `"dovela.ok"`) || <-received != "4521" {
				t.Fatalf("omit %v: the message was answered %s", omit, answer)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("omit %v: the message was not answered", omit)
		}
		close(c.in)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("omit %v: the WebSocket did not end", omit)
		}
		ts.CloseClientConnections()
		ts.Close()

		// Three requests: the stream, the WebSocket and its message.
		var reqs []sdktrace.ReadOnlySpan
		for range 5000 {
			if reqs = requestSpans(spans.Ended()); len(reqs) == 3 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		paths := map[string]int{}
		for _, s := range reqs {
			name := s.Name()
			if attr(s, "dovela.transport") == "websocket" {
				name += " message"
			}
			paths[name+" "+attr(s, "url.path")]++
			if hasAttr(s, "url.path") == omit {
				t.Errorf("omit %v: span %s has url.path = %q", omit, s.Name(), attr(s, "url.path"))
			}
			if attr(s, "http.route") == "" || attr(s, "url.scheme") != "http" {
				t.Errorf("omit %v: the span lost more than its path: %s %v", omit, s.Name(), s.Attributes())
			}
		}
		want := map[string]int{"GET /items/{id}/events /items/4521/events": 1, "GET /items/{id}/desk /items/4521/desk": 1, "GET /items/{id}/desk message /items/4521/desk": 1}
		if omit {
			want = map[string]int{"GET /items/{id}/events ": 1, "GET /items/{id}/desk ": 1, "GET /items/{id}/desk message ": 1}
		}
		if len(reqs) != 3 || len(paths) != 3 {
			t.Fatalf("omit %v: request spans %v", omit, paths)
		}
		for k, n := range want {
			if paths[k] != n {
				t.Errorf("omit %v: request spans %v, want %v", omit, paths, want)
			}
		}
		if where := holds(spans.Ended(), "4521"); omit && len(where) > 0 {
			t.Errorf("the path is in the spans: %v", where)
		}

		// The stream metrics hold the route pattern with the option or
		// without it.
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &rm); err != nil {
			t.Fatal(err)
		}
		streams := 0
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				var sets []string
				switch d := m.Data.(type) {
				case metricdata.Histogram[float64]:
					for _, dp := range d.DataPoints {
						sets = append(sets, dp.Attributes.Encoded(nil))
					}
				case metricdata.Sum[int64]:
					for _, dp := range d.DataPoints {
						sets = append(sets, dp.Attributes.Encoded(nil))
					}
				default:
					t.Fatalf("metric %s is a %T", m.Name, m.Data)
				}
				for _, set := range sets {
					if strings.HasPrefix(m.Name, "dovela.stream.") {
						streams++
					}
					if strings.Contains(set, "4521") || strings.Contains(set, "url.path") {
						t.Errorf("omit %v: metric %s has %s", omit, m.Name, set)
					}
				}
			}
		}
		if streams == 0 {
			t.Errorf("omit %v: no stream metrics", omit)
		}
	}
}
