// Package grpcdovela serves the operations of a Dovela application over gRPC,
// next to HTTP, with no generated code and no .proto file to maintain: the
// contract is built at startup from the operations (dovela.Server.Operations)
// and every call runs the operation through Server.Invoke, so it goes through
// the same authentication, rate limits, load shedding, validation, traces,
// metrics and logs as an HTTP request.
//
// It is off until GRPC_PORT is set:
//
//	GRPC_PORT=9090
//	GRPC_TLS_CERT_FILE=/run/secrets/grpc.crt
//	GRPC_TLS_KEY_FILE=/run/secrets/grpc.key
//
// Call Setup in the start function:
//
//	func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
//		if _, err := grpcdovela.Setup(svc, c.GRPC); err != nil {
//			return nil, err
//		}
//		...
//
// The service, its messages and the mapping of statuses to gRPC codes are
// described in docs/TRANSPORTS.md. Clients get the contract with server
// reflection (on in development unless GRPC_REFLECTION says otherwise)
// or as a .proto file (Proto). The standard health service
// (grpc.health.v1.Health) answers with the readiness checks.
//
// The certificate files are read again when they change (checked at most
// every 10 seconds), so a renewed certificate is served without a restart.
// The file of GRPC_CLIENT_CA_FILE is read once, unless GRPC_CLIENT_CA_RELOAD
// says how often to check it.
//
// Operations that take an upload or answer with a file are left out of the
// contract unless GRPC_FILES publishes them, as streaming methods: the file
// travels in parts, read and written under the limits and the memory budget
// of HTTP bodies. Operations that send a stream of events are left out too
// unless GRPC_EVENTS publishes them, as server-streaming methods with the
// limits of the streams over HTTP. WebSockets are always left out.
package grpcdovela

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	healthgrpc "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"
	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	reflectionv1alpha "google.golang.org/grpc/reflection/grpc_reflection_v1alpha"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/LautaroTiamat/dovela"
)

