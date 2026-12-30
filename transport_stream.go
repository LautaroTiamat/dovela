package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/live"
	"github.com/LautaroTiamat/dovela/rt"
)

// Streams of events for other transports. InvokeStream runs the route as an
// HTTP request would, with a writer that takes the event stream that the
// route writes (the format of docs/REALTIME.md, which is frozen) and turns
// each block back into an event for the caller. Everything that rules a
// stream over HTTP rules these ones too, because it is the same code: limits,
// heartbeats, slow clients, the check of the credentials, the maximum
// duration, observers and logs.

// EventSink receives what an event stream sends, for InvokeStream. Like
// Observer, new optional fields may be added in later versions.
type EventSink struct {
	// Start is called once, when the stream starts, with the headers of the
	// response (X-Request-Id, Deprecation…) and before any event. Optional.
	// Its errors are as those of Event.
	Start func(header http.Header) error
	// Event is called with each event, in order, never by two goroutines at
	// once. Required. e.Data is the JSON of the data and is valid only during
	// the call. e.Kind tells what it is: live.Data, an event (an empty Name is
	// "message"); live.Position, a position to resume from, and with an empty
	// ID a heartbeat (HTTP_STREAM_HEARTBEAT) that only keeps the connection
	// alive; live.Reset, the "dovela.reset" event. Kinds added later must be
	// ignored.
	//
	// Event must return when ctx is done: ctx ends when the client has taken
	// too long to read (the stream then ends as "slow") or when the call
	// ends. The events that were waiting when the call ended still come, with
	// a ctx that is done: a sink that can send them may, and one that cannot
	// returns ctx.Err(). When the access of the caller ends ("credentials",
	// "ended") no other event comes, and an Event in progress has one second
	// more: ctx is then canceled with the cause os.ErrDeadlineExceeded.
	//
	// An error ends the stream as "client", or, when it is or wraps a
	// fault.Error, as "error", and the Result is that problem. A sink that
	// panics ends it as "error", and the Result is a 500.
	Event func(ctx context.Context, e live.Event[json.RawMessage]) error
}

// InvokeStream runs an operation whose response is a stream of events
// (Operation.Stream, not a WebSocket) through the complete middleware chain
// and returns when the stream has ended.
//
// The error is non-nil only for a call that cannot be made, as in Invoke; it
// is ErrStreamOperation for a WebSocket. A stream that did not start (the
// caller is not authenticated, the input is not valid, there are too many
// streams) is the Result that Invoke would give, with an empty StreamEnd, and
// nothing of sink is called. Otherwise the events go to sink as they come and
// Result.StreamEnd is why the stream ended. When it ended because of a
// failure ("error", "credentials"), the Result is that problem, so OK reports
// false.
//
// Only "done" says that the client got every event: a stream that ended as
// "client", "slow", "shutdown", "max_duration" or "ended" (EndStreams) has no
// problem to report, and the client may connect again.
//
// The stream has the limits of the ones over HTTP and counts with them
// (HTTP_MAX_STREAMS, HTTP_MAX_STREAMS_PER_CLIENT, HTTP_STREAM_MAX_DURATION).
// With HTTP_MAX_STREAMS=0, which leaves HTTP streams to the limit of
// connections, the streams of InvokeStream are limited to 1000. It ends as
// "shutdown" when the server stops, and as "client" when ctx is canceled. A
// Server on which any ListenAndServe or Serve has ended starts no more streams
// of InvokeStream: they end as "shutdown" at once.
//
// As over HTTP, the headers, the path and the query of the call together may
// have at most 32 KiB (the Result is a 431, headers_too_large), and the value
// of a header no control characters (400, invalid_input).
func (s *Server) InvokeStream(ctx context.Context, c Call, sink EventSink) (*Result, error) {
	op, ok := s.Operation(c.Operation)
	switch {
	case !ok:
		return nil, fmt.Errorf("%w %q", ErrUnknownOperation, c.Operation)
	case op.Message != nil:
		return nil, fmt.Errorf("%w: %s is a WebSocket", ErrStreamOperation, op.ID)
	case !op.Stream:
		return nil, fmt.Errorf("dovela: operation %s is not a stream of events", op.ID)
	case len(op.UploadTypes) > 0 && c.Upload == nil:
		return nil, fmt.Errorf("%w: %s", ErrUploadOperation, op.ID)
	case sink.Event == nil:
		return nil, errors.New("dovela: InvokeStream needs EventSink.Event")
	}
	run, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	w := &eventWriter{srv: s, op: op.ID, sink: sink, ctx: ctx, header: http.Header{}, status: http.StatusOK}
	// From the start of the stream on, as over HTTP: until then the call is a
	// request like any other, which the shutdown waits for.
	w.onStart = func() { s.invoked.started(w, cancel) }
	defer s.invoked.ended(w)
	inv := &invocation{target: op.ID, transport: c.Transport, internal: c.RemoteAddr == "", events: w}
	req, err := s.invocationRequest(run, c, op, inv)
	if err != nil {
		return nil, err
	}
	inv.refused = s.checkStreamRequest(req)
	// The stream may last for hours: what the call brought lives only for as
	// long as the request needs it.
	c = Call{}
	s.handler.ServeHTTP(w, req)
	if !w.started {
		delete(w.header, "Content-Length")
		return &Result{Status: w.status, Header: w.header, Body: w.body.Bytes()}, nil
	}
	if w.end == "" || w.end == "error" && w.problem == nil {
		// The sink panicked at the very end, or something of the server did
		// around the stream: the caller must not take it for a success.
		w.end = "error"
		p, _ := s.describe(req, errInternal)
		p.RequestID = w.sent.Get("X-Request-Id")
		w.problem = &p
	}
	res := &Result{Status: http.StatusOK, Header: w.sent, StreamEnd: w.end}
	if w.problem != nil {
		body, _ := json.Marshal(w.problem)
		res.Status, res.Body = w.problem.Status, append(body, '\n')
		res.Header.Set("Content-Type", "application/problem+json")
		if w.retryAfter > 0 {
			res.Header.Set("Retry-After", strconv.FormatInt(int64((w.retryAfter+time.Second-1)/time.Second), 10))
		}
	}
	return res, nil
}

