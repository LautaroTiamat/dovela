package dovela

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// Settings of the event streams and the WebSockets that were constants
// before: how often the credentials are checked again, how long a client may
// take to read, and how much may wait for it.

const (
	defaultStreamRecheck      = 30 * time.Second // HTTP_STREAM_RECHECK
	minStreamRecheck          = time.Second
	maxStreamRecheck          = 5 * time.Minute
	defaultStreamWriteTimeout = 15 * time.Second // HTTP_STREAM_WRITE_TIMEOUT
	minStreamWriteTimeout     = time.Second
	maxStreamWriteTimeout     = 2 * time.Minute
	defaultPendingBytes       = 64 << 10 // HTTP_STREAM_PENDING_BYTES
	minPendingBytes           = 4 << 10
	maxPendingBytes           = 1 << 20
)

// withStreamTuning sets those values; 0 keeps a default.
func withStreamTuning(recheck, writeTimeout time.Duration, pending int) Option {
	return func(s *settings) {
		if recheck != 0 && (recheck < minStreamRecheck || recheck > maxStreamRecheck) {
			s.errs = append(s.errs, errors.New("dovela: HTTP_STREAM_RECHECK must be from 1s to 5m"))
			return
		}
		if writeTimeout != 0 && (writeTimeout < minStreamWriteTimeout || writeTimeout > maxStreamWriteTimeout) {
			s.errs = append(s.errs, errors.New("dovela: HTTP_STREAM_WRITE_TIMEOUT must be from 1s to 2m"))
			return
		}
		if pending != 0 && (pending < minPendingBytes || pending > maxPendingBytes) {
			s.errs = append(s.errs, fmt.Errorf("dovela: HTTP_STREAM_PENDING_BYTES must be from %d to %d", minPendingBytes, maxPendingBytes))
			return
		}
		if recheck != 0 {
			s.streams.recheck = recheck
		}
		if writeTimeout != 0 {
			s.streams.writeTimeout = writeTimeout
		}
		if pending != 0 {
			s.streams.pending = pending
		}
	}
}

// pendingCopies is how many times HTTP_STREAM_PENDING_BYTES a stream may hold:
// what is being written to the client and what waits behind it, each in a
// buffer that has up to twice the size of what is in it, as it doubles.
const pendingCopies = 4

// streamCover refuses, in New, a value of HTTP_STREAM_PENDING_BYTES over its
// default that the memory limit does not cover. What the default takes is in
// the 2 MiB that the plan gives each connection.
func (s *Server) streamCover() error {
	pending, streams := int64(s.settings.streams.pending), int64(s.settings.streams.max)
	if pending <= defaultPendingBytes || !slices.ContainsFunc(s.manifest.Endpoints, func(ep model.Endpoint) bool { return ep.Stream }) {
		return nil
	}
	if streams == 0 {
		return fmt.Errorf("dovela: HTTP_STREAM_PENDING_BYTES (%d) needs a cap on event streams: set HTTP_MAX_STREAMS, or HTTP_STREAM_PENDING_BYTES to %d", pending, defaultPendingBytes)
	}
	extra, part := pendingCopies*(pending-defaultPendingBytes), s.mem.limit/memBodyShare
	if s.mem.limit <= 0 || streams*extra <= part {
		return nil // without a known limit, the operator chose both numbers
	}
	ways := fmt.Sprintf("set HTTP_STREAM_PENDING_BYTES to %d or less", defaultPendingBytes+part/streams/pendingCopies)
	if n := part / extra; n > 0 {
		ways += fmt.Sprintf(", or HTTP_MAX_STREAMS to %d or less", n)
	}
	if s.settings.maxConnections > 0 { // else the cap on streams goes up with the limit
		ways += fmt.Sprintf(", or raise the limit to %d or more (MEMORY_LIMIT or the container)", memBodyShare*streams*extra)
	}
	return fmt.Errorf("dovela: with HTTP_STREAM_PENDING_BYTES (%d) each of the %d event streams that may be open can hold %d bytes more than with the default, over an eighth of the memory limit (%d) in all: %s",
		pending, streams, extra, s.mem.limit, ways)
}

// streamTuningWarnings tells about values that work but deserve attention.
func (s *Server) streamTuningWarnings() {
	st := &s.settings
	if !slices.ContainsFunc(s.manifest.Endpoints, func(ep model.Endpoint) bool { return ep.Stream }) {
		return
	}
	if d := st.streams.recheck; st.production && d > defaultStreamRecheck {
		st.logger.Warn("dovela: HTTP_STREAM_RECHECK is over 30s: a revoked credential keeps its open event streams and WebSockets for up to that long and a tenth, plus a second for a write in progress and what the introspection or revocation cache adds", "recheck", d.String())
	}
	if d := st.streams.writeTimeout; d > defaultStreamWriteTimeout && d >= st.timeouts.Shutdown {
		st.logger.Warn("dovela: HTTP_STREAM_WRITE_TIMEOUT is not shorter than HTTP_SHUTDOWN_TIMEOUT: a client that does not read can hold a shutdown for all of its time", "write_timeout", d.String(), "shutdown_timeout", st.timeouts.Shutdown.String())
	}
}
