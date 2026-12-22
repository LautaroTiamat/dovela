package page_test

import (
	"errors"
	"testing"

	"github.com/LautaroTiamat/dovela/page"
)

// FuzzDecodeCursor feeds DecodeCursor any text a client could send: it must
// answer ErrInvalidCursor or decode, never fail otherwise or panic.
func FuzzDecodeCursor(f *testing.F) {
	c, _ := page.EncodeCursor("a,b", "x", 1)
	f.Add(c)
	f.Add("")
	f.Add("W10")
	f.Fuzz(func(t *testing.T, s string) {
		var a string
		var b int64
		if err := page.DecodeCursor(s, "a,b", &a, &b); err != nil && !errors.Is(err, page.ErrInvalidCursor) {
			t.Fatalf("%q: %v", s, err)
		}
	})
}
