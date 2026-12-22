package rabbitdovela

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"log/slog"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/messaging"
)

func quietLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestSettingsCheck(t *testing.T) {
	prod := dovela.Settings{Env: "production"}
	for _, c := range []struct {
		name string
		s    Settings
		st   dovela.Settings
		want string // part of the error, "" for none
	}{
		{"off", Settings{}, prod, ""},
		{"development", Settings{URL: "amqp://guest:guest@localhost:5672/"}, dovela.Settings{}, ""},
		{"production", Settings{URL: "amqps://app:s%40crt@mq:5671/prod?heartbeat=20"}, prod, ""},
		{"plaintext", Settings{URL: "amqp://app:hidden@mq/prod", Plaintext: true}, prod, ""},
		{"no TLS", Settings{URL: "amqp://app:hidden@mq/prod"}, prod, "amqps://"},
		{"guest", Settings{URL: "amqps://guest:guest@mq/prod"}, prod, "not guest"},
		{"no credentials", Settings{URL: "amqps://mq/prod"}, prod, "credentials"},
		{"scheme", Settings{URL: "http://app:hidden@mq"}, prod, "RABBITMQ_URL must be"},
		{"unescaped", Settings{URL: "amqp://app:hidden%@mq"}, prod, "percent-encoded"},
		{"parameter", Settings{URL: "amqps://app:hidden@mq?cacertfile=/x"}, prod, "heartbeat"},
		{"CA", Settings{URL: "amqps://app:hidden@mq", CAFile: "missing.pem"}, prod, "RABBITMQ_CA_FILE"},
		{"prefix", Settings{URL: "amqps://app:hidden@mq", Prefix: strings.Repeat("x", 101)}, prod, "RABBITMQ_PREFIX"},
		{"Spanish", Settings{URL: "amqp://app:hidden@mq"}, dovela.Settings{Env: "production", Language: "es"}, "debe usar amqps"},
	} {
		err := c.s.Check(c.st)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		case err != nil && strings.Contains(err.Error(), "hidden"):
			t.Errorf("%s: the error repeats the password: %v", c.name, err)
		}
	}
	if _, err := New(Settings{}); err == nil {
		t.Error("a broker without a URL")
	}
}

// TestMessageRoundTrip: what a consumer receives is what was published, or
// the signature of a message would not match.
func TestMessageRoundTrip(t *testing.T) {
	m := messaging.Message{ID: "m-1", Topic: "a.b", Key: "k", Payload: []byte(`{"a":1}`), Time: time.UnixMilli(1_700_000_000_123).UTC(),
		Headers: map[string]string{"X-Request-Id": "r", "Dovela-Signature": "v1;x", "empty": "", "x-mine": "ñ\x00"}}
	p, err := publishing(m)
	if err != nil {
		t.Fatal(err)
	}
	d := &amqp.Delivery{Headers: p.Headers, MessageId: p.MessageId, Timestamp: p.Timestamp, ContentType: p.ContentType, Body: p.Body, UserId: "someone"}
	for range 2 { // as published, and after a move
		got := message("a.b", d)
		if got.ID != m.ID || got.Topic != m.Topic || got.Key != m.Key || string(got.Payload) != string(m.Payload) || !got.Time.Equal(m.Time) || !maps.Equal(got.Headers, m.Headers) {
			t.Fatalf("got %+v, want %+v", got, m)
		}
		d.Headers["x-death"] = []any{amqp.Table{"count": int64(1)}}
		d.Headers["x-first-death-queue"] = "q"
		d.Headers["x-delivery-count"] = int64(4)
		d.Headers[headerError] = "boom"
		c := again(d)
		if len(c.Headers) != len(m.Headers)+2 || c.UserId != "" {
			t.Fatalf("moved with %v, user %q", c.Headers, c.UserId)
		}
		d = &amqp.Delivery{Headers: c.Headers, MessageId: c.MessageId, Timestamp: c.Timestamp, Body: c.Body}
	}

	// From other producers.
	f := message("t", &amqp.Delivery{MessageId: "x", Timestamp: time.Unix(5, 0), Headers: amqp.Table{"n": int32(1), "s": "v", headerKey: int64(3)}})
	if f.Key != "" || !f.Time.Equal(time.Unix(5, 0)) || !maps.Equal(f.Headers, map[string]string{"s": "v"}) {
		t.Errorf("foreign message: %+v", f)
	}
	if m := message("t", &amqp.Delivery{}); m.Headers != nil || !m.Time.IsZero() {
		t.Errorf("empty message: %+v", m)
	}
}

