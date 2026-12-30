package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/live"
	"github.com/LautaroTiamat/dovela/rt"
)

// How soon a stream stops once the access of its caller ends, and what a
// caller that is on its way in then gets.

// promptly is accessGrace with some room for a busy machine, and far from the
// write timeout of these tests.
const promptly = accessGrace + 4*time.Second

// deaf gives a client a long time to read, and lets much wait for it.
func deaf(s *streamSettings) {
	s.writeTimeout, s.pending = time.Minute, 1<<20
	s.recheck = 20 * time.Millisecond
}

// access is a verifier whose token stops working.
type access struct{ over atomic.Bool }

func (a *access) option() Option {
	return WithBearer(func(context.Context, string) (Principal, error) {
		if a.over.Load() {
			return Principal{}, errors.New("revoked")
		}
		return Principal{Subject: "ana"}, nil
	})
}

// ends are the two ways in which the access of a caller ends.
var ends = map[string]func(*testing.T, *Server, *access){
	"ended": func(t *testing.T, srv *Server, _ *access) {
		if n := srv.EndStreams("ana"); n != 1 {
			t.Errorf("ended %d", n)
		}
	},
	"credentials": func(_ *testing.T, _ *Server, a *access) { a.over.Store(true) },
}

// A client that reads slowly loses its stream as soon as the others.
func TestAccessOverSlowClient(t *testing.T) {
	for _, proto := range []string{"HTTP/1.1", "HTTP/2.0"} {
		for reason, end := range ends {
			t.Run(proto+" "+reason, func(t *testing.T) {
				t.Parallel()
				var sent atomic.Int64
				var a access
				srv, rec := streamServer(t, func(context.Context) (live.Events[item], error) {
					return func(yield func(live.Event[item], error) bool) {
						text := strings.Repeat("x", 8<<10)
						for yield(live.Event[item]{Data: item{Text: text}}, nil) {
							sent.Add(1)
						}
					}, nil
				}, tune(deaf), a.option())
				ts := httptest.NewUnstartedServer(srv.Handler())
				ts.EnableHTTP2 = proto == "HTTP/2.0"
				ts.StartTLS()
				defer func() { ts.CloseClientConnections(); ts.Close() }()
				req, _ := http.NewRequestWithContext(t.Context(), "GET", ts.URL+"/items/secret", nil)
				req.Header.Set("Authorization", "Bearer x")
				resp, err := ts.Client().Do(req)
				if err != nil || resp.Proto != proto || resp.StatusCode != 200 {
					t.Fatal(resp, err)
				}
				defer resp.Body.Close()
				for last := int64(-1); last != sent.Load(); time.Sleep(200 * time.Millisecond) {
					last = sent.Load() // until the write in progress waits for the client
				}
				go func() { // a little at a time, so that no write ever fails by itself
					for b := make([]byte, 4<<10); ; time.Sleep(20 * time.Millisecond) {
						if _, err := resp.Body.Read(b); err != nil {
							return
						}
					}
				}()
				began := time.Now()
				end(t, srv, &a)
				e := rec.reason(t)
				if took := time.Since(began); e.Reason != reason || took > promptly {
					t.Errorf("%+v after %s", e, took)
				}
				eventually(t, "the access log says why", func() bool { return strings.Contains(rec.logged(), "stream_end="+reason) })
				noSubjects(t, srv)
			})
		}
	}
}

// heldWriter is a client whose first event does not arrive until told.
type heldWriter struct {
	header  http.Header
	entered chan struct{}
	release chan struct{}
	fail    error

	mu        sync.Mutex
	body      bytes.Buffer
	deadlines []time.Duration // from now on; 0 for none
}

func (w *heldWriter) Header() http.Header { return w.header }
func (w *heldWriter) WriteHeader(int)     {}
func (w *heldWriter) FlushError() error   { return nil }

func (w *heldWriter) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte(`"n":0`)) {
		w.entered <- struct{}{}
		<-w.release
		if w.fail != nil {
			return 0, w.fail
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.Write(b)
}

func (w *heldWriter) SetWriteDeadline(d time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	in := time.Duration(0)
	if !d.IsZero() {
		in = time.Until(d)
	}
	w.deadlines = append(w.deadlines, in)
	return nil
}

func (w *heldWriter) last() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.deadlines[len(w.deadlines)-1]
}

