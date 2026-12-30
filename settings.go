package dovela

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/env"
	"github.com/LautaroTiamat/dovela/internal/lang"
)

// Settings are the standard settings of a Dovela service, read from
// environment variables by Run (or LoadSettings). Every variable is optional;
// the defaults are Dovela's own. Applications embed or include Settings in
// their configuration struct and add their own variables next to it.
//
// A non-zero value set in code before loading is kept while its variable is
// unset, so an application can change a default: Settings{Language: "es"}.
// A zero cannot replace a non-zero default this way (Go does not tell it apart
// from a field never set): set the variable, or the field after loading.
//
// Settings built in code without loading are not Dovela's defaults: their zero
// values turn off what the variables turn on (a zero rate limit disables it).
// Start from DefaultSettings instead.
//
// Settings are the only way to set these values. Options (With…) add what
// only code can give: a logger, a token verifier, a simulator, health checks,
// observers, transports, stores. Without Run, pass Settings.Options to New:
//
//	s := dovela.DefaultSettings()
//	s.APIKeys = []string{key}
//	srv, err := dovelagen.New(deps, append(s.Options(), dovela.WithLogger(log))...)
type Settings struct {
	// Name of the service, shown in logs and as the title of the docs.
	Name string `env:"APP_NAME"`
	// Version of the service, shown in logs.
	Version string `env:"APP_VERSION" default:"dev"`
	// Env is the environment: development, test or production. Production
	// turns off the docs by default and refuses unsafe settings.
	Env string `env:"APP_ENV" default:"development" oneof:"development|test|production"`
	// Language of Dovela's messages to API clients and of configuration
	// errors: en or es.
	Language string `env:"APP_LANGUAGE" default:"en" oneof:"en|es"`

	// HTTP configures the server and its protections (HTTP_*).
	HTTP HTTPSettings
	// APIKeys are the keys of endpoints with apikey security, comma separated,
	// at least 24 characters each. Several keys allow rotation. API_KEYS_FILE
	// may name a file instead.
	APIKeys []string `env:"API_KEYS" secret:"true"`
	Docs    DocsSettings
	Log     LogSettings
	// Breakers tune the circuit breakers of outbound ports, which dovela.json
	// turns on with resilience.breakers.
	Breakers BreakerSettings
	// Memory keeps the service within the memory it may use (MEMORY_*).
	Memory MemorySettings

	// APIKeysNamed are named API keys with scopes and an expiry: entries name|scope1 scope2|YYYY-MM-DD|key,
	// comma separated, where scopes and the date may be empty. The key works
	// through that date (UTC). API_KEYS_NAMED_FILE may name a file instead,
	// with an entry per line.
	APIKeysNamed []string `env:"API_KEYS_NAMED" secret:"true"`

	// APIKeysReload applies changes to the files of API_KEYS_FILE and
	// API_KEYS_NAMED_FILE without a restart: they
	// are checked at most this often, when a request presents a key. 0, the
	// default, reads them once at startup; otherwise at least 1s. Keys given
	// in the variables themselves cannot change while the service runs.
	APIKeysReload time.Duration `env:"API_KEYS_RELOAD" min:"0s"`
	// APIKeysFile and APIKeysNamedFile are the files that API_KEYS_FILE and
	// API_KEYS_NAMED_FILE name, which APIKeysReload watches. Loading also
	// fills APIKeys and APIKeysNamed from them.
	APIKeysFile      string `env:"API_KEYS_FILE"`
	APIKeysNamedFile string `env:"API_KEYS_NAMED_FILE"`
}

