package messaging

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LautaroTiamat/dovela/live"
)

// collect reads the data of the events of topic in the background.
func collect(t *testing.T, f *Feed[int], topic string) func() []int {
	t.Helper()
	var mu sync.Mutex
	var got []int
	events := f.Subscribe(t.Context(), "", topic)
	go func() {
		for e, err := range events {
			if err == nil && e.Kind == live.Data {
				mu.Lock()
				got = append(got, e.Data)
				mu.Unlock()
			}
		}
	}()
	return func() []int {
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

func TestFeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, broker := &memStore{}, &memBroker{}
		hub := live.NewHub[int]()
		defer hub.Close()
		feed := NewFeed(NewOutbox(store), hub, "stock")
		seen := collect(t, feed, "a")
		relay := NewRelay(store, PublishFeeds(broker, feed), RelaySettings{Interval: time.Minute}, WithRelayLogger(quiet()))
		go func() { _ = relay.Serve(t.Context(), nil) }()
		synctest.Wait()

		// It leaves at once, although the relay looks once a minute.
		start := time.Now()
		for i := range 3 {
			if err := feed.Publish(t.Context(), "a", "n", i); err != nil {
				t.Fatal(err)
			}
		}
		_ = feed.Publish(t.Context(), "b", "n", 9)
		if len(seen()) != 0 {
			t.Fatal("published without the relay")
		}
		time.Sleep(2 * wakeWait)
		if got := fmt.Sprint(seen()); got != "[0 1 2]" {
			t.Fatal(got, time.Since(start))
		}

		// Stored in a transaction that takes its time.
		if err := feed.Publish(t.Context(), "a", "n", 3); err != nil {
			t.Fatal(err)
		}
		store.mu.Lock()
		late := store.rows[len(store.rows)-1]
		store.rows = store.rows[:len(store.rows)-1]
		store.mu.Unlock()
		time.Sleep(300 * time.Millisecond)
		_ = store.Add(t.Context(), late.Message)
		time.Sleep(700 * time.Millisecond)
		if got := fmt.Sprint(seen()); got != "[0 1 2 3]" {
			t.Fatal(got)
		}

		// Published, but not marked: it goes again, and nobody notices.
		store.mu.Lock()
		store.rows[0].sent = time.Time{}
		store.mu.Unlock()
		if n, err := relay.Flush(t.Context()); n != 1 || err != nil {
			t.Fatal(n, err)
		}
		if got := fmt.Sprint(seen()); got != "[0 1 2 3]" {
			t.Fatal(got)
		}

		// What is not of a feed goes to the broker.
		_ = NewOutbox(store).Publish(t.Context(), Message{Topic: "orders"})
		if _, err := relay.Flush(t.Context()); err != nil || len(broker.published) != 1 || broker.published[0].Topic != "orders" {
			t.Fatal(err, broker.published)
		}
	})
}

// downHub is a broadcaster that takes nothing.
type downHub struct{ err error }

func (d *downHub) Publish(context.Context, live.Message) error { return d.err }

func (d *downHub) Follow(ctx context.Context, _ string, _ int, _ func(live.Message), ready func()) error {
	ready()
	<-ctx.Done()
	return ctx.Err()
}

func TestPublishFeeds(t *testing.T) {
	ctx := t.Context()
	boom := errors.New("boom")
	d := &downHub{err: boom}
	hub := live.NewHub[int](live.WithBroadcaster(d), live.WithLogger(quiet()))
	defer hub.Close()
	feed := NewFeed[int](nil, hub, "f")
	event, _ := NewMessage("dovela.live.f", feedEvent{Topic: "a", Data: []byte("1")})
	broken := Message{ID: "x", Topic: "dovela.live.f", Payload: []byte("{")}
	other := Message{ID: "o", Topic: "orders"}
	broker := &memBroker{}
	p := PublishFeeds(broker, feed)

	var refused *PublishError
	var outage outageError
	// Only the hub is down: the rest leaves.
	err := p.Publish(ctx, event, other, event)
	if !errors.As(err, &refused) || len(refused.Failed) != 2 || !errors.As(refused.Failed[2], &outage) || !errors.Is(err, boom) || len(broker.published) != 1 {
		t.Fatal(err, broker.published)
	}
	// Both are.
	broker.fails = 1
	if err = p.Publish(ctx, event, other); errors.As(err, &refused) || !errors.Is(err, boom) {
		t.Fatal(err)
	}
	// Only the broker is.
	d.err, broker.fails = nil, 1
	if err = p.Publish(ctx, event, other, broken); !errors.As(err, &refused) || len(refused.Failed) != 2 ||
		!errors.As(refused.Failed[1], &outage) || !IsPermanent(refused.Failed[2]) {
		t.Fatal(err)
	}
	if err = p.Publish(ctx, event, other); err != nil {
		t.Fatal(err)
	}
	// Nobody takes them.
	if err = PublishFeeds(nil, feed).Publish(ctx, other, event); !errors.As(err, &refused) || len(refused.Failed) != 1 || !IsPermanent(refused.Failed[0]) {
		t.Fatal(err)
	}
	// Nor the event of a feed that only the next version has: its relays will.
	if err = p.Publish(ctx, Message{Topic: "dovela.live.new"}); !errors.As(err, &refused) || refused.Failed[0] == nil || IsPermanent(refused.Failed[0]) || errors.As(refused.Failed[0], &outage) {
		t.Fatal(err)
	}

	// An outage never sets an event aside.
	d.err = boom
	store := &failStore{}
	_ = store.Add(ctx, event, other)
	relay := NewRelay(store, p, RelaySettings{MaxAttempts: 1}, WithRelayLogger(quiet()))
	if _, err := relay.Flush(ctx); err == nil || len(store.failed) != 0 || store.row(0).available.IsZero() || store.row(1).sent.IsZero() {
		t.Fatal(err, store.failed)
	}

	defer func() {
		if recover() == nil {
			t.Error("two feeds with one name")
		}
	}()
	PublishFeeds(nil, feed, NewFeed[string](nil, nil, "f"))
}

type failStore struct {
	memStore
	failed []string
}

func (s *failStore) Fail(_ context.Context, _, id, _ string) error {
	s.failed = append(s.failed, id)
	return nil
}
