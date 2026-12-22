package oteldovela

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/exporters/stdout/stdoutmetric"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func protocol(signal, all string) string {
	if signal != "" {
		return signal
	}
	return all
}

// traceExporter builds the exporter Settings.Traces chose. The OTLP exporters
// read their endpoint, headers, TLS and timeout from the OTEL_EXPORTER_OTLP_*
// variables.
func traceExporter(ctx context.Context, s Settings) (sdktrace.SpanExporter, error) {
	switch s.Traces {
	case "console":
		return stdouttrace.New()
	case "otlp":
		if protocol(s.TracesProtocol, s.Protocol) == "grpc" {
			return otlptracegrpc.New(ctx)
		}
		return otlptracehttp.New(ctx)
	}
	return nil, errors.New("unknown traces exporter " + strconv.Quote(s.Traces))
}

// metricReader builds the reader Settings.Metrics chose. For prometheus it
// also starts the /metrics server and returns its shutdown.
func metricReader(ctx context.Context, s Settings, log *slog.Logger) (sdkmetric.Reader, func(context.Context) error, error) {
	switch s.Metrics {
	case "console":
		exp, err := stdoutmetric.New()
		if err != nil {
			return nil, nil, err
		}
		return sdkmetric.NewPeriodicReader(exp), nil, nil
	case "otlp":
		var exp sdkmetric.Exporter
		var err error
		if protocol(s.MetricsProtocol, s.Protocol) == "grpc" {
			exp, err = otlpmetricgrpc.New(ctx)
		} else {
			exp, err = otlpmetrichttp.New(ctx)
		}
		if err != nil {
			return nil, nil, err
		}
		return sdkmetric.NewPeriodicReader(exp), nil, nil
	case "prometheus":
		return prometheusReader(net.JoinHostPort(s.PrometheusHost, strconv.Itoa(s.PrometheusPort)), log)
	}
	return nil, nil, errors.New("unknown metrics exporter " + strconv.Quote(s.Metrics))
}

// prometheusReader serves the metrics at GET /metrics on addr, from a
// registry of its own, with the timeouts of a public server. The address is
// bound before returning, so a port in use fails the start.
func prometheusReader(addr string, log *slog.Logger) (sdkmetric.Reader, func(context.Context) error, error) {
	reg := prometheus.NewRegistry()
	reader, err := otelprom.New(otelprom.WithRegisterer(reg))
	if err != nil {
		return nil, nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{
		ErrorLog:            slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		MaxRequestsInFlight: 4,
		Timeout:             10 * time.Second,
	}))
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    8 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("oteldovela: the metrics server stopped", "error", err.Error())
		}
	}()
	log.Info("oteldovela: serving metrics", "addr", ln.Addr().String(), "path", "/metrics")
	return reader, srv.Shutdown, nil
}
