package dovela

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/resil"
)

// Errors of the resilience features. Compare with errors.Is.
var (
	// ErrOverloaded is answered while the server handles as many requests as
	// HTTP_MAX_IN_FLIGHT allows and a request waited its queue time for a slot:
	// 503 overloaded, with Retry-After.
	ErrOverloaded = fault.Unavailable("overloaded", "The server is busy. Retry in a few seconds.").WithRetryAfter(time.Second)
	// ErrDependencyUnavailable is returned by the calls to an outbound port
	// whose circuit breaker is open (see BreakerSettings): 503
	// dependency_unavailable, with Retry-After.
	ErrDependencyUnavailable = resil.ErrOpen
)

// ───────────────────────────── load shedding ─────────────────────────────

// withMaxInFlight caps the API requests the server handles at once. A request
// over the cap waits up to queue for another to finish, then gets 503
// overloaded: under a burst the server keeps answering the requests it took
// in time instead of slowing down for every client. Health checks and the
// docs are never held back. 0 (the default) turns it off.
func withMaxInFlight(max int, queue time.Duration) Option {
	return func(s *settings) {
		if max < 0 || queue < 0 {
			s.errs = append(s.errs, fmt.Errorf("dovela: HTTP_MAX_IN_FLIGHT and HTTP_QUEUE_TIMEOUT must not be negative, got %d and %s", max, queue))
			return
		}
		s.maxInFlight, s.queueTimeout = max, queue
	}
}

// admit takes a slot of sem, waiting up to queue. It returns the function
// that gives the slot back, or nil when the request must be shed.
func admit(ctx context.Context, sem chan struct{}, queue time.Duration) func() {
	release := func() { <-sem }
	select {
	case sem <- struct{}{}:
		return release
	default:
	}
	if queue <= 0 {
		return nil
	}
	t := time.NewTimer(queue)
	defer t.Stop()
	select {
	case sem <- struct{}{}:
		return release
	case <-t.C:
	case <-ctx.Done():
	}
	return nil
}

// ───────────────────────────── rate limits ─────────────────────────────

// RateLimit is a token bucket: PerSecond requests on average, up to Burst at
// once.
type RateLimit struct {
	PerSecond float64 // sustained requests per second
	Burst     int     // requests allowed at once
}

// RateDecision is the answer of a RateLimiter.
type RateDecision struct {
	// Allowed reports whether the request may go on.
	Allowed bool
	// RetryAfter is how long the caller should wait when not allowed.
	RetryAfter time.Duration
}

// RateLimiter decides whether the request identified by key may go on under
// limit. Keys are "ip:<address>" for the limit per client IP and
// "caller:<scheme>:<subject>" for the limit per authenticated caller of the
// settings. The limits of WithCallerRateLimits have
// "plan:<n>:<scheme>:<subject>", where n depends on how long the limit takes
// to refill. The limits of one endpoint (//dovela:ratelimit) have the first
// two after "route:<endpoint id>:".
//
// A RateLimiter shares the limits among the replicas of a service (see
// contrib/redisdovela). It must answer quickly: it runs on every request. When
// it returns an error the server falls back to its own in-memory limits for
// that request, so an outage of the shared store does not take the API down.
type RateLimiter func(ctx context.Context, key string, limit RateLimit) (RateDecision, error)

// WithRateLimiter makes the rate limits (HTTP_RATE_LIMIT_*,
// HTTP_CALLER_RATE_LIMIT_*, WithCallerRateLimits and //dovela:ratelimit) use l
// instead of the in-memory limiter of each replica.
func WithRateLimiter(l RateLimiter) Option {
	return func(s *settings) { s.rateLimiter = l }
}

