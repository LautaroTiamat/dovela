package analyzer_test

import (
	"slices"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
)

// database.conflicts documents transaction_conflict on the endpoints that
// reach the database; without it the manifest does not change.
func TestDatabaseConflicts(t *testing.T) {
	t.Parallel()
	f := gormNotes(t, "gormdovela.Conn(ctx, s.db)")
	before := runGorm(t, f)
	f.Replace(t, cfg, `"security":`, `"database": {"outages": true, "conflicts": true},
  "security":`)
	after := runGorm(t, f)
	for _, d := range after.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	has := func(res *analyzer.Result) (catalog, endpoint503 bool) {
		for _, e := range res.Manifest.Errors {
			catalog = catalog || e.Code == "transaction_conflict" && e.Status == 503 && e.Builtin
		}
		for _, r := range endpoint(res.Manifest, "notes.get").Responses {
			endpoint503 = endpoint503 || r.Status == 503 && slices.Contains(r.Codes, "transaction_conflict") && slices.Contains(r.Codes, "database_unavailable")
		}
		return catalog, endpoint503
	}
	if c, e := has(before); c || e {
		t.Errorf("without database.conflicts nothing is documented: %v %v", c, e)
	}
	if c, e := has(after); !c || !e {
		t.Errorf("with database.conflicts: catalog %v, endpoint %v", c, e)
	}
}
