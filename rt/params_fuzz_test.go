package rt_test

import (
	"errors"
	"math"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/rt"
)

// FuzzSplit: for any values and separator, the elements are never empty,
// have no space or tab around them and, in a query, no separator inside; there
// are never more of them than separators plus values; n is their number within
// the limit, and over it nothing is returned.
func FuzzSplit(f *testing.F) {
	for _, s := range [][3]string{{"1,2,3", "4", ","}, {" a , b ", ",,", ","}, {`"a, b", c`, `"\", x`, ","}, {"a||b", "", "||"}, {"", "", ""}, {"\x00,\xff", "\t", ","}, {`"`, `\`, ";"}} {
		f.Add(s[0], s[1], s[2], 3)
	}
	f.Fuzz(func(t *testing.T, a, b, sep string, limit int) {
		lines := []string{a, b}
		check := func(what string, vals []string, n, most int, inside string) {
			switch {
			case n > limit && vals != nil:
				t.Fatalf("%s: %d elements over the limit %d were returned", what, len(vals), limit)
			case n > limit && (limit >= 0 && n != limit+1 || limit < 0 && n > 1):
				t.Fatalf("%s: counted %d with the limit %d: it did not stop at the first element over it", what, n, limit)
			case n <= limit && n != len(vals):
				t.Fatalf("%s: n = %d for %d elements", what, n, len(vals))
			case n > most:
				t.Fatalf("%s: %d elements from %d separators and lines", what, n, most)
			}
			for _, e := range vals {
				if e == "" {
					t.Fatalf("%s: an empty element in %q", what, vals)
				}
				if inside != "" && (strings.Trim(e, " \t") != e || strings.Contains(e, inside)) {
					t.Fatalf("%s: the element %q has spaces around it or holds the separator", what, e)
				}
			}
		}
		vals, n := rt.SplitValues(url.Values{"x": lines}, "x", sep, limit)
		most := len(lines)
		if sep != "" {
			most += strings.Count(a, sep) + strings.Count(b, sep)
		}
		check("SplitValues", vals, n, most, sep)
		all, total := rt.SplitValues(url.Values{"x": lines}, "x", sep, math.MaxInt)
		if n <= limit && !slices.Equal(vals, all) || n > limit && total <= limit {
			t.Fatalf("SplitValues: %q with the limit %d, %q without", vals, limit, all)
		}

		h := http.Header{"X-List": lines}
		vals, n = rt.HeaderValues(h, "X-List", limit)
		check("HeaderValues", vals, n, len(lines)+strings.Count(a, ",")+strings.Count(b, ","), "")
		for _, e := range vals {
			if strings.Trim(e, " \t") != e {
				t.Fatalf("HeaderValues: spaces around %q", e)
			}
		}
		// Joined again, the elements read as the same list.
		if all, _ := rt.HeaderValues(h, "X-List", math.MaxInt); len(all) > 0 && !strings.ContainsAny(a+b, `"`) {
			again, _ := rt.HeaderValues(http.Header{"X-List": {strings.Join(all, ", ")}}, "X-List", math.MaxInt)
			if !slices.Equal(all, again) {
				t.Fatalf("HeaderValues: %q joined reads as %q", all, again)
			}
		}
	})
}

// FuzzParams: the new parsers never panic, a date that is accepted is the day
// that was written, and a text value over the bound never reaches its type.
func FuzzParams(f *testing.F) {
	for _, s := range []string{"2024-01-05", " 2024-02-29 ", "2024-02-30", "2024-1-5", "0000-00-00", "192.0.2.1", "::1", "", "\x00", strings.Repeat("9", 1025)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		v := new(rt.Violations)
		var day time.Time
		if rt.ParseDate(v, "day", raw, &day) {
			if got := day.Format(time.DateOnly); got != strings.TrimSpace(raw) || day.Location() != time.UTC || !day.Equal(day.Truncate(24*time.Hour)) {
				t.Fatalf("ParseDate(%q) = %v", raw, day)
			}
		} else if !day.IsZero() {
			t.Fatalf("ParseDate(%q) failed and stored %v", raw, day)
		}
		var c counted
		ok := rt.ParseText(v, "c", raw, &c)
		if ok != (len(raw) <= 1024) || c.calls != map[bool]int{true: 1, false: 0}[ok] {
			t.Fatalf("ParseText of %d bytes: %v, %d calls", len(raw), ok, c.calls)
		}
		var addr netip.Addr
		var n big.Int
		rt.ParseText(v, "addr", raw, &addr)
		rt.ParseText(v, "n", raw, &n)
		rt.ParseText(v, "p", raw, new(fuzzPanicking))
		if err := v.Err(); err != nil && !errors.Is(err, rt.ErrInvalidInput) {
			t.Fatalf("Err() = %v", err)
		}
	})
}

// counted counts the calls of its UnmarshalText and keeps what it was given.
type counted struct {
	calls int
	got   []byte
}

func (c *counted) UnmarshalText(b []byte) error {
	c.calls++
	c.got = b
	if len(b) > 0 {
		b[0] = '!' // the caller's value must not change
	}
	return nil
}

// fuzzPanicking is the type that the fuzz target makes panic. It is not one
// of those that TestParseTextPanic counts the log lines of.
type fuzzPanicking struct{}

func (*fuzzPanicking) UnmarshalText(b []byte) error { panic("no way to read " + string(b)) }
