package dovela

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

// AuditEvent is one record of the audit log (AUDIT_LOG, WithAuditSink). It
// describes who did what and how it ended. It never holds a request body,
// headers (except the User-Agent with AUDIT_USER_AGENT), the query string, a
// token or an API key.
type AuditEvent struct {
	// Time is when the request arrived.
	Time time.Time
	// Action is what was done: "request" for a request to the server
	// (HTTP or Server.Invoke), or an action of the docs UI: "docs.send"
	// (a real request sent from the docs), "docs.simulate" (a simulation),
	// "docs.signin", "docs.signin_failed", "docs.signout",
	// "docs.dead_letters_requeue", "docs.dead_letters_discard",
	// "docs.task_run", "docs.task_pause" or "docs.task_resume". Docs actions
	// have no Method, Route or Duration; their Scheme is "docs-key" (the
	// shared access key, Actor "docs-key") or "docs-sso" (single sign-on,
	// Actor the reader's subject).
	Action string
	// Actor is who did it: the Principal's Subject ("apikey:billing",
	// "user-42"), or "anonymous" when the caller was not authenticated.
	Actor string
	// Scheme is how the actor authenticated: "apikey", "bearer",
	// "docs-key", "docs-sso", or empty. Docs simulations are recorded as
	// "docs.simulate" actions with the reader's scheme, never as requests.
	Scheme string
	// Method is the HTTP method.
	Method string
	// Operation is the endpoint ID ("books.create"); empty when no route
	// matched.
	Operation string
	// Route is the path pattern of the route ("/api/v1/books/{id}"); empty
	// when no route matched.
	Route string
	// Status is the status of the response (499 when the client went away).
	Status int
	// RequestID identifies the request in the access log.
	RequestID string
	// ClientIP is the address of the client, honoring HTTP_TRUSTED_PROXIES.
	ClientIP string
	// Duration is how long the request took.
	Duration time.Duration
	// Transport names the transport of a call made with Server.Invoke
	// ("grpc"); empty for HTTP requests.
	Transport string
	// Reason tells why a docs sign-in failed ("invalid_key", "sso_failed",
	// "no_read_role"), or that the docs refused the caller chosen for a
	// simulation ("no_simulate_as_role", see SimulatedAs); empty otherwise.
	Reason string
	// Topic, IDs and Count are the topic of dead letters requeued or
	// discarded from the docs, the IDs asked for (at most 50), and how many
	// were; empty otherwise. In an attempt that was refused
	// or failed (see Status), Count is how many were before the failure,
	// usually 0.
	Topic string
	IDs   []string
	Count int
	// Task is the name of a scheduled task run, paused or resumed from the
	// docs (status 303), or refused (409: it was running); empty otherwise.
	Task string
	// UserAgent is the client's User-Agent, as UserAgent returns it. It is
	// filled only when AUDIT_USER_AGENT is on (LogSettings.AuditUserAgent),
	// and empty otherwise: it is the one header that records may hold.
	UserAgent string
	// SimulatedAs is the subject that a reader of the docs chose as the
	// caller of a simulation (DOCS_SIMULATE_AS_ROLES), in a "docs.simulate"
	// action; empty otherwise. Actor is still the reader. With an empty
	// Reason the simulation ran as that caller, and Status is the answer of
	// the endpoint, whatever it is: a 403 is then the answer of the
	// application, and 500 is also the status of a handler that did not
	// return. With the Reason "no_simulate_as_role" the docs refused the
	// choice (Status 403) and nothing ran. A simulation that the docs
	// answered without running, for any other cause, has no SimulatedAs. The
	// scopes and claims that the reader chose are never recorded.
	SimulatedAs string
}

// withAudit turns on the audit log: one record per security-relevant request
// (every POST, PUT, PATCH and DELETE, and every 401 or 403 whatever the
// method), written to the server's logger at Info level as the message
// "audit" with the fields of AuditEvent in an "audit" group. Health checks
// and CORS preflights are not recorded.
func withAudit() Option {
	return func(s *settings) { s.auditLog = true }
}

