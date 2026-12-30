package dovela

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/live"
)

// longSubject is what an issuer that is not the main one gives: a token cannot
// be one, so it has the token "long".
var longSubject = "https://issuer.example.com/" + strings.Repeat("x", 380) + "#ana"

// byToken authenticates each token as the subject of the same text.
func byToken() Option {
	return WithBearer(func(_ context.Context, token string) (Principal, error) {
		if token == "long" {
			token = longSubject
		}
		return Principal{Subject: token}, nil
	})
}

// noSubjects fails the test unless no stream is registered.
func noSubjects(t *testing.T, srv *Server) {
	t.Helper()
	noStreams(t, srv)
	srv.streams.mu.Lock()
	defer srv.streams.mu.Unlock()
	if n := len(srv.streams.bySubject); n != 0 {
		t.Errorf("%d subjects still registered", n)
	}
}

func TestEndStreams(t *testing.T) {
	var began atomic.Int32
	srv, rec := streamServer(t, func(ctx context.Context) (live.Events[item], error) {
		began.Add(1)
		return forever(1)(ctx)
	}, byToken())
	if n := srv.EndStreams("ana"); n != 0 {
		t.Errorf("ended %d before the server serves", n)
	}
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	connect := func(subject string) *bufio.Reader {
		_, r := open(t, ts.URL+"/items/secret", "Authorization", "Bearer "+subject)
		block(t, r)
		block(t, r)
		return r
	}
	ana := []*bufio.Reader{connect("ana"), connect("ana")}
	bob, far := connect("bob"), connect("long")
	_, anonymous := open(t, ts.URL+"/items/events")
	block(t, anonymous)
	block(t, anonymous)

	for _, subject := range []string{"", "an", "Ana", "ana ", "bearer:ana", longSubject[:len(longSubject)-1], "long"} {
		if n := srv.EndStreams(subject); n != 0 {
			t.Errorf("EndStreams(%.20q) ended %d", subject, n)
		}
	}
	if n := srv.EndStreams("ana"); n != 2 {
		t.Errorf("ended %d, want 2", n)
	}
	for _, r := range ana {
		// The response ends, as a complete one and without a problem.
		if b, err := io.ReadAll(r); err != nil || len(b) > 0 {
			t.Errorf("%q %v", b, err)
		}
		if e := rec.reason(t); e.Reason != "ended" || e.Events != 1 || e.Endpoint != "items.secret" {
			t.Errorf("%+v", e)
		}
	}
	if n := srv.EndStreams("ana"); n != 0 {
		t.Errorf("ended %d again", n)
	}
	if n := srv.EndStreams(longSubject); n != 1 {
		t.Errorf("a subject of %d bytes: %d", len(longSubject), n)
	}
	_, _ = io.ReadAll(far)
	rec.reason(t)

	// It bans nobody: the client comes back, and the handler decides.
	before := began.Load()
	connect("ana")
	if began.Load() != before+1 {
		t.Error("the handler did not run again")
	}
	if n := srv.EndStreams("bob"); n != 1 {
		t.Errorf("the stream of bob: %d", n)
	}
	_, _ = io.ReadAll(bob)
	for strings.Count(rec.logged(), "stream_end=ended") < 4 {
		time.Sleep(time.Millisecond)
	}
	if strings.Contains(rec.logged(), "level=ERROR") || strings.Contains(rec.logged(), "level=WARN") {
		t.Errorf("something was logged as a failure:\n%s", rec.logged())
	}
}

// A stream that is ended while its handler still prepares it: the handler is
// not canceled, and the stream ends as soon as it starts. When the handler
// refuses, its answer is the one of the request.
func TestEndStreamsBeforeTheStart(t *testing.T) {
	for name, refuse := range map[string]bool{"starts": false, "refused": true} {
		t.Run(name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			srv, rec := streamServer(t, func(ctx context.Context) (live.Events[item], error) {
				close(entered)
				<-release
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if refuse {
					return nil, fault.Forbidden("blocked", "No.")
				}
				return forever(1)(ctx)
			}, byToken())
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				r := httptest.NewRequest("GET", "/items/secret", nil)
				r.Header.Set("Authorization", "Bearer ana")
				srv.Handler().ServeHTTP(w, r)
			}()
			<-entered
			if n := srv.EndStreams("ana"); n != 0 {
				t.Errorf("counted %d that are not open", n)
			}
			close(release)
			<-done
			if refuse {
				if w.Code != 403 || !strings.Contains(w.Body.String(), "blocked") {
					t.Errorf("%d %s", w.Code, w.Body)
				}
			} else {
				if w.Code != 200 || strings.Contains(w.Body.String(), "problem") {
					t.Errorf("%d %s", w.Code, w.Body)
				}
				if e := rec.reason(t); e.Reason != "ended" {
					t.Errorf("%+v", e)
				}
			}
			if strings.Contains(rec.logged(), "level=ERROR") {
				t.Errorf("logged as an error:\n%s", rec.logged())
			}
			noSubjects(t, srv)
		})
	}
}

// The streams of other transports end too.
func TestEndStreamsInvoked(t *testing.T) {
	srv, _ := streamServer(t, forever(1), byToken())
	k := newTaken()
	got := make(chan *Result, 1)
	go func() {
		res, err := srv.InvokeStream(t.Context(), Call{Operation: "items.secret", Transport: "test", Header: http.Header{"Authorization": {"Bearer ana"}}}, k.sink())
		if err != nil {
			t.Error(err)
		}
		got <- res
	}()
	<-k.got
	if n := srv.EndStreams("ana"); n != 1 {
		t.Errorf("ended %d", n)
	}
	if res := <-got; res == nil || res.StreamEnd != "ended" || !res.OK() {
		t.Errorf("%+v", res)
	}
	noSubjects(t, srv)
}

