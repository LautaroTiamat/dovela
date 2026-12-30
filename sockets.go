package dovela

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/internal/tracehook"
	"github.com/LautaroTiamat/dovela/live"
	"github.com/LautaroTiamat/dovela/rt"
	"github.com/LautaroTiamat/dovela/trace"
)

// WebSockets: an endpoint whose handler returns a live.Socket is a
// conversation. It is an event stream (events.go) that also receives: the same
// limits, checks and endings apply, and each message of the client is handled
// as a request of its own, with its ID, deadline, trace, log line and audit
// record, one at a time and in order unless live.Socket.Concurrency says
// otherwise.
//
// The protocol itself is in a module of its own (contrib/wsdovela), so that a
// service without WebSockets does not depend on it.
//
// On the wire every message is a JSON object in a text frame:
//
//	client  {"id":"7","data":{…}}                          id is optional
//	server  {"id":"…","event":"stock","data":{…}}          an event
//	        {"id":"…"}                                     a position
//	        {"id":"…","event":"dovela.reset"}              events were lost
//	        {"re":"7","event":"dovela.ok"}                 message 7 was handled
//	        {"re":"7","event":"dovela.problem","data":{…}} or it failed
//	        {"event":"dovela.problem","data":{…}}          the conversation ends
//
// A binary message of the client, when the socket takes them
// (live.Socket.ReceiveBinary), is what it is: it has no id, and its failure is
// answered like the one of a message without an id.

// WebSocketUpgrader speaks the WebSocket protocol for the server.
// contrib/wsdovela implements it. It never gets a new method.
type WebSocketUpgrader interface {
	// Upgrade answers the handshake r, which the server has already checked
	// (its headers and its origin), choosing protocol, or none if it is empty.
	// When it fails it writes nothing to w.
	Upgrade(w http.ResponseWriter, r *http.Request, protocol string) (WebSocketConn, error)
}

// WebSocketConn is a connection. One goroutine reads, others write. It never
// gets a new method.
type WebSocketConn interface {
	// Read returns the next text message. It also answers the pings and the
	// closing of the client, so the server calls it all the time. It returns
	// an error that wraps ErrMessageRefused if the client sent something that
	// the connection does not take (a binary or a very long message).
	Read(ctx context.Context) ([]byte, error)
	// Write sends a text message.
	Write(ctx context.Context, message []byte) error
	// Ping sends a ping and waits for the answer.
	Ping(ctx context.Context) error
	// Close ends the conversation, waiting a little for the client to agree,
	// or cuts the connection if code is 0. A Read in progress returns.
	Close(code int, reason string) error
}

// WebSocketBinaryConn is a WebSocketConn that can also receive binary
// messages, for the sockets that take them (live.Socket.ReceiveBinary). It
// never gets a new method.
type WebSocketBinaryConn interface {
	WebSocketConn
	// ReadMessage is Read, also for binary messages: binary reports the kind.
	// The message is not used again by the connection.
	ReadMessage(ctx context.Context) (message []byte, binary bool, err error)
}

// ErrMessageRefused is what WebSocketConn.Read wraps when a client breaks the
// rules of the connection.
var ErrMessageRefused = errors.New("dovela: the client sent a message that is not accepted")

// WebSocketOptions limit the messages of each connection.
type WebSocketOptions struct {
	// MessageRate is how many messages per second are handled, after an
	// initial MessageBurst. The server reads more slowly from a client that
	// sends faster; nothing is refused. 0 is no limit.
	MessageRate  float64
	MessageBurst int
}

// WithWebSockets adds support for endpoints that return a live.Socket. Use
// wsdovela.Setup, of contrib/wsdovela, which calls it.
func WithWebSockets(u WebSocketUpgrader, o WebSocketOptions) Option {
	return func(s *settings) {
		if u == nil || o.MessageRate < 0 || o.MessageRate > 0 && o.MessageBurst < 1 {
			s.errs = append(s.errs, errors.New("dovela: WithWebSockets needs an upgrader, a rate that is not negative and, with a rate, a burst of at least 1"))
			return
		}
		s.sockets, s.socketOptions = u, o
	}
}

// What a browser asks for in Sec-WebSocket-Protocol: the version of the format
// above and, as it cannot send headers, the credentials in base64url.
const (
	socketProtocol       = "dovela.v1"
	socketBearerProtocol = "dovela.bearer."
	socketAPIKeyProtocol = "dovela.apikey."
)

