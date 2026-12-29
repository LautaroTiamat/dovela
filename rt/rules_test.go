package rt

import (
	"regexp"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/lang"
)

// ruleOf runs check on a new Violations and returns the rule of the problem
// that it recorded for the field "f", or "".
func ruleOf(check func(v *Violations)) string {
	v := &Violations{}
	check(v)
	if len(v.fields) == 0 {
		return ""
	}
	return v.fields[0].Rule
}

// stringRulesTested are the rules of v1.3.0 that read one string.
var stringRulesTested = map[string]func(v *Violations, field, s string){
	"uuid": UUID, "date": Date, "ip": IP, "ipv4": IPv4, "ipv6": IPv6, "hostname": Hostname, "alpha": Alpha, "alnum": Alnum,
}

func TestStringRules(t *testing.T) {
	label63 := strings.Repeat("a", 63)
	name253 := label63 + "." + label63 + "." + label63 + "." + strings.Repeat("b", 61)
	for _, c := range []struct {
		rule   string
		accept []string
		refuse []string
	}{
		{"uuid",
			[]string{"123e4567-e89b-12d3-a456-426614174000", "123E4567-E89B-12D3-A456-426614174000", "00000000-0000-0000-0000-000000000000",
				"ffffffff-ffff-ffff-ffff-ffffffffffff", "FFFFFFFF-ffff-FFFF-ffff-FFFFFFFFFFFF", "01890a5d-ac96-774b-bcce-b302099a8057", "abcdefab-cdef-abcd-efab-cdefabcdefab"},
			[]string{"", "123e4567-e89b-12d3-a456-42661417400", "123e4567-e89b-12d3-a456-4266141740000", "123e4567e89b12d3a456426614174000",
				"{123e4567-e89b-12d3-a456-426614174000}", "urn:uuid:123e4567-e89b-12d3-a456-426614174000", "123e4567-e89b-12d3-a456-42661417400g",
				"123e4567_e89b-12d3-a456-426614174000", "123e4567-e89b12d3--a456-426614174000", "123e456-7e89b-12d3-a456-426614174000",
				" 123e4567-e89b-12d3-a456-42661417400", "123e4567-e89b-12d3-a456-42661417400\n", "123e4567-e89b-12d3-a456-42661417400é",
				"１23e4567-e89b-12d3-a456-4266141740", "------------------------------------"}},
		{"date",
			[]string{"2024-02-29", "2000-02-29", "2023-12-31", "0000-01-01", "9999-12-31", "2024-01-01", "2024-04-30", "0004-02-29", "2400-02-29"},
			[]string{"", "2023-02-29", "1900-02-29", "2100-02-29", "2024-02-30", "2024-04-31", "2024-00-10", "2024-13-01", "2024-01-00", "2024-01-32",
				"2024-1-05", "24-01-05", "2024/01/05", "20240105", "2024-01-05T00:00:00Z", "2024-01-05 ", " 2024-01-05", "2024-01-05Z", "+024-01-05",
				"-2024-01-5", "2024-01-0５", "２024-01-05", "2024-W01-1", "2024-001", "10000-01-01", "2024-01-05\n", "2024-01-5\x00", "2024-0a-05"}},
		{"ip",
			[]string{"192.0.2.1", "0.0.0.0", "255.255.255.255", "127.0.0.1", "::", "::1", "2001:db8::1", "2001:DB8::A", "::ffff:192.0.2.1",
				"2001:db8:0:0:0:0:0:1", "ffff:ffff:ffff:ffff:ffff:ffff:255.255.255.255", "fe80::1"},
			[]string{"", "256.0.0.1", "1.2.3", "1.2.3.4.5", "01.2.3.4", "1.2.3.04", "0x7f.0.0.1", "2130706433", "127.1", "1.2.3.4 ", " 1.2.3.4", "1.2.3.4\n",
				"fe80::1%eth0", "fe80::1%", "%", "1.2.3.4%x", "[::1]", "::1/128", "192.0.2.1/24", "192.0.2.1:80", "2001:db8::1::2", "12345::1", "g::1",
				"1.2.3.-4", "١.٢.٣.٤", "1。2。3。4", "0:0:0:0:0:0:0:0:0", strings.Repeat("0", 46), "ffff:ffff:ffff:ffff:ffff:ffff:255.255.255.2550"}},
		{"ipv4",
			[]string{"192.0.2.1", "0.0.0.0", "255.255.255.255", "127.0.0.1", "10.0.0.1"},
			[]string{"", "::1", "::ffff:192.0.2.1", "01.2.3.4", "1.2.3", "127.1", "2130706433", "0x7f.0.0.1", "0177.0.0.1", "1.2.3.4.", "1.2.3.4%eth0", "256.1.1.1", "1.2.3.4 "}},
		{"ipv6",
			[]string{"::", "::1", "2001:db8::1", "2001:DB8::a", "::ffff:192.0.2.1", "::ffff:c000:201", "64:ff9b::192.0.2.33", "fe80::1", "1:2:3:4:5:6:7:8"},
			[]string{"", "192.0.2.1", "fe80::1%eth0", "fe80::1%1", "[::1]", "::1 ", "1:2:3:4:5:6:7", "1:2:3:4:5:6:7:8:9", "::ffff:192.0.2.01", "::g", ":::1", "1::2::3"}},
		{"hostname",
			[]string{"example.com", "EXAMPLE.Com", "a", "a.b", "a-b.c-d", "xn--bcher-kva.example", "1.2.3.a", "a.0xg", "a.b1", "1a", "0x.a", "3com.example", "a.1b",
				"localhost", label63, label63 + ".example", name253, "a--b.example", "123.example", "0xz"},
			[]string{"", ".", "a.", ".a", "a..b", "-a", "a-", "a.-b", "a.b-", "a_b", "a b", "a.b ", " a", "a\n", "bücher.example", "exa\x00mple", "a/b", "a:80", "[::1]",
				"127.0.0.1", "2130706433", "127.1", "0x7f.0.0.1", "0X7F.1", "017700000001", "a.0x", "a.0X", "a.123", "a.0xff", "1.2.3.4", "999.999.999.999", "0x", "0",
				"example.com.", label63 + "a", label63 + "a.example", name253 + "b", "a@b", "a%b", "*.example.com", "exämple", "a.b,c"}},
		{"alpha",
			[]string{"a", "Z", "abcXYZ"},
			[]string{"", "a1", "a b", "a-b", "é", "a\n", "ａ", "a_", "1"}},
		{"alnum",
			[]string{"a", "0", "abcXYZ019"},
			[]string{"", "a b", "a-b", "é", "a\n", "１", "a_", "a.b"}},
	} {
		check := stringRulesTested[c.rule]
		for _, s := range c.accept {
			if got := ruleOf(func(v *Violations) { check(v, "f", s) }); got != "" {
				t.Errorf("%s refuses %q", c.rule, s)
			}
		}
		for _, s := range c.refuse {
			if got := ruleOf(func(v *Violations) { check(v, "f", s) }); got != c.rule {
				t.Errorf("%s(%q) recorded the rule %q, want %q", c.rule, s, got, c.rule)
			}
		}
	}
	if len(name253) != 253 {
		t.Fatalf("the long name has %d characters", len(name253))
	}
}

