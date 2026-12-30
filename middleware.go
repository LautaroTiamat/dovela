package dovela

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/faultinfo"
	"github.com/LautaroTiamat/dovela/internal/jsonopt"
	"github.com/LautaroTiamat/dovela/internal/kinds"
	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/resil"
	"github.com/LautaroTiamat/dovela/internal/respond"
	"github.com/LautaroTiamat/dovela/internal/textclean"
	"github.com/LautaroTiamat/dovela/internal/tracehook"
	"github.com/LautaroTiamat/dovela/rt"
	"github.com/LautaroTiamat/dovela/trace"
)

// Errors produced by the runtime itself.
var (
	errNotFound         = fault.NotFound("route_not_found", "No route matches the request.")
	errUnauthenticated  = fault.Unauthenticated("invalid_api_key", "The API key is missing or invalid.")
	errRateLimited      = fault.RateLimited("rate_limited", "Too many requests. Retry later.")
	errTimeout          = fault.Unavailable("timeout", "The request took too long to complete.")
	errInternal         = fault.Internal("internal_error", "An unexpected error occurred.")
	errCORS             = fault.Forbidden("cors_origin_not_allowed", "This origin may not call the API from a browser.")
	errMethodNotAllowed = &statusError{status: http.StatusMethodNotAllowed, code: "method_not_allowed", message: "The method is not allowed for this resource."}
	// Only simulations see it, never API clients.
	errSimulationMismatch = &statusError{status: http.StatusConflict, code: "simulation_mismatch", message: "The simulated request leads to another endpoint, which was not run."}
)

// errPanic ends the spans a panic left open; the log has its value.
var errPanic = errors.New("panic")

// statusError covers the few protocol errors that have no fault kind.
type statusError struct {
	status  int
	code    string
	message string
}

func (e *statusError) Error() string { return e.code + ": " + e.message }

type ctxKey int

const infoKey ctxKey = iota

// requestInfo is shared by the middleware and the route adapter.
type requestInfo struct {
	id      string
	route   string // endpoint ID
	pattern string // path pattern of the route
	ip      string
	ua      string // the User-Agent, cleaned (see userAgent)
	code    string // problem code of an error response
	// notImplemented is set when the error response is a 501 problem (a
	// fault.KindNotImplemented error), which the access log reports at WARN.
	notImplemented bool
	// closed is set when the client went away before an error could be
	// answered: nothing was sent, and logs and metrics report status 499.
	closed bool

	// Authentication, for the access log: the scheme and subject of the
	// caller, why a token was rejected, and whether one was sent.
	scheme, subject, authErr string
	tokenSent                bool

	// release gives back the slot of HTTP_MAX_IN_FLIGHT; nil without one.
	release func()
	// body guards the body of the request; nil without one. A file response
	// (ServeFile) counts the room it holds in the budget.
	body *bodyGuard
	// stream describes the event stream that was the response; nil otherwise.
	stream *StreamEvent
	// base is the context of the request before the observers added theirs,
	// for the messages of a WebSocket.
	base context.Context
	// observing are the contexts each observer returned; nil with fewer than two.
	observing []context.Context
	// clientCert is the verified client certificate of the connection, with
	// HTTP_TLS_CLIENT_CA_FILE; nil without one (mtls.go).
	clientCert *clientCert
	// What LogAttrs added to the access-log line of the request, and the
	// first attribute that it left out, with the reason (logattrs.go).
	logMu               sync.Mutex
	logAttrs            []slog.Attr
	logDrop, logDropKey string
	// opts are the options of the route that took the request (routeopts.go);
	// nil before a route takes it.
	opts *routeOptions
	// limit names the limit that refused the request with a 429, for the
	// access log.
	limit string
}

func info(ctx context.Context) *requestInfo {
	ri, _ := ctx.Value(infoKey).(*requestInfo)
	return ri
}

// clientGone reports whether the request was cancelled, which means that its
// client went away. The context that a handler gets is a child of the
// request's, and a child is cancelled a moment after its parent is. The wait
// for body memory listens to the parent (bodyGuard), so its error can be here
// before the child knows: the parent is asked too.
func clientGone(r *http.Request) bool {
	ctx := r.Context()
	if errors.Is(ctx.Err(), context.Canceled) {
		return true
	}
	ri := info(ctx)
	return ri != nil && ri.body != nil && errors.Is(ri.body.ctx.Err(), context.Canceled)
}

func setRoute(r *http.Request, id, pattern string) {
	if ri := info(r.Context()); ri != nil {
		ri.route, ri.pattern = id, pattern
	}
}

// RequestID returns the request ID Dovela assigned to the request of ctx (it
// echoes a well-formed incoming X-Request-ID, or generates one).
func RequestID(ctx context.Context) string {
	if ri := info(ctx); ri != nil {
		return ri.id
	}
	return ""
}

// ClientIP returns the client IP Dovela resolved for the request of ctx,
// honoring HTTP_TRUSTED_PROXIES.
func ClientIP(ctx context.Context) string {
	if ri := info(ctx); ri != nil {
		return ri.ip
	}
	return ""
}

// UserAgent returns the User-Agent of the request of ctx, as the client sent
// it, without control or format characters or invalid UTF-8 and cut to at
// most 512 bytes; "" without one. Calls made with Server.Invoke have the
// User-Agent of Call.Header. grpcdovela and messaging fill it in only for an
// operation that declares a User-Agent header parameter, from a field of the
// gRPC request or from the message, and messaging also from the route's
// headers. The messages of a WebSocket have the
// one of the request that opened it, and a request sent or simulated from the
// docs UI has the one of the reader's browser. Clients choose it freely:
// record it, never trust it.
func UserAgent(ctx context.Context) string {
	if ri := info(ctx); ri != nil {
		return ri.ua
	}
	return ""
}