// HTTPSettings configure the HTTP server and its protections.
type HTTPSettings struct {
	// Port is the port the server listens on.
	Port int `env:"HTTP_PORT" default:"8080" min:"1" max:"65535"`
	// ReadHeaderTimeout, ReadTimeout, WriteTimeout and IdleTimeout bound
	// reading the headers, reading the whole request, writing the response
	// and keeping an idle connection open.
	ReadHeaderTimeout time.Duration `env:"HTTP_READ_HEADER_TIMEOUT" default:"5s" min:"1ms"`
	ReadTimeout       time.Duration `env:"HTTP_READ_TIMEOUT" default:"15s" min:"1ms"`
	WriteTimeout      time.Duration `env:"HTTP_WRITE_TIMEOUT" default:"35s" min:"1ms"`
	IdleTimeout       time.Duration `env:"HTTP_IDLE_TIMEOUT" default:"60s" min:"1ms"`
	// RequestTimeout bounds each request, database queries included. It must
	// be shorter than WriteTimeout.
	RequestTimeout time.Duration `env:"HTTP_REQUEST_TIMEOUT" default:"30s" min:"1ms"`
	// ShutdownTimeout is how long requests in flight may finish on shutdown.
	ShutdownTimeout time.Duration `env:"HTTP_SHUTDOWN_TIMEOUT" default:"20s" min:"1ms"`
	MaxBodyBytes    int64         `env:"HTTP_MAX_BODY_BYTES" default:"1048576" min:"1"`
	// MaxFileBytes caps the file that a handler answers with (dovela.File).
	// A larger file is not sent: the client gets 500 internal_error and the
	// log says why. Files are built in memory, so this also bounds the copy
	// that idempotency keys keep. 0, in Settings built by hand, is the
	// default.
	MaxFileBytes int64 `env:"HTTP_MAX_FILE_BYTES" default:"16777216" min:"1"`
	// TrustedProxies are the proxies (CIDRs or IPs) whose X-Forwarded-For is
	// trusted, comma separated; "unix" trusts the peers of a unix socket.
	TrustedProxies []string `env:"HTTP_TRUSTED_PROXIES"`
	// CORSOrigins are the browser origins allowed to call the API, comma separated.
	CORSOrigins []string `env:"HTTP_CORS_ORIGINS"`
	// RateLimitRPS and RateLimitBurst limit requests per client IP (0 turns it off).
	RateLimitRPS   float64 `env:"HTTP_RATE_LIMIT_RPS" default:"20" min:"0"`
	RateLimitBurst int     `env:"HTTP_RATE_LIMIT_BURST" default:"40" min:"0"`
	// CallerRateLimitRPS and CallerRateLimitBurst limit requests per
	// authenticated caller, whatever their IP (0 turns it off).
	CallerRateLimitRPS   float64 `env:"HTTP_CALLER_RATE_LIMIT_RPS" default:"0" min:"0"`
	CallerRateLimitBurst int     `env:"HTTP_CALLER_RATE_LIMIT_BURST" default:"0" min:"0"`
	// RateLimitIPv6Prefix is the size, in bits, of the IPv6 block that the
	// limits by address count as one client. Lower it to 56 or 48 where
	// providers give such blocks to each subscriber. 0, in Settings built by
	// hand, is the default.
	RateLimitIPv6Prefix int `env:"HTTP_RATE_LIMIT_IPV6_PREFIX" default:"64" min:"48" max:"64"`
	// EndpointRateLimits turns the limits that endpoints declare with
	// //dovela:ratelimit on (nil or true) or off, for test environments.
	EndpointRateLimits *bool `env:"HTTP_ENDPOINT_RATE_LIMITS"`
	// MaxInFlight caps the API requests handled at once (0 turns it off); a
	// request over the cap waits up to QueueTimeout, then gets 503 overloaded.
	MaxInFlight  int           `env:"HTTP_MAX_IN_FLIGHT" default:"0" min:"0"`
	QueueTimeout time.Duration `env:"HTTP_QUEUE_TIMEOUT" default:"100ms" min:"0s"`
	// MaxInFlightPerClient caps the API requests of one client handled at
	// once, on each replica (0 turns it off). A client is the authenticated
	// caller, or the client address without one. A request over the cap gets
	// 429 rate_limited at once, without a queue. Event streams and
	// WebSockets are not counted: they have MaxStreamsPerClient.
	MaxInFlightPerClient int `env:"HTTP_MAX_IN_FLIGHT_PER_CLIENT" default:"0" min:"0"`
	// MaxStreams caps the event streams open at once, and MaxStreamsPerClient
	// those of each authenticated caller, or client IP without one (0 turns
	// them off). Over them a client gets 503 overloaded or 429
	// too_many_streams.
	MaxStreams          int `env:"HTTP_MAX_STREAMS" default:"1000" min:"0"`
	MaxStreamsPerClient int `env:"HTTP_MAX_STREAMS_PER_CLIENT" default:"100" min:"0"`
	// StreamMaxDuration ends each event stream after about that long, and the
	// client connects again (0 turns it off). StreamHeartbeat is how often
	// something is sent when there are no events, so that nothing in between
	// closes the connection; it must be shorter than the idle timeout of any
	// proxy.
	StreamMaxDuration time.Duration `env:"HTTP_STREAM_MAX_DURATION" default:"1h" min:"0s"`
	StreamHeartbeat   time.Duration `env:"HTTP_STREAM_HEARTBEAT" default:"15s" min:"1s"`
	// Idempotency turns on Idempotency-Key support for POST and PATCH
	// (dovela.WithIdempotency), in memory unless an integration such as
	// contrib/redisdovela shares it; IdempotencyTTL is how long responses
	// are replayed.
	Idempotency    bool          `env:"HTTP_IDEMPOTENCY"`
	IdempotencyTTL time.Duration `env:"HTTP_IDEMPOTENCY_TTL" default:"24h" min:"1s"`
	// AllowedHosts are the Host values the server answers, comma separated
	// (others get 421). Empty, any host.
	AllowedHosts []string `env:"HTTP_ALLOWED_HOSTS"`
	// TLSCertFile and TLSKeyFile are PEM files: set both to serve HTTPS
	// (Server.ListenAndServe, Server.Serve). Renewed files are picked up
	// without a restart.
	TLSCertFile string `env:"HTTP_TLS_CERT_FILE"`
	TLSKeyFile  string `env:"HTTP_TLS_KEY_FILE"`
	// MaxConnections caps the open connections. 0: with the memory guard
	// and a memory limit, one per 2 MiB of the limit (at least 32);
	// otherwise no cap.
	MaxConnections int `env:"HTTP_MAX_CONNECTIONS" default:"0" min:"0"`
	// BodyMemory bounds the bytes of the request bodies read at once: a
	// request over it waits up to QueueTimeout for room, then gets 503
	// overloaded. 0: with the memory guard and a memory limit, an eighth of
	// the limit (at least MaxBodyBytes); otherwise no bound. It must be at
	// least MaxBodyBytes.
	BodyMemory int64 `env:"HTTP_BODY_MEMORY" default:"0" min:"0"`
	// SocketBuffer is the size, in bytes, of the receive and send buffers
	// the operating system keeps for each connection. 0: with the memory
	// guard and a memory limit, 64 KiB; otherwise the system's, which grow
	// to several MiB per connection. At least 4096.
	SocketBuffer int `env:"HTTP_SOCKET_BUFFER" default:"0" min:"0"`
	// CORSOriginPatterns allow the browser origins of every direct subdomain
	// of a domain, comma separated: "https://*.example.com" allows
	// https://app.example.com, and not https://example.com,
	// https://a.b.example.com or another scheme or port. Each entry is
	// scheme://*.domain, with an optional port. Every subdomain is trusted,
	// so a pattern never grants what needs an origin listed by name in
	// CORSOrigins (see docs/SECURITY.md).
	CORSOriginPatterns []string `env:"HTTP_CORS_ORIGIN_PATTERNS"`
	// CORSMaxAge is how long browsers may reuse the answer to a preflight
	// (Access-Control-Max-Age), from 1s to 24h. It is read only with
	// CORSOrigins or CORSOriginPatterns. 0, in Settings built by hand, is
	// the default.
	CORSMaxAge time.Duration `env:"HTTP_CORS_MAX_AGE" default:"10m"`
	// CORSPrivateNetwork answers the preflights of Private Network Access
	// (Access-Control-Request-Private-Network) with
	// Access-Control-Allow-Private-Network, for origins that CORSOrigins
	// lists by name only.
	CORSPrivateNetwork bool `env:"HTTP_CORS_PRIVATE_NETWORK"`
	// MaxHeaderBytes is the largest size of the headers of a request, from
	// 4096 to 262144. A value over the default lowers the automatic cap on
	// connections, and needs a cap on them (see docs/RESILIENCE.md). 0, in
	// Settings built by hand, is the default.
	MaxHeaderBytes int `env:"HTTP_MAX_HEADER_BYTES" default:"32768" min:"4096" max:"262144"`
	// H2MaxConcurrentStreams is how many requests one HTTP/2 connection
	// carries at once, from 1 to 250. A value over the default needs a cap
	// on connections, like MaxHeaderBytes. 0, in Settings built by hand, is
	// the default.
	H2MaxConcurrentStreams int `env:"HTTP_H2_MAX_CONCURRENT_STREAMS" default:"100" min:"1" max:"250"`
	// H2C serves HTTP/2 without TLS (prior knowledge) next to HTTP/1.1, for
	// a proxy in front that speaks it. It has no effect with TLSCertFile.
	H2C bool `env:"HTTP_H2C"`
	// ClientIPHeader is the header of the trusted proxies that names the
	// client: X-Forwarded-For (the default), X-Real-IP or Forwarded
	// (RFC 7239). The other two are then ignored. It is read only with
	// TrustedProxies.
	ClientIPHeader string `env:"HTTP_CLIENT_IP_HEADER" default:"X-Forwarded-For"`
	// TLSClientCAFile is a PEM file with the authorities of client
	// certificates. With it the server asks clients for a certificate and
	// verifies the one they present. It needs TLSCertFile and TLSKeyFile.
	TLSClientCAFile string `env:"HTTP_TLS_CLIENT_CA_FILE"`
	// TLSClientAuth is "required" (also when empty): every request but the
	// health checks needs a verified client certificate; or "optional": the
	// application decides with ClientCertificate. It is read only with
	// TLSClientCAFile.
	TLSClientAuth string `env:"HTTP_TLS_CLIENT_AUTH"`
	// TLSClientCAReload applies changes to the file of TLSClientCAFile
	// without a restart: it is checked at most this often. 0, the default,
	// reads it once at startup; otherwise at least 1s. It is read only with
	// TLSClientCAFile.
	TLSClientCAReload time.Duration `env:"HTTP_TLS_CLIENT_CA_RELOAD"`
	// IdempotencyMaxBytes is the largest response body stored for the
	// retries of an Idempotency-Key, from 1024 to 16777216. A larger
	// response is sent and not stored. A value over the default needs a
	// body budget (BodyMemory) of twice its size. It is read only with
	// idempotency on. 0, in Settings built by hand, is the default.
	IdempotencyMaxBytes int64 `env:"HTTP_IDEMPOTENCY_MAX_BYTES" default:"1048576"`
	// ReadyTimeout bounds the readiness checks of one run, and ReadyCache is
	// how long /readyz reuses their results. 0, in Settings built by hand,
	// are the defaults.
	ReadyTimeout time.Duration `env:"HTTP_READY_TIMEOUT" default:"3s" min:"100ms" max:"5m"`
	ReadyCache   time.Duration `env:"HTTP_READY_CACHE" default:"1s" min:"100ms" max:"1m"`
	// ConnectionsDrainAt is a percentage of the cap on connections
	// (MaxConnections, or the automatic one), from 50 to 99. From that many
	// open connections on, the server closes the ones that nobody has used
	// for over a second and, if that is not enough, ends HTTP/1.1
	// connections after a response (Connection: close), so that the cap,
	// where a connection is closed whatever its client is about to do, is
	// reached less often. HTTP/2 connections are never told to end, and
	// connections that carry event streams or WebSockets are not counted.
	// 0, the default, turns it off.
	ConnectionsDrainAt int `env:"HTTP_CONNECTIONS_DRAIN_AT" default:"0" min:"0" max:"99"`
	// MaxResponseBytes caps the JSON body of a response, at least 65536. A
	// larger one is not sent: the client gets 500 internal_error, after the
	// handler ran, and the log says why. Files have MaxFileBytes; event
	// streams and what a handler writes by itself are not capped. 0, the
	// default, is no cap.
	MaxResponseBytes int64 `env:"HTTP_MAX_RESPONSE_BYTES" default:"0" min:"0"`
	// ResponseBudget makes a JSON body over 64 KiB take room in the budget of
	// BodyMemory while it is written: with no room within QueueTimeout
	// (which applies here also without MaxInFlight) the client gets 503
	// overloaded, after the handler ran. Without a body budget it has no
	// effect.
	ResponseBudget bool `env:"HTTP_RESPONSE_BUDGET"`
	// Compression sends JSON bodies and problem documents compressed with
	// gzip to the clients that accept it, except in answer to requests with
	// a credential that a browser attaches by itself (see docs/SECURITY.md).
	// A response with a strong ETag, a digest of its bytes or Cache-Control:
	// no-transform is sent as it is.
	Compression bool `env:"HTTP_COMPRESSION"`
	// CompressionMinBytes is the smallest body that is compressed, from 256
	// to 1048576. It is read only with Compression. 0, in Settings built by
	// hand, is the default.
	CompressionMinBytes int `env:"HTTP_COMPRESSION_MIN_BYTES" default:"1024"`
	// StreamRecheck is how often an open event stream or WebSocket checks its
	// API key or token again, from 1s to 5m. One that stopped being valid ends
	// its open streams within this time and a tenth, what the check takes, and
	// one second more for a write in progress. The caches of what checks it come
	// on top: OIDC_INTROSPECTION_CACHE, REDIS_APIKEY_REFRESH. With token
	// introspection, each check of a token that is not in its cache is a call
	// to the provider. 0, in Settings built by hand, is the default.
	StreamRecheck time.Duration `env:"HTTP_STREAM_RECHECK" default:"30s" min:"1s" max:"5m"`
	// StreamWriteTimeout is how long the client of an event stream or a
	// WebSocket may take to read what is sent, or to answer a ping, before it
	// is disconnected, from 1s to 2m. 0, in Settings built by hand, is the
	// default.
	StreamWriteTimeout time.Duration `env:"HTTP_STREAM_WRITE_TIMEOUT" default:"15s" min:"1s" max:"2m"`
	// StreamPendingBytes is how much may wait for the client of an event
	// stream or a WebSocket to read it before its events wait too, from 4096
	// to 1048576. A larger event is still sent. A value over the default needs
	// MaxStreams, and a memory limit that covers it (see docs/RESILIENCE.md).
	// 0, in Settings built by hand, is the default.
	StreamPendingBytes int `env:"HTTP_STREAM_PENDING_BYTES" default:"65536" min:"4096" max:"1048576"`
}

