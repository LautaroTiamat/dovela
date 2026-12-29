package analyzer_test

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// Methods of the types of these tests.
func marshalText(typ string) string {
	return "\n// MarshalText encodes it.\nfunc (x " + typ + ") MarshalText() ([]byte, error) { return nil, nil }\n"
}

func marshalJSON(typ string) string {
	return "\n// MarshalJSON encodes it.\nfunc (x " + typ + ") MarshalJSON() ([]byte, error) { return nil, nil }\n"
}

// typed is the test application with the declarations given, and a handler
// Export that returns Out: a struct whose field v has the type and the tags
// given.
func typed(decls, fieldType, tags string) testmod.Files {
	return withRest("", decls+"\n// Out is the output.\ntype Out struct {\n\t// V is the value.\n\tV "+fieldType+" `json:\"v\""+tags+"`\n}\n\n"+
		exportHandler("", "Out", "return Out{}, nil"))
}

var (
	typeDirectiveLine = regexp.MustCompile(`(?m)^[\t ]*//dovela:(schema|enum|noenum)\b.*\n`)
	enumDirectiveLine = regexp.MustCompile(`(?m)^[\t ]*//dovela:(enum|noenum)\b.*\n`)
)

// withoutTypeDirectives is f without the directives of types.
func withoutTypeDirectives(f testmod.Files) testmod.Files { return without(f, typeDirectiveLine) }

// without is f without the lines that match.
func without(f testmod.Files, lines *regexp.Regexp) testmod.Files {
	c := f.Clone()
	for name, text := range c {
		c[name] = lines.ReplaceAllString(text, "")
	}
	return c
}

// component returns the component of m called name, or nil.
func component(m *model.Manifest, name string) *model.Schema {
	for i := range m.Schemas {
		if m.Schemas[i].Name == name {
			return &m.Schemas[i]
		}
	}
	return nil
}

// valueSchema is the schema of the field v of Out.
func valueSchema(t *testing.T, m *model.Manifest) model.Schema {
	t.Helper()
	out := component(m, "Out")
	if out == nil || len(out.Properties) != 1 || out.Properties[0].Name != "v" {
		t.Fatalf("Out: %+v", out)
	}
	return out.Properties[0].Schema
}

