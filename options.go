package dovela

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/trace"
)

// Option configures a Server. Options are functions so that new ones can be
// added in minor versions without breaking existing code.
type Option func(*settings)

// requestTimeouts bounds every phase of a request. Zero fields keep their defaults.
type requestTimeouts struct {
	ReadHeader time.Duration // Default 5s.
	Read       time.Duration // Default 15s.
	Write      time.Duration // Default 35s (must exceed Handler).
	Idle       time.Duration // Default 60s.
	Handler    time.Duration // Context deadline of each handler. Default 30s.
	Shutdown   time.Duration // Graceful shutdown budget. Default 20s.
}

// docsConfig enables the protected documentation UI and meta API.
type docsConfig struct {
	// AccessKey unlocks the docs (at least 32 characters). Operators type it on
	// the login page; it is never stored in the browser.
	AccessKey string
	// Prefix is the mount path. Default "/_dovela".
	Prefix string
	// Title overrides the application name in the UI.
	Title string
	// InsecureCookie drops the Secure attribute from the session cookie. Only
	// for local development over plain HTTP.
	InsecureCookie bool
	// Language is the default language of the docs UI: "en" or "es". Each
	// reader can switch it from the UI; the choice is kept in their browser.
	// Empty means the language of withLanguage, or English.
	Language string
	// SignIn signs readers in with an identity provider (single sign-on,
	// such as contrib/oidcdovela's OpenID Connect sign-in); WithDocsSignIn
	// sets it too. With SignIn, AccessKey is optional: when both are set the
	// login page offers both. See DocsSignIn.
	SignIn DocsSignIn
	// ReadRoles lists the roles a reader signed in with SignIn must hold one
	// of to read the docs at all (DOCS_READ_ROLES). Required with SignIn:
	// otherwise every account the provider signs in for the docs' client
	// (customers of the same provider included) could read the docs and,
	// without SendRoles and SimulateRoles, send and simulate. "*" lets every
	// such account read them, on purpose. A reader without one of the roles
	// gets no session; sessions opened with AccessKey are not affected.
	ReadRoles []string
	// SendRoles lists the roles allowed to send live requests from the
	// docs, and SimulateRoles those allowed to run simulations. Empty allows
	// every signed-in reader. Otherwise only readers signed in with SignIn
	// who hold one of the roles may, and sessions opened with the access key
	// may not (it names nobody); the others still read the docs. The server
	// enforces it with 403.
	SendRoles     []string
	SimulateRoles []string
	// SimulateAsRoles lists the roles allowed to choose the caller that a
	// simulation runs as (DOCS_SIMULATE_AS_ROLES): empty allows nobody, "*"
	// every single sign-on reader who may simulate. See simulate_as.go.
	SimulateAsRoles []string
	// DeadLetterRoles lists the roles allowed to see and manage the dead
	// letters of WithDeadLetters, as SendRoles do for sending.
	DeadLetterRoles []string
	// TaskRoles lists the roles allowed to see, run and pause the scheduled
	// tasks of WithTasks.
	TaskRoles []string
	// Store shares the sessions and the count of sign-in attempts among
	// replicas (contrib/redisdovela with REDIS_DOCS_STATE); WithDocsStore
	// sets it too. Nil keeps them in the memory of each process. See
	// DocsStore.
	Store DocsStore
}

type healthCheck struct {
	name string
	fn   func(context.Context) error
	// busy is set while a run of fn has not returned: a check that ignores
	// its deadline is not started again on top of itself.
	busy *atomic.Bool
}

