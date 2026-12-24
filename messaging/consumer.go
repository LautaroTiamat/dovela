package messaging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
)

// Route runs an operation, or a function, with the messages of a topic.
type Route struct {
	// Topic is the topic whose messages the route takes ("books.sold").
	Topic string
	// Handle, instead of Operation, is a function of the application that
	// handles the message: for background jobs and whatever else is not an
	// operation of the API. HandleJSON makes one that receives the payload
	// decoded. It has no request around it: no credentials, rate limits nor
	// timeout other than the broker's.
	//
	// With an error the message waits for another attempt. It goes to the
	// dead letters at once if the error is Permanent, or a fault.Error that
	// says the message is to blame (invalid, not found, conflict...), as
	// when an operation answers one, unless it has a RetryAfter.
	Handle func(ctx context.Context, m Message) error
	// Operation is the ID of the operation ("invoices.create"). The message
	// payload is its body; its parameters (path, query and header) take the
	// values of the message headers of the same name. Other message headers
	// reach the operation only when they trace or localize the call
	// (X-Request-Id, traceparent, tracestate, Accept-Language).
	Operation string
	// Header holds request headers added to every call, such as the API key
	// header of a secured operation. Messages carry no credentials of their
	// own: a message header never adds Authorization, Proxy-Authorization,
	// the API key header or a cookie, even when the operation declares that
	// header as a parameter. Header and Credentials are the only way to set
	// them.
	Header http.Header
	// Credentials, when set, returns request headers added to every call
	// after Header (replacing those of the same name). It is called for
	// each message, so credentials that rotate (an API key read from a
	// file, a token with an expiry) apply without a restart; cache them
	// in it if reading them is slow. An error leaves the message for
	// another attempt, or moves it to the dead letters if Permanent.
	Credentials func(ctx context.Context) (http.Header, error)
}

// HandleJSON returns a Route.Handle that decodes the payload of the message
// and calls fn, usually the method of a use case. A payload that is not the
// JSON of a T goes to the dead letters. Fields that T lacks are ignored, so
// the producer may add them before its consumers know them.
func HandleJSON[T any](fn func(ctx context.Context, v T) error) func(ctx context.Context, m Message) error {
	return func(ctx context.Context, m Message) error {
		var v T
		if err := json.Unmarshal(m.Payload, &v); err != nil {
			return Permanent(fmt.Errorf("messaging: the payload of %s: %w", m.Topic, err))
		}
		return fn(ctx, v)
	}
}

// Inbox remembers the messages a consumer processed, so a message delivered
// twice runs once. contrib/sqldovela/outbox implements it.
type Inbox interface {
	// Once runs fn unless consumer already processed the message id, and
	// records it when fn succeeds. Implementations on the application's
	// database run fn in the same transaction as the record, so the
	// operation's changes and the record commit together.
	//
	// The consumer passes group+":"+operation as consumer, so renaming a
	// route's operation, or the group, processes again the messages
	// delivered after the rename that the old name had processed. A route
	// with Handle has its topic instead of an operation.
	Once(ctx context.Context, consumer, id string, fn func(ctx context.Context) error) error
}

// InboxPurger is an Inbox that forgets old records (see WithInboxRetention).
// A message delivered again after its record was purged (a dead letter
// requeued later, a replay) runs again; signed messages older than the
// signature's maximum age are rejected instead.
type InboxPurger interface {
	// PurgeInbox deletes the records of the messages processed before
	// before and returns how many.
	PurgeInbox(ctx context.Context, before time.Time) (int64, error)
}

// ConsumerOption configures a Consumer.
type ConsumerOption func(*Consumer)

// WithInbox deduplicates deliveries with in.
func WithInbox(in Inbox) ConsumerOption { return func(c *Consumer) { c.inbox = in } }

