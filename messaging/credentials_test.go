package messaging

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/LautaroTiamat/dovela"
)

// credManifest has a public operation that declares every credential header
// as a parameter, and a secured one that declares the API key header, which
// is X-Partner-Key here.
const credManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Partners", "version": "1.0.0", "module": "example.com/partners"},
  "security": {"api_key_header": "X-Partner-Key"},
  "endpoints": [
    {"id": "p.echo", "method": "POST", "path": "/echo", "summary": "Records its headers.", "security": "none", "status": 204,
     "params": [{"name": "Authorization", "in": "header", "field": "Auth", "schema": {"type": "string"}},
                {"name": "proxy-authorization", "in": "header", "field": "Proxy", "schema": {"type": "string"}},
                {"name": "X-Partner-Key", "in": "header", "field": "Key", "schema": {"type": "string"}},
                {"name": "Cookie", "in": "header", "field": "Raw", "schema": {"type": "string"}},
                {"name": "X-API-Key", "in": "header", "field": "Other", "schema": {"type": "string"}},
                {"name": "X-Tenant", "in": "header", "field": "Tenant", "schema": {"type": "string"}}]},
    {"id": "p.key", "method": "POST", "path": "/key", "summary": "Records its caller.", "security": "apikey", "status": 204,
     "params": [{"name": "x-partner-key", "in": "header", "field": "Key", "schema": {"type": "string"}}]}
  ]
}`

const partnerKey = "partner-key-0123456789abcdef0123"

// A message never brings its own credential, even to an operation that
// declares the credential header as a parameter: Authorization,
// Proxy-Authorization, the API key header and Cookie are left out. Other
// declared headers, such as X-API-Key when it is not the API key header,
// still come from the message. Route.Header and Route.Credentials still set
// credentials, and win over the message.
func TestConsumerNeverTakesMessageCredentials(t *testing.T) {
	var mu sync.Mutex
	var header http.Header
	var caller string
	runs := 0
	record := func(w http.ResponseWriter, r *http.Request) error {
		mu.Lock()
		runs++
		header = r.Header.Clone()
		caller = ""
		if p, ok := dovela.PrincipalFrom(r.Context()); ok {
			caller = p.Subject
		}
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	opts := append(testSettings(partnerKey).Options(), dovela.WithLogger(quiet()))
	srv, err := dovela.New(dovela.App{Manifest: []byte(credManifest), Routes: []dovela.Route{
		{ID: "p.echo", Method: "POST", Path: "/echo", Security: "none", Handle: record},
		{ID: "p.key", Method: "POST", Path: "/key", Security: "apikey", Handle: record},
	}}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	broker := &memBroker{}
	c, err := NewConsumer(broker, "partners", []Route{
		{Topic: "echo", Operation: "p.echo"},
		{Topic: "echo.routed", Operation: "p.echo", Header: http.Header{"Authorization": {"Bearer route"}}},
		{Topic: "key", Operation: "p.key"},
		{Topic: "key.routed", Operation: "p.key", Header: http.Header{"x-partner-key": {partnerKey}}},
		{Topic: "key.credentials", Operation: "p.key", Credentials: func(context.Context) (http.Header, error) {
			return http.Header{"X-Partner-Key": {partnerKey}}, nil
		}},
	}, WithConsumerLogger(quiet()))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = c.Serve(ctx, srv) }()
	waitFor(t, func() bool { broker.mu.Lock(); defer broker.mu.Unlock(); return broker.handler != nil })

	headers := map[string]string{
		"authorization": "Bearer forged", "Proxy-Authorization": "Basic Zm9yZ2Vk", "x-partner-key": partnerKey,
		"Cookie": "sid=forged", "X-API-Key": "not-a-credential-here", "X-Tenant": "acme",
	}
	deliver := func(topic string) error {
		return broker.deliver(ctx, Delivery{Message: Message{ID: "m-" + topic, Topic: topic, Payload: []byte(`{}`), Headers: headers}, Attempt: 1})
	}
	if err := deliver("echo"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	for _, k := range []string{"Authorization", "Proxy-Authorization", "X-Partner-Key", "Cookie"} {
		if v := header.Get(k); v != "" {
			t.Errorf("the message brought %s: %q", k, v)
		}
	}
	if header.Get("X-Tenant") != "acme" || header.Get("X-Api-Key") != "not-a-credential-here" {
		t.Errorf("declared headers lost: %v", header)
	}
	mu.Unlock()

	if err := deliver("echo.routed"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if got := header.Get("Authorization"); got != "Bearer route" {
		t.Errorf("Authorization %q, want the route's", got)
	}
	mu.Unlock()

	// The secured operation does not run with the key the message holds.
	mu.Lock()
	before := runs
	mu.Unlock()
	if err := deliver("key"); err == nil || !IsPermanent(err) {
		t.Errorf("a message's own API key: %v", err)
	}
	mu.Lock()
	if runs != before {
		t.Error("the secured operation ran with the message's API key")
	}
	mu.Unlock()

	for _, topic := range []string{"key.routed", "key.credentials"} {
		mu.Lock()
		caller = ""
		mu.Unlock()
		if err := deliver(topic); err != nil {
			t.Fatalf("%s: %v", topic, err)
		}
		mu.Lock()
		if caller == "" {
			t.Errorf("%s: no caller", topic)
		}
		mu.Unlock()
	}
}
