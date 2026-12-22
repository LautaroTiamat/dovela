package analyzer_test

import (
	"slices"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// resilience.breakers documents dependency_unavailable on the endpoints that
// call an outbound port, and resilience.overload documents overloaded on
// every endpoint; without them the manifest does not change.
func TestResilienceDocs(t *testing.T) {
	t.Parallel()
	before := run(t, testmod.Base())
	f := testmod.Base()
	f.Replace(t, cfg, `"security":`, `"resilience": {"breakers": true, "overload": true},
  "security":`)
	after := run(t, f)
	for _, d := range after.Diagnostics {
		t.Fatalf("unexpected diagnostic: %s", d)
	}
	catalog := func(m *model.Manifest, code string) bool {
		return slices.ContainsFunc(m.Errors, func(e model.ErrorDef) bool { return e.Code == code && e.Status == 503 && e.Builtin })
	}
	for _, code := range []string{"dependency_unavailable", "overloaded"} {
		if catalog(before.Manifest, code) || slices.Contains(replyCodes(endpoint(before.Manifest, "notes.get")), code) {
			t.Errorf("%s is documented without resilience in dovela.json", code)
		}
		if !catalog(after.Manifest, code) {
			t.Errorf("the catalog lacks %s", code)
		}
		if !slices.Contains(replyCodes(endpoint(after.Manifest, "notes.get")), code) {
			t.Errorf("notes.get does not list %s", code)
		}
	}
}

// An endpoint that calls no outbound port cannot meet an open breaker.
func TestBreakersOnlyWhereCalled(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, cfg, `"security":`, `"resilience": {"breakers": true},
  "security":`)
	f[rest] += "\n// Ping answers at once.\n//\n//dovela:route GET /ping\nfunc (h *NoteHandler) Ping(ctx context.Context) error {\n\treturn nil\n}\n"
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Fatalf("unexpected diagnostic: %s", d)
	}
	if c := replyCodes(endpoint(res.Manifest, "notes.ping")); slices.Contains(c, "dependency_unavailable") || slices.Contains(c, "overloaded") {
		t.Errorf("ping lists %v", c)
	}
}
