package oteldovela

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/LautaroTiamat/dovela/messaging"
	strace "github.com/LautaroTiamat/dovela/trace"
)

// The attributes of the messaging metrics. Topic and group follow the
// OpenTelemetry semantic conventions; Prometheus shows them as
// messaging_destination_name and messaging_consumer_group_name.
const (
	attrTopic   = "messaging.destination.name"
	attrGroup   = "messaging.consumer.group.name"
	attrOutcome = "outcome"
	attrReason  = "reason"
)

// observeTimeout bounds the read of a gauge at collection time, so a broker
// or database that hangs does not hold the scrape.
const observeTimeout = time.Second

// RelayHooks returns hooks for messaging.WithRelayHooks that count the
// messages the relay handles: dovela.messaging.relayed, by topic and outcome
// (published, retry, set_aside). Alert on set_aside: those messages wait for
// an operator. While metrics are off the hooks are empty.
func (t *Telemetry) RelayHooks() messaging.RelayHooks {
	if t == nil || t.meter == nil {
		return messaging.RelayHooks{}
	}
	relayed, err := t.meter.Int64Counter("dovela.messaging.relayed",
		metric.WithUnit("{message}"), metric.WithDescription("Messages the outbox relay handled, by topic and outcome (published, retry, set_aside)."))
	if err != nil {
		t.logger().Warn("oteldovela: cannot create the relay metrics", "error", err.Error())
		return messaging.RelayHooks{}
	}
	return messaging.RelayHooks{Relayed: func(topic, outcome string, n int) {
		relayed.Add(context.Background(), int64(n), metric.WithAttributes(attribute.String(attrTopic, topic), attribute.String(attrOutcome, outcome)))
	}}
}

// ConsumerHooks returns hooks for messaging.WithConsumerHooks that count the
// deliveries a consumer handles, dovela.messaging.handled, and time them,
// dovela.messaging.handle.duration, by topic and outcome (acknowledged,
// duplicate, retry, rejected). With traces on, the functions of the routes
// (messaging.Route.Handle) have a span, "process <topic>", with the calls and
// statements of what they run; it follows the trace of the message's
// traceparent header, if it has one. While both are off the hooks are empty.
func (t *Telemetry) ConsumerHooks() messaging.ConsumerHooks {
	if t == nil {
		return messaging.ConsumerHooks{}
	}
	h := t.consumerMetrics()
	if t.tracer == nil {
		return h
	}
	prop := propagation.TraceContext{}
	h.Started = func(ctx context.Context, d messaging.Delivery) (context.Context, func(string)) {
		if t.spans != nil {
			ctx = strace.WithHooks(ctx, t.spans)
		}
		headers := propagation.MapCarrier{}
		for k, v := range d.Headers {
			headers[strings.ToLower(k)] = v
		}
		ctx, span := t.tracer.Start(prop.Extract(ctx, headers), "process "+d.Topic, oteltrace.WithSpanKind(oteltrace.SpanKindConsumer), oteltrace.WithAttributes(
			attribute.String(attrTopic, d.Topic),
			attribute.String("messaging.operation.type", "process"),
			attribute.String("messaging.message.id", d.ID),
			attribute.Int("dovela.messaging.attempt", d.Attempt),
		))
		return ctx, func(outcome string) {
			span.SetAttributes(attribute.String(attrOutcome, outcome))
			if outcome != messaging.OutcomeAcknowledged {
				span.SetStatus(codes.Error, outcome)
			}
			span.End()
		}
	}
	return h
}

