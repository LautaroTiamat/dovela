// Package redisdovela shares the state of a Dovela service among its replicas
// through Redis or Valkey: the rate limits and, when turned on, the
// Idempotency-Keys, the docs state and the revoked API keys. Without it each
// replica counts its own requests, so N replicas let a client through N times
// the limit. Package redisdovela/streams is a message broker on the same
// server, for package dovela/messaging.
//
// It is off until REDIS_URL is set:
//
//	REDIS_URL=rediss://user:password@redis.example.com:6379/0
//
// Call Setup in the start function:
//
//	func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
//		if _, err := redisdovela.Setup(svc, c.Redis); err != nil {
//			return nil, err
//		}
//		...
//
// Every limit of the service then counts in Redis: the limit per client IP
// (HTTP_RATE_LIMIT_RPS) and the limit per caller (HTTP_CALLER_RATE_LIMIT_RPS).
// Each check is one round trip that runs a small script (the generic cell
// rate algorithm, timed by the server's clock, so the clocks of the replicas
// do not matter). Keys expire on their own as soon as their bucket is full
// again.
//
// With HTTP_IDEMPOTENCY on, Setup also keeps the Idempotency-Keys of POST
// and PATCH requests in Redis (see IdempotencyStore), so a retry is
// recognized whichever replica gets it. Unlike the limits, those requests
// need Redis: while it fails, a request that carries an Idempotency-Key gets
// 503 dependency_unavailable rather than risk running twice.
//
// With REDIS_DOCS_STATE=true, Setup also keeps the state of the docs UI in
// Redis (see DocsStore): sessions, failed sign-ins and, with
// contrib/oidcdovela, single sign-ons in progress, so a reader may reach any
// replica. The docs need Redis then: while it fails, nobody signs in and
// signed-in pages answer 503.
//
// With REDIS_APIKEY_REVOCATION=true, Setup also refuses the named API keys
// listed in the Redis set dovela:apikeys:revoked (see APIKeyRevocations), so
// a leaked key is revoked on every replica, within REDIS_APIKEY_REFRESH,
// without a restart.
//
// For the rate limits, Redis is not a point of failure: when a check fails or takes longer than
// REDIS_TIMEOUT, the replica applies its own in-memory limits to that
// request, and for one second skips Redis altogether, so an outage does not
// add the timeout to every request.
package redisdovela

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/redisdovela/internal/redisopt"
)

// Settings configure the shared rate limits and the other shared state. They are read from the
// environment (see package dovela/env) with the rest of the configuration.
// Everything is off while URL is empty.
type Settings struct {
	// URL of the server: redis://[user:password@]host[:port][/db], or
	// rediss:// for TLS. It may carry a password, so it is a secret
	// (REDIS_URL_FILE may name a file instead).
	URL string `env:"REDIS_URL" secret:"true"`
	// KeyPrefix starts every key, to share a server with other data.
	KeyPrefix string `env:"REDIS_KEY_PREFIX" default:"dovela:ratelimit:"`
	// IdempotencyPrefix starts the keys of the Idempotency-Keys, which
	// Setup keeps in the server when HTTP_IDEMPOTENCY is on.
	IdempotencyPrefix string `env:"REDIS_IDEMPOTENCY_PREFIX" default:"dovela:idempotency:"`
	// DocsState keeps the state of the docs UI in the server (see
	// DocsStore), shared by replicas, instead of in each process. It needs
	// URL.
	DocsState bool `env:"REDIS_DOCS_STATE"`
	// DocsPrefix starts the keys of the docs state.
	DocsPrefix string `env:"REDIS_DOCS_PREFIX" default:"dovela:docs:"`
	// APIKeyRevocation refuses the named API keys listed in the set
	// <APIKeyPrefix>revoked (dovela.WithAPIKeyRevocations with an
	// APIKeyRevocations), read again every APIKeyRefresh. It needs URL.
	APIKeyRevocation bool `env:"REDIS_APIKEY_REVOCATION"`
	// APIKeyPrefix starts the key of the set of revoked API keys.
	APIKeyPrefix string `env:"REDIS_APIKEY_PREFIX" default:"dovela:apikeys:"`
	// APIKeyRefresh is how often each replica reads the revoked API keys:
	// how long a revocation takes to apply everywhere. At least 1s.
	APIKeyRefresh time.Duration `env:"REDIS_APIKEY_REFRESH" default:"10s" min:"1s"`
	// Timeout bounds each check (at most 1s); past it the replica uses its
	// own limits for that request.
	Timeout time.Duration `env:"REDIS_TIMEOUT" default:"100ms"`
	// CAFile is a PEM file with the certificate authorities of the server,
	// added to the system ones, for rediss:// with a private CA.
	CAFile string `env:"REDIS_CA_FILE"`
	// Plaintext allows a redis:// URL (no TLS) in production, for a server
	// reached only through a private network or a sidecar that encrypts the
	// traffic. Without it, production requires rediss://.
	Plaintext bool `env:"REDIS_PLAINTEXT"`
}

