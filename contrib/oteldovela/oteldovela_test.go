package oteldovela

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
	strace "github.com/LautaroTiamat/dovela/trace"
)

const testKey = "test-api-key-0123456789abcdef"

var errItemNotFound = fault.NotFound("item_not_found", "The item does not exist.")

// errItemsOff is the answer of a deployment that does not offer items.
var errItemsOff = fault.NotImplemented("items_off", "Items are not offered here.")

const manifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "items.get", "method": "GET", "path": "/items/{id}", "summary": "Returns one item.", "security": "apikey", "status": 200,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}]}
  ]
}`

// handle plays generated code and an application: a handler span, a port
// span and a statement recorded by a database integration.
func handle(w http.ResponseWriter, r *http.Request) error {
	ctx, h := strace.Start(r.Context(), strace.LayerInbound, "ItemHandler.Get")
	err := func() error {
		ctx, p := strace.Start(ctx, strace.LayerOutbound, "ItemRepository.Get")
		p.Set("item", r.PathValue("id"))
		started := time.Now()
		strace.RecordQuery(ctx, strace.Query{
			SQL: "SELECT * FROM items WHERE id = @p1", Args: []any{"secret-value"}, Rows: 1,
			Started: started, Duration: time.Millisecond, Operation: "select", Tables: []string{"items"}, System: "sqlserver",
			Columns: []string{"id"}, Values: [][]any{{"secret-value"}},
		})
		var err error
		switch r.PathValue("id") {
		case "1":
		case "off":
			err = errItemsOff
		case "boom":
			err = errors.New("connection reset")
		default:
			err = errItemNotFound
		}
		p.End(err)
		return err
	}()
	h.End(err)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, `{"id":1}`)
	return err
}

type fixture struct {
	srv    *dovela.Server
	h      http.Handler
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
	logs   *bytes.Buffer
}

func newFixture(t *testing.T, cfg Config) fixture {
	t.Helper()
	spans := tracetest.NewSpanRecorder()
	reader := sdkmetric.NewManualReader()
	if cfg.TracerProvider == nil {
		cfg.TracerProvider = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	}
	if cfg.MeterProvider == nil {
		cfg.MeterProvider = sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	}
	obs, err := NewObserver(cfg)
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	log := slog.New(LogHandler(slog.NewJSONHandler(logs, nil)))
	srv, err := dovela.New(dovela.App{Manifest: []byte(manifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`),
		Routes: []dovela.Route{{ID: "items.get", Method: "GET", Path: "/items/{id}", Security: "apikey", Handle: handle}}},
		append(testSettings(testKey).Options(), dovela.WithLogger(log), dovela.WithObserver(obs))...)
	if err != nil {
		t.Fatal(err)
	}
	return fixture{srv: srv, h: srv.Handler(), spans: spans, reader: reader, logs: logs}
}

func (f fixture) get(target string, header map[string]string) int {
	r := httptest.NewRequest("GET", target, nil)
	r.Header.Set("X-API-Key", testKey)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w.Code
}

func byName(spans []sdktrace.ReadOnlySpan) map[string]sdktrace.ReadOnlySpan {
	m := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans {
		m[s.Name()] = s
	}
	return m
}

func attr(s sdktrace.ReadOnlySpan, key string) string {
	for _, a := range s.Attributes() {
		if string(a.Key) == key {
			return a.Value.String()
		}
	}
	return ""
}

