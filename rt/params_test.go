package rt_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/rt"
)

// problems returns the recorded problems as "field rule message" lines.
func problems(v *rt.Violations) []string {
	fe, ok := fault.As(v.Err())
	if !ok {
		return nil
	}
	var out []string
	for _, f := range fe.Fields() {
		out = append(out, f.Field+" "+f.Rule+" "+f.Message)
	}
	return out
}

// labels reads itself from text with a value receiver.
type labels map[string]bool

func (l labels) UnmarshalText(b []byte) error { l[string(b)] = true; return nil }

// stamp gets UnmarshalText from the time.Time it embeds.
type stamp struct{ time.Time }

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

// quoting fails with an error that repeats its input.
type quoting struct{}

func (*quoting) UnmarshalText(b []byte) error { return fmt.Errorf("cannot read %q", b) }

// panicking panics with a value that repeats its input.
type panicking struct{}

func (*panicking) UnmarshalText(b []byte) error { panic("no way to read " + string(b)) }

// fuzzPanicking is the type that the fuzz target makes panic. It is not one
// of those that TestParseTextPanic counts the log lines of.
type fuzzPanicking struct{}

func (*fuzzPanicking) UnmarshalText(b []byte) error { panic("no way to read " + string(b)) }

// alsoPanicking is a second type that panics, with an error of the runtime.
type alsoPanicking struct{}

func (*alsoPanicking) UnmarshalText(b []byte) error { b[len(b)] = 0; return nil }

func TestParseText(t *testing.T) {
	v := new(rt.Violations)
	var addr netip.Addr
	if !rt.ParseText(v, "addr", "192.0.2.7", &addr) || addr != netip.MustParseAddr("192.0.2.7") {
		t.Errorf("netip.Addr = %v", addr)
	}
	var ip net.IP
	if !rt.ParseText(v, "ip", "2001:db8::1", &ip) || !ip.Equal(net.ParseIP("2001:db8::1")) {
		t.Errorf("net.IP = %v", ip)
	}
	var n big.Int
	if !rt.ParseText(v, "n", "123456789012345678901234567890", &n) || n.String() != "123456789012345678901234567890" {
		t.Errorf("big.Int = %v", &n)
	}
	l := labels{}
	if !rt.ParseText(v, "l", "blue", l) || !l["blue"] {
		t.Errorf("a value receiver: %v", l)
	}
	var st stamp
	if !rt.ParseText(v, "st", "2026-01-02T03:04:05Z", &st) || st.Year() != 2026 {
		t.Errorf("an embedded time.Time: %v", st)
	}
	if v.Len() != 0 {
		t.Fatalf("problems of valid values: %v", problems(v))
	}

	// The type decides about spaces: they are not removed for it.
	if rt.ParseText(v, "spaces", " 192.0.2.7 ", &addr) {
		t.Error("spaces around an address were removed")
	}
	if rt.ParseText(v, "bad", "not an address", &addr) || rt.ParseText(v, "bad.n", "12x", &n) {
		t.Error("an invalid value was accepted")
	}
	want := []string{"spaces type is not a valid value", "bad type is not a valid value", "bad.n type is not a valid value"}
	if got := problems(v); !slices.Equal(got, want) {
		t.Errorf("problems = %q, want %q", got, want)
	}

	// The error of the type is not repeated: it may quote the value.
	v = new(rt.Violations)
	if rt.ParseText(v, "q", "<script>", new(quoting)) {
		t.Error("a failing UnmarshalText was accepted")
	}
	if got := problems(v); len(got) != 1 || got[0] != "q type is not a valid value" {
		t.Errorf("problems = %q", got)
	}

	// The messages follow the language of the request.
	r := httptest.NewRequest("GET", "/", nil)
	es := rt.NewViolations(r.WithContext(langContext(r)))
	rt.ParseText(es, "q", "x", new(quoting))
	if got := problems(es); len(got) != 1 || got[0] != "q type no es un valor válido" {
		t.Errorf("problems in Spanish = %q", got)
	}
}