// WithInboxRetention makes the consumer forget the inbox records older than
// d, checking every hour while it runs, so a service that only consumes
// keeps its inbox bounded. The inbox must be an InboxPurger. Keep d well
// above the time a message may take to be delivered again (the dead letters'
// retention, if they are requeued), and not below the age at which
// signatures expire (WithSignatureMaxAge), which is logged as a warning: in
// between, a replayed message would run again. d <= 0 keeps the records, the
// default; contrib/sqldovela/outbox also purges them with the relay's
// retention (OUTBOX_RETENTION), to which the same applies.
func WithInboxRetention(d time.Duration) ConsumerOption {
	return func(c *Consumer) { c.inboxRetention = d }
}

// WithConsumerHooks adds hooks the consumer calls as it handles messages,
// for metrics (see contrib/oteldovela). It may be given more than once.
func WithConsumerHooks(h ConsumerHooks) ConsumerOption {
	return func(c *Consumer) { c.hooks = append(c.hooks, h) }
}

// WithConsumerLogger sets the logger (slog.Default otherwise).
func WithConsumerLogger(l *slog.Logger) ConsumerOption {
	return func(c *Consumer) {
		if l != nil {
			c.log = l
		}
	}
}

// WithSigningKeys verifies the signature of every message with keys (see
// Signer) before running its operation. A message that is unsigned, signed
// with an unknown key, altered, or signed more than DefaultSignatureMaxAge
// ago is never handled: it is logged without its payload and goes to the
// dead letters at once (a Permanent failure). No keys leaves verification
// off; invalid keys make NewConsumer fail.
func WithSigningKeys(keys ...SigningKey) ConsumerOption {
	return func(c *Consumer) {
		c.signer = nil
		if len(keys) == 0 {
			return
		}
		sg, err := NewSigner(keys...)
		if err != nil {
			c.optErr = err
			return
		}
		c.signer = sg
	}
}

// WithSignatureMaxAge changes how old a signature the consumer accepts
// (DefaultSignatureMaxAge by default); d <= 0 accepts any age, leaving
// replays to the inbox.
func WithSignatureMaxAge(d time.Duration) ConsumerOption {
	return func(c *Consumer) { c.maxAge = d }
}

// WithUnsignedMessages makes a consumer that verifies signatures accept
// unsigned messages too, while signing is rolled out (see SigningSettings).
// Messages with an invalid signature are still rejected.
func WithUnsignedMessages() ConsumerOption {
	return func(c *Consumer) { c.allowUnsigned = true }
}

// WithSigning configures the verification of signatures from s: its keys
// (none leaves verification off), MaxAge and AllowUnsigned.
func WithSigning(s SigningSettings) ConsumerOption {
	return func(c *Consumer) {
		keys, err := s.SigningKeys()
		if err != nil {
			c.optErr = err
			return
		}
		WithSigningKeys(keys...)(c)
		c.maxAge, c.allowUnsigned = s.maxAge(), s.AllowUnsigned
	}
}

// Consumer receives the messages of its routes and runs their operations
// through dovela.Server.Invoke, with the same validation, limits, traces and
// logs as an HTTP request, or their functions (Route.Handle). It is a
// dovela.Transport (dovela.WithTransport).
//
// The status of the operation decides what happens to the message: success
// acknowledges it; 408, 425, 429, 5xx (a dependency down, the server
// overloaded) leave it for another attempt; any other failure (invalid
// payload, not found, conflict) moves it to the dead letters at once.
type Consumer struct {
	sub    Subscriber
	group  string
	routes map[string]Route
	inbox  Inbox
	log    *slog.Logger
	hooks  []ConsumerHooks

	inboxRetention time.Duration
	// purgeAfter is the wait before the first purge of the inbox.
	purgeAfter time.Duration

	signer        *Signer
	maxAge        time.Duration
	allowUnsigned bool
	optErr        error

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
	closed bool
}

