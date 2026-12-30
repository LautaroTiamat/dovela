package rt

import (
	"net/netip"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/lang"
)

// The rules of v1.3.0 and the checks of the elements of lists and maps. Every
// check reads its value once, from left to right, and none of them repeats the
// value in its message.

// ───────────────────────────── Elements ─────────────────────────────

// Full reports whether v holds as many problems as it keeps (100), or 100
// problems of elements were not kept because their path already had one (see
// Take). Generated code stops the checks of the elements of a list or a map
// then: no later problem would be recorded, or too few of them are.
func (v *Violations) Full() bool {
	return len(v.fields) >= maxViolations || v.repeats >= maxViolations
}

// Elem returns an empty collector with the language of v. Generated code
// gives it, with the field "", to the checks of the elements of one list or
// map, so that the path of an element is built only when it has a problem.
func (v *Violations) Elem() *Violations { return &Violations{lang: v.lang} }

// Take moves the problem of e, if it has one, to v under field, and empties e.
// A collector only sees the field "", so it holds one problem at most.
//
// Elements can share a path: the key of a map is cut to 64 bytes, and a path
// is not extended from 1024 bytes on. v keeps one problem for each path, so
// such elements never fill it, and a body could make a loop check hundreds of
// thousands of them for one line of the response. Take counts the problems
// that v did not keep, and Full ends the loops after 100.
func (v *Violations) Take(e *Violations, field string) {
	if len(e.fields) == 0 {
		return
	}
	kept := len(v.fields)
	v.Add(field, e.fields[0].Rule, e.fields[0].Message)
	if len(v.fields) == kept {
		v.repeats++
	}
	e.fields = e.fields[:0]
}

// ───────────────────────────── Numbers ─────────────────────────────

// Gt records a violation if x is not greater than limit.
func Gt[T Number](v *Violations, field string, x, limit T) {
	if !(x > limit) {
		v.Add(field, "gt", v.msg(lang.GtNumber, limit))
	}
}

// Lt records a violation if x is not less than limit.
func Lt[T Number](v *Violations, field string, x, limit T) {
	if !(x < limit) {
		v.Add(field, "lt", v.msg(lang.LtNumber, limit))
	}
}

// ───────────────────────────── Strings ─────────────────────────────

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isHex(c byte) bool { return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// UUID records a violation if s is not a UUID in its text form of RFC 9562:
// 36 characters, hexadecimal digits in groups of 8, 4, 4, 4 and 12 with a
// hyphen between them. Upper and lower case are accepted, and so are every
// version and variant, the nil UUID and the max UUID. Braces, a urn:uuid:
// prefix and the form without hyphens are not.
func UUID(v *Violations, field, s string) {
	if !isUUID(s) {
		v.Add(field, "uuid", v.msg(lang.UUID))
	}
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch i {
		case 8, 13, 18, 23:
			if s[i] != '-' {
				return false
			}
		default:
			if !isHex(s[i]) {
				return false
			}
		}
	}
	return true
}

// Date records a violation if s is not a full-date of RFC 3339: four digits
// of year, two of month and two of day with a hyphen between them
// (2006-01-02), naming a day that exists in the Gregorian calendar. The years
// 0000 to 9999 are accepted. Nothing may come before or after the date: no
// space, no time and no zone.
func Date(v *Violations, field, s string) {
	if !isDate(s) {
		v.Add(field, "date", v.msg(lang.Date))
	}
}

func isDate(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	for _, i := range [...]int{0, 1, 2, 3, 5, 6, 8, 9} {
		if !isDigit(s[i]) {
			return false
		}
	}
	year := int(s[0]-'0')*1000 + int(s[1]-'0')*100 + int(s[2]-'0')*10 + int(s[3]-'0')
	month := int(s[5]-'0')*10 + int(s[6]-'0')
	day := int(s[8]-'0')*10 + int(s[9]-'0')
	if month < 1 || month > 12 || day < 1 {
		return false
	}
	days := [...]int{31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}[month-1]
	if month == 2 && year%4 == 0 && (year%100 != 0 || year%400 == 0) {
		days = 29
	}
	return day <= days
}

// maxIPText is the length of the longest text of an address: an IPv6 address
// whose last 32 bits are written as an IPv4 address.
const maxIPText = 45

// parseIP reads s as an IPv4 or an IPv6 address without a zone.
func parseIP(s string) (netip.Addr, bool) {
	// A zone is refused before it is read: nothing of it is kept.
	if len(s) > maxIPText || strings.IndexByte(s, '%') >= 0 {
		return netip.Addr{}, false
	}
	a, err := netip.ParseAddr(s)
	return a, err == nil
}

// IP records a violation if s is neither an IPv4 nor an IPv6 address, as IPv4
// and IPv6 read them. The rule checks the form only: a loopback, private or
// link-local address passes.
func IP(v *Violations, field, s string) {
	if _, ok := parseIP(s); !ok {
		v.Add(field, "ip", v.msg(lang.IP))
	}
}

