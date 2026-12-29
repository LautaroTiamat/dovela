package analyzer

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/model"
)

func TestParseSchemaDirective(t *testing.T) {
	for in, want := range map[string]model.Schema{
		"string":                        {Type: "string"},
		"integer":                       {Type: "integer"},
		"number":                        {Type: "number"},
		"boolean":                       {Type: "boolean"},
		"object":                        {Type: "object"},
		"array":                         {Type: "array"},
		"any":                           {},
		"string format=decimal":         {Type: "string", Format: "decimal"},
		"string nullable":               {Type: "string", Nullable: true},
		"string nullable format=date":   {Type: "string", Format: "date", Nullable: true},
		"integer format=int64 nullable": {Type: "integer", Format: "int64", Nullable: true},
		"number format=x":               {Type: "number", Format: "x"},
		"object nullable":               {Type: "object", Nullable: true},
		"array nullable":                {Type: "array", Nullable: true},
		"boolean nullable":              {Type: "boolean", Nullable: true},
		" string\tformat=a-1 ":          {Type: "string", Format: "a-1"},
		"string format=" + strings.Repeat("a", 32): {Type: "string", Format: strings.Repeat("a", 32)},
	} {
		got, ok := parseSchemaDirective(in)
		if !ok || got.Type != want.Type || got.Format != want.Format || got.Nullable != want.Nullable {
			t.Errorf("parseSchemaDirective(%q) = %+v, %v, want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{
		"", " ", "text", "String", "STRING", "null", "string integer", "string string", "nullable", "format=a", "nullable string",
		"string nullable nullable", "string format=a format=b", "string format=a format=a", "string format=", "string format",
		"string format=A", "string format=9", "string format=-a", "string format=a_b", "string format=a.b", "string format=a=b",
		"string format=<b>", "string format=\"a\"", "string format=ñ", "string format=" + strings.Repeat("a", 33),
		"boolean format=a", "object format=a", "array format=a", "any format=a", "any nullable", "any any",
		"string Nullable", "string nullable=true", "string format=a nullable x", "string, nullable", "string;", "string\x00",
		"string format=a\x00", "integer format=int64 nullable nullable",
	} {
		if got, ok := parseSchemaDirective(in); ok || !isZeroSchema(got) {
			t.Errorf("parseSchemaDirective(%q) = %+v, %v, want it refused", in, got, ok)
		}
	}
}

func TestParseEnumDirective(t *testing.T) {
	hundred := make([]string, 100)
	for i := range hundred {
		hundred[i] = "v" + strconv.Itoa(i)
	}
	for _, c := range []struct {
		args, base string
		want       []string
	}{
		{"a", "string", []string{"a"}},
		{"b a c", "string", []string{"b", "a", "c"}},
		{" a \t b ", "string", []string{"a", "b"}},
		{"1 01 1.0 +1", "string", []string{"1", "01", "1.0", "+1"}},
		{`<b> a"b a\b ñandú 日本 😀`, "string", []string{"<b>", `a"b`, `a\b`, "ñandú", "日本", "😀"}},
		{strings.Repeat("v", 100), "string", []string{strings.Repeat("v", 100)}},
		{strings.Join(hundred, " "), "string", hundred},
		{"0 1 -1 10", "integer", []string{"0", "1", "-1", "10"}},
		{"9223372036854775807 -9223372036854775808 18446744073709551615", "integer", []string{"9223372036854775807", "-9223372036854775808", "18446744073709551615"}},
		{"0 0.5 -2.25 1e3 1E-3 1.5e+10 -0", "number", []string{"0", "0.5", "-2.25", "1e3", "1E-3", "1.5e+10", "-0"}},
	} {
		got, reason := parseEnumDirective(c.args, c.base)
		if reason != "" || !slices.Equal(got, c.want) {
			t.Errorf("parseEnumDirective(%q, %s) = %q, %q, want %q", c.args, c.base, got, reason, c.want)
		}
	}
	for _, c := range []struct{ args, base, reason string }{
		{"", "string", "it lists no value"},
		{" \t ", "string", "it lists no value"},
		{strings.Join(hundred, " ") + " more", "string", "it lists 101 values"},
		{strings.Repeat("v", 101), "string", "a value is longer than 100 bytes"},
		{"a " + strings.Repeat("ñ", 51), "string", "a value is longer than 100 bytes"},
		{"a b a", "string", `"a" is listed twice`},
		{"a\x00", "string", "a value has characters that cannot be shown"},
		{"a\x1bb", "string", "a value has characters that cannot be shown"},
		{"a\u200bb", "string", "a value has characters that cannot be shown"},
		{"a\u202eb", "string", "a value has characters that cannot be shown"},
		{"a\xffb", "string", "a value has characters that cannot be shown"},
		{"1 one", "integer", `"one" is not an integer`},
		{"1.0", "integer", `"1.0" is not an integer`},
		{"1e3", "integer", `"1e3" is not an integer`},
		{"+1", "integer", `"+1" is not an integer`},
		{"01", "integer", `"01" is not an integer`},
		{"0x10", "integer", `"0x10" is not an integer`},
		{"1_000", "integer", `"1_000" is not an integer`},
		{"--1", "integer", `"--1" is not an integer`},
		{"-", "integer", `"-" is not an integer`},
		{"-0", "integer", `"-0" is not an integer`},
		{"18446744073709551616", "integer", `"18446744073709551616" is not an integer`},
		{"-9223372036854775809", "integer", `"-9223372036854775809" is not an integer`},
		{"１", "integer", `"１" is not an integer`},
		{"1 1", "integer", `"1" is listed twice`},
		{"half", "number", `"half" is not a number`},
		{".5", "number", `".5" is not a number`},
		{"5.", "number", `"5." is not a number`},
		{"+1", "number", `"+1" is not a number`},
		{"01", "number", `"01" is not a number`},
		{"NaN", "number", `"NaN" is not a number`},
		{"Inf", "number", `"Inf" is not a number`},
		{"-Infinity", "number", `"-Infinity" is not a number`},
		{"0x1p4", "number", `"0x1p4" is not a number`},
		{"1e999", "number", `"1e999" is not a number`},
		{"true", "number", `"true" is not a number`},
		{"null", "number", `"null" is not a number`},
		{`"1"`, "number", `"\"1\"" is not a number`},
		{"[1]", "number", `"[1]" is not a number`},
	} {
		got, reason := parseEnumDirective(c.args, c.base)
		if got != nil || reason != c.reason {
			t.Errorf("parseEnumDirective(%q, %s) = %q, %q, want it refused: %s", c.args, c.base, got, reason, c.reason)
		}
	}
}

var (
	schemaTypeRe   = regexp.MustCompile(`^(|string|integer|number|boolean|object|array)$`)
	schemaFormatRe = regexp.MustCompile(`^([a-z][a-z0-9-]{0,31})?$`)
)

// FuzzSchemaDirective checks the reader of //dovela:schema: it never panics,
// and what it accepts is one of the seven types with a format that is a short
// plain name, so nothing of the comment reaches the document but those words.
func FuzzSchemaDirective(f *testing.F) {
	for _, s := range []string{
		"string", "string format=decimal", "integer format=int64 nullable", "any", "any nullable", "object", "array nullable",
		"", "text", "string format=<b>", "string format=", "boolean format=x", "string nullable nullable", "string\x00format=a",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, args string) {
		s, ok := parseSchemaDirective(args)
		if !ok {
			if !isZeroSchema(s) {
				t.Fatalf("parseSchemaDirective(%q) refused it with a value: %+v", args, s)
			}
			return
		}
		if !schemaTypeRe.MatchString(s.Type) || !schemaFormatRe.MatchString(s.Format) {
			t.Fatalf("parseSchemaDirective(%q) = %+v", args, s)
		}
		if s.Format != "" && s.Type != "string" && s.Type != "integer" && s.Type != "number" {
			t.Fatalf("parseSchemaDirective(%q): a format on %q", args, s.Type)
		}
		if s.Type == "" && s.Nullable {
			t.Fatalf("parseSchemaDirective(%q): any is nullable", args)
		}
		// Nothing else is set, and the same words in their plain form read
		// the same.
		plain := s.Type
		if plain == "" {
			plain = "any"
		}
		if s.Format != "" {
			plain += " format=" + s.Format
		}
		if s.Nullable {
			plain += " nullable"
		}
		again, ok := parseSchemaDirective(plain)
		if !ok || again.Type != s.Type || again.Format != s.Format || again.Nullable != s.Nullable {
			t.Fatalf("parseSchemaDirective(%q) = %+v, %v, want %+v", plain, again, ok, s)
		}
		want := model.Schema{Type: s.Type, Format: s.Format, Nullable: s.Nullable}
		if a, b := jsonText(t, s), jsonText(t, want); a != b {
			t.Fatalf("parseSchemaDirective(%q) set more than the type, the format and nullable: %s", args, a)
		}
	})
}

func isZeroSchema(s model.Schema) bool {
	b, err := json.Marshal(s)
	return err == nil && string(b) == "{}"
}

func jsonText(t *testing.T, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// FuzzEnumDirective checks the reader of //dovela:enum: it never panics, and
// what it accepts is a bounded list of distinct, printable values that are of
// the type of the schema.
func FuzzEnumDirective(f *testing.F) {
	for _, c := range []struct {
		args string
		base uint8
	}{
		{"a b c", 0}, {"1 2 3", 1}, {"0.5 1e3", 2}, {"", 0}, {"a a", 0}, {"1.5", 1}, {"NaN", 2}, {"<b> \"x\"", 0},
		{"a\x00b", 0}, {strings.Repeat("v ", 101), 0}, {strings.Repeat("v", 101), 0}, {"18446744073709551615", 1}, {"-0", 2},
	} {
		f.Add(c.args, c.base)
	}
	f.Fuzz(func(t *testing.T, args string, kind uint8) {
		base := []string{"string", "integer", "number"}[kind%3]
		values, reason := parseEnumDirective(args, base)
		if reason != "" {
			if values != nil {
				t.Fatalf("parseEnumDirective(%q, %s) refused it with values: %q", args, base, values)
			}
			if len(reason) > 250 || !utf8.ValidString(reason) {
				t.Fatalf("parseEnumDirective(%q, %s): reason %q", args, base, reason)
			}
			return
		}
		if len(values) == 0 || len(values) > maxEnumValues {
			t.Fatalf("parseEnumDirective(%q, %s): %d values", args, base, len(values))
		}
		seen := map[string]bool{}
		for _, v := range values {
			if v == "" || len(v) > maxEnumValue || seen[v] || !utf8.ValidString(v) {
				t.Fatalf("parseEnumDirective(%q, %s): value %q", args, base, v)
			}
			seen[v] = true
			for _, r := range v {
				if !unicode.IsPrint(r) || unicode.IsSpace(r) {
					t.Fatalf("parseEnumDirective(%q, %s): value %q has a character that is not shown", args, base, v)
				}
			}
			if base == "string" {
				continue
			}
			// A number of the document: JSON reads it as one, and as the
			// same one.
			var n json.Number
			d := json.NewDecoder(strings.NewReader(v))
			d.UseNumber()
			if err := d.Decode(&n); err != nil || n.String() != v {
				t.Fatalf("parseEnumDirective(%q, %s): %q is not a JSON number: %v", args, base, v, err)
			}
			if base == "integer" && strings.ContainsAny(v, ".eE") {
				t.Fatalf("parseEnumDirective(%q, %s): %q is not an integer", args, base, v)
			}
		}
		// The values are the fields of the arguments, in their order.
		if !slices.Equal(values, strings.Fields(args)) {
			t.Fatalf("parseEnumDirective(%q, %s) = %q", args, base, values)
		}
	})
}
