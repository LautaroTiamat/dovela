package rt

import (
	"math"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/LautaroTiamat/dovela/internal/lang"
)

// The fuzz tests of the rules of v1.3.0. Each compares a rule with another
// way of saying the same thing, of the standard library where it has one, and
// checks that the message of a problem does not depend on the value.

// fuzzTexts are the texts of the messages of the rules, before their limit is
// written into them.
var fuzzTexts = map[string]string{
	"uuid": lang.Message(lang.English, lang.UUID), "date": lang.Message(lang.English, lang.Date), "ip": lang.Message(lang.English, lang.IP),
	"ipv4": lang.Message(lang.English, lang.IPv4), "ipv6": lang.Message(lang.English, lang.IPv6), "hostname": lang.Message(lang.English, lang.Hostname),
	"alpha": lang.Message(lang.English, lang.Alpha), "alnum": lang.Message(lang.English, lang.Alnum), "unique": lang.Message(lang.English, lang.Unique),
	"maxutf16": lang.Message(lang.English, lang.MaxUTF16), "gt": lang.Message(lang.English, lang.GtNumber), "lt": lang.Message(lang.English, lang.LtNumber),
}

// fuzzRefused runs check and reports whether it recorded a problem. It fails
// through fail when the problem is not the one of rule, or repeats the value:
// a value that the text of the rule does not have is not in the message.
func fuzzRefused(rule, s string, check func(v *Violations), fail func(format string, args ...any)) bool {
	v := &Violations{}
	check(v)
	if len(v.fields) == 0 {
		return false
	}
	if len(v.fields) != 1 || v.fields[0].Rule != rule || v.fields[0].Field != "f" {
		fail("%s(%q) recorded %+v", rule, s, v.fields)
	}
	if text := fuzzTexts[rule]; text == "" || len(s) > 4 && strings.Contains(v.fields[0].Message, s) && !strings.Contains(text, s) {
		fail("the message of %s repeats the value %q: %q", rule, s, v.fields[0].Message)
	}
	return true
}

var fuzzUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// FuzzRuleUUID: the rule uuid accepts the text form of RFC 9562 and nothing
// else.
func FuzzRuleUUID(f *testing.F) {
	for _, s := range []string{"123e4567-e89b-12d3-a456-426614174000", "123E4567-E89B-12D3-A456-42661417400G", "", "{123e4567-e89b-12d3-a456-426614174000}",
		"123e4567e89b12d3a456426614174000", "123e4567-e89b-12d3-a456-426614174000\n", "00000000-0000-0000-0000-000000000000"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		refused := fuzzRefused("uuid", s, func(v *Violations) { UUID(v, "f", s) }, t.Fatalf)
		if want := !fuzzUUID.MatchString(s); refused != want {
			t.Fatalf("UUID(%q): refused = %v, want %v", s, refused, want)
		}
	})
}

// FuzzRuleDate: the rule date accepts what time.Parse reads as a date alone.
func FuzzRuleDate(f *testing.F) {
	for _, s := range []string{"2024-02-29", "2023-02-29", "0000-01-01", "9999-12-31", "2024-1-05", "2024-01-05T00:00:00Z", "", "2024-13-01", "+024-01-05", "2024-01-05 ", "01-02", "(2006-01-02)"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		refused := fuzzRefused("date", s, func(v *Violations) { Date(v, "f", s) }, t.Fatalf)
		parsed, err := time.Parse(time.DateOnly, s)
		if refused != (err != nil) {
			t.Fatalf("Date(%q): refused = %v, and time.Parse says %v", s, refused, err)
		}
		if err == nil && parsed.Format(time.DateOnly) != s {
			t.Fatalf("Date(%q) accepts a date that is written %s", s, parsed.Format(time.DateOnly))
		}
	})
}

