package openapi_test

import (
	"encoding/json"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
)

// The schemas that //dovela:schema and //dovela:enum declare are written as
// JSON Schema, and the text of a value is data wherever it is: the document
// is JSON, served as JSON, and each value reads back as it was written.
func TestOpenAPIDeclaredSchemas(t *testing.T) {
	for _, c := range []struct {
		name   string
		schema model.Schema
		want   string
	}{
		{"string", model.Schema{Type: "string", Format: "decimal"}, `{"type":"string","format":"decimal"}`},
		{"nullable", model.Schema{Type: "integer", Format: "int32", Nullable: true}, `{"type":["integer","null"],"format":"int32"}`},
		{"boolean", model.Schema{Type: "boolean"}, `{"type":"boolean"}`},
		{"object", model.Schema{Type: "object"}, `{"type":"object","properties":{}}`},
		// What //dovela:schema object declares: an object with any members.
		{"declared object", model.Schema{Type: "object", AdditionalProperties: &model.Schema{}}, `{"type":"object","additionalProperties":{}}`},
		{"nullable declared object", model.Schema{Type: "object", AdditionalProperties: &model.Schema{}, Nullable: true}, `{"type":["object","null"],"additionalProperties":{}}`},
		{"array", model.Schema{Type: "array"}, `{"type":"array"}`},
		// A list or a map that can be null (schemas.responseNullable too).
		{"nullable array", model.Schema{Type: "array", Nullable: true}, `{"type":["array","null"]}`},
		{"nullable object", model.Schema{Type: "object", Nullable: true}, `{"type":["object","null"],"properties":{}}`},
		{"any", model.Schema{Description: "Any JSON value."}, `{"description":"Any JSON value."}`},
		{"values of a string", model.Schema{Type: "string", Enum: []string{"b", "a"}}, `{"type":"string","enum":["b","a"]}`},
		{"values of an integer", model.Schema{Type: "integer", Enum: []string{"3", "-1", "18446744073709551615"}}, `{"type":"integer","enum":[3,-1,18446744073709551615]}`},
		{"values of a number", model.Schema{Type: "number", Enum: []string{"0.5", "1e3", "-0"}}, `{"type":"number","enum":[0.5,1000,-0]}`},
		{"values of a nullable string", model.Schema{Type: "string", Nullable: true, Enum: []string{"a"}}, `{"type":["string","null"],"enum":["a",null]}`},
		{"odd values", model.Schema{Type: "string", Enum: []string{`</script><script>alert(1)</script>`, `a"b`, `a\b`, "ñandú", `","x":"`}},
			`{"type":"string","enum":["\u003c/script\u003e\u003cscript\u003ealert(1)\u003c/script\u003e","a\"b","a\\b","ñandú","\",\"x\":\""]}`},
	} {
		got, err := json.Marshal(openapi.Schema(&c.schema))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
		// In a document, the values read back as they were written.
		m := describing(nil)
		m.Schemas = append(m.Schemas, model.Schema{Name: "Value", Type: c.schema.Type, Format: c.schema.Format, Nullable: c.schema.Nullable, Enum: c.schema.Enum, AdditionalProperties: c.schema.AdditionalProperties})
		raw, err := openapi.Generate(m)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Components struct {
				Schemas map[string]struct {
					Enum                 []any            `json:"enum"`
					AdditionalProperties *json.RawMessage `json:"additionalProperties"`
				} `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		value, ok := doc.Components.Schemas["Value"]
		if !ok || len(doc.Components.Schemas) != 3 { // Book, Value and the problem
			t.Fatalf("%s: components %v", c.name, doc.Components.Schemas)
		}
		if declared := c.schema.AdditionalProperties != nil; declared != (value.AdditionalProperties != nil) || declared && string(*value.AdditionalProperties) != "{}" {
			t.Errorf("%s: the members of the component: %v", c.name, value.AdditionalProperties)
		}
		if c.schema.Type == "string" && !c.schema.Nullable {
			if len(value.Enum) != len(c.schema.Enum) {
				t.Fatalf("%s: values %v", c.name, value.Enum)
			}
			for i, v := range value.Enum {
				if v != c.schema.Enum[i] {
					t.Errorf("%s: value %d is %q, want %q", c.name, i, v, c.schema.Enum[i])
				}
			}
		}
	}
}