func TestTrace(t *testing.T) {
	f := newFixture(t, Config{Propagator: Propagator("tracecontext"), SQLText: true})
	if code := f.get("/items/1", nil); code != 200 {
		t.Fatalf("status %d", code)
	}
	spans := byName(f.spans.Ended())
	server, handler, repo, db := spans["GET /items/{id}"], spans["ItemHandler.Get"], spans["ItemRepository.Get"], spans["SELECT items"]
	if server == nil || handler == nil || repo == nil || db == nil {
		t.Fatalf("spans: %v", keys(spans))
	}
	if server.SpanKind() != oteltrace.SpanKindServer || handler.SpanKind() != oteltrace.SpanKindInternal || db.SpanKind() != oteltrace.SpanKindClient {
		t.Error("span kinds")
	}
	if handler.Parent().SpanID() != server.SpanContext().SpanID() || repo.Parent().SpanID() != handler.SpanContext().SpanID() ||
		db.Parent().SpanID() != repo.SpanContext().SpanID() {
		t.Error("the spans are not nested server → handler → port → SQL")
	}
	for k, want := range map[string]string{"http.request.method": "GET", "http.route": "/items/{id}", "http.response.status_code": "200",
		"url.path": "/items/1", "dovela.endpoint": "items.get"} {
		if got := attr(server, k); got != want {
			t.Errorf("server %s = %q, want %q", k, got, want)
		}
	}
	if attr(server, "dovela.request_id") == "" || attr(repo, "dovela.layer") != "outbound" || attr(repo, "item") != "1" {
		t.Error("span attributes")
	}
	for k, want := range map[string]string{"db.system.name": "microsoft.sql_server", "db.operation.name": "SELECT",
		"db.collection.name": "items", "db.query.text": "SELECT * FROM items WHERE id = @p1", "db.response.returned_rows": "1"} {
		if got := attr(db, k); got != want {
			t.Errorf("SQL %s = %q, want %q", k, got, want)
		}
	}
	for _, s := range f.spans.Ended() {
		for _, a := range s.Attributes() {
			if strings.Contains(a.Value.String(), "secret-value") {
				t.Errorf("a value reached span %s: %s", s.Name(), a.Key)
			}
		}
	}
	if d := db.EndTime().Sub(db.StartTime()); d != time.Millisecond {
		t.Errorf("SQL span duration %v", d)
	}
	if !strings.Contains(f.logs.String(), `"trace_id":"`+server.SpanContext().TraceID().String()+`"`) {
		t.Errorf("the access log does not carry the trace ID: %s", f.logs.String())
	}
}

func TestTraceErrors(t *testing.T) {
	f := newFixture(t, Config{})
	f.get("/items/7", nil)
	spans := byName(f.spans.Ended())
	if s := spans["GET /items/{id}"]; s.Status().Code.String() == "Error" || attr(s, "dovela.error.code") != "item_not_found" {
		t.Errorf("a 404 is an expected outcome, not a failure: %v %q", s.Status(), attr(s, "dovela.error.code"))
	}
	if s := spans["ItemRepository.Get"]; s.Status().Code.String() == "Error" || attr(s, "dovela.error.code") != "item_not_found" {
		t.Errorf("port span of a domain error: %v", s.Status())
	}

	f = newFixture(t, Config{})
	f.get("/items/boom", nil)
	spans = byName(f.spans.Ended())
	s := spans["GET /items/{id}"]
	if s.Status().Code.String() != "Error" || attr(s, "error.type") != "internal_error" || attr(s, "http.response.status_code") != "500" {
		t.Errorf("a 500: %v %q", s.Status(), attr(s, "error.type"))
	}
	if r := spans["ItemRepository.Get"]; r.Status().Code.String() != "Error" || r.Status().Description != "internal" {
		t.Errorf("port span of an unexpected error: %v", r.Status())
	}
}

// A 501 marks the request span as failed, as the HTTP conventions require,
// with its code as error.type. The handler and port spans that returned the
// fault.NotImplemented error are not failed: the application answered.
func TestTraceNotImplemented(t *testing.T) {
	f := newFixture(t, Config{})
	if code := f.get("/items/off", nil); code != 501 {
		t.Fatalf("status %d", code)
	}
	spans := byName(f.spans.Ended())
	s := spans["GET /items/{id}"]
	if s == nil {
		t.Fatalf("spans: %v", keys(spans))
	}
	if s.Status().Code.String() != "Error" || attr(s, "error.type") != "items_off" || attr(s, "http.response.status_code") != "501" || attr(s, "dovela.error.code") != "items_off" {
		t.Errorf("request span of a 501: %v error.type=%q", s.Status(), attr(s, "error.type"))
	}
	for _, name := range []string{"ItemHandler.Get", "ItemRepository.Get"} {
		sp := spans[name]
		if sp == nil {
			t.Fatalf("no span %s", name)
		}
		if sp.Status().Code.String() == "Error" || attr(sp, "error.type") != "" || attr(sp, "dovela.error.code") != "items_off" {
			t.Errorf("%s span of a 501: %v error.type=%q", name, sp.Status(), attr(sp, "error.type"))
		}
	}
}