var errUpgradeRequired = &statusError{status: http.StatusUpgradeRequired, code: "upgrade_required", message: "This endpoint is a WebSocket: connect to it with a WebSocket client."}

// handshake checks that req opens a WebSocket from an origin that may, and
// returns it with the credentials of the subprotocols in their headers.
func (s *Server) handshake(w http.ResponseWriter, req *http.Request, auth *routeAuth, cookies bool) (*http.Request, error) {
	if sim.SocketOf(req.Context()) != nil { // the docs
		return req, nil
	}
	h := req.Header
	// A body would be read as messages by one side and not by the other.
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(h.Get("Sec-WebSocket-Key")))
	if req.Method != http.MethodGet || req.ProtoMajor != 1 || !req.ProtoAtLeast(1, 1) || !hasToken(h, "Connection", "upgrade") || !hasToken(h, "Upgrade", "websocket") ||
		h.Get("Sec-WebSocket-Version") != "13" || req.ContentLength != 0 || err != nil || len(key) != 16 || len(h.Values("Sec-WebSocket-Key")) != 1 {
		w.Header().Set("Upgrade", "websocket")
		w.Header().Set("Sec-WebSocket-Version", "13")
		return nil, errUpgradeRequired
	}
	if !s.socketOrigin(req, cookies || s.ambientCert(req)) {
		return nil, errCORS
	}
	var protocols []string
	bearer, apiKey := "", ""
	for _, v := range h.Values("Sec-WebSocket-Protocol") {
		for p := range strings.SplitSeq(v, ",") {
			p = strings.TrimSpace(p)
			secret := &bearer
			coded, ok := strings.CutPrefix(p, socketBearerProtocol)
			if !ok {
				secret = &apiKey
				coded, ok = strings.CutPrefix(p, socketAPIKeyProtocol)
			}
			if !ok {
				protocols = append(protocols, p)
				continue
			}
			b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(coded, "="))
			if err != nil || bytes.ContainsAny(b, "\r\n") {
				b = []byte("invalid")
			}
			*secret = string(b)
		}
	}
	if bearer == "" && apiKey == "" {
		return req, nil
	}
	// From here on they are like those of any request, and nobody finds them
	// where they would not look for them.
	out := *req
	out.Header = h.Clone()
	out.Header.Del("Sec-WebSocket-Protocol")
	if len(protocols) > 0 {
		out.Header.Set("Sec-WebSocket-Protocol", strings.Join(protocols, ", "))
	}
	if auth != nil && auth.secured() {
		if bearer != "" && h.Get("Authorization") == "" {
			out.Header.Set("Authorization", "Bearer "+bearer)
		}
		if apiKey != "" && h.Get(s.apiKeyHeader) == "" {
			out.Header.Set(s.apiKeyHeader, apiKey)
		}
	}
	return &out, nil
}

// hasToken reports whether a header that is a list has token.
func hasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for t := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// socketOrigin reports whether the page that opens a WebSocket may: browsers
// do not apply CORS to them. It is one of the same host, or of an origin of
// HTTP_CORS_ORIGINS. When the handshake reads cookies (cookies true, see
// readsCookies), the browser opens the socket with the user's cookies, and
// nothing like the missing Access-Control-Allow-Credentials of fetch keeps
// the page from reading the answers: "*" then counts for nothing, and only
// the same host or an origin listed by name may open it. The same holds for
// a handshake on a connection that presented a client certificate, which the
// browser also attaches by itself (ambient), and for the patterns of
// HTTP_CORS_ORIGIN_PATTERNS, which count like "*": they trust every
// subdomain, also a forgotten one.
func (s *Server) socketOrigin(req *http.Request, ambient bool) bool {
	origin := req.Header.Get("Origin")
	if origin == "" {
		return true // not a browser
	}
	if u, err := url.Parse(origin); err == nil && u.Host != "" && strings.EqualFold(u.Host, req.Host) {
		return true
	}
	for _, o := range s.settings.corsOrigins {
		if (o == "*" && !ambient) || strings.EqualFold(o, origin) {
			return true
		}
	}
	return !ambient && matchOriginPatterns(s.settings.corsPatterns, origin)
}

