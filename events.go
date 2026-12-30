package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/live"
)

// Event streams: an endpoint whose handler returns live.Events keeps its
// response open and sends the events as they come (text/event-stream, the
// format of EventSource in browsers).
//
// Until the stream starts the request is like any other: authentication,
// limits, validation, the handler timeout, and errors as problem documents.
// From then on it no longer counts for HTTP_MAX_IN_FLIGHT nor for the
// timeouts; HTTP_MAX_STREAMS and HTTP_MAX_STREAMS_PER_CLIENT bound how many
// there are, HTTP_STREAM_MAX_DURATION how long each lasts, and the
// credentials of the caller are checked again every HTTP_STREAM_RECHECK.

// ErrTooManyStreams is answered to a client that already has
// HTTP_MAX_STREAMS_PER_CLIENT event streams open: 429 too_many_streams.
var ErrTooManyStreams = fault.RateLimited("too_many_streams", "Too many event streams are open. Close some of them and retry.")

// StreamEvent describes an event stream to Observer.StreamStart and
// Observer.StreamEnd.
type StreamEvent struct {
	Route    string // path pattern of the route ("/api/v1/books/events")
	Endpoint string // endpoint ID ("books.watch")
	// The rest is known when the stream ends.

	Events   int64 // events sent, without positions, resets and heartbeats
	Duration time.Duration
	// Reason is why it ended: "client" (it left), "done" (there were no more
	// events), "error" (the events failed), "max_duration", "credentials" (no
	// longer valid), "shutdown", "slow" (the client stopped reading or
	// answering), "refused" (it broke the rules of a WebSocket) or "ended"
	// (Server.EndStreams).
	Reason string
	// Socket reports that it is a WebSocket, known from the start, and
	// Messages how many messages of the client were handled.
	Socket   bool
	Messages int64
}

// streamSettings are the HTTP_STREAM* settings.
type streamSettings struct {
	max          int // streams open at once; 0 is no limit
	perClient    int // and of each client
	maxDuration  time.Duration
	heartbeat    time.Duration
	recheck      time.Duration // how often credentials are checked again
	writeTimeout time.Duration // how long a client may take to read what is sent
	pending      int           // bytes sent that may wait for the client
}

func defaultStreamSettings() streamSettings {
	return streamSettings{max: 1000, perClient: 100, maxDuration: time.Hour, heartbeat: 15 * time.Second,
		recheck: defaultStreamRecheck, writeTimeout: defaultStreamWriteTimeout, pending: defaultPendingBytes}
}

// withStreams sets the limits of the event streams.
func withStreams(max, perClient int, maxDuration, heartbeat time.Duration) Option {
	return func(s *settings) {
		if max < 0 || perClient < 0 || maxDuration < 0 || heartbeat <= 0 {
			s.errs = append(s.errs, errors.New("dovela: HTTP_MAX_STREAMS, HTTP_MAX_STREAMS_PER_CLIENT and HTTP_STREAM_MAX_DURATION must not be negative, and HTTP_STREAM_HEARTBEAT must be positive"))
			return
		}
		s.streams.max, s.streams.perClient, s.streams.maxDuration, s.streams.heartbeat = max, perClient, maxDuration, heartbeat
	}
}

// streamSet counts the streams of a server, and knows when the http.Servers
// that carry them shut down.
type streamSet struct {
	mu        sync.Mutex
	open      int
	perClient map[string]int
	bySubject map[string]map[*stream]struct{} // for EndStreams
	ends      atomic.Uint64                   // calls of EndStreams (admitStream)
	stopping  map[*http.Server]chan struct{}
	dead      context.Context // ends with kill
	kill      context.CancelFunc
}

// killed returns a context that ends when the server stops waiting for the
// messages of the WebSockets.
func (s *streamSet) killed() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead == nil {
		s.dead, s.kill = context.WithCancel(context.Background())
	}
	return s.dead
}

