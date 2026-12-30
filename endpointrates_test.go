package dovela

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/live"
)

// rated declares rate limits, written as in the directive: "5/m by=ip".
func rated(t *testing.T, texts ...string) *model.Limits {
	t.Helper()
	l := &model.Limits{}
	for _, text := range texts {
		r := model.RateLimit{By: model.RateByIP}
		for i, f := range strings.Fields(text) {
			if i == 0 {
				var window string
				if _, err := fmt.Sscanf(strings.Replace(f, "/", " ", 1), "%d %s", &r.Requests, &window); err != nil {
					t.Fatal(err)
				}
				r.WindowSeconds, r.Burst = map[string]int{"s": 1, "m": 60, "h": 3600}[window], r.Requests
				continue
			}
			switch k, v, _ := strings.Cut(f, "="); k {
			case "burst":
				r.Burst, _ = strconv.Atoi(v)
			case "by":
				r.By = v
			}
		}
		l.RateLimits = append(l.RateLimits, r)
	}
	return l
}

func answerOK(w http.ResponseWriter, _ *http.Request) error {
	_, err := io.WriteString(w, `"ok"`)
	return err
}

// ratedEndpoint answers at once; security "" is a public endpoint.
func ratedEndpoint(id, security string, l *model.Limits) limitedEndpoint {
	e := plainEndpoint(id, l, answerOK)
	e.Security = security
	return e
}

func loggedTo(logs io.Writer) Option { return WithLogger(slog.New(slog.NewTextHandler(logs, nil))) }

// codes sends n requests and returns their statuses, as "200 200 429".
func codes(h http.Handler, n int, target, addr, key string) string {
	var out []string
	for range n {
		out = append(out, strconv.Itoa(from(context.Background(), h, target, addr, key).Code))
	}
	return strings.Join(out, " ")
}

const client1, client2 = "203.0.113.7:1000", "198.51.100.9:1000"

// A limit by address: the burst, the 429 with its Retry-After, and the
// request that is let in once that time has passed, and not a second before.
// Other addresses and other endpoints are not limited.
func TestEndpointRateLimitIP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &syncBuffer{}
		h := limitsServer(t, []limitedEndpoint{ratedEndpoint("login", "", rated(t, "5/m")), ratedEndpoint("other", "", rated(t, "1/h")), ratedEndpoint("free", "", nil)}, loggedTo(logs)).Handler()
		if got := codes(h, 5, "/login", client1, ""); got != "200 200 200 200 200" {
			t.Fatalf("the burst: %s", got)
		}
		w := from(t.Context(), h, "/login", "203.0.113.7:2000", "")
		if w.Code != http.StatusTooManyRequests || codeOf(w) != "rate_limited" || w.Header().Get("Retry-After") != "12" {
			t.Fatalf("over the limit: %d %s Retry-After=%q", w.Code, w.Body, w.Header().Get("Retry-After"))
		}
		if !strings.Contains(logs.String(), "limit=endpoint_ip") {
			t.Errorf("the access log does not name the limit: %s", logs)
		}
		if got := codes(h, 1, "/login", client2, "") + " " + codes(h, 2, "/other", client1, "") + " " + codes(h, 9, "/free", client1, ""); got != "200 200 429 200 200 200 200 200 200 200 200 200" {
			t.Errorf("another address, another limit and an endpoint without one: %s", got)
		}
		time.Sleep(11 * time.Second)
		if w := from(t.Context(), h, "/login", client1, ""); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" {
			t.Errorf("a second early: %d Retry-After=%q", w.Code, w.Header().Get("Retry-After"))
		}
		time.Sleep(time.Second)
		if got := codes(h, 2, "/login", client1, ""); got != "200 429" {
			t.Errorf("after the Retry-After: %s", got)
		}
		time.Sleep(time.Hour)
		if got := codes(h, 6, "/login", client1, ""); got != "200 200 200 200 200 429" {
			t.Errorf("after an hour: %s", got)
		}
	})
}

// A limit by address is checked before authentication: requests without
// credentials, or with wrong ones, count, whatever credential they try.
func TestEndpointRateLimitCountsFailedAuth(t *testing.T) {
	t.Parallel()
	h := limitsServer(t, []limitedEndpoint{ratedEndpoint("reset", model.SecurityAPIKey, rated(t, "3/h by=ip", "20/h by=caller"))}, withAPIKeys(aliceKey)).Handler()
	var got []string
	for _, key := range []string{"", "wrong-key-1-0123456789abcdef", "wrong-key-2-0123456789abcdef", "wrong-key-3-0123456789abcdef", aliceKey} {
		got = append(got, codes(h, 1, "/reset", client1, key))
	}
	if strings.Join(got, " ") != "401 401 401 429 429" {
		t.Errorf("attempts with other credentials: %v", got)
	}
	// With a limit by caller alone, wrong credentials are charged to nobody.
	h = limitsServer(t, []limitedEndpoint{ratedEndpoint("export", model.SecurityAPIKey, rated(t, "1/h by=caller"))}, withAPIKeys(aliceKey)).Handler()
	if got := codes(h, 3, "/export", client1, "") + " " + codes(h, 2, "/export", client1, aliceKey); got != "401 401 401 200 429" {
		t.Errorf("a limit by caller: %s", got)
	}
}

