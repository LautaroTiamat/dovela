package analyzer_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The statement methods of the handles that DOV502 knows, as the rule lists
// them.
var (
	sqlxStatements = []string{"Get", "GetContext", "Select", "SelectContext", "Queryx", "QueryxContext", "QueryRowx", "QueryRowxContext",
		"MustExec", "MustExecContext", "NamedExec", "NamedExecContext", "NamedQuery", "NamedQueryContext", "Preparex", "PreparexContext",
		"PrepareNamed", "PrepareNamedContext", "Beginx", "BeginTxx", "MustBegin", "MustBeginTx", "Connx"}
	poolStatements = []string{"Exec", "Query", "QueryRow", "SendBatch", "Begin", "BeginTx", "CopyFrom", "Acquire", "AcquireFunc", "AcquireAllIdle"}
	connStatements = []string{"Exec", "Query", "QueryRow", "SendBatch", "Begin", "BeginTx", "CopyFrom", "Prepare"}
	// quiet are methods of the handles that run no statement.
	quiet = []string{"Ping", "Close", "Stat", "Config"}
)

// stubMethods declares the methods names on the type recv, all with the
// form func(args ...any) error: the analyzer knows them by name.
func stubMethods(recv string, names []string, but ...string) string {
	var b strings.Builder
	for _, n := range names {
		if !slices.Contains(but, n) {
			fmt.Fprintf(&b, "\n// %s is a stub.\nfunc (h *%s) %s(args ...any) error { return nil }\n", n, recv, n)
		}
	}
	return b.String()
}

// handleApp is the database/sql application of sqlNotes with the stubs of
// sqlx and pgx, with or without sqldovela. Its adapter holds a *sqlx.DB
// (s.dbx), a *pgxpool.Pool (s.pool) and a *pgx.Conn (s.conn), and its use
// case a pool (s.pool); extra is added to the adapter.
func handleApp(t *testing.T, extra string, withDovela bool) (testmod.Files, []string) {
	t.Helper()
	f := sqlNotes(t, "", extra, withDovela)
	lines := withLibs(t, f, "sqlx", "pgx")
	f["third_party/sqlx/handles.go"] = "package sqlx\n" + stubMethods("DB", append(sqlxStatements, quiet...), "Get")
	f["third_party/pgx/conn.go"] = "package pgx\n" + stubMethods("Conn", append(connStatements, quiet...), "Exec", "Prepare")
	f["third_party/pgx/pgxpool/pgxpool.go"] = "// Package pgxpool is a test stub.\npackage pgxpool\n\n// Pool is a stub.\ntype Pool struct{}\n" +
		stubMethods("Pool", append(poolStatements, quiet...))
	const libs = "\t\"github.com/jackc/pgx/v5\"\n\t\"github.com/jackc/pgx/v5/pgxpool\"\n\t\"github.com/jmoiron/sqlx\"\n"
	f.Replace(t, memory, "\t\"example.com/notes/internal/domain\"\n", "\t\"example.com/notes/internal/domain\"\n"+libs)
	f.Replace(t, memory, "\tdb    *sql.DB\n}", "\tdb    *sql.DB\n\tdbx   *sqlx.DB\n\tpool  *pgxpool.Pool\n\tconn  *pgx.Conn\n}")
	f[memory] += "\nvar (\n\t_ *pgx.Conn\n\t_ *pgxpool.Pool\n\t_ *sqlx.DB\n)\n"
	f.Replace(t, app, "\t\"example.com/notes/internal/ports\"\n", "\t\"example.com/notes/internal/ports\"\n\t\"github.com/jackc/pgx/v5/pgxpool\"\n")
	f.Replace(t, app, "\tstore ports.NoteStore\n}", "\tstore ports.NoteStore\n\tpool  *pgxpool.Pool\n}")
	return f, append(lines, "require github.com/LautaroTiamat/dovela/contrib/sqldovela v1.0.0",
		"replace github.com/LautaroTiamat/dovela/contrib/sqldovela => ./third_party/sqldovela")
}