type settings struct {
	logger         *slog.Logger
	apiKeys        [][sha256.Size]byte
	rateLimit      float64
	rateBurst      int
	corsOrigins    []string
	trustedProxies []netip.Prefix
	trustUnix      bool // withTrustedProxies("unix")
	maxBodyBytes   int64
	maxFileBytes   int64 // HTTP_MAX_FILE_BYTES: the largest dovela.File sent
	maxHeaderBytes int
	timeouts       requestTimeouts
	docs           *docsConfig
	docsSignIn     DocsSignIn      // WithDocsSignIn
	docsStore      DocsStore       // WithDocsStore
	deadLetters    DeadLetterAdmin // WithDeadLetters
	tasks          TaskAdmin       // WithTasks
	simulators     []Simulator
	// production is set by Settings.Options for APP_ENV=production, where
	// New refuses simulators however they were added.
	production  bool
	health      []healthCheck
	language    string
	observers   []Observer
	bearer      TokenVerifier
	maxInFlight int
	streams     streamSettings
	// WithWebSockets
	sockets       WebSocketUpgrader
	socketOptions WebSocketOptions
	queueTimeout  time.Duration
	rateLimiter   RateLimiter
	callerRate    float64
	callerBurst   int
	breakers      breakerConfig
	breakerPorts  breakerPorts // of the ports with values of their own (breaker_ports.go)
	transports    []Transport
	// Hardening (hardening.go, apikeys.go, audit.go): named API keys and
	// the positions (from 1) of easy-to-guess keys of withAPIKeys, the audit
	// log, allowed hosts, TLS and the connection limit.
	namedKeys      []namedKey
	weakKeys       []int
	auditLog       bool
	auditUserAgent bool // AUDIT_USER_AGENT: audit records hold the User-Agent
	auditSinks     []func(context.Context, AuditEvent)
	allowedHosts   []hostRule
	tlsCert        string
	tlsKey         string
	maxConnections int
	// API key files and revocations (apikeys_rotation.go): the files of
	// withAPIKeyFiles and how often they are checked, whether
	// API_KEYS_RELOAD is set without files, and WithAPIKeyRevocations.
	keysFile          string
	namedKeysFile     string
	keyReload         time.Duration
	keyReloadUnused   bool
	revocations       APIKeyRevocations
	revocationRefresh time.Duration
	// Idempotency keys (idempotency.go) and case-sensitive JSON names.
	idempotency       *idempotencyConfig
	jsonCaseSensitive bool
	// Memory (memory.go): MEMORY_*, HTTP_BODY_MEMORY and HTTP_SOCKET_BUFFER.
	memory memoryConfig
	errs   []error
	// Origin patterns, the age of preflights and Private Network Access
	// (cors_patterns.go).
	corsPatterns       []originPattern
	corsMaxAge         string // Access-Control-Max-Age, in seconds
	corsPrivateNetwork bool
	// HTTP/2: the streams of one connection, and HTTP/2 without TLS
	// (settings_runtime.go).
	h2Streams int
	h2c       bool
	// clientIPHeader is the header of the trusted proxies that names the
	// client, in canonical form (clientip.go).
	clientIPHeader string
	// Client certificates (tls.go, mtls.go): the file of authorities, whether
	// a request without a certificate is let through, how often the file is
	// checked, and whether HTTP_TLS_CLIENT_CA_RELOAD is set without a file.
	clientCA             string
	clientAuthOptional   bool
	clientCAReload       time.Duration
	clientCAReloadUnused bool
	// idemMaxBytes is HTTP_IDEMPOTENCY_MAX_BYTES as given; New reads it when
	// idempotency is on (idempotencyCap).
	idemMaxBytes int64
	// Readiness (settings_runtime.go): 0 keeps the defaults.
	readyTimeout time.Duration
	readyCache   time.Duration
	// drainAt is HTTP_CONNECTIONS_DRAIN_AT, a percentage of the cap on
	// connections; 0 never drains (drain.go).
	drainAt int
	// Responses (response.go): the largest JSON body sent (0: any), whether
	// large ones take room in the body budget, and compression with the
	// smallest body that it applies to.
	maxResponseBytes int64
	responseBudget   bool
	responseWait     time.Duration
	compression      bool
	compressionMin   int
	// HTTP_MAX_IN_FLIGHT_PER_CLIENT (clientlimits.go).
	maxInFlightPerClient int
	// Rate limits (clientlimits.go, endpointrates.go):
	// HTTP_RATE_LIMIT_IPV6_PREFIX (0: 64), HTTP_ENDPOINT_RATE_LIMITS=false
	// and WithCallerRateLimits.
	clientPrefix     int
	endpointRatesOff bool
	callerLimits     func(context.Context, Principal) (RateLimit, bool)
}