// A stream that already ends for another reason keeps it.
func TestEndStreamsKeepsTheReason(t *testing.T) {
	srv, rec := streamServer(t, forever(1), byToken(), tune(func(s *streamSettings) { s.maxDuration = 50 * time.Millisecond }))
	hold := make(chan struct{})
	counted := make(chan int, 1)
	go func() {
		_, _ = srv.InvokeStream(context.Background(), Call{Operation: "items.secret", Header: http.Header{"Authorization": {"Bearer ana"}}}, EventSink{
			Event: func(ctx context.Context, _ live.Event[json.RawMessage]) error { return nil },
		})
		close(hold)
	}()
	go func() {
		for {
			for _, st := range srv.streams.of("ana") {
				st.life.Lock() // before it begins it has no context
				begun := st.begun
				st.life.Unlock()
				if begun && st.ctx.Err() != nil {
					counted <- srv.EndStreams("ana")
					return
				}
			}
			select {
			case <-hold:
				counted <- 0
				return
			default:
				runtime.Gosched()
			}
		}
	}()
	if n := <-counted; n != 0 {
		t.Errorf("ended %d that were ending", n)
	}
	if e := rec.reason(t); e.Reason != "max_duration" {
		t.Errorf("%+v", e)
	}
}

// A WebSocket answers the message in progress, takes no other and closes with
// the code that says to connect again.
func TestEndStreamsSocket(t *testing.T) {
	for range 12 { // the next message and the end are ready at once: chance decides which is seen first
		endedSocket(t)
	}
}

func endedSocket(t *testing.T) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	var handled atomic.Int32
	srv, u, rec := socketServer(t, receiving(func(ctx context.Context, _ item) error {
		handled.Add(1)
		entered <- struct{}{}
		<-release
		return ctx.Err()
	}))
	c := dial(t, srv, u, "/items/secret", "Authorization", "Bearer good")
	c.in <- `{"id":"1","data":{"n":1}}`
	<-entered
	c.in <- `{"id":"2","data":{"n":2}}` // read, and waiting for its turn
	if n := srv.EndStreams("ana"); n != 1 {
		t.Errorf("ended %d", n)
	}
	close(release)
	if a := answerOf(t, c.next(t)); *a.Re != "1" || a.Event != "dovela.ok" {
		t.Errorf("%+v", a)
	}
	if code, reason := c.ended(t); code != 1001 || reason != "ended" {
		t.Errorf("%d %s", code, reason)
	}
	if e := rec.reason(t); e.Reason != "ended" || e.Messages != 1 || handled.Load() != 1 || len(c.out) != 0 {
		t.Errorf("%+v, %d handled", e, handled.Load())
	}
}

// Connections and EndStreams at the same time leave nothing behind.
func TestEndStreamsConcurrent(t *testing.T) {
	srv, rec := streamServer(t, forever(3), byToken())
	goroutines := runtime.NumGoroutine()
	subjects := []string{"ana", "bob", "eve"}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var ended, refused atomic.Int64
	for _, s := range subjects {
		wg.Go(func() {
			for {
				ended.Add(int64(srv.EndStreams(s)))
				select {
				case <-stop:
					return
				default:
					runtime.Gosched()
				}
			}
		})
	}
	var calls sync.WaitGroup
	for i := range 300 {
		calls.Go(func() {
			res, err := srv.InvokeStream(t.Context(), Call{Operation: "items.secret", Header: http.Header{"Authorization": {"Bearer " + subjects[i%3]}}}, newTaken().sink())
			if err != nil || res.Status == 200 && res.StreamEnd != "ended" {
				t.Errorf("%+v %v", res, err)
			}
			if res != nil && res.Status != 200 { // over the limit for each client
				refused.Add(1)
			}
		})
	}
	calls.Wait()
	close(stop)
	wg.Wait()
	// The rest ended before they opened, which is not counted.
	if n := ended.Load() + refused.Load(); n > 300 {
		t.Errorf("%d ended or refused, of 300", n)
	}
	noSubjects(t, srv)
	noGoroutines(t, goroutines)
	if strings.Contains(rec.logged(), "level=ERROR") {
		t.Error("logged as an error")
	}
}

// A simulation of the docs that runs as a caller is not one of its streams:
// EndStreams neither ends nor counts it.
func TestEndStreamsSimulation(t *testing.T) {
	var srv *Server
	seen := make(chan int, 1)
	srv, _, _ = socketServer(t, receiving(func(ctx context.Context, _ item) error {
		if p, _ := PrincipalFrom(ctx); p.Subject != "ana" {
			t.Errorf("the caller is %q", p.Subject)
		}
		seen <- srv.EndStreams("ana")
		return nil
	}))
	ep := srv.manifest.Endpoints[1] // items.secret
	ep.Simulable = true
	begin := func(ctx context.Context) (context.Context, func() error, error) {
		return ctx, func() error { return nil }, nil
	}
	res, err := sim.Run(t.Context(), srv.Handler(), begin, &ep, sim.Request{Body: []byte(`{"n":7}`), As: &sim.As{Subject: "ana"}})
	if err != nil || res.Status != http.StatusSwitchingProtocols {
		t.Fatalf("%+v %v", res, err)
	}
	if n := <-seen; n != 0 {
		t.Errorf("ended %d", n)
	}
}