// A limit by caller follows the caller, not its address nor its token.
func TestEndpointRateLimitCaller(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	srv := limitsServer(t, []limitedEndpoint{ratedEndpoint("export", model.SecurityBearer, rated(t, "2/h by=caller"))}, loggedTo(logs),
		WithBearer(func(_ context.Context, token string) (Principal, error) {
			subject, _, ok := strings.Cut(token, ".")
			if !ok {
				return Principal{}, errors.New("unknown")
			}
			return Principal{Subject: subject}, nil
		}))
	send := func(addr, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/export", nil)
		r.RemoteAddr = addr
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}
	for i, c := range []struct {
		addr, token string
		want        int
	}{
		{client1, "alice.1", 200}, {client2, "alice.2", 200}, {"192.0.2.1:1", "alice.3", 429},
		{client1, "bob.1", 200}, {client1, "bob.1", 200}, {client1, "bob.1", 429},
	} {
		w := send(c.addr, c.token)
		if w.Code != c.want {
			t.Errorf("request %d (%s from %s): %d, want %d", i+1, c.token, c.addr, w.Code, c.want)
		}
		if w.Code == 429 && (w.Header().Get("Retry-After") != "1800" || codeOf(w) != "rate_limited") {
			t.Errorf("request %d: Retry-After=%q %s", i+1, w.Header().Get("Retry-After"), w.Body)
		}
	}
	if !strings.Contains(logs.String(), "limit=endpoint_caller") {
		t.Errorf("the access log does not name the limit: %s", logs)
	}
}

// What is checked first, and what a refused request costs: the limit by
// address of the server, the one of the endpoint, authentication, the limit
// by caller of the server and the one of the endpoint. A request that one of
// them refuses takes nothing from those after it.
func TestEndpointRateLimitOrder(t *testing.T) {
	t.Parallel()
	refuse := ""
	f := &fakeLimiter{fn: func(key string) (RateDecision, error) {
		return RateDecision{Allowed: key != refuse, RetryAfter: 90 * time.Second}, nil
	}}
	logs := &syncBuffer{}
	ran := 0
	e := ratedEndpoint("export", model.SecurityAPIKey, rated(t, "20/h by=caller", "3/h by=ip"))
	e.handle = func(w http.ResponseWriter, r *http.Request) error { ran++; return answerOK(w, r) }
	h := limitsServer(t, []limitedEndpoint{e}, loggedTo(logs), withAPIKeys(aliceKey), withRateLimit(20, 40), withCallerRateLimit(5, 10), WithRateLimiter(f.limiter)).Handler()
	keys := []string{"ip:203.0.113.7", "route:export:ip:203.0.113.7", "caller:apikey:apikey:1", "route:export:caller:apikey:apikey:1"}
	names := []string{"ip", "endpoint_ip", "caller", "endpoint_caller"}
	for i := range keys {
		f.keys, refuse = nil, keys[i]
		w := from(context.Background(), h, "/export", client1, aliceKey)
		if w.Code != 429 || w.Header().Get("Retry-After") != "90" || strings.Join(f.keys, " ") != strings.Join(keys[:i+1], " ") {
			t.Errorf("refused by %s: %d Retry-After=%q, keys %v", keys[i], w.Code, w.Header().Get("Retry-After"), f.keys)
		}
		if !strings.Contains(logs.String(), "limit="+names[i]+"\n") {
			t.Errorf("the access log does not name %s: %s", names[i], logs)
		}
	}
	f.keys, refuse = nil, keys[2]
	if w := from(context.Background(), h, "/export", client1, "wrong"); w.Code != 401 || strings.Join(f.keys, " ") != strings.Join(keys[:2], " ") {
		t.Errorf("wrong credentials: %d, keys %v", w.Code, f.keys)
	}
	f.keys, refuse = nil, ""
	if w := from(context.Background(), h, "/export", client1, aliceKey); w.Code != 200 || ran != 1 || len(f.keys) != 4 {
		t.Errorf("admitted by all: %d, %d runs, keys %v", w.Code, ran, f.keys)
	}
}

// Without a limit of this release in use, the access log does not gain the
// attribute.
func TestLimitNotNamedWithoutNewLimits(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	h := limitsServer(t, []limitedEndpoint{ratedEndpoint("a", model.SecurityAPIKey, nil)}, loggedTo(logs), withAPIKeys(aliceKey), withRateLimit(0.001, 2), withCallerRateLimit(0.001, 1)).Handler()
	if got := codes(h, 3, "/a", client1, aliceKey); got != "200 429 429" {
		t.Fatal(got)
	}
	if strings.Contains(logs.String(), "limit=") {
		t.Errorf("the log of a server with the limits of the settings alone: %s", logs)
	}
}