func defaultSettings() settings {
	return settings{
		logger:         slog.Default(),
		rateLimit:      20,
		rateBurst:      40,
		maxBodyBytes:   1 << 20,
		maxFileBytes:   defaultMaxFileBytes,
		maxHeaderBytes: defaultMaxHeaderBytes,
		corsMaxAge:     defaultCORSMaxAge,
		h2Streams:      defaultH2Streams,
		clientIPHeader: headerForwardedFor,
		timeouts: requestTimeouts{
			ReadHeader: 5 * time.Second,
			Read:       15 * time.Second,
			Write:      35 * time.Second,
			Idle:       60 * time.Second,
			Handler:    30 * time.Second,
			Shutdown:   20 * time.Second,
		},
		streams: defaultStreamSettings(),
	}
}

// Observer watches the requests of a server, to export traces and metrics;
// contrib/oteldovela does it for OpenTelemetry, and an application can write
// its own. Every field is optional. Like net/http/httptrace.ClientTrace, new
// fields may be added in later versions.
//
// Requests to the API are observed, including the ones no route matched and
// the ones rejected before the handler (authentication, rate limit). Health
// checks (/healthz, /readyz), the docs and simulations are not.
type Observer struct {
	// RequestStart is called when a request arrives, before routing and
	// authentication. It returns the context of the request, to which the
	// observer may attach a span (for example, continuing the trace of the
	// caller from the request headers).
	RequestStart func(r *http.Request) context.Context
	// RequestEnd is called once the response is written, with the context
	// RequestStart returned.
	RequestEnd func(ctx context.Context, e RequestEvent)
	// Spans receives the spans of handlers and port calls, and the SQL
	// statements that database integrations record.
	Spans *trace.Hooks
	// CircuitChange is called when the circuit breaker of an outbound port
	// changes state (see BreakerSettings).
	CircuitChange func(ctx context.Context, e CircuitEvent)
	// StreamStart is called when the response of an endpoint that sends
	// events begins, and StreamEnd when it ends, before RequestEnd. Both get
	// the context of the request.
	StreamStart func(ctx context.Context, e StreamEvent)
	StreamEnd   func(ctx context.Context, e StreamEvent)
}

// RequestEvent describes a finished request to Observer.RequestEnd. It holds
// no header, body or client address.
type RequestEvent struct {
	Method    string // HTTP method ("GET")
	Route     string // path pattern of the route ("/api/v1/books/{id}"); empty when no route matched
	Endpoint  string // endpoint ID ("books.get"); empty when no route matched
	Status    int
	Code      string // problem code of an error response ("book_not_found"); empty otherwise
	Bytes     int64  // response body size
	Start     time.Time
	Duration  time.Duration
	RequestID string
	// Transport names the transport of a call made with Server.Invoke
	// ("grpc"); empty for HTTP requests.
	Transport string
	// Stream reports that the response was a stream of events: Duration is
	// how long the client stayed, not how long it waited.
	Stream bool
}

// WithObserver adds an observer of the server's requests. It may be given
// more than once: observers are called in the order they were added, and at
// the end in reverse. The context one returns is the parent of what the next
// ones attach, and each gets its own back.
func WithObserver(o Observer) Option {
	return func(s *settings) { s.observers = append(s.observers, o) }
}

// minAPIKeyLength is the minimum accepted API key length.
const minAPIKeyLength = 24

// withAPIKeys sets the keys accepted by endpoints with apikey security. Several
// keys allow rotation without downtime. Keys are kept only as SHA-256 digests
// and compared in constant time. A key given twice is refused: it usually
// means a rotation that copied the old key over the new one.
func withAPIKeys(keys ...string) Option {
	return func(s *settings) {
		s.apiKeys, s.weakKeys = nil, nil
		for i, k := range keys {
			if len(k) < minAPIKeyLength {
				s.errs = append(s.errs, fmt.Errorf("dovela: API key #%d is shorter than %d characters", i+1, minAPIKeyLength))
				continue
			}
			d := sha256.Sum256([]byte(k))
			if j := slices.Index(s.apiKeys, d); j >= 0 {
				s.errs = append(s.errs, fmt.Errorf("dovela: API key #%d repeats an earlier key of API_KEYS", i+1))
				continue
			}
			if weakKey(k) {
				s.weakKeys = append(s.weakKeys, len(s.apiKeys)+1)
			}
			s.apiKeys = append(s.apiKeys, d)
		}
	}
}

