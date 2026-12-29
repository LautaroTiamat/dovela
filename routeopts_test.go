package dovela

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// An application without limits in its manifest, which is every application
// generated before them, gets the options of the server on every route, and
// nothing that the limits of an endpoint bring: no share of the body budget
// and no count of requests per client.
func TestNoLimitsNoChange(t *testing.T) {
	t.Parallel()
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey),
		withMemory(memoryConfig{guard: true, limit: 1 << 30}))
	if err != nil {
		t.Fatal(err)
	}
	if srv.bodies == nil {
		t.Fatal("the server has no body budget: the test would not tell a share from none")
	}
	if srv.extendedBodies != nil || srv.clients != nil {
		t.Errorf("a share of the body budget (%v) or a count per client (%v) without a limit", srv.extendedBodies, srv.clients)
	}
	for _, r := range testRoutes() {
		o, err := srv.routeOptions(r)
		if err != nil || o == nil || o.ep == nil || o.ep.ID != r.ID || o.limits != (routeLimits{}) {
			t.Errorf("%s: %+v, %v", r.ID, o, err)
			continue
		}
		if srv.handlerTimeout(o) != srv.settings.timeouts.Handler || srv.writeBound(o) != srv.settings.timeouts.Write {
			t.Errorf("%s: the handler gets %s and the response %s", r.ID, srv.handlerTimeout(o), srv.writeBound(o))
		}
		// Nothing is set on the connection: the function that would bring the
		// read deadline back is the one that does nothing.
		req := httptest.NewRequest(r.Method, "/", nil)
		if restore := srv.applyTimeouts(deadlineRecorder{t: t}, req, o); restore == nil {
			t.Errorf("%s: no function to call after the handler", r.ID)
		}
	}
	// A route that the manifest does not list has options too.
	o, err := srv.routeOptions(Route{ID: "unknown.route"})
	if err != nil || o == nil || o.ep != nil || o.limits != (routeLimits{}) {
		t.Errorf("a route out of the manifest: %+v, %v", o, err)
	}
}

// deadlineRecorder fails the test when a deadline is set on it.
type deadlineRecorder struct {
	http.ResponseWriter
	t *testing.T
}

func (d deadlineRecorder) SetReadDeadline(time.Time) error {
	d.t.Error("a read deadline was set on a route without limits")
	return nil
}

func (d deadlineRecorder) SetWriteDeadline(time.Time) error {
	d.t.Error("a write deadline was set on a route without limits")
	return nil
}

// Every request has the options of its route, over every transport, and a
// context without a request has those of no route.
func TestRouteOptionsOf(t *testing.T) {
	t.Parallel()
	if o := routeOptionsOf(context.Background()); o != noRouteOptions {
		t.Errorf("without a request: %+v", o)
	}
	seen := make(chan *routeOptions, 1)
	look := func(w http.ResponseWriter, r *http.Request) error {
		seen <- routeOptionsOf(r.Context())
		_, err := io.WriteString(w, "ok")
		return err
	}
	srv := limitsServer(t, []limitedEndpoint{plainEndpoint("limited", ms(2000), look), plainEndpoint("plain", nil, look)})
	check := func(how, id string, limits routeLimits) {
		t.Helper()
		select {
		case o := <-seen:
			if o == nil || o.ep == nil || o.ep.ID != id || o.limits != limits {
				t.Errorf("%s, %s: %+v", how, id, o)
			}
		default:
			t.Errorf("%s, %s: the handler did not run", how, id)
		}
	}
	for id, limits := range map[string]routeLimits{"limited": {handler: 2 * time.Second}, "plain": {}} {
		if w := do(srv.Handler(), "GET", "/"+id, nil); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body)
		}
		check("HTTP", id, limits)
		if res, err := srv.Invoke(context.Background(), Call{Operation: id, Transport: "test"}); err != nil || res.Status != http.StatusOK {
			t.Fatalf("%s: %v", id, err)
		}
		check("Invoke", id, limits)
	}
	// A request that no route takes is answered as before.
	if w := do(srv.Handler(), "GET", "/nowhere", nil); w.Code != http.StatusNotFound {
		t.Errorf("no route: %d", w.Code)
	}
}

