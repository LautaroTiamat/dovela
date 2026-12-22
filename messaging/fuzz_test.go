package messaging

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// This file is self-contained (no helpers from other test files, no
// testing.TB): ClusterFuzzLite compiles it alone (see .clusterfuzzlite).

// fuzzSigner returns a signer whose clock stops at now.
func fuzzSigner(now time.Time) *Signer {
	sg, err := NewSigner(
		SigningKey{ID: "k1", Secret: bytes.Repeat([]byte{1}, MinSigningSecret)},
		SigningKey{ID: "k2", Secret: bytes.Repeat([]byte{2}, MinSigningSecret)},
	)
	if err != nil {
		panic(err)
	}
	sg.now = func() time.Time { return now }
	return sg
}

// FuzzVerifySignature feeds Verify untrusted signature headers and messages:
// it must never panic nor accept a forgery, and what Sign makes must verify.
func FuzzVerifySignature(f *testing.F) {
	sg := fuzzSigner(time.UnixMilli(1_765_000_000_000))
	good, err := sg.Sign(Message{ID: "m1", Topic: "orders.placed", Key: "7", Payload: []byte(`{"order":"7"}`),
		Headers: map[string]string{"X-Request-Id": "r-1", "id": "7", "reason": "late"}})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good.Headers[SigningHeader], "m1", "orders.placed", "7", []byte(`{"order":"7"}`), "id", "7")
	f.Add("v1;kid=k1;t=0;sig=", "", "", "", []byte{}, "", "")
	f.Add("v1;kid=k9;t=99999999999999;sig="+strings.Repeat("A", 43), "x", "y", "z", []byte("p"), "Dovela-Signature", "v1")
	f.Add(";;;", "\xff", "t", "", []byte(nil), "\xff", "\x00")
	f.Fuzz(func(t *testing.T, header, id, topic, key string, payload []byte, hk, hv string) {
		m := Message{ID: id, Topic: topic, Key: key, Payload: payload, Headers: map[string]string{SigningHeader: header, hk: hv}}
		if _, err := parseSignature(header); err == nil && len(header) > maxSignatureHeader {
			t.Fatal("an overlong header parsed")
		}
		// The signed message has three other headers, this one at most one:
		// nothing may verify.
		if err := sg.Verify(m, DefaultSignatureMaxAge); err == nil {
			t.Fatalf("a forged signature verified: %q", header)
		}
		// Round trip: whatever Sign accepts verifies, and any change to the
		// payload breaks it.
		delete(m.Headers, SigningHeader)
		s, err := sg.Sign(m)
		if err != nil {
			return
		}
		if err := sg.Verify(s, DefaultSignatureMaxAge); err != nil {
			t.Fatalf("signed message rejected: %v", err)
		}
		s.Payload = append(bytes.Clone(s.Payload), 0)
		if sg.Verify(s, 0) == nil {
			t.Fatal("changed payload verified")
		}
	})
}
