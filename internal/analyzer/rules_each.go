package analyzer

import (
	"errors"
	"fmt"
	"go/types"
	"regexp"
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The validate tags of v1.3.0: the rule each, which starts the rules of the
// elements of a list or of the values of a map, and the rules gt, lt, uuid,
// date, ip, ipv4, ipv6, hostname, alpha, alnum, unique and maxutf16.
//
// A tag with one of these names is a v1.3.0 tag. Release v1.2.0 refused such a
// tag wherever a request reads it, and ignored it as a whole on a type that is
// only sent (see rules_scope.go), where it still has no effect.

// v130Rules are the rule names that came with v1.3.0.
var v130Rules = map[string]bool{
	"each": true, "gt": true, "lt": true, "uuid": true, "date": true, "ip": true, "ipv4": true, "ipv6": true,
	"hostname": true, "alpha": true, "alnum": true, "unique": true, "maxutf16": true,
}

// parseRules120 is the parser of validate tags of release v1.2.0, word for
// word. It says which tags that release accepted, and with which rules, so it
// is never edited: a rule that comes later goes into ParseRuleLevels.
func parseRules120(tag string) ([]ValidationRule, error) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return nil, nil
	}
	var out []ValidationRule
	for tag != "" {
		var part string
		if strings.HasPrefix(tag, "pattern=") {
			part, tag = tag, ""
		} else {
			part, tag, _ = strings.Cut(tag, ",")
		}
		name, arg, hasArg := strings.Cut(strings.TrimSpace(part), "=")
		switch name {
		case "required", "email", "url":
			if hasArg {
				return nil, fmt.Errorf("rule %q takes no argument", name)
			}
		case "min", "max", "len", "oneof", "pattern":
			if !hasArg || arg == "" {
				return nil, fmt.Errorf("rule %q needs an argument (%s=...)", name, name)
			}
			if name == "pattern" {
				if _, err := regexp.Compile(arg); err != nil {
					return nil, fmt.Errorf("invalid pattern: %v", err)
				}
			}
		case "":
			return nil, fmt.Errorf("empty rule in %q", tag)
		default:
			return nil, fmt.Errorf("unknown validation rule %q", name)
		}
		out = append(out, ValidationRule{Name: name, Arg: arg})
	}
	return out, nil
}

// ParseRuleLevels parses a validate tag into its levels. The first level
// holds the rules of the field itself. The rule each starts another level,
// whose rules apply to each element of the list, or to each value of the map,
// that the level before it applies to:
//
//	max=10,unique,each,max=20,pattern=^[a-z-]+$
//
// is the two levels {max=10, unique} and {max=20, pattern}. A level may be
// empty, except the last one. A tag that release v1.2.0 accepted is one level
// with the rules it had there.
func ParseRuleLevels(tag string) ([][]ValidationRule, error) {
	if rules, err := parseRules120(tag); err == nil {
		if rules == nil {
			return nil, nil
		}
		return [][]ValidationRule{rules}, nil
	}
	tag = strings.TrimSpace(tag)
	levels := [][]ValidationRule{nil}
	for tag != "" {
		var part string
		if strings.HasPrefix(tag, "pattern=") {
			part, tag = tag, ""
		} else {
			part, tag, _ = strings.Cut(tag, ",")
		}
		name, arg, hasArg := strings.Cut(strings.TrimSpace(part), "=")
		switch name {
		case "each":
			if hasArg {
				return nil, errors.New("rule each takes no argument")
			}
			levels = append(levels, nil)
			continue
		case "required", "email", "url", "uuid", "date", "ip", "ipv4", "ipv6", "hostname", "alpha", "alnum", "unique":
			if hasArg {
				return nil, fmt.Errorf("rule %q takes no argument", name)
			}
		case "min", "max", "len", "oneof", "pattern", "gt", "lt", "maxutf16":
			if !hasArg || arg == "" {
				return nil, fmt.Errorf("rule %q needs an argument (%s=...)", name, name)
			}
			if name == "pattern" {
				if _, err := regexp.Compile(arg); err != nil {
					return nil, fmt.Errorf("invalid pattern: %v", err)
				}
			}
		case "":
			return nil, fmt.Errorf("empty rule in %q", tag)
		default:
			return nil, fmt.Errorf("unknown validation rule %q", name)
		}
		last := len(levels) - 1
		levels[last] = append(levels[last], ValidationRule{Name: name, Arg: arg})
	}
	if len(levels) > 1 && len(levels[len(levels)-1]) == 0 {
		return nil, errors.New("rule each needs at least one rule after it")
	}
	return levels, nil
}

