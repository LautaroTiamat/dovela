package respond

import (
	"mime"
	"strings"
	"testing"
)

// FuzzVendorJSON compares VendorJSON with its grammar, and checks that what
// it accepts is exactly one media type that no browser runs.
func FuzzVendorJSON(f *testing.F) {
	for _, s := range []string{
		"application/vnd.acme.book.v2+json", "application/x+json", "", "application/json", "application/problem+json", "text/html",
		"application/xhtml+xml;a=+json", "application/vnd.x+json; charset=utf-8", "Application/X+json", "application/+json",
		"application/x+json\r\n", "application/" + strings.Repeat("a", 82) + "+json", "application/a!#$&^_.+-z+json",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, mt string) {
		got := VendorJSON(mt)
		if want := vendorJSONReference(mt); got != want {
			t.Fatalf("VendorJSON(%q) = %v, the grammar says %v", mt, got, want)
		}
		if !got {
			return
		}
		parsed, params, err := mime.ParseMediaType(mt)
		if err != nil || parsed != mt || len(params) != 0 {
			t.Fatalf("%q parses as %q %v: %v", mt, parsed, params, err)
		}
		if !strings.HasPrefix(mt, "application/") || !strings.HasSuffix(mt, "+json") || strings.ContainsAny(mt, " ;,\r\n\t\"") || mt != strings.ToLower(mt) || len(mt) > 98 {
			t.Fatalf("accepted %q", mt)
		}
	})
}
