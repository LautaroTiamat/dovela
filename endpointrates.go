package dovela

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

// Rate limits that are not those of the settings: the ones that an endpoint
// declares (//dovela:ratelimit), and the ones that the application chooses
// for each caller (WithCallerRateLimits). Both are added to the limit by
// address of the server, and use the shared RateLimiter when there is one.

// routeRates are the rate limits of one route, at most one of each kind. The
// zero value limits nothing.
type routeRates struct {
	ip     routeRate // by=ip: checked before authentication
	caller routeRate // by=caller: checked after it
}

// routeRate is one //dovela:ratelimit. A zero limit means that there is none.
type routeRate struct {
	limit  RateLimit
	prefix string // of its keys: "route:<endpoint id>:"
}

func (r *routeRate) set() bool { return r.limit.Burst > 0 }

// routeRatesOf returns the rate limits that ep declares, which
// model.Limits.Valid has accepted.
func routeRatesOf(ep *model.Endpoint) (out routeRates) {
	for _, l := range ep.Limits.RateLimits {
		r := routeRate{
			limit:  RateLimit{PerSecond: float64(l.Requests) / float64(l.WindowSeconds), Burst: l.Burst},
			prefix: "route:" + ep.ID + ":",
		}
		if l.By == model.RateByCaller {
			out.caller = r
		} else {
			out.ip = r
		}
	}
	return out
}

// withEndpointRateLimits turns the limits of //dovela:ratelimit on (the
// default) or off (HTTP_ENDPOINT_RATE_LIMITS). They are turned off in test
// environments, where a suite may sign in many times in a minute.
func withEndpointRateLimits(on bool) Option {
	return func(s *settings) { s.endpointRatesOff = !on }
}

// addRateTables makes the tables that rates need, once for all routes. The
// two kinds of key have a table each because they have different owners: any
// request makes a key by address, and only a valid credential makes a key by
// caller. A flood of addresses thus never makes the server forget a caller,
// and what it makes the server hold does not grow with the number of
// endpoints.
func (s *Server) addRateTables(rates *routeRates) {
	shared := s.settings.rateLimiter != nil
	switch {
	case !rates.ip.set():
	case s.endpointIP == nil:
		s.endpointIP = newLimitTable("endpoint rate limits by address", shared)
	case shared && s.endpointIP.local.share == 0:
		// The second endpoint: a flood of addresses on one whose limit
		// refills in a day would hold every place for that day.
		s.endpointIP.local.limitShare(s.endpointIP.local.most / 2)
	}
	if rates.caller.set() && s.endpointCallers == nil {
		s.endpointCallers = newLimitTable("endpoint rate limits by caller", shared)
	}
}

// limitTable holds in memory the buckets of limits that differ from key to
// key. In all it has at most maxBuckets.
//
// Without a shared RateLimiter, local decides. With one, local lists the
// keys that this replica lets reach the shared store, and decides in its
// place when the store fails. A store keeps a key until its bucket refills,
// which for a limit of a few requests an hour is hours, and it may hold
// other data of the service (sessions, revoked keys): so a key reaches it
// only while local has a place for it, and never takes the place of another.
// The keys that find no place are limited by this replica alone, in
// overflow. When several endpoints have a limit by address, the keys of one
// of them take at most half of local.
type limitTable struct {
	name     string // for the log
	local    *rateLimiter
	overflow *rateLimiter // nil when every key may reach the shared store
	warned   atomic.Int64 // when a full table was last logged
}

// overflowShare is the part of maxBuckets that a table with an overflow
// gives to it.
const overflowShare = 4

func newLimitTable(name string, admits bool) *limitTable {
	t := &limitTable{name: name}
	if !admits {
		t.local = newRefillLimiter(maxBuckets)
		return t
	}
	t.local = newRefillLimiter(maxBuckets - maxBuckets/overflowShare)
	t.overflow = newRefillLimiter(maxBuckets / overflowShare)
	return t
}

// admit reports whether key may reach the shared store. A key that is being
// limited in overflow stays there until its bucket has expired: moving it
// would give its client a new burst.
func (t *limitTable) admit(key string, now time.Time, rate, burst float64) bool {
	switch {
	case t.overflow == nil, t.local.touch(key, now, rate, burst, false):
		return true
	case t.overflow.holds(key, now):
		return false
	}
	return t.local.touch(key, now, rate, burst, true)
}

