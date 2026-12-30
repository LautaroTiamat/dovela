// Package dovela is the runtime of the Dovela framework.
//
// Dovela turns a Go application written in a hexagonal style (domain, ports,
// use cases, adapters) into a documented, secured HTTP service without
// hand-written routing, documentation or tracing code:
//
//   - At build time, `dovela generate` analyzes the source, enforces the
//     architecture rules (the build fails on violations) and generates routes,
//     input binding and validation, dependency wiring, tracing decorators, an
//     OpenAPI 3.1 document and a manifest of every endpoint's flow.
//   - At run time, this package serves the generated routes behind a hardened
//     middleware chain and, when enabled, a protected documentation UI with flow
//     diagrams, a data model, an architecture map and endpoint simulations that
//     always roll back.
//
// Applications do not call New directly: the generated package exposes
// New(Deps, ...Option), which builds the dependency graph and calls dovela.New.
package dovela

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/LautaroTiamat/dovela/etag"
	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/resil"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/internal/ui"
	"github.com/LautaroTiamat/dovela/trace"
)

// Version is the version of this Dovela module. Generated code records the
// generator version separately in the manifest.
const Version = "1.3.1"

// App is what generated code hands to New.
type App struct {
	// Manifest is the JSON manifest produced by the analyzer.
	Manifest []byte
	// OpenAPI is the generated OpenAPI 3.1 document.
	OpenAPI []byte
	// Routes are the generated route adapters.
	Routes []Route
}

// Route is one generated HTTP route.
type Route struct {
	// ID is the stable endpoint identifier ("books.create").
	ID string
	// Method is the HTTP method.
	Method string
	// Path is the net/http pattern path ("/api/v1/books/{id}").
	Path string
	// Security is "none", or the schemes the route accepts: "apikey",
	// "bearer" or "apikey bearer" (either).
	Security string
	// Scopes are the scopes a bearer token, or a named API key that has
	// scopes, must grant, all of them (//dovela:scope).
	Scopes []string
	// AnyScopes are scopes of which a bearer token, or a named API key that
	// has scopes, must grant at least one, in addition to every one of
	// Scopes (//dovela:anyscope). Empty means no such requirement.
	AnyScopes []string
	// Handle binds the input, calls the handler and writes the response.
	// Returned errors are rendered as RFC 9457 problem details.
	Handle func(w http.ResponseWriter, r *http.Request) error
}

// Response lets a handler choose the status and headers of its reply:
//
//	func (h *BookHandler) Create(ctx context.Context, in CreateBookInput) (dovela.Response[BookResponse], error)
//
// A zero Status uses the endpoint's default status. Each key of Header
// replaces the header Dovela would send, except Vary, which is added to, and
// Content-Type and Content-Length, which Dovela sets for the body. Status
// 204, 205 and 304 are sent without a body, and so is a redirect (3xx) whose
// Body is the zero value of T; such a response drops the Content-Length of
// Header, except a 304. A Status under 200 or over 999 is not a final HTTP
// status: the client gets 500 internal_error, and the log says why. With
// T = File, the body is a file (see File).
type Response[T any] struct {
	Status int         // the status; 0 uses the endpoint's default
	Header http.Header // headers to send
	Body   T           // the body, written as JSON
}

// Simulator starts a unit of work that is always rolled back. Database
// integrations implement it (for GORM: gormdovela.Simulator).
type Simulator interface {
	// BeginSimulation returns a context bound to a new transaction and a
	// function that rolls it back and reports whether that failed. Every
	// database access made with the returned context must use that
	// transaction. The function may be called more than once; only the first
	// call rolls back.
	BeginSimulation(ctx context.Context) (context.Context, func() error, error)
}