// abandon cancels the messages in progress, at the end of the shutdown
// timeout.
func (s *streamSet) abandon() {
	s.killed()
	s.kill()
}

// enter takes a place for a stream of client.
func (s *streamSet) enter(client string, cfg *streamSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cfg.perClient > 0 && s.perClient[client] >= cfg.perClient {
		return ErrTooManyStreams
	}
	if cfg.max > 0 && s.open >= cfg.max {
		return ErrOverloaded
	}
	if s.perClient == nil {
		s.perClient = map[string]int{}
	}
	s.open++
	s.perClient[client]++
	return nil
}

func (s *streamSet) leave(client string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open--
	if s.perClient[client]--; s.perClient[client] == 0 {
		delete(s.perClient, client)
	}
}

// shutdown returns a channel that is closed when hs begins to shut down: it
// waits for every request to end, and streams end only if told to.
func (s *streamSet) shutdown(hs *http.Server) <-chan struct{} {
	if hs == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.stopping[hs]; c != nil {
		return c
	}
	if s.stopping == nil {
		s.stopping = map[*http.Server]chan struct{}{}
	}
	c := make(chan struct{})
	s.stopping[hs] = c
	hs.RegisterOnShutdown(sync.OnceFunc(func() { close(c) }))
	return c
}

// Why a stream ended before its events did, as the cause of its context.
var (
	errStreamDuration = errors.New("max_duration")
	errStreamShutdown = errors.New("shutdown")
	errStreamEnded    = errors.New("ended") // EndStreams
)

// revokedError ends a stream whose credentials are no longer valid.
type revokedError struct{ error }

func (e revokedError) Unwrap() error { return e.error }

// stream is the response of a streaming endpoint. Only the goroutine of
// pump writes to the client once it has started; the one of the request runs
// the events and leaves them in buf.
type stream struct {
	s      *Server
	began  time.Time
	req    *http.Request // with ctx
	ctx    context.Context
	cancel context.CancelCauseFunc
	auth   *routeAuth
	limit  *time.Timer // the handler timeout, until the stream starts

	w       http.ResponseWriter
	rc      *http.ResponseController
	sock    *socket // nil unless it is a WebSocket
	started bool
	events  int64
	reason  string

	mu   sync.Mutex
	buf  bytes.Buffer  // what pump has not taken yet
	some chan struct{} // there is something in buf
	room chan struct{} // pump took what there was
	end  chan struct{} // no more will come
	done chan struct{} // pump returned
	slow bool          // the client stopped reading; known then
	cut  bool          // a write was cut or failed: the connection is of no use; known then
	last bytes.Buffer  // the problem of a caller whose access ended; set before end is closed

	// What EndStreams needs to know. Not under mu: code of the application
	// runs while mu is held (fill), and may call EndStreams.
	life     sync.Mutex
	begun    bool // the client has its headers, or will
	ending   bool // EndStreams was called
	finished bool // its reason is settled

	// The write in progress, which cutWrite shortens (endstreams.go).
	writing   sync.Mutex
	shorten   func() // nil while nothing is written
	shortened bool
}

type streamKey struct{}

