package ui

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzDeadView checks that what the dead-letters page shows of a message is
// bounded and whole characters, whatever the message is.
func FuzzDeadView(f *testing.F) {
	f.Add([]byte(`{"a":[1,"]\\\"["]}`), "key", 1)
	f.Add([]byte("[[[[[[[[]]]]]]]]"), "ñ", 1000)
	f.Add([]byte{0xff, 0xfe}, "\xff", 5000)
	f.Fuzz(func(t *testing.T, payload []byte, field string, repeat int) {
		repeat = min(max(repeat, 1), 20_000/(len(payload)+1)+1)
		payload = []byte(strings.Repeat(string(payload), repeat))
		v := newDeadView(DeadLetter{ID: field, Error: strings.Repeat(field, repeat), Headers: map[string]string{field: field}, Payload: payload})
		if len(v.Body) > 4*deadPayloadShown || len(v.Error) > deadFieldShown+len("…") {
			t.Fatalf("shows %d bytes of payload and %d of a field", len(v.Body), len(v.Error))
		}
		if !utf8.ValidString(v.Body) || v.Binary && v.Body != "" || !v.Binary && !v.Truncated && utf8.Valid(payload) != utf8.ValidString(v.Body) {
			t.Fatalf("binary %v, truncated %v, body %q", v.Binary, v.Truncated, v.Body)
		}
		if utf8.Valid(payload) && v.Binary {
			t.Fatal("text shown as binary")
		}
		if utf8.ValidString(field) && !utf8.ValidString(v.Error) {
			t.Fatal("a cut left half a character")
		}
	})
}
