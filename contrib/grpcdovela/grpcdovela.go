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
package grpcdovela

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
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
	// is read once.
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
	return s
}

// bytesPerElement is what an element of a request takes in memory once
// decoded and converted, at worst (an empty message in a list or a
// google.protobuf.Value: about 230 bytes measured).
const bytesPerElement = 256

// decodeSlots is how many requests are decoded and converted at once: as
// many as DecodeMemoryBytes holds at MaxMessageElements each, at least one,
// and at most max(4, GOMAXPROCS), which keeps the CPU busy.
func (s Settings) decodeSlots() int {
	limit := max(4, runtime.GOMAXPROCS(0))
	if s.MaxMessageElements <= 0 {
		return limit
	}
	n := s.DecodeMemoryBytes / bytesPerElement / int64(s.MaxMessageElements)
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
// ReadTimeout with it.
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
	case s.TLSCertFile != "" || s.TLSKeyFile != "":
		cfg, err := tlsConfig(s)
		if err != nil {
			return nil, err
		}
		t.creds = credentials.NewTLS(cfg)
	}
	if t.opts.listener == nil && !s.Enabled() {
		return nil, errors.New("grpcdovela: GRPC_PORT is not set")
	}
	return t, nil
}

func tlsConfig(s Settings) (*tls.Config, error) {
	if s.TLSCertFile == "" || s.TLSKeyFile == "" {
		return nil, errors.New("grpcdovela: GRPC_TLS_CERT_FILE and GRPC_TLS_KEY_FILE go together")
	}
	files := &certFiles{cert: s.TLSCertFile, key: s.TLSKeyFile}
	if _, err := files.get(nil); err != nil {
		return nil, err
	}
	cfg := &tls.Config{GetCertificate: files.get, MinVersion: tls.VersionTLS12}
	if s.ClientCAFile != "" {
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

	c, err := describe(srv.App(), srv.Operations(), t.settings.Package, t.settings.Service)
	if err != nil {
		return err
	}
	s := t.settings
	opts := []grpc.ServerOption{
		grpc.ForceServerCodecV2(newGuardedCodec(s.MaxMessageElements)),
		grpc.MaxRecvMsgSize(s.MaxMessageBytes),
		grpc.MaxConcurrentStreams(uint32(min(s.MaxConcurrentStreams, 1<<31-1))),
		grpc.InTapHandle(t.tap),
		grpc.MaxHeaderListSize(64 << 10),
		grpc.ConnectionTimeout(10 * time.Second),
		grpc.KeepaliveParams(keepalive.ServerParameters{MaxConnectionIdle: 5 * time.Minute}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 10 * time.Second, PermitWithoutStream: true}),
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
	c, err := describe(srv.App(), srv.Operations(), s.Package, s.Service)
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
