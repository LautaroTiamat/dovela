package dovela

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/rt"
)

// oneRoute is a server with the operation "a" (POST /a) run by h.
func oneRoute(t *testing.T, h func(http.ResponseWriter, *http.Request) error, opts ...Option) *Server {
	t.Helper()
	const manifest = `{"schema":1,"app":{"name":"x"},"endpoints":[{"id":"a","method":"POST","path":"/a","security":"none","status":200}]}`
	s, err := New(App{Manifest: []byte(manifest), Routes: []Route{{ID: "a", Method: "POST", Path: "/a", Security: "none", Handle: h}}},
		append([]Option{quiet()}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestRoutesAsServeMux: the pairs net/http accepts are accepted, and answer
// 405 with the methods that do match the path.
func TestRoutesAsServeMux(t *testing.T) {
	h := func(w http.ResponseWriter, _ *http.Request) error { w.WriteHeader(http.StatusNoContent); return nil }
	for _, c := range []struct {
		routes []string
		want   map[string]string // request: status and Allow
	}{
		{[]string{"GET /books/search", "GET /books/{id}"}, map[string]string{"GET /books/search": "204", "POST /books/search": "405 GET, HEAD", "GET /books/1": "204"}},
		{[]string{"POST /books/search", "GET /books/{id}"}, map[string]string{"POST /books/search": "204", "GET /books/search": "204", "DELETE /books/search": "405 GET, HEAD, POST"}},
		{[]string{"POST /files/{id}", "GET /files/{path...}"}, map[string]string{"POST /files/1": "204", "POST /files/a/b": "405 GET, HEAD"}},
		{[]string{"GET /a/{$}", "POST /a/{id}"}, map[string]string{"GET /a/": "204", "GET /a/5": "405 POST", "POST /a/": "405 GET, HEAD", "GET /b": "404", "GET /a": "307"}},
	} {
		var routes []Route
		for i, r := range c.routes {
			m, p, _ := strings.Cut(r, " ")
			routes = append(routes, Route{ID: fmt.Sprint("r.", i), Method: m, Path: p, Security: "none", Handle: h})
		}
		s, err := New(App{Manifest: []byte(`{"schema":1,"app":{"name":"x"}}`), Routes: routes}, quiet(), withRateLimit(0, 0))
		if err != nil {
			t.Errorf("%v: %v", c.routes, err)
			continue
		}
		for req, want := range c.want {
			m, p, _ := strings.Cut(req, " ")
			w := do(s.Handler(), m, p, nil)
			got := strings.TrimSpace(fmt.Sprint(w.Code, " ", w.Header().Get("Allow")))
			if got != want {
				t.Errorf("%v: %s = %q, want %q", c.routes, req, got, want)
			}
			if w.Code == 404 || w.Code == 405 {
				if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" || !strings.HasPrefix(w.Body.String(), "{") {
					t.Errorf("%s: not a problem document: %q %s", req, ct, w.Body)
				}
			}
		}
	}
}

// TestCanceledIsNotSuccess: work abandoned because its caller left never
// looks like a 200.
func TestCanceledIsNotSuccess(t *testing.T) {
	wait := func(_ http.ResponseWriter, r *http.Request) error {
		<-r.Context().Done()
		return r.Context().Err()
	}
	s := oneRoute(t, wait)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	res, err := s.Invoke(ctx, Call{Operation: "a"})
	if err != nil || res.Status != 499 || res.OK() {
		t.Errorf("Invoke canceled: %v %+v", err, res)
	}

	// A client that only closes its sending side does read the answer.
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	c, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = io.WriteString(c, "POST /a HTTP/1.1\r\nHost: x\r\nContent-Length: 0\r\n\r\n")
	_ = c.(*net.TCPConn).CloseWrite()
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 499 {
		t.Errorf("half-closed client: status %d, want 499", resp.StatusCode)
	}
}

// TestCanceledAfterTheDeadline: an error of work canceled because the time of
// the request was up is a timeout, with and without an idempotency key.
func TestCanceledAfterTheDeadline(t *testing.T) {
	h := func(_ http.ResponseWriter, r *http.Request) error {
		ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
		defer context.AfterFunc(r.Context(), cancel)()
		<-ctx.Done()
		return fmt.Errorf("calling upstream: %w", ctx.Err())
	}
	s := oneRoute(t, h, withTimeouts(requestTimeouts{Handler: 20 * time.Millisecond}), WithIdempotency(nil, 0))
	for _, hdr := range []map[string]string{nil, {"Idempotency-Key": "k1"}} {
		w := do(s.Handler(), "POST", "/a", hdr)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"code":"timeout"`) {
			t.Errorf("headers %v: %d %s", hdr, w.Code, w.Body)
		}
	}
}

// TestAbortedIsReported: http.ErrAbortHandler still cuts the connection, and
// the observers see the request end.
func TestAbortedIsReported(t *testing.T) {
	var starts atomic.Int32
	var ends []RequestEvent
	s := oneRoute(t, func(http.ResponseWriter, *http.Request) error { panic(http.ErrAbortHandler) }, WithObserver(Observer{
		RequestStart: func(r *http.Request) context.Context { starts.Add(1); return r.Context() },
		RequestEnd:   func(_ context.Context, e RequestEvent) { ends = append(ends, e) },
	}))
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler {
				t.Errorf("recovered %v, want http.ErrAbortHandler", v)
			}
		}()
		do(s.Handler(), "POST", "/a", nil)
	}()
	if starts.Load() != 1 || len(ends) != 1 || ends[0].Status != 500 || ends[0].Code != "response_aborted" {
		t.Errorf("starts %d, ends %+v", starts.Load(), ends)
	}
}

// TestReadinessCheckPanics: the check fails; the process goes on.
func TestReadinessCheckPanics(t *testing.T) {
	s := oneRoute(t, func(http.ResponseWriter, *http.Request) error { return nil },
		WithHealthCheck("db", func(context.Context) error { panic("nil pool") }))
	w := do(s.Handler(), "GET", "/readyz", nil)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"failed"`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

// TestManyViolations: a body full of invalid elements costs little and gets a
// small answer.
func TestManyViolations(t *testing.T) {
	s := oneRoute(t, func(_ http.ResponseWriter, r *http.Request) error {
		v := rt.NewViolations(r)
		var in struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
			Prices map[string]string `json:"prices"`
		}
		if err := rt.DecodeJSON(r, &in); err != nil {
			return err
		}
		for k, p := range in.Prices {
			rt.RequiredLen(v, rt.Key("prices", k), len(p))
		}
		for i := range in.Items { // as generated code does
			rt.RequiredLen(v, rt.Field(rt.Index("items", i), "name"), len(in.Items[i].Name))
		}
		return v.Err()
	})
	body := `{"prices":{"` + strings.Repeat("k", 100_000) + `":""},"items":[` + strings.TrimSuffix(strings.Repeat("{},", 280_000), ",") + `]}`
	r := httptest.NewRequest("POST", "/a", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	start := time.Now()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 400 || w.Body.Len() > 20_000 || strings.Count(w.Body.String(), `"field"`) != 100 {
		t.Errorf("%d, %d bytes, %d problems", w.Code, w.Body.Len(), strings.Count(w.Body.String(), `"field"`))
	}
	if d := time.Since(start); d > 10*time.Second { // it took over a minute
		t.Errorf("took %v", d)
	}
}

// TestSlowRateIsEnforced: a bucket that takes hours to refill is kept for
// hours.
func TestSlowRateIsEnforced(t *testing.T) {
	l := newRateLimiter(0.01, 20) // 2000 s to refill
	now, n := time.Now(), 0
	for m := 0; m < 24*60; m += 12 {
		at := now.Add(time.Duration(m) * time.Minute)
		for i := range 1000 { // other clients keep every shard swept
			l.allow(fmt.Sprint("o", i), at)
		}
		for ok := true; ok; {
			if ok, _ = l.allow("client", at); ok {
				n++
			}
		}
	}
	if limit := 20 + 864; n > limit {
		t.Errorf("%d requests in a day, want at most %d", n, limit)
	}
}

// brokenListener fails for good when told to.
type brokenListener struct {
	net.Listener
	fail chan struct{}
}

func (l *brokenListener) Accept() (net.Conn, error) {
	type result struct {
		c   net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() { c, err := l.Listener.Accept(); ch <- result{c, err} }()
	select {
	case x := <-ch:
		return x.c, x.err
	case <-l.fail:
		return nil, errors.New("accept broke")
	}
}

type idleTransport struct{ stop chan struct{} }

func (idleTransport) Name() string                           { return "idle" }
func (x idleTransport) Serve(context.Context, *Server) error { <-x.stop; return nil }
func (x idleTransport) Shutdown(context.Context) error       { close(x.stop); return nil }

// TestServeWaitsForHandlers: no handler is left running when Serve returns,
// because what it uses is closed next.
func TestServeWaitsForHandlers(t *testing.T) {
	run := func(t *testing.T, opts []Option, stop func(cancel context.CancelFunc, l *brokenListener)) {
		var running atomic.Bool
		started := make(chan struct{})
		s := oneRoute(t, func(w http.ResponseWriter, r *http.Request) error {
			running.Store(true)
			close(started)
			select {
			case <-r.Context().Done():
			case <-time.After(300 * time.Millisecond):
			}
			time.Sleep(100 * time.Millisecond) // a rollback
			running.Store(false)
			return rt.WriteJSON(w, 200, 1)
		}, opts...)
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		bl := &brokenListener{l, make(chan struct{})}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- s.Serve(ctx, bl) }()
		go func() {
			if resp, err := http.Post("http://"+l.Addr().String()+"/a", "", nil); err == nil {
				resp.Body.Close()
			}
		}()
		<-started
		stop(cancel, bl)
		if err := <-done; err == nil {
			t.Error("Serve returned no error")
		}
		if running.Load() {
			t.Error("Serve returned with a handler running")
		}
	}
	breakIt := func(_ context.CancelFunc, l *brokenListener) { close(l.fail) }
	t.Run("the listener fails", func(t *testing.T) { run(t, nil, breakIt) })
	t.Run("the listener fails, with a transport", func(t *testing.T) {
		run(t, []Option{WithTransport(idleTransport{make(chan struct{})})}, breakIt)
	})
	t.Run("the shutdown times out", func(t *testing.T) {
		run(t, []Option{withTimeouts(requestTimeouts{Shutdown: 50 * time.Millisecond})}, func(cancel context.CancelFunc, _ *brokenListener) { cancel() })
	})
}

// TestMemoryDocsStoreFullIsCheap: a full kind is not walked for every new
// key, and still drops what expired.
func TestMemoryDocsStoreFullIsCheap(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryDocsStore().(*memoryDocsStore)
	now := time.Now()
	s.now = func() time.Time { return now }
	for i := range 20_000 {
		_ = s.Set(ctx, fmt.Sprint("session:", i), []byte("x"), time.Minute)
	}
	_ = s.Set(ctx, "session:new", []byte("x"), time.Hour)
	swept := s.swept["session"]
	now = now.Add(time.Millisecond)
	_ = s.Set(ctx, "session:newer", []byte("x"), time.Hour)
	if s.swept["session"] != swept || len(s.kinds["session"]) != 20_000 {
		t.Errorf("walked again after 1 ms, or %d keys", len(s.kinds["session"]))
	}
	now = now.Add(2 * time.Minute)
	_ = s.Set(ctx, "session:last", []byte("x"), time.Hour)
	if n := len(s.kinds["session"]); n > 3 {
		t.Errorf("%d keys left, want only the live ones", n)
	}
	if !slices.Contains([]int{1, 2, 3}, len(s.kinds["session"])) {
		t.Error("the new key was not stored")
	}
}
