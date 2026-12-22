package streams

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela/messaging"
)

func TestDeadLettersRequeueAndDiscard(t *testing.T) {
	c, prefix := streamClient(t)
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 30 * time.Millisecond, Concurrency: 1}, WithLogger(quietLog())))
	ctx := t.Context()

	// billing fails until fixed; audit never fails.
	var fixed atomic.Bool
	var billing, audit received
	subscribe(t, s, "billing", []string{"t"}, func(_ context.Context, d messaging.Delivery) error {
		billing.add(d)
		if !fixed.Load() {
			return messaging.Permanent(errors.New("billing is down"))
		}
		return nil
	})
	subscribe(t, s, "audit", []string{"t"}, func(_ context.Context, d messaging.Delivery) error {
		audit.add(d)
		return nil
	})
	at := time.UnixMilli(time.Now().UnixMilli()).UTC()
	if err := s.Publish(ctx,
		messaging.Message{ID: "a", Topic: "t", Key: "k", Payload: []byte(`{"n":1}`), Headers: map[string]string{"X-Request-Id": "r1"}, Time: at},
		messaging.Message{ID: "b", Topic: "t"},
		messaging.Message{ID: "c", Topic: "t"}); err != nil {
		t.Fatal(err)
	}
	// Written by another producer, without an ID.
	raw, err := c.XAdd(ctx, &redis.XAddArgs{Stream: prefix + "t", Values: []any{"payload", "raw"}}).Result()
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { n, _ := c.XLen(ctx, prefix+"dead:t").Result(); return n == 4 && len(audit.all()) == 4 })

	// Listed oldest first, in pages.
	first, err := s.DeadLetters(ctx, "t", "", 3)
	if err != nil {
		t.Fatal(err)
	}
	rest, err := s.DeadLetters(ctx, "t", first[len(first)-1].ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	all := append(first, rest...)
	if len(first) != 3 || len(rest) != 1 {
		t.Fatalf("pages of %d and %d", len(first), len(rest))
	}
	byID := map[string]messaging.DeadLetter{}
	for _, d := range all {
		byID[d.Message.ID] = d
	}
	a := byID["a"]
	if a.Group != "billing" || a.Attempts != 1 || a.Error != "billing is down" || a.Message.Topic != "t" || a.Message.Key != "k" ||
		string(a.Message.Payload) != `{"n":1}` || a.Message.Headers["X-Request-Id"] != "r1" || !a.Message.Time.Equal(at) {
		t.Fatalf("dead letter %+v", a)
	}
	if _, ok := byID["t/"+raw]; !ok {
		t.Fatalf("dead letters %+v", byID)
	}
	if none, err := s.DeadLetters(ctx, "other", "", 10); err != nil || len(none) != 0 {
		t.Fatalf("other topic: %v %v", none, err)
	}

	// Requeued for billing only, with the same message IDs.
	fixed.Store(true)
	n, err := s.Requeue(ctx, "t", byID["a"].ID, byID["t/"+raw].ID)
	if err != nil || n != 2 {
		t.Fatalf("requeue: %d %v", n, err)
	}
	// Twice: already gone.
	if n, err := s.Requeue(ctx, "t", byID["a"].ID); err != nil || n != 0 {
		t.Fatalf("requeue again: %d %v", n, err)
	}
	var again []messaging.Delivery
	eventually(t, func() bool {
		again = again[:0]
		for _, d := range billing.all() {
			if d.ID == "a" || d.ID == "t/"+raw {
				again = append(again, d)
			}
		}
		return len(again) == 4
	})
	for _, d := range again {
		if d.Attempt != 1 {
			t.Fatalf("delivery %+v", d)
		}
	}
	var last messaging.Delivery
	for _, d := range billing.all() {
		if d.ID == "a" {
			last = d
		}
	}
	if last.Key != "k" || string(last.Payload) != `{"n":1}` || last.Headers["X-Request-Id"] != "r1" || !last.Time.Equal(at) {
		t.Fatalf("requeued %+v", last)
	}
	// audit acknowledged them without delivering them again.
	eventually(t, func() bool { p, _ := c.XPending(ctx, prefix+"t", "audit").Result(); return p.Count == 0 })
	if got := len(audit.all()); got != 4 {
		t.Fatalf("audit got %d deliveries", got)
	}
	eventually(t, func() bool { p, _ := c.XPending(ctx, prefix+"t", "billing").Result(); return p.Count == 0 })

	// Discard deletes the rest; unknown IDs are skipped.
	if n, err := s.Discard(ctx, "t", byID["b"].ID, byID["c"].ID, byID["a"].ID); err != nil || n != 2 {
		t.Fatalf("discard: %d %v", n, err)
	}
	if left, err := s.DeadLetters(ctx, "t", "", 10); err != nil || len(left) != 0 {
		t.Fatalf("left %+v %v", left, err)
	}
	if n, err := s.Discard(ctx, "t"); err != nil || n != 0 {
		t.Fatalf("discard nothing: %d %v", n, err)
	}
}