// readsCookies reports whether the endpoint of route id binds a cookie
// (cookie:"name") or the whole Cookie header (header:"Cookie", in any case,
// as header names are; DOV116 warns about it).
func (s *Server) readsCookies(id string) bool {
	ep, ok := s.manifest.Endpoint(id)
	return ok && ep.ReadsCookies()
}

// socket is what a stream has when it is a WebSocket.
type socket struct {
	st       *stream
	c        WebSocketConn
	base     context.Context // of each message: that of the request, without its span
	in       chan inbound
	stop     chan struct{} // no more messages are handled
	reading  chan struct{} // closed when nobody reads any more
	busy     atomic.Bool   // nobody reads for now, as the last message waits its turn
	heard    atomic.Int64  // how many messages arrived
	pinging  atomic.Bool
	pings    sync.WaitGroup
	messages int64
	tokens   float64 // of the rate of messages
	filled   time.Time
	binary   func(*http.Request, []byte) error // nil when it takes no binary message
	turns    *turns                            // of the messages handled at once
}

// inbound is a message of the client.
type inbound struct {
	data   []byte
	binary bool
}

// Why a WebSocket ended, besides the reasons of every stream.
var (
	errStreamSlow   = errors.New("slow")
	errStreamFailed = errors.New("error")
	errStreamClosed = errors.New("client")
)

// refusedError ends a conversation whose client broke the rules.
type refusedError struct{ error }

func (e refusedError) Unwrap() error { return e.error }

// ServeSocket holds the conversation that a handler returned. Generated code
// calls it with the name of the handler and with read, which turns a message
// into the input of Receive and validates it.
func ServeSocket[In, Out any](w http.ResponseWriter, r *http.Request, name string, s live.Socket[In, Out], read func(r *http.Request, message []byte, in *In) error) error {
	st, _ := r.Context().Value(streamKey{}).(*stream)
	if st == nil {
		return errors.New("dovela: ServeSocket outside of a streaming route")
	}
	if s.Receive == nil {
		return errors.New("dovela: the handler returned a live.Socket without Receive and no error")
	}
	if err := st.upgrade(w); err != nil {
		return err
	}
	finished := false
	var failure error
	if s.ReceiveBinary != nil {
		st.sock.binary = func(r *http.Request, message []byte) error {
			ctx, span := trace.Start(r.Context(), trace.LayerInbound, name)
			err := s.ReceiveBinary(ctx, message)
			span.End(err)
			return err
		}
	}
	st.sock.turns = newTurns(s.Concurrency)
	receiving := st.sock.receive(func(r *http.Request, message []byte) error {
		var in In
		if err := read(r, message, &in); err != nil {
			return err
		}
		ctx, span := trace.Start(r.Context(), trace.LayerInbound, name)
		err := s.Receive(ctx, in)
		span.End(err)
		return err
	})
	defer func() {
		if !finished { // a panic, which goes on once the client knows
			failure = errInternal
		}
		close(st.sock.stop)
		receiving.Wait()
		st.finish(failure)
		st.sock.close()
	}()
	if s.Events == nil {
		<-st.ctx.Done()
	} else {
		failure = sendEvents(st, s.Events)
	}
	finished = true
	return nil
}

// upgrade is start for a WebSocket.
func (st *stream) upgrade(w http.ResponseWriter) error {
	if !st.limit.Stop() {
		return context.DeadlineExceeded
	}
	if err := st.ctx.Err(); err != nil {
		return err
	}
	// The request ends with the handshake. Its place among the requests in
	// progress (HTTP_MAX_IN_FLIGHT) goes back before the client can see the
	// conversation open: given back after, the next request of that client
	// could still find it taken.
	if ri := info(st.ctx); ri != nil && ri.release != nil {
		ri.release()
		ri.release = nil
	}
	var c WebSocketConn
	if docs := sim.SocketOf(st.ctx); docs != nil {
		w.WriteHeader(http.StatusSwitchingProtocols)
		c = docs
	} else {
		protocol := ""
		if hasToken(st.req.Header, "Sec-WebSocket-Protocol", socketProtocol) {
			protocol = socketProtocol
		}
		var err error
		if c, err = st.s.settings.sockets.Upgrade(w, st.req, protocol); err != nil {
			return fmt.Errorf("dovela: opening a WebSocket: %w", err)
		}
	}
	ri := info(st.ctx)
	base := ri.base
	if base == nil {
		base = st.ctx
	}
	if p, ok := PrincipalFrom(st.ctx); ok {
		base = ContextWithPrincipal(base, p)
	}
	st.sock = &socket{
		st: st, c: c, base: context.WithoutCancel(base), in: make(chan inbound),
		stop: make(chan struct{}), reading: make(chan struct{}),
		tokens: float64(st.s.settings.socketOptions.MessageBurst), filled: time.Now(),
	}
	st.begin(ri)
	return nil
}

