package analyzer

import (
	"errors"
	"strings"
	"testing"
)

// FuzzParseBinding: the parser never panics; a name it accepts outside a
// header never holds a comma, and is one the source can carry; a header tag
// never yields an option; and without an error the name and its options spell
// the tag.
func FuzzParseBinding(f *testing.F) {
	for _, s := range []string{"id", "ids,comma", "day,date", "d,comma,date", "filter[name]", "a.b", "X-From,date", "", ",", "a,,b", "a,comma,comma", "\x00", `a"b\c`, strings.Repeat("x", 65)} {
		for i := range 5 {
			f.Add(i, s)
		}
	}
	sources := []string{InPath, InQuery, InHeader, InCookie, InForm}
	f.Fuzz(func(t *testing.T, i int, tag string) {
		src := sources[uint(i)%uint(len(sources))]
		b, err := parseBinding(src, tag)
		if src == InHeader {
			if b.Comma || b.Date || (err == nil) != (tag != "") || err == nil && b.Name != tag {
				t.Fatalf("header %q: %+v, %v", tag, b, err)
			}
			return
		}
		if errors.Is(err, errBindingName) {
			if b != (binding{}) {
				t.Fatalf("%s %q: an invalid name gave %+v", src, tag, b)
			}
			return
		}
		if b.Name == "" || strings.ContainsAny(b.Name, ", \t\r\n\"\\\x00") || !strings.HasPrefix(tag, b.Name) {
			t.Fatalf("%s %q: name %q", src, tag, b.Name)
		}
		if src == InForm && len(b.Name) > 64 {
			t.Fatalf("form %q: a name of %d bytes", tag, len(b.Name))
		}
		if err != nil {
			return
		}
		spelled := map[string]bool{b.Name: true, b.Name + ",comma": b.Comma && !b.Date, b.Name + ",date": b.Date && !b.Comma,
			b.Name + ",comma,date": b.Comma && b.Date, b.Name + ",date,comma": b.Comma && b.Date}
		if !spelled[tag] || tag == b.Name && (b.Comma || b.Date) {
			t.Fatalf("%s %q was read as %+v", src, tag, b)
		}
	})
}