// Settings configure the gRPC transport. They are read from the environment
// (see package dovela/env) with the rest of the configuration. Everything is
// off while Port is 0.
type Settings struct {
	// Port to listen on; 0 turns gRPC off.
	Port int `env:"GRPC_PORT" default:"0" min:"0" max:"65535"`
	// Package is the protobuf package of the contract. Empty means the
	// application's name and major version ("bookstore.v1").
	Package string `env:"GRPC_PACKAGE"`
	// Service is the name of the service. Empty means the application's
	// name followed by Service ("BookstoreService").
	Service string `env:"GRPC_SERVICE"`
	// TLSCertFile and TLSKeyFile are the PEM certificate and key of the
	// server. Required in production unless Plaintext is set (or Setup gets
	// WithTLSConfig). They are read again when they change; ClientCAFile
	// is read once, unless ClientCAReload is set.
	TLSCertFile string `env:"GRPC_TLS_CERT_FILE"`
	TLSKeyFile  string `env:"GRPC_TLS_KEY_FILE"`
	// ClientCAFile is a PEM file with the authorities of client
	// certificates: when set, clients must present one (mutual TLS).
	ClientCAFile string `env:"GRPC_CLIENT_CA_FILE"`
	// Plaintext allows serving without TLS in production, behind a proxy or
	// a service mesh that terminates it.
	Plaintext bool `env:"GRPC_PLAINTEXT"`
	// Reflection turns server reflection on or off. It lists every operation
	// and schema to anyone who can connect. Unset means on in development
	// (APP_ENV=development) only: Setup decides; New takes unset as off.
	Reflection *bool `env:"GRPC_REFLECTION"`
	// MaxMessageBytes bounds the size of a request message. The default is
	// the default HTTP body limit (HTTP_MAX_BODY_BYTES).
	MaxMessageBytes int `env:"GRPC_MAX_MESSAGE_BYTES" default:"1048576" min:"1"`
	// MaxMessageElements bounds the fields, list elements and map entries of
	// a request, nested messages included. Requests are decoded before
	// authentication, and an element of a few bytes on the wire takes a few
	// hundred in memory: the bound keeps that work small.
	MaxMessageElements int `env:"GRPC_MAX_MESSAGE_ELEMENTS" default:"100000" min:"1"`
	// DecodeMemoryBytes bounds the memory of the requests being decoded
	// before authentication. Requests are decoded a few at a time: as many as
	// fit in this budget at MaxMessageElements each (about 256 bytes per
	// element in memory), at least one and at most max(4, GOMAXPROCS).
	DecodeMemoryBytes int64 `env:"GRPC_DECODE_MEMORY_BYTES" default:"268435456" min:"1"`
	// MaxConcurrentStreams bounds the calls in progress on one connection.
	MaxConcurrentStreams int `env:"GRPC_MAX_CONCURRENT_STREAMS" default:"100" min:"1"`
	// ReadTimeout bounds the time a call takes to send its whole message,
	// which is read before authentication.
	ReadTimeout time.Duration `env:"GRPC_READ_TIMEOUT" default:"15s" min:"1ms"`
	// ClientCAReload applies changes to the file of GRPC_CLIENT_CA_FILE without
	// a restart: the file is checked at most this often, when a client connects.
	// 0, the default, reads it once at startup; otherwise at least 1s. With the
	// reload on, the file must be one that every reload accepts, at startup
	// too: a regular file of at most 1 MiB in which every certificate parses.
	//
	// A connection that is already open is not checked again: with the reload
	// on, connections are closed after an hour, to which gRPC adds up to 10 %,
	// and their calls get 30 seconds to end. A removed authority therefore
	// stops being usable after the interval plus 66 minutes and 30 seconds, at
	// most. That bound is a keepalive parameter (MaxConnectionAge): a
	// grpc.KeepaliveParams given to WithServerOptions replaces the parameters
	// of the transport, and must then set the connection age itself.
	ClientCAReload time.Duration `env:"GRPC_CLIENT_CA_RELOAD" min:"0s"`
	// Files publishes the operations that take an upload as their body or
	// answer with a file, as streaming methods: the client sends an upload in
	// parts and receives a file in parts (see docs/TRANSPORTS.md). False, the
	// default, leaves them out of the contract.
	Files bool `env:"GRPC_FILES"`
	// WriteTimeout bounds the time a client takes to receive the file that a
	// call answers with. After it the call is canceled. Until then the file
	// holds its room in the memory budget of bodies (HTTP_BODY_MEMORY).
	WriteTimeout time.Duration `env:"GRPC_WRITE_TIMEOUT" default:"35s" min:"1ms" max:"5m"`
	// Events publishes the operations that send a stream of events
	// (live.Events) as server-streaming methods (see docs/TRANSPORTS.md). False,
	// the default, leaves them out of the contract. WebSockets are never
	// published.
	Events bool `env:"GRPC_EVENTS"`
}

// Enabled reports whether gRPC is configured.
func (s Settings) Enabled() bool { return s.Port > 0 }

// Check reports settings that cannot work. dovela.Run calls it. Setup also
// requires TLS in production, which Check cannot: only Setup knows whether
// WithTLSConfig gives it.
func (s Settings) Check(st dovela.Settings) error {
	if !s.Enabled() {
		return nil
	}
	return s.validate(st)
}

