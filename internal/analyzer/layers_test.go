package analyzer_test

import (
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// An adapter reached through packages in no layer is still a forbidden import.
func TestIndirectLayerImports(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f["internal/shared/shared.go"] = "// Package shared re-exports the store.\npackage shared\n\nimport \"example.com/notes/internal/kit\"\n\n// NewStore builds a store.\nvar NewStore = kit.NewStore\n"
	f["internal/kit/kit.go"] = "// Package kit reaches the adapter.\npackage kit\n\nimport \"example.com/notes/internal/memory\"\n\n// NewStore builds a store.\nvar NewStore = memory.NewStore\n"
	f["internal/rest/leak.go"] = "package rest\n\nimport \"example.com/notes/internal/shared\"\n\nvar _ = shared.NewStore\n"
	res := run(t, f)
	var got []string
	for _, d := range res.Diagnostics {
		if d.Rule == "DOV010" && strings.Contains(d.Message, "internal/memory") && strings.Contains(d.Message, "through internal/shared") {
			return
		}
		got = append(got, d.String())
	}
	t.Errorf("want DOV010 through internal/shared, got:\n%s", strings.Join(got, "\n"))
}

// Unlayered packages that reach only allowed layers are fine.
func TestIndirectAllowedImports(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f["internal/kit/kit.go"] = "// Package kit holds helpers.\npackage kit\n\nimport \"example.com/notes/internal/ports\"\n\n// Store is the store port.\ntype Store = ports.NoteStore\n"
	f["internal/rest/kit.go"] = "package rest\n\nimport \"example.com/notes/internal/kit\"\n\nvar _ kit.Store\n"
	res := run(t, f)
	for _, d := range res.Diagnostics {
		if d.Rule == "DOV010" {
			t.Errorf("unexpected diagnostic: %s", d)
		}
	}
}
