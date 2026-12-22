package oteldovela

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/LautaroTiamat/dovela/messaging"
)

func TestObserveQueue(t *testing.T) {
	tel, reader, _ := metered()
	bl := &backlog{b: messaging.Backlog{Pending: 4, Failed: 1, Oldest: time.Now().Add(-time.Minute)}}
	if err := tel.ObserveQueue(bl); err != nil {
		t.Fatal(err)
	}
	got := collect(t, reader)
	if got["dovela.messaging.queue.pending{}"] != 4 || got["dovela.messaging.queue.failed{}"] != 1 {
		t.Errorf("%v", got)
	}
	if a := got["dovela.messaging.queue.oldest_age{}"]; a < 59 || a > 120 {
		t.Errorf("age %v", a)
	}
	for _, tel := range []*Telemetry{nil, {}} {
		if err := tel.ObserveQueue(bl); err != nil {
			t.Error(err)
		}
	}
}

// The function of a route has a span, in the trace its message brings.
func TestHandleSpan(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	tel := &Telemetry{tracing: true, tracer: sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer(scope)}
	h := tel.ConsumerHooks()
	if h.Handled != nil {
		t.Error("metrics while they are off")
	}
	d := messaging.Delivery{Attempt: 2, Message: messaging.Message{ID: "m", Topic: "invoice.send", Headers: map[string]string{"Traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}}}
	ctx, end := h.Started(context.Background(), d)
	if !oteltrace.SpanContextFromContext(ctx).IsValid() {
		t.Error("no span in the context")
	}
	end(messaging.OutcomeAcknowledged)
	_, end = h.Started(context.Background(), messaging.Delivery{Attempt: 1, Message: messaging.Message{Topic: "x"}})
	end(messaging.OutcomeRetry)
	got := spans.Ended()
	if len(got) != 2 {
		t.Fatalf("%d spans", len(got))
	}
	if s := got[0]; s.Name() != "process invoice.send" || s.SpanKind() != oteltrace.SpanKindConsumer || s.Parent().TraceID().String() != "0af7651916cd43dd8448eb211c80319c" || s.Status().Code != codes.Unset {
		t.Errorf("%s %s %s %v", s.Name(), s.SpanKind(), s.Parent().TraceID(), s.Status())
	}
	if s := got[1]; s.Parent().IsValid() || s.Status().Code != codes.Error {
		t.Errorf("%v %v", s.Parent(), s.Status())
	}
	if (&Telemetry{}).ConsumerHooks().Started != nil {
		t.Error("spans while traces are off")
	}
}