// WithLogger sets the structured logger (default slog.Default()).
func WithLogger(l *slog.Logger) Option {
	return func(s *settings) {
		if l == nil {
			s.errs = append(s.errs, errors.New("dovela: WithLogger requires a logger"))
			return
		}
		s.logger = l
	}
}

// withRateLimit limits requests per client IP with a token bucket: perSecond
// sustained, burst at once. withRateLimit(0, 0) disables it. Default 20/s, burst 40.
func withRateLimit(perSecond float64, burst int) Option {
	return func(s *settings) {
		if !finite(perSecond) || perSecond < 0 || burst < 0 || (perSecond > 0 && burst < 1) {
			s.errs = append(s.errs, errors.New("dovela: HTTP_RATE_LIMIT_RPS must be 0 or more, and HTTP_RATE_LIMIT_BURST 1 or more (or both 0 to disable)"))
			return
		}
		s.rateLimit, s.rateBurst = perSecond, burst
	}
}

// withCORS allows browser calls from the given origins ("https://app.example.com").
// "*" allows any origin; API keys still apply. Without this option, cross-origin
// browser calls are not allowed.
func withCORS(origins ...string) Option {
	return func(s *settings) {
		for _, o := range origins {
			o = strings.TrimRight(strings.TrimSpace(o), "/")
			if o != "*" && !strings.HasPrefix(o, "https://") && !strings.HasPrefix(o, "http://") {
				s.errs = append(s.errs, fmt.Errorf("dovela: CORS origin %q must be a scheme://host origin or *", o))
				continue
			}
			s.corsOrigins = append(s.corsOrigins, o)
		}
	}
}

// withTrustedProxies lists the proxies (CIDRs or IPs) allowed to report the
// client IP in X-Forwarded-For. Without it, the connection address is used.
// The entry "unix" trusts the peers of a unix socket (see Server.Serve): a
// proxy on the same host, whose connections carry no client address.
func withTrustedProxies(cidrs ...string) Option {
	return func(s *settings) {
		for _, c := range cidrs {
			c = strings.TrimSpace(c)
			if strings.EqualFold(c, trustUnixEntry) {
				s.trustUnix = true
				continue
			}
			p, err := parseProxy(c)
			if err != nil {
				s.errs = append(s.errs, fmt.Errorf("dovela: trusted proxy %q: %w", c, err))
				continue
			}
			s.trustedProxies = append(s.trustedProxies, p)
		}
	}
}

// withMaxBodyBytes caps request bodies (default 1 MiB).
func withMaxBodyBytes(n int64) Option {
	return func(s *settings) {
		if n <= 0 {
			s.errs = append(s.errs, errors.New("dovela: HTTP_MAX_BODY_BYTES must be positive"))
			return
		}
		s.maxBodyBytes = n
	}
}

// withMaxFileBytes caps the files that handlers answer with (default 16 MiB).
func withMaxFileBytes(n int64) Option {
	return func(s *settings) {
		if n <= 0 {
			s.errs = append(s.errs, errors.New("dovela: HTTP_MAX_FILE_BYTES must be positive"))
			return
		}
		s.maxFileBytes = n
	}
}

// WithJSONCaseSensitiveNames lets request bodies hold names that differ
// only in case, such as the keys {"a":1,"A":2} of a map. By default a body
// with them is refused as invalid_json, like one with a name repeated:
// encoding/json matches names to struct fields ignoring case, so
// {"role":"user","Role":"admin"} would set Role to "admin" while other
// parsers see two members. Exact duplicates are refused either way.
func WithJSONCaseSensitiveNames() Option {
	return func(s *settings) { s.jsonCaseSensitive = true }
}

