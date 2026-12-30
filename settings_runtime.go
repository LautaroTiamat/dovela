package dovela

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/LautaroTiamat/dovela/internal/lang"
)

// Settings of the HTTP server that were constants before: the size of the
// request headers, the streams of an HTTP/2 connection, HTTP/2 without TLS,
// the readiness checks and the size of a stored idempotent response. The
// zero value of each keeps the constant.

// Defaults and bounds.
const (
	defaultMaxHeaderBytes = 32 << 10 // HTTP_MAX_HEADER_BYTES
	minMaxHeaderBytes     = 4 << 10
	maxMaxHeaderBytes     = 256 << 10
	defaultH2Streams      = 100 // HTTP_H2_MAX_CONCURRENT_STREAMS
	maxH2Streams          = 250
	minReadyTimeout       = 100 * time.Millisecond // HTTP_READY_TIMEOUT
	maxReadyTimeout       = 5 * time.Minute
	minReadyCache         = 100 * time.Millisecond // HTTP_READY_CACHE
	maxReadyCache         = time.Minute
	minIdempotentBytes    = 1 << 10 // HTTP_IDEMPOTENCY_MAX_BYTES
	maxIdempotentBytes    = 16 << 20
)

// runtimeOptions are the options of the settings of this file, of
// cors_patterns.go, of clientip.go and of the client certificates. A setting
// that only matters while another one is on is passed, and so checked, only
// then: a value nobody reads never stops the service.
func (h HTTPSettings) runtimeOptions() []Option {
	opts := []Option{
		withMaxHeaderBytes(h.MaxHeaderBytes),
		withH2Streams(h.H2MaxConcurrentStreams),
		withReadiness(h.ReadyTimeout, h.ReadyCache),
		withStreamTuning(h.StreamRecheck, h.StreamWriteTimeout, h.StreamPendingBytes),
		// Read in New, and only when idempotency is on: WithIdempotency may
		// come after these options.
		func(s *settings) { s.idemMaxBytes = h.IdempotencyMaxBytes },
	}
	if len(h.CORSOriginPatterns) > 0 {
		opts = append(opts, withCORSPatterns(h.CORSOriginPatterns...))
	}
	if len(h.CORSOrigins) > 0 || len(h.CORSOriginPatterns) > 0 {
		opts = append(opts, withCORSMaxAge(h.CORSMaxAge))
	}
	if h.CORSPrivateNetwork {
		opts = append(opts, withCORSPrivateNetwork())
	}
	if h.H2C {
		opts = append(opts, withH2C())
	}
	if len(h.TrustedProxies) > 0 {
		opts = append(opts, withClientIPHeader(h.ClientIPHeader))
	}
	switch {
	case h.TLSClientCAFile != "":
		opts = append(opts, withClientCA(h.TLSClientCAFile, h.TLSClientAuth, h.TLSClientCAReload))
	case h.TLSClientCAReload != 0:
		opts = append(opts, func(s *settings) { s.clientCAReloadUnused = true })
	}
	return opts
}

// checkRuntime applies the rules of the settings that depend on another one:
// each is checked only while the setting it depends on is on.
func (s Settings) checkRuntime() []error {
	m := runtimeMessages[lang.English]
	if t, ok := runtimeMessages[s.Language]; ok {
		m = t
	}
	var errs []error
	add := func(key string, a ...any) { errs = append(errs, fmt.Errorf(m[key], a...)) }
	h := s.HTTP
	if d := h.CORSMaxAge; (len(h.CORSOrigins) > 0 || len(h.CORSOriginPatterns) > 0) && d != 0 && (d < minCORSMaxAge || d > maxCORSMaxAge) {
		add("corsMaxAge")
	}
	if len(h.TrustedProxies) > 0 {
		if _, ok := clientIPHeaderName(h.ClientIPHeader); !ok {
			add("clientIPHeader")
		}
	}
	if h.TLSClientCAFile != "" {
		if h.TLSCertFile == "" || h.TLSKeyFile == "" {
			add("clientCATLS")
		}
		if a := h.TLSClientAuth; a != "" && a != clientAuthRequired && a != clientAuthOptional {
			add("clientAuth")
		}
		if h.TLSClientCAReload != 0 && h.TLSClientCAReload < minKeyRefresh {
			add("clientCAReload")
		}
	}
	if n := h.IdempotencyMaxBytes; h.Idempotency && n != 0 && (n < minIdempotentBytes || n > maxIdempotentBytes) {
		add("idempotencyMaxBytes")
	}
	// net/http sets the time to write a response when its request arrives:
	// a readiness check that ends after it leaves /readyz without an answer.
	// The default (3 s) is not judged: it was a constant, and a service with
	// a shorter HTTP_WRITE_TIMEOUT still starts.
	if d := h.ReadyTimeout; d != 0 && d != checkTimeout && h.WriteTimeout > 0 && d >= h.WriteTimeout {
		add("readyTimeout", d, h.WriteTimeout)
	}
	return errs
}