// Server is a configured Dovela application.
type Server struct {
	settings settings
	manifest *model.Manifest
	handler  http.Handler
	routes   http.Handler

	// readiness runs the readiness checks and keeps their last results.
	readiness readiness

	// corsHeaders is the Access-Control-Allow-Headers of preflights: the
	// standard ones, the API key header and every header parameter.
	corsHeaders string
	// corsExpose is the Access-Control-Expose-Headers of CORS responses: the
	// headers Dovela sets and every documented response header.
	corsExpose string

	// Resilience: the circuit breakers of outbound ports (nil when off), the
	// limit per caller (nil when off), and when a failure of the shared rate
	// limiter was last logged.
	breakers      *resil.Set
	streams       streamSet      // the event streams open (events.go)
	invoked       invokedStreams // the ones of InvokeStream (transport_stream.go)
	binaryWarned  sync.Once      // that binary messages cannot be received (sockets.go)
	callerGate    *limitGate
	limiterWarned atomic.Int64

	// The buckets of the rate limits of endpoints, by address and by caller,
	// and of WithCallerRateLimits (endpointrates.go), each nil when nothing
	// uses it; and when an invalid limit of a caller was last logged.
	endpointIP, endpointCallers, callerTable *limitTable
	callerLimitWarned                        atomic.Int64

	// Idempotency: when a failure of the store was last logged, the failures
	// not logged since then, and whether the store is failing (idempotency.go).
	idemWarned   atomic.Int64
	idemUnlogged atomic.Int64
	idemFailing  atomic.Bool

	// fwdWarned is when a peer that looks like a proxy but is not trusted
	// was last logged, in Unix nanoseconds (noteUntrustedForwarding).
	fwdWarned atomic.Int64

	// Hardening: the accepted API keys of both lists (apikeys.go), their
	// files and revocations (apikeys_rotation.go; nil when off), and the TLS
	// certificate (nil without withTLS).
	keyring     atomic.Pointer[keyring]
	keyFiles    *keyReloader
	revocations *revocationList
	certs       *certReloader
	// clientCAs are the authorities of client certificates (tls.go, mtls.go);
	// nil without HTTP_TLS_CLIENT_CA_FILE.
	clientCAs *caReloader
	// scopedRoutes: some route requires scopes (//dovela:scope).
	scopedRoutes bool

	apiKeyHeader string
	// For the messages of WebSockets (sockets.go), as withMiddleware made
	// them for the requests.
	hooks    *trace.Hooks
	inFlight chan struct{}

	// How the server keeps within its memory (memory.go), and the budget of
	// the request bodies it reads (nil without one).
	mem    memoryPlan
	bodies *bodyBudget
	// Compression of responses (response.go): the compressors, and the
	// routes that read cookies; nil without HTTP_COMPRESSION.
	gzip         *gzipPool
	cookieRoutes map[string]bool
	// gzipHeld is the room that compressed copies hold in the body budget.
	gzipHeld atomic.Int64
	// The share of the body budget that the routes with extended limits take
	// their room from as well (bodyshare.go); nil without such a route or
	// without a budget.
	extendedBodies *bodyBudget
	// The share of the WebSockets when there is none for those routes
	// (socketturns.go); nil without a budget.
	socketBodies *bodyBudget
	// The requests each client holds (clientlimits.go); nil without
	// HTTP_MAX_IN_FLIGHT_PER_CLIENT.
	clients *clientGauge

	// The operations catalog (Operations), built on first use.
	opsOnce sync.Once
	ops     []Operation
	opIndex map[string]int
}

