package oteldovela

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
	strace "github.com/LautaroTiamat/dovela/trace"
)

// Config is what NewObserver needs. A nil provider turns that signal off.
type Config struct {
	// TracerProvider creates the spans of requests, handlers, ports and
	// SQL statements.
	TracerProvider oteltrace.TracerProvider
	// MeterProvider creates the request and circuit breaker metrics.
	MeterProvider metric.MeterProvider
	// Propagator reads the caller's trace context from the request headers;
	// nil reads nothing. It must not panic: it reads the request before the
	// server can recover, so its panic ends the request.
	Propagator propagation.TextMapPropagator
	// SQLText adds the text of each statement, with its placeholders, to its
	// span.
	SQLText bool
	// OmitURLPath leaves url.path out of the request spans.
	OmitURLPath bool
}

// Bucket boundaries recommended by the semantic conventions, in seconds.
var (
	httpBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}
	dbBuckets   = []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}
)

// observer turns the requests, spans and statements of a Dovela server into
// OpenTelemetry spans and metrics.
type observer struct {
	tracer  oteltrace.Tracer // nil: no traces
	prop    propagation.TextMapPropagator
	sqlText bool
	// omitPath leaves url.path out of the request spans.
	omitPath bool

	// nil while metrics are off
	reqDuration metric.Float64Histogram
	active      metric.Int64UpDownCounter
	opDuration  metric.Float64Histogram
	dbDuration  metric.Float64Histogram
	circuits    metric.Int64Counter
	streams     metric.Int64UpDownCounter
	streamsDone metric.Int64Counter
	events      metric.Int64Counter
	messages    metric.Int64Counter

	// The attributes of the measurements taken on every request.
	methods map[string][]metric.AddOption
	reqs    optionCache[reqKey]
	ops     optionCache[opKey]
	stmts   optionCache[stmtKey]
}

type (
	reqKey struct {
		method, route, code, transport string
		status                         int
	}
	opKey struct {
		layer, component, code string
		failed                 bool
	}
	stmtKey struct {
		system, op, table string
		failed            bool
	}
)

// optionCache keeps the options of the measurements with the same
// attributes: building and sorting them each time cost more than the
// measurement. It stops growing at maxCached, far above what the routes and
// components of a service give.
type optionCache[K comparable] struct {
	m sync.Map // K to []metric.RecordOption
	n atomic.Int64
}

const maxCached = 4096

func (c *optionCache[K]) get(k K, attrs func() []attribute.KeyValue) []metric.RecordOption {
	if v, ok := c.m.Load(k); ok {
		return v.([]metric.RecordOption)
	}
	opts := []metric.RecordOption{metric.WithAttributeSet(attribute.NewSet(attrs()...))}
	if c.n.Load() < maxCached {
		if _, loaded := c.m.LoadOrStore(k, opts); !loaded {
			c.n.Add(1)
		}
	}
	return opts
}

// httpMethods are the values of http.request.method.
var httpMethods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE", otherMethod}

const otherMethod = "_OTHER"

