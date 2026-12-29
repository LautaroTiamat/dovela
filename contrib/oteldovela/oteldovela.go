// Package oteldovela exports the traces and metrics of a Dovela service with
// OpenTelemetry: to any backend that receives OTLP (an OpenTelemetry
// Collector, Jaeger, Grafana Tempo, Datadog, Honeycomb, Elastic…) or to
// Prometheus.
//
// Everything is off until it is chosen, with the standard OpenTelemetry
// variables:
//
//	OTEL_TRACES_EXPORTER=otlp                           none (default), otlp or console
//	OTEL_METRICS_EXPORTER=prometheus                    none (default), otlp, prometheus or console
//	OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318   where OTLP goes
//
// Call Setup first in the start function, so the logs of what follows carry
// the trace ID:
//
//	func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
//		tel, err := oteldovela.Setup(svc, c.Telemetry)
//		...
//
// What is exported, following the OpenTelemetry semantic conventions:
//
//   - one trace per request: a server span (continuing the caller's trace
//     when it sends traceparent, or B3 headers with OTEL_PROPAGATORS=b3), a
//     span for the handler and for every port call, labelled with its layer,
//     and a client span for every SQL statement;
//   - the metrics http.server.request.duration and http.server.active_requests
//     by method, route and status; dovela.operation.duration by layer and
//     component; db.client.operation.duration by system, operation and table;
//     dovela.circuit.transitions by port and state (circuit breakers);
//     dovela.stream.open, dovela.stream.ended, dovela.stream.events and
//     dovela.stream.messages of the endpoints that send events and of
//     WebSockets; dovela.memory.limit, .used, .pressure, .bodies and
//     .refused (dovela.Memory); dovela.messaging.* with RelayHooks,
//     ConsumerHooks, ObserveOutbox, ObserveQueue and ObserveDeadLetters
//     (relayed and handled messages, backlogs, dead letters);
//     dovela.schedule.* with ScheduleHooks and ObserveTasks (runs, their
//     duration and delay, paused tasks, the age of the last success); the
//     Go runtime; and, with Telemetry.ObservePool, the connection pool;
//   - trace_id and span_id in the logs written while a span is active.
//
// What is never exported: the values of SQL arguments, rows, request and
// response bodies, headers, API keys and client addresses. A statement keeps
// its placeholders (@p1, $1, ?). The span of a request holds its path
// (url.path) unless OTEL_DOVELA_OMIT_URL_PATH=true.
//
// An application that configures OpenTelemetry itself can skip Setup and
// register NewObserver with its own providers.
package oteldovela

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/contrib/propagators/b3"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/LautaroTiamat/dovela"
	strace "github.com/LautaroTiamat/dovela/trace"
)

// scope is the instrumentation scope of the spans and metrics.
const scope = "github.com/LautaroTiamat/dovela"

// Settings choose where traces and metrics go. They are read from the
// environment (see package dovela/env) with the rest of the configuration;
// every variable is optional and everything is off by default.
//
// The details of the OTLP exporters (OTEL_EXPORTER_OTLP_ENDPOINT, _HEADERS,
// _TIMEOUT, _COMPRESSION, TLS certificates, and their per-signal variants),
// the sampler (OTEL_TRACES_SAMPLER, OTEL_TRACES_SAMPLER_ARG), the metric
// interval (OTEL_METRIC_EXPORT_INTERVAL) and extra resource attributes
// (OTEL_SERVICE_NAME, OTEL_RESOURCE_ATTRIBUTES) are standard variables that
// the OpenTelemetry SDK reads by itself.
type Settings struct {
	// Traces is where traces go: none, otlp, or console (standard output,
	// for debugging).
	Traces string `env:"OTEL_TRACES_EXPORTER" default:"none" oneof:"none|otlp|console"`
	// Metrics is where metrics go: none, otlp, prometheus (served at
	// /metrics on PrometheusPort), or console.
	Metrics string `env:"OTEL_METRICS_EXPORTER" default:"none" oneof:"none|otlp|prometheus|console"`
	// Protocol of the OTLP exporters: http/protobuf (port 4318) or grpc
	// (port 4317).
	Protocol string `env:"OTEL_EXPORTER_OTLP_PROTOCOL" default:"http/protobuf" oneof:"http/protobuf|grpc"`
	// TracesProtocol and MetricsProtocol override Protocol for one signal.
	TracesProtocol  string `env:"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL" oneof:"|http/protobuf|grpc"`
	MetricsProtocol string `env:"OTEL_EXPORTER_OTLP_METRICS_PROTOCOL" oneof:"|http/protobuf|grpc"`
	// Propagators read the trace context of the caller from the request
	// headers, comma separated: tracecontext (W3C traceparent), baggage, b3
	// and b3multi (Zipkin B3, written as one header or as several), or none
	// to start a new trace on every request. When a request carries several
	// formats, the last one listed wins. Accept baggage only from callers
	// you trust: it is propagated as is.
	Propagators []string `env:"OTEL_PROPAGATORS" default:"tracecontext"`
	// ExtraPropagators are propagators of your own added after those of
	// Propagators, for formats this package does not include (AWS X-Ray,
	// Jaeger, OpenTracing…). Set it in code, before Setup; no variable fills
	// it. Nil entries and nil pointers are ignored. They apply even when
	// Propagators is none. A panic of one of them does not stop the request:
	// the call goes on without that format, and an error names the type of
	// the propagator, at most once a minute.
	ExtraPropagators []propagation.TextMapPropagator
	// PrometheusHost and PrometheusPort are the address of the /metrics
	// endpoint. An empty host listens on every interface, as a container
	// needs; keep the port reachable only by the scraper.
	PrometheusHost string `env:"OTEL_EXPORTER_PROMETHEUS_HOST"`
	PrometheusPort int    `env:"OTEL_EXPORTER_PROMETHEUS_PORT" default:"9464" min:"1" max:"65535"`
	// SQLText adds the text of each statement to its span (db.query.text),
	// with its placeholders and never with values. Loaded with env.Load it is on
	// by default; Settings built in code keep it off unless set, since a
	// bool cannot tell false from unset.
	SQLText bool `env:"OTEL_DOVELA_SQL_TEXT" default:"true"`
	// OmitURLPath leaves the path of the request (url.path) out of its span:
	// the path holds identifiers. The route pattern (http.route) stays.
	OmitURLPath bool `env:"OTEL_DOVELA_OMIT_URL_PATH"`
}