// receive handles the messages of the client until the conversation ends, and
// the ones in progress to their end: only a client that left, or that may no
// longer be there, has it canceled.
func (so *socket) receive(handle func(*http.Request, []byte) error) *sync.WaitGroup {
	var wg sync.WaitGroup
	st := so.st
	ctx, cancel := context.WithCancel(so.base)
	abandon := context.AfterFunc(st.ctx, func() {
		if cause := context.Cause(st.ctx); cause != errStreamShutdown && cause != errStreamDuration && cause != errStreamEnded {
			cancel()
		}
	})
	killed := context.AfterFunc(st.s.streams.killed(), cancel)
	go func() {
		defer close(so.reading)
		so.read()
	}()
	wg.Go(func() {
		defer cancel()
		defer abandon()
		defer killed()
		var running sync.WaitGroup
		defer running.Wait() // before their context ends
		for {
			select {
			case <-so.stop:
				return
			case <-st.ctx.Done():
				return
			case m := <-so.in:
				if !so.take() || context.Cause(st.ctx) == errStreamEnded {
					return // after EndStreams nothing more is handled
				}
				if so.turns.most == 1 {
					so.messages++
					if !so.guarded(func() { so.message(ctx, so.messages, &m, handle, &messageRoom{}) }) {
						return
					}
					continue
				}
				room, done, ok := so.turn(m)
				if !ok {
					return
				}
				so.messages++
				n := so.messages
				running.Go(func() {
					defer done()
					so.guarded(func() { so.message(ctx, n, &m, handle, room) })
				})
			}
		}
	})
	return &wg
}

// guarded runs f and reports whether it ended. message recovers the panics of
// the handler itself; one of an observer or an audit destination, which in any
// other request would cut the connection, must not end the process here.
func (so *socket) guarded(f func()) (ok bool) {
	defer func() {
		if v := recover(); v != nil {
			so.st.s.settings.logger.Error("dovela: panic", "panic", v, "request_id", RequestID(so.st.ctx), "stack", string(debug.Stack()))
			so.st.cancel(errStreamFailed)
		}
	}()
	f()
	return true
}

// read hands over the messages as they are handled, so one that sends more
// than that has to wait.
func (so *socket) read() {
	next := so.reader()
	for {
		// The connection ends it: canceling a read would cut the connection
		// before the client knows why.
		m, err := next(context.Background())
		if err != nil {
			if errors.Is(err, ErrMessageRefused) {
				so.st.cancel(refusedError{err})
			} else {
				so.st.cancel(errStreamClosed)
			}
			return
		}
		so.heard.Add(1)
		so.busy.Store(true)
		select {
		case so.in <- m:
		case <-so.stop:
			return
		}
		if so.turns.most > 1 && !so.turns.taken(so.stop) {
			return
		}
		so.busy.Store(false)
	}
}

// reader returns what reads the messages: text ones, and binary ones too when
// the socket takes them and its connection can.
func (so *socket) reader() func(context.Context) (inbound, error) {
	if so.binary != nil {
		if c, ok := so.c.(WebSocketBinaryConn); ok {
			return func(ctx context.Context) (inbound, error) {
				b, binary, err := c.ReadMessage(ctx)
				return inbound{b, binary}, err
			}
		}
		if s := so.st.s; sim.SocketOf(so.st.ctx) == nil {
			s.binaryWarned.Do(func() {
				s.settings.logger.Warn("dovela: a live.Socket has ReceiveBinary, but its WebSocket module cannot receive binary messages: a client that sends one is disconnected; update contrib/wsdovela to v1.3.0 or later")
			})
		}
	}
	return func(ctx context.Context) (inbound, error) {
		b, err := so.c.Read(ctx)
		return inbound{data: b}, err
	}
}

