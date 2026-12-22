package oteldovela

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/LautaroTiamat/dovela"
	strace "github.com/LautaroTiamat/dovela/trace"
)

// Two statements that differ in one attribute never share a series, and the
// cache of their options does not grow without end.
func TestOptionCache(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	obs, err := NewObserver(Config{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		obs.Spans.Query(t.Context(), strace.Query{SQL: "\n\tselect 1", System: "pgx"})
		obs.Spans.Query(t.Context(), strace.Query{SQL: "SELECT 1", System: "pgx", Err: errors.New("x")})
		obs.Spans.Query(t.Context(), strace.Query{SQL: "SELECT 1", System: "pgx", Tables: []string{"a"}})
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	series := 0
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if h, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == "db.client.operation.duration" {
			for _, p := range h.DataPoints {
				series++
				if op, _ := p.Attributes.Value("db.operation.name"); p.Count != 3 || op.AsString() != "SELECT" {
					t.Errorf("series %v: %d", p.Attributes.ToSlice(), p.Count)
				}
			}
		}
	}
	if series != 3 {
		t.Errorf("%d series, want 3", series)
	}

	var c optionCache[string]
	for i := range maxCached + 100 {
		c.get(fmt.Sprint(i), func() []attribute.KeyValue { return nil })
	}
	if n := c.n.Load(); n != maxCached {
		t.Errorf("%d options kept", n)
	}
}

// A signal whose collector hangs does not keep the others from flushing.
func TestShutdownAtOnce(t *testing.T) {
	flushed := make(chan struct{})
	err := shutdown([]func(context.Context) error{
		func(context.Context) error { close(flushed); return nil },
		func(ctx context.Context) error {
			select {
			case <-flushed:
				return errors.New("after the other")
			case <-time.After(4 * time.Second):
				return errors.New("alone")
			}
		},
	})
	if err == nil || err.Error() != "oteldovela: stopping: after the other" {
		t.Error(err)
	}
}

// BenchmarkObserver is what telemetry adds to a request with three spans and
// two statements, with metrics only.
func BenchmarkObserver(b *testing.B) {
	obs, err := NewObserver(Config{MeterProvider: sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))})
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		for _, l := range []string{"handler", "service", "adapter"} {
			obs.Spans.SpanEnd(ctx, strace.SpanInfo{Component: l}, nil)
		}
		for range 2 {
			obs.Spans.Query(ctx, strace.Query{SQL: "SELECT id, title, price FROM books WHERE id = $1 ORDER BY id", System: "pgx", Tables: []string{"books"}})
		}
		obs.RequestEnd(ctx, dovela.RequestEvent{Method: "GET", Route: "/books/{id}", Status: 200})
	}
}