// headerSlack is what net/http reads of a request over MaxHeaderBytes.
const headerSlack = 4 << 10

var errHeadersTooLarge = &statusError{status: http.StatusRequestHeaderFieldsTooLarge, code: "headers_too_large", message: "The headers and the parameters of the request are too large."}

// checkStreamRequest refuses what net/http refuses before a request over HTTP
// gets to the server: headers, path and query over the limit of the server,
// which a stream would hold for as long as it is open, and values that a
// header cannot have, which a handler does not expect (a line break in a
// Last-Event-ID).
func (s *Server) checkStreamRequest(req *http.Request) error {
	limit := s.settings.maxHeaderBytes
	if limit <= 0 {
		limit = http.DefaultMaxHeaderBytes
	}
	n := len(req.URL.EscapedPath()) + len(req.URL.RawQuery)
	var bad string
	for k, vs := range req.Header {
		for _, v := range vs {
			n += len(k) + len(v) + len(": \r\n")
			if strings.ContainsFunc(v, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) {
				bad = k
			}
		}
	}
	switch {
	case n > limit+headerSlack:
		return errHeadersTooLarge
	case bad != "":
		return rt.ErrInvalidInput.WithDetail(bad)
	}
	return nil
}

// countBody counts in the budget of bodies the body of an invoked stream that
// its handler has not read when the stream starts: it may still read it, so
// it stays in memory. A body that was read is no longer held here, and its
// room is given back when the stream ends, as over HTTP: what the handler
// made of it lives as long. inv may be nil.
func (inv *invocation) countBody(ctx context.Context) error {
	if inv == nil || inv.events == nil {
		return nil
	}
	if ri := info(ctx); ri != nil && ri.body != nil {
		return ri.body.countUnread()
	}
	return nil
}

