package asyncapi

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/schematest"
)

// official is the JSON Schema of AsyncAPI, nil where the test data is not
// at hand (a fuzzing binary that runs elsewhere).
var official = sync.OnceValue(func() *schematest.Schema {
	s, err := schematest.Load(officialSchema)
	if err != nil {
		return nil
	}
	return s
})

// plainTypes returns m with every schema replaced by a string: what is left
// is what this package writes by itself, from the names, the paths and the
// texts of the manifest.
func plainTypes(m *model.Manifest) *model.Manifest {
	c := *m
	c.Schemas = []model.Schema{{Name: "T", Type: "string"}}
	c.Endpoints = append([]model.Endpoint(nil), m.Endpoints...)
	for i := range c.Endpoints {
		ep := &c.Endpoints[i]
		if ep.Output != nil {
			ep.Output = &model.TypeRef{Name: "T"}
		}
		if ep.Message != nil {
			ep.Message = &model.TypeRef{Name: "T"}
		}
		ep.Params = append([]model.Param(nil), ep.Params...)
		for j := range ep.Params {
			ep.Params[j].Schema = model.Schema{Type: "string"}
		}
	}
	return &c
}

// FuzzGenerate builds the document of any manifest that the runtime accepts.
// It never fails or panics, gives the same JSON twice, keeps the structure
// that AsyncAPI asks for whatever the names and the paths are, and, with
// plain types, is valid against the official schema.
func FuzzGenerate(f *testing.F) {
	for _, name := range []string{"events", "sockets", "none"} {
		if seed, err := os.ReadFile("testdata/" + name + ".manifest.json"); err == nil {
			f.Add(seed)
		}
	}
	f.Add([]byte(`{"schema":1,"endpoints":[{"stream":true}]}`))
	f.Add([]byte(`{"schema":1,"endpoints":[{"id":"a/b~c %{d}","path":"/{x...}/{$}","stream":true,"message":{},"security":"apikey bearer","scopes":["s"],"tag":"t"}]}`))
	f.Add([]byte(`{"schema":1,"endpoints":[{"id":"a","stream":true,"message":{"name":"A"}},{"id":"a","stream":true},{"id":"a.send","stream":true,"output":{"schema":{"items":{"ref":"A"}}}}],"schemas":[{"name":"A","properties":[{"name":"a","schema":{"ref":"A"}}]},{"name":"A","ref":"B"}]}`))
	f.Add([]byte(`{"schema":1,"endpoints":[{"id":"q","method":"brew","path":"{}{a}{a}","stream":true,"params":[{"name":"","in":"query","required":true},{"name":"","in":"query","required":true},{"name":"Cookie","in":"header"},{"name":"a","in":"path","description":"d"}]}]}`))
	f.Add([]byte(`{"schema":1,"endpoints":[{"id":"d","stream":true,"deprecated":true,"description":"x","message":{},"params":[{"name":"s","in":"cookie","required":true},{"name":"Cookie","in":"header"}]},{"id":"e","method":"GET","stream":true,"deprecated":true,"params":[{"name":"s","in":"cookie"},{"name":"s","in":"cookie","required":true}]}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := model.Decode(data)
		if err != nil {
			return
		}
		doc, err := Generate(m)
		if err != nil {
			t.Fatalf("Generate failed: %v", err)
		}
		again, _ := Generate(m)
		if !bytes.Equal(doc, again) {
			t.Fatal("the output changes between runs")
		}
		var v map[string]any
		if err := json.Unmarshal(doc, &v); err != nil {
			t.Fatalf("the document is not JSON: %v", err)
		}
		if problems := structure(v); len(problems) > 0 {
			t.Fatalf("the document breaks the structure of AsyncAPI:\n%s\n%s", strings.Join(problems, "\n"), doc)
		}
		streams := 0
		for _, ep := range m.Endpoints {
			if ep.Stream {
				streams++
			}
		}
		if Has(m) != (streams > 0) || len(v["channels"].(map[string]any)) > streams {
			t.Fatalf("%d streams give %d channels", streams, len(v["channels"].(map[string]any)))
		}

		schema := official()
		if schema == nil {
			return
		}
		plain, err := Generate(plainTypes(m))
		if err != nil {
			t.Fatalf("Generate failed with plain types: %v", err)
		}
		v = nil
		if err := json.Unmarshal(plain, &v); err != nil {
			t.Fatal(err)
		}
		problems, err := schema.Validate(v)
		if err != nil {
			t.Fatal(err)
		}
		if len(problems) > 0 {
			t.Fatalf("the document is not valid AsyncAPI:\n%s\n%s", strings.Join(problems, "\n"), plain)
		}
	})
}