// FuzzRuleIP: the rules ip, ipv4 and ipv6 accept what net/netip reads as an
// address without a zone, which is also what net.ParseIP reads.
func FuzzRuleIP(f *testing.F) {
	for _, s := range []string{"192.0.2.1", "::1", "2001:db8::1", "::ffff:192.0.2.1", "fe80::1%eth0", "01.2.3.4", "127.1", "0x7f.0.0.1", "", "[::1]",
		"ffff:ffff:ffff:ffff:ffff:ffff:255.255.255.255", "1.2.3.4%", "%", "0000:0000:0000:0000:0000:0000:0000:00000"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		ip := !fuzzRefused("ip", s, func(v *Violations) { IP(v, "f", s) }, t.Fatalf)
		v4 := !fuzzRefused("ipv4", s, func(v *Violations) { IPv4(v, "f", s) }, t.Fatalf)
		v6 := !fuzzRefused("ipv6", s, func(v *Violations) { IPv6(v, "f", s) }, t.Fatalf)
		a, err := netip.ParseAddr(s)
		want := err == nil && a.Zone() == ""
		if ip != want || v4 != (want && a.Is4()) || v6 != (want && a.Is6()) {
			t.Fatalf("%q: ip = %v, ipv4 = %v, ipv6 = %v, and netip says %v, %v", s, ip, v4, v6, a, err)
		}
		if ip != (v4 != v6) || v4 && v6 {
			t.Fatalf("%q: ip = %v, ipv4 = %v, ipv6 = %v", s, ip, v4, v6)
		}
		if ip != (net.ParseIP(s) != nil) {
			t.Fatalf("%q: ip = %v, and net.ParseIP says %v", s, ip, net.ParseIP(s))
		}
		if ip && (len(s) > maxIPText || a.String() == "" || strings.ContainsAny(s, "%[]/ \t\r\n")) {
			t.Fatalf("%q is accepted as an address", s)
		}
		// What is accepted is the address and nothing else: it is read back
		// from its canonical text as the same address.
		if b, err := netip.ParseAddr(a.String()); ip && (err != nil || b != a) {
			t.Fatalf("%q: %v is read back as %v, %v", s, a, b, err)
		}
	})
}

var (
	fuzzLabel   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	fuzzNumeric = regexp.MustCompile(`^([0-9]+|0[xX][0-9A-Fa-f]*)$`)
)

// FuzzRuleHostname: the rule hostname accepts the names of RFC 1123 whose last
// label is not a number, and never a value that is an address.
func FuzzRuleHostname(f *testing.F) {
	for _, s := range []string{"example.com", "a", "xn--bcher-kva.example", "127.0.0.1", "2130706433", "0x7f.1", "a.0x", "a.0xg", "1.2.3.a", "example.com.", "a..b", "-a.b", "a_b",
		"", strings.Repeat("a", 63) + ".b", strings.Repeat("a", 64) + ".b", "a.b-", "EXAMPLE.COM", "a.b\n", "bücher.de", "::1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		accepted := !fuzzRefused("hostname", s, func(v *Violations) { Hostname(v, "f", s) }, t.Fatalf)
		labels := strings.Split(s, ".")
		want := len(s) <= 253
		for _, l := range labels {
			want = want && fuzzLabel.MatchString(l)
		}
		want = want && !fuzzNumeric.MatchString(labels[len(labels)-1])
		if accepted != want {
			t.Fatalf("Hostname(%q): accepted = %v, want %v", s, accepted, want)
		}
		if !accepted {
			return
		}
		if _, err := netip.ParseAddr(s); err == nil || net.ParseIP(s) != nil {
			t.Fatalf("%q passes hostname and is an address", s)
		}
		if !fuzzRefused("ip", s, func(v *Violations) { IP(v, "f", s) }, t.Fatalf) {
			t.Fatalf("%q passes hostname and ip", s)
		}
		// In a URL it is the host, whole, and nothing else of the URL.
		u, err := url.Parse("http://" + s + ":8080/path")
		if err != nil || u.Hostname() != s || u.Port() != "8080" || u.Path != "/path" || u.User != nil {
			t.Fatalf("%q in a URL: %+v, %v", s, u, err)
		}
	})
}

var (
	fuzzAlpha = regexp.MustCompile(`^[A-Za-z]+$`)
	fuzzAlnum = regexp.MustCompile(`^[A-Za-z0-9]+$`)
)

// FuzzRuleAlpha: the rules alpha and alnum accept what the patterns that the
// documents state for them accept.
func FuzzRuleAlpha(f *testing.F) {
	for _, s := range []string{"abc", "ABC", "abc1", "", "a b", "é", "a\n", "ａ", "0", "a-b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		alpha := !fuzzRefused("alpha", s, func(v *Violations) { Alpha(v, "f", s) }, t.Fatalf)
		alnum := !fuzzRefused("alnum", s, func(v *Violations) { Alnum(v, "f", s) }, t.Fatalf)
		if alpha != fuzzAlpha.MatchString(s) || alnum != fuzzAlnum.MatchString(s) {
			t.Fatalf("%q: alpha = %v, alnum = %v", s, alpha, alnum)
		}
		if alpha && !alnum {
			t.Fatalf("%q passes alpha and not alnum", s)
		}
	})
}

