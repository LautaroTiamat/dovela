package analyzer

import (
	"testing"
	"time"
)

func TestParseDay(t *testing.T) {
	for in, want := range map[string]string{
		"2026-06-01":                "2026-06-01T00:00:00Z",
		"1970-01-01":                "1970-01-01T00:00:00Z",
		"9999-12-31":                "9999-12-31T00:00:00Z",
		"2028-02-29":                "2028-02-29T00:00:00Z",
		"2026-06-01T08:30:15Z":      "2026-06-01T08:30:15Z",
		"2027-01-01T09:00:00-03:00": "2027-01-01T12:00:00Z",
		"2027-01-01T00:30:00+05:30": "2026-12-31T19:00:00Z",
		"1970-01-01T01:00:00+01:00": "1970-01-01T00:00:00Z",
		"9999-12-31T22:59:59-01:00": "9999-12-31T23:59:59Z",
		"9999-12-31T23:59:59Z":      "9999-12-31T23:59:59Z",
		"2026-06-01T08:30:15-00:00": "2026-06-01T08:30:15Z",
		"2026-06-01T23:30:15+23:59": "2026-05-31T23:31:15Z",
	} {
		got, ok := parseDay(in)
		if !ok || got.Format(time.RFC3339) != want || got.Location() != time.UTC {
			t.Errorf("parseDay(%q) = %v, %v, want %s", in, got, ok, want)
		}
	}
	for _, in := range []string{
		"", " ", "soon", "2026", "2026-06", "2026-6-1", "2026-06-1", "26-06-01", "2026/06/01", "20260601", "2026-06-01T", "2026-06-01Z",
		"2026-13-01", "2026-00-10", "2026-02-30", "2027-02-29", "2026-06-31", "2026-06-01 2026-06-02", "2026-06-01 x",
		"2026-06-01T08:30:15", "2026-06-01T08:30Z", "2026-06-01T08:30:15.5Z", "2026-06-01T08:30:15,5Z", "2026-06-01T08:30:15.000Z",
		"2026-06-01T08:30:15.0-03:00", "2026-06-01 08:30:15Z", "2026-06-01t08:30:15z", "2026-06-01T08:30:15+0300", "2026-06-01T08:30:15+03",
		"2026-06-01T24:00:00Z", "2026-06-01T08:60:00Z", "2026-06-01T08:30:60Z", "2026-06-01T08:30:15+24:00", "2026-06-01T08:30:15+00:60", "2026-06-01T08:30:15+0:300", "2026-06-01T08:30:15-1:00:", " 2026-06-01", "2026-06-01 ", "2026-06-01T08:30:15 Z",
		"1969-12-31", "1969-12-31T23:59:59Z", "1970-01-01T00:00:00+00:01", "0000-01-01", "0001-01-01T00:00:00Z",
		"10000-01-01", "9999-12-31T23:59:59-00:01", "+2026-06-01", "-2026-06-01", "２０２６-06-01", "2026-06-01\x00", "@1780272000",
		"Fri, 01 Jan 2027 00:00:00 GMT", "2026-W23-1", "2026-152",
	} {
		if got, ok := parseDay(in); ok {
			t.Errorf("parseDay(%q) = %v, want it refused", in, got)
		}
	}
}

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
