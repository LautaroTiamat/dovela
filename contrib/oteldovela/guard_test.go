package oteldovela

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/LautaroTiamat/dovela"
)

// secretHeader is a header value that must never reach a log.
const secretHeader = "s3cret-header-value"

// panicLine is in the error that a panicking extra propagator leaves.
const panicLine = "an extra propagator panicked"

// logLines is a log that several goroutines write.
type logLines struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// panics are the lines of the log about a propagator that panicked.
func (l *logLines) panics() []string {
	var out []string
	for line := range strings.SplitSeq(l.String(), "\n") {
		if strings.Contains(line, panicLine) {
			out = append(out, line)
		}
	}
	return out
}

// brokenFormat is a propagator of the application with a bug: the chosen
// methods panic, quoting the header as a careless parser does. The others
// work like headerFormat with the header x-broken.
type brokenFormat struct{ extract, inject, fields bool }

func (p brokenFormat) Extract(ctx context.Context, c propagation.TextMapCarrier) context.Context {
	if p.extract {
		panic("cannot parse " + c.Get("x-broken"))
	}
	return headerFormat{"x-broken"}.Extract(ctx, c)
}

func (p brokenFormat) Inject(ctx context.Context, c propagation.TextMapCarrier) {
	if p.inject {
		c.Set("x-broken", "half")
		panic(errors.New("cannot write after " + secretHeader))
	}
	headerFormat{"x-broken"}.Inject(ctx, c)
}

func (p brokenFormat) Fields() []string {
	if p.fields {
		panic("no fields for " + secretHeader)
	}
	return []string{"x-broken"}
}

// pointerFormat is a propagator that is used through a pointer: a variable
// of its type that was never set panics in every method.
type pointerFormat struct{ headerFormat }

// setupLogged is setupTraces with the log of the service.
func setupLogged(t *testing.T, s Settings) (*dovela.Service, *tracetest.SpanRecorder, *logLines) {
	t.Helper()
	collector(t)
	svc := service(t)
	logs := &logLines{}
	svc.Logger = slog.New(slog.NewJSONHandler(logs, nil))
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
	return svc, spans, logs
}

// A bug in a propagator of the application does not cut the requests: they
// are answered, the formats listed around it are still read and written, and
// one error names the propagator without quoting any header.
func TestExtraPropagatorPanics(t *testing.T) {
	const own = "abcdefabcdefabcdefabcdefabcdefab"
	for _, tc := range []struct {
		broken brokenFormat
		method string
		panic  string
	}{
		{brokenFormat{extract: true}, "Extract", "string"},
		{brokenFormat{inject: true}, "Inject", "*errors.errorString"},
		{brokenFormat{extract: true, inject: true, fields: true}, "Extract", "string"},
	} {
		// The broken one is in the middle: after traceparent and before the
		// format whose trace the request continues.
		svc, spans, logs := setupLogged(t, Settings{ExtraPropagators: []propagation.TextMapPropagator{tc.broken, headerFormat{"x-own-trace"}}})
		for range 3 {
			sent := http.Header{}
			code := served(t, svc, "/items/1", map[string]string{"x-broken": secretHeader, "x-own-trace": own + ":" + b3Span, "traceparent": w3cParent}, func(ctx context.Context) {
				otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(sent))
			})
			if code != 200 {
				t.Fatalf("%+v: status %d", tc.broken, code)
			}
			if !strings.Contains(sent.Get("traceparent"), own) || !strings.HasPrefix(sent.Get("x-own-trace"), own+":") {
				t.Errorf("%+v: the other formats wrote %v", tc.broken, sent)
			}
			// What the broken one wrote before its panic stays; without a
			// panic it writes its header.
			if got := sent.Get("x-broken"); tc.broken.inject && got != "half" || !tc.broken.inject && !strings.HasPrefix(got, own+":") {
				t.Errorf("%+v: x-broken sent %q", tc.broken, got)
			}
		}
		reqs := requestSpans(spans.Ended())
		if len(reqs) != 3 {
			t.Fatalf("%+v: %d request spans", tc.broken, len(reqs))
		}
		for _, s := range reqs {
			if got := s.SpanContext().TraceID().String(); got != own || !s.Parent().IsRemote() {
				t.Errorf("%+v: the request continued trace %s", tc.broken, got)
			}
		}
		lines := logs.panics()
		if len(lines) != 1 {
			t.Fatalf("%+v: %d errors for three requests: %v", tc.broken, len(lines), lines)
		}
		for _, want := range []string{`"level":"ERROR"`, `"propagator":"oteldovela.brokenFormat"`, `"method":"` + tc.method + `"`, `"panic":"` + tc.panic + `"`} {
			if !strings.Contains(lines[0], want) {
				t.Errorf("%+v: the error misses %s: %s", tc.broken, want, lines[0])
			}
		}
		if strings.Contains(logs.String(), secretHeader) || strings.Contains(lines[0], "cannot") || strings.Contains(lines[0], "no fields") || strings.Contains(lines[0], own) {
			t.Errorf("%+v: the log quotes the request or the panic: %s", tc.broken, logs)
		}
	}
}

// A pointer that was never set is skipped like a nil entry: the propagator
// is the one without it, and nothing is logged.
func TestExtraPropagatorNilPointer(t *testing.T) {
	var unset *pointerFormat
	svc, spans, logs := setupLogged(t, Settings{ExtraPropagators: []propagation.TextMapPropagator{unset, nil}})
	if got := fields(otel.GetTextMapPropagator()); !slices.Equal(got, []string{"traceparent", "tracestate"}) {
		t.Errorf("the propagator writes %v", got)
	}
	sent := http.Header{}
	code := served(t, svc, "/items/1", map[string]string{"x-own-trace": "abcdefabcdefabcdefabcdefabcdefab:" + b3Span, "traceparent": w3cParent}, func(ctx context.Context) {
		otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(sent))
	})
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	reqs := requestSpans(spans.Ended())
	if len(reqs) != 1 || reqs[0].SpanContext().TraceID().String() != w3cTrace {
		t.Errorf("request spans %v", reqs)
	}
	if len(sent) != 1 || !strings.Contains(sent.Get("traceparent"), w3cTrace) {
		t.Errorf("sent %v", sent)
	}
	if lines := logs.panics(); len(lines) != 0 {
		t.Errorf("a nil pointer was called: %v", lines)
	}

	// A pointer that is set is a propagator like any other.
	svc, spans, logs = setupLogged(t, Settings{Propagators: []string{"none"}, ExtraPropagators: []propagation.TextMapPropagator{unset, &pointerFormat{headerFormat{"x-own-trace"}}}})
	if got := fields(otel.GetTextMapPropagator()); !slices.Equal(got, []string{"x-own-trace"}) {
		t.Errorf("the propagator writes %v", got)
	}
	served(t, svc, "/items/1", map[string]string{"x-own-trace": "abcdefabcdefabcdefabcdefabcdefab:" + b3Span}, nil)
	if reqs := requestSpans(spans.Ended()); len(reqs) != 1 || reqs[0].SpanContext().TraceID().String() != "abcdefabcdefabcdefabcdefabcdefab" {
		t.Errorf("request spans %v", reqs)
	}
	if lines := logs.panics(); len(lines) != 0 {
		t.Errorf("errors: %v", lines)
	}
}
