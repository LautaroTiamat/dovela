package dovela

import (
	"context"
	"errors"
	"fmt"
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
)

// binaryWires opens connections that can receive binary messages: the ones
// that start with "bin:".
type binaryWires struct{ *wires }

type binaryWire struct{ *wire }

func (u binaryWires) Upgrade(w http.ResponseWriter, r *http.Request, protocol string) (WebSocketConn, error) {
	c, err := u.wires.Upgrade(w, r, protocol)
	if err != nil {
		return nil, err
	}
	return binaryWire{c.(*wire)}, nil
}

func (c binaryWire) ReadMessage(ctx context.Context) ([]byte, bool, error) {
	b, err := c.Read(ctx)
	if m, ok := strings.CutPrefix(string(b), "bin:"); ok {
		return []byte(m), true, nil
	}
	return b, false, err
}

// Binary messages are messages like the others: numbered, logged, audited,
// limited, and answered when they fail.
func TestSocketBinary(t *testing.T) {
	got := make(chan string, 10)
	u := &wires{opened: make(chan *wire, 1)}
	var audited []AuditEvent
	srv, _, rec := socketServer(t, func(context.Context) (live.Socket[item, item], error) {
		return live.Socket[item, item]{
			Receive: func(_ context.Context, in item) error { got <- fmt.Sprint("text ", in.N); return nil },
			ReceiveBinary: func(ctx context.Context, m []byte) error {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("no deadline")
				}
				p, _ := PrincipalFrom(ctx)
				switch string(m) {
				case "missing":
					return fault.NotFound("item_not_found", "Gone.")
				case "secret":
					return errors.New("password is hunter2")
				case "panic":
					panic("kaboom")
				case "slow":
					<-ctx.Done()
					return ctx.Err()
				}
				got <- fmt.Sprintf("binary %q %s", m, p.Subject)
				return nil
			},
		}, nil
	}, WithWebSockets(binaryWires{u}, WebSocketOptions{}), withTimeouts(requestTimeouts{Handler: 100 * time.Millisecond}),
		WithAuditSink(func(_ context.Context, e AuditEvent) { audited = append(audited, e) }))
	c := dial(t, srv, u, "/items/secret", "Authorization", "Bearer good", "X-Request-ID", "conn")
	c.in <- "bin:\x00\xff{"
	c.in <- `{"id":"1","data":{"n":7}}`
	if s := c.next(t); s != `{"re":"1","event":"dovela.ok"}` { // the binary one has no answer
		t.Error(s)
	}
	c.in <- "bin:" // empty, and still a message
	for _, m := range [][2]string{{"missing", "item_not_found"}, {"secret", "internal_error"}, {"panic", "internal_error"}, {"slow", "timeout"}} {
		c.in <- "bin:" + m[0]
		s := c.next(t)
		if a := answerOf(t, s); a.Re == nil || *a.Re != "" || a.Event != "dovela.problem" || a.Data.Code != m[1] || strings.Contains(s, "hunter2") {
			t.Errorf("%s: %s", m[0], s)
		}
	}
	for _, want := range []string{`binary "\x00\xff{" ana`, "text 7", `binary "" ana`} {
		if g := <-got; g != want {
			t.Errorf("got %s want %s", g, want)
		}
	}
	close(c.in)
	if e := rec.reason(t); e.Reason != "client" || e.Messages != 7 {
		t.Errorf("%+v", e)
	}
	c.ended(t)
	log := rec.logged()
	for _, want := range []string{"request_id=conn-1 ", "request_id=conn-7 ", "status=404", "kaboom", "hunter2"} {
		if !strings.Contains(log, want) {
			t.Errorf("%q is not in the log:\n%s", want, log)
		}
	}
	if len(audited) != 7 || audited[3].Status != 404 || audited[3].RequestID != "conn-4" {
		t.Errorf("%d %+v", len(audited), audited)
	}
}

// The limits of messages hold for binary ones.
func TestSocketBinaryLimits(t *testing.T) {
	entered, release := make(chan struct{}, 100), make(chan struct{})
	u := &wires{opened: make(chan *wire, 2)}
	srv, _, _ := socketServer(t, func(context.Context) (live.Socket[item, item], error) {
		return live.Socket[item, item]{Receive: func(context.Context, item) error { return nil }, ReceiveBinary: func(context.Context, []byte) error {
			entered <- struct{}{}
			<-release
			return nil
		}}, nil
	}, withMaxInFlight(1, 0), WithWebSockets(binaryWires{u}, WebSocketOptions{MessageRate: 20, MessageBurst: 2}))
	a, b := dial(t, srv, u, "/items/desk"), dial(t, srv, u, "/items/desk")
	a.in <- "bin:x"
	<-entered
	b.in <- "bin:x"
	if m := answerOf(t, b.next(t)); m.Data.Code != "overloaded" {
		t.Errorf("%+v", m)
	}
	close(release)
	start := time.Now()
	for range 6 {
		a.in <- "bin:x"
		<-entered
	}
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Errorf("6 messages over the rate in %s", d)
	}
}

