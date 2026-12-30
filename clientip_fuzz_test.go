package dovela

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func FuzzParseForwarded(f *testing.F) {
	for _, s := range []string{"for=192.0.2.43", `for="[2001:db8::1]:4711";proto=https, for=unknown`, `for="a\", for=1.2.3.4`, `"`, `,;=`, `for="`, "for=_hidden, for=10.0.0.1 , ", `a="\\", for=1.1.1.1`} {
		f.Add(s, "")
		f.Add(s, s)
	}
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withTrustedProxies("10.0.0.0/8"), withClientIPHeader("Forwarded"))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, first, second string) {
		for _, values := range [][]string{{first}, {first, second}} {
			elems := parseForwarded(values)
			if len(elems) > maxForwardedElements {
				t.Fatalf("%d elements", len(elems))
			}
			// Whatever a client sent, the element that the proxy appends,
			// on the same line or on a line of its own, is read as the last.
			for _, appended := range [][]string{
				append(append([]string{}, values...), "for=203.0.113.7;proto=https"),
				append(append([]string{}, values[:len(values)-1]...), values[len(values)-1]+", for=203.0.113.7;proto=https"),
			} {
				if strings.ContainsAny(appended[len(appended)-1], "\r\n") {
					continue // no header line holds a line break
				}
				got := parseForwarded(appended)
				if len(got) == 0 || got[len(got)-1] != (forwardedElem{"203.0.113.7", "https"}) {
					t.Fatalf("%q: the element of the proxy is not the last: %+v", appended, got)
				}
				r := httptest.NewRequest("GET", "/items", nil)
				r.RemoteAddr = "10.0.0.1:1000"
				r.Header["Forwarded"] = appended
				if ip := srv.clientIP(r); ip != "203.0.113.7" {
					t.Fatalf("%q: client %s", appended, ip)
				}
				if !srv.overHTTPS(r) {
					t.Fatalf("%q: the scheme of the proxy was not read", appended)
				}
			}
		}
	})
}