// A value of 1024 bytes reaches the type, as a copy. A longer one is refused
// before the method runs.
func TestParseTextBound(t *testing.T) {
	v := new(rt.Violations)
	var c counted
	raw := strings.Repeat("a", 1024)
	if !rt.ParseText(v, "c", raw, &c) || c.calls != 1 || len(c.got) != 1024 {
		t.Fatalf("1024 bytes: calls %d, got %d bytes", c.calls, len(c.got))
	}
	if raw != strings.Repeat("a", 1024) || c.got[0] != '!' {
		t.Error("UnmarshalText was given the bytes of the value, not a copy")
	}
	if rt.ParseText(v, "c", raw+"a", &c) || c.calls != 1 {
		t.Errorf("1025 bytes: calls %d, want the value refused without a call", c.calls)
	}
	if got := problems(v); len(got) != 1 || got[0] != "c type is not a valid value" {
		t.Errorf("problems = %q", got)
	}
	// Even a megabyte costs nothing.
	big := strings.Repeat("9", 1<<20)
	if n := testing.AllocsPerRun(10, func() { rt.ParseText(v, "c", big, &c) }); n != 0 || c.calls != 1 {
		t.Errorf("a value over the bound: %v allocations, %d calls", n, c.calls)
	}
}

// A panic of UnmarshalText is a refused value. It is logged once for each
// type, with the type and without the value.
func TestParseTextPanic(t *testing.T) {
	// The types that have panicked are remembered for the life of the
	// process: start from none, so that the test can run again (-count).
	rt.ResetTextPanics()
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)

	const secret = "s3cret-value-from-the-client"
	v := new(rt.Violations)
	if rt.ParseText(v, "p", secret, new(panicking)) {
		t.Fatal("a panicking UnmarshalText was accepted")
	}
	if got := problems(v); len(got) != 1 || got[0] != "p type is not a valid value" {
		t.Errorf("problems = %q", got)
	}
	first := log.String()
	if strings.Count(first, "\n") != 1 || !strings.Contains(first, "level=ERROR") ||
		!strings.Contains(first, `msg="dovela: UnmarshalText panicked; the value was refused"`) || !strings.Contains(first, "type=*rt_test.panicking") {
		t.Errorf("log = %q", first)
	}
	if strings.Contains(first, secret) || strings.Contains(first, "no way to read") || strings.Contains(first, "goroutine") {
		t.Errorf("the log repeats the value, the panic or a stack: %q", first)
	}
	// The second panic of the type adds nothing.
	for i := 0; i < 3; i++ {
		if rt.ParseText(v, fmt.Sprint("again", i), secret, new(panicking)) {
			t.Fatal("a panicking UnmarshalText was accepted")
		}
	}
	if log.String() != first {
		t.Errorf("a second panic was logged: %q", log.String())
	}
	if v.Len() != 4 {
		t.Errorf("%d problems, want 4: %q", v.Len(), problems(v))
	}
	// Another type has its own line; a run-time error is a panic like any other.
	if rt.ParseText(v, "other", secret, new(alsoPanicking)) {
		t.Fatal("a panicking UnmarshalText was accepted")
	}
	if got := strings.Count(log.String(), "\n"); got != 2 || !strings.Contains(log.String(), "type=*rt_test.alsoPanicking") || strings.Contains(log.String(), "nil map") {
		t.Errorf("log = %q", log.String())
	}
	// A nil destination is refused in the same way, not a crash.
	var none *panicking
	if rt.ParseText(v, "nil", "x", none) || rt.ParseText(v, "nil2", "x", nil) {
		t.Error("a nil destination was accepted")
	}
}

func TestParseDate(t *testing.T) {
	for raw, want := range map[string]string{
		"2024-01-05":           "2024-01-05T00:00:00Z",
		" 2024-02-29\t":        "2024-02-29T00:00:00Z",
		"0001-01-01":           "0001-01-01T00:00:00Z",
		"9999-12-31":           "9999-12-31T00:00:00Z",
		"2024-1-5":             "",
		"24-01-05":             "",
		"02024-01-05":          "",
		"2024-02-30":           "",
		"2023-02-29":           "",
		"2024-13-01":           "",
		"2024-00-10":           "",
		"2024-01-00":           "",
		"2024-01-32":           "",
		"2024-01-05T00:00:00Z": "",
		"2024-01-05 10:00":     "",
		"2024/01/05":           "",
		"20240105":             "",
		"+2024-01-05":          "",
		"2024-01-05Z":          "",
		"2024-01- 5":           "",
		"":                     "",
		"today":                "",
	} {
		v := new(rt.Violations)
		at := time.Unix(1, 0)
		ok := rt.ParseDate(v, "day", raw, &at)
		switch {
		case want == "" && (ok || !at.Equal(time.Unix(1, 0))):
			t.Errorf("ParseDate(%q) accepted it, or changed the destination: %v", raw, at)
		case want == "" && !slices.Equal(problems(v), []string{"day type must be an RFC 3339 date (2006-01-02)"}):
			t.Errorf("ParseDate(%q): problems %q", raw, problems(v))
		case want != "" && (!ok || at.Format(time.RFC3339Nano) != want || at.Location() != time.UTC):
			t.Errorf("ParseDate(%q) = %v, %v; want %s in UTC", raw, at, ok, want)
		}
	}
	r := httptest.NewRequest("GET", "/", nil)
	es := rt.NewViolations(r.WithContext(langContext(r)))
	rt.ParseDate(es, "day", "x", new(time.Time))
	if got := problems(es); len(got) != 1 || got[0] != "day type debe ser una fecha RFC 3339 (2006-01-02)" {
		t.Errorf("problems in Spanish = %q", got)
	}
}