// withTimeouts overrides request timeouts; zero fields keep their defaults.
func withTimeouts(t requestTimeouts) Option {
	return func(s *settings) {
		set := func(dst *time.Duration, v time.Duration) {
			if v > 0 {
				*dst = v
			}
		}
		set(&s.timeouts.ReadHeader, t.ReadHeader)
		set(&s.timeouts.Read, t.Read)
		set(&s.timeouts.Write, t.Write)
		set(&s.timeouts.Idle, t.Idle)
		set(&s.timeouts.Handler, t.Handler)
		set(&s.timeouts.Shutdown, t.Shutdown)
		if s.timeouts.Write <= s.timeouts.Handler {
			s.errs = append(s.errs, errors.New("dovela: the write timeout must be longer than the handler timeout"))
		}
	}
}

// minDocsAccessKeyLength is the minimum docs access key length.
const minDocsAccessKeyLength = 32

// withDocs enables the documentation UI and meta API under cfg.Prefix
// (default /_dovela), protected by cfg.AccessKey, by single sign-on
// (cfg.SignIn or WithDocsSignIn), or both. New fails when neither is set.
func withDocs(cfg docsConfig) Option {
	return func(s *settings) {
		// An empty key is checked in New, once WithDocsSignIn had its turn.
		if cfg.AccessKey != "" && len(cfg.AccessKey) < minDocsAccessKeyLength {
			s.errs = append(s.errs, fmt.Errorf("dovela: the docs access key must have at least %d characters", minDocsAccessKeyLength))
			return
		}
		if cfg.Prefix == "" {
			cfg.Prefix = "/_dovela"
		}
		cfg.Prefix = "/" + strings.Trim(cfg.Prefix, "/")
		if cfg.Prefix == "/" || strings.ContainsAny(cfg.Prefix, "{}* ") {
			s.errs = append(s.errs, fmt.Errorf("dovela: invalid docs prefix %q", cfg.Prefix))
			return
		}
		if cfg.Language != "" && !lang.Supported(cfg.Language) {
			s.errs = append(s.errs, fmt.Errorf("dovela: unsupported docs language %q (supported: en, es)", cfg.Language))
			return
		}
		s.docs = &cfg
	}
}

// WithSimulator enables endpoint simulations in the docs UI. Simulations run
// the real code inside a transaction that is always rolled back; they are only
// offered when the analyzer proved that every database access uses the request
// context (see the manifest's simulation section).
//
// An application with several databases adds one simulator for each (the
// Setup functions of the database integrations do it): a simulation begins a
// transaction in every one and rolls all of them back. Adding the same
// simulator twice has no effect.
func WithSimulator(sim Simulator) Option {
	return func(s *settings) {
		if sim == nil {
			s.errs = append(s.errs, errors.New("dovela: WithSimulator requires a simulator"))
			return
		}
		for _, have := range s.simulators {
			if sameSimulator(have, sim) {
				return
			}
		}
		s.simulators = append(s.simulators, sim)
	}
}

// sameSimulator reports whether a and b are equal, for simulators of a type
// that can be compared (the integrations' are).
func sameSimulator(a, b Simulator) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return a == b
}

// WithHealthCheck adds a readiness check reported by GET /readyz.
func WithHealthCheck(name string, check func(ctx context.Context) error) Option {
	return func(s *settings) {
		if name == "" || check == nil {
			s.errs = append(s.errs, errors.New("dovela: WithHealthCheck requires a name and a function"))
			return
		}
		s.health = append(s.health, healthCheck{name: name, fn: check, busy: new(atomic.Bool)})
	}
}

// withLanguage sets the language of the messages Dovela itself writes to API
// clients: problem titles, the details of its built-in errors (invalid_input,
// invalid_json, invalid_api_key, ...) and validation messages. Supported: "en"
// (the default) and "es". The messages of the application's own fault errors
// are never translated. The docs UI starts in this language unless
// docsConfig.Language says otherwise.
//
// Validation messages follow the language only in code generated by this
// version of Dovela or later; regenerate after upgrading.
func withLanguage(tag string) Option {
	return func(s *settings) {
		if !lang.Supported(tag) {
			s.errs = append(s.errs, fmt.Errorf("dovela: unsupported language %q (supported: en, es)", tag))
			return
		}
		s.language = tag
	}
}