// allowLimit takes a token of key under limit, from the shared RateLimiter or
// from t. When there is none it returns the seconds to wait.
func (s *Server) allowLimit(ctx context.Context, t *limitTable, key string, limit RateLimit) (bool, int) {
	now, rate, burst := time.Now(), limit.PerSecond, float64(limit.Burst)
	if shared := s.settings.rateLimiter; shared != nil {
		if !t.admit(key, now, rate, burst) {
			if everyMinute(&t.warned) {
				s.settings.logger.WarnContext(ctx, "dovela: the table of "+t.name+" is full, or the half of it that one endpoint may take: new clients are limited by this replica alone until it has room")
			}
			ok, wait, _ := t.overflow.allowAt(key, now, rate, burst)
			return ok, wait
		}
		if ok, wait, answered := s.askShared(ctx, shared, key, limit); answered {
			return ok, wait
		}
	}
	ok, wait, forgot := t.local.allowAt(key, now, rate, burst)
	if forgot && everyMinute(&t.warned) {
		s.settings.logger.WarnContext(ctx, "dovela: the table of "+t.name+" is full: clients whose limit had not refilled are forgotten, and get a new burst; share the limits (contrib/redisdovela), or count wider IPv6 blocks (HTTP_RATE_LIMIT_IPV6_PREFIX)")
	}
	return ok, wait
}

// everyMinute reports whether a minute has passed since it last returned
// true with last: some conditions come once per request, and are logged at
// most once a minute.
func everyMinute(last *atomic.Int64) bool {
	now, at := time.Now().UnixNano(), last.Load()
	return now-at > int64(time.Minute) && last.CompareAndSwap(at, now)
}

// limitEndpointIP applies the limit by address of the route, before
// authentication, so that requests with wrong credentials count. Like the
// limit by address of the server, it skips simulations and the calls of
// Server.Invoke without an address. It answers 429 when the limit is
// exceeded.
func (s *Server) limitEndpointIP(w http.ResponseWriter, req *http.Request, opts *routeOptions) bool {
	r := &opts.limits.rates.ip
	if !r.set() {
		return true
	}
	ctx := req.Context()
	if inv := invocationOf(ctx); sim.IsSimulation(ctx) || inv != nil && inv.internal {
		return true
	}
	ok, wait := s.allowLimit(ctx, s.endpointIP, r.prefix+"ip:"+s.clientKey(ClientIP(ctx)), r.limit)
	return ok || s.refuseRate(w, req, "endpoint_ip", wait)
}

// limitEndpointCaller applies the limit by caller of the route to an
// authenticated request, answering 429 when it is exceeded. Simulations are
// not counted.
func (s *Server) limitEndpointCaller(w http.ResponseWriter, req *http.Request, opts *routeOptions, p Principal) bool {
	r := &opts.limits.rates.caller
	if !r.set() || sim.IsSimulation(req.Context()) {
		return true
	}
	ok, wait := s.allowLimit(req.Context(), s.endpointCallers, r.prefix+"caller:"+p.Scheme+":"+p.Subject, r.limit)
	return ok || s.refuseRate(w, req, "endpoint_caller", wait)
}

// refuseRate answers 429 rate_limited: another request may come in wait
// seconds. It returns false, for the caller to return.
func (s *Server) refuseRate(w http.ResponseWriter, req *http.Request, limit string, wait int) bool {
	s.nameLimit(info(req.Context()), limit)
	w.Header().Set("Retry-After", strconv.Itoa(wait))
	s.writeError(w, req, errRateLimited)
	return false
}

// nameLimit records, for the access log, which limit refused the request. A
// server that only has the limits by address and by caller of the settings
// does not name them: its log is the one it always was.
func (s *Server) nameLimit(ri *requestInfo, limit string) {
	if ri == nil || s.clients == nil && s.endpointIP == nil && s.endpointCallers == nil && s.callerTable == nil {
		return
	}
	ri.limit = limit
}

// rateWarnings tells, in production, that the endpoints that declare a rate
// limit do not have it.
func (s *Server) rateWarnings() {
	if !s.settings.production || !s.settings.endpointRatesOff {
		return
	}
	for i := range s.manifest.Endpoints {
		if l := s.manifest.Endpoints[i].Limits; l != nil && len(l.RateLimits) > 0 {
			s.settings.logger.Warn("dovela: HTTP_ENDPOINT_RATE_LIMITS is off in production: the limits that endpoints declare with //dovela:ratelimit are not applied")
			return
		}
	}
}

