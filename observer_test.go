package dovela

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/LautaroTiamat/dovela/trace"
)

type obsKey struct{}

// recordingObserver keeps what an Observer receives.
type recordingObserver struct {
	name   string
	mu     sync.Mutex
	log    *[]string
	events []RequestEvent
	spans  []string
}

func (o *recordingObserver) observer() Observer {
	return Observer{
		RequestStart: func(r *http.Request) context.Context {
			o.mu.Lock()
			*o.log = append(*o.log, "start "+o.name)
			o.mu.Unlock()
			return context.WithValue(r.Context(), obsKey{}, o.name)
		},
		RequestEnd: func(ctx context.Context, e RequestEvent) {
			o.mu.Lock()
			defer o.mu.Unlock()
			*o.log = append(*o.log, "end "+o.name)
			if ctx.Value(obsKey{}) == nil {
				*o.log = append(*o.log, "end without the start context")
			}
			o.events = append(o.events, e)
		},
		Spans: &trace.Hooks{SpanEnd: func(_ context.Context, s trace.SpanInfo, _ error) {
			o.mu.Lock()
			defer o.mu.Unlock()
			o.spans = append(o.spans, o.name+":"+s.Component)
		}},
	}
}

func TestObserver(t *testing.T) {
	var log []string
	a := &recordingObserver{name: "a", log: &log}
	b := &recordingObserver{name: "b", log: &log}
	routes := append(testRoutes(), Route{ID: "items.traced", Method: "GET", Path: "/traced", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error {
			if r.Context().Value(obsKey{}) != "b" {
				t.Error("the handler does not see the observers' context")
			}
			_, sp := trace.Start(r.Context(), trace.LayerInbound, "ItemHandler.Traced")
			sp.End(nil)
			_, err := io.WriteString(w, "{}")
			return err
		}})
	manifest := strings.Replace(testManifest, `"endpoints": [`, `"endpoints": [
    {"id": "items.traced", "method": "GET", "path": "/traced", "summary": "Traced.", "security": "none", "status": 200},`, 1)
	srv, err := New(App{Manifest: []byte(manifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: routes},
		quiet(), withAPIKeys(testKey), WithObserver(a.observer()), WithObserver(b.observer()))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	key := map[string]string{"X-API-Key": testKey}

	cases := []struct {
		target   string
		header   map[string]string
		route    string
		endpoint string
		status   int
		code     string
	}{
		{"/items/1", key, "/items/{id}", "items.get", 200, ""},
		{"/items/7", key, "/items/{id}", "items.get", 404, "item_not_found"},
		{"/items/1", nil, "/items/{id}", "items.get", 401, "invalid_api_key"},
		{"/items/panic", key, "/items/{id}", "items.get", 500, "internal_error"},
		{"/nowhere", nil, "", "", 404, "route_not_found"},
		{"/traced", nil, "/traced", "items.traced", 200, ""},
	}
	for _, c := range cases {
		log = nil
		do(h, "GET", c.target, c.header)
		if got := strings.Join(log, ","); got != "start a,start b,end b,end a" {
			t.Errorf("%s: calls %s", c.target, got)
		}
		e := a.events[len(a.events)-1]
		if e.Route != c.route || e.Endpoint != c.endpoint || e.Status != c.status || e.Code != c.code || e.Method != "GET" {
			t.Errorf("%s: event %+v", c.target, e)
		}
		if e.RequestID == "" || e.Start.IsZero() || e.Duration <= 0 {
			t.Errorf("%s: event %+v", c.target, e)
		}
	}
	if strings.Join(a.spans, ",") != "a:ItemHandler.Traced" || strings.Join(b.spans, ",") != "b:ItemHandler.Traced" {
		t.Errorf("spans: %v %v", a.spans, b.spans)
	}

	// Health checks are not observed.
	n := len(a.events)
	do(h, "GET", "/healthz", nil)
	do(h, "GET", "/readyz", nil)
	if len(a.events) != n {
		t.Error("health checks were observed")
	}
}

func TestObserverSkipsDocs(t *testing.T) {
	var log []string
	o := &recordingObserver{name: "o", log: &log}
	h := newServer(t, WithObserver(o.observer()), withDocs(docsConfig{AccessKey: strings.Repeat("k", 32)}))
	do(h, "GET", "/_dovela/", nil)
	do(h, "GET", "/_dovela/login", nil)
	if len(o.events) != 0 {
		t.Errorf("docs requests were observed: %+v", o.events)
	}
	do(h, "GET", "/items", nil)
	if len(o.events) != 1 {
		t.Errorf("API requests: %d", len(o.events))
	}
}

func TestObserverWithoutFields(t *testing.T) {
	h := newServer(t, WithObserver(Observer{}), WithObserver(Observer{RequestStart: func(*http.Request) context.Context { return nil }}))
	if w := do(h, "GET", "/items", nil); w.Code != 200 {
		t.Errorf("status %d", w.Code)
	}
}

// TestObserversKeepTheirContexts: each observer gets back the context it
// returned, not the one of the last.
func TestObserversKeepTheirContexts(t *testing.T) {
	var mu sync.Mutex
	var wrong []string
	type spanKey struct{}
	check := func(ctx context.Context, key any, name, what string) {
		mu.Lock()
		defer mu.Unlock()
		if got := ctx.Value(key); got != name {
			wrong = append(wrong, fmt.Sprintf("%s of %s got the context of %v", what, name, got))
		}
	}
	obs := func(name string) Observer {
		return Observer{
			RequestStart: func(r *http.Request) context.Context { return context.WithValue(r.Context(), obsKey{}, name) },
			RequestEnd:   func(ctx context.Context, _ RequestEvent) { check(ctx, obsKey{}, name, "RequestEnd") },
			Spans: &trace.Hooks{
				SpanStart: func(ctx context.Context, _ trace.SpanInfo) context.Context {
					return context.WithValue(ctx, spanKey{}, name)
				},
				SpanAttribute: func(ctx context.Context, _ string, _ any) { check(ctx, spanKey{}, name, "SpanAttribute") },
				SpanEnd:       func(ctx context.Context, _ trace.SpanInfo, _ error) { check(ctx, spanKey{}, name, "SpanEnd") },
				Query:         func(ctx context.Context, _ trace.Query) { check(ctx, spanKey{}, name, "Query") },
			},
		}
	}
	srv, err := New(App{Manifest: []byte(idemManifest), Routes: []Route{{ID: "orders.quote", Method: "POST", Path: "/quotes", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error {
			ctx, outer := trace.Start(r.Context(), trace.LayerInbound, "Outer")
			ctx, inner := trace.Start(ctx, trace.LayerOutbound, "Inner")
			inner.Set("k", "v")
			trace.RecordQuery(ctx, trace.Query{SQL: "SELECT 1"})
			inner.End(nil)
			outer.End(nil)
			return nil
		}}}}, quiet(), WithObserver(obs("a")), WithObserver(obs("b")), WithObserver(obs("c")))
	if err != nil {
		t.Fatal(err)
	}
	send(srv.Handler(), "POST", "/quotes", "{}", nil)
	if len(wrong) > 0 {
		t.Errorf("%v", wrong)
	}
}

// TestPanicEndsSpans: the spans a panic skips end all the same, the innermost
// first, with an error.
func TestPanicEndsSpans(t *testing.T) {
	for _, what := range []any{"bug", http.ErrAbortHandler} {
		var ended []string
		o := Observer{Spans: &trace.Hooks{SpanEnd: func(_ context.Context, s trace.SpanInfo, err error) {
			ended = append(ended, fmt.Sprintf("%s %v", s.Component, err))
		}}}
		srv, err := New(App{Manifest: []byte(idemManifest), Routes: []Route{{ID: "orders.quote", Method: "POST", Path: "/quotes", Security: "none",
			Handle: func(_ http.ResponseWriter, r *http.Request) error {
				ctx, _ := trace.Start(r.Context(), trace.LayerInbound, "Outer")
				_, done := trace.Start(ctx, trace.LayerDomain, "Done")
				done.End(nil)
				trace.Start(ctx, trace.LayerOutbound, "Inner")
				panic(what)
			}}}}, quiet(), WithObserver(o))
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() { _ = recover() }()
			send(srv.Handler(), "POST", "/quotes", "{}", nil)
		}()
		if got := strings.Join(ended, ", "); got != "Done <nil>, Inner panic, Outer panic" {
			t.Errorf("%v: %s", what, got)
		}
	}
}
