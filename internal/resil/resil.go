// Package resil holds the circuit breakers that the generated decorators of
// outbound ports consult (through package rt) and that package dovela
// configures and attaches to each request.
//
// A breaker counts the outcomes of the calls to one port over a sliding
// window. When enough calls failed it opens: calls fail at once with
// ErrOpen for a while, instead of piling up behind a dependency that is
// down. Then it lets a few probe calls through (half open): if they succeed
// it closes, if one fails it opens again.
package resil

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
)

// ErrOpen is returned for calls to a port whose breaker is open.
var ErrOpen = fault.Unavailable("dependency_unavailable", "A service this operation needs is not available right now. Retry in a few seconds.")

// Config tunes the breakers. Zero fields take the defaults.
type Config struct {
	// FailureRatio of the calls in Window that opens the breaker (0 < r ≤ 1).
	FailureRatio float64
	// MinCalls in Window before the ratio is considered.
	MinCalls int
	// Window is the sliding period whose calls are counted.
	Window time.Duration
	// OpenFor is how long an open breaker rejects calls before probing.
	OpenFor time.Duration
	// HalfOpenCalls is the number of probe calls that must succeed to close
	// the breaker; as many may run at once.
	HalfOpenCalls int
}

// Defaults are the values of zero Config fields.
var Defaults = Config{FailureRatio: 0.5, MinCalls: 20, Window: 10 * time.Second, OpenFor: 15 * time.Second, HalfOpenCalls: 3}

func (c Config) withDefaults() Config {
	if c.FailureRatio <= 0 {
		c.FailureRatio = Defaults.FailureRatio
	}
	if c.MinCalls <= 0 {
		c.MinCalls = Defaults.MinCalls
	}
	if c.Window <= 0 {
		c.Window = Defaults.Window
	}
	if c.OpenFor <= 0 {
		c.OpenFor = Defaults.OpenFor
	}
	if c.HalfOpenCalls <= 0 {
		c.HalfOpenCalls = Defaults.HalfOpenCalls
	}
	return c
}

// PortConfig is what the breaker of a port follows.
type PortConfig struct {
	Config
	// Disabled admits every call, counts nothing and reports nothing.
	Disabled bool
}

// State of a breaker.
type State int

const (
	Closed State = iota
	Open
	HalfOpen
)

func (s State) String() string {
	switch s {
	case Open:
		return "open"
	case HalfOpen:
		return "half_open"
	}
	return "closed"
}

// Change describes a transition, for logs and observers.
type Change struct {
	Port     string
	From, To State
	// Failures and Calls in the window when the breaker opened.
	Failures, Calls int
	// Reason says why a half-open breaker opened again.
	Reason string
}

// Set holds one breaker per port, created on first use.
type Set struct {
	cfg      Config
	disabled bool                  // the ports without values of their own have no breaker
	ports    map[string]PortConfig // of the ports with values of their own
	off      Breaker               // of the ports without one
	onChange func(context.Context, Change)
	now      func() time.Time

	mu       sync.Mutex
	breakers map[string]*Breaker
}

// NewSet returns breakers configured by cfg; onChange, if not nil, is called
// on every transition (outside the breaker's lock).
func NewSet(cfg Config, onChange func(context.Context, Change)) *Set {
	return NewSetWith(PortConfig{Config: cfg}, nil, onChange)
}

// NewSetWith is NewSet with other values for some ports.
func NewSetWith(cfg PortConfig, ports map[string]PortConfig, onChange func(context.Context, Change)) *Set {
	return &Set{cfg: cfg.withDefaults(), disabled: cfg.Disabled, ports: ports, onChange: onChange, now: time.Now, breakers: map[string]*Breaker{}}
}

