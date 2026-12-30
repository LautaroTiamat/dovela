package dovela

import (
	"strings"
	"testing"
)

func FuzzOriginPatternMatch(f *testing.F) {
	for _, s := range []string{"https://app.example.com", "https://example.com", "https://a.b.example.com", "https://evil.example#.example.com", "null", "https://APP.EXAMPLE.COM:8443", "https://app.example.com."} {
		f.Add("https://*.example.com", s)
		f.Add("https://*.example.com:8443", s)
	}
	f.Fuzz(func(t *testing.T, entry, origin string) {
		p, err := parseOriginPattern(entry)
		if err != nil {
			if p != (originPattern{}) {
				t.Fatalf("%q refused with a pattern", entry)
			}
			return
		}
		if !p.match(origin) {
			return
		}
		// What matched is scheme, one label, the domain and the port of the
		// pattern, and nothing else.
		rest, ok := strings.CutPrefix(origin, p.scheme)
		if !ok || len(origin) > maxOriginBytes {
			t.Fatalf("%q matched %+v", origin, p)
		}
		host := rest
		if p.port != "" {
			if host, ok = strings.CutSuffix(rest, ":"+p.port); !ok {
				t.Fatalf("%q matched %+v without its port", origin, p)
			}
		}
		lower := strings.ToLower(host)
		if !strings.HasSuffix(lower, p.suffix) || len(lower) != len(host) {
			t.Fatalf("%q matched %+v without its domain", origin, p)
		}
		label := host[:len(host)-len(p.suffix)]
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
			t.Fatalf("%q matched %+v with the label %q", origin, p, label)
		}
	})
}