// No value passes both hostname and ip: a field with hostname never holds
// what an HTTP client would take for an address.
func TestHostnameIsNeverAnAddress(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "1.2.3.4", "2130706433", "0x7f000001", "0", "1", "a.1", "1.1", "0x1.0x2", "::ffff:1.2.3.4", "fe80::1", "0xA", "00", "1e3", "a.b"} {
		host := ruleOf(func(v *Violations) { Hostname(v, "f", s) }) == ""
		ip := ruleOf(func(v *Violations) { IP(v, "f", s) }) == ""
		if host && ip {
			t.Errorf("%q passes hostname and ip", s)
		}
		if n := strings.LastIndexByte(s, '.'); host && numericLabel(s[n+1:]) {
			t.Errorf("%q passes hostname with a number as its last label", s)
		}
	}
}

func TestGtLt(t *testing.T) {
	nan := func() float64 { var z float64; return z / z }()
	for _, c := range []struct {
		name string
		run  func(v *Violations)
		rule string
	}{
		{"gt int over", func(v *Violations) { Gt(v, "f", 1, 0) }, ""},
		{"gt int equal", func(v *Violations) { Gt(v, "f", 0, 0) }, "gt"},
		{"gt int under", func(v *Violations) { Gt(v, "f", -1, 0) }, "gt"},
		{"lt int under", func(v *Violations) { Lt(v, "f", 9, 10) }, ""},
		{"lt int equal", func(v *Violations) { Lt(v, "f", 10, 10) }, "lt"},
		{"lt int over", func(v *Violations) { Lt(v, "f", 11, 10) }, "lt"},
		{"gt uint8", func(v *Violations) { Gt(v, "f", uint8(255), uint8(254)) }, ""},
		{"gt float just over", func(v *Violations) { Gt(v, "f", 0.0000001, 0.0) }, ""},
		{"gt float equal", func(v *Violations) { Gt(v, "f", 1.5, 1.5) }, "gt"},
		{"lt float32", func(v *Violations) { Lt(v, "f", float32(0.5), float32(1)) }, ""},
		// A number that is not one is neither greater nor less than a limit.
		{"gt NaN", func(v *Violations) { Gt(v, "f", nan, 0) }, "gt"},
		{"lt NaN", func(v *Violations) { Lt(v, "f", nan, 0) }, "lt"},
	} {
		if got := ruleOf(c.run); got != c.rule {
			t.Errorf("%s: rule %q, want %q", c.name, got, c.rule)
		}
	}
	v := &Violations{}
	Gt(v, "a", 0, 5)
	Lt(v, "b", 7.5, 2.5)
	if v.fields[0].Message != "must be greater than 5" || v.fields[1].Message != "must be less than 2.5" {
		t.Errorf("%+v", v.fields)
	}
}

