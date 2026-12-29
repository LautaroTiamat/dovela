package codegen_test

import (
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// TestRawJSONIsAnyValue: a json.RawMessage is any JSON value in the documents,
// with every version of Go. Since Go 1.27 the name is an alias of
// jsontext.Value, a type that encodes itself, which was documented as a
// string: the document of an application depended on the Go that built it.
func TestRawJSONIsAnyValue(t *testing.T) {
	f := testmod.Base()
	f["internal/rest/raw.go"] = tick(`package rest

import (
	"context"
	"encoding/json"
)

// Doc holds raw values.
type Doc struct {
	// Any value.
	Any json.RawMessage ~json:"any"~
	// Ptr may be absent.
	Ptr *json.RawMessage ~json:"ptr,omitempty"~
	// List of values.
	List []json.RawMessage ~json:"list"~
	// Map of values.
	Map map[string]json.RawMessage ~json:"map"~
	// Req is required.
	Req json.RawMessage ~json:"req" validate:"required"~
	// N is a number.
	N json.Number ~json:"n"~
}

// DocInput is an input.
type DocInput struct {
	// Body is the document.
	Body Doc ~body:""~
}

// PutDoc stores a document.
//
//dovela:route POST /docs
func (h *NoteHandler) PutDoc(ctx context.Context, in DocInput) (Doc, error) { return in.Body, nil }

// RawInput is an input.
type RawInput struct {
	// Body is anything.
	Body json.RawMessage ~body:""~
}

// PutRaw stores anything.
//
//dovela:route POST /raw
func (h *NoteHandler) PutRaw(ctx context.Context, in RawInput) (json.RawMessage, error) {
	return in.Body, nil
}
`)
	_, m, files := analyzed(t, f)
	spec := files[codegen.OpenAPIFile]
	for _, want := range []string{
		`      "Doc": {
        "type": "object",
        "description": "Holds raw values.",
        "properties": {
          "any": {
            "description": "Any value."
          },
          "ptr": {
            "description": "Ptr may be absent."
          },
          "list": {
            "type": "array",
            "description": "List of values.",
            "items": {
              "description": "Any JSON value."
            }
          },
          "map": {
            "type": "object",
            "description": "Map of values.",
            "additionalProperties": {
              "description": "Any JSON value."
            }
          },
          "req": {
            "description": "Req is required."
          },
          "n": {
            "type": "number",
            "description": "N is a number."
          }
        },
        "required": [
          "req"
        ]
      },
`,
		// The body and the answer of POST /raw.
		`        "requestBody": {
          "required": true,
          "content": {
            "application/json": {
              "schema": {
                "description": "Any JSON value."
              }
            }
          }
        },
        "responses": {
          "200": {
            "description": "Success: stores anything.",
            "content": {
              "application/json": {
                "schema": {
                  "description": "Any JSON value."
                }
              }
            }
          },
`,
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("the document lacks:\n%s\nin:\n%s", want, spec)
		}
	}
	// The name in the manifest is the one that the application wrote.
	for _, p := range schemaNamed(t, m, "Doc").Properties {
		if p.Name == "any" && (p.Schema.Type != "" || p.Schema.GoType != "json.RawMessage") {
			t.Errorf("any: %+v", p.Schema)
		}
	}
}
