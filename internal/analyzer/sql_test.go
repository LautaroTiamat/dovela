package analyzer_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// sqlDovelaStub stands in for contrib/sqldovela: the analyzer recognizes it
// by its import path.
var sqlDovelaStub = testmod.Files{
	"go.mod": "module github.com/LautaroTiamat/dovela/contrib/sqldovela\n\ngo 1.26.0\n",
	"sqldovela.go": `// Package sqldovela is a test stub.
package sqldovela

import (
	"context"
	"database/sql"
)

// Querier is a stub.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Conn is a stub.
func Conn(ctx context.Context, db *sql.DB) Querier { return db }

// WithinTx is a stub.
func WithinTx(ctx context.Context, db *sql.DB, fn func(ctx context.Context) error) error { return fn(ctx) }
`,
}

// sqlNotes turns the in-memory store into a database/sql adapter. body runs
// in Find, with ctx, id and s.db in scope; extra is added to the file.
func sqlNotes(t *testing.T, body, extra string, withDovela bool) testmod.Files {
	t.Helper()
	f := testmod.Base()
	imports := "\"database/sql\"\n\n\t\"example.com/notes/internal/domain\""
	if withDovela {
		imports += "\n\t\"github.com/LautaroTiamat/dovela/contrib/sqldovela\""
	}
	f.Replace(t, memory, "\"example.com/notes/internal/domain\"", imports)
	f.Replace(t, memory, "notes map[int64]domain.Note\n}", "notes map[int64]domain.Note\n\tdb    *sql.DB\n}")
	f.Replace(t, memory, "n, ok := s.notes[id]", body+"\n\tn, ok := s.notes[id]")
	f[memory] += extra
	if withDovela {
		f[memory] += "\nvar _ = sqldovela.Conn\n"
	}
	for p, content := range sqlDovelaStub {
		f["third_party/sqldovela/"+p] = content
	}
	return f
}

func runSQL(t *testing.T, f testmod.Files) *analyzer.Result {
	t.Helper()
	return run(t, f,
		"require github.com/LautaroTiamat/dovela/contrib/sqldovela v1.0.0",
		"replace github.com/LautaroTiamat/dovela/contrib/sqldovela => ./third_party/sqldovela")
}

func rules(res *analyzer.Result) []string {
	var out []string
	for _, d := range res.Diagnostics {
		out = append(out, d.Rule)
	}
	return out
}

const dbtx = `
// dbtx is the query handle of generated code.
type dbtx interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// queries are generated queries.
type queries struct{ db dbtx }

func newQueries(db dbtx) *queries { return &queries{db: db} }

const getNote = "-- name: GetNote :one\nSELECT id, text FROM notes WHERE id = $1"

func (q *queries) getNote(ctx context.Context, id int64) error {
	return q.db.QueryRowContext(ctx, getNote, id).Err()
}

// migrate is a helper: its *sql.DB parameter is the caller's responsibility.
func migrate(db *sql.DB) error {
	_, err := db.Exec("CREATE TABLE IF NOT EXISTS notes (id INTEGER)")
	return err
}
`

func TestSQLUnitOfWork(t *testing.T) {
	t.Parallel()
	safe := []string{
		`if err := sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, "SELECT text FROM notes WHERE id = $1", id).Err(); err != nil {
		return nil, err
	}`,
		`if err := newQueries(sqldovela.Conn(ctx, s.db)).getNote(ctx, id); err != nil {
		return nil, err
	}
	_ = migrate
	_ = s.db.Ping()`,
	}
	for _, body := range safe {
		res := runSQL(t, sqlNotes(t, body, dbtx, true))
		for _, d := range res.Diagnostics {
			t.Errorf("unexpected diagnostic: %s", d)
		}
		if !res.Manifest.Simulation.Safe {
			t.Errorf("simulation must be safe: %+v", res.Manifest.Simulation)
		}
		found := false
		for _, s := range endpoint(res.Manifest, "notes.get").Flow {
			for _, ta := range s.Tables {
				found = found || ta.Table == "notes" && slices.Equal(ta.Operations, []string{"SELECT"})
			}
		}
		if !found {
			t.Errorf("the flow must read notes: %+v", endpoint(res.Manifest, "notes.get").Flow)
		}
	}

	unsafe := map[string]string{
		"method":     `_, _ = s.db.ExecContext(ctx, "DELETE FROM notes")`,
		"begin":      `_, _ = s.db.BeginTx(ctx, nil)`,
		"handed":     `_ = newQueries(s.db).getNote(ctx, id)`,
		"literal":    `_ = (&queries{db: s.db}).getNote(ctx, id)`,
		"positional": `_ = (&queries{s.db}).getNote(ctx, id)`,
		"var": `var q dbtx = s.db
	_ = q`,
		"assign": `var q dbtx
	q = s.db
	_ = q`,
		"variadic": `handles(s.db)`,
		"return":   `_ = handle(s)`,
	}
	extra := dbtx + `
func handles(h ...dbtx) {}

func handle(s *Store) dbtx { return s.db }
`
	for name, body := range unsafe {
		res := runSQL(t, sqlNotes(t, body, extra, true))
		if got := rules(res); !slices.Contains(got, "DOV500") {
			t.Errorf("%s: want DOV500, got %v", name, got)
			continue
		}
		if res.Manifest.Simulation.Safe {
			t.Errorf("%s: simulation must not be safe", name)
		}
	}
}