// Without both sides a binary message ends the conversation, as always.
func TestSocketBinaryNotTaken(t *testing.T) {
	ok := func(context.Context, item) error { return nil }
	binary := func(context.Context, []byte) error { t.Error("handled"); return nil }
	for name, c := range map[string]struct {
		socket live.Socket[item, item]
		can    bool // the connection
		warned int
	}{
		"no handler":     {live.Socket[item, item]{Receive: ok}, true, 0},
		"old connection": {live.Socket[item, item]{Receive: ok, ReceiveBinary: binary}, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			u := &wires{opened: make(chan *wire, 1)}
			var up WebSocketUpgrader = u
			if c.can {
				up = binaryWires{u}
			}
			srv, _, rec := socketServer(t, func(context.Context) (live.Socket[item, item], error) { return c.socket, nil }, WithWebSockets(up, WebSocketOptions{}))
			for range 2 {
				conn := dial(t, srv, u, "/items/desk")
				conn.in <- `{"id":"1","data":{"n":1}}`
				if a := answerOf(t, conn.next(t)); a.Event != "dovela.ok" {
					t.Errorf("%+v", a)
				}
				conn.in <- "binary"
				if code, reason := conn.ended(t); code != 1008 || reason != "refused" {
					t.Errorf("%d %s", code, reason)
				}
				rec.reason(t)
			}
			if n := strings.Count(rec.logged(), "cannot receive binary messages"); n != c.warned {
				t.Errorf("%d warnings, want %d", n, c.warned)
			}
		})
	}
	// The console of the docs, which only sends text, is not an old one.
	got := make(chan int, 1)
	srv, _, rec := socketServer(t, func(context.Context) (live.Socket[item, item], error) {
		return live.Socket[item, item]{
			Events:        func(yield func(live.Event[item], error) bool) { yield(live.Event[item]{Data: item{N: <-got}}, nil) },
			Receive:       func(_ context.Context, in item) error { got <- in.N; return nil },
			ReceiveBinary: binary, Concurrency: 8,
		}, nil
	}, withDocs(docsConfig{AccessKey: docsKey}))
	c := &client{h: srv.Handler()}
	c.login(t)
	r := httptest.NewRequest("POST", "/_dovela/api/send/items.desk", strings.NewReader(`{"body":{"n":7}}`))
	for k, v := range map[string]string{"Content-Type": "application/json", "X-Dovela-CSRF": c.csrf(t), "Sec-Fetch-Site": "same-origin"} {
		r.Header.Set(k, v)
	}
	for _, ck := range c.cookies {
		r.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	if c.h.ServeHTTP(w, r); !strings.Contains(w.Body.String(), "dovela.ok") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if strings.Contains(rec.logged(), "cannot receive") {
		t.Error(rec.logged())
	}
}

// gate is a Receive that says which message entered and holds it.
type gate struct {
	entered chan int
	mu      sync.Mutex
	open    map[int]chan struct{}
	now     atomic.Int32
	most    atomic.Int32
}

func newGate() *gate { return &gate{entered: make(chan int, 1000), open: map[int]chan struct{}{}} }

func (g *gate) of(n int) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.open[n] == nil {
		g.open[n] = make(chan struct{})
	}
	return g.open[n]
}

