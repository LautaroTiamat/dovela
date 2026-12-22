// Package kafkadovela is a message broker for package dovela/messaging on
// Apache Kafka (3.9 or newer):
//
//	broker, err := kafkadovela.Setup(svc, c.Kafka)
//	if err != nil { ... }
//	relay := messaging.NewRelay(store, broker, relaySettings, messaging.WithRelayLogger(svc.Logger))
//	consumer, err := messaging.NewConsumer(broker, "billing", routes)
//
// Each topic of messages is a Kafka topic, and each consumer group a Kafka
// consumer group, so every group gets every message and each message reaches
// one replica of the group. It creates, unless Settings.ManualTopics says
// otherwise:
//
//	books.sold                      the messages of a topic
//	dovela.retry.billing.books.sold the ones that failed for a group, waiting RetryDelay
//	dovela.dead.books.sold          the dead letters of a topic, of every group
package kafkadovela

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/messaging"
)

// Broker is a messaging.Publisher and messaging.Subscriber on Kafka. A
// message that fails waits RetryDelay in a topic of its group and is
// delivered again to any replica of it; after MaxAttempts deliveries, or at
// once for a messaging.Permanent failure, it moves to the dead letters of its
// topic with the error: DeadLetters lists them, Requeue sends them back to
// the group that gave up on them, and Discard deletes them.
//
// It connects when it is first used, and again whenever a connection is
// lost. It is safe for concurrent use.
type Broker struct {
	s     Settings
	log   *slog.Logger
	tls   *tls.Config
	extra []kgo.Opt

	pub   *kgo.Client // publishes what applications send
	inner *kgo.Client // moves messages to the retries and dead letters, and administers
	adm   *kadm.Client

	known sync.Map // Kafka topics seen to exist, by name

	ctx  context.Context // ends with Close
	stop context.CancelFunc
	bg   sync.WaitGroup

	deadMu sync.Mutex
	dead   map[string]*deadIndex // by topic of messages

	noConn atomic.Int64 // when a failed connection was last logged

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

// WithTLSConfig sets the TLS configuration of the connections, instead of the
// one of KAFKA_TLS and KAFKA_CA_FILE: for client certificates, say.
func WithTLSConfig(c *tls.Config) Option {
	return func(b *Broker) { b.tls = c.Clone() }
}

// WithClientOptions adds options of the Kafka client (franz-go) to every
// connection: another authentication (kgo.SASL), a larger limit for the
// messages (kgo.ProducerBatchMaxBytes), a session timeout... The ones this
// package depends on, such as the group and how offsets are committed,
// cannot be changed.
func WithClientOptions(opts ...kgo.Opt) Option {
	return func(b *Broker) { b.extra = append(b.extra, opts...) }
}

// New returns a broker for the cluster of s. It does not connect yet; call
// Close when done.
func New(s Settings, opts ...Option) (*Broker, error) {
	if !s.Enabled() {
		return nil, errors.New("kafkadovela: messaging needs KAFKA_BROKERS")
	}
	if !validName(s.Prefix) {
		return nil, errors.New("kafkadovela: the prefix may only have letters, digits, '.', '_' and '-'")
	}
	s = s.withDefaults()
	b := &Broker{s: s, log: slog.Default(), dead: map[string]*deadIndex{}}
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
	// Callers have deadlines; what they publish again may arrive twice, as
	// delivery is at least once.
	cancelable := kgo.AllowIdempotentProduceCancellation()
	var err error
	if b.pub, err = b.client(cancelable); err != nil {
		return nil, err
	}
	// A message moves with more headers than it came with, so it needs room
	// above the limit it was published under.
	if b.inner, err = b.client(cancelable, kgo.ProducerBatchMaxBytes(innerMaxBytes)); err != nil {
		b.pub.Close()
		return nil, err
	}
	b.adm = kadm.NewClient(b.inner)
	b.ctx, b.stop = context.WithCancel(context.Background())
	return b, nil
}

// innerMaxBytes is the largest message the retries and dead letters take.
const innerMaxBytes = 16 << 20

// dialTimeout bounds setting up a connection.
const dialTimeout = 10 * time.Second

// client returns a client with the options every one has, then the user's,
// then opts.
func (b *Broker) client(opts ...kgo.Opt) (*kgo.Client, error) {
	mech, err := b.s.mechanism()
	if err != nil {
		return nil, err
	}
	base := []kgo.Opt{
		kgo.SeedBrokers(b.s.Brokers...),
		kgo.ClientID("dovela"),
		kgo.DialTimeout(dialTimeout),
		kgo.WithHooks(connHook{b}),
		kgo.WithLogger(clientLog{b.log}),
		// How soon a leader that moved is found.
		kgo.MetadataMinAge(500 * time.Millisecond),
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.RecordPartitioner(spread{}),
		kgo.SessionTimeout(sessionTimeout),
		kgo.FetchIsolationLevel(kgo.ReadCommitted()),
		kgo.FetchMaxBytes(16 << 20),
		// A partition that waited for a retry joins the next fetch, so this
		// is how late it may be.
		kgo.FetchMaxWait(500 * time.Millisecond),
	}
	if b.tls != nil {
		base = append(base, kgo.DialTLSConfig(b.tls.Clone()))
	}
	if mech != nil {
		base = append(base, kgo.SASL(mech))
	}
	base = append(base, b.extra...)
	c, err := kgo.NewClient(append(base, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("kafkadovela: %w", err)
	}
	return c, nil
}

// Setup returns a broker for the cluster of s that logs to the logger of svc
// and disconnects when svc stops.
func Setup(svc *dovela.Service, s Settings, opts ...Option) (*Broker, error) {
	if err := s.Check(svc.Settings); err != nil {
		return nil, err
	}
	b, err := New(s, append([]Option{WithLogger(svc.Logger)}, opts...)...)
	if err != nil {
		return nil, err
	}
	if svc.Settings.Production() && s.User == "" && len(b.extra) == 0 && (b.tls == nil || len(b.tls.Certificates) == 0 && b.tls.GetClientCertificate == nil) {
		b.log.Warn("kafkadovela: connecting to Kafka without credentials (KAFKA_USER, or a client certificate with WithTLSConfig)")
	}
	svc.OnStop(b.Close)
	return b, nil
}

// Close disconnects. Stop the relays and consumers that use b before.
func (b *Broker) Close() error {
	b.stop()
	b.bg.Wait()
	b.pub.Close()
	b.inner.Close()
	return nil
}

// Names of the Kafka topics. A group has no ".", so the names of two groups
// never meet, and no topic of messages starts with "dovela.".
func (b *Broker) events(topic string) string { return b.s.Prefix + topic }
func (b *Broker) retry(group, topic string) string {
	return b.s.Prefix + "dovela.retry." + group + "." + topic
}
func (b *Broker) deadTopic(topic string) string { return b.s.Prefix + "dovela.dead." + topic }

// maxName is the longest name of a Kafka topic.
const maxName = 249

// validName reports whether s has only what Kafka takes in names.
func validName(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// checkTopic refuses the topics that cannot be a Kafka topic.
func (b *Broker) checkTopic(topic string) error {
	switch {
	case topic == "":
		return errors.New("a message needs a topic")
	case !validName(topic) || topic == "." || topic == "..":
		return fmt.Errorf("the topic %q has characters other than letters, digits, '.', '_' and '-'", clip(topic, 100))
	case strings.HasPrefix(topic, "dovela."):
		return fmt.Errorf("the topic %q starts with \"dovela.\", which is reserved", clip(topic, 100))
	case len(b.deadTopic(topic)) > maxName:
		return fmt.Errorf("the topic %q is too long: %d bytes with the prefix, and Kafka takes %d", clip(topic, 100), len(b.deadTopic(topic)), maxName)
	}
	return nil
}

// errMissing: a Kafka topic does not exist, and ManualTopics is on.
var errMissing = errors.New("the Kafka topic does not exist (KAFKA_MANUAL_TOPICS is on: create it)")

// kind is what a Kafka topic holds.
type kind int

const (
	kindEvents kind = iota
	kindRetry
	kindDead
)

// ensure makes sure the Kafka topic name exists, creating it if it may.
func (b *Broker) ensure(ctx context.Context, name string, k kind) error {
	if _, ok := b.known.Load(name); ok {
		return nil
	}
	exists, err := b.exists(ctx, name)
	if err != nil || exists {
		return err
	}
	if b.s.ManualTopics {
		return fmt.Errorf("%s: %w", name, errMissing)
	}
	partitions, factor := int32(-1), int16(-1)
	if b.s.Partitions > 0 {
		partitions = int32(min(b.s.Partitions, 10_000))
	}
	if b.s.ReplicationFactor > 0 {
		factor = int16(min(b.s.ReplicationFactor, 100))
	}
	str := func(s string) *string { return &s }
	var cfg map[string]*string
	if k != kindEvents {
		cfg = map[string]*string{"max.message.bytes": str(fmt.Sprint(innerMaxBytes))}
	}
	if k == kindDead {
		// Each dead letter is a key, and deleting one writes its key
		// without a value: compaction forgets it and keeps the others
		// forever. One partition keeps them in one place to list.
		partitions = 1
		cfg["cleanup.policy"] = str("compact")
		cfg["min.cleanable.dirty.ratio"] = str("0.1")
		cfg["segment.ms"] = str("86400000")
	}
	r, err := b.adm.CreateTopic(ctx, partitions, factor, cfg, name)
	if err == nil {
		err = r.Err
	}
	if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("create the Kafka topic %s: %w", name, err)
	}
	b.known.Store(name, true)
	return nil
}

// exists reports whether the Kafka topic name exists.
func (b *Broker) exists(ctx context.Context, name string) (bool, error) {
	md, err := b.adm.Metadata(ctx, name)
	if err != nil {
		return false, fmt.Errorf("look up the Kafka topic %s: %w", name, err)
	}
	t, ok := md.Topics[name]
	switch {
	case !ok || errors.Is(t.Err, kerr.UnknownTopicOrPartition):
		return false, nil
	case t.Err != nil && !kerr.IsRetriable(t.Err):
		return false, fmt.Errorf("look up the Kafka topic %s: %w", name, t.Err)
	}
	b.known.Store(name, true)
	return true, nil
}

// refused reports whether the cluster will not serve this client until
// someone changes something: the credentials, a permission, the certificate,
// a topic nobody created. Anything else may pass.
func refused(err error) bool {
	var cert *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	if errors.As(err, &cert) || errors.As(err, &unknown) || errors.Is(err, errMissing) {
		return true
	}
	for _, e := range []error{kerr.SaslAuthenticationFailed, kerr.UnsupportedSaslMechanism, kerr.IllegalSaslState,
		kerr.TopicAuthorizationFailed, kerr.GroupAuthorizationFailed, kerr.ClusterAuthorizationFailed, kerr.TransactionalIDAuthorizationFailed,
		kerr.PolicyViolation, kerr.InvalidReplicationFactor, kerr.InvalidPartitions, kerr.InvalidConfig, kerr.InvalidTopicException, kerr.InvalidGroupID} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// connHook logs the connections that fail: the client keeps trying without
// telling, so a consumer would go quiet.
type connHook struct{ b *Broker }

func (h connHook) OnBrokerConnect(meta kgo.BrokerMetadata, _ time.Duration, _ net.Conn, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	now := time.Now().UnixNano()
	if last := h.b.noConn.Load(); now-last < int64(30*time.Second) || !h.b.noConn.CompareAndSwap(last, now) {
		return
	}
	h.b.log.Warn("kafkadovela: connecting failed; trying again (logged at most every 30 seconds)", "server", net.JoinHostPort(meta.Host, fmt.Sprint(meta.Port)), "error", err)
}

// clientLog passes on what the client logs as an error.
type clientLog struct{ l *slog.Logger }

func (clientLog) Level() kgo.LogLevel { return kgo.LogLevelError }

func (c clientLog) Log(_ kgo.LogLevel, msg string, kv ...any) {
	c.l.Warn("kafkadovela: the Kafka client reports: "+msg, kv...)
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