// New validates the generated application and the options and builds the
// server. It fails closed: an endpoint that requires an API key without any key
// configured, or docs enabled with neither a strong access key nor single
// sign-on, is an error.
func New(app App, opts ...Option) (*Server, error) {
	s := defaultSettings()
	for _, o := range opts {
		o(&s)
	}
	if s.production && len(s.simulators) > 0 {
		// Settings refuse DOCS_SIMULATION in production, but a simulator
		// can also be added in code (WithSimulator).
		s.errs = append(s.errs, errors.New("dovela: simulations are not allowed in production (APP_ENV=production): remove WithSimulator"))
	}
	keyFiles := s.loadKeyFiles()
	if err := checkKeyLists(&s); err != nil {
		s.errs = append(s.errs, err)
	}
	s.checkIdempotencyCap()
	if err := errors.Join(s.errs...); err != nil {
		return nil, err
	}
	m, err := model.Decode(app.Manifest)
	if err != nil {
		return nil, err
	}
	srv := &Server{settings: s, manifest: m, keyFiles: keyFiles}
	srv.keyring.Store(keyTable(s.apiKeys, s.namedKeys))
	srv.revocations = s.newRevocationList()
	if s.tlsCert != "" {
		if srv.certs, err = newCertReloader(s.tlsCert, s.tlsKey, s.logger); err != nil {
			return nil, err
		}
	}
	if err := srv.loadClientCA(); err != nil {
		return nil, err
	}
	srv.corsHeaders = corsAllowHeaders(m)
	srv.corsExpose = corsExposeHeaders(m)
	if s.idempotency != nil {
		srv.corsHeaders += ", Idempotency-Key"
		srv.corsExpose += ", Idempotent-Replayed"
	}
	srv.breakers = srv.newBreakers()
	srv.callerGate = srv.newLimitGate(s.callerRate, s.callerBurst, "caller:")
	if s.callerLimits != nil {
		// Every caller has a valid credential: all may reach the shared limiter.
		srv.callerTable = newLimitTable("caller rate limits", false)
	}
	srv.mem = s.planMemory()
	if srv.mem.body > 0 {
		srv.bodies = newBodyBudget(srv.mem.body)
		srv.socketBodies = newBodyBudget(srv.mem.body / 2)
	}
	if err := srv.planEndpointBodies(m); err != nil {
		return nil, err
	}
	if s.maxInFlightPerClient > 0 {
		srv.clients = newClientGauge()
	}
	if s.maxConnections == 0 && srv.mem.conns > 0 {
		// The guard chose the cap on connections: event streams and
		// WebSockets, which hold theirs, leave a quarter of them to requests.
		if room := srv.mem.conns - srv.mem.conns/4; s.streams.max == 0 || s.streams.max > room {
			srv.settings.streams.max = room
		}
	}
	if err := srv.checkMemoryCover(); err != nil {
		return nil, err
	}
	if err := srv.planResponses(); err != nil {
		return nil, err
	}

	header := m.Security.APIKeyHeader
	if header == "" {
		header = "X-API-Key"
	}
	srv.apiKeyHeader = header
	routes := http.NewServeMux()
	routed := make(map[string]bool, len(app.Routes))
	for i := range app.Routes {
		r := app.Routes[i]
		if r.Handle == nil {
			return nil, fmt.Errorf("dovela: route %s has no handler", r.ID)
		}
		if err := srv.checkSockets(r); err != nil {
			return nil, err
		}
		auth, err := srv.resolveAuth(r, header)
		if err != nil {
			return nil, err
		}
		ro, err := srv.routeOptions(r)
		if err != nil {
			return nil, err
		}
		routed[r.ID] = true
		if err := register(routes, r.Method+" "+r.Path, srv.adapt(r, auth, ro)); err != nil {
			return nil, fmt.Errorf("dovela: route %s: %w", r.ID, err)
		}
	}
	if err := srv.checkUnrouted(routed); err != nil {
		return nil, err
	}
	// What no route takes gets a problem document like every other error, not
	// the plain text of net/http.
	srv.routes = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes.ServeHTTP(&missWriter{ResponseWriter: w, srv: srv, req: r}, r)
	})

	root := http.NewServeMux()
	root.Handle("/", srv.routes)
	root.HandleFunc("GET /healthz", srv.live)
	root.HandleFunc("GET /readyz", srv.ready)
	if s.docs != nil {
		// The docs are matched before the routes: a route under the prefix
		// would never run. dovela generate refuses the default prefix.
		for _, r := range app.Routes {
			if p := strings.TrimSuffix(r.Path, "{$}"); p == s.docs.Prefix || strings.HasPrefix(p, s.docs.Prefix+"/") {
				return nil, fmt.Errorf("dovela: route %s %s is under the docs prefix %s, which answers first; set another DOCS_PREFIX", r.Method, r.Path, s.docs.Prefix)
			}
		}
		if err := srv.docsAccess(); err != nil {
			return nil, err
		}
		var dead ui.DeadLetters
		if s.deadLetters != nil {
			dead = deadLetterUI{s.deadLetters}
		}
		var tasks ui.Tasks
		if s.tasks != nil {
			tasks = taskUI{s.tasks}
		}
		docs, err := ui.New(ui.Config{
			Prefix:          s.docs.Prefix,
			AccessKey:       s.docs.AccessKey,
			SecureCookie:    !s.docs.InsecureCookie,
			Title:           s.docs.Title,
			Language:        docsLanguage(s.docs.Language, s.language),
			APILanguage:     s.language,
			Logger:          s.logger,
			APIKeyHeader:    header,
			Simulate:        srv.simulationFunc(),
			Send:            srv.sendFunc(),
			ClientIP:        func(r *http.Request) string { return ClientIP(r.Context()) },
			SignIn:          docsSignIn(s.docs.SignIn),
			ReadRoles:       s.docs.ReadRoles,
			SendRoles:       s.docs.SendRoles,
			SimulateRoles:   s.docs.SimulateRoles,
			SimulateAsRoles: s.docs.SimulateAsRoles,
			DeadLetters:     dead,
			DeadLetterRoles: s.docs.DeadLetterRoles,
			Tasks:           tasks,
			TaskRoles:       s.docs.TaskRoles,
			Store:           s.docs.Store,
			OnAction:        srv.docsAudit,
			HTTPS:           srv.overHTTPS,
		}, m, app.OpenAPI)
		if err != nil {
			return nil, err
		}
		root.Handle(s.docs.Prefix+"/", docs)
		root.Handle("GET "+s.docs.Prefix, http.RedirectHandler(s.docs.Prefix+"/", http.StatusSeeOther))
	}
	srv.handler = srv.chain(root)
	if srv.revocations != nil {
		// Before the first request: a restart must not accept, even for a
		// few seconds, the keys revoked while it was down.
		srv.revocations.fetch(context.Background(), revocationStartTimeout)
	}
	srv.startupWarnings()
	return srv, nil
}