// NewObserver returns a Dovela observer that exports with the providers of c.
// Setup builds it from the environment; use it directly when the application
// configures OpenTelemetry itself:
//
//	obs, err := oteldovela.NewObserver(oteldovela.Config{TracerProvider: tp, MeterProvider: mp, Propagator: otel.GetTextMapPropagator()})
//	...
//	svc.Use(dovela.WithObserver(obs))
func NewObserver(c Config) (dovela.Observer, error) {
	o := &observer{prop: c.Propagator, sqlText: c.SQLText}
	o.omitPath = c.OmitURLPath
	if c.TracerProvider != nil {
		o.tracer = c.TracerProvider.Tracer(scope)
	}
	if c.MeterProvider != nil {
		o.methods = make(map[string][]metric.AddOption, len(httpMethods))
		for _, name := range httpMethods {
			o.methods[name] = []metric.AddOption{metric.WithAttributeSet(attribute.NewSet(attribute.String("http.request.method", name)))}
		}
		m := c.MeterProvider.Meter(scope)
		var err error
		var errs []error
		o.reqDuration, err = m.Float64Histogram("http.server.request.duration", metric.WithUnit("s"),
			metric.WithDescription("Duration of HTTP server requests."), metric.WithExplicitBucketBoundaries(httpBuckets...))
		errs = append(errs, err)
		o.active, err = m.Int64UpDownCounter("http.server.active_requests", metric.WithUnit("{request}"),
			metric.WithDescription("Number of HTTP server requests in flight."))
		errs = append(errs, err)
		o.opDuration, err = m.Float64Histogram("dovela.operation.duration", metric.WithUnit("s"),
			metric.WithDescription("Duration of handlers and port calls, by layer and component."), metric.WithExplicitBucketBoundaries(httpBuckets...))
		errs = append(errs, err)
		o.dbDuration, err = m.Float64Histogram("db.client.operation.duration", metric.WithUnit("s"),
			metric.WithDescription("Duration of database statements."), metric.WithExplicitBucketBoundaries(dbBuckets...))
		errs = append(errs, err)
		o.circuits, err = m.Int64Counter("dovela.circuit.transitions", metric.WithUnit("{transition}"),
			metric.WithDescription("Changes of state of the circuit breakers of outbound ports."))
		errs = append(errs, err)
		o.streams, err = m.Int64UpDownCounter("dovela.stream.open", metric.WithUnit("{stream}"),
			metric.WithDescription("Event streams open."))
		errs = append(errs, err)
		o.streamsDone, err = m.Int64Counter("dovela.stream.ended", metric.WithUnit("{stream}"),
			metric.WithDescription("Event streams that ended, by reason."))
		errs = append(errs, err)
		o.messages, err = m.Int64Counter("dovela.stream.messages", metric.WithUnit("{message}"),
			metric.WithDescription("Messages received by the WebSockets that ended."))
		errs = append(errs, err)
		o.events, err = m.Int64Counter("dovela.stream.events", metric.WithUnit("{event}"),
			metric.WithDescription("Events sent by the event streams that ended."))
		errs = append(errs, err)
		if err := errors.Join(errs...); err != nil {
			return dovela.Observer{}, fmt.Errorf("oteldovela: creating the metrics: %w", err)
		}
	}
	if o.tracer == nil && o.reqDuration == nil {
		return dovela.Observer{}, nil
	}
	return dovela.Observer{
		RequestStart:  o.requestStart,
		RequestEnd:    o.requestEnd,
		CircuitChange: o.circuitChange,
		StreamStart:   o.streamStart,
		StreamEnd:     o.streamEnd,
		Spans: &strace.Hooks{
			SpanStart:     o.spanStart,
			SpanAttribute: o.spanAttribute,
			SpanEnd:       o.spanEnd,
			Query:         o.query,
		},
	}, nil
}

// circuitChange counts the transition and records it as an event of the
// span of the call that caused it.
func (o *observer) circuitChange(ctx context.Context, e dovela.CircuitEvent) {
	attrs := []attribute.KeyValue{
		attribute.String("dovela.port", e.Port),
		attribute.String("dovela.circuit.from", e.From),
		attribute.String("dovela.circuit.state", e.To),
	}
	if o.circuits != nil {
		o.circuits.Add(ctx, 1, metric.WithAttributes(attrs...))
	}
	if span := oteltrace.SpanFromContext(ctx); span.IsRecording() {
		span.AddEvent("circuit_breaker.state_change", oteltrace.WithAttributes(attrs...))
	}
}

func (o *observer) streamStart(ctx context.Context, e dovela.StreamEvent) {
	if o.streams != nil {
		o.streams.Add(ctx, 1, metric.WithAttributes(attribute.String("http.route", e.Route)))
	}
}

func (o *observer) streamEnd(ctx context.Context, e dovela.StreamEvent) {
	reason := attribute.String("dovela.stream.end", e.Reason)
	if o.streams != nil {
		route := attribute.String("http.route", e.Route)
		o.streams.Add(ctx, -1, metric.WithAttributes(route))
		o.streamsDone.Add(ctx, 1, metric.WithAttributes(route, reason))
		o.events.Add(ctx, e.Events, metric.WithAttributes(route))
		if e.Socket {
			o.messages.Add(ctx, e.Messages, metric.WithAttributes(route))
		}
	}
	if span := oteltrace.SpanFromContext(ctx); span.IsRecording() {
		span.SetAttributes(reason, attribute.Int64("dovela.stream.events", e.Events))
		if e.Socket {
			span.SetAttributes(attribute.Int64("dovela.stream.messages", e.Messages))
		}
	}
}

