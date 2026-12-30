package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// gormNotes turns the in-memory store into a GORM adapter whose Find loads a
// page with gormdovela.FindPage from the query q.
func gormNotes(t *testing.T, q string) testmod.Files {
	t.Helper()
	f := testmod.Base()
	f.Replace(t, memory, "\"example.com/notes/internal/domain\"", "\"example.com/notes/internal/domain\"\n\t\"github.com/LautaroTiamat/dovela/contrib/gormdovela\"\n\t\"gorm.io/gorm\"")
	f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *gorm.DB\n}")
	f.Replace(t, memory, "n, ok := s.notes[id]", "var rows []noteRow\n\tif _, err := gormdovela.FindPage("+q+", 1, &rows); err != nil {\n\t\treturn nil, err\n\t}\n\tn, ok := s.notes[id]")
	f[memory] += "\ntype noteRow struct{ ID int64 }\n\n// TableName names the table.\nfunc (noteRow) TableName() string { return \"notes\" }\n"
	for p, content := range gormStub {
		f["third_party/gorm/"+p] = content
	}
	for p, content := range gormDovelaStub {
		f["third_party/gormdovela/"+p] = content
	}
	f["third_party/gormdovela/gormdovela.go"] += "\n// FindPage is a stub.\nfunc FindPage(q *gorm.DB, p int, dest any, scopes ...func(*gorm.DB) *gorm.DB) (int64, error) { return 0, nil }\n"
	return f
}

func runGorm(t *testing.T, f testmod.Files) *analyzer.Result {
	t.Helper()
	return run(t, f,
		"require gorm.io/gorm v1.0.0", "replace gorm.io/gorm => ./third_party/gorm",
		"require github.com/LautaroTiamat/dovela/contrib/gormdovela v1.0.0",
		"replace github.com/LautaroTiamat/dovela/contrib/gormdovela => ./third_party/gormdovela")
}

// FindPage is a read of the tables of its destination, and the query it gets
// must start at gormdovela.Conn like any other.
func TestFindPage(t *testing.T) {
	t.Parallel()
	res := runGorm(t, gormNotes(t, "gormdovela.Conn(ctx, s.db).Where(\"id > ?\", 0)"))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.get")
	found := false
	for _, s := range ep.Flow {
		for _, ta := range s.Tables {
			found = found || ta.Table == "notes" && slices.Contains(ta.Operations, "SELECT")
		}
	}
	if !found {
		t.Errorf("FindPage should read notes: %+v", ep.Flow)
	}
	res = runGorm(t, gormNotes(t, "s.db"))
	var rules []string
	for _, d := range res.Diagnostics {
		rules = append(rules, d.Rule)
	}
	if !slices.Contains(rules, "DOV500") {
		t.Errorf("FindPage on s.db should be DOV500, got %v", rules)
	}
}

// database.outages documents database_unavailable on the endpoints that reach
// the database; without it the manifest does not change.
func TestDatabaseOutages(t *testing.T) {
	t.Parallel()
	f := gormNotes(t, "gormdovela.Conn(ctx, s.db)")
	before := runGorm(t, f)
	f.Replace(t, cfg, `"security":`, `"database": {"outages": true},
  "security":`)
	after := runGorm(t, f)
	for _, d := range after.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	has := func(res *analyzer.Result) (catalog, endpoint503 bool) {
		for _, e := range res.Manifest.Errors {
			catalog = catalog || e.Code == "database_unavailable" && e.Status == 503 && e.Builtin
		}
		for _, r := range endpoint(res.Manifest, "notes.get").Responses {
			endpoint503 = endpoint503 || r.Status == 503 && slices.Contains(r.Codes, "database_unavailable") && slices.Contains(r.Codes, "timeout")
		}
		return catalog, endpoint503
	}
	if c, e := has(before); c || e {
		t.Errorf("without database.outages nothing is documented: %v %v", c, e)
	}
	if c, e := has(after); !c || !e {
		t.Errorf("with database.outages: catalog %v, endpoint %v", c, e)
	}
}

