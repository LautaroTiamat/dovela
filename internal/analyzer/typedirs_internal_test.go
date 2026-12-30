package analyzer

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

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

func isZeroSchema(s model.Schema) bool {
	b, err := json.Marshal(s)
	return err == nil && string(b) == "{}"
}

// jsonText takes the part of testing.TB that it uses: the fuzzing build replaces
// the types of package testing in the files of the fuzz tests.
func jsonText(t interface {
	Helper()
	Fatal(...any)
}, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