// Handler returns the complete HTTP handler (middleware, routes, health, docs).
func (s *Server) Handler() http.Handler { return s.handler }

// ListenAndServe serves on addr until ctx is canceled or the process receives
// SIGINT/SIGTERM, then shuts down gracefully within the shutdown timeout.
// With HTTP_TLS_CERT_FILE and HTTP_TLS_KEY_FILE it serves HTTPS.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	if addr == "" {
		addr = ":http"
	}
	return s.serve(ctx, addr, func() (net.Listener, error) { return net.Listen("tcp", addr) })
}

// Serve is ListenAndServe on a listener the caller opened: a socket handed
// over by systemd, a unix socket, or one bound to a port chosen by the
// operating system in tests. Serve closes l when it returns.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	if l == nil {
		return errors.New("dovela: Serve needs a listener")
	}
	return s.serve(ctx, l.Addr().String(), func() (net.Listener, error) { return l, nil })
}

// httpServer is the http.Server of ListenAndServe and Serve.
func (s *Server) httpServer(ctx context.Context) *http.Server {
	t := s.settings.timeouts
	hs := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: t.ReadHeader,
		ReadTimeout:       t.Read,
		WriteTimeout:      t.Write,
		IdleTimeout:       t.Idle,
		MaxHeaderBytes:    s.settings.maxHeaderBytes,
		// "OPTIONS *" goes through the middleware (security headers, logs,
		// rate limits) instead of net/http answering it on its own.
		DisableGeneralOptionsHandler: true,
		// HTTP/2 (over TLS): fewer concurrent streams per connection than
		// net/http allows by default, so one connection cannot hold a
		// large share of the server.
		HTTP2:       &http.HTTP2Config{MaxConcurrentStreams: s.settings.h2Streams},
		ErrorLog:    slog.NewLogLogger(s.settings.logger.Handler(), slog.LevelWarn),
		BaseContext: func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
	if s.certs != nil {
		hs.TLSConfig = s.tlsConfig()
	}
	s.protocols(hs)
	s.streams.shutdown(hs)
	return hs
}