func (o *observer) requestStart(r *http.Request) context.Context {
	ctx := r.Context()
	if o.prop != nil {
		ctx = o.prop.Extract(ctx, propagation.HeaderCarrier(r.Header))
	}
	method := httpMethod(r.Method)
	if o.tracer != nil {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		// The raw path reaches telemetry only here: the name of the span and
		// http.route, set at the end, hold the route pattern.
		attrs := make([]attribute.KeyValue, 0, 3)
		attrs = append(attrs, attribute.String("http.request.method", method))
		if !o.omitPath {
			attrs = append(attrs, attribute.String("url.path", truncate(r.URL.Path)))
		}
		attrs = append(attrs, attribute.String("url.scheme", scheme))
		ctx, _ = o.tracer.Start(ctx, method, oteltrace.WithSpanKind(oteltrace.SpanKindServer), oteltrace.WithAttributes(attrs...))
	}
	if o.active != nil {
		o.active.Add(ctx, 1, o.methods[method]...)
	}
	return ctx
}

// requestAttributes are the attributes of a request in its span and metric.
func requestAttributes(method string, e dovela.RequestEvent) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.String("http.request.method", method),
		attribute.Int("http.response.status_code", e.Status),
	}
	if e.Route != "" {
		attrs = append(attrs, attribute.String("http.route", e.Route))
	}
	if e.Code != "" {
		attrs = append(attrs, attribute.String("dovela.error.code", e.Code))
	}
	if e.Status >= 500 {
		attrs = append(attrs, attribute.String("error.type", errorType(e.Code, e.Status)))
	}
	if e.Transport != "" {
		// A call that another transport (gRPC, messaging) carried in.
		attrs = append(attrs, attribute.String("dovela.transport", e.Transport))
	}
	return attrs
}

func (o *observer) requestEnd(ctx context.Context, e dovela.RequestEvent) {
	method := httpMethod(e.Method)
	if o.tracer != nil {
		span := oteltrace.SpanFromContext(ctx)
		if span.IsRecording() {
			name := method
			if e.Route != "" {
				name += " " + e.Route
			}
			span.SetName(name)
			span.SetAttributes(requestAttributes(method, e)...)
			if e.Endpoint != "" {
				span.SetAttributes(attribute.String("dovela.endpoint", e.Endpoint))
			}
			span.SetAttributes(attribute.String("dovela.request_id", e.RequestID))
			if e.Status >= 500 {
				span.SetStatus(codes.Error, e.Code)
			}
		}
		span.End(oteltrace.WithTimestamp(e.Start.Add(e.Duration)))
	}
	if o.reqDuration != nil {
		if !e.Stream { // how long a client listens says nothing about how fast it was served
			o.reqDuration.Record(ctx, e.Duration.Seconds(), o.reqs.get(reqKey{method, e.Route, e.Code, e.Transport, e.Status},
				func() []attribute.KeyValue { return requestAttributes(method, e) })...)
		}
		o.active.Add(ctx, -1, o.methods[method]...)
	}
}

func (o *observer) spanStart(ctx context.Context, s strace.SpanInfo) context.Context {
	if o.tracer == nil {
		return ctx
	}
	ctx, _ = o.tracer.Start(ctx, s.Component, oteltrace.WithSpanKind(oteltrace.SpanKindInternal), oteltrace.WithTimestamp(s.Start),
		oteltrace.WithAttributes(attribute.String("dovela.layer", string(s.Layer)), attribute.String("code.function.name", s.Component)))
	return ctx
}

func (o *observer) spanAttribute(ctx context.Context, key string, value any) {
	if o.tracer == nil {
		return
	}
	if span := oteltrace.SpanFromContext(ctx); span.IsRecording() {
		span.SetAttributes(attribute.String(key, truncate(fmt.Sprint(value))))
	}
}

func (o *observer) spanEnd(ctx context.Context, s strace.SpanInfo, err error) {
	code, failed, msg := classify(err)
	if o.tracer != nil {
		span := oteltrace.SpanFromContext(ctx)
		if code != "" {
			span.SetAttributes(attribute.String("dovela.error.code", code))
		}
		if failed {
			span.SetAttributes(attribute.String("error.type", errorType(code, 500)))
			span.SetStatus(codes.Error, msg)
		}
		span.End(oteltrace.WithTimestamp(s.Start.Add(s.Duration)))
	}
	if o.opDuration != nil {
		o.opDuration.Record(ctx, s.Duration.Seconds(), o.ops.get(opKey{string(s.Layer), s.Component, code, failed}, func() []attribute.KeyValue {
			attrs := []attribute.KeyValue{attribute.String("dovela.layer", string(s.Layer)), attribute.String("dovela.component", s.Component)}
			if code != "" {
				attrs = append(attrs, attribute.String("dovela.error.code", code))
			}
			if failed {
				attrs = append(attrs, attribute.String("error.type", errorType(code, 500)))
			}
			return attrs
		})...)
	}
}

