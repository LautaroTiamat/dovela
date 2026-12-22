package model

import (
	"encoding/json"
	"testing"
)

// A float64 would round them, and the docs would show and send another ID.
func TestDecodeKeepsBigIntegers(t *testing.T) {
	m, err := Decode([]byte(`{"schema": 1, "schemas": [{"name": "Book", "properties": [{"name": "id", "schema": {"type": "integer", "example": 1234567890123456789}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(m.Schemas[0].Properties[0].Schema.Example); string(got) != "1234567890123456789" {
		t.Errorf("the example is %s", got)
	}
}

func TestPackageName(t *testing.T) {
	for dir, want := range map[string]string{
		"dovelagen": "dovelagen", "dovela-gen": "dovelagen", "Gen2": "gen2", "1func": "func",
		"123": "dovelagen", "pkg": "dovelagen", "": "dovelagen", "café_x": "caf_x",
	} {
		if got := PackageName(dir); got != want {
			t.Errorf("PackageName(%q) = %q, want %q", dir, got, want)
		}
	}
}