// Get[M] reads the table of M, and its query must start at gormdovela.Conn.
func TestGetHelper(t *testing.T) {
	t.Parallel()
	build := func(q string) testmod.Files {
		f := gormNotes(t, "gormdovela.Conn(ctx, s.db)")
		f.Replace(t, memory, "var rows []noteRow\n", "if _, err := gormdovela.Get[noteRow]("+q+", domain.ErrNoteNotFound); err != nil {\n\t\treturn nil, err\n\t}\n\tvar rows []any\n")
		f["third_party/gormdovela/gormdovela.go"] += "\n// Get is a stub.\nfunc Get[M any](q *gorm.DB, notFound error) (M, error) { var m M; return m, nil }\n"
		return f
	}
	res := runGorm(t, build("gormdovela.Conn(ctx, s.db).Where(\"id = ?\", id)"))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.get")
	found := false
	for _, s := range ep.Flow {
		for _, ta := range s.Tables {
			found = found || ta.Table == "notes" && slices.Contains(ta.Operations, "SELECT")
		}
	}
	if !found || !slices.Contains(ep.Errors, "note_not_found") {
		t.Errorf("Get should read notes and keep its error: %+v %v", ep.Flow, ep.Errors)
	}
	res = runGorm(t, build("s.db.Where(\"id = ?\", id)"))
	var rules []string
	for _, d := range res.Diagnostics {
		rules = append(rules, d.Rule)
	}
	if !slices.Contains(rules, "DOV500") {
		t.Errorf("Get on s.db should be DOV500, got %v", rules)
	}
}

// A helper with several results keeps the chain safe when its *gorm.DB results
// derive from safe arguments.
func TestTupleHelper(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		helper string
		want   bool
	}{
		{"func scoped(db *gorm.DB, strict bool) (*gorm.DB, error) {\n\tif strict {\n\t\treturn db.Where(\"x\"), nil\n\t}\n\treturn db, nil\n}\n", false},
		{"var global *gorm.DB\n\nfunc scoped(db *gorm.DB, strict bool) (*gorm.DB, error) { return global, nil }\n", true},
	} {
		f := gormNotes(t, "q")
		f.Replace(t, memory, "var rows []noteRow\n", "q, _ := scoped(gormdovela.Conn(ctx, s.db), true)\n\tvar rows []noteRow\n")
		f[memory] += "\n" + c.helper
		res := runGorm(t, f)
		found := false
		for _, d := range res.Diagnostics {
			found = found || d.Rule == "DOV500"
		}
		if found != c.want {
			t.Errorf("DOV500 = %v, want %v: %v", found, c.want, res.Diagnostics)
		}
	}
}

// TestRawSQLTables: the tables of constant SQL passed to GORM's Raw and Exec
// have their real names, without the names that are aliases or that WITH
// defines, and each one has the operation of the keyword in front of it.
func TestRawSQLTables(t *testing.T) {
	t.Parallel()
	m, got := caseTables(t, tableAppNamed(t, "gorm_const"))
	for name, want := range map[string]string{
		"Schema":       "dbo.Authors: SELECT; dbo.Books: SELECT",
		"Database":     "shop.dbo.notes: SELECT",
		"Quoted":       "Notes: SELECT; tags: SELECT",
		"With":         "notes: SELECT",
		"Recursive":    "nodes: SELECT",
		"Comma":        "notes: SELECT; tags: SELECT",
		"UpdateAlias":  "authors: SELECT; books: UPDATE",
		"UpdateAs":     "notes: UPDATE",
		"DeleteAlias":  "notes: DELETE; tags: SELECT",
		"InsertSelect": "archive: INSERT; notes: SELECT",
		"InsertSelf":   "notes: INSERT",
		"Merge":        "incoming: SELECT; stock: MERGE",
		"Replace":      "stock: INSERT",
		"Multi":        "notes: SELECT; tags: DELETE",
		"WithWrites":   "archive: INSERT; notes: DELETE",
		"InString":     "notes: UPDATE",
		"InComment":    "notes: SELECT",
		"Conflict":     "notes: INSERT",
		"ForUpdate":    "notes: SELECT",
		"Extract":      "-",
		"Function":     "-",
		"Call":         "-",
		"CreateTable":  "-",
		"Explain":      "notes: SELECT",
		// Two calls of one method.
		"RawScan":       "notes: SELECT; tags: SELECT",
		"TwoStatements": "tags: DELETE, SELECT",
		// What v1.2.0 found and the reader of traces does not is kept.
		"Hint":         "notes: SELECT",
		"Statistics":   "statistics: SELECT",
		"WithShadow":   "notes: SELECT",
		"NoCount":      "notes: UPDATE",
		"Escaped":      "notes: SELECT",
		"HashOperator": "notes: SELECT",
		"Top":          "notes: DELETE; tags: SELECT",
		"InsertNoInto": "notes: INSERT",
	} {
		if got[name] != want {
			t.Errorf("%s: tables %q, want %q", name, got[name], want)
		}
	}
	// A call of GORM reaches the database whatever tables its text lists:
	// the endpoint that lost its only name, which was not a table, documents
	// the same responses.
	for _, name := range []string{"Extract", "Function", "Select", "Call"} {
		if codes := databaseCodes(t, m, name); codes != "database_unavailable,transaction_conflict" {
			t.Errorf("%s: the endpoint documents %q", name, codes)
		}
	}
}