func (g *gate) receive(ctx context.Context, in item) error {
	n := g.now.Add(1)
	defer g.now.Add(-1)
	for m := g.most.Load(); n > m && !g.most.CompareAndSwap(m, n); m = g.most.Load() {
	}
	g.entered <- in.N
	select {
	case <-g.of(in.N):
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *gate) enter(t *testing.T, want ...int) {
	t.Helper()
	var got []int
	for range want {
		select {
		case n := <-g.entered:
			got = append(got, n)
		case <-time.After(10 * time.Second):
			t.Fatalf("only %v entered, of %v", got, want)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%v entered, want %v", got, want)
	}
}

func (g *gate) nobody(t *testing.T) {
	t.Helper()
	select {
	case n := <-g.entered:
		t.Errorf("%d entered", n)
	case <-time.After(100 * time.Millisecond):
	}
}

// offer sends messages from another goroutine, as the server may not read
// them all.
func (c *wire) offer(ns ...int) {
	go func() {
		for _, n := range ns {
			select {
			case c.in <- fmt.Sprintf(`{"id":"%d","data":{"n":%d}}`, n, n):
			case <-c.closed:
				return
			}
		}
	}()
}

func concurrent(n int, receive func(context.Context, item) error) desk {
	return func(context.Context) (live.Socket[item, item], error) {
		return live.Socket[item, item]{Receive: receive, Concurrency: n}, nil
	}
}

func TestSocketConcurrency(t *testing.T) {
	g := newGate()
	srv, u, rec := socketServer(t, concurrent(4, g.receive))
	c := dial(t, srv, u, "/items/desk", "X-Request-ID", "conn")
	c.offer(1, 2, 3, 4, 5, 6)
	g.enter(t, 1, 2, 3, 4)
	g.nobody(t)
	close(g.of(3))
	if s := c.next(t); s != `{"re":"3","event":"dovela.ok"}` {
		t.Error(s)
	}
	g.enter(t, 5)
	g.nobody(t)
	for _, n := range []int{5, 1} {
		close(g.of(n))
		if a := answerOf(t, c.next(t)); *a.Re != fmt.Sprint(n) || a.Event != "dovela.ok" {
			t.Errorf("%d: %+v", n, a)
		}
	}
	for _, n := range []int{2, 4, 6} {
		close(g.of(n))
		c.next(t)
	}
	close(c.in)
	if e := rec.reason(t); e.Messages != 6 || e.Reason != "client" {
		t.Errorf("%+v", e)
	}
	c.ended(t)
	for n := 1; n <= 6; n++ {
		if id := fmt.Sprintf("request_id=conn-%d ", n); strings.Count(rec.logged(), id) != 1 {
			t.Errorf("%s is not in the log once", id)
		}
	}
}

// How many are handled at once for each value.
func TestSocketConcurrencyBounds(t *testing.T) {
	for n, want := range map[int]int{-1: 1, 0: 1, 1: 1, 2: 2, 64: 64, 1000: 64} {
		g := newGate()
		srv, u, _ := socketServer(t, concurrent(n, g.receive))
		c := dial(t, srv, u, "/items/desk")
		all := make([]int, want+3)
		for i := range all {
			all[i] = i
		}
		c.offer(all...)
		for range want {
			<-g.entered
		}
		g.nobody(t)
		for _, i := range all {
			close(g.of(i))
		}
		for range all {
			c.next(t)
		}
		if m := g.most.Load(); int(m) != want {
			t.Errorf("Concurrency %d: %d at once, want %d", n, m, want)
		}
	}
}

// The end waits for every message in progress, answers them all and takes no
// other. Only a client that leaves has them canceled.
func TestSocketConcurrencyEnds(t *testing.T) {
	for name, c := range map[string]struct {
		end    func(*Server, *wire)
		opt    Option
		reason string
		code   int
	}{
		"ended":        {func(s *Server, _ *wire) { s.EndStreams("ana") }, tune(func(*streamSettings) {}), "ended", 1001},
		"max_duration": {func(*Server, *wire) {}, tune(func(s *streamSettings) { s.maxDuration = 200 * time.Millisecond }), "max_duration", 1001},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGate()
			srv, u, rec := socketServer(t, concurrent(4, g.receive), c.opt)
			conn := dial(t, srv, u, "/items/secret", "Authorization", "Bearer good")
			conn.offer(1, 2, 3, 4, 5)
			g.enter(t, 1, 2, 3, 4)
			c.end(srv, conn)
			g.nobody(t)
			time.Sleep(200 * time.Millisecond)
			for n := 1; n <= 5; n++ {
				close(g.of(n))
			}
			for range 4 {
				if a := answerOf(t, conn.next(t)); a.Event != "dovela.ok" {
					t.Errorf("%+v", a)
				}
			}
			if code, _ := conn.ended(t); code != c.code {
				t.Error(code)
			}
			if e := rec.reason(t); e.Reason != c.reason || e.Messages != 4 {
				t.Errorf("%+v", e)
			}
			g.nobody(t)
		})
	}
	t.Run("client", func(t *testing.T) {
		g := newGate()
		srv, u, rec := socketServer(t, concurrent(4, g.receive))
		conn := dial(t, srv, u, "/items/desk")
		conn.offer(1, 2, 3)
		g.enter(t, 1, 2, 3)
		close(conn.in)
		if e := rec.reason(t); e.Reason != "client" || e.Messages != 3 {
			t.Errorf("%+v", e)
		}
	})
	// An observer that panics ends the conversation, and not the process.
	t.Run("panic", func(t *testing.T) {
		srv, u, rec := socketServer(t, concurrent(4, func(context.Context, item) error { return nil }),
			WithObserver(Observer{RequestEnd: func(_ context.Context, e RequestEvent) {
				if e.Transport == "websocket" {
					panic("observer")
				}
			}}))
		conn := dial(t, srv, u, "/items/desk")
		conn.offer(1, 2, 3)
		if code, _ := conn.ended(t); code != 1011 {
			t.Error(code)
		}
		if e := rec.reason(t); e.Reason != "error" {
			t.Errorf("%+v", e)
		}
	})
}