// Enabled reports whether the shared rate limits are configured.
func (s Settings) Enabled() bool { return s.URL != "" }

// Check reports settings that cannot work. dovela.Run calls it. In
// production the URL must carry credentials and use TLS (rediss://), unless
// Plaintext allows redis://.
func (s Settings) Check(st dovela.Settings) error {
	es := st.Language == "es"
	msg := func(en, sp string, args ...any) error {
		if es {
			return fmt.Errorf(sp, args...)
		}
		return fmt.Errorf(en, args...)
	}
	var errs []error
	if s.APIKeyRevocation && s.APIKeyRefresh != 0 && s.APIKeyRefresh < time.Second {
		errs = append(errs, msg("REDIS_APIKEY_REFRESH must be at least 1s", "REDIS_APIKEY_REFRESH debe ser al menos 1s"))
	}
	if !s.Enabled() {
		if s.DocsState {
			errs = append(errs, msg("REDIS_DOCS_STATE needs REDIS_URL", "REDIS_DOCS_STATE requiere REDIS_URL"))
		}
		if s.APIKeyRevocation {
			errs = append(errs, msg("REDIS_APIKEY_REVOCATION needs REDIS_URL", "REDIS_APIKEY_REVOCATION requiere REDIS_URL"))
		}
		return errors.Join(errs...)
	}
	u, err := url.Parse(s.URL)
	switch {
	case err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Host == "":
		// The URL is never repeated: it may hold a password.
		errs = append(errs, msg("REDIS_URL must be redis://host:port or rediss://host:port", "REDIS_URL debe ser redis://host:puerto o rediss://host:puerto"))
	default:
		if st.Production() && u.User == nil {
			errs = append(errs, msg("REDIS_URL must carry credentials in production (rediss://user:password@host)", "en producción REDIS_URL debe llevar credenciales (rediss://usuario:clave@host)"))
		}
		if st.Production() && u.Scheme != "rediss" && !s.Plaintext {
			// Without TLS the password and every key travel in clear text.
			errs = append(errs, msg("REDIS_URL must use TLS in production (rediss://), or set REDIS_PLAINTEXT=true for a server reached only through a private network",
				"en producción REDIS_URL debe usar TLS (rediss://), o define REDIS_PLAINTEXT=true para un servidor accesible solo por una red privada"))
		}
	}
	if s.CAFile != "" && (err != nil || u.Scheme != "rediss") {
		errs = append(errs, msg("REDIS_CA_FILE needs a rediss:// URL", "REDIS_CA_FILE requiere una URL rediss://"))
	}
	if s.Timeout < time.Millisecond || s.Timeout > time.Second {
		errs = append(errs, msg("REDIS_TIMEOUT must be between 1ms and 1s", "REDIS_TIMEOUT debe estar entre 1ms y 1s"))
	}
	return errors.Join(errs...)
}