func TestSplitValues(t *testing.T) {
	for _, c := range []struct {
		values []string
		sep    string
		limit  int
		want   []string
		n      int
	}{
		{nil, ",", 10, nil, 0},
		{[]string{""}, ",", 10, nil, 0},
		{[]string{","}, ",", 10, nil, 0},
		{[]string{" , ,\t,"}, ",", 10, nil, 0},
		{[]string{"1,2,3"}, ",", 10, []string{"1", "2", "3"}, 3},
		{[]string{"1,2", "3"}, ",", 10, []string{"1", "2", "3"}, 3},
		{[]string{"1", "2", "3"}, ",", 10, []string{"1", "2", "3"}, 3},
		{[]string{"1,,2,", "", ",3"}, ",", 10, []string{"1", "2", "3"}, 3},
		{[]string{" a ,\tb\t, c d "}, ",", 10, []string{"a", "b", "c d"}, 3},
		{[]string{"a b"}, ",", 10, []string{"a b"}, 1},
		// The limit: reached, and passed by one.
		{[]string{"1,2,3"}, ",", 3, []string{"1", "2", "3"}, 3},
		{[]string{"1,2,3"}, ",", 2, nil, 3},
		{[]string{"1,2,3,4,5,6,7,8"}, ",", 2, nil, 3},
		{[]string{"1", "2", "3,4"}, ",", 2, nil, 3},
		{[]string{"1"}, ",", 0, nil, 1},
		{[]string{","}, ",", 0, nil, 0},
		{[]string{"1"}, ",", -1, nil, 1},
		{[]string{"1,2"}, ",", math.MaxInt, []string{"1", "2"}, 2},
		// Another separator, of more than one byte.
		{[]string{"a||b|c|| d"}, "||", 10, []string{"a", "b|c", "d"}, 3},
		{[]string{"a b  c"}, " ", 10, []string{"a", "b", "c"}, 3},
		// Without a separator the values are the elements, as they are.
		{[]string{"a,b", "", " c "}, "", 10, []string{"a,b", " c "}, 2},
		{[]string{"a", "b", "c"}, "", 2, nil, 3},
	} {
		q := url.Values{"x": c.values, "other": {"9,9,9,9,9,9,9,9,9,9,9,9"}}
		got, n := rt.SplitValues(q, "x", c.sep, c.limit)
		if !slices.Equal(got, c.want) || n != c.n || (got == nil) != (c.want == nil) {
			t.Errorf("SplitValues(%q, %q, %d) = %q, %d; want %q, %d", c.values, c.sep, c.limit, got, n, c.want, c.n)
		}
	}
	if got, n := rt.SplitValues(nil, "x", ",", 10); got != nil || n != 0 {
		t.Errorf("no values: %q, %d", got, n)
	}
	// Without a separator it is Values.
	q := url.Values{"x": {"a", "", "b,c", " "}}
	if got, _ := rt.SplitValues(q, "x", "", 10); !slices.Equal(got, rt.Values(q, "x")) {
		t.Errorf("SplitValues without a separator = %q, Values = %q", got, rt.Values(q, "x"))
	}
}