// eventWriter is the response of an invoked stream. Until the stream starts it
// keeps the response, as resultWriter does; from then on each Write brings
// complete blocks of the event stream, which go to the sink.
//
// The goroutine of the request writes the headers and the one of
// stream.pump the events: one after the other, and InvokeStream reads the
// rest once both are done.
type eventWriter struct {
	srv     *Server
	op      string
	sink    EventSink
	ctx     context.Context // of the caller
	onStart func()

	header      http.Header
	status      int
	body        bytes.Buffer // of a response that is not a stream
	wroteHeader bool

	started  bool
	sent     http.Header // the headers that Start got
	pace     sync.Mutex  // of the next two, which cutWrite changes during a Write
	deadline time.Time   // for the client to read the next Write
	hurry    func()      // told of a new deadline while a Write is in progress
	err      error       // why nothing more is sent
	panicked bool        // a function of the sink did

	end        string // see invocation.streamEnded
	problem    *problem
	retryAfter time.Duration
}

func (w *eventWriter) Header() http.Header { return w.header }

func (w *eventWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.status, w.wroteHeader = status, true
	if status != http.StatusOK || w.header.Get("Content-Type") != "text/event-stream" {
		return
	}
	w.started, w.sent = true, w.header.Clone()
	for _, k := range []string{"Content-Type", "Content-Length", "X-Accel-Buffering"} {
		delete(w.sent, k)
	}
	w.onStart()
	if w.sink.Start != nil {
		// The first Write, which every stream has, returns the error.
		w.err = w.guard(func() error { return w.sink.Start(w.sent.Clone()) })
	}
}

func (w *eventWriter) Write(b []byte) (int, error) {
	if !w.started {
		w.wroteHeader = true
		return w.body.Write(b)
	}
	if w.err == nil {
		w.err = w.guard(func() error { return w.deliver(b) })
	}
	if w.err != nil {
		return 0, w.err
	}
	return len(b), nil
}

// FlushError does nothing: an event has been taken when Write returns.
func (w *eventWriter) FlushError() error { return nil }

// SetWriteDeadline sets the time that the sink has for the next Write, or
// for the one in progress: that one is cut then, after the event on its way.
func (w *eventWriter) SetWriteDeadline(t time.Time) error {
	w.pace.Lock()
	defer w.pace.Unlock()
	w.deadline = t
	if w.hurry != nil {
		w.hurry()
	}
	return nil
}

// guard runs a function of the sink, whose panic would end the process on the
// goroutine of stream.pump. The panic ends the stream as a failure of the
// server.
func (w *eventWriter) guard(f func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			w.panicked, err = true, errStreamFailed
			if v != http.ErrAbortHandler {
				w.srv.settings.logger.ErrorContext(w.ctx, "dovela: panic", "panic", v, "request_id", w.header.Get("X-Request-Id"), "route", w.op, "stack", string(debug.Stack()))
			}
		}
	}()
	return f()
}

