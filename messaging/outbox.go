package messaging

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela"
)

// Store keeps the outbox. contrib/sqldovela/outbox implements it.
//
// Store never gains methods: a store may also implement the optional
// interfaces Failer, BacklogReader and InboxPurger, which the relay, the
// consumer and contrib/oteldovela use when they are there.
type Store interface {
	// Add stores messages in the unit of work of ctx, if any.
	Add(ctx context.Context, msgs ...Message) error
	// Claim leases up to limit messages that are due, oldest first, to
	// owner (a token unique to this claim) for lease, and counts an attempt
	// on each. A message whose lease expired can be claimed again.
	Claim(ctx context.Context, owner string, limit int, lease time.Duration) ([]Pending, error)
	// Sent records that the messages were published, if owner still holds
	// them.
	Sent(ctx context.Context, owner string, ids []string) error
	// Retry releases a message so it is claimed again at at, recording why
	// it failed, if owner still holds it.
	Retry(ctx context.Context, owner, id string, at time.Time, reason string) error
	// Purge deletes the messages sent before before and returns how many.
	// It may forget old inbox records too, as contrib/sqldovela/outbox
	// does.
	Purge(ctx context.Context, before time.Time) (int64, error)
}

// Failer is a Store that can set a message aside. The relay sets aside a
// message the broker refuses permanently, or refuses again after
// RelaySettings.MaxAttempts claims, so it stops being retried; an operator
// looks into it and sends it again with the store's own tools. Without a
// Failer such a message is retried forever, with backoff, and logged as an
// error each time.
type Failer interface {
	// Fail sets the message aside, if owner still holds it, recording why:
	// it is not claimed again until it is sent again.
	Fail(ctx context.Context, owner, id, reason string) error
}

// Backlog describes the messages of an outbox not yet published.
type Backlog struct {
	// Pending counts the messages waiting to be published, due or not.
	Pending int64
	// Oldest is the earliest Message.Time among the pending messages (when
	// the message was created, unless the application set it); zero when
	// none is pending.
	Oldest time.Time
	// Failed counts the messages set aside (see Failer).
	Failed int64
}

// BacklogReader is a Store that reports its backlog, for metrics (see
// contrib/oteldovela).
type BacklogReader interface {
	Backlog(ctx context.Context) (Backlog, error)
}

// Pending is a stored message waiting to be published.
type Pending struct {
	Message
	// Attempts counts the claims of the message, this one included.
	Attempts int
}

// Outbox publishes messages by storing them in the unit of work of the
// context: they reach the broker (through the Relay) only if it commits. It
// is a Publisher, so a use case depends on a port the Outbox implements:
//
//	type Events interface {
//		Publish(ctx context.Context, msgs ...messaging.Message) error
//	}
//
//	func (s *Sales) Sell(ctx context.Context, id int64) error {
//		return s.tx.WithinTx(ctx, func(ctx context.Context) error {
//			... // change the data
//			m, err := messaging.NewMessage("books.sold", BookSold{ID: id})
//			if err != nil {
//				return err
//			}
//			return s.events.Publish(ctx, m)
//		})
//	}
//
// Publish within the transaction that changes the data: the guarantee comes
// from it. Outside one, Publish still stores the message, on its own, so it
// may exist for a change that then fails, or be missing for one that
// committed.
type Outbox struct {
	store  Store
	signer *Signer
}

// NewOutbox returns an outbox backed by s.
func NewOutbox(s Store) *Outbox { return &Outbox{store: s} }

// NewSignedOutbox returns an outbox backed by s that signs every message
// with sg before storing it, so a message changed or added in the outbox
// table, or on the broker, fails verification at the consumers (see
// WithSigning). A nil sg signs nothing, as NewOutbox.
func NewSignedOutbox(s Store, sg *Signer) *Outbox { return &Outbox{store: s, signer: sg} }

