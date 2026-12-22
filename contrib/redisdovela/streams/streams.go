// Package streams is a message broker for package dovela/messaging on Redis or
// Valkey Streams, on the server of REDIS_URL (see contrib/redisdovela):
//
//	broker, err := streams.Setup(svc, c.Redis, c.Streams)
//	if err != nil { ... }
//	relay := messaging.NewRelay(store, broker, relaySettings, messaging.WithRelayLogger(svc.Logger))
//	consumer, err := messaging.NewConsumer(broker, "billing", routes)
package streams

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/redisdovela"
	"github.com/LautaroTiamat/dovela/contrib/redisdovela/internal/redisopt"
	"github.com/LautaroTiamat/dovela/messaging"
)

// Settings configure the message broker on Redis or Valkey Streams
// (Broker). They are read from the environment with the rest of the
// configuration; the server is the one of REDIS_URL.
type Settings struct {
	// Prefix starts the name of every stream: a topic "books.sold" is the
	// stream "dovela:stream:books.sold", and its dead letters are
	// "dovela:stream:dead:books.sold".
	Prefix string `env:"STREAMS_PREFIX" default:"dovela:stream:"`
	// MaxLen bounds each stream, approximately: older entries are trimmed.
	// Keep it well above what consumers may fall behind.
	MaxLen int64 `env:"STREAMS_MAX_LEN" default:"1000000" min:"1"`
	// Batch is the number of messages read at a time.
	Batch int `env:"STREAMS_BATCH" default:"16" min:"1" max:"1000"`
	// Concurrency is the number of messages processed at the same time by
	// each consumer. Even 1 keeps no order: a failed message waits
	// RetryDelay while the next ones are processed.
	Concurrency int `env:"STREAMS_CONCURRENCY" default:"4" min:"1" max:"256"`
	// RetryDelay is how long a failed message waits before another attempt
	// (also how long a consumer that stopped holds its messages). Keep it
	// above the time a replica takes to process what it read: the slowest
	// handler times Batch times the number of topics, divided by
	// Concurrency. A message that takes longer, or still waits for a worker,
	// may be delivered to another replica too.
	RetryDelay time.Duration `env:"STREAMS_RETRY_DELAY" default:"30s" min:"10ms"`
	// MaxAttempts bounds the deliveries of a message: a failure on the last
	// one moves it to the dead letters. Every delivery counts, also one that
	// ended without an outcome because the process died or stopped. After
	// three more of those the message goes to the dead letters without
	// running, so one that kills the process cannot do it forever.
	MaxAttempts int `env:"STREAMS_MAX_ATTEMPTS" default:"10" min:"1"`
	// DeadMaxLen bounds the dead letters of each topic, exactly: past it the
	// oldest are dropped, which is logged as an error and reported to
	// messaging.BrokerHooks (reason "dropped"), so an alert can tell.
	DeadMaxLen int64 `env:"STREAMS_DEAD_MAX_LEN" default:"100000" min:"1"`
	// DeadRetention deletes the dead letters older than it, checked by each
	// consumer every tenth of it (at most every minute); 0 keeps them until
	// they are requeued, discarded or dropped.
	DeadRetention time.Duration `env:"STREAMS_DEAD_RETENTION" min:"0"`
}

func (s Settings) withDefaults() Settings {
	if s.Prefix == "" {
		s.Prefix = "dovela:stream:"
	}
	if s.MaxLen <= 0 {
		s.MaxLen = 1_000_000
	}
	if s.Batch <= 0 {
		s.Batch = 16
	}
	if s.Concurrency <= 0 {
		s.Concurrency = 4
	}
	if s.RetryDelay <= 0 {
		s.RetryDelay = 30 * time.Second
	}
	if s.MaxAttempts <= 0 {
		s.MaxAttempts = 10
	}
	if s.DeadMaxLen <= 0 {
		s.DeadMaxLen = 100_000
	}
	if s.DeadRetention < 0 {
		s.DeadRetention = 0
	}
	return s
}

