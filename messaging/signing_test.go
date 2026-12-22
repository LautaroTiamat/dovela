package messaging

import (
	"bytes"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/env"
)

func testKey(id string, b byte) SigningKey {
	return SigningKey{ID: id, Secret: bytes.Repeat([]byte{b}, MinSigningSecret)}
}

func testSigner(t testing.TB, now time.Time, keys ...SigningKey) *Signer {
	t.Helper()
	sg, err := NewSigner(keys...)
	if err != nil {
		t.Fatal(err)
	}
	sg.now = func() time.Time { return now }
	return sg
}

func signedMessage(t testing.TB, sg *Signer) Message {
	t.Helper()
	m, err := sg.Sign(Message{ID: "m1", Topic: "orders.placed", Key: "7", Payload: []byte(`{"order":"7"}`),
		Headers: map[string]string{"X-Request-Id": "r-1", "id": "7", "reason": "late"}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSignAndVerify(t *testing.T) {
	now := time.UnixMilli(1_765_000_000_000)
	sg := testSigner(t, now, testKey("k1", 1))
	headers := map[string]string{"a": "1", "Dovela-Signature": "stale"}
	m, err := sg.Sign(Message{Topic: "t", Payload: []byte("p"), Headers: headers})
	if err != nil {
		t.Fatal(err)
	}
	if m.ID == "" || m.Time.IsZero() || !strings.HasPrefix(m.Headers[SigningHeader], "v1;kid=k1;t=1765000000000;sig=") {
		t.Fatalf("%+v", m)
	}
	if headers["Dovela-Signature"] != "stale" || len(headers) != 2 {
		t.Fatal("the caller's headers changed")
	}
	if err := sg.Verify(m, time.Hour); err != nil {
		t.Fatal(err)
	}
	// Signing again replaces the signature, whatever the case of its name.
	m.Headers["dovela-signature"] = m.Headers[SigningHeader]
	delete(m.Headers, SigningHeader)
	again, err := sg.Sign(m)
	if err != nil || len(again.Headers) != 2 || sg.Verify(again, 0) != nil {
		t.Fatalf("re-sign: %v %v", again.Headers, err)
	}
	// Messages without headers, payload or key sign too.
	empty, err := sg.Sign(Message{Topic: "t"})
	if err != nil || sg.Verify(empty, 0) != nil {
		t.Fatalf("empty: %v", err)
	}
	if _, err := sg.Sign(Message{Topic: "t", Headers: map[string]string{"a": "\xff"}}); err == nil {
		t.Fatal("invalid UTF-8 header signed")
	}
}

func TestVerifyRejectsTampering(t *testing.T) {
	now := time.UnixMilli(1_765_000_000_000)
	sg := testSigner(t, now, testKey("k1", 1), testKey("k2", 2))
	orig := signedMessage(t, sg)
	sig := orig.Headers[SigningHeader]
	for name, change := range map[string]func(m *Message){
		"payload":       func(m *Message) { m.Payload = []byte(`{"order":"8"}`) },
		"payload empty": func(m *Message) { m.Payload = nil },
		"topic":         func(m *Message) { m.Topic = "orders.cancelled" },
		"id":            func(m *Message) { m.ID = "m2" },
		"key":           func(m *Message) { m.Key = "8" },
		"header value":  func(m *Message) { m.Headers["id"] = "8" },
		"header name":   func(m *Message) { m.Headers["Id"] = m.Headers["id"]; delete(m.Headers, "id") },
		"header added":  func(m *Message) { m.Headers["X-Tenant"] = "other" },
		"header gone":   func(m *Message) { delete(m.Headers, "reason") },
		"fields moved":  func(m *Message) { m.Topic, m.Key = m.Topic+"7", "" },
		"other key":     func(m *Message) { m.Headers[SigningHeader] = strings.Replace(sig, "kid=k1", "kid=k2", 1) },
		"unknown key":   func(m *Message) { m.Headers[SigningHeader] = strings.Replace(sig, "kid=k1", "kid=k9", 1) },
		"time": func(m *Message) {
			m.Headers[SigningHeader] = strings.Replace(sig, "t=1765000000000", "t=1765000000001", 1)
		},
		"two headers":   func(m *Message) { m.Headers["dovela-signature"] = sig },
		"version":       func(m *Message) { m.Headers[SigningHeader] = "v2" + sig[2:] },
		"truncated mac": func(m *Message) { m.Headers[SigningHeader] = sig[:len(sig)-2] },
		"padded mac":    func(m *Message) { m.Headers[SigningHeader] = sig + "=" },
		"long":          func(m *Message) { m.Headers[SigningHeader] = sig + strings.Repeat("A", 300) },
		"leading zero":  func(m *Message) { m.Headers[SigningHeader] = strings.Replace(sig, "t=", "t=0", 1) },
		"signed time":   func(m *Message) { m.Headers[SigningHeader] = strings.Replace(sig, "t=", "t=+", 1) },
	} {
		m := orig
		m.Headers = maps.Clone(orig.Headers)
		change(&m)
		if err := sg.Verify(m, 0); !errors.Is(err, ErrInvalidSignature) {
			t.Errorf("%s: %v", name, err)
		} else if strings.Contains(err.Error(), "order") {
			t.Errorf("%s: the error shows the payload: %v", name, err)
		}
	}
	unsigned := orig
	unsigned.Headers = maps.Clone(orig.Headers)
	delete(unsigned.Headers, SigningHeader)
	if err := sg.Verify(unsigned, 0); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("unsigned: %v", err)
	}
	if err := sg.Verify(orig, 0); err != nil {
		t.Fatal(err)
	}
}

func TestSigningKeyRotation(t *testing.T) {
	now := time.Now()
	k1, k2 := testKey("k1", 1), testKey("k2", 2)
	old := testSigner(t, now, k1)         // before the rotation
	both := testSigner(t, now, k1, k2)    // step 1: k2 added
	rotated := testSigner(t, now, k2, k1) // step 2: k2 signs
	newOnly := testSigner(t, now, k2)     // step 3: k1 removed
	m1, m2 := signedMessage(t, old), signedMessage(t, rotated)
	if !strings.Contains(signedMessage(t, both).Headers[SigningHeader], "kid=k1;") || !strings.Contains(m2.Headers[SigningHeader], "kid=k2;") {
		t.Fatal("the first key must sign")
	}
	for _, v := range []*Signer{old, both, rotated} {
		if err := v.Verify(m1, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []*Signer{both, rotated, newOnly} {
		if err := v.Verify(m2, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if err := newOnly.Verify(m1, time.Hour); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("removed key: %v", err)
	}
	// Same ID, another secret: rejected.
	if err := testSigner(t, now, testKey("k1", 9)).Verify(m1, time.Hour); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("other secret: %v", err)
	}
}

func TestSignatureAge(t *testing.T) {
	signedAt := time.UnixMilli(1_765_000_000_000)
	sg := testSigner(t, signedAt, testKey("k1", 1))
	m := signedMessage(t, sg)
	for _, c := range []struct {
		later  time.Duration
		maxAge time.Duration
		ok     bool
	}{
		{0, DefaultSignatureMaxAge, true},
		{7 * 24 * time.Hour, DefaultSignatureMaxAge, true},
		{7*24*time.Hour + time.Second, DefaultSignatureMaxAge, false},
		{30 * 24 * time.Hour, 0, true},
		{-4 * time.Minute, time.Hour, true},
		{-6 * time.Minute, time.Hour, false},
	} {
		sg.now = func() time.Time { return signedAt.Add(c.later) }
		if err := sg.Verify(m, c.maxAge); (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrInvalidSignature)) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestNewSignerAndParseSigningKey(t *testing.T) {
	for _, keys := range [][]SigningKey{
		nil,
		{{ID: "", Secret: testKey("x", 1).Secret}},
		{{ID: "a b", Secret: testKey("x", 1).Secret}},
		{{ID: strings.Repeat("a", 65), Secret: testKey("x", 1).Secret}},
		{{ID: "k", Secret: make([]byte, MinSigningSecret-1)}},
		{testKey("k", 1), testKey("k", 2)},
	} {
		if _, err := NewSigner(keys...); err == nil {
			t.Errorf("%v accepted", keys)
		}
	}
	// The signer keeps its own copy of the secrets.
	k := testKey("k", 1)
	sg, _ := NewSigner(k)
	m := signedMessage(t, sg)
	k.Secret[0] = 2
	if err := sg.Verify(m, 0); err != nil {
		t.Fatal(err)
	}

	secret := bytes.Repeat([]byte{0xfb}, 40)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		k, err := ParseSigningKey(" 2026-12_a.b:" + enc.EncodeToString(secret) + " ")
		if err != nil || k.ID != "2026-12_a.b" || !bytes.Equal(k.Secret, secret) {
			t.Errorf("%v %v", k, err)
		}
	}
	short := base64.StdEncoding.EncodeToString(secret[:31])
	for _, bad := range []string{"", "k", ":" + short, "a b:" + short, "k:" + short, "k:not base64!", "k:" + base64.StdEncoding.EncodeToString(secret) + "x"} {
		_, err := ParseSigningKey(bad)
		if err == nil {
			t.Errorf("%q accepted", bad)
			continue
		}
		if _, enc, _ := strings.Cut(bad, ":"); enc != "" && strings.Contains(err.Error(), enc) {
			t.Errorf("the error shows the secret: %v", err)
		}
	}
}

func TestSigningSettings(t *testing.T) {
	secret := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	var s SigningSettings
	if err := env.Load(&s, env.WithLookup(func(string) (string, bool) { return "", false })); err != nil {
		t.Fatal(err)
	}
	if s.Enabled() || s.MaxAge != DefaultSignatureMaxAge || s.AllowUnsigned || s.Check(dovela.Settings{}) != nil {
		t.Fatalf("defaults %+v", s)
	}
	if sg, err := s.Signer(); sg != nil || err != nil {
		t.Fatal("a signer without keys")
	}
	vars := map[string]string{"MESSAGING_SIGNING_KEYS": "k2:" + secret + ", k1:" + secret, "MESSAGING_SIGNATURE_MAX_AGE": "48h", "MESSAGING_ALLOW_UNSIGNED": "true"}
	if err := env.Load(&s, env.WithLookup(func(k string) (string, bool) { v, ok := vars[k]; return v, ok })); err != nil {
		t.Fatal(err)
	}
	if !s.Enabled() || len(s.Keys) != 2 || s.MaxAge != 48*time.Hour || !s.AllowUnsigned || s.Check(dovela.Settings{}) != nil {
		t.Fatalf("%+v", s)
	}
	sg, err := s.Signer()
	if err != nil || sg.signID != "k2" {
		t.Fatalf("signer %v", err)
	}
	if (SigningSettings{}).maxAge() != DefaultSignatureMaxAge || s.maxAge() != 48*time.Hour {
		t.Fatal("maxAge")
	}

	bad := SigningSettings{Keys: []string{"k1:" + secret, "k1:" + secret, "k3:c2hvcnQ=", "nokey"}, MaxAge: -time.Second}
	err = bad.Check(dovela.Settings{})
	if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "c2hvcnQ") ||
		!strings.Contains(err.Error(), "key 3") || !strings.Contains(err.Error(), "key 4") || !strings.Contains(err.Error(), "k1 appears twice") ||
		!strings.Contains(err.Error(), "negative") {
		t.Fatalf("%v", err)
	}
	if err := bad.Check(dovela.Settings{Language: "es"}); err == nil || !strings.Contains(err.Error(), "la clave 3") {
		t.Fatalf("es: %v", err)
	}
	if _, err := bad.Signer(); err == nil {
		t.Fatal("bad keys accepted")
	}
}

func TestSignedOutbox(t *testing.T) {
	store := &memStore{}
	sg := testSigner(t, time.Now(), testKey("k1", 1))
	ob := NewSignedOutbox(store, sg)
	headers := map[string]string{"k": "v"}
	if err := ob.Publish(t.Context(), Message{Topic: "a", Payload: []byte("p"), Headers: headers}); err != nil {
		t.Fatal(err)
	}
	if m := store.row(0).Message; m.ID == "" || m.Headers["k"] != "v" || sg.Verify(m, time.Hour) != nil {
		t.Fatalf("%+v", m)
	}
	if len(headers) != 1 {
		t.Fatal("the caller's headers changed")
	}
	if err := ob.Publish(t.Context(), Message{Topic: "a", Headers: map[string]string{"k": "\xff"}}); err == nil {
		t.Fatal("unsignable message stored")
	}
	if err := NewSignedOutbox(store, nil).Publish(t.Context(), Message{Topic: "b"}); err != nil || store.row(1).Headers[SigningHeader] != "" {
		t.Fatalf("nil signer: %v", err)
	}
}

func TestConsumerVerifiesSignatures(t *testing.T) {
	seen := make(chan seenCall, 10)
	srv, err := dovela.New(dovela.App{Manifest: []byte(testManifest), Routes: testRoutes(seen, nil)}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	k1 := testKey("k1", 1)
	sg := testSigner(t, time.Now(), k1)
	routes := []Route{{Topic: "orders.placed", Operation: "invoices.create", Header: http.Header{"X-Api-Key": {apiKey}}}}
	start := func(opts ...ConsumerOption) *memBroker {
		t.Helper()
		broker := &memBroker{}
		c, err := NewConsumer(broker, "billing", routes, append([]ConsumerOption{WithConsumerLogger(quiet())}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = c.Serve(t.Context(), srv) }()
		t.Cleanup(func() { _ = c.Shutdown(t.Context()) })
		waitFor(t, func() bool { broker.mu.Lock(); defer broker.mu.Unlock(); return broker.handler != nil })
		return broker
	}
	ctx := t.Context()
	signed, err := sg.Sign(Message{ID: "s1", Topic: "orders.placed", Payload: []byte(`{"order":"1"}`)})
	if err != nil {
		t.Fatal(err)
	}
	unsigned := Message{ID: "u1", Topic: "orders.placed", Payload: []byte(`{"order":"2"}`)}
	tampered := signed
	tampered.Payload = []byte(`{"order":"3"}`)

	strict := start(WithSigningKeys(k1))
	if err := strict.deliver(ctx, Delivery{Message: signed, Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	if s := <-seen; s.body != `{"order":"1"}` {
		t.Fatalf("%+v", s)
	}
	for _, m := range []Message{unsigned, tampered} {
		if err := strict.deliver(ctx, Delivery{Message: m, Attempt: 1}); !IsPermanent(err) {
			t.Fatalf("%s: %v", m.ID, err)
		}
	}
	if len(seen) != 0 {
		t.Fatal("a rejected message ran")
	}
	// Expired: older than the window.
	sg.now = func() time.Time { return time.Now().Add(-2 * time.Hour) }
	old, _ := sg.Sign(Message{ID: "o1", Topic: "orders.placed", Payload: []byte(`{}`)})
	short := start(WithSigningKeys(k1), WithSignatureMaxAge(time.Hour))
	if err := short.deliver(ctx, Delivery{Message: old}); !IsPermanent(err) || !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expired: %v", err)
	}
	if err := start(WithSigningKeys(k1), WithSignatureMaxAge(0)).deliver(ctx, Delivery{Message: old}); err != nil {
		t.Fatalf("no age limit: %v", err)
	}
	<-seen

	// Rolling out: unsigned messages pass, invalid ones do not.
	rollout := start(WithSigning(SigningSettings{Keys: []string{"k1:" + base64.StdEncoding.EncodeToString(k1.Secret)}, AllowUnsigned: true}))
	if err := rollout.deliver(ctx, Delivery{Message: unsigned}); err != nil {
		t.Fatal(err)
	}
	if s := <-seen; s.body != `{"order":"2"}` {
		t.Fatalf("%+v", s)
	}
	if err := rollout.deliver(ctx, Delivery{Message: tampered}); !IsPermanent(err) {
		t.Fatalf("tampered during rollout: %v", err)
	}
	// Without keys, nothing is verified (today's behavior).
	if err := start(WithSigning(SigningSettings{}), WithSigningKeys()).deliver(ctx, Delivery{Message: unsigned}); err != nil {
		t.Fatal(err)
	}
	<-seen

	for _, opt := range []ConsumerOption{
		WithSigningKeys(SigningKey{ID: "k", Secret: []byte("short")}),
		WithSigning(SigningSettings{Keys: []string{"nokey"}}),
	} {
		if _, err := NewConsumer(&memBroker{}, "billing", routes, opt); err == nil {
			t.Error("invalid keys accepted")
		}
	}
}
