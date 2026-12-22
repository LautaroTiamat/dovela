package elide

import (
	"strings"
	"testing"
)

func TestSplit(t *testing.T) {
	for _, tc := range []struct {
		msg           string
		from          int
		ends          []string
		before, after string
		ok            bool
	}{
		{"entry 'a' for key 'k'", 6, []string{"' for key "}, "entry ", "' for key 'k'", true},
		// The value holds the end: the last one counts.
		{"entry 'a' for key 'b' for key 'k'", 6, []string{"' for key "}, "entry ", "' for key 'k'", true},
		// An empty value.
		{"entry '' for key 'k'", 6, []string{"' for key "}, "entry ", "' for key 'k'", true},
		// Several ends: the last of all.
		{"value 'a' to x' for y", 6, []string{"' for ", "' to "}, "value ", "' for y", true},
		// A single quote is not its own end.
		{`syntax: "abc`, 8, []string{`"`}, "syntax: ", "", false},
		{`syntax: "a"b"`, 8, []string{`"`}, "syntax: ", `"`, true},
		{"no end 'abc", 7, []string{"' for key "}, "no end ", "", false},
		{"abc", 3, []string{"'"}, "abc", "", false},
		{"abc", -1, []string{"'"}, "abc", "", false},
		{"a 'b'", 2, []string{""}, "a ", "", false},
	} {
		before, after, ok := Split(tc.msg, tc.from, tc.ends...)
		if before != tc.before || after != tc.after || ok != tc.ok {
			t.Errorf("Split(%q, %d, %q) = %q, %q, %v; want %q, %q, %v", tc.msg, tc.from, tc.ends, before, after, ok, tc.before, tc.after, tc.ok)
		}
	}
}

// Whatever the value holds, nothing of it is left after the cut.
func FuzzSplit(f *testing.F) {
	f.Add("o'x", "' for key 'k'")
	f.Add("' for key 'x", "' for key 'k'")
	f.Add(`a"b\"c`, `"`)
	f.Fuzz(func(t *testing.T, value, end string) {
		if end == "" || strings.Contains(end, "\x00") {
			return
		}
		const prefix = "Duplicate entry "
		secret := value + "\x00SECRET\x00" + value
		msg := prefix + "'" + secret + end
		before, after, ok := Split(msg, len(prefix), end)
		if before != prefix || !ok || strings.Contains(before+after, "\x00SECRET\x00") {
			t.Fatalf("%q: %q %q %v", msg, before, after, ok)
		}
	})
}