func (t *Telemetry) consumerMetrics() messaging.ConsumerHooks {
	if t.meter == nil {
		return messaging.ConsumerHooks{}
	}
	handled, err := t.meter.Int64Counter("dovela.messaging.handled",
		metric.WithUnit("{message}"), metric.WithDescription("Deliveries a consumer handled, by topic and outcome (acknowledged, duplicate, retry, rejected)."))
	if err != nil {
		t.logger().Warn("oteldovela: cannot create the consumer metrics", "error", err.Error())
		return messaging.ConsumerHooks{}
	}
	took, err := t.meter.Float64Histogram("dovela.messaging.handle.duration",
		metric.WithUnit("s"), metric.WithDescription("How long a consumer took to handle a delivery, by topic and outcome."),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30))
	if err != nil {
		t.logger().Warn("oteldovela: cannot create the consumer metrics", "error", err.Error())
		return messaging.ConsumerHooks{}
	}
	return messaging.ConsumerHooks{Handled: func(topic, outcome string, d time.Duration) {
		attrs := metric.WithAttributes(attribute.String(attrTopic, topic), attribute.String(attrOutcome, outcome))
		handled.Add(context.Background(), 1, attrs)
		took.Record(context.Background(), d.Seconds(), attrs)
	}}
}

// ObserveOutbox exports the backlog of an outbox store, read at each
// collection: dovela.messaging.outbox.pending (messages waiting to be
// published), dovela.messaging.outbox.failed (set aside, waiting for an
// operator) and dovela.messaging.outbox.oldest_age (seconds since the oldest
// pending message was stored; 0 with none). A pending age that keeps growing
// means the relay is not publishing. It does nothing while metrics are off.
func (t *Telemetry) ObserveOutbox(b messaging.BacklogReader) error {
	return t.observeBacklog(b, "dovela.messaging.outbox", "reading the outbox backlog failed",
		"Messages of the outbox waiting to be published.",
		"Messages of the outbox set aside after the broker refused them.",
		"Age of the oldest message of the outbox waiting to be published (0 with none).")
}

// ObserveQueue exports the backlog of the queue of contrib/sqldovela/queue,
// read at each collection: dovela.messaging.queue.pending (messages waiting
// or being handled, the delayed ones too), dovela.messaging.queue.failed (dead
// letters) and dovela.messaging.queue.oldest_age (how long the one that has
// waited longest is late; 0 with none). Alert on that age: it keeps growing
// when the consumers do not keep up, or are down. It does nothing while
// metrics are off.
func (t *Telemetry) ObserveQueue(b messaging.BacklogReader) error {
	return t.observeBacklog(b, "dovela.messaging.queue", "reading the backlog of the queue failed",
		"Messages of the queue waiting or being handled.",
		"Dead letters of the queue.",
		"How late the message of the queue that has waited longest is (0 with none).")
}

func (t *Telemetry) observeBacklog(b messaging.BacklogReader, name, failure, ofPending, ofFailed, ofAge string) error {
	if t == nil || t.meter == nil {
		return nil
	}
	pending, err := t.meter.Int64ObservableUpDownCounter(name+".pending", metric.WithUnit("{message}"), metric.WithDescription(ofPending))
	if err != nil {
		return err
	}
	failed, err := t.meter.Int64ObservableUpDownCounter(name+".failed", metric.WithUnit("{message}"), metric.WithDescription(ofFailed))
	if err != nil {
		return err
	}
	age, err := t.meter.Float64ObservableGauge(name+".oldest_age", metric.WithUnit("s"), metric.WithDescription(ofAge))
	if err != nil {
		return err
	}
	warn := t.warnEvery(5 * time.Minute)
	_, err = t.meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		ctx, cancel := context.WithTimeout(ctx, observeTimeout)
		defer cancel()
		bl, err := b.Backlog(ctx)
		if err != nil {
			// No values this time: the series go absent, which an alert
			// on absent() can tell from an empty outbox.
			warn("oteldovela: "+failure, err)
			return nil
		}
		o.ObserveInt64(pending, bl.Pending)
		o.ObserveInt64(failed, bl.Failed)
		o.ObserveFloat64(age, ageOf(bl.Oldest))
		return nil
	}, pending, failed, age)
	return err
}

