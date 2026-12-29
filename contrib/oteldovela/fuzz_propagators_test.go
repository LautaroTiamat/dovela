package oteldovela

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/LautaroTiamat/dovela"
)

// fuzzServer is a service whose observer reads the trace context of each
// request with the propagator given, and whose handler notes what it would
// send to the next service in every format this package writes.
//
// The helpers of this file take no testing.T: the fuzzing build of
// ClusterFuzzLite replaces that type in the file of a fuzz test only.
type fuzzServer struct {
	h        http.Handler
	sc       oteltrace.SpanContext // of the span of the request
	parent   oteltrace.SpanContext // of the caller, when the span is recorded
	recorded bool
	sent     http.Header
}

func newFuzzServer(in propagation.TextMapPropagator, sampler sdktrace.Sampler) (*fuzzServer, error) {
	s := &fuzzServer{}
	// No span processor: the spans are recorded and thrown away.
	obs, err := NewObserver(Config{Propagator: in, TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSampler(sampler))})
	if err != nil {
		return nil, err
	}
	st := testSettings(testKey)
	st.HTTP.RateLimitRPS = 0 // every input comes from one address
	srv, err := dovela.New(dovela.App{Manifest: []byte(manifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`),
		Routes: []dovela.Route{{ID: "items.get", Method: "GET", Path: "/items/{id}", Security: "apikey", Handle: s.handle}}},
		append(st.Options(), dovela.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), dovela.WithObserver(obs))...)
	if err != nil {
		return nil, err
	}
	s.h = srv.Handler()
	return s, nil
}

func (s *fuzzServer) handle(w http.ResponseWriter, r *http.Request) error {
	span := oteltrace.SpanFromContext(r.Context())
	s.sc, s.parent, s.recorded = span.SpanContext(), oteltrace.SpanContext{}, false
	if ro, ok := span.(sdktrace.ReadOnlySpan); ok {
		s.parent, s.recorded = ro.Parent(), true
	}
	s.sent = http.Header{}
	Propagator("tracecontext", "b3", "b3multi").Inject(r.Context(), propagation.HeaderCarrier(s.sent))
	_, err := io.WriteString(w, `{"id":1}`)
	return err
}

// serve sends one request with the headers given and returns its status.
func (s *fuzzServer) serve(header http.Header) int {
	s.sc, s.parent, s.recorded, s.sent = oteltrace.SpanContext{}, oteltrace.SpanContext{}, false, nil
	r := httptest.NewRequest("GET", "/items/1", nil)
	r.Header = header.Clone()
	r.Header.Set("X-API-Key", testKey)
	w := httptest.NewRecorder()
	s.h.ServeHTTP(w, r)
	return w.Code
}

var (
	sentTraceparent = regexp.MustCompile(`^00-([0-9a-f]{32})-([0-9a-f]{16})-0([01])$`)
	sentB3          = regexp.MustCompile(`^([0-9a-f]{32})-([0-9a-f]{16})-([01])$`)
	sentTraceID     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	sentSpanID      = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// checkSent reports what is wrong with the headers the handler would send:
// they must be the three formats of the context of the request span, well
// formed, with one trace ID, one span ID and one sampling decision, and no
// other header but the trace state allowed.
func (s *fuzzServer) checkSent(tracestate string) error {
	if !s.sc.IsValid() {
		return errors.New("the request has no span context")
	}
	decision := "0"
	if s.sc.IsSampled() {
		decision = "1"
	}
	if s.recorded != s.sc.IsSampled() {
		return fmt.Errorf("recorded %v, sampled %v", s.recorded, s.sc.IsSampled())
	}
	want := [3]string{s.sc.TraceID().String(), s.sc.SpanID().String(), decision}
	tp := sentTraceparent.FindStringSubmatch(s.sent.Get("traceparent"))
	single := sentB3.FindStringSubmatch(s.sent.Get("b3"))
	if tp == nil || single == nil || [3]string(tp[1:]) != want || [3]string(single[1:]) != want {
		return fmt.Errorf("sent traceparent %q and b3 %q for %v", s.sent.Get("traceparent"), s.sent.Get("b3"), want)
	}
	several := [3]string{s.sent.Get("X-B3-TraceId"), s.sent.Get("X-B3-SpanId"), s.sent.Get("X-B3-Sampled")}
	if several != want || !sentTraceID.MatchString(several[0]) || !sentSpanID.MatchString(several[1]) {
		return fmt.Errorf("sent X-B3-* %v for %v", several, want)
	}
	n := 5
	if got := s.sent.Get("tracestate"); got != "" {
		if got != tracestate {
			return fmt.Errorf("sent tracestate %q", got)
		}
		n++
	}
	if len(s.sent) != n {
		return fmt.Errorf("sent %v", s.sent)
	}
	return nil
}

// b3Input is what a caller sent in the B3 headers.
type b3Input struct{ single, traceID, spanID, sampled, flags string }

// holdsTrace reports whether the headers hold the trace ID, in lower case:
// whole, or its low half for one of 64 bits.
func (in b3Input) holdsTrace(id oteltrace.TraceID) bool {
	trace := id.String()
	if strings.Contains(in.single, trace) || strings.Contains(in.traceID, trace) {
		return true
	}
	return strings.HasPrefix(trace, "0000000000000000") && (strings.Contains(in.single, trace[16:]) || strings.Contains(in.traceID, trace[16:]))
}

// holds reports whether the caller's context could have come from the
// headers: its trace ID and its span ID are in them, it has nothing else,
// and it is sampled only if they asked.
func (in b3Input) holds(parent oteltrace.SpanContext) bool {
	span := parent.SpanID().String()
	if !parent.IsRemote() || parent.TraceState().Len() != 0 || parent.TraceFlags()&^oteltrace.FlagsSampled != 0 {
		return false
	}
	if !in.holdsTrace(parent.TraceID()) || !(strings.Contains(in.single, span) || strings.Contains(in.spanID, span)) {
		return false
	}
	d := in.singleDecision()
	asked := d == '1' || d == 'd' || in.flags == "1" || strings.EqualFold(in.sampled, "1") || strings.EqualFold(in.sampled, "true")
	return asked || !parent.IsSampled()
}

// singleDecision is the sampling state of the b3 header, where the B3
// propagator of OpenTelemetry reads it: after a trace ID of 16 or 32
// characters, a dash, the 16 characters of the span ID and one character
// more, which it does not compare with a dash. 0 when there is none.
func (in b3Input) singleDecision() byte {
	h, n := in.single, 0
	switch {
	case len(h) > 16 && h[16] == '-':
		n = 16
	case len(h) > 32 && h[32] == '-':
		n = 32
	default:
		return 0
	}
	if i := n + 1 + 16 + 1; len(h) > i {
		return h[i]
	}
	return 0
}

var fuzzB3 struct {
	sync.Once
	alone, after, off *fuzzServer
	err               error
}

// FuzzB3Headers sends arbitrary B3 headers, as any caller can, to a service
// that reads B3, to one that reads traceparent and then B3, and to one whose
// sampler drops every trace. Nothing may panic or fail the request; a trace
// is continued only with IDs that the headers hold; a trace is recorded only
// if the sampler allows it; and what goes to the next service is always the
// context of the request span, the same in every format, never the text of
// a header.
func FuzzB3Headers(f *testing.F) {
	fuzzB3.Do(func() {
		var errs [3]error
		fuzzB3.alone, errs[0] = newFuzzServer(Propagator("b3"), sdktrace.ParentBased(sdktrace.AlwaysSample()))
		fuzzB3.after, errs[1] = newFuzzServer(Propagator("tracecontext", "b3multi"), sdktrace.ParentBased(sdktrace.AlwaysSample()))
		fuzzB3.off, errs[2] = newFuzzServer(Propagator("b3multi", "b3"), sdktrace.NeverSample())
		fuzzB3.err = errors.Join(errs[:]...)
	})
	if fuzzB3.err != nil {
		f.Fatal(fuzzB3.err)
	}
	const (
		trace = "463ac35c9f6413ad48485a3953bb6124"
		span  = "0020000000000001"
		w3c   = "4bf92f3577b34da6a3ce929d0e0e4736"
		state = "vendor=value"
	)
	for _, s := range [][5]string{
		{trace + "-" + span + "-1"},
		{trace + "-" + span + "-d"},
		{trace + "-" + span + "-0"},
		{trace + "-" + span},
		{trace + "-" + span + "-1-00000000000000aa"},
		{trace[16:] + "-" + span + "-1"},
		{trace[16:] + "-" + span + "01"}, // read as sampled: the dash is not checked
		{"d"}, {"1"}, {"0"},
		{"", trace, span, "1", ""},
		{"", trace, span, "true", ""},
		{"", trace, span, "", "1"},
		{"", trace, span, "0", "1"},
		{"", trace[16:], span, "", ""},
		{"", "", "", "", "1"},
		{"x", trace, span, "1", ""},
		{trace + "-" + span + "-1", strings.Repeat("a", 32), span, "0", ""},
		{strings.ToUpper(trace) + "-" + span + "-1"},
		{trace + "-" + span + "-1\r\nX-Injected: 1"},
		{strings.Repeat("0", 32) + "-" + span + "-1", strings.Repeat("0", 32), strings.Repeat("0", 16), "2", "d"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4])
	}
	f.Fuzz(func(t *testing.T, single, traceID, spanID, sampled, flags string) {
		in := b3Input{single, traceID, spanID, sampled, flags}
		header := http.Header{}
		for name, v := range map[string]string{"B3": single, "X-B3-Traceid": traceID, "X-B3-Spanid": spanID, "X-B3-Sampled": sampled, "X-B3-Flags": flags} {
			if v != "" {
				header[name] = []string{v}
			}
		}

		s := fuzzB3.alone
		if code := s.serve(header); code != 200 {
			t.Fatalf("B3 alone: status %d", code)
		}
		if err := s.checkSent(""); err != nil {
			t.Fatalf("B3 alone: %v", err)
		}
		if s.recorded && s.parent.IsValid() && !in.holds(s.parent) {
			t.Fatalf("B3 alone: continued %s-%s (sampled %v), which the headers do not hold", s.parent.TraceID(), s.parent.SpanID(), s.parent.IsSampled())
		}

		// After traceparent: either the B3 headers hold a context, or the
		// context of traceparent stays whole.
		s = fuzzB3.after
		header.Set("traceparent", "00-"+w3c+"-"+span+"-00")
		header.Set("tracestate", state)
		if code := s.serve(header); code != 200 {
			t.Fatalf("after traceparent: status %d", code)
		}
		if err := s.checkSent(state); err != nil {
			t.Fatalf("after traceparent: %v", err)
		}
		if s.sent.Get("tracestate") != "" {
			// The trace state travels only with the context of traceparent,
			// which was not sampled.
			if s.sc.TraceID().String() != w3c || s.recorded {
				t.Fatalf("after traceparent: the context of traceparent changed: trace %s, recorded %v", s.sc.TraceID(), s.recorded)
			}
		} else if !in.holdsTrace(s.sc.TraceID()) || s.recorded && !in.holds(s.parent) {
			t.Fatalf("after traceparent: trace %s is in no header (sent %v)", s.sc.TraceID(), s.sent)
		}

		// A sampler that drops everything: no header records the trace.
		s = fuzzB3.off
		if code := s.serve(header); code != 200 {
			t.Fatalf("always off: status %d", code)
		}
		if err := s.checkSent(""); err != nil {
			t.Fatalf("always off: %v", err)
		}
		if s.recorded || s.sc.IsSampled() {
			t.Fatal("always off: the headers recorded the trace")
		}
	})
}