const handleHelpers = `
func purgePool(ctx context.Context, pool *pgxpool.Pool) { _ = pool.Exec(ctx, "DELETE FROM notes") }

func forward(ctx context.Context, pool *pgxpool.Pool) { purgePool(ctx, pool) }

func forwardLate(ctx context.Context, pool *pgxpool.Pool) { runLate(ctx, pool) }

func runLate(ctx context.Context, pool *pgxpool.Pool) { _ = pool.Query(ctx, "SELECT 1") }

func selectx(ctx context.Context, dbx *sqlx.DB) { _ = dbx.SelectContext(ctx, nil, "SELECT 1") }

func prepare(ctx context.Context, conn *pgx.Conn) { _ = conn.Prepare(ctx, "notes", "SELECT 1") }

// repo keeps the pool: the constructor runs nothing.
type repo struct{ pool *pgxpool.Pool }

func newRepo(pool *pgxpool.Pool) *repo { return &repo{pool: pool} }

func health(ctx context.Context, pool *pgxpool.Pool) error { return pool.Ping(ctx) }

func loop(ctx context.Context, pool *pgxpool.Pool, n int) {
	if n > 0 {
		loop(ctx, pool, n-1)
	}
}

type poolSession struct{ *pgxpool.Pool }

func (s *Store) handle() *pgxpool.Pool { return s.pool }

// localPool is a type of the application with the names of a pool.
type localPool struct{}

func (*localPool) Exec(ctx context.Context, q string) error { return nil }
`

const handleParams = "ctx context.Context, s *Store, dbx *sqlx.DB, pool *pgxpool.Pool, conn *pgx.Conn"

// handleCases are statements on sqlx and pgx handles in a function of the
// adapter, and the places where each diagnostic starts.
func handleCases() ([]stmtCase, map[string]string) {
	var cases []stmtCase
	at := map[string]string{}
	add := func(name, stmt string, want int, message, place string) {
		cases = append(cases, stmtCase{name: name, stmt: stmt, want: want, message: message})
		if place != "" {
			at[name] = place
		}
	}
	// Reported: every statement method, on a handle that the adapter holds.
	for _, m := range sqlxStatements {
		args := "(ctx, nil, \"SELECT 1\")"
		if m == "Get" {
			args = "(nil, \"SELECT 1\")" // the stub of DOV701 declares it in full
		}
		add("sqlx "+m, "_ = s.dbx."+m+args, 1, "on *sqlx.DB,", "s.dbx")
	}
	for _, m := range poolStatements {
		add("pool "+m, "_ = s.pool."+m+"(ctx, \"SELECT 1\")", 1, "on *pgxpool.Pool,", "s.pool")
	}
	for _, m := range connStatements {
		add("conn "+m, "_ = s.conn."+m+"(ctx, \"notes\", \"SELECT 1\")", 1, "on *pgx.Conn,", "s.conn")
	}
	add("local variable", "p := s.pool\n\t_ = p.Exec(ctx, \"DELETE FROM notes\")", 1, "", "p.Exec")
	add("method expression", `_ = (*pgxpool.Pool).Exec(s.pool, ctx, "DELETE FROM notes")`, 1, "", "(*pgxpool.Pool)")
	add("embedded handle", "e := poolSession{s.pool}\n\t_ = e.Exec(ctx, \"DELETE FROM notes\")", 1, "", "e.Exec")
	add("in a closure", `func() { _ = s.pool.Exec(ctx, "DELETE FROM notes") }()`, 1, "", "s.pool")
	add("returned by a method", `_ = s.handle().Exec(ctx, "DELETE FROM notes")`, 1, "", "s.handle()")
	add("two statements", "_ = s.pool.Exec(ctx, \"DELETE FROM notes\")\n\t_ = s.dbx.Get(nil, \"SELECT 1\")", 2, "", "")
	add("passed to a helper", `purgePool(ctx, s.pool)`, 1, "on *pgxpool.Pool,", "s.pool")
	add("passed two helpers away", `forward(ctx, s.pool)`, 1, "", "s.pool")
	add("passed to a helper declared before the one that runs", `forwardLate(ctx, s.pool)`, 1, "", "s.pool")
	add("sqlx handle passed to a helper", `selectx(ctx, s.dbx)`, 1, "on *sqlx.DB,", "s.dbx")
	add("connection passed to a helper", `prepare(ctx, s.conn)`, 1, "on *pgx.Conn,", "s.conn")

	// Not reported: the handle is a parameter of a function that is not a
	// method, so it is the caller's.
	add("pool parameter", `_ = pool.Exec(ctx, "DELETE FROM notes")`, 0, "", "")
	add("sqlx parameter", `_ = dbx.Get(nil, "SELECT 1")`, 0, "", "")
	add("connection parameter", `_ = conn.Exec(ctx, "SELECT 1")`, 0, "", "")
	add("parameter in a closure", `func() { _ = pool.Exec(ctx, "DELETE FROM notes") }()`, 0, "", "")
	add("parameter passed on", `purgePool(ctx, pool)`, 0, "", "")
	// Not reported: nothing runs.
	for _, m := range quiet {
		add("pool "+m, "_ = s.pool."+m+"(ctx)", 0, "", "")
		add("sqlx "+m, "_ = s.dbx."+m+"(ctx)", 0, "", "")
		add("conn "+m, "_ = s.conn."+m+"(ctx)", 0, "", "")
	}
	add("sqlx DriverName", `_ = s.dbx.DriverName()`, 0, "", "")
	add("sqlx Rebind", `_ = s.dbx.Rebind("SELECT ?")`, 0, "", "")
	add("stored by a constructor", `_ = newRepo(s.pool)`, 0, "", "")
	add("passed to a helper that only pings", `_ = health(ctx, s.pool)`, 0, "", "")
	add("passed to a helper that runs nothing", `loop(ctx, s.pool, 3)`, 0, "", "")
	add("compared", `_ = s.pool == nil`, 0, "", "")
	add("kept in a variable", "p := s.pool\n\t_ = p", 0, "", "")
	// Not reported: the unit of work, and types of the application.
	add("through the unit of work", `_ = sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, "SELECT 1").Err()`, 0, "", "")
	add("a type of the application with the same method", `_ = (&localPool{}).Exec(ctx, "DELETE FROM notes")`, 0, "", "")
	return cases, at
}

