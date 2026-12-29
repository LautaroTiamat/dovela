package ui

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/rt"
)

// The example of a value whose format comes from a rule of v1.3.0 is a value
// that the rule accepts, as the examples of email and url are. So is the
// example of an integer with the rule gt.
func TestExamplesPassTheNewRules(t *testing.T) {
	example := func(s model.Schema) string {
		var b bytes.Buffer
		(&docs{}).writeExample(&b, s, "", map[string]bool{})
		return b.String()
	}
	for format, check := range map[string]func(*rt.Violations, string, string){
		"uuid": rt.UUID, "date": rt.Date, "ipv4": rt.IPv4, "ipv6": rt.IPv6, "hostname": rt.Hostname,
	} {
		raw := example(model.Schema{Type: "string", Format: format})
		var s string
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatalf("%s: the example %s: %v", format, raw, err)
		}
		v := &rt.Violations{}
		check(v, "f", s)
		if v.Len() != 0 || s == "string" {
			t.Errorf("%s: the example is %s, which the rule refuses or which is the one of any string", format, raw)
		}
	}
	f := func(x float64) *float64 { return &x }
	for want, s := range map[string]model.Schema{
		"1": {Type: "integer", ExclusiveMinimum: f(0)},
		"8": {Type: "integer", ExclusiveMinimum: f(7.5)},
		"3": {Type: "integer", Minimum: f(3), ExclusiveMinimum: f(1)},
		"0": {Type: "integer", ExclusiveMinimum: f(-5)},
	} {
		if got := example(s); got != want {
			t.Errorf("the example of %+v is %s, want %s", s, got, want)
		}
	}
}

// The documentation states every rule that the schema has: the ones of the
// value, and the ones of the elements of a list and of the values of a map,
// at any depth, in both languages. A format is part of the type.
func TestRulesOfElementsAreShown(t *testing.T) {
	f := func(x float64) *float64 { return &x }
	n := func(x int) *int { return &x }
	for _, c := range []struct {
		name   string
		s      model.Schema
		en, es []string
		typ    string
	}{
		{"gt and lt", model.Schema{Type: "number", ExclusiveMinimum: f(0), ExclusiveMaximum: f(1.5)},
			[]string{"> 0", "< 1.5"}, []string{"> 0", "< 1.5"}, "number"},
		{"min and lt", model.Schema{Type: "integer", Format: "int64", Minimum: f(1), ExclusiveMaximum: f(5)},
			[]string{"≥ 1", "< 5"}, []string{"≥ 1", "< 5"}, "integer (int64)"},
		{"uuid", model.Schema{Type: "string", Format: "uuid"}, nil, nil, "string (uuid)"},
		{"alnum and maxutf16", model.Schema{Type: "string", Pattern: "^[A-Za-z0-9]+$", MaxLength: n(8)},
			[]string{"≤ 8 chars", "matches ^[A-Za-z0-9]+$"}, []string{"≤ 8 caracteres", "cumple ^[A-Za-z0-9]+$"}, "string"},
		{"unique list with element rules", model.Schema{Type: "array", MaxItems: n(4), UniqueItems: true,
			Items: &model.Schema{Type: "string", Format: "hostname", MinLength: n(2), MaxLength: n(5), Pattern: "^[a-z-]+$"}},
			[]string{"≤ 4 items", "unique items", "each: ≥ 2 chars", "each: ≤ 5 chars", "each: matches ^[a-z-]+$"},
			[]string{"≤ 4 elementos", "elementos únicos", "cada uno: ≥ 2 caracteres", "cada uno: ≤ 5 caracteres", "cada uno: cumple ^[a-z-]+$"}, "array of string (hostname)"},
		{"map values", model.Schema{Type: "object", MaxProperties: n(3), AdditionalProperties: &model.Schema{Type: "integer", ExclusiveMinimum: f(0)}},
			[]string{"≤ 3 items", "each: > 0"}, []string{"≤ 3 elementos", "cada uno: > 0"}, ""},
		{"two levels", model.Schema{Type: "object", AdditionalProperties: &model.Schema{Type: "array", MaxItems: n(2), UniqueItems: true,
			Items: &model.Schema{Type: "string", Format: "date", Enum: []string{"2024-01-01", "2024-01-02"}}}},
			[]string{"each: ≤ 2 items", "each: unique items", "each: each: one of 2024-01-01, 2024-01-02"},
			[]string{"cada uno: ≤ 2 elementos", "cada uno: elementos únicos", "cada uno: cada uno: uno de 2024-01-01, 2024-01-02"}, ""},
		{"elements that are a component", model.Schema{Type: "array", MaxItems: n(2), Items: &model.Schema{Ref: "Line"}},
			[]string{"≤ 2 items"}, []string{"≤ 2 elementos"}, ""},
		{"no rule", model.Schema{Type: "array", Items: &model.Schema{Type: "string"}}, nil, nil, ""},
	} {
		if got := rulesText(c.s, lang.English); !slices.Equal(got, c.en) {
			t.Errorf("%s, English: %q, want %q", c.name, got, c.en)
		}
		if got := rulesText(c.s, lang.Spanish); !slices.Equal(got, c.es) {
			t.Errorf("%s, Spanish: %q, want %q", c.name, got, c.es)
		}
		if got := (&docs{}).typeLabel(c.s, lang.English); c.typ != "" && got != c.typ {
			t.Errorf("%s: the type is shown as %q, want %q", c.name, got, c.typ)
		}
	}
}
