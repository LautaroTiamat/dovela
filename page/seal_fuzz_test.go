package page

import (
	"strings"
	"testing"
)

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