// NewConsumer returns a consumer of the group: each message reaches one
// replica of the group. Name groups after the application ("billing").
func NewConsumer(sub Subscriber, group string, routes []Route, opts ...ConsumerOption) (*Consumer, error) {
	c := &Consumer{sub: sub, group: group, routes: map[string]Route{}, log: slog.Default(), maxAge: DefaultSignatureMaxAge, purgeAfter: rand.N(time.Minute)}
	if group == "" {
		return nil, errors.New("messaging: a consumer needs a group")
	}
	for _, r := range routes {
		if r.Topic == "" || (r.Operation == "") == (r.Handle == nil) {
			return nil, errors.New("messaging: a route needs a topic, and an operation or a function (Handle)")
		}
		if r.Handle != nil && (r.Header != nil || r.Credentials != nil) {
			return nil, fmt.Errorf("messaging: the route of %s has headers or credentials, which are for operations, and a function", r.Topic)
		}
		if _, dup := c.routes[r.Topic]; dup {
			return nil, fmt.Errorf("messaging: topic %s has two routes", r.Topic)
		}
		c.routes[r.Topic] = r
	}
	if len(c.routes) == 0 {
		return nil, errors.New("messaging: a consumer needs routes")
	}
	for _, o := range opts {
		o(c)
	}
	if c.optErr != nil {
		return nil, c.optErr
	}
	if c.inboxRetention > 0 {
		if _, ok := c.inbox.(InboxPurger); !ok {
			return nil, errors.New("messaging: WithInboxRetention needs an inbox that is an InboxPurger")
		}
		if c.signer != nil && (c.maxAge <= 0 || c.maxAge > c.inboxRetention) {
			c.log.Warn("messaging: the inbox forgets messages sooner than their signatures expire: one replayed in between runs again; raise the inbox retention or lower the maximum age of signatures (MESSAGING_SIGNATURE_MAX_AGE)",
				"group", group, "inbox_retention", c.inboxRetention.String(), "signature_max_age", c.maxAge.String())
		}
	}
	return c, nil
}

// Name implements dovela.Transport.
func (c *Consumer) Name() string { return "messaging" }

// Serve checks the routes against srv's operations and consumes until
// Shutdown.
func (c *Consumer) Serve(ctx context.Context, srv *dovela.Server) error {
	topics := make([]string, 0, len(c.routes))
	for t, r := range c.routes {
		topics = append(topics, t)
		if r.Handle != nil {
			continue
		}
		op, ok := srv.Operation(r.Operation)
		if !ok {
			return fmt.Errorf("messaging: topic %s routes to the unknown operation %s", t, r.Operation)
		}
		if op.Stream {
			return fmt.Errorf("messaging: topic %s routes to %s, which sends a stream of events", t, r.Operation)
		}
		if len(op.FileTypes) > 0 {
			return fmt.Errorf("messaging: topic %s routes to %s, which answers with a file", t, r.Operation)
		}
		if len(op.UploadTypes) > 0 {
			return fmt.Errorf("messaging: topic %s routes to %s, which takes a file as its body", t, r.Operation)
		}
	}
	c.mu.Lock()
	if c.closed || c.done != nil {
		closed := c.closed
		c.mu.Unlock()
		if closed {
			return nil
		}
		return errors.New("messaging: the consumer is already running")
	}
	ctx, c.cancel = context.WithCancel(ctx)
	c.done = make(chan struct{})
	c.mu.Unlock()
	defer close(c.done)

	c.log.Info("messaging: consuming", "group", c.group, "topics", topics)
	var bg sync.WaitGroup
	if p, ok := c.inbox.(InboxPurger); ok && c.inboxRetention > 0 {
		bg.Go(func() { c.purgeInbox(ctx, p) })
	}
	err := c.sub.Subscribe(ctx, c.group, topics, func(ctx context.Context, d Delivery) error { return c.deliver(ctx, srv, d) })
	stopped := ctx.Err() != nil
	c.cancel()
	bg.Wait()
	if stopped {
		return nil
	}
	return err
}

// Shutdown stops receiving and waits for the deliveries in progress.
func (c *Consumer) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	c.closed = true
	cancel, done := c.cancel, c.done
	c.mu.Unlock()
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

