package analyzer_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// withExamples turns on schemas.errorExamples of dovela.json.
func withExamples(t *testing.T, f testmod.Files) testmod.Files {
	t.Helper()
	f = f.Clone()
	f.Replace(t, "dovela.json", `"version": 1,`, `"version": 1, "schemas": {"errorExamples": true},`)
	return f
}

// extensionsOf returns the names of the extension members of the error.
func extensionsOf(t *testing.T, m *model.Manifest, code string) []string {
	t.Helper()
	found := false
	var out []string
	for _, e := range m.Errors {
		if e.Code != code {
			continue
		}
		found = true
		for _, x := range e.Extensions {
			out = append(out, x.Name)
		}
	}
	if !found {
		t.Fatalf("no error %s in the catalog", code)
	}
	return out
}

// With schemas.errorExamples the catalog lists, on each error, the names of
// the extension members that the code sets on it with a constant name, on an
// error variable or on a constructor. It lists nothing else, and nothing
// without the switch.
func TestExtensionNames(t *testing.T) {
	t.Parallel()
	const (
		find   = "return nil, domain.ErrNoteNotFound"
		locked = "\n// ErrLocked is returned for a note that is locked.\nvar ErrLocked = fault.Conflict(\"note_locked\", \"The note is locked.\")\n"
	)
	many := func(n int) string {
		var b strings.Builder
		b.WriteString("domain.ErrNoteNotFound")
		for i := n; i > 0; i-- {
			fmt.Fprintf(&b, ".WithExtension(\"m%02d\", \"v\")", i)
		}
		return b.String()
	}
	var sixteen []string
	for i := 1; i <= 16; i++ {
		sixteen = append(sixteen, fmt.Sprintf("m%02d", i))
	}
	for _, c := range []struct {
		name   string
		change func(t *testing.T, f testmod.Files)
		want   map[string][]string
	}{
		{"none", func(t *testing.T, f testmod.Files) {}, map[string][]string{"note_not_found": nil}},
		{"on a variable", func(t *testing.T, f testmod.Files) {
			f.Replace(t, memory, find, `return nil, domain.ErrNoteNotFound.WithExtension("legacy_code", "204")`)
		}, map[string][]string{"note_not_found": {"legacy_code"}}},
		{"through other methods", func(t *testing.T, f testmod.Files) {
			f.Replace(t, memory, find, `return nil, (domain.ErrNoteNotFound.WithDetail("x")).WithExtension("region", "eu").WithField("id", "x").WithExtension("legacy_code", "204")`)
		}, map[string][]string{"note_not_found": {"legacy_code", "region"}}},
		{"on a constructor", func(t *testing.T, f testmod.Files) {
			f.Replace(t, memory, "import (\n", "import (\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
			f.Replace(t, memory, find, `return nil, fault.Conflict("note_locked", "The note is locked.").WithExtension("owner", "x")`)
		}, map[string][]string{"note_locked": {"owner"}}},
		{"on fault.New", func(t *testing.T, f testmod.Files) {
			f.Replace(t, memory, "import (\n", "import (\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
			f.Replace(t, memory, find, `return nil, fault.New(fault.KindConflict, "note_locked", "The note is locked.").WithDetail("d").WithExtension("owner", "x")`)
		}, map[string][]string{"note_locked": {"owner"}}},
		{"in a declaration", func(t *testing.T, f testmod.Files) {
			f[domain] += "\n// ErrLocked is returned for a note that is locked.\nvar ErrLocked = fault.Conflict(\"note_locked\", \"The note is locked.\").WithExtension(\"docs\", \"https://docs.internal.example/locks\")\n"
			f.Replace(t, memory, find, "return nil, domain.ErrLocked")
		}, map[string][]string{"note_locked": {"docs"}}},
		{"on a variable made from another", func(t *testing.T, f testmod.Files) {
			f[domain] += "\n// ErrLegacy carries the code of the legacy system.\nvar ErrLegacy = ErrNoteNotFound.WithExtension(\"legacy_code\", \"204\")\n"
			f.Replace(t, memory, find, `return nil, domain.ErrLegacy.WithExtension("more", "1")`)
		}, map[string][]string{"note_not_found": {"legacy_code", "more"}}},
		{"the same name in two places", func(t *testing.T, f testmod.Files) {
			f[domain] += "\n// ErrLegacy carries the code of the legacy system.\nvar ErrLegacy = ErrNoteNotFound.WithExtension(\"legacy_code\", \"204\")\n"
			f.Replace(t, memory, find, `return nil, domain.ErrNoteNotFound.WithExtension("legacy_code", "500").WithExtension("legacy_code", "501")`)
		}, map[string][]string{"note_not_found": {"legacy_code"}}},
		{"a name that is not a constant", func(t *testing.T, f testmod.Files) {
			f[domain] += "\n// Member is the name of a member.\nvar Member = \"legacy_code\"\n"
			f.Replace(t, memory, find, `return nil, domain.ErrNoteNotFound.WithExtension(domain.Member, "204")`)
		}, map[string][]string{"note_not_found": nil}},
		{"a constant name", func(t *testing.T, f testmod.Files) {
			f[domain] += "\n// Member is the name of a member.\nconst Member = \"legacy_\" + \"code\"\n"
			f.Replace(t, memory, find, `return nil, domain.ErrNoteNotFound.WithExtension(domain.Member, "204")`)
		}, map[string][]string{"note_not_found": {"legacy_code"}}},
		{"on a local variable", func(t *testing.T, f testmod.Files) {
			f.Replace(t, memory, find, "e := domain.ErrNoteNotFound\n\t\treturn nil, e.WithExtension(\"local\", \"1\")")
		}, map[string][]string{"note_not_found": nil}},
		{"on the parameter of a helper", func(t *testing.T, f testmod.Files) {
			f.Replace(t, memory, "import (\n", "import (\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
			f.Replace(t, memory, find, "return nil, tagged(domain.ErrNoteNotFound)")
			f[memory] += "\nfunc tagged(e *fault.Error) error { return e.WithExtension(\"helper\", \"1\") }\n"
		}, map[string][]string{"note_not_found": nil}},
		{"another error in the value", func(t *testing.T, f testmod.Files) {
			f[domain] += locked
			f.Replace(t, memory, find, `return nil, domain.ErrNoteNotFound.WithExtension("other", domain.ErrLocked.WithExtension("inner", "1").Code())`)
		}, map[string][]string{"note_not_found": {"other"}, "note_locked": {"inner"}}},
		{"another error as an argument", func(t *testing.T, f testmod.Files) {
			f[domain] += locked
			f.Replace(t, memory, find, `return nil, domain.ErrNoteNotFound.WithExtension("other", domain.ErrLocked.Code())`)
		}, map[string][]string{"note_not_found": {"other"}, "note_locked": nil}},
		{"sixteen", func(t *testing.T, f testmod.Files) {
			f.Replace(t, memory, find, "return nil, "+many(16))
		}, map[string][]string{"note_not_found": sixteen}},
		{"seventeen", func(t *testing.T, f testmod.Files) {
			f.Replace(t, memory, find, "return nil, "+many(17))
		}, map[string][]string{"note_not_found": sixteen}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			c.change(t, f)
			res := run(t, withExamples(t, f))
			for _, d := range res.Diagnostics {
				if d.Rule != "DOV402" && d.Rule != "DOV400" { // an error that no endpoint returns, or one created in a function
					t.Errorf("unexpected: %s", d)
				}
			}
			if !res.Manifest.ErrorExamples {
				t.Error("the manifest does not say that it has them")
			}
			for code, want := range c.want {
				if got := extensionsOf(t, res.Manifest, code); !slices.Equal(got, want) {
					t.Errorf("%s: %q, want %q", code, got, want)
				}
			}
			// Dovela's own errors never have them.
			for _, e := range res.Manifest.Errors {
				if e.Builtin && len(e.Extensions) > 0 {
					t.Errorf("%s: %+v", e.Code, e.Extensions)
				}
			}
			// Without the switch, the manifest of the same program has none
			// of it.
			off := run(t, f)
			raw, err := json.Marshal(off.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			if off.Manifest.ErrorExamples || strings.Contains(string(raw), `"extensions"`) || strings.Contains(string(raw), "error_examples") {
				t.Errorf("without schemas.errorExamples the manifest has them:\n%s", raw)
			}
			// And the two differ in nothing else but the digest of the
			// sources, which covers dovela.json.
			on := *res.Manifest
			on.ErrorExamples, on.SourceDigest = false, off.Manifest.SourceDigest
			on.Errors = slices.Clone(on.Errors)
			for i := range on.Errors {
				on.Errors[i].Extensions = nil
			}
			if a, b := asText(t, on), string(raw); a != b {
				t.Errorf("the switch changed more of the manifest:\n%s\n%s", a, b)
			}
		})
	}
}

// A name that is not valid is not listed: DOV405 reports it.
func TestExtensionNamesSkipInvalid(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, memory, "return nil, domain.ErrNoteNotFound", `return nil, domain.ErrNoteNotFound.WithExtension("Legacy", "204").WithExtension("fine", "1")`)
	res := run(t, withExamples(t, f))
	if got := diagnostics(res, "DOV405"); len(got) != 1 {
		t.Fatalf("%q", got)
	}
	if res.Manifest == nil {
		return // no manifest of a program with errors
	}
	if got := extensionsOf(t, res.Manifest, "note_not_found"); !slices.Equal(got, []string{"fine"}) {
		t.Errorf("%q", got)
	}
}