// MemorySettings keep the service within the memory it may use, so that a
// burst of large requests gets 503 overloaded instead of the process being
// killed for lack of memory (see docs/RESILIENCE.md).
type MemorySettings struct {
	// Guard, on by default, shares the limit among the Go runtime (75 %,
	// unless GOMEMLIMIT is set), the connections and their buffers, and the
	// request bodies, and refuses new requests with 503 overloaded while
	// the memory in use is over 90 % of it. Without a limit it does nothing.
	Guard bool `env:"MEMORY_GUARD" default:"true"`
	// Limit is the memory the service may use, in bytes. 0, the default,
	// takes the limit of its container (cgroup), if it has one. At least
	// 16 MiB.
	Limit int64 `env:"MEMORY_LIMIT" default:"0" min:"0"`
}

// BreakerSettings tune the circuit breakers of outbound ports.
type BreakerSettings struct {
	// Enabled turns the breakers on or off; unset, they are on.
	Enabled       *bool         `env:"BREAKER_ENABLED"`
	FailureRatio  float64       `env:"BREAKER_FAILURE_RATIO" default:"0.5" min:"0.01" max:"1"`
	MinCalls      int           `env:"BREAKER_MIN_CALLS" default:"20" min:"1"`
	Window        time.Duration `env:"BREAKER_WINDOW" default:"10s" min:"1s"`
	OpenFor       time.Duration `env:"BREAKER_OPEN_FOR" default:"15s" min:"1s"`
	HalfOpenCalls int           `env:"BREAKER_HALF_OPEN_CALLS" default:"3" min:"1"`
	// Ports gives some ports values of their own: entries separated by commas,
	// each the name of a port and what changes for it, as in
	// "Payments failure_ratio=0.3 open_for=10s, Mailer enabled=false". The
	// keys are enabled, failure_ratio, min_calls, window, open_for and
	// half_open_calls, with the bounds of the variables above; one that is not
	// given has their value. At most 64 entries.
	Ports string `env:"BREAKER_PORTS"`
}