// validate is Check for settings that may serve on a listener of their own
// (WithListener) without a port.
func (s Settings) validate(st dovela.Settings) error {
	es := st.Language == "es"
	msg := func(en, sp string) error {
		if es {
			return errors.New(sp)
		}
		return errors.New(en)
	}
	var errs []error
	if s.Port > 65535 {
		errs = append(errs, msg("GRPC_PORT must be between 0 and 65535", "GRPC_PORT debe estar entre 0 y 65535"))
	}
	if (s.TLSCertFile == "") != (s.TLSKeyFile == "") {
		errs = append(errs, msg("GRPC_TLS_CERT_FILE and GRPC_TLS_KEY_FILE go together", "GRPC_TLS_CERT_FILE y GRPC_TLS_KEY_FILE van juntos"))
	}
	if s.ClientCAFile != "" && s.TLSCertFile == "" {
		errs = append(errs, msg("GRPC_CLIENT_CA_FILE needs GRPC_TLS_CERT_FILE and GRPC_TLS_KEY_FILE", "GRPC_CLIENT_CA_FILE requiere GRPC_TLS_CERT_FILE y GRPC_TLS_KEY_FILE"))
	}
	if s.Package != "" && !packageRE.MatchString(s.Package) {
		errs = append(errs, msg("GRPC_PACKAGE must be lowercase words separated by dots (bookstore.v1)", "GRPC_PACKAGE debe ser palabras en minúsculas separadas por puntos (bookstore.v1)"))
	}
	if s.Service != "" && !identRE.MatchString(s.Service) {
		errs = append(errs, msg("GRPC_SERVICE must be UpperCamelCase (BookstoreService)", "GRPC_SERVICE debe ser UpperCamelCase (BookstoreService)"))
	}
	if s.MaxMessageBytes < 0 || s.MaxConcurrentStreams < 0 || s.MaxMessageElements < 0 || s.DecodeMemoryBytes < 0 || s.ReadTimeout < 0 {
		errs = append(errs, msg("GRPC_MAX_MESSAGE_BYTES, GRPC_MAX_MESSAGE_ELEMENTS, GRPC_DECODE_MEMORY_BYTES, GRPC_MAX_CONCURRENT_STREAMS and GRPC_READ_TIMEOUT must be positive",
			"GRPC_MAX_MESSAGE_BYTES, GRPC_MAX_MESSAGE_ELEMENTS, GRPC_DECODE_MEMORY_BYTES, GRPC_MAX_CONCURRENT_STREAMS y GRPC_READ_TIMEOUT deben ser positivos"))
	}
	if s.ClientCAFile != "" && s.ClientCAReload != 0 && s.ClientCAReload < time.Second {
		// Without the CA file the interval is not used, and a setting that
		// is not used never stops the startup.
		errs = append(errs, msg("GRPC_CLIENT_CA_RELOAD must be 0 (off) or at least 1s", "GRPC_CLIENT_CA_RELOAD debe ser 0 (apagado) o al menos 1s"))
	}
	if s.WriteTimeout < 0 || s.WriteTimeout > maxWriteTimeout {
		errs = append(errs, msg("GRPC_WRITE_TIMEOUT must be between 1ms and 5m", "GRPC_WRITE_TIMEOUT debe estar entre 1ms y 5m"))
	}
	return errors.Join(errs...)
}

func (s Settings) withDefaults() Settings {
	if s.MaxMessageBytes == 0 {
		s.MaxMessageBytes = 1 << 20
	}
	if s.MaxMessageElements == 0 {
		s.MaxMessageElements = 100_000
	}
	if s.MaxConcurrentStreams == 0 {
		s.MaxConcurrentStreams = 100
	}
	if s.DecodeMemoryBytes == 0 {
		s.DecodeMemoryBytes = 256 << 20
	}
	if s.ReadTimeout == 0 {
		s.ReadTimeout = 15 * time.Second
	}
	if s.WriteTimeout == 0 {
		s.WriteTimeout = 35 * time.Second
	}
	return s
}

// maxWriteTimeout is the longest GRPC_WRITE_TIMEOUT: for that long, one
// client that does not read holds the room of its file in the memory budget
// that every request shares.
const maxWriteTimeout = 5 * time.Minute

// carries reports whether the contract has a method for op. An operation
// that takes an upload or answers with a file is carried, as a streaming
// method, only with Files, and one that sends a stream of events only with
// Events. WebSockets are not carried.
func (s Settings) carries(op dovela.Operation) bool {
	switch {
	case op.Stream:
		return s.Events && op.Message == nil && len(op.UploadTypes) == 0
	case len(op.FileTypes) > 0 || len(op.UploadTypes) > 0:
		return s.Files
	}
	return true
}

// hardened reports whether the settings publish methods that keep a call open
// while the client may still send: the receive path is then stricter for
// every method (see Serve, decodeSlots and the handlers). Without them it is
// the one of v1.2.0.
func (s Settings) hardened() bool { return s.Files || s.Events }

// bytesPerElement is what an element of a request takes in memory once
// decoded and converted, at worst (an empty message in a list or a
// google.protobuf.Value: about 230 bytes measured).
const bytesPerElement = 256

