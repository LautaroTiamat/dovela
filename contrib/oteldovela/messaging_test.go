package oteldovela

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/LautaroTiamat/dovela/messaging"
)

// collect returns every data point as "name{attr=value,...}" → value.
func collect(t *testing.T, r *sdkmetric.ManualReader) map[string]float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	key := func(name string, attrs attribute.Set) string {
		return name + "{" + attrs.Encoded(attribute.DefaultEncoder()) + "}"
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					out[key(m.Name, p.Attributes)] = float64(p.Value)
				}
			case metricdata.Gauge[float64]:
				for _, p := range d.DataPoints {
					out[key(m.Name, p.Attributes)] = p.Value
				}
			case metricdata.Histogram[float64]:
				for _, p := range d.DataPoints {
					out[key(m.Name, p.Attributes)+".count"] = float64(p.Count)
				}
			}
		}
	}
	return out
}

func metered() (*Telemetry, *sdkmetric.ManualReader, *bytes.Buffer) {
	reader := sdkmetric.NewManualReader()
	var logs bytes.Buffer
	return &Telemetry{meter: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter(scope), log: slog.New(slog.NewTextHandler(&logs, nil))}, reader, &logs
}

// deadQueue is a messaging.DeadLetterQueue and HookedBroker in memory.
type deadQueue struct {
	mu    sync.Mutex
	stats []messaging.DeadLetterStats
	err   error
	hooks []messaging.BrokerHooks
}

func (q *deadQueue) DeadLetters(context.Context, string, string, int) ([]messaging.DeadLetter, error) {
	return nil, nil
}
func (q *deadQueue) Requeue(context.Context, string, ...string) (int, error) { return 0, nil }
func (q *deadQueue) Discard(context.Context, string, ...string) (int, error) { return 0, nil }
func (q *deadQueue) DeadLetterStats(_ context.Context, topics ...string) ([]messaging.DeadLetterStats, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.stats, q.err
}
func (q *deadQueue) AddHooks(h messaging.BrokerHooks) { q.hooks = append(q.hooks, h) }

type backlog struct {
	b   messaging.Backlog
	err error
}

func (b *backlog) Backlog(context.Context) (messaging.Backlog, error) { return b.b, b.err }