// DocsSettings configure the docs UI.
type DocsSettings struct {
	// Enabled turns on the docs; unset, they are on except in production.
	Enabled *bool `env:"DOCS_ENABLED"`
	// Prefix is the path the docs are served under. Routes of the
	// application under it are refused.
	Prefix string `env:"DOCS_PREFIX" default:"/_dovela"`
	// AccessKey signs in to the docs (32 characters or more).
	// DOCS_ACCESS_KEY_FILE may name a file instead.
	AccessKey string `env:"DOCS_ACCESS_KEY" secret:"true"`
	// Simulation allows simulations; unset, they are on except in production.
	// They need a dovela.Simulator, such as the one gormdovela adds.
	Simulation *bool `env:"DOCS_SIMULATION"`
	// InsecureCookie drops the Secure flag of the session cookie, for plain
	// HTTP during local development only.
	InsecureCookie bool `env:"DOCS_INSECURE_COOKIE"`
	// Language the docs open in (en or es); unset, the service language.
	Language string `env:"DOCS_LANGUAGE" oneof:"|en|es"`
	// ReadRoles lists the roles that may read the docs with single sign-on,
	// comma separated; * lets every account of the
	// provider read them. Required with single sign-on (DOCS_OIDC_CLIENT_ID
	// of contrib/oidcdovela).
	ReadRoles []string `env:"DOCS_READ_ROLES"`
	// SendRoles and SimulateRoles list the roles allowed to send live
	// requests and to run simulations from the docs, comma separated.
	// Unset, every signed-in reader may. Roles come
	// from single sign-on (the DOCS_OIDC_* variables of contrib/oidcdovela);
	// sessions opened with DOCS_ACCESS_KEY hold none.
	SendRoles     []string `env:"DOCS_SEND_ROLES"`
	SimulateRoles []string `env:"DOCS_SIMULATE_ROLES"`
	// SimulateAsRoles list the roles allowed to choose the caller that a
	// simulation runs as (its subject, scopes and claims), comma separated.
	// Unset, nobody may, unlike SimulateRoles. * lets every single sign-on
	// reader who may simulate. A session opened with DOCS_ACCESS_KEY never
	// may. A reader who may can read the data of any subject through
	// simulations: see docs/SECURITY.md.
	SimulateAsRoles []string `env:"DOCS_SIMULATE_AS_ROLES"`
	// DeadLetterRoles list the roles allowed to see and manage the dead
	// letters (dovela.WithDeadLetters), comma separated. Unset, every
	// signed-in reader may.
	DeadLetterRoles []string `env:"DOCS_DEAD_LETTER_ROLES"`
	// TaskRoles list the roles allowed to see, run and pause the scheduled
	// tasks (dovela.WithTasks), comma separated. Unset, every signed-in
	// reader may.
	TaskRoles []string `env:"DOCS_TASK_ROLES"`
}