// The client address is the one of the rules of HTTP_TRUSTED_PROXIES: a
// client cannot choose its key, and for IPv6 it is its block, /64 or the
// setting.
func TestEndpointRateLimitAddress(t *testing.T) {
	t.Parallel()
	send := func(h http.Handler, addr, forwarded string) int {
		r := httptest.NewRequest("GET", "/login", nil)
		r.RemoteAddr = addr
		if forwarded != "" {
			r.Header.Set("X-Forwarded-For", forwarded)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	server := func(opts ...Option) http.Handler {
		return limitsServer(t, []limitedEndpoint{ratedEndpoint("login", "", rated(t, "1/h"))}, opts...).Handler()
	}
	type try struct {
		addr, forwarded string
		want            int
	}
	for name, c := range map[string]struct {
		opts  []Option
		tries []try
	}{
		"a forged header": {nil, []try{{client1, "192.0.2.1", 200}, {client1, "192.0.2.2", 429}, {client1, "", 429}}},
		"behind a proxy": {[]Option{withTrustedProxies("10.0.0.0/8")}, []try{{"10.0.0.1:1", "192.0.2.1", 200}, {"10.0.0.2:1", "192.0.2.1", 429}, {"10.0.0.1:1", "192.0.2.2", 200},
			{"10.0.0.1:1", "1.2.3.4, 192.0.2.2", 429}, {"10.0.0.1:1", "::ffff:192.0.2.1", 429}}},
		"IPv6":            {nil, []try{{"[2001:db8:0:ff01::1]:1", "", 200}, {"[2001:db8:0:ff01:9:9:9:9]:1", "", 429}, {"[2001:db8:0:ff02::1]:1", "", 200}}},
		"IPv6 by /56":     {[]Option{withClientPrefix(56)}, []try{{"[2001:db8:0:ff01::1]:1", "", 200}, {"[2001:db8:0:ff02::1]:1", "", 429}, {"[2001:db8:0:fe02::1]:1", "", 200}}},
		"mapped is IPv4":  {[]Option{withClientPrefix(48)}, []try{{"[::ffff:203.0.113.7]:1", "", 200}, {client1, "", 429}, {"203.0.113.8:1", "", 200}}},
		"IPv6 zone, /64s": {nil, []try{{"[fe80::1%eth0]:1", "", 200}, {"[fe80::2%eth1]:1", "", 429}}},
	} {
		h := server(c.opts...)
		for i, tr := range c.tries {
			if got := send(h, tr.addr, tr.forwarded); got != tr.want {
				t.Errorf("%s, request %d: %d, want %d", name, i+1, got, tr.want)
			}
		}
	}
}

// What a RateLimiter of the application gets, and what happens when it
// fails: each replica applies the limit in memory, as with the limits of the
// settings.
func TestEndpointRateLimitSharedLimiter(t *testing.T) {
	t.Parallel()
	var down atomic.Bool
	f := &fakeLimiter{fn: func(string) (RateDecision, error) {
		if down.Load() {
			return RateDecision{}, errors.New("redis: connection refused")
		}
		return RateDecision{Allowed: true}, nil
	}}
	logs := &syncBuffer{}
	h := limitsServer(t, []limitedEndpoint{ratedEndpoint("sessions.login", "", rated(t, "5/m burst=2"))}, loggedTo(logs), WithRateLimiter(f.limiter)).Handler()
	if got := codes(h, 4, "/sessions.login", client1, ""); got != "200 200 200 200" {
		t.Fatalf("the shared limiter lets all in: %s", got)
	}
	if f.keys[0] != "route:sessions.login:ip:203.0.113.7" || f.limit != (RateLimit{PerSecond: 5.0 / 60, Burst: 2}) {
		t.Errorf("key %q, limit %+v", f.keys[0], f.limit)
	}
	down.Store(true)
	if got := codes(h, 4, "/sessions.login", client1, ""); got != "200 200 429 429" {
		t.Errorf("with the shared limiter down: %s", got)
	}
	if n := strings.Count(logs.String(), "shared rate limiter failed"); n != 1 {
		t.Errorf("the failure is logged %d times", n)
	}
	down.Store(false)
	if got := codes(h, 1, "/sessions.login", client1, ""); got != "200" {
		t.Errorf("once it is back: %s", got)
	}
}

// HTTP_ENDPOINT_RATE_LIMITS=false: no limit and no table, and a warning in
// production, which nothing else gets.
func TestEndpointRateLimitsOff(t *testing.T) {
	t.Parallel()
	production := func(s *settings) { s.production = true }
	const warning = "HTTP_ENDPOINT_RATE_LIMITS is off in production"
	limited := []limitedEndpoint{ratedEndpoint("login", "", rated(t, "1/h"))}
	for name, c := range map[string]struct {
		eps  []limitedEndpoint
		opts []Option
		want string
		warn bool
	}{
		"off":                {limited, []Option{withEndpointRateLimits(false)}, "200 200 200", false},
		"off in production":  {limited, []Option{withEndpointRateLimits(false), production}, "200 200 200", true},
		"on in production":   {limited, []Option{withEndpointRateLimits(true), production}, "200 429 429", false},
		"off without limits": {[]limitedEndpoint{ratedEndpoint("login", "", nil)}, []Option{withEndpointRateLimits(false), production}, "200 200 200", false},
	} {
		logs := &syncBuffer{}
		srv := limitsServer(t, c.eps, append(c.opts, loggedTo(logs))...)
		if got := codes(srv.Handler(), 3, "/login", client1, ""); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
		if strings.Contains(logs.String(), warning) != c.warn {
			t.Errorf("%s: the log: %s", name, logs)
		}
		if (srv.endpointIP != nil) != strings.Contains(c.want, "429") || srv.endpointCallers != nil {
			t.Errorf("%s: a table that nothing uses, or none", name)
		}
	}
}

// Server.Invoke, which gRPC and messaging use: by address when the transport
// gives one, by caller when the call has credentials. Simulations are not
// limited, and count nothing.
func TestEndpointRateLimitTransports(t *testing.T) {
	t.Parallel()
	srv := limitsServer(t, []limitedEndpoint{ratedEndpoint("open", "", rated(t, "1/h")), ratedEndpoint("closed", model.SecurityAPIKey, rated(t, "1/h by=caller", "3/h by=ip"))},
		withAPIKeys(aliceKey), WithSimulator(&rollbackSim{}), WithRateLimiter(nil), withCallerRateLimit(0, 0))
	simulate := srv.simulationFunc()
	for range 3 {
		for _, id := range []string{"open", "closed"} {
			if res, err := simulate(context.Background(), id, sim.Request{}); err != nil || res.Status != 200 {
				t.Fatalf("a simulation of %s: %+v, %v", id, res, err)
			}
		}
	}
	key := http.Header{"X-Api-Key": {aliceKey}}
	for i, c := range []struct {
		op, addr string
		header   http.Header
		want     int
	}{
		{"open", "", nil, 200}, {"open", "", nil, 200}, {"open", client1, nil, 200}, {"open", client1, nil, 429}, {"open", client2, nil, 200},
		{"closed", "", nil, 401}, {"closed", "", key, 200}, {"closed", "", key, 429}, {"closed", client1, key, 429},
	} {
		res, err := srv.Invoke(context.Background(), Call{Operation: c.op, RemoteAddr: c.addr, Header: c.header, Transport: "test"})
		if err != nil || res.Status != c.want {
			t.Errorf("call %d: %+v, %v, want %d", i+1, res, err, c.want)
		}
		if res != nil && res.Status == 429 && res.Header.Get("Retry-After") != "3600" {
			t.Errorf("call %d: Retry-After=%q", i+1, res.Header.Get("Retry-After"))
		}
	}
}

// On an event stream and a WebSocket the limit counts the attempts to open
// them, also the ones that fail, and never the messages.
func TestEndpointRateLimitStreams(t *testing.T) {
	t.Parallel()
	stream := ratedEndpoint("watch", "", rated(t, "2/h"))
	stream.Stream = true
	stream.handle = func(w http.ResponseWriter, r *http.Request) error {
		return ServeEvents(w, r, func(yield func(live.Event[item], error) bool) {})
	}
	socket := func(id, security string, l *model.Limits) limitedEndpoint {
		e := ratedEndpoint(id, security, l)
		e.Status, e.Stream, e.Message = http.StatusSwitchingProtocols, true, &model.TypeRef{Name: "Item"}
		e.handle = deskRoutes(func(context.Context) (live.Socket[item, item], error) {
			return live.Socket[item, item]{Receive: func(context.Context, item) error { return nil }}, nil
		})[0].Handle
		return e
	}
	u := &wires{opened: make(chan *wire, 100)}
	srv := limitsServer(t, []limitedEndpoint{stream, socket("desk", "", rated(t, "2/h")), socket("private", model.SecurityAPIKey, rated(t, "1/h by=caller"))},
		WithWebSockets(u, WebSocketOptions{}), withAPIKeys(aliceKey))
	h := srv.Handler()
	if got := codes(h, 3, "/watch", client1, ""); got != "200 200 429" {
		t.Errorf("an event stream: %s", got)
	}
	open := func(path string, header ...string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, upgradeRequest(path, header...))
		return w
	}
	c := dial(t, srv, u, "/desk")
	for i := range 5 {
		c.in <- fmt.Sprintf(`{"id":"%d","data":{"n":1}}`, i)
		select {
		case got := <-c.out:
			if !strings.Contains(got, "dovela.ok") {
				t.Errorf("message %d: %s", i, got)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no answer to a message")
		}
	}
	if w := open("/desk", "Sec-WebSocket-Version", "8"); w.Code != http.StatusUpgradeRequired {
		t.Errorf("a handshake that fails: %d", w.Code)
	}
	if w := open("/desk"); w.Code != 429 || w.Header().Get("Retry-After") != "1800" {
		t.Errorf("the third attempt: %d %v", w.Code, w.Header())
	}
	dial(t, srv, u, "/private", "X-API-Key", aliceKey)
	if w := open("/private", "X-API-Key", aliceKey); w.Code != 429 {
		t.Errorf("a second conversation of a caller: %d", w.Code)
	}
}

// A retry with the same Idempotency-Key is a request like any other, and a
// 429 is never the stored response.
func TestEndpointRateLimitIdempotency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ran := 0
		e := ratedEndpoint("pay", "", rated(t, "2/m"))
		e.Method, e.IdempotencyKey = http.MethodPost, true
		e.handle = func(w http.ResponseWriter, r *http.Request) error { ran++; return answerOK(w, r) }
		h := limitsServer(t, []limitedEndpoint{e}, WithIdempotency(nil, time.Hour)).Handler()
		post := func(key string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("POST", "/pay", nil)
			r.RemoteAddr = client1
			r.Header.Set("Idempotency-Key", key)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		}
		if a, b, c := post("one"), post("one"), post("two"); a.Code != 200 || b.Code != 200 || b.Header().Get("Idempotent-Replayed") != "true" || c.Code != 429 || ran != 1 {
			t.Fatalf("%d, %d %v, %d, %d runs", a.Code, b.Code, b.Header(), c.Code, ran)
		}
		time.Sleep(30 * time.Second)
		if w := post("two"); w.Code != 200 || w.Header().Get("Idempotent-Replayed") != "" || ran != 2 {
			t.Errorf("the key that was refused: %d %v, %d runs", w.Code, w.Header(), ran)
		}
	})
}