// decodeSlots is how many requests are decoded and converted at once: as
// many as DecodeMemoryBytes holds at MaxMessageElements each, at least one,
// and at most max(4, GOMAXPROCS), which keeps the CPU busy.
//
// With the hardened receive path a request also counts for three times
// MaxMessageBytes when that is more: while a message is decoded, the bytes
// received and the decoded copy of its bytes and string fields exist
// together. At the defaults the result is the same.
func (s Settings) decodeSlots() int {
	limit := max(4, runtime.GOMAXPROCS(0))
	if s.MaxMessageElements <= 0 {
		return limit
	}
	n := s.DecodeMemoryBytes / bytesPerElement / int64(s.MaxMessageElements)
	if s.hardened() {
		if size := int64(s.MaxMessageBytes); size > math.MaxInt64/3 {
			n = 0
		} else if size > 0 {
			n = min(n, s.DecodeMemoryBytes/(3*size))
		}
	}
	return int(max(1, min(n, int64(limit))))
}

// Option configures a Transport.
type Option func(*options)

type options struct {
	logger   *slog.Logger
	server   []grpc.ServerOption
	listener net.Listener
	tls      *tls.Config
}

// WithTLSConfig serves TLS with c, which takes the place of the certificate
// files of the settings: for certificates kept elsewhere, or a
// GetCertificate of your own. Its MinVersion is raised to TLS 1.2.
func WithTLSConfig(c *tls.Config) Option { return func(o *options) { o.tls = c } }

// WithLogger sets the logger (slog.Default otherwise; Setup passes the
// service's).
func WithLogger(l *slog.Logger) Option { return func(o *options) { o.logger = l } }

// WithServerOptions adds options to the gRPC server, such as interceptors.
// A codec forced here (grpc.ForceServerCodec) replaces the one that enforces
// MaxMessageElements. grpc.InTapHandle is taken: the transport enforces
// ReadTimeout with it. grpc.KeepaliveParams replaces the keepalive parameters
// of the transport as a whole, the idle time and the connection age of
// ClientCAReload included: set MaxConnectionIdle, and with the reload on
// MaxConnectionAge and MaxConnectionAgeGrace, in the value that you pass.
// Unary interceptors do not run for the methods of Files and Events, which
// are streams: what must run for every method goes in a stream interceptor
// too.
func WithServerOptions(opts ...grpc.ServerOption) Option {
	return func(o *options) { o.server = append(o.server, opts...) }
}

// WithListener serves on l instead of listening on the port: a unix socket,
// or an in-memory listener in tests.
func WithListener(l net.Listener) Option { return func(o *options) { o.listener = l } }

// Transport serves the operations over gRPC; it is a dovela.Transport.
type Transport struct {
	settings Settings
	opts     options
	creds    credentials.TransportCredentials
	// reloadsCAs: the client CA file is read again (ClientCAReload), so the
	// connections are closed after a time.
	reloadsCAs bool

	mu      sync.Mutex
	gs      *grpc.Server
	health  *healthServer
	started bool
	stopped bool
	serving atomic.Bool

	closing context.Context // done when the shutdown begins
	close   context.CancelFunc
}

// New checks the settings, loads the TLS certificates and returns the
// transport. Add it to the server with dovela.WithTransport (Setup does).
//
// New is the low-level constructor: it knows nothing of the service, so it
// leaves out what Setup derives from it. It does not require TLS in
// production, takes an unset Reflection as off, writes its errors in
// English and logs to slog.Default unless WithLogger says otherwise.
func New(s Settings, opts ...Option) (*Transport, error) {
	if err := s.validate(dovela.Settings{}); err != nil {
		return nil, err
	}
	s = s.withDefaults()
	t := &Transport{settings: s}
	t.closing, t.close = context.WithCancel(context.Background())
	for _, o := range opts {
		o(&t.opts)
	}
	if t.opts.logger == nil {
		t.opts.logger = slog.Default()
	}
	switch {
	case t.opts.tls != nil:
		cfg := t.opts.tls.Clone()
		cfg.MinVersion = max(cfg.MinVersion, tls.VersionTLS12)
		t.creds = credentials.NewTLS(cfg)
		if s.ClientCAReload != 0 {
			t.opts.logger.Warn("grpcdovela: GRPC_CLIENT_CA_RELOAD has no effect with WithTLSConfig")
		}
	case s.TLSCertFile != "" || s.TLSKeyFile != "":
		cfg, err := tlsConfig(s, t.opts.logger)
		if err != nil {
			return nil, err
		}
		t.creds = credentials.NewTLS(cfg)
		t.reloadsCAs = cfg.GetConfigForClient != nil
	}
	if s.ClientCAReload != 0 && s.ClientCAFile == "" && t.opts.tls == nil {
		t.opts.logger.Warn("grpcdovela: GRPC_CLIENT_CA_RELOAD has no effect without GRPC_CLIENT_CA_FILE")
	}
	if s.Files && s.MaxMessageBytes > 1<<20 {
		t.opts.logger.Warn("grpcdovela: GRPC_MAX_MESSAGE_BYTES bounds each part of an upload, not the file: it does not need to be raised for GRPC_FILES",
			"max_message_bytes", s.MaxMessageBytes)
	}
	if t.opts.listener == nil && !s.Enabled() {
		return nil, errors.New("grpcdovela: GRPC_PORT is not set")
	}
	return t, nil
}