// streamHandler runs the handler of a streaming route. ends is what
// streamSet.ends was before the caller was authenticated.
func (s *Server) streamHandler(w http.ResponseWriter, req *http.Request, r Route, auth *routeAuth, ends uint64) {
	st := &stream{s: s, auth: auth, some: make(chan struct{}, 1), room: make(chan struct{}, 1), end: make(chan struct{}), done: make(chan struct{})}
	req, unregister, ok := s.admitStream(w, req, st, ends)
	defer unregister()
	if !ok {
		return
	}
	ctx := req.Context()
	hs, _ := ctx.Value(http.ServerContextKey).(*http.Server)
	s.streams.shutdown(hs) // from now on, in case it begins before the stream does
	if !sim.IsSimulation(ctx) {
		client := "ip:" + s.clientKey(ClientIP(ctx))
		if p, ok := PrincipalFrom(ctx); ok {
			client = p.Scheme + ":" + p.Subject
		}
		leave, err := s.invoked.enter(ctx, &s.settings.streams)
		if err != nil {
			s.writeError(w, req, err)
			return
		}
		defer leave()
		if err := s.streams.enter(client, &s.settings.streams); err != nil {
			s.writeError(w, req, err)
			return
		}
		defer s.streams.leave(client)
		if c := streamConn(ctx); c != nil {
			defer c.hold()() // a drain does not count this connection
		}
	}
	st.ctx, st.cancel = context.WithCancelCause(context.WithValue(ctx, streamKey{}, st))
	defer st.cancel(nil)
	st.limit = time.AfterFunc(s.settings.timeouts.Handler, func() { st.cancel(context.DeadlineExceeded) })
	defer st.limit.Stop()
	st.req = req.WithContext(st.ctx)
	tw := &trackingWriter{ResponseWriter: w}
	err := r.Handle(tw, st.req)
	switch {
	case err == nil:
	case tw.wrote:
		s.settings.logger.ErrorContext(ctx, "dovela: handler failed after writing the response", "route", r.ID, "error", err, "request_id", RequestID(ctx))
	case errors.Is(context.Cause(st.ctx), context.DeadlineExceeded):
		s.writeError(w, req, fmt.Errorf("%w: %w", context.DeadlineExceeded, err))
	default:
		s.writeError(w, req, err)
	}
}

// ServeEvents sends events to the client until they end or the client leaves.
// Generated code calls it with what the handler returned.
func ServeEvents[T any](w http.ResponseWriter, r *http.Request, events live.Events[T]) error {
	st, _ := r.Context().Value(streamKey{}).(*stream)
	if st == nil {
		return errors.New("dovela: ServeEvents outside of a streaming route")
	}
	if events == nil {
		return errors.New("dovela: the handler returned no events and no error")
	}
	if err := st.start(w); err != nil || !st.started {
		return err
	}
	finished := false
	var failure error
	defer func() {
		if !finished { // a panic, which goes on once the client knows
			failure = errInternal
		}
		st.finish(failure)
	}()
	failure = sendEvents(st, events)
	finished = true
	return nil
}

