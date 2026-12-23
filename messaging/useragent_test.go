package messaging

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/LautaroTiamat/dovela"
)

// uaManifest has operations that record the User-Agent they are called with.
// Only ua.declared declares a User-Agent header parameter.
const uaManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Agents", "version": "1.0.0", "module": "example.com/agents"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "ua.plain", "method": "POST", "path": "/plain", "summary": "Records the User-Agent.", "security": "none", "status": 204},
    {"id": "ua.declared", "method": "POST", "path": "/declared", "summary": "Records the User-Agent.", "security": "none", "status": 204,
     "params": [{"name": "User-Agent", "in": "header", "field": "Agent", "schema": {"type": "string"}}]}
  ]
}`

// A messaging call has a User-Agent only when the route sets one, or when the
// operation declares a User-Agent header parameter: then the message's own
// header is used, and with AUDIT_USER_AGENT it reaches the audit records.
func TestConsumerUserAgent(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	var audits []string
	record := func(w http.ResponseWriter, r *http.Request) error {
		mu.Lock()
		seen[r.URL.Path] = dovela.UserAgent(r.Context())
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	st := testSettings()
	st.Log.AuditUserAgent = true
	opts := append(st.Options(), dovela.WithLogger(quiet()), dovela.WithAuditSink(func(_ context.Context, e dovela.AuditEvent) {
		mu.Lock()
		audits = append(audits, e.Transport+"|"+e.Operation+"|"+e.UserAgent)
		mu.Unlock()
	}))
	srv, err := dovela.New(dovela.App{Manifest: []byte(uaManifest), Routes: []dovela.Route{
		{ID: "ua.plain", Method: "POST", Path: "/plain", Security: "none", Handle: record},
		{ID: "ua.declared", Method: "POST", Path: "/declared", Security: "none", Handle: record},
	}}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	broker := &memBroker{}
	c, err := NewConsumer(broker, "agents", []Route{
		{Topic: "plain", Operation: "ua.plain"},
		{Topic: "declared", Operation: "ua.declared"},
		{Topic: "routed", Operation: "ua.plain", Header: http.Header{"User-Agent": {"billing-worker/2"}}},
	}, WithConsumerLogger(quiet()))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = c.Serve(ctx, srv) }()
	waitFor(t, func() bool { broker.mu.Lock(); defer broker.mu.Unlock(); return broker.handler != nil })

	for _, tc := range []struct{ topic, path, want string }{
		{"plain", "/plain", ""},                  // the message's header is ignored
		{"declared", "/declared", "producer/1"},  // the declared parameter takes it
		{"routed", "/plain", "billing-worker/2"}, // the route's header wins
	} {
		d := Delivery{Message: Message{ID: "m-" + tc.topic, Topic: tc.topic, Payload: []byte(`{}`), Headers: map[string]string{"User-Agent": "producer/1"}}, Attempt: 1}
		if err := broker.deliver(ctx, d); err != nil {
			t.Fatalf("%s: %v", tc.topic, err)
		}
		mu.Lock()
		got := seen[tc.path]
		mu.Unlock()
		if got != tc.want {
			t.Errorf("%s: UserAgent = %q, want %q", tc.topic, got, tc.want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"messaging|ua.plain|", "messaging|ua.declared|producer/1", "messaging|ua.plain|billing-worker/2"}
	if !slices.Equal(audits, want) {
		t.Errorf("audits %q, want %q", audits, want)
	}
}