// Publish stores the messages. It sets the ID and Time of the ones that lack
// them, and adds the request ID of ctx as the X-Request-Id header, so the
// consumers' logs lead back to the request that caused the message.
func (o *Outbox) Publish(ctx context.Context, msgs ...Message) error {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]Message, len(msgs))
	for i, m := range msgs {
		if m.Topic == "" {
			return errors.New("messaging: a message needs a topic")
		}
		if m.ID == "" {
			m.ID = NewID()
		}
		if m.Time.IsZero() {
			m.Time = time.Now().UTC()
		}
		if id := dovela.RequestID(ctx); id != "" && m.Headers["X-Request-Id"] == "" {
			h := make(map[string]string, len(m.Headers)+1)
			for k, v := range m.Headers {
				h[k] = v
			}
			h["X-Request-Id"] = id
			m.Headers = h
		}
		if o.signer != nil {
			var err error
			if m, err = o.signer.Sign(m); err != nil {
				return err
			}
		}
		out[i] = m
	}
	return o.store.Add(ctx, out...)
}

// RelaySettings configure the relay. They are read from the environment
// (see package dovela/env) with the rest of the configuration.
type RelaySettings struct {
	// Interval is the pause between polls when the outbox is empty.
	Interval time.Duration `env:"OUTBOX_INTERVAL" default:"1s" min:"10ms"`
	// Batch is the number of messages published at a time.
	Batch int `env:"OUTBOX_BATCH" default:"100" min:"1" max:"1000"`
	// Lease is how long a relay holds the messages it claimed; past it,
	// another replica may publish them (again). It also bounds a publish
	// in progress when the relay shuts down.
	Lease time.Duration `env:"OUTBOX_LEASE" default:"30s" min:"1s"`
	// MaxBackoff bounds the wait before publishing a failed message again
	// (exponential from one second).
	MaxBackoff time.Duration `env:"OUTBOX_MAX_BACKOFF" default:"5m" min:"1s"`
	// MaxAttempts is the number of claims after which a message the broker
	// refuses on its own (not with the rest of the batch, as when it is
	// down) is set aside, if the store is a Failer. An outage never sets
	// messages aside, but its claims count: a message refused on its own
	// right after a long outage may be set aside at the first refusal.
	MaxAttempts int `env:"OUTBOX_MAX_ATTEMPTS" default:"20" min:"1"`
	// Retention is how long sent messages are kept; 0 keeps them.
	Retention time.Duration `env:"OUTBOX_RETENTION" default:"168h" min:"0s"`
}

func (s RelaySettings) withDefaults() RelaySettings {
	if s.Interval <= 0 {
		s.Interval = time.Second
	}
	if s.Batch <= 0 {
		s.Batch = 100
	}
	if s.Lease <= 0 {
		s.Lease = 30 * time.Second
	}
	if s.MaxBackoff <= 0 {
		s.MaxBackoff = 5 * time.Minute
	}
	if s.MaxAttempts <= 0 {
		s.MaxAttempts = 20
	}
	return s
}

// RelayOption configures a Relay.
type RelayOption func(*Relay)

// WithRelayLogger sets the logger (slog.Default otherwise).
func WithRelayLogger(l *slog.Logger) RelayOption {
	return func(r *Relay) {
		if l != nil {
			r.log = l
		}
	}
}

// WithRelayHooks adds hooks the relay calls as it publishes, for metrics
// (see contrib/oteldovela). It may be given more than once.
func WithRelayHooks(h RelayHooks) RelayOption {
	return func(r *Relay) { r.hooks = append(r.hooks, h) }
}

// Relay takes the messages of an outbox to a broker. Run one in every
// replica: leases keep them from publishing a message twice while they are
// healthy. It is a dovela.Transport (dovela.WithTransport), so it starts and
// stops with the server.
//
// A batch is published with one call. When the broker is down, every
// message waits for another attempt, and the relay waits longer after each
// failed batch. When the broker refuses only some messages (a
// *PublishError), the others are marked sent at once, and the refused ones
// are retried with backoff or, if the store is a Failer, set aside once
// refused permanently or after MaxAttempts.
type Relay struct {
	store Store
	pub   Publisher
	s     RelaySettings
	log   *slog.Logger
	hooks []RelayHooks

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
	closed bool
	purged time.Time

	wake chan struct{}
}

// NewRelay returns a relay from store to pub.
func NewRelay(store Store, pub Publisher, s RelaySettings, opts ...RelayOption) *Relay {
	r := &Relay{store: store, pub: pub, s: s.withDefaults(), log: slog.Default(), wake: make(chan struct{}, 1)}
	for _, o := range opts {
		o(r)
	}
	if f, ok := pub.(*feeds); ok {
		f.onStore(r.Wake)
	}
	return r
}