// The write in progress gets one second, and nothing that waited behind it is
// sent: only the problem of a caller whose credentials are not valid.
func TestAccessOverSendsNothingMore(t *testing.T) {
	for _, arrives := range []bool{true, false} {
		for reason, end := range ends {
			t.Run(fmt.Sprintf("%s arrives=%t", reason, arrives), func(t *testing.T) {
				var a access
				more := make(chan struct{})
				srv, rec := streamServer(t, func(ctx context.Context) (live.Events[item], error) {
					return func(yield func(live.Event[item], error) bool) {
						yield(live.Event[item]{Data: item{N: 0}}, nil)
						<-more
						for n := range 5 {
							yield(live.Event[item]{Data: item{N: n + 1}}, nil)
						}
						more <- struct{}{}
						<-ctx.Done()
					}, nil
				}, tune(deaf), a.option())
				w := &heldWriter{header: http.Header{}, entered: make(chan struct{}, 1), release: make(chan struct{})}
				if !arrives {
					w.fail = os.ErrDeadlineExceeded
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					r := httptest.NewRequest("GET", "/items/secret", nil)
					r.Header.Set("Authorization", "Bearer x")
					srv.Handler().ServeHTTP(w, r)
				}()
				<-w.entered
				more <- struct{}{}
				<-more
				if d := w.last(); d < 50*time.Second {
					t.Errorf("a client that may read has %s", d)
				}
				end(t, srv, &a)
				eventually(t, "the write in progress is shortened", func() bool { d := w.last(); return d > 0 && d <= accessGrace })
				close(w.release)
				<-done
				if e := rec.reason(t); e.Reason != reason {
					t.Errorf("%+v", e)
				}
				body := w.body.String()
				if strings.Count(body, `"n":`) != map[bool]int{true: 1}[arrives] || strings.Contains(body, "dovela.problem") != (arrives && reason == "credentials") {
					t.Errorf("%q", body)
				}
				if d := w.last(); arrives && d != 0 {
					t.Errorf("the connection keeps a deadline of %s", d)
				}
				if strings.Contains(rec.logged(), "stream_end=slow") {
					t.Error(rec.logged())
				}
			})
		}
	}
}

// EndStreams counted a stream whose events were over, while the last of them
// was on its way: the reason says so, although the stream was canceled after.
func TestEndStreamsAtTheEnd(t *testing.T) {
	srv, rec := streamServer(t, yields(live.Event[item]{Data: item{N: 0}}), byToken())
	w := &heldWriter{header: http.Header{}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r := httptest.NewRequest("GET", "/items/secret", nil)
		r.Header.Set("Authorization", "Bearer ana")
		srv.Handler().ServeHTTP(w, r)
	}()
	<-w.entered
	for _, st := range srv.streams.of("ana") {
		st.life.Lock()
		st.ending = true // endNow, which has not canceled it yet
		st.life.Unlock()
	}
	close(w.release)
	<-done
	if e := rec.reason(t); e.Reason != "ended" {
		t.Errorf("%+v", e)
	}
	if n := srv.EndStreams("ana"); n != 0 {
		t.Errorf("ended %d that are over", n)
	}
}

// slowWires opens connections whose events wait until told.
type slowWires struct {
	*wires
	entered, release chan struct{}
}

type slowWire struct {
	*wire
	u slowWires
}

func (u slowWires) Upgrade(w http.ResponseWriter, r *http.Request, protocol string) (WebSocketConn, error) {
	c, err := u.wires.Upgrade(w, r, protocol)
	if err != nil {
		return nil, err
	}
	return slowWire{c.(*wire), u}, nil
}

