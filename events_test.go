package dovela

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/live"
)

const streamManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "items.watch", "method": "GET", "path": "/items/events", "summary": "Sends items.", "security": "none", "status": 200, "stream": true},
    {"id": "items.secret", "method": "GET", "path": "/items/secret", "summary": "Sends items.", "security": "bearer", "status": 200, "stream": true},
    {"id": "items.list", "method": "GET", "path": "/items", "summary": "Lists items.", "security": "none", "status": 200}
  ]
}`

type item struct {
	N    int    `json:"n"`
	Text string `json:"text,omitempty"`
}

type watch func(ctx context.Context) (live.Events[item], error)

// records collects what a server logs and reports.
type records struct {
	mu     sync.Mutex
	log    bytes.Buffer
	events []string
	ended  []StreamEvent
}

func (r *records) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.log.Write(b)
}

func (r *records) logged() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.log.String()
}

func (r *records) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, s)
}

// reason waits for a stream to end and returns why it did.
func (r *records) reason(t *testing.T) StreamEvent {
	t.Helper()
	for range 1000 {
		r.mu.Lock()
		if len(r.ended) > 0 {
			e := r.ended[0]
			r.ended = r.ended[1:]
			r.mu.Unlock()
			return e
		}
		r.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the stream did not end")
	return StreamEvent{}
}

func streamServer(t *testing.T, f watch, opts ...Option) (*Server, *records) {
	t.Helper()
	rec := &records{}
	handle := func(w http.ResponseWriter, r *http.Request) error {
		events, err := f(r.Context())
		if err != nil {
			return err
		}
		return ServeEvents(w, r, events)
	}
	srv, err := New(App{Manifest: []byte(streamManifest), Routes: []Route{
		{ID: "items.watch", Method: "GET", Path: "/items/events", Security: "none", Handle: handle},
		{ID: "items.secret", Method: "GET", Path: "/items/secret", Security: "bearer", Handle: handle},
		{ID: "items.list", Method: "GET", Path: "/items", Security: "none", Handle: func(w http.ResponseWriter, _ *http.Request) error {
			_, err := io.WriteString(w, "[]")
			return err
		}},
	}}, append([]Option{
		WithLogger(slog.New(slog.NewTextHandler(rec, nil))), withRateLimit(0, 0),
		WithBearer(func(context.Context, string) (Principal, error) { return Principal{Subject: "ana"}, nil }),
		WithObserver(Observer{
			StreamStart: func(_ context.Context, e StreamEvent) { rec.add("start " + e.Endpoint + " " + e.Route) },
			StreamEnd: func(_ context.Context, e StreamEvent) {
				rec.add("end")
				rec.mu.Lock()
				rec.ended = append(rec.ended, e)
				rec.mu.Unlock()
			},
			RequestEnd: func(_ context.Context, e RequestEvent) {
				if e.Stream {
					rec.add("request " + e.Code)
				}
			},
		}),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, rec
}

func tune(f func(*streamSettings)) Option { return func(s *settings) { f(&s.streams) } }

// forever sends n events and waits for the client to leave.
func forever(n int) watch {
	return func(ctx context.Context) (live.Events[item], error) {
		return func(yield func(live.Event[item], error) bool) {
			for i := range n {
				if !yield(live.Event[item]{Data: item{N: i}}, nil) {
					return
				}
			}
			<-ctx.Done()
		}, nil
	}
}

func open(t *testing.T, url string, header ...string) (*http.Response, *bufio.Reader) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp, bufio.NewReader(resp.Body)
}

// block reads one block of the stream, up to its blank line.
func block(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	out := ""
	for {
		l, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("after %q: %v", out, err)
		}
		if l == "\n" {
			return out
		}
		out += l
	}
}

func TestServeEvents(t *testing.T) {
	srv, rec := streamServer(t, func(context.Context) (live.Events[item], error) {
		return func(yield func(live.Event[item], error) bool) {
			for _, e := range []live.Event[item]{
				{ID: "a-1", Kind: live.Position},
				{ID: "a-2", Name: "sold", Data: item{N: 1, Text: "two\nlines\r\u2028 <b>"}},
				{Kind: live.Reset},
				{Data: item{N: 2}},
			} {
				if !yield(e, nil) {
					return
				}
			}
		}, nil
	})
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	resp, _ := open(t, ts.URL+"/items/events")
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	retry, rest, _ := strings.Cut(string(b), "\n\n")
	if !strings.HasPrefix(retry, "retry: ") || len(retry) != len("retry: 1234") {
		t.Errorf("retry %q", retry)
	}
	const want = "id: a-1\n\nid: a-2\nevent: sold\ndata: {\"n\":1,\"text\":\"two\\nlines\\r\\u2028 \\u003cb\\u003e\"}\n\n" +
		"event: dovela.reset\ndata: null\n\ndata: {\"n\":2}\n\n"
	if rest != want {
		t.Errorf("got\n%s\nwant\n%s", rest, want)
	}
	for k, v := range map[string]string{"Content-Type": "text/event-stream", "Cache-Control": "no-store", "X-Accel-Buffering": "no", "X-Content-Type-Options": "nosniff"} {
		if got := resp.Header.Get(k); got != v || resp.StatusCode != 200 {
			t.Errorf("%d %s: %q", resp.StatusCode, k, got)
		}
	}
	if e := rec.reason(t); e.Reason != "done" || e.Events != 2 || e.Route != "/items/events" || e.Duration <= 0 {
		t.Errorf("%+v", e)
	}
	for !strings.Contains(rec.logged(), "events=2 stream_end=done") {
		time.Sleep(time.Millisecond)
	}
	if got := strings.Join(rec.events, ";"); got != "start items.watch /items/events;end;request " {
		t.Error(got)
	}

	// HEAD: the headers, and nothing is run.
	head, err := http.Head(ts.URL + "/items/events")
	if err != nil {
		t.Fatal(err)
	}
	head.Body.Close()
	if head.StatusCode != 200 || head.Header.Get("Content-Type") != "text/event-stream" {
		t.Error(head.Status, head.Header)
	}
	if _, err := srv.Invoke(t.Context(), Call{Operation: "items.watch"}); !errors.Is(err, ErrStreamOperation) {
		t.Error(err)
	}
	if op, _ := srv.Operation("items.watch"); !op.Stream {
		t.Error("not described as a stream")
	}
}

// Until the first event a stream fails like any request, and later with an
// event that says what happened.
func TestServeEventsFailures(t *testing.T) {
	one := live.Event[item]{Data: item{N: 1}}
	yields := func(e live.Event[item], err error) watch {
		return func(context.Context) (live.Events[item], error) {
			return func(yield func(live.Event[item], error) bool) {
				_ = yield(one, nil) && yield(e, err) && yield(one, nil)
			}, nil
		}
	}
	notFound := fault.NotFound("item_not_found", "The item does not exist.")
	for name, c := range map[string]struct {
		f      watch
		status int
		code   string
		log    string
	}{
		"before":   {func(context.Context) (live.Events[item], error) { return nil, notFound }, 404, "item_not_found", ""},
		"nothing":  {func(context.Context) (live.Events[item], error) { return nil, nil }, 500, "internal_error", "no events and no error"},
		"late":     {yields(one, notFound), 200, "item_not_found", ""},
		"internal": {yields(one, errors.New("password is hunter2")), 200, "internal_error", "hunter2"},
		"name":     {yields(live.Event[item]{Name: "a\nid: 7"}, nil), 200, "internal_error", "invalid event"},
		"id":       {yields(live.Event[item]{ID: "1\rdata: x", Kind: live.Position}, nil), 200, "internal_error", "invalid event"},
		"reserved": {yields(live.Event[item]{Name: "dovela.reset"}, nil), 200, "internal_error", "invalid event"},
		"kind":     {yields(live.Event[item]{Kind: 9}, nil), 200, "internal_error", "invalid event"},
		"timeout": {func(ctx context.Context) (live.Events[item], error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, 503, "timeout", ""},
		"late panic": {func(context.Context) (live.Events[item], error) {
			return func(yield func(live.Event[item], error) bool) {
				yield(one, nil)
				panic("kaboom")
			}, nil
		}, 200, "internal_error", "kaboom"},
	} {
		t.Run(name, func(t *testing.T) {
			srv, rec := streamServer(t, c.f, withTimeouts(requestTimeouts{Handler: 100 * time.Millisecond}))
			ts := httptest.NewServer(srv.Handler())
			defer func() { ts.CloseClientConnections(); ts.Close() }()
			resp, _ := open(t, ts.URL+"/items/events")
			b, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != c.status {
				t.Fatal(resp.Status, err, string(b))
			}
			s := string(b)
			if !strings.Contains(s, `"code":"`+c.code+`"`) || strings.Contains(s, "hunter2") || strings.Contains(s, "id: 7") {
				t.Error(s)
			}
			if c.status == 200 {
				if e := rec.reason(t); e.Reason != "error" || e.Events != 1 {
					t.Errorf("%+v", e)
				}
				if !strings.Contains(s, "data: {\"n\":1}\n\nevent: dovela.problem\ndata: {\"type\":") || !strings.HasSuffix(s, "}\n\n") {
					t.Error(s)
				}
			}
			if !strings.Contains(rec.logged(), c.log) {
				t.Error(rec.logged())
			}
		})
	}
}

// A value that cannot be encoded leaves no half event behind.
func TestServeEventsEncoding(t *testing.T) {
	rec := &records{}
	srv, err := New(App{Manifest: []byte(streamManifest), Routes: []Route{{ID: "items.watch", Method: "GET", Path: "/items/events", Handle: func(w http.ResponseWriter, r *http.Request) error {
		return ServeEvents(w, r, func(yield func(live.Event[any], error) bool) { yield(live.Event[any]{ID: "1", Data: func() {}}, nil) })
	}}}}, WithLogger(slog.New(slog.NewTextHandler(rec, nil))))
	if err != nil {
		t.Fatal(err)
	}
	w := do(srv.Handler(), "GET", "/items/events", nil)
	if b := w.Body.String(); strings.Contains(b, "id: 1") || !strings.Contains(b, "\n\nevent: dovela.problem\ndata: {") {
		t.Error(b)
	}
	if err := ServeEvents[int](w, httptest.NewRequest("GET", "/", nil), nil); err == nil {
		t.Error("served events outside of a stream")
	}
}

func TestStreamLimits(t *testing.T) {
	srv, rec := streamServer(t, forever(1), withMaxInFlight(1, 0), tune(func(s *streamSettings) { s.max, s.perClient = 3, 2 }))
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	status := func(path string, want int, code string) *http.Response {
		t.Helper()
		resp, r := open(t, ts.URL+path, "Authorization", "Bearer x")
		if resp.StatusCode != want {
			t.Fatal(resp.Status)
		}
		if code != "" {
			if b, _ := io.ReadAll(r); !strings.Contains(string(b), code) {
				t.Fatal(string(b))
			}
		} else {
			block(t, r) // it started, and left the slot of HTTP_MAX_IN_FLIGHT
		}
		return resp
	}
	first := status("/items/events", 200, "")
	status("/items/events", 200, "")
	status("/items/events", 429, "too_many_streams")
	status("/items/secret", 200, "")
	status("/items/secret", 503, "overloaded")
	if resp, _ := open(t, ts.URL+"/items"); resp.StatusCode != 200 {
		t.Error("streams hold back the other requests", resp.Status)
	}
	first.Body.Close()
	if e := rec.reason(t); e.Reason != "client" || e.Events != 1 {
		t.Errorf("%+v", e)
	}
	for {
		srv.streams.mu.Lock()
		n, clients := srv.streams.open, len(srv.streams.perClient)
		srv.streams.mu.Unlock()
		if n == 2 && clients == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	status("/items/events", 200, "")
	if strings.Contains(rec.logged(), "level=ERROR") {
		t.Error(rec.logged())
	}
}

// Streams outlive the timeouts of the other requests, over HTTP/1 and HTTP/2,
// with a heartbeat while there is nothing to send.
func TestStreamOutlivesTimeouts(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		srv, _ := streamServer(t, forever(1), tune(func(s *streamSettings) { s.heartbeat = 100 * time.Millisecond }),
			withTimeouts(requestTimeouts{Handler: 150 * time.Millisecond, Write: 200 * time.Millisecond, Read: 200 * time.Millisecond, Idle: 200 * time.Millisecond}))
		ts := httptest.NewUnstartedServer(srv.Handler())
		ts.Config = srv.httpServer(t.Context())
		ts.EnableHTTP2 = h2
		if h2 {
			ts.StartTLS()
		} else {
			ts.Start()
		}
		resp, err := ts.Client().Get(ts.URL + "/items/events")
		if err != nil {
			t.Fatal(err)
		}
		if resp.ProtoMajor == 2 != h2 {
			t.Fatal(resp.Proto)
		}
		r := bufio.NewReader(resp.Body)
		block(t, r) // retry
		if b := block(t, r); b != "data: {\"n\":0}\n" {
			t.Fatal(b)
		}
		for range 10 {
			if b := block(t, r); b != ":\n" {
				t.Fatalf("%q", b)
			}
		}
		resp.Body.Close()
		ts.Close()
	}
}

func TestStreamMaxDuration(t *testing.T) {
	srv, rec := streamServer(t, forever(1), tune(func(s *streamSettings) { s.maxDuration = 300 * time.Millisecond }))
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	_, r := open(t, ts.URL+"/items/events")
	if b, err := io.ReadAll(r); err != nil || strings.Contains(string(b), "problem") {
		t.Fatal(string(b), err)
	}
	if e := rec.reason(t); e.Reason != "max_duration" || e.Duration < 270*time.Millisecond {
		t.Errorf("%+v", e)
	}
}

// Credentials are checked while the stream lasts. Not being able to does not
// end it.
func TestStreamCredentials(t *testing.T) {
	var state atomic.Int32
	calls := make(chan struct{}, 1000)
	srv, rec := streamServer(t, forever(1), tune(func(s *streamSettings) { s.recheck = 20 * time.Millisecond }),
		WithBearer(func(context.Context, string) (Principal, error) {
			calls <- struct{}{}
			switch state.Load() {
			case 0:
				return Principal{Subject: "ana"}, nil
			case 1:
				return Principal{}, ErrAuthUnavailable
			case 2:
				panic("verifier")
			}
			return Principal{}, errors.New("expired")
		}))
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	_, r := open(t, ts.URL+"/items/secret", "Authorization", "Bearer x")
	block(t, r)
	block(t, r)
	for s := range int32(3) {
		state.Store(s)
		for range 5 {
			<-calls
		}
	}
	state.Store(3)
	if b := block(t, r); !strings.HasPrefix(b, "event: dovela.problem\n") || !strings.Contains(b, `"status":401`) || !strings.Contains(b, "invalid_token") {
		t.Error(b)
	}
	if _, err := r.ReadByte(); err != io.EOF {
		t.Error(err)
	}
	if e := rec.reason(t); e.Reason != "credentials" {
		t.Errorf("%+v", e)
	}
}

// A client that stops reading is let go, without holding the events back for
// long, and what it left waiting stays bounded.
func TestStreamSlowClient(t *testing.T) {
	var sent atomic.Int64
	srv, rec := streamServer(t, func(context.Context) (live.Events[item], error) {
		return func(yield func(live.Event[item], error) bool) {
			text := strings.Repeat("x", 8<<10)
			for yield(live.Event[item]{Data: item{Text: text}}, nil) {
				sent.Add(1)
			}
		}, nil
	}, tune(func(s *streamSettings) { s.writeTimeout = 300 * time.Millisecond }))
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	c, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = io.WriteString(c, "GET /items/events HTTP/1.1\r\nHost: x\r\n\r\n")
	if e := rec.reason(t); e.Reason != "slow" {
		t.Errorf("%+v", e)
	}
	t.Logf("%d events of 8 KiB taken before it was slow", sent.Load())
}

// A shutdown ends the streams at once: nothing waits for them.
func TestStreamShutdown(t *testing.T) {
	for _, custom := range []bool{false, true} {
		srv, rec := streamServer(t, forever(1))
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan error, 1)
		var shutdown func()
		if custom { // an http.Server of the application
			hs := &http.Server{Handler: srv.Handler()}
			go hs.Serve(l)
			shutdown = func() { done <- hs.Shutdown(context.Background()) }
		} else {
			go func() { done <- srv.Serve(ctx, l) }()
			shutdown = stop
		}
		_, r := open(t, "http://"+l.Addr().String()+"/items/events")
		block(t, r)
		block(t, r)
		start := time.Now()
		go shutdown()
		if b, err := io.ReadAll(r); err != nil || len(b) > 0 {
			t.Errorf("%q %v", b, err)
		}
		if err := <-done; err != nil || time.Since(start) > 3*time.Second {
			t.Error(err, time.Since(start))
		}
		if e := rec.reason(t); e.Reason != "shutdown" {
			t.Errorf("%+v", e)
		}
		stop()
	}
}

// Many clients of one hub, that come and go: each gets every event and nothing
// is left running.
func TestStreamsOfHub(t *testing.T) {
	const clients, events = 200, 300
	hub := live.NewHub[item](live.WithHistory(events * 2))
	defer hub.Close()
	srv, _ := streamServer(t, func(ctx context.Context) (live.Events[item], error) { return hub.Subscribe(ctx, "", "a"), nil },
		tune(func(s *streamSettings) { s.perClient = 0 }))
	ts := httptest.NewUnstartedServer(srv.Handler())
	ts.EnableHTTP2 = true
	ts.StartTLS()
	before := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for i := range clients {
		wg.Go(func() {
			tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, ForceAttemptHTTP2: i%2 == 0} //nolint:gosec // the certificate of the test
			defer tr.CloseIdleConnections()
			resp, err := (&http.Client{Transport: tr}).Get(ts.URL + "/items/events")
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			var got []string
			for sc := bufio.NewScanner(resp.Body); len(got) < events && sc.Scan(); {
				if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
					got = append(got, d)
				}
			}
			if len(got) != events || got[0] != `{"n":0}` || !slices.IsSortedFunc(got, func(a, b string) int { return len(a) - len(b) }) {
				t.Errorf("client %d got %d events", i, len(got))
			}
		})
	}
	for hub.Subscribers() < clients {
		time.Sleep(time.Millisecond)
	}
	for i := range events {
		if err := hub.Publish(t.Context(), "a", "", item{N: i}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	ts.Close()
	// A handler may still be leaving after Close: read the count under its lock,
	// and wait for it as for the goroutines.
	open := func() int {
		srv.streams.mu.Lock()
		defer srv.streams.mu.Unlock()
		return srv.streams.open
	}
	for i := 0; runtime.NumGoroutine() > before+5 || open() != 0; i++ {
		if i > 500 {
			t.Fatalf("%d goroutines, %d before, %d streams open", runtime.NumGoroutine(), before, open())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if hub.Subscribers() != 0 {
		t.Error(hub.Subscribers())
	}
}

// TestShutdownBeforeTheFirstStream: an http.Server of the application that
// shuts down while the first stream is in its handler ends it too.
func TestShutdownBeforeTheFirstStream(t *testing.T) {
	in, goOn := make(chan struct{}), make(chan struct{})
	srv, _ := streamServer(t, func(ctx context.Context) (live.Events[item], error) {
		close(in)
		<-goOn
		return func(func(live.Event[item], error) bool) { <-ctx.Done() }, nil
	})
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()
	go func() {
		if resp, err := http.Get(hs.URL + "/items/events"); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	<-in
	time.AfterFunc(100*time.Millisecond, func() { close(goOn) })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := hs.Config.Shutdown(ctx); err != nil {
		t.Error(err)
	}
}
