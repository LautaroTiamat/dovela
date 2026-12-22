// Package messaging connects a Dovela application to a message broker
// without losing messages and without generated code:
//
//   - Outbox publishes on behalf of use cases. It stores each message in the
//     same transaction as the data that caused it (the unit of work in the
//     context), so a message exists if and only if the change committed; a
//     simulation rolls both back.
//   - Relay, a dovela.Transport, takes the stored messages to the broker,
//     retrying with backoff while it is down.
//   - Consumer, a dovela.Transport, receives messages and runs operations
//     with them (dovela.Server.Invoke): an operation behaves the same whether
//     an HTTP request, a gRPC call or a message started it. It can run a
//     function instead (Route.Handle). With an Inbox, a message delivered
//     twice runs once.
//
// The broker is behind two small interfaces, Publisher and Subscriber;
// contrib/redisdovela/streams implements them on Valkey or Redis Streams,
// contrib/rabbitdovela on RabbitMQ, contrib/kafkadovela on Apache Kafka and
// contrib/sqldovela/queue on a table of the application's database, for its
// background jobs.
// The outbox store is behind Store;
// contrib/sqldovela/outbox implements it (and Inbox) on PostgreSQL, MySQL,
// SQL Server and SQLite for database/sql, and contrib/gormdovela/outbox for
// GORM.
//
// Delivery is at least once: a consumer may see a message more than once,
// which the inbox absorbs. There is no ordering guarantee: a message that
// fails waits for its next attempt while later ones go on, and the relay
// publishes a retried message after newer ones.
//
// The interfaces that other packages implement (Store, Inbox, Publisher,
// Subscriber) never gain methods. A new capability is an optional interface
// (Failer, BacklogReader, InboxPurger, DeadLetterQueue, HookedBroker) that
// this package detects with a type assertion, so an implementation written
// for an older release keeps compiling and working, without the capability.
//
// Messages can be signed (opt-in): NewSignedOutbox signs each one with
// HMAC-SHA256 when it is stored, and a consumer with WithSigning or
// WithSigningKeys rejects messages that are unsigned, altered in the outbox
// table or on the broker, or too old. See SigningSettings for the rollout.
package messaging

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"
)

// Message is one message of a topic.
type Message struct {
	// ID identifies the message, for deduplication; NewMessage and Outbox
	// set it (a UUIDv7) when it is empty.
	ID string
	// Topic names what happened ("books.sold").
	Topic string
	// Key groups messages that belong together (an order ID). It is stored
	// and delivered with the message; nothing orders messages by it.
	Key string
	// Payload is the content, JSON as NewMessage writes it.
	Payload []byte
	// Headers carry metadata: X-Request-Id, traceparent, parameters of the
	// operation a consumer runs...
	Headers map[string]string
	// Time is when the message was created.
	Time time.Time
}

// NewMessage returns a message of topic with v encoded as JSON.
func NewMessage(topic string, v any) (Message, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return Message{}, fmt.Errorf("messaging: encode %s: %w", topic, err)
	}
	return Message{ID: NewID(), Topic: topic, Payload: b, Time: time.Now().UTC()}, nil
}

// NewID returns a random UUIDv7: unique, and ordered by creation time.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	ms := uint64(time.Now().UnixMilli())
	binary.BigEndian.PutUint16(b[0:2], uint16(ms>>32))
	binary.BigEndian.PutUint32(b[2:6], uint32(ms))
	b[6] = 0x70 | b[6]&0x0f
	b[8] = 0x80 | b[8]&0x3f
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// Publisher sends messages to a broker. Use cases publish through an Outbox,
// which is a Publisher too; the Relay uses the broker's.
//
// Publish returns nil when every message was published. When the broker
// refuses some of them for their own sake, it returns a *PublishError naming
// them: the others were published. Any other error means that the broker or
// the connection failed and nothing is known of any message: the caller
// sends them all again (consumers absorb the duplicates). Return that one,
// not a *PublishError, for a failure that will pass (unreachable, full,
// read-only): the Relay sets aside the messages refused on their own after
// MaxAttempts, but never for an outage. A Permanent error, for one message
// or for the call, means another attempt cannot succeed: the Relay sets such
// a message aside instead of retrying it.
type Publisher interface {
	Publish(ctx context.Context, msgs ...Message) error
}

// PublishError reports the messages of a Publish call that the broker
// refused; the others were published.
type PublishError struct {
	// Failed holds the error of each refused message, by its index in the
	// arguments of Publish.
	Failed map[int]error
}

func (e *PublishError) indexes() []int {
	ix := make([]int, 0, len(e.Failed))
	for i := range e.Failed {
		ix = append(ix, i)
	}
	slices.Sort(ix)
	return ix
}

func (e *PublishError) Error() string {
	ix := e.indexes()
	if len(ix) == 0 {
		return "messaging: publish: no message failed"
	}
	return "messaging: publish: " + strconv.Itoa(len(ix)) + " messages refused; message " + strconv.Itoa(ix[0]) + ": " + e.Failed[ix[0]].Error()
}

// Unwrap returns the errors of the refused messages, in order.
func (e *PublishError) Unwrap() []error {
	ix := e.indexes()
	errs := make([]error, len(ix))
	for n, i := range ix {
		errs[n] = e.Failed[i]
	}
	return errs
}

// Delivery is a message received from a broker.
type Delivery struct {
	Message
	// Attempt counts the deliveries of the message to the group, from 1.
	Attempt int
}

// Handler processes a delivery. Returning nil acknowledges it; an error
// makes the broker deliver it again later, and a Permanent error (or too
// many attempts) moves it to the dead letters.
type Handler func(ctx context.Context, d Delivery) error

// Subscriber receives messages from a broker.
type Subscriber interface {
	// Subscribe delivers the messages of topics to h, shared among the
	// consumers of group (each message reaches one consumer of each group),
	// until ctx is canceled; then it waits for the deliveries in progress
	// and returns nil.
	Subscribe(ctx context.Context, group string, topics []string, h Handler) error
}

type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent marks a failure that another attempt cannot fix (the message is
// invalid): the message goes to the dead letters at once.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// IsPermanent reports whether err was marked with Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}
