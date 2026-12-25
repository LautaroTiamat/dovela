package oteldovela

import (
	"context"
	"slices"

	"go.opentelemetry.io/contrib/propagators/b3"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"
)

// propagator is the propagator of Setup: the named ones in the order of the
// list, then ExtraPropagators in their order, without the nil entries. With
// no extra propagator it is the value Propagator returns, as before.
func (s Settings) propagator() propagation.TextMapPropagator {
	named := Propagator(s.Propagators...)
	var extra []propagation.TextMapPropagator
	for _, p := range s.ExtraPropagators {
		if p != nil {
			extra = append(extra, p)
		}
	}
	if len(extra) == 0 {
		return named
	}
	return propagation.NewCompositeTextMapPropagator(append([]propagation.TextMapPropagator{named}, extra...)...)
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