// maxUserAgent is the longest User-Agent that UserAgent returns, in bytes.
const maxUserAgent = 512

// docsAgentKey carries the User-Agent of the docs reader into the requests
// that the docs UI runs for them (send, simulate), so that a User-Agent the
// reader types is never the one that UserAgent reports. The middleware uses
// it once: it hides the key from the context of the request it serves.
type docsAgentKey struct{}

// userAgent returns the User-Agent that UserAgent reports for r: the first
// User-Agent header, cleaned (see textclean), or the one of the docs reader,
// with fromDocs set.
func userAgent(r *http.Request) (ua string, fromDocs bool) {
	if ua, ok := r.Context().Value(docsAgentKey{}).(string); ok {
		return ua, true
	}
	return cleanUserAgent(firstHeader(r.Header, "User-Agent")), false
}

// cleanUserAgent removes the characters of ua that textclean hides, cuts it
// to maxUserAgent bytes and trims its spaces. The printable ASCII that
// browsers send is returned without allocating.
func cleanUserAgent(ua string) string {
	return strings.TrimSpace(textclean.Clean(strings.TrimSpace(ua), "", maxUserAgent))
}

// chain wraps the root handler with the full middleware stack.
func (s *Server) chain(h http.Handler) http.Handler { return s.withMiddleware(h, true) }

// withMiddleware builds the stack. Simulations (full=false) keep panic
// recovery, body limits and security headers, but skip access logs, CORS and
// rate limiting (the docs UI applies its own limits).
func (s *Server) withMiddleware(h http.Handler, full bool) http.Handler {
	limiter := s.newLimitGate(s.settings.rateLimit, s.settings.rateBurst, "ip:")
	var inFlight chan struct{}
	if full && s.settings.maxInFlight > 0 {
		inFlight = make(chan struct{}, s.settings.maxInFlight)
		s.inFlight = inFlight
	}
	hooks := joinHooks(s.settings.observers)
	if full {
		s.hooks = hooks
	}
	audit := full && s.auditing()
	checkHost := full && len(s.settings.allowedHosts) > 0
	shaped := full && s.settings.shapesResponses()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ua, fromDocs := userAgent(r)
		ri := &requestInfo{id: requestID(r), ip: s.clientIP(r), ua: ua}
		parent := r.Context()
		if fromDocs {
			// The reader's User-Agent is for this request alone: a
			// Server.Invoke made with its context has the one of its
			// Call.Header.
			parent = context.WithValue(parent, docsAgentKey{}, nil)
		}
		ctx := lang.With(context.WithValue(parent, infoKey, ri), s.settings.language)
		if s.breakers != nil {
			ctx = resil.With(ctx, s.breakers)
		}
		if s.settings.jsonCaseSensitive {
			ctx = jsonopt.WithCaseSensitiveNames(ctx)
		}
		ri.base = ctx
		r = r.WithContext(ctx)
		inv := invocationOf(ctx)
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		if shaped && inv == nil {
			s.shape(sw, r)
		}
		observed := full && len(s.settings.observers) > 0 && s.observable(r.URL.Path)
		if observed {
			r = s.startObserving(r, hooks)
		}

		defer func() {
			sw.finish()
			if v := recover(); v != nil {
				tracehook.EndOpen(r.Context(), errPanic)
				if v == http.ErrAbortHandler {
					// The handler cuts the connection on purpose. net/http does
					// it, after the request is reported like any other.
					ri.code = codeAborted
					if !sw.wrote {
						sw.status = http.StatusInternalServerError
					}
					defer panic(v)
				} else {
					s.settings.logger.ErrorContext(r.Context(), "dovela: panic", "panic", v, "request_id", ri.id, "route", ri.route, "stack", string(debug.Stack()))
					if !sw.wrote {
						s.writeError(sw, r, errInternal)
					}
				}
			}
			if observed {
				s.endObserving(r, ri, sw, start)
			}
			if full && r.URL.Path != "/healthz" && r.URL.Path != "/readyz" {
				s.logAccess(r, ri, sw, time.Since(start))
				if audit {
					s.auditRequest(r, ri, sw.final(ri), start)
				}
			}
			if ri.closed && !sw.wrote {
				// Nobody should be reading, but without a status net/http and
				// Server.Invoke would report work that was abandoned as a 200:
				// to a client that only closed its sending side, or to a broker
				// that would then drop the message.
				w.WriteHeader(statusClientClosed)
			}
		}()

		hdr := sw.Header()
		s.securityHeaders(hdr, r, ri.id)

		if full {
			if checkHost && inv == nil && r.URL.Path != "/healthz" && r.URL.Path != "/readyz" &&
				r.Context().Value(hostCheckedKey{}) == nil && !s.hostAllowed(r.Host) {
				s.writeError(sw, r, errMisdirected)
				return
			}
			if s.clientCAs != nil && s.clientCertGate(sw, r, ri) {
				return
			}
			if inv != nil && !s.observable(r.URL.Path) {
				// Server.Invoke runs operations, never health checks or docs.
				s.writeError(sw, r, errNotFound)
				return
			}
			// Other requests get their CORS headers before the rate limit,
			// so that a browser can read a 429; preflights are answered
			// after it, so that they cost a token like any request.
			preflight := corsPreflight(r)
			if !preflight && s.handleCORS(sw, r) {
				return
			}
			// Calls from transports without a network peer (Server.Invoke
			// with no RemoteAddr) have no address to limit.
			if limiter != nil && r.URL.Path != "/healthz" && r.URL.Path != "/readyz" && (inv == nil || !inv.internal) {
				if ok, retry := s.allow(r.Context(), limiter, s.clientKey(ri.ip)); !ok {
					s.refuseRate(sw, r, "ip", retry)
					return
				}
			}
			if preflight && s.handleCORS(sw, r) {
				return
			}
			if r.RequestURI == "*" {
				s.generalOptions(sw, r)
				return
			}
			if s.underPressure() && s.observable(r.URL.Path) {
				// Out of memory: refused before anything is read, and the
				// connection closed, which frees its buffers.
				memWatch.refused.Add(1)
				hdr.Set("Connection", "close")
				s.writeError(sw, r, ErrOverloaded)
				return
			}
			if inFlight != nil && s.observable(r.URL.Path) {
				if ri.release = admit(r.Context(), inFlight, s.settings.queueTimeout); ri.release == nil {
					s.writeError(sw, r, ErrOverloaded)
					return
				}
				defer func() {
					if ri.release != nil { // a stream gave it back
						ri.release()
					}
				}()
			}
		}
		if r.Body != nil && r.Body != http.NoBody {
			if encodedBody(r.Header) {
				s.writeError(sw, r, errContentEncoding)
				return
			}
			g := s.guardBody(sw, r)
			r.Body = g
			ri.body = g
			defer g.release()
		}
		h.ServeHTTP(sw, r)
	})
}