// TestForeignHandles: a statement on a *sqlx.DB, a *pgxpool.Pool or a
// *pgx.Conn never joins the unit of work, and is reported where it runs
// (DOV502). It is a warning: simulations stay on.
func TestForeignHandles(t *testing.T) {
	t.Parallel()
	cases, at := handleCases()
	f, extra := handleApp(t, handleHelpers, true)
	res := runStmtsAt(t, f, memory, handleParams, "DOV502", cases, at, extra...)
	want := 0
	for _, c := range cases {
		want += c.want
	}
	got := diagnosticsOf(res, "DOV502")
	if len(got) != want {
		t.Errorf("%d DOV502 diagnostics in the application, want %d (the helpers get none): %v", len(got), want, got)
	}
	for _, d := range got {
		if d.Severity != analyzer.Warning || !strings.Contains(d.Message, "which never joins the request's unit of work") ||
			!strings.Contains(d.Hint, "sqldovela.Conn(ctx, db) or gormdovela.Conn(ctx, db)") || !strings.Contains(d.Hint, "simulation.disabled") {
			t.Errorf("DOV502: %s", d)
		}
	}
	if !res.Manifest.Simulation.Safe || !endpoint(res.Manifest, "notes.get").Simulable {
		t.Errorf("DOV502 turned simulations off: %+v", res.Manifest.Simulation)
	}
	if len(res.Manifest.Simulation.Warnings) != want {
		t.Errorf("simulation.warnings has %d entries, want one for each of the %d places: %v", len(res.Manifest.Simulation.Warnings), want, res.Manifest.Simulation.Warnings)
	}
}

// The rule needs a unit of work to leave: without gormdovela or sqldovela,
// or with simulation.disabled, the same statements are not reported, and the
// manifest names no place.
func TestForeignHandlesNeedAUnitOfWork(t *testing.T) {
	t.Parallel()
	cases, _ := handleCases()
	for i := range cases {
		cases[i].want = 0
		if strings.Contains(cases[i].stmt, "sqldovela.") {
			cases[i].stmt = "_ = ctx"
		}
	}
	for name, build := range map[string]func() (testmod.Files, []string){
		"no database integration": func() (testmod.Files, []string) { return handleApp(t, handleHelpers, false) },
		"simulation.disabled": func() (testmod.Files, []string) {
			f, extra := handleApp(t, handleHelpers, true)
			f.Replace(t, cfg, `"security":`, `"simulation": {"disabled": true},
  "security":`)
			return f, extra
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, extra := build()
			res := runStmts(t, f, memory, handleParams, "DOV502", slices.Clone(cases), extra...)
			if got := diagnosticsOf(res, "DOV502"); len(got) != 0 {
				t.Errorf("DOV502: %v", got)
			}
			data, err := json.Marshal(res.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), `"simulation_warnings"`) || len(res.Manifest.Simulation.Warnings) != 0 {
				t.Errorf("the manifest names places although the rule is off")
			}
		})
	}
}

