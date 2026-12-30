package dovela

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

func TestClientGauge(t *testing.T) {
	t.Parallel()
	g := newClientGauge()
	if g.size() != 0 {
		t.Fatalf("a new gauge holds %d keys", g.size())
	}
	for i := range 3 {
		if !g.enter("bearer:alice", 3) {
			t.Fatalf("enter %d refused under the cap", i+1)
		}
	}
	if g.enter("bearer:alice", 3) {
		t.Error("a fourth enter with a cap of three")
	}
	if !g.enter("bearer:bob", 1) || g.enter("bearer:bob", 1) {
		t.Error("another key does not have its own count")
	}
	if g.size() != 2 {
		t.Errorf("the gauge holds %d keys, want 2", g.size())
	}
	// A refused enter counted nothing: one leave makes room for one.
	g.leave("bearer:alice")
	if !g.enter("bearer:alice", 3) || g.enter("bearer:alice", 3) {
		t.Error("a leave does not make room for exactly one")
	}
	// A lower cap applies to what is held already.
	if g.enter("bearer:alice", 2) {
		t.Error("entered over a lower cap")
	}
	for range 3 {
		g.leave("bearer:alice")
	}
	g.leave("bearer:bob")
	if g.size() != 0 {
		t.Errorf("an idle gauge holds %d keys", g.size())
	}
	// A leave without its enter does not go under zero, nor keep the key.
	g.leave("bearer:nobody")
	if g.size() != 0 || !g.enter("bearer:nobody", 1) || g.enter("bearer:nobody", 1) {
		t.Error("a stray leave changed the count")
	}
	g.leave("bearer:nobody")
	if g.enter("ip:203.0.113.7", 0) || g.size() != 0 {
		t.Error("entered with a cap of zero")
	}
}

// Many requests of many clients at once: no client ever holds more than the
// cap, and the gauge is empty when they are done.
func TestClientGaugeConcurrent(t *testing.T) {
	t.Parallel()
	const (
		clients = 8
		workers = 64
		max     = 3
	)
	g := newClientGauge()
	var held [clients]atomic.Int32
	var over, entered atomic.Int64
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			c := w % clients
			key := "caller:" + strconv.Itoa(c)
			for range 2000 {
				if !g.enter(key, max) {
					continue
				}
				entered.Add(1)
				if held[c].Add(1) > max {
					over.Add(1)
				}
				held[c].Add(-1)
				g.leave(key)
			}
		})
	}
	wg.Wait()
	if over.Load() != 0 {
		t.Errorf("a client held more than its cap %d times", over.Load())
	}
	if entered.Load() == 0 {
		t.Error("nothing entered")
	}
	if g.size() != 0 {
		t.Errorf("the gauge holds %d keys after the work", g.size())
	}
}

// holding are endpoints that hold their requests: "slow" (with an API key)
// and "open" (public) wait until released, "boom" panics, and "fast" and
// "free" answer at once.
type holding struct {
	entered chan struct{} // one per request that is held
	release chan struct{} // one receive lets one request go
}

func newHolding() *holding {
	return &holding{entered: make(chan struct{}, 64), release: make(chan struct{})}
}

func (h *holding) hold(w http.ResponseWriter, r *http.Request) error {
	h.entered <- struct{}{}
	select {
	case <-h.release:
	case <-r.Context().Done():
		return r.Context().Err()
	}
	_, err := io.WriteString(w, `"held"`)
	return err
}

func (h *holding) endpoints() []limitedEndpoint {
	answer := func(w http.ResponseWriter, _ *http.Request) error {
		_, err := io.WriteString(w, `"ok"`)
		return err
	}
	secured := func(e limitedEndpoint) limitedEndpoint {
		e.Security = model.SecurityAPIKey
		return e
	}
	return []limitedEndpoint{
		secured(plainEndpoint("slow", nil, h.hold)), secured(plainEndpoint("fast", nil, answer)),
		secured(plainEndpoint("boom", nil, func(http.ResponseWriter, *http.Request) error { panic("kaboom") })),
		plainEndpoint("open", nil, h.hold), plainEndpoint("free", nil, answer),
	}
}