// observable reports whether requests to path reach the observers: health
// checks and the docs do not.
func (s *Server) observable(path string) bool {
	if path == "/healthz" || path == "/readyz" {
		return false
	}
	if d := s.settings.docs; d != nil && (path == d.Prefix || strings.HasPrefix(path, d.Prefix+"/")) {
		return false
	}
	return true
}

// startObserving hands the request to every observer and attaches the span
// hooks to its context.
func (s *Server) startObserving(r *http.Request, hooks *trace.Hooks) *http.Request {
	ri := info(r.Context())
	for _, o := range s.settings.observers {
		if o.RequestStart != nil {
			if ctx := o.RequestStart(r); ctx != nil {
				r = r.WithContext(ctx)
			}
		}
		if len(s.settings.observers) > 1 {
			ri.observing = append(ri.observing, r.Context())
		}
	}
	if hooks != nil {
		r = r.WithContext(trace.WithHooks(r.Context(), hooks))
	}
	return r
}

// observerCtx is the context that the RequestStart of observer i returned: the
// ones after it may have put a span of their own over its span.
func (ri *requestInfo) observerCtx(ctx context.Context, i int) context.Context {
	if i < len(ri.observing) {
		return ri.observing[i]
	}
	return ctx
}

// endObserving reports the finished request to the observers, in reverse
// order, like nested spans.
func (s *Server) endObserving(r *http.Request, ri *requestInfo, sw *statusWriter, start time.Time) {
	e := RequestEvent{
		Method: r.Method, Route: ri.pattern, Endpoint: ri.route, Status: sw.final(ri), Code: ri.code,
		Bytes: sw.bytes, Start: start, Duration: time.Since(start), RequestID: ri.id,
		Stream: ri.stream != nil,
	}
	if inv := invocationOf(r.Context()); inv != nil {
		e.Transport = inv.transport
	}
	for i := len(s.settings.observers) - 1; i >= 0; i-- {
		if end := s.settings.observers[i].RequestEnd; end != nil {
			end(ri.observerCtx(r.Context(), i), e)
		}
	}
}

// hookCtxs are the contexts the SpanStart of each observer returned, for its
// other hooks: the last one carries the spans of the others on top.
type hookCtxs []context.Context

type hookCtxsKey struct{}

func (c hookCtxs) of(ctx context.Context, i int) context.Context {
	if i < len(c) {
		return c[i]
	}
	return ctx
}

// joinHooks combines the span hooks of the observers into one, or nil if
// none has any.
func joinHooks(obs []Observer) *trace.Hooks {
	var hs []*trace.Hooks
	for _, o := range obs {
		if o.Spans != nil {
			hs = append(hs, o.Spans)
		}
	}
	switch len(hs) {
	case 0:
		return nil
	case 1:
		return hs[0]
	}
	return &trace.Hooks{
		SpanStart: func(ctx context.Context, sp trace.SpanInfo) context.Context {
			ctxs := make(hookCtxs, len(hs))
			for i, h := range hs {
				if h.SpanStart != nil {
					ctx = h.SpanStart(ctx, sp)
				}
				ctxs[i] = ctx
			}
			return context.WithValue(ctx, hookCtxsKey{}, ctxs)
		},
		SpanAttribute: func(ctx context.Context, key string, value any) {
			ctxs, _ := ctx.Value(hookCtxsKey{}).(hookCtxs)
			for i, h := range hs {
				if h.SpanAttribute != nil {
					h.SpanAttribute(ctxs.of(ctx, i), key, value)
				}
			}
		},
		SpanEnd: func(ctx context.Context, sp trace.SpanInfo, err error) {
			ctxs, _ := ctx.Value(hookCtxsKey{}).(hookCtxs)
			for i := len(hs) - 1; i >= 0; i-- {
				if hs[i].SpanEnd != nil {
					hs[i].SpanEnd(ctxs.of(ctx, i), sp, err)
				}
			}
		},
		Query: func(ctx context.Context, q trace.Query) {
			ctxs, _ := ctx.Value(hookCtxsKey{}).(hookCtxs)
			for i, h := range hs {
				if h.Query != nil {
					h.Query(ctxs.of(ctx, i), q)
				}
			}
		},
	}
}

