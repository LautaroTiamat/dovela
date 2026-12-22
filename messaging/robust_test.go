package messaging

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// A panic the server lets through, or one in the code around the operation,
// fails the delivery: it never reaches the goroutine of the broker.
func TestConsumerRecovers(t *testing.T) {
	rs := testRoutes(nil, nil)
	rs[0].Handle = func(http.ResponseWriter, *http.Request) error { panic(http.ErrAbortHandler) }
	srv, err := dovela.New(dovela.App{Manifest: []byte(testManifest), Routes: rs}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	var outcomes []string
	hooks := WithConsumerHooks(ConsumerHooks{Handled: func(_, outcome string, _ time.Duration) { outcomes = append(outcomes, outcome) }})
	for name, r := range map[string]Route{
		"operation":   {Topic: "a", Operation: "invoices.create", Header: http.Header{"X-API-Key": {apiKey}}},
		"credentials": {Topic: "a", Operation: "invoices.create", Credentials: func(context.Context) (http.Header, error) { panic("no file") }},
	} {
		var logs bytes.Buffer
		c, err := NewConsumer(&memBroker{}, "g", []Route{r}, hooks, WithConsumerLogger(slog.New(slog.NewTextHandler(&logs, nil))))
		if err != nil {
			t.Fatal(err)
		}
		err = c.deliver(t.Context(), srv, Delivery{Message: Message{Topic: "a", ID: "1", Payload: []byte("{}")}, Attempt: 1})
		if err == nil || IsPermanent(err) || !strings.Contains(err.Error(), "panicked") || !strings.Contains(logs.String(), "handling a message panicked") {
			t.Errorf("%s: %v; logs %s", name, err, logs.String())
		}
	}
	if len(outcomes) != 2 || outcomes[0] != OutcomeRetry || outcomes[1] != OutcomeRetry {
		t.Errorf("outcomes %v", outcomes)
	}
}

// An inbox that forgets before signatures expire lets a replay through.
func TestConsumerWarnsOfReplays(t *testing.T) {
	for _, tc := range []struct {
		retention, age time.Duration
		signed, warns  bool
	}{
		{time.Hour, 2 * time.Hour, true, true},
		{time.Hour, 0, true, true},
		{time.Hour, 2 * time.Hour, false, false},
		{2 * time.Hour, 2 * time.Hour, true, false},
		{0, 2 * time.Hour, true, false},
	} {
		var logs bytes.Buffer
		opts := []ConsumerOption{WithConsumerLogger(nil), WithConsumerLogger(slog.New(slog.NewTextHandler(&logs, nil))), WithInbox(&purgingInbox{}), WithInboxRetention(tc.retention), WithSignatureMaxAge(tc.age)}
		if tc.signed {
			opts = append(opts, WithSigningKeys(testKey("k", 1)))
		}
		c, err := NewConsumer(&memBroker{}, "g", []Route{{Topic: "a", Operation: "invoices.create"}}, opts...)
		if err != nil || c.log == nil {
			t.Fatal(err)
		}
		if got := strings.Contains(logs.String(), "runs again"); got != tc.warns {
			t.Errorf("%+v: %s", tc, logs.String())
		}
	}
}
