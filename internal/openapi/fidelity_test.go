package openapi_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/openapi"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

const shapes = `package rest

import "context"

// Color is a color.
type Color string

// The colors.
const (
	Red  Color = "red"
	Blue Color = "blue"
)

// Base is embedded by pointer.
type Base struct {
	// ID identifies the shape.
	ID string ` + "`json:\"id\" validate:\"required\"`" + `
}

// Shape is a body whose JSON differs from its Go structure.
type Shape struct {
	*Base
	// C is an optional color.
	C *Color ` + "`json:\"c,omitempty\"`" + `
	// Tags label the shape.
	Tags map[string]string ` + "`json:\"tags\" validate:\"min=1,max=3\"`" + `
}

// ShapeInput is the input of PutShape.
type ShapeInput struct {
	// Body is the shape.
	Body Shape ` + "`body:\"\"`" + `
}

// PutShape stores a shape.
//
//dovela:route POST /shapes
func (h *NoteHandler) PutShape(ctx context.Context, in ShapeInput) error { return nil }
`

// The schema describes the JSON that encoding/json reads and writes.
func TestSchemaMatchesJSON(t *testing.T) {
	f := testmod.Base()
	f["internal/rest/shapes.go"] = shapes
	res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, f), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error {
			t.Fatalf("unexpected diagnostic: %s", d)
		}
	}
	out, err := openapi.Generate(res.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]map[string]any
				Required   []string
			}
		}
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	shape, ok := doc.Components.Schemas["Shape"]
	if !ok {
		t.Fatalf("Shape schema missing: %s", out)
	}
	if _, ok := shape.Properties["id"]; !ok {
		t.Errorf("the embedded *Base is not flattened: %v", shape.Properties)
	}
	if _, ok := shape.Properties["Base"]; ok {
		t.Error("the embedded *Base appears as a property")
	}
	if slices.Contains(shape.Required, "id") {
		t.Error("a field of an embedded pointer is required, but a nil pointer omits it")
	}
	if enum, ok := shape.Properties["c"]["enum"].([]any); !ok || !slices.Contains(enum, any(nil)) {
		t.Errorf("a nullable enum must allow null: %v", shape.Properties["c"])
	}
	tags := shape.Properties["tags"]
	if tags["minProperties"] != 1.0 || tags["maxProperties"] != 3.0 || tags["minItems"] != nil {
		t.Errorf("map size rules: %v", tags)
	}
}
