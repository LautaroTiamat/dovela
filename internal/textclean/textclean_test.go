package textclean

import (
	"strings"
	"testing"
)

func TestHidden(t *testing.T) {
	hidden := []rune{
		0x00, '\t', '\n', '\r', 0x1b, 0x7f, 0x85, 0x9f, // Cc: C0, DEL, C1
		0x00ad, 0x061c, 0x200b, 0x200d, 0x200e, 0x200f, // Cf
		0x202a, 0x202e, 0x2060, 0x2066, 0x2069, 0xfeff, // Cf: bidi, joiners, BOM
		0xe0001, 0xe0041, 0xe007f, // Cf: tag characters
		0x2028, // Zl
		0x2029, // Zp
	}
	for _, r := range hidden {
		if !Hidden(r) {
			t.Errorf("Hidden(%U) = false", r)
		}
	}
	shown := []rune{' ', 'a', 'Z', '~', 0x00a0, 0x00e9, 0x00f1, 0x3000, 0x1f600, 0xfffd, 0xe000}
	for _, r := range shown {
		if Hidden(r) {
			t.Errorf("Hidden(%U) = true", r)
		}
	}
}

func TestClean(t *testing.T) {
	cases := []struct {
		name, in, repl string
		max            int
		want           string
	}{
		{"plain", "Mozilla/5.0 (X11; Linux x86_64)", "", 512, "Mozilla/5.0 (X11; Linux x86_64)"},
		{"empty", "", "", 512, ""},
		{"controls dropped", "a\x00b\x1bc\x7fd\te\u0085f", "", 0, "abcdef"},
		{"invalid utf-8 dropped", "a\xffb\xc3", "", 0, "ab"},
		{"bidi dropped", "a\u202eb\u2066c\u200fd", "", 0, "abcd"},
		{"zero width and bom dropped", "a\u200bb\ufeffc\u2060d", "", 0, "abcd"},
		{"tags dropped", "a\U000E0041\U000E0042b", "", 0, "ab"},
		{"separators dropped", "a\u2028b\u2029c", "", 0, "abc"},
		{"letters kept", "ñandú 日本 😀", "", 0, "ñandú 日本 😀"},
		{"replacement kept as text", "a\ufffdb", "", 0, "a\ufffdb"},
		{"replaced", "report.pdf\x00.html", "_", 0, "report.pdf_.html"},
		{"invalid replaced", "a\xffb", "_", 0, "a_b"},
		{"format replaced", "x\u202egpj.exe", "_", 0, "x_gpj.exe"},
		{"ascii cut", strings.Repeat("x", 600), "", 512, strings.Repeat("x", 512)},
		{"two byte runes cut", strings.Repeat("é", 300), "", 512, strings.Repeat("é", 256)},
		{"never splits a rune", strings.Repeat("x", 511) + "é", "", 512, strings.Repeat("x", 511)},
		{"cut after dropping", "\x00" + strings.Repeat("x", 512), "", 512, strings.Repeat("x", 512)},
		{"replacement cut", strings.Repeat("x", 4) + "\x00\x00", "_", 5, "xxxx_"},
		{"no limit", strings.Repeat("é", 300), "", 0, strings.Repeat("é", 300)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Clean(c.in, c.repl, c.max)
			if got != c.want {
				t.Fatalf("Clean(%q, %q, %d) = %q, want %q", c.in, c.repl, c.max, got, c.want)
			}
		})
	}
}

func TestCleanDoesNotAllocateForPlainText(t *testing.T) {
	ua := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	if n := testing.AllocsPerRun(100, func() { _ = Clean(ua, "", 512) }); n != 0 {
		t.Fatalf("Clean of a browser User-Agent allocates %v times", n)
	}
}
