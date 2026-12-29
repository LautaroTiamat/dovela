package oteldovela

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/env"
)

const (
	b3Trace   = "463ac35c9f6413ad48485a3953bb6124"
	b3Span    = "0020000000000001"
	w3cTrace  = "4bf92f3577b34da6a3ce929d0e0e4736"
	w3cSpan   = "00f067aa0ba902b7"
	w3cParent = "00-" + w3cTrace + "-" + w3cSpan + "-01"
)

// relay is a service in the middle of a chain: it reads the trace context of
// the request with in, and its handler writes with out what a client would
// send to the next service.
type relay struct {
	srv   *dovela.Server
	h     http.Handler
	spans *tracetest.SpanRecorder
	out   propagation.TextMapPropagator
	sent  http.Header // the headers of the last request, as out wrote them
}

// newRelay builds the service. A nil sampler is the default of the SDK
// (parent based, always on); tracing false leaves only the metrics on, so no
// span is started.
func newRelay(t *testing.T, in, out propagation.TextMapPropagator, sampler sdktrace.Sampler, tracing bool) *relay {
	t.Helper()
	f := &relay{spans: tracetest.NewSpanRecorder(), out: out}
	cfg := Config{Propagator: in}
	if tracing {
		opts := []sdktrace.TracerProviderOption{sdktrace.WithSpanProcessor(f.spans)}
		if sampler != nil {
			opts = append(opts, sdktrace.WithSampler(sampler))
		}
		cfg.TracerProvider = sdktrace.NewTracerProvider(opts...)
	} else {
		cfg.MeterProvider = sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))
	}
	obs, err := NewObserver(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := dovela.New(dovela.App{Manifest: []byte(manifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`),
		Routes: []dovela.Route{{ID: "items.get", Method: "GET", Path: "/items/{id}", Security: "apikey", Handle: f.handle}}},
		append(testSettings(testKey).Options(), dovela.WithLogger(quietLog()), dovela.WithObserver(obs))...)
	if err != nil {
		t.Fatal(err)
	}
	f.srv, f.h = srv, srv.Handler()
	return f
}

func (f *relay) handle(w http.ResponseWriter, r *http.Request) error {
	f.sent = http.Header{}
	f.out.Inject(r.Context(), propagation.HeaderCarrier(f.sent))
	return handle(w, r)
}

func (f *relay) get(t *testing.T, header map[string]string) {
	t.Helper()
	f.sent = nil
	r := httptest.NewRequest("GET", "/items/1", nil)
	r.Header.Set("X-API-Key", testKey)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("status %d with %v", w.Code, header)
	}
}

// server is the span of the last request, or nil if it was not recorded.
func (f *relay) server() sdktrace.ReadOnlySpan {
	return byName(f.spans.Ended())["GET /items/{id}"]
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fields are the headers p writes, sorted: a composite propagator lists them
// in no order.
func fields(p propagation.TextMapPropagator) []string {
	f := slices.Clone(p.Fields())
	slices.Sort(f)
	return f
}

// everything writes every format this package knows.
func everything() propagation.TextMapPropagator {
	return Propagator("tracecontext", "b3", "b3multi")
}

// sentContext is the trace ID, the span ID and the sampling decision of each
// format in h, by header: "traceparent", "b3" and "x-b3".
func sentContext(t *testing.T, h http.Header) map[string][3]string {
	t.Helper()
	got := map[string][3]string{}
	if v := h.Get("traceparent"); v != "" {
		p := strings.Split(v, "-")
		if len(p) != 4 || p[0] != "00" || (p[3] != "00" && p[3] != "01") {
			t.Fatalf("traceparent %q", v)
		}
		got["traceparent"] = [3]string{p[1], p[2], strings.TrimPrefix(p[3], "0")}
	}
	if v := h.Get("b3"); v != "" {
		p := strings.Split(v, "-")
		if len(p) != 3 || (p[2] != "0" && p[2] != "1") {
			t.Fatalf("b3 %q", v)
		}
		got["b3"] = [3]string{p[0], p[1], p[2]}
	}
	if v := h.Get("X-B3-TraceId"); v != "" || h.Get("X-B3-SpanId") != "" || h.Get("X-B3-Sampled") != "" {
		got["x-b3"] = [3]string{v, h.Get("X-B3-SpanId"), h.Get("X-B3-Sampled")}
	}
	for name, c := range got {
		if len(c[0]) != 32 || len(c[1]) != 16 || (c[2] != "0" && c[2] != "1") {
			t.Fatalf("%s sent %v", name, c)
		}
	}
	if h.Get("X-B3-Flags") != "" || h.Get("X-B3-ParentSpanId") != "" {
		t.Fatalf("sent %v", h)
	}
	return got
}

func TestB3ContinuesTheTrace(t *testing.T) {
	const short = "463ac35c9f6413ad"
	for name, tc := range map[string]struct {
		header map[string]string
		trace  string
	}{
		"single":                    {map[string]string{"b3": b3Trace + "-" + b3Span + "-1"}, b3Trace},
		"single with parent span":   {map[string]string{"b3": b3Trace + "-" + b3Span + "-1-00000000000000aa"}, b3Trace},
		"single debug":              {map[string]string{"b3": b3Trace + "-" + b3Span + "-d"}, b3Trace},
		"single 64 bits":            {map[string]string{"b3": short + "-" + b3Span + "-1"}, "0000000000000000" + short},
		"several":                   {map[string]string{"X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span, "X-B3-Sampled": "1"}, b3Trace},
		"several with parent span":  {map[string]string{"X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span, "X-B3-ParentSpanId": "00000000000000aa", "X-B3-Sampled": "1"}, b3Trace},
		"several true":              {map[string]string{"X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span, "X-B3-Sampled": "true"}, b3Trace},
		"several debug":             {map[string]string{"X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span, "X-B3-Flags": "1"}, b3Trace},
		"several 64 bits":           {map[string]string{"X-B3-TraceId": short, "X-B3-SpanId": b3Span, "X-B3-Sampled": "1"}, "0000000000000000" + short},
		"single wins over several":  {map[string]string{"b3": b3Trace + "-" + b3Span + "-1", "X-B3-TraceId": w3cTrace, "X-B3-SpanId": w3cSpan, "X-B3-Sampled": "1"}, b3Trace},
		"several when single fails": {map[string]string{"b3": "nothing", "X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span, "X-B3-Sampled": "1"}, b3Trace},
	} {
		for _, format := range []string{"b3", "b3multi"} {
			f := newRelay(t, Propagator(format), everything(), nil, true)
			f.get(t, tc.header)
			s := f.server()
			if s == nil {
				t.Fatalf("%s, %s: the request was not recorded", name, format)
			}
			if got := s.SpanContext().TraceID().String(); got != tc.trace {
				t.Errorf("%s, %s: trace %s, want %s", name, format, got, tc.trace)
			}
			if p := s.Parent(); p.SpanID().String() != b3Span || !p.IsRemote() || p.TraceState().Len() != 0 || p.TraceFlags() != oteltrace.FlagsSampled {
				t.Errorf("%s, %s: parent %+v", name, format, p)
			}
		}
	}
}

// Headers that are not a B3 context start a new trace and never fail the
// request; nothing of them reaches a span, a log or the next service.
func TestB3Malformed(t *testing.T) {
	junk := strings.Repeat("Z", 4000)
	for name, header := range map[string]map[string]string{
		"not hexadecimal":          {"b3": strings.Repeat("g", 32) + "-" + b3Span + "-1"},
		"upper case":               {"b3": strings.ToUpper(b3Trace) + "-" + b3Span + "-1"},
		"zero trace":               {"b3": strings.Repeat("0", 32) + "-" + b3Span + "-1"},
		"zero span":                {"b3": b3Trace + "-" + strings.Repeat("0", 16) + "-1"},
		"short trace":              {"b3": b3Trace[:31] + "-" + b3Span + "-1"},
		"long trace":               {"b3": b3Trace + "0-" + b3Span + "-1"},
		"trace alone":              {"b3": b3Trace},
		"no decision after a dash": {"b3": b3Trace + "-" + b3Span + "-"},
		"decision out of range":    {"b3": b3Trace + "-" + b3Span + "-2"},
		"bad parent span":          {"b3": b3Trace + "-" + b3Span + "-1-" + strings.Repeat("x", 16)},
		"trailing text":            {"b3": b3Trace + "-" + b3Span + "-1-00000000000000aa" + junk},
		"very long":                {"b3": junk},
		"several: trace alone":     {"X-B3-TraceId": b3Trace, "X-B3-Sampled": "1"},
		"several: span alone":      {"X-B3-SpanId": b3Span, "X-B3-Sampled": "1"},
		"several: bad decision":    {"X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span, "X-B3-Sampled": "maybe"},
		"several: bad parent span": {"X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span, "X-B3-ParentSpanId": "x", "X-B3-Sampled": "1"},
		"several: very long":       {"X-B3-TraceId": junk, "X-B3-SpanId": junk, "X-B3-Sampled": junk, "X-B3-Flags": junk},
		"several: line break":      {"X-B3-TraceId": b3Trace + "\r\nX-Injected: 1", "X-B3-SpanId": b3Span},
	} {
		for _, format := range []string{"b3", "b3multi"} {
			f := newFixture(t, Config{Propagator: Propagator(format)})
			if code := f.get("/items/1", header); code != 200 {
				t.Fatalf("%s, %s: status %d", name, format, code)
			}
			s := byName(f.spans.Ended())["GET /items/{id}"]
			if s == nil {
				t.Fatalf("%s, %s: no span of the request", name, format)
			}
			if s.SpanContext().TraceID().String() == b3Trace || s.Parent().IsValid() {
				t.Errorf("%s, %s: the trace was continued: %s", name, format, s.SpanContext().TraceID())
			}
			sent := http.Header{}
			ctx := oteltrace.ContextWithSpanContext(context.Background(), s.SpanContext())
			everything().Inject(ctx, propagation.HeaderCarrier(sent))
			for _, c := range sentContext(t, sent) {
				if c[0] != s.SpanContext().TraceID().String() {
					t.Errorf("%s, %s: sent %v", name, format, sent)
				}
			}
			for _, sp := range f.spans.Ended() {
				for _, a := range sp.Attributes() {
					if strings.Contains(a.Value.String(), "ZZZZ") || strings.Contains(a.Value.String(), "Injected") {
						t.Errorf("%s, %s: the header reached span %s: %s", name, format, sp.Name(), a.Key)
					}
				}
			}
			if strings.Contains(f.logs.String(), "ZZZZ") || strings.Contains(f.logs.String(), "Injected") {
				t.Errorf("%s, %s: the header reached the log", name, format)
			}
		}
	}
}

// A request that carries several formats: the last one listed wins, and a
// format whose headers are not valid leaves the one before it in place.
func TestSeveralFormatsLastWins(t *testing.T) {
	both := map[string]string{"traceparent": w3cParent, "tracestate": "vendor=value", "b3": b3Trace + "-" + b3Span + "-1"}
	for _, tc := range []struct {
		names  []string
		header map[string]string
		trace  string
		state  string
	}{
		{[]string{"tracecontext", "b3"}, both, b3Trace, ""},
		{[]string{"tracecontext", "b3multi"}, both, b3Trace, ""},
		{[]string{"b3", "tracecontext"}, both, w3cTrace, "vendor=value"},
		{[]string{"tracecontext", "b3"}, map[string]string{"traceparent": w3cParent, "b3": "nothing"}, w3cTrace, ""},
		{[]string{"tracecontext", "b3"}, map[string]string{"traceparent": w3cParent, "b3": "d"}, w3cTrace, ""},
		{[]string{"tracecontext", "b3"}, map[string]string{"traceparent": w3cParent, "X-B3-Flags": "1"}, w3cTrace, ""},
		{[]string{"b3", "tracecontext"}, map[string]string{"traceparent": "nothing", "b3": b3Trace + "-" + b3Span + "-1"}, b3Trace, ""},
		{[]string{"tracecontext"}, both, w3cTrace, "vendor=value"},
		{[]string{"b3"}, map[string]string{"traceparent": w3cParent}, "", ""},
	} {
		f := newRelay(t, Propagator(tc.names...), everything(), nil, true)
		f.get(t, tc.header)
		s := f.server()
		if s == nil {
			t.Fatalf("%v: the request was not recorded", tc.names)
		}
		got := s.SpanContext().TraceID().String()
		if tc.trace == "" {
			if got == w3cTrace || got == b3Trace || s.Parent().IsValid() {
				t.Errorf("%v: a format that is not listed was read: %s", tc.names, got)
			}
			continue
		}
		if got != tc.trace {
			t.Errorf("%v with %v: trace %s, want %s", tc.names, tc.header, got, tc.trace)
		}
		// The trace state belongs to the W3C context: it does not travel with
		// the trace of another format.
		if got := s.Parent().TraceState().String(); got != tc.state {
			t.Errorf("%v: trace state %q, want %q", tc.names, got, tc.state)
		}
		if got := f.sent.Get("tracestate"); got != tc.state {
			t.Errorf("%v: sent trace state %q, want %q", tc.names, got, tc.state)
		}
	}
}

func TestB3Injection(t *testing.T) {
	trace, _ := oteltrace.TraceIDFromHex(b3Trace)
	span, _ := oteltrace.SpanIDFromHex(b3Span)
	sampled := oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: trace, SpanID: span, TraceFlags: oteltrace.FlagsSampled})
	dropped := oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: trace, SpanID: span})
	for _, tc := range []struct {
		names []string
		sc    oteltrace.SpanContext
		want  http.Header
	}{
		{[]string{"b3"}, sampled, http.Header{"B3": {b3Trace + "-" + b3Span + "-1"}}},
		{[]string{"b3"}, dropped, http.Header{"B3": {b3Trace + "-" + b3Span + "-0"}}},
		{[]string{"b3multi"}, sampled, http.Header{"X-B3-Traceid": {b3Trace}, "X-B3-Spanid": {b3Span}, "X-B3-Sampled": {"1"}}},
		{[]string{"b3multi"}, dropped, http.Header{"X-B3-Traceid": {b3Trace}, "X-B3-Spanid": {b3Span}, "X-B3-Sampled": {"0"}}},
		{[]string{"b3", "b3multi"}, sampled, http.Header{"B3": {b3Trace + "-" + b3Span + "-1"}, "X-B3-Traceid": {b3Trace}, "X-B3-Spanid": {b3Span}, "X-B3-Sampled": {"1"}}},
		{[]string{"tracecontext", "b3"}, sampled, http.Header{"Traceparent": {"00-" + b3Trace + "-" + b3Span + "-01"}, "B3": {b3Trace + "-" + b3Span + "-1"}}},
		// Without a trace nothing is written: a client outside a request must
		// not tell the next service that the trace is not sampled.
		{[]string{"b3"}, oteltrace.SpanContext{}, http.Header{}},
		{[]string{"b3multi"}, oteltrace.SpanContext{}, http.Header{}},
		{[]string{"tracecontext", "b3", "b3multi"}, oteltrace.SpanContext{}, http.Header{}},
	} {
		got := http.Header{}
		Propagator(tc.names...).Inject(oteltrace.ContextWithSpanContext(context.Background(), tc.sc), propagation.HeaderCarrier(got))
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%v: wrote %v, want %v", tc.names, got, tc.want)
		}
	}
	for names, want := range map[string][]string{
		"b3":                   {"b3"},
		"b3multi":              {"x-b3-traceid", "x-b3-spanid", "x-b3-sampled"},
		"tracecontext,b3":      {"traceparent", "tracestate", "b3"},
		"tracecontext,baggage": {"traceparent", "tracestate", "baggage"},
	} {
		slices.Sort(want)
		if got := fields(Propagator(strings.Split(names, ",")...)); !slices.Equal(got, want) {
			t.Errorf("%s: fields %v, want %v", names, got, want)
		}
	}
}

// B3 gives a caller the say over sampling that traceparent gives and no more:
// for every sampler, the B3 headers of a row and its traceparent end in the
// same decision, here and in what is sent to the next service. In particular
// the debug flag never passes a sampler that drops the trace.
func TestB3SamplingIsThatOfTraceparent(t *testing.T) {
	ids := map[string]string{"X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span}
	with := func(k, v string) map[string]string {
		h := map[string]string{k: v}
		for k, v := range ids {
			h[k] = v
		}
		return h
	}
	on, off := "00-"+b3Trace+"-"+b3Span+"-01", "00-"+b3Trace+"-"+b3Span+"-00"
	rows := []struct {
		name        string
		b3          map[string]string
		traceparent string // "" for no header
	}{
		{"sampled", map[string]string{"b3": b3Trace + "-" + b3Span + "-1"}, on},
		{"debug", map[string]string{"b3": b3Trace + "-" + b3Span + "-d"}, on},
		{"several, sampled", with("X-B3-Sampled", "1"), on},
		{"several, debug", with("X-B3-Flags", "1"), on},
		{"several, debug over not sampled", map[string]string{"X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span, "X-B3-Sampled": "0", "X-B3-Flags": "1"}, on},
		{"not sampled", map[string]string{"b3": b3Trace + "-" + b3Span + "-0"}, off},
		{"no decision", map[string]string{"b3": b3Trace + "-" + b3Span}, off},
		{"several, not sampled", with("X-B3-Sampled", "0"), off},
		{"several, no decision", ids, off},
		{"debug without a trace", map[string]string{"b3": "d"}, ""},
		{"sampled without a trace", map[string]string{"b3": "1"}, ""},
		{"several, debug without a trace", map[string]string{"X-B3-Flags": "1"}, ""},
		{"several, debug with a bad trace", map[string]string{"X-B3-TraceId": "x", "X-B3-SpanId": b3Span, "X-B3-Flags": "1"}, ""},
		{"debug in one header, a bad trace in the others", map[string]string{"b3": "d", "X-B3-TraceId": "x", "X-B3-SpanId": b3Span}, ""},
	}
	samplers := map[string]sdktrace.Sampler{
		"default":                    nil,
		"always_on":                  sdktrace.AlwaysSample(),
		"always_off":                 sdktrace.NeverSample(),
		"traceidratio 0":             sdktrace.TraceIDRatioBased(0),
		"parentbased_always_off":     sdktrace.ParentBased(sdktrace.NeverSample()),
		"parentbased_traceidratio 0": sdktrace.ParentBased(sdktrace.TraceIDRatioBased(0)),
	}
	for sname, sampler := range samplers {
		for _, row := range rows {
			for _, format := range []string{"b3", "b3multi"} {
				a := newRelay(t, Propagator(format), everything(), sampler, true)
				a.get(t, row.b3)
				b := newRelay(t, Propagator("tracecontext"), everything(), sampler, true)
				header := map[string]string{}
				if row.traceparent != "" {
					header["traceparent"] = row.traceparent
				}
				b.get(t, header)

				where := sname + ", " + row.name + ", " + format
				if (a.server() != nil) != (b.server() != nil) {
					t.Errorf("%s: recorded with B3 %v, with traceparent %v", where, a.server() != nil, b.server() != nil)
				}
				sa, sb := sentContext(t, a.sent), sentContext(t, b.sent)
				if len(sa) != len(sb) {
					t.Errorf("%s: sent %v with B3, %v with traceparent", where, a.sent, b.sent)
					continue
				}
				recorded := "0"
				if a.server() != nil {
					recorded = "1"
				}
				for name, c := range sa {
					if c[2] != recorded || c[2] != sb[name][2] {
						t.Errorf("%s: %s sent with decision %s (recorded %s, traceparent %s)", where, name, c[2], recorded, sb[name][2])
					}
					if c != sa["traceparent"] {
						t.Errorf("%s: the formats sent differ: %v", where, a.sent)
					}
					if row.traceparent != "" && c[0] != b3Trace || row.traceparent == "" && c[0] == b3Trace {
						t.Errorf("%s: %s sent trace %s", where, name, c[0])
					}
				}
				if len(sa) != 3 {
					t.Errorf("%s: sent %v", where, a.sent)
				}
			}
		}
	}
}

// With traces off the context of the caller passes through to the clients of
// the service: every format written names the same trace, the one of the
// last format read, and nothing but the three values of it.
func TestFormatsSentAgree(t *testing.T) {
	conflicting := map[string]string{
		"traceparent": w3cParent, "tracestate": "vendor=value",
		"b3":           b3Trace + "-" + b3Span + "-d",
		"X-B3-TraceId": strings.Repeat("a", 32), "X-B3-SpanId": strings.Repeat("b", 16), "X-B3-Sampled": "0", "X-B3-Flags": "1",
	}
	for _, tc := range []struct {
		names   []string
		tracing bool
		trace   string
	}{
		{[]string{"tracecontext", "b3"}, true, b3Trace},
		{[]string{"tracecontext", "b3", "b3multi"}, true, b3Trace},
		{[]string{"b3", "tracecontext"}, true, w3cTrace},
		{[]string{"tracecontext", "b3"}, false, b3Trace},
		{[]string{"b3multi", "b3", "tracecontext"}, false, w3cTrace},
	} {
		f := newRelay(t, Propagator(tc.names...), everything(), nil, tc.tracing)
		f.get(t, conflicting)
		sent := sentContext(t, f.sent)
		if len(sent) != 3 {
			t.Fatalf("%v: sent %v", tc.names, f.sent)
		}
		for name, c := range sent {
			if c != sent["traceparent"] || c[0] != tc.trace || c[2] != "1" {
				t.Errorf("%v, tracing %v: %s sent %v, traceparent %v", tc.names, tc.tracing, name, c, sent["traceparent"])
			}
			if !tc.tracing && c[1] != map[string]string{b3Trace: b3Span, w3cTrace: w3cSpan}[tc.trace] {
				t.Errorf("%v: %s sent span %s", tc.names, name, c[1])
			}
		}
	}
}

// An application that uses the B3 propagator of OpenTelemetry directly, as
// an extra propagator, gets its marks; the built-in formats still do not
// send them on.
func TestB3IgnoresMarksOfOtherPropagators(t *testing.T) {
	marked := markDebug{}
	s := Settings{Propagators: []string{"b3", "b3multi"}, ExtraPropagators: []propagation.TextMapPropagator{marked}}
	ctx := s.propagator(quiet).Extract(context.Background(), propagation.HeaderCarrier(http.Header{"B3": {b3Trace + "-" + b3Span + "-0"}}))
	sent := http.Header{}
	Propagator("b3", "b3multi").Inject(ctx, propagation.HeaderCarrier(sent))
	for name, c := range sentContext(t, sent) {
		if c != [3]string{b3Trace, b3Span, "0"} {
			t.Errorf("%s sent %v", name, c)
		}
	}
}

// markDebug leaves in the context the debug mark of the upstream B3
// propagator, as that propagator does for "b3: d".
type markDebug struct{}

func (markDebug) Extract(ctx context.Context, _ propagation.TextMapCarrier) context.Context {
	sc := oteltrace.SpanContextFromContext(ctx)
	ctx = upstreamB3().Extract(ctx, propagation.MapCarrier{"b3": "d"})
	return oteltrace.ContextWithRemoteSpanContext(ctx, sc)
}
func (markDebug) Inject(context.Context, propagation.TextMapCarrier) {}
func (markDebug) Fields() []string                                   { return nil }

func upstreamB3() propagation.TextMapPropagator { return newB3(0).(b3Format).next }

// headerFormat is a propagator of the application: one header, "trace:span".
type headerFormat struct{ name string }

func (p headerFormat) Extract(ctx context.Context, c propagation.TextMapCarrier) context.Context {
	trace, span, ok := strings.Cut(c.Get(p.name), ":")
	if !ok {
		return ctx
	}
	tid, err1 := oteltrace.TraceIDFromHex(trace)
	sid, err2 := oteltrace.SpanIDFromHex(span)
	if err1 != nil || err2 != nil {
		return ctx
	}
	return oteltrace.ContextWithRemoteSpanContext(ctx, oteltrace.NewSpanContext(oteltrace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: oteltrace.FlagsSampled}))
}

func (p headerFormat) Inject(ctx context.Context, c propagation.TextMapCarrier) {
	if sc := oteltrace.SpanContextFromContext(ctx); sc.IsValid() {
		c.Set(p.name, sc.TraceID().String()+":"+sc.SpanID().String())
	}
}

func (p headerFormat) Fields() []string { return []string{p.name} }

func TestExtraPropagators(t *testing.T) {
	const own = "abcdefabcdefabcdefabcdefabcdefab"
	header := map[string]string{"traceparent": w3cParent, "x-own-trace": own + ":" + b3Span}
	for _, tc := range []struct {
		s      Settings
		trace  string
		fields []string
	}{
		// After the named ones: the last format wins.
		{Settings{ExtraPropagators: []propagation.TextMapPropagator{headerFormat{"x-own-trace"}}}, own, []string{"traceparent", "tracestate", "x-own-trace"}},
		{Settings{Propagators: []string{"tracecontext"}, ExtraPropagators: []propagation.TextMapPropagator{nil, headerFormat{"x-own-trace"}, nil}}, own, []string{"traceparent", "tracestate", "x-own-trace"}},
		{Settings{Propagators: []string{"none"}, ExtraPropagators: []propagation.TextMapPropagator{headerFormat{"x-own-trace"}}}, own, []string{"x-own-trace"}},
		{Settings{Propagators: []string{"tracecontext"}, ExtraPropagators: []propagation.TextMapPropagator{headerFormat{"x-other"}, headerFormat{"x-own-trace"}}}, own, []string{"traceparent", "tracestate", "x-other", "x-own-trace"}},
		{Settings{Propagators: []string{"tracecontext"}, ExtraPropagators: []propagation.TextMapPropagator{headerFormat{"x-other"}}}, w3cTrace, []string{"traceparent", "tracestate", "x-other"}},
		{Settings{Propagators: []string{"tracecontext"}, ExtraPropagators: []propagation.TextMapPropagator{nil}}, w3cTrace, []string{"traceparent", "tracestate"}},
		{Settings{Propagators: []string{"none"}, ExtraPropagators: []propagation.TextMapPropagator{nil}}, "", nil},
	} {
		prop := tc.s.withDefaults().propagator(quiet)
		if got := fields(prop); !slices.Equal(got, tc.fields) {
			t.Errorf("%+v: fields %v, want %v", tc.s, got, tc.fields)
		}
		f := newRelay(t, prop, prop, nil, true)
		f.get(t, header)
		s := f.server()
		if got := s.SpanContext().TraceID().String(); tc.trace != "" && got != tc.trace || tc.trace == "" && (got == own || got == w3cTrace) {
			t.Errorf("%+v: trace %s, want %q", tc.s, got, tc.trace)
		}
		var sent []string
		for k := range f.sent {
			sent = append(sent, strings.ToLower(k))
		}
		want := slices.DeleteFunc(slices.Clone(tc.fields), func(k string) bool { return k == "tracestate" })
		slices.Sort(sent)
		slices.Sort(want)
		if !slices.Equal(sent, want) {
			t.Errorf("%+v: sent %v, want %v", tc.s, sent, want)
		}
		for k, v := range f.sent {
			if !strings.Contains(v[0], s.SpanContext().TraceID().String()) {
				t.Errorf("%+v: %s sent %s", tc.s, k, v[0])
			}
		}
	}
}

// collector accepts what the OTLP exporter of Setup sends.
func collector(t *testing.T) {
	t.Helper()
	c := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }))
	t.Cleanup(c.Close)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", c.URL)
}

// setupTraces runs Setup with traces on and returns the service, with a
// recorder of the spans of the tracer provider that Setup made global.
func setupTraces(t *testing.T, s Settings) (*dovela.Service, *tracetest.SpanRecorder) {
	t.Helper()
	collector(t)
	svc := service(t)
	s.Traces = "otlp"
	tel, err := Setup(svc, s)
	if err != nil || !tel.Enabled() {
		t.Fatalf("setup: %v", err)
	}
	t.Cleanup(func() { _ = svc.Stop() })
	tp, ok := otel.GetTracerProvider().(*sdktrace.TracerProvider)
	if !ok {
		t.Fatalf("the global tracer provider is %T", otel.GetTracerProvider())
	}
	spans := tracetest.NewSpanRecorder()
	tp.RegisterSpanProcessor(spans)
	return svc, spans
}

// served builds the server of the service that Setup prepared and sends it
// one request; inside is called in its handler.
func served(t *testing.T, svc *dovela.Service, target string, header map[string]string, inside func(context.Context)) int {
	t.Helper()
	srv, err := dovela.New(dovela.App{Manifest: []byte(manifest), OpenAPI: []byte(`{}`),
		Routes: []dovela.Route{{ID: "items.get", Method: "GET", Path: "/items/{id}", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			if inside != nil {
				inside(r.Context())
			}
			return handle(w, r)
		}}}}, svc.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", target, nil)
	r.Header.Set("X-API-Key", testKey)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	return w.Code
}

func TestSetupB3(t *testing.T) {
	for format, want := range map[string][]string{"b3": {"B3"}, "b3multi": {"X-B3-Sampled", "X-B3-Spanid", "X-B3-Traceid"}} {
		svc, spans := setupTraces(t, Settings{Propagators: []string{format}})
		sent := http.Header{}
		code := served(t, svc, "/items/1", map[string]string{"X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span, "X-B3-Sampled": "1", "traceparent": w3cParent},
			func(ctx context.Context) { otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(sent)) })
		if code != 200 {
			t.Fatalf("%s: status %d", format, code)
		}
		s := byName(spans.Ended())["GET /items/{id}"]
		if s == nil || s.SpanContext().TraceID().String() != b3Trace || s.Parent().SpanID().String() != b3Span {
			t.Fatalf("%s: the trace of the B3 headers was not continued: %v", format, s)
		}
		var names []string
		for k := range sent {
			names = append(names, k)
		}
		slices.Sort(names)
		if !slices.Equal(names, want) {
			t.Errorf("%s: the global propagator wrote %v, want %v", format, sent, want)
		}
		for _, c := range sentContext(t, sent) {
			if c[0] != b3Trace || c[2] != "1" {
				t.Errorf("%s: sent %v", format, sent)
			}
		}
	}
}

// OTEL_TRACES_SAMPLER decides, not the caller: no B3 header records a trace
// that the sampler drops, and the next service is told so.
func TestSetupB3SamplerDecides(t *testing.T) {
	t.Setenv("OTEL_TRACES_SAMPLER", "always_off")
	for _, header := range []map[string]string{
		{"b3": b3Trace + "-" + b3Span + "-d"},
		{"b3": "d"},
		{"X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span, "X-B3-Flags": "1"},
		{"X-B3-Flags": "1"},
	} {
		svc, spans := setupTraces(t, Settings{Propagators: []string{"b3", "b3multi"}})
		sent := http.Header{}
		if code := served(t, svc, "/items/1", header, func(ctx context.Context) {
			otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(sent))
		}); code != 200 {
			t.Fatalf("status %d", code)
		}
		if n := len(spans.Ended()); n != 0 {
			t.Errorf("%v: %d spans recorded with always_off", header, n)
		}
		got := sentContext(t, sent)
		if len(got) != 2 || got["b3"][2] != "0" || got["x-b3"] != got["b3"] {
			t.Errorf("%v: sent %v", header, sent)
		}
	}
}

func TestSetupExtraPropagators(t *testing.T) {
	const own = "abcdefabcdefabcdefabcdefabcdefab"
	for _, names := range [][]string{nil, {"none"}} {
		svc, spans := setupTraces(t, Settings{Propagators: names, ExtraPropagators: []propagation.TextMapPropagator{nil, headerFormat{"x-own-trace"}}})
		sent := http.Header{}
		served(t, svc, "/items/1", map[string]string{"x-own-trace": own + ":" + b3Span, "traceparent": w3cParent},
			func(ctx context.Context) { otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(sent)) })
		s := byName(spans.Ended())["GET /items/{id}"]
		if s == nil || s.SpanContext().TraceID().String() != own {
			t.Fatalf("%v: the extra propagator did not read the request: %v", names, s)
		}
		if !strings.HasPrefix(sent.Get("x-own-trace"), own+":") || (sent.Get("traceparent") != "") != (names == nil) {
			t.Errorf("%v: the global propagator wrote %v", names, sent)
		}
	}
}

// What v1.2.0 did with the settings it accepted, and with the names it
// ignored, stays as it was.
func TestPropagatorsOfV120(t *testing.T) {
	w3c := []string{"traceparent", "tracestate"}
	var loaded struct{ Telemetry Settings }
	if err := env.Load(&loaded, env.WithLookup(func(string) (string, bool) { return "", false })); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]Settings{"built in code": Settings{}.withDefaults(), "loaded": loaded.Telemetry} {
		p := s.propagator(quiet)
		if !slices.Equal(fields(p), w3c) {
			t.Errorf("%s: the default propagator writes %v", name, p.Fields())
		}
		if !reflect.DeepEqual(p, Propagator("tracecontext")) || !reflect.DeepEqual(p, propagation.NewCompositeTextMapPropagator(propagation.TraceContext{})) {
			t.Errorf("%s: the default propagator is %#v", name, p)
		}
	}
	if p := (Settings{Propagators: []string{"tracecontext", "baggage"}}).propagator(quiet); !reflect.DeepEqual(p, propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})) {
		t.Errorf("tracecontext,baggage is %#v", p)
	}
	if p := (Settings{Propagators: []string{"none"}}).propagator(quiet); len(p.Fields()) != 0 {
		t.Errorf("none writes %v", p.Fields())
	}

	// Names that Propagator never knew are still ignored, also by Setup with
	// settings built in code, which Check does not see.
	unknown := []string{"tracecontext", "xray", "jaeger", "B3", "B3MULTI", "b3single", "ottrace", ""}
	if p := Propagator(unknown...); !slices.Equal(fields(p), w3c) || !reflect.DeepEqual(p, Propagator("tracecontext")) {
		t.Errorf("unknown names changed the propagator: %v", p.Fields())
	}
	svc, spans := setupTraces(t, Settings{Propagators: unknown})
	if got := fields(otel.GetTextMapPropagator()); !slices.Equal(got, w3c) {
		t.Errorf("Setup with unknown names writes %v", got)
	}
	sent := http.Header{}
	served(t, svc, "/items/1", map[string]string{"b3": b3Trace + "-" + b3Span + "-1", "X-B3-TraceId": b3Trace, "X-B3-SpanId": b3Span, "uber-trace-id": b3Trace + ":" + b3Span + ":0:1"},
		func(ctx context.Context) { otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(sent)) })
	s := byName(spans.Ended())["GET /items/{id}"]
	if s == nil || s.SpanContext().TraceID().String() == b3Trace || s.Parent().IsValid() {
		t.Errorf("a format that is not built in was read: %v", s)
	}
	if len(sent) != 1 || sent.Get("traceparent") == "" {
		t.Errorf("sent %v", sent)
	}
}

func TestCheckPropagators(t *testing.T) {
	for _, bad := range []string{"xray", "jaeger", "B3", "b3single", "ottrace", ""} {
		err := (Settings{Propagators: []string{"tracecontext", bad}}).Check(dovela.Settings{})
		if want := `OTEL_PROPAGATORS: "` + bad + `" is not valid (tracecontext, baggage, b3, b3multi or none)`; err == nil || err.Error() != want {
			t.Errorf("%q: %v", bad, err)
		}
		st := dovela.Settings{}
		st.Language = "es"
		err = (Settings{Propagators: []string{bad}}).Check(st)
		if want := `OTEL_PROPAGATORS: "` + bad + `" no es válido (tracecontext, baggage, b3, b3multi o none)`; err == nil || err.Error() != want {
			t.Errorf("%q in Spanish: %v", bad, err)
		}
	}
	for _, good := range [][]string{{"b3"}, {"b3multi"}, {"tracecontext", "baggage", "b3"}, {"b3", "b3multi"}, {"none"}, nil} {
		if err := (Settings{Propagators: good}).Check(dovela.Settings{}); err != nil {
			t.Errorf("%v: %v", good, err)
		}
	}
	if err := (Settings{Propagators: []string{"none", "b3"}}).Check(dovela.Settings{}); err == nil {
		t.Error("none with b3 passed")
	}
	// Check does not look at the propagators of the application.
	if err := (Settings{ExtraPropagators: []propagation.TextMapPropagator{nil, headerFormat{"x"}}}).Check(dovela.Settings{}); err != nil {
		t.Error(err)
	}
}

// A configuration whose settings already hold a propagator of the
// application loads from the environment and passes the checks of Run.
func TestExtraPropagatorsAreNotRead(t *testing.T) {
	var cfg struct{ Telemetry Settings }
	own := headerFormat{"x-own-trace"}
	cfg.Telemetry.ExtraPropagators = []propagation.TextMapPropagator{own}
	vars := map[string]string{"OTEL_PROPAGATORS": "b3,tracecontext", "OTEL_EXTRA_PROPAGATORS": "xray", "EXTRA_PROPAGATORS": "xray"}
	if err := env.Load(&cfg, env.WithLookup(func(k string) (string, bool) { v, ok := vars[k]; return v, ok })); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Telemetry.Check(dovela.Settings{}); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Telemetry.ExtraPropagators; len(got) != 1 || got[0] != own {
		t.Errorf("extra propagators after Load: %v", got)
	}
	if got := fields(cfg.Telemetry.propagator(quiet)); !slices.Equal(got, []string{"b3", "traceparent", "tracestate", "x-own-trace"}) {
		t.Errorf("fields %v", got)
	}
}

// B3 headers reach the observer over the other transports as well. A message
// keeps the W3C headers whatever the propagators are, so an operation that a
// consumer calls continues its trace only when tracecontext is listed.
func TestB3OverOtherTransports(t *testing.T) {
	call := func(names []string, header http.Header) sdktrace.ReadOnlySpan {
		f := newFixture(t, Config{Propagator: Propagator(names...)})
		header.Set("X-Api-Key", testKey)
		res, err := f.srv.Invoke(t.Context(), dovela.Call{Operation: "items.get", Path: map[string]string{"id": "1"}, Transport: "grpc", Header: header})
		if err != nil || res.Status != 200 {
			t.Fatalf("invoke: %v %v", res, err)
		}
		return byName(f.spans.Ended())["GET /items/{id}"]
	}
	if s := call([]string{"b3"}, http.Header{"B3": {b3Trace + "-" + b3Span + "-1"}}); s.SpanContext().TraceID().String() != b3Trace {
		t.Errorf("b3 over gRPC: trace %s", s.SpanContext().TraceID())
	}
	if s := call([]string{"b3multi"}, http.Header{"x-b3-traceid": {b3Trace}, "x-b3-spanid": {b3Span}, "x-b3-sampled": {"1"}}); s.SpanContext().TraceID().String() != b3Trace {
		t.Errorf("X-B3-* over gRPC: trace %s", s.SpanContext().TraceID())
	}
	if s := call([]string{"b3"}, http.Header{"Traceparent": {w3cParent}}); s.SpanContext().TraceID().String() == w3cTrace {
		t.Error("b3 alone read the traceparent of a message")
	}
	if s := call([]string{"b3", "tracecontext"}, http.Header{"Traceparent": {w3cParent}}); s.SpanContext().TraceID().String() != w3cTrace {
		t.Errorf("b3,tracecontext did not read the traceparent of a message: %s", s.SpanContext().TraceID())
	}
}

// Nothing of the B3 headers stays in the context of the request but the span
// context: the marks that the propagator of OpenTelemetry keeps next to it
// (debug, no decision yet) would be sent on by any other B3 propagator the
// application uses.
func TestB3LeavesOnlyTheSpanContext(t *testing.T) {
	type key struct{}
	base := context.WithValue(context.Background(), key{}, 1)
	for _, format := range []string{"b3", "b3multi"} {
		for _, header := range []http.Header{
			{"B3": {"d"}},
			{"B3": {"1"}},
			{"X-B3-Flags": {"1"}},
			{"X-B3-Sampled": {"1"}},
			{"X-B3-Traceid": {"x"}, "X-B3-Spanid": {b3Span}, "X-B3-Flags": {"1"}},
			{"B3": {"nothing"}},
			{},
		} {
			if ctx := Propagator(format).Extract(base, propagation.HeaderCarrier(header)); ctx != base {
				t.Errorf("%s: %v changed the context", format, header)
			}
		}
		for header, decision := range map[string]string{
			b3Trace + "-" + b3Span + "-d": "1",
			b3Trace + "-" + b3Span + "-1": "1",
			b3Trace + "-" + b3Span + "-0": "0",
			b3Trace + "-" + b3Span:        "0",
		} {
			ctx := Propagator(format).Extract(base, propagation.HeaderCarrier(http.Header{"B3": {header}}))
			if ctx.Value(key{}) != 1 {
				t.Errorf("%s: the context of the request was lost", format)
			}
			sent := http.Header{}
			upstreamB3().Inject(ctx, propagation.HeaderCarrier(sent))
			if got, want := sent.Get("b3"), b3Trace+"-"+b3Span+"-"+decision; got != want {
				t.Errorf("%s: after %s another B3 propagator writes %q, want %q", format, header, got, want)
			}
		}
	}
}

// quiet is a logger for the propagators that are not expected to fail.
var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// Only what is not nil is guarded, and without anything to guard the
// propagator is the one v1.2.0 built.
func TestExtraPropagatorsThatAreNil(t *testing.T) {
	var unset *pointerFormat
	s := Settings{Propagators: []string{"tracecontext"}, ExtraPropagators: []propagation.TextMapPropagator{nil, unset}}
	if p := s.propagator(quiet); !reflect.DeepEqual(p, Propagator("tracecontext")) {
		t.Errorf("with nil entries alone the propagator is %#v", p)
	}
	for _, p := range []propagation.TextMapPropagator{headerFormat{}, &pointerFormat{}, markDebug{}, propagation.TraceContext{}, propagation.NewCompositeTextMapPropagator()} {
		if missing(p) {
			t.Errorf("%T is taken for a nil entry", p)
		}
	}
	if !missing(nil) || !missing(unset) {
		t.Error("a nil entry is taken for a propagator")
	}
}

// The guard of an extra propagator: what each method leaves after a panic,
// and how often it is logged.
func TestGuard(t *testing.T) {
	logs := &logLines{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "kept")

	g := &guarded{next: brokenFormat{extract: true, inject: true, fields: true}, log: log}
	if got := g.Extract(ctx, propagation.MapCarrier{"x-broken": secretHeader}); got != ctx {
		t.Errorf("Extract returned %v after a panic", got)
	}
	if lines := logs.panics(); len(lines) != 1 || !strings.Contains(lines[0], `"method":"Extract"`) || !strings.Contains(lines[0], `"panic":"string"`) {
		t.Fatalf("after Extract: %v", lines)
	}
	carrier := propagation.MapCarrier{}
	g.Inject(ctx, carrier)
	if len(carrier) != 1 || carrier["x-broken"] != "half" {
		t.Errorf("Inject left %v", carrier)
	}
	if names := g.Fields(); names != nil {
		t.Errorf("Fields returned %v after a panic", names)
	}
	// Within the minute nothing more is logged.
	g.last.Add(-int64(time.Minute) + int64(10*time.Second))
	g.Extract(ctx, propagation.MapCarrier{})
	if lines := logs.panics(); len(lines) != 1 {
		t.Fatalf("logged again within the minute: %v", lines)
	}
	// After it, the next panic is.
	g.last.Add(-int64(10 * time.Second))
	g.Inject(ctx, propagation.MapCarrier{})
	g.Inject(ctx, propagation.MapCarrier{})
	lines := logs.panics()
	if len(lines) != 2 || !strings.Contains(lines[1], `"method":"Inject"`) || !strings.Contains(lines[1], `"panic":"*errors.errorString"`) || !strings.Contains(lines[1], `"propagator":"oteldovela.brokenFormat"`) {
		t.Fatalf("after a minute: %v", lines)
	}
	g.last.Add(-int64(time.Minute))
	_ = g.Fields()
	if lines = logs.panics(); len(lines) != 3 || !strings.Contains(lines[2], `"method":"Fields"`) {
		t.Fatalf("after Fields: %v", lines)
	}
	if all := logs.String(); strings.Contains(all, secretHeader) || strings.Contains(all, "cannot") || strings.Contains(all, "no fields") {
		t.Errorf("the log quotes a panic: %s", all)
	}

	// Many requests at once leave one error.
	many := &guarded{next: brokenFormat{extract: true}, log: log}
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if got := many.Extract(ctx, propagation.MapCarrier{}); got != ctx {
				t.Errorf("Extract returned %v", got)
			}
		})
	}
	wg.Wait()
	if lines = logs.panics(); len(lines) != 4 {
		t.Errorf("%d errors after 50 panics at once", len(lines)-3)
	}

	// A propagator that works is not changed by its guard, and each one has
	// its own minute.
	const own = "abcdefabcdefabcdefabcdefabcdefab"
	fine := &guarded{next: headerFormat{"x-own-trace"}, log: log}
	got := fine.Extract(ctx, propagation.MapCarrier{"x-own-trace": own + ":" + b3Span})
	if sc := oteltrace.SpanContextFromContext(got); sc.TraceID().String() != own || got.Value(key{}) != "kept" {
		t.Errorf("Extract read %v", sc)
	}
	carrier = propagation.MapCarrier{}
	fine.Inject(got, carrier)
	if carrier["x-own-trace"] != own+":"+b3Span || !slices.Equal(fine.Fields(), []string{"x-own-trace"}) {
		t.Errorf("Inject wrote %v, Fields %v", carrier, fine.Fields())
	}
	other := &guarded{next: brokenFormat{inject: true}, log: log}
	other.Inject(ctx, propagation.MapCarrier{})
	if lines = logs.panics(); len(lines) != 5 {
		t.Errorf("%d errors, want one more for another propagator", len(lines))
	}
}
