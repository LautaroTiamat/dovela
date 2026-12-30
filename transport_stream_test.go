package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/live"
)

// taken is a sink that writes down what it gets.
type taken struct {
	mu     sync.Mutex
	header http.Header
	list   []string
	got    chan struct{} // one for each event
}

func newTaken() *taken { return &taken{got: make(chan struct{}, 10000)} }

func (k *taken) sink() EventSink {
	return EventSink{
		Start: func(h http.Header) error {
			k.mu.Lock()
			defer k.mu.Unlock()
			if k.header != nil || len(k.list) > 0 {
				return errors.New("Start came late or twice")
			}
			k.header = h
			return nil
		},
		Event: func(_ context.Context, e live.Event[json.RawMessage]) error {
			k.mu.Lock()
			k.list = append(k.list, fmt.Sprintf("%d %q %q %s", e.Kind, e.ID, e.Name, []byte(e.Data)))
			k.mu.Unlock()
			k.got <- struct{}{}
			return nil
		},
	}
}

func (k *taken) events() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return strings.Join(k.list, "\n")
}

// noStreams waits until no stream holds a place.
func noStreams(t *testing.T, srv *Server) {
	t.Helper()
	for i := 0; ; i++ {
		srv.streams.mu.Lock()
		n := srv.streams.open + len(srv.streams.perClient)
		srv.streams.mu.Unlock()
		srv.invoked.mu.Lock()
		n += srv.invoked.open + len(srv.invoked.running)
		srv.invoked.mu.Unlock()
		if n == 0 {
			return
		}
		if i > 500 {
			t.Fatalf("%d places of streams still taken", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func noGoroutines(t *testing.T, before int) {
	t.Helper()
	for i := 0; runtime.NumGoroutine() > before; i++ {
		if i > 500 {
			buf := make([]byte, 1<<20)
			t.Fatalf("%d goroutines, %d before\n%s", runtime.NumGoroutine(), before, buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func yields(events ...live.Event[item]) watch {
	return func(context.Context) (live.Events[item], error) {
		return func(yield func(live.Event[item], error) bool) {
			for _, e := range events {
				if !yield(e, nil) {
					return
				}
			}
		}, nil
	}
}

func TestInvokeStream(t *testing.T) {
	srv, rec := streamServer(t, yields(
		live.Event[item]{ID: "a-1", Kind: live.Position},
		live.Event[item]{ID: "a-2", Name: "sold", Data: item{N: 1, Text: "two\nlines\r\u2028 <b>"}},
		live.Event[item]{Kind: live.Reset},
		live.Event[item]{ID: "a-3", Kind: live.Reset},
		live.Event[item]{Kind: live.Position},
		live.Event[item]{Data: item{N: 2}},
	))
	k := newTaken()
	res, err := srv.InvokeStream(t.Context(), Call{Operation: "items.watch", Transport: "test", Header: http.Header{"X-Request-Id": {"r-1"}}}, k.sink())
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		`1 "a-1" "" `,
		`0 "a-2" "sold" {"n":1,"text":"two\nlines\r\u2028 \u003cb\u003e"}`,
		`2 "" "" `,
		`2 "a-3" "" `,
		`1 "" "" `,
		`0 "" "" {"n":2}`,
	}, "\n")
	if got := k.events(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if !res.OK() || res.Status != 200 || res.StreamEnd != "done" || res.Body != nil || res.Problem() != nil {
		t.Errorf("%+v", res)
	}
	for name, h := range map[string]http.Header{"Start": k.header, "Result": res.Header} {
		if h.Get("X-Request-Id") != "r-1" || h.Get("Cache-Control") != "no-store" || h.Get("Content-Type")+h.Get("X-Accel-Buffering")+h.Get("Content-Length") != "" {
			t.Errorf("%s: %v", name, h)
		}
	}
	if e := rec.reason(t); e.Reason != "done" || e.Events != 2 || e.Endpoint != "items.watch" {
		t.Errorf("%+v", e)
	}
	// Once, as any request.
	log := rec.logged()
	if strings.Count(log, "msg=request") != 1 || !strings.Contains(log, "events=2 stream_end=done transport=test") {
		t.Error(log)
	}
	if got := strings.Join(rec.events, ";"); got != "start items.watch /items/events;end;request " {
		t.Error(got)
	}
	noStreams(t, srv)

	// Start is optional, and a stream without events is one.
	srv, _ = streamServer(t, yields())
	res, err = srv.InvokeStream(t.Context(), Call{Operation: "items.watch"}, EventSink{Event: k.sink().Event})
	if err != nil || res.StreamEnd != "done" || k.events() != want {
		t.Error(res, err)
	}
}

func TestInvokeStreamHeartbeat(t *testing.T) {
	srv, _ := streamServer(t, forever(1), tune(func(s *streamSettings) { s.heartbeat = 20 * time.Millisecond }),
		withTimeouts(requestTimeouts{Handler: 50 * time.Millisecond, Write: 60 * time.Millisecond, Read: 60 * time.Millisecond}))
	k := newTaken()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan *Result, 1)
	go func() {
		res, _ := srv.InvokeStream(ctx, Call{Operation: "items.watch"}, k.sink())
		done <- res
	}()
	for range 6 {
		<-k.got
	}
	cancel()
	if res := <-done; res.StreamEnd != "client" {
		t.Errorf("%+v", res)
	}
	if got := k.events(); !strings.HasPrefix(got, "0 \"\" \"\" {\"n\":0}\n1 \"\" \"\" \n1 \"\" \"\" ") {
		t.Error(got)
	}
}

// Each way in which a stream ends: what the caller, the observers and the
// access log say, and that nothing is left behind.
func TestInvokeStreamEnds(t *testing.T) {
	one := live.Event[item]{Data: item{N: 1}}
	fails := func(err error) watch {
		return func(context.Context) (live.Events[item], error) {
			return func(yield func(live.Event[item], error) bool) { _ = yield(one, nil) && yield(one, err) }, nil
		}
	}
	busy := fault.Unavailable("feed_down", "The feed is down.").WithRetryAfter(1500*time.Millisecond).WithExtension("legacy_code", "17")
	takes := func(context.Context, live.Event[json.RawMessage]) error { return nil }
	var revoked atomic.Bool
	for name, c := range map[string]struct {
		f       watch
		op      string
		tune    func(*streamSettings)
		start   func(http.Header) error
		event   func(ctx context.Context, e live.Event[json.RawMessage]) error
		during  func(srv *Server, cancel context.CancelFunc) // once an event was taken
		reason  string
		status  int
		code    string
		log     string
		sinkErr bool // the first event is never taken
	}{
		"done":                       {f: yields(one), event: takes, reason: "done", status: 200},
		"error":                      {f: fails(busy), event: takes, reason: "error", status: 503, code: "feed_down"},
		"an error that is internal":  {f: fails(errors.New("password is hunter2")), event: takes, reason: "error", status: 500, code: "internal_error", log: "hunter2"},
		"an event that is not valid": {f: yields(one, live.Event[item]{Name: "dovela.problem"}), event: takes, reason: "error", status: 500, code: "internal_error", log: "invalid event"},
		"a panic of the events": {f: func(context.Context) (live.Events[item], error) {
			return func(yield func(live.Event[item], error) bool) { yield(one, nil); panic("kaboom") }, nil
		}, event: takes, reason: "error", status: 500, code: "internal_error", log: "kaboom"},
		"credentials": {f: forever(1), op: "items.secret", tune: func(s *streamSettings) { s.recheck = 10 * time.Millisecond }, event: takes,
			during: func(*Server, context.CancelFunc) { revoked.Store(true) }, reason: "credentials", status: 401, code: "invalid_token"},
		"max_duration": {f: forever(1), tune: func(s *streamSettings) { s.maxDuration = 50 * time.Millisecond }, event: takes, reason: "max_duration", status: 200},
		"shutdown": {f: forever(1), event: takes, during: func(srv *Server, _ context.CancelFunc) { _ = srv.shutdownTransports(context.Background()) },
			reason: "shutdown", status: 200},
		"the caller leaves": {f: forever(1), event: takes, during: func(_ *Server, cancel context.CancelFunc) { cancel() }, reason: "client", status: 200},
		"a slow sink": {f: forever(1), tune: func(s *streamSettings) { s.writeTimeout = 50 * time.Millisecond },
			event: func(ctx context.Context, _ live.Event[json.RawMessage]) error { <-ctx.Done(); return ctx.Err() }, reason: "slow", status: 200},
		"a slow sink that says nothing": {f: forever(1), tune: func(s *streamSettings) { s.writeTimeout = 50 * time.Millisecond },
			event: func(ctx context.Context, _ live.Event[json.RawMessage]) error { <-ctx.Done(); return nil }, reason: "slow", status: 200},
		"a slow sink at the last event": {f: yields(one), tune: func(s *streamSettings) { s.writeTimeout = 50 * time.Millisecond },
			event: func(ctx context.Context, _ live.Event[json.RawMessage]) error { <-ctx.Done(); return nil }, reason: "slow", status: 200},
		"the sink fails": {f: forever(1), event: func(context.Context, live.Event[json.RawMessage]) error { return errors.New("gone") }, reason: "client", status: 200},
		"the sink fails for a fault": {f: forever(1), event: func(context.Context, live.Event[json.RawMessage]) error { return fmt.Errorf("sink: %w", busy) },
			reason: "error", status: 503, code: "feed_down", log: "status=503 error="},
		"the sink fails for a fault at the last event": {f: yields(one), event: func(context.Context, live.Event[json.RawMessage]) error { return busy },
			reason: "error", status: 503, code: "feed_down", log: "status=503 error="},
		// Not "done": the caller did not take everything.
		"the sink fails at the last event":  {f: yields(one), event: func(context.Context, live.Event[json.RawMessage]) error { return errors.New("gone") }, reason: "client", status: 200},
		"Start fails":                       {f: forever(1), start: func(http.Header) error { return errors.New("gone") }, event: takes, reason: "client", status: 200, sinkErr: true},
		"Start fails, without events":       {f: yields(), start: func(http.Header) error { return errors.New("gone") }, event: takes, reason: "client", status: 200, sinkErr: true},
		"the sink panics":                   {f: forever(1), event: func(context.Context, live.Event[json.RawMessage]) error { panic("sinkhole") }, reason: "error", status: 500, code: "internal_error", log: "sinkhole"},
		"the sink panics at the last event": {f: yields(one), event: func(context.Context, live.Event[json.RawMessage]) error { panic("sinkhole") }, reason: "error", status: 500, code: "internal_error", log: "sinkhole"},
		"Start panics":                      {f: yields(one), start: func(http.Header) error { panic("sinkhole") }, event: takes, reason: "error", status: 500, code: "internal_error", log: "sinkhole", sinkErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			revoked.Store(false)
			opts := []Option{WithBearer(func(context.Context, string) (Principal, error) {
				if revoked.Load() {
					return Principal{}, errors.New("expired")
				}
				return Principal{Subject: "ana"}, nil
			})}
			if c.tune != nil {
				opts = append(opts, tune(c.tune))
			}
			srv, rec := streamServer(t, c.f, opts...)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			before := runtime.NumGoroutine()
			var taken atomic.Int64
			sink := EventSink{Start: c.start, Event: func(ctx context.Context, e live.Event[json.RawMessage]) error {
				if taken.Add(1) == 1 && c.during != nil {
					time.AfterFunc(time.Millisecond, func() { c.during(srv, cancel) })
				}
				return c.event(ctx, e)
			}}
			op := c.op
			if op == "" {
				op = "items.watch"
			}
			res, err := srv.InvokeStream(ctx, Call{Operation: op, Transport: "test", Header: http.Header{"Authorization": {"Bearer x"}}}, sink)
			if err != nil {
				t.Fatal(err)
			}
			if res.StreamEnd != c.reason || res.Status != c.status || res.OK() != (c.code == "") {
				t.Errorf("%q, status %d; want %q, %d", res.StreamEnd, res.Status, c.reason, c.status)
			}
			p := res.Problem()
			if c.code == "" {
				if p != nil || res.Body != nil {
					t.Errorf("%+v %s", p, res.Body)
				}
			} else if p == nil || p.Code != c.code || p.Status != c.status || p.RequestID == "" || p.RequestID != res.Header.Get("X-Request-Id") || strings.Contains(string(res.Body), "hunter2") {
				t.Errorf("%+v %s", p, res.Body)
			}
			if name == "error" && (p.RetryAfter != 2*time.Second || p.Extensions["legacy_code"] != "17") {
				t.Errorf("%+v", p)
			}
			if (taken.Load() == 0) != c.sinkErr {
				t.Errorf("%d events taken", taken.Load())
			}
			if e := rec.reason(t); e.Reason != c.reason {
				t.Errorf("the observer says %+v", e)
			}
			log := rec.logged()
			if strings.Count(log, "msg=request") != 1 || !strings.Contains(log, "stream_end="+c.reason+" transport=test") || !strings.Contains(log, c.log) {
				t.Error(log)
			}
			noStreams(t, srv)
			noGoroutines(t, before)
		})
	}
}

// What a server does wrong around the stream is not a success either.
func TestInvokeStreamObserverPanics(t *testing.T) {
	srv, _ := streamServer(t, yields(live.Event[item]{}), WithObserver(Observer{StreamStart: func(context.Context, StreamEvent) { panic("observer") }}))
	res, err := srv.InvokeStream(t.Context(), Call{Operation: "items.watch"}, newTaken().sink())
	if err != nil || res.OK() || res.StreamEnd != "error" || res.Problem().Code != "internal_error" {
		t.Errorf("%+v %v", res, err)
	}
	noStreams(t, srv)
}

// A stream that does not start is the result that Invoke would give.
func TestInvokeStreamBeforeStart(t *testing.T) {
	never := EventSink{Start: func(http.Header) error { t.Error("Start was called"); return nil },
		Event: func(context.Context, live.Event[json.RawMessage]) error { t.Error("Event was called"); return nil }}
	check := func(srv *Server, op string, ctx context.Context, status int, code string) *Result {
		t.Helper()
		res, err := srv.InvokeStream(ctx, Call{Operation: op, RemoteAddr: "192.0.2.1:1"}, never)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != status || res.StreamEnd != "" || res.OK() || code != "" && res.Problem().Code != code {
			t.Errorf("%+v %s; want %d %s", res, res.Body, status, code)
		}
		return res
	}
	srv, _ := streamServer(t, forever(1))
	check(srv, "items.secret", t.Context(), 401, "invalid_token")

	invalid := fault.Invalid("invalid_input", "No.")
	srv, _ = streamServer(t, func(context.Context) (live.Events[item], error) { return nil, invalid })
	check(srv, "items.watch", t.Context(), 400, "invalid_input")

	srv, _ = streamServer(t, func(ctx context.Context) (live.Events[item], error) { <-ctx.Done(); return nil, ctx.Err() },
		withTimeouts(requestTimeouts{Handler: 20 * time.Millisecond}))
	check(srv, "items.watch", t.Context(), 503, "timeout")
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	check(srv, "items.watch", gone, 499, "")

	srv, _ = streamServer(t, forever(1), withRateLimit(0.001, 1))
	res, err := srv.InvokeStream(gone, Call{Operation: "items.watch", RemoteAddr: "192.0.2.1:1"}, EventSink{Event: never.Event})
	if err != nil || res.Status != 499 {
		t.Error(res, err)
	}
	if res := check(srv, "items.watch", t.Context(), 429, "rate_limited"); res.Problem().RetryAfter <= 0 {
		t.Errorf("%+v", res)
	}
	noStreams(t, srv)
}

func TestInvokeStreamRefusals(t *testing.T) {
	event := func(context.Context, live.Event[json.RawMessage]) error { t.Error("an event"); return nil }
	srv, _ := streamServer(t, forever(1))
	sock, _, _ := socketServer(t, nil)
	upload, err := New(App{Manifest: []byte(`{"schema": 1, "generator": "dovela test", "app": {"name": "Files", "version": "1.0.0", "module": "example.com/files"}, "endpoints": [
	    {"id": "files.follow", "method": "POST", "path": "/files", "summary": "Follows a file.", "security": "none", "status": 200, "stream": true, "upload_types": ["text/csv"]}
	  ]}`), Routes: []Route{{ID: "files.follow", Method: "POST", Path: "/files", Security: "none", Handle: func(http.ResponseWriter, *http.Request) error {
		t.Error("the handler ran")
		return nil
	}}}}, WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		srv  *Server
		op   string
		sink EventSink
		is   error
		text string
	}{
		"unknown":      {srv, "items.none", EventSink{Event: event}, ErrUnknownOperation, "items.none"},
		"not a stream": {srv, "items.list", EventSink{Event: event}, nil, "operation items.list is not a stream of events"},
		"a WebSocket":  {sock, "items.desk", EventSink{Event: event}, ErrStreamOperation, "WebSocket"},
		"an upload":    {upload, "files.follow", EventSink{Event: event}, ErrUploadOperation, "files.follow"},
		"no sink":      {srv, "items.watch", EventSink{}, nil, "EventSink.Event"},
	} {
		res, err := c.srv.InvokeStream(t.Context(), Call{Operation: c.op}, c.sink)
		if res != nil || err == nil || c.is != nil && !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.text) {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
	if _, err := srv.Invoke(t.Context(), Call{Operation: "items.watch"}); !errors.Is(err, ErrStreamOperation) {
		t.Error(err)
	}
}

// Parameters, the headers and the body of a POST reach the handler as in
// Invoke, and the format of the stream is told by the server alone.
func TestInvokeStreamInput(t *testing.T) {
	const manifest = `{"schema": 1, "generator": "dovela test", "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"},
	  "endpoints": [
	    {"id": "items.follow", "method": "POST", "path": "/items/{id}/follow", "summary": "Follows.", "security": "none", "status": 200, "stream": true,
	     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}, {"name": "Last-Event-ID", "in": "header", "field": "L", "schema": {"type": "string"}}],
	     "body": {"name": "B", "schema": {"type": "object"}}},
	    {"id": "items.odd", "method": "GET", "path": "/items/odd", "summary": "Does not stream.", "security": "none", "status": 200, "stream": true}
	  ]}`
	srv, err := New(App{Manifest: []byte(manifest), Routes: []Route{
		{ID: "items.follow", Method: "POST", Path: "/items/{id}/follow", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			b, _ := io.ReadAll(r.Body)
			return ServeEvents(w, r, live.Events[string](func(yield func(live.Event[string], error) bool) {
				yield(live.Event[string]{Data: r.PathValue("id") + " " + r.Header.Get("Last-Event-ID") + " " + string(b) + " " + r.URL.RawQuery}, nil)
			}))
		}},
		{ID: "items.odd", Method: "GET", Path: "/items/odd", Security: "none", Handle: func(w http.ResponseWriter, _ *http.Request) error {
			_, err := io.WriteString(w, "[]")
			return err
		}},
	}}, WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	k := newTaken()
	res, err := srv.InvokeStream(t.Context(), Call{Operation: "items.follow", Path: map[string]string{"id": "a/b"}, Query: map[string][]string{"q": {"1"}},
		Header: http.Header{"Last-Event-Id": {"e-9"}}, Body: []byte(`{"n":1}`)}, k.sink())
	if err != nil || res.StreamEnd != "done" || k.events() != `0 "" "" "a/b e-9 {\"n\":1} q=1"` {
		t.Errorf("%+v %v %s", res, err, k.events())
	}
	if _, err := srv.InvokeStream(t.Context(), Call{Operation: "items.follow"}, k.sink()); err == nil || !strings.Contains(err.Error(), `path parameter "id"`) {
		t.Error(err)
	}
	k = newTaken()
	res, err = srv.InvokeStream(t.Context(), Call{Operation: "items.odd"}, k.sink())
	if err != nil || res.StreamEnd != "" || string(res.Body) != "[]" || k.header != nil {
		t.Errorf("%+v %v", res, err)
	}
}

// openStream starts a stream that lasts until cancel, and returns once it has
// sent its first event; otherwise it returns its result.
func openInvokeStream(t *testing.T, srv *Server, c Call) (cancel func() *Result, refused *Result) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	k, done := newTaken(), make(chan *Result, 1)
	go func() {
		res, err := srv.InvokeStream(ctx, c, k.sink())
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	select {
	case <-k.got:
		return func() *Result { stop(); return <-done }, nil
	case res := <-done:
		stop()
		return nil, res
	}
}

// The streams of InvokeStream and the ones over HTTP take the same places, in
// all and of each client.
func TestInvokeStreamLimits(t *testing.T) {
	srv, _ := streamServer(t, forever(1), withMaxInFlight(1, 0), tune(func(s *streamSettings) { s.max, s.perClient = 3, 2 }))
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	anonymous := Call{Operation: "items.watch", RemoteAddr: "127.0.0.1:7"}
	ana := Call{Operation: "items.secret", Header: http.Header{"Authorization": {"Bearer x"}}}

	resp, r := open(t, ts.URL+"/items/events")
	block(t, r)
	first, _ := openInvokeStream(t, srv, anonymous)
	if first == nil {
		t.Fatal("the second stream of the client was refused")
	}
	if _, res := openInvokeStream(t, srv, anonymous); res == nil || res.Status != 429 || res.Problem().Code != "too_many_streams" {
		t.Errorf("%+v", res)
	}
	if resp, _ := open(t, ts.URL+"/items/events"); resp.StatusCode != 429 {
		t.Error(resp.Status)
	}
	second, _ := openInvokeStream(t, srv, ana)
	if second == nil {
		t.Fatal("the stream of another client was refused")
	}
	if _, res := openInvokeStream(t, srv, ana); res == nil || res.Status != 503 || res.Problem().Code != "overloaded" {
		t.Errorf("%+v", res)
	}
	if resp, _ := open(t, ts.URL+"/items"); resp.StatusCode != 200 {
		t.Error("streams hold back the other requests", resp.Status)
	}
	first()
	if third, res := openInvokeStream(t, srv, ana); third == nil {
		t.Errorf("a place that was left is not given: %+v", res)
	} else {
		third()
	}
	second()
	resp.Body.Close()
	noStreams(t, srv)
}

// With HTTP_MAX_STREAMS=0 the streams of invocations have a limit of their
// own, which the ones over HTTP neither have nor take.
func TestInvokeStreamCapWithoutMaxStreams(t *testing.T) {
	srv, _ := streamServer(t, forever(1), tune(func(s *streamSettings) { s.max, s.perClient = 0, 0 }))
	if srv.invoked.limit != 0 || maxInvokedStreams != 1000 {
		t.Error("the limit is not the documented one")
	}
	srv.invoked.limit = 2
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	for range 3 {
		_, r := open(t, ts.URL+"/items/events")
		block(t, r)
	}
	c := Call{Operation: "items.watch"}
	a, _ := openInvokeStream(t, srv, c)
	b, _ := openInvokeStream(t, srv, c)
	if a == nil || b == nil {
		t.Fatal("refused under the limit")
	}
	if _, res := openInvokeStream(t, srv, c); res == nil || res.Status != 503 || res.Problem().Code != "overloaded" {
		t.Errorf("%+v", res)
	}
	_, r := open(t, ts.URL+"/items/events")
	block(t, r)
	a()
	if a, _ = openInvokeStream(t, srv, c); a == nil {
		t.Fatal("a place that was left is not given")
	}
	a()
	b()
	srv.invoked.mu.Lock()
	defer srv.invoked.mu.Unlock()
	if srv.invoked.open != 0 {
		t.Error(srv.invoked.open)
	}
}

// The server that stops ends the invoked streams, with transports or without
// them, and a stream that starts afterwards ends at once.
func TestInvokeStreamServerStops(t *testing.T) {
	for _, transports := range []bool{false, true} {
		opts := []Option{}
		if transports {
			opts = append(opts, WithTransport(newFakeTransport()))
		}
		srv, rec := streamServer(t, forever(1), opts...)
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		served := make(chan error, 1)
		go func() { served <- srv.Serve(ctx, l) }()
		k, done := newTaken(), make(chan *Result, 1)
		go func() {
			res, _ := srv.InvokeStream(t.Context(), Call{Operation: "items.watch"}, k.sink())
			done <- res
		}()
		<-k.got
		resp, err := http.Get("http://" + l.Addr().String() + "/items") // it serves
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		stop()
		if res := <-done; res.StreamEnd != "shutdown" || !res.OK() {
			t.Errorf("%+v", res)
		}
		if err := <-served; err != nil {
			t.Error(err)
		}
		if e := rec.reason(t); e.Reason != "shutdown" {
			t.Errorf("%+v", e)
		}
		if res, err := srv.InvokeStream(t.Context(), Call{Operation: "items.watch"}, newTaken().sink()); err != nil || res.StreamEnd != "shutdown" {
			t.Errorf("%+v %v", res, err)
		}
	}
}

// Events that come faster than the sink takes them wait for it, and what waits
// is bounded.
func TestInvokeStreamBackpressure(t *testing.T) {
	const events, size = 400, 8 << 10
	var sent, took atomic.Int64
	srv, _ := streamServer(t, func(context.Context) (live.Events[item], error) {
		return func(yield func(live.Event[item], error) bool) {
			text := strings.Repeat("x", size)
			for i := range events {
				if !yield(live.Event[item]{Data: item{N: i, Text: text}}, nil) {
					return
				}
				if ahead := sent.Add(1) - took.Load(); ahead > 2*(defaultPendingBytes/size+2) {
					t.Errorf("%d events wait", ahead)
				}
			}
		}, nil
	})
	next := 0
	res, err := srv.InvokeStream(t.Context(), Call{Operation: "items.watch"}, EventSink{Event: func(_ context.Context, e live.Event[json.RawMessage]) error {
		if !bytes.HasPrefix(e.Data, fmt.Appendf(nil, `{"n":%d,`, next)) {
			return fmt.Errorf("event %d is %.20s", next, e.Data)
		}
		next++
		if next%20 == 0 {
			time.Sleep(time.Millisecond)
		}
		took.Add(1)
		return nil
	}})
	if err != nil || res.StreamEnd != "done" || next != events {
		t.Errorf("%+v %v after %d events", res, err, next)
	}
}

func TestParseEventBlock(t *testing.T) {
	for in, want := range map[string]string{
		"\n":             `true 1 "" "" `,
		":\n\n":          `true 1 "" "" `,
		"id: 7\n\n":      `true 1 "7" "" `,
		"id:  7\n\n":     `true 1 " 7" "" `,
		"data: null\n\n": `true 0 "" "" null`,
		"id: 7\nevent: a: b\ndata: {}\n\nid: 8\n\n":  `true 0 "7" "a: b" {}`,
		"id: 7\nevent: dovela.reset\ndata: null\n\n": `true 2 "7" "" `,
		"event: dovela.problem\ndata: {\"a\":1}\n\n": `false`,
		"retry: 1500\n\n":        `false`,
		"":                       "error",
		"data: 1":                "error",
		"data: 1\n":              "error",
		"event: a\n\n":           "error",
		"data: 1\ndata: 2\n\n":   "error",
		"data: 1\nid: 7\n\n":     "error",
		"data: 1\nevent: a\n\n":  "error",
		"id: 7\nid: 8\n\n":       "error",
		":\nid: 7\n\n":           "error",
		"retry: 1\ndata: 7\n\n":  "error",
		"retry: 1\nevent: a\n\n": "error",
		"foo: 1\n\n":             "error",
		"data:1\n\n":             "error",
	} {
		e, ok, _, err := parseEventBlock([]byte(in))
		got := "error"
		if err == nil {
			got = fmt.Sprint(ok)
			if ok {
				got = fmt.Sprintf("%v %d %q %q %s", ok, e.Kind, e.ID, e.Name, []byte(e.Data))
			}
		}
		if got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}

// What waits for the sink when the call ends still reaches it, as what waits
// for the client does over HTTP.
func TestInvokeStreamPendingAtTheEnd(t *testing.T) {
	const events = 5
	left := make(chan struct{})
	srv, _ := streamServer(t, func(ctx context.Context) (live.Events[item], error) {
		return func(yield func(live.Event[item], error) bool) {
			for i := range events {
				if !yield(live.Event[item]{Data: item{N: i}}, nil) {
					return
				}
			}
			close(left)
			<-ctx.Done()
		}, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n := 0
	res, err := srv.InvokeStream(ctx, Call{Operation: "items.watch"}, EventSink{Event: func(ectx context.Context, e live.Event[json.RawMessage]) error {
		if n == 0 {
			<-left
			cancel()
		}
		if string(e.Data) != fmt.Sprintf(`{"n":%d}`, n) || ectx.Err() == nil {
			t.Errorf("event %d: %s, %v", n, e.Data, ectx.Err())
		}
		n++
		return nil
	}})
	if err != nil || n != events || res.StreamEnd != "client" {
		t.Errorf("%d events, %+v, %v", n, res, err)
	}
}

// What net/http refuses before a request gets to the server, InvokeStream
// refuses too: a stream would hold it for as long as it is open.
func TestInvokeStreamRequestLimits(t *testing.T) {
	const max = 32 << 10
	srv, _ := streamServer(t, forever(1))
	header := func(v string) Call { return Call{Operation: "items.watch", Header: http.Header{"Last-Event-Id": {v}}} }
	for name, c := range map[string]struct {
		call   Call
		status int
		code   string
		detail string
	}{
		"a large header":   {header(strings.Repeat("x", max+headerSlack)), 431, "headers_too_large", ""},
		"a large query":    {Call{Operation: "items.watch", Query: map[string][]string{"q": {strings.Repeat("x", max+headerSlack)}}}, 431, "headers_too_large", ""},
		"large together":   {Call{Operation: "items.watch", Query: map[string][]string{"q": {strings.Repeat("x", max/2+headerSlack)}}, Header: header(strings.Repeat("x", max/2)).Header}, 431, "headers_too_large", ""},
		"many headers":     {Call{Operation: "items.watch", Header: http.Header{"X-A": make([]string, max/4)}}, 431, "headers_too_large", ""},
		"within the limit": {header(strings.Repeat("x", max)), 200, "", ""},
		"a line break":     {header("a\r\nid: 9"), 400, "invalid_input", "Last-Event-Id"},
		"a zero":           {header("a\x00"), 400, "invalid_input", "Last-Event-Id"},
		"a delete":         {header("a\x7f"), 400, "invalid_input", "Last-Event-Id"},
		"a tab":            {header("a\tñ"), 200, "", ""},
	} {
		stop, res := openInvokeStream(t, srv, c.call)
		if c.status == 200 {
			if res != nil {
				t.Errorf("%s: %+v", name, res)
				continue
			}
			stop()
			continue
		}
		if res == nil {
			t.Errorf("%s: a stream", name)
			stop()
			continue
		}
		if p := res.Problem(); res.Status != c.status || p.Code != c.code || p.RequestID == "" || !strings.Contains(p.Detail, c.detail) || strings.Contains(p.Detail, "id: 9") {
			t.Errorf("%s: %d %+v", name, res.Status, p)
		}
	}
	noStreams(t, srv)
	// Invoke takes what it took.
	for _, v := range []string{strings.Repeat("x", 2*max), "a\r\nb"} {
		if res, err := srv.Invoke(t.Context(), Call{Operation: "items.list", Header: http.Header{"Last-Event-Id": {v}}}); err != nil || res.Status != 200 {
			t.Errorf("%+v %v", res, err)
		}
	}
}

// bodyServer has a stream that takes a body, which read may read.
func bodyServer(t *testing.T, read func(*http.Request)) *Server {
	t.Helper()
	srv, err := New(App{Manifest: []byte(`{"schema": 1, "generator": "dovela test", "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"}, "endpoints": [
	    {"id": "items.pick", "method": "POST", "path": "/pick", "summary": "Follows.", "security": "none", "status": 200, "stream": true, "body": {"name": "B", "schema": {"type": "object"}}}
	  ]}`), Routes: []Route{{ID: "items.pick", Method: "POST", Path: "/pick", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
		read(r)
		return ServeEvents(w, r, live.Events[int](func(yield func(live.Event[int], error) bool) {
			yield(live.Event[int]{}, nil)
			<-r.Context().Done()
			read(r) // it may still
		}))
	}}}}, WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// The body of an open stream is not in memory once it was read. One that was
// not read is, and is counted.
func TestInvokeStreamBodyMemory(t *testing.T) {
	const streams, size = 30, 1 << 20
	heap := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	body := func() Call { return Call{Operation: "items.pick", Body: bytes.Repeat([]byte(" "), size)} }

	srv := bodyServer(t, func(r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) })
	srv.bodies = newBodyBudget(streams * size)
	before := heap()
	var stops []func() *Result
	for range streams {
		stop, res := openInvokeStream(t, srv, body())
		if res != nil {
			t.Fatalf("%+v", res)
		}
		stops = append(stops, stop)
	}
	if grown := heap() - before; grown > streams*size/4 {
		t.Errorf("%d streams whose body was read hold %d KiB", streams, grown>>10)
	}
	for _, stop := range stops {
		stop()
	}

	var late atomic.Int64
	srv = bodyServer(t, func(r *http.Request) {
		if r.Context().Err() != nil {
			n, _ := io.Copy(io.Discard, r.Body)
			late.Add(n)
		}
	})
	srv.bodies = newBodyBudget(2 * size)
	srv.settings.queueTimeout = 0
	one, res1 := openInvokeStream(t, srv, body())
	two, res2 := openInvokeStream(t, srv, body())
	if res1 != nil || res2 != nil {
		t.Fatal(res1, res2)
	}
	if srv.bodies.used != 2*size {
		t.Errorf("%d bytes counted", srv.bodies.used)
	}
	if _, res := openInvokeStream(t, srv, body()); res == nil || res.Status != 503 || res.Problem().Code != "overloaded" {
		t.Errorf("over the budget: %+v", res)
	}
	one()
	two()
	if srv.bodies.used != 0 || late.Load() != 2*size {
		t.Errorf("%d bytes still counted, %d read late", srv.bodies.used, late.Load())
	}
	noStreams(t, srv)
}