// withCallerRateLimit limits the requests of each authenticated caller (API
// key or token subject), whatever IP they come from, on top of the limit per
// IP. 0 (the default) turns it off. Endpoints without security are limited
// by IP only.
func withCallerRateLimit(perSecond float64, burst int) Option {
	return func(s *settings) {
		if !finite(perSecond) || perSecond < 0 || burst < 0 || (perSecond > 0 && burst == 0) {
			s.errs = append(s.errs, fmt.Errorf("dovela: HTTP_CALLER_RATE_LIMIT_BURST must be 1 or more with a positive HTTP_CALLER_RATE_LIMIT_RPS, got %g and %d", perSecond, burst))
			return
		}
		s.callerRate, s.callerBurst = perSecond, burst
	}
}

// limitGate is one rate limit: the in-memory limiter, and the shared one if
// the server has a RateLimiter.
type limitGate struct {
	limit  RateLimit
	prefix string
	local  *rateLimiter
	shared RateLimiter
}

func (s *Server) newLimitGate(perSecond float64, burst int, prefix string) *limitGate {
	local := newRateLimiter(perSecond, burst)
	if local == nil {
		return nil
	}
	return &limitGate{
		limit: RateLimit{PerSecond: perSecond, Burst: burst}, prefix: prefix, local: local,
		shared: s.settings.rateLimiter,
	}
}

// allow reports whether the request of id may go on; when not, it returns
// the seconds to wait.
func (s *Server) allow(ctx context.Context, g *limitGate, id string) (bool, int) {
	key := g.prefix + id
	if g.shared != nil {
		if ok, wait, answered := s.askShared(ctx, g.shared, key, g.limit); answered {
			return ok, wait
		}
	}
	return g.local.allow(key, time.Now())
}

// askShared asks the shared limiter. answered is false when it failed, and
// the limits of this replica decide.
func (s *Server) askShared(ctx context.Context, shared RateLimiter, key string, limit RateLimit) (ok bool, wait int, answered bool) {
	d, err := shared(ctx, key, limit)
	switch {
	case err != nil:
		// Logged at most once a minute: when the store is down every request
		// fails the same way.
		if ctx.Err() == nil && everyMinute(&s.limiterWarned) {
			s.settings.logger.WarnContext(ctx, "dovela: the shared rate limiter failed; using the in-memory limits of this replica", "error", err.Error())
		}
		return false, 0, false
	case d.Allowed:
		return true, 0, true
	}
	return false, max(1, int(math.Ceil(d.RetryAfter.Seconds()))), true
}

// limitCaller applies the limit per caller to an authenticated request,
// answering 429 when it is exceeded: the limit that WithCallerRateLimits
// chose for the caller, or the one of the settings. Each has its own count
// (callerLimitKey).
func (s *Server) limitCaller(w http.ResponseWriter, r *http.Request, p Principal) bool {
	if p.Scheme == "simulation" {
		return true
	}
	ok, retry := true, 0
	if limit, chosen := s.callerLimit(r.Context(), p); chosen {
		ok, retry = s.allowLimit(r.Context(), s.callerTable, callerLimitKey(limit, p), limit)
	} else if g := s.callerGate; g != nil {
		ok, retry = s.allow(r.Context(), g, p.Scheme+":"+p.Subject)
	}
	return ok || s.refuseRate(w, r, "caller", retry)
}

// ───────────────────────────── circuit breakers ─────────────────────────────

// breakerConfig tunes the circuit breakers that guard outbound ports when
// dovela.json enables resilience.breakers. Zero fields keep their defaults.
//
// A breaker counts the calls to its port over Window. When at least MinCalls
// were made and FailureRatio of them failed, it opens: for OpenFor every call
// fails at once with ErrDependencyUnavailable, without reaching the
// dependency. Then HalfOpenCalls probe calls go through: if they all succeed
// the breaker closes, if one fails it opens again.
//
// Failures are the errors that tell the dependency is in trouble: errors
// that are not a fault, internal and unavailable faults, and deadlines.
// Faults that are answers (not found, conflict, invalid…) count as
// successes; requests the client canceled count for nothing.
type breakerConfig struct {
	// Disabled turns the breakers off: every call goes through.
	Disabled bool
	// FailureRatio of the calls in Window that opens a breaker (0 < r ≤ 1).
	// Default 0.5.
	FailureRatio float64
	// MinCalls in Window before a breaker may open. Default 20.
	MinCalls int
	// Window is the period whose calls are counted (1s or more). Default 10s.
	Window time.Duration
	// OpenFor is how long an open breaker rejects calls. Default 15s.
	OpenFor time.Duration
	// HalfOpenCalls is the number of probe calls that close a breaker.
	// Default 3.
	HalfOpenCalls int
}

