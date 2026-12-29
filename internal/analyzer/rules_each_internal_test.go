package analyzer

import (
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// ReadSets returns, sorted, the types that the routes of res say a request
// reads (readTypes) and the ones whose fields generated validation checks
// (validatedTypes).
func ReadSets(res *Result) (read, validated []string) {
	a := &analysis{routes: res.Routes}
	a.schemas = &schemaBuilder{a: a}
	for k := range a.readTypes() {
		read = append(read, k)
	}
	for k := range a.validatedTypes() {
		validated = append(validated, k)
	}
	sort.Strings(read)
	sort.Strings(validated)
	return read, validated
}

func TestParseRuleLevels(t *testing.T) {
	r := func(name, arg string) ValidationRule { return ValidationRule{Name: name, Arg: arg} }
	type levels = [][]ValidationRule
	for _, c := range []struct {
		tag  string
		want levels
		v130 bool
		err  string
	}{
		// What v1.2.0 accepted is one level, with the rules it had.
		{"", nil, false, ""},
		{"  ", nil, false, ""},
		{"required", levels{{r("required", "")}}, false, ""},
		{"required,min=1,max=100", levels{{r("required", ""), r("min", "1"), r("max", "100")}}, false, ""},
		{" required , max=5 ", levels{{r("required", ""), r("max", "5")}}, false, ""},
		{"oneof=a b c", levels{{r("oneof", "a b c")}}, false, ""},
		{"oneof=each other", levels{{r("oneof", "each other")}}, false, ""},
		{"oneof=a=b c", levels{{r("oneof", "a=b c")}}, false, ""},
		{"max=3,pattern=^a,each,max=3$", levels{{r("max", "3"), r("pattern", "^a,each,max=3$")}}, false, ""},
		{"pattern=^(each|uuid),gt=1$", levels{{r("pattern", "^(each|uuid),gt=1$")}}, false, ""},
		{"pattern=^a=b,c$", levels{{r("pattern", "^a=b,c$")}}, false, ""},
		{"email,url,len=3", levels{{r("email", ""), r("url", ""), r("len", "3")}}, false, ""},
		// One comma at the end was accepted, and still is.
		{"required,", levels{{r("required", "")}}, false, ""},
		{"uuid,", levels{{r("uuid", "")}}, true, ""},
		{"each,uuid, ", levels{nil, {r("uuid", "")}}, true, ""},

		// The rules of v1.3.0.
		{"uuid", levels{{r("uuid", "")}}, true, ""},
		{"required,gt=0,lt=10", levels{{r("required", ""), r("gt", "0"), r("lt", "10")}}, true, ""},
		{"date,ip,ipv4,ipv6,hostname,alpha,alnum", levels{{r("date", ""), r("ip", ""), r("ipv4", ""), r("ipv6", ""), r("hostname", ""), r("alpha", ""), r("alnum", "")}}, true, ""},
		{"max=5,unique", levels{{r("max", "5"), r("unique", "")}}, true, ""},
		{"maxutf16=40", levels{{r("maxutf16", "40")}}, true, ""},

		// Levels.
		{"each,uuid", levels{nil, {r("uuid", "")}}, true, ""},
		{"each,required", levels{nil, {r("required", "")}}, true, ""},
		{"max=10,unique,each,max=20,pattern=^[a-z-]+$", levels{{r("max", "10"), r("unique", "")}, {r("max", "20"), r("pattern", "^[a-z-]+$")}}, true, ""},
		{"each,each,min=1", levels{nil, nil, {r("min", "1")}}, true, ""},
		{"max=3,each,len=3,each,min=1,max=9", levels{{r("max", "3")}, {r("len", "3")}, {r("min", "1"), r("max", "9")}}, true, ""},
		{" each , max=3 ", levels{nil, {r("max", "3")}}, true, ""},
		// After pattern= nothing is a rule: each is part of the expression.
		{"each,pattern=^a,each,max=3$", levels{nil, {r("pattern", "^a,each,max=3$")}}, true, ""},
		{"each,oneof=each all", levels{nil, {r("oneof", "each all")}}, true, ""},

		// Errors: the ones of v1.2.0, word for word, and the ones of each.
		{"bogus", nil, false, `unknown validation rule "bogus"`},
		{"required,bogus=1", nil, false, `unknown validation rule "bogus"`},
		{"Each,max=3", nil, false, `unknown validation rule "Each"`},
		{"UUID", nil, false, `unknown validation rule "UUID"`},
		{"required=1", nil, false, `rule "required" takes no argument`},
		{"uuid=4", nil, false, `rule "uuid" takes no argument`},
		{"unique=true", nil, false, `rule "unique" takes no argument`},
		{"max", nil, false, `rule "max" needs an argument (max=...)`},
		{"max=", nil, false, `rule "max" needs an argument (max=...)`},
		{"gt", nil, false, `rule "gt" needs an argument (gt=...)`},
		{"lt=", nil, false, `rule "lt" needs an argument (lt=...)`},
		{"maxutf16", nil, false, `rule "maxutf16" needs an argument (maxutf16=...)`},
		{"pattern=(", nil, false, "invalid pattern: "},
		{"each,pattern=(", nil, false, "invalid pattern: "},
		{"required,,max=3", nil, false, `empty rule in "max=3"`},
		{",uuid", nil, false, `empty rule in "uuid"`},
		{"each=2,max=3", nil, false, "rule each takes no argument"},
		{"each=", nil, false, "rule each takes no argument"},
		{"each", nil, false, "rule each needs at least one rule after it"},
		{"max=3,each", nil, false, "rule each needs at least one rule after it"},
		{"each,max=3,each", nil, false, "rule each needs at least one rule after it"},
		{"each,", nil, false, "rule each needs at least one rule after it"},
		{"each,each", nil, false, "rule each needs at least one rule after it"},
	} {
		got, err := ParseRuleLevels(c.tag)
		if c.err != "" {
			if err == nil || !strings.HasPrefix(err.Error(), c.err) || got != nil {
				t.Errorf("ParseRuleLevels(%q) = %v, %v; want the error %q", c.tag, got, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParseRuleLevels(%q) = %#v, %v; want %#v", c.tag, got, err, c.want)
			continue
		}
		if V130Tag(got) != c.v130 {
			t.Errorf("V130Tag(%q) = %v", c.tag, !c.v130)
		}
		// ParseRules, which v1.2.0 had, gives the rules of the field itself.
		old, err := ParseRules(c.tag)
		if err != nil || !reflect.DeepEqual(old, firstLevel(c.want)) {
			t.Errorf("ParseRules(%q) = %#v, %v", c.tag, old, err)
		}
		f := &InputField{Rules: firstLevel(got), ElemRules: elemLevels(got)}
		if back := f.Levels(); !reflect.DeepEqual(back, got) && !(len(got) == 0 && len(back) == 0) {
			t.Errorf("%q: the levels of the field are %#v, want %#v", c.tag, back, got)
		}
	}
}

// v120Names are the rule names of release v1.2.0.
var v120Names = map[string]bool{"required": true, "min": true, "max": true, "len": true, "oneof": true, "email": true, "url": true, "pattern": true}

// FuzzParseRuleLevels: the parser of validate tags never panics; a tag that
// v1.2.0 accepted gives the one level that v1.2.0 read; a tag that it refused
// is refused or is a v1.3.0 tag; and what is accepted spells the tag again.
func FuzzParseRuleLevels(f *testing.F) {
	for _, s := range []string{"", "required", "required,min=1,max=100", "oneof=each other", "pattern=^a,each,max=3$", "max=10,unique,each,max=20,pattern=^[a-z-]+$",
		"each,each,min=1", "each", "each=1,x", "each,", ",each", "uuid,date,ip,ipv4,ipv6,hostname,alpha,alnum", "gt=0,lt=1,maxutf16=3", "pattern=(", "a=b=c", "max==",
		" each , uuid ", "each,pattern=each,each", "ip,", "required,", "each,uuid,,", "required,\x00", "each\x00,uuid", "oneof=", "maxutf16=-1", strings.Repeat("each,", 50) + "uuid"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, tag string) {
		levels, err := ParseRuleLevels(tag)
		old, oldErr := parseRules120(tag)
		first, firstErr := ParseRules(tag)
		if (firstErr == nil) != (err == nil) || err == nil && !reflect.DeepEqual(first, firstLevel(levels)) {
			t.Fatalf("%q: ParseRules = %v, %v and ParseRuleLevels = %v, %v", tag, first, firstErr, levels, err)
		}
		if oldErr == nil {
			// Accepted by v1.2.0: the same rules, in one level, and not a tag
			// of v1.3.0.
			if err != nil || len(levels) > 1 || !reflect.DeepEqual(firstLevel(levels), old) || V130Tag(levels) {
				t.Fatalf("%q: v1.2.0 read %v, and now %v, %v", tag, old, levels, err)
			}
			for _, r := range old {
				if !v120Names[r.Name] {
					t.Fatalf("%q: v1.2.0 read the rule %q", tag, r.Name)
				}
			}
			return
		}
		if err != nil {
			if levels != nil {
				t.Fatalf("%q: levels %v with the error %v", tag, levels, err)
			}
			return
		}
		// Refused by v1.2.0 and accepted now: a tag of v1.3.0.
		if !V130Tag(levels) || len(levels) == 0 || len(levels[len(levels)-1]) == 0 && len(levels) > 1 {
			t.Fatalf("%q: v1.2.0 refused it (%v), and now %v", tag, oldErr, levels)
		}
		var parts []string
		for i, rules := range levels {
			if i > 0 {
				parts = append(parts, "each")
			}
			for j, r := range rules {
				if !v120Names[r.Name] && !v130Rules[r.Name] || r.Name == "each" {
					t.Fatalf("%q: the rule %q", tag, r.Name)
				}
				part := r.Name
				switch r.Name {
				case "min", "max", "len", "oneof", "pattern", "gt", "lt", "maxutf16":
					if r.Arg == "" {
						t.Fatalf("%q: %s without an argument", tag, r.Name)
					}
					part += "=" + r.Arg
				default:
					if r.Arg != "" {
						t.Fatalf("%q: %s with the argument %q", tag, r.Name, r.Arg)
					}
				}
				if r.Name == "pattern" {
					if _, err := regexp.Compile(r.Arg); err != nil || i != len(levels)-1 || j != len(rules)-1 {
						t.Fatalf("%q: pattern %q at %d,%d: %v", tag, r.Arg, i, j, err)
					}
				}
				parts = append(parts, part)
			}
		}
		// The rules that were read are the tag, but for the spaces around
		// each of them and for one comma at the end, which v1.2.0 accepted.
		squeeze := func(s string) string { return strings.TrimSuffix(strings.Join(strings.Fields(s), ""), ",") }
		if got := strings.Join(parts, ","); squeeze(got) != squeeze(tag) {
			t.Fatalf("%q was read as %q", tag, got)
		}
	})
}