func TestAttempt(t *testing.T) {
	for _, c := range []struct {
		d    amqp.Delivery
		want int
	}{
		{amqp.Delivery{}, 1},
		{amqp.Delivery{Redelivered: true}, 2},
		{amqp.Delivery{Redelivered: true, Headers: amqp.Table{"x-delivery-count": int64(3)}}, 4},
		{amqp.Delivery{Headers: amqp.Table{headerAttempt: int64(2)}}, 3},
		{amqp.Delivery{Redelivered: true, Headers: amqp.Table{headerAttempt: int64(2), "x-delivery-count": int32(1)}}, 4},
		{amqp.Delivery{Headers: amqp.Table{headerAttempt: "nine"}}, 1},
	} {
		if n := attempt(&c.d); n != c.want {
			t.Errorf("%v: attempt %d, want %d", c.d.Headers, n, c.want)
		}
	}
}

func TestDeadLetterIDs(t *testing.T) {
	id := messaging.NewID()
	if !validID(id) || time.Since(idTime(id)).Abs() > time.Minute {
		t.Errorf("%s: valid %v, time %v", id, validID(id), idTime(id))
	}
	for _, bad := range []string{"", "x", "1-0", "0190A000-0000-7000-8000-000000000000", strings.Replace(id, "-", "_", 1), id + "0", id[:14] + "4" + id[15:]} {
		if validID(bad) {
			t.Errorf("%q is taken for an ID", bad)
		}
	}
}

func TestRefused(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{io.EOF, false},
		{&amqp.Error{Code: amqp.AccessRefused}, true},
		{&amqp.Error{Code: amqp.PreconditionFailed}, true},
		{&amqp.Error{Code: amqp.NotAllowed, Reason: "NOT_ALLOWED - vhost prod not found"}, true},
		{&amqp.Error{Code: amqp.NotAllowed, Reason: "NOT_ALLOWED - access to vhost 'prod' refused for user 'app': connection limit (10) is reached"}, false},
		{&amqp.Error{Code: amqp.ConnectionForced}, false},
		{&amqp.Error{Code: amqp.NotFound}, false},
	} {
		if got := refused(c.err); got != c.want {
			t.Errorf("%v: %v", c.err, got)
		}
	}
}

func TestInvalidArguments(t *testing.T) {
	b, err := New(Settings{URL: "amqp://127.0.0.1:1/"}, WithLogger(quietLog()))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	h := func(context.Context, messaging.Delivery) error { return nil }
	long := strings.Repeat("x", 250)
	for _, c := range []struct {
		group  string
		topics []string
	}{{"", []string{"a"}}, {"g", nil}, {"a:b", []string{"c"}}, {"g", []string{""}}, {"g", []string{"a.*"}}, {"g", []string{"#"}}, {"g", []string{long}}, {long, []string{"a"}}} {
		if err := b.Subscribe(t.Context(), c.group, c.topics, h); err == nil {
			t.Errorf("group %.20q, topics %.20q: no error", c.group, c.topics)
		}
	}
	if _, err := b.DeadLetters(t.Context(), "a", "1-0", 1); err == nil {
		t.Error("an ID of another broker was accepted")
	}
	if _, err := b.DeadLetters(t.Context(), "a", "", 0); err == nil {
		t.Error("a page of 0")
	}
	if _, err := b.Discard(t.Context(), "a", "x"); err == nil {
		t.Error("discard took an invalid ID")
	}
	if n, err := b.Requeue(t.Context(), "a"); n != 0 || err != nil {
		t.Errorf("requeue nothing: %d %v", n, err)
	}
}

// TestServerDown: an outage is not the fault of any message.
func TestServerDown(t *testing.T) {
	b, err := New(Settings{URL: "amqp://app:hidden@127.0.0.1:1/"}, WithLogger(quietLog()))
	if err != nil {
		t.Fatal(err)
	}
	var pe *messaging.PublishError
	err = b.Publish(t.Context(), messaging.Message{Topic: "a"}, messaging.Message{})
	if err == nil || errors.As(err, &pe) || messaging.IsPermanent(err) || strings.Contains(err.Error(), "hidden") {
		t.Errorf("publish: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := b.Subscribe(ctx, "g", []string{"a"}, func(context.Context, messaging.Delivery) error { return nil }); err != nil {
		t.Errorf("subscribe gave up: %v", err)
	}
	if _, err := b.DeadLetterStats(t.Context(), "a"); err == nil {
		t.Error("stats without a server")
	}
	if err := b.Close(); err != nil {
		t.Error(err)
	}
	if err := b.Publish(t.Context(), messaging.Message{Topic: "a"}); !errors.Is(err, errClosed) {
		t.Errorf("publish after Close: %v", err)
	}
}

func TestUntrustedCertificate(t *testing.T) {
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	b, err := New(Settings{URL: "amqps://app:hidden@" + srv.Listener.Addr().String()}, WithLogger(quietLog()))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var pe *messaging.PublishError
	if err := b.Publish(t.Context(), messaging.Message{Topic: "a"}); err == nil || errors.As(err, &pe) {
		t.Errorf("publish: %v", err)
	}
	var cert *tls.CertificateVerificationError
	if err := b.Subscribe(t.Context(), "g", []string{"a"}, func(context.Context, messaging.Delivery) error { return nil }); !errors.As(err, &cert) {
		t.Errorf("subscribe: %v", err)
	}
}