// Wake has the relay look at the outbox now instead of at the end of its
// Interval, and a few times more, at growing intervals: call it after storing
// a message, before the commit or after it, when it should leave soon. Feeds
// do.
func (r *Relay) Wake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// wakeWait is the first pause of a relay that was woken.
const wakeWait = 10 * time.Millisecond

// Name implements dovela.Transport.
func (r *Relay) Name() string { return "outbox" }

// Serve publishes until Shutdown.
func (r *Relay) Serve(ctx context.Context, _ *dovela.Server) error {
	r.mu.Lock()
	if r.closed || r.done != nil {
		closed := r.closed
		r.mu.Unlock()
		if closed {
			return nil
		}
		return errors.New("messaging: the relay is already running")
	}
	ctx, r.cancel = context.WithCancel(ctx)
	r.done = make(chan struct{})
	r.mu.Unlock()
	defer close(r.done)

	fails := 0
	soon := time.Duration(0) // the next pause, when it was woken
	for {
		n, err := r.Flush(ctx)
		if ctx.Err() != nil {
			return nil
		}
		wait := r.s.Interval
		_, onlyRefused := err.(*PublishError)
		switch {
		case err != nil && !onlyRefused:
			// The broker or the database is down: wait longer after each
			// failure in a row, instead of walking through the backlog
			// and raising the attempts of every message.
			fails++
			for range fails { // not a shift, which overflows with a long interval
				if wait >= r.s.MaxBackoff {
					break
				}
				wait *= 2
			}
			wait = min(wait, r.s.MaxBackoff)
			r.log.WarnContext(ctx, "messaging: relaying the outbox failed; retrying", "error", err, "messages", n, "retry_in", wait)
		case n == r.s.Batch:
			// A full batch: more are probably waiting. Messages the broker
			// refused were logged by Flush and wait for their own backoff.
			fails = 0
			continue
		default:
			fails = 0
			if soon > 0 && soon < wait {
				wait, soon = soon, 2*soon
			} else {
				soon = 0
			}
		}
		wake := r.wake
		if fails > 0 {
			wake = nil // what is down does not come back sooner for it
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		case <-wake:
			t.Stop()
			// The transaction of who called has probably not ended, and others
			// may be on their way.
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(wakeWait):
			}
			soon = wakeWait
		}
	}
}

// Shutdown stops the relay; a batch in progress finishes first, within
// RelaySettings.Lease. If ctx ends sooner, Shutdown returns its error and
// the batch goes on in the background.
func (r *Relay) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	cancel, done := r.cancel, r.done
	r.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// recordTimeout bounds recording the outcome of a batch.
const recordTimeout = 10 * time.Second

// Flush publishes one batch of due messages and returns how many it claimed.
// When the broker fails as a whole, the messages wait for another attempt
// (with backoff) and the error is returned. When it refuses only some (a
// *PublishError, returned too), the others are marked sent. Serve calls it
// in a loop; tests and tools can call it directly.
func (r *Relay) Flush(ctx context.Context) (int, error) {
	r.purge(ctx)
	owner := NewID()
	batch, err := r.store.Claim(ctx, owner, r.s.Batch, r.s.Lease)
	if err != nil || len(batch) == 0 {
		return 0, err
	}
	msgs := make([]Message, len(batch))
	for i, p := range batch {
		msgs[i] = p.Message
	}
	// The batch is published within its lease, so no other replica takes it.
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.s.Lease)
	defer cancel()
	perr := r.pub.Publish(pctx, msgs...)
	// What happened is recorded even when publishing used up the whole lease:
	// otherwise a broker that hangs would leave the messages without a reason
	// or a backoff, and those it took would be published again.
	bctx, done := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer done()
	var refused *PublishError
	if perr != nil && !errors.As(perr, &refused) {
		if IsPermanent(perr) {
			// Refused as a whole, permanently: each message on its own.
			refused = &PublishError{Failed: make(map[int]error, len(batch))}
			for i := range batch {
				refused.Failed[i] = perr
			}
		} else {
			errs := []error{fmt.Errorf("messaging: publish: %w", perr)}
			for _, p := range batch {
				if err := r.store.Retry(bctx, owner, p.ID, time.Now().Add(r.backoff(p.Attempts)), reason(perr)); err != nil {
					errs = append(errs, err)
				}
			}
			r.report(batch, OutcomeRetry)
			return len(batch), errors.Join(errs...)
		}
	}
	var errs []error
	ids := make([]string, 0, len(batch))
	var sent []Pending
	for i, p := range batch {
		ferr := refused.err(i)
		if ferr == nil {
			ids = append(ids, p.ID)
			sent = append(sent, p)
			continue
		}
		if err := r.refuse(bctx, owner, p, ferr); err != nil {
			errs = append(errs, err)
		}
	}
	if len(ids) > 0 {
		if err := r.store.Sent(bctx, owner, ids); err != nil {
			// Published but not marked: they will be published again when
			// the lease ends, which consumers absorb.
			errs = append(errs, fmt.Errorf("messaging: mark sent: %w", err))
		}
		r.report(sent, OutcomePublished)
	}
	if refused != nil {
		if len(errs) == 0 {
			return len(batch), refused
		}
		errs = append([]error{refused}, errs...)
	}
	return len(batch), errors.Join(errs...)
}

