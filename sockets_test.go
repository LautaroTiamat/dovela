package dovela

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/live"
	"github.com/LautaroTiamat/dovela/rt"
)

const socketManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "items.desk", "method": "GET", "path": "/items/desk", "summary": "Talks about items.", "security": "none", "status": 101, "stream": true, "message": {"name": "Item"}, "simulable": true},
    {"id": "items.secret", "method": "GET", "path": "/items/secret", "summary": "Talks about items.", "security": "apikey bearer", "status": 101, "stream": true, "message": {"name": "Item"}}
  ],
  "simulation": {"safe": true},
  "schemas": [{"name": "Item", "type": "object", "properties": [{"name": "n", "type": "integer"}]}]
}`

// wire is the connection of a client that speaks no protocol.
type wire struct {
	protocol string
	in       chan string // closed when the client leaves
	out      chan string
	block    atomic.Bool // the client does not read
	mute     atomic.Bool // nor answers pings
	closed   chan struct{}
	once     sync.Once
	code     int
	reason   string
}

func (c *wire) Read(context.Context) ([]byte, error) {
	select {
	case m, ok := <-c.in:
		if !ok {
			return nil, errors.New("the client left")
		}
		if m == "binary" {
			return nil, fmt.Errorf("%w: it is binary", ErrMessageRefused)
		}
		return []byte(m), nil
	case <-c.closed:
		return nil, errors.New("closed")
	}
}

func (c *wire) Write(ctx context.Context, m []byte) error {
	if c.block.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	c.out <- string(m)
	return nil
}

func (c *wire) Ping(ctx context.Context) error {
	if c.mute.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (c *wire) Close(code int, reason string) error {
	c.once.Do(func() {
		c.code, c.reason = code, reason
		close(c.closed)
	})
	return nil
}

func (c *wire) next(t *testing.T) string {
	t.Helper()
	select {
	case m := <-c.out:
		return m
	case <-time.After(10 * time.Second):
		t.Fatal("the server sent nothing")
		return ""
	}
}

// ended waits for the end and returns the code with which the server closed.
func (c *wire) ended(t *testing.T) (int, string) {
	t.Helper()
	select {
	case <-c.closed:
		return c.code, c.reason
	case <-time.After(10 * time.Second):
		t.Fatal("the conversation did not end")
		return 0, ""
	}
}

type wires struct {
	opened chan *wire
	fail   error
	before func() // called when the handshake starts
}

func (u *wires) Upgrade(w http.ResponseWriter, _ *http.Request, protocol string) (WebSocketConn, error) {
	if u.before != nil {
		u.before()
	}
	if u.fail != nil {
		return nil, u.fail
	}
	w.WriteHeader(http.StatusSwitchingProtocols)
	c := &wire{protocol: protocol, in: make(chan string), out: make(chan string, 1000), closed: make(chan struct{})}
	u.opened <- c
	return c, nil
}

type desk func(ctx context.Context) (live.Socket[item, item], error)

// deskRoutes are the routes of socketManifest, whose messages have an n that
// is not negative.
func deskRoutes(f desk) []Route {
	handle := func(w http.ResponseWriter, r *http.Request) error {
		s, err := f(r.Context())
		if err != nil {
			return err
		}
		return ServeSocket(w, r, "Desk message", s, func(r *http.Request, message []byte, in *item) error {
			if err := rt.DecodeMessage(r, message, in); err != nil {
				return err
			}
			v := rt.NewViolations(r)
			rt.Min(v, "n", in.N, 0)
			return v.Err()
		})
	}
	return []Route{
		{ID: "items.desk", Method: "GET", Path: "/items/desk", Security: "none", Handle: handle},
		{ID: "items.secret", Method: "GET", Path: "/items/secret", Security: "apikey bearer", Handle: handle},
	}
}

const socketKey1 = "k7Qm2xVb9TzLr4WcNp8HsYd3Jf6Gu5Ae"

func socketServer(t *testing.T, f desk, opts ...Option) (*Server, *wires, *records) {
	t.Helper()
	rec, u := &records{}, &wires{opened: make(chan *wire, 100)}
	srv, err := New(App{Manifest: []byte(socketManifest), Routes: deskRoutes(f)}, append([]Option{
		WithLogger(slog.New(slog.NewTextHandler(rec, nil))), withRateLimit(0, 0), withAPIKeys(socketKey1),
		WithWebSockets(u, WebSocketOptions{}),
		WithBearer(func(_ context.Context, token string) (Principal, error) {
			if token != "good" {
				return Principal{}, errors.New("unknown")
			}
			return Principal{Subject: "ana"}, nil
		}),
		WithObserver(Observer{
			StreamEnd: func(_ context.Context, e StreamEvent) {
				rec.mu.Lock()
				rec.ended = append(rec.ended, e)
				rec.mu.Unlock()
			},
			RequestEnd: func(_ context.Context, e RequestEvent) {
				rec.add(fmt.Sprintf("%s %s %d %s stream=%t", e.Transport, e.Endpoint, e.Status, e.Code, e.Stream))
			},
		}),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, u, rec
}

func upgradeRequest(path string, header ...string) *http.Request {
	r := httptest.NewRequest("GET", path, http.NoBody)
	for k, v := range map[string]string{"Connection": "keep-alive, Upgrade", "Upgrade": "WebSocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="} {
		r.Header.Set(k, v)
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	return r
}

// dial opens a conversation, and hangs up when the test ends.
func dial(t *testing.T, srv *Server, u *wires, path string, header ...string) *wire {
	t.Helper()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		defer func() { _ = recover(); done <- w }() // a panic of the test goes up to the server
		srv.Handler().ServeHTTP(w, upgradeRequest(path, header...))
	}()
	var c *wire
	select {
	case c = <-u.opened:
	case w := <-done:
		// A conversation that ends at once is open and over by now, and
		// select takes either: the end does not mean it never opened.
		select {
		case c = <-u.opened:
			done <- w
		default:
			t.Fatal(w.Code, w.Body)
		}
	}
	t.Cleanup(func() {
		_ = c.Close(-1, "test")
		<-done
	})
	return c
}

type answer struct {
	Re    *string `json:"re"`
	ID    string  `json:"id"`
	Event string  `json:"event"`
	Data  struct {
		N      int    `json:"n"`
		Code   string `json:"code"`
		Status int    `json:"status"`
	} `json:"data"`
}

func answerOf(t *testing.T, s string) (m answer) {
	t.Helper()
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	return m
}

func receiving(receive func(context.Context, item) error) desk {
	return func(context.Context) (live.Socket[item, item], error) {
		return live.Socket[item, item]{Receive: receive}, nil
	}
}

// Who may open a WebSocket, and how.
func TestSocketHandshake(t *testing.T) {
	srv, u, _ := socketServer(t, receiving(func(context.Context, item) error { return nil }), withCORS("https://shop.example"))
	b64 := base64.RawURLEncoding.EncodeToString
	for name, c := range map[string]struct {
		path     string
		header   []string
		status   int
		code     string
		protocol string
	}{
		"no browser":        {"/items/desk", nil, 101, "", ""},
		"same host":         {"/items/desk", []string{"Origin", "http://EXAMPLE.com"}, 101, "", ""},
		"allowed origin":    {"/items/desk", []string{"Origin", "https://shop.example"}, 101, "", ""},
		"other origin":      {"/items/desk", []string{"Origin", "https://evil.example"}, 403, "cors_origin_not_allowed", ""},
		"null origin":       {"/items/desk", []string{"Origin", "null"}, 403, "cors_origin_not_allowed", ""},
		"other port":        {"/items/desk", []string{"Origin", "http://example.com:8080"}, 403, "cors_origin_not_allowed", ""},
		"suffix":            {"/items/desk", []string{"Origin", "https://shop.example.evil.example"}, 403, "cors_origin_not_allowed", ""},
		"plain":             {"/items/desk", []string{"Upgrade", "", "Connection", ""}, 426, "upgrade_required", ""},
		"h2c":               {"/items/desk", []string{"Upgrade", "h2c"}, 426, "upgrade_required", ""},
		"version":           {"/items/desk", []string{"Sec-WebSocket-Version", "8"}, 426, "upgrade_required", ""},
		"key":               {"/items/desk", []string{"Sec-WebSocket-Key", "short"}, 426, "upgrade_required", ""},
		"protocol":          {"/items/desk", []string{"Sec-WebSocket-Protocol", "other, dovela.v1"}, 101, "", "dovela.v1"},
		"unknown protocol":  {"/items/desk", []string{"Sec-WebSocket-Protocol", "other"}, 101, "", ""},
		"no credentials":    {"/items/secret", nil, 401, "invalid", ""},
		"key header":        {"/items/secret", []string{"X-API-Key", socketKey1}, 101, "", ""},
		"key protocol":      {"/items/secret", []string{"Sec-WebSocket-Protocol", "dovela.v1, dovela.apikey." + b64([]byte(socketKey1))}, 101, "", "dovela.v1"},
		"token protocol":    {"/items/secret", []string{"Sec-WebSocket-Protocol", "dovela.bearer." + b64([]byte("good")) + ",dovela.v1"}, 101, "", "dovela.v1"},
		"bad token":         {"/items/secret", []string{"Sec-WebSocket-Protocol", "dovela.v1, dovela.bearer." + b64([]byte("bad"))}, 401, "invalid_token", ""},
		"bad base64":        {"/items/secret", []string{"Sec-WebSocket-Protocol", "dovela.v1, dovela.bearer.***"}, 401, "invalid_token", ""},
		"line break":        {"/items/secret", []string{"Sec-WebSocket-Protocol", "dovela.v1, dovela.bearer." + b64([]byte("good\r\nX-Y: 1"))}, 401, "invalid_token", ""},
		"header over proto": {"/items/secret", []string{"Authorization", "Bearer bad", "Sec-WebSocket-Protocol", "dovela.v1, dovela.bearer." + b64([]byte("good"))}, 401, "invalid_token", ""},
	} {
		t.Run(name, func(t *testing.T) {
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				srv.Handler().ServeHTTP(w, upgradeRequest(c.path, c.header...))
				done <- w
			}()
			var w *httptest.ResponseRecorder
			select {
			case conn := <-u.opened:
				if conn.protocol != c.protocol {
					t.Errorf("protocol %q", conn.protocol)
				}
				close(conn.in)
				w = <-done
			case w = <-done:
			}
			if w.Code != c.status || !strings.Contains(w.Body.String(), c.code) {
				t.Errorf("%d %s", w.Code, w.Body)
			}
			if c.status == 426 && (w.Header().Get("Upgrade") != "websocket" || w.Header().Get("Sec-WebSocket-Version") != "13") {
				t.Error(w.Header())
			}
		})
	}
	r := upgradeRequest("/items/desk")
	r.Header.Add("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	w := httptest.NewRecorder()
	if srv.Handler().ServeHTTP(w, r); w.Code != 426 {
		t.Error("two keys", w.Code)
	}
}

// The credentials that came as a protocol are not left for the handler.
func TestSocketCredentialsHidden(t *testing.T) {
	seen := make(chan http.Header, 1)
	srv, err := New(App{Manifest: []byte(socketManifest), Routes: []Route{{ID: "items.desk", Method: "GET", Path: "/items/desk", Security: "none", Handle: func(_ http.ResponseWriter, r *http.Request) error {
		seen <- r.Header
		return fault.NotFound("gone", "Gone.")
	}}}}, WithLogger(slog.New(slog.DiscardHandler)), WithWebSockets(&wires{}, WebSocketOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	r := upgradeRequest("/items/desk", "Sec-WebSocket-Protocol", "dovela.v1, dovela.bearer.c2VjcmV0")
	srv.Handler().ServeHTTP(httptest.NewRecorder(), r)
	h := <-seen
	if got := h.Get("Sec-WebSocket-Protocol"); got != "dovela.v1" || h.Get("Authorization") != "" {
		t.Errorf("%q %v", got, h)
	}
	if r.Header.Get("Sec-WebSocket-Protocol") != "dovela.v1, dovela.bearer.c2VjcmV0" {
		t.Error("the request of the caller changed")
	}
}

// A conversation: events, answers, and each message as a request of its own.
func TestServeSocket(t *testing.T) {
	var ids []string
	var audited []AuditEvent
	got := make(chan int, 100)
	srv, u, rec := socketServer(t, func(ctx context.Context) (live.Socket[item, item], error) {
		return live.Socket[item, item]{
			Events: func(yield func(live.Event[item], error) bool) {
				_ = yield(live.Event[item]{ID: "a-1", Kind: live.Position}, nil) &&
					yield(live.Event[item]{ID: "a-2", Name: "sold", Data: item{N: 1, Text: "two\nlines <b>"}}, nil) &&
					yield(live.Event[item]{ID: "a-3", Kind: live.Reset}, nil)
				<-ctx.Done()
			},
			Receive: func(ctx context.Context, in item) error {
				p, _ := PrincipalFrom(ctx)
				ids = append(ids, RequestID(ctx)+" "+p.Subject)
				if _, ok := ctx.Deadline(); !ok {
					t.Error("no deadline")
				}
				switch in.Text {
				case "missing":
					return fault.NotFound("item_not_found", "The item does not exist.")
				case "secret":
					return errors.New("password is hunter2")
				case "panic":
					panic("kaboom")
				case "slow":
					<-ctx.Done()
					return ctx.Err()
				}
				got <- in.N
				return nil
			},
		}, nil
	}, withTimeouts(requestTimeouts{Handler: 100 * time.Millisecond}), WithAuditSink(func(_ context.Context, e AuditEvent) { audited = append(audited, e) }))
	c := dial(t, srv, u, "/items/secret", "Authorization", "Bearer good", "X-Request-ID", "conn")
	for _, want := range []string{`{"id":"a-1"}`, `{"id":"a-2","event":"sold","data":{"n":1,"text":"two\nlines \u003cb\u003e"}}`, `{"id":"a-3","event":"dovela.reset"}`} {
		if m := c.next(t); m != want {
			t.Errorf("got %s want %s", m, want)
		}
	}
	long := strings.Repeat("x", 65)
	for _, m := range []struct{ send, re, event, code string }{
		{`{"id":"1","data":{"n":7}}`, "1", "dovela.ok", ""},
		{`{"data":{"n":8}}`, "", "", ""},
		{`{"id":"2","data":{"n":1,"text":"missing"}}`, "2", "dovela.problem", "item_not_found"},
		{`{"data":{"n":1,"text":"missing"}}`, "", "dovela.problem", "item_not_found"},
		{`{"id":"3","data":{"n":1,"text":"secret"}}`, "3", "dovela.problem", "internal_error"},
		{`{"id":"4","data":{"n":1,"text":"panic"}}`, "4", "dovela.problem", "internal_error"},
		{`{"id":"5","data":{"n":1,"text":"slow"}}`, "5", "dovela.problem", "timeout"},
		{`{"id":"6","data":{"n":-1}}`, "6", "dovela.problem", "invalid_input"},
		{`{"id":"7","data":{"m":1}}`, "7", "dovela.problem", "invalid_json"},
		{`{"id":"8"}`, "8", "dovela.problem", "body_required"},
		{`{"id":"` + long + `","data":{"n":1}}`, "", "dovela.problem", "invalid_json"},
		{`{"id":"9","data":{"n":1},"x":1}`, "9", "dovela.problem", "invalid_json"},
		{`hello`, "", "dovela.problem", "invalid_json"},
		{`{"id":"10","data":{"n":1,"n":2}}`, "10", "dovela.problem", "invalid_json"},
		{`{"id":"11","data":{"n":9}}`, "11", "dovela.ok", ""},
	} {
		c.in <- m.send
		if m.event == "" {
			continue
		}
		s := c.next(t)
		a := answerOf(t, s)
		if a.Re == nil || *a.Re != m.re || a.Event != m.event || a.Data.Code != m.code || strings.Contains(s, "hunter2") {
			t.Errorf("%s: %s", m.send, s)
		}
	}
	for _, n := range []int{7, 8, 9} {
		if g := <-got; g != n {
			t.Errorf("handled %d, not %d", g, n)
		}
	}
	close(c.in)
	if e := rec.reason(t); e.Reason != "client" || e.Events != 1 || e.Messages != 15 || !e.Socket {
		t.Errorf("%+v", e)
	}
	c.ended(t)
	for !strings.Contains(rec.logged(), "status=101") {
		time.Sleep(time.Millisecond)
	}
	if len(ids) < 3 || ids[0] != "conn-1 ana" || ids[1] != "conn-2 ana" || ids[2] != "conn-3 ana" {
		t.Error(ids)
	}
	log := rec.logged()
	for _, want := range []string{"request_id=conn-1 ", "transport=websocket", "hunter2", "kaboom", "events=1 stream_end=client messages=15", "subject=ana"} {
		if !strings.Contains(log, want) {
			t.Errorf("%q is not in the log:\n%s", want, log)
		}
	}
	rec.mu.Lock()
	events := slices.Clone(rec.events)
	rec.mu.Unlock()
	if len(events) != 16 || events[0] != "websocket items.secret 200  stream=false" || events[2] != "websocket items.secret 404 item_not_found stream=false" || events[15] != " items.secret 101  stream=true" {
		t.Errorf("%q", events)
	}
	if len(audited) != 15 || audited[2].Status != 404 || audited[2].Transport != "websocket" || audited[2].Actor != "ana" || audited[2].RequestID != "conn-3" {
		t.Errorf("%d %+v", len(audited), audited)
	}
}

// Every ending tells the client whether to come back, with its code.
func TestSocketEndings(t *testing.T) {
	ok := func(context.Context, item) error { return nil }
	events := func(events live.Events[item]) desk {
		return func(context.Context) (live.Socket[item, item], error) {
			return live.Socket[item, item]{Events: events, Receive: ok}, nil
		}
	}
	fast := tune(func(s *streamSettings) {
		s.heartbeat, s.writeTimeout, s.recheck = 20*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond
	})
	var expired atomic.Bool
	for name, c := range map[string]struct {
		f       desk
		opt     Option
		do      func(*wire)
		code    int
		reason  string
		problem string
	}{
		"done": {events(func(yield func(live.Event[item], error) bool) { yield(live.Event[item]{Data: item{N: 1}}, nil) }), fast, nil, 1000, "done", ""},
		"error": {events(func(yield func(live.Event[item], error) bool) {
			yield(live.Event[item]{}, fault.NotFound("item_not_found", "Gone."))
		}), fast, nil, 1011, "error", "item_not_found"},
		"panic":    {events(func(func(live.Event[item], error) bool) { panic("kaboom") }), fast, nil, 1011, "error", "internal_error"},
		"name":     {events(func(yield func(live.Event[item], error) bool) { yield(live.Event[item]{Name: "dovela.ok"}, nil) }), fast, nil, 1011, "error", "internal_error"},
		"duration": {receiving(ok), tune(func(s *streamSettings) { s.maxDuration = 50 * time.Millisecond }), nil, 1001, "max_duration", ""},
		"refused":  {receiving(ok), fast, func(c *wire) { c.in <- "binary" }, 1008, "refused", ""},
		"mute":     {receiving(ok), fast, func(c *wire) { c.mute.Store(true) }, 0, "slow", ""},
		"blocked": {receiving(ok), fast, func(c *wire) {
			c.block.Store(true)
			c.in <- `{"id":"1","data":{"n":1}}`
		}, 0, "slow", ""},
		"credentials": {receiving(ok), fast, func(*wire) { expired.Store(true) }, 3000, "credentials", "invalid_token"},
	} {
		t.Run(name, func(t *testing.T) {
			expired.Store(false)
			srv, u, rec := socketServer(t, c.f, c.opt, WithBearer(func(context.Context, string) (Principal, error) {
				if expired.Load() {
					return Principal{}, errors.New("expired")
				}
				return Principal{Subject: "ana"}, nil
			}))
			conn := dial(t, srv, u, "/items/secret", "Authorization", "Bearer x")
			if c.do != nil {
				c.do(conn)
			}
			if code, reason := conn.ended(t); code != c.code || reason != c.reason {
				t.Errorf("%d %q", code, reason)
			}
			if e := rec.reason(t); e.Reason != c.reason {
				t.Errorf("%+v", e)
			}
			if c.problem != "" {
				if a := answerOf(t, conn.next(t)); a.Re != nil || a.Event != "dovela.problem" || a.Data.Code != c.problem {
					t.Errorf("%+v", a)
				}
			}
		})
	}
}

// What the handler refuses, or cannot be, is answered before the upgrade.
func TestSocketNotOpened(t *testing.T) {
	ok := func(context.Context, item) error { return nil }
	for name, c := range map[string]struct {
		f      desk
		fail   error
		status int
		code   string
	}{
		"handler": {func(context.Context) (live.Socket[item, item], error) {
			return live.Socket[item, item]{}, fault.NotFound("item_not_found", "Gone.")
		}, nil, 404, "item_not_found"},
		"no receive": {receiving(nil), nil, 500, "internal_error"},
		"upgrade":    {receiving(ok), errors.New("hunter2"), 500, "internal_error"},
		"timeout": {func(ctx context.Context) (live.Socket[item, item], error) {
			<-ctx.Done()
			return live.Socket[item, item]{Receive: ok}, nil
		}, nil, 503, "timeout"},
	} {
		srv, u, _ := socketServer(t, c.f, withTimeouts(requestTimeouts{Handler: 50 * time.Millisecond}))
		u.fail = c.fail
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, upgradeRequest("/items/desk"))
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.code) || strings.Contains(w.Body.String(), "hunter2") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if err := ServeSocket(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), "x", live.Socket[int, int]{}, nil); err == nil {
		t.Error("served outside of a stream")
	}
	if _, err := New(App{Manifest: []byte(socketManifest), Routes: deskRoutes(receiving(ok))}, withAPIKeys(socketKey1)); err == nil || !strings.Contains(err.Error(), "wsdovela.Setup") {
		t.Error(err)
	}
	for _, o := range []WebSocketOptions{{MessageRate: -1}, {MessageRate: 1}} {
		if _, err := New(App{Manifest: []byte(socketManifest)}, WithWebSockets(&wires{}, o)); err == nil {
			t.Errorf("accepted %+v", o)
		}
	}
}

// Messages over the rate wait for their turn, and the end does not wait for
// them.
func TestSocketRate(t *testing.T) {
	u := &wires{opened: make(chan *wire, 1)}
	srv, _, rec := socketServer(t, receiving(func(context.Context, item) error { return nil }),
		WithWebSockets(u, WebSocketOptions{MessageRate: 20, MessageBurst: 5}))
	c := dial(t, srv, u, "/items/desk")
	start := time.Now()
	for range 10 {
		c.in <- `{"id":"1","data":{"n":1}}`
		c.next(t)
	}
	if d := time.Since(start); d < 200*time.Millisecond || d > 2*time.Second {
		t.Errorf("10 messages in %v", d)
	}
	for range 2 {
		c.in <- `{"id":"1","data":{"n":1}}`
	}
	_ = c.Close(-1, "") // as if it left while a message waits
	if e := rec.reason(t); e.Reason != "client" {
		t.Errorf("%+v", e)
	}
}

func TestSocketOverload(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	srv, u, _ := socketServer(t, receiving(func(context.Context, item) error { entered <- struct{}{}; <-release; return nil }), withMaxInFlight(1, 0))
	a := dial(t, srv, u, "/items/desk")
	b := dial(t, srv, u, "/items/desk")
	a.in <- `{"id":"a","data":{"n":1}}`
	<-entered
	b.in <- `{"id":"b","data":{"n":1}}`
	if m := answerOf(t, b.next(t)); *m.Re != "b" || m.Data.Code != "overloaded" || m.Data.Status != 503 {
		t.Errorf("%+v", m)
	}
	release <- struct{}{}
	if m := answerOf(t, a.next(t)); m.Event != "dovela.ok" {
		t.Errorf("%+v", m)
	}
}

// The request that opens a conversation gives its place among the requests in
// progress back before the handshake: a client that sees the conversation
// open never finds that place still taken.
func TestSocketOpenFreesItsPlace(t *testing.T) {
	srv, u, _ := socketServer(t, receiving(func(context.Context, item) error { return nil }), withMaxInFlight(1, 0))
	held := -1
	u.before = func() { held = len(srv.inFlight) }
	dial(t, srv, u, "/items/desk")
	if held != 0 {
		t.Errorf("%d requests in progress when the handshake starts, want 0", held)
	}
	u.before = nil
	// So conversations opened one after another never get 503 overloaded.
	for range 50 {
		dial(t, srv, u, "/items/desk")
	}
}

// The answer to a message goes out after its audit event is written, as the
// response of a request does: no message is acknowledged without its event.
func TestSocketAuditBeforeAnswer(t *testing.T) {
	var c *wire
	early := make(chan bool, 2)
	srv, u, _ := socketServer(t, receiving(func(_ context.Context, in item) error {
		if in.N < 0 {
			return fault.NotFound("item_not_found", "Gone.")
		}
		return nil
	}), WithAuditSink(func(context.Context, AuditEvent) {
		select {
		case m := <-c.out:
			c.out <- m
			early <- true
		case <-time.After(200 * time.Millisecond):
			early <- false
		}
	}))
	c = dial(t, srv, u, "/items/secret", "Authorization", "Bearer good")
	for _, m := range []struct{ send, event string }{{`{"id":"1","data":{"n":1}}`, "dovela.ok"}, {`{"id":"2","data":{"n":-1}}`, "dovela.problem"}} {
		c.in <- m.send
		if a := answerOf(t, c.next(t)); a.Event != m.event {
			t.Fatalf("%+v", a)
		}
		if <-early {
			t.Errorf("%s: the client had its answer before the audit event was written", m.event)
		}
	}
}

// A client that leaves has its message canceled, which is not an error.
func TestSocketCanceled(t *testing.T) {
	entered := make(chan struct{})
	srv, u, rec := socketServer(t, receiving(func(ctx context.Context, _ item) error { close(entered); <-ctx.Done(); return ctx.Err() }))
	c := dial(t, srv, u, "/items/desk")
	c.in <- `{"id":"a","data":{"n":1}}`
	<-entered
	close(c.in)
	if e := rec.reason(t); e.Reason != "client" || e.Messages != 1 {
		t.Errorf("%+v", e)
	}
	if l := rec.logged(); !strings.Contains(l, "status=499") || strings.Contains(l, "level=ERROR") {
		t.Error(l)
	}
}

// The limits of the streams are those of the WebSockets, and no other
// transport carries them.
func TestSocketLimits(t *testing.T) {
	srv, u, _ := socketServer(t, receiving(func(context.Context, item) error { return nil }), tune(func(s *streamSettings) { s.perClient = 1 }))
	dial(t, srv, u, "/items/desk")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, upgradeRequest("/items/desk"))
	if w.Code != 429 || !strings.Contains(w.Body.String(), "too_many_streams") {
		t.Error(w.Code, w.Body)
	}
	if _, err := srv.Invoke(t.Context(), Call{Operation: "items.desk"}); !errors.Is(err, ErrStreamOperation) {
		t.Error(err)
	}
	if op, _ := srv.Operation("items.desk"); !op.Stream || op.Message == nil {
		t.Errorf("%+v", op)
	}
}

// The console of the docs sends one message and shows the whole conversation,
// for real and simulated.
func TestDocsSocket(t *testing.T) {
	srv, _, _ := socketServer(t, func(context.Context) (live.Socket[item, item], error) {
		handled := make(chan int, 1)
		return live.Socket[item, item]{
			Events: func(yield func(live.Event[item], error) bool) {
				yield(live.Event[item]{Name: "sold", Data: item{N: <-handled}}, nil)
			},
			Receive: func(_ context.Context, in item) error { handled <- in.N; return nil },
		}, nil
	}, withDocs(docsConfig{AccessKey: docsKey}), WithSimulator(&rollbackSim{}))
	c := &client{h: srv.Handler()}
	c.login(t)
	tok := c.csrf(t)
	for _, path := range []string{"send/items.desk", "simulate/items.desk"} {
		r := httptest.NewRequest("POST", "/_dovela/api/"+path, strings.NewReader(`{"body":{"n":7}}`))
		for k, v := range map[string]string{"Content-Type": "application/json", "X-Dovela-CSRF": tok, "Sec-Fetch-Site": "same-origin"} {
			r.Header.Set(k, v)
		}
		for _, ck := range c.cookies {
			r.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		c.h.ServeHTTP(w, r)
		var res struct {
			Status int    `json:"status"`
			Text   string `json:"body_text"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.Status != 101 ||
			!strings.Contains(res.Text, `{"event":"sold","data":{"n":7}}`+"\n") || !strings.Contains(res.Text, `{"re":"1","event":"dovela.ok"}`+"\n") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	page := c.do("GET", "/_dovela/endpoints/items.desk", nil, nil).Body.String()
	for _, want := range []string{"WebSocket", `id="body"`, "sends one message", "Each message is handled"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %q", want)
		}
	}
	if strings.Contains(page, `data-action="curl"`) {
		t.Error("offers cURL for a WebSocket")
	}
}