// Check reports settings that cannot work together. dovela.Run calls it.
func (s Settings) Check(st dovela.Settings) error {
	es := st.Language == "es"
	var errs []error
	for _, p := range s.Propagators {
		if !slices.Contains([]string{"tracecontext", "baggage", "b3", "b3multi", "none"}, p) {
			if es {
				errs = append(errs, fmt.Errorf("OTEL_PROPAGATORS: %q no es válido (tracecontext, baggage, b3, b3multi o none)", p))
			} else {
				errs = append(errs, fmt.Errorf("OTEL_PROPAGATORS: %q is not valid (tracecontext, baggage, b3, b3multi or none)", p))
			}
		}
	}
	if slices.Contains(s.Propagators, "none") && len(s.Propagators) > 1 {
		if es {
			errs = append(errs, errors.New("OTEL_PROPAGATORS: none no se combina con otros valores"))
		} else {
			errs = append(errs, errors.New("OTEL_PROPAGATORS: none cannot be combined with other values"))
		}
	}
	if s.Metrics == "prometheus" && s.PrometheusPort == st.HTTP.Port {
		if es {
			errs = append(errs, fmt.Errorf("OTEL_EXPORTER_PROMETHEUS_PORT (%d) debe ser distinto de HTTP_PORT", s.PrometheusPort))
		} else {
			errs = append(errs, fmt.Errorf("OTEL_EXPORTER_PROMETHEUS_PORT (%d) must differ from HTTP_PORT", s.PrometheusPort))
		}
	}
	return errors.Join(errs...)
}

// withDefaults fills the zero fields of s with the defaults of the env tags,
// for settings built in code.
func (s Settings) withDefaults() Settings {
	if s.Traces == "" {
		s.Traces = "none"
	}
	if s.Metrics == "" {
		s.Metrics = "none"
	}
	if s.Protocol == "" {
		s.Protocol = "http/protobuf"
	}
	if s.Propagators == nil {
		s.Propagators = []string{"tracecontext"}
	}
	if s.PrometheusPort == 0 {
		s.PrometheusPort = 9464
	}
	return s
}

// Telemetry is what Setup turned on. A nil or disabled Telemetry is valid:
// its methods do nothing.
type Telemetry struct {
	meter   metric.Meter // nil while metrics are off
	tracing bool
	tracer  oteltrace.Tracer // nil while traces are off
	spans   *strace.Hooks    // what the observer does with spans and statements
	log     *slog.Logger
}

// Enabled reports whether traces or metrics are exported.
func (t *Telemetry) Enabled() bool { return t != nil && (t.tracing || t.meter != nil) }

