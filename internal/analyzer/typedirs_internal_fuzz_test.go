package analyzer

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/model"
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
