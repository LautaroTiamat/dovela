// Package textclean cleans text that clients choose, such as a User-Agent or a
// file name, before Dovela records or sends it. It removes the characters that
// make a value read differently from what it holds: control characters (Cc),
// format characters (Cf: bidirectional controls, zero-width characters, the
// byte order mark, tag characters) and the line and paragraph separators (Zl,
// Zp). The result is always valid UTF-8.
//
// Every part of Dovela that cleans such text uses this package, so that one
// rule applies everywhere.
package textclean

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Hidden reports whether r is a rune that Clean removes or replaces: a
// control character, a format character, or a line or paragraph separator.
func Hidden(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}

// Clean returns s with every hidden rune (see Hidden) and every byte that is
// not valid UTF-8 replaced by repl, or dropped when repl is "". When max is
// greater than zero, the result is cut to at most max bytes, never inside a
// rune. Text of printable ASCII that fits is returned as it is, without
// allocating.
//
// A caller that must keep the positions of the removed characters, such as a
// file name ("report.pdf\x00.html" must not become "report.pdf.html"), passes
// a replacement; a caller that only records the text passes "".
func Clean(s, repl string, max int) string {
	if plain(s, max) {
		return s
	}
	if max > 0 && len(repl) > max {
		repl = ""
	}
	var b strings.Builder
	if max > 0 {
		b.Grow(min(len(s), max))
	} else {
		b.Grow(len(s))
	}
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		if r == utf8.RuneError && n <= 1 || Hidden(r) {
			if repl == "" {
				continue
			}
			if max > 0 && b.Len()+len(repl) > max {
				break
			}
			b.WriteString(repl)
			continue
		}
		if max > 0 && b.Len()+n > max {
			break
		}
		b.WriteString(s[i-n : i])
	}
	return b.String()
}

// plain reports whether s is printable ASCII of at most max bytes (any length
// when max is not positive).
func plain(s string, max int) bool {
	if max > 0 && len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