func schemasJSON(t *testing.T, m *model.Manifest) string {
	t.Helper()
	b, err := json.Marshal(m.Schemas)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// //dovela:schema declares what a type that encodes itself writes. A struct
// stays a component with the name it had, any other type stays inline.
func TestSchemaDirective(t *testing.T) {
	t.Parallel()
	amount := func(directive string) string {
		return "// Amount is an amount of money.\n//\n" + directive + "\ntype Amount struct{ cents int64 }\n" + marshalJSON("Amount")
	}
	for _, c := range []struct {
		name  string
		files testmod.Files
		// The component Amount, or the inline schema of the field when
		// inline is set.
		want   model.Schema
		inline bool
	}{
		{"string", typed(amount("//dovela:schema string"), "Amount", ""), model.Schema{Type: "string"}, false},
		{"string with a format", typed(amount("//dovela:schema string format=decimal"), "Amount", ""), model.Schema{Type: "string", Format: "decimal"}, false},
		{"integer", typed(amount("//dovela:schema integer format=int64"), "Amount", ""), model.Schema{Type: "integer", Format: "int64"}, false},
		{"number", typed(amount("//dovela:schema number format=double"), "Amount", ""), model.Schema{Type: "number", Format: "double"}, false},
		{"boolean", typed(amount("//dovela:schema boolean"), "Amount", ""), model.Schema{Type: "boolean"}, false},
		{"object", typed(amount("//dovela:schema object"), "Amount", ""), model.Schema{Type: "object"}, false},
		{"array", typed(amount("//dovela:schema array"), "Amount", ""), model.Schema{Type: "array"}, false},
		{"any", typed(amount("//dovela:schema any"), "Amount", ""), model.Schema{}, false},
		{"nullable", typed(amount("//dovela:schema string nullable"), "Amount", ""), model.Schema{Type: "string", Nullable: true}, false},
		{"nullable first", typed(amount("//dovela:schema integer nullable format=int32"), "Amount", ""), model.Schema{Type: "integer", Format: "int32", Nullable: true}, false},
		{"longest format", typed(amount("//dovela:schema string format=a"+strings.Repeat("-9", 15)+"z"), "Amount", ""), model.Schema{Type: "string", Format: "a" + strings.Repeat("-9", 15) + "z"}, false},
		{"spaces", typed(amount("//dovela:schema   string \t format=decimal  "), "Amount", ""), model.Schema{Type: "string", Format: "decimal"}, false},
		{"pointer receiver", typed("// Amount is an amount of money.\n//\n//dovela:schema string\ntype Amount struct{ cents int64 }\n"+marshalText("*Amount"), "Amount", ""), model.Schema{Type: "string"}, false},
		{"promoted method", typed("type inner struct{}\n"+marshalText("inner")+"\n// Amount is an amount of money.\n//\n//dovela:schema string\ntype Amount struct{ inner }\n", "Amount", ""), model.Schema{Type: "string"}, false},
		{"declaration in a group", typed("type (\n\t// Amount is an amount of money.\n\t//\n\t//dovela:schema string\n\tAmount struct{ cents int64 }\n\n\t// Other is another type.\n\tOther struct{}\n)\n"+marshalJSON("Amount"), "Amount", ""), model.Schema{Type: "string"}, false},
		{"not a struct", typed("// Amount is an amount of money.\n//\n//dovela:schema string format=decimal\ntype Amount int64\n"+marshalText("Amount"), "Amount", ""),
			model.Schema{Type: "string", Format: "decimal", Description: "V is the value.", GoType: "rest.Amount"}, true},
		{"a list", typed("// Amount is an amount of money.\n//\n//dovela:schema object\ntype Amount []int\n"+marshalJSON("Amount"), "Amount", ""),
			model.Schema{Type: "object", Description: "V is the value.", GoType: "rest.Amount"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, c.files)
			onlyRules(t, res)
			v := valueSchema(t, res.Manifest)
			if c.inline {
				if got, want := asText(t, v), asText(t, c.want); got != want {
					t.Errorf("the field: %s, want %s", got, want)
				}
				if component(res.Manifest, "Amount") != nil {
					t.Error("a type that is not a struct became a component")
				}
				return
			}
			if v.Ref != "Amount" || v.Type != "" || v.Nullable {
				t.Errorf("the field: %+v", v)
			}
			want := c.want
			want.Name, want.GoType, want.Description = "Amount", "rest.Amount", "Is an amount of money."
			if got := component(res.Manifest, "Amount"); got == nil || asText(t, *got) != asText(t, want) {
				t.Errorf("the component: %s, want %s", asText(t, got), asText(t, want))
			}
		})
	}
}