// LogSettings configure the structured logger.
type LogSettings struct {
	// Level is the lowest level logged, and Format json or text.
	Level  string `env:"LOG_LEVEL" default:"info" oneof:"debug|info|warn|error"`
	Format string `env:"LOG_FORMAT" default:"json" oneof:"json|text"`
	// Audit turns on the audit log (see AuditEvent).
	Audit bool `env:"AUDIT_LOG"`
	// AuditUserAgent adds the client's User-Agent to the audit records
	// (AuditEvent.UserAgent). It is off by default: a User-Agent can help
	// identify a person's device, which privacy laws may cover.
	AuditUserAgent bool `env:"AUDIT_USER_AGENT"`
}

// DefaultSettings returns the settings of a service with no variable set:
// Dovela's defaults (20 requests per second per client, the timeouts, the
// docs on outside production…). Use it to build Settings in code, such as in
// tests and tools, and change what you need.
func DefaultSettings() Settings {
	var s Settings
	none := func(string) (string, bool) { return "", false }
	if err := env.Load(&s, env.WithLookup(none)); err != nil {
		panic("dovela: the defaults of Settings are invalid: " + err.Error()) // a bug in Dovela
	}
	return s
}

// LoadSettings reads the settings from the environment and checks them.
// Run does this itself.
func LoadSettings() (Settings, error) {
	var s Settings
	language, _ := os.LookupEnv("APP_LANGUAGE")
	if err := env.Load(&s, env.WithLanguage(strings.TrimSpace(language))); err != nil {
		return Settings{}, err
	}
	if err := s.check(); err != nil {
		return Settings{}, err
	}
	return s, nil
}