// securityHeaders sets the request ID and the security headers of every
// response. The values share one array, allocated once per response instead
// of once per header; each header gets a slice capped at its own element, so
// appending to one (Header.Add) never overwrites the next. Keys are already
// canonical, as Header.Set would make them.
func (s *Server) securityHeaders(h http.Header, r *http.Request, id string) {
	v := [...]string{
		id,
		"nosniff",
		"DENY",
		"no-referrer",
		"default-src 'none'; frame-ancestors 'none'; base-uri 'none'",
		"same-origin",
		"no-store",
	}
	vals := v[:] // escapes once, as one array
	h["X-Request-Id"] = vals[0:1:1]
	h["X-Content-Type-Options"] = vals[1:2:2]
	h["X-Frame-Options"] = vals[2:3:3]
	h["Referrer-Policy"] = vals[3:4:4]
	h["Content-Security-Policy"] = vals[4:5:5]
	h["Cross-Origin-Resource-Policy"] = vals[5:6:6]
	h["Cache-Control"] = vals[6:7:7]
	if s.overHTTPS(r) {
		h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	}
}

// handleCORS answers preflights and decorates allowed cross-origin requests.
// It returns true when the request was fully handled.
func (s *Server) handleCORS(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	h := w.Header()
	if origin != "" || len(s.settings.corsOrigins) > 0 || len(s.settings.corsPatterns) > 0 {
		// Also without an origin: a cache must not give this answer to a page
		// that needs the headers below.
		h.Add("Vary", "Origin")
	}
	if origin == "" {
		return false
	}
	allowed := ""
	for _, o := range s.settings.corsOrigins {
		if o == "*" {
			allowed = "*"
			break
		}
		if strings.EqualFold(o, origin) {
			allowed = origin
			break
		}
	}
	if allowed == "" && matchOriginPatterns(s.settings.corsPatterns, origin) {
		allowed = origin
	}
	preflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
	if allowed == "" {
		if preflight {
			s.writeError(w, r, errCORS)
			return true
		}
		return false
	}
	h.Set("Access-Control-Allow-Origin", allowed)
	h.Set("Access-Control-Expose-Headers", s.corsExpose)
	if preflight {
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE")
		h.Set("Access-Control-Allow-Headers", s.corsHeaders)
		h.Set("Access-Control-Max-Age", s.settings.corsMaxAge)
		s.privateNetwork(h, r.Header.Get("Access-Control-Request-Private-Network"), origin)
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}

// corsPreflight reports whether r is a CORS preflight, which handleCORS
// answers: an OPTIONS request with Origin and Access-Control-Request-Method.
func corsPreflight(r *http.Request) bool {
	return r.Method == http.MethodOptions && firstHeader(r.Header, "Origin") != "" &&
		firstHeader(r.Header, "Access-Control-Request-Method") != ""
}

// corsAllowHeaders lists the request headers browsers may send from another
// origin: Content-Type, X-Request-ID, the API key header, Authorization when
// some endpoint accepts bearer tokens, and the header parameters of the
// endpoints (If-Match, X-Caller…), and Content-Disposition when an endpoint
// takes uploads (the name of the file), each once. Headers that a page can never
// set (forbiddenRequestHeader) are left out.
func corsAllowHeaders(m *model.Manifest) string {
	key := "X-API-Key"
	if m != nil && m.Security.APIKeyHeader != "" {
		key = m.Security.APIKeyHeader
	}
	list := []string{"Content-Type", "X-Request-ID", key}
	if m != nil && slices.ContainsFunc(m.Endpoints, func(ep model.Endpoint) bool { return model.HasScheme(ep.Security, model.SecurityBearer) }) {
		list = append(list, "Authorization")
	}
	seen := map[string]bool{}
	for _, h := range list {
		seen[http.CanonicalHeaderKey(h)] = true
	}
	var params []string
	if m != nil {
		for _, ep := range m.Endpoints {
			if len(ep.UploadTypes) > 0 && !seen["Content-Disposition"] {
				// A front end on another origin names the file it uploads.
				seen["Content-Disposition"] = true
				params = append(params, "Content-Disposition")
			}
			for _, p := range ep.Params {
				if c := http.CanonicalHeaderKey(p.Name); p.In == "header" && !seen[c] {
					seen[c] = true
					params = append(params, p.Name)
				}
			}
		}
	}
	slices.Sort(params)
	return strings.Join(slices.DeleteFunc(append(list, params...), forbiddenRequestHeader), ", ")
}

// forbiddenRequestHeader reports whether k is a forbidden request-header name
// of the Fetch standard. A page can never set such a header, so listing it in
// Access-Control-Allow-Headers grants nothing and only misleads.
func forbiddenRequestHeader(k string) bool {
	k = http.CanonicalHeaderKey(k)
	if strings.HasPrefix(k, "Proxy-") || strings.HasPrefix(k, "Sec-") {
		return true
	}
	switch k {
	case "Accept-Charset", "Accept-Encoding", "Access-Control-Request-Headers", "Access-Control-Request-Method",
		"Access-Control-Request-Private-Network", "Connection", "Content-Length", "Cookie", "Cookie2", "Date", "Dnt",
		"Expect", "Host", "Keep-Alive", "Origin", "Referer", "Set-Cookie", "Te", "Trailer", "Transfer-Encoding",
		"Upgrade", "Via":
		return true
	}
	return false
}

// forbiddenResponseHeader reports whether k is a forbidden response-header
// name of the Fetch standard. A page can never read Set-Cookie or
// Set-Cookie2, so they are never listed in Access-Control-Expose-Headers.
func forbiddenResponseHeader(k string) bool {
	k = http.CanonicalHeaderKey(k)
	return k == "Set-Cookie" || k == "Set-Cookie2"
}

// corsExposeHeaders lists the response headers that cross-origin browsers may
// read: the ones Dovela sets and every header declared with //dovela:header,
// except those that a page can never read (forbiddenResponseHeader).
func corsExposeHeaders(m *model.Manifest) string {
	list := []string{"X-Request-ID", "Location", "Retry-After", "ETag"}
	seen := map[string]bool{}
	for _, h := range list {
		seen[http.CanonicalHeaderKey(h)] = true
	}
	var declared []string
	if m != nil {
		for _, ep := range m.Endpoints {
			if len(ep.FileTypes) > 0 && !seen["Content-Disposition"] {
				// A front end on another origin reads the name of a file.
				seen["Content-Disposition"] = true
				declared = append(declared, "Content-Disposition")
			}
			if len(ep.UploadTypes) > 0 && !seen["Accept"] {
				// A 415 unsupported_upload_type lists the accepted types in
				// Accept, which a front end on another origin reads.
				seen["Accept"] = true
				declared = append(declared, "Accept")
			}
			// The dates of an endpoint (//dovela:deprecation, //dovela:sunset).
			if ep.Deprecation != "" && !seen["Deprecation"] {
				seen["Deprecation"] = true
				declared = append(declared, "Deprecation")
			}
			if ep.Sunset != "" && !seen["Sunset"] {
				seen["Sunset"] = true
				declared = append(declared, "Sunset")
			}
			for _, r := range ep.Responses {
				for _, h := range r.Headers {
					if c := http.CanonicalHeaderKey(h.Name); !seen[c] {
						seen[c] = true
						declared = append(declared, h.Name)
					}
				}
			}
		}
	}
	slices.Sort(declared)
	return strings.Join(slices.DeleteFunc(append(list, declared...), forbiddenResponseHeader), ", ")
}

func (s *Server) logAccess(r *http.Request, ri *requestInfo, sw *statusWriter, d time.Duration) {
	level := slog.LevelInfo
	status := sw.final(ri)
	switch {
	case ri.closed:
		// The client's choice, not a problem of the request.
	case status >= 500 && !ri.notImplemented && ri.code != ErrOverloaded.Code() && ri.code != ErrDependencyUnavailable.Code() && ri.code != ErrAuthUnavailable.Code():
		// Shed requests, calls refused by an open breaker and tokens that
		// cannot be verified during an identity provider outage are
		// expected under load or during an outage, whose cause is logged
		// once (see quietError). A fault.KindNotImplemented error is the
		// application's answer for an operation that the deployment does
		// not offer, like a 4xx. Other 501 responses (written by a handler
		// or by the docs UI) are logged as before.
		level = slog.LevelError
	case status >= 400:
		level = slog.LevelWarn
	}
	if !s.settings.logger.Enabled(r.Context(), level) {
		return
	}
	attrs := []slog.Attr{
		slog.String("method", r.Method),
		slog.String("path", r.URL.Path),
		slog.String("route", ri.route),
		slog.Int("status", status),
		slog.Int64("bytes", sw.bytes),
		slog.Float64("duration_ms", float64(d.Microseconds())/1000),
		slog.String("ip", ri.ip),
		slog.String("request_id", ri.id),
	}
	if ri.scheme != "" {
		attrs = append(attrs, slog.String("auth", ri.scheme), slog.String("subject", ri.subject))
	}
	if ri.authErr != "" {
		attrs = append(attrs, slog.String("auth_error", ri.authErr))
	}
	if ri.clientCert != nil {
		attrs = append(attrs, slog.String("client_cert", certSubject(ri.clientCert)))
	}
	if ri.limit != "" {
		attrs = append(attrs, slog.String("limit", ri.limit))
	}
	if ri.stream != nil {
		attrs = append(attrs, streamAttrs(ri.stream)...)
	}
	if inv := invocationOf(r.Context()); inv != nil && inv.transport != "" {
		attrs = append(attrs, slog.String("transport", inv.transport))
	}
	attrs = s.appendLogAttrs(r.Context(), attrs, ri)
	s.settings.logger.LogAttrs(r.Context(), level, "request", attrs...)
}

// requestID accepts a short, printable incoming X-Request-ID or generates one.
func requestID(r *http.Request) string {
	if id := firstHeader(r.Header, "X-Request-Id"); id != "" && len(id) <= 64 {
		valid := true
		for _, c := range id {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
				valid = false
				break
			}
		}
		if valid {
			return id
		}
	}
	// A request ID correlates logs; it is not a secret. math/rand/v2 draws from
	// a ChaCha8 generator per thread, seeded by the OS, without the lock that
	// crypto/rand takes on every read (which serialised busy servers).
	var b [12]byte
	binary.LittleEndian.PutUint64(b[:8], rand.Uint64())
	binary.LittleEndian.PutUint32(b[8:], rand.Uint32())
	return hex.EncodeToString(b[:])
}

