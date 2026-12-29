// Package schematest validates JSON values against a schema of JSON Schema
// draft-07, for tests: the standard library has no validator, and the tests
// of the AsyncAPI document check it against the official schema of AsyncAPI
// and check real messages against the document. Nothing but tests imports
// it.
package schematest

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Schema validates JSON values against a schema of JSON Schema draft-07. It
// knows the keywords that the official schema of AsyncAPI uses, and records
// any other keyword it meets instead of ignoring it: a test that uses it
// must find Unsupported empty, or it proves less than it says.
type Schema struct {
	root        map[string]any
	ids         map[string]map[string]any // $id, without a fragment, to its schema
	regexps     map[string]*regexp.Regexp
	unsupported map[string]bool
}

// Load reads the schema in file and indexes its resources.
func Load(file string) (*Schema, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	return New(root), nil
}

// New returns the validator of the schema root, or of the schemas inside a
// document root that ValidateAt names.
func New(root map[string]any) *Schema {
	v := &Schema{root: root, ids: map[string]map[string]any{}, regexps: map[string]*regexp.Regexp{}, unsupported: map[string]bool{}}
	v.index(root)
	return v
}

// index records every schema below n that has an $id. Values that are data,
// not schemas, are not searched.
func (v *Schema) index(n any) {
	switch n := n.(type) {
	case map[string]any:
		if id, ok := n["$id"].(string); ok {
			v.ids[strings.TrimSuffix(id, "#")] = n
		}
		for k, sub := range n {
			switch k {
			case "enum", "const", "default", "examples", "example":
			default:
				v.index(sub)
			}
		}
	case []any:
		for _, sub := range n {
			v.index(sub)
		}
	}
}

// Validate returns what is wrong with doc, in a stable order; nil when it is
// valid. A schema that cannot be followed (an unknown $ref) is an error of
// the validator itself.
func (v *Schema) Validate(doc any) (problems []string, err error) {
	return v.ValidateAt("#", doc)
}

// ValidateAt validates doc against the schema that the JSON Pointer at names
// inside the root ("#/channels/a/messages/event/payload"). References of that
// schema resolve against the root, so a document that holds schemas, as an
// AsyncAPI document does, is validated against as it is.
func (v *Schema) ValidateAt(at string, doc any) (problems []string, err error) {
	defer func() {
		if r := recover(); r != nil {
			problems, err = nil, fmt.Errorf("the schema cannot be followed: %v", r)
		}
	}()
	schema, resource := v.resolve(at, v.root)
	return v.check(schema, resource, doc, ""), nil
}