// Get returns the breaker of port.
func (s *Set) Get(port string) *Breaker {
	cfg, own := s.ports[port]
	if !own {
		cfg = PortConfig{s.cfg, s.disabled}
	}
	if cfg.Disabled {
		return &s.off
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.breakers[port]
	if b == nil {
		b = &Breaker{set: s, port: port, cfg: cfg.withDefaults(), buckets: make([]bucket, buckets)}
		s.breakers[port] = b
	}
	return b
}

// States returns the state of every breaker used so far.
func (s *Set) States() map[string]State {
	s.mu.Lock()
	bs := make([]*Breaker, 0, len(s.breakers))
	for _, b := range s.breakers {
		bs = append(bs, b)
	}
	s.mu.Unlock()
	out := make(map[string]State, len(bs))
	for _, b := range bs {
		b.mu.Lock()
		b.advance(s.now())
		out[b.port] = b.state
		b.mu.Unlock()
	}
	return out
}

type setKey struct{}

// With attaches s to ctx; the decorators find it there.
func With(ctx context.Context, s *Set) context.Context { return context.WithValue(ctx, setKey{}, s) }

// From returns the set attached to ctx, or nil.
func From(ctx context.Context) *Set {
	s, _ := ctx.Value(setKey{}).(*Set)
	return s
}

const buckets = 10

type bucket struct {
	start           time.Time
	calls, failures int
}

// Breaker guards the calls to one port.
type Breaker struct {
	set  *Set // nil: every call is admitted
	port string
	cfg  Config

	mu       sync.Mutex
	state    State
	gen      uint64 // changes on every transition
	openedAt time.Time
	buckets  []bucket
	// half open
	probes, successes int
	probingSince      time.Time // when the last probe was admitted
}

// Ticket is an admitted call; report its outcome with Done.
type Ticket struct {
	b     *Breaker
	gen   uint64
	probe bool
}

// Allow admits a call, or returns ErrOpen (with the time left before the
// breaker probes again as Retry-After).
func (b *Breaker) Allow(ctx context.Context) (Ticket, error) {
	if b.set == nil {
		return Ticket{}, nil
	}
	b.mu.Lock()
	now := b.set.now()
	ch := b.advance(now)
	var t Ticket
	var err error
	switch b.state {
	case Open:
		left := b.cfg.OpenFor - now.Sub(b.openedAt)
		err = ErrOpen.WithRetryAfter(max(left, time.Second))
	case HalfOpen:
		if b.probes >= b.cfg.HalfOpenCalls {
			err = ErrOpen.WithRetryAfter(time.Second)
		} else {
			b.probes++
			b.probingSince = now
			t = Ticket{b: b, gen: b.gen, probe: true}
		}
	default:
		t = Ticket{b: b, gen: b.gen}
	}
	b.mu.Unlock()
	b.notify(ctx, ch)
	return t, err
}

// Done reports the outcome of an admitted call.
func (t Ticket) Done(ctx context.Context, err error) {
	b := t.b
	if b == nil {
		return
	}
	outcome := classify(ctx, err)
	b.mu.Lock()
	now := b.set.now()
	var ch *Change
	if t.gen == b.gen { // results of calls admitted in an earlier state are ignored
		switch b.state {
		case Closed:
			if outcome != neutral {
				bk := b.bucket(now)
				bk.calls++
				if outcome == failure {
					bk.failures++
					calls, failures := b.totals(now)
					if calls >= b.cfg.MinCalls && float64(failures) >= b.cfg.FailureRatio*float64(calls) {
						ch = b.transition(Open, now)
						ch.Calls, ch.Failures = calls, failures
					}
				}
			}
		case HalfOpen:
			if t.probe {
				b.probes--
			}
			switch outcome {
			case failure:
				ch = b.transition(Open, now)
				ch.Reason = "a probe call failed"
			case success:
				b.successes++
				if b.successes >= b.cfg.HalfOpenCalls {
					ch = b.transition(Closed, now)
				}
			}
		}
	}
	b.mu.Unlock()
	b.notify(ctx, ch)
}

// advance moves an open breaker whose time is up to half open, and reopens a
// half-open breaker whose probes have all been out for OpenFor: probes that
// never report (a call that panicked before Done) would otherwise hold every
// probe slot and keep the breaker refusing calls until the process restarts.
func (b *Breaker) advance(now time.Time) *Change {
	switch {
	case b.state == Open && now.Sub(b.openedAt) >= b.cfg.OpenFor:
		return b.transition(HalfOpen, now)
	case b.state == HalfOpen && b.probes >= b.cfg.HalfOpenCalls && now.Sub(b.probingSince) >= b.cfg.OpenFor:
		ch := b.transition(Open, now)
		ch.Reason = "the probe calls did not report back"
		return ch
	}
	return nil
}

func (b *Breaker) transition(to State, now time.Time) *Change {
	ch := &Change{Port: b.port, From: b.state, To: to}
	b.state = to
	b.gen++
	b.probes, b.successes = 0, 0
	switch to {
	case Open:
		b.openedAt = now
	case Closed:
		clear(b.buckets)
	}
	return ch
}

func (b *Breaker) notify(ctx context.Context, ch *Change) {
	if ch != nil && b.set.onChange != nil {
		b.set.onChange(ctx, *ch)
	}
}

// bucket returns the bucket of now, resetting it if it belongs to an older
// turn of the window.
func (b *Breaker) bucket(now time.Time) *bucket {
	width := b.cfg.Window / buckets
	slot := now.Truncate(width)
	bk := &b.buckets[int(slot.UnixNano()/int64(width)%buckets)]
	if !bk.start.Equal(slot) {
		*bk = bucket{start: slot}
	}
	return bk
}

func (b *Breaker) totals(now time.Time) (calls, failures int) {
	for _, bk := range b.buckets {
		if now.Sub(bk.start) < b.cfg.Window {
			calls += bk.calls
			failures += bk.failures
		}
	}
	return calls, failures
}

type outcome int

const (
	success outcome = iota
	failure
	neutral
)

// classify tells whether err means the dependency failed. Errors that are
// answers of the dependency (not found, conflict, invalid…) are successes;
// errors of the infrastructure (unexpected errors, unavailable, timeouts)
// are failures; a request the client gave up on, and a breaker that is
// already open, count for nothing.
// transactionConflict is the code of gormdovela's and sqldovela's
// ErrTransactionConflict: a deadlock or serialization failure.
const transactionConflict = "transaction_conflict"

func classify(ctx context.Context, err error) outcome {
	switch {
	case err == nil:
		return success
	case errors.Is(err, ErrOpen):
		return neutral
	case errors.Is(ctx.Err(), context.Canceled):
		// The caller gave up: whatever the port answered says nothing
		// about the dependency.
		return neutral
	case errors.Is(err, context.DeadlineExceeded):
		return failure
	}
	if fe, ok := fault.As(err); ok {
		if fe.Code() == transactionConflict {
			// The database aborted a transaction for a conflict with
			// another one: it answered, and is not failing.
			return neutral
		}
		switch fe.Kind() {
		case fault.KindInternal, fault.KindUnavailable:
			return failure
		}
		return success
	}
	return failure
}