func (c slowWire) Write(ctx context.Context, m []byte) error {
	if bytes.Contains(m, []byte(`"n":0`)) {
		c.u.entered <- struct{}{}
		select {
		case <-c.u.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.wire.Write(ctx, m)
}

// The same over a WebSocket, where the message in progress still gets its
// answer when EndStreams ends it.
func TestAccessOverSocket(t *testing.T) {
	for _, arrives := range []bool{true, false} {
		for reason, end := range ends {
			t.Run(fmt.Sprintf("%s arrives=%t", reason, arrives), func(t *testing.T) {
				t.Parallel()
				var a access
				more, handling, handled := make(chan struct{}), make(chan struct{}), make(chan struct{})
				u := slowWires{&wires{opened: make(chan *wire, 1)}, make(chan struct{}, 1), make(chan struct{})}
				srv, _, rec := socketServer(t, func(ctx context.Context) (live.Socket[item, item], error) {
					return live.Socket[item, item]{
						Events: func(yield func(live.Event[item], error) bool) {
							yield(live.Event[item]{Data: item{N: 0}}, nil)
							<-more
							for n := range 5 {
								yield(live.Event[item]{Data: item{N: n + 1}}, nil)
							}
							more <- struct{}{}
							<-ctx.Done()
						},
						Receive: func(ctx context.Context, _ item) error {
							close(handling)
							<-handled
							return ctx.Err()
						},
					}, nil
				}, WithWebSockets(u, WebSocketOptions{}), tune(deaf), a.option())
				c := dial(t, srv, u.wires, "/items/secret", "Authorization", "Bearer x")
				<-u.entered
				c.in <- `{"id":"1","data":{"n":1}}`
				<-handling
				more <- struct{}{}
				<-more
				began := time.Now()
				end(t, srv, &a)
				eventually(t, "the access is over", func() bool {
					open := srv.streams.of("ana")
					return len(open) == 0 || open[0].accessOver()
				})
				if arrives {
					close(u.release)
				}
				close(handled)
				code, text := c.ended(t)
				if e := rec.reason(t); e.Reason != reason || time.Since(began) > promptly {
					t.Errorf("%+v after %s", e, time.Since(began))
				}
				var got []string
				for len(c.out) > 0 {
					m := answerOf(t, <-c.out)
					got = append(got, fmt.Sprintf("%s %d", m.Event, m.Data.Status))
				}
				want, wantCode := " 0,dovela.ok 0", 1001
				if reason == "credentials" {
					want, wantCode = " 0,dovela.problem 401", 3000
				}
				if !arrives {
					want, wantCode = "", 0
				}
				if strings.Join(got, ",") != want || code != wantCode || text != reason {
					t.Errorf("%q, closed with %d %s; want %q and %d", got, code, text, want, wantCode)
				}
			})
		}
	}
}

// The sink of another transport has the same second, and gets no more events.
func TestAccessOverInvoked(t *testing.T) {
	for reason, end := range ends {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			var a access
			srv, _ := streamServer(t, forever(5), tune(deaf), a.option())
			entered := make(chan struct{})
			var events atomic.Int32
			cause := make(chan error, 1)
			got := make(chan *Result, 1)
			go func() {
				res, err := srv.InvokeStream(context.Background(), Call{Operation: "items.secret", Header: http.Header{"Authorization": {"Bearer x"}}}, EventSink{
					Event: func(ctx context.Context, e live.Event[json.RawMessage]) error {
						if e.Kind != live.Data {
							return nil
						}
						if events.Add(1) == 1 {
							close(entered)
							<-ctx.Done()
							cause <- context.Cause(ctx)
						}
						return nil // as if it had been read after all
					},
				})
				if err != nil {
					t.Error(err)
				}
				got <- res
			}()
			<-entered
			began := time.Now()
			end(t, srv, &a)
			res := <-got
			if took := time.Since(began); took > promptly || events.Load() != 1 {
				t.Errorf("%d events in %s", events.Load(), took)
			}
			if err := <-cause; err != os.ErrDeadlineExceeded {
				t.Error(err)
			}
			if res.StreamEnd != reason || (res.Status == 401) != (reason == "credentials") {
				t.Errorf("%+v", res)
			}
			noSubjects(t, srv)
		})
	}
}

// ───────────────────── callers that are on their way in ──────────────────────

