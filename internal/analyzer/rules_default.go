package analyzer

import (
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/rt"
)

// defaultBreaks returns the first rule of the parameter f that its default s
// does not pass, as it is written in the tag, or "". A request without the
// parameter gets the default, and the rules are then checked on it: a default
// that breaks one makes every such request a 400. s has passed checkTagValue,
// so each of its elements parses as the type of f.
func (f *InputField) defaultBreaks(s string) string {
	scalar := scalarOf(f.Type)
	kind := RuleKind(scalar)
	if f.Date || f.Text || kind == "time" {
		return "" // only required applies, and a default is a value
	}
	elems := f.Elems(s)
	if !f.isList() {
		return valueBreaks(kind, s, f.Rules)
	}
	for _, r := range f.Rules {
		n, _ := strconv.Atoi(r.Arg)
		broken := false
		switch r.Name {
		case "min":
			broken = len(elems) < n
		case "max":
			broken = len(elems) > n
		case "len":
			broken = len(elems) != n
		case "unique":
			for i, e := range elems {
				broken = broken || slices.ContainsFunc(elems[:i], func(other string) bool { return sameValue(kind, e, other) })
			}
		}
		if broken {
			return ruleText(r)
		}
	}
	for _, rules := range f.ElemRules {
		for _, e := range elems {
			if rule := valueBreaks(kind, e, rules); rule != "" {
				return "each," + rule
			}
		}
	}
	return ""
}

// ruleText writes a rule as a tag has it.
func ruleText(r ValidationRule) string {
	if r.Arg == "" {
		return r.Name
	}
	return r.Name + "=" + r.Arg
}

// exact reads a literal of a number exactly. It returns nil for one that is
// not a finite number (NaN, Inf), which no rule is checked on here.
func exact(s string) *big.Rat {
	x, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil
	}
	return x
}

// sameValue reports whether two literals of a value of the rule kind kind are
// the same value.
func sameValue(kind, a, b string) bool {
	switch kind {
	case "number":
		x, y := exact(a), exact(b)
		return x != nil && y != nil && x.Cmp(y) == 0
	case "bool":
		x, _ := strconv.ParseBool(a)
		y, _ := strconv.ParseBool(b)
		return x == y
	}
	return a == b
}

// valueBreaks returns the first of rules that the literal s of a value of the
// rule kind kind does not pass, or "".
func valueBreaks(kind, s string, rules []ValidationRule) string {
	for _, r := range rules {
		v := new(rt.Violations)
		n, _ := strconv.Atoi(r.Arg)
		switch kind {
		case "string":
			switch r.Name {
			case "required":
				rt.Required(v, "", s)
			case "min":
				rt.MinLen(v, "", s, n)
			case "max":
				rt.MaxLen(v, "", s, n)
			case "len":
				rt.Len(v, "", s, n)
			case "oneof":
				rt.OneOf(v, "", s, strings.Fields(r.Arg)...)
			case "email":
				rt.Email(v, "", s)
			case "url":
				rt.URL(v, "", s)
			case "pattern":
				if re, err := regexp.Compile(r.Arg); err == nil {
					rt.Pattern(v, "", s, re)
				}
			case "uuid":
				rt.UUID(v, "", s)
			case "date":
				rt.Date(v, "", s)
			case "ip":
				rt.IP(v, "", s)
			case "ipv4":
				rt.IPv4(v, "", s)
			case "ipv6":
				rt.IPv6(v, "", s)
			case "hostname":
				rt.Hostname(v, "", s)
			case "alpha":
				rt.Alpha(v, "", s)
			case "alnum":
				rt.Alnum(v, "", s)
			case "maxutf16":
				rt.MaxUTF16(v, "", s, n)
			}
		case "number":
			x, limit := exact(s), exact(r.Arg)
			broken := false
			switch {
			case x == nil:
			case r.Name == "required":
				broken = x.Sign() == 0
			case r.Name == "oneof":
				broken = !slices.ContainsFunc(strings.Fields(r.Arg), func(one string) bool { return sameValue(kind, s, one) })
			case limit == nil:
			case r.Name == "min":
				broken = x.Cmp(limit) < 0
			case r.Name == "max":
				broken = x.Cmp(limit) > 0
			case r.Name == "gt":
				broken = x.Cmp(limit) <= 0
			case r.Name == "lt":
				broken = x.Cmp(limit) >= 0
			}
			if broken {
				return ruleText(r)
			}
		case "bool":
			if on, _ := strconv.ParseBool(s); r.Name == "required" && !on {
				return ruleText(r)
			}
		}
		if v.Len() > 0 {
			return ruleText(r)
		}
	}
	return ""
}
