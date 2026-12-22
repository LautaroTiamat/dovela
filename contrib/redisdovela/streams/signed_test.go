package streams

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/messaging"
)

// TestSignedMessagesOverStreams runs signed messages through the streams: a
// message the outbox signed reaches its operation, and one written to the
// stream by someone without the key goes to the dead letters unhandled.
func TestSignedMessagesOverStreams(t *testing.T) {
	c, prefix := streamClient(t)
	broker := fast(New(c, Settings{Prefix: prefix}, WithLogger(quietLog())))
	const key = "billing-test-api-key-0123456789"
	var mu sync.Mutex
	var bodies []string
	srv, err := dovela.New(dovela.App{Manifest: []byte(billingManifest), Routes: []dovela.Route{
		{ID: "invoices.create", Method: "POST", Path: "/invoices", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(b))
			mu.Unlock()
			w.WriteHeader(201)
			return nil
		}},
	}}, append(testSettings(key).Options(), dovela.WithLogger(quietLog()))...)
	if err != nil {
		t.Fatal(err)
	}
	k := messaging.SigningKey{ID: "k1", Secret: bytes.Repeat([]byte{1}, messaging.MinSigningSecret)}
	consumer, err := messaging.NewConsumer(broker, "billing", []messaging.Route{
		{Topic: "orders.placed", Operation: "invoices.create", Header: http.Header{"X-API-Key": {key}}},
	}, messaging.WithConsumerLogger(quietLog()), messaging.WithSigningKeys(k))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = consumer.Serve(context.Background(), srv) }()
	t.Cleanup(func() { _ = consumer.Shutdown(context.Background()) })

	// Forged: published straight to the stream, unsigned.
	if err := broker.Publish(t.Context(), messaging.Message{ID: messaging.NewID(), Topic: "orders.placed", Payload: []byte(`{"order":"forged"}`)}); err != nil {
		t.Fatal(err)
	}
	sg, err := messaging.NewSigner(k)
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryStore{}
	m, err := messaging.NewMessage("orders.placed", map[string]string{"order": "7"})
	if err != nil {
		t.Fatal(err)
	}
	if err := messaging.NewSignedOutbox(store, sg).Publish(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if n, err := messaging.NewRelay(store, broker, messaging.RelaySettings{}, messaging.WithRelayLogger(quietLog())).Flush(t.Context()); n != 1 || err != nil {
		t.Fatalf("flush %d %v", n, err)
	}
	eventually(t, func() bool { return c.XLen(t.Context(), broker.dead("orders.placed")).Val() == 1 })
	eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(bodies) == 1 })
	mu.Lock()
	defer mu.Unlock()
	if bodies[0] != `{"order":"7"}` {
		t.Fatalf("ran %v", bodies)
	}
}