// A method is checked where it runs the statement: its handle parameter is
// not the caller's, and the call that passes the handle is not reported.
func TestForeignHandlesInMethods(t *testing.T) {
	t.Parallel()
	const methods = `
type repo struct{ pool *pgxpool.Pool }

func (r *repo) purge(ctx context.Context) error {
	return r.pool.Exec(ctx, "DELETE FROM notes")
}

func (r *repo) with(ctx context.Context, pool *pgxpool.Pool) error {
	return pool.Exec(ctx, "DELETE FROM notes")
}

func (s *Store) sweep(ctx context.Context) error {
	r := &repo{pool: s.pool}
	return r.with(ctx, s.pool)
}
`
	f, extra := handleApp(t, methods, true)
	res := run(t, f, extra...)
	got := diagnosticsOf(res, "DOV502")
	lines := strings.Split(f[memory], "\n")
	var places []string
	for _, d := range got {
		places = append(places, strings.TrimSpace(lines[d.Pos.Line-1])+fmt.Sprintf(" @%d", d.Pos.Column))
		if !strings.Contains(d.Message, "memory.repo).") {
			t.Errorf("the message does not name the method: %s", d)
		}
	}
	want := []string{`return r.pool.Exec(ctx, "DELETE FROM notes") @9`, `return pool.Exec(ctx, "DELETE FROM notes") @9`}
	if !slices.Equal(places, want) {
		t.Errorf("DOV502 at %q, want %q", places, want)
	}
}

// A use case and a handler are checked like an adapter.
func TestForeignHandlesInOtherLayers(t *testing.T) {
	t.Parallel()
	f, extra := handleApp(t, "", true)
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif err := s.pool.Exec(ctx, \"UPDATE notes SET seen = 1\"); err != nil {\n\t\treturn nil, err\n\t}\n\treturn s.store.Find(ctx, id)")
	res := run(t, f, extra...)
	got := diagnosticsOf(res, "DOV502")
	lines := strings.Split(f[app], "\n")
	if len(got) != 1 || got[0].Pos.Filename != app || !strings.HasPrefix(lines[got[0].Pos.Line-1][got[0].Pos.Column-1:], "s.pool.Exec(") {
		t.Fatalf("DOV502: %v, want one at s.pool.Exec in the use case", got)
	}
	if want := "(*example.com/notes/internal/app.Service).Note runs a statement on *pgxpool.Pool, which never joins the request's unit of work"; got[0].Message != want {
		t.Errorf("message %q, want %q", got[0].Message, want)
	}
	if analyzer.HasErrors(res.Diagnostics) || len(res.Diagnostics) != 1 {
		t.Errorf("diagnostics: %v", res.Diagnostics)
	}
	// The endpoint reaches the use case: its page names the place, and it
	// can still be simulated.
	ep := endpoint(res.Manifest, "notes.get")
	entry := fmt.Sprintf("%s:%d Note (DOV502)", app, got[0].Pos.Line)
	if !ep.Simulable || !res.Manifest.Simulation.Safe || len(res.Manifest.Simulation.Reasons) != 0 {
		t.Errorf("simulations changed: %+v, simulable %v", res.Manifest.Simulation, ep.Simulable)
	}
	if !slices.Equal(ep.SimulationWarnings, []string{entry}) || !slices.Equal(res.Manifest.Simulation.Warnings, []string{entry}) {
		t.Errorf("simulation_warnings %q and simulation.warnings %q, want %q in both", ep.SimulationWarnings, res.Manifest.Simulation.Warnings, entry)
	}
}

// The methods that *sqlx.DB gets from the *sql.DB it embeds stay with the
// rule of database/sql: an error in an adapter, as in v1.2.0, and no DOV502.
func TestForeignHandlesLeaveDatabaseSQL(t *testing.T) {
	t.Parallel()
	f, extra := handleApp(t, "\nfunc (s *Store) purge(ctx context.Context) {\n\t_, _ = s.dbx.ExecContext(ctx, \"DELETE FROM notes\")\n}\n", true)
	f.Replace(t, "third_party/sqlx/sqlx.go", "import \"context\"\n\n// DB is a stub handle.\ntype DB struct{}", "import (\n\t\"context\"\n\t\"database/sql\"\n)\n\n// DB is a stub handle.\ntype DB struct{ *sql.DB }")
	res := run(t, f, extra...)
	if got := diagnosticsOf(res, "DOV502"); len(got) != 0 {
		t.Errorf("DOV502: %v", got)
	}
	got := diagnosticsOf(res, "DOV500")
	if len(got) != 1 || got[0].Severity != analyzer.Error {
		t.Errorf("DOV500: %v, want the error of v1.2.0", got)
	}
	if res.Manifest != nil && (res.Manifest.Simulation.Safe || len(res.Manifest.Simulation.Warnings) != 0) {
		t.Errorf("simulation %+v", res.Manifest.Simulation)
	}
}