// Many requests of one client at once get exactly the burst.
func TestEndpointRateLimitConcurrent(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string][]Option{"in memory": nil, "store down": {WithRateLimiter(func(context.Context, string, RateLimit) (RateDecision, error) { return RateDecision{}, errDial })}} {
		h := limitsServer(t, []limitedEndpoint{ratedEndpoint("a", "", rated(t, "1/h burst=24"))}, opts...).Handler()
		var ok, refused atomic.Int64
		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				for range 10 {
					if from(context.Background(), h, "/a", client1, "").Code == 200 {
						ok.Add(1)
					} else {
						refused.Add(1)
					}
				}
			})
		}
		wg.Wait()
		if ok.Load() != 24 || refused.Load() != 320-24 {
			t.Errorf("%s: %d requests in and %d out, want 24 in", name, ok.Load(), refused.Load())
		}
	}
}

// The two kinds of limit have a table each: a flood of addresses, which
// anyone can send, never makes the server forget a caller that spent its
// limit. The flood is logged, once.
func TestEndpointLimitTablesSeparate(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	srv := limitsServer(t, []limitedEndpoint{ratedEndpoint("a", model.SecurityAPIKey, rated(t, "1/h by=caller", "1/h by=ip"))}, withAPIKeys(aliceKey), loggedTo(logs))
	if got := codes(srv.Handler(), 1, "/a", client1, aliceKey); got != "200" {
		t.Fatal(got)
	}
	ctx, limit := context.Background(), RateLimit{PerSecond: 1.0 / 3600, Burst: 1}
	for i := range 2 * maxBuckets {
		if ok, _ := srv.allowLimit(ctx, srv.endpointIP, fmt.Sprintf("route:a:ip:%d", i), limit); !ok {
			t.Fatalf("new client %d was denied", i)
		}
	}
	if n := srv.endpointIP.local.size(); n > maxBuckets || srv.endpointCallers.local.size() != 1 {
		t.Errorf("%d addresses and %d callers held", n, srv.endpointCallers.local.size())
	}
	if w := from(ctx, srv.Handler(), "/a", client2, aliceKey); w.Code != 429 {
		t.Errorf("the caller after the flood: %d", w.Code)
	}
	if n := strings.Count(logs.String(), "the table of endpoint rate limits by address is full: clients whose limit had not refilled are forgotten"); n != 1 {
		t.Errorf("the full table is logged %d times: %s", n, logs)
	}
}