// ───────────────────────────── limits per caller ─────────────────────────────

// WithCallerRateLimits chooses the limit of each authenticated caller, in
// place of HTTP_CALLER_RATE_LIMIT_RPS and HTTP_CALLER_RATE_LIMIT_BURST.
// limits runs on every authenticated request, after authentication, and must
// answer from memory. ok false means the limit of the settings (none when
// they set none). The limit must have 1.0/86400 <= PerSecond <= 1e6,
// 1 <= Burst <= 1e6 and a burst that refills within 24 hours
// (Burst/PerSecond <= 86400); any other value is logged and treated as
// ok false. Set HTTP_CALLER_RATE_LIMIT_RPS as well, so that a caller without
// a limit of its own still has one.
//
// Return one of a fixed set of limits. A caller that moves to a limit that
// takes much longer or much less to refill (Burst/PerSecond) starts a new
// count, and one that can switch between such limits has all of them.
//
// Simulations are not limited. A second WithCallerRateLimits replaces the
// first, and nil removes it.
func WithCallerRateLimits(limits func(ctx context.Context, p Principal) (limit RateLimit, ok bool)) Option {
	return func(s *settings) { s.callerLimits = limits }
}

// validRate reports why l cannot be the limit of a caller. The bounds are
// those of //dovela:ratelimit: what computes how long a bucket is kept, here
// and in contrib/redisdovela, relies on them.
func validRate(l RateLimit) error {
	const day = float64(model.MaxRateRefill / time.Second)
	// The quotients of the documented bounds are not exact: 1.0/86400 is one.
	const slack = 1 + 1e-9
	switch {
	case !finite(l.PerSecond) || l.PerSecond*day*slack < 1 || l.PerSecond > model.MaxRateRequests:
		return errors.New("the rate must be from 1.0/86400 to 1e6 a second")
	case l.Burst < 1 || l.Burst > model.MaxRateRequests:
		return errors.New("the burst must be from 1 to 1e6")
	case float64(l.Burst) > l.PerSecond*day*slack:
		return errors.New("the burst takes more than 24 hours to refill")
	}
	return nil
}

// callerLimitKey is the key under which a limit that WithCallerRateLimits
// chose counts p: "plan:<class>:<scheme>:<subject>".
//
// It is not the key of the limit of the settings. A shared store keeps the
// time at which a bucket is full again, and a limit that refills in hours
// puts it hours ahead: a limit that refills in seconds, under the same key,
// would refuse the caller until then. That limit may be the one of the
// settings, of an older release that is still running, or of the next plan
// of the caller. So the class is how long the limit takes to refill, in
// quarters of a power of two. A caller whose plan changes finds its count
// when both take about as long, and a new one when they do not; the wait that
// is left is under a fifth of the refill of the old plan.
//
// The class is not the limit itself: a function that computes a slightly
// different limit for each request would then never refuse one. There are 67
// classes, which bounds the keys of a caller.
func callerLimitKey(limit RateLimit, p Principal) string {
	class := max(0, int(math.Round(4*math.Log2(float64(limit.Burst)/limit.PerSecond))))
	return "plan:" + strconv.Itoa(class) + ":" + p.Scheme + ":" + p.Subject
}

// callerLimit returns the limit that the application chose for p; ok is
// false when the limit of the settings applies.
func (s *Server) callerLimit(ctx context.Context, p Principal) (limit RateLimit, ok bool) {
	if s.settings.callerLimits == nil {
		return RateLimit{}, false
	}
	if limit, ok = s.settings.callerLimits(ctx, p); !ok {
		return RateLimit{}, false
	}
	if err := validRate(limit); err != nil {
		if everyMinute(&s.callerLimitWarned) {
			// The values as text: JSON has no NaN.
			s.settings.logger.WarnContext(ctx, "dovela: WithCallerRateLimits returned an invalid limit; using the limit of the settings",
				"error", err.Error(), "per_second", fmt.Sprint(limit.PerSecond), "burst", limit.Burst, "auth", p.Scheme)
		}
		return RateLimit{}, false
	}
	return limit, true
}