// sendEvents leaves the events for the client, and returns why they failed.
func sendEvents[T any](st *stream, events live.Events[T]) error {
	for e, err := range events {
		if err != nil {
			return err
		}
		if st.ctx.Err() != nil {
			return nil
		}
		if e.Kind == live.Data {
			err = st.send(e.ID, e.Name, &e.Data)
		} else {
			err = st.mark(e.ID, e.Kind)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// start sends the headers and leaves the request out of what bounds the
// others.
func (st *stream) start(w http.ResponseWriter) error {
	if err := invocationOf(st.ctx).countBody(st.ctx); err != nil {
		return err
	}
	if !st.limit.Stop() {
		return context.DeadlineExceeded
	}
	if err := st.ctx.Err(); err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no") // nginx would hold the events back
	if st.req.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return nil
	}
	st.w, st.rc = w, http.NewResponseController(w)
	w.WriteHeader(http.StatusOK)
	// Clients that lose the server together come back at different times.
	fmt.Fprintf(&st.buf, "retry: %d\n\n", 1000+rand.IntN(4000))
	st.some <- struct{}{}
	st.begin(info(st.ctx))
	return nil
}

// begin starts the stream, once the client has its headers or will.
func (st *stream) begin(ri *requestInfo) {
	st.began, st.started = time.Now(), true
	st.life.Lock()
	st.begun = true
	ending := st.ending
	st.life.Unlock()
	if ri != nil {
		if ri.release != nil {
			ri.release()
			ri.release = nil
		}
		ri.stream = &StreamEvent{Route: ri.pattern, Endpoint: ri.route, Socket: st.sock != nil}
		st.s.observeStream(st.ctx, *ri.stream, true)
	}
	if ending {
		st.cancel(errStreamEnded) // before anything is sent
	}
	go st.pump()
}

// finish ends the stream, telling the client about failure, and reports it.
func (st *stream) finish(failure error) {
	st.reason = "done"
	if st.ctx.Err() != nil {
		failure = nil
		cause := context.Cause(st.ctx)
		var revoked revokedError
		var refused refusedError
		switch {
		case errors.Is(cause, errStreamSlow):
			st.reason = "slow"
		case errors.As(cause, &refused):
			st.reason = "refused"
			st.s.settings.logger.WarnContext(st.ctx, "dovela: a WebSocket was closed for what its client sent", "error", refused.error, "request_id", RequestID(st.ctx))
		case errors.As(cause, &revoked):
			st.reason, failure = "credentials", revoked.error
		case errors.Is(cause, errStreamFailed):
			st.reason, failure = "error", errInternal
		case errors.Is(cause, errStreamDuration), errors.Is(cause, errStreamShutdown), errors.Is(cause, errStreamEnded):
			st.reason = cause.Error()
		default:
			st.reason = "client"
		}
	} else if failure != nil {
		st.reason = "error"
	}
	if failure != nil {
		p := st.failed(failure)
		if st.accessOver() {
			_ = st.format(&st.last, "", "dovela.problem", p)
		} else {
			st.mu.Lock()
			_ = st.format(&st.buf, "", "dovela.problem", p)
			st.mu.Unlock()
		}
	}
	close(st.end)
	<-st.done
	st.settle()
	st.reason = invocationOf(st.ctx).streamEnded(st, st.reason)
	if ri := info(st.ctx); ri != nil && ri.stream != nil {
		ri.stream.Events, ri.stream.Reason, ri.stream.Duration = st.events, st.reason, time.Since(st.began)
		if st.sock != nil {
			ri.stream.Messages = st.sock.messages
		}
		st.s.observeStream(st.ctx, *ri.stream, false)
	}
}

// failed reports the failure that ends the stream, and returns its problem.
func (st *stream) failed(failure error) problem {
	p, retryAfter := st.s.describe(st.req, failure)
	st.s.report(st.req, p, failure)
	invocationOf(st.ctx).streamFailed(p, retryAfter)
	return p
}

// send leaves an event for the client.
func (st *stream) send(id, name string, data any) error {
	if bad := strings.ContainsAny(id, "\n\r\x00") || strings.ContainsAny(name, "\n\r\x00"); bad || strings.HasPrefix(name, "dovela.") {
		return fmt.Errorf("dovela: invalid event: ID %q, name %q", id, name)
	}
	if err := st.put(func(b *bytes.Buffer) error { return st.format(b, id, name, data) }); err != nil {
		return err
	}
	st.events++
	return nil
}

// format writes an event as the client expects it.
func (st *stream) format(b *bytes.Buffer, id, name string, data any) error {
	if st.sock != nil {
		return writeFrame(b, nil, id, name, data)
	}
	writeEvent(b, id, name)
	return writeData(b, data)
}

// mark leaves an event without data.
func (st *stream) mark(id string, kind live.Kind) error {
	if strings.ContainsAny(id, "\n\r\x00") || kind != live.Position && kind != live.Reset {
		return fmt.Errorf("dovela: invalid event: ID %q, kind %d", id, kind)
	}
	return st.put(func(b *bytes.Buffer) error {
		if st.sock != nil {
			name := ""
			if kind == live.Reset {
				name = "dovela.reset"
			}
			return writeFrame(b, nil, id, name, nil)
		}
		if kind == live.Reset {
			writeEvent(b, id, "dovela.reset")
			b.WriteString("data: null\n\n")
			return nil
		}
		writeEvent(b, id, "")
		b.WriteByte('\n')
		return nil
	})
}

// put leaves for the client what write writes. Once more than
// HTTP_STREAM_PENDING_BYTES wait for the client to read them, it waits too.
func (st *stream) put(write func(*bytes.Buffer) error) error {
	most := st.s.settings.streams.pending
	size, err := st.fill(write)
	if err != nil {
		return err
	}
	wake(st.some)
	for size > most {
		select {
		case <-st.room:
		case <-st.ctx.Done():
			return nil // the loop sees it
		}
		st.mu.Lock()
		size = st.buf.Len()
		st.mu.Unlock()
		if size <= most {
			wake(st.room) // the answer to a message may wait too
		}
	}
	return nil
}

func (st *stream) fill(write func(*bytes.Buffer) error) (size int, err error) {
	st.mu.Lock()
	defer st.mu.Unlock() // encoding runs code of the application
	before := st.buf.Len()
	ok := false
	defer func() {
		if !ok {
			st.buf.Truncate(before)
		}
	}()
	if err := write(&st.buf); err != nil {
		return 0, err
	}
	ok = true
	return st.buf.Len(), nil
}

func wake(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func writeEvent(b *bytes.Buffer, id, name string) {
	if id != "" {
		b.WriteString("id: ")
		b.WriteString(id)
		b.WriteByte('\n')
	}
	if name != "" {
		b.WriteString("event: ")
		b.WriteString(name)
		b.WriteByte('\n')
	}
}

// writeData writes v as the data of an event. JSON has no line breaks.
func writeData(b *bytes.Buffer, v any) error {
	b.WriteString("data: ")
	if err := json.NewEncoder(b).Encode(v); err != nil {
		return fmt.Errorf("dovela: encoding an event: %w", err)
	}
	b.WriteByte('\n')
	return nil
}

// pump sends what the events leave, as much at once as there is, and watches
// over the stream.
func (st *stream) pump() {
	defer close(st.done)
	cfg := &st.s.settings.streams
	heartbeat := time.NewTimer(cfg.heartbeat)
	defer heartbeat.Stop()
	var expired <-chan time.Time
	if cfg.maxDuration > 0 {
		// Up to a tenth less, so that streams that began together do not all
		// come back together.
		t := time.NewTimer(cfg.maxDuration - rand.N(cfg.maxDuration/10+1))
		defer t.Stop()
		expired = t.C
	}
	if (st.auth.secured() || st.s.certRechecked(st.req)) && !sim.IsSimulation(st.ctx) {
		defer st.watchAccess(cfg.recheck + rand.N(cfg.recheck/10+1)).end(st)
	}
	defer context.AfterFunc(st.ctx, st.cutWrite)()
	hs, _ := st.ctx.Value(http.ServerContextKey).(*http.Server)
	stopping := st.s.streams.shutdown(hs)
	var out bytes.Buffer
	write := func() {
		st.mu.Lock()
		out, st.buf = st.buf, out
		st.mu.Unlock()
		wake(st.room)
		if out.Len() > 0 && !st.cut {
			if err := st.write(out.Bytes(), cfg.writeTimeout, false); err != nil {
				st.cut = true
				st.slow = errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, errStreamSlow)
				st.cancel(err)
			}
			heartbeat.Reset(cfg.heartbeat)
		}
		if out.Reset(); out.Cap() > 4<<10 {
			out = bytes.Buffer{} // a quiet stream holds little memory
		}
	}
	for {
		select {
		case <-st.some:
			write()
		case <-heartbeat.C:
			if st.sock != nil {
				st.sock.ping()
				heartbeat.Reset(cfg.heartbeat)
				continue
			}
			st.mu.Lock()
			if st.buf.Len() == 0 {
				st.buf.WriteString(":\n\n")
			}
			st.mu.Unlock()
			write()
		case <-expired:
			st.cancel(errStreamDuration)
		case <-stopping:
			stopping = nil
			st.cancel(errStreamShutdown)
		case <-st.end:
			write()
			if st.last.Len() > 0 && !st.cut {
				st.cut = st.write(st.last.Bytes(), cfg.writeTimeout, true) != nil
			}
			if st.life.Lock(); st.ending {
				st.cancel(errStreamEnded) // EndStreams counted it, or will not
			}
			st.finished = true
			st.life.Unlock()
			return
		}
	}
}

// write sends b within timeout, or within accessGrace once the access of the
// caller has ended. Then it sends no events any more, only what is last.
func (st *stream) write(b []byte, timeout time.Duration, last bool) error {
	if st.sock != nil {
		return st.sock.write(b, timeout, last)
	}
	_ = st.rc.SetWriteDeadline(time.Now().Add(timeout)) // a test recorder has none
	over := st.startWrite(func() { _ = st.rc.SetWriteDeadline(time.Now().Add(accessGrace)) })
	defer st.endWrite()
	if over && !last {
		st.endWrite()
		_ = st.rc.SetWriteDeadline(time.Time{})
		return nil
	}
	if _, err := st.w.Write(b); err != nil {
		return err
	}
	if err := st.rc.Flush(); err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			st.s.settings.logger.Error("dovela: events cannot be sent as they come: a middleware around the handler hides http.Flusher (give its ResponseWriter an Unwrap method)")
		}
		return err
	}
	st.endWrite()
	// In HTTP/2 the deadline would also end a stream with nothing to write.
	_ = st.rc.SetWriteDeadline(time.Time{})
	return nil
}