// With a shared limiter, a flood of new addresses reaches it with a bounded
// number of keys. The others are limited in memory, and stay there while
// their bucket lasts; the keys that were admitted keep going to the store.
func TestSharedLimiterKeysBounded(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	down := false
	logs := &syncBuffer{}
	srv := limitsServer(t, []limitedEndpoint{ratedEndpoint("a", "", rated(t, "3/h"))}, loggedTo(logs), WithRateLimiter(func(_ context.Context, key string, _ RateLimit) (RateDecision, error) {
		if down {
			return RateDecision{}, errDial
		}
		seen[key]++
		return RateDecision{Allowed: true}, nil
	}))
	ctx, limit := context.Background(), RateLimit{PerSecond: 3.0 / 3600, Burst: 3}
	allow := func(key string) bool {
		ok, _ := srv.allowLimit(ctx, srv.endpointIP, key, limit)
		return ok
	}
	allow("first")
	for i := range 3 * maxBuckets {
		if !allow(fmt.Sprintf("flood-%d", i)) {
			t.Fatalf("new client %d was denied", i)
		}
	}
	if most := maxBuckets - maxBuckets/overflowShare; len(seen) > most || len(seen) < maxBuckets/2 {
		t.Errorf("%d keys reached the store, want at most %d", len(seen), most)
	}
	table := srv.endpointIP
	if n := table.local.size() + table.overflow.size(); n > maxBuckets {
		t.Errorf("%d buckets in memory, more than %d", n, maxBuckets)
	}
	if n := strings.Count(logs.String(), "new clients are limited by this replica alone"); n != 1 {
		t.Errorf("the full table is logged %d times", n)
	}
	for range 5 {
		if !allow("first") {
			t.Error("a key admitted before the flood was limited in memory")
		}
	}
	if seen["first"] != 6 {
		t.Errorf("the store saw the first key %d times, want 6", seen["first"])
	}
	// A key that found no place is limited all the same, also once there is
	// room again.
	late := ""
	for i := 0; late == ""; i++ {
		if i == 1000 {
			t.Fatal("the full table still lets every new key reach the store")
		}
		if k := fmt.Sprintf("late-%d", i); allow(k) && seen[k] == 0 {
			late = k
		}
	}
	allow(late)
	allow(late)
	clear(table.local.shard(late).buckets)
	if allow(late) || seen[late] != 0 {
		t.Error("a key limited in memory got a new burst from the store")
	}
	// The store fails: every key is limited in memory.
	down = true
	for _, k := range []string{"first", "another"} {
		if got := []bool{allow(k), allow(k), allow(k), allow(k)}; !got[2] || got[3] {
			t.Errorf("%s with the store down: %v", k, got)
		}
	}
}

// One endpoint takes at most half of the places in the shared store when
// others have a limit by address too: a flood on a limit that refills in a
// day leaves room for the clients of a login.
func TestSharedLimiterEndpointShare(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	srv := limitsServer(t, []limitedEndpoint{ratedEndpoint("slow", "", rated(t, "1/h burst=24")), ratedEndpoint("login", "", rated(t, "5/m")), ratedEndpoint("other", "", rated(t, "5/m"))},
		WithRateLimiter(func(_ context.Context, key string, _ RateLimit) (RateDecision, error) {
			seen[endpointOf(key)]++
			return RateDecision{Allowed: true}, nil
		}))
	ctx := context.Background()
	flood := func(id string, n int, limit RateLimit) {
		for i := range n {
			srv.allowLimit(ctx, srv.endpointIP, fmt.Sprintf("route:%s:ip:%d", id, i), limit)
		}
	}
	places := maxBuckets - maxBuckets/overflowShare
	flood("slow", 2*maxBuckets, RateLimit{PerSecond: 1.0 / 3600, Burst: 24})
	if n := seen["slow"]; n > places/2 || n < places/3 {
		t.Errorf("the flood took %d places of %d", n, places)
	}
	flood("login", 10_000, RateLimit{PerSecond: 5.0 / 60, Burst: 5})
	if seen["login"] != 10_000 {
		t.Errorf("%d of 10000 clients of the login reached the store", seen["login"])
	}
	if n := srv.endpointIP.local.size(); n > places {
		t.Errorf("%d places taken of %d", n, places)
	}

	// The places of a swept or evicted bucket can be taken again.
	l := newRefillLimiter(limiterShards * 4)
	l.limitShare(2)
	now := time.Unix(1_000_000, 0)
	keys := []string{}
	for i := 0; len(keys) < 5; i++ {
		if k := fmt.Sprintf("route:a:ip:%d", i); l.shard(k) == &l.shards[0] {
			keys = append(keys, k)
		}
	}
	add := func(k string) bool { return l.touch(k, now, 1, 1, true) }
	if a, b, c := add(keys[0]), add(keys[1]), add(keys[2]); !a || !b || c {
		t.Errorf("a share of 2: %v %v %v", a, b, c)
	}
	now = now.Add(time.Hour)
	if !add(keys[2]) || !add(keys[3]) || add(keys[4]) {
		t.Error("the share after a sweep")
	}
	l.shards[0].evict(true, now)
	if !add(keys[4]) || add(keys[0]) {
		t.Error("the share after an eviction")
	}
}