// The messages of a WebSocket are requests of the route of the conversation:
// they carry its options.
func TestRouteOptionsOfSocketMessage(t *testing.T) {
	t.Parallel()
	seen := make(chan *routeOptions, 1)
	srv, u, _ := socketServer(t, receiving(func(ctx context.Context, _ item) error {
		seen <- routeOptionsOf(ctx)
		return nil
	}))
	c := dial(t, srv, u, "/items/desk")
	c.in <- `{"id":"1","data":{"n":1}}`
	select {
	case o := <-seen:
		if o == nil || o.ep == nil || o.ep.ID != "items.desk" || o.limits != (routeLimits{}) {
			t.Errorf("the options of a message: %+v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the message was not handled")
	}
}

// Limits that the generator would not have written stop the server at
// startup, with the endpoint in the message: a limit is never dropped
// without notice, and never applied in a form that was not checked.
func TestInvalidLimitsStopNew(t *testing.T) {
	t.Parallel()
	ok := func(http.ResponseWriter, *http.Request) error { return nil }
	for _, c := range []struct {
		name string
		eps  []limitedEndpoint
		want string
	}{
		{"a negative timeout", []limitedEndpoint{plainEndpoint("reports", &model.Limits{TimeoutMS: -1}, ok)}, "dovela: endpoint reports: invalid limits in the manifest: "},
		{"a timeout over the bound", []limitedEndpoint{plainEndpoint("reports", ms(model.MaxEndpointTimeout.Milliseconds()+1), ok)}, "dovela: endpoint reports: invalid limits in the manifest: "},
		{"a read deadline over the timeout", []limitedEndpoint{jsonEndpoint("import", &model.Limits{TimeoutMS: 1000, ReadTimeoutMS: 2000}, nil)}, "dovela: endpoint import: invalid limits in the manifest: "},
		{"a read deadline without a body", []limitedEndpoint{plainEndpoint("reports", &model.Limits{TimeoutMS: 1000, ReadTimeoutMS: 500}, ok)}, "dovela: endpoint reports: invalid limits in the manifest: "},
		{"a write deadline within the timeout", []limitedEndpoint{plainEndpoint("reports", &model.Limits{TimeoutMS: 1000, WriteTimeoutMS: 1000}, ok)}, "dovela: endpoint reports: invalid limits in the manifest: "},
		{"deadlines without a timeout", []limitedEndpoint{plainEndpoint("reports", &model.Limits{WriteTimeoutMS: 1000}, ok)}, "dovela: endpoint reports: invalid limits in the manifest: "},
		{"a JSON body over the bound", []limitedEndpoint{jsonEndpoint("import", &model.Limits{MaxBodyBytes: model.MaxEndpointJSONBody + 1}, nil)}, "dovela: endpoint import: invalid limits in the manifest: "},
		{"an upload over the bound", []limitedEndpoint{uploadEndpoint("files", &model.Limits{MaxBodyBytes: model.MaxEndpointBody + 1}, nil)}, "dovela: endpoint files: invalid limits in the manifest: "},
		{"a body limit without a body", []limitedEndpoint{plainEndpoint("reports", &model.Limits{MaxBodyBytes: 4096}, ok)}, "dovela: endpoint reports: invalid limits in the manifest: "},
		{"a negative body limit", []limitedEndpoint{jsonEndpoint("import", &model.Limits{MaxBodyBytes: -1}, nil)}, "dovela: endpoint import: invalid limits in the manifest: "},
		{"a rate limit by an unknown key", []limitedEndpoint{plainEndpoint("reports", &model.Limits{RateLimits: []model.RateLimit{{Requests: 5, WindowSeconds: 60, Burst: 5, By: "tenant"}}}, ok)}, "dovela: endpoint reports: invalid limits in the manifest: "},
		{"the second endpoint", []limitedEndpoint{plainEndpoint("fine", ms(1000), ok), plainEndpoint("broken", &model.Limits{TimeoutMS: -5}, ok)}, "dovela: endpoint broken: invalid limits in the manifest: "},
		{"limits without a route", []limitedEndpoint{plainEndpoint("fine", nil, ok), plainEndpoint("orphan", ms(1000), nil)},
			"dovela: endpoint orphan declares limits in the manifest but has no route: the routes and the manifest do not come from the same generation; regenerate the code"},
	} {
		_, err := New(limitsApp(t, c.eps...), quiet())
		if err == nil || !strings.HasPrefix(err.Error(), c.want) || !strings.HasSuffix(err.Error(), "regenerate the code") {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// An endpoint without limits needs no route, as before: the manifest of
	// an application may list what another binary serves.
	if _, err := New(limitsApp(t, plainEndpoint("fine", ms(1000), ok), plainEndpoint("elsewhere", nil, nil)), quiet()); err != nil {
		t.Errorf("an endpoint without limits and without a route: %v", err)
	}
}

// The keys that a RateLimiter of the application sees are those of v1.2.0:
// the address of the client (its /64 for IPv6) and the caller.
func TestLimiterKeysUnchanged(t *testing.T) {
	t.Parallel()
	f := &fakeLimiter{fn: func(string) (RateDecision, error) { return RateDecision{Allowed: true}, nil }}
	ok := func(http.ResponseWriter, *http.Request) error { return nil }
	secured := plainEndpoint("secured", nil, ok)
	secured.Security = model.SecurityBearer
	srv, err := New(limitsApp(t, plainEndpoint("open", nil, ok), secured), quiet(), withRateLimit(5, 10), withCallerRateLimit(5, 10), WithRateLimiter(f.limiter),
		WithBearer(func(_ context.Context, token string) (Principal, error) {
			if token != "good" {
				return Principal{}, errors.New("unknown")
			}
			return Principal{Subject: "alice"}, nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	request := func(target, addr, token string) {
		t.Helper()
		r := httptest.NewRequest("GET", target, nil)
		r.RemoteAddr = addr
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s from %s: %d %s", target, addr, w.Code, w.Body)
		}
	}
	request("/open", "203.0.113.7:4000", "")
	request("/open", "[2001:db8:1:2:3:4:5:6]:4000", "")
	request("/secured", "203.0.113.7:4000", "good")
	want := "ip:203.0.113.7,ip:2001:db8:1:2::/64,ip:203.0.113.7,caller:bearer:alice"
	if got := strings.Join(f.keys, ","); got != want {
		t.Errorf("the keys of the shared limiter are %s, want %s", got, want)
	}
}