// purgeInbox forgets the old inbox records every hour, the first time
// within a minute of starting (at a random moment, so replicas spread).
func (c *Consumer) purgeInbox(ctx context.Context, p InboxPurger) {
	wait := c.purgeAfter
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = time.Hour
		n, err := p.PurgeInbox(ctx, time.Now().Add(-c.inboxRetention))
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			c.log.WarnContext(ctx, "messaging: purging the inbox failed", "group", c.group, "error", err)
		case n > 0:
			c.log.InfoContext(ctx, "messaging: purged the inbox", "group", c.group, "records", n)
		}
	}
}

// deliver handles d and reports its outcome to the hooks.
func (c *Consumer) deliver(ctx context.Context, srv *dovela.Server, d Delivery) error {
	start := time.Now()
	ran := false
	err := c.attempt(ctx, srv, d, &ran)
	if len(c.hooks) == 0 {
		return err
	}
	outcome := OutcomeAcknowledged
	switch {
	case err != nil && IsPermanent(err):
		outcome = OutcomeRejected
	case err != nil:
		outcome = OutcomeRetry
	case !ran:
		outcome = OutcomeDuplicate
	}
	took := time.Since(start)
	for _, h := range c.hooks {
		if h.Handled != nil {
			h.Handled(d.Topic, outcome, took)
		}
	}
	return err
}

// attempt handles d, turning a panic into an ordinary failure, so the
// message is retried and goes to the dead letters like any other. The server
// recovers the panics of operations; this one covers what it lets through
// (http.ErrAbortHandler) and the code around it: credentials and inbox.
func (c *Consumer) attempt(ctx context.Context, srv *dovela.Server, d Delivery, ran *bool) (err error) {
	defer func() {
		if v := recover(); v != nil {
			c.log.ErrorContext(ctx, "messaging: handling a message panicked", "topic", d.Topic, "message_id", d.ID, "attempt", d.Attempt, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			err = fmt.Errorf("messaging: handling the message panicked: %v", v)
		}
	}()
	return c.handle(ctx, srv, d, ran)
}

// retryable statuses leave the message for another attempt. A 501 is not
// one: the deployment does not offer the operation, so another attempt
// would end the same, and the message goes to the dead letters, to be
// requeued once it does.
func retryable(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests,
		499: // the broker canceled the delivery, as a shutdown does
		return true
	case http.StatusNotImplemented:
		return false
	}
	return status >= 500
}

// passedHeaders are the message headers every call receives.
var passedHeaders = map[string]bool{"X-Request-Id": true, "Traceparent": true, "Tracestate": true, "Accept-Language": true}

// credentialHeaders are the request headers that carry a caller's
// credential, besides the API key header (apiKeyHeader). A message never
// brings them, even to an operation that declares one as a parameter: only
// Route.Header and Route.Credentials set them.
var credentialHeaders = map[string]bool{"Authorization": true, "Proxy-Authorization": true, "Cookie": true}

// apiKeyHeader is the API key header of srv, canonical.
func apiKeyHeader(srv *dovela.Server) string {
	h := srv.App().APIKeyHeader
	if h == "" {
		h = "X-API-Key"
	}
	return http.CanonicalHeaderKey(h)
}

// declared reports whether k is a header parameter of op.
func declared(op dovela.Operation, k string) bool {
	for _, p := range op.Params {
		if p.In == "header" && http.CanonicalHeaderKey(p.Name) == k {
			return true
		}
	}
	return false
}

// call handles d with the function of its route.
func (c *Consumer) call(ctx context.Context, srv *dovela.Server, d Delivery, r Route, ran *bool) error {
	ctx = srv.Context(ctx) // the circuit breakers of the requests
	run := func(ctx context.Context) error {
		*ran = true
		ends := make([]func(string), 0, len(c.hooks))
		for _, h := range c.hooks {
			if h.Started != nil {
				var end func(outcome string)
				if ctx, end = h.Started(ctx, d); end != nil {
					ends = append(ends, end)
				}
			}
		}
		outcome := OutcomeRetry // also if it panics
		defer func() {
			for _, end := range slices.Backward(ends) {
				end(outcome)
			}
		}()
		err := r.Handle(ctx, d.Message)
		if err == nil {
			outcome = OutcomeAcknowledged
			return nil
		}
		log := c.log.With("topic", d.Topic, "message_id", d.ID, "attempt", d.Attempt, "error", err)
		if !IsPermanent(err) && !blames(err) {
			log.WarnContext(ctx, "messaging: handling a message failed; it will be retried")
			return err
		}
		outcome = OutcomeRejected
		log.ErrorContext(ctx, "messaging: a message was rejected")
		return Permanent(err)
	}
	if c.inbox == nil {
		return run(ctx)
	}
	return c.inbox.Once(ctx, c.group+":"+d.Topic, d.ID, run)
}