// V130Tag reports whether levels are those of a v1.3.0 tag: one that has more
// than one level or a rule that came with v1.3.0. Release v1.2.0 refused
// every such tag, with an unknown rule.
func V130Tag(levels [][]ValidationRule) bool {
	if len(levels) > 1 {
		return true
	}
	for _, rules := range levels {
		for _, r := range rules {
			if v130Rules[r.Name] {
				return true
			}
		}
	}
	return false
}

// firstLevel returns the rules of the field itself.
func firstLevel(levels [][]ValidationRule) []ValidationRule {
	if len(levels) == 0 {
		return nil
	}
	return levels[0]
}

// elemLevels returns the levels after the first one, or nil.
func elemLevels(levels [][]ValidationRule) [][]ValidationRule {
	if len(levels) < 2 {
		return nil
	}
	return levels[1:]
}

// Levels returns the levels of the validate tag of f: its Rules, then its
// ElemRules.
func (f *InputField) Levels() [][]ValidationRule {
	if len(f.ElemRules) == 0 {
		if len(f.Rules) == 0 {
			return nil
		}
		return [][]ValidationRule{f.Rules}
	}
	return append([][]ValidationRule{f.Rules}, f.ElemRules...)
}

// ElemOf returns the type of the elements that the level after a rule each
// applies to: the elements of the list t or the values of the map t, through
// one pointer. The error says why t has no such elements.
func ElemOf(t types.Type) (types.Type, error) {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	if byteList(t.Underlying()) {
		// A base64 string in JSON, not a list.
		return nil, errors.New("rule each does not apply to []byte")
	}
	if describedApart(t) {
		return nil, fmt.Errorf("rule each does not apply to %s, which encodes itself", typeName(t))
	}
	switch u := t.Underlying().(type) {
	case *types.Slice:
		return u.Elem(), nil
	case *types.Array:
		return u.Elem(), nil
	case *types.Map:
		return u.Elem(), nil
	}
	return nil, fmt.Errorf("rule each applies to lists and maps, not to %s", typeName(t))
}

// describedApart reports whether the documents may describe a value of type
// t as something that the rules do not see: a named type that is not a struct
// and encodes itself (MarshalJSON, MarshalText) is a string or any value
// there, and json.Number is a number, while a rule reads the Go value. The
// rules of v1.2.0 keep what they have always done with such a type. A v1.3.0
// tag is refused on it when the two would disagree, so that no document
// states a rule that is checked on something else.
func describedApart(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || isTime(n) {
		return false
	}
	if typeKey(n) == "encoding/json.Number" {
		return true
	}
	if _, isStruct := n.Underlying().(*types.Struct); isStruct || !hasMarshal(n) {
		return false
	}
	// A string that writes itself is still documented as a string.
	b, isBasic := n.Underlying().(*types.Basic)
	return !isBasic || b.Info()&types.IsString == 0
}

// CheckRuleLevels verifies that the levels of a v1.3.0 tag fit a field of
// type t: the first level the field, and each level after it the elements of
// the one before. It returns the first problem. Every problem is an error:
// such a tag is new, so nothing that it says is left unchecked.
func CheckRuleLevels(t types.Type, levels [][]ValidationRule) error {
	for i, rules := range levels {
		if i > 0 {
			elem, err := ElemOf(t)
			if err != nil {
				return err
			}
			t = elem
		}
		if err := checkLevel(t, rules); err != nil {
			return errors.New(err.Error()) // never a misfit that some caller only warns about
		}
	}
	return nil
}

