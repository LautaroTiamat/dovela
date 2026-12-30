package page

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func sealKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func newSealer(t testing.TB, keys ...[]byte) *Sealer {
	t.Helper()
	s, err := NewSealer(keys...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSealer(t *testing.T) {
	s := newSealer(t, sealKey(1))
	for _, c := range []string{"a", "WyJhIiwxXQ", strings.Repeat("x", maxCursor)} {
		one, err := s.Seal("products.list", c)
		if err != nil {
			t.Fatal(err)
		}
		two, _ := s.Seal("products.list", c)
		if one == two || len(c) > 8 && strings.Contains(one, c) { // a letter may be there by chance
			t.Errorf("two sealings of a cursor are the same, or show it: %.60s", one)
		}
		for _, sealed := range []string{one, two} {
			if got, err := s.Open("products.list", sealed); err != nil || got != c {
				t.Errorf("%.20q: %.20q %v", c, got, err)
			}
		}
		for _, other := range []string{"products.lis", "products.list ", "Products.list", "p", "users.list"} {
			if got, err := s.Open(other, one); err != ErrInvalidCursor || got != "" {
				t.Errorf("opened for %q: %q %v", other, got, err)
			}
		}
	}
	// What a client decodes after it is opened is what was encoded.
	c, err := EncodeCursor("price,-id", 12.5, "b-7")
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := s.Seal("products.list", c)
	if len(sealed) > len(c)+45+len(c)/3 {
		t.Errorf("a cursor of %d characters takes %d", len(c), len(sealed))
	}
	opened, err := s.Open("products.list", sealed)
	var price float64
	var id string
	if err != nil || DecodeCursor(opened, "price,-id", &price, &id) != nil || price != 12.5 || id != "b-7" {
		t.Error(opened, err, price, id)
	}
	if err := DecodeCursor(sealed, "price,-id", &price, &id); err != ErrInvalidCursor {
		t.Errorf("a sealed cursor was decoded: %v", err)
	}
	if _, err := s.Open("products.list", c); err != ErrInvalidCursor {
		t.Errorf("a plain cursor was opened: %v", err)
	}
}

// The mistakes of the program are not those of the client.
func TestSealerMisuse(t *testing.T) {
	s := newSealer(t, sealKey(1))
	for _, purpose := range []string{"", strings.Repeat("p", 1025)} {
		for _, text := range []string{"", "abc"} {
			if _, err := s.Seal(purpose, text); err == nil {
				t.Errorf("sealed %q for a purpose of %d bytes", text, len(purpose))
			}
			if _, err := s.Open(purpose, text); err == nil || errors.Is(err, ErrInvalidCursor) {
				t.Errorf("opened %q for a purpose of %d bytes: %v", text, len(purpose), err)
			}
		}
	}
	if c, err := s.Seal(strings.Repeat("p", 1024), "abc"); err != nil || c == "" {
		t.Error(err)
	}
	for _, f := range []func(string, string) (string, error){s.Seal, s.Open} {
		if c, err := f("a", ""); c != "" || err != nil {
			t.Errorf("the first page: %q %v", c, err)
		}
	}
	if _, err := s.Seal("a", strings.Repeat("x", maxCursor+1)); err == nil {
		t.Error("sealed a cursor of 8 KiB and one byte")
	}
	for name, keys := range map[string][][]byte{
		"none": nil, "short": {make([]byte, 31)}, "short second": {sealKey(1), make([]byte, 31)}, "nine": bytes.SplitN(bytes.Repeat([]byte("k"), 9), nil, 9),
	} {
		if name == "nine" {
			for i := range keys {
				keys[i] = sealKey(byte(i))
			}
		}
		if s, err := NewSealer(keys...); err == nil || s != nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, s := range []*Sealer{nil, {}} {
		if _, err := s.Seal("a", "b"); err == nil {
			t.Error("a Sealer without keys sealed")
		}
		if _, err := s.Open("a", "b"); err == nil || errors.Is(err, ErrInvalidCursor) {
			t.Error("a Sealer without keys opened:", err)
		}
	}
}

func TestSealerKeys(t *testing.T) {
	a, b := sealKey('a'), sealKey('b')
	old := newSealer(t, a)
	sealed, err := old.Seal("x", "cursor")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newSealer(t, b).Open("x", sealed); err != ErrInvalidCursor {
		t.Errorf("another key opened it: %v", err)
	}
	both := newSealer(t, b, a)
	if c, err := both.Open("x", sealed); err != nil || c != "cursor" {
		t.Errorf("after the change of key: %q %v", c, err)
	}
	fresh, _ := both.Seal("x", "cursor")
	if _, err := old.Open("x", fresh); err != ErrInvalidCursor {
		t.Error("the first key does not seal")
	}
	// The keys are copies, and are not shown.
	for i := range a {
		a[i] = 0
	}
	if c, err := old.Open("x", sealed); err != nil || c != "cursor" {
		t.Errorf("the Sealer shares the key of its caller: %q %v", c, err)
	}
	for _, shown := range []string{fmt.Sprintf("%v %+v %#v", old, old, old), fmt.Sprintf("%v %+v %#v", *old, *old, *old)} {
		if strings.Contains(shown, "97 97") || strings.Contains(shown, "aaaa") || strings.Contains(shown, "0x61, 0x61") {
			t.Errorf("it shows its keys: %s", shown)
		}
	}
}

// Any change makes a cursor invalid, also one that the base64 decoder of Go
// would let pass.
func TestSealerChanged(t *testing.T) {
	s := newSealer(t, sealKey(1))
	for _, c := range []string{"abc", "abcd", "abcde"} { // every length of the last group
		sealed, _ := s.Seal("x", c)
		b, _ := base64.RawURLEncoding.DecodeString(sealed)
		for i := range len(b) * 8 {
			changed := bytes.Clone(b)
			changed[i/8] ^= 1 << (i % 8)
			if _, err := s.Open("x", base64.RawURLEncoding.EncodeToString(changed)); err != ErrInvalidCursor {
				t.Fatalf("bit %d changed: %v", i, err)
			}
		}
		const digits = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
		for _, d := range digits {
			if other := sealed[:len(sealed)-1] + string(d); other != sealed {
				if _, err := s.Open("x", other); err != ErrInvalidCursor {
					t.Errorf("another last character opens it: %v", err)
				}
			}
		}
		for _, other := range []string{sealed + "\n", "\r\n" + sealed, sealed[:5] + "\n" + sealed[5:], sealed + "=", sealed + "A", sealed[1:], sealed[:len(sealed)-4], " " + sealed} {
			if _, err := s.Open("x", other); err != ErrInvalidCursor {
				t.Errorf("%q: %v", other, err)
			}
		}
	}
	for _, n := range []int{1, sealedMinimum - 1, sealedMinimum} {
		b := make([]byte, n)
		b[0] = sealVersion
		if _, err := s.Open("x", base64.RawURLEncoding.EncodeToString(b)); err != ErrInvalidCursor {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
	// One that is too long is refused before anything is made of it.
	long := strings.Repeat("A", 1<<20)
	if n := testing.AllocsPerRun(100, func() { _, _ = s.Open("x", long) }); n > 0 {
		t.Errorf("%v allocations for a text over the limit", n)
	}
}

// The format never changes: clients hold sealed cursors during a deploy. The
// text was computed apart, with the crypto module of Node.js.
func TestSealerFormat(t *testing.T) {
	key, salt := make([]byte, 32), make([]byte, 16)
	for i := range key {
		key[i] = byte(i)
	}
	for i := range salt {
		salt[i] = byte(0xa0 + i)
	}
	const want = "AaChoqOkpaanqKmqq6ytrq9nfLKd7Jk-QZP4weQ39R4EXqr-UIgDmZa6hZFpVGkZgGD4htE"
	got, err := seal(key, salt, "products.list", "WyIwMTIzNDU2NyIsNDJd")
	if err != nil || got != want {
		t.Errorf("%s %v", got, err)
	}
	if c, err := newSealer(t, key).Open("products.list", want); err != nil || c != "WyIwMTIzNDU2NyIsNDJd" {
		t.Errorf("%q %v", c, err)
	}
}

// FuzzSealerOpen feeds Open any text a client could send.
func FuzzSealerOpen(f *testing.F) {
	s := newSealer(f, sealKey(1), sealKey(2))
	sealed, _ := newSealer(f, sealKey(3)).Seal("x", "cursor")
	f.Add(sealed)
	f.Add("AQ")
	f.Add(strings.Repeat("A", 60))
	f.Fuzz(func(t *testing.T, text string) {
		c, err := s.Open("x", text)
		if text == "" && err == nil && c == "" {
			return
		}
		if err != ErrInvalidCursor || c != "" {
			t.Fatalf("%q: %q %v", text, c, err)
		}
	})
}