func TestPropagation(t *testing.T) {
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	f := newFixture(t, Config{Propagator: Propagator("tracecontext")})
	f.get("/items/1", map[string]string{"traceparent": parent})
	s := byName(f.spans.Ended())["GET /items/{id}"]
	if s.SpanContext().TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" || s.Parent().SpanID().String() != "00f067aa0ba902b7" {
		t.Errorf("the caller's trace was not continued: %s", s.SpanContext().TraceID())
	}

	f = newFixture(t, Config{Propagator: Propagator("none")})
	f.get("/items/1", map[string]string{"traceparent": parent})
	s = byName(f.spans.Ended())["GET /items/{id}"]
	if s.SpanContext().TraceID().String() == "4bf92f3577b34da6a3ce929d0e0e4736" || s.Parent().IsValid() {
		t.Error("propagation off still continued the caller's trace")
	}
}

func TestMetrics(t *testing.T) {
	f := newFixture(t, Config{})
	f.get("/items/1", nil)
	f.get("/items/7", nil)
	var rm metricdata.ResourceMetrics
	if err := f.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]metricdata.Metrics{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			got[m.Name] = m
		}
	}
	hist := got["http.server.request.duration"].Data.(metricdata.Histogram[float64])
	statuses := map[string]uint64{}
	for _, dp := range hist.DataPoints {
		st, _ := dp.Attributes.Value("http.response.status_code")
		route, _ := dp.Attributes.Value("http.route")
		if route.AsString() != "/items/{id}" {
			t.Errorf("route %q", route.AsString())
		}
		statuses[st.String()] += dp.Count
	}
	if statuses["200"] != 1 || statuses["404"] != 1 {
		t.Errorf("requests by status: %v", statuses)
	}
	active := got["http.server.active_requests"].Data.(metricdata.Sum[int64])
	for _, dp := range active.DataPoints {
		if dp.Value != 0 {
			t.Errorf("active requests after the requests: %d", dp.Value)
		}
	}
	if ops := got["dovela.operation.duration"].Data.(metricdata.Histogram[float64]); len(ops.DataPoints) < 2 {
		t.Errorf("operation datapoints: %d", len(ops.DataPoints))
	}
	db := got["db.client.operation.duration"].Data.(metricdata.Histogram[float64])
	if len(db.DataPoints) != 1 || db.DataPoints[0].Count != 2 {
		t.Errorf("db datapoints: %+v", db.DataPoints)
	}
}

func TestMetricsOnlyAndTracesOnly(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	obs, err := NewObserver(Config{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))})
	if err != nil || obs.RequestStart == nil {
		t.Fatalf("metrics only: %v", err)
	}
	spans := tracetest.NewSpanRecorder()
	obs, err = NewObserver(Config{TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))})
	if err != nil || obs.Spans == nil {
		t.Fatalf("traces only: %v", err)
	}
	if obs, _ := NewObserver(Config{}); obs.RequestStart != nil || obs.Spans != nil {
		t.Error("an observer with nothing to export")
	}
}

type stats sql.DBStats

func (s stats) Stats() sql.DBStats { return sql.DBStats(s) }

func TestObservePool(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	tel := &Telemetry{meter: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter(scope)}
	if err := tel.ObservePool("main", stats{MaxOpenConnections: 20, InUse: 3, Idle: 5, WaitCount: 2, WaitDuration: time.Second}); err != nil {
		t.Fatal(err)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	values := map[string]int64{}
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if sum, ok := m.Data.(metricdata.Sum[int64]); ok {
			for _, dp := range sum.DataPoints {
				state, _ := dp.Attributes.Value("db.client.connection.state")
				values[m.Name+"/"+state.AsString()] = dp.Value
			}
		}
	}
	if values["db.client.connection.count/used"] != 3 || values["db.client.connection.count/idle"] != 5 ||
		values["db.client.connection.max/"] != 20 || values["db.client.connection.waits/"] != 2 {
		t.Errorf("pool metrics: %v", values)
	}
	var off *Telemetry
	if err := off.ObservePool("main", stats{}); err != nil || off.Enabled() {
		t.Error("a nil Telemetry does nothing")
	}
}

