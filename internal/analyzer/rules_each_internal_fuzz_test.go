package analyzer

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
)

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
