package dovela

import (
	"context"
	"time"

	"github.com/LautaroTiamat/dovela/internal/ui"
)

// DeadLetterAdmin lets the docs UI show the messages consumers gave up on
// and send them back or delete them: the page Dead letters, at
// DOCS_PREFIX/dead-letters, guarded by DOCS_DEAD_LETTER_ROLES. Give it to
// the server with WithDeadLetters; messaging.DeadLetterConsole adapts a
// broker of package dovela/messaging.
//
// It never gets a new method: new capabilities come as separate interfaces.
type DeadLetterAdmin interface {
	// DeadLetterTopics returns the topics the page shows, with their
	// dead letters counted.
	DeadLetterTopics(ctx context.Context) ([]DeadLetterTopic, error)
	// DeadLetterPage returns up to count dead letters of topic, oldest
	// first, after the one with the ID after ("" for the first ones).
	DeadLetterPage(ctx context.Context, topic, after string, count int) ([]DeadLetterEntry, error)
	// RequeueDeadLetters sends dead letters back to the consumer group that
	// gave up on them and returns how many it sent.
	RequeueDeadLetters(ctx context.Context, topic string, ids ...string) (int, error)
	// DiscardDeadLetters deletes dead letters and returns how many it
	// deleted.
	DiscardDeadLetters(ctx context.Context, topic string, ids ...string) (int, error)
}

// DeadLetterTopic describes the dead letters of a topic.
type DeadLetterTopic struct {
	Topic string
	// Count is how many dead letters the topic has.
	Count int64
	// Oldest is when the oldest arrived; zero when there are none.
	Oldest time.Time
	// Limit is how many the broker keeps; zero for no limit.
	Limit int64
}

// DeadLetterEntry is one message a consumer group gave up on.
type DeadLetterEntry struct {
	// ID identifies it among the dead letters of its topic. Those longer
	// than 64 bytes are shown but cannot be requeued or discarded.
	ID string
	// Group is the consumer group that gave up on it.
	Group string
	// Attempts counts its deliveries; Error is the last failure.
	Attempts int
	Error    string
	// MessageID, Key, Time, Headers and Payload are the message as it was
	// published.
	MessageID string
	Key       string
	Time      time.Time
	Headers   map[string]string
	Payload   []byte
}

// WithDeadLetters adds the Dead letters page to the docs UI, backed by a.
// Readers see it only with one of DOCS_DEAD_LETTER_ROLES (unset: every
// signed-in reader, which is logged as a warning in production and with
// single sign-on), as for sending requests: it shows message payloads and
// starts operations again. Requeues and discards, also the refused ones,
// are audited as "docs.dead_letters_requeue" and
// "docs.dead_letters_discard". A page reads up to 26 messages whole, so it
// takes as much memory as they do, and shows the first 8 KiB of each
// payload. Without the docs it does nothing.
func WithDeadLetters(a DeadLetterAdmin) Option {
	return func(s *settings) { s.deadLetters = a }
}

// deadLetterUI adapts DeadLetterAdmin to the docs UI.
type deadLetterUI struct{ a DeadLetterAdmin }

func (u deadLetterUI) Topics(ctx context.Context) ([]ui.DeadTopic, error) {
	ts, err := u.a.DeadLetterTopics(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ui.DeadTopic, len(ts))
	for i, t := range ts {
		out[i] = ui.DeadTopic{Topic: t.Topic, Count: t.Count, Oldest: t.Oldest, Limit: t.Limit}
	}
	return out, nil
}

func (u deadLetterUI) Page(ctx context.Context, topic, after string, count int) ([]ui.DeadLetter, error) {
	es, err := u.a.DeadLetterPage(ctx, topic, after, count)
	if err != nil {
		return nil, err
	}
	out := make([]ui.DeadLetter, len(es))
	for i, e := range es {
		out[i] = ui.DeadLetter{ID: e.ID, Group: e.Group, Attempts: e.Attempts, Error: e.Error,
			MessageID: e.MessageID, Key: e.Key, Time: e.Time, Headers: e.Headers, Payload: e.Payload}
	}
	return out, nil
}

func (u deadLetterUI) Requeue(ctx context.Context, topic string, ids ...string) (int, error) {
	return u.a.RequeueDeadLetters(ctx, topic, ids...)
}

func (u deadLetterUI) Discard(ctx context.Context, topic string, ids ...string) (int, error) {
	return u.a.DiscardDeadLetters(ctx, topic, ids...)
}