var runtimeMessages = map[string]map[string]string{
	lang.English: {
		"corsMaxAge":          "HTTP_CORS_MAX_AGE must be from 1s to 24h",
		"clientIPHeader":      "HTTP_CLIENT_IP_HEADER must be X-Forwarded-For, X-Real-IP or Forwarded",
		"clientCATLS":         "HTTP_TLS_CLIENT_CA_FILE needs HTTP_TLS_CERT_FILE and HTTP_TLS_KEY_FILE: without TLS no client certificate can be checked",
		"clientAuth":          "HTTP_TLS_CLIENT_AUTH must be required or optional",
		"clientCAReload":      "HTTP_TLS_CLIENT_CA_RELOAD must be 0 (off) or at least 1s",
		"idempotencyMaxBytes": "HTTP_IDEMPOTENCY_MAX_BYTES must be from 1024 to 16777216 (16 MiB)",
		"readyTimeout":        "HTTP_READY_TIMEOUT (%s) must be shorter than HTTP_WRITE_TIMEOUT (%s): after that time the answer of /readyz cannot be written",
	},
	lang.Spanish: {
		"corsMaxAge":          "HTTP_CORS_MAX_AGE debe estar entre 1s y 24h",
		"clientIPHeader":      "HTTP_CLIENT_IP_HEADER debe ser X-Forwarded-For, X-Real-IP o Forwarded",
		"clientCATLS":         "HTTP_TLS_CLIENT_CA_FILE necesita HTTP_TLS_CERT_FILE y HTTP_TLS_KEY_FILE: sin TLS no se puede comprobar ningún certificado de cliente",
		"clientAuth":          "HTTP_TLS_CLIENT_AUTH debe ser required u optional",
		"clientCAReload":      "HTTP_TLS_CLIENT_CA_RELOAD debe ser 0 (apagado) o al menos 1s",
		"idempotencyMaxBytes": "HTTP_IDEMPOTENCY_MAX_BYTES debe estar entre 1024 y 16777216 (16 MiB)",
		"readyTimeout":        "HTTP_READY_TIMEOUT (%s) debe ser menor que HTTP_WRITE_TIMEOUT (%s): pasado ese tiempo ya no se puede escribir la respuesta de /readyz",
	},
}

// withMaxHeaderBytes caps the headers of a request (default 32 KiB). A value
// over the default is counted by the memory plan (memcover.go).
func withMaxHeaderBytes(n int) Option {
	return func(s *settings) {
		switch {
		case n == 0:
			s.maxHeaderBytes = defaultMaxHeaderBytes
		case n < minMaxHeaderBytes || n > maxMaxHeaderBytes:
			s.errs = append(s.errs, fmt.Errorf("dovela: HTTP_MAX_HEADER_BYTES must be from %d to %d", minMaxHeaderBytes, maxMaxHeaderBytes))
		default:
			s.maxHeaderBytes = n
		}
	}
}

// withH2Streams caps the requests that one HTTP/2 connection runs at once
// (default 100). A value over the default is counted by the memory plan
// (memcover.go).
func withH2Streams(n int) Option {
	return func(s *settings) {
		switch {
		case n == 0:
			s.h2Streams = defaultH2Streams
		case n < 1 || n > maxH2Streams:
			s.errs = append(s.errs, fmt.Errorf("dovela: HTTP_H2_MAX_CONCURRENT_STREAMS must be from 1 to %d", maxH2Streams))
		default:
			s.h2Streams = n
		}
	}
}

// withH2C serves HTTP/2 without TLS next to HTTP/1.1, for a proxy in front
// that speaks HTTP/2 to the application. A client must start with HTTP/2
// (prior knowledge): the Upgrade handshake is not offered. With TLS it has no
// effect, because HTTP/2 is then negotiated in the handshake.
func withH2C() Option {
	return func(s *settings) { s.h2c = true }
}