// blames reports whether err says that the message is at fault, so that
// another attempt would end the same, as a status of retryable does not.
func blames(err error) bool {
	e, ok := fault.As(err)
	if !ok || e.RetryAfter() > 0 {
		return false
	}
	switch e.Kind() {
	case fault.KindInternal, fault.KindRateLimited, fault.KindUnavailable:
		return false
	}
	return true
}

func (c *Consumer) handle(ctx context.Context, srv *dovela.Server, d Delivery, ran *bool) error {
	if c.signer != nil {
		if err := c.signer.Verify(d.Message, c.maxAge); err != nil && !(c.allowUnsigned && errors.Is(err, ErrUnsigned)) {
			// Forged, altered or replayed: never handled, never retried.
			// The payload is not logged.
			c.log.ErrorContext(ctx, "messaging: rejected a message with a missing or invalid signature",
				"topic", d.Topic, "message_id", d.ID, "attempt", d.Attempt, "error", err)
			return Permanent(err)
		}
	}
	r, ok := c.routes[d.Topic]
	if !ok {
		return Permanent(fmt.Errorf("messaging: no route for topic %s", d.Topic))
	}
	if r.Handle != nil {
		return c.call(ctx, srv, d, r, ran)
	}
	op, _ := srv.Operation(r.Operation)
	call := dovela.Call{Operation: op.ID, Path: map[string]string{}, Query: url.Values{}, Header: http.Header{}, Transport: "messaging"}
	for k, vs := range r.Header {
		call.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
	}
	if r.Credentials != nil {
		h, err := r.Credentials(ctx)
		if err != nil {
			c.log.WarnContext(ctx, "messaging: reading the route's credentials failed", "topic", d.Topic, "message_id", d.ID, "attempt", d.Attempt, "error", err)
			return fmt.Errorf("messaging: credentials of the route of %s: %w", d.Topic, err)
		}
		for k, vs := range h {
			call.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
		}
	}
	keyHeader := apiKeyHeader(srv)
	for k, v := range d.Headers {
		k = http.CanonicalHeaderKey(k)
		if credentialHeaders[k] || k == keyHeader {
			continue // the message's own credential: never used
		}
		if (passedHeaders[k] || declared(op, k)) && call.Header.Get(k) == "" {
			call.Header.Set(k, v)
		}
	}
	for _, p := range op.Params {
		v, ok := d.Headers[p.Name]
		if !ok {
			continue
		}
		switch p.In {
		case "path":
			call.Path[p.Name] = v
		case "query":
			call.Query.Set(p.Name, v)
		}
	}
	if op.Body != nil {
		call.Body = d.Payload
	}

	run := func(ctx context.Context) error {
		*ran = true
		res, err := srv.Invoke(ctx, call)
		if err != nil {
			return Permanent(err)
		}
		if res.OK() {
			return nil
		}
		p := res.Problem()
		err = fmt.Errorf("messaging: %s answered %d %s: %s", op.ID, p.Status, p.Code, p.Detail)
		log := c.log.With("topic", d.Topic, "message_id", d.ID, "operation", op.ID, "attempt", d.Attempt, "status", p.Status, "code", p.Code, "request_id", p.RequestID)
		if retryable(p.Status) {
			log.WarnContext(ctx, "messaging: the operation failed; the message will be retried")
			return err
		}
		log.ErrorContext(ctx, "messaging: the operation rejected the message")
		return Permanent(err)
	}
	if c.inbox == nil {
		return run(ctx)
	}
	return c.inbox.Once(ctx, c.group+":"+op.ID, d.ID, run)
}