func TestMaxUTF16(t *testing.T) {
	const emoji = "😀" // U+1F600: four bytes, two UTF-16 code units
	for _, c := range []struct {
		s    string
		n    int
		over bool
	}{
		{"", 0, false}, {"a", 0, true}, {"abc", 3, false}, {"abcd", 3, true},
		{"ñañ", 3, false}, {"ñañ", 2, true}, // two bytes, one unit each
		{"日本語", 3, false}, {"日本語", 2, true}, // three bytes, one unit each
		{emoji, 2, false}, {emoji, 1, true}, {emoji, 0, true},
		{strings.Repeat(emoji, 100), 200, false}, {strings.Repeat(emoji, 100), 199, true}, {strings.Repeat(emoji, 101), 200, true},
		{"a" + emoji, 3, false}, {"a" + emoji, 2, true},
		// U+FFFF is the last character of one unit, U+10000 the first of two.
		{"\uffff", 1, false}, {"\U00010000", 1, true}, {"\U00010000", 2, false},
		// Each byte that is not valid UTF-8 is one replacement character.
		{"\xff\xfe\xfd", 3, false}, {"\xff\xfe\xfd", 2, true},
		{"\xf0\x9f\x98", 3, false}, {"\xf0\x9f\x98", 2, true}, // an emoji cut short: three bytes, three units
		{"\xed\xa0\x80", 3, false}, {"\xed\xa0\x80", 2, true}, // a surrogate in UTF-8: three invalid bytes
		{"a\x00b", 3, false}, {"a\x00b", 2, true},
		{"abc", -1, true}, {"", -1, true},
	} {
		got := ruleOf(func(v *Violations) { MaxUTF16(v, "f", c.s, c.n) })
		if (got == "maxutf16") != c.over || got != "" && got != "maxutf16" {
			t.Errorf("MaxUTF16(%q, %d): rule %q, want over = %v", c.s, c.n, got, c.over)
		}
	}
	v := &Violations{}
	MaxUTF16(v, "f", "abcd", 3)
	if v.fields[0].Message != "must be at most 3 characters long, counting each character outside the Basic Multilingual Plane (such as an emoji) as two" {
		t.Error(v.fields[0].Message)
	}
}