// firstHeader is Header.Get for a key already in canonical form, which
// Header.Get would otherwise convert (and allocate) on every call.
func firstHeader(h http.Header, canonicalKey string) string {
	if v := h[canonicalKey]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func (s *Server) fromTrustedProxy(r *http.Request) bool {
	addr, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return s.settings.trustUnix && unixPeer(r)
	}
	return s.trusted(addr.Addr())
}

// unixPeer reports whether r came over a unix socket, whose peers have no IP
// address (RemoteAddr "@" or empty).
func unixPeer(r *http.Request) bool {
	a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	return ok && strings.HasPrefix(a.Network(), "unix")
}

func (s *Server) trusted(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	for _, p := range s.settings.trustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// clientIP returns the connection address, or — when the connection comes from
// a trusted proxy — the right-most untrusted address of X-Forwarded-For.
// Entries may carry a port ("203.0.113.7:51234", "[2001:db8::1]:443"), as some
// load balancers send them. When every address of the chain is trusted (a
// client inside a trusted network), the left-most one is the client. The
// peer of a unix socket is a trusted proxy when withTrustedProxies lists
// "unix".
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	remote, err := netip.ParseAddr(host)
	if err != nil {
		// A peer of a unix socket: a proxy on the same host, when
		// withTrustedProxies lists "unix".
		if s.settings.trustUnix && unixPeer(r) {
			if a, ok := s.proxyClient(r); ok {
				return a.Unmap().String()
			}
		}
		return host
	}
	if !s.trusted(remote) {
		if sent := s.forwardingSent(r.Header); sent != "" {
			s.noteUntrustedForwarding(r.Context(), remote, sent)
		}
		if remote.Is4() {
			return host // ParseAddr accepted it, so it is already canonical
		}
		return remote.Unmap().String()
	}
	if a, ok := s.proxyClient(r); ok {
		return a.Unmap().String()
	}
	return remote.Unmap().String()
}

