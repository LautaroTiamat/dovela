// Package broadcast shares the events of a live.Hub among the replicas of a
// service through a stream of Redis or Valkey: what one replica publishes
// reaches the clients of all of them, and a client that reconnects to another
// replica resumes where it was.
//
//	c, err := redisdovela.Setup(svc, cfg.Redis)
//	if err != nil {
//		return nil, err
//	}
//	hub := live.NewHub[domain.StockChange](live.WithBroadcaster(broadcast.New(c, "stock", broadcast.Options{})))
//	svc.OnStop(hub.Close)
//
// While REDIS_URL is not set, Setup returns no client, New no broadcaster, and
// the hub serves the clients of its own process.
//
// The stream keeps the last Options.MaxLen events, for the replicas that start
// or lose the connection; a hub that was away for longer tells its clients to
// load their state again. Events published while the server is down are not
// sent: Hub.Publish fails. When none may be lost, publish with a messaging.Feed,
// which stores them with the change and tries again.
//
// An ACL needs +xadd, +xread, +xrange and +xrevrange on the key. See
// docs/REALTIME.md.
package broadcast

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela/live"
)

// Options of a broadcaster. The zero value is ready to use.
type Options struct {
	// Prefix starts the key of the stream ("dovela:live:" if empty).
	Prefix string
	// MaxLen is about how many events the stream keeps (10,000 if 0, and at
	// least 1,000).
	MaxLen int64
}

// Limits of each read.
const (
	batch = 500         // events read at once; below the least MaxLen
	block = time.Second // how long a read waits for events, and Close for it
	// patience is how much longer than it should a read may take. go-redis
	// gives a blocking one 10 seconds more: when the network drops packets
	// without a word, that is how long the events would stop for.
	patience = 2 * time.Second
)

// within calls f, and does not wait for it longer than d. f goes on by itself
// until the client gives up on the connection.
func within[R any](ctx context.Context, d time.Duration, f func(context.Context) (R, error)) (R, error) {
	type result struct {
		r   R
		err error
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	c := make(chan result, 1)
	go func() {
		r, err := f(ctx)
		c <- result{r, err}
	}()
	select {
	case got := <-c:
		return got.r, got.err
	case <-ctx.Done():
		var none R
		return none, fmt.Errorf("no answer: %w", ctx.Err())
	}
}

type broadcaster struct {
	c      redis.UniversalClient
	reads  redis.UniversalClient // c, with time to receive a long history
	key    string
	maxLen int64
}

// New returns the broadcaster of a hub, which is the same for every replica
// and different for every hub: name tells them apart. It returns nil for a nil
// client, and live.WithBroadcaster(nil) changes nothing.
func New(c redis.UniversalClient, name string, o Options) live.Broadcaster {
	if rc, ok := c.(*redis.Client); c == nil || ok && rc == nil {
		return nil
	}
	if o.Prefix == "" {
		o.Prefix = "dovela:live:"
	}
	if o.MaxLen == 0 {
		o.MaxLen = 10_000
	}
	reads := c
	if rc, ok := c.(*redis.Client); ok {
		// REDIS_TIMEOUT suits the commands of a request, not a history of
		// megabytes, which would be cut each time. within bounds each read.
		reads = rc.WithTimeout(5 * patience)
	}
	return &broadcaster{c: c, reads: reads, key: o.Prefix + name, maxLen: max(o.MaxLen, 2*batch)}
}

// Publish implements live.Broadcaster.
func (b *broadcaster) Publish(ctx context.Context, m live.Message) error {
	values := []any{"topic", m.Topic, "name", m.Name, "data", m.Data}
	if m.Key != "" {
		values = append(values, "key", m.Key)
	}
	return b.c.XAdd(ctx, &redis.XAddArgs{Stream: b.key, MaxLen: b.maxLen, Approx: true, Values: values}).Err()
}

// Follow implements live.Broadcaster.
func (b *broadcaster) Follow(ctx context.Context, after string, history int, deliver func(live.Message), ready func()) error {
	if after == "" {
		last, err := within(ctx, 5*patience, func(ctx context.Context) ([]redis.XMessage, error) {
			return b.reads.XRevRangeN(ctx, b.key, "+", "-", int64(history)).Result()
		})
		if err != nil {
			return fmt.Errorf("broadcast: read the history: %w", err)
		}
		after = "0-0" // an empty stream: whatever comes
		for _, e := range slices.Backward(last) {
			deliver(message(e))
			after = e.ID
		}
	} else if err := b.kept(ctx, after); err != nil {
		return err
	}
	for {
		// The first read does not wait: it brings what came meanwhile.
		wait := block
		if ready != nil {
			wait = -1
		}
		args := &redis.XReadArgs{Streams: []string{b.key, after}, Count: batch, Block: wait}
		res, err := within(ctx, block+patience, func(ctx context.Context) ([]redis.XStream, error) { return b.reads.XRead(ctx, args).Result() })
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && !errors.Is(err, redis.Nil) {
			return fmt.Errorf("broadcast: read: %w", err)
		}
		n := 0
		if len(res) > 0 {
			n = len(res[0].Messages)
		}
		if n == batch && after != "0-0" {
			// It is behind. The oldest go first, so if the last one it had is
			// still there, none of those after it is missing.
			if err := b.kept(ctx, after); err != nil {
				return err
			}
		}
		if n > 0 {
			for _, e := range res[0].Messages {
				deliver(message(e))
				after = e.ID
			}
		}
		if n < batch && ready != nil {
			ready()
			ready = nil
		}
		if n == 0 && wait > 0 && after != "0-0" {
			// Nothing came. If the stream was deleted, the next events may get
			// IDs below after, and would never be read.
			if err := b.kept(ctx, after); err != nil {
				return err
			}
		}
	}
}

// kept returns live.ErrGap when the event after is no longer in the stream.
func (b *broadcaster) kept(ctx context.Context, after string) error {
	res, err := within(ctx, patience, func(ctx context.Context) ([]redis.XMessage, error) {
		return b.reads.XRangeN(ctx, b.key, after, after, 1).Result()
	})
	if err != nil {
		return fmt.Errorf("broadcast: read: %w", err)
	}
	if len(res) == 0 {
		return live.ErrGap
	}
	return nil
}

func message(e redis.XMessage) live.Message {
	field := func(k string) string { s, _ := e.Values[k].(string); return s }
	return live.Message{ID: e.ID, Topic: field("topic"), Name: field("name"), Data: []byte(field("data")), Key: field("key")}
}