func TestUnique(t *testing.T) {
	seq := func(n int) []int {
		xs := make([]int, n)
		for i := range xs {
			xs[i] = i
		}
		return xs
	}
	type word string
	for _, n := range []int{0, 1, 2, 31, 32, 33, 34, 1000} {
		xs := seq(n)
		if got := ruleOf(func(v *Violations) { Unique(v, "f", xs) }); got != "" {
			t.Errorf("%d different elements: rule %q", n, got)
		}
		if n < 2 {
			continue
		}
		// A repeated element at every pair of ends.
		for _, at := range [][2]int{{0, n - 1}, {n - 2, n - 1}, {0, 1}, {n / 2, n - 1}} {
			if at[0] == at[1] {
				continue
			}
			ys := seq(n)
			ys[at[1]] = ys[at[0]]
			if got := ruleOf(func(v *Violations) { Unique(v, "f", ys) }); got != "unique" {
				t.Errorf("%d elements with %d equal to %d: rule %q", n, at[1], at[0], got)
			}
		}
	}
	if got := ruleOf(func(v *Violations) { Unique(v, "f", []word{"a", "b", "a"}) }); got != "unique" {
		t.Errorf("named strings: %q", got)
	}
	if got := ruleOf(func(v *Violations) { Unique(v, "f", []string{"a", "A", ""}) }); got != "" {
		t.Errorf("strings that differ in case: %q", got)
	}
	if got := ruleOf(func(v *Violations) { Unique(v, "f", []bool{true, false, true}) }); got != "unique" {
		t.Errorf("booleans: %q", got)
	}
	if got := ruleOf(func(v *Violations) { Unique(v, "f", []float64{0, 1.5, 1.5}) }); got != "unique" {
		t.Errorf("floats: %q", got)
	}
	if got := ruleOf(func(v *Violations) { Unique[string](v, "f", nil) }); got != "" {
		t.Errorf("nil: %q", got)
	}
	var array [3]int
	if got := ruleOf(func(v *Violations) { Unique(v, "f", array[:]) }); got != "unique" {
		t.Errorf("an array of zeros: %q", got)
	}
}

// The messages of the rules say what is expected and never what was sent:
// the message of a rule is the same for every value that fails it.
func TestRuleMessagesDoNotRepeatTheValue(t *testing.T) {
	const marker = "<script>zq9</script>"
	for _, tag := range []string{lang.English, lang.Spanish} {
		for rule, check := range stringRulesTested {
			a, b := &Violations{lang: tag}, &Violations{lang: tag}
			check(a, "f", marker)
			check(b, "f", "")
			if len(a.fields) != 1 || len(b.fields) != 1 || a.fields[0].Message != b.fields[0].Message || a.fields[0].Message == "" {
				t.Errorf("%s %s: %+v, %+v", tag, rule, a.fields, b.fields)
			}
			if strings.Contains(a.fields[0].Message, "zq9") || strings.Contains(a.fields[0].Message, "%!") {
				t.Errorf("%s %s: %q", tag, rule, a.fields[0].Message)
			}
		}
		v := &Violations{lang: tag}
		MaxUTF16(v, "a", marker, 3)
		Unique(v, "b", []string{marker, marker})
		Gt(v, "c", 1, 2)
		Lt(v, "d", 2, 1)
		if len(v.fields) != 4 {
			t.Fatalf("%s: %+v", tag, v.fields)
		}
		for _, f := range v.fields {
			if strings.Contains(f.Message, "zq9") || strings.Contains(f.Message, "%!") || f.Message == "" {
				t.Errorf("%s %s: %q", tag, f.Rule, f.Message)
			}
		}
	}
	// English and Spanish differ, so each has its text.
	en, es := &Violations{lang: lang.English}, &Violations{lang: lang.Spanish}
	for _, v := range []*Violations{en, es} {
		UUID(v, "a", "")
		Date(v, "b", "")
		IP(v, "c", "")
		IPv4(v, "d", "")
		IPv6(v, "e", "")
		Hostname(v, "f", "")
		Alpha(v, "g", "")
		Alnum(v, "h", "")
		MaxUTF16(v, "i", "ab", 1)
		Unique(v, "j", []int{1, 1})
		Gt(v, "k", 0, 0)
		Lt(v, "l", 0, 0)
	}
	if len(en.fields) != 12 || len(es.fields) != 12 {
		t.Fatalf("%d and %d problems", len(en.fields), len(es.fields))
	}
	for i := range en.fields {
		if en.fields[i].Message == es.fields[i].Message || en.fields[i].Rule != es.fields[i].Rule {
			t.Errorf("%s: %q and %q", en.fields[i].Rule, en.fields[i].Message, es.fields[i].Message)
		}
	}
}