func TestHeaderValues(t *testing.T) {
	for _, c := range []struct {
		lines []string
		limit int
		want  []string
		n     int
	}{
		{nil, 10, nil, 0},
		{[]string{""}, 10, nil, 0},
		{[]string{" , ,"}, 10, nil, 0},
		{[]string{"a, b ,\tc"}, 10, []string{"a", "b", "c"}, 3},
		// Several lines and one joined line are the same list.
		{[]string{"a", "b, c"}, 10, []string{"a", "b", "c"}, 3},
		{[]string{"a,", ",b", "", "c"}, 10, []string{"a", "b", "c"}, 3},
		// A comma in a quoted string does not separate; the quotes stay.
		{[]string{`"a, b", c`}, 10, []string{`"a, b"`, "c"}, 2},
		{[]string{`x="a,b";q=1, y`}, 10, []string{`x="a,b";q=1`, "y"}, 2},
		// A backslash escapes the next byte inside the quotes, and only there.
		{[]string{`"a\", b", c`}, 10, []string{`"a\", b"`, "c"}, 2},
		{[]string{`"a\\", b`}, 10, []string{`"a\\"`, "b"}, 2},
		{[]string{`a\,b`}, 10, []string{`a\`, "b"}, 2},
		{[]string{`"a\`}, 10, []string{`"a\`}, 1},
		// A quote that is never closed runs to the end of its line only.
		{[]string{`"a, b`, "c, d"}, 10, []string{`"a, b`, "c", "d"}, 3},
		{[]string{`a, "`}, 10, []string{"a", `"`}, 2},
		// The limit.
		{[]string{"a, b", "c"}, 3, []string{"a", "b", "c"}, 3},
		{[]string{"a, b", "c"}, 2, nil, 3},
		{[]string{"a,b,c,d,e,f"}, 1, nil, 2},
		{[]string{"a"}, 0, nil, 1},
		{[]string{`"a,b,c"`}, 1, []string{`"a,b,c"`}, 1},
	} {
		h := http.Header{"X-Tags": c.lines, "X-Other": {"9,9,9,9,9,9,9,9,9,9,9,9,9"}}
		got, n := rt.HeaderValues(h, "X-Tags", c.limit)
		if !slices.Equal(got, c.want) || n != c.n || (got == nil) != (c.want == nil) {
			t.Errorf("HeaderValues(%q, %d) = %q, %d; want %q, %d", c.lines, c.limit, got, n, c.want, c.n)
		}
	}
	// The name is matched as net/http matches it.
	h := http.Header{}
	h.Add("x-tags", "a")
	h.Add("X-TAGS", "b")
	if got, n := rt.HeaderValues(h, "x-Tags", 10); !slices.Equal(got, []string{"a", "b"}) || n != 2 {
		t.Errorf("another case of the name: %q, %d", got, n)
	}
	if got, n := rt.HeaderValues(nil, "X-Tags", 10); got != nil || n != 0 {
		t.Errorf("no header: %q, %d", got, n)
	}
}

// Over the limit nothing is allocated, whatever the size of the value; within
// it, the result is the one allocation.
func TestListsCountBeforeTheyAllocate(t *testing.T) {
	huge := strings.Repeat("a,", 1<<19) // a megabyte, 524288 elements
	q := url.Values{"ids": {huge}}
	h := http.Header{"X-Tags": {huge}}
	small := url.Values{"ids": {"1, 2,3", "4"}}
	smallH := http.Header{"X-Tags": {`a, "b,c"`, "d"}}
	empty := url.Values{"ids": {",, ,"}}
	for name, c := range map[string]struct {
		run  func()
		want float64
	}{
		"SplitValues over the limit":                   {func() { rt.SplitValues(q, "ids", ",", 100) }, 0},
		"SplitValues without a separator, over":        {func() { rt.SplitValues(small, "ids", "", 1) }, 0},
		"HeaderValues over the limit":                  {func() { rt.HeaderValues(h, "X-Tags", 100) }, 0},
		"SplitValues within the limit":                 {func() { rt.SplitValues(small, "ids", ",", 100) }, 1},
		"HeaderValues within the limit":                {func() { rt.HeaderValues(smallH, "X-Tags", 100) }, 1},
		"SplitValues of nothing":                       {func() { rt.SplitValues(small, "none", ",", 100) }, 0},
		"SplitValues of empty elements":                {func() { rt.SplitValues(empty, "ids", ",", 100) }, 0},
		"HeaderValues of a header that was not sent":   {func() { rt.HeaderValues(smallH, "X-None", 100) }, 0},
		"SplitValues of a megabyte within a big limit": {func() { rt.SplitValues(q, "ids", ",", 1<<20) }, 1},
	} {
		if got := testing.AllocsPerRun(20, c.run); got != c.want {
			t.Errorf("%s: %v allocations, want %v", name, got, c.want)
		}
	}
	if vals, n := rt.SplitValues(q, "ids", ",", 100); vals != nil || n != 101 {
		t.Errorf("over the limit: %d elements returned, n = %d; want none and 101", len(vals), n)
	}
	if vals, n := rt.HeaderValues(h, "X-Tags", 100); vals != nil || n != 101 {
		t.Errorf("over the limit: %d elements returned, n = %d; want none and 101", len(vals), n)
	}
	// The elements are parts of the value, not copies.
	vals, _ := rt.SplitValues(small, "ids", ",", 100)
	if len(vals) != 4 || reflect.ValueOf(vals[0]).UnsafePointer() != reflect.ValueOf(small["ids"][0]).UnsafePointer() {
		t.Errorf("the elements %q are copies", vals)
	}
}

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
