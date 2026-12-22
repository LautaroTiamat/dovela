package oteldovela

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/schedule"
	"github.com/LautaroTiamat/dovela/trace"
)

func TestScheduleHooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tel, reader, _ := metered()
		spans := tracetest.NewSpanRecorder()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
		obs, err := NewObserver(Config{TracerProvider: tp})
		if err != nil {
			t.Fatal(err)
		}
		tel.tracer, tel.spans, tel.tracing = tp.Tracer(scope), obs.Spans, true

		s := schedule.New(schedule.NewMemoryStore(), schedule.Settings{TimeZone: "UTC"}, schedule.WithLogger(slog.New(slog.DiscardHandler)), schedule.WithHooks(tel.ScheduleHooks()))
		s.Cron("purge", "0 3 * * *", func(ctx context.Context) error {
			_, span := trace.Start(ctx, trace.Layer("usecase"), "History.Purge")
			time.Sleep(2 * time.Second)
			span.End(nil)
			if r, _ := schedule.FromContext(ctx); r.Attempt == 1 {
				return errors.New("no")
			}
			return nil
		})
		if err := tel.ObserveTasks(s); err != nil {
			t.Fatal(err)
		}
		done := make(chan error)
		go func() { done <- s.Serve(t.Context(), nil) }()
		time.Sleep(4 * time.Hour)
		if err := s.PauseTask(t.Context(), "purge", true); err != nil {
			t.Fatal(err)
		}
		got := collect(t, reader)
		for k, want := range map[string]float64{
			"dovela.schedule.runs{dovela.task=purge,dovela.task.retry=true,outcome=failed}":   1,
			"dovela.schedule.runs{dovela.task=purge,dovela.task.retry=false,outcome=success}": 1,
			"dovela.schedule.run.duration{dovela.task=purge,outcome=success}.count":           1,
			"dovela.schedule.last_success_age{dovela.task=purge}":                             3600 - 30 - 4,
			"dovela.schedule.delay{dovela.task=purge}":                                        0,
		} {
			if v, ok := got[k]; !ok || v != want {
				t.Errorf("%s = %v %v, want %v", k, v, ok, want)
			}
		}
		if t.Failed() {
			t.Log(slices.Sorted(maps.Keys(got)))
		}
		ended := spans.Ended()
		if len(ended) != 4 {
			t.Fatalf("%d spans", len(ended))
		}
		inner, outer := ended[0], ended[1]
		if outer.Name() != "schedule purge" || inner.Name() != "History.Purge" || inner.Parent().SpanID() != outer.SpanContext().SpanID() || outer.Status().Description != "failed" || ended[3].Status().Description != "" {
			t.Errorf("%s in %s, %+v", inner.Name(), outer.Name(), outer.Status())
		}
		if ended[3].SpanContext().TraceID() == outer.SpanContext().TraceID() {
			t.Error("two runs in one trace")
		}
		if err := s.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
		<-done
	})
}

type brokenTasks struct{ dovela.TaskAdmin }

func (brokenTasks) ScheduledTasks(context.Context) ([]dovela.ScheduledTask, error) {
	return nil, errors.New("down")
}

func TestScheduleMetricsOffAndDown(t *testing.T) {
	var off *Telemetry
	if h := off.ScheduleHooks(); h.Started != nil || h.Finished != nil || off.ObserveTasks(nil) != nil {
		t.Error("a nil telemetry does something")
	}
	tel, reader, logs := metered()
	if err := tel.ObserveTasks(brokenTasks{}); err != nil {
		t.Fatal(err)
	}
	if got := collect(t, reader); len(got) != 0 || !strings.Contains(logs.String(), "reading the scheduled tasks failed") {
		t.Errorf("%v %s", got, logs)
	}
	// A run lost by another replica: counted, without a span.
	tel.ScheduleHooks().Finished(t.Context(), schedule.Run{Task: "a", Outcome: schedule.OutcomeLost})
	tel.ScheduleHooks().Started(t.Context(), schedule.Run{Task: "a"})
}
