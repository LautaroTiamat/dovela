package respond

import (
	"mime"
	"regexp"
	"strings"
	"testing"
)

// vendorJSONRe is the grammar of VendorJSON as its comment states it.
var vendorJSONRe = regexp.MustCompile(`^application/[a-z0-9][a-z0-9!#$&^_.+-]{0,80}\+json$`)

// vendorJSONReference is VendorJSON written with the grammar.
func vendorJSONReference(mt string) bool {
	return vendorJSONRe.MatchString(mt) && mt != "application/problem+json" && !strings.ContainsAny(mt, "\r\n")
}

func TestVendorJSON(t *testing.T) {
	for _, mt := range []string{
		"application/vnd.acme.book.v2+json", "application/x+json", "application/0+json", "application/vnd.api+json",
		"application/a!#$&^_.+-z+json", "application/x+json+json", "application/problem2+json", "application/problem.v1+json",
		"application/" + strings.Repeat("a", 81) + "+json",
	} {
		if !VendorJSON(mt) {
			t.Errorf("VendorJSON(%q) = false", mt)
		}
		// What it accepts is one media type, without parameters.
		if got, params, err := mime.ParseMediaType(mt); err != nil || got != mt || len(params) != 0 {
			t.Errorf("%q parses as %q %v: %v", mt, got, params, err)
		}
	}
	for _, mt := range []string{
		"", "application/json", "application/problem+json", "text/html", "image/svg+xml", "application/xml", "application/xhtml+xml",
		"application/xhtml+xml;a=+json", "application/vnd.x+json; charset=utf-8", "application/vnd.x+json;charset=utf-8",
		"application/vnd.x+json ", " application/vnd.x+json", "application/vnd.x +json", "application/vnd x+json",
		"Application/vnd.x+json", "application/Vnd.x+json", "application/vnd.x+JSON", "APPLICATION/VND.X+JSON",
		"application/vnd.x+json\r\n", "application/vnd.x+json\n", "application/vnd.x\r\nSet-Cookie: a=b+json", "application/vnd.x\x00+json",
		"application/+json", "application/.x+json", "application/-x+json", "application/+x+json", "application//x+json",
		"application/x/y+json", "application/x,text/html+json", "application/x\"+json", "application/x*+json", "application/x%+json",
		"application/x+jso", "application/x+json+", "application/x+xml", "application/x-json", "application/xjson",
		"text/vnd.x+json", "text/html+json", "image/svg+xml+json", "applicationx/x+json", "application/ñ+json",
		"application/" + strings.Repeat("a", 82) + "+json", "application/" + strings.Repeat("a", 1<<16) + "+json",
		"application", "application/", "+json", "/+json", "application/x+json/",
	} {
		if VendorJSON(mt) {
			t.Errorf("VendorJSON(%q) = true", mt)
		}
		if vendorJSONReference(mt) {
			t.Errorf("the grammar accepts %q", mt)
		}
	}
	if n := testing.AllocsPerRun(100, func() { VendorJSON("application/vnd.acme.book.v2+json") }); n != 0 {
		t.Errorf("VendorJSON allocates %v times per call", n)
	}
}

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