// Production reports whether the service runs in production.
func (s Settings) Production() bool { return s.Env == "production" }

// DocsEnabled reports whether the docs are on.
func (s Settings) DocsEnabled() bool {
	if s.Docs.Enabled != nil {
		return *s.Docs.Enabled
	}
	return !s.Production()
}

// SimulationEnabled reports whether the docs offer simulations.
func (s Settings) SimulationEnabled() bool {
	if !s.DocsEnabled() {
		return false
	}
	if s.Docs.Simulation != nil {
		return *s.Docs.Simulation
	}
	return !s.Production()
}

// Addr is the address the server listens on (":8080").
func (s Settings) Addr() string { return net.JoinHostPort("", strconv.Itoa(s.HTTP.Port)) }

// Logger returns a logger that writes to w with the configured level and
// format, tagging every record with the service name, version and environment.
func (s Settings) Logger(w io.Writer) *slog.Logger {
	opts := &slog.HandlerOptions{Level: logLevel(s.Log.Level)}
	var h slog.Handler
	if s.Log.Format == "text" {
		h = slog.NewTextHandler(w, opts)
	} else {
		h = slog.NewJSONHandler(w, opts)
	}
	var attrs []any
	if s.Name != "" {
		attrs = append(attrs, "service", s.Name)
	}
	if s.Version != "" {
		attrs = append(attrs, "version", s.Version)
	}
	if s.Env != "" {
		attrs = append(attrs, "env", s.Env)
	}
	return slog.New(h).With(attrs...)
}