func (s *Server) serve(ctx context.Context, addr string, listen func() (net.Listener, error)) error {
	if r := s.revocations; r != nil {
		// Refreshed while the server runs, and until it has stopped: the
		// requests of the graceful shutdown are checked too.
		defer r.run(context.WithoutCancel(ctx))()
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	s.logMemory()
	defer memWatch.start(s.mem, s.settings.logger)()
	t := s.settings.timeouts
	hs := s.httpServer(ctx)
	var running atomic.Int64 // requests being handled
	var limit *limitListener
	if n := s.mem.conns; n > 0 {
		limit = newLimitListener(n)
		limit.drainFrom(s.settings.drainAt)
		hs.ConnState = limit.connState
		hs.ConnContext = func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connKey{}, c) }
	}
	s.trackConnTrust(hs)
	hs.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		running.Add(1)
		defer running.Add(-1)
		if limit != nil {
			// A connection with a request in progress never gives way.
			if c := limit.conn(r.Context()); c != nil {
				limit.serving(c, 1)
				defer limit.serving(c, -1)
			}
			limit.mark(w, r)
		}
		s.handler.ServeHTTP(w, r)
	})
	errc := make(chan error, 1)
	go func() {
		l, err := listen()
		if err != nil {
			errc <- err
			return
		}
		s.listenerWarnings(l)
		if s.mem.socket > 0 {
			l = bufferListener{Listener: l, size: s.mem.socket}
		}
		if limit != nil {
			limit.Listener = l
			l = limit
		}
		s.settings.logger.Info("dovela: listening", "addr", addr, "tls", s.certs != nil, "app", s.manifest.App.Name, "endpoints", len(s.manifest.Endpoints))
		if s.certs != nil {
			errc <- hs.ServeTLS(l, "", "")
			return
		}
		errc <- hs.Serve(l)
	}()
	if len(s.settings.transports) == 0 {
		select {
		case err := <-errc:
			// The listener failed for good, but requests may still be running.
			sctx, cancel := context.WithTimeout(context.Background(), t.Shutdown)
			defer cancel()
			return errors.Join(err, s.stopHTTP(sctx, hs, &running))
		case <-ctx.Done():
		}
		// A second signal ends the process at once instead of waiting
		// for the graceful shutdown.
		stop()
		s.settings.logger.Info("dovela: shutting down")
		sctx, cancel := context.WithTimeout(context.Background(), t.Shutdown)
		defer cancel()
		if err := s.stopHTTP(sctx, hs, &running); err != nil {
			return err
		}
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}

	// With other transports: the first failure of any of them stops all.
	terrc := make(chan error, len(s.settings.transports))
	wg := s.serveTransports(context.WithoutCancel(ctx), terrc)
	var failed error
	httpDone := false
	select {
	case err := <-errc:
		httpDone = true
		failed = err
	case err := <-terrc:
		failed = err
	case <-ctx.Done():
	}
	stop()
	if failed != nil {
		s.settings.logger.Error("dovela: shutting down after a failure", "error", failed)
	} else {
		s.settings.logger.Info("dovela: shutting down")
	}
	sctx, cancel := context.WithTimeout(context.Background(), t.Shutdown)
	defer cancel()
	var errs []error
	var sd sync.WaitGroup
	sd.Go(func() {
		if err := s.shutdownTransports(sctx); err != nil {
			errs = append(errs, err)
		}
	})
	// Also when the listener failed for good: requests may still be running.
	herr := s.stopHTTP(sctx, hs, &running)
	if herr == nil && !httpDone {
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
			herr = err
		}
	}
	sd.Wait()
	served := make(chan struct{})
	go func() { wg.Wait(); close(served) }()
	select {
	case <-served:
	case <-sctx.Done():
		errs = append(errs, errors.New("dovela: shutdown: a transport did not stop in time"))
	}
	for {
		select {
		case err := <-terrc:
			errs = append(errs, err)
			continue
		default:
		}
		break
	}
	return errors.Join(append([]error{failed, herr}, errs...)...)
}

// closeWait is how long handlers get to return once the connections they were
// answering are closed, at the end of the shutdown timeout.
const closeWait = 3 * time.Second