const (
	aliceKey = "alice-api-key-0123456789abcdef"
	bobKey   = "bobby-api-key-0123456789abcdef"
)

// from sends a GET of target to h as the client at addr, with an API key
// when key is not empty.
func from(ctx context.Context, h http.Handler, target, addr, key string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
	r.RemoteAddr = addr
	if key != "" {
		r.Header.Set("X-API-Key", key)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// HTTP_MAX_IN_FLIGHT_PER_CLIENT caps the requests that one client holds at
// the same time: the authenticated caller, whatever its address, or the
// address group of a request without one. Over it the answer is 429 at once.
func TestMaxInFlightPerClient(t *testing.T) {
	t.Parallel()
	hd := newHolding()
	logs := &syncBuffer{}
	srv := limitsServer(t, hd.endpoints(), WithLogger(slog.New(slog.NewTextHandler(logs, nil))), withAPIKeys(aliceKey, bobKey),
		withMaxInFlightPerClient(2), withMaxInFlight(10, 0))
	h := srv.Handler()
	bg := context.Background()
	done := make(chan *httptest.ResponseRecorder, 16)
	holdAs := func(target, addr, key string) {
		go func() { done <- from(bg, h, target, addr, key) }()
		<-hd.entered
	}
	refused := func(w *httptest.ResponseRecorder) bool {
		return w.Code == http.StatusTooManyRequests && codeOf(w) == "rate_limited" && w.Header().Get("Retry-After") == "1"
	}
	letGo := func(n int) {
		t.Helper()
		for range n {
			hd.release <- struct{}{}
			if w := <-done; w.Code != http.StatusOK {
				t.Errorf("a held request: %d %s", w.Code, w.Body)
			}
		}
		eventually(t, "the places are given back", func() bool { return srv.clients.size() == 0 && len(srv.inFlight) == 0 })
	}

	// One caller, from two addresses: the third request is refused at once.
	holdAs("/slow", "203.0.113.7:1000", aliceKey)
	holdAs("/slow", "198.51.100.9:2000", aliceKey)
	start := time.Now()
	if w := from(bg, h, "/fast", "203.0.113.7:1000", aliceKey); !refused(w) || time.Since(start) > 5*time.Second {
		t.Fatalf("the third request of a caller: %d %s %v", w.Code, w.Body, w.Header())
	}
	if !strings.Contains(logs.String(), "status=429") || !strings.Contains(logs.String(), "limit=in_flight") {
		t.Errorf("the access log does not name the limit: %s", logs.String())
	}
	// Another caller is admitted, and so is a request without a caller from
	// the same address.
	if w := from(bg, h, "/fast", "203.0.113.7:1000", bobKey); w.Code != http.StatusOK {
		t.Errorf("another caller: %d %s", w.Code, w.Body)
	}
	if w := from(bg, h, "/free", "203.0.113.7:1000", ""); w.Code != http.StatusOK {
		t.Errorf("a public endpoint from the address of the caller: %d %s", w.Code, w.Body)
	}
	// A refused request gave back its slot of HTTP_MAX_IN_FLIGHT, and what
	// is refused before the endpoint is not counted: a wrong key, a path
	// that no route takes, the health check.
	if got := len(srv.inFlight); got != 2 {
		t.Errorf("%d slots of HTTP_MAX_IN_FLIGHT are held, want 2", got)
	}
	for target, want := range map[string]int{"/fast": http.StatusUnauthorized, "/nothing": http.StatusNotFound, "/healthz": http.StatusOK} {
		if w := from(bg, h, target, "203.0.113.7:1000", "wrong"); w.Code != want {
			t.Errorf("%s: %d, want %d", target, w.Code, want)
		}
	}
	if got := srv.clients.size(); got != 1 {
		t.Errorf("the gauge holds %d clients, want the caller alone", got)
	}
	letGo(2)
	if w := from(bg, h, "/fast", "203.0.113.7:1000", aliceKey); w.Code != http.StatusOK {
		t.Errorf("after the requests ended: %d %s", w.Code, w.Body)
	}

	// A panic gives the place back.
	for range 3 {
		if w := from(bg, h, "/boom", "203.0.113.7:1000", aliceKey); w.Code != http.StatusInternalServerError {
			t.Errorf("a panic: %d %s", w.Code, w.Body)
		}
	}
	if srv.clients.size() != 0 {
		t.Error("a panic kept its place")
	}

	// A client that leaves gives its places back.
	ctx, leave := context.WithCancel(bg)
	for range 2 {
		go func() { done <- from(ctx, h, "/slow", "203.0.113.7:1000", aliceKey) }()
		<-hd.entered
	}
	if w := from(bg, h, "/fast", "203.0.113.7:1000", aliceKey); !refused(w) {
		t.Errorf("with two requests held: %d %s", w.Code, w.Body)
	}
	leave()
	<-done
	<-done
	eventually(t, "the places of a client that left are given back", func() bool { return srv.clients.size() == 0 })

	// Without a caller, the client is its address: any port, and for IPv6
	// its /64.
	holdAs("/open", "203.0.113.7:1000", "")
	holdAs("/open", "203.0.113.7:2000", "")
	if w := from(bg, h, "/free", "203.0.113.7:3000", ""); !refused(w) {
		t.Errorf("the third request of an address: %d %s", w.Code, w.Body)
	}
	if w := from(bg, h, "/free", "203.0.113.8:1000", ""); w.Code != http.StatusOK {
		t.Errorf("another address: %d %s", w.Code, w.Body)
	}
	// The caller is counted apart from its address.
	if w := from(bg, h, "/fast", "203.0.113.7:1000", aliceKey); w.Code != http.StatusOK {
		t.Errorf("a caller from an address that is full: %d %s", w.Code, w.Body)
	}
	letGo(2)
	holdAs("/open", "[2001:db8::1]:1000", "")
	holdAs("/open", "[2001:db8::2]:1000", "")
	if w := from(bg, h, "/free", "[2001:db8::3]:1000", ""); !refused(w) {
		t.Errorf("the third request of a /64: %d %s", w.Code, w.Body)
	}
	if w := from(bg, h, "/free", "[2001:db8:0:1::1]:1000", ""); w.Code != http.StatusOK {
		t.Errorf("another /64: %d %s", w.Code, w.Body)
	}
	letGo(2)
}

// What the cap does not count: simulations, and the calls of Server.Invoke
// that have neither a caller nor an address. A call with either is a client
// like any other.
func TestMaxInFlightPerClientTransports(t *testing.T) {
	t.Parallel()
	hd := newHolding()
	srv := limitsServer(t, hd.endpoints(), withAPIKeys(aliceKey), withMaxInFlightPerClient(1), WithSimulator(&rollbackSim{}))
	bg := context.Background()
	results := make(chan *Result, 4)
	invoke := func(c Call) *Result {
		t.Helper()
		c.Transport = "test"
		res, err := srv.Invoke(bg, c)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	held := func(c Call) {
		go func() { results <- invoke(c) }()
		<-hd.entered
	}
	letGo := func(n int) {
		t.Helper()
		for range n {
			hd.release <- struct{}{}
			if res := <-results; res.Status != http.StatusOK {
				t.Errorf("a held call: %d %s", res.Status, res.Body)
			}
		}
		eventually(t, "the places are given back", func() bool { return srv.clients.size() == 0 })
	}

	// From a broker: no address and no caller, so no client to count.
	held(Call{Operation: "open"})
	held(Call{Operation: "open"})
	if res := invoke(Call{Operation: "free"}); res.Status != http.StatusOK || srv.clients.size() != 0 {
		t.Errorf("a call without a client: %d %s, %d clients counted", res.Status, res.Body, srv.clients.size())
	}
	letGo(2)

	// With an address, the cap of that address.
	held(Call{Operation: "open", RemoteAddr: "203.0.113.7:1000"})
	if res := invoke(Call{Operation: "free", RemoteAddr: "203.0.113.7:2000"}); res.Status != http.StatusTooManyRequests || res.Header.Get("Retry-After") != "1" {
		t.Errorf("a second call from an address: %d %s", res.Status, res.Body)
	}
	if res := invoke(Call{Operation: "free", RemoteAddr: "203.0.113.8:1000"}); res.Status != http.StatusOK {
		t.Errorf("a call from another address: %d %s", res.Status, res.Body)
	}
	letGo(1)

	// With a caller and no address, the cap of that caller.
	key := http.Header{"X-Api-Key": {aliceKey}}
	held(Call{Operation: "slow", Header: key})
	if res := invoke(Call{Operation: "fast", Header: key}); res.Status != http.StatusTooManyRequests {
		t.Errorf("a second call of a caller: %d %s", res.Status, res.Body)
	}
	letGo(1)

	// Simulations are never counted.
	simulate := srv.simulationFunc()
	sims := make(chan *sim.Result, 2)
	go func() {
		res, err := simulate(bg, "open", sim.Request{})
		if err != nil {
			t.Error(err)
		}
		sims <- res
	}()
	<-hd.entered
	if res, err := simulate(bg, "free", sim.Request{}); err != nil || res.Status != http.StatusOK || srv.clients.size() != 0 {
		t.Errorf("a simulation next to another: %+v, %v, %d clients counted", res, err, srv.clients.size())
	}
	hd.release <- struct{}{}
	if res := <-sims; res == nil || res.Status != http.StatusOK {
		t.Errorf("the held simulation: %+v", res)
	}
}

// Event streams are not requests in flight: they have their own cap per
// client, and they do not take the places of the requests of their client.
func TestMaxInFlightPerClientStreams(t *testing.T) {
	srv, _ := streamServer(t, forever(1), withMaxInFlightPerClient(1))
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	for range 3 {
		resp, r := open(t, ts.URL+"/items/events")
		if resp.StatusCode != http.StatusOK {
			t.Fatal(resp.Status)
		}
		block(t, r)
	}
	if srv.clients.size() != 0 {
		t.Errorf("streams are counted as requests: %d clients", srv.clients.size())
	}
	if resp, _ := open(t, ts.URL+"/items"); resp.StatusCode != http.StatusOK {
		t.Errorf("a request next to the streams of its client: %s", resp.Status)
	}
}

// The setting: off by default, read from HTTP_MAX_IN_FLIGHT_PER_CLIENT, and
// never negative.
func TestMaxInFlightPerClientSetting(t *testing.T) {
	apply := func(s Settings) settings {
		st := defaultSettings()
		for _, o := range s.Options() {
			o(&st)
		}
		return st
	}
	s := DefaultSettings()
	if s.HTTP.MaxInFlightPerClient != 0 || apply(s).maxInFlightPerClient != 0 {
		t.Errorf("the default is %d", s.HTTP.MaxInFlightPerClient)
	}
	if srv := limitsServer(t, []limitedEndpoint{plainEndpoint("a", nil, untilDone)}); srv.clients != nil {
		t.Error("a gauge without the setting")
	}
	s.HTTP.MaxInFlightPerClient = 20
	if st := apply(s); st.maxInFlightPerClient != 20 || len(st.errs) != 0 {
		t.Errorf("set to 20: %d, %v", st.maxInFlightPerClient, st.errs)
	}
	// A Settings built by hand, without defaults, is as before.
	if st := apply(Settings{}); st.maxInFlightPerClient != 0 {
		t.Errorf("settings built by hand: %d", st.maxInFlightPerClient)
	}
	st := defaultSettings()
	withMaxInFlightPerClient(-1)(&st)
	if len(st.errs) != 1 || !strings.Contains(st.errs[0].Error(), "HTTP_MAX_IN_FLIGHT_PER_CLIENT must not be negative") {
		t.Errorf("a negative cap: %v", st.errs)
	}

	t.Setenv("HTTP_MAX_IN_FLIGHT_PER_CLIENT", "25")
	loaded, err := LoadSettings()
	if err != nil || loaded.HTTP.MaxInFlightPerClient != 25 {
		t.Errorf("from the environment: %d, %v", loaded.HTTP.MaxInFlightPerClient, err)
	}
	t.Setenv("HTTP_MAX_IN_FLIGHT_PER_CLIENT", "-1")
	if _, err := LoadSettings(); err == nil || !strings.Contains(err.Error(), "HTTP_MAX_IN_FLIGHT_PER_CLIENT") {
		t.Errorf("a negative value from the environment: %v", err)
	}
}