// take waits until the rate of messages allows another one. It returns false
// if the conversation ended meanwhile.
func (so *socket) take() bool {
	o := so.st.s.settings.socketOptions
	if o.MessageRate <= 0 {
		return true
	}
	now := time.Now()
	so.tokens = min(float64(o.MessageBurst), so.tokens+now.Sub(so.filled).Seconds()*o.MessageRate)
	so.filled = now
	so.tokens--
	if so.tokens >= 0 {
		return true
	}
	t := time.NewTimer(time.Duration(-so.tokens / o.MessageRate * float64(time.Second)))
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-so.stop:
	case <-so.st.ctx.Done():
	}
	return false
}

// maxMessageID is the longest "id" of a message that is sent back.
const maxMessageID = 64

// message handles the message number n as a request of its own, and answers
// it. It leaves in empty: a message whose answer waits for the client is no
// longer in memory, nor in room.
func (so *socket) message(ctx context.Context, n int64, in *inbound, handle func(*http.Request, []byte) error, room *messageRoom) {
	st, s := so.st, so.st.s
	conn := info(st.ctx)
	start := time.Now()
	ri := &requestInfo{id: conn.id + "-" + strconv.FormatInt(n, 10), ip: conn.ip, ua: conn.ua, route: conn.route, pattern: conn.pattern, scheme: conn.scheme, subject: conn.subject, clientCert: conn.clientCert}
	ri.opts = conn.opts
	inv := &invocation{target: conn.route, transport: "websocket", internal: true, message: true}
	ctx = context.WithValue(context.WithValue(ctx, infoKey, ri), invocationKey{}, inv)
	r := (&http.Request{
		Method: st.req.Method, URL: st.req.URL, Proto: st.req.Proto, ProtoMajor: st.req.ProtoMajor, ProtoMinor: st.req.ProtoMinor,
		Header: http.Header{}, Body: http.NoBody, TLS: st.req.TLS, Host: st.req.Host, RemoteAddr: st.req.RemoteAddr, Pattern: st.req.Pattern,
	}).WithContext(ctx)
	simulated := sim.IsSimulation(ctx)
	observed := !simulated && len(s.settings.observers) > 0
	if observed {
		r = s.startObserving(r, s.hooks)
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.settings.timeouts.Handler)
	defer cancel()
	r = r.WithContext(ctx)

	ref := ""
	err := func() (err error) {
		defer func() {
			if v := recover(); v != nil {
				tracehook.EndOpen(ctx, errPanic)
				s.settings.logger.ErrorContext(ctx, "dovela: panic", "panic", v, "request_id", ri.id, "route", ri.route, "stack", string(debug.Stack()))
				err = errInternal
			}
		}()
		var m struct {
			ID   string          `json:"id"`
			Data json.RawMessage `json:"data"`
		}
		if in.binary {
			m.Data, handle = in.data, so.binary
		} else if err := rt.DecodeMessage(r, in.data, &m); err != nil {
			// The client still wants to know which one it was.
			var only struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(in.data, &only) == nil && len(only.ID) <= maxMessageID {
				ref = only.ID
			}
			return err
		}
		if len(m.ID) > maxMessageID {
			return rt.ErrInvalidJSON.WithField("id", lang.Message(lang.From(ctx), lang.MaxLen, maxMessageID))
		}
		ref = m.ID
		if len(m.Data) == 0 && !in.binary {
			return rt.ErrBodyRequired
		}
		if s.inFlight != nil && !simulated {
			release := admit(ctx, s.inFlight, s.settings.queueTimeout)
			if release == nil {
				return ErrOverloaded
			}
			defer release()
		}
		return handle(r, m.Data)
	}()

	sw := &statusWriter{status: http.StatusOK, wrote: true}
	// The answer goes out once the message is logged and audited, as the
	// response of a request does: a client that holds the answer finds the
	// audit event written, and none is acknowledged without its event.
	var answer func(*bytes.Buffer) error
	switch {
	case err == nil:
		if ref != "" {
			answer = func(b *bytes.Buffer) error { return writeFrame(b, &ref, "", "dovela.ok", nil) }
		}
	case errors.Is(err, context.Canceled) && errors.Is(ctx.Err(), context.Canceled):
		ri.closed, ri.code, sw.wrote = true, codeClientClosed, false
	default:
		p, _ := s.describe(r, err)
		s.report(r, p, err)
		sw.status = p.Status
		answer = func(b *bytes.Buffer) error { return writeFrame(b, &ref, "", "dovela.problem", p) }
	}
	if observed {
		s.endObserving(r, ri, sw, start)
	}
	if !simulated {
		s.logAccess(r, ri, sw, time.Since(start))
		if s.auditing() {
			s.auditRequest(r, ri, sw.final(ri), start)
		}
	}
	*in = inbound{}
	if answer == nil {
		return
	}
	if room.srv == nil {
		_ = st.put(answer)
		return
	}
	// Written here, so that its size is known before it waits.
	var b bytes.Buffer
	if answer(&b) != nil {
		return
	}
	room.answered(int64(b.Len()))
	_ = st.put(func(to *bytes.Buffer) error {
		_, err := to.Write(b.Bytes())
		return err
	})
}