// Without a new directive, option or setting there is no table, and a
// manifest without limits has no rates.
func TestNoRatesNoTables(t *testing.T) {
	t.Parallel()
	srv := limitsServer(t, []limitedEndpoint{ratedEndpoint("a", "", nil), ratedEndpoint("b", "", ms(1000))}, withCallerRateLimit(1, 1))
	if srv.endpointIP != nil || srv.endpointCallers != nil || srv.callerTable != nil {
		t.Error("a table that nothing uses")
	}
	if srv.callerGate.local.byRefill || srv.callerGate.local.most != maxBuckets/limiterShards {
		t.Errorf("the limiter of the settings changed: %+v", srv.callerGate.local)
	}
}

// ───────────────────────────── limits per caller ─────────────────────────────

// planLimits gives each API key the limit that the map holds.
func planLimits(limits map[string]RateLimit) Option {
	return WithCallerRateLimits(func(_ context.Context, p Principal) (RateLimit, bool) {
		l, ok := limits[p.Subject]
		return l, ok
	})
}

func TestCallerRateLimits(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	eps := []limitedEndpoint{ratedEndpoint("a", model.SecurityAPIKey, nil), ratedEndpoint("open", "", nil)}
	plans := map[string]RateLimit{"apikey:1": {PerSecond: 0.001, Burst: 1}, "apikey:2": {PerSecond: 100, Burst: 100}}
	keys := withAPIKeys(aliceKey, bobKey, testKey)
	h := limitsServer(t, eps, loggedTo(logs), keys, planLimits(plans), withCallerRateLimit(0.001, 2)).Handler()
	w := from(context.Background(), h, "/a", client1, aliceKey)
	if got := codes(h, 2, "/a", client2, aliceKey); w.Code != 200 || got != "429 429" {
		t.Errorf("a caller with a small plan: %d %s", w.Code, got)
	}
	if got := codes(h, 20, "/a", client1, bobKey); strings.Contains(got, "429") {
		t.Errorf("a caller with a large plan: %s", got)
	}
	if got := codes(h, 3, "/a", client1, testKey); got != "200 200 429" {
		t.Errorf("a caller without a plan has the limit of the settings: %s", got)
	}
	if got := codes(h, 5, "/open", client1, aliceKey); strings.Contains(got, "429") {
		t.Errorf("a public endpoint: %s", got)
	}
	if !strings.Contains(logs.String(), "limit=caller") || strings.Contains(logs.String(), "level=WARN msg=dovela: WithCallerRateLimits") {
		t.Errorf("the log: %s", logs)
	}

	// Without a limit in the settings, a caller without a plan has none. A
	// second option replaces the first, and nil removes it.
	for name, c := range map[string]struct {
		opts []Option
		want string
	}{
		"no settings":  {[]Option{planLimits(plans)}, "200 429 200 200 200"},
		"the last one": {[]Option{planLimits(plans), planLimits(map[string]RateLimit{"apikey:3": plans["apikey:1"]})}, "200 200 200 429 429"},
		"nil":          {[]Option{planLimits(plans), WithCallerRateLimits(nil)}, "200 200 200 200 200"},
	} {
		srv := limitsServer(t, eps, append(c.opts, keys)...)
		if got := codes(srv.Handler(), 2, "/a", client1, aliceKey) + " " + codes(srv.Handler(), 3, "/a", client1, testKey); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

// A plan changes while the caller sends: the next request is judged by the
// new one.
func TestCallerRateLimitsChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		plan := RateLimit{PerSecond: 100, Burst: 100}
		h := limitsServer(t, []limitedEndpoint{ratedEndpoint("a", model.SecurityAPIKey, nil)}, withAPIKeys(aliceKey),
			WithCallerRateLimits(func(context.Context, Principal) (RateLimit, bool) { return plan, true })).Handler()
		if got := codes(h, 10, "/a", client1, aliceKey); strings.Contains(got, "429") {
			t.Fatal(got)
		}
		plan = RateLimit{PerSecond: 1.0 / 86400, Burst: 1}
		if got := codes(h, 2, "/a", client1, aliceKey); got != "200 429" {
			t.Errorf("the lower plan: %s", got)
		}
		time.Sleep(23 * time.Hour)
		if w := from(t.Context(), h, "/a", client1, aliceKey); w.Code != 429 || w.Header().Get("Retry-After") != "3600" {
			t.Errorf("an hour before the day ends: %d Retry-After=%q", w.Code, w.Header().Get("Retry-After"))
		}
		plan = RateLimit{PerSecond: 100, Burst: 100}
		time.Sleep(time.Second)
		if got := codes(h, 5, "/a", client1, aliceKey); strings.Contains(got, "429") {
			t.Errorf("back to the higher plan: %s", got)
		}
	})
}

