package messaging

import (
	"context"
	"time"
)

// DeadLetter is a message a consumer group gave up on: after the broker's
// maximum number of deliveries, or at once for a Permanent failure.
type DeadLetter struct {
	// ID identifies it among the dead letters of its topic, for Requeue and
	// Discard, and orders them, oldest first. It is not the message ID.
	ID string
	// Group is the consumer group that gave up on it.
	Group string
	// Attempts counts the deliveries it had.
	Attempts int
	// Error is the last failure, possibly shortened.
	Error string
	// Message is the message as it was published.
	Message Message
}

// DeadLetterStats describe the dead letters of a topic, for a metric or an
// alert.
type DeadLetterStats struct {
	Topic string
	// Count is how many dead letters the topic has.
	Count int64
	// Oldest is when the oldest one became a dead letter; zero when there
	// are none.
	Oldest time.Time
	// Limit is how many dead letters the topic keeps at most: past it the
	// broker drops the oldest. Zero when the broker has no limit.
	Limit int64
}

// DeadLetterQueue is a broker that keeps the messages consumers gave up on
// and lets operators inspect, requeue and discard them.
// The brokers of contrib implement it.
//
// It never gets a new method: new capabilities come as separate interfaces.
type DeadLetterQueue interface {
	// DeadLetters returns up to count dead letters of topic, oldest first,
	// after the one with the ID after ("" for the first ones).
	DeadLetters(ctx context.Context, topic, after string, count int) ([]DeadLetter, error)
	// Requeue sends dead letters of topic back to the consumer group that
	// gave up on them, and only to it, with the same message ID: a consumer
	// with an Inbox still runs each message once. Each one leaves the dead
	// letters in the same atomic step, so two requeues of the same one send
	// it once. It returns how many it requeued and skips IDs that are no
	// longer dead letters.
	Requeue(ctx context.Context, topic string, ids ...string) (int, error)
	// Discard deletes dead letters of topic for good and returns how many
	// it deleted, skipping IDs that are no longer dead letters.
	Discard(ctx context.Context, topic string, ids ...string) (int, error)
	// DeadLetterStats returns the stats of each topic, in the order given.
	DeadLetterStats(ctx context.Context, topics ...string) ([]DeadLetterStats, error)
}

// BrokerHooks are told what a broker does with the messages that fail, for
// metrics and alerts (contrib/oteldovela counts them). Every field is
// optional. They run on the broker's goroutines, after the fact, and must
// return quickly. New fields may be added.
type BrokerHooks struct {
	// DeadLettered: a message of topic moved to the dead letters after
	// attempts deliveries to group.
	DeadLettered func(topic, group string, attempts int)
	// DeadLettersRemoved: n dead letters of topic left the dead letters
	// without being processed now, for reason:
	//   - "requeued": sent back to their consumer group (Requeue);
	//   - "discarded": deleted by an operator (Discard);
	//   - "expired": older than the broker's retention;
	//   - "dropped": the oldest, to keep the topic within its limit. They
	//     are lost: alert on it.
	DeadLettersRemoved func(topic, reason string, n int64)
}

// Reasons of BrokerHooks.DeadLettersRemoved.
const (
	RemovedRequeued  = "requeued"
	RemovedDiscarded = "discarded"
	RemovedExpired   = "expired"
	RemovedDropped   = "dropped"
)

// HookedBroker is a broker that reports to BrokerHooks.
// The brokers of contrib implement it.
//
// It never gets a new method: new capabilities come as separate interfaces.
type HookedBroker interface {
	// AddHooks adds h to the hooks the broker calls; earlier hooks stay.
	AddHooks(h BrokerHooks)
}