func logLevel(l string) slog.Level {
	switch l {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	return slog.LevelInfo
}

// Options returns the options these settings describe: timeouts, limits,
// API keys, trusted proxies, CORS, language and the docs. New applies the
// same rules as Run (production refuses simulations, debug logs…), so
// settings built in code are checked too, and it checks each value again
// (key lengths, origins, proxies).
func (s Settings) Options() []Option {
	h := s.HTTP
	opts := []Option{
		func(o *settings) {
			o.production = s.Production()
			if err := s.check(); err != nil {
				o.errs = append(o.errs, err)
			}
		},
		withTimeouts(requestTimeouts{
			ReadHeader: h.ReadHeaderTimeout, Read: h.ReadTimeout, Write: h.WriteTimeout,
			Idle: h.IdleTimeout, Handler: h.RequestTimeout, Shutdown: h.ShutdownTimeout,
		}),
		withMaxBodyBytes(h.MaxBodyBytes),
		withRateLimit(h.RateLimitRPS, h.RateLimitBurst),
		withBreakers(breakerConfig{
			Disabled: s.Breakers.Enabled != nil && !*s.Breakers.Enabled, FailureRatio: s.Breakers.FailureRatio,
			MinCalls: s.Breakers.MinCalls, Window: s.Breakers.Window, OpenFor: s.Breakers.OpenFor, HalfOpenCalls: s.Breakers.HalfOpenCalls,
		}),
		withBreakerPorts(s.Breakers.Ports),
	}
	if h.MaxFileBytes > 0 { // 0: settings built by hand before the field existed
		opts = append(opts, withMaxFileBytes(h.MaxFileBytes))
	}
	if h.CallerRateLimitRPS > 0 {
		opts = append(opts, withCallerRateLimit(h.CallerRateLimitRPS, h.CallerRateLimitBurst))
	}
	if h.RateLimitIPv6Prefix != 0 { // 0: settings built by hand
		opts = append(opts, withClientPrefix(h.RateLimitIPv6Prefix))
	}
	if h.EndpointRateLimits != nil {
		opts = append(opts, withEndpointRateLimits(*h.EndpointRateLimits))
	}
	if h.MaxInFlight > 0 {
		opts = append(opts, withMaxInFlight(h.MaxInFlight, h.QueueTimeout))
	}
	if h.MaxInFlightPerClient > 0 {
		opts = append(opts, withMaxInFlightPerClient(h.MaxInFlightPerClient))
	}
	if h.StreamHeartbeat > 0 { // else the settings were built without defaults
		opts = append(opts, withStreams(h.MaxStreams, h.MaxStreamsPerClient, h.StreamMaxDuration, h.StreamHeartbeat))
	}
	if h.Idempotency {
		opts = append(opts, WithIdempotency(nil, h.IdempotencyTTL))
	}
	if s.Language != "" {
		opts = append(opts, withLanguage(s.Language))
	}
	if len(s.APIKeys) > 0 {
		opts = append(opts, withAPIKeys(s.APIKeys...))
	}
	if len(s.APIKeysNamed) > 0 {
		opts = append(opts, withNamedKeySpecs(s.APIKeysNamed))
	}
	if s.APIKeysReload > 0 {
		if s.APIKeysFile != "" || s.APIKeysNamedFile != "" {
			opts = append(opts, withAPIKeyFiles(s.APIKeysFile, s.APIKeysNamedFile, s.APIKeysReload))
		} else {
			opts = append(opts, func(o *settings) { o.keyReloadUnused = true })
		}
	}
	if s.Log.Audit {
		opts = append(opts, withAudit())
	}
	if s.Log.AuditUserAgent {
		opts = append(opts, func(o *settings) { o.auditUserAgent = true })
	}
	if len(h.AllowedHosts) > 0 {
		opts = append(opts, withAllowedHosts(h.AllowedHosts...))
	}
	if h.TLSCertFile != "" || h.TLSKeyFile != "" {
		opts = append(opts, withTLS(h.TLSCertFile, h.TLSKeyFile))
	}
	if h.MaxConnections > 0 {
		opts = append(opts, withMaxConnections(h.MaxConnections))
	}
	opts = append(opts, withMemory(memoryConfig{guard: s.Memory.Guard, limit: s.Memory.Limit, bodyMemory: h.BodyMemory, socketBuffer: h.SocketBuffer}))
	if len(h.TrustedProxies) > 0 {
		opts = append(opts, withTrustedProxies(h.TrustedProxies...))
	}
	if len(h.CORSOrigins) > 0 {
		opts = append(opts, withCORS(h.CORSOrigins...))
	}
	opts = append(opts, h.runtimeOptions()...)
	opts = append(opts, h.responseOptions()...)
	if s.DocsEnabled() {
		language := s.Docs.Language
		if language == "" {
			language = s.Language
		}
		opts = append(opts, withDocs(docsConfig{
			AccessKey: s.Docs.AccessKey, Prefix: s.Docs.Prefix, Title: s.Name, InsecureCookie: s.Docs.InsecureCookie, Language: language,
			SendRoles: s.Docs.SendRoles, SimulateRoles: s.Docs.SimulateRoles, ReadRoles: s.Docs.ReadRoles,
			DeadLetterRoles: s.Docs.DeadLetterRoles, TaskRoles: s.Docs.TaskRoles, SimulateAsRoles: s.Docs.SimulateAsRoles,
		}))
	}
	return opts
}

// check applies the rules that involve several settings, and the stricter
// rules of production.
func (s Settings) check() error {
	m := settingsMessages[lang.English]
	if t, ok := settingsMessages[s.Language]; ok {
		m = t
	}
	var errs []error
	add := func(key string, a ...any) { errs = append(errs, fmt.Errorf(m[key], a...)) }
	if !slices.Contains([]string{"development", "test", "production"}, s.Env) {
		add("env", s.Env)
	}
	if s.HTTP.RequestTimeout >= s.HTTP.WriteTimeout {
		add("timeouts", s.HTTP.RequestTimeout, s.HTTP.WriteTimeout)
	}
	if s.HTTP.RateLimitRPS > 0 && s.HTTP.RateLimitBurst < 1 {
		add("burst")
	}
	if s.HTTP.CallerRateLimitRPS > 0 && s.HTTP.CallerRateLimitBurst < 1 {
		add("callerBurst")
	}
	if s.HTTP.MaxInFlight > 0 && s.HTTP.QueueTimeout >= s.HTTP.RequestTimeout {
		add("queue", s.HTTP.QueueTimeout, s.HTTP.RequestTimeout)
	}
	if s.DocsEnabled() && s.Docs.AccessKey != "" && slices.Contains(s.APIKeys, s.Docs.AccessKey) {
		add("sameKey")
	}
	if s.APIKeysReload != 0 && s.APIKeysReload < minKeyRefresh {
		add("keyReload")
	}
	if s.HTTP.BodyMemory > 0 && s.HTTP.BodyMemory < s.HTTP.MaxBodyBytes {
		add("bodyMemory", s.HTTP.BodyMemory, s.HTTP.MaxBodyBytes)
	}
	if s.HTTP.SocketBuffer > 0 && s.HTTP.SocketBuffer < memMinSocket {
		add("socketBuffer")
	}
	if s.Memory.Limit > 0 && s.Memory.Limit < memMinLimit {
		add("memoryLimit")
	}
	errs = append(errs, s.checkHardening()...)
	errs = append(errs, s.checkRuntime()...)
	errs = append(errs, s.checkResponses()...)
	errs = append(errs, s.checkBreakerPorts()...)
	if s.Production() {
		if s.SimulationEnabled() {
			add("prodSimulation")
		}
		if s.DocsEnabled() && s.Docs.InsecureCookie {
			add("prodCookie")
		}
		if s.Log.Level == "debug" {
			add("prodDebug")
		}
		if slices.Contains(s.HTTP.CORSOrigins, "*") {
			add("prodCORS")
		}
	}
	return errors.Join(errs...)
}

var settingsMessages = map[string]map[string]string{
	lang.English: {
		"env":            "APP_ENV must be development, test or production, not %q",
		"timeouts":       "HTTP_REQUEST_TIMEOUT (%s) must be shorter than HTTP_WRITE_TIMEOUT (%s)",
		"sameKey":        "DOCS_ACCESS_KEY must differ from every key in API_KEYS",
		"prodSimulation": "DOCS_SIMULATION must be false in production: simulations open transactions against the real database",
		"prodCookie":     "DOCS_INSECURE_COOKIE must be false in production",
		"prodDebug":      "LOG_LEVEL cannot be debug in production",
		"prodCORS":       "HTTP_CORS_ORIGINS cannot be * in production: list the origins",
		"burst":          "HTTP_RATE_LIMIT_BURST must be 1 or more when HTTP_RATE_LIMIT_RPS is set",
		"callerBurst":    "HTTP_CALLER_RATE_LIMIT_BURST must be 1 or more when HTTP_CALLER_RATE_LIMIT_RPS is set",
		"queue":          "HTTP_QUEUE_TIMEOUT (%s) must be shorter than HTTP_REQUEST_TIMEOUT (%s)",
		"keyReload":      "API_KEYS_RELOAD must be 0 (off) or at least 1s",
		"bodyMemory":     "HTTP_BODY_MEMORY (%d) must be 0 (automatic) or at least HTTP_MAX_BODY_BYTES (%d): the largest body would never fit",
		"socketBuffer":   "HTTP_SOCKET_BUFFER must be 0 (automatic) or at least 4096",
		"memoryLimit":    "MEMORY_LIMIT must be 0 (the limit of the container) or at least 16777216 (16 MiB)",
	},
	lang.Spanish: {
		"env":            "APP_ENV debe ser development, test o production, no %q",
		"timeouts":       "HTTP_REQUEST_TIMEOUT (%s) debe ser menor que HTTP_WRITE_TIMEOUT (%s)",
		"sameKey":        "DOCS_ACCESS_KEY no puede ser igual a una de las claves de API_KEYS",
		"prodSimulation": "en producción DOCS_SIMULATION debe ser false: la simulación abre transacciones contra la base real",
		"prodCookie":     "en producción DOCS_INSECURE_COOKIE debe ser false",
		"prodDebug":      "en producción LOG_LEVEL no puede ser debug",
		"prodCORS":       "en producción HTTP_CORS_ORIGINS no admite *: listar los orígenes",
		"burst":          "HTTP_RATE_LIMIT_BURST debe ser 1 o más cuando HTTP_RATE_LIMIT_RPS está definido",
		"callerBurst":    "HTTP_CALLER_RATE_LIMIT_BURST debe ser 1 o más cuando HTTP_CALLER_RATE_LIMIT_RPS está definido",
		"queue":          "HTTP_QUEUE_TIMEOUT (%s) debe ser menor que HTTP_REQUEST_TIMEOUT (%s)",
		"keyReload":      "API_KEYS_RELOAD debe ser 0 (apagado) o al menos 1s",
		"bodyMemory":     "HTTP_BODY_MEMORY (%d) debe ser 0 (automático) o al menos HTTP_MAX_BODY_BYTES (%d): el cuerpo más grande nunca entraría",
		"socketBuffer":   "HTTP_SOCKET_BUFFER debe ser 0 (automático) o al menos 4096",
		"memoryLimit":    "MEMORY_LIMIT debe ser 0 (el límite del contenedor) o al menos 16777216 (16 MiB)",
	},
}
