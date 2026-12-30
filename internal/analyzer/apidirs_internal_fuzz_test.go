package analyzer

import (
	"testing"
	"time"
)

// FuzzParseDay checks the reader of the dates of //dovela:deprecation and
// //dovela:sunset: it never panics, and what it accepts is a whole second
// from 1970 to 9999 that the manifest can carry as RFC 3339 in UTC.
func FuzzParseDay(f *testing.F) {
	for _, s := range []string{
		"2026-06-01", "2027-01-01T09:00:00-03:00", "9999-12-31T23:59:59Z", "1970-01-01", "", "soon", "2026-06-01T08:30:15.5Z",
		"2026-02-30", "10000-01-01", "2026-06-01 2026-06-02", "1969-12-31T23:59:59Z", "9999-12-31T23:59:59-00:01",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		d, ok := parseDay(s)
		if !ok {
			if !d.IsZero() {
				t.Fatalf("parseDay(%q) refused it with a value: %v", s, d)
			}
			return
		}
		if d.Location() != time.UTC || d.Nanosecond() != 0 || d.Unix() < 0 || d.Year() > 9999 || d.Year() < 1970 {
			t.Fatalf("parseDay(%q) = %v", s, d)
		}
		text := d.Format(time.RFC3339)
		back, err := time.Parse(time.RFC3339, text)
		if err != nil || !back.Equal(d) || len(text) != len("2006-01-02T15:04:05Z") {
			t.Fatalf("parseDay(%q) = %v, which does not read back from %q: %v", s, d, text, err)
		}
		// The same date written as the manifest carries it is accepted too.
		if again, ok := parseDay(text); !ok || !again.Equal(d) {
			t.Fatalf("parseDay(%q) = %v, %v, want %v", text, again, ok, d)
		}
	})
}
