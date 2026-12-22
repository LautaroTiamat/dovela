package ui

import (
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

// dotSegment reports whether a path segment is "." or "..", in any of the
// spellings browsers resolve as such (WHATWG URL: ".%2e", "%2e%2e"…).
func dotSegment(seg string) bool {
	s := strings.ToLower(strings.ReplaceAll(strings.ToLower(seg), "%2e", "."))
	return s == "." || s == ".."
}

// FuzzSafeNext: whatever the attacker puts in ?next=, the browser lands inside
// the docs, on this origin.
func FuzzSafeNext(f *testing.F) {
	for _, s := range []string{"", "/", "/endpoints/x", "//evil.example", "/\\evil", "/../../evil", "/%2e%2e/evil",
		"/.%2E/x", "/..#", "/..?x", "/a/./b/", "https://evil.example", "/\t/evil", "/a\x00", "/%5c%5cevil", "/@evil.example"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, next string) {
		got := safeNext(next)
		if !strings.HasPrefix(got, "/") || strings.HasPrefix(got, "//") || strings.ContainsRune(got, '\\') {
			t.Fatalf("safeNext(%q) = %q: not a plain absolute path", next, got)
		}
		for _, c := range got {
			if c < 0x20 || c == 0x7f {
				t.Fatalf("safeNext(%q) = %q: control character", next, got)
			}
		}
		for _, seg := range strings.Split(got, "/") {
			if dotSegment(seg) {
				t.Fatalf("safeNext(%q) = %q: dot segment %q climbs out of the docs", next, got, seg)
			}
		}
		// Resolved the way a browser resolves a Location header.
		base, _ := url.Parse("https://app.example/_dovela/login")
		u, err := base.Parse("/_dovela" + got)
		if err != nil {
			return // the browser would not follow it either
		}
		if u.Host != "app.example" || !strings.HasPrefix(u.Path, "/_dovela") {
			t.Fatalf("safeNext(%q) = %q leads to %s", next, got, u)
		}
		if again := safeNext(got); again != got {
			t.Fatalf("safeNext not stable: %q → %q → %q", next, got, again)
		}
	})
}

// FuzzUnmaskToken: any CSRF header value is handled without panicking, and a
// masked token always unmasks to itself.
func FuzzUnmaskToken(f *testing.F) {
	f.Add("", token())
	f.Add("AAAA", "x")
	f.Add(maskToken(token()), token())
	f.Fuzz(func(t *testing.T, masked, tok string) {
		unmaskToken(masked)
		if tok == "" || len(tok) > 128 {
			return
		}
		if got, ok := unmaskToken(maskToken(tok)); !ok || got != tok {
			t.Fatalf("round trip of %q gave %q, %v", tok, got, ok)
		}
	})
}

// FuzzFailureKey: sign-in failures of one IPv6 /56 share one key, IPv4
// addresses keep their own, and nothing panics.
func FuzzFailureKey(f *testing.F) {
	f.Add("198.51.100.7", "2001:db8::1", "2001:db8::2")
	f.Add("garbage", "::ffff:1.2.3.4", "fe80::1%eth0")
	f.Fuzz(func(t *testing.T, v4, a, b string) {
		if ip, err := netip.ParseAddr(v4); err == nil && ip.Is4() && failureKey(v4) != v4 {
			t.Fatalf("IPv4 %q keyed as %q", v4, failureKey(v4))
		}
		x, errA := netip.ParseAddr(a)
		y, errB := netip.ParseAddr(b)
		if errA != nil || errB != nil || !x.Is6() || !y.Is6() || x.Unmap().Is4() || y.Unmap().Is4() || x.Zone() != "" || y.Zone() != "" {
			failureKey(a)
			failureKey(b)
			return
		}
		xs, ys := x.As16(), y.As16()
		same := [7]byte(xs[:7]) == [7]byte(ys[:7])
		if (failureKey(a) == failureKey(b)) != same {
			t.Fatalf("%s and %s: same /56 %v, keys %q and %q", a, b, same, failureKey(a), failureKey(b))
		}
	})
}