// withBreakers tunes the circuit breakers. They are on by default, but only
// code generated with resilience.breakers in dovela.json calls them.
func withBreakers(b breakerConfig) Option {
	return func(s *settings) {
		if !finite(b.FailureRatio) || b.FailureRatio < 0 || b.FailureRatio > 1 || b.MinCalls < 0 || b.HalfOpenCalls < 0 || b.OpenFor < 0 ||
			b.Window < 0 || (b.Window > 0 && b.Window < time.Second) {
			s.errs = append(s.errs, errors.New("dovela: BREAKER_FAILURE_RATIO must be between 0 and 1, BREAKER_WINDOW 1s or more, and no breaker setting negative"))
			return
		}
		s.breakers = b
	}
}

// CircuitEvent describes a transition of a circuit breaker to
// Observer.CircuitChange.
type CircuitEvent struct {
	Port string // the outbound port ("BookRepository")
	From string // "closed", "open" or "half_open"
	To   string
	// Calls and Failures in the window when the breaker opened from closed.
	Calls, Failures int
}

// newBreakers returns the breakers of the server, or nil when they are off.
func (s *Server) newBreakers() *resil.Set {
	b := s.settings.breakers
	if b.Disabled {
		return nil
	}
	cfg := resil.Config{FailureRatio: b.FailureRatio, MinCalls: b.MinCalls, Window: b.Window, OpenFor: b.OpenFor, HalfOpenCalls: b.HalfOpenCalls}
	return resil.NewSet(cfg, func(ctx context.Context, c resil.Change) {
		e := CircuitEvent{Port: c.Port, From: c.From.String(), To: c.To.String(), Calls: c.Calls, Failures: c.Failures}
		log := s.settings.logger
		switch c.To {
		case resil.Open:
			if c.From == resil.HalfOpen {
				log.WarnContext(ctx, "dovela: circuit breaker open: calls to the port fail fast", "port", e.Port, "from", e.From, "reason", c.Reason)
			} else {
				log.WarnContext(ctx, "dovela: circuit breaker open: calls to the port fail fast", "port", e.Port, "from", e.From, "calls", e.Calls, "failures", e.Failures)
			}
		default:
			log.InfoContext(ctx, "dovela: circuit breaker "+e.To, "port", e.Port, "from", e.From)
		}
		for _, o := range s.settings.observers {
			if o.CircuitChange != nil {
				o.CircuitChange(context.WithoutCancel(ctx), e)
			}
		}
	})
}

// Context returns parent carrying what the requests of the server carry for
// the code they run: the circuit breakers of outbound ports. Work that runs
// outside requests (jobs, consumers) and calls ports should start from it,
// so its calls share the breakers.
func (s *Server) Context(parent context.Context) context.Context {
	if s.breakers == nil {
		return parent
	}
	return resil.With(parent, s.breakers)
}

// quietError reports whether a 5xx error is already logged elsewhere and need
// not be logged once per request: shed requests, calls rejected by an open
// breaker and tokens that cannot be verified during an identity provider
// outage come in floods, and their cause is logged once (contrib/oidcdovela
// logs its failed key fetches).
func quietError(err error) bool {
	return errors.Is(err, ErrOverloaded) || errors.Is(err, ErrDependencyUnavailable) || errors.Is(err, ErrAuthUnavailable)
}