// Without sqldovela nothing changes: no rule, no tables, the same reason.
func TestSQLWithoutSqldovela(t *testing.T) {
	t.Parallel()
	res := run(t, sqlNotes(t, `_, _ = s.db.ExecContext(ctx, "DELETE FROM notes")`, "", false))
	if got := rules(res); len(got) != 0 {
		t.Errorf("diagnostics %v", got)
	}
	sim := res.Manifest.Simulation
	if sim.Safe || len(sim.Reasons) != 1 || !strings.Contains(sim.Reasons[0], "contrib/gormdovela or sqldovela") {
		t.Errorf("simulation %+v", sim)
	}
	flow, _ := json.Marshal(endpoint(res.Manifest, "notes.get").Flow)
	if strings.Contains(string(flow), `"notes"`) && strings.Contains(string(flow), "DELETE") {
		t.Errorf("tables must not be read without sqldovela: %s", flow)
	}
}

// Disabled simulations skip the rule.
func TestSQLSimulationDisabled(t *testing.T) {
	t.Parallel()
	f := sqlNotes(t, `_, _ = s.db.ExecContext(ctx, "DELETE FROM notes")`, "", true)
	f.Replace(t, cfg, `"security":`, `"simulation": {"disabled": true},
  "security":`)
	if got := rules(runSQL(t, f)); len(got) != 0 {
		t.Errorf("diagnostics %v", got)
	}
}

// TestSQLStatementTables: the tables of constant SQL passed to database/sql
// have no alias and one operation each, and the statements that listed no
// table in v1.2.0 still list none.
func TestSQLStatementTables(t *testing.T) {
	t.Parallel()
	m, got := caseTables(t, tableAppNamed(t, "sql_const"))
	for name, want := range map[string]string{
		"Select":       "notes: SELECT",
		"Schema":       "dbo.Authors: SELECT; dbo.Books: SELECT",
		"UpdateAlias":  "authors: SELECT; books: UPDATE",
		"UpdateAs":     "notes: UPDATE",
		"UpdateShadow": "b: UPDATE; other: SELECT",
		"DeleteAlias":  "notes: DELETE; tags: SELECT",
		"DeleteUsing":  "notes: SELECT; tags: DELETE",
		"InsertSelect": "archive: INSERT; notes: SELECT",
		"InsertSelf":   "notes: INSERT",
		"Merge":        "incoming: SELECT; stock: MERGE",
		"SelectInto":   "backup: INSERT; notes: SELECT",
		"Multi":        "notes: SELECT; tags: DELETE",
		"WithDelete":   "notes: SELECT; tags: DELETE",
		"WithWrites":   "archive: INSERT; notes: DELETE",
		"WithTarget":   "notes: DELETE",
		"Top":          "notes: DELETE; tags: SELECT",
		"Query":        "notes: SELECT; tags: SELECT",
		"Row":          "notes: SELECT",
		// As in v1.2.0: another verb, or no table for the reader of traces.
		"Replace":    "-",
		"Explain":    "-",
		"Show":       "-",
		"CreateAs":   "-",
		"WithShadow": "-",
		"Hint":       "-",
		"Statistics": "-",
		"NoCount":    "-",
		"Extract":    "-",
	} {
		if got[name] != want {
			t.Errorf("%s: tables %q, want %q", name, got[name], want)
		}
	}
	// sqldovela.Conn reaches the database whatever the text lists.
	for _, name := range []string{"Select", "Replace", "Extract"} {
		if codes := databaseCodes(t, m, name); codes != "database_unavailable,transaction_conflict" {
			t.Errorf("%s: the endpoint documents %q", name, codes)
		}
	}
}