// A function that computes a slightly different limit for each request still
// limits, and a caller has a bounded number of keys whatever it answers.
func TestCallerRateLimitsComputed(t *testing.T) {
	t.Parallel()
	n := 0
	h := limitsServer(t, []limitedEndpoint{ratedEndpoint("a", model.SecurityAPIKey, nil)}, withAPIKeys(aliceKey),
		WithCallerRateLimits(func(context.Context, Principal) (RateLimit, bool) {
			n++
			return RateLimit{PerSecond: 0.001 * (1 + float64(n)/1000), Burst: 5}, true
		})).Handler()
	if got := strings.Count(codes(h, 100, "/a", client1, aliceKey), "200"); got > 10 {
		t.Errorf("%d requests in with a burst of 5", got)
	}

	keys := map[string]bool{}
	p := Principal{Scheme: "bearer", Subject: "alice"}
	for burst := 1; burst <= model.MaxRateRequests; burst = burst*11/10 + 1 {
		for rate := float64(model.MaxRateRequests); rate >= 1.0/86400; rate /= 1.1 {
			if l := (RateLimit{rate, burst}); validRate(l) == nil {
				keys[callerLimitKey(l, p)] = true
			}
		}
	}
	if len(keys) > 67 {
		t.Errorf("a caller has %d keys", len(keys))
	}
}

// Values out of bounds never reach a limiter: the limit of the settings
// applies, and the log says so once, without the subject.
func TestCallerRateLimitsInvalid(t *testing.T) {
	t.Parallel()
	eps := []limitedEndpoint{ratedEndpoint("a", model.SecurityAPIKey, nil)}
	for _, l := range []RateLimit{
		{}, {math.NaN(), 5}, {math.Inf(1), 5}, {math.Inf(-1), 5}, {0, 5}, {-1, 5}, {1e-9, 1}, {0.99 / 86400, 1}, {2e6, 5}, {5, 0}, {5, -1}, {5, 2_000_000},
		{0.001, 1000}, {1.0 / 86400, 2}, {math.SmallestNonzeroFloat64, 1}, {math.MaxFloat64, 1}, {1, math.MaxInt}, {1, math.MinInt},
	} {
		if validRate(l) == nil {
			t.Errorf("%+v is valid", l)
		}
		f := &fakeLimiter{fn: func(string) (RateDecision, error) { return RateDecision{}, errDial }}
		logs := &syncBuffer{}
		plan := WithCallerRateLimits(func(context.Context, Principal) (RateLimit, bool) { return l, true })
		h := limitsServer(t, eps, loggedTo(logs), withAPIKeys(aliceKey), plan, withCallerRateLimit(0.001, 2), WithRateLimiter(f.limiter)).Handler()
		if got := codes(h, 3, "/a", client1, aliceKey); got != "200 200 429" || f.limit != (RateLimit{0.001, 2}) {
			t.Errorf("%+v: %s, and the shared limiter got %+v", l, got, f.limit)
		}
		if n := strings.Count(logs.String(), "WithCallerRateLimits returned an invalid limit"); n != 1 {
			t.Errorf("%+v: logged %d times: %s", l, n, logs)
		}
		for line := range strings.Lines(logs.String()) {
			if strings.Contains(line, "WithCallerRateLimits") && strings.Contains(line, "apikey:1") {
				t.Errorf("the warning names the caller: %s", line)
			}
		}
		// Without a limit in the settings there is none.
		h = limitsServer(t, eps, withAPIKeys(aliceKey), plan).Handler()
		if got := codes(h, 3, "/a", client1, aliceKey); got != "200 200 200" {
			t.Errorf("%+v without a limit in the settings: %s", l, got)
		}
	}
	for _, l := range []RateLimit{{1.0 / 86400, 1}, {10.0 / 86400, 10}, {1e6 / 86400, 1e6}, {1e6, 1e6}, {1e6, 1}, {5.0 / 60, 5}, {1.0 / 3600, 24}, {3.0 / 86400, 3}} {
		if err := validRate(l); err != nil {
			t.Errorf("%+v: %v", l, err)
		}
	}
}

// The shared limiter gets the limit of the caller under a key that is not the
// one of the limit of the settings; simulations never ask the function; and a panic in it answers 500.
func TestCallerRateLimitsShared(t *testing.T) {
	t.Parallel()
	f := &fakeLimiter{fn: func(string) (RateDecision, error) { return RateDecision{RetryAfter: 1500 * time.Millisecond}, nil }}
	asked := 0
	srv := limitsServer(t, []limitedEndpoint{ratedEndpoint("a", model.SecurityAPIKey, nil)}, withAPIKeys(aliceKey, bobKey), WithRateLimiter(f.limiter), WithSimulator(&rollbackSim{}),
		WithCallerRateLimits(func(_ context.Context, p Principal) (RateLimit, bool) {
			if asked++; p.Subject == "apikey:2" {
				panic("kaboom")
			}
			return RateLimit{PerSecond: 7, Burst: 9}, true
		}))
	if res, err := srv.simulationFunc()(context.Background(), "a", sim.Request{}); err != nil || res.Status != 200 || asked != 0 {
		t.Errorf("a simulation: %+v, %v, asked %d times", res, err, asked)
	}
	w := from(context.Background(), srv.Handler(), "/a", client1, aliceKey)
	if w.Code != 429 || w.Header().Get("Retry-After") != "2" || strings.Join(f.keys, " ") != "plan:1:apikey:apikey:1" || f.limit != (RateLimit{7, 9}) {
		t.Errorf("%d Retry-After=%q, keys %v, limit %+v", w.Code, w.Header().Get("Retry-After"), f.keys, f.limit)
	}
	if got := codes(srv.Handler(), 1, "/a", client1, bobKey); got != "500" {
		t.Errorf("a panic in the function: %s", got)
	}
}

// ───────────────────────────── HTTP_RATE_LIMIT_IPV6_PREFIX ─────────────────────────────