// sharedSpace is the shared address space of carrier-grade NAT (RFC 6598),
// which some clusters give to their nodes and load balancers.
var sharedSpace = netip.MustParsePrefix("100.64.0.0/10")

// fwdWarnEvery is how often noteUntrustedForwarding logs at most.
const fwdWarnEvery = time.Hour

// noteUntrustedForwarding logs that a peer with a private, loopback,
// link-local or shared address sent X-Forwarded-For without being in
// HTTP_TRUSTED_PROXIES. Such a peer is most likely a proxy in front of the
// service, which then counts every client as the proxy: one rate-limit
// bucket for all, one address in the logs and the audit log, and one scope
// for the idempotency keys of anonymous callers. Public peers are left out:
// clients behind a forward proxy send the header too, and anyone may forge
// it. The first case is logged, then at most one an hour. The header itself
// is never logged: it holds client addresses and text that a client chose.
// Only the time of the last line is shared, and it is read, not written,
// until the hour is over.
func (s *Server) noteUntrustedForwarding(ctx context.Context, peer netip.Addr, sent string) {
	peer = peer.Unmap()
	if !peer.IsPrivate() && !peer.IsLoopback() && !peer.IsLinkLocalUnicast() && !sharedSpace.Contains(peer) {
		return
	}
	now, last := time.Now().UnixNano(), s.fwdWarned.Load()
	if (last != 0 && now-last < int64(fwdWarnEvery)) || !s.fwdWarned.CompareAndSwap(last, now) {
		return
	}
	s.settings.logger.WarnContext(ctx, "dovela: a peer with a private address sent "+sent+" but is not in HTTP_TRUSTED_PROXIES, so the header is ignored. "+
		"If the peer is your proxy, every client counts as the proxy: one rate limit, one address in the logs and one scope for the idempotency keys of anonymous callers. "+
		"Add its address to HTTP_TRUSTED_PROXIES, but only if that proxy "+s.forwardingRule(),
		"peer", peer.WithZone("").String())
}

// forwardedClient walks X-Forwarded-For from the right, as far as its
// entries are addresses: the first untrusted one is the client or, when all
// are trusted, the left-most. ok is false when the header holds no address.
func (s *Server) forwardedClient(r *http.Request) (client netip.Addr, ok bool) {
	parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		a, valid := forwardedAddr(parts[i])
		if !valid {
			break
		}
		if !s.trusted(a) {
			return a, true
		}
		client, ok = a, true
	}
	return client, ok
}

// forwardedAddr parses one entry of X-Forwarded-For, with or without a port.
func forwardedAddr(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil {
		return a, true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr(), true
	}
	return netip.Addr{}, false
}

// problem is an RFC 9457 problem details document.
type problem struct {
	Type      string             `json:"type"`
	Title     string             `json:"title"`
	Status    int                `json:"status"`
	Detail    string             `json:"detail,omitempty"`
	Instance  string             `json:"instance,omitempty"`
	Code      string             `json:"code"`
	RequestID string             `json:"request_id,omitempty"`
	Errors    []fault.FieldError `json:"errors,omitempty"`
	// Extensions are the extension members of a fault (WithExtension).
	Extensions map[string]string `json:"extensions,omitempty"`
}