func TestElementCollector(t *testing.T) {
	v := &Violations{lang: lang.Spanish}
	c := v.Elem()
	if c.lang != lang.Spanish || c.Len() != 0 {
		t.Fatalf("%+v", c)
	}
	v.Take(c, "a[0]") // nothing to take
	if v.Len() != 0 {
		t.Fatalf("%+v", v.fields)
	}
	UUID(c, "", "x")
	Alpha(c, "", "1") // the second problem of the same element is dropped
	if c.Len() != 1 {
		t.Fatalf("%+v", c.fields)
	}
	v.Take(c, "a[0]")
	if c.Len() != 0 || v.Len() != 1 || v.fields[0].Field != "a[0]" || v.fields[0].Rule != "uuid" || v.fields[0].Message != lang.Message(lang.Spanish, lang.UUID) {
		t.Fatalf("%+v, %+v", v.fields, c.fields)
	}
	// The collector is used again for the next element.
	Alpha(c, "", "1")
	v.Take(c, "a[1]")
	if v.Len() != 2 || v.fields[1].Field != "a[1]" || v.fields[1].Rule != "alpha" {
		t.Fatalf("%+v", v.fields)
	}
	// A field that already has a problem keeps the first one.
	Alpha(c, "", "1")
	v.Take(c, "a[1]")
	if v.Len() != 2 || c.Len() != 0 {
		t.Fatalf("%+v, %+v", v.fields, c.fields)
	}
	if v.Full() {
		t.Fatal("full with two problems")
	}
	for i := 0; !v.Full(); i++ {
		if i > maxViolations {
			t.Fatal("never full")
		}
		v.Add(Index("b", i), "x", "y")
	}
	if v.Len() != maxViolations {
		t.Fatalf("full with %d problems", v.Len())
	}
	Alpha(c, "", "1")
	v.Take(c, "z")
	if v.Len() != maxViolations || c.Len() != 0 {
		t.Fatalf("%d problems, %d in the collector", v.Len(), c.Len())
	}
}

// The rules allocate nothing for a value that passes, whatever its length, and
// nothing that grows with a value that fails.
func TestRulesDoNotAllocate(t *testing.T) {
	long := strings.Repeat("a", 1<<20)
	label := strings.Repeat("a", 63)
	host := label + "." + label + "." + label + ".example"
	ids := make([]string, 32)
	for i := range ids {
		ids[i] = strings.Repeat("x", i+1)
	}
	v := &Violations{}
	for name, run := range map[string]func(){
		"uuid":     func() { UUID(v, "f", "123e4567-e89b-12d3-a456-426614174000") },
		"date":     func() { Date(v, "f", "2024-02-29") },
		"ip":       func() { IP(v, "f", "2001:db8::1") },
		"ipv4":     func() { IPv4(v, "f", "192.0.2.1") },
		"ipv6":     func() { IPv6(v, "f", "::ffff:192.0.2.1") },
		"hostname": func() { Hostname(v, "f", host) },
		"alpha":    func() { Alpha(v, "f", long) },
		"alnum":    func() { Alnum(v, "f", long) },
		"maxutf16": func() { MaxUTF16(v, "f", long, 1<<20) },
		"unique":   func() { Unique(v, "f", ids) },
		"gt":       func() { Gt(v, "f", 2, 1) },
		"lt":       func() { Lt(v, "f", 1.5, 2.5) },
		"take":     func() { v.Take(v, "f") },
		"full":     func() { _ = v.Full() },
	} {
		if n := testing.AllocsPerRun(20, run); n != 0 {
			t.Errorf("%s allocates %v times for a value that passes", name, n)
		}
	}
	if v.Len() != 0 {
		t.Fatalf("%+v", v.fields)
	}
	// A megabyte that fails: the problem is recorded, and nothing of the
	// megabyte is copied: a few allocations at most, for a message. The address rules do not read past 45 bytes.
	bad := strings.Repeat("9", 1<<20)
	zone := "fe80::1%" + long
	for name, run := range map[string]func(w *Violations){
		"uuid": func(w *Violations) { UUID(w, "f", bad) }, "date": func(w *Violations) { Date(w, "f", bad) },
		"ip": func(w *Violations) { IP(w, "f", bad) }, "ipv4": func(w *Violations) { IPv4(w, "f", bad) }, "ipv6": func(w *Violations) { IPv6(w, "f", zone) },
		"ip zone": func(w *Violations) { IP(w, "f", zone) }, "hostname": func(w *Violations) { Hostname(w, "f", bad) },
		"alpha": func(w *Violations) { Alpha(w, "f", bad) }, "alnum": func(w *Violations) { Alnum(w, "f", long+"-") },
		"maxutf16": func(w *Violations) { MaxUTF16(w, "f", bad, 10) },
	} {
		w := &Violations{fields: make([]fault.FieldError, 0, 1)}
		n := testing.AllocsPerRun(20, func() {
			w.fields = w.fields[:0]
			run(w)
		})
		if n > 3 || len(w.fields) != 1 { // the text of a message with a number is built
			t.Errorf("%s allocates %v times for a megabyte that fails (%d problems)", name, n, len(w.fields))
		}
	}
}