// protocols sets what hs speaks without TLS when withH2C is on. Otherwise it
// leaves the default of net/http, as before the setting existed.
func (s *Server) protocols(hs *http.Server) {
	if !s.settings.h2c || s.certs != nil {
		return
	}
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	hs.Protocols = p
}

// servesHTTP2 reports whether the server of ListenAndServe speaks HTTP/2:
// over TLS always, without it only with withH2C.
func (s *settings) servesHTTP2() bool { return s.tlsCert != "" || s.h2c }

// withReadiness sets how long one run of the readiness checks may take
// (default 3 s) and how long /readyz reuses its results (default 1 s). 0
// keeps a default.
func withReadiness(timeout, cache time.Duration) Option {
	return func(s *settings) {
		if timeout != 0 && (timeout < minReadyTimeout || timeout > maxReadyTimeout) {
			s.errs = append(s.errs, errors.New("dovela: HTTP_READY_TIMEOUT must be from 100ms to 5m"))
			return
		}
		if cache != 0 && (cache < minReadyCache || cache > maxReadyCache) {
			s.errs = append(s.errs, errors.New("dovela: HTTP_READY_CACHE must be from 100ms to 1m"))
			return
		}
		s.readyTimeout, s.readyCache = timeout, cache
	}
}

// readyTimeout bounds each readiness check.
func (s *Server) readyTimeout() time.Duration {
	if d := s.settings.readyTimeout; d > 0 {
		return d
	}
	return checkTimeout
}

// readyCache is how long /readyz reuses the results of the checks.
func (s *Server) readyCache() time.Duration {
	if d := s.settings.readyCache; d > 0 {
		return d
	}
	return readyFor
}

// idempotencyCap is the largest 2xx response stored for replay
// (HTTP_IDEMPOTENCY_MAX_BYTES).
func (s *settings) idempotencyCap() int64 {
	if s.idemMaxBytes > 0 {
		return s.idemMaxBytes
	}
	return maxIdempotentResponseBytes
}

// checkIdempotencyCap applies, in New, the bounds of the size of stored
// responses. It needs every option applied: the size counts only while
// idempotency is on, however it was turned on.
func (s *settings) checkIdempotencyCap() {
	if n := s.idemMaxBytes; s.idempotency != nil && n != 0 && (n < minIdempotentBytes || n > maxIdempotentBytes) {
		s.errs = append(s.errs, fmt.Errorf("dovela: HTTP_IDEMPOTENCY_MAX_BYTES must be from %d to %d", minIdempotentBytes, maxIdempotentBytes))
	}
}

// runtimeWarnings logs what works but deserves attention among the settings
// of this file.
func (s *Server) runtimeWarnings() {
	st := &s.settings
	log := st.logger
	if st.h2c {
		switch {
		case st.tlsCert != "":
			log.Warn("dovela: HTTP_H2C has no effect with HTTP_TLS_CERT_FILE: over TLS, HTTP/2 is negotiated in the handshake")
		case len(st.trustedProxies) == 0 && !st.trustUnix:
			log.Warn("dovela: HTTP_H2C serves HTTP/2 without TLS, which is meant for a proxy in front, but HTTP_TRUSTED_PROXIES is empty: do not expose this port to clients")
		}
	}
	if st.production && st.h2Streams > defaultH2Streams && st.maxInFlight == 0 {
		log.Warn("dovela: HTTP_H2_MAX_CONCURRENT_STREAMS is over 100: one connection may run that many requests at once and nothing caps the requests in progress; set HTTP_MAX_IN_FLIGHT", "streams", st.h2Streams)
	}
	if st.clientCAReloadUnused {
		log.Warn("dovela: HTTP_TLS_CLIENT_CA_RELOAD has no effect without HTTP_TLS_CLIENT_CA_FILE")
	}
	if cfg := st.idempotency; cfg != nil && st.idempotencyCap() > maxIdempotentResponseBytes {
		if _, memory := cfg.store.(*memoryIdempotency); !memory {
			log.Warn("dovela: HTTP_IDEMPOTENCY_MAX_BYTES is over 1 MiB with a shared idempotency store, which has no cap of its own: size the store for keys per retention × HTTP_IDEMPOTENCY_MAX_BYTES", "bytes", st.idempotencyCap())
		}
	}
}
