package dovela

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// FuzzManifestDate checks the reader of the dates of the manifest: it never
// panics, it accepts only what the generator writes, and the header values of
// an accepted date read back to the same instant.
func FuzzManifestDate(f *testing.F) {
	for _, s := range []string{
		"2026-06-01T00:00:00Z", "1970-01-01T00:00:00Z", "9999-12-31T23:59:59Z", "2026-06-01", "2026-06-01T02:00:00+02:00",
		"2026-06-01T00:00:00.5Z", "", "soon", "@1", "2026-06-01T00:00:00Z\r\nX: 1", "10000-01-01T00:00:00Z", "0000-01-01T00:00:00Z",
	} {
		f.Add(s, s)
	}
	f.Fuzz(func(t *testing.T, deprecation, sunset string) {
		if d, ok := manifestDate(deprecation); ok {
			if d.Location() != time.UTC || d.Format(time.RFC3339) != deprecation || d.Unix() < 0 || d.Year() > 9999 {
				t.Fatalf("manifestDate(%q) = %v", deprecation, d)
			}
		}
		l, err := resolveLifecycle(&model.Endpoint{ID: "x", Deprecation: deprecation, Sunset: sunset})
		if err != nil {
			if l != (routeLifecycle{}) {
				t.Fatalf("an error with values: %+v", l)
			}
			return
		}
		var since time.Time
		if deprecation == "" {
			if l.deprecation != "" {
				t.Fatalf("a header without a date: %q", l.deprecation)
			}
		} else {
			if len(l.deprecation) < 2 || l.deprecation[0] != '@' {
				t.Fatalf("Deprecation %q", l.deprecation)
			}
			n, err := strconv.ParseInt(l.deprecation[1:], 10, 64)
			if err != nil || strconv.FormatInt(n, 10) != l.deprecation[1:] || n < 0 {
				t.Fatalf("Deprecation %q: %v", l.deprecation, err)
			}
			since = time.Unix(n, 0).UTC()
			if since.Format(time.RFC3339) != deprecation {
				t.Fatalf("Deprecation %q is not %q", l.deprecation, deprecation)
			}
		}
		if sunset == "" {
			if l.sunset != "" {
				t.Fatalf("a header without a date: %q", l.sunset)
			}
			return
		}
		at, err := http.ParseTime(l.sunset)
		if err != nil || at.UTC().Format(time.RFC3339) != sunset || len(l.sunset) != len(http.TimeFormat) {
			t.Fatalf("Sunset %q of %q: %v", l.sunset, sunset, err)
		}
		if deprecation != "" && at.Before(since) {
			t.Fatalf("sunset %q before deprecation %q", sunset, deprecation)
		}
	})
}