// FuzzRuleMaxUTF16: the rule maxutf16 counts what the encoding to UTF-16 of
// the string takes, also for a string that is not valid UTF-8.
func FuzzRuleMaxUTF16(f *testing.F) {
	for _, s := range []string{"", "abc", "ñ", "日本語", "😀", "a😀b", "\xff\xfe", "\xf0\x9f\x98", "\xed\xa0\x80", "\uffff\U00010000", strings.Repeat("😀", 40)} {
		f.Add(s, 3)
		f.Add(s, len(s))
	}
	f.Fuzz(func(t *testing.T, s string, n int) {
		units := len(utf16.Encode([]rune(s)))
		for _, limit := range []int{n, units - 1, units, units + 1, len(s), 0} {
			refused := fuzzRefused("maxutf16", s, func(v *Violations) { MaxUTF16(v, "f", s, limit) }, t.Fatalf)
			if refused != (units > limit) {
				t.Fatalf("MaxUTF16(%q, %d): refused = %v, and the string takes %d units", s, limit, refused, units)
			}
		}
		if units > len(s) {
			t.Fatalf("%q: %d units from %d bytes", s, units, len(s))
		}
	})
}

// FuzzRuleUnique: the rule unique finds a repeated element exactly when the
// list has one, below and above the length at which it changes its method.
func FuzzRuleUnique(f *testing.F) {
	f.Add([]byte{1, 2, 3}, uint8(1))
	f.Add([]byte{1, 2, 1}, uint8(2))
	f.Add([]byte("abcdefghijklmnopqrstuvwxyz0123456789"), uint8(1))
	f.Add([]byte("abcdefghijklmnopqrstuvwxyz012345a"), uint8(3))
	f.Add([]byte{}, uint8(0))
	f.Fuzz(func(t *testing.T, data []byte, width uint8) {
		// Lists of numbers and of strings from the same bytes; the strings
		// are groups of 1 to 4 bytes, so that some of them repeat.
		w := int(width%4) + 1
		var words []string
		for i := 0; i+w <= len(data); i += w {
			words = append(words, string(data[i:i+w]))
		}
		seenByte, dupByte := map[byte]bool{}, false
		for _, b := range data {
			dupByte = dupByte || seenByte[b]
			seenByte[b] = true
		}
		seenWord, dupWord := map[string]bool{}, false
		for _, s := range words {
			dupWord = dupWord || seenWord[s]
			seenWord[s] = true
		}
		if got := fuzzRefused("unique", "", func(v *Violations) { Unique(v, "f", data) }, t.Fatalf); got != dupByte {
			t.Fatalf("Unique(%v) = %v, want %v", data, got, dupByte)
		}
		if got := fuzzRefused("unique", "", func(v *Violations) { Unique(v, "f", words) }, t.Fatalf); got != dupWord {
			t.Fatalf("Unique(%q) = %v, want %v", words, got, dupWord)
		}
	})
}

// FuzzRuleGtLt: the rules gt and lt hold exactly for a number that is greater,
// or less, than the limit. A value that is not a number passes neither.
func FuzzRuleGtLt(f *testing.F) {
	f.Add(int64(1), int64(0), 1.5, 1.5)
	f.Add(int64(math.MinInt64), int64(math.MaxInt64), math.NaN(), 0.0)
	f.Add(int64(0), int64(0), math.Inf(1), math.MaxFloat64)
	f.Add(int64(-1), int64(0), math.Copysign(0, -1), 0.0)
	f.Fuzz(func(t *testing.T, x, limit int64, fx, flimit float64) {
		if got := fuzzRefused("gt", "", func(v *Violations) { Gt(v, "f", x, limit) }, t.Fatalf); got != (x <= limit) {
			t.Fatalf("Gt(%d, %d) refused = %v", x, limit, got)
		}
		if got := fuzzRefused("lt", "", func(v *Violations) { Lt(v, "f", x, limit) }, t.Fatalf); got != (x >= limit) {
			t.Fatalf("Lt(%d, %d) refused = %v", x, limit, got)
		}
		gt := fuzzRefused("gt", "", func(v *Violations) { Gt(v, "f", fx, flimit) }, t.Fatalf)
		lt := fuzzRefused("lt", "", func(v *Violations) { Lt(v, "f", fx, flimit) }, t.Fatalf)
		if math.IsNaN(fx) || math.IsNaN(flimit) {
			if !gt || !lt {
				t.Fatalf("%v against %v passes gt (%v) or lt (%v)", fx, flimit, !gt, !lt)
			}
			return
		}
		if gt != (fx <= flimit) || lt != (fx >= flimit) {
			t.Fatalf("%v against %v: gt refused = %v, lt refused = %v", fx, flimit, gt, lt)
		}
		// Narrower types compare the same way.
		x8, l8 := int8(x), int8(limit)
		if got := fuzzRefused("gt", "", func(v *Violations) { Gt(v, "f", x8, l8) }, t.Fatalf); got != (x8 <= l8) {
			t.Fatalf("Gt(int8 %d, %d) refused = %v", x8, l8, got)
		}
		u, ul := uint64(x), uint64(limit)
		if got := fuzzRefused("lt", "", func(v *Violations) { Lt(v, "f", u, ul) }, t.Fatalf); got != (u >= ul) {
			t.Fatalf("Lt(uint64 %d, %d) refused = %v", u, ul, got)
		}
	})
}