// TestSocketRefusedMessageID: the answer says which message it was, also when
// the problem is in its format.
func TestSocketRefusedMessageID(t *testing.T) {
	srv, u, _ := socketServer(t, receiving(func(context.Context, item) error { return nil }))
	c := dial(t, srv, u, "/items/desk")
	for m, re := range map[string]string{
		`{"id":"1","data":{"n":1,"text":"hi \ud83d"}}`:             "1",
		`{"id":"2","data":{"n":1},"v":1}`:                          "2",
		`{"id":"` + strings.Repeat("x", 65) + `","data":{},"v":1}`: "",
		`{"id":"3","data":{`:                                       "",
	} {
		c.in <- m
		if a := c.next(t); !strings.Contains(a, "dovela.problem") || !strings.Contains(a, `"re":"`+re+`"`) {
			t.Errorf("%s: %s", m, a)
		}
	}
}

// TestSocketObserverPanics: a bug in an observer ends the conversation, not
// the process.
func TestSocketObserverPanics(t *testing.T) {
	srv, u, _ := socketServer(t, receiving(func(context.Context, item) error { return nil }), WithObserver(Observer{
		RequestEnd: func(_ context.Context, e RequestEvent) {
			if e.Transport == "websocket" {
				panic("exporter bug")
			}
		}}))
	c := dial(t, srv, u, "/items/desk")
	c.in <- `{"id":"1","data":{"n":1}}`
	if code, reason := c.ended(t); code != 1011 || reason != "error" {
		t.Errorf("%d %s", code, reason)
	}
}

// TestSocketBusyClient: a client whose messages hold back the answer to a ping
// is there all the same.
func TestSocketBusyClient(t *testing.T) {
	srv, u, _ := socketServer(t, receiving(func(context.Context, item) error { return nil }), tune(func(s *streamSettings) {
		s.heartbeat, s.writeTimeout = 20*time.Millisecond, 100*time.Millisecond
	}))
	c := dial(t, srv, u, "/items/desk")
	c.mute.Store(true)
	for range 50 {
		select {
		case c.in <- `{"data":{"n":1}}`:
		case <-c.closed:
			t.Fatal("cut: ", c.reason)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, reason := c.ended(t); reason != "slow" { // once it says nothing
		t.Error(reason)
	}
}

// TestSocketOldProtocol: HTTP/1.0 has no upgrades.
func TestSocketOldProtocol(t *testing.T) {
	srv, _, _ := socketServer(t, receiving(func(context.Context, item) error { return nil }))
	r := upgradeRequest("/items/desk")
	r.Proto, r.ProtoMinor = "HTTP/1.0", 0
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusUpgradeRequired {
		t.Error(w.Code)
	}
}
