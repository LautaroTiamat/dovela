package textclean

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzClean: whatever the text, the result is valid UTF-8 within the limit,
// without a hidden rune.
func FuzzClean(f *testing.F) {
	f.Add("Mozilla/5.0", "", 512)
	f.Add("a\x00b\u202ec\xff", "_", 0)
	f.Add(strings.Repeat("é", 300), "", 7)
	f.Fuzz(func(t *testing.T, s, repl string, max int) {
		if Clean(repl, "", 0) != repl || max < 0 {
			t.Skip()
		}
		out := Clean(s, repl, max)
		if !utf8.ValidString(out) {
			t.Fatalf("Clean(%q) = %q is not valid UTF-8", s, out)
		}
		if max > 0 && len(out) > max {
			t.Fatalf("Clean(%q, %d) = %q is longer than the limit", s, max, out)
		}
		for _, r := range out {
			if Hidden(r) {
				t.Fatalf("Clean(%q) = %q keeps %U", s, out, r)
			}
		}
	})
}