func asText(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// More of what the directive decides, and what it leaves alone.
func TestSchemaDirectiveDetails(t *testing.T) {
	t.Parallel()
	const amount = "// Amount is an amount of money.\n//\n//dovela:schema string format=decimal\ntype Amount struct{ cents int64 }\n"
	t.Run("any without a description", func(t *testing.T) {
		t.Parallel()
		res := run(t, typed("//dovela:schema any\ntype Amount struct{ cents int64 }\n"+marshalJSON("Amount"), "Amount", ""))
		onlyRules(t, res, "DOV600")
		if got := component(res.Manifest, "Amount"); got == nil || got.Type != "" || got.Description != "Any JSON value." {
			t.Errorf("%+v", got)
		}
	})
	t.Run("pointer", func(t *testing.T) {
		t.Parallel()
		res := run(t, typed(amount+marshalText("Amount"), "*Amount", ""))
		onlyRules(t, res)
		if v := valueSchema(t, res.Manifest); v.Ref != "Amount" || !v.Nullable {
			t.Errorf("%+v", v)
		}
		if got := component(res.Manifest, "Amount"); got == nil || got.Type != "string" || got.Nullable {
			t.Errorf("%+v", got)
		}
	})
	t.Run("list", func(t *testing.T) {
		t.Parallel()
		res := run(t, typed(amount+marshalText("Amount"), "[]Amount", ""))
		onlyRules(t, res)
		if v := valueSchema(t, res.Manifest); v.Type != "array" || v.Items == nil || v.Items.Ref != "Amount" {
			t.Errorf("%+v", v)
		}
	})
	t.Run("generic", func(t *testing.T) {
		t.Parallel()
		res := run(t, typed("// Opt is a value that may be missing.\n//\n//dovela:schema any\ntype Opt[T any] struct{ v T }\n\n"+
			"// MarshalJSON encodes it.\nfunc (o Opt[T]) MarshalJSON() ([]byte, error) { return nil, nil }\n\n// Both has two of them.\ntype Both struct {\n\t// A is one.\n\tA Opt[int] `json:\"a\"`\n\t// B is another.\n\tB Opt[string] `json:\"b\"`\n}\n", "Both", ""))
		onlyRules(t, res)
		for _, name := range []string{"OptOfInt", "OptOfString"} {
			if got := component(res.Manifest, name); got == nil || got.Type != "" || len(got.Properties) != 0 || got.Description != "Is a value that may be missing." {
				t.Errorf("%s: %+v", name, got)
			}
		}
	})
	t.Run("the components it used are gone", func(t *testing.T) {
		t.Parallel()
		decls := "// Part is a part.\ntype Part struct {\n\t// N is a number.\n\tN int `json:\"n\"`\n}\n\n" +
			"// Amount is an amount of money.\n//\n//dovela:schema string\ntype Amount struct {\n\t// Part of it.\n\tPart Part `json:\"part\"`\n}\n" + marshalJSON("Amount")
		res := run(t, typed(decls, "Amount", ""))
		onlyRules(t, res)
		if got := component(res.Manifest, "Amount"); got == nil || got.Type != "string" || len(got.Properties) != 0 {
			t.Errorf("%+v", got)
		}
		if component(res.Manifest, "Part") != nil {
			t.Error("a type that is no longer in the document is a component")
		}
		before := run(t, withoutTypeDirectives(typed(decls, "Amount", "")))
		if got := component(before.Manifest, "Amount"); got == nil || got.Type != "object" || len(got.Properties) != 1 || component(before.Manifest, "Part") == nil {
			t.Errorf("without the directive: %+v", got)
		}
	})
	// A field of the type converts the text of its tags as the declared
	// type, and takes only the rules of that type. (A struct is a component,
	// and a documented field that refers to a component keeps the reference
	// alone, as it always did.)
	for _, c := range []struct {
		name, directive, underlying, tags string
		check                             func(model.Schema) bool
	}{
		{"example of a string", "string format=decimal", "int64", ` example:"12.50" default:"0.00"`, func(s model.Schema) bool { return s.Example == "12.50" && s.Default == "0.00" }},
		{"example of an integer", "integer", "int64", ` example:"1250"`, func(s model.Schema) bool { return s.Example == float64(1250) }},
		{"example of a number", "number", "int64", ` example:"12.5"`, func(s model.Schema) bool { return s.Example == 12.5 }},
		{"example of a boolean", "boolean", "int64", ` example:"true"`, func(s model.Schema) bool { return s.Example == true }},
		{"example of an object", "object", "int64", ` example:"{\"a\":1}"`, func(s model.Schema) bool { m, ok := s.Example.(map[string]any); return ok && m["a"] == float64(1) }},
		{"example that does not fit", "integer", "int64", ` example:"many"`, func(s model.Schema) bool { return s.Example == "many" }},
		{"example that is not a number of JSON", "number", "int64", ` example:"NaN" default:"-Inf"`, func(s model.Schema) bool { return s.Example == "NaN" && s.Default == "-Inf" }},
		{"number rules on a string", "string", "int", ` validate:"min=1,max=5"`, func(s model.Schema) bool {
			return s.Type == "string" && s.Minimum == nil && s.Maximum == nil && s.MinLength == nil && s.MaxLength == nil
		}},
		{"string rules on a string", "string", "string", ` validate:"min=3,max=9,pattern=^a"`, func(s model.Schema) bool {
			return s.MinLength != nil && *s.MinLength == 3 && s.MaxLength != nil && *s.MaxLength == 9 && s.Pattern == "^a"
		}},
		{"string rules on a number", "integer", "string", ` validate:"min=3,email"`, func(s model.Schema) bool {
			return s.Type == "integer" && s.MinLength == nil && s.Minimum == nil && s.Format == ""
		}},
		{"number rules on a number", "number", "int", ` validate:"min=1,max=5"`, func(s model.Schema) bool {
			return s.Minimum != nil && *s.Minimum == 1 && s.Maximum != nil && *s.Maximum == 5
		}},
		{"list rules on a string", "string", "[]int", ` validate:"min=1"`, func(s model.Schema) bool { return s.MinItems == nil && s.MinLength == nil }},
		{"list rules on an array", "array", "[]int", ` validate:"min=1"`, func(s model.Schema) bool { return s.MinItems != nil && *s.MinItems == 1 }},
		{"oneof on another type", "object", "string", ` validate:"oneof=a b"`, func(s model.Schema) bool { return s.Enum == nil }},
		{"oneof on the same type", "string", "string", ` validate:"oneof=a b"`, func(s model.Schema) bool { return slices.Equal(s.Enum, []string{"a", "b"}) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, typed("// Value is a value.\n//\n//dovela:schema "+c.directive+"\ntype Value "+c.underlying+"\n"+marshalJSON("Value"), "Value", c.tags))
			onlyRules(t, res)
			// Through the manifest as the tools read it.
			raw, err := json.Marshal(valueSchema(t, res.Manifest))
			if err != nil {
				t.Fatal(err)
			}
			var s model.Schema
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Fatal(err)
			}
			if !c.check(s) {
				t.Errorf("the field: %s", raw)
			}
		})
	}
}