// The setting applies to every count of clients by address, and not to the
// scope of anonymous idempotency keys, which is stored.
func TestClientPrefix(t *testing.T) {
	t.Parallel()
	const a, b = "[2001:db8:0:ff01::1]:1", "[2001:db8:0:ff02::1]:1"
	for bits, want := range map[int]string{0: "200", 64: "200", 56: "429", 48: "429"} {
		srv := limitsServer(t, []limitedEndpoint{ratedEndpoint("a", "", nil)}, withClientPrefix(bits), withRateLimit(0.001, 1))
		if got := codes(srv.Handler(), 1, "/a", a, "") + " " + codes(srv.Handler(), 1, "/a", b, ""); got != "200 "+want {
			t.Errorf("/%d, the limit of the server: %s", bits, got)
		}

		hd := newHolding()
		srv = limitsServer(t, hd.endpoints(), withAPIKeys(aliceKey), withClientPrefix(bits), withMaxInFlightPerClient(1))
		done := make(chan struct{})
		go func() { defer close(done); from(context.Background(), srv.Handler(), "/open", a, "") }()
		<-hd.entered
		if got := codes(srv.Handler(), 1, "/free", b, ""); got != want {
			t.Errorf("/%d, the requests in flight: %s", bits, got)
		}
		hd.release <- struct{}{}
		<-done

		// The streams of a client.
		opened, end := make(chan struct{}), make(chan struct{})
		stream := ratedEndpoint("watch", "", nil)
		stream.Stream = true
		stream.handle = func(w http.ResponseWriter, r *http.Request) error {
			opened <- struct{}{}
			<-end
			return ServeEvents(w, r, func(yield func(live.Event[item], error) bool) {})
		}
		srv = limitsServer(t, []limitedEndpoint{stream}, withClientPrefix(bits), withStreams(10, 1, time.Hour, time.Second))
		results := make(chan string, 2)
		go func() { results <- codes(srv.Handler(), 1, "/watch", a, "") }()
		<-opened
		go func() { results <- codes(srv.Handler(), 1, "/watch", b, "") }()
		if want == "429" {
			if got := <-results; got != "429" {
				t.Errorf("/%d, a stream of the same block: %s", bits, got)
			}
		} else {
			<-opened
		}
		close(end)
		<-results
	}

	// Two addresses of one /56, one Idempotency-Key: two scopes.
	ran := 0
	e := ratedEndpoint("pay", "", nil)
	e.Method, e.IdempotencyKey = http.MethodPost, true
	e.handle = func(w http.ResponseWriter, r *http.Request) error { ran++; return answerOK(w, r) }
	h := limitsServer(t, []limitedEndpoint{e}, withClientPrefix(56), WithIdempotency(nil, time.Hour)).Handler()
	for _, addr := range []string{a, b, "[2001:db8:0:ff01::2]:1"} {
		r := httptest.NewRequest("POST", "/pay", nil)
		r.RemoteAddr = addr
		r.Header.Set("Idempotency-Key", "one")
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	if ran != 2 {
		t.Errorf("%d runs for two /64 blocks, want 2", ran)
	}
}

// The new settings: their defaults change nothing, a Settings built by hand
// has the defaults, and values that would weaken the limits are refused.
func TestRateLimitSettings(t *testing.T) {
	apply := func(s Settings) settings {
		st := defaultSettings()
		for _, o := range s.Options() {
			o(&st)
		}
		return st
	}
	on, off := true, false
	for name, c := range map[string]struct {
		s      Settings
		prefix int
		off    bool
	}{
		"defaults":      {DefaultSettings(), 64, false},
		"built by hand": {Settings{}, 0, false},
		"set":           {Settings{HTTP: HTTPSettings{RateLimitIPv6Prefix: 48, EndpointRateLimits: &off}}, 48, true},
		"on":            {Settings{HTTP: HTTPSettings{EndpointRateLimits: &on}}, 0, false},
	} {
		if st := apply(c.s); st.clientPrefix != c.prefix || st.endpointRatesOff != c.off {
			t.Errorf("%s: /%d, off %v", name, st.clientPrefix, st.endpointRatesOff)
		}
	}
	if srv := limitsServer(t, nil); srv.clientKey("2001:db8:1:2:3::4") != "2001:db8:1:2::/64" || srv.clientKey("192.0.2.1") != "192.0.2.1" {
		t.Error("the key of a client without the setting")
	}
	for _, bits := range []int{-1, 1, 47, 65, 128} {
		st := defaultSettings()
		withClientPrefix(bits)(&st)
		if len(st.errs) != 1 || !strings.Contains(st.errs[0].Error(), "HTTP_RATE_LIMIT_IPV6_PREFIX must be from 48 to 64") {
			t.Errorf("/%d: %v", bits, st.errs)
		}
	}
	for value, valid := range map[string]bool{"48": true, "56": true, "64": true, "47": false, "65": false, "0": false} {
		t.Setenv("HTTP_RATE_LIMIT_IPV6_PREFIX", value)
		if _, err := LoadSettings(); (err == nil) != valid || err != nil && !strings.Contains(err.Error(), "HTTP_RATE_LIMIT_IPV6_PREFIX") {
			t.Errorf("HTTP_RATE_LIMIT_IPV6_PREFIX=%s: %v", value, err)
		}
	}
	t.Setenv("HTTP_RATE_LIMIT_IPV6_PREFIX", "56")
	t.Setenv("HTTP_ENDPOINT_RATE_LIMITS", "false")
	s, err := LoadSettings()
	if err != nil || s.HTTP.RateLimitIPv6Prefix != 56 || s.HTTP.EndpointRateLimits == nil || *s.HTTP.EndpointRateLimits {
		t.Errorf("from the environment: %+v, %v", s.HTTP, err)
	}
}