// checkLevel verifies that the rules of one level of a v1.3.0 tag fit the
// type t.
func checkLevel(t types.Type, rules []ValidationRule) error {
	kind := RuleKind(t)
	value := t
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		value = p.Elem()
	}
	for _, r := range rules {
		if r.Name != "required" && describedApart(value) {
			return fmt.Errorf("rule %s does not apply to %s, which encodes itself: only required applies", r.Name, typeName(value))
		}
		switch r.Name {
		case "gt", "lt":
			if kind != "number" {
				return fmt.Errorf("rule %s applies to numbers", r.Name)
			}
			if err := checkLiteral(scalarOf(t), r.Arg); err != nil {
				return fmt.Errorf("rule %s=%s: %v", r.Name, r.Arg, err)
			}
		case "uuid", "date", "ip", "ipv4", "ipv6", "hostname", "alpha", "alnum":
			if kind != "string" {
				return fmt.Errorf("rule %s applies to strings", r.Name)
			}
		case "maxutf16":
			if kind != "string" {
				return errors.New("rule maxutf16 applies to strings")
			}
			if n, err := strconv.Atoi(r.Arg); err != nil || n < 0 {
				return fmt.Errorf("rule maxutf16=%s needs a non-negative integer", r.Arg)
			}
		case "unique":
			if err := checkUnique(value, rules); err != nil {
				return err
			}
		default:
			if err := checkRules(t, []ValidationRule{r}); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkUnique verifies that the rule unique fits t: a list of strings,
// numbers or booleans that declares how long it may be.
func checkUnique(t types.Type, rules []ValidationRule) error {
	var elem types.Type
	bounded := false
	switch u := t.Underlying().(type) {
	case *types.Slice:
		elem = u.Elem()
	case *types.Array:
		elem, bounded = u.Elem(), true // its length is fixed
	default:
		return fmt.Errorf("rule unique applies to lists, not to %s", typeName(t))
	}
	if byteList(t.Underlying()) {
		return errors.New("rule unique does not apply to []byte")
	}
	if b, ok := elem.Underlying().(*types.Basic); !ok || isTime(elem) || b.Info()&(types.IsBoolean|types.IsInteger|types.IsFloat|types.IsString) == 0 || b.Kind() == types.Uintptr || b.Kind() == types.UnsafePointer {
		return fmt.Errorf("rule unique applies to lists of strings, numbers or booleans, not of %s", typeName(elem))
	}
	if !bounded && !hasRule(rules, "max") && !hasRule(rules, "len") {
		return errors.New("rule unique needs max or len on the same list: the comparison holds every element in memory, and the bound limits it")
	}
	return nil
}

// checkTag verifies that the levels of a validate tag fit a field of type t.
// A tag that release v1.2.0 accepted is checked as that release checked it:
// the first problem in rule order, which is a misfit (errMisfit) when the rule
// has no meaning for the type, and callers only warn about some of those. A
// v1.3.0 tag is checked in full, and all its problems are errors.
func checkTag(t types.Type, levels [][]ValidationRule) error {
	if !V130Tag(levels) {
		return checkRules(t, firstLevel(levels))
	}
	return CheckRuleLevels(t, levels)
}

// UniqueBound returns the most elements that a list or a map with rules may
// have: the smaller of the max and the len of rules. ok is false without
// either. It is the bound that the rule unique requires, and the one over
// which the rules of the elements are not checked.
func UniqueBound(rules []ValidationRule) (n int, ok bool) {
	for _, r := range rules {
		if r.Name != "max" && r.Name != "len" {
			continue
		}
		if m, err := strconv.Atoi(r.Arg); err == nil && m >= 0 && (!ok || m < n) {
			n, ok = m, true
		}
	}
	return n, ok
}

// applyNewRule writes the rule r, one of those that came with v1.3.0, into
// the schema s of a value whose rule kind is kind. maxutf16 is not written
// here (see applyMaxUTF16).
func applyNewRule(s *model.Schema, kind string, r ValidationRule) {
	switch r.Name {
	case "gt", "lt":
		f, err := strconv.ParseFloat(r.Arg, 64)
		if err != nil || kind != "number" {
			return
		}
		if r.Name == "gt" {
			s.ExclusiveMinimum = &f
		} else {
			s.ExclusiveMaximum = &f
		}
	case "uuid", "date", "ipv4", "ipv6", "hostname":
		// The rule ip has no format: JSON Schema only names each family.
		if kind == "string" {
			s.Format = r.Name
		}
	case "alpha":
		if kind == "string" {
			s.Pattern = "^[A-Za-z]+$" // a pattern rule, which comes last, replaces it
		}
	case "alnum":
		if kind == "string" {
			s.Pattern = "^[A-Za-z0-9]+$"
		}
	case "unique":
		if kind == "list" && s.Type == "array" {
			s.UniqueItems = true
		}
	}
}

// applyMaxUTF16 writes the rule maxutf16 of rules into s, after the other
// rules: a string of n UTF-16 code units has n characters at most, so n is
// its maxLength unless max or len gave a smaller one.
func applyMaxUTF16(s *model.Schema, kind string, rules []ValidationRule) {
	for _, r := range rules {
		if n, err := strconv.Atoi(r.Arg); r.Name == "maxutf16" && err == nil && kind == "string" && (s.MaxLength == nil || *s.MaxLength > n) {
			s.MaxLength = &n
		}
	}
}

// applyElemRules writes the levels after the first one into the schema s of a
// field of type t: each level one step down, into items for a list and into
// additionalProperties for a map. An element that is a component gets
// nothing but what required says, that it is not null.
func applyElemRules(s *model.Schema, t types.Type, levels [][]ValidationRule) {
	for _, rules := range elemLevels(levels) {
		elem, err := ElemOf(t)
		if err != nil {
			return
		}
		next := s.Items
		if next == nil {
			next = s.AdditionalProperties
		}
		if next == nil {
			return
		}
		s, t = next, elem
		if s.Ref == "" {
			applyRules(s, t, rules)
		}
		if hasRule(rules, "required") {
			s.Nullable = false // null fails the rule
		}
	}
}
