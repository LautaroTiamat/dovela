// Package rabbitdovela is a message broker for package dovela/messaging on
// RabbitMQ (3.13 or newer):
//
//	broker, err := rabbitdovela.Setup(svc, c.Rabbit)
//	if err != nil { ... }
//	relay := messaging.NewRelay(store, broker, relaySettings, messaging.WithRelayLogger(svc.Logger))
//	consumer, err := messaging.NewConsumer(broker, "billing", routes)
//
// Messages go to one topic exchange, with the topic as routing key. Each
// consumer group has a quorum queue for each of its topics, so every group
// gets every message and each message reaches one replica of the group. It
// declares, all durable (with the default prefix):
//
//	dovela.events                   the exchange
//	dovela.q:billing:books.sold     the messages of a topic for a group
//	dovela.retry:billing:books.sold the failed ones, waiting RetryDelay
//	dovela.dead:books.sold          the dead letters of a topic
package rabbitdovela

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/messaging"
)

// Broker is a messaging.Publisher and messaging.Subscriber on RabbitMQ. A
// message that fails waits RetryDelay in a queue of its own and is delivered
// again to any replica of the group; after MaxAttempts deliveries, or at once
// for a messaging.Permanent failure, it moves to the dead letters of its
// topic with the error: DeadLetters lists them, Requeue sends them back to
// the group that gave up on them, and Discard deletes them.
//
// It connects when it is first used, and again whenever the connection is
// lost. It is safe for concurrent use.
type Broker struct {
	s   Settings
	log *slog.Logger
	tls *tls.Config

	// RabbitMQ stops reading from connections that publish while it is short
	// of memory or disk, so each use has its own connection: a blocked one
	// must not hold back acknowledgements.
	pub  *link // publishes, and moves failed messages
	dead *link // dead-letter administration, one operation at a time
	idle chan *confirmed
	busy chan struct{} // held by the operation that uses dead

	oldestMu sync.Mutex
	oldest   map[string]oldest // by topic, for DeadLetterStats

	hooksMu sync.Mutex
	hooks   atomic.Pointer[[]messaging.BrokerHooks]
}

// Option configures a Broker.
type Option func(*Broker)

// WithLogger sets the logger (slog.Default otherwise).
func WithLogger(l *slog.Logger) Option {
	return func(b *Broker) {
		if l != nil {
			b.log = l
		}
	}
}

// WithHooks adds hooks the broker calls as dead letters come and go, as
// AddHooks does.
func WithHooks(h messaging.BrokerHooks) Option {
	return func(b *Broker) { b.AddHooks(h) }
}

// WithTLSConfig sets the TLS configuration of amqps:// connections, instead
// of the one of RABBITMQ_CA_FILE: for client certificates, say.
func WithTLSConfig(c *tls.Config) Option {
	return func(b *Broker) { b.tls = c.Clone() }
}

// New returns a broker for the server of s. It does not connect yet; call
// Close when done.
func New(s Settings, opts ...Option) (*Broker, error) {
	if !s.Enabled() {
		return nil, errors.New("rabbitdovela: messaging needs RABBITMQ_URL")
	}
	s = s.withDefaults()
	b := &Broker{s: s, log: slog.Default(), idle: make(chan *confirmed, 16), busy: make(chan struct{}, 1), oldest: map[string]oldest{}}
	for _, o := range opts {
		o(b)
	}
	if b.tls == nil {
		t, err := s.tlsConfig()
		if err != nil {
			return nil, err
		}
		b.tls = t
	}
	b.pub, b.dead = b.newLink(), b.newLink()
	return b, nil
}

// Setup returns a broker for the server of s that logs to the logger of svc
// and disconnects when svc stops.
func Setup(svc *dovela.Service, s Settings, opts ...Option) (*Broker, error) {
	if err := s.Check(svc.Settings); err != nil {
		return nil, err
	}
	b, err := New(s, append([]Option{WithLogger(svc.Logger)}, opts...)...)
	if err != nil {
		return nil, err
	}
	svc.OnStop(b.Close)
	return b, nil
}

// Close disconnects. Stop the relays and consumers that use b before.
func (b *Broker) Close() error {
	return errors.Join(b.pub.close(), b.dead.close())
}

