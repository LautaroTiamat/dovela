package dovela

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/live"
)

const anyManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Orders", "version": "1.0.0", "module": "example.com/orders"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "orders.get", "method": "GET", "path": "/orders", "summary": "Reads.", "security": "apikey bearer", "scopes": ["orders"], "any_scopes": ["orders:read", "orders:admin"], "status": 200, "simulable": true},
    {"id": "orders.either", "method": "GET", "path": "/either", "summary": "Reads.", "security": "bearer", "any_scopes": ["orders:read", "orders:admin"], "status": 200},
    {"id": "orders.key", "method": "GET", "path": "/key", "summary": "Reads.", "security": "apikey", "any_scopes": ["orders:read", "orders:admin"], "status": 200},
    {"id": "orders.all", "method": "GET", "path": "/all", "summary": "Reads.", "security": "apikey bearer", "scopes": ["orders", "orders:read"], "status": 200, "simulable": true},
    {"id": "orders.watch", "method": "GET", "path": "/watch", "summary": "Sends orders.", "security": "bearer", "scopes": ["orders"], "any_scopes": ["orders:read", "orders:admin"], "status": 200, "stream": true},
    {"id": "orders.desk", "method": "GET", "path": "/desk", "summary": "Talks about orders.", "security": "bearer", "any_scopes": ["orders:read", "orders:admin"], "status": 101, "stream": true, "message": {"name": "Item"}}
  ],
  "schemas": [{"name": "Item", "type": "object", "properties": [{"name": "n", "type": "integer"}]}]
}`

// Keys of the any-of tests.
const (
	keyAnyFull = "full-key-0a1b2c3d4e5f6g7h8i9j"
	keyAnyAll  = "allof-key-q1w2e3r4t5y6u7i8o9p"
	keyAnyAlt  = "alter-key-z9x8c7v6b5n4m3l2k1j"
	keyAnyNone = "blank-key-m1n2b3v4c5x6z7a8s9d"
)

func anyScopes() []string { return []string{"orders:read", "orders:admin"} }

// anyRoutes are the routes of anyManifest. The requirement of a route is the
// one of its Route value, as for Scopes.
func anyRoutes() []Route {
	events := func(w http.ResponseWriter, r *http.Request) error {
		return ServeEvents(w, r, live.Events[item](func(yield func(live.Event[item], error) bool) {
			if yield(live.Event[item]{Data: item{N: 1}}, nil) {
				<-r.Context().Done()
			}
		}))
	}
	desk := func(w http.ResponseWriter, r *http.Request) error {
		s := live.Socket[item, item]{Receive: func(context.Context, item) error { return nil }}
		return ServeSocket(w, r, "Desk message", s, func(*http.Request, []byte, *item) error { return nil })
	}
	return []Route{
		{ID: "orders.get", Method: "GET", Path: "/orders", Security: "apikey bearer", Scopes: []string{"orders"}, AnyScopes: anyScopes(), Handle: echoPrincipal},
		{ID: "orders.either", Method: "GET", Path: "/either", Security: "bearer", AnyScopes: anyScopes(), Handle: echoPrincipal},
		{ID: "orders.key", Method: "GET", Path: "/key", Security: "apikey", AnyScopes: anyScopes(), Handle: echoPrincipal},
		{ID: "orders.all", Method: "GET", Path: "/all", Security: "apikey bearer", Scopes: []string{"orders", "orders:read"}, Handle: echoPrincipal},
		{ID: "orders.watch", Method: "GET", Path: "/watch", Security: "bearer", Scopes: []string{"orders"}, AnyScopes: anyScopes(), Handle: events},
		{ID: "orders.desk", Method: "GET", Path: "/desk", Security: "bearer", AnyScopes: anyScopes(), Handle: desk},
	}
}

// granted is the verifier of the any-of tests: a token is the list of its
// scopes, separated by commas, as bearer writes it. "none" has no scope, and
// "live" has the scopes that the test sets while it runs.
type granted struct{ live atomic.Pointer[[]string] }

func (g *granted) verify(_ context.Context, tok string) (Principal, error) {
	b, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil {
		return Principal{}, err
	}
	switch string(b) {
	case "bad":
		return Principal{}, errors.New("expired")
	case "none":
		return Principal{Subject: "ana"}, nil
	case "live":
		return Principal{Subject: "ana", Scopes: *g.live.Load()}, nil
	}
	return Principal{Subject: "ana", Scopes: strings.Split(string(b), ",")}, nil
}

// bearer is the Authorization header of a token with these scopes.
func bearer(scopes string) string {
	return "Bearer " + base64.RawURLEncoding.EncodeToString([]byte(scopes))
}

func (g *granted) set(scopes ...string) { g.live.Store(&scopes) }

func anyServer(t *testing.T, routes []Route, opts ...Option) (*Server, *granted, *wires, *records) {
	t.Helper()
	g, u, rec := &granted{}, &wires{opened: make(chan *wire, 100)}, &records{}
	g.set()
	srv, err := New(App{Manifest: []byte(anyManifest), Routes: routes}, append([]Option{
		quiet(), withRateLimit(0, 0), withAPIKeys(testKey), WithBearer(g.verify), WithWebSockets(u, WebSocketOptions{}),
		withNamedAPIKeys(
			apiKeyEntry{Name: "full", Key: keyAnyFull, Scopes: []string{"orders", "orders:admin"}},
			apiKeyEntry{Name: "allof", Key: keyAnyAll, Scopes: []string{"orders"}},
			apiKeyEntry{Name: "alter", Key: keyAnyAlt, Scopes: []string{"orders:read"}},
			apiKeyEntry{Name: "blank", Key: keyAnyNone, Scopes: []string{"other"}},
			apiKeyEntry{Name: "ops", Key: keyOps},
		),
		WithObserver(Observer{StreamEnd: func(_ context.Context, e StreamEvent) {
			rec.mu.Lock()
			rec.ended = append(rec.ended, e)
			rec.mu.Unlock()
		}}),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, g, u, rec
}

// A caller needs every scope of the route and one of its alternatives.
func TestAnyScopes(t *testing.T) {
	srv, _, _, _ := anyServer(t, anyRoutes())
	h := srv.Handler()
	const both = `Bearer error="insufficient_scope", scope="orders orders:read"`
	const one = `Bearer error="insufficient_scope", scope="orders:read"`
	cases := []struct {
		name, path, token, key string
		status                 int
		challenge              string
	}{
		{name: "every scope and the first alternative", path: "/orders", token: "orders,orders:read", status: 200},
		{name: "every scope and the last alternative", path: "/orders", token: "orders,orders:admin", status: 200},
		{name: "every scope and every alternative", path: "/orders", token: "orders:admin,orders,orders:read", status: 200},
		{name: "every scope, no alternative", path: "/orders", token: "orders", status: 403, challenge: both},
		{name: "an alternative, not every scope", path: "/orders", token: "orders:read", status: 403, challenge: both},
		{name: "every alternative, not every scope", path: "/orders", token: "orders:read,orders:admin", status: 403, challenge: both},
		{name: "no scope", path: "/orders", token: "none", status: 403, challenge: both},
		{name: "another scope", path: "/orders", token: "orders,other", status: 403, challenge: both},
		{name: "a prefix of an alternative", path: "/orders", token: "orders,orders:rea", status: 403, challenge: both},
		{name: "an alternative in another case", path: "/orders", token: "orders,ORDERS:READ", status: 403, challenge: both},
		{name: "the alternatives as one scope", path: "/orders", token: "orders,orders:read orders:admin", status: 403, challenge: both},
		{name: "an empty scope", path: "/orders", token: "orders,", status: 403, challenge: both},
		{name: "rejected token", path: "/orders", token: "bad", status: 401, challenge: `ApiKey header="X-API-Key"|Bearer error="invalid_token"`},
		{name: "nothing", path: "/orders", status: 401, challenge: `ApiKey header="X-API-Key"|Bearer`},

		{name: "alternatives alone, first", path: "/either", token: "orders:read", status: 200},
		{name: "alternatives alone, last", path: "/either", token: "orders:admin", status: 200},
		{name: "alternatives alone, none", path: "/either", token: "orders", status: 403, challenge: one},
		{name: "alternatives alone, no scope", path: "/either", token: "none", status: 403, challenge: one},

		{name: "named key, every scope and an alternative", path: "/orders", key: keyAnyFull, status: 200},
		{name: "named key, every scope", path: "/orders", key: keyAnyAll, status: 403, challenge: both},
		{name: "named key, an alternative", path: "/orders", key: keyAnyAlt, status: 403, challenge: both},
		{name: "named key, other scopes", path: "/orders", key: keyAnyNone, status: 403, challenge: both},
		{name: "named key without scopes is not checked", path: "/orders", key: keyOps, status: 200},
		{name: "key of API_KEYS is not checked", path: "/orders", key: testKey, status: 200},
		{name: "token wins over a key that would pass", path: "/orders", token: "orders", key: keyAnyFull, status: 403, challenge: both},

		{name: "key route, an alternative", path: "/key", key: keyAnyAlt, status: 200},
		{name: "key route, another alternative", path: "/key", key: keyAnyFull, status: 200},
		{name: "key route, none", path: "/key", key: keyAnyAll, status: 403},
		{name: "key route, other scopes", path: "/key", key: keyAnyNone, status: 403},
		{name: "key route, key without scopes", path: "/key", key: keyOps, status: 200},
		{name: "key route, key of API_KEYS", path: "/key", key: testKey, status: 200},
		{name: "key route, a token is not read", path: "/key", token: "orders:read", status: 401, challenge: `ApiKey header="X-API-Key"`},

		// A route without alternatives answers as it did before they existed.
		{name: "scopes only, every scope", path: "/all", token: "orders,orders:read", status: 200},
		{name: "scopes only, one missing", path: "/all", token: "orders", status: 403, challenge: both},
		{name: "scopes only, named key", path: "/all", key: keyAnyAll, status: 403, challenge: both},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hdr := map[string]string{}
			if c.token != "" {
				hdr["Authorization"] = bearer(c.token)
			}
			if c.key != "" {
				hdr["X-API-Key"] = c.key
			}
			w := do(h, "GET", c.path, hdr)
			if w.Code != c.status {
				t.Fatalf("status %d, want %d: %s", w.Code, c.status, w.Body)
			}
			if got := strings.Join(w.Header().Values("WWW-Authenticate"), "|"); got != c.challenge {
				t.Errorf("WWW-Authenticate %q, want %q", got, c.challenge)
			}
			switch c.status {
			case 403:
				if p := problemOf(t, w); p.Code != "insufficient_scope" {
					t.Errorf("problem %+v", p)
				}
				if strings.Contains(w.Body.String(), `"ok"`) {
					t.Errorf("the handler ran: %s", w.Body)
				}
			case 200:
				if b := bodyOf(t, w); b["ok"] != true {
					t.Errorf("principal %v", b)
				}
			}
		})
	}
}

// The refusal says in the access log which alternatives were missing, and
// never the credential.
func TestAnyScopesAccessLog(t *testing.T) {
	var buf bytes.Buffer
	srv, _, _, _ := anyServer(t, anyRoutes(), WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))))
	h := srv.Handler()
	do(h, "GET", "/orders", map[string]string{"Authorization": bearer("orders")})
	do(h, "GET", "/key", map[string]string{"X-API-Key": keyAnyAll})
	do(h, "GET", "/orders", map[string]string{"Authorization": bearer("other")})
	var lines []map[string]any
	for l := range strings.Lines(buf.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		if m["msg"] == "request" {
			lines = append(lines, m)
		}
	}
	if len(lines) != 3 {
		t.Fatalf("%d access lines: %s", len(lines), &buf)
	}
	const reason = "missing one of the scopes orders:read orders:admin"
	if lines[0]["auth_error"] != reason || lines[0]["subject"] != "ana" || lines[0]["status"] != float64(403) {
		t.Errorf("token: %v", lines[0])
	}
	if lines[1]["auth_error"] != reason || lines[1]["subject"] != "apikey:allof" {
		t.Errorf("key: %v", lines[1])
	}
	// The scopes that are all required are checked first.
	if lines[2]["auth_error"] != "missing scope orders" {
		t.Errorf("order of the checks: %v", lines[2])
	}
	if strings.Contains(buf.String(), keyAnyAll) {
		t.Error("a key reached the logs")
	}

	// A long list does not make a long line.
	long := make([]string, maxAnyScopes)
	for i := range long {
		long[i] = fmt.Sprintf("%s:%d", strings.Repeat("s", 120), i)
	}
	a := &routeAuth{anyScopes: long}
	if got := a.missingAny(); len(got) > 220 || !strings.HasPrefix(got, "missing one of the scopes sss") {
		t.Errorf("reason of %d bytes: %q", len(got), got)
	}
}

// What New accepts in Route.AnyScopes, and what each accepted value requires.
func TestAnyScopesOfARoute(t *testing.T) {
	route := func(security string, scopes, any []string) []Route {
		return []Route{{ID: "orders.get", Method: "GET", Path: "/orders", Security: security, Scopes: scopes, AnyScopes: any, Handle: echoPrincipal}}
	}
	many := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("s%d", i)
		}
		return out
	}
	refused := map[string]struct {
		routes []Route
		want   string
	}{
		"public":            {route("none", nil, anyScopes()), "dovela: route orders.get: scopes need apikey or bearer security"},
		"no security":       {route("", nil, anyScopes()), "dovela: route orders.get: scopes need apikey or bearer security"},
		"too many":          {route("bearer", nil, many(17)), "dovela: route orders.get: AnyScopes lists 17 scopes; the limit is 16"},
		"empty scope":       {route("bearer", nil, []string{"a", ""}), `dovela: route orders.get: invalid scope "" in AnyScopes`},
		"space":             {route("bearer", nil, []string{"a b", "c"}), `dovela: route orders.get: invalid scope "a b" in AnyScopes`},
		"quote":             {route("bearer", nil, []string{"a", `b"c`}), `dovela: route orders.get: invalid scope "b\"c" in AnyScopes`},
		"backslash":         {route("bearer", nil, []string{`a\b`, "c"}), `dovela: route orders.get: invalid scope "a\\b" in AnyScopes`},
		"line break":        {route("bearer", nil, []string{"a\r\nX-Injected: 1", "c"}), `dovela: route orders.get: invalid scope "a\r\nX-Injected: 1" in AnyScopes`},
		"not ASCII":         {route("bearer", nil, []string{"a", "órdenes"}), `dovela: route orders.get: invalid scope "órdenes" in AnyScopes`},
		"control character": {route("bearer", nil, []string{"a\x00", "b"}), `dovela: route orders.get: invalid scope "a\x00" in AnyScopes`},
		"too long":          {route("bearer", nil, []string{strings.Repeat("a", 129), "b"}), "in AnyScopes"},
	}
	for name, c := range refused {
		t.Run("refused/"+name, func(t *testing.T) {
			g := &granted{}
			_, err := New(App{Manifest: []byte(anyManifest), Routes: c.routes}, quiet(), withAPIKeys(testKey), WithBearer(g.verify))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("New: %v, want %q", err, c.want)
			}
		})
	}

	accepted := map[string]struct {
		any     []string
		allowed []string // tokens that pass
		denied  []string
	}{
		"nil is no requirement":   {nil, []string{"none", "x"}, nil},
		"empty is no requirement": {[]string{}, []string{"none", "x"}, nil},
		"one alternative":         {[]string{"a"}, []string{"a", "b,a"}, []string{"none", "b", "A"}},
		"the same twice":          {[]string{"a", "a"}, []string{"a"}, []string{"none", "b"}},
		"sixteen":                 {many(16), []string{"s0", "s15", "x,s7"}, []string{"none", "s16", "s"}},
		"odd characters":          {[]string{"https://api.example/orders.read", "a|b", "*", "a,b"}, []string{"https://api.example/orders.read", "a|b", "*"}, []string{"none", "a", "b", "https://api.example/orders", "a|b|*"}},
		"longest scope":           {[]string{strings.Repeat("a", 128), "b"}, []string{strings.Repeat("a", 128), "b"}, []string{strings.Repeat("a", 127), "none"}},
	}
	for name, c := range accepted {
		t.Run("accepted/"+name, func(t *testing.T) {
			srv, _, _, _ := anyServer(t, route("bearer", nil, c.any))
			for _, tok := range c.allowed {
				if w := do(srv.Handler(), "GET", "/orders", map[string]string{"Authorization": bearer(tok)}); w.Code != 200 {
					t.Errorf("token %q: %d %s", tok, w.Code, w.Body)
				}
			}
			for _, tok := range c.denied {
				w := do(srv.Handler(), "GET", "/orders", map[string]string{"Authorization": bearer(tok)})
				if w.Code != 403 {
					t.Errorf("token %q: %d %s", tok, w.Code, w.Body)
				}
				if got, want := w.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="`+c.any[0]+`"`; got != want {
					t.Errorf("challenge %q, want %q", got, want)
				}
			}
		})
	}

	// The requirement is the one of the route: a manifest that does not list
	// the route, or lists it without alternatives, removes nothing.
	t.Run("not in the manifest", func(t *testing.T) {
		r := route("bearer", []string{"orders"}, anyScopes())
		r[0].ID, r[0].Path = "orders.unlisted", "/unlisted"
		srv, _, _, _ := anyServer(t, r)
		for tok, want := range map[string]int{"orders,orders:admin": 200, "orders": 403, "orders:admin": 403} {
			if w := do(srv.Handler(), "GET", "/unlisted", map[string]string{"Authorization": bearer(tok)}); w.Code != want {
				t.Errorf("token %q: %d, want %d", tok, w.Code, want)
			}
		}
	})
	t.Run("manifest without them", func(t *testing.T) {
		r := route("apikey bearer", []string{"orders"}, anyScopes())
		r[0].ID, r[0].Path = "orders.all", "/all"
		srv, _, _, _ := anyServer(t, r)
		if w := do(srv.Handler(), "GET", "/all", map[string]string{"Authorization": bearer("orders")}); w.Code != 403 {
			t.Errorf("%d %s", w.Code, w.Body)
		}
	})
	// A route of code generated before the field existed has none, and
	// authorizes as before: the manifest does not add a requirement either.
	t.Run("route without them", func(t *testing.T) {
		r := route("apikey bearer", []string{"orders"}, nil)
		srv, _, _, _ := anyServer(t, r)
		if w := do(srv.Handler(), "GET", "/orders", map[string]string{"Authorization": bearer("orders")}); w.Code != 200 {
			t.Errorf("%d %s", w.Code, w.Body)
		}
		a, err := srv.resolveAuth(r[0], "X-API-Key")
		if err != nil || a.anyScopes != nil || !a.grantsAny(Principal{}) {
			t.Errorf("%+v %v", a, err)
		}
	})

	// The route keeps its own list: a caller that changes the slice it gave
	// to New changes nothing.
	t.Run("copied", func(t *testing.T) {
		r := route("bearer", nil, []string{"a", "b"})
		srv, _, _, _ := anyServer(t, r)
		r[0].AnyScopes[0], r[0].AnyScopes[1] = "x", "y"
		if w := do(srv.Handler(), "GET", "/orders", map[string]string{"Authorization": bearer("x")}); w.Code != 403 {
			t.Errorf("%d %s", w.Code, w.Body)
		}
	})
}