// dynamicTables are the tables of dynamicCases: those of the constant parts
// of the text, and none when the name of a table, or the word that says
// what the statement does, is known only at run time.
var dynamicTables = map[string]string{
	"Where":       "notes: SELECT",
	"OrderBy":     "notes: SELECT",
	"BoundValue":  "notes: SELECT",
	"Converted":   "notes: SELECT",
	"Write":       "notes: UPDATE",
	"Optional":    "notes: SELECT; tags: SELECT",
	"Branches":    "archive: SELECT; notes: SELECT",
	"Builder":     "notes: SELECT; tags: SELECT",
	"Helper":      "notes: SELECT; tags: SELECT",
	"ConstTable":  "notes: SELECT",
	"LocalTable":  "notes: SELECT",
	"PackageVar":  "tags: SELECT",
	"Reassigned":  "notes: SELECT; tags: SELECT",
	"Parameter":   "notes: SELECT",
	"WriteTarget": "tags: SELECT",
	"Table":       "-",
	"Suffix":      "-",
	"Prefix":      "-",
	// Both texts of a text with two ends are read.
	"Glued": "notes: SELECT; notes_archive: SELECT",
	// More texts than the bound: the start that they share.
	"Nine": "archive: SELECT; notes: SELECT; tags: SELECT",
	// A function that calls itself is not followed.
	"Loop":  "-",
	"Verb":  "-",
	"Field": "-",
}

// TestBuiltSQLTables: SQL text built at run time lists the tables of its
// constant parts, through GORM and through database/sql, and the responses
// of an endpoint do not depend on it.
func TestBuiltSQLTables(t *testing.T) {
	t.Parallel()
	if len(dynamicTables) != len(dynamicCases) {
		t.Fatalf("%d cases and %d expectations", len(dynamicCases), len(dynamicTables))
	}
	for _, app := range []string{"gorm_dynamic", "sql_dynamic"} {
		a := tableAppNamed(t, app)
		m, got := caseTables(t, a)
		for name, want := range dynamicTables {
			if got[name] != want {
				t.Errorf("%s %s: tables %q, want %q", app, name, got[name], want)
			}
			if codes := databaseCodes(t, m, name); codes != "database_unavailable,transaction_conflict" {
				t.Errorf("%s %s: the endpoint documents %q", app, name, codes)
			}
		}
		// The order of the methods and of the declarations they use does
		// not change what each one lists.
		slices.Reverse(a.cases)
		f, lines := a.build(t)
		const store = "internal/memory/runs.go"
		f[store] = strings.Replace(strings.Replace(f[store], a.extra, "", 1), "\n// RunStore runs statements.\ntype RunStore struct", a.extra+"\n// RunStore runs statements.\ntype RunStore struct", 1)
		res := run(t, f, lines...)
		if res.Manifest == nil {
			t.Fatalf("%s: no manifest: %v", app, res.Diagnostics)
		}
		for _, p := range res.Manifest.Ports {
			for _, pm := range p.Methods {
				if name, ok := strings.CutPrefix(pm.Name, "Q"); ok && p.Name == "ports.RunStore" && accessText(pm.Tables) != dynamicTables[name] {
					t.Errorf("%s %s, declared in the opposite order: tables %q, want %q", app, name, accessText(pm.Tables), dynamicTables[name])
				}
			}
		}
	}
}
