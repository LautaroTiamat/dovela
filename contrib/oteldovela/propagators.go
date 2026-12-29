package oteldovela

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/propagators/b3"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// propagator is the propagator of Setup: the named ones in the order of the
// list, then ExtraPropagators in their order, without the nil entries and
// each one guarded; log gets their panics. With no extra propagator it is
// the value Propagator returns, as before.
func (s Settings) propagator(log *slog.Logger) propagation.TextMapPropagator {
	named := Propagator(s.Propagators...)
	var extra []propagation.TextMapPropagator
	for _, p := range s.ExtraPropagators {
		if !missing(p) {
			extra = append(extra, &guarded{next: p, log: log})
		}
	}
	if len(extra) == 0 {
		return named
	}
	return propagation.NewCompositeTextMapPropagator(append([]propagation.TextMapPropagator{named}, extra...)...)
}

// missing reports whether p is nil or a nil pointer, which is what a
// variable of a pointer type that was never set leaves in the list.
func missing(p propagation.TextMapPropagator) bool {
	if p == nil {
		return true
	}
	v := reflect.ValueOf(p)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

// guarded is one of ExtraPropagators. Its code is not of this package and it
// reads every request before the server can recover a panic, so a panic of
// that code ends here: the call goes on without that format, and an error
// says which propagator it was, at most once a minute.
type guarded struct {
	next propagation.TextMapPropagator
	log  *slog.Logger
	last atomic.Int64 // when the last error was logged
}

func (g *guarded) Extract(ctx context.Context, carrier propagation.TextMapCarrier) (out context.Context) {
	defer func() {
		if v := recover(); v != nil {
			out = ctx
			g.report("Extract", v)
		}
	}()
	return g.next.Extract(ctx, carrier)
}

// Inject keeps what next wrote before the panic: it cannot be taken back.
func (g *guarded) Inject(ctx context.Context, carrier propagation.TextMapCarrier) {
	defer func() {
		if v := recover(); v != nil {
			g.report("Inject", v)
		}
	}()
	g.next.Inject(ctx, carrier)
}

// Fields returns nothing after a panic.
func (g *guarded) Fields() []string {
	defer func() {
		if v := recover(); v != nil {
			g.report("Fields", v)
		}
	}()
	return g.next.Fields()
}

// report logs the panic v of a method of next. The text of a panic may quote
// a header of the request, so only its type is logged.
func (g *guarded) report(method string, v any) {
	now := time.Now().UnixNano()
	prev := g.last.Load()
	if now-prev < int64(time.Minute) || !g.last.CompareAndSwap(prev, now) {
		return
	}
	g.log.Error("oteldovela: an extra propagator panicked; the call continues without it",
		"propagator", fmt.Sprintf("%T", g.next), "method", method, "panic", fmt.Sprintf("%T", v))
}

// b3Format reads and writes the Zipkin B3 headers with the propagator of
// OpenTelemetry, and gives the caller the say that traceparent gives and no
// more. The headers come from anyone, so only three things are kept from
// them: the trace ID, the span ID and whether the trace is sampled.
//
//   - The debug flag (b3: …-d, X-B3-Flags: 1) is read as sampled. It is not
//     kept in the context, so it is never sent on as debug: a caller cannot
//     make the services behind this one record a trace that the sampler of
//     this one dropped.
//   - Headers without a valid trace ID and span ID leave nothing in the
//     context.
//   - What is written is the context of the current span and its own
//     sampling decision, as traceparent does. Without a valid context no
//     header is written.
type b3Format struct {
	next propagation.TextMapPropagator
}

// newB3 returns the B3 propagator that writes with enc. It reads both
// encodings.
func newB3(enc b3.Encoding) propagation.TextMapPropagator {
	return b3Format{next: b3.New(b3.WithInjectEncoding(enc))}
}

func (p b3Format) Extract(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	// Read into an empty context: the marks the B3 propagator leaves next to
	// the span context (debug, no decision yet) stay there.
	sc := oteltrace.SpanContextFromContext(p.next.Extract(context.Background(), carrier))
	if !sc.IsValid() {
		return ctx
	}
	return oteltrace.ContextWithRemoteSpanContext(ctx, oteltrace.NewSpanContext(oteltrace.SpanContextConfig{
		TraceID:    sc.TraceID(),
		SpanID:     sc.SpanID(),
		TraceFlags: sc.TraceFlags() & oteltrace.FlagsSampled,
	}))
}

func (p b3Format) Inject(ctx context.Context, carrier propagation.TextMapCarrier) {
	sc := oteltrace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return
	}
	// Written from the span context alone, for the same reason.
	p.next.Inject(oteltrace.ContextWithSpanContext(context.Background(), sc), carrier)
}

// Fields are the headers Inject may write: never X-B3-Flags.
func (p b3Format) Fields() []string {
	return slices.DeleteFunc(p.next.Fields(), func(name string) bool { return name == "x-b3-flags" })
}
