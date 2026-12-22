package dovela

// The fuzz tests of the hardening features live apart from their unit
// tests: ClusterFuzzLite compiles a fuzz test's file with a replacement of
// package testing, so the file must not call helpers that take the real
// *testing.T (see .clusterfuzzlite/build.sh).

import (
	"strings"
	"testing"
)

func FuzzParseNamedKeys(f *testing.F) {
	f.Add("ops|||" + keyOps)
	f.Add("writer|a b|2030-01-01|" + keyWriter + "\nx")
	f.Add("|||")
	f.Add("a|b|c")
	f.Fuzz(func(t *testing.T, s string) {
		keys, problems := parseNamedKeys(strings.Split(s, ","))
		if len(problems) == 0 {
			for _, p := range checkNamedKeys(keys) {
				_ = p.text("es")
			}
		}
		for _, p := range problems {
			if p.entry < 1 || p.entry > len(keys) {
				t.Fatalf("problem %+v out of range (%d keys)", p, len(keys))
			}
		}
		for _, k := range keys {
			if strings.Contains(k.Key, "\n") || k.Key != strings.TrimSpace(k.Key) {
				t.Fatalf("key %q", k.Key)
			}
		}
	})
}

func FuzzHostAllowed(f *testing.F) {
	for _, s := range []string{"api.example.com", "*.example.org:443", "[::1]:80", "10.0.0.1", "[", "a:b:c", ":"} {
		f.Add(s, s)
	}
	f.Fuzz(func(t *testing.T, rule, host string) {
		r, err := parseHostRule(rule)
		if err != nil {
			return
		}
		srv := &Server{settings: settings{allowedHosts: []hostRule{r}}}
		if srv.hostAllowed(host) && !r.wild && r.port == "" {
			// An exact rule without a port matches only its own host.
			h, _, _ := splitHost(strings.ToLower(host))
			h = strings.TrimSuffix(h, ".")
			if !strings.EqualFold(h, r.host) && !strings.Contains(h, ":") {
				t.Fatalf("rule %q matched host %q", rule, host)
			}
		}
	})
}