// writeError renders err as problem+json. Internal errors are logged with
// their cause and answered with a generic message; nothing internal leaks.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) && clientGone(r) {
		// The client went away: no one reads an answer, and this is not a
		// failure of the server. Logs and metrics record 499, as nginx does.
		if ri := info(r.Context()); ri != nil {
			ri.closed, ri.code = true, codeClientClosed
		}
		s.settings.logger.DebugContext(r.Context(), "dovela: client canceled the request", "request_id", RequestID(r.Context()))
		return
	}
	p, retryAfter := s.describe(r, err)
	var ue *uploadTypeError
	if errors.As(err, &ue) {
		// The types that the upload may have (RFC 9110, 15.5.16).
		w.Header().Set("Accept", strings.Join(ue.types, ", "))
	}
	if retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.FormatInt(int64((retryAfter+time.Second-1)/time.Second), 10))
	}
	s.report(r, p, err)
	_ = respond.JSON(w, p.Status, "application/problem+json", p)
}

// describe returns the problem document of err, and when to retry if it says.
func (s *Server) describe(r *http.Request, err error) (p problem, retryAfter time.Duration) {
	tag := lang.From(r.Context())
	p = problem{Type: "about:blank", Instance: r.URL.Path, RequestID: RequestID(r.Context())}
	var se *statusError
	var mbe *http.MaxBytesError
	// The time of the request is not that of a call the application bounded by
	// itself: a fault that wraps such a timeout says what it means.
	fe, isFault := fault.As(err)
	late := errors.Is(r.Context().Err(), context.DeadlineExceeded)
	switch {
	case errors.As(err, &se):
		p.Status, p.Code, p.Detail = se.status, se.code, lang.Builtin(tag, se.code, se.message)
		if ue := (*uploadTypeError)(nil); errors.As(err, &ue) {
			p.Detail += " (" + strings.Join(ue.types, ", ") + ")"
		}
	case errors.As(err, &mbe):
		p.Status, p.Code, p.Detail = http.StatusRequestEntityTooLarge, rt.ErrBodyTooLarge.Code(), lang.Builtin(tag, rt.ErrBodyTooLarge.Code(), rt.ErrBodyTooLarge.Message())
	case errors.Is(err, context.DeadlineExceeded) && (late || !isFault),
		// Work canceled on the way out of a request whose time was up.
		errors.Is(err, context.Canceled) && late,
		// Any other error of a request whose time was up, unless the
		// application said what it means: drivers do not always wrap the
		// deadline (a SQL Server connection cut while canceling a query).
		late && !isFault:
		p.Status, p.Code, p.Detail = http.StatusServiceUnavailable, errTimeout.Code(), lang.Builtin(tag, errTimeout.Code(), errTimeout.Message())
	default:
		if isFault {
			p.Status, p.Code, p.Detail = kinds.Status(fe.Kind()), fe.Code(), lang.Builtin(tag, fe.Code(), fe.Message())
			if fe.Detail() != "" {
				p.Detail += " (" + fe.Detail() + ")"
			}
			p.Errors = fe.Fields()
			p.Extensions = fe.Extensions()
			if dropped := faultinfo.DroppedExtensions(fe); len(dropped) > 0 {
				s.logDroppedExtensions(r.Context(), fe.Code(), dropped)
			}
			retryAfter = fe.RetryAfter()
		} else {
			p.Status, p.Code, p.Detail = http.StatusInternalServerError, errInternal.Code(), lang.Builtin(tag, errInternal.Code(), errInternal.Message())
		}
	}
	p.Title = lang.Title(tag, p.Status)
	return p, retryAfter
}

// report leaves the problem in the request's record, and in the log when it is
// one of the server.
func (s *Server) report(r *http.Request, p problem, err error) {
	ri := info(r.Context())
	if ri != nil {
		ri.code = p.Code
		ri.notImplemented = p.Status == http.StatusNotImplemented
	}
	if p.Status >= 500 {
		route := ""
		if ri != nil {
			route = ri.route
		}
		switch {
		case p.Status == http.StatusNotImplemented:
			// The application's answer, not a failure: its cause, if
			// it wrapped one, only at DEBUG.
			s.settings.logger.DebugContext(r.Context(), "dovela: operation not offered", "route", route, "code", p.Code, "error", err.Error(), "request_id", p.RequestID)
		case quietError(err):
			s.settings.logger.DebugContext(r.Context(), "dovela: request refused", "route", route, "code", p.Code, "request_id", p.RequestID)
		default:
			s.settings.logger.ErrorContext(r.Context(), "dovela: request failed", "route", route, "status", p.Status, "error", err.Error(), "request_id", p.RequestID)
		}
	}
}

// logDroppedExtensions logs, at DEBUG, the names of the extensions that
// (*fault.Error).WithExtension left out of the error with the given code
// because they broke its rules. Names are cleaned and cut, since a name that
// is not constant may come from anywhere.
func (s *Server) logDroppedExtensions(ctx context.Context, code string, names []string) {
	if !s.settings.logger.Enabled(ctx, slog.LevelDebug) {
		return
	}
	for i, n := range names {
		names[i] = textclean.Clean(n, "", 64)
	}
	s.settings.logger.DebugContext(ctx, "dovela: error extensions left out", "code", code, "names", names, "request_id", RequestID(ctx))
}

