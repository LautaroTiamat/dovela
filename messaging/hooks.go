package messaging

import (
	"context"
	"time"
)

// The outcomes reported to RelayHooks and ConsumerHooks.
const (
	// OutcomePublished: the relay published the message.
	OutcomePublished = "published"
	// OutcomeRetry: another attempt follows, after a backoff.
	OutcomeRetry = "retry"
	// OutcomeSetAside: the relay set the message aside (see Failer).
	OutcomeSetAside = "set_aside"
	// OutcomeAcknowledged: the consumer's operation succeeded.
	OutcomeAcknowledged = "acknowledged"
	// OutcomeDuplicate: the inbox had processed the message already.
	OutcomeDuplicate = "duplicate"
	// OutcomeRejected: the consumer refused the message permanently; the
	// broker moves it to the dead letters.
	OutcomeRejected = "rejected"
)

// RelayHooks are called by a Relay as it publishes (WithRelayHooks), for
// metrics. They run on the relay's goroutine: keep them fast. A nil field
// is skipped; fields may be added.
type RelayHooks struct {
	// Relayed is called after each batch with the number of its messages of
	// topic that had outcome: OutcomePublished, OutcomeRetry or
	// OutcomeSetAside.
	Relayed func(topic, outcome string, n int)
}

// ConsumerHooks are called by a Consumer as it handles messages
// (WithConsumerHooks), for metrics. They run on the delivery's goroutine,
// concurrently: keep them fast and safe for concurrent use. A nil field is
// skipped; fields may be added.
type ConsumerHooks struct {
	// Handled is called after each delivery with its topic, its outcome
	// (OutcomeAcknowledged, OutcomeDuplicate, OutcomeRetry or
	// OutcomeRejected) and how long it took.
	Handled func(topic, outcome string, took time.Duration)
	// Started is called before the function of a route (Route.Handle) runs,
	// and returns its context, to which it may add something, and what to
	// call with its outcome at the end, or nil. The operations have the
	// traces of any request instead.
	Started func(ctx context.Context, d Delivery) (context.Context, func(outcome string))
}