// err is the error of message i, or nil if it was published.
func (e *PublishError) err(i int) error {
	if e == nil {
		return nil
	}
	return e.Failed[i]
}

// refuse handles a message the broker refused on its own: retried with
// backoff, or set aside when the refusal is permanent or MaxAttempts is
// reached and the store is a Failer.
func (r *Relay) refuse(ctx context.Context, owner string, p Pending, ferr error) error {
	log := r.log.With("topic", p.Topic, "message_id", p.ID, "attempts", p.Attempts, "error", ferr)
	var outage outageError
	if IsPermanent(ferr) || p.Attempts >= r.s.MaxAttempts && !errors.As(ferr, &outage) {
		if f, ok := r.store.(Failer); ok {
			if err := f.Fail(ctx, owner, p.ID, reason(ferr)); err != nil {
				return fmt.Errorf("messaging: set aside %s: %w", p.ID, err)
			}
			log.ErrorContext(ctx, "messaging: the broker refused a message; it was set aside and needs to be sent again by hand")
			r.report([]Pending{p}, OutcomeSetAside)
			return nil
		}
		log.ErrorContext(ctx, "messaging: the broker refused a message and the store cannot set it aside; it will be retried")
	} else {
		log.WarnContext(ctx, "messaging: the broker refused a message; it will be retried")
	}
	if err := r.store.Retry(ctx, owner, p.ID, time.Now().Add(r.backoff(p.Attempts)), reason(ferr)); err != nil {
		return err
	}
	r.report([]Pending{p}, OutcomeRetry)
	return nil
}

// report calls the hooks with the messages of each topic.
func (r *Relay) report(ps []Pending, outcome string) {
	if len(r.hooks) == 0 {
		return
	}
	n := map[string]int{}
	for _, p := range ps {
		n[p.Topic]++
	}
	for _, h := range r.hooks {
		if h.Relayed == nil {
			continue
		}
		for topic, c := range n {
			h.Relayed(topic, outcome, c)
		}
	}
}

// backoff is the wait before the next attempt: 1s, 2s, 4s... up to
// MaxBackoff, with jitter.
func (r *Relay) backoff(attempts int) time.Duration {
	d := r.s.MaxBackoff
	if attempts < 30 {
		d = min(time.Second<<max(attempts-1, 0), r.s.MaxBackoff)
	}
	return d/2 + rand.N(d/2+1)
}

func (r *Relay) purge(ctx context.Context) {
	r.mu.Lock()
	due := r.s.Retention > 0 && time.Since(r.purged) >= time.Hour
	if due {
		r.purged = time.Now()
	}
	r.mu.Unlock()
	if !due {
		return
	}
	n, err := r.store.Purge(ctx, time.Now().Add(-r.s.Retention))
	switch {
	case err != nil:
		r.log.WarnContext(ctx, "messaging: purging sent messages failed", "error", err)
	case n > 0:
		r.log.InfoContext(ctx, "messaging: purged sent messages", "messages", n)
	}
}

// reason is the error recorded with a failed message, bounded and in text
// every database stores: PostgreSQL refuses invalid UTF-8 and the NUL byte,
// which a broker's error can repeat.
func reason(err error) string {
	s := strings.ReplaceAll(strings.ToValidUTF8(err.Error(), "\uFFFD"), "\x00", "")
	if len(s) <= 500 {
		return s
	}
	s = s[:500]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