// DOV142 reports, as a warning, every //dovela:schema that cannot be used,
// and the schemas are then the ones of the same program without it.
func TestSchemaDirectiveRules(t *testing.T) {
	t.Parallel()
	amount := func(directives, methods string) testmod.Files {
		return typed("// Amount is an amount of money.\n//\n"+directives+"type Amount struct{ cents int64 }\n"+methods, "Amount", "")
	}
	invalid := func(args string) string {
		return `invalid //dovela:schema "` + args + `" on Amount, which is ignored`
	}
	const (
		typeHint  = "write //dovela:schema TYPE [format=NAME] [nullable], with TYPE one of string, integer, number, boolean, object, array, any"
		noMarshal = "//dovela:schema on Amount is ignored: the type has no MarshalJSON or MarshalText method, so encoding/json writes it from its Go definition"
		misplaced = "//dovela:schema does nothing here: it belongs in the doc comment of a type declaration"
	)
	mj := marshalJSON("Amount")
	for _, c := range []struct {
		name  string
		files testmod.Files
		want  string
		hint  string
	}{
		{"no arguments", amount("//dovela:schema\n", mj), invalid(""), typeHint},
		{"unknown type", amount("//dovela:schema text\n", mj), invalid("text"), typeHint},
		{"type in upper case", amount("//dovela:schema String\n", mj), invalid("String"), typeHint},
		{"two types", amount("//dovela:schema string integer\n", mj), invalid("string integer"), typeHint},
		{"unknown token", amount("//dovela:schema string optional\n", mj), invalid("string optional"), typeHint},
		{"nullable twice", amount("//dovela:schema string nullable nullable\n", mj), invalid("string nullable nullable"), typeHint},
		{"format twice", amount("//dovela:schema string format=a format=b\n", mj), invalid("string format=a format=b"), typeHint},
		{"format without a name", amount("//dovela:schema string format=\n", mj), invalid("string format="), typeHint},
		{"format in upper case", amount("//dovela:schema string format=Decimal\n", mj), invalid("string format=Decimal"), typeHint},
		{"format with markup", amount("//dovela:schema string format=<b>\n", mj), invalid("string format=<b>"), typeHint},
		{"format that starts with a digit", amount("//dovela:schema string format=9a\n", mj), invalid("string format=9a"), typeHint},
		{"format too long", amount("//dovela:schema string format="+strings.Repeat("a", 33)+"\n", mj), invalid("string format=" + strings.Repeat("a", 33)), typeHint},
		{"format of a boolean", amount("//dovela:schema boolean format=x\n", mj), invalid("boolean format=x"), typeHint},
		{"format of an object", amount("//dovela:schema object format=x\n", mj), invalid("object format=x"), typeHint},
		{"format of an array", amount("//dovela:schema array format=x\n", mj), invalid("array format=x"), typeHint},
		{"format of any", amount("//dovela:schema any format=x\n", mj), invalid("any format=x"), typeHint},
		{"any nullable", amount("//dovela:schema any nullable\n", mj), invalid("any nullable"), typeHint},
		{"type after the options", amount("//dovela:schema nullable string\n", mj), invalid("nullable string"), typeHint},
		{"four tokens", amount("//dovela:schema string format=a nullable x\n", mj), invalid("string format=a nullable x"), typeHint},
		{"no method", amount("//dovela:schema string\n", ""), noMarshal, "the directive describes what a type that encodes itself writes"},
		{"only decodes itself", amount("//dovela:schema string\n", "\n// UnmarshalJSON decodes it.\nfunc (x *Amount) UnmarshalJSON([]byte) error { return nil }\n\n// UnmarshalText decodes it.\nfunc (x *Amount) UnmarshalText([]byte) error { return nil }\n"), noMarshal, ""},
		{"a field called MarshalJSON", typed("// Amount is an amount of money.\n//\n//dovela:schema string\ntype Amount struct{ MarshalJSON int }\n", "Amount", ""), noMarshal, ""},
		{"twice", amount("//dovela:schema string\n//dovela:schema integer\n", mj), "//dovela:schema is declared twice on Amount; both are ignored", "declare it once"},
		{"on a field", typed("// Amount is an amount of money.\ntype Amount struct {\n\t//dovela:schema string\n\tcents int64\n}\n"+mj, "Amount", ""), misplaced, ""},
		{"on a variable", amount("", mj+"\n//dovela:schema string\nvar zero Amount\n"), misplaced, ""},
		{"on a statement", amount("", mj+"\nfunc helper() int {\n\t//dovela:schema string\n\treturn 1\n}\n"), misplaced, ""},
		{"on a group of types", typed("//dovela:schema string\ntype (\n\t// Amount is an amount of money.\n\tAmount struct{ cents int64 }\n\n\t// Other is another type.\n\tOther struct{}\n)\n"+mj, "Amount", ""), misplaced, ""},
		{"on an alias", amount("", mj+"\n// Price is another name.\n//\n//dovela:schema string\ntype Price = Amount\n"), misplaced, ""},
		{"after the declaration", amount("", mj+"\n//dovela:schema string\n"), misplaced, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, c.files)
			onlyRules(t, res, "DOV142")
			found := diagnosticsOf(res, "DOV142")
			if len(found) != 1 || found[0].Message != c.want || found[0].Severity != analyzer.Warning || found[0].Hint != c.hint && c.hint != "" {
				t.Fatalf("DOV142: %v, want the warning %q", found, c.want)
			}
			if found[0].Pos.Filename != "internal/rest/extra.go" || found[0].Pos.Line == 0 {
				t.Errorf("position %s", found[0].Pos)
			}
			before := run(t, withoutTypeDirectives(c.files))
			onlyRules(t, before)
			if got, want := schemasJSON(t, res.Manifest), schemasJSON(t, before.Manifest); got != want {
				t.Errorf("a directive that is ignored changed the schemas:\n%s\n%s", got, want)
			}
		})
	}
}