// TestUnknownHandleKeepsItsResponses: a handle declared outside the layers,
// which the analyzer knows only by the name of its method. Its endpoint
// documents the responses of the database exactly when its statement lists a
// table, so the statements that list one are those of v1.2.0: a statement
// with another verb, or one in which v1.2.0 found no table, lists none.
func TestUnknownHandleKeepsItsResponses(t *testing.T) {
	t.Parallel()
	m, got := caseTables(t, tableAppNamed(t, "sql_wrapper"))
	for name, want := range map[string]string{
		"Select":      "notes: SELECT",
		"Insert":      "notes: INSERT",
		"Update":      "notes: UPDATE",
		"Delete":      "notes: DELETE",
		"Merge":       "incoming: SELECT; stock: MERGE",
		"UpdateAlias": "authors: SELECT; books: UPDATE",
		"DeleteAlias": "notes: DELETE; tags: SELECT",
		"Schema":      "dbo.Authors: SELECT; dbo.Books: SELECT",
		"Replace":     "-",
		"Explain":     "-",
		"Show":        "-",
		"CreateAs":    "-",
		"Extract":     "-",
		"Function":    "-",
		"WithShadow":  "-",
		"Hint":        "-",
		"Statistics":  "-",
		"NoCount":     "-",
		"Event":       "-",
		"Escaped":     "-",
	} {
		if got[name] != want {
			t.Errorf("%s: tables %q, want %q", name, got[name], want)
		}
		codes := "database_unavailable,transaction_conflict"
		if want == "-" {
			codes = ""
		}
		if got := databaseCodes(t, m, name); got != codes {
			t.Errorf("%s: the endpoint documents %q, want %q", name, got, codes)
		}
	}
}

// TestBuiltSQLOfOtherVerbs: for database/sql, text built at run time lists
// its tables for the verbs that constant text lists them for; GORM lists
// them for every verb, as it does for constant text.
func TestBuiltSQLOfOtherVerbs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		app, call string
		want      map[string]string
	}{
		{"gorm_dynamic", "gormdovela.Conn(ctx, s.db).Exec(", map[string]string{
			"Explain": "notes: SELECT", "Replace": "stock: INSERT", "Select": "notes: SELECT", "Constant": "tags: SELECT",
			"Hints": "notes: SELECT; tags: SELECT",
		}},
		{"sql_dynamic", "_, _ = sqldovela.Conn(ctx, s.db).ExecContext(ctx, ", map[string]string{
			"Explain": "-", "Replace": "-", "Select": "notes: SELECT", "Constant": "tags: SELECT",
			"Hints": "notes: SELECT",
		}},
	} {
		a := tableAppNamed(t, c.app)
		a.extra = ""
		a.cases = []tableCase{
			{"Explain", c.call + `"EXPLAIN SELECT * FROM notes WHERE " + s.filter)` + "\n\t_ = fmt.Sprint(s.table, s.text, s.strict, strings.ToUpper(\"\"))"},
			{"Replace", c.call + `"REPLACE INTO stock (id) VALUES (" + s.filter + ")")`},
			{"Select", c.call + `"SELECT * FROM notes WHERE " + s.filter)`},
			// Constant text, and a value that is not: only the text is read.
			{"Constant", c.call + `"SELECT * FROM tags WHERE id = ?", "FROM "+s.filter)`},
			// A table with a hint and no WITH: GORM listed it in v1.2.0,
			// and database/sql lists what the reader of traces lists.
			{"Hints", c.call + `"SELECT * FROM notes WITH (NOLOCK) JOIN tags (NOLOCK) ON 1 = 1")`},
		}
		_, got := caseTables(t, a)
		for name, want := range c.want {
			if got[name] != want {
				t.Errorf("%s %s: tables %q, want %q", c.app, name, got[name], want)
			}
		}
	}
}

// TestBuiltSQLOnUnknownHandle: text built at run time lists no table for a
// handle that the analyzer does not know to run statements, so its endpoint
// documents no response of the database, as in v1.2.0.
func TestBuiltSQLOnUnknownHandle(t *testing.T) {
	t.Parallel()
	a := tableAppNamed(t, "sql_wrapper")
	a.fields += "\tfilter string\n"
	a.cases = []tableCase{
		{"Built", `_ = s.db.Exec(ctx, "SELECT * FROM notes WHERE "+s.filter)`},
		{"Constant", `_ = s.db.Exec(ctx, "SELECT * FROM notes WHERE id = ?", s.filter)`},
	}
	m, got := caseTables(t, a)
	if got["Built"] != "-" || databaseCodes(t, m, "Built") != "" {
		t.Errorf("built text on an unknown handle: tables %q, codes %q", got["Built"], databaseCodes(t, m, "Built"))
	}
	if got["Constant"] != "notes: SELECT" || databaseCodes(t, m, "Constant") != "database_unavailable,transaction_conflict" {
		t.Errorf("constant text on an unknown handle: tables %q, codes %q", got["Constant"], databaseCodes(t, m, "Constant"))
	}
}