// deliver hands the blocks of b to the sink, within the deadline.
func (w *eventWriter) deliver(b []byte) error {
	ctx, cut := context.WithCancelCause(w.ctx)
	defer cut(nil)
	hurried := make(chan struct{})
	w.pace.Lock()
	deadline := w.deadline
	w.hurry = func() {
		w.hurry = nil
		close(hurried)
		time.AfterFunc(time.Until(w.deadline), func() { cut(os.ErrDeadlineExceeded) })
	}
	w.pace.Unlock()
	defer func() {
		w.pace.Lock()
		w.hurry = nil
		w.pace.Unlock()
	}()
	if !deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	for len(b) > 0 {
		select {
		case <-hurried:
			return os.ErrDeadlineExceeded // no other event
		default:
		}
		e, ok, rest, err := parseEventBlock(b)
		if err != nil {
			return err
		}
		b = rest
		if !ok {
			continue
		}
		err = w.sink.Event(ctx, e)
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return os.ErrDeadlineExceeded // whatever the sink says
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// errEventBlock cannot happen with what this runtime writes.
var errEventBlock = errors.New("dovela: unexpected event-stream line")

// parseEventBlock reads the first block of an event stream that this server
// wrote (writeEvent, writeData, stream.mark, the heartbeat, "retry:"), and
// returns what follows it. ok is false for a block that is not an event: the
// "retry:" of the start, and "dovela.problem", which the invocation gets
// apart (streamFailed). e.Data is a part of b.
func parseEventBlock(b []byte) (e live.Event[json.RawMessage], ok bool, rest []byte, err error) {
	var data []byte
	var comment, retry, lines bool
	for {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			return e, false, nil, errEventBlock // a block that does not end
		}
		line := b[:i]
		b = b[i+1:]
		if len(line) == 0 {
			break
		}
		if v, is := bytes.CutPrefix(line, []byte("id: ")); is && !lines {
			e.ID = string(v)
		} else if v, is := bytes.CutPrefix(line, []byte("event: ")); is && e.Name == "" && data == nil {
			e.Name = string(v)
		} else if v, is := bytes.CutPrefix(line, []byte("data: ")); is && data == nil && !comment && !retry {
			data = v
		} else if line[0] == ':' && !lines {
			comment = true
		} else if bytes.HasPrefix(line, []byte("retry: ")) && !lines {
			retry = true
		} else {
			return e, false, nil, errEventBlock
		}
		lines = true
	}
	switch {
	case data == nil && e.Name != "":
		return e, false, nil, errEventBlock
	case retry:
		return e, false, b, nil
	case data == nil:
		// A position, or without an ID something that only keeps the
		// connection alive.
		e.Kind = live.Position
	case e.Name == "dovela.problem":
		return e, false, b, nil
	case e.Name == "dovela.reset":
		e.Kind, e.Name = live.Reset, ""
	default:
		e.Data = data
	}
	return e, true, b, nil
}

// streamFailed keeps the problem that ends an invoked stream. inv may be nil.
func (inv *invocation) streamFailed(p problem, retryAfter time.Duration) {
	if inv != nil && inv.events != nil {
		inv.events.problem, inv.events.retryAfter = &p, retryAfter
	}
}

// streamEnded keeps why an invoked stream ended, and returns it: a stream
// whose last events the sink did not take is not "done", and one that ended
// for a fault of the sink is a failure. inv may be nil.
func (inv *invocation) streamEnded(st *stream, reason string) string {
	if inv == nil || inv.events == nil {
		return reason
	}
	w := inv.events
	_, failed := fault.As(w.err)
	switch {
	case w.panicked:
		reason = "error"
	case failed && w.problem == nil:
		reason = "error"
		p, retryAfter := st.s.describe(st.req, w.err)
		st.s.report(st.req, p, w.err)
		inv.streamFailed(p, retryAfter)
	case w.err != nil && reason == "done":
		reason = "client"
	}
	w.end = reason
	return reason
}

// maxInvokedStreams limits the streams of InvokeStream when HTTP_MAX_STREAMS
// is 0. Every stream over HTTP holds a connection, which has a limit of its
// own; these ones do not.
const maxInvokedStreams = 1000

// invokedStreams is what the server knows of its InvokeStream calls.
type invokedStreams struct {
	mu      sync.Mutex
	open    int // counted only with HTTP_MAX_STREAMS=0
	limit   int // set by tests; 0 is maxInvokedStreams
	stopped bool
	running map[*eventWriter]context.CancelCauseFunc
}

// started tells that the stream of w goes on until cancel is called. The
// server that has stopped cancels it at once.
func (i *invokedStreams) started(w *eventWriter, cancel context.CancelCauseFunc) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.stopped {
		cancel(errStreamShutdown)
		return
	}
	if i.running == nil {
		i.running = map[*eventWriter]context.CancelCauseFunc{}
	}
	i.running[w] = cancel
}

func (i *invokedStreams) ended(w *eventWriter) {
	i.mu.Lock()
	defer i.mu.Unlock()
	delete(i.running, w)
}

// stop ends every invoked stream, and the ones that start later. They are all
// canceled when it returns, so a transport that is stopped next and cancels
// its calls does not change why they ended.
func (i *invokedStreams) stop() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.stopped = true
	for w, cancel := range i.running {
		cancel(errStreamShutdown)
		delete(i.running, w)
	}
}

// enter takes a place for the stream of an invocation when HTTP_MAX_STREAMS
// does not limit it.
func (i *invokedStreams) enter(ctx context.Context, cfg *streamSettings) (leave func(), err error) {
	if cfg.max > 0 || invocationOf(ctx) == nil {
		return func() {}, nil
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	limit := i.limit
	if limit == 0 {
		limit = maxInvokedStreams
	}
	if i.open >= limit {
		return nil, ErrOverloaded
	}
	i.open++
	return func() {
		i.mu.Lock()
		defer i.mu.Unlock()
		i.open--
	}, nil
}