// With named keys that have scopes, a route that only has alternatives is a
// route with scopes: the startup warning about keys that restrict nothing
// must not appear.
func TestAnyScopesCountAsScopes(t *testing.T) {
	var buf bytes.Buffer
	r := []Route{{ID: "orders.key", Method: "GET", Path: "/key", Security: "apikey", AnyScopes: anyScopes(), Handle: echoPrincipal}}
	srv, _, _, _ := anyServer(t, r, WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))))
	if !srv.scopedRoutes {
		t.Error("a route with alternatives does not count as a route with scopes")
	}
}

// A simulation runs as a caller with every scope of the endpoint and its
// first alternative only.
func TestAnyScopesSimulation(t *testing.T) {
	srv, _, _, _ := anyServer(t, anyRoutes())
	m, err := model.Decode([]byte(anyManifest))
	if err != nil {
		t.Fatal(err)
	}
	begin := func(ctx context.Context) (context.Context, func() error, error) {
		return ctx, func() error { return nil }, nil
	}
	for id, want := range map[string][]any{
		"orders.get": {"orders", "orders:read"},
		"orders.all": {"orders", "orders:read"},
	} {
		ep, _ := m.Endpoint(id)
		res, err := sim.Run(context.Background(), srv.Handler(), begin, ep, sim.Request{})
		if err != nil {
			t.Fatal(err)
		}
		var b map[string]any
		if err := json.Unmarshal(res.Body, &b); err != nil {
			t.Fatal(err)
		}
		got, _ := b["scopes"].([]any)
		if res.Status != 200 || b["subject"] != "simulation" || !slices.Equal(got, want) {
			t.Errorf("%s: %d %v, want scopes %v", id, res.Status, b, want)
		}
	}

	// Without scopes of any kind, the principal has none, as before.
	h, _ := authServer(t)
	am, err := model.Decode([]byte(authManifest))
	if err != nil {
		t.Fatal(err)
	}
	ep, _ := am.Endpoint("docs.read")
	res, err := sim.Run(context.Background(), h, begin, ep, sim.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(res.Body, []byte(`"scopes":null`)) {
		t.Errorf("principal of a route without scopes: %s", res.Body)
	}

	// The principal does not hold the other alternatives, and the list of
	// the route is not the one it holds.
	a, err := srv.resolveAuth(anyRoutes()[0], "X-API-Key")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/orders", nil)
	p, err := srv.authenticate(req.WithContext(sim.Mark(req.Context())), a, nil)
	if err != nil || !p.HasScope("orders") || !p.HasScope("orders:read") || p.HasScope("orders:admin") || len(p.Scopes) != 2 {
		t.Fatalf("%+v %v", p, err)
	}
	p.Scopes[0] = "changed"
	if a.scopes[0] != "orders" || a.anyScopes[0] != "orders:read" {
		t.Errorf("the principal shares the list of the route: %+v", a)
	}
}

// An open event stream ends when the caller loses every alternative.
func TestAnyScopesStream(t *testing.T) {
	srv, g, _, rec := anyServer(t, anyRoutes(), tune(func(s *streamSettings) { s.recheck = 20 * time.Millisecond }))
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()

	for _, tok := range []string{"orders", "orders:read", "none"} {
		resp, _ := open(t, ts.URL+"/watch", "Authorization", bearer(tok))
		if resp.StatusCode != 403 || resp.Header.Get("WWW-Authenticate") != `Bearer error="insufficient_scope", scope="orders orders:read"` {
			t.Fatalf("token %q: %d %v", tok, resp.StatusCode, resp.Header)
		}
	}

	g.set("orders", "orders:read")
	resp, r := open(t, ts.URL+"/watch", "Authorization", bearer("live"))
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	block(t, r)
	block(t, r)
	// Another alternative is as good.
	g.set("orders", "orders:admin")
	time.Sleep(150 * time.Millisecond)
	rec.mu.Lock()
	n := len(rec.ended)
	rec.mu.Unlock()
	if n != 0 {
		t.Fatal("the stream ended for a caller that still holds an alternative")
	}
	g.set("orders")
	b := readProblemBlock(t, r)
	if !strings.Contains(b, `"status":403`) || !strings.Contains(b, "insufficient_scope") {
		t.Error(b)
	}
	if e := rec.reason(t); e.Reason != "credentials" {
		t.Errorf("%+v", e)
	}
}

// readProblemBlock reads blocks up to the one that carries a problem.
func readProblemBlock(t *testing.T, r interface{ ReadString(byte) (string, error) }) string {
	t.Helper()
	for {
		out := ""
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				if err == io.EOF {
					t.Fatalf("the stream ended without a problem, after %q", out)
				}
				t.Fatal(err)
			}
			if l == "\n" {
				break
			}
			out += l
		}
		if strings.HasPrefix(out, "event: dovela.problem\n") {
			return out
		}
	}
}