func tlsConfig(s Settings, log *slog.Logger) (*tls.Config, error) {
	if s.TLSCertFile == "" || s.TLSKeyFile == "" {
		return nil, errors.New("grpcdovela: GRPC_TLS_CERT_FILE and GRPC_TLS_KEY_FILE go together")
	}
	files := &certFiles{cert: s.TLSCertFile, key: s.TLSKeyFile}
	if _, err := files.get(nil); err != nil {
		return nil, err
	}
	cfg := &tls.Config{GetCertificate: files.get, MinVersion: tls.VersionTLS12}
	switch {
	case s.ClientCAFile != "" && s.ClientCAReload > 0:
		// The file is read as every reload reads it: see loadCAs.
		pem, pool, err := loadCAs(s.ClientCAFile)
		if err != nil {
			return nil, err
		}
		// These two stay as a second barrier: whatever the callback returns,
		// client certificates are required and verified.
		cfg.ClientCAs, cfg.ClientAuth = pool, tls.RequireAndVerifyClientCert
		cfg.GetConfigForClient = newClientCAs(s.ClientCAFile, s.ClientCAReload, log, cfg, pem, pool).config
	case s.ClientCAFile != "":
		pem, err := os.ReadFile(s.ClientCAFile)
		if err != nil {
			return nil, fmt.Errorf("grpcdovela: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("grpcdovela: %s holds no PEM certificate", s.ClientCAFile)
		}
		cfg.ClientCAs, cfg.ClientAuth = pool, tls.RequireAndVerifyClientCert
	}
	return cfg, nil
}

// certReloadEvery is how often the certificate files are checked for changes.
var certReloadEvery = 10 * time.Second

// certFiles serves the certificate of two PEM files, read again when either
// changes. While new files cannot be loaded (written halfway), the
// certificate loaded before is kept.
type certFiles struct {
	cert, key string

	mu      sync.Mutex
	checked time.Time
	sum     [sha256.Size]byte // of both files; their times are too coarse to tell two versions apart
	current *tls.Certificate
}

func (f *certFiles) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.current != nil && time.Since(f.checked) < certReloadEvery {
		return f.current, nil
	}
	f.checked = time.Now()
	cert, sum, err := f.load()
	if err != nil {
		if f.current != nil {
			return f.current, nil
		}
		// The key's contents are never part of the error.
		return nil, fmt.Errorf("grpcdovela: cannot load the TLS certificate %s: %w", f.cert, err)
	}
	if cert != nil {
		f.current, f.sum = cert, sum
	}
	return f.current, nil
}

// load reads the files; the certificate is nil if they did not change.
func (f *certFiles) load() (*tls.Certificate, [sha256.Size]byte, error) {
	certPEM, err := os.ReadFile(f.cert)
	if err != nil {
		return nil, f.sum, err
	}
	keyPEM, err := os.ReadFile(f.key)
	if err != nil {
		return nil, f.sum, err
	}
	sum := sha256.Sum256(slices.Concat(certPEM, []byte{0}, keyPEM))
	if f.current != nil && sum == f.sum {
		return nil, sum, nil
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, sum, err
	}
	return &cert, sum, nil
}