// stopHTTP shuts hs down within ctx. The connections still busy by then are
// closed, which cancels their requests, and their handlers get closeWait to
// return: they may be using what Service.OnStop is about to close.
func (s *Server) stopHTTP(ctx context.Context, hs *http.Server, running *atomic.Int64) error {
	s.invoked.stop()
	err := hs.Shutdown(ctx)
	// hs knows nothing of the connections that are now WebSockets, which are
	// saying goodbye.
	for err == nil && running.Load() > 0 {
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err == nil {
		return nil
	}
	s.streams.abandon()
	_ = hs.Close()
	for end := time.Now().Add(closeWait); running.Load() > 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	return fmt.Errorf("dovela: shutdown: %w", err)
}

// adapt wraps a generated route with authentication, the handler timeout and
// error rendering.
func (s *Server) adapt(r Route, auth *routeAuth, opts *routeOptions) http.Handler {
	conditional := s.conditionalGET(r)
	streaming, socket := s.streaming(r)
	// A WebSocket whose handshake reads cookies (cookie:"name" or the whole
	// Cookie header) is opened with the user's cookies, so
	// HTTP_CORS_ORIGINS=* does not open it to every site.
	cookieSocket := socket && s.readsCookies(r.ID)
	// A route that answers with files: ServeFile needs the limit and the
	// memory budget.
	var file *fileServing
	if ep, ok := s.manifest.Endpoint(r.ID); ok && len(ep.FileTypes) > 0 {
		file = &fileServing{limit: s.settings.maxFileBytes, srv: s}
	}
	if h := s.idempotentHandle(r, opts); h != nil && !streaming {
		r.Handle = h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if m, ok := w.(*missWriter); ok {
			w = m.ResponseWriter // a route took the request
		}
		setRoute(req, r.ID, r.Path)
		if ri := info(req.Context()); ri != nil {
			// From here on the request has the options of its route: its
			// body is read under the limit of the endpoint.
			ri.opts = opts
			if ri.body != nil {
				if opts.limits.body > 0 {
					ri.body.limit = opts.limits.body
				}
				if opts.limits.extended {
					ri.body.share = s.extendedBodies
				}
			}
		}
		if sim.IsSimulation(req.Context()) && sim.Target(req.Context()) != r.ID {
			// The simulated URL leads to a route other than the endpoint that
			// was checked to be simulable: never run it, with authentication
			// bypassed and possibly side effects that are not rolled back.
			s.writeError(w, req, errSimulationMismatch)
			return
		}
		if inv := invocationOf(req.Context()); inv != nil && inv.target != r.ID {
			// Server.Invoke built a URL that leads to another route (a more
			// specific pattern won): never run an operation other than the
			// one asked for.
			s.writeError(w, req, errNotFound)
			return
		}
		// Before anything that the route itself answers, so that every one
		// of its responses carries the dates, errors included.
		opts.lifecycle.set(w.Header())
		// Order: the headers that every answer of the route carries are set
		// above this line, so that the 429 of the limit has them too.
		if !s.limitEndpointIP(w, req, opts) {
			return
		}
		if inv := invocationOf(req.Context()); inv != nil && inv.refused != nil {
			s.writeError(w, req, inv.refused)
			return
		}
		var ends uint64 // see admitStream
		if streaming {
			ends = s.streams.ends.Load()
		}
		if socket {
			opened, err := s.handshake(w, req, auth, cookieSocket)
			if err != nil {
				s.writeError(w, req, err)
				return
			}
			req = opened
		}
		ctx := req.Context()
		if auth.secured() {
			ri := info(ctx)
			p, err := s.authenticate(req, auth, ri)
			if err != nil {
				challenge(w.Header(), auth, err, ri)
				s.writeError(w, req, err)
				return
			}
			if ri != nil {
				ri.scheme, ri.subject = p.Scheme, p.Subject
			}
			if !s.limitCaller(w, req, p) || !s.limitEndpointCaller(w, req, opts, p) {
				return
			}
			ctx = ContextWithPrincipal(ctx, p)
		}
		if streaming {
			s.streamHandler(w, req.WithContext(ctx), r, auth, ends)
			return
		}
		release, ok := s.enterClient(ctx, w, req)
		if !ok {
			return
		}
		defer release()
		if file != nil {
			ctx = withFileServing(ctx, file)
		}
		restore := s.applyTimeouts(w, req, opts)
		defer restore()
		ctx, cancel := context.WithTimeout(ctx, s.handlerTimeout(opts))
		defer cancel()
		req = req.WithContext(ctx)
		if conditional {
			if inm := req.Header.Get("If-None-Match"); inm != "" {
				w = &notModifiedWriter{ResponseWriter: w, ifNoneMatch: inm}
			}
		}
		tw := &trackingWriter{ResponseWriter: w}
		if err := r.Handle(tw, req); err != nil {
			if tw.wrote {
				s.settings.logger.ErrorContext(req.Context(), "dovela: handler failed after writing the response", "route", r.ID, "error", err, "request_id", RequestID(req.Context()))
				return
			}
			restore() // before the answer is written, not only once it was
			s.writeError(w, req, err)
		}
	})
}