func (s Settings) withDefaults() Settings {
	if s.KeyPrefix == "" {
		s.KeyPrefix = "dovela:ratelimit:"
	}
	if s.IdempotencyPrefix == "" {
		s.IdempotencyPrefix = "dovela:idempotency:"
	}
	if s.DocsPrefix == "" {
		s.DocsPrefix = "dovela:docs:"
	}
	if s.APIKeyPrefix == "" {
		s.APIKeyPrefix = "dovela:apikeys:"
	}
	if s.APIKeyRefresh == 0 {
		s.APIKeyRefresh = 10 * time.Second
	}
	if s.Timeout == 0 {
		s.Timeout = 100 * time.Millisecond
	}
	return s
}

// Setup shares the rate limits of svc through the server of s
// (dovela.WithRateLimiter) and, when HTTP_IDEMPOTENCY is on, its
// Idempotency-Keys (dovela.WithIdempotency with an IdempotencyStore), with
// DocsState the state of the docs UI (dovela.WithDocsStore with a
// DocsStore) and with APIKeyRevocation the revoked API keys
// (dovela.WithAPIKeyRevocations with an APIKeyRevocations); it closes the
// connection when the service stops.
// If the server is not reachable now the service still starts, with the
// limits of each replica, and uses the server once it answers. With s off,
// Setup does nothing and returns nil, or an error when DocsState or
// APIKeyRevocation asks for the server.
//
// Setup also sends the messages the go-redis library writes on its own (a
// failed dial, a broken connection) to the service's log as warnings, each
// kind at most once a minute, instead of unstructured lines on standard error.
// The library has one logger for the whole process, so this applies to every
// client of it; call redis.SetLogger after Setup to use another.
func Setup(svc *dovela.Service, s Settings) (*redis.Client, error) {
	if !s.Enabled() {
		if s.DocsState || s.APIKeyRevocation {
			return nil, s.Check(svc.Settings)
		}
		return nil, nil
	}
	s = s.withDefaults()
	if err := s.Check(svc.Settings); err != nil {
		return nil, err
	}
	c, err := NewClient(s)
	if err != nil {
		return nil, err
	}
	redis.SetLogger(newLibraryLogger(svc.Logger))
	l := NewLimiter(c, s.KeyPrefix, s.Timeout)
	svc.Use(dovela.WithRateLimiter(l.Allow))
	if h := svc.Settings.HTTP; h.Idempotency {
		svc.Use(dovela.WithIdempotency(NewIdempotencyStore(c, s.IdempotencyPrefix, s.Timeout), h.IdempotencyTTL))
	}
	if s.DocsState {
		svc.Use(dovela.WithDocsStore(NewDocsStore(c, s.DocsPrefix, s.Timeout)))
		svc.Logger.Info("redisdovela: docs sessions shared by replicas", "prefix", s.DocsPrefix)
	}
	if s.APIKeyRevocation {
		svc.Use(dovela.WithAPIKeyRevocations(NewAPIKeyRevocations(c, s.APIKeyPrefix, s.Timeout), s.APIKeyRefresh))
		svc.Logger.Info("redisdovela: API key revocations shared by replicas", "set", s.APIKeyPrefix+"revoked", "refresh", s.APIKeyRefresh.String())
	}
	svc.OnStop(c.Close)
	ctx, cancel := context.WithTimeout(svc.Context(), time.Second)
	defer cancel()
	addr := c.Options().Addr
	if err := c.Ping(ctx).Err(); err != nil {
		svc.Logger.Warn("redisdovela: the server is not reachable yet; each replica applies its own limits until it is", "addr", addr, "error", err)
	}
	svc.Logger.Info("redisdovela: shared rate limits on", "addr", addr)
	return c, nil
}