// TestForeignHandleAsQueryInterface: a handle that becomes a query interface
// runs the statements of the code that receives it (queries.New(r.pool), the
// DBTX of sqlc), so it is reported where it is passed. A parameter stays the
// caller's, and an interface without a statement method is no query handle.
func TestForeignHandleAsQueryInterface(t *testing.T) {
	t.Parallel()
	const extra = `
// querier is the interface of generated queries.
type querier interface{ Query(args ...any) error }

type queries struct{ db querier }

func newQueries(db querier) *queries { return &queries{db: db} }

func (q *queries) purge(ctx context.Context) error { return q.db.Query(ctx, "DELETE FROM notes") }

// execer is the interface of queries generated for database/sql.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func newSQLQueries(db execer) int { return 0 }

// queryerx is an interface of sqlx.
type queryerx interface{ Queryx(args ...any) error }

func selectAll(q queryerx) {}

type pinger interface{ Ping(args ...any) error }

func check(p pinger) {}

func keep(v any) {}

// newStore gets the pool from its caller.
func newStore(pool *pgxpool.Pool) *queries { return newQueries(pool) }
`
	cases := []stmtCase{
		// Reported.
		{"pool handed to generated queries", `_ = newQueries(s.pool).purge(ctx)`, 1, "on *pgxpool.Pool,", "//dovela:nosimulate"},
		{"connection handed to generated queries", `_ = newQueries(s.conn)`, 1, "on *pgx.Conn,", ""},
		{"sqlx handle handed to queries of database/sql", `_ = newSQLQueries(s.dbx)`, 1, "on *sqlx.DB,", "sqldovela.Conn(ctx, db.DB)"},
		{"sqlx handle as an interface of sqlx", `selectAll(s.dbx)`, 1, "on *sqlx.DB,", ""},
		{"copy of the handle of the adapter", "p := s.pool\n\t_ = newQueries(p)", 1, "", ""},
		// Not reported: the handle is the caller's.
		{"parameter handed on", `_ = newQueries(pool)`, 0, "", ""},
		{"constructor that hands its parameter on", `_ = newStore(s.pool)`, 0, "", ""},
		// Not reported: no query handle.
		{"interface without a statement method", `check(s.pool)`, 0, "", ""},
		{"any", `keep(s.pool)`, 0, "", ""},
	}
	at := map[string]string{
		"pool handed to generated queries":              "s.pool",
		"connection handed to generated queries":        "s.conn",
		"sqlx handle handed to queries of database/sql": "s.dbx",
		"sqlx handle as an interface of sqlx":           "s.dbx",
		"copy of the handle of the adapter":             "p)",
	}
	f, lines := handleApp(t, extra, true)
	f.Replace(t, "third_party/sqlx/sqlx.go", "import \"context\"\n\n// DB is a stub handle.\ntype DB struct{}", "import (\n\t\"context\"\n\t\"database/sql\"\n)\n\n// DB is a stub handle.\ntype DB struct{ *sql.DB }")
	res := runStmtsAt(t, f, memory, handleParams, "DOV502", cases, at, lines...)
	if got := diagnosticsOf(res, "DOV502"); len(got) != 5 {
		t.Errorf("%d DOV502 diagnostics in the application, want 5 (newStore gets none): %v", len(got), got)
	}
	if !res.Manifest.Simulation.Safe {
		t.Errorf("simulations are off: %+v", res.Manifest.Simulation)
	}
}

