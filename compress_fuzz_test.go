package dovela

import (
	"strings"
	"testing"
)

func FuzzAcceptsGzip(f *testing.F) {
	for _, seed := range [][2]string{
		{"gzip", ""}, {"gzip;q=0", ""}, {"br, gzip;q=0.5, *;q=0", "identity"}, {"*", "gzip;q=0.000"}, {"gzip;q=1.000", "GZIP ; q=0.1"},
		{"x-gzip, deflate", "*;q=0.001"}, {";q=1,,gzip;", "gzip;q=1;q=0"}, {strings.Repeat("a,", 40) + "gzip", "\tgzip\t;\tq=1\t"},
	} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		for _, values := range [][]string{{a}, {a, b}, {b, a}, {a + "," + b}} {
			got := acceptsGzip(values)
			if want := acceptsGzipByTheBook(values); got != want {
				t.Fatalf("%q: %t, the reference says %t", values, got, want)
			}
			all := strings.ToLower(strings.Join(values, ","))
			if got && !strings.Contains(all, "gzip") && !strings.Contains(all, "*") {
				t.Fatalf("%q accepts gzip without naming it", values)
			}
			// A refusal anywhere in the list is final.
			if acceptsGzip(append([]string{"gzip;q=0"}, values...)) || acceptsGzip(append(values[:len(values):len(values)], "gzip;q=0")) {
				t.Fatalf("%q with gzip;q=0 accepts gzip", values)
			}
		}
		// The two lines are one list.
		if acceptsGzip([]string{a, b}) != acceptsGzip([]string{a + "," + b}) {
			t.Fatalf("%q and %q are read differently on one line", a, b)
		}
	})
}