func service(t *testing.T) *dovela.Service {
	t.Helper()
	t.Setenv("APP_NAME", "items")
	t.Setenv("APP_VERSION", "1.2.3")
	t.Setenv("APP_ENV", "test")
	t.Setenv("DOCS_ENABLED", "false")
	t.Setenv("API_KEYS", testKey)
	st, err := dovela.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	return dovela.NewService(context.Background(), st, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestSetupOff(t *testing.T) {
	svc := service(t)
	tel, err := Setup(svc, Settings{})
	if err != nil || tel == nil || tel.Enabled() {
		t.Fatalf("off: %v %v", tel, err)
	}
	if n := len(svc.Options()); n != len(service(t).Options()) {
		t.Error("Setup registered options while off")
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestSetupPrometheus(t *testing.T) {
	svc := service(t)
	port := freePort(t)
	tel, err := Setup(svc, Settings{Metrics: "prometheus", PrometheusHost: "127.0.0.1", PrometheusPort: port})
	if err != nil || !tel.Enabled() {
		t.Fatalf("setup: %v", err)
	}
	srv, err := dovela.New(dovela.App{Manifest: []byte(manifest), OpenAPI: []byte(`{}`),
		Routes: []dovela.Route{{ID: "items.get", Method: "GET", Path: "/items/{id}", Security: "apikey", Handle: handle}}},
		svc.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/items/1", nil)
	r.Header.Set("X-API-Key", testKey)
	srv.Handler().ServeHTTP(httptest.NewRecorder(), r)

	url := "http://127.0.0.1:" + strconv.Itoa(port) + "/metrics"
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	for _, want := range []string{"http_server_request_duration_seconds_bucket", `http_route="/items/{id}"`,
		"db_client_operation_duration_seconds", `service_name="items"`, "go_memory_used_bytes",
		"dovela_memory_bodies_bytes", "dovela_memory_refused_total"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("/metrics lacks %s", want)
		}
	}
	if res, err := http.Post(url, "text/plain", nil); err == nil {
		if res.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST /metrics: %d", res.StatusCode)
		}
		res.Body.Close()
	}
	if err := svc.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := http.Get(url); err == nil {
		t.Error("the metrics server survived the stop")
	}
}

func TestSetupPortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, err = Setup(service(t), Settings{Metrics: "prometheus", PrometheusHost: "127.0.0.1", PrometheusPort: ln.Addr().(*net.TCPAddr).Port})
	if err == nil {
		t.Error("a port in use did not fail the start")
	}
}

func TestSetupTracesWrapsTheLogger(t *testing.T) {
	svc := service(t)
	before := svc.Logger
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
	tel, err := Setup(svc, Settings{Traces: "otlp"})
	if err != nil || !tel.Enabled() {
		t.Fatalf("setup: %v", err)
	}
	if svc.Logger == before {
		t.Error("the logger does not add trace IDs")
	}
	_ = svc.Stop() // nothing listens at the endpoint: flushing may fail, but it must return
}

func TestCheck(t *testing.T) {
	st := dovela.Settings{}
	st.HTTP.Port = 9464
	for _, s := range []Settings{
		{Propagators: []string{"xray"}},
		{Propagators: []string{"none", "baggage"}},
		{Metrics: "prometheus", PrometheusPort: 9464},
	} {
		if err := s.Check(st); err == nil {
			t.Errorf("%+v passed", s)
		}
	}
	st.Language = "es"
	if err := (Settings{Propagators: []string{"xray"}}).Check(st); err == nil || !strings.Contains(err.Error(), "no es válido") {
		t.Errorf("Spanish: %v", err)
	}
	if err := (Settings{Propagators: []string{"tracecontext", "baggage"}, Metrics: "prometheus", PrometheusPort: 9464}).Check(dovela.Settings{}); err != nil {
		t.Error(err)
	}
}

func TestLogHandlerWithoutSpan(t *testing.T) {
	var b bytes.Buffer
	log := slog.New(LogHandler(slog.NewJSONHandler(&b, nil))).With("a", 1).WithGroup("g")
	log.InfoContext(context.Background(), "hello", "b", 2)
	if strings.Contains(b.String(), "trace_id") || !strings.Contains(b.String(), `"g":{"b":2}`) {
		t.Errorf("log: %s", b.String())
	}
}

func keys(m map[string]sdktrace.ReadOnlySpan) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestCircuitChange(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	reader := sdkmetric.NewManualReader()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	obs, err := NewObserver(Config{TracerProvider: tp, MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))})
	if err != nil || obs.CircuitChange == nil {
		t.Fatalf("observer: %v", err)
	}
	ctx, span := tp.Tracer("test").Start(context.Background(), "ItemRepository.Get")
	obs.CircuitChange(ctx, dovela.CircuitEvent{Port: "ItemRepository", From: "closed", To: "open", Calls: 20, Failures: 12})
	obs.CircuitChange(context.Background(), dovela.CircuitEvent{Port: "ItemRepository", From: "open", To: "half_open"})
	span.End()

	ev := spans.Ended()[0].Events()
	if len(ev) != 1 || ev[0].Name != "circuit_breaker.state_change" {
		t.Fatalf("events = %+v", ev)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "dovela.circuit.transitions" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				to, _ := dp.Attributes.Value("dovela.circuit.state")
				port, _ := dp.Attributes.Value("dovela.port")
				counts[port.AsString()+" "+to.AsString()] += dp.Value
			}
		}
	}
	if counts["ItemRepository open"] != 1 || counts["ItemRepository half_open"] != 1 {
		t.Errorf("transitions = %v", counts)
	}
}