// WithAuditSink turns on the audit log and sends its records to sink, for a
// SIEM or an audit table. It may be given more than once; with AUDIT_LOG,
// records also go to the logger. sink runs on the request's goroutine after
// the response was written: it must be quick and safe for concurrent use,
// and hand slow work to a queue of its own.
func WithAuditSink(sink func(ctx context.Context, e AuditEvent)) Option {
	return func(s *settings) {
		if sink == nil {
			s.errs = append(s.errs, errors.New("dovela: WithAuditSink requires a function"))
			return
		}
		s.auditSinks = append(s.auditSinks, sink)
	}
}

// auditing reports whether the audit log is on.
func (s *Server) auditing() bool { return s.settings.auditLog || len(s.settings.auditSinks) > 0 }

// audit records e when the audit log is on. Empty fields are completed from
// ctx (request ID, client IP, the caller) and the clock; Action defaults to
// "request". Code outside the middleware (the docs UI) calls it for its own
// actions, with Action set.
func (s *Server) audit(ctx context.Context, e AuditEvent) {
	if !s.auditing() {
		return
	}
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	if e.Action == "" {
		e.Action = "request"
	}
	if e.RequestID == "" {
		e.RequestID = RequestID(ctx)
	}
	if e.ClientIP == "" {
		e.ClientIP = ClientIP(ctx)
	}
	if e.Actor == "" {
		if p, ok := PrincipalFrom(ctx); ok {
			e.Actor, e.Scheme = p.Subject, p.Scheme
		}
	}
	if e.Actor == "" {
		e.Actor = "anonymous"
	}
	// Always from ctx, and only when the operator chose it.
	e.UserAgent = ""
	if s.settings.auditUserAgent {
		e.UserAgent = UserAgent(ctx)
	}
	for _, sink := range s.settings.auditSinks {
		sink(ctx, e)
	}
	if s.settings.auditLog {
		s.logAudit(ctx, e)
	}
}

// logAudit writes e to the server's logger. The record carries the time of
// the event.
func (s *Server) logAudit(ctx context.Context, e AuditEvent) {
	log := s.settings.logger
	if !log.Enabled(ctx, slog.LevelInfo) {
		return
	}
	attrs := []any{
		slog.String("action", e.Action),
		slog.String("actor", e.Actor),
		slog.String("scheme", e.Scheme),
		slog.String("method", e.Method),
		slog.String("operation", e.Operation),
		slog.String("route", e.Route),
		slog.Int("status", e.Status),
		slog.String("request_id", e.RequestID),
		slog.String("ip", e.ClientIP),
		slog.Float64("duration_ms", float64(e.Duration.Microseconds())/1000),
	}
	if e.Transport != "" {
		attrs = append(attrs, slog.String("transport", e.Transport))
	}
	if e.Reason != "" {
		attrs = append(attrs, slog.String("reason", e.Reason))
	}
	if e.Topic != "" {
		attrs = append(attrs, slog.String("topic", e.Topic), slog.Any("ids", e.IDs), slog.Int("count", e.Count))
	}
	if e.Task != "" {
		attrs = append(attrs, slog.String("task", e.Task))
	}
	if e.UserAgent != "" {
		attrs = append(attrs, slog.String("user_agent", e.UserAgent))
	}
	if e.SimulatedAs != "" {
		attrs = append(attrs, slog.String("simulated_as", e.SimulatedAs))
	}
	r := slog.NewRecord(e.Time, slog.LevelInfo, "audit", 0)
	r.AddAttrs(slog.Group("audit", attrs...))
	_ = log.Handler().Handle(ctx, r)
}

// auditRequest records a finished request when it is security relevant: a
// method that changes state, or a refused authentication or authorization.
// CORS preflights never are: a refused one (403) says nothing about the
// API, and anyone can send them.
func (s *Server) auditRequest(r *http.Request, ri *requestInfo, status int, start time.Time) {
	if corsPreflight(r) {
		return
	}
	inv := invocationOf(r.Context())
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		if status != http.StatusUnauthorized && status != http.StatusForbidden && (inv == nil || !inv.message) {
			return
		}
	}
	e := AuditEvent{
		Time: start, Action: "request", Actor: ri.subject, Scheme: ri.scheme, Method: r.Method,
		Operation: ri.route, Route: ri.pattern, Status: status, RequestID: ri.id, ClientIP: ri.ip,
		Duration: time.Since(start),
	}
	if e.Actor == "" {
		e.Actor = "anonymous"
	}
	if inv != nil {
		e.Transport = inv.transport
	}
	s.audit(r.Context(), e)
}
