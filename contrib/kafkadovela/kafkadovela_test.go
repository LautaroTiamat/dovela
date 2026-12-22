package kafkadovela

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/env"
	"github.com/LautaroTiamat/dovela/messaging"
)

func quietLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

// TestLoadSettings loads the settings from the environment as dovela.Run does:
// the defaults must pass their own checks.
func TestLoadSettings(t *testing.T) {
	var s Settings
	none := env.WithLookup(func(string) (string, bool) { return "", false })
	if err := env.Load(&s, none); err != nil || s.Mechanism != "SCRAM-SHA-512" {
		t.Fatalf("defaults: %+v %v", s, err)
	}
	for _, m := range []string{"SCRAM-SHA-256", "PLAIN"} {
		set := env.WithLookup(func(k string) (string, bool) { return m, k == "KAFKA_SASL_MECHANISM" })
		if err := env.Load(&s, set); err != nil || s.Mechanism != m {
			t.Errorf("%s: %q %v", m, s.Mechanism, err)
		}
	}
}

func TestSettingsCheck(t *testing.T) {
	prod := dovela.Settings{Env: "production"}
	kf := []string{"a.example:9093", "[::1]:9093"}
	for _, c := range []struct {
		name string
		s    Settings
		st   dovela.Settings
		want string // part of the error, "" for none
	}{
		{"off", Settings{}, prod, ""},
		{"development", Settings{Brokers: []string{"localhost:9092"}}, dovela.Settings{}, ""},
		{"production", Settings{Brokers: kf, TLS: true, User: "app", Password: "hidden"}, prod, ""},
		{"plaintext", Settings{Brokers: kf, Plaintext: true, Mechanism: "PLAIN"}, prod, ""},
		{"no TLS", Settings{Brokers: kf, User: "app", Password: "hidden"}, prod, "KAFKA_TLS must be true"},
		{"URL", Settings{Brokers: []string{"kafka://app:hidden@mq:9092"}, TLS: true}, prod, "KAFKA_BROKERS must be"},
		{"no port", Settings{Brokers: []string{"mq"}, TLS: true}, prod, "KAFKA_BROKERS must be"},
		{"half the credentials", Settings{Brokers: kf, TLS: true, Password: "hidden"}, prod, "go together"},
		{"mechanism", Settings{Brokers: kf, TLS: true, Mechanism: "MD5"}, prod, "KAFKA_SASL_MECHANISM"},
		{"prefix", Settings{Brokers: kf, TLS: true, Prefix: "a:b"}, prod, "KAFKA_PREFIX"},
		{"CA", Settings{Brokers: kf, TLS: true, CAFile: "missing.pem"}, prod, "KAFKA_CA_FILE"},
		{"CA without TLS", Settings{Brokers: kf, CAFile: "missing.pem"}, dovela.Settings{}, "KAFKA_TLS=true"},
		{"Spanish", Settings{Brokers: kf}, dovela.Settings{Env: "production", Language: "es"}, "debe ser true"},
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
	for _, s := range []Settings{{}, {Brokers: kf, Prefix: "ñ"}, {Brokers: kf, User: "u", Mechanism: "x"}} {
		if _, err := New(s); err == nil {
			t.Errorf("a broker with %+v", s)
		}
	}
}

// TestMessageRoundTrip: what a consumer receives is what was published, or
// the signature of a message would not match.
func TestMessageRoundTrip(t *testing.T) {
	m := messaging.Message{ID: "m-1", Topic: "a.b", Key: "k", Payload: []byte(`{"a":1}`), Time: time.UnixMilli(1_700_000_000_123).UTC(),
		Headers: map[string]string{"X-Request-Id": "r", "Dovela-Signature": "v1;x", "empty": "", "x-mine": "ñ\x00"}}
	r, err := record("p.a.b", m)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Timestamp.IsZero() {
		t.Error("the retention of Kafka would count from when the message was made")
	}
	for range 2 { // as published, and after a move
		got := message("a.b", r)
		if got.ID != m.ID || got.Topic != m.Topic || got.Key != m.Key || string(got.Payload) != string(m.Payload) || !got.Time.Equal(m.Time) || !maps.Equal(got.Headers, m.Headers) {
			t.Fatalf("got %+v, want %+v", got, m)
		}
		r = again("x", r, header(headerAttempt, "3"), header(headerDue, "5"))
		if getInt(r, headerAttempt) != 3 || len(r.Headers) != len(m.Headers)+4 {
			t.Fatalf("moved with %v", r.Headers)
		}
	}

	// From other producers.
	f := &kgo.Record{Topic: "t", Partition: 2, Offset: 7, Timestamp: time.UnixMilli(5000), Headers: []kgo.RecordHeader{{Key: "a", Value: []byte("1")}, {Key: "a", Value: []byte("2")}}}
	got := message("t", f)
	if got.ID != "t/2/7" || !got.Time.Equal(time.UnixMilli(5000)) || !maps.Equal(got.Headers, map[string]string{"a": "2"}) {
		t.Errorf("foreign message: %+v", got)
	}
	moved := again("x", f)
	moved.Offset, moved.Timestamp = 99, time.Now()
	if m := message("t", moved); m.ID != got.ID || !m.Time.Equal(got.Time) || moved.Value == nil {
		t.Errorf("a foreign message moved: %+v", m)
	}
	if r, err := record("t", messaging.Message{}); err != nil || r.Key != nil || r.Value == nil {
		t.Errorf("empty message: %+v %v", r, err)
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

func TestGetCount(t *testing.T) {
	for v, want := range map[string]int{"": 0, "x": 0, "-3": 0, "7": 7, "1073741825": 1 << 30, "99999999999999999999": 0} {
		if n := getCount(&kgo.Record{Headers: []kgo.RecordHeader{header(headerAttempt, v)}}, headerAttempt); n != want {
			t.Errorf("%q: %d, want %d", v, n, want)
		}
	}
}

func TestRefused(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{io.EOF, false}, {context.DeadlineExceeded, false}, {kerr.NotEnoughReplicas, false}, {kerr.CoordinatorNotAvailable, false},
		{fmt.Errorf("x: %w", kerr.SaslAuthenticationFailed), true}, {&kgo.ErrGroupSession{Err: kerr.GroupAuthorizationFailed}, true}, {errMissing, true},
	} {
		if got := refused(c.err); got != c.want {
			t.Errorf("%v: %v", c.err, got)
		}
	}
}

func TestInvalidArguments(t *testing.T) {
	b, err := New(Settings{Brokers: []string{"127.0.0.1:1"}}, WithLogger(quietLog()))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	h := func(context.Context, messaging.Delivery) error { return nil }
	long := strings.Repeat("x", 240)
	for _, c := range []struct {
		group  string
		topics []string
	}{{"", []string{"a"}}, {"g", nil}, {"a.b", []string{"c"}}, {"a b", []string{"c"}}, {"g", []string{""}}, {"g", []string{"a/b"}}, {"g", []string{".."}}, {"g", []string{"dovela.x"}}, {"g", []string{long}}, {long, []string{"a"}}} {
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
	if _, err := b.DeadLetters(t.Context(), "a/b", "", 1); err == nil {
		t.Error("an invalid topic")
	}
	if _, err := b.Discard(t.Context(), "a", "x"); err == nil {
		t.Error("discard took an invalid ID")
	}
	if n, err := b.Requeue(t.Context(), "a"); n != 0 || err != nil {
		t.Errorf("requeue nothing: %d %v", n, err)
	}
}

// TestServerDown: an outage is not the fault of any message, and nobody waits
// past a deadline.
func TestServerDown(t *testing.T) {
	b, err := New(Settings{Brokers: []string{"127.0.0.1:1"}, User: "app", Password: "hidden"}, WithLogger(quietLog()))
	if err != nil {
		t.Fatal(err)
	}
	short := func() context.Context {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}
	start := time.Now()
	var pe *messaging.PublishError
	err = b.Publish(short(), messaging.Message{Topic: "a"}, messaging.Message{})
	if err == nil || errors.As(err, &pe) || messaging.IsPermanent(err) || strings.Contains(err.Error(), "hidden") {
		t.Errorf("publish: %v", err)
	}
	if err := b.Subscribe(short(), "g", []string{"a"}, func(context.Context, messaging.Delivery) error { return nil }); err != nil {
		t.Errorf("subscribe gave up: %v", err)
	}
	if _, err := b.DeadLetterStats(short(), "a"); err == nil {
		t.Error("stats without a server")
	}
	if err := b.Close(); err != nil {
		t.Error(err)
	}
	if err := b.Publish(t.Context(), messaging.Message{Topic: "a"}); !errors.Is(err, kgo.ErrClientClosed) {
		t.Errorf("publish after Close: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("it took %v", d)
	}
}

func TestUntrustedCertificate(t *testing.T) {
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	b, err := New(Settings{Brokers: []string{srv.Listener.Addr().String()}, TLS: true}, WithLogger(quietLog()))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var pe *messaging.PublishError
	if err := b.Publish(ctx, messaging.Message{Topic: "a"}); err == nil || errors.As(err, &pe) {
		t.Errorf("publish: %v", err)
	}
	var cert *tls.CertificateVerificationError
	if err := b.Subscribe(ctx, "g", []string{"a"}, func(context.Context, messaging.Delivery) error { return nil }); !errors.As(err, &cert) {
		t.Errorf("subscribe: %v", err)
	}
}