func (o *observer) query(ctx context.Context, q strace.Query) {
	start := q.Started
	if start.IsZero() {
		start = time.Now().Add(-q.Duration)
	}
	op, system := operation(q), dbSystem(q.System)
	attributes := func() []attribute.KeyValue {
		attrs := []attribute.KeyValue{attribute.String("db.system.name", system)}
		if op != "" {
			attrs = append(attrs, attribute.String("db.operation.name", op))
		}
		if len(q.Tables) > 0 {
			attrs = append(attrs, attribute.String("db.collection.name", q.Tables[0]))
		}
		if q.Err != nil {
			attrs = append(attrs, attribute.String("error.type", "database_error"))
		}
		return attrs
	}
	if o.tracer != nil {
		name := strings.TrimSpace(op + " " + strings.Join(q.Tables, ", "))
		if name == "" {
			name = system
		}
		_, span := o.tracer.Start(ctx, name, oteltrace.WithSpanKind(oteltrace.SpanKindClient), oteltrace.WithTimestamp(start), oteltrace.WithAttributes(attributes()...))
		if o.sqlText && q.SQL != "" {
			span.SetAttributes(attribute.String("db.query.text", q.SQL))
		}
		if op == "SELECT" {
			span.SetAttributes(attribute.Int64("db.response.returned_rows", q.Rows))
		}
		if q.Err != nil {
			// The message of a database error can repeat the values of the
			// statement (a duplicate key); the logs carry it, with the trace ID.
			span.SetStatus(codes.Error, "database_error")
		}
		span.End(oteltrace.WithTimestamp(start.Add(q.Duration)))
	}
	if o.dbDuration != nil {
		k := stmtKey{system: system, op: op, failed: q.Err != nil}
		if len(q.Tables) > 0 {
			k.table = q.Tables[0]
		}
		o.dbDuration.Record(ctx, q.Duration.Seconds(), o.stmts.get(k, attributes)...)
	}
}

// classify returns the code of err (a fault code or a built-in name), whether
// it is a failure of the service rather than an expected outcome (a 5xx), and
// the description for the span status, which never carries the message.
func classify(err error) (code string, failed bool, msg string) {
	if err == nil {
		return "", false, ""
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled", false, ""
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", true, "timeout"
	}
	if fe, ok := fault.As(err); ok {
		k := fe.Kind()
		return fe.Code(), k == fault.KindInternal || k == fault.KindUnavailable, fe.Code()
	}
	// Any other error is a failure. Its message can carry data (a wrapped
	// database error that repeats a value), so the span says only that it
	// failed; the logs carry the message, with the trace ID.
	return "", true, "internal"
}

// errorType names a failure for error.type: its code, or the status.
func errorType(code string, status int) string {
	if code != "" {
		return code
	}
	if status >= 500 {
		return "internal"
	}
	return "_OTHER"
}

// httpMethod keeps the cardinality of http.request.method bounded.
func httpMethod(m string) string {
	if slices.Contains(httpMethods, m) {
		return m
	}
	return otherMethod
}

// operation is the SQL operation in upper case: the one the integration
// reported, or the first word of the statement for raw SQL.
func operation(q strace.Query) string {
	op := strings.ToUpper(q.Operation)
	if op == "" || op == "RAW" {
		// Only the first word: a statement can be long.
		op = strings.TrimLeftFunc(q.SQL, unicode.IsSpace)
		if i := strings.IndexFunc(op, unicode.IsSpace); i >= 0 {
			op = op[:i]
		}
		op = strings.ToUpper(op)
		for _, r := range op {
			if r < 'A' || r > 'Z' {
				return ""
			}
		}
	}
	return op
}

// dbSystem maps the dialect names of database integrations to db.system.name.
func dbSystem(s string) string {
	switch s {
	case "sqlserver", "mssql":
		return "microsoft.sql_server"
	case "postgres", "pgx", "pgx/v5":
		return "postgresql"
	case "sqlite3":
		return "sqlite"
	case "":
		return "other_sql"
	}
	return s
}

func truncate(s string) string {
	const n = 512
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + "…"
}