// A requeued message that fails again goes back to the dead letters, once,
// without the marks of its earlier stay.
func TestDeadLettersFailAgain(t *testing.T) {
	c, prefix := streamClient(t)
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 30 * time.Millisecond, Concurrency: 1}, WithLogger(quietLog())))
	ctx := t.Context()
	subscribe(t, s, "g", []string{"t"}, func(context.Context, messaging.Delivery) error {
		return messaging.Permanent(errors.New("still broken"))
	})
	if err := s.Publish(ctx, messaging.Message{ID: "x", Topic: "t"}); err != nil {
		t.Fatal(err)
	}
	var dead []messaging.DeadLetter
	eventually(t, func() bool { dead, _ = s.DeadLetters(ctx, "t", "", 10); return len(dead) == 1 })
	if n, err := s.Requeue(ctx, "t", dead[0].ID); err != nil || n != 1 {
		t.Fatalf("requeue: %d %v", n, err)
	}
	eventually(t, func() bool { d, _ := s.DeadLetters(ctx, "t", "", 10); return len(d) == 1 && d[0].ID != dead[0].ID })
	entries, err := c.XRange(ctx, prefix+"dead:t", "-", "+").Result()
	if err != nil {
		t.Fatal(err)
	}
	v := entries[0].Values
	if v["id"] != "x" || v["group"] != "g" || v["for_group"] != "g" || v["error"] != "still broken" {
		t.Fatalf("dead letter %v", v)
	}
	// The stream entry Requeue added holds no dead-letter fields.
	entries, err = c.XRange(ctx, prefix+"t", "-", "+").Result()
	if err != nil {
		t.Fatal(err)
	}
	last := entries[len(entries)-1].Values
	for _, k := range []string{"group", "entry", "attempts", "error"} {
		if _, ok := last[k]; ok {
			t.Fatalf("requeued entry %v", last)
		}
	}
}

