package dovela

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/live"
	"github.com/LautaroTiamat/dovela/rt"
)

// The dates of the endpoints of lifecycleManifest, and the header values
// that the server must send for them.
const (
	oldDates       = `"deprecated": true, "deprecation": "2026-06-01T00:00:00Z", "sunset": "2027-01-01T12:30:00Z"`
	wantDeprecated = "@1780272000"
	wantSunset     = "Fri, 01 Jan 2027 12:30:00 GMT"
)

const lifecycleManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Old", "version": "1.0.0", "module": "example.com/old"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "old.get", "method": "GET", "path": "/old", "summary": "Reads.", "security": "none", "status": 200, "simulable": true, ` + oldDates + `, "responses": [{"status": 200, "description": "ok", "headers": [{"name": "ETag"}]}]},
    {"id": "old.secret", "method": "GET", "path": "/secret", "summary": "Reads.", "security": "apikey bearer", "status": 200, ` + oldDates + `},
    {"id": "old.create", "method": "POST", "path": "/old", "summary": "Writes.", "security": "none", "status": 201, ` + oldDates + `},
    {"id": "old.own", "method": "POST", "path": "/own", "summary": "Writes.", "security": "none", "status": 200, ` + oldDates + `, "responses": [{"status": 200, "description": "ok", "headers": [{"name": "Deprecation"}]}]},
    {"id": "old.slow", "method": "GET", "path": "/slow", "summary": "Waits.", "security": "none", "status": 200, ` + oldDates + `},
    {"id": "old.watch", "method": "GET", "path": "/watch", "summary": "Sends.", "security": "none", "status": 200, "stream": true, ` + oldDates + `},
    {"id": "old.desk", "method": "GET", "path": "/desk", "summary": "Talks.", "security": "none", "status": 101, "stream": true, "message": {"name": "Item"}, ` + oldDates + `},
    {"id": "old.sunset", "method": "GET", "path": "/sunset", "summary": "Reads.", "security": "none", "status": 200, "sunset": "2027-01-01T12:30:00Z"},
    {"id": "old.deprecated", "method": "GET", "path": "/deprecated", "summary": "Reads.", "security": "none", "status": 200, "deprecated": true, "deprecation": "2026-06-01T00:00:00Z"},
    {"id": "new.get", "method": "GET", "path": "/new", "summary": "Reads.", "security": "none", "status": 200, "deprecated": true}
  ],
  "schemas": [{"name": "Item", "type": "object", "properties": [{"name": "n", "type": "integer"}]}]
}`

// lifecycleUpgrader records the headers that the answer of each handshake
// had when the connection was taken.
type lifecycleUpgrader struct {
	*wires
	mu      sync.Mutex
	headers []http.Header
}

func (u *lifecycleUpgrader) Upgrade(w http.ResponseWriter, r *http.Request, protocol string) (WebSocketConn, error) {
	u.mu.Lock()
	u.headers = append(u.headers, w.Header().Clone())
	u.mu.Unlock()
	return u.wires.Upgrade(w, r, protocol)
}

type lifecycleApp struct {
	srv     *Server
	u       *lifecycleUpgrader
	release chan struct{} // closed to let the handlers of /slow answer
	entered chan struct{} // one value per request that reached /slow
}

func lifecycleRoutes(a *lifecycleApp) []Route {
	ok := func(w http.ResponseWriter, _ *http.Request) error {
		return rt.WriteResponse(w, 200, 0, http.Header{"ETag": {`"v1"`}}, map[string]int{"n": 1})
	}
	create := func(w http.ResponseWriter, r *http.Request) error {
		var in struct {
			N    int    `json:"n"`
			Fail string `json:"fail"`
		}
		if err := rt.DecodeJSON(r, &in); err != nil {
			return err
		}
		switch in.Fail {
		case "fault":
			return fault.NotFound("thing_not_found", "No such thing.")
		case "panic":
			panic("kaboom")
		case "add":
			// A handler that adds a value to the map of this response.
			w.Header().Add("Sunset", "extra")
		}
		v := rt.NewViolations(r)
		rt.Min(v, "n", in.N, 0)
		if err := v.Err(); err != nil {
			return err
		}
		return rt.WriteJSON(w, 201, in)
	}
	own := func(w http.ResponseWriter, r *http.Request) error {
		var in struct{}
		if err := rt.DecodeJSON(r, &in); err != nil {
			return err
		}
		return rt.WriteResponse(w, 200, 0, http.Header{"Deprecation": {"@86400"}}, in)
	}
	slow := func(w http.ResponseWriter, r *http.Request) error {
		a.entered <- struct{}{}
		select {
		case <-a.release:
		case <-r.Context().Done():
			return r.Context().Err()
		}
		return rt.WriteJSON(w, 200, 1)
	}
	watch := func(w http.ResponseWriter, r *http.Request) error {
		return ServeEvents(w, r, live.Events[item](func(yield func(live.Event[item], error) bool) {
			yield(live.Event[item]{Data: item{N: 1}}, nil)
		}))
	}
	desk := func(w http.ResponseWriter, r *http.Request) error {
		s := live.Socket[item, item]{Receive: func(context.Context, item) error { return nil }}
		return ServeSocket(w, r, "Desk message", s, func(*http.Request, []byte, *item) error { return nil })
	}
	return []Route{
		{ID: "old.get", Method: "GET", Path: "/old", Security: "none", Handle: ok},
		{ID: "old.secret", Method: "GET", Path: "/secret", Security: "apikey bearer", Handle: ok},
		{ID: "old.create", Method: "POST", Path: "/old", Security: "none", Handle: create},
		{ID: "old.own", Method: "POST", Path: "/own", Security: "none", Handle: own},
		{ID: "old.slow", Method: "GET", Path: "/slow", Security: "none", Handle: slow},
		{ID: "old.watch", Method: "GET", Path: "/watch", Security: "none", Handle: watch},
		{ID: "old.desk", Method: "GET", Path: "/desk", Security: "none", Handle: desk},
		{ID: "old.sunset", Method: "GET", Path: "/sunset", Security: "none", Handle: ok},
		{ID: "old.deprecated", Method: "GET", Path: "/deprecated", Security: "none", Handle: ok},
		{ID: "new.get", Method: "GET", Path: "/new", Security: "none", Handle: ok},
		{ID: "new.unlisted", Method: "GET", Path: "/unlisted", Security: "none", Handle: ok},
	}
}

func lifecycleServer(t *testing.T, opts ...Option) *lifecycleApp {
	t.Helper()
	a := &lifecycleApp{
		u:       &lifecycleUpgrader{wires: &wires{opened: make(chan *wire, 100)}},
		release: make(chan struct{}), entered: make(chan struct{}, 100),
	}
	srv, err := New(App{Manifest: []byte(lifecycleManifest), Routes: lifecycleRoutes(a)}, append([]Option{
		quiet(), withRateLimit(0, 0), withAPIKeys(testKey), WithWebSockets(a.u, WebSocketOptions{}),
		WithBearer(func(_ context.Context, tok string) (Principal, error) {
			if tok != "good" {
				return Principal{}, fault.Unauthenticated("invalid_token", "No.")
			}
			return Principal{Subject: "ana"}, nil
		}),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	a.srv = srv
	return a
}

// dates checks that h carries exactly these values of the two headers ("":
// the header is absent).
func dates(t *testing.T, what string, h http.Header, deprecation, sunset string) {
	t.Helper()
	for name, want := range map[string]string{"Deprecation": deprecation, "Sunset": sunset} {
		got := h.Values(name)
		if want == "" && len(got) != 0 || want != "" && !slices.Equal(got, []string{want}) {
			t.Errorf("%s: %s %q, want %q", what, name, got, want)
		}
	}
}

func postJSON(h http.Handler, path, body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Every response that the route writes carries the dates, the errors of the
// framework included.
func TestLifecycleHeaders(t *testing.T) {
	a := lifecycleServer(t, withMaxBodyBytes(1<<10))
	h := a.srv.Handler()
	for name, c := range map[string]struct {
		w      *httptest.ResponseRecorder
		status int
		code   string
	}{
		"success":          {do(h, "GET", "/old", nil), 200, ""},
		"not modified":     {do(h, "GET", "/old", map[string]string{"If-None-Match": `"v1"`}), 304, ""},
		"created":          {postJSON(h, "/old", `{"n":1}`, nil), 201, ""},
		"no credentials":   {do(h, "GET", "/secret", nil), 401, "invalid_token"},
		"wrong key":        {do(h, "GET", "/secret", map[string]string{"X-API-Key": "wrong"}), 401, "invalid_api_key"},
		"rejected token":   {do(h, "GET", "/secret", map[string]string{"Authorization": "Bearer bad"}), 401, "invalid_token"},
		"with credentials": {do(h, "GET", "/secret", map[string]string{"X-API-Key": testKey}), 200, ""},
		"malformed body":   {postJSON(h, "/old", `{"n":`, nil), 400, "invalid_json"},
		"validation":       {postJSON(h, "/old", `{"n":-1}`, nil), 400, "invalid_input"},
		"body too large":   {postJSON(h, "/old", `{"fail":"`+strings.Repeat("x", 2<<10)+`"}`, nil), 413, "body_too_large"},
		"media type":       {postJSON(h, "/old", `{"n":1}`, map[string]string{"Content-Type": "text/plain"}), 400, "unsupported_media_type"},
		"error of the app": {postJSON(h, "/old", `{"fail":"fault"}`, nil), 404, "thing_not_found"},
		"panic":            {postJSON(h, "/old", `{"fail":"panic"}`, nil), 500, "internal_error"},
	} {
		if c.w.Code != c.status {
			t.Errorf("%s: status %d, want %d: %s", name, c.w.Code, c.status, c.w.Body)
			continue
		}
		if c.code != "" {
			if p := problemOf(t, c.w); p.Code != c.code {
				t.Errorf("%s: code %q, want %q", name, p.Code, c.code)
			}
		}
		dates(t, name, c.w.Header(), wantDeprecated, wantSunset)
	}

	// Each endpoint has its own dates.
	dates(t, "sunset alone", do(h, "GET", "/sunset", nil).Header(), "", wantSunset)
	dates(t, "deprecation alone", do(h, "GET", "/deprecated", nil).Header(), wantDeprecated, "")
	dates(t, "deprecated without a date", do(h, "GET", "/new", nil).Header(), "", "")
	dates(t, "not in the manifest", do(h, "GET", "/unlisted", nil).Header(), "", "")

	// What is answered before a route takes the request has none.
	dates(t, "not found", do(h, "GET", "/nothing", nil).Header(), "", "")
	if w := do(h, "PUT", "/old", nil); w.Code != 405 {
		t.Errorf("PUT: %d", w.Code)
	} else {
		dates(t, "method not allowed", w.Header(), "", "")
	}
	dates(t, "health", do(h, "GET", "/healthz", nil).Header(), "", "")
}

// A response of a route without dates has the headers it had before.
func TestLifecycleAbsent(t *testing.T) {
	a := lifecycleServer(t)
	w := do(a.srv.Handler(), "GET", "/new", nil)
	var names []string
	for k := range w.Header() {
		names = append(names, k)
	}
	slices.Sort(names)
	want := "Cache-Control,Content-Security-Policy,Content-Type,Cross-Origin-Resource-Policy,Etag,Referrer-Policy,X-Content-Type-Options,X-Frame-Options,X-Request-Id"
	if got := strings.Join(names, ","); got != want {
		t.Errorf("headers %s, want %s", got, want)
	}
	if l, err := resolveLifecycle(nil); err != nil || l != (routeLifecycle{}) {
		t.Errorf("no endpoint: %+v %v", l, err)
	}
	if l, err := resolveLifecycle(&model.Endpoint{ID: "x", Deprecated: true}); err != nil || l != (routeLifecycle{}) {
		t.Errorf("no dates: %+v %v", l, err)
	}
	hd := http.Header{}
	routeLifecycle{}.set(hd)
	if len(hd) != 0 {
		t.Errorf("%v", hd)
	}
}

// The limits that a route applies answer 429 with the dates; the limit of
// the server, which answers before any route, does not.
func TestLifecycleRateLimits(t *testing.T) {
	t.Run("per caller", func(t *testing.T) {
		a := lifecycleServer(t, withCallerRateLimit(0.001, 1))
		h := a.srv.Handler()
		key := map[string]string{"X-API-Key": testKey}
		if w := do(h, "GET", "/secret", key); w.Code != 200 {
			t.Fatal(w.Code)
		}
		w := do(h, "GET", "/secret", key)
		if w.Code != 429 || w.Header().Get("Retry-After") == "" {
			t.Fatalf("%d %v", w.Code, w.Header())
		}
		dates(t, "caller limit", w.Header(), wantDeprecated, wantSunset)
	})
	t.Run("in flight per client", func(t *testing.T) {
		a := lifecycleServer(t, withMaxInFlightPerClient(1))
		h := a.srv.Handler()
		done := make(chan *httptest.ResponseRecorder)
		go func() { done <- do(h, "GET", "/slow", nil) }()
		<-a.entered
		w := do(h, "GET", "/slow", nil)
		if w.Code != 429 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		dates(t, "in flight", w.Header(), wantDeprecated, wantSunset)
		close(a.release)
		dates(t, "the first", (<-done).Header(), wantDeprecated, wantSunset)
	})
	t.Run("server", func(t *testing.T) {
		a := lifecycleServer(t, withRateLimit(0.001, 1))
		h := a.srv.Handler()
		dates(t, "first", do(h, "GET", "/old", nil).Header(), wantDeprecated, wantSunset)
		w := do(h, "GET", "/old", nil)
		if w.Code != 429 {
			t.Fatalf("%d", w.Code)
		}
		dates(t, "server limit", w.Header(), "", "")
	})
	t.Run("timeout", func(t *testing.T) {
		a := lifecycleServer(t, withTimeouts(requestTimeouts{Handler: 30 * time.Millisecond}))
		w := do(a.srv.Handler(), "GET", "/slow", nil)
		if w.Code != 503 && w.Code != 504 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		dates(t, "timeout", w.Header(), wantDeprecated, wantSunset)
	})
}

// A preflight, a simulation that leads to another endpoint and an invocation
// that leads to another operation were not meant for the endpoint.
func TestLifecycleNotForTheEndpoint(t *testing.T) {
	a := lifecycleServer(t, withCORS("https://app.example.com"))
	h := a.srv.Handler()
	w := do(h, "OPTIONS", "/old", map[string]string{"Origin": "https://app.example.com", "Access-Control-Request-Method": "GET"})
	if w.Code != 204 {
		t.Fatalf("preflight: %d", w.Code)
	}
	dates(t, "preflight", w.Header(), "", "")
	// The real request of that origin may read them.
	w = do(h, "GET", "/old", map[string]string{"Origin": "https://app.example.com"})
	dates(t, "cross-origin", w.Header(), wantDeprecated, wantSunset)
	if got := w.Header().Get("Access-Control-Expose-Headers"); got != "X-Request-ID, Location, Retry-After, ETag, Deprecation, Sunset" {
		t.Errorf("Expose-Headers %q", got)
	}

	begin := func(ctx context.Context) (context.Context, func() error, error) {
		return ctx, func() error { return nil }, nil
	}
	chain := a.srv.withMiddleware(a.srv.routes, false)
	forged := &model.Endpoint{ID: "new.get", Method: "GET", Path: "/old", Simulable: true}
	res, err := sim.Run(context.Background(), chain, begin, forged, sim.Request{})
	if err != nil || res.Status != http.StatusConflict {
		t.Fatalf("%v %+v", err, res)
	}
	if res.Headers["Deprecation"] != "" || res.Headers["Sunset"] != "" {
		t.Errorf("simulation mismatch: %v", res.Headers)
	}
	// The simulation of the endpoint itself has them.
	ep, _ := a.srv.manifest.Endpoint("old.get")
	res, err = sim.Run(context.Background(), chain, begin, ep, sim.Request{})
	if err != nil || res.Status != 200 || res.Headers["Deprecation"] != wantDeprecated || res.Headers["Sunset"] != wantSunset {
		t.Errorf("simulation: %v %+v", err, res)
	}

	req, _ := http.NewRequestWithContext(context.WithValue(context.Background(), invocationKey{}, &invocation{target: "new.get", internal: true}), "GET", "http://dovela.invoke/old", nil)
	rw := &resultWriter{header: http.Header{}, status: 200}
	a.srv.handler.ServeHTTP(rw, req)
	if rw.status != 404 {
		t.Fatalf("invocation of another operation: %d", rw.status)
	}
	dates(t, "invocation mismatch", rw.header, "", "")
}

// An endpoint that has dates in the manifest and no route stops New: the
// headers that it announces would never be sent.
func TestLifecycleNeedsARoute(t *testing.T) {
	for _, dates := range []string{`"deprecated": true, "deprecation": "2026-06-01T00:00:00Z"`, `"sunset": "2027-01-01T12:30:00Z"`, oldDates} {
		manifest := strings.Replace(lifecycleManifest, `{"id": "new.get",`,
			`{"id": "old.orphan", "method": "GET", "path": "/orphan", "summary": "Reads.", "security": "none", "status": 200, `+dates+`},
    {"id": "new.get",`, 1)
		a := &lifecycleApp{release: make(chan struct{}), entered: make(chan struct{}, 1)}
		_, err := New(App{Manifest: []byte(manifest), Routes: lifecycleRoutes(a)}, quiet(), withAPIKeys(testKey),
			WithBearer(func(context.Context, string) (Principal, error) { return Principal{}, nil }),
			WithWebSockets(&wires{opened: make(chan *wire, 1)}, WebSocketOptions{}))
		if want := "dovela: endpoint old.orphan declares dates in the manifest but has no route: the routes and the manifest do not come from the same generation; regenerate the code"; err == nil || err.Error() != want {
			t.Errorf("%s: New: %v, want %q", dates, err, want)
		}
	}
	// Without dates, an endpoint without a route is accepted, as it was.
	manifest := strings.Replace(lifecycleManifest, `{"id": "new.get",`,
		`{"id": "old.orphan", "method": "GET", "path": "/orphan", "summary": "Reads.", "security": "none", "status": 200, "deprecated": true},
    {"id": "new.get",`, 1)
	a := &lifecycleApp{release: make(chan struct{}), entered: make(chan struct{}, 1)}
	if _, err := New(App{Manifest: []byte(manifest), Routes: lifecycleRoutes(a)}, quiet(), withAPIKeys(testKey),
		WithBearer(func(context.Context, string) (Principal, error) { return Principal{}, nil }),
		WithWebSockets(&wires{opened: make(chan *wire, 1)}, WebSocketOptions{})); err != nil {
		t.Errorf("an endpoint without dates and without a route: %v", err)
	}
}

// The CORS list of an application without dates is the one it was.
func TestLifecycleCORS(t *testing.T) {
	const base = "X-Request-ID, Location, Retry-After, ETag"
	m, err := model.Decode([]byte(lifecycleManifest))
	if err != nil {
		t.Fatal(err)
	}
	if got := corsExposeHeaders(m); got != base+", Deprecation, Sunset" {
		t.Errorf("with dates %q", got)
	}
	// The dates alone expose both headers: old.own also documents one of
	// them with //dovela:header.
	own := m.Endpoints[3].Responses
	m.Endpoints[3].Responses = nil
	if got := corsExposeHeaders(m); got != base+", Deprecation, Sunset" {
		t.Errorf("from the dates alone %q", got)
	}
	m.Endpoints[3].Responses = own
	for i := range m.Endpoints {
		m.Endpoints[i].Deprecation = ""
	}
	if got := corsExposeHeaders(m); got != base+", Deprecation, Sunset" {
		// old.own documents the header with //dovela:header.
		t.Errorf("documented by hand %q", got)
	}
	m.Endpoints[3].Responses = nil
	if got := corsExposeHeaders(m); got != base+", Sunset" {
		t.Errorf("sunset only %q", got)
	}
	for i := range m.Endpoints {
		m.Endpoints[i].Sunset = ""
	}
	if got := corsExposeHeaders(m); got != base {
		t.Errorf("without dates %q", got)
	}
	plain, err := model.Decode([]byte(testManifest))
	if err != nil {
		t.Fatal(err)
	}
	if got := corsExposeHeaders(plain); got != base {
		t.Errorf("an application without the directives %q", got)
	}
}

// The values of the route replace what was set before it, a middleware for
// example, and a route without dates leaves the headers as they are.
func TestLifecycleReplacesEarlierValues(t *testing.T) {
	h := http.Header{"Deprecation": {"@1"}, "Sunset": {"Thu, 01 Jan 1970 00:00:00 GMT"}, "Etag": {`"v"`}}
	routeLifecycle{deprecation: wantDeprecated, sunset: wantSunset}.set(h)
	if d, s := h.Values("Deprecation"), h.Values("Sunset"); len(d) != 1 || d[0] != wantDeprecated || len(s) != 1 || s[0] != wantSunset || h.Get("Etag") != `"v"` || len(h) != 3 {
		t.Errorf("%v", h)
	}
	h = http.Header{"Sunset": {"Thu, 01 Jan 1970 00:00:00 GMT"}}
	routeLifecycle{}.set(h)
	if len(h) != 1 || h.Get("Sunset") != "Thu, 01 Jan 1970 00:00:00 GMT" {
		t.Errorf("a route without dates changed the headers: %v", h)
	}
}

// A handler that sets one of the headers replaces the value of the server,
// and a response never has the values of another one.
func TestLifecycleHandlerValues(t *testing.T) {
	a := lifecycleServer(t, WithIdempotency(nil, time.Hour))
	h := a.srv.Handler()

	w := postJSON(h, "/own", `{}`, nil)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	dates(t, "handler value", w.Header(), "@86400", wantSunset)

	// The value that the handler added to its response is gone in the next.
	w = postJSON(h, "/old", `{"fail":"add"}`, nil)
	if got := w.Header().Values("Sunset"); !slices.Equal(got, []string{wantSunset, "extra"}) {
		t.Fatalf("Sunset %q", got)
	}
	dates(t, "next response", postJSON(h, "/old", `{"n":1}`, nil).Header(), wantDeprecated, wantSunset)

	// A replay has the dates of today, once: the stored response does not
	// hold them.
	key := map[string]string{"Idempotency-Key": "k-1"}
	first := postJSON(h, "/old", `{"n":7}`, key)
	again := postJSON(h, "/old", `{"n":7}`, key)
	if first.Code != 201 || again.Code != 201 || again.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("%d %d %v", first.Code, again.Code, again.Header())
	}
	dates(t, "first", first.Header(), wantDeprecated, wantSunset)
	dates(t, "replay", again.Header(), wantDeprecated, wantSunset)

	// A header that the endpoint documents and its handler sets is stored
	// with the response, and the replay sends the value of the handler.
	key = map[string]string{"Idempotency-Key": "k-2"}
	first = postJSON(h, "/own", `{}`, key)
	again = postJSON(h, "/own", `{}`, key)
	if first.Code != 200 || again.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("%d %v", first.Code, again.Header())
	}
	dates(t, "documented, first", first.Header(), "@86400", wantSunset)
	dates(t, "documented, replay", again.Header(), "@86400", wantSunset)

	// Many at once, for the race detector.
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for range 20 {
				w := postJSON(h, "/old", `{"fail":"add"}`, nil)
				if got := w.Header().Values("Sunset"); !slices.Equal(got, []string{wantSunset, "extra"}) {
					t.Errorf("Sunset %q", got)
				}
				dates(t, "parallel", do(h, "GET", "/old", nil).Header(), wantDeprecated, wantSunset)
			}
		})
	}
	wg.Wait()
}

// Event streams, WebSockets and other transports.
func TestLifecycleStreamsAndInvoke(t *testing.T) {
	a := lifecycleServer(t)
	ts := httptest.NewServer(a.srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	resp, _ := open(t, ts.URL+"/watch")
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	dates(t, "event stream", resp.Header, wantDeprecated, wantSunset)
	_, _ = io.Copy(io.Discard, resp.Body)

	conn := dial(t, a.srv, a.u.wires, "/desk")
	a.u.mu.Lock()
	if len(a.u.headers) != 1 {
		t.Fatalf("%d handshakes", len(a.u.headers))
	}
	dates(t, "handshake", a.u.headers[0], wantDeprecated, wantSunset)
	a.u.mu.Unlock()
	_ = conn.Close(1000, "test")
	// A handshake that is refused is a response of the route too.
	w := httptest.NewRecorder()
	a.srv.Handler().ServeHTTP(w, upgradeRequest("/desk", "Sec-WebSocket-Version", "12"))
	if w.Code < 400 {
		t.Fatalf("%d", w.Code)
	}
	dates(t, "refused handshake", w.Header(), wantDeprecated, wantSunset)

	for _, transport := range []string{"", "grpc"} {
		r, err := a.srv.Invoke(context.Background(), Call{Operation: "old.get", Transport: transport})
		if err != nil || r.Status != 200 {
			t.Fatalf("%v %+v", err, r)
		}
		dates(t, "Invoke", r.Header, wantDeprecated, wantSunset)
		r, err = a.srv.Invoke(context.Background(), Call{Operation: "old.secret", Transport: transport})
		if err != nil || r.Status != 401 {
			t.Fatalf("%v %+v", err, r)
		}
		dates(t, "Invoke, refused", r.Header, wantDeprecated, wantSunset)
		r, _ = a.srv.Invoke(context.Background(), Call{Operation: "new.get", Transport: transport})
		dates(t, "Invoke, no dates", r.Header, "", "")
	}
	if op, _ := a.srv.Operation("old.get"); !op.Deprecated {
		t.Error("the operation is not deprecated")
	}
}

// New refuses a manifest whose dates the generator would not have written,
// and never sends a header it could not read back.
func TestLifecycleManifestDates(t *testing.T) {
	for name, c := range map[string]struct{ field, value, want string }{
		"day alone":               {"deprecation", "2026-06-01", "invalid deprecation date in the manifest"},
		"offset":                  {"deprecation", "2026-06-01T02:00:00+02:00", "invalid deprecation date in the manifest"},
		"fraction":                {"deprecation", "2026-06-01T00:00:00.5Z", "invalid deprecation date in the manifest"},
		"lower case":              {"deprecation", "2026-06-01t00:00:00z", "invalid deprecation date in the manifest"},
		"words":                   {"deprecation", "soon", "invalid deprecation date in the manifest"},
		"header value":            {"deprecation", "@1780272000", "invalid deprecation date in the manifest"},
		"line break":              {"deprecation", "2026-06-01T00:00:00Z\r\nX-Injected: 1", "invalid deprecation date in the manifest"},
		"before 1970":             {"deprecation", "1969-12-31T23:59:59Z", "invalid deprecation date in the manifest"},
		"after 9999":              {"deprecation", "10000-01-01T00:00:00Z", "invalid deprecation date in the manifest"},
		"day that does not exist": {"deprecation", "2026-02-30T00:00:00Z", "invalid deprecation date in the manifest"},
		"space":                   {"sunset", " 2027-01-01T12:30:00Z", "invalid sunset date in the manifest"},
		"sunset words":            {"sunset", "never", "invalid sunset date in the manifest"},
		"sunset HTTP date":        {"sunset", "Fri, 01 Jan 2027 12:30:00 GMT", "invalid sunset date in the manifest"},
		"sunset first":            {"sunset", "2026-05-31T23:59:59Z", "invalid sunset date in the manifest"},
	} {
		t.Run(name, func(t *testing.T) {
			m, err := model.Decode([]byte(lifecycleManifest))
			if err != nil {
				t.Fatal(err)
			}
			ep := &m.Endpoints[0]
			if c.field == "deprecation" {
				ep.Deprecation = c.value
			} else {
				ep.Sunset = c.value
			}
			if _, err := resolveLifecycle(ep); err == nil || err.Error() != c.want {
				t.Fatalf("resolveLifecycle: %v, want %q", err, c.want)
			}
			manifest := strings.Replace(lifecycleManifest, map[string]string{
				"deprecation": `"deprecation": "2026-06-01T00:00:00Z"`, "sunset": `"sunset": "2027-01-01T12:30:00Z"`,
			}[c.field], `"`+c.field+`": `+quoteJSON(c.value), 1)
			a := &lifecycleApp{release: make(chan struct{}), entered: make(chan struct{}, 1)}
			_, err = New(App{Manifest: []byte(manifest), Routes: lifecycleRoutes(a)}, quiet(), withAPIKeys(testKey),
				WithBearer(func(context.Context, string) (Principal, error) { return Principal{}, nil }),
				WithWebSockets(&wires{opened: make(chan *wire, 1)}, WebSocketOptions{}))
			if want := "dovela: endpoint old.get: " + c.want + "; regenerate the code"; err == nil || err.Error() != want {
				t.Fatalf("New: %v, want %q", err, want)
			}
		})
	}

	for value, want := range map[string]routeLifecycle{
		"1970-01-01T00:00:00Z": {deprecation: "@0", sunset: "Thu, 01 Jan 1970 00:00:00 GMT"},
		"9999-12-31T23:59:59Z": {deprecation: "@253402300799", sunset: "Fri, 31 Dec 9999 23:59:59 GMT"},
		"2028-02-29T23:59:59Z": {deprecation: "@1835481599", sunset: "Tue, 29 Feb 2028 23:59:59 GMT"},
	} {
		got, err := resolveLifecycle(&model.Endpoint{ID: "x", Deprecation: value, Sunset: value})
		if err != nil || got != want {
			t.Errorf("%s: %+v %v, want %+v", value, got, err, want)
		}
	}
}

func quoteJSON(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\r':
			b.WriteString(`\r`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