// In the doc comment of a function the three names are errors, as every
// unknown directive there always was.
func TestTypeDirectivesOnFunctions(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"schema string", "enum a b", "noenum"} {
		res := run(t, exporting("//dovela:"+name+"\n"))
		onlyRules(t, res, "DOV142")
		found := diagnosticsOf(res, "DOV142")
		directive, _, _ := strings.Cut(name, " ")
		if len(found) != 1 || found[0].Severity != analyzer.Error || found[0].Message != "//dovela:"+directive+" belongs in the doc comment of a type declaration" {
			t.Errorf("%s: %v", name, found)
		}
	}
}

// A wrong directive is reported once, also on a type that no endpoint uses,
// and with every type that does use it.
func TestTypeDirectivesReportedOnce(t *testing.T) {
	t.Parallel()
	unused := withRest("", "// Unused is in no endpoint.\n//\n//dovela:schema text\ntype Unused struct{}\n\n// Kind is in none either.\n//\n//dovela:enum\ntype Kind string\n")
	res := run(t, unused)
	onlyRules(t, res, "DOV142")
	if got := diagnostics(res, "DOV142"); !slices.Equal(got, []string{
		`warning: invalid //dovela:schema "text" on Unused, which is ignored`,
		"warning: //dovela:enum on Kind is ignored: the type has no exported constants",
	}) {
		t.Errorf("%q", got)
	}
	used := typed("// Amount is an amount of money.\n//\n//dovela:schema text\ntype Amount struct{ cents int64 }\n"+marshalJSON("Amount")+
		"\n// More has more of them.\ntype More struct {\n\t// A is one.\n\tA Amount `json:\"a\"`\n\t// B is another.\n\tB *Amount `json:\"b\"`\n\t// C is a list.\n\tC []Amount `json:\"c\"`\n}\n", "More", "")
	res = run(t, used)
	if got := diagnostics(res, "DOV142"); len(got) != 1 {
		t.Errorf("%q", got)
	}
	// Neither of the three is an unknown directive any more.
	if got := diagnostics(res, "DOV100"); len(got) != 0 {
		t.Errorf("%q", got)
	}
}