// Names of what the broker declares. A group has no ":", so the names of two
// groups never meet.
func (b *Broker) exchange() string                 { return b.s.Prefix + "events" }
func (b *Broker) queue(group, topic string) string { return b.s.Prefix + "q:" + group + ":" + topic }
func (b *Broker) retry(group, topic string) string {
	return b.s.Prefix + "retry:" + group + ":" + topic
}
func (b *Broker) deadQueue(topic string) string { return b.s.Prefix + "dead:" + topic }
func (b *Broker) lockQueue(topic string) string { return b.s.Prefix + "lock:" + topic }

// maxName is the longest name or routing key of AMQP 0-9-1.
const maxName = 255

// checkTopic refuses the topics that cannot be a routing key, or would be a
// pattern in a binding.
func (b *Broker) checkTopic(topic string) error {
	switch {
	case topic == "":
		return errors.New("a message needs a topic")
	case strings.ContainsAny(topic, "*#"):
		return fmt.Errorf("the topic %q holds a wildcard (* or #)", clip(topic, 100))
	case len(b.deadQueue(topic)) > maxName:
		return fmt.Errorf("the topic %q is too long: %d bytes with the prefix, and RabbitMQ takes %d", clip(topic, 100), len(b.deadQueue(topic)), maxName)
	}
	return nil
}

// dialTimeout bounds setting up a connection, handshake included.
const dialTimeout = 10 * time.Second

// errURL is the answer to a URL that the client cannot read. It never repeats
// any part of the URL: what stands where the port or a parameter should be
// may be a piece of the password.
var errURL = errors.New("connect: RABBITMQ_URL cannot be read as amqp://user:password@host:port/vhost: check the host, the port and the parameters, and percent-encode the reserved characters of the password")

func (b *Broker) dial(ctx context.Context) (*amqp.Connection, error) {
	if _, err := amqp.ParseURI(b.s.URL); err != nil {
		return nil, errURL
	}
	stop := func() bool { return true }
	cfg := amqp.Config{Dial: func(network, addr string) (net.Conn, error) {
		d := net.Dialer{Timeout: dialTimeout}
		c, err := d.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		// The client lifts the deadline when the handshake ends.
		end := time.Now().Add(dialTimeout)
		if t, ok := ctx.Deadline(); ok && t.Before(end) {
			end = t
		}
		stop = context.AfterFunc(ctx, func() { _ = c.Close() })
		return c, c.SetDeadline(end)
	}, Properties: amqp.NewConnectionProperties()}
	cfg.Properties.SetClientConnectionName("dovela")
	if b.tls != nil {
		cfg.TLSClientConfig = b.tls.Clone()
	}
	c, err := amqp.DialConfig(b.s.URL, cfg)
	stop()
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	return c, nil
}

// link keeps one connection, made when it is needed.
type link struct {
	dial func(context.Context) (*amqp.Connection, error)

	// A mutex that gives up with a context: connecting may take long.
	mu     chan struct{}
	conn   *amqp.Connection
	paused atomic.Pointer[string] // why the server stopped reading from conn
	closed bool
}

func (b *Broker) newLink() *link { return &link{dial: b.dial, mu: make(chan struct{}, 1)} }

var errClosed = errors.New("the broker is closed")

// get returns the connection, made again if it was lost.
func (l *link) get(ctx context.Context) (*amqp.Connection, error) {
	select {
	case l.mu <- struct{}{}:
		defer func() { <-l.mu }()
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for a connection: %w", ctx.Err())
	}
	if l.closed {
		return nil, errClosed
	}
	if l.conn != nil && !l.conn.IsClosed() {
		// Nothing would come back until the server resumes.
		if why := l.paused.Load(); why != nil {
			return nil, fmt.Errorf("the server is not accepting messages: %s", *why)
		}
		return l.conn, nil
	}
	c, err := l.dial(ctx)
	if err != nil {
		return nil, err
	}
	l.paused.Store(nil)
	blocked := c.NotifyBlocked(make(chan amqp.Blocking, 4))
	go func() { // ends with the connection
		for x := range blocked {
			if x.Active {
				l.paused.Store(&x.Reason)
			} else {
				l.paused.Store(nil)
			}
		}
	}()
	l.conn = c
	return c, nil
}