// The messages handled next to another one count as the requests of their
// client do, and in the budget of bodies. Without room there is still one.
func TestSocketConcurrencyLimits(t *testing.T) {
	big := strings.Repeat("x", 5000)
	for name, c := range map[string]struct {
		opts []Option
		text string
		want int // handled at once, of 4
	}{
		"none":             {nil, big, 4},
		"client":           {[]Option{withMaxInFlightPerClient(2)}, "", 3}, // the first one is not counted
		"budget":           {[]Option{withMaxBodyBytes(16 << 10), withMemory(memoryConfig{bodyMemory: 24 << 10})}, big, 3},
		"half is not free": {[]Option{withMaxBodyBytes(4 << 10), withMemory(memoryConfig{bodyMemory: 8 << 10})}, big, 1},
		"both":             {[]Option{withMaxInFlightPerClient(9), withMaxBodyBytes(4 << 10), withMemory(memoryConfig{bodyMemory: 8 << 10})}, big, 1},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGate()
			srv, u, _ := socketServer(t, concurrent(4, g.receive), c.opts...)
			conn := dial(t, srv, u, "/items/secret", "Authorization", "Bearer good")
			go func() {
				for n := range 4 {
					select {
					case conn.in <- fmt.Sprintf(`{"id":"%d","data":{"n":%d,"text":"%s"}}`, n, n, c.text):
					case <-conn.closed:
					}
				}
			}()
			for range c.want {
				<-g.entered
			}
			g.nobody(t)
			for n := range 4 {
				close(g.of(n))
			}
			for range 4 {
				if a := answerOf(t, conn.next(t)); a.Event != "dovela.ok" {
					t.Errorf("%+v", a)
				}
			}
			if int(g.most.Load()) != c.want {
				t.Errorf("%d at once, want %d", g.most.Load(), c.want)
			}
			_ = conn.Close(-1, "")
			noStreams(t, srv)
			if srv.clients != nil && srv.clients.size() != 0 {
				t.Error("places of the client still taken")
			}
			if srv.bodies != nil && srv.bodies.used != 0 {
				t.Errorf("%d bytes of the budget still taken", srv.bodies.used)
			}
		})
	}
}

// While the memory is nearly used up, a socket goes on one message at a time.
func TestSocketConcurrencyUnderPressure(t *testing.T) {
	g := newGate()
	srv, u, _ := socketServer(t, concurrent(4, g.receive))
	srv.mem.limit = 1 << 40
	c := dial(t, srv, u, "/items/desk")
	memWatch.pressure.Store(true)
	defer memWatch.pressure.Store(false)
	c.offer(0, 1)
	g.enter(t, 0)
	g.nobody(t)
	close(g.of(0))
	g.enter(t, 1)
	close(g.of(1))
}

// Next to the messages in progress a connection holds one more, and the
// client keeps the rest.
func TestSocketConcurrencyReadsNoFurther(t *testing.T) {
	g := newGate()
	srv, u, _ := socketServer(t, concurrent(2, g.receive))
	c := dial(t, srv, u, "/items/desk")
	var sent atomic.Int32
	go func() {
		for n := range 6 {
			select {
			case c.in <- fmt.Sprintf(`{"data":{"n":%d}}`, n):
				sent.Add(1)
			case <-c.closed:
				return
			}
		}
	}()
	g.enter(t, 0, 1)
	g.nobody(t)
	if n := sent.Load(); n != 3 {
		t.Errorf("%d messages were read", n)
	}
	for n := range 6 {
		close(g.of(n))
	}
	g.enter(t, 2, 3, 4, 5)
}

// The rate counts messages as they arrive, however many are handled at once.
func TestSocketConcurrencyRate(t *testing.T) {
	u := &wires{opened: make(chan *wire, 1)}
	srv, _, _ := socketServer(t, concurrent(8, func(context.Context, item) error { return nil }), WithWebSockets(u, WebSocketOptions{MessageRate: 20, MessageBurst: 2}))
	c := dial(t, srv, u, "/items/desk")
	start := time.Now()
	c.offer(1, 2, 3, 4, 5, 6)
	for range 6 {
		c.next(t)
	}
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Errorf("6 messages in %s", d)
	}
}