// The values of a type in the documentation: the constants of the default
// rule, which is the one it was, and what the two directives change.
func TestEnumDirectives(t *testing.T) {
	t.Parallel()
	const (
		colors = "\n// The colors.\nconst (\n\tRed Color = \"red\"\n\tBlue Color = \"blue\"\n)\n"
		levels = "\n// The levels.\nconst (\n\tLow Level = 1\n\tMid Level = 5\n\tHigh Level = 10\n)\n"
	)
	text := func(directives string) string {
		return "// Color is a color.\n//\n" + directives + "type Color string\n"
	}
	number := func(directives string) string { return "// Level is a level.\n//\n" + directives + "type Level int\n" }
	for _, c := range []struct {
		name, decls, field, tags string
		typ                      string
		enum                     []string
	}{
		// The default rule.
		{"string constants", text("") + colors, "Color", "", "string", []string{"blue", "red"}},
		{"one string constant", text("") + "\n// Red is red.\nconst Red Color = \"red\"\n", "Color", "", "string", []string{"red"}},
		{"integer constants", number("") + levels, "Level", "", "integer", []string{"1", "10", "5"}},
		{"one integer constant", number("") + "\n// Max is the limit.\nconst Max Level = 1000\n", "Level", "", "integer", nil},
		{"no constants", text(""), "Color", "", "string", nil},
		{"unexported constants", text("") + "\nconst red Color = \"red\"\n\nvar _ = red\n", "Color", "", "string", nil},
		{"a type that encodes itself", number("") + levels + marshalText("Level"), "Level", "", "string", nil},
		// //dovela:noenum
		{"noenum", text("//dovela:noenum\n") + colors, "Color", "", "string", nil},
		{"noenum on integers", number("//dovela:noenum\n") + levels, "Level", "", "integer", nil},
		{"noenum without constants", text("//dovela:noenum\n"), "Color", "", "string", nil},
		// //dovela:enum without values
		{"enum, one integer constant", number("//dovela:enum\n") + "\n// Max is the limit.\nconst Max Level = 1000\n", "Level", "", "integer", []string{"1000"}},
		{"enum, string constants", text("//dovela:enum\n") + colors, "Color", "", "string", []string{"blue", "red"}},
		{"enum, integer constants", number("//dovela:enum\n") + levels, "Level", "", "integer", []string{"1", "10", "5"}},
		// //dovela:enum with values
		{"values of a string", text("//dovela:enum green red amber\n") + colors, "Color", "", "string", []string{"green", "red", "amber"}},
		{"one value", text("//dovela:enum green\n"), "Color", "", "string", []string{"green"}},
		{"values of an integer", number("//dovela:enum 3 -1 2\n") + levels, "Level", "", "integer", []string{"3", "-1", "2"}},
		{"values of a number", "// Ratio is a ratio.\n//\n//dovela:enum 0.5 1 1e3 -2.25\ntype Ratio float64\n", "Ratio", "", "number", []string{"0.5", "1", "1e3", "-2.25"}},
		{"values of an enum that marshals as text", number("//dovela:enum pending paid shipped\n") + levels + marshalText("Level"), "Level", "", "string", []string{"pending", "paid", "shipped"}},
		{"values with a declared schema", number("//dovela:schema string\n//dovela:enum pending paid\n") + marshalText("Level"), "Level", "", "string", []string{"pending", "paid"}},
		{"values of a declared integer", "// Level is a level.\n//\n//dovela:enum 1 2\n//dovela:schema integer format=int32\ntype Level string\n" + marshalJSON("Level"), "Level", "", "integer", []string{"1", "2"}},
		{"odd values", text("//dovela:enum <b> a\"b a,b ñandú\n"), "Color", "", "string", []string{"<b>", `a"b`, "a,b", "ñandú"}},
		{"a hundred values", text("//dovela:enum " + scopeList(100) + "\n"), "Color", "", "string", strings.Fields(scopeList(100))},
		{"the longest value", text("//dovela:enum " + strings.Repeat("v", 100) + "\n"), "Color", "", "string", []string{strings.Repeat("v", 100)}},
		// A rule of the field still decides at the field.
		{"oneof wins", text("//dovela:enum green red\n"), "Color", ` validate:"oneof=a b"`, "string", []string{"a", "b"}},
		{"oneof wins over noenum", text("//dovela:noenum\n") + colors, "Color", ` validate:"oneof=a b"`, "string", []string{"a", "b"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			res := run(t, typed(c.decls, c.field, c.tags))
			onlyRules(t, res)
			v := valueSchema(t, res.Manifest)
			if v.Type != c.typ || !slices.Equal(v.Enum, c.enum) {
				t.Errorf("the field: type %q, values %q; want %q, %q", v.Type, v.Enum, c.typ, c.enum)
			}
		})
	}

	// On a struct with a declared schema, the values are in its component.
	t.Run("component", func(t *testing.T) {
		t.Parallel()
		res := run(t, typed("// State is a state.\n//\n//dovela:schema string\n//dovela:enum on off\ntype State struct{ on bool }\n"+marshalText("State"), "State", ""))
		onlyRules(t, res)
		if got := component(res.Manifest, "State"); got == nil || got.Type != "string" || !slices.Equal(got.Enum, []string{"on", "off"}) {
			t.Errorf("%+v", got)
		}
	})
}