// The token is checked, and before the stream is one of those of its caller
// the application changes what the caller may do and calls EndStreams: the
// handler never sees the old rights.
func TestEndStreamsBetweenAuthenticationAndStart(t *testing.T) {
	roles := map[string]string{"changed": "none", "refused": ""}
	for name, after := range roles {
		for _, kind := range []string{"http", "socket", "invoked"} {
			t.Run(name+" "+kind, func(t *testing.T) {
				var srv *Server
				var checks atomic.Int32
				role := "admin"
				verify := WithBearer(func(context.Context, string) (Principal, error) {
					had := role
					if checks.Add(1) == 1 {
						role = after
						if n := srv.EndStreams("ana"); n != 0 {
							t.Errorf("ended %d", n)
						}
					}
					if had == "" {
						return Principal{}, errors.New("blocked")
					}
					return Principal{Subject: "ana", Claims: map[string]any{"role": had}}, nil
				})
				seen := make(chan any, 1)
				see := func(ctx context.Context) {
					p, _ := PrincipalFrom(ctx)
					seen <- p.Claims["role"]
				}
				status, problem := 0, ""
				switch kind {
				case "socket":
					var u *wires
					srv, u, _ = socketServer(t, func(ctx context.Context) (live.Socket[item, item], error) {
						see(ctx)
						return live.Socket[item, item]{Events: func(func(live.Event[item], error) bool) {}, Receive: func(context.Context, item) error { return nil }}, nil
					}, verify)
					w := httptest.NewRecorder()
					srv.Handler().ServeHTTP(w, upgradeRequest("/items/secret", "Sec-WebSocket-Protocol", "dovela.v1, dovela.bearer.eA"))
					status, problem = w.Code, w.Body.String()
					if status == 101 {
						status = 200
						(<-u.opened).ended(t)
					}
				default:
					srv, _ = streamServer(t, func(ctx context.Context) (live.Events[item], error) {
						see(ctx)
						return func(func(live.Event[item], error) bool) {}, nil
					}, verify)
					if kind == "http" {
						w := httptest.NewRecorder()
						r := httptest.NewRequest("GET", "/items/secret", nil)
						r.Header.Set("Authorization", "Bearer x")
						srv.Handler().ServeHTTP(w, r)
						status, problem = w.Code, w.Body.String()
						if (w.Header().Get("WWW-Authenticate") != "") != (after == "") {
							t.Error(w.Header())
						}
						break
					}
					res, err := srv.InvokeStream(t.Context(), Call{Operation: "items.secret", Header: http.Header{"Authorization": {"Bearer x"}}}, newTaken().sink())
					if err != nil {
						t.Fatal(err)
					}
					status, problem = res.Status, string(res.Body)
				}
				if after == "" {
					if status != 401 || !strings.Contains(problem, "invalid_token") || len(seen) != 0 {
						t.Errorf("%d %s", status, problem)
					}
				} else if got := <-seen; status != 200 || got != after {
					t.Errorf("%d: the handler saw the role %v", status, got)
				}
				if n := checks.Load(); n != 2 {
					t.Errorf("%d checks of the token", n)
				}
				noSubjects(t, srv)
			})
		}
	}
}

// Without a call to EndStreams in between, the token is checked once.
func TestStreamAuthenticatedOnce(t *testing.T) {
	var checks atomic.Int32
	srv, _ := streamServer(t, func(context.Context) (live.Events[item], error) {
		return func(func(live.Event[item], error) bool) {}, nil
	}, WithBearer(func(context.Context, string) (Principal, error) {
		checks.Add(1)
		return Principal{Subject: "ana"}, nil
	}))
	for n := range int32(3) {
		srv.EndStreams("bob")
		r := httptest.NewRequest("GET", "/items/secret", nil)
		r.Header.Set("Authorization", "Bearer x")
		srv.Handler().ServeHTTP(httptest.NewRecorder(), r)
		if checks.Load() != n+1 {
			t.Errorf("%d checks for %d streams", checks.Load(), n+1)
		}
	}
}