// Setup adds the gRPC transport to svc when s is enabled: the service then
// serves gRPC next to HTTP and stops both together. With s off it does
// nothing and returns nil.
func Setup(svc *dovela.Service, s Settings, opts ...Option) (*Transport, error) {
	if !s.Enabled() {
		return nil, nil
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if err := s.Check(svc.Settings); err != nil {
		return nil, err
	}
	// In production the connections are encrypted: by the files, by
	// WithTLSConfig, or by a proxy in front (Plaintext).
	if svc.Settings.Production() && s.TLSCertFile == "" && o.tls == nil && !s.Plaintext {
		if svc.Settings.Language == "es" {
			return nil, errors.New("gRPC requiere TLS en producción: define GRPC_TLS_CERT_FILE y GRPC_TLS_KEY_FILE (o pasa WithTLSConfig), o GRPC_PLAINTEXT=true detrás de un proxy que termine TLS")
		}
		return nil, errors.New("gRPC needs TLS in production: set GRPC_TLS_CERT_FILE and GRPC_TLS_KEY_FILE (or pass WithTLSConfig), or GRPC_PLAINTEXT=true behind a proxy that terminates TLS")
	}
	if s.Reflection == nil {
		on := svc.Settings.Env == "development"
		s.Reflection = &on
	}
	t, err := New(s, append([]Option{WithLogger(svc.Logger)}, opts...)...)
	if err != nil {
		return nil, err
	}
	svc.Use(dovela.WithTransport(t))
	return t, nil
}

// Name implements dovela.Transport.
func (t *Transport) Name() string { return "grpc" }

// Serve builds the contract of srv's operations and serves it until
// Shutdown. dovela.Server.ListenAndServe calls it.
func (t *Transport) Serve(ctx context.Context, srv *dovela.Server) error {
	t.mu.Lock()
	switch {
	case t.stopped:
		t.mu.Unlock()
		return nil
	case t.started:
		t.mu.Unlock()
		return errors.New("grpcdovela: the transport is already serving")
	}
	t.started = true
	t.mu.Unlock()

	c, err := describeFor(srv.App(), srv.Operations(), t.settings)
	if err != nil {
		return err
	}
	s := t.settings
	if s.Files && dovela.Memory().Limit == 0 {
		t.opts.logger.Warn("grpcdovela: GRPC_FILES without a known memory limit: files and uploads in memory are bounded only when MEMORY_LIMIT or HTTP_BODY_MEMORY is set")
	}
	opts := []grpc.ServerOption{
		grpc.ForceServerCodecV2(newGuardedCodec(s.MaxMessageElements)),
		grpc.MaxRecvMsgSize(s.MaxMessageBytes),
		grpc.MaxConcurrentStreams(uint32(min(s.MaxConcurrentStreams, 1<<31-1))),
		grpc.InTapHandle(t.tap),
		grpc.MaxHeaderListSize(64 << 10),
		grpc.ConnectionTimeout(10 * time.Second),
		grpc.KeepaliveParams(t.keepalive()),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
	}
	if s.hardened() {
		// A method that stays open while the client may still send (an upload
		// that is not read yet, a stream of events) would let the client make
		// the server hold what it sends up to the window of the stream, which
		// grows to 16 MiB on its own: the window is fixed at 64 KiB.
		opts = append(opts, grpc.InitialWindowSize(streamWindow))
	}
	if t.creds != nil {
		opts = append(opts, grpc.Creds(t.creds))
	}
	gs := grpc.NewServer(append(opts, t.opts.server...)...)
	gs.RegisterService(c.serviceDesc(srv, t.opts.logger, make(gate, s.decodeSlots())), nil)
	h := &healthServer{srv: srv, service: c.pkg + "." + c.service, stop: make(chan struct{})}
	healthgrpc.RegisterHealthServer(gs, h)
	if s.Reflection != nil && *s.Reflection {
		ro := reflection.ServerOptions{Services: gs, DescriptorResolver: resolver{c.files}, ExtensionResolver: extensions{protoregistry.GlobalTypes}}
		reflectionv1.RegisterServerReflectionServer(gs, reflection.NewServerV1(ro))
		reflectionv1alpha.RegisterServerReflectionServer(gs, reflection.NewServer(ro))
	}

	lis := t.opts.listener
	if lis == nil {
		lis, err = (&net.ListenConfig{}).Listen(ctx, "tcp", ":"+strconv.Itoa(s.Port))
		if err != nil {
			return err
		}
	}
	t.mu.Lock()
	if t.stopped {
		// Shut down while the server was being built.
		t.mu.Unlock()
		_ = lis.Close()
		return nil
	}
	t.gs, t.health = gs, h
	t.mu.Unlock()

	t.opts.logger.Info("grpcdovela: listening", "addr", lis.Addr().String(), "service", h.service, "methods", len(c.methods),
		"tls", t.creds != nil, "reflection", s.Reflection != nil && *s.Reflection, "decode_slots", s.decodeSlots())
	t.serving.Store(true)
	if err := gs.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}

// streamWindow is the window of each stream with the hardened receive path:
// what a client can send on a call that the server does not read.
const streamWindow = 65535

// keepalive returns the keepalive parameters of the server. A server that
// reloads its client CA also closes each connection after an hour, to which
// gRPC adds up to 10 % at random (66 minutes at most), letting its calls
// finish for 30 seconds: clients connect again and are verified against the
// authorities of that moment. The options of WithServerOptions come after
// this one, so a grpc.KeepaliveParams among them replaces all of it, and the
// transport cannot see that it did: the documentation says so.
func (t *Transport) keepalive() keepalive.ServerParameters {
	p := keepalive.ServerParameters{MaxConnectionIdle: 5 * time.Minute}
	if t.reloadsCAs {
		p.MaxConnectionAge, p.MaxConnectionAgeGrace = clientCAConnAge, clientCAConnGrace
	}
	return p
}

// Shutdown stops taking calls and waits for the calls in progress until ctx
// is done; then it closes the connections that remain.
func (t *Transport) Shutdown(ctx context.Context) error {
	t.mu.Lock()
	t.stopped = true
	gs, h := t.gs, t.health
	t.mu.Unlock()
	if gs == nil {
		return nil
	}
	h.shutdown()
	t.close()
	done := make(chan struct{})
	go func() {
		gs.GracefulStop()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		// Not waiting for done: a handler that ignores its context would hold
		// back the shutdown of everything else.
		gs.Stop()
		return errors.New("grpcdovela: calls still in progress were canceled at shutdown")
	}
}

// Proto returns the contract of srv's operations as a .proto file, for
// clients that generate code (protoc, buf).
func Proto(srv *dovela.Server, s Settings) (string, error) {
	c, err := describeFor(srv.App(), srv.Operations(), s)
	if err != nil {
		return "", err
	}
	return c.proto(srv.App()), nil
}

// healthServer answers grpc.health.v1.Health with the readiness checks.
type healthServer struct {
	healthgrpc.UnimplementedHealthServer
	srv     *dovela.Server
	service string
	down    atomic.Bool
	once    sync.Once
	stop    chan struct{}

	// The last readiness result, shared by every Check and Watch: health
	// calls need no credentials, so they must not run the checks at will.
	mu       sync.Mutex
	checked  time.Time
	ready    bool
	watchers atomic.Int32
}

// healthCache is how long a readiness result is reused; maxWatchers bounds
// the Watch streams open at once.
var (
	healthCache       = time.Second
	maxWatchers int32 = 100
)

func (h *healthServer) shutdown() {
	h.down.Store(true)
	h.once.Do(func() { close(h.stop) })
}

func (h *healthServer) status(ctx context.Context) healthgrpc.HealthCheckResponse_ServingStatus {
	if h.down.Load() {
		return healthgrpc.HealthCheckResponse_NOT_SERVING
	}
	h.mu.Lock()
	if time.Since(h.checked) >= healthCache {
		// A caller that leaves does not decide the result of the others.
		h.ready = h.srv.Ready(context.WithoutCancel(ctx)) == nil
		h.checked = time.Now()
	}
	ready := h.ready
	h.mu.Unlock()
	if !ready {
		return healthgrpc.HealthCheckResponse_NOT_SERVING
	}
	return healthgrpc.HealthCheckResponse_SERVING
}

func (h *healthServer) known(service string) bool { return service == "" || service == h.service }

func (h *healthServer) Check(ctx context.Context, req *healthgrpc.HealthCheckRequest) (*healthgrpc.HealthCheckResponse, error) {
	received(ctx)
	if !h.known(req.GetService()) {
		return nil, status.Error(codes.NotFound, "unknown service")
	}
	return &healthgrpc.HealthCheckResponse{Status: h.status(ctx)}, nil
}

// healthPoll is how often Watch runs the readiness checks.
var healthPoll = 5 * time.Second

func (h *healthServer) Watch(req *healthgrpc.HealthCheckRequest, stream healthgrpc.Health_WatchServer) error {
	received(stream.Context())
	if h.watchers.Add(1) > maxWatchers {
		h.watchers.Add(-1)
		return status.Error(codes.ResourceExhausted, "grpcdovela: too many health watchers")
	}
	defer h.watchers.Add(-1)
	ctx := stream.Context()
	last := healthgrpc.HealthCheckResponse_ServingStatus(-1)
	tick := time.NewTicker(healthPoll)
	defer tick.Stop()
	for {
		st := healthgrpc.HealthCheckResponse_SERVICE_UNKNOWN
		if h.known(req.GetService()) {
			st = h.status(ctx)
		}
		if st != last {
			if err := stream.Send(&healthgrpc.HealthCheckResponse{Status: st}); err != nil {
				return err
			}
			last = st
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-h.stop:
			if last != healthgrpc.HealthCheckResponse_NOT_SERVING && h.known(req.GetService()) {
				_ = stream.Send(&healthgrpc.HealthCheckResponse{Status: healthgrpc.HealthCheckResponse_NOT_SERVING})
			}
			return nil
		case <-tick.C:
		}
	}
}

// resolver finds descriptors in the contract, then in the ones the program
// links (the well-known types, health, reflection).
type resolver struct{ files *protoregistry.Files }

// The resolver serves the contract's files and, from the files linked into
// the binary, only the ones clients need: the well-known types it imports
// and gRPC's own services (health, reflection). Other .proto files of the
// application stay private.
func (r resolver) FindFileByPath(path string) (protoreflect.FileDescriptor, error) {
	if fd, err := r.files.FindFileByPath(path); err == nil {
		return fd, nil
	}
	if !public(path) {
		return nil, protoregistry.NotFound
	}
	return protoregistry.GlobalFiles.FindFileByPath(path)
}

func (r resolver) FindDescriptorByName(name protoreflect.FullName) (protoreflect.Descriptor, error) {
	if d, err := r.files.FindDescriptorByName(name); err == nil {
		return d, nil
	}
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(name)
	if err != nil || !public(d.ParentFile().Path()) {
		return nil, protoregistry.NotFound
	}
	return d, nil
}

// extensions answers the reflection queries about extensions with the same
// rule as resolver: the contract declares none, so only the extensions of the
// public files linked into the binary are listed. Without the filter, listing
// the extension numbers of a descriptor option and asking for the file of one
// would serve any .proto file of the application that extends it, and the
// files it imports.
type extensions struct{ types *protoregistry.Types }

func (e extensions) FindExtensionByName(field protoreflect.FullName) (protoreflect.ExtensionType, error) {
	xt, err := e.types.FindExtensionByName(field)
	if err != nil || !publicExtension(xt) {
		return nil, protoregistry.NotFound
	}
	return xt, nil
}

func (e extensions) FindExtensionByNumber(message protoreflect.FullName, field protoreflect.FieldNumber) (protoreflect.ExtensionType, error) {
	xt, err := e.types.FindExtensionByNumber(message, field)
	if err != nil || !publicExtension(xt) {
		return nil, protoregistry.NotFound
	}
	return xt, nil
}

func (e extensions) RangeExtensionsByMessage(message protoreflect.FullName, f func(protoreflect.ExtensionType) bool) {
	e.types.RangeExtensionsByMessage(message, func(xt protoreflect.ExtensionType) bool {
		if !publicExtension(xt) {
			return true
		}
		return f(xt)
	})
}

func publicExtension(xt protoreflect.ExtensionType) bool {
	fd := xt.TypeDescriptor().ParentFile()
	return fd != nil && public(fd.Path())
}

func public(path string) bool {
	return strings.HasPrefix(path, "google/protobuf/") || strings.HasPrefix(path, "grpc/")
}