// register adds a pattern to mux, returning the conflict net/http would
// panic with (overlapping routes) as an error.
func register(mux *http.ServeMux, pattern string, h http.Handler) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%v", v)
		}
	}()
	mux.Handle(pattern, h)
	return nil
}

// simulationFunc returns the docs UI's simulation runner, or nil when
// simulation is not possible.
func (s *Server) simulationFunc() func(ctx context.Context, id string, req sim.Request) (*sim.Result, error) {
	if len(s.settings.simulators) == 0 || !s.manifest.Simulation.Safe {
		return nil
	}
	sem := make(chan struct{}, 2)
	return func(ctx context.Context, id string, req sim.Request) (*sim.Result, error) {
		ep, ok := s.manifest.Endpoint(id)
		if !ok {
			return nil, sim.ErrNotSimulable
		}
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		h := s.withMiddleware(s.routes, false)
		// The User-Agent of the simulated request is the reader's browser,
		// never one the reader typed.
		ctx = context.WithValue(ctx, docsAgentKey{}, UserAgent(ctx))
		res, err := sim.Run(ctx, h, s.beginSimulation, ep, req)
		if res != nil && res.RollbackError != nil {
			s.settings.logger.ErrorContext(ctx, "dovela: rolling back a simulation failed", "endpoint", id, "error", res.RollbackError.Error())
		}
		return res, err
	}
}

// beginSimulation starts the always-rolled-back unit of work of every
// database. If one cannot start, those already started are rolled back.
func (s *Server) beginSimulation(ctx context.Context) (context.Context, func() error, error) {
	var rollbacks []func() error
	rollback := func() error {
		var errs []error
		for i := len(rollbacks) - 1; i >= 0; i-- {
			errs = append(errs, rollbacks[i]())
		}
		return errors.Join(errs...)
	}
	for _, sm := range s.settings.simulators {
		next, rb, err := sm.BeginSimulation(ctx)
		if err != nil {
			_ = rollback()
			return nil, nil, err
		}
		ctx = next
		rollbacks = append(rollbacks, rb)
	}
	return ctx, rollback, nil
}

// Simulating reports whether ctx belongs to a simulation run from the docs
// UI. Database integrations use it to refuse a statement that is not in a
// simulation's transaction, which the rollback would not undo.
func Simulating(ctx context.Context) bool { return sim.IsSimulation(ctx) }

// sendFunc returns the docs UI's traced send: a real request that runs through
// the complete middleware chain (authentication, rate limits, CORS, access
// logs) as if it came from the reader's own address, with a trace recorder
// attached so the UI can show what happened inside. Nothing is bypassed or
// rolled back.
func (s *Server) sendFunc() func(r *http.Request, id string, req sim.Request) (*sim.Result, error) {
	sem := make(chan struct{}, 4)
	return func(r *http.Request, id string, req sim.Request) (*sim.Result, error) {
		ep, ok := s.manifest.Endpoint(id)
		if !ok {
			return nil, sim.ErrUnknownEndpoint
		}
		ctx := r.Context()
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		// The reader's address as the outer request resolved it (proxies
		// included); the inner request carries no forwarding headers.
		remote := r.RemoteAddr
		if ip := ClientIP(ctx); ip != "" {
			remote = net.JoinHostPort(ip, "0")
		}
		// The reader's request passed the host check (withAllowedHosts); the
		// inner one has no Host of its own. Its User-Agent, for UserAgent,
		// is the reader's browser, never one the reader typed.
		ctx = context.WithValue(ctx, docsAgentKey{}, UserAgent(ctx))
		return sim.Trace(context.WithValue(ctx, hostCheckedKey{}, true), s.handler, ep, req, remote)
	}
}