// ping finds out whether the client is still there. It is one at a time, and
// says nothing while a message waits its turn, as nobody reads the answer, or
// when others arrived meanwhile: the answer comes behind those on their way.
func (so *socket) ping() {
	if !so.pinging.CompareAndSwap(false, true) {
		return
	}
	so.pings.Go(func() {
		defer so.pinging.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), so.st.s.settings.streams.writeTimeout)
		defer cancel()
		heard := so.heard.Load()
		if err := so.c.Ping(ctx); err != nil && ctx.Err() != nil && !so.busy.Load() && so.heard.Load() == heard {
			so.st.cancel(errStreamSlow)
		}
	})
}

// answerFrame is how the answer to a message starts, and no other frame.
var answerFrame = []byte(`{"re":`)

// write sends the frames of b, one in each line. Once the access of the caller
// has ended it leaves out the events, unless b is the last of the stream: the
// messages in progress still get their answers.
func (so *socket) write(b []byte, timeout time.Duration, last bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	defer so.st.endWrite()
	for line := range bytes.Lines(b) {
		over := so.st.startWrite(func() { time.AfterFunc(accessGrace, cancel) })
		if over && !last && !bytes.HasPrefix(line, answerFrame) {
			continue
		}
		if err := so.c.Write(ctx, line[:len(line)-1]); err != nil {
			if ctx.Err() != nil {
				return errStreamSlow
			}
			return err
		}
	}
	return nil
}

// close says goodbye with a code that tells the client whether to come back.
func (so *socket) close() {
	code, reason := 1000, so.st.reason
	switch reason {
	case "shutdown", "max_duration", "ended":
		code = 1001 // going away: connect again
	case "credentials":
		code = 3000 // unauthorized
	case "error":
		code = 1011
	case "refused":
		code = 1008
	case "slow":
		code = 0
	}
	if so.st.cut && so.st.accessOver() {
		code = 0 // it does not read: no goodbye
	}
	_ = so.c.Close(code, reason)
	<-so.reading
	so.pings.Wait()
}

// writeFrame writes a message for the client, ending in a line break. re is
// the ID of the message that it answers; nil for events.
func writeFrame(b *bytes.Buffer, re *string, id, name string, data any) error {
	text := func(key, v string) {
		b.WriteString(key)
		q, _ := json.Marshal(v) // a string always can
		b.Write(q)
	}
	sep := `{`
	if re != nil {
		text(sep+`"re":`, *re)
		sep = `,`
	}
	if id != "" {
		text(sep+`"id":`, id)
		sep = `,`
	}
	if name != "" {
		text(sep+`"event":`, name)
		sep = `,`
	}
	if data == nil {
		if sep == `{` {
			b.WriteByte('{')
		}
		b.WriteString("}\n")
		return nil
	}
	b.WriteString(sep + `"data":`)
	if err := json.NewEncoder(b).Encode(data); err != nil {
		return fmt.Errorf("dovela: encoding an event: %w", err)
	}
	b.Truncate(b.Len() - 1) // its line break
	b.WriteString("}\n")
	return nil
}

// checkSockets refuses to start when a route needs WithWebSockets.
func (s *Server) checkSockets(r Route) error {
	if ep, ok := s.manifest.Endpoint(r.ID); ok && ep.Message != nil && s.settings.sockets == nil {
		return fmt.Errorf("dovela: route %s is a WebSocket: call wsdovela.Setup (contrib/wsdovela) in the start function, or pass dovela.WithWebSockets", r.ID)
	}
	return nil
}
