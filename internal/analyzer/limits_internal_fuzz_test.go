package analyzer

import (
	"fmt"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// FuzzLimitParsers: the parsers of //dovela:timeout, //dovela:maxbody and
// //dovela:ratelimit never panic, never accept a value out of their bounds, and what they
// accept prints back to the same limits.
func FuzzLimitParsers(f *testing.F) {
	for _, s := range []string{"2s", "1m30s", "5m read=5m", "2m write=3m", "2m write=3m read=1m", "1h", "0s", "-1s", "1500us", "soon", "read=1m",
		"2m read=1m read=1m", "1", "65536", "512KiB", "10MiB", "1GiB", "10MB", "1.5MiB", "0", "1GiB1", "99999999999999999999GiB", "", " ", "=", "2m =", "1e3s",
		"5/m", "10/h burst=2", "3/h by=ip", "20/h by=caller burst=40", "1000000/s", "0/s", "5/d", "5/m burst=5 burst=5", "999999999/s", "٥/m"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if d, ok, inRange := parseLimitDuration(s); ok && inRange {
			if d < time.Millisecond || d > model.MaxEndpointTimeout || d%time.Millisecond != 0 {
				t.Fatalf("parseLimitDuration(%q) accepts %s", s, d)
			}
			if back, ok, inRange := parseLimitDuration(formatLimitDuration(d)); !ok || !inRange || back != d {
				t.Fatalf("%s prints as %q, which reads as %s", d, formatLimitDuration(d), back)
			}
		}
		if tm, bad, ok := parseTimeout(s); ok {
			if bad != "" || tm.handler <= 0 || tm.read < 0 || tm.write < 0 {
				t.Fatalf("parseTimeout(%q) = %+v, %q", s, tm, bad)
			}
			l := model.Limits{TimeoutMS: tm.handler.Milliseconds(), ReadTimeoutMS: tm.read.Milliseconds(), WriteTimeoutMS: tm.write.Milliseconds()}
			for _, ms := range []int64{l.TimeoutMS, l.ReadTimeoutMS, l.WriteTimeoutMS} {
				if ms < 0 || ms > 3_600_000 {
					t.Fatalf("parseTimeout(%q) accepts %d ms", s, ms)
				}
			}
			if back, _, ok := parseTimeout(formatTimeout(&l)); !ok || back != tm {
				t.Fatalf("%+v prints as %q, which reads as %+v", tm, formatTimeout(&l), back)
			}
		}
		if r, ok := parseRate(s); ok {
			if r.Requests < 0 || r.Requests > 999_999_999 || r.Burst < 0 || r.Burst > 999_999_999 || (r.By != "" && r.By != model.RateByIP && r.By != model.RateByCaller) {
				t.Fatalf("parseRate(%q) = %+v", s, r)
			}
			window := map[int]string{1: "s", 60: "m", 3600: "h"}[r.WindowSeconds]
			text := fmt.Sprintf("%d/%s burst=%d", r.Requests, window, r.Burst)
			if r.By != "" {
				text += " by=" + r.By
			}
			if back, ok := parseRate(text); !ok || back != r {
				t.Fatalf("%+v prints as %q, which reads as %+v", r, text, back)
			}
		} else if r != (model.RateLimit{}) {
			t.Fatalf("parseRate(%q) refuses it and returns %+v", s, r)
		}
		if n, ok := parseSize(s); ok {
			if n <= 0 || n >= maxSize {
				t.Fatalf("parseSize(%q) accepts %d", s, n)
			}
			if back, ok := parseSize(formatSize(n)); !ok || back != n {
				t.Fatalf("%d prints as %q, which reads as %d", n, formatSize(n), back)
			}
		}
	})
}