// live answers the liveness probe.
func (s *Server) live(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"ok"}` + "\n"))
}

// ready runs the readiness checks. Failures are logged; responses only name
// the failing checks.
func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	type result struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	out := struct {
		Status string   `json:"status"`
		Checks []result `json:"checks,omitempty"`
	}{Status: "ok"}
	code := http.StatusOK
	errs, err := s.readiness.results(r.Context(), s.readyCache(), s.runChecks)
	if err != nil {
		// The client left while the checks ran, or they did not finish: an
		// empty answer would be a 200.
		s.writeError(w, r, err)
		return
	}
	for i, c := range s.settings.health {
		st := "ok"
		if errs[i] != nil {
			st, out.Status, code = "failed", "unavailable", http.StatusServiceUnavailable
		}
		out.Checks = append(out.Checks, result{Name: c.name, Status: st})
	}
	b, _ := json.Marshal(out)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(append(b, '\n'))
}

// statusWriter records the status and size of the response.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
	// For a response that the server caps, counts in the memory budget or
	// compresses (response.go); all zero otherwise.
	shaping
}

func (w *statusWriter) WriteHeader(code int) {
	if w.announced && w.hold(code) {
		return
	}
	// Recorded once the call returns: net/http panics on a status it cannot
	// send (over 999), and the recovery must still answer 500.
	w.ResponseWriter.WriteHeader(code)
	if !w.wrote {
		w.status, w.wrote = code, true
	}
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.held {
		return w.writeHeld(b)
	}
	w.wrote = true
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the underlying writer. A header
// held back for a body that may be compressed is written first.
func (w *statusWriter) Unwrap() http.ResponseWriter {
	if w.held {
		w.flushHeld()
	}
	return w.ResponseWriter
}

// statusClientClosed is the status logs and metrics report for a request
// whose client went away before it was answered (nginx's 499), and the one
// Server.Invoke returns when its context is canceled. Nobody is expected to
// read it over HTTP.
const (
	statusClientClosed = 499
	codeClientClosed   = "client_closed_request"
	// codeAborted is what they report when a handler panics with
	// http.ErrAbortHandler, with the status sent or else 500.
	codeAborted = "response_aborted"
)

// final is the status of the request for logs and metrics.
func (w *statusWriter) final(ri *requestInfo) int {
	if ri.closed && !w.wrote {
		return statusClientClosed
	}
	return w.status
}

// readyFor is how long the results of the readiness checks are reused.
const readyFor = time.Second

// readiness runs the readiness checks for /readyz and Server.Ready. /readyz
// reuses results for readyFor, and callers that ask while the checks run wait
// for that run, so a flood of probes cannot multiply the work of the checks (a
// database ping each) or drain the connection pool.
type readiness struct {
	mu      sync.Mutex
	at      time.Time
	errs    []error       // one per check, nil when it passed
	running chan struct{} // closed when the current run ends
}

// results returns the error of each check, running them unless the last
// results are younger than maxAge. It fails only if ctx ends while waiting.
func (rd *readiness) results(ctx context.Context, maxAge time.Duration, run func(context.Context) []error) ([]error, error) {
	rd.mu.Lock()
	if rd.errs != nil && time.Since(rd.at) < maxAge {
		errs := rd.errs
		rd.mu.Unlock()
		return errs, nil
	}
	if rd.running == nil {
		done := make(chan struct{})
		rd.running = done
		rd.mu.Unlock()
		var errs []error
		defer func() {
			rd.mu.Lock()
			if errs != nil {
				rd.errs, rd.at = errs, time.Now()
			}
			rd.running = nil
			rd.mu.Unlock()
			close(done)
		}()
		// The checks outlive this caller's cancellation: others may wait on them.
		errs = run(context.WithoutCancel(ctx))
		return errs, nil
	}
	wait := rd.running
	rd.mu.Unlock()
	select {
	case <-wait:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	rd.mu.Lock()
	errs := rd.errs
	rd.mu.Unlock()
	if errs == nil { // the run panicked
		return nil, errors.New("dovela: the readiness checks did not finish")
	}
	return errs, nil
}

// checkTimeout bounds each readiness check (a variable for the tests).
var checkTimeout = 3 * time.Second

// errCheckBusy fails a check whose previous run has not returned yet.
var errCheckBusy = errors.New("the previous run of the check has not returned yet")

// runChecks runs every readiness check at once, each within 3 seconds, and
// logs the ones that fail.
func (s *Server) runChecks(ctx context.Context) []error {
	checkTimeout := s.readyTimeout()
	errs := make([]error, len(s.settings.health))
	var wg sync.WaitGroup
	for i, c := range s.settings.health {
		wg.Go(func() {
			if !c.busy.CompareAndSwap(false, true) {
				errs[i] = errCheckBusy
				return
			}
			cctx, cancel := context.WithTimeout(ctx, checkTimeout)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				defer c.busy.Store(false)
				defer func() {
					// A panic in a goroutine of its own would end the process.
					if v := recover(); v != nil {
						done <- fmt.Errorf("panic: %v", v)
						s.settings.logger.ErrorContext(ctx, "dovela: a readiness check panicked", "check", c.name, "panic", v, "stack", string(debug.Stack()))
					}
				}()
				done <- c.fn(cctx)
			}()
			// A check that ignores its context (a driver waiting on a dead
			// server) fails when its time is up; it is not waited for.
			select {
			case errs[i] = <-done:
			case <-cctx.Done():
				errs[i] = fmt.Errorf("no answer within %s: %w", checkTimeout, cctx.Err())
			}
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			s.settings.logger.WarnContext(ctx, "dovela: readiness check failed", "check", s.settings.health[i].name, "error", err)
		}
	}
	return errs
}