func TestDeadLetterStats(t *testing.T) {
	c, prefix := streamClient(t)
	s := New(c, Settings{Prefix: prefix}, WithLogger(quietLog()))
	ctx := t.Context()
	if st, err := s.DeadLetterStats(ctx); err != nil || st != nil {
		t.Fatalf("no topics: %v %v", st, err)
	}
	antes := time.Now().Add(-time.Second)
	for range 3 {
		if err := c.XAdd(ctx, &redis.XAddArgs{Stream: prefix + "dead:a", Values: []any{"group", "g", "id", "x"}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	st, err := s.DeadLetterStats(ctx, "a", "b")
	if err != nil || len(st) != 2 {
		t.Fatalf("%v %v", st, err)
	}
	if st[0].Topic != "a" || st[0].Count != 3 || st[0].Oldest.Before(antes) || st[0].Oldest.After(time.Now().Add(time.Second)) {
		t.Errorf("a: %+v", st[0])
	}
	if st[1] != (messaging.DeadLetterStats{Topic: "b", Limit: 100_000}) {
		t.Errorf("b: %+v", st[1])
	}
}

func TestDeadLettersInvalidIDs(t *testing.T) {
	c, prefix := streamClient(t)
	s := New(c, Settings{Prefix: prefix}, WithLogger(quietLog()))
	ctx := t.Context()
	for _, id := range []string{"", "1", "1-", "-1", "a-1", "1-2-3", "+1-1", "1-1 "} {
		if _, err := s.Requeue(ctx, "t", id); err == nil || !strings.Contains(err.Error(), "not a dead letter ID") {
			t.Errorf("requeue %q: %v", id, err)
		}
		if _, err := s.Discard(ctx, "t", id); err == nil {
			t.Errorf("discard %q: no error", id)
		}
		if id != "" {
			if _, err := s.DeadLetters(ctx, "t", id, 1); err == nil {
				t.Errorf("dead letters after %q: no error", id)
			}
		}
	}
	if _, err := s.DeadLetters(ctx, "t", "", 0); err == nil {
		t.Error("no count: no error")
	}
	if n, err := s.Requeue(ctx, "t", "1-1"); err != nil || n != 0 {
		t.Fatalf("requeue unknown: %d %v", n, err)
	}
}

// hookLog records what the broker reports to messaging.BrokerHooks.
type hookLog struct {
	mu   sync.Mutex
	dead []string
	gone map[string]int64
}

func (h *hookLog) hooks() messaging.BrokerHooks {
	return messaging.BrokerHooks{
		DeadLettered: func(topic, group string, attempts int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.dead = append(h.dead, fmt.Sprintf("%s/%s/%d", topic, group, attempts))
		},
		DeadLettersRemoved: func(topic, reason string, n int64) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.gone == nil {
				h.gone = map[string]int64{}
			}
			h.gone[topic+"/"+reason] += n
		},
	}
}

func (h *hookLog) snapshot() ([]string, map[string]int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.dead...), maps.Clone(h.gone)
}

// Past DeadMaxLen the oldest dead letter is dropped, and the hooks hear it;
// requeues and discards are reported too, and many IDs go in batches.
func TestDeadLettersLimitAndHooks(t *testing.T) {
	c, prefix := streamClient(t)
	s := fast(New(c, Settings{Prefix: prefix, RetryDelay: 30 * time.Millisecond, Concurrency: 1, DeadMaxLen: 3}, WithLogger(quietLog())))
	var h hookLog
	s.AddHooks(h.hooks())
	var other atomic.Int32
	s.AddHooks(messaging.BrokerHooks{DeadLettered: func(string, string, int) { other.Add(1) }})
	ctx := t.Context()
	subscribe(t, s, "g", []string{"t"}, func(context.Context, messaging.Delivery) error {
		return messaging.Permanent(errors.New("no"))
	})
	for i := range 5 {
		if err := s.Publish(ctx, messaging.Message{ID: fmt.Sprintf("m%d", i), Topic: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, func() bool { d, _ := h.snapshot(); return len(d) == 5 })
	dead, gone := h.snapshot()
	if dead[0] != "t/g/1" || gone["t/dropped"] != 2 || other.Load() != 5 {
		t.Fatalf("hooks: %v %v %d", dead, gone, other.Load())
	}
	left, err := s.DeadLetters(ctx, "t", "", 10)
	if err != nil || len(left) != 3 || left[0].Message.ID != "m2" {
		t.Fatalf("the oldest were dropped: %+v %v", left, err)
	}
	st, _ := s.DeadLetterStats(ctx, "t")
	if st[0].Count != 3 || st[0].Limit != 3 {
		t.Fatalf("stats %+v", st)
	}
	if _, err := s.Discard(ctx, "t", left[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, gone = h.snapshot(); gone["t/discarded"] != 1 {
		t.Fatalf("discard hook: %v", gone)
	}

	// 250 dead letters requeued in batches of 100.
	ids := make([]string, 0, 250)
	for range 250 {
		id, err := c.XAdd(ctx, &redis.XAddArgs{Stream: prefix + "dead:many", Values: []any{"group", "g", "id", "x", "entry", "1-1"}}).Result()
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if n, err := s.Requeue(ctx, "many", append(ids, "9-9")...); err != nil || n != 250 {
		t.Fatalf("requeue many: %d %v", n, err)
	}
	if n, _ := c.XLen(ctx, prefix+"many").Result(); n != 250 {
		t.Fatalf("requeued entries: %d", n)
	}
	if _, gone = h.snapshot(); gone["many/requeued"] != 250 {
		t.Fatalf("requeue hook: %v", gone)
	}
}

// With DeadRetention, the consumers delete the dead letters older than it.
func TestDeadLettersExpire(t *testing.T) {
	c, prefix := streamClient(t)
	s := fast(New(c, Settings{Prefix: prefix, DeadRetention: time.Hour}, WithLogger(quietLog())))
	var h hookLog
	s.AddHooks(h.hooks())
	ctx := t.Context()
	old := time.Now().Add(-2 * time.Hour).UnixMilli()
	for i := range 2 {
		if err := c.XAdd(ctx, &redis.XAddArgs{Stream: prefix + "dead:t", ID: fmt.Sprintf("%d-%d", old, i), Values: []any{"id", "old"}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.XAdd(ctx, &redis.XAddArgs{Stream: prefix + "dead:t", Values: []any{"id", "new"}}).Err(); err != nil {
		t.Fatal(err)
	}
	subscribe(t, s, "g", []string{"t"}, func(context.Context, messaging.Delivery) error { return nil })
	eventually(t, func() bool { n, _ := c.XLen(ctx, prefix+"dead:t").Result(); return n == 1 })
	if _, gone := h.snapshot(); gone["t/expired"] != 2 {
		t.Fatalf("expire hook: %v", gone)
	}
}
