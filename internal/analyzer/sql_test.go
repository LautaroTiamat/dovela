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