// drop closes c: an operation on it did not answer in time. What waits for
// it fails, and the next use connects again.
func (l *link) drop(c *amqp.Connection) {
	_ = c.CloseDeadline(time.Now().Add(100 * time.Millisecond))
}

func (l *link) close() error {
	l.mu <- struct{}{}
	defer func() { <-l.mu }()
	l.closed = true
	if l.conn == nil || l.conn.IsClosed() {
		return nil
	}
	if err := l.conn.CloseDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, amqp.ErrClosed) {
		return fmt.Errorf("rabbitdovela: close: %w", err)
	}
	return nil
}

// deliveryLimit is the x-delivery-limit of the quorum queues: in effect,
// none. The broker counts the deliveries itself; RabbitMQ 4 would drop a
// message after 20. It is not -1, the documented way to have no limit,
// because RabbitMQ 3.13 then drops every message returned to the queue.
const deliveryLimit = 1_000_000

// declare creates what a group needs to consume a topic, but its dead
// letters (see declareDead). The arguments never
// depend on settings: RabbitMQ refuses to declare a queue again with others.
func (b *Broker) declare(ch *amqp.Channel, group, topic string) error {
	if err := b.declareExchange(ch); err != nil {
		return err
	}
	q := b.queue(group, topic)
	// At-least-once: a message leaves the retry queue only once the queue of
	// the group has it.
	if _, err := ch.QueueDeclare(b.retry(group, topic), true, false, false, false, amqp.Table{
		"x-queue-type": "quorum", "x-delivery-limit": deliveryLimit, "x-overflow": "reject-publish",
		"x-dead-letter-exchange": "", "x-dead-letter-routing-key": q, "x-dead-letter-strategy": "at-least-once",
	}); err != nil {
		return fmt.Errorf("declare the queue %s: %w", b.retry(group, topic), err)
	}
	if _, err := ch.QueueDeclare(q, true, false, false, false, amqp.Table{"x-queue-type": "quorum", "x-delivery-limit": deliveryLimit}); err != nil {
		return fmt.Errorf("declare the queue %s: %w", q, err)
	}
	if err := ch.QueueBind(q, topic, b.exchange(), false, nil); err != nil {
		return fmt.Errorf("bind the queue %s: %w", q, err)
	}
	return nil
}

func (b *Broker) declareExchange(ch *amqp.Channel) error {
	if err := ch.ExchangeDeclare(b.exchange(), amqp.ExchangeTopic, true, false, false, false, nil); err != nil {
		return fmt.Errorf("declare the exchange %s: %w", b.exchange(), err)
	}
	return nil
}

// deadArgs make the dead letters a classic queue: it gives a message that is
// read and returned its place back, so they can be listed page by page. A
// quorum queue moves it behind the others.
var deadArgs = amqp.Table{"x-queue-type": "classic"}

func (b *Broker) declareDead(ch *amqp.Channel, topic string) error {
	if _, err := ch.QueueDeclare(b.deadQueue(topic), true, false, false, false, deadArgs); err != nil {
		return fmt.Errorf("declare the queue %s: %w", b.deadQueue(topic), err)
	}
	return nil
}

// deadDown reports whether err, from storing a message in the dead letters or
// declaring them, means that they are out of reach while the server works: a
// classic queue lives in one node of a cluster, and that node is down.
func deadDown(err error) bool {
	var e *amqp.Error
	return errors.Is(err, errNotStored) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &e) && e.Code == amqp.NotFound
}

// refused reports whether the server will not serve this client until
// someone changes something: the credentials, a permission, the virtual
// host, the certificate, a queue that exists with other arguments. Anything
// else may pass.
func refused(err error) bool {
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) || errors.Is(err, errClosed) {
		return true
	}
	var e *amqp.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code {
	case amqp.AccessRefused, amqp.PreconditionFailed:
		return true
	case amqp.NotAllowed: // also for a connection limit reached
		return !strings.Contains(e.Reason, "limit")
	}
	return false
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