func TestMessagingMetrics(t *testing.T) {
	tel, reader, logs := metered()

	relay := tel.RelayHooks()
	relay.Relayed("books.sold", messaging.OutcomePublished, 3)
	relay.Relayed("books.sold", messaging.OutcomeSetAside, 1)
	consumer := tel.ConsumerHooks()
	consumer.Handled("books.sold", messaging.OutcomeAcknowledged, 20*time.Millisecond)
	consumer.Handled("books.sold", messaging.OutcomeAcknowledged, 30*time.Millisecond)

	bl := &backlog{b: messaging.Backlog{Pending: 4, Failed: 1, Oldest: time.Now().Add(-time.Minute)}}
	if err := tel.ObserveOutbox(bl); err != nil {
		t.Fatal(err)
	}
	q := &deadQueue{stats: []messaging.DeadLetterStats{{Topic: "books.sold", Count: 2, Oldest: time.Now().Add(-time.Hour), Limit: 100}, {Topic: "books.lent"}}}
	if err := tel.ObserveDeadLetters(q, "books.sold", "books.lent"); err != nil {
		t.Fatal(err)
	}
	if len(q.hooks) != 1 {
		t.Fatal("no broker hooks")
	}
	q.hooks[0].DeadLettered("books.sold", "billing", 10)
	q.hooks[0].DeadLettersRemoved("books.sold", messaging.RemovedDropped, 5)

	got := collect(t, reader)
	want := map[string]float64{
		"dovela.messaging.relayed{messaging.destination.name=books.sold,outcome=published}":                  3,
		"dovela.messaging.relayed{messaging.destination.name=books.sold,outcome=set_aside}":                  1,
		"dovela.messaging.handled{messaging.destination.name=books.sold,outcome=acknowledged}":               2,
		"dovela.messaging.handle.duration{messaging.destination.name=books.sold,outcome=acknowledged}.count": 2,
		"dovela.messaging.outbox.pending{}":                                                                                4,
		"dovela.messaging.outbox.failed{}":                                                                                 1,
		"dovela.messaging.dead_letters{messaging.destination.name=books.sold}":                                             2,
		"dovela.messaging.dead_letters{messaging.destination.name=books.lent}":                                             0,
		"dovela.messaging.dead_letters.limit{messaging.destination.name=books.sold}":                                       100,
		"dovela.messaging.dead_letters.oldest_age{messaging.destination.name=books.lent}":                                  0,
		"dovela.messaging.dead_letters.added{messaging.consumer.group.name=billing,messaging.destination.name=books.sold}": 1,
		"dovela.messaging.dead_letters.removed{messaging.destination.name=books.sold,reason=dropped}":                      5,
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("%s = %v (present %v), want %v", k, g, ok, v)
		}
	}
	if a := got["dovela.messaging.outbox.oldest_age{}"]; a < 59 || a > 120 {
		t.Errorf("outbox age %v", a)
	}
	if a := got["dovela.messaging.dead_letters.oldest_age{messaging.destination.name=books.sold}"]; a < 3599 || a > 3700 {
		t.Errorf("dead letter age %v", a)
	}

	// A broker or database down: the series go absent, with one warning.
	q.mu.Lock()
	q.err = errors.New("valkey down")
	q.mu.Unlock()
	bl.err = errors.New("database down")
	for range 3 {
		got = collect(t, reader)
	}
	if _, ok := got["dovela.messaging.dead_letters{messaging.destination.name=books.sold}"]; ok {
		t.Error("stale dead letter count")
	}
	if _, ok := got["dovela.messaging.outbox.pending{}"]; ok {
		t.Error("stale backlog")
	}
	if n := strings.Count(logs.String(), "reading the dead letters failed"); n != 1 {
		t.Errorf("%d warnings: %s", n, logs)
	}
}

// Two calls for different topics of one broker, which tells both about every
// topic, count each event once.
func TestObserveDeadLettersTwice(t *testing.T) {
	tel, reader, _ := metered()
	q := &deadQueue{}
	for _, topic := range []string{"books.sold", "books.lent"} {
		if err := tel.ObserveDeadLetters(q, topic); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range q.hooks {
		h.DeadLettered("books.sold", "billing", 1)
		h.DeadLettersRemoved("books.sold", messaging.RemovedDropped, 1)
	}
	got := collect(t, reader)
	for _, k := range []string{
		"dovela.messaging.dead_letters.added{messaging.consumer.group.name=billing,messaging.destination.name=books.sold}",
		"dovela.messaging.dead_letters.removed{messaging.destination.name=books.sold,reason=dropped}",
	} {
		if got[k] != 1 {
			t.Errorf("%s = %v", k, got[k])
		}
	}
}

func TestMessagingMetricsOff(t *testing.T) {
	for _, tel := range []*Telemetry{nil, {}} {
		if h := tel.RelayHooks(); h.Relayed != nil {
			t.Error("relay hooks while off")
		}
		if h := tel.ConsumerHooks(); h.Handled != nil {
			t.Error("consumer hooks while off")
		}
		q := &deadQueue{}
		if tel.ObserveDeadLetters(q, "t") != nil || len(q.hooks) != 0 || tel.ObserveOutbox(&backlog{}) != nil {
			t.Error("observed while off")
		}
	}
	// Without topics, nothing to observe.
	tel, _, _ := metered()
	q := &deadQueue{}
	if err := tel.ObserveDeadLetters(q); err != nil || len(q.hooks) != 0 {
		t.Error("observed no topics")
	}
}