// Unsupported lists, sorted, the keywords met so far that the validator does
// not know and so did not check.
func (v *Schema) Unsupported() []string {
	out := make([]string, 0, len(v.unsupported))
	for k := range v.unsupported {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Pointer escapes s as one reference token of a JSON Pointer.
func Pointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// annotations are the keywords that assert nothing.
var annotations = map[string]bool{
	"$id": true, "$schema": true, "$comment": true, "title": true, "description": true, "default": true,
	"examples": true, "example": true, "definitions": true, "readOnly": true, "writeOnly": true,
	"contentMediaType": true, "contentEncoding": true,
}

// check validates inst against schema. base is the resource that schema
// belongs to, against which "#/..." references resolve.
func (v *Schema) check(schema any, base map[string]any, inst any, at string) []string {
	s, ok := schema.(map[string]any)
	if !ok {
		if allowed, isBool := schema.(bool); isBool {
			if !allowed {
				return []string{at + ": nothing is allowed here"}
			}
			return nil
		}
		panic(fmt.Sprintf("a schema at %s is %T", at, schema))
	}
	if id, ok := s["$id"].(string); ok && id != "" {
		base = s
	}
	if ref, ok := s["$ref"].(string); ok {
		// Draft-07: the members next to a $ref are ignored.
		target, resource := v.resolve(ref, base)
		return v.check(target, resource, inst, at)
	}
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var errs []string
	fail := func(format string, args ...any) {
		errs = append(errs, at+": "+fmt.Sprintf(format, args...))
	}
	object, isObject := inst.(map[string]any)
	array, isArray := inst.([]any)
	text, isString := inst.(string)
	number, isNumber := inst.(float64)
	for _, k := range keys {
		kv := s[k]
		switch k {
		case "type":
			if !typeIs(inst, kv) {
				fail("is not of type %v", kv)
			}
		case "enum":
			if !containsValue(kv.([]any), inst) {
				fail("is not one of %v", kv)
			}
		case "const":
			if !reflect.DeepEqual(kv, inst) {
				fail("is not %v", kv)
			}
		case "properties":
			for name, sub := range kv.(map[string]any) {
				if val, ok := object[name]; ok {
					errs = append(errs, v.check(sub, base, val, at+"/"+name)...)
				}
			}
		case "patternProperties":
			for pattern, sub := range kv.(map[string]any) {
				re := v.regexp(pattern)
				for name, val := range object {
					if re.MatchString(name) {
						errs = append(errs, v.check(sub, base, val, at+"/"+name)...)
					}
				}
			}
		case "additionalProperties":
			named, _ := s["properties"].(map[string]any)
			patterns, _ := s["patternProperties"].(map[string]any)
			for name, val := range object {
				if _, ok := named[name]; ok {
					continue
				}
				matched := false
				for pattern := range patterns {
					matched = matched || v.regexp(pattern).MatchString(name)
				}
				if !matched {
					errs = append(errs, v.check(kv, base, val, at+"/"+name)...)
				}
			}
		case "required":
			for _, name := range kv.([]any) {
				if _, ok := object[name.(string)]; isObject && !ok {
					fail("lacks %q", name)
				}
			}
		case "propertyNames":
			for name := range object {
				errs = append(errs, v.check(kv, base, name, at+"/"+name+" (name)")...)
			}
		case "minProperties":
			if isObject && float64(len(object)) < kv.(float64) {
				fail("has fewer than %v members", kv)
			}
		case "maxProperties":
			if isObject && float64(len(object)) > kv.(float64) {
				fail("has more than %v members", kv)
			}
		case "dependencies":
			for name, dep := range kv.(map[string]any) {
				if _, ok := object[name]; !ok {
					continue
				}
				if names, isList := dep.([]any); isList {
					for _, n := range names {
						if _, ok := object[n.(string)]; !ok {
							fail("has %q without %q", name, n)
						}
					}
				} else {
					errs = append(errs, v.check(dep, base, inst, at)...)
				}
			}
		case "items":
			if list, positional := kv.([]any); positional {
				for i, val := range array {
					switch {
					case i < len(list):
						errs = append(errs, v.check(list[i], base, val, fmt.Sprintf("%s/%d", at, i))...)
					case s["additionalItems"] != nil:
						errs = append(errs, v.check(s["additionalItems"], base, val, fmt.Sprintf("%s/%d", at, i))...)
					}
				}
			} else {
				for i, val := range array {
					errs = append(errs, v.check(kv, base, val, fmt.Sprintf("%s/%d", at, i))...)
				}
			}
		case "additionalItems": // with items
		case "contains":
			found := !isArray
			for _, val := range array {
				found = found || len(v.check(kv, base, val, at)) == 0
			}
			if !found {
				fail("contains no item that the schema asks for")
			}
		case "minItems":
			if isArray && float64(len(array)) < kv.(float64) {
				fail("has fewer than %v items", kv)
			}
		case "maxItems":
			if isArray && float64(len(array)) > kv.(float64) {
				fail("has more than %v items", kv)
			}
		case "uniqueItems":
			for i := range array {
				if kv == true && containsValue(array[:i], array[i]) {
					fail("repeats item %d", i)
				}
			}
		case "minimum":
			if isNumber && number < kv.(float64) {
				fail("is below %v", kv)
			}
		case "maximum":
			if isNumber && number > kv.(float64) {
				fail("is above %v", kv)
			}
		case "exclusiveMinimum":
			if isNumber && number <= kv.(float64) {
				fail("is not above %v", kv)
			}
		case "exclusiveMaximum":
			if isNumber && number >= kv.(float64) {
				fail("is not below %v", kv)
			}
		case "minLength":
			if isString && float64(utf8.RuneCountInString(text)) < kv.(float64) {
				fail("is shorter than %v", kv)
			}
		case "maxLength":
			if isString && float64(utf8.RuneCountInString(text)) > kv.(float64) {
				fail("is longer than %v", kv)
			}
		case "pattern":
			if isString && !v.regexp(kv.(string)).MatchString(text) {
				fail("does not match %v", kv)
			}
		case "format":
			if isString && !formatIs(text, kv.(string)) {
				fail("is not a %v", kv)
			}
		case "allOf":
			for _, sub := range kv.([]any) {
				errs = append(errs, v.check(sub, base, inst, at)...)
			}
		case "anyOf", "oneOf":
			matches, first := 0, []string(nil)
			for _, sub := range kv.([]any) {
				sub := v.check(sub, base, inst, at)
				if len(sub) == 0 {
					matches++
				} else if first == nil || len(sub) < len(first) {
					first = sub // the alternative that came closest
				}
			}
			switch {
			case matches == 0:
				fail("matches none of the %d alternatives of %s; the closest one says: %s", len(kv.([]any)), k, strings.Join(first, "; "))
			case matches > 1 && k == "oneOf":
				fail("matches %d alternatives of oneOf", matches)
			}
		case "not":
			if len(v.check(kv, base, inst, at)) == 0 {
				fail("is what the schema forbids")
			}
		case "if":
			branch := "else"
			if len(v.check(kv, base, inst, at)) == 0 {
				branch = "then"
			}
			if sub, ok := s[branch]; ok {
				errs = append(errs, v.check(sub, base, inst, at)...)
			}
		case "then", "else": // with if
		default:
			if !annotations[k] && !strings.HasPrefix(k, "x-") {
				v.unsupported[k] = true
			}
		}
	}
	sort.Strings(errs)
	return errs
}

// resolve follows a $ref found in the resource base, and returns the schema
// it names with the resource that schema belongs to.
func (v *Schema) resolve(ref string, base map[string]any) (any, map[string]any) {
	id, fragment, _ := strings.Cut(ref, "#")
	resource := base
	if id != "" {
		r, ok := v.ids[id]
		if !ok {
			panic("no schema has the $id " + id)
		}
		resource = r
	}
	var node any = resource
	if fragment != "" {
		for _, token := range strings.Split(strings.TrimPrefix(fragment, "/"), "/") {
			token = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
			m, ok := node.(map[string]any)
			if ok {
				node, ok = m[token]
			}
			if !ok {
				panic("nothing at " + ref)
			}
		}
	}
	return node, resource
}

func (v *Schema) regexp(pattern string) *regexp.Regexp {
	re, ok := v.regexps[pattern]
	if !ok {
		re = regexp.MustCompile(pattern)
		v.regexps[pattern] = re
	}
	return re
}

func typeIs(inst, want any) bool {
	if list, ok := want.([]any); ok {
		for _, one := range list {
			if typeIs(inst, one) {
				return true
			}
		}
		return false
	}
	switch want {
	case "object":
		_, ok := inst.(map[string]any)
		return ok
	case "array":
		_, ok := inst.([]any)
		return ok
	case "string":
		_, ok := inst.(string)
		return ok
	case "boolean":
		_, ok := inst.(bool)
		return ok
	case "null":
		return inst == nil
	case "number":
		_, ok := inst.(float64)
		return ok
	case "integer":
		f, ok := inst.(float64)
		return ok && f == math.Trunc(f)
	}
	panic(fmt.Sprintf("unknown type %v", want))
}

func containsValue(list []any, v any) bool {
	for _, one := range list {
		if reflect.DeepEqual(one, v) {
			return true
		}
	}
	return false
}

var (
	uriReference = regexp.MustCompile(`^(?:[A-Za-z0-9\-._~:/?\[\]@!$&'()*+,;=]|%[0-9A-Fa-f]{2})*(?:#(?:[A-Za-z0-9\-._~:/?@!$&'()*+,;=]|%[0-9A-Fa-f]{2})*)?$`)
	uriScheme    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.\-]*:`)
)

// formatIs checks the formats that matter to the document: references.
// Other formats assert nothing here.
func formatIs(s, format string) bool {
	switch format {
	case "uri-reference":
		return uriReference.MatchString(s)
	case "uri":
		return uriReference.MatchString(s) && uriScheme.MatchString(s)
	}
	return true
}