// A WebSocket is refused before the upgrade without an alternative, and
// closed when the caller loses it.
func TestAnyScopesSocket(t *testing.T) {
	srv, g, u, rec := anyServer(t, anyRoutes(), tune(func(s *streamSettings) {
		s.heartbeat, s.writeTimeout, s.recheck = 20*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond
	}))
	for _, tok := range []string{"orders", "none"} {
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, upgradeRequest("/desk", "Authorization", bearer(tok)))
		if w.Code != 403 || w.Header().Get("WWW-Authenticate") != `Bearer error="insufficient_scope", scope="orders:read"` {
			t.Fatalf("token %q: %d %v", tok, w.Code, w.Header())
		}
	}
	select {
	case <-u.opened:
		t.Fatal("a conversation opened without an alternative")
	default:
	}

	g.set("orders:admin")
	conn := dial(t, srv, u, "/desk", "Authorization", bearer("live"))
	g.set("orders")
	if code, reason := conn.ended(t); code != 3000 || reason != "credentials" {
		t.Errorf("%d %q", code, reason)
	}
	if e := rec.reason(t); e.Reason != "credentials" {
		t.Errorf("%+v", e)
	}
}

// Other transports reach the same check, and see the alternatives in the
// description of the operation.
func TestAnyScopesInvoke(t *testing.T) {
	srv, _, _, _ := anyServer(t, anyRoutes())
	op, ok := srv.Operation("orders.get")
	if !ok || !slices.Equal(op.Scopes, []string{"orders"}) || !slices.Equal(op.AnyScopes, anyScopes()) {
		t.Fatalf("%+v", op)
	}
	if all, _ := srv.Operation("orders.all"); all.AnyScopes != nil {
		t.Errorf("operation without alternatives: %+v", all.AnyScopes)
	}

	for _, transport := range []string{"", "grpc", "messaging"} {
		for tok, want := range map[string]int{"orders,orders:admin": 200, "orders": 403, "orders:read": 403, "none": 403, "bad": 401} {
			r, err := srv.Invoke(t.Context(), Call{Operation: "orders.get", Transport: transport, Header: http.Header{"Authorization": {bearer(tok)}}})
			if err != nil || r.Status != want {
				t.Fatalf("%s token %q: %v %d %s, want %d", transport, tok, err, r.Status, r.Body, want)
			}
			if want == 403 {
				if p := r.Problem(); p == nil || p.Code != "insufficient_scope" {
					t.Errorf("problem %+v", p)
				}
				if got := r.Header.Get("WWW-Authenticate"); got != `Bearer error="insufficient_scope", scope="orders orders:read"` {
					t.Errorf("challenge %q", got)
				}
			}
		}
		for key, want := range map[string]int{keyAnyFull: 200, keyAnyAll: 403, keyAnyAlt: 403, keyOps: 200, testKey: 200} {
			r, err := srv.Invoke(t.Context(), Call{Operation: "orders.get", Transport: transport, Header: http.Header{"X-Api-Key": {key}}})
			if err != nil || r.Status != want {
				t.Fatalf("%s key: %v %d %s, want %d", transport, err, r.Status, r.Body, want)
			}
		}
	}
}