// Broker is a messaging.Publisher and messaging.Subscriber on Redis or
// Valkey Streams. Each topic is a stream; each consumer group of
// messaging.Consumer is a stream consumer group, so each message reaches one
// replica of each group. A message that fails stays pending and is claimed
// again after RetryDelay, by any replica; after MaxAttempts deliveries, or at
// once for a messaging.Permanent failure, it moves to the dead-letter stream
// of its topic with the error: DeadLetters lists them, Requeue sends them
// back to the group that gave up on them, and Discard deletes them.
type Broker struct {
	c    redis.UniversalClient
	s    Settings
	log  *slog.Logger
	name string
	// block bounds each blocking read, and so how long Subscribe takes to
	// return once its context is canceled.
	block time.Duration
	// busy holds the entries this process read and has not settled (see
	// job.key), so it never claims one it is still handling.
	busy sync.Map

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

// New returns a broker on c.
func New(c redis.UniversalClient, s Settings, opts ...Option) *Broker {
	host, _ := os.Hostname()
	var b [4]byte
	_, _ = rand.Read(b[:])
	br := &Broker{c: c, s: s.withDefaults(), log: slog.Default(), name: strings.Trim(host+"-"+hex.EncodeToString(b[:]), "-"), block: 2 * time.Second}
	for _, o := range opts {
		o(br)
	}
	return br
}

// Setup connects to the server of rs (REDIS_URL) with timeouts suited
// to messaging, and closes the connection when svc stops.
func Setup(svc *dovela.Service, rs redisdovela.Settings, s Settings) (*Broker, error) {
	if !rs.Enabled() {
		return nil, errors.New("redisdovela: messaging needs REDIS_URL")
	}
	if err := rs.Check(svc.Settings); err != nil {
		return nil, err
	}
	o, err := redisopt.Options(rs.URL, rs.CAFile)
	if err != nil {
		return nil, err
	}
	o.MaxRetries = 2
	o.DialTimeout, o.ReadTimeout, o.WriteTimeout, o.PoolTimeout = 5*time.Second, 5*time.Second, 5*time.Second, 5*time.Second
	c := redis.NewClient(o)
	svc.OnStop(c.Close)
	return New(c, s, WithLogger(svc.Logger)), nil
}

func (s *Broker) stream(topic string) string { return s.s.Prefix + topic }
func (s *Broker) dead(topic string) string   { return s.s.Prefix + "dead:" + topic }

// Publish implements messaging.Publisher: one round trip for the batch. A
// message without a topic is refused permanently; when the server refuses
// others for their own sake (a stream of the wrong type, say), the error is
// a *messaging.PublishError that names them. A failure of the server or the
// connection (unreachable, out of memory, loading, read-only) fails the
// whole call instead, even if some messages went through: the messages are
// not to blame, and publishing them again is safe.
func (s *Broker) Publish(ctx context.Context, msgs ...messaging.Message) error {
	if len(msgs) == 0 {
		return nil
	}
	refused := map[int]error{}
	sent := make([]int, 0, len(msgs))
	for i, m := range msgs {
		if m.Topic == "" {
			refused[i] = messaging.Permanent(errors.New("redisdovela: publish: a message needs a topic"))
			continue
		}
		sent = append(sent, i)
	}
	if len(sent) > 0 {
		cmds, err := s.c.Pipelined(ctx, func(p redis.Pipeliner) error {
			for _, i := range sent {
				m := msgs[i]
				p.XAdd(ctx, &redis.XAddArgs{Stream: s.stream(m.Topic), MaxLen: s.s.MaxLen, Approx: true, Values: fields(m)})
			}
			return nil
		})
		if err != nil && len(cmds) != len(sent) {
			return fmt.Errorf("redisdovela: publish: %w", err)
		}
		for n, c := range cmds {
			cerr := c.Err()
			if cerr == nil {
				continue
			}
			if !aboutCommand(cerr) {
				return fmt.Errorf("redisdovela: publish: %w", cerr)
			}
			refused[sent[n]] = fmt.Errorf("redisdovela: publish: %w", cerr)
		}
	}
	if len(refused) > 0 {
		return &messaging.PublishError{Failed: refused}
	}
	return nil
}

// transient reports whether err says nothing about the command: the
// connection or the server failed, and the same command may succeed later.
// Anything else the server answers (WRONGTYPE, NOPERM) is about the command.
func transient(err error) bool {
	var reply redis.Error
	if !errors.As(err, &reply) {
		var cert *tls.CertificateVerificationError
		return !errors.As(err, &cert)
	}
	code, _, _ := strings.Cut(reply.Error(), " ")
	switch code {
	case "OOM", "LOADING", "READONLY", "MISCONF", "MASTERDOWN", "NOREPLICAS", "CLUSTERDOWN", "TRYAGAIN", "BUSY":
		return true
	}
	return strings.HasPrefix(reply.Error(), "ERR max number of clients")
}

// aboutCommand reports whether the server refused one command for its own
// sake. Setting up a connection can fail too (its certificate, credentials
// or database), and then the client gives that error to every command sent
// on it: no command is to blame.
func aboutCommand(err error) bool {
	var reply redis.Error
	if !errors.As(err, &reply) || transient(err) {
		return false
	}
	msg := reply.Error()
	for _, p := range []string{"NOAUTH", "WRONGPASS", "NOPROTO", "ERR DB index", "ERR invalid DB", "ERR SELECT"} {
		if strings.HasPrefix(msg, p) {
			return false
		}
	}
	// NOPERM for a command other than the one sent: SELECT, HELLO.
	return !strings.HasPrefix(msg, "NOPERM") || !strings.Contains(msg, "command") || strings.Contains(msg, "'xadd'")
}

// noGroup reports whether a stream or its consumer group is gone, as after
// the server lost its data.
func noGroup(err error) bool {
	var reply redis.Error
	return errors.As(err, &reply) && strings.HasPrefix(reply.Error(), "NOGROUP")
}

func fields(m messaging.Message) []any {
	h, _ := json.Marshal(m.Headers)
	if m.Headers == nil {
		h = []byte("{}")
	}
	t := m.Time
	if t.IsZero() {
		t = time.Now()
	}
	if m.ID == "" {
		// Consumers deduplicate by ID: every message needs its own.
		m.ID = messaging.NewID()
	}
	return []any{"id", m.ID, "topic", m.Topic, "key", m.Key, "payload", m.Payload, "headers", string(h), "time", strconv.FormatInt(t.UnixMilli(), 10)}
}

// delivery decodes a stream entry.
func delivery(topic string, x redis.XMessage, attempt int) (messaging.Delivery, error) {
	str := func(k string) string { v, _ := x.Values[k].(string); return v }
	d := messaging.Delivery{Message: messaging.Message{ID: str("id"), Topic: topic, Key: str("key"), Payload: []byte(str("payload"))}, Attempt: attempt}
	if d.ID == "" {
		// Written by another producer without an ID: the entry ID is unique
		// only within its stream.
		d.ID = topic + "/" + x.ID
	}
	if h := str("headers"); h != "" && h != "{}" {
		if err := json.Unmarshal([]byte(h), &d.Headers); err != nil {
			return d, fmt.Errorf("redisdovela: entry %s has invalid headers: %w", x.ID, err)
		}
	}
	if ms, err := strconv.ParseInt(str("time"), 10, 64); err == nil {
		d.Time = time.UnixMilli(ms).UTC()
	}
	return d, nil
}

type job struct {
	stream, topic string
	entry         redis.XMessage
	attempt       int
}

// busyKey identifies an entry of a group among the ones being handled.
func busyKey(group, stream, entry string) string { return group + "\x00" + stream + "\x00" + entry }

// dispatch hands js to the workers, marked as being handled. It returns
// false if ctx ended first: the rest stay pending, to be claimed later.
func (s *Broker) dispatch(ctx context.Context, group string, jobs chan<- job, js []job) bool {
	for _, j := range js {
		s.busy.Store(busyKey(group, j.stream, j.entry.ID), struct{}{})
	}
	for i, j := range js {
		select {
		case jobs <- j:
		case <-ctx.Done():
			for _, j := range js[i:] {
				s.busy.Delete(busyKey(group, j.stream, j.entry.ID))
			}
			return false
		}
	}
	return true
}

// createGroups creates the consumer group on the streams that lack it, from
// the start of the stream: messages published before the group existed are
// not lost.
func (s *Broker) createGroups(ctx context.Context, group string, streams []string) error {
	for _, st := range streams {
		if err := s.c.XGroupCreateMkStream(ctx, st, group, "0").Err(); err != nil && !strings.HasPrefix(err.Error(), "BUSYGROUP") {
			return fmt.Errorf("redisdovela: create group %s on %s: %w", group, st, err)
		}
	}
	return nil
}

// join creates the groups, waiting for a server that is down. It returns nil
// once they exist or ctx ends, and the error of a server that refuses.
func (s *Broker) join(ctx context.Context, group string, streams []string) error {
	for wait := time.Second; ; wait = min(2*wait, 30*time.Second) {
		err := s.createGroups(ctx, group, streams)
		if err == nil || ctx.Err() != nil {
			return nil
		}
		if !transient(err) {
			return err
		}
		s.log.Warn("redisdovela: cannot start consuming; retrying", "group", group, "error", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// leave removes the consumer of this process from the group on each stream
// where it holds nothing, so restarts do not pile up consumers. KEYS: topic
// stream; ARGV: group, consumer.
var leave = redis.NewScript(`
if #redis.call('XPENDING', KEYS[1], ARGV[1], '-', '+', 1, ARGV[2]) == 0 then
  return redis.call('XGROUP', 'DELCONSUMER', KEYS[1], ARGV[1], ARGV[2])
end
return 0
`)

// Subscribe implements messaging.Subscriber. While the server is down, also
// at the start, it keeps trying until ctx ends; it fails only when the server
// refuses (its credentials, a permission, a key of another type). If the
// server loses its data, it creates the consumer groups again.
func (s *Broker) Subscribe(ctx context.Context, group string, topics []string, h messaging.Handler) error {
	if group == "" || len(topics) == 0 {
		return errors.New("redisdovela: Subscribe needs a group and topics")
	}
	streams := make([]string, len(topics))
	topicOf := map[string]string{}
	for i, t := range topics {
		streams[i] = s.stream(t)
		topicOf[streams[i]] = t
	}
	if err := s.join(ctx, group, streams); err != nil {
		return err
	}

	// Deliveries in progress finish after ctx is canceled.
	work := context.WithoutCancel(ctx)
	jobs := make(chan job)
	acks := make(chan job, ackBatch)
	var acker sync.WaitGroup
	acker.Go(func() { s.ackLoop(work, group, acks) })
	var wg sync.WaitGroup
	for range s.s.Concurrency {
		wg.Go(func() {
			for j := range jobs {
				if s.process(work, group, j, h) {
					acks <- j // ackLoop forgets it once acknowledged
				} else {
					s.busy.Delete(busyKey(group, j.stream, j.entry.ID))
				}
			}
		})
	}
	var bg sync.WaitGroup
	bg.Go(func() { s.reclaimLoop(ctx, group, streams, topicOf, jobs) })
	if s.s.DeadRetention > 0 {
		bg.Go(func() { s.expireLoop(ctx, topics) })
	}

	args := &redis.XReadGroupArgs{Group: group, Consumer: s.name, Count: int64(s.s.Batch), Block: s.block}
	args.Streams = append(args.Streams, streams...)
	for range streams {
		args.Streams = append(args.Streams, ">")
	}
	s.log.Info("redisdovela: consuming", "group", group, "consumer", s.name, "streams", streams)
read:
	for ctx.Err() == nil {
		res, err := s.c.XReadGroup(ctx, args).Result()
		switch {
		case ctx.Err() != nil:
			break read
		case errors.Is(err, redis.Nil):
			continue
		case err != nil:
			if noGroup(err) {
				// The server lost its data (a restart without persistence,
				// FLUSHALL, a failover): nothing is read until the groups
				// exist again.
				s.log.Error("redisdovela: a consumer group is gone, as when the server loses its data; creating it again", "group", group, "error", err)
				err = s.createGroups(ctx, group, streams)
			}
			if err != nil {
				s.log.Warn("redisdovela: reading the streams failed; retrying", "error", err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
			continue
		}
		var js []job
		for _, st := range res {
			for _, e := range st.Messages {
				js = append(js, job{stream: st.Stream, topic: topicOf[st.Stream], entry: e, attempt: 1})
			}
		}
		if !s.dispatch(ctx, group, jobs, js) {
			break read
		}
	}
	bg.Wait()
	close(jobs)
	wg.Wait()
	close(acks)
	acker.Wait()

	lctx, cancel := context.WithTimeout(work, 2*time.Second)
	defer cancel()
	for _, st := range streams {
		if err := leave.Run(lctx, s.c, []string{st}, group, s.name).Err(); err != nil {
			s.log.Debug("redisdovela: could not remove this consumer from its group", "stream", st, "group", group, "consumer", s.name, "error", err)
		}
	}
	return nil
}

// interrupted is how many deliveries past MaxAttempts a message gets when
// they end without an outcome: a process that stopped before handling it, or
// died while doing so.
const interrupted = 3

// run calls h, turning a panic into an ordinary failure: the message is
// retried, and goes to the dead letters like any other.
func (s *Broker) run(ctx context.Context, j job, d messaging.Delivery, h messaging.Handler) (err error) {
	defer func() {
		if v := recover(); v != nil {
			s.log.Error("redisdovela: the handler of a message panicked", "stream", j.stream, "entry", j.entry.ID, "attempt", j.attempt, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			err = fmt.Errorf("redisdovela: the handler panicked: %v", v)
		}
	}()
	return h(ctx, d)
}

// ackBatch is how many entries one command acknowledges at most.
const ackBatch = 256

// ackLoop acknowledges the entries the workers finished, together those that
// are waiting: none waits for others to arrive. One command per entry, with
// its own round trip, was most of the time of a fast handler. The entries not
// acknowledged when the process dies, up to two batches, are delivered again,
// like any other whose outcome the server did not learn.
func (s *Broker) ackLoop(ctx context.Context, group string, done <-chan job) {
	for j := range done {
		byStream := map[string][]string{j.stream: {j.entry.ID}}
		n := 1
	gather:
		for ; n < ackBatch; n++ {
			select {
			case j, ok := <-done:
				if !ok {
					break gather
				}
				byStream[j.stream] = append(byStream[j.stream], j.entry.ID)
			default:
				break gather
			}
		}
		for stream, ids := range byStream {
			if err := s.c.XAck(ctx, stream, group, ids...).Err(); err != nil {
				s.log.Warn("redisdovela: acknowledging failed; the messages will be delivered again", "stream", stream, "group", group, "entries", ids, "error", err)
			}
			for _, id := range ids {
				s.busy.Delete(busyKey(group, stream, id))
			}
		}
	}
}

// process runs h on one entry, and reports whether the entry is to be
// acknowledged; otherwise it stays pending, or is settled already.
func (s *Broker) process(ctx context.Context, group string, j job, h messaging.Handler) bool {
	if g, _ := j.entry.Values[forGroup].(string); g != "" && g != group {
		return true // requeued for another group: not this group's to deliver
	}
	if j.attempt > s.s.MaxAttempts+interrupted {
		s.deadLetter(ctx, group, j, fmt.Errorf("redisdovela: not handled again after %d deliveries: the last ones ended without an outcome, because the process died (for this message or another handled along with it) or the dead letter could not be written; the logs tell which", j.attempt-1))
		return false
	}
	d, err := delivery(j.topic, j.entry, j.attempt)
	if err == nil {
		err = s.run(ctx, j, d, h)
		if err == nil {
			return true
		}
	} else {
		err = messaging.Permanent(err)
	}
	if !messaging.IsPermanent(err) && j.attempt < s.s.MaxAttempts {
		// Left pending: claimed again after RetryDelay.
		return false
	}
	s.deadLetter(ctx, group, j, err)
	return false
}

// bury moves a pending entry to the dead letters, if the consumer still
// holds it: once its time ran out, another replica may have acknowledged it
// or be handling it, and then its outcome is the one that counts. It
// acknowledges the entry only after the dead letter was added. KEYS: topic
// stream, dead-letter stream; ARGV: group, consumer, entry, DeadMaxLen, then
// the fields of the dead letter. It returns how many dead letters there were
// before, or -1 if it did nothing.
var bury = redis.NewScript(`
local p = redis.call('XPENDING', KEYS[1], ARGV[1], ARGV[3], ARGV[3], 1)
if #p == 0 or p[1][2] ~= ARGV[2] then return -1 end
local before = redis.call('XLEN', KEYS[2])
redis.call('XADD', KEYS[2], 'MAXLEN', ARGV[4], '*', unpack(ARGV, 5))
redis.call('XACK', KEYS[1], ARGV[1], ARGV[3])
return before
`)

// deadFields are the fields deadLetter adds to the ones of the message.
var deadFields = map[string]bool{"group": true, "entry": true, "attempts": true, "error": true}

// messageFields are the fields of a message, as Publish writes them.
var messageFields = map[string]bool{"id": true, "topic": true, "key": true, "payload": true, "headers": true, "time": true}

const maxFields = 1000

// deadLetter moves an entry to the dead letters of its topic, keeping them
// within DeadMaxLen: when they are full, the oldest is dropped, and that is
// logged and reported.
func (s *Broker) deadLetter(ctx context.Context, group string, j job, cause error) {
	args := []any{group, s.name, j.entry.ID, s.s.DeadMaxLen,
		"group", group, "entry", j.entry.ID, "attempts", strconv.Itoa(j.attempt), "error", truncate(cause.Error(), 1000)}
	// A script takes some 8,000 values at once: of an entry that another
	// producer gave more fields than maxFields, only those of a message stay.
	// With them it would never leave.
	large := len(j.entry.Values) > maxFields
	for k, v := range j.entry.Values {
		// Another producer may use these names for its own fields, which
		// nothing reads: a second "group" would misdirect a requeue.
		if !deadFields[k] && (!large || messageFields[k]) {
			args = append(args, k, v)
		}
	}
	before, err := bury.Run(ctx, s.c, []string{j.stream, s.dead(j.topic)}, args...).Int64()
	if err != nil {
		s.log.Error("redisdovela: moving a message to the dead letters failed; it will be delivered again", "stream", j.stream, "entry", j.entry.ID, "error", err)
		return
	}
	if before < 0 {
		s.log.Warn("redisdovela: a delivery failed after another consumer had taken the message over; the other delivery decides (the handler takes longer than STREAMS_RETRY_DELAY)", "stream", j.stream, "entry", j.entry.ID, "group", group, "error", cause)
		return
	}
	s.log.Error("redisdovela: message moved to the dead letters", "stream", j.stream, "dead_letters", s.dead(j.topic), "entry", j.entry.ID,
		"group", group, "attempts", j.attempt, "error", cause)
	s.deadLettered(j.topic, group, j.attempt)
	if dropped := before + 1 - s.s.DeadMaxLen; dropped > 0 {
		s.log.Error("redisdovela: the dead letters are full: the oldest was dropped without being processed (STREAMS_DEAD_MAX_LEN)",
			"dead_letters", s.dead(j.topic), "dropped", dropped, "limit", s.s.DeadMaxLen)
		s.removed(j.topic, messaging.RemovedDropped, dropped)
	}
}

// reclaimLoop claims the entries other deliveries left pending for longer
// than RetryDelay: failed ones, and the ones of consumers that stopped.
func (s *Broker) reclaimLoop(ctx context.Context, group string, streams []string, topicOf map[string]string, jobs chan<- job) {
	tick := time.NewTicker(max(s.s.RetryDelay/2, 10*time.Millisecond))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.reclaimAll(ctx, group, streams, topicOf, jobs)
		}
	}
}

// reclaimAll claims until nothing is left: after an outage thousands may be
// waiting, and they must not trickle out one batch per tick. Each round
// takes one batch of every stream, so a topic with many failures does not
// hold back the retries of the others; a stream with nothing left is looked
// at again as often as if it were alone.
func (s *Broker) reclaimAll(ctx context.Context, group string, streams []string, topicOf map[string]string, jobs chan<- job) {
	next := map[string]string{}
	again := map[string]time.Time{}
	for more := true; more && ctx.Err() == nil; {
		more = false
		for _, st := range streams {
			if next[st] == "" && time.Now().Before(again[st]) {
				continue
			}
			var err error
			next[st], err = s.reclaim(ctx, group, st, topicOf[st], next[st], jobs)
			if err != nil && ctx.Err() == nil && !noGroup(err) { // Subscribe creates a lost group again
				s.log.Warn("redisdovela: claiming pending messages failed", "stream", st, "error", err)
			}
			if next[st] != "" {
				more = true
			} else {
				again[st] = time.Now().Add(s.s.RetryDelay / 2)
			}
		}
	}
}

// claim takes over pending entries still idle, each with the number of this
// delivery and its fields. One without fields is gone from the stream,
// trimmed before it was processed: the step is atomic, so it cannot be one
// that another replica took or settled meanwhile. KEYS: topic stream; ARGV:
// group, consumer, minimum idle time, then the entries.
var claim = redis.NewScript(`
local out = {}
for a = 4, #ARGV do
  local p = redis.call('XPENDING', KEYS[1], ARGV[1], 'IDLE', ARGV[3], ARGV[a], ARGV[a], 1)
  if #p > 0 then
    local e = redis.call('XCLAIM', KEYS[1], ARGV[1], ARGV[2], ARGV[3], ARGV[a])[1]
    if e and e[2] then
      out[#out + 1] = {ARGV[a], p[1][4] + 1, e[2]}
    else
      redis.call('XACK', KEYS[1], ARGV[1], ARGV[a])
      out[#out + 1] = {ARGV[a]}
    end
  end
end
return out
`)

// reclaim claims a batch of the entries of stream idle for longer than
// RetryDelay, from the entry start on ("" for the first), and returns where
// the next batch starts, or "" when there is none. It skips the ones this
// process is still handling.
func (s *Broker) reclaim(ctx context.Context, group, stream, topic, start string, jobs chan<- job) (next string, err error) {
	if start == "" {
		start = "-"
	}
	pending, err := s.c.XPendingExt(ctx, &redis.XPendingExtArgs{Stream: stream, Group: group, Idle: s.s.RetryDelay, Start: start, End: "+", Count: int64(s.s.Batch)}).Result()
	if err != nil || len(pending) == 0 {
		return "", err
	}
	if len(pending) == s.s.Batch {
		next = nextEntry(pending[len(pending)-1].ID)
	}
	args := []any{group, s.name, s.s.RetryDelay.Milliseconds()}
	for _, p := range pending {
		if _, busy := s.busy.Load(busyKey(group, stream, p.ID)); !busy {
			args = append(args, p.ID)
		}
	}
	if len(args) == 3 {
		return next, nil
	}
	claimed, err := claim.Run(ctx, s.c, []string{stream}, args...).Slice()
	if err != nil {
		return "", err
	}
	var js []job
	var lost []string
	for _, c := range claimed {
		e, _ := c.([]any)
		if len(e) == 0 {
			continue
		}
		id, _ := e[0].(string)
		if len(e) < 3 {
			lost = append(lost, id)
			continue
		}
		attempt, _ := e[1].(int64)
		kvs, _ := e[2].([]any)
		values := make(map[string]any, len(kvs)/2)
		for i := 0; i+1 < len(kvs); i += 2 {
			if k, ok := kvs[i].(string); ok {
				values[k] = kvs[i+1]
			}
		}
		js = append(js, job{stream: stream, topic: topic, entry: redis.XMessage{ID: id, Values: values}, attempt: int(attempt)})
	}
	if len(lost) > 0 {
		s.log.Error("redisdovela: messages waiting for another attempt were trimmed from the stream and are lost (STREAMS_MAX_LEN)", "stream", stream, "group", group, "lost", len(lost), "entries", lost)
	}
	if !s.dispatch(ctx, group, jobs, js) {
		return "", nil
	}
	return next, nil
}

// nextEntry is the first entry ID after id, or "" if there is none.
func nextEntry(id string) string {
	ms, seq, _ := strings.Cut(id, "-")
	n, err := strconv.ParseUint(seq, 10, 64)
	if err != nil || n == math.MaxUint64 {
		return ""
	}
	return ms + "-" + strconv.FormatUint(n+1, 10)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
