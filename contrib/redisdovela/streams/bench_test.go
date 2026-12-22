package streams

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/messaging"
)

// The benchmarks run on miniredis unless REDISDOVELA_URL names a real Redis
// or Valkey, which is what their numbers are meant for:
//
//	REDISDOVELA_URL=redis://localhost:6379/0 go test -run '^$' -bench Streams -benchmem

func benchMessages(b *testing.B, n int) []messaging.Message {
	msgs := make([]messaging.Message, n)
	for i := range msgs {
		m, err := messaging.NewMessage("orders.placed", map[string]any{"order": i, "lines": []string{"a", "b", "c"}})
		if err != nil {
			b.Fatal(err)
		}
		m.Key = fmt.Sprint(i)
		m.Headers = map[string]string{"X-Request-Id": "0123456789abcdef01234567"}
		msgs[i] = m
	}
	return msgs
}

// BenchmarkStreamsPublish publishes batches of 100 messages, as the relay
// does: one round trip per batch.
func BenchmarkStreamsPublish(b *testing.B) {
	c, prefix := streamClient(b)
	s := New(c, Settings{Prefix: prefix}, WithLogger(quietLog()))
	msgs := benchMessages(b, 100)
	ctx := context.Background()
	total := 0
	b.ReportAllocs()
	for b.Loop() {
		if err := s.Publish(ctx, msgs...); err != nil {
			b.Fatal(err)
		}
		total += len(msgs)
	}
	b.ReportMetric(float64(total)/b.Elapsed().Seconds(), "msgs/s")
}

// BenchmarkStreamsDeliver delivers published messages to a handler that does
// nothing, and acknowledges them: the consumer's ceiling, by concurrency.
func BenchmarkStreamsDeliver(b *testing.B) {
	for _, conc := range []int{1, 4, 16} {
		b.Run(fmt.Sprintf("concurrency=%d", conc), func(b *testing.B) {
			c, prefix := streamClient(b)
			s := fast(New(c, Settings{Prefix: prefix, Concurrency: conc, Batch: 64}, WithLogger(quietLog())))
			ctx, cancel := context.WithCancel(context.Background())
			var got atomic.Int64
			done := make(chan error, 1)
			// Create the group first, so it receives everything published next.
			go func() {
				done <- s.Subscribe(ctx, "bench", []string{"orders.placed"}, func(context.Context, messaging.Delivery) error {
					got.Add(1)
					return nil
				})
			}()
			defer func() { cancel(); <-done }()
			time.Sleep(100 * time.Millisecond)

			msgs := benchMessages(b, 1000)
			total := int64(0)
			b.ReportAllocs()
			for b.Loop() {
				if err := s.Publish(context.Background(), msgs...); err != nil {
					b.Fatal(err)
				}
				total += int64(len(msgs))
				for got.Load() < total {
					time.Sleep(50 * time.Microsecond)
				}
			}
			b.ReportMetric(float64(total)/b.Elapsed().Seconds(), "msgs/s")
		})
	}
}
