package messaging

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
)

type orderPlaced struct {
	Order string `json:"order"`
}

// A route with a function: what it returns decides, as the status of an
// operation does.
func TestConsumerHandle(t *testing.T) {
	srv, err := dovela.New(dovela.App{Manifest: []byte(testManifest), Routes: testRoutes(nil, nil)}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	type key struct{}
	var mu sync.Mutex
	var outcomes, ended []string
	var got []orderPlaced
	var answer func() error
	broker := &memBroker{}
	inbox := &memInbox{done: map[string]bool{}}
	c, err := NewConsumer(broker, "shop", []Route{
		{Topic: "orders.placed", Handle: HandleJSON(func(ctx context.Context, v orderPlaced) error {
			if ctx.Value(key{}) != "orders.placed" {
				t.Error("not the context of the hook")
			}
			got = append(got, v)
			return answer()
		})},
		{Topic: "orders.cancelled", Operation: "invoices.cancel"},
	}, WithInbox(inbox), WithConsumerLogger(quiet()), WithConsumerHooks(ConsumerHooks{
		Handled: func(_, outcome string, _ time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			outcomes = append(outcomes, outcome)
		},
		Started: func(ctx context.Context, d Delivery) (context.Context, func(string)) {
			return context.WithValue(ctx, key{}, d.Topic), func(outcome string) { ended = append(ended, outcome) }
		},
	}), WithConsumerHooks(ConsumerHooks{Started: func(ctx context.Context, _ Delivery) (context.Context, func(string)) { return ctx, nil }}))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Serve(t.Context(), srv) }()
	waitFor(t, func() bool { broker.mu.Lock(); defer broker.mu.Unlock(); return broker.handler != nil })

	fine := func() error { return nil }
	for _, tc := range []struct {
		name, payload string
		answer        func() error
		outcome       string
		ran           bool
	}{
		{"fine", `{"order": "7", "new": true}`, fine, OutcomeAcknowledged, true},
		{"not JSON", `{`, fine, OutcomeRejected, false},
		{"a failure", `{}`, func() error { return errors.New("no") }, OutcomeRetry, true},
		{"permanent", `{}`, func() error { return Permanent(errors.New("no")) }, OutcomeRejected, true},
		{"not found", `{}`, func() error { return fault.NotFound("order_not_found", "No.") }, OutcomeRejected, true},
		{"a conflict that passes", `{}`, func() error { return fault.Conflict("busy", "No.").WithRetryAfter(time.Second) }, OutcomeRetry, true},
		{"down", `{}`, func() error { return fault.Unavailable("down", "No.") }, OutcomeRetry, true},
		{"not offered", `{}`, func() error { return fault.NotImplemented("orders_off", "No.") }, OutcomeRejected, true},
		{"a panic", `{}`, func() error { panic("no") }, OutcomeRetry, true},
	} {
		got, outcomes, ended, answer = nil, nil, nil, tc.answer
		err := broker.deliver(t.Context(), Delivery{Message: Message{ID: tc.name, Topic: "orders.placed", Payload: []byte(tc.payload)}, Attempt: 1})
		if (err == nil) != (tc.outcome == OutcomeAcknowledged) || IsPermanent(err) != (tc.outcome == OutcomeRejected) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if !slices.Equal(outcomes, []string{tc.outcome}) || !slices.Equal(ended, outcomes) || (len(got) == 1) != tc.ran {
			t.Errorf("%s: outcomes %v, ended %v, ran %v", tc.name, outcomes, ended, got)
		}
		if recorded := inbox.done["shop:orders.placed/"+tc.name]; recorded != (err == nil) {
			t.Errorf("%s: recorded %v", tc.name, recorded)
		}
	}
	// Delivered again: the inbox absorbs it, and nothing starts.
	got, outcomes, ended = nil, nil, nil
	if err := broker.deliver(t.Context(), Delivery{Message: Message{ID: "fine", Topic: "orders.placed", Payload: []byte(`{}`)}, Attempt: 2}); err != nil || len(got)+len(ended) != 0 || !slices.Equal(outcomes, []string{OutcomeDuplicate}) {
		t.Errorf("duplicate: %v %v %v %v", err, got, ended, outcomes)
	}
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRouteChecks(t *testing.T) {
	fn := func(context.Context, Message) error { return nil }
	for name, r := range map[string]Route{
		"neither":     {Topic: "a"},
		"both":        {Topic: "a", Operation: "x", Handle: fn},
		"no topic":    {Handle: fn},
		"credentials": {Topic: "a", Handle: fn, Header: map[string][]string{"X-Api-Key": {"k"}}},
	} {
		if _, err := NewConsumer(&memBroker{}, "g", []Route{r}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := NewConsumer(&memBroker{}, "g", []Route{{Topic: "a", Handle: fn}}); err != nil {
		t.Error(err)
	}
}