// DOV142 reports, as a warning, every //dovela:enum and //dovela:noenum that
// cannot be used, and the schemas are then the ones of the same program
// without them.
func TestEnumDirectiveRules(t *testing.T) {
	t.Parallel()
	const (
		colors    = "\n// The colors.\nconst (\n\tRed Color = \"red\"\n\tBlue Color = \"blue\"\n)\n"
		listHint  = "list 1 to 100 distinct values of at most 100 bytes, separated by spaces"
		valueHint = "the values are written as they appear in JSON"
		misplaced = " does nothing here: it belongs in the doc comment of a type declaration"
	)
	text := func(directives string) string {
		return "// Color is a color.\n//\n" + directives + "type Color string\n"
	}
	number := func(directives string) string { return "// Level is a level.\n//\n" + directives + "type Level int\n" }
	ignored := func(typ, why string) string { return "invalid //dovela:enum on " + typ + ", which is ignored: " + why }
	const notAList = " is ignored: only a string or a number has a list of values"
	for _, c := range []struct {
		name, decls, field string
		want, hint         string
	}{
		{"both", text("//dovela:enum a b\n//dovela:noenum\n") + colors, "Color", "//dovela:enum and //dovela:noenum are both declared on Color; both are ignored", "keep one"},
		{"both, the other way", text("//dovela:noenum\n//dovela:enum a b\n") + colors, "Color", "//dovela:enum and //dovela:noenum are both declared on Color; both are ignored", "keep one"},
		{"enum twice", text("//dovela:enum a b\n//dovela:enum c\n") + colors, "Color", "//dovela:enum is declared twice on Color; both are ignored", "declare it once"},
		{"noenum twice", text("//dovela:noenum\n//dovela:noenum\n") + colors, "Color", "//dovela:noenum is declared twice on Color; both are ignored", "declare it once"},
		{"noenum with arguments", text("//dovela:noenum please\n") + colors, "Color", "//dovela:noenum takes no arguments; it is ignored on Color", ""},
		{"too many values", text("//dovela:enum "+scopeList(101)+"\n") + colors, "Color", ignored("Color", "it lists 101 values"), listHint},
		{"a value too long", text("//dovela:enum a "+strings.Repeat("v", 101)+"\n") + colors, "Color", ignored("Color", "a value is longer than 100 bytes"), listHint},
		{"a value twice", text("//dovela:enum a b a\n") + colors, "Color", ignored("Color", `"a" is listed twice`), listHint},
		{"a control character", text("//dovela:enum a b\x01c\n") + colors, "Color", ignored("Color", "a value has characters that cannot be shown"), listHint},
		{"text for an integer", number("//dovela:enum low high\n"), "Level", ignored("Level", `"low" is not an integer`), valueHint},
		{"a fraction for an integer", number("//dovela:enum 1 1.5\n"), "Level", ignored("Level", `"1.5" is not an integer`), valueHint},
		{"another base for an integer", number("//dovela:enum 0x10 1\n"), "Level", ignored("Level", `"0x10" is not an integer`), valueHint},
		{"a plus sign for an integer", number("//dovela:enum +1 2\n"), "Level", ignored("Level", `"+1" is not an integer`), valueHint},
		{"a leading zero for an integer", number("//dovela:enum 01 2\n"), "Level", ignored("Level", `"01" is not an integer`), valueHint},
		{"an integer too large", number("//dovela:enum 1 99999999999999999999\n"), "Level", ignored("Level", `"99999999999999999999" is not an integer`), valueHint},
		{"text for a number", "// Ratio is a ratio.\n//\n//dovela:enum 0.5 half\ntype Ratio float64\n", "Ratio", ignored("Ratio", `"half" is not a number`), valueHint},
		{"not a JSON number", "// Ratio is a ratio.\n//\n//dovela:enum .5 1\ntype Ratio float64\n", "Ratio", ignored("Ratio", `".5" is not a number`), valueHint},
		{"NaN for a number", "// Ratio is a ratio.\n//\n//dovela:enum NaN 1\ntype Ratio float64\n", "Ratio", ignored("Ratio", `"NaN" is not a number`), valueHint},
		{"a struct", "// Point is a point.\n//\n//dovela:enum a b\ntype Point struct {\n\t// X is x.\n\tX int `json:\"x\"`\n}\n", "Point", "//dovela:enum on Point" + notAList, ""},
		{"a struct that encodes itself", "// Point is a point.\n//\n//dovela:enum a b\ntype Point struct{ x int }\n" + marshalText("Point"), "Point", "//dovela:enum on Point" + notAList, ""},
		{"a boolean", "// Flag is a flag.\n//\n//dovela:enum true false\ntype Flag bool\n", "Flag", "//dovela:enum on Flag" + notAList, ""},
		{"a list", "// Tags are tags.\n//\n//dovela:enum a b\ntype Tags []string\n", "Tags", "//dovela:enum on Tags" + notAList, ""},
		{"a declared object", "// Flag is a flag.\n//\n//dovela:schema object\n//dovela:enum a b\ntype Flag string\n" + marshalJSON("Flag"), "Flag", "//dovela:enum on Flag" + notAList, ""},
		{"a declared any", "// Flag is a flag.\n//\n//dovela:schema any\n//dovela:enum a b\ntype Flag string\n" + marshalJSON("Flag"), "Flag", "//dovela:enum on Flag" + notAList, ""},
		{"constants of a type that encodes itself", number("//dovela:enum\n") + "\n// The levels.\nconst (\n\tLow Level = 1\n\tHigh Level = 2\n)\n" + marshalText("Level"), "Level",
			"//dovela:enum on Level is ignored: the type encodes itself, so its constants are not what JSON carries", "list the values as they appear in JSON: //dovela:enum a b c"},
		{"constants of a declared schema", "// Level is a level.\n//\n//dovela:schema string\n//dovela:enum\ntype Level int\n\n// Low is low.\nconst Low Level = 1\n" + marshalText("Level"), "Level",
			"//dovela:enum on Level is ignored: the type encodes itself, so its constants are not what JSON carries", ""},
		{"no constants", text("//dovela:enum\n"), "Color", "//dovela:enum on Color is ignored: the type has no exported constants", "list the values: //dovela:enum a b c"},
		{"only unexported constants", text("//dovela:enum\n") + "\nconst red Color = \"red\"\n\nvar _ = red\n", "Color", "//dovela:enum on Color is ignored: the type has no exported constants", ""},
		{"enum on a field", "// Point is a point.\ntype Point struct {\n\t// X is x.\n\t//\n\t//dovela:enum 1 2\n\tX int `json:\"x\"`\n}\n", "Point", "//dovela:enum" + misplaced, ""},
		{"noenum on a constant", text("") + "\n// Red is red.\n//\n//dovela:noenum\nconst Red Color = \"red\"\n", "Color", "//dovela:noenum" + misplaced, ""},
		{"enum on an alias", text("") + colors + "\n// Tint is another name.\n//\n//dovela:enum a b\ntype Tint = Color\n", "Color", "//dovela:enum" + misplaced, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			files := typed(c.decls, c.field, "")
			res := run(t, files)
			onlyRules(t, res, "DOV142")
			found := diagnosticsOf(res, "DOV142")
			if len(found) != 1 || found[0].Message != c.want || found[0].Severity != analyzer.Warning || found[0].Hint != c.hint && c.hint != "" {
				t.Fatalf("DOV142: %v, want the warning %q", found, c.want)
			}
			// A declared schema stays: only the values are ignored.
			before := run(t, without(files, enumDirectiveLine))
			onlyRules(t, before)
			if got, want := schemasJSON(t, res.Manifest), schemasJSON(t, before.Manifest); got != want {
				t.Errorf("a directive that is ignored changed the schemas:\n%s\n%s", got, want)
			}
		})
	}
}