// NewClient opens a client for the server of s, tuned to fail fast: no
// retries, and every operation bounded by s.Timeout.
func NewClient(s Settings) (*redis.Client, error) {
	s = s.withDefaults()
	o, err := clientOptions(s)
	if err != nil {
		return nil, err
	}
	o.MaxRetries = -1 // a retry would only delay the fallback
	o.DialerRetries = 1
	o.DialTimeout = max(s.Timeout, 500*time.Millisecond)
	o.ReadTimeout, o.WriteTimeout, o.PoolTimeout = s.Timeout, s.Timeout, s.Timeout
	return redis.NewClient(o), nil
}

// clientOptions are the options of a client of s: the URL and its TLS.
func clientOptions(s Settings) (*redis.Options, error) {
	return redisopt.Options(s.URL, s.CAFile)
}

// gcra is the generic cell rate algorithm: TAT, the theoretical arrival
// time, advances by one interval per request; a request is allowed when TAT
// is at most burst intervals ahead of now. Times are microseconds of the
// server's clock.
var gcra = redis.NewScript(`
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000000 + tonumber(t[2])
local interval = tonumber(ARGV[1])
local tolerance = tonumber(ARGV[2])
local tat = tonumber(redis.call('GET', KEYS[1]))
if not tat or tat < now then
  tat = now
end
local next = tat + interval
local wait = next - tolerance - now
if wait > 0 then
  return {0, wait}
end
redis.call('SET', KEYS[1], next, 'PX', math.ceil((next - now) / 1000) + 1)
return {1, 0}
`)

// errSkipped is returned while the server is skipped after a failure.
var errSkipped = errors.New("redisdovela: skipped for a second after a failure")

// Limiter is a dovela.RateLimiter backed by Redis or Valkey.
type Limiter struct {
	c         redis.Scripter
	prefix    string
	timeout   time.Duration
	downUntil atomic.Int64 // unix nanoseconds; the server is skipped until then
	now       func() time.Time
}

// NewLimiter returns a limiter that keeps its buckets in c under prefix and
// gives each check at most timeout (0: no bound beyond the request's).
func NewLimiter(c redis.Scripter, prefix string, timeout time.Duration) *Limiter {
	return &Limiter{c: c, prefix: prefix, timeout: timeout, now: time.Now}
}

// Allow implements dovela.RateLimiter: pass it to dovela.WithRateLimiter.
func (l *Limiter) Allow(ctx context.Context, key string, limit dovela.RateLimit) (dovela.RateDecision, error) {
	if limit.PerSecond <= 0 || limit.Burst <= 0 {
		return dovela.RateDecision{Allowed: true}, nil
	}
	if l.now().UnixNano() < l.downUntil.Load() {
		return dovela.RateDecision{}, errSkipped
	}
	request := ctx
	if l.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, l.timeout)
		defer cancel()
	}
	interval := max(1, int64(math.Round(1e6/limit.PerSecond)))
	res, err := gcra.Run(ctx, l.c, []string{l.key(key)}, interval, interval*int64(limit.Burst)).Int64Slice()
	if err == nil && len(res) != 2 {
		err = fmt.Errorf("redisdovela: unexpected script result %v", res)
	}
	if err != nil {
		// A request that ended first, canceled or out of time, says nothing
		// about the server: one client with a short deadline would turn the
		// limits of everyone off.
		if request.Err() == nil {
			l.downUntil.Store(l.now().Add(time.Second).UnixNano())
		}
		return dovela.RateDecision{}, err
	}
	if res[0] == 1 {
		return dovela.RateDecision{Allowed: true}, nil
	}
	return dovela.RateDecision{RetryAfter: time.Duration(res[1]) * time.Microsecond}, nil
}

// key bounds the length of a key: subjects of tokens may be long.
func (l *Limiter) key(k string) string {
	if len(k) > 128 {
		sum := sha256.Sum256([]byte(k))
		return l.prefix + "h:" + hex.EncodeToString(sum[:])
	}
	return l.prefix + k
}