// TestForeignHandleOwners: the handles of the caller. The parameter of a
// function literal is the handle of whoever calls the literal, as in the
// callbacks of pgx; a copy of a parameter and the variable of a range over a
// list of them are the parameter still. A variable or a parameter that gets
// a handle of the adapter is not the caller's.
func TestForeignHandleOwners(t *testing.T) {
	t.Parallel()
	const extra = `
func viaCopy(ctx context.Context, pool *pgxpool.Pool) {
	p := pool
	_ = p.Exec(ctx, "DELETE FROM notes")
}

func each(ctx context.Context, pools ...*pgxpool.Pool) {
	for _, p := range pools {
		_ = p.Exec(ctx, "SELECT 1")
	}
}

func first(ctx context.Context, pools []*pgxpool.Pool) { _ = pools[0].Exec(ctx, "SELECT 1") }

func stored(pools ...*pgxpool.Pool) int { return len(pools) }

// shared is a pool of the adapter, whoever sets it.
var shared *pgxpool.Pool

// afterConnect is the callback of a pool: a method builds it.
func (s *Store) afterConnect() func(context.Context, *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error { return conn.Query(ctx, "SET search_path TO notes") }
}
`
	cases := []stmtCase{
		// Not reported: the handle is the caller's.
		{"parameter of a callback", "cb := func(ctx context.Context, c *pgx.Conn) error { return c.Query(ctx, \"SET search_path TO notes\") }\n\t_ = cb", 0, "", ""},
		{"copy of a parameter", "p := pool\n\t_ = p.Exec(ctx, \"DELETE FROM notes\")", 0, "", ""},
		{"copy of a copy", "p := pool\n\tq := p\n\t_ = q.Exec(ctx, \"DELETE FROM notes\")", 0, "", ""},
		{"variable declared first", "var p *pgxpool.Pool\n\tp = pool\n\t_ = p.Exec(ctx, \"DELETE FROM notes\")", 0, "", ""},
		{"range over a list parameter", "for _, p := range pools {\n\t\t_ = p.Exec(ctx, \"SELECT 1\")\n\t}", 0, "", ""},
		{"element of a list parameter", `_ = pools[0].Exec(ctx, "SELECT 1")`, 0, "", ""},
		{"list passed on", `each(ctx, pools...)`, 0, "", ""},
		{"list passed to a helper that reads an element", `first(ctx, pools)`, 0, "", ""},
		{"parameter passed in a list", `each(ctx, pool)`, 0, "", ""},
		{"stored by a function with a list", `_ = stored(s.pool, s.pool)`, 0, "", ""},
		// Reported: the handle of the adapter, in the function or passed.
		{"copy that gets the handle of the adapter", "p := pool\n\tp = s.pool\n\t_ = p.Exec(ctx, \"DELETE FROM notes\")", 1, "", ""},
		{"parameter that gets the handle of the adapter", "pool = s.pool\n\t_ = pool.Exec(ctx, \"DELETE FROM notes\")", 1, "", ""},
		{"handle of the adapter in a function literal", "_ = func() error { return s.conn.Query(ctx, \"SELECT 1\") }()", 1, "", ""},
		{"package-level variable that gets a parameter", "shared = pool\n\t_ = shared.Exec(ctx, \"DELETE FROM notes\")", 1, "", ""},
		{"passed to a helper that copies it", `viaCopy(ctx, s.pool)`, 1, "", ""},
		{"passed in a list", `each(ctx, s.pool)`, 1, "", ""},
		{"second of a list", `each(ctx, pool, s.pool)`, 1, "", ""},
	}
	at := map[string]string{
		"copy that gets the handle of the adapter":      "p.Exec",
		"parameter that gets the handle of the adapter": "pool.Exec",
		"package-level variable that gets a parameter":  "shared.Exec",
		"passed to a helper that copies it":             "s.pool",
		"passed in a list":                              "s.pool",
		"second of a list":                              "s.pool",
	}
	f, lines := handleApp(t, extra, true)
	res := runStmtsAt(t, f, memory, handleParams+", pools []*pgxpool.Pool", "DOV502", cases, at, lines...)
	if got := diagnosticsOf(res, "DOV502"); len(got) != 7 {
		t.Errorf("%d DOV502 diagnostics in the application, want 7 (the helpers and the callback of the method get none): %v", len(got), got)
	}
}

// A call can give a function all its arguments, f(g()): the rule reads the
// handle of a method expression, and nothing from the results of g.
func TestForeignHandlesWithTupleArguments(t *testing.T) {
	t.Parallel()
	const extra = `
func poolAnd() (*pgxpool.Pool, context.Context, string) { return nil, context.Background(), "DELETE FROM notes" }

func ctxAndPool() (context.Context, *pgxpool.Pool) { return context.Background(), nil }
`
	cases := []stmtCase{
		{"method expression with every argument from one call", `_ = (*pgxpool.Pool).Exec(poolAnd())`, 1, "on *pgxpool.Pool,", ""},
		{"helper with every argument from one call", `purgePool(ctxAndPool())`, 0, "", ""},
	}
	f, lines := handleApp(t, handleHelpers+extra, true)
	runStmts(t, f, memory, handleParams, "DOV502", cases, lines...)
}
