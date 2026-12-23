package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// diagsOf returns the diagnostics of one rule.
func diagsOf(res *analyzer.Result, rule string) []analyzer.Diagnostic {
	var out []analyzer.Diagnostic
	for _, d := range res.Diagnostics {
		if d.Rule == rule {
			out = append(out, d)
		}
	}
	return out
}

// TestExtensionRule: DOV405 reports constant names and values that the
// runtime would leave out, as errors, and nothing else.
func TestExtensionRule(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 257)
	cases := []struct {
		name, call string
		want       []string // the messages of the DOV405 diagnostics
	}{
		{"valid", `ErrNoteNotFound.WithExtension("legacy_code", "204")`, nil},
		{"name of 60 bytes", `ErrNoteNotFound.WithExtension("` + strings.Repeat("a", 60) + `", "v")`, nil},
		{"value of 256 bytes", `ErrNoteNotFound.WithExtension("v", "` + strings.Repeat("x", 256) + `")`, nil},
		{"upper case", `ErrNoteNotFound.WithExtension("Legacy", "204")`, []string{`the extension name "Legacy" is not valid`}},
		{"empty name", `ErrNoteNotFound.WithExtension("", "204")`, []string{`the extension name "" is not valid`}},
		{"long name", `ErrNoteNotFound.WithExtension("` + strings.Repeat("a", 61) + `", "v")`, []string{`the extension name "aaa`}},
		{"long value", `ErrNoteNotFound.WithExtension("legacy_code", "` + long + `")`, []string{`the value of extension "legacy_code" is not valid`}},
		{"invalid utf-8", `ErrNoteNotFound.WithExtension("legacy_code", "\xff")`, []string{`the value of extension "legacy_code" is not valid`}},
		{"value with a name that is not constant", `ErrNoteNotFound.WithExtension(name, "\xff")`, []string{`the value of the extension is not valid`}},
		{"chained", `fault.Conflict("x_taken", "Taken.").WithExtension("a", "1").WithExtension("B", "2")`, []string{`the extension name "B" is not valid`}},
		{"constant", `ErrNoteNotFound.WithExtension(badName, "1")`, []string{`the extension name "Bad-Name" is not valid`}},
		{"not constant", `ErrNoteNotFound.WithExtension(name, name)`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f[domain] += "\nconst badName = \"Bad-Name\"\n\nvar name = \"Not-Constant\"\n\n// ErrLegacy carries the code of the legacy system.\nvar ErrLegacy = " + c.call + "\n"
			got := diagsOf(run(t, f), "DOV405")
			if len(got) != len(c.want) {
				t.Fatalf("got %d DOV405 diagnostics, want %d: %v", len(got), len(c.want), got)
			}
			for i, d := range got {
				if d.Severity != analyzer.Error || !strings.HasPrefix(d.Message, c.want[i]) || d.Hint == "" {
					t.Errorf("diagnostic %d: %s (hint %q), want an error starting with %q", i, d, d.Hint, c.want[i])
				}
			}
		})
	}
}

// TestExtensionInsideFunctions: calls inside functions are checked too, in
// every layer.
func TestExtensionInsideFunctions(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, memory, "return nil, domain.ErrNoteNotFound", `return nil, domain.ErrNoteNotFound.WithExtension("Legacy", "204")`)
	got := diagsOf(run(t, f), "DOV405")
	if len(got) != 1 || !strings.Contains(got[0].Pos.Filename, "store.go") {
		t.Fatalf("got %v", got)
	}
}

// TestDerivedExtensionVar: a variable derived with WithExtension keeps the
// definition of its base, as one derived with WithDetail does.
func TestDerivedExtensionVar(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f[domain] += "\n// ErrLegacy carries the code of the legacy system.\nvar ErrLegacy = ErrNoteNotFound.WithExtension(\"legacy_code\", \"204\")\n"
	f.Replace(t, memory, "return nil, domain.ErrNoteNotFound", "return nil, domain.ErrLegacy")
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	n := 0
	for _, e := range res.Manifest.Errors {
		if e.Code == "note_not_found" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("note_not_found is in the catalog %d times", n)
	}
	ep, ok := res.Manifest.Endpoint("notes.get")
	if !ok || !slices.Contains(ep.Errors, "note_not_found") {
		t.Fatalf("notes.get errors: %+v", ep)
	}
}

// TestInlineExtension: an error returned with an extension whose value is
// computed is documented under the code of its variable.
func TestInlineExtension(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\t\"strconv\"\n")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif id < 0 {\n\t\treturn nil, domain.ErrNoteNotFound.WithExtension(\"legacy_code\", strconv.FormatInt(id, 10))\n\t}\n\treturn s.store.Find(ctx, id)")
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	ep, ok := res.Manifest.Endpoint("notes.get")
	if !ok || !slices.Contains(ep.Errors, "note_not_found") {
		t.Fatalf("notes.get errors: %+v", ep)
	}
}

// TestNotImplementedDeclared: fault.NotImplemented declares a 501 error, and
// the endpoint that returns it documents a 501 response.
func TestNotImplementedDeclared(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f[domain] += "\n// ErrNotesOff is returned where this deployment offers no notes.\nvar ErrNotesOff = fault.NotImplemented(\"notes_off\", \"Notes are not offered here.\")\n"
	f.Replace(t, memory, "\tn, ok := s.notes[id]\n", "\tif s.notes == nil {\n\t\treturn nil, domain.ErrNotesOff\n\t}\n\tn, ok := s.notes[id]\n")
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == "notes_off" })
	if i < 0 {
		t.Fatalf("notes_off is not in the catalog: %+v", res.Manifest.Errors)
	}
	if e := res.Manifest.Errors[i]; e.Kind != "not_implemented" || e.Status != 501 || e.Var != "domain.ErrNotesOff" {
		t.Errorf("notes_off: %+v", e)
	}
	ep, _ := res.Manifest.Endpoint("notes.get")
	if !slices.ContainsFunc(ep.Responses, func(r model.Reply) bool { return r.Status == 501 && slices.Contains(r.Codes, "notes_off") }) {
		t.Errorf("notes.get responses: %+v", ep.Responses)
	}
}
