package oteldovela

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/schedule"
	strace "github.com/LautaroTiamat/dovela/trace"
)

// The attributes of the metrics and spans of scheduled tasks.
const (
	attrTask    = "dovela.task"
	attrTrigger = "dovela.task.trigger"
	attrRetry   = "dovela.task.retry"
)

// taskBuckets go from a moment to hours.
var taskBuckets = []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30, 60, 300, 600, 1800, 3600, 7200}

// ScheduleHooks returns hooks for schedule.WithHooks. With traces on, each run
// of a task is a trace, with the spans and statements of what it calls, and the
// records it logs carry its trace_id. With metrics on, they count the runs,
// dovela.schedule.runs, and time them, dovela.schedule.run.duration, by task
// and outcome (success, failed, timeout, interrupted, lost, skipped). The
// attribute dovela.task.retry of the count tells the runs that will be
// repeated from those that wait for the next occurrence. While both are off
// the hooks are empty.
func (t *Telemetry) ScheduleHooks() schedule.Hooks {
	if !t.Enabled() {
		return schedule.Hooks{}
	}
	var runs metric.Int64Counter
	var took metric.Float64Histogram
	if t.meter != nil {
		var err error
		runs, err = t.meter.Int64Counter("dovela.schedule.runs",
			metric.WithUnit("{run}"), metric.WithDescription("Runs of scheduled tasks, by task and outcome (success, failed, timeout, interrupted, lost, skipped)."))
		if err == nil {
			took, err = t.meter.Float64Histogram("dovela.schedule.run.duration",
				metric.WithUnit("s"), metric.WithDescription("How long the runs of scheduled tasks took, by task and outcome."),
				metric.WithExplicitBucketBoundaries(taskBuckets...))
		}
		if err != nil {
			t.logger().Warn("oteldovela: cannot create the metrics of scheduled tasks", "error", err.Error())
			runs, took = nil, nil
		}
	}
	type spanKey struct{}
	return schedule.Hooks{
		Started: func(ctx context.Context, r schedule.Run) context.Context {
			if t.spans != nil {
				ctx = strace.WithHooks(ctx, t.spans)
			}
			if t.tracer == nil {
				return ctx
			}
			ctx, span := t.tracer.Start(ctx, "schedule "+r.Task, oteltrace.WithNewRoot(), oteltrace.WithAttributes(
				attribute.String(attrTask, r.Task),
				attribute.String(attrTrigger, r.Trigger),
				attribute.String("dovela.task.run_id", r.ID),
				attribute.Int("dovela.task.attempt", r.Attempt),
			))
			return context.WithValue(ctx, spanKey{}, span)
		},
		Finished: func(ctx context.Context, r schedule.Run) {
			outcome := attribute.String(attrOutcome, r.Outcome)
			// No span: the run was skipped, or was lost by another replica.
			if span, ok := ctx.Value(spanKey{}).(oteltrace.Span); ok {
				span.SetAttributes(outcome)
				if r.Outcome != schedule.OutcomeSuccess {
					span.SetStatus(codes.Error, r.Outcome)
				}
				span.End()
			}
			if runs == nil {
				return
			}
			name := attribute.String(attrTask, r.Task)
			runs.Add(ctx, 1, metric.WithAttributes(name, outcome, attribute.Bool(attrRetry, !r.RetryAt.IsZero())))
			if r.Outcome != schedule.OutcomeSkipped {
				took.Record(ctx, r.Finished.Sub(r.Started).Seconds(), metric.WithAttributes(name, outcome))
			}
		},
	}
}

// ObserveTasks exports where the scheduled tasks stand, read at each
// collection, by task: dovela.schedule.last_success_age (seconds since it last
// succeeded; absent until it does), dovela.schedule.delay (seconds it is late
// to start; 0 when it is not due, or is running) and dovela.schedule.paused (1 while it
// is paused). Every replica reads the same state, so aggregate them with max,
// not sum. The age is the one to alert on, with a threshold per task: it grows
// whatever the reason the task does not finish. It does nothing while metrics
// are off.
func (t *Telemetry) ObserveTasks(a dovela.TaskAdmin) error {
	if t == nil || t.meter == nil {
		return nil
	}
	age, err := t.meter.Float64ObservableGauge("dovela.schedule.last_success_age",
		metric.WithUnit("s"), metric.WithDescription("Time since the scheduled task last succeeded (absent until it does)."))
	if err != nil {
		return err
	}
	delay, err := t.meter.Float64ObservableGauge("dovela.schedule.delay",
		metric.WithUnit("s"), metric.WithDescription("How late the scheduled task is to start (0 when it is not due, or is running)."))
	if err != nil {
		return err
	}
	paused, err := t.meter.Int64ObservableGauge("dovela.schedule.paused",
		metric.WithDescription("1 while the scheduled task is paused, 0 otherwise."))
	if err != nil {
		return err
	}
	warn := t.warnEvery(5 * time.Minute)
	_, err = t.meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		ctx, cancel := context.WithTimeout(ctx, observeTimeout)
		defer cancel()
		tasks, err := a.ScheduledTasks(ctx)
		if err != nil {
			// No values this time, as ObserveOutbox.
			warn("oteldovela: reading the scheduled tasks failed", err)
			return nil
		}
		for _, e := range tasks {
			name := metric.WithAttributes(attribute.String(attrTask, e.Name))
			if !e.LastSuccess.IsZero() {
				o.ObserveFloat64(age, ageOf(e.LastSuccess), name)
			}
			late := 0.0
			if e.Running == nil {
				late = ageOf(e.Next)
			}
			o.ObserveFloat64(delay, late, name)
			stopped := int64(0)
			if e.Paused {
				stopped = 1
			}
			o.ObserveInt64(paused, stopped, name)
		}
		return nil
	}, age, delay, paused)
	return err
}