// missWriter turns the answers of the router itself to a request that no route
// takes (404, and 405 with its Allow header) into problem documents. Routes
// unwrap it before they run.
type missWriter struct {
	http.ResponseWriter
	srv  *Server
	req  *http.Request
	done bool
}

func (m *missWriter) WriteHeader(code int) {
	var err error
	switch code {
	case http.StatusNotFound:
		err = errNotFound
	case http.StatusMethodNotAllowed:
		err = errMethodNotAllowed
	default: // a redirect to the clean path
		m.ResponseWriter.WriteHeader(code)
		return
	}
	m.done = true
	m.srv.writeError(m.ResponseWriter, m.req, err)
}

func (m *missWriter) Write(b []byte) (int, error) {
	if m.done {
		return len(b), nil // the plain text of net/http
	}
	return m.ResponseWriter.Write(b)
}

// conditionalGET reports whether a route answers If-None-Match by itself: a
// GET endpoint that documents an ETag response header (//dovela:header ETag).
func (s *Server) conditionalGET(r Route) bool {
	if r.Method != http.MethodGet {
		return false
	}
	ep, ok := s.manifest.Endpoint(r.ID)
	if !ok {
		return false
	}
	for _, rep := range ep.Responses {
		if rep.Status >= 200 && rep.Status < 300 {
			for _, h := range rep.Headers {
				if strings.EqualFold(h.Name, "ETag") {
					return true
				}
			}
		}
	}
	return false
}

// notModifiedWriter turns a 200 response into 304 Not Modified, without a
// body, when the client already has the version the handler tagged: its
// If-None-Match names the response's ETag (weak comparison, RFC 9110 §13.1.2).
// The 304 keeps the other headers, ETag included.
type notModifiedWriter struct {
	http.ResponseWriter
	ifNoneMatch string
	wroteHeader bool
	discard     bool
}

func (n *notModifiedWriter) WriteHeader(code int) {
	if n.wroteHeader {
		return
	}
	n.wroteHeader = true
	if code == http.StatusOK && etag.Matches(n.ifNoneMatch, n.Header().Get("ETag")) {
		h := n.Header()
		h.Del("Content-Type")
		h.Del("Content-Length")
		h.Del("Content-Disposition")
		n.discard = true
		code = http.StatusNotModified
	}
	n.ResponseWriter.WriteHeader(code)
}

func (n *notModifiedWriter) Write(b []byte) (int, error) {
	if !n.wroteHeader {
		n.WriteHeader(http.StatusOK)
	}
	if n.discard {
		return len(b), nil
	}
	return n.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (n *notModifiedWriter) Unwrap() http.ResponseWriter { return n.ResponseWriter }

// trackingWriter remembers whether the response has started, so a late error
// is logged instead of corrupting the response.
type trackingWriter struct {
	http.ResponseWriter
	wrote bool
}

func (t *trackingWriter) WriteHeader(code int) {
	// Once the call returns: a status that net/http refuses (it panics)
	// starts nothing.
	t.ResponseWriter.WriteHeader(code)
	t.wrote = true
}

func (t *trackingWriter) Write(b []byte) (int, error) {
	t.wrote = true
	return t.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (t *trackingWriter) Unwrap() http.ResponseWriter { return t.ResponseWriter }

// docsLanguage is the default language of the docs UI: the one configured for
// the docs, else the API's, else English.
func docsLanguage(docs, api string) string {
	if docs != "" {
		return docs
	}
	if api != "" {
		return api
	}
	return lang.English
}
