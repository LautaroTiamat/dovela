package messaging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/LautaroTiamat/dovela/live"
)

// feedPrefix starts the topic, in the outbox, of the events of a feed.
const feedPrefix = "dovela.live."

// Feed publishes to a live.Hub through the outbox, so no event is lost and
// none is sent for a change that was rolled back: the event is stored in the
// transaction of the change, and a relay hands it to the hub after the commit,
// again and again if it has to.
//
//	store, err := outbox.New(db, outbox.Postgres)
//	...
//	feed := messaging.NewFeed(messaging.NewOutbox(store), hub, "stock")
//	relay := messaging.NewRelay(store, messaging.PublishFeeds(broker, feed), c.Relay)
//	svc.Use(dovela.WithTransport(relay))
//
// Publish within the unit of work, as with an Outbox. The relay of the same
// process looks for the event at once, so it arrives a few hundredths of a
// second after the commit; if the process dies, the relay of another replica
// takes it. An event that the relay publishes twice reaches the clients once,
// as long as the hub still keeps the first.
type Feed[T any] struct {
	out  Publisher
	hub  *live.Hub[T]
	name string
	wake atomic.Pointer[func()]
}

// NewFeed returns a feed that stores its events with out and whose relay
// publishes them to hub. Every feed of an outbox has a name of its own, which
// must not change while events wait.
func NewFeed[T any](out Publisher, hub *live.Hub[T], name string) *Feed[T] {
	return &Feed[T]{out: out, hub: hub, name: name}
}

// feedEvent is the payload of a message in the outbox.
type feedEvent struct {
	Topic string          `json:"topic"`
	Name  string          `json:"name,omitempty"`
	Data  json.RawMessage `json:"data"`
}

// Publish stores an event for the subscribers of topic, with the arguments of
// live.Hub.Publish.
func (f *Feed[T]) Publish(ctx context.Context, topic, name string, data T) error {
	b, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("messaging: encode an event: %w", err)
	}
	m, err := NewMessage(feedPrefix+f.name, feedEvent{Topic: topic, Name: name, Data: b})
	if err != nil {
		return err
	}
	if err := f.out.Publish(ctx, m); err != nil {
		return err
	}
	if wake := f.wake.Load(); wake != nil {
		(*wake)()
	}
	return nil
}

// Subscribe is live.Hub.Subscribe.
func (f *Feed[T]) Subscribe(ctx context.Context, after string, topics ...string) live.Events[T] {
	return f.hub.Subscribe(ctx, after, topics...)
}

func (f *Feed[T]) feed() string { return f.name }

func (f *Feed[T]) onStore(wake func()) { f.wake.Store(&wake) }

func (f *Feed[T]) deliver(ctx context.Context, m Message) error {
	var e feedEvent
	var data T
	err := json.Unmarshal(m.Payload, &e)
	if err == nil {
		err = json.Unmarshal(e.Data, &data)
	}
	if err != nil {
		return Permanent(fmt.Errorf("messaging: read an event of the feed %s: %w", f.name, err))
	}
	return f.hub.PublishOnce(ctx, m.ID, e.Topic, e.Name, data)
}

// AnyFeed is a *Feed[T] of any T.
type AnyFeed interface {
	feed() string
	onStore(wake func())
	deliver(ctx context.Context, m Message) error
}

type feeds struct {
	next Publisher
	by   map[string]AnyFeed
}

// PublishFeeds returns the Publisher of a relay whose outbox has events of
// feeds: it takes them to their hubs, and the other messages to next, which is
// nil when there are none. It panics if two feeds have the same name.
func PublishFeeds(next Publisher, list ...AnyFeed) Publisher {
	p := &feeds{next: next, by: map[string]AnyFeed{}}
	for _, f := range list {
		topic := feedPrefix + f.feed()
		if p.by[topic] != nil {
			panic("messaging: two feeds are called " + f.feed())
		}
		p.by[topic] = f
	}
	return p
}

// onStore has wake called when a feed stores an event.
func (p *feeds) onStore(wake func()) {
	for _, f := range p.by {
		f.onStore(wake)
	}
}

// outageError is why a message was not published when the message is not to
// blame: the relay tries again, however many times it takes.
type outageError struct{ error }

func (e outageError) Unwrap() error { return e.error }

// Publish implements Publisher. An event that cannot be delivered holds back
// those after it in the batch. An outage of the hubs does not stop the other
// messages, nor the other way around.
func (p *feeds) Publish(ctx context.Context, msgs ...Message) error {
	failed := map[int]error{}
	var rest []Message
	var at []int // the index of each
	var down error
	outage := 0
	for i, m := range msgs {
		f := p.by[m.Topic]
		switch {
		case f != nil && down == nil:
			if err := f.deliver(ctx, m); IsPermanent(err) {
				failed[i] = err
			} else if err != nil {
				down = outageError{err}
				failed[i] = down
				outage++
			}
		case f != nil:
			failed[i] = down
			outage++
		case strings.HasPrefix(m.Topic, feedPrefix):
			// Most likely the feed of a newer version, during a deploy: one of
			// its relays takes it.
			failed[i] = fmt.Errorf("messaging: no feed here publishes the topic %s", m.Topic)
		case p.next == nil:
			failed[i] = Permanent(fmt.Errorf("messaging: nothing publishes the topic %s", m.Topic))
		default:
			rest, at = append(rest, m), append(at, i)
		}
	}
	if len(rest) > 0 {
		err := p.next.Publish(ctx, rest...)
		var refused *PublishError
		switch {
		case err == nil:
		case errors.As(err, &refused):
			for i, ferr := range refused.Failed {
				failed[at[i]] = ferr
			}
		default:
			if !IsPermanent(err) {
				err = outageError{err}
				down = errors.Join(err, down)
				outage += len(rest)
			}
			for _, i := range at {
				failed[i] = err
			}
		}
	}
	switch {
	case len(failed) == 0:
		return nil
	case outage == len(msgs):
		return down // nothing works: the relay waits longer
	}
	return &PublishError{Failed: failed}
}