// ObserveDeadLetters exports the dead letters of topics, read at each
// collection, by topic: dovela.messaging.dead_letters (how many),
// dovela.messaging.dead_letters.oldest_age (seconds since the oldest one
// arrived; 0 with none) and dovela.messaging.dead_letters.limit (how many the
// broker keeps; 0 for no limit). When q is also a messaging.HookedBroker,
// it counts the arrivals, dovela.messaging.dead_letters.added (by topic and
// group), and the departures, dovela.messaging.dead_letters.removed (by topic
// and reason: requeued, discarded, expired, dropped), so an alert can use
// the rate and not only the stock. Alert on any dropped: those messages are
// lost. Calling it again with other topics adds them. It does nothing while
// metrics are off.
func (t *Telemetry) ObserveDeadLetters(q messaging.DeadLetterQueue, topics ...string) error {
	if t == nil || t.meter == nil || len(topics) == 0 {
		return nil
	}
	count, err := t.meter.Int64ObservableUpDownCounter("dovela.messaging.dead_letters",
		metric.WithUnit("{message}"), metric.WithDescription("Dead letters of the topic: messages the consumers gave up on."))
	if err != nil {
		return err
	}
	age, err := t.meter.Float64ObservableGauge("dovela.messaging.dead_letters.oldest_age",
		metric.WithUnit("s"), metric.WithDescription("Age of the oldest dead letter of the topic (0 with none)."))
	if err != nil {
		return err
	}
	limit, err := t.meter.Int64ObservableUpDownCounter("dovela.messaging.dead_letters.limit",
		metric.WithUnit("{message}"), metric.WithDescription("Dead letters the broker keeps per topic before dropping the oldest (0: no limit)."))
	if err != nil {
		return err
	}
	topics = append([]string(nil), topics...)
	warn := t.warnEvery(5 * time.Minute)
	_, err = t.meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		ctx, cancel := context.WithTimeout(ctx, observeTimeout)
		defer cancel()
		stats, err := q.DeadLetterStats(ctx, topics...)
		if err != nil {
			warn("oteldovela: reading the dead letters failed", err)
			return nil
		}
		for _, st := range stats {
			attrs := metric.WithAttributes(attribute.String(attrTopic, st.Topic))
			o.ObserveInt64(count, st.Count, attrs)
			o.ObserveFloat64(age, ageOf(st.Oldest), attrs)
			o.ObserveInt64(limit, st.Limit, attrs)
		}
		return nil
	}, count, age, limit)
	if err != nil {
		return err
	}
	hb, ok := q.(messaging.HookedBroker)
	if !ok {
		return nil
	}
	added, err := t.meter.Int64Counter("dovela.messaging.dead_letters.added",
		metric.WithUnit("{message}"), metric.WithDescription("Messages moved to the dead letters, by topic and consumer group."))
	if err != nil {
		return err
	}
	removed, err := t.meter.Int64Counter("dovela.messaging.dead_letters.removed",
		metric.WithUnit("{message}"), metric.WithDescription("Dead letters that left without being processed, by topic and reason (requeued, discarded, expired, dropped)."))
	if err != nil {
		return err
	}
	// The broker tells every hook about every topic: each call counts only
	// the ones it observes, so two calls do not count one event twice.
	hb.AddHooks(messaging.BrokerHooks{
		DeadLettered: func(topic, group string, _ int) {
			if !slices.Contains(topics, topic) {
				return
			}
			added.Add(context.Background(), 1, metric.WithAttributes(attribute.String(attrTopic, topic), attribute.String(attrGroup, group)))
		},
		DeadLettersRemoved: func(topic, reason string, n int64) {
			if !slices.Contains(topics, topic) {
				return
			}
			removed.Add(context.Background(), n, metric.WithAttributes(attribute.String(attrTopic, topic), attribute.String(attrReason, reason)))
		},
	})
	return nil
}

// ageOf is the age of t in seconds; 0 for the zero time.
func ageOf(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return max(time.Since(t).Seconds(), 0)
}

// warnEvery returns a function that logs a failure at most once per d, so a
// collection every few seconds does not flood the log while a dependency is
// down.
func (t *Telemetry) warnEvery(d time.Duration) func(msg string, err error) {
	var mu sync.Mutex
	var last time.Time
	return func(msg string, err error) {
		mu.Lock()
		due := time.Since(last) >= d
		if due {
			last = time.Now()
		}
		mu.Unlock()
		if due {
			t.logger().Warn(msg, "error", err.Error())
		}
	}
}

func (t *Telemetry) logger() *slog.Logger {
	if t.log != nil {
		return t.log
	}
	return slog.Default()
}