// admitStream with a caller that is another one the second time, and with one
// that a middleware found, which cannot be asked again.
func TestAdmitStream(t *testing.T) {
	srv, _ := streamServer(t, forever(1), WithBearer(func(context.Context, string) (Principal, error) { return Principal{Subject: "bob"}, nil }))
	req := httptest.NewRequest("GET", "/items/secret", nil)
	req.Header.Set("Authorization", "Bearer x")
	req = req.WithContext(ContextWithPrincipal(req.Context(), Principal{Subject: "ana"}))
	srv.EndStreams("ana")
	st := &stream{s: srv, auth: &routeAuth{bearer: true}}
	out, leave, ok := srv.admitStream(httptest.NewRecorder(), req, st, 0)
	if p, _ := PrincipalFrom(out.Context()); !ok || p.Subject != "bob" || len(srv.streams.of("bob")) != 1 || len(srv.streams.of("ana")) != 0 || st.ending {
		t.Errorf("%t %+v", ok, p)
	}
	leave()
	st = &stream{s: srv, auth: &routeAuth{}}
	out, leave, ok = srv.admitStream(httptest.NewRecorder(), req, st, 0)
	if p, _ := PrincipalFrom(out.Context()); !ok || p.Subject != "ana" || !st.ending {
		t.Errorf("%t %+v, ends as it starts: %t", ok, p, st.ending)
	}
	leave()
	noSubjects(t, srv)
}

// ─────────────────────── the application inside a stream ─────────────────────

// telltale ends the streams of its reader while it is encoded.
type telltale struct{ end func() }

func (v telltale) MarshalJSON() ([]byte, error) { v.end(); return []byte(`1`), nil }

func TestEndStreamsWhileEncoding(t *testing.T) {
	var srv *Server
	ended := -1
	srv, err := New(limitsApp(t, limitedEndpoint{
		Endpoint: model.Endpoint{ID: "items.tell", Method: "GET", Path: "/tell", Security: "bearer", Stream: true},
		handle: func(w http.ResponseWriter, r *http.Request) error {
			return ServeEvents(w, r, live.Events[telltale](func(yield func(live.Event[telltale], error) bool) {
				yield(live.Event[telltale]{Data: telltale{func() { ended = srv.EndStreams("ana") }}}, nil)
				<-r.Context().Done()
			}))
		},
	}), quiet(), byToken())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r := httptest.NewRequest("GET", "/tell", nil)
		r.Header.Set("Authorization", "Bearer ana")
		srv.Handler().ServeHTTP(httptest.NewRecorder(), r)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("EndStreams waits for the event that calls it")
	}
	if ended != 1 {
		t.Errorf("ended %d", ended)
	}
}

// ──────────────────── the room of messages handled at once ───────────────────

// A message that is handled holds nothing for its client any more, and of the
// budget only its answer, however long that waits to be read.
func TestSocketAnswerWaits(t *testing.T) {
	var handled atomic.Int32
	srv, u, _ := socketServer(t, concurrent(4, func(context.Context, item) error { handled.Add(1); return nil }),
		withMaxInFlightPerClient(4), withMaxBodyBytes(16<<10), withMemory(memoryConfig{bodyMemory: 256 << 10}),
		tune(func(s *streamSettings) { s.pending, s.writeTimeout = 1, 2*time.Second }))
	base := Memory().Bodies
	c := dial(t, srv, u, "/items/secret", "Authorization", "Bearer good")
	c.block.Store(true)
	go func() {
		for n := range 8 {
			select {
			case c.in <- fmt.Sprintf(`{"id":"%d","data":{"n":%d,"text":"%s"}}`, n, n, strings.Repeat("x", 8000)):
			case <-c.closed:
				return
			}
		}
	}()
	// Of the four turns, all but the one that takes no room of its own.
	const each = int64(len(`{"re":"0","event":"dovela.ok"}` + "\n"))
	eventually(t, "only the answers are held", func() bool {
		n := inUse(srv.bodies)
		return handled.Load() >= 4 && (n == 3*each || n == 4*each) && inUse(srv.socketBodies) == n && Memory().Bodies-base == n && srv.clients.size() == 0
	})
	_ = c.Close(-1, "")
	noStreams(t, srv)
	if inUse(srv.bodies) != 0 || inUse(srv.socketBodies) != 0 || Memory().Bodies != base {
		t.Errorf("still held: %d, %d", inUse(srv.bodies), inUse(srv.socketBodies))
	}
}