// recheck returns why the caller may no longer receive the events. When that
// cannot be known for now, the stream goes on.
func (st *stream) recheck() (err error) {
	defer func() {
		if v := recover(); v != nil { // a panic here would end the process
			st.s.settings.logger.Error("dovela: checking the credentials of a stream panicked", "panic", v)
			err = nil
		}
	}()
	if err := st.s.certRevoked(st.req); err != nil || !st.auth.secured() {
		return err
	}
	_, err = st.s.authenticate(st.req, st.auth, nil)
	if fe, ok := fault.As(err); ok && (fe.Kind() == fault.KindUnauthenticated || fe.Kind() == fault.KindForbidden) {
		return err
	}
	return nil
}

// observeStream reports the start or the end of a stream.
func (s *Server) observeStream(ctx context.Context, e StreamEvent, start bool) {
	if sim.IsSimulation(ctx) {
		return
	}
	ri := info(ctx)
	for i := range s.settings.observers {
		if !start {
			i = len(s.settings.observers) - 1 - i
		}
		f := s.settings.observers[i].StreamStart
		if !start {
			f = s.settings.observers[i].StreamEnd
		}
		if f != nil {
			f(ri.observerCtx(ctx, i), e)
		}
	}
}

// streaming reports whether a route is an event stream, and whether it is a
// WebSocket.
func (s *Server) streaming(r Route) (stream, socket bool) {
	ep, ok := s.manifest.Endpoint(r.ID)
	return ok && ep.Stream, ok && ep.Message != nil
}

// streamAttrs are what the access log says about a stream.
func streamAttrs(e *StreamEvent) []slog.Attr {
	attrs := []slog.Attr{slog.Int64("events", e.Events), slog.String("stream_end", e.Reason)}
	if e.Socket {
		attrs = append(attrs, slog.Int64("messages", e.Messages))
	}
	return attrs
}

// streamWarnings tells about limits that do not fit together.
func (s *Server) streamWarnings() {
	s.streamTuningWarnings()
	n, conns := s.settings.streams.max, s.mem.conns
	if conns == 0 || n > 0 && n < conns {
		return
	}
	for _, ep := range s.manifest.Endpoints {
		if ep.Stream {
			s.settings.logger.Warn("dovela: event streams can take every connection: set HTTP_MAX_STREAMS below HTTP_MAX_CONNECTIONS", "max_streams", n, "max_connections", conns)
			return
		}
	}
}