// TestElementLoopCost runs the loop that generated code has for the elements
// of a list (TestElementRules in internal/codegen pins its text). An element
// that passes builds no path and allocates nothing, so a long list of valid
// elements costs its rules and no more. Once 100 problems are recorded the
// loop stops: a list of 200 000 invalid elements runs its rules 100 times.
func TestElementLoopCost(t *testing.T) {
	re := regexp.MustCompile(`^[a-z-]+$`)
	loop := func(v *Violations, p string, tags []string) (ran int) {
		c1 := v.Elem()
		for i1 := range tags {
			if v.Full() {
				break
			}
			ran++
			MinLen(c1, "", tags[i1], 2)
			MaxLen(c1, "", tags[i1], 5)
			Pattern(c1, "", tags[i1], re)
			if c1.Len() > 0 {
				v.Take(c1, Index(Field(p, "tags"), i1))
			}
		}
		return ran
	}
	valid := make([]string, 100_000)
	for i := range valid {
		valid[i] = "ab-c"
	}
	v := &Violations{}
	ran := 0
	few := testing.AllocsPerRun(5, func() { ran = loop(v, "", valid[:100]) })
	many := testing.AllocsPerRun(5, func() { ran = loop(v, "", valid) })
	if ran != len(valid) || v.Len() != 0 {
		t.Fatalf("%d elements checked, %d problems", ran, v.Len())
	}
	// With -race, sync.Pool drops items on purpose, and the pattern takes its
	// matcher from one: the count says nothing there.
	if !raceEnabled && (many > few || many > 2) {
		t.Errorf("%v allocations for 100 000 valid elements, %v for 100", many, few)
	}
	invalid := make([]string, 200_000)
	for i := range invalid {
		invalid[i] = "AB"
	}
	if ran := loop(v, "body", invalid); ran != maxViolations || v.Len() != maxViolations {
		t.Fatalf("%d elements checked, %d problems", ran, v.Len())
	}
	if last := v.fields[maxViolations-1]; last.Field != "body.tags[99]" || last.Rule != "pattern" {
		t.Errorf("the last problem: %+v", last)
	}
	// And nothing more is checked with the same collector of problems.
	if ran := loop(v, "body", invalid); ran != 0 {
		t.Errorf("%d elements checked after the limit", ran)
	}

	// Elements that share a path: the first problem is kept, and the loop
	// ends after 100 more, not after the 200 000 elements.
	deep := strings.Repeat("k", maxPath)
	v = &Violations{}
	if ran := loop(v, deep, invalid); ran != 1+maxViolations || v.Len() != 1 || v.fields[0].Field != deep+"…" {
		t.Errorf("%d elements checked under one path, %d problems", ran, v.Len())
	}
	if ran := loop(v, "body", invalid); ran != 0 {
		t.Errorf("%d elements checked after the limit of repeated paths", ran)
	}
	// The problems of other fields are still recorded.
	if v.Add("other", "min", "m"); v.Len() != 2 {
		t.Errorf("%d problems", v.Len())
	}
	// The values of a map whose keys start with the same 64 bytes.
	v = &Violations{}
	c1, ran := v.Elem(), 0
	for i := range 1000 {
		if v.Full() {
			break
		}
		ran++
		Gt(c1, "", 0, 0)
		v.Take(c1, Key("prices", strings.Repeat("p", 65+i%7)))
	}
	if ran != 1+maxViolations || v.Len() != 1 {
		t.Errorf("%d values checked under keys with one prefix, %d problems", ran, v.Len())
	}
	// Problems that are kept do not count: 99 elements with a problem each,
	// and the loop goes on.
	v = &Violations{}
	if ran := loop(v, "body", invalid[:maxViolations-1]); ran != maxViolations-1 || v.Full() {
		t.Errorf("%d elements checked, full %v", ran, v.Full())
	}
}