// IPv4 records a violation if s is not an IPv4 address in dotted decimal:
// four numbers from 0 to 255 without leading zeros (192.0.2.1). Shorter
// forms, octal and hexadecimal numbers are not accepted.
func IPv4(v *Violations, field, s string) {
	if a, ok := parseIP(s); !ok || !a.Is4() {
		v.Add(field, "ipv4", v.msg(lang.IPv4))
	}
}

// IPv6 records a violation if s is not an IPv6 address in a text form of
// RFC 4291: groups of hexadecimal digits in either case, with or without
// "::", and optionally the last 32 bits as an IPv4 address, which includes
// the IPv4-mapped addresses (::ffff:192.0.2.1). A zone (fe80::1%eth0) and
// square brackets are not accepted.
func IPv6(v *Violations, field, s string) {
	if a, ok := parseIP(s); !ok || !a.Is6() {
		v.Add(field, "ipv6", v.msg(lang.IPv6))
	}
}

// Hostname records a violation if s is not a host name of RFC 1123: at most
// 253 characters, in labels of 1 to 63 ASCII letters, digits and hyphens that
// are separated by dots and neither start nor end with a hyphen. Upper and
// lower case are accepted. A trailing dot, an underscore and characters
// outside ASCII are not: an internationalized name is written in its ASCII
// form (xn--…). A name whose last label is a number, in decimal or as 0x
// with hexadecimal digits, is refused too, since HTTP clients and resolvers
// read such a name as an IPv4 address (127.0.0.1, 2130706433, 0x7f.1). So no
// value passes both this rule and IP.
func Hostname(v *Violations, field, s string) {
	if !isHostname(s) {
		v.Add(field, "hostname", v.msg(lang.Hostname))
	}
}

func isHostname(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	start := 0 // of the label being read
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i] != '.' {
			if c := s[i]; !isLetter(c) && !isDigit(c) && c != '-' {
				return false
			}
			continue
		}
		label := s[start:i]
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		if i == len(s) && numericLabel(label) {
			return false
		}
		start = i + 1
	}
	return true
}

// numericLabel reports whether a label of a host name is a number as the URL
// standard reads the last label of a host: digits only, or 0x followed by
// hexadecimal digits or by nothing.
func numericLabel(label string) bool {
	if len(label) >= 2 && label[0] == '0' && (label[1] == 'x' || label[1] == 'X') {
		for i := 2; i < len(label); i++ {
			if !isHex(label[i]) {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(label); i++ {
		if !isDigit(label[i]) {
			return false
		}
	}
	return true
}

// Alpha records a violation if s is empty or has a character that is not an
// ASCII letter.
func Alpha(v *Violations, field, s string) {
	for i := 0; i < len(s); i++ {
		if !isLetter(s[i]) {
			v.Add(field, "alpha", v.msg(lang.Alpha))
			return
		}
	}
	if s == "" {
		v.Add(field, "alpha", v.msg(lang.Alpha))
	}
}

// Alnum records a violation if s is empty or has a character that is neither
// an ASCII letter nor an ASCII digit.
func Alnum(v *Violations, field, s string) {
	for i := 0; i < len(s); i++ {
		if !isLetter(s[i]) && !isDigit(s[i]) {
			v.Add(field, "alnum", v.msg(lang.Alnum))
			return
		}
	}
	if s == "" {
		v.Add(field, "alnum", v.msg(lang.Alnum))
	}
}

// MaxUTF16 records a violation if s takes more than n UTF-16 code units,
// which is what an NVARCHAR(n) column of SQL Server counts. A character
// outside the Basic Multilingual Plane (U+10000 and above, such as an emoji)
// takes two units, and any other takes one. A byte that is not valid UTF-8
// counts as one unit, the replacement character it becomes.
func MaxUTF16(v *Violations, field, s string, n int) {
	if len(s) <= n {
		return // a code unit takes one byte at least
	}
	units := 0
	for _, r := range s {
		units++
		if r >= 0x10000 {
			units++
		}
		if units > n {
			break // the rest is not read
		}
	}
	if units > n {
		v.Add(field, "maxutf16", v.msg(lang.MaxUTF16, n))
	}
}

// ───────────────────────────── Lists ─────────────────────────────

// uniqueScan is the longest list that Unique compares element by element.
const uniqueScan = 32

// Unique records a violation if two elements of xs are equal. Up to 32
// elements are compared with each other, without allocating; a longer list is
// checked with a set of its size. Generated code calls it only for a list
// that is within the max or len that the rule requires next to it, so the set
// is never larger than the application declared.
func Unique[T comparable](v *Violations, field string, xs []T) {
	if len(xs) <= uniqueScan {
		for i := 1; i < len(xs); i++ {
			for j := 0; j < i; j++ {
				if xs[i] == xs[j] {
					v.Add(field, "unique", v.msg(lang.Unique))
					return
				}
			}
		}
		return
	}
	seen := make(map[T]struct{}, len(xs))
	for _, x := range xs {
		if _, dup := seen[x]; dup {
			v.Add(field, "unique", v.msg(lang.Unique))
			return
		}
		seen[x] = struct{}{}
	}
}