// The streams are counted on their own, and stay out of the durations.
func TestStreamMetrics(t *testing.T) {
	spans, reader := tracetest.NewSpanRecorder(), sdkmetric.NewManualReader()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	obs, err := NewObserver(Config{TracerProvider: tp, MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))})
	if err != nil {
		t.Fatal(err)
	}
	start := dovela.StreamEvent{Route: "/items/events", Endpoint: "items.watch"}
	end := start
	end.Events, end.Reason = 7, "shutdown"
	socket := end
	socket.Socket, socket.Messages = true, 3
	for i := range 3 {
		ctx := obs.RequestStart(httptest.NewRequest("GET", "/items/events", nil))
		obs.StreamStart(ctx, start)
		if i > 0 {
			obs.StreamEnd(ctx, []dovela.StreamEvent{end, end, socket}[i])
			obs.RequestEnd(ctx, dovela.RequestEvent{Method: "GET", Route: "/items/events", Status: 200, Duration: time.Hour, Stream: true})
		}
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == "http.server.request.duration" {
				t.Error("a stream in the request durations")
			}
			if s, ok := m.Data.(metricdata.Sum[int64]); ok {
				for _, dp := range s.DataPoints {
					reason, _ := dp.Attributes.Value("dovela.stream.end")
					got[m.Name+" "+reason.AsString()] += dp.Value
				}
			}
		}
	}
	if got["dovela.stream.open "] != 1 || got["dovela.stream.ended shutdown"] != 2 || got["dovela.stream.events "] != 14 || got["dovela.stream.messages "] != 3 || got["http.server.active_requests "] != 1 {
		t.Error(got)
	}
	if s := spans.Ended(); len(s) != 2 || !slices.Contains(s[0].Attributes(), attribute.Int64("dovela.stream.events", 7)) || !slices.Contains(s[1].Attributes(), attribute.Int64("dovela.stream.messages", 3)) {
		t.Error(s)
	}
}

func TestOtherTransports(t *testing.T) {
	f := newFixture(t, Config{Propagator: Propagator("tracecontext")})
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	res, err := f.srv.Invoke(t.Context(), dovela.Call{Operation: "items.get", Path: map[string]string{"id": "1"}, Transport: "grpc",
		Header: http.Header{"X-Api-Key": {testKey}, "Traceparent": {parent}}})
	if err != nil || res.Status != 200 {
		t.Fatalf("invoke: %v %v", res, err)
	}
	if code := f.get("/items/1", nil); code != 200 {
		t.Fatalf("status %d", code)
	}
	var grpcSpan, httpSpan sdktrace.ReadOnlySpan
	for _, s := range f.spans.Ended() {
		if s.Name() != "GET /items/{id}" {
			continue
		}
		if attr(s, "dovela.transport") == "grpc" {
			grpcSpan = s
		} else {
			httpSpan = s
		}
	}
	if grpcSpan == nil || httpSpan == nil {
		t.Fatal("missing server spans")
	}
	if grpcSpan.SpanContext().TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("the caller's trace was not continued: %s", grpcSpan.SpanContext().TraceID())
	}
	var rm metricdata.ResourceMetrics
	if err := f.reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	transports := map[string]int{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "http.server.request.duration" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Histogram[float64]).DataPoints {
				v, _ := dp.Attributes.Value("dovela.transport")
				transports[v.AsString()] += int(dp.Count)
			}
		}
	}
	if transports["grpc"] != 1 || transports[""] != 1 {
		t.Errorf("requests by transport: %v", transports)
	}
}