// Setup turns on what s chose and registers it in svc:
//
//   - the trace and metric exporters, with the service name, version and
//     environment as resource attributes;
//   - an observer of every request (dovela.WithObserver);
//   - trace_id and span_id in svc.Logger while traces are on;
//   - the global OpenTelemetry providers and propagator, so libraries that
//     use them (an instrumented HTTP client, for example) join the traces;
//   - a flush of what is pending when the service stops.
//
// With traces and metrics set to none it does nothing. Call it before the
// other setups of the start function, so their logs carry the trace ID.
func Setup(svc *dovela.Service, s Settings) (*Telemetry, error) {
	s = s.withDefaults()
	t := &Telemetry{}
	if s.Traces == "none" && s.Metrics == "none" {
		return t, nil
	}
	ctx := svc.Context()
	res, err := newResource(ctx, svc.Settings)
	if err != nil {
		return nil, fmt.Errorf("oteldovela: %w", err)
	}
	otel.SetErrorHandler(errorLogger(svc.Logger))

	cfg := Config{
		Propagator:  s.propagator(svc.Logger),
		SQLText:     s.SQLText,
		OmitURLPath: s.OmitURLPath,
	}
	var stops []func(context.Context) error
	fail := func(err error) (*Telemetry, error) {
		shutdown(stops)
		return nil, fmt.Errorf("oteldovela: %w", err)
	}
	if s.Traces != "none" {
		exp, err := traceExporter(ctx, s)
		if err != nil {
			return fail(err)
		}
		tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
		stops = append(stops, tp.Shutdown)
		cfg.TracerProvider = tp
		t.tracing = true
	}
	if s.Metrics != "none" {
		reader, stop, err := metricReader(ctx, s, svc.Logger)
		if err != nil {
			return fail(err)
		}
		if stop != nil {
			stops = append(stops, stop)
		}
		mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithResource(res))
		stops = append(stops, mp.Shutdown)
		if err := runtime.Start(runtime.WithMeterProvider(mp)); err != nil {
			return fail(err)
		}
		cfg.MeterProvider = mp
		t.meter = mp.Meter(scope)
		if err := observeMemory(t.meter); err != nil {
			return fail(err)
		}
	}
	obs, err := NewObserver(cfg)
	if err != nil {
		return fail(err)
	}
	t.spans = obs.Spans
	if cfg.TracerProvider != nil {
		t.tracer = cfg.TracerProvider.Tracer(scope)
		otel.SetTracerProvider(cfg.TracerProvider)
		svc.Logger = slog.New(LogHandler(svc.Logger.Handler()))
	}
	if cfg.MeterProvider != nil {
		otel.SetMeterProvider(cfg.MeterProvider)
	}
	otel.SetTextMapPropagator(cfg.Propagator)
	svc.Use(dovela.WithObserver(obs))
	svc.OnStop(func() error { return shutdown(stops) })
	t.log = svc.Logger
	svc.Logger.Info("oteldovela: telemetry on", "traces", s.Traces, "metrics", s.Metrics)
	return t, nil
}

// shutdown flushes and stops what Setup started, all at once: a collector
// that hangs for one signal does not use up the time of the others.
func shutdown(stops []func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	errs := make([]error, len(stops))
	var wg sync.WaitGroup
	for i, stop := range stops {
		wg.Go(func() { errs[i] = stop(ctx) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("oteldovela: stopping: %w", err)
	}
	return nil
}

// newResource describes the service: its name, version and environment, then
// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES, which win.
func newResource(ctx context.Context, st dovela.Settings) (*resource.Resource, error) {
	var attrs []attribute.KeyValue
	if st.Name != "" {
		attrs = append(attrs, attribute.String("service.name", st.Name))
	}
	if st.Version != "" {
		attrs = append(attrs, attribute.String("service.version", st.Version))
	}
	if st.Env != "" {
		attrs = append(attrs, attribute.String("deployment.environment.name", st.Env))
	}
	res, err := resource.New(ctx, resource.WithTelemetrySDK(), resource.WithAttributes(attrs...), resource.WithFromEnv())
	if res == nil {
		return nil, err
	}
	return res, nil // a partial resource (a malformed OTEL_RESOURCE_ATTRIBUTES entry) is still usable
}

// Propagator returns the propagator of the names given ("tracecontext",
// "baggage", "b3", "b3multi"); "none" or no names reads nothing from the
// request headers. Any other name is ignored.
func Propagator(names ...string) propagation.TextMapPropagator {
	var ps []propagation.TextMapPropagator
	for _, n := range names {
		switch n {
		case "tracecontext":
			ps = append(ps, propagation.TraceContext{})
		case "baggage":
			ps = append(ps, propagation.Baggage{})
		case "b3":
			ps = append(ps, newB3(b3.B3SingleHeader))
		case "b3multi":
			ps = append(ps, newB3(b3.B3MultipleHeader))
		}
	}
	return propagation.NewCompositeTextMapPropagator(ps...)
}

// errorLogger logs the errors of the exporters (a collector that does not
// answer, for example) as warnings, at most once a minute.
func errorLogger(log *slog.Logger) otel.ErrorHandler {
	var last atomic.Int64
	return otel.ErrorHandlerFunc(func(err error) {
		now := time.Now().UnixNano()
		prev := last.Load()
		if now-prev < int64(time.Minute) || !last.CompareAndSwap(prev, now) {
			return
		}
		log.Warn("oteldovela: exporting telemetry failed", "error", err.Error())
	})
}

// ObservePool exports the state of a connection pool (a *sql.DB, or the
// *sql.DB of GORM: db.DB()) under name: connections in use and idle, the
// maximum, and how many waits for a free connection there were and how long
// they took. It does nothing while metrics are off.
func (t *Telemetry) ObservePool(name string, db interface{ Stats() sql.DBStats }) error {
	if t == nil || t.meter == nil {
		return nil
	}
	return observePool(t.meter, name, db)
}
