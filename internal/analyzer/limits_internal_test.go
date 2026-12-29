package analyzer

import (
	"fmt"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
)

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"1": 1, "65536": 65536, "512KiB": 512 << 10, "10MiB": 10 << 20, "1GiB": 1 << 30, "64GiB": 64 << 30,
		"007": 7, "1125899906842623": 1<<50 - 1, "1048575GiB": 1048575 << 30,
	} {
		if got, ok := parseSize(in); !ok || got != want {
			t.Errorf("parseSize(%q) = %d, %v, want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "0", "0KiB", "-1", "+1", "1.5MiB", "10MB", "10KB", "10kb", "10mib", "1GiB1", "GiB", "10 MiB", " 10", "10 ",
		"1e3", "0x10", "1_000", "1125899906842624", "1048576GiB", "999999999999999999", "9999999999999999999", "99999999999999999999", "１０"} {
		if got, ok := parseSize(in); ok {
			t.Errorf("parseSize(%q) = %d, want it refused", in, got)
		}
	}
	for n, want := range map[int64]string{1: "1", 1500: "1500", 4096: "4KiB", 5 << 20: "5MiB", 1 << 30: "1GiB", 1<<30 + 1: "1073741825", 3 << 29: "1536MiB"} {
		if got := formatSize(n); got != want {
			t.Errorf("formatSize(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestParseTimeout(t *testing.T) {
	for in, want := range map[string]timeouts{
		"2s":                    {handler: 2 * time.Second},
		"500ms":                 {handler: 500 * time.Millisecond},
		"1.5s":                  {handler: 1500 * time.Millisecond},
		"1h":                    {handler: time.Hour},
		"60m":                   {handler: time.Hour},
		"2m read=1m":            {handler: 2 * time.Minute, read: time.Minute},
		"2m write=3m":           {handler: 2 * time.Minute, write: 3 * time.Minute},
		"2m write=3m read=1m":   {handler: 2 * time.Minute, read: time.Minute, write: 3 * time.Minute},
		" 2m\tread=1m  ":        {handler: 2 * time.Minute, read: time.Minute},
		"1m read=2m":            {handler: time.Minute, read: 2 * time.Minute}, // the order of the three is the caller's check
		"1m30s write=1m30.001s": {handler: 90 * time.Second, write: 90*time.Second + time.Millisecond},
	} {
		if got, bad, ok := parseTimeout(in); !ok || bad != "" || got != want {
			t.Errorf("parseTimeout(%q) = %+v, %q, %v, want %+v", in, got, bad, ok, want)
		}
	}
	for in, wantBad := range map[string]string{
		"": "", "soon": "", "30": "", "read=1m": "", "2m 3m": "", "2m read": "", "2m read=": "", "2m read=1m read=1m": "",
		"2m write=3m write=4m": "", "2m idle=1m": "", "2m Read=1m": "", "2m =1m": "", "=2m": "",
		"0s": "0s", "0": "0", "-5s": "-5s", "61m": "61m", "1h0m0.001s": "1h0m0.001s", "1500us": "1500us", "1ns": "1ns",
		"2m read=0s": "0s", "2m write=2h": "2h", "2h read=1m": "2h",
	} {
		if got, bad, ok := parseTimeout(in); ok || bad != wantBad {
			t.Errorf("parseTimeout(%q) = %+v, %q, %v, want it refused with %q", in, got, bad, ok, wantBad)
		}
	}
	for d, want := range map[time.Duration]string{
		5 * time.Minute: "5m", 90 * time.Second: "1m30s", time.Hour: "1h", 90 * time.Minute: "1h30m", 500 * time.Millisecond: "500ms",
		2 * time.Second: "2s", time.Hour + 5*time.Second: "1h0m5s", 1500 * time.Millisecond: "1.5s",
	} {
		if got := formatLimitDuration(d); got != want {
			t.Errorf("formatLimitDuration(%s) = %q, want %q", d, got, want)
		}
	}
}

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