// An answer that is larger than its message counts whole, also when there is
// no room for it, and all of it is given back, once.
func TestMessageRoom(t *testing.T) {
	srv, _, _ := socketServer(t, concurrent(4, nil), withMaxInFlightPerClient(4), withMaxBodyBytes(1<<10), withMemory(memoryConfig{bodyMemory: 2 << 10}))
	so := &socket{st: &stream{s: srv, ctx: ContextWithPrincipal(t.Context(), Principal{Scheme: "bearer", Subject: "ana"})}}
	base := Memory().Bodies
	r := so.room(1000)
	if r == nil || so.room(1000) != nil {
		t.Fatal("the share is half of the budget")
	}
	for _, n := range []int64{3000, 10} {
		r.answered(n)
		if inUse(srv.bodies) != n || inUse(srv.socketBodies) != n || Memory().Bodies-base != n || srv.clients.size() != 0 {
			t.Errorf("%d and %d held, want %d", inUse(srv.bodies), inUse(srv.socketBodies), n)
		}
	}
	r.give()
	r.give()
	if inUse(srv.bodies) != 0 || inUse(srv.socketBodies) != 0 || Memory().Bodies != base || srv.clients.size() != 0 {
		t.Errorf("still held: %d, %d", inUse(srv.bodies), inUse(srv.socketBodies))
	}
}

// Messages handled at once and the routes with extended limits together leave
// half of the budget to every other route, and so do the messages alone.
func TestSocketRoomLeavesTheOtherHalf(t *testing.T) {
	const half = 64 * kib
	for _, extended := range []bool{true, false} {
		t.Run(fmt.Sprintf("extended=%t", extended), func(t *testing.T) {
			release, begun := make(chan struct{}), make(chan struct{}, 64)
			eps := []limitedEndpoint{
				{Endpoint: model.Endpoint{ID: "desk", Method: "GET", Path: "/desk", Status: 101, Stream: true, Message: &model.TypeRef{Name: "Item"}},
					handle: func(w http.ResponseWriter, r *http.Request) error {
						return ServeSocket(w, r, "Desk", live.Socket[item, item]{Concurrency: 64, Receive: func(context.Context, item) error {
							begun <- struct{}{}
							<-release
							return nil
						}}, func(r *http.Request, m []byte, in *item) error { return rt.DecodeMessage(r, m, in) })
					}},
				jsonEndpoint("plain", nil, held(release)),
				jsonEndpoint("large", nil, held(release)),
			}
			if extended {
				eps[2].Limits = patient()
			}
			u := &wires{opened: make(chan *wire, 1)}
			srv := limitsServer(t, eps, WithWebSockets(u, WebSocketOptions{}), withMaxBodyBytes(16*kib), withMemory(memoryConfig{bodyMemory: 2 * half}))
			c := dial(t, srv, u, "/desk")
			go func() {
				for n := range 64 {
					select {
					case c.in <- fmt.Sprintf(`{"data":{"n":%d,"text":"%s"}}`, n, strings.Repeat("x", 5000)):
					case <-c.closed:
						return
					}
				}
			}()
			for range 8 {
				<-begun
			}
			var wg sync.WaitGroup
			post := func(path string) *httptest.ResponseRecorder {
				return sendBody(srv.Handler(), path, "application/json", noteWith("now", 16*kib), true)
			}
			if extended {
				for range 4 {
					wg.Go(func() {
						sendBody(srv.Handler(), "/large", "application/json", noteWith("hold", 16*kib), true)
					})
				}
			}
			time.Sleep(200 * time.Millisecond) // they take what they can
			if n := inUse(srv.bodies); n > half || n < half/2 || n != inUse(srv.socketShare()) {
				t.Errorf("%d bytes held of a half of %d, and %d of the share", n, half, inUse(srv.socketShare()))
			}
			// The other half is there, whole.
			for range 3 {
				wg.Go(func() {
					sendBody(srv.Handler(), "/plain", "application/json", noteWith("hold", 16*kib), true)
				})
			}
			eventually(t, "the others hold their bodies", func() bool { return inUse(srv.bodies)-inUse(srv.socketShare()) == 48*kib })
			if w := post("/plain"); w.Code != 200 {
				t.Errorf("%d %s", w.Code, w.Body)
			}
			close(release)
			wg.Wait()
			_ = c.Close(-1, "")
			noStreams(t, srv)
			eventually(t, "all the room is given back", func() bool { return inUse(srv.bodies) == 0 && inUse(srv.socketShare()) == 0 })
		})
	}
}
