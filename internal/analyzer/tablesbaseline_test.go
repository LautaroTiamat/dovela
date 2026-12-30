package analyzer_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The tables that release v1.2.0 documented, kept as files.
//
// testdata/tables_v120 holds, for each application below and for both
// examples, what the analyzer of v1.2.0 said about tables: the tables of
// each step and of each port method, the data model, the responses of each
// endpoint, whether it can be simulated, and the diagnostics. The files were
// written by this test with the table code of v1.2.0 (the commit that added
// this file changed nothing else) and must never be written again:
// TestTablesSinceV120 compares the analyzer of today with them, and every
// line that differs must be in tableChanges, with the reason. A line that
// differs and is not listed there fails the test, and so does a listed line
// that no longer differs.
//
// DOVELA_RECORD_TABLES_V120=1 wrote the files. It is kept only to show how
// they were made.

// tableCase is one statement of a table application: an endpoint, a use
// case and a method of the outbound port, all named Q plus name.
type tableCase struct {
	name string
	// body is the body of the adapter method, without its last line
	// "return nil". ctx and the store s are in scope.
	body string
}

// tableApp is an application with one endpoint for each case.
type tableApp struct {
	name    string
	imports []string // of the adapter file, besides context
	fields  string   // of the store
	extra   string   // declarations added to the adapter file
	cases   []tableCase
	// stubs writes the third-party modules and returns the go.mod lines.
	stubs func(f testmod.Files) []string
}

// build returns the files of the application and its go.mod lines.
func (a tableApp) build(t testing.TB) (testmod.Files, []string) {
	t.Helper()
	f := testmod.Base()
	f.Replace(t, cfg, `"security":`, `"database": {"outages": true, "conflicts": true},
  "security":`)
	var port, uses, handlers, methods strings.Builder
	for _, c := range a.cases {
		fmt.Fprintf(&port, "\t// Q%s runs one statement.\n\tQ%s(ctx context.Context) error\n", c.name, c.name)
		fmt.Fprintf(&uses, "\n// Q%[1]s runs one statement.\nfunc (r *Runner) Q%[1]s(ctx context.Context) error { return r.store.Q%[1]s(ctx) }\n", c.name)
		fmt.Fprintf(&handlers, "\n// Q%[1]s runs one statement.\n//\n//dovela:route GET /q/%[2]s\nfunc (h *RunHandler) Q%[1]s(ctx context.Context) error { return h.runs.Q%[1]s(ctx) }\n", c.name, strings.ToLower(c.name))
		fmt.Fprintf(&methods, "\n// Q%s runs one statement.\nfunc (s *RunStore) Q%s(ctx context.Context) error {\n\t%s\n\treturn nil\n}\n", c.name, c.name, c.body)
	}
	f[ports] += "\n// Runs runs statements.\ntype Runs interface {\n" + port.String() + "}\n\n// RunStore runs statements on the database.\ntype RunStore interface {\n" + port.String() + "}\n"
	f["internal/app/runs.go"] = `package app

import (
	"context"

	"example.com/notes/internal/ports"
)

// Runner implements the Runs use cases.
type Runner struct {
	store ports.RunStore
}

// NewRunner returns the use cases.
func NewRunner(store ports.RunStore) *Runner { return &Runner{store: store} }
` + uses.String()
	f["internal/rest/runs.go"] = `package rest

import (
	"context"

	"example.com/notes/internal/ports"
)

// RunHandler serves the run endpoints.
type RunHandler struct {
	runs ports.Runs
}

// NewRunHandler returns the run endpoints.
func NewRunHandler(runs ports.Runs) *RunHandler { return &RunHandler{runs: runs} }
` + handlers.String()
	imports := "\t\"context\"\n"
	for _, imp := range a.imports {
		imports += "\t" + strconv.Quote(imp) + "\n"
	}
	f["internal/memory/runs.go"] = "package memory\n\nimport (\n" + imports + ")\n\n// RunStore runs statements.\ntype RunStore struct {\n" + a.fields + "}\n\n// NewRunStore returns the store.\nfunc NewRunStore() *RunStore { return &RunStore{} }\n" + methods.String() + a.extra
	var lines []string
	if a.stubs != nil {
		lines = a.stubs(f)
	}
	return f, lines
}

// tableGormStub adds to gormStub the calls that the table applications use.
const tableGormStub = `package gorm

import "time"

// Raw is a stub query.
func (db *DB) Raw(sql string, values ...any) *DB { return db }

// Exec is a stub statement.
func (db *DB) Exec(sql string, values ...any) *DB { return db }

// Scan is a stub.
func (db *DB) Scan(dest any) *DB { return db }

// Model is a stub of the base model.
type Model struct {
	ID        uint
	CreatedAt time.Time
	UpdatedAt time.Time
}
`

// tableSQLDovelaStub is sqlDovelaStub with a wider Querier.
const tableSQLDovelaStub = `// Package sqldovela is a test stub.
package sqldovela

import (
	"context"
	"database/sql"
)

// Querier is a stub.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Conn is a stub.
func Conn(ctx context.Context, db *sql.DB) Querier { return db }
`

func tableGormStubs(f testmod.Files) []string {
	for p, content := range gormStub {
		f["third_party/gorm/"+p] = content
	}
	f["third_party/gorm/tables.go"] = tableGormStub
	for p, content := range gormDovelaStub {
		f["third_party/gormdovela/"+p] = content
	}
	return []string{
		"require gorm.io/gorm v1.0.0", "replace gorm.io/gorm => ./third_party/gorm",
		"require github.com/LautaroTiamat/dovela/contrib/gormdovela v1.0.0",
		"replace github.com/LautaroTiamat/dovela/contrib/gormdovela => ./third_party/gormdovela",
	}
}

func tableSQLStubs(f testmod.Files) []string {
	f["third_party/sqldovela/go.mod"] = sqlDovelaStub["go.mod"]
	f["third_party/sqldovela/sqldovela.go"] = tableSQLDovelaStub
	return []string{
		"require github.com/LautaroTiamat/dovela/contrib/sqldovela v1.0.0",
		"replace github.com/LautaroTiamat/dovela/contrib/sqldovela => ./third_party/sqldovela",
	}
}

// tableStatements are constant statements, each run through GORM, through
// database/sql and through a handle that the analyzer does not know.
var tableStatements = []struct{ name, sql string }{
	// The statements of the applications of the other tests and of the examples.
	{"Select", "SELECT id, text FROM notes WHERE id = $1"},
	{"Insert", "INSERT INTO notes (text) VALUES (?)"},
	{"Update", "UPDATE notes SET text = ? WHERE id = ?"},
	{"Delete", "DELETE FROM notes WHERE id = ?"},
	{"Exists", "SELECT EXISTS (SELECT 1 FROM notes WHERE text = ?)"},
	{"Count", "SELECT count(*) FROM tags WHERE note_id = ?"},
	{"Named", "-- name: GetNote :one\nSELECT id, text FROM notes WHERE id = $1"},
	{"CreateTable", "CREATE TABLE IF NOT EXISTS notes (id INTEGER)"},
	// Names.
	{"Schema", "SELECT * FROM dbo.Books b JOIN [dbo].[Authors] a ON a.id = b.author_id"},
	{"Quoted", "SELECT * FROM \"Notes\" JOIN `tags` ON 1 = 1"},
	{"Database", "SELECT * FROM shop.dbo.notes"},
	{"Temp", "SELECT * FROM #temp"},
	// Aliases.
	{"UpdateAlias", "UPDATE b SET title = 'x' FROM books b JOIN authors a ON a.id = b.author_id"},
	{"UpdateAs", "UPDATE notes AS n SET text = '' WHERE n.id = 1"},
	{"DeleteAlias", "DELETE n FROM notes n JOIN tags t ON t.note_id = n.id"},
	{"DeleteUsing", "DELETE FROM tags USING notes WHERE tags.note_id = notes.id"},
	{"UpdateShadow", "UPDATE b SET x = (SELECT max(y) FROM other b)"},
	{"UpdateSelf", "UPDATE notes SET text = '' FROM notes JOIN tags t ON t.note_id = notes.id"},
	// An operation for each table.
	{"InsertSelect", "INSERT INTO archive SELECT * FROM notes"},
	{"InsertSelf", "INSERT INTO notes (text) SELECT text FROM notes WHERE id = 1"},
	{"DeleteSub", "DELETE FROM notes WHERE id IN (SELECT note_id FROM tags)"},
	{"DeleteSelf", "DELETE FROM notes WHERE id IN (SELECT id FROM notes WHERE id > 1)"},
	{"UpdateSub", "UPDATE notes SET text = (SELECT max(name) FROM tags)"},
	{"Merge", "MERGE INTO stock AS s USING incoming AS i ON s.id = i.id WHEN MATCHED THEN UPDATE SET qty = i.qty"},
	{"SelectInto", "SELECT * INTO backup FROM notes"},
	{"Replace", "REPLACE INTO stock (id) VALUES (1)"},
	{"Multi", "DELETE FROM tags; SELECT * FROM notes"},
	{"Conflict", "INSERT INTO notes (id) VALUES (1) ON CONFLICT (id) DO UPDATE SET text = EXCLUDED.text"},
	{"Duplicate", "INSERT INTO notes (id) VALUES (?) ON DUPLICATE KEY UPDATE text = VALUES(text)"},
	// Names defined by WITH.
	{"With", "WITH recent AS (SELECT * FROM notes WHERE id > 1) SELECT * FROM recent"},
	{"WithDelete", "WITH old AS (SELECT id FROM notes WHERE id < 10) DELETE FROM tags WHERE note_id IN (SELECT id FROM old)"},
	{"WithWrites", "WITH moved AS (DELETE FROM notes RETURNING *) INSERT INTO archive SELECT * FROM moved"},
	{"WithShadow", "WITH notes AS (SELECT * FROM notes WHERE id > 1) SELECT * FROM notes"},
	{"WithTarget", "WITH d AS (SELECT id FROM notes) DELETE FROM d WHERE id > 1"},
	{"Recursive", "WITH RECURSIVE tree AS (SELECT id FROM nodes UNION ALL SELECT n.id FROM nodes n JOIN tree t ON n.parent = t.id) SELECT * FROM tree"},
	// Joins and subqueries.
	{"Comma", "SELECT * FROM notes n, tags t WHERE t.note_id = n.id"},
	{"Subquery", "SELECT * FROM (SELECT id FROM notes) sub"},
	{"Union", "(SELECT id FROM notes) UNION (SELECT id FROM tags)"},
	{"JoinUsing", "SELECT * FROM notes JOIN tags USING (id)"},
	// Words that are not tables.
	{"Extract", "SELECT EXTRACT(epoch FROM now())"},
	{"ExtractFrom", "SELECT EXTRACT(YEAR FROM created_at), SUBSTRING(text FROM 2 FOR 3) FROM notes"},
	{"Distinct", "SELECT a IS DISTINCT FROM b FROM notes"},
	{"ForUpdate", "SELECT * FROM notes WHERE id = 1 FOR UPDATE"},
	{"Function", "SELECT * FROM generate_series(1, 10) g"},
	{"InString", "UPDATE notes SET text = 'FROM fake JOIN x' WHERE id = 1"},
	{"InComment", "SELECT * FROM notes -- not FROM here\n/* nor FROM there */"},
	// Other verbs.
	{"Explain", "EXPLAIN SELECT * FROM notes"},
	{"Show", "SHOW COLUMNS FROM notes"},
	{"CreateAs", "CREATE TABLE copy AS SELECT * FROM notes"},
	{"Call", "CALL refresh_totals()"},
	{"Truncate", "TRUNCATE TABLE notes"},
	// Statements that the reader of v1.2.0 for database/sql does not follow
	// and the one for GORM did.
	{"Hint", "SELECT * FROM notes (NOLOCK) WHERE id = 1"},
	{"Statistics", "SELECT * FROM statistics"},
	{"NoCount", "SET NOCOUNT ON UPDATE notes SET text = ''"},
	{"Event", "CREATE EVENT e ON SCHEDULE EVERY 1 DAY DO UPDATE notes SET text = ''"},
	{"Escaped", `SELECT 'it\'s' FROM notes`},
	{"HashOperator", "SELECT a # b FROM notes"},
	{"Top", "DELETE TOP (10) FROM notes WHERE id IN (SELECT note_id FROM tags)"},
	{"InsertNoInto", "INSERT archive SELECT * FROM notes"},
}

// dynamicCases build their SQL at run time. RUN( stands for the call that
// runs the text.
var dynamicCases = []tableCase{
	{"Where", `RUN("SELECT * FROM notes WHERE " + s.filter)`},
	{"OrderBy", `RUN(fmt.Sprintf("SELECT * FROM notes ORDER BY %s", s.filter))`},
	{"Table", `RUN("SELECT * FROM " + s.table)`},
	{"Suffix", `RUN("SELECT * FROM notes_" + s.table)`},
	{"Prefix", `RUN("SELECT * FROM " + s.table + ".notes")`},
	{"Optional", `q := "SELECT * FROM notes n JOIN tags t ON t.note_id = n.id"
	if s.strict {
		q += " WHERE n.id > 1"
	}
	RUN(q)`},
	{"Branches", `var q string
	if s.strict {
		q = "SELECT * FROM notes"
	} else {
		q = "SELECT * FROM archive"
	}
	RUN(q)`},
	{"Builder", `var b strings.Builder
	b.WriteString("SELECT id")
	b.WriteString(", " + s.filter)
	b.WriteByte(' ')
	fmt.Fprintf(&b, "FROM %s n", "notes")
	b.WriteString(" JOIN tags t ON t.note_id = n.id")
	RUN(b.String())`},
	{"Helper", `RUN(baseQuery() + " WHERE n.id = ?")`},
	{"Nine", `a := "SELECT * FROM notes"
	switch s.table {
	case "a":
		a = "SELECT * FROM tags"
	case "b":
		a = "SELECT * FROM archive"
	}
	b := " WHERE id = 1"
	switch s.filter {
	case "a":
		b = " WHERE id = 2"
	case "b":
		b = " WHERE id = 3"
	}
	RUN(a + b)`},
	{"Loop", `RUN(loop(3))`},
	{"Verb", `RUN(s.filter + " FROM notes")`},
	{"ConstTable", `RUN(fmt.Sprintf("SELECT * FROM %s WHERE id = ?", notesTable))`},
	{"LocalTable", `t := "notes"
	RUN(fmt.Sprintf("SELECT * FROM %s WHERE id = %d", t, 1))`},
	{"Glued", `q := "SELECT * FROM notes"
	if s.strict {
		q += "_archive"
	}
	RUN(q)`},
	{"WriteTarget", `RUN(fmt.Sprintf("DELETE FROM %s WHERE id IN (SELECT note_id FROM tags)", s.table))`},
	{"PackageVar", `RUN("SELECT * FROM " + tagsVar + " WHERE id = ?")`},
	{"Reassigned", `q := "SELECT * FROM notes"
	q += " WHERE id > 1"
	RUN(q)
	q = "SELECT * FROM tags"
	RUN(q)`},
	{"Parameter", `s.byParameter(ctx, "id > 1")`},
	{"BoundValue", `RUN("SELECT * FROM notes WHERE text = ? AND " + s.filter, "active")`},
	{"Write", `RUN("UPDATE notes SET text = ? WHERE " + s.filter)`},
	{"Converted", `RUN(string(query("SELECT * FROM notes WHERE " + s.filter)))`},
	{"Field", `RUN(s.text)`},
}

const dynamicExtra = `
const notesTable = "notes"

var tagsVar = "tags"

type query string

func baseQuery() string { return "SELECT * FROM notes n JOIN tags t ON t.note_id = n.id" }

func loop(n int) string {
	if n == 0 {
		return "SELECT * FROM notes"
	}
	return loop(n-1) + " "
}

func (s *RunStore) byParameter(ctx context.Context, where string) {
	RUN("SELECT * FROM notes WHERE " + where)
}
`

// tableModels declares GORM models: names of tables, many-to-many
// relations and embedded structs.
const tableModels = `package memory

import "time"

// Stamps are the columns that several models share.
type Stamps struct {
	CreatedAt time.Time ` + "`gorm:\"index\"`" + `
}

// User has every kind of many-to-many relation.
type User struct {
	Stamps
	ID uint ` + "`gorm:\"primarykey\"`" + `
	// Languages are the languages of the user.
	Languages []Language ` + "`gorm:\"many2many:user_languages\"`" + `
	Roles     []Role     ` + "`gorm:\"many2many:user_roles;joinForeignKey:UserRefer;joinReferences:RoleRefer\"`" + `
	Friends   []*User    ` + "`gorm:\"many2many:user_friends\"`" + `
	Profiles  []Profile  ` + "`gorm:\"many2many:user_profiles;foreignKey:Refer;joinForeignKey:UserReferID;references:UserRefer;joinReferences:ProfileRefer\"`" + `
	Refer     uint       ` + "`gorm:\"index:,unique\"`" + `
	Things    []Thing    ` + "`gorm:\"many2many:user_things\"`" + `
	Items     []Item     ` + "`gorm:\"many2many:order_items\"`" + `
}

// TableName is a literal.
func (User) TableName() string { return "app_users" }

// Language is declared on both sides of its relation.
type Language struct {
	Code  string ` + "`gorm:\"primarykey\"`" + `
	Users []User ` + "`gorm:\"many2many:user_languages\"`" + `
}

const languageTable = "langs"

// TableName is a named constant.
func (Language) TableName() string { return languageTable }

// Role is a role.
type Role struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// TableName is a constant expression.
func (Role) TableName() string { return "app_" + "roles" }

// Profile has a key that is not its primary key.
type Profile struct {
	ID        uint ` + "`gorm:\"primarykey\"`" + `
	UserRefer uint ` + "`gorm:\"index:,unique\"`" + `
}

var testing bool

// TableName returns after an if.
func (Profile) TableName() string {
	if testing {
		return "test_profiles"
	}
	return "profile_rows"
}

// Thing is not a model.
type Thing struct{ Name string }

// Item is an item.
type Item struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

var itemTable = "items_v2"

// TableName is a package variable that nothing changes.
func (Item) TableName() string { return itemTable }

// OrderItem is the model of a join table.
type OrderItem struct {
	UserID uint ` + "`gorm:\"primarykey\"`" + `
	ItemID uint ` + "`gorm:\"primarykey\"`" + `
}

// TableName is a local variable.
func (OrderItem) TableName() string {
	name := "order_items"
	return name
}

// Draft has a name that the package changes.
type Draft struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

var draftTable = "drafts_v1"

func init() { draftTable = "drafts_v2" }

// TableName is a package variable that the package changes.
func (Draft) TableName() string { return draftTable }

// Audit has a name that other packages can change.
type Audit struct {
	ID uint ` + "`gorm:\"primarykey\"`" + `
}

// AuditTable is exported.
var AuditTable = "audit_log"

// TableName is an exported package variable.
func (Audit) TableName() string { return AuditTable }

// Entry embeds a model of the application.
type Entry struct {
	Role
	Text string ` + "`gorm:\"size:100\"`" + `
}
`

// tableAppList are the applications made of cases.
func tableAppList() []tableApp {
	lit := strconv.Quote
	var gormCases, sqlCases, wrapCases []tableCase
	for _, st := range tableStatements {
		gormCases = append(gormCases, tableCase{st.name, "gormdovela.Conn(ctx, s.db).Exec(" + lit(st.sql) + ")"})
		sqlCases = append(sqlCases, tableCase{st.name, "_, _ = sqldovela.Conn(ctx, s.db).ExecContext(ctx, " + lit(st.sql) + ")"})
		wrapCases = append(wrapCases, tableCase{st.name, "_ = s.db.Exec(ctx, " + lit(st.sql) + ")"})
	}
	gormCases = append(gormCases,
		tableCase{"RawScan", "var rows []int\n\tgormdovela.Conn(ctx, s.db).Raw(\"SELECT id FROM notes n JOIN tags t ON t.note_id = n.id\").Scan(&rows)"},
		tableCase{"TwoStatements", "gormdovela.Conn(ctx, s.db).Exec(\"DELETE FROM tags\")\n\tgormdovela.Conn(ctx, s.db).Exec(\"SELECT * FROM tags\")"},
	)
	sqlCases = append(sqlCases,
		tableCase{"Query", "rows, err := sqldovela.Conn(ctx, s.db).QueryContext(ctx, \"SELECT id FROM notes n JOIN tags t ON t.note_id = n.id\", \"active\")\n\tif err != nil {\n\t\treturn err\n\t}\n\t_ = rows.Close()"},
		tableCase{"Row", "_ = sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, \"SELECT id FROM notes WHERE id = ?\", 1).Err()"},
	)
	run := func(cases []tableCase, extra, call string) ([]tableCase, string) {
		out := make([]tableCase, len(cases))
		for i, c := range cases {
			out[i] = tableCase{c.name, strings.ReplaceAll(c.body, "RUN(", call)}
		}
		return out, strings.ReplaceAll(extra, "RUN(", call)
	}
	gormDynamic, gormExtra := run(dynamicCases, dynamicExtra, "gormdovela.Conn(ctx, s.db).Exec(")
	sqlDynamic, sqlExtra := run(dynamicCases, dynamicExtra, "_, _ = sqldovela.Conn(ctx, s.db).ExecContext(ctx, ")
	const dynamicFields = "\tfilter string\n\ttable  string\n\ttext   string\n\tstrict bool\n"
	return []tableApp{
		{name: "gorm_const", imports: []string{"github.com/LautaroTiamat/dovela/contrib/gormdovela", "gorm.io/gorm"},
			fields: "\tdb *gorm.DB\n", cases: gormCases, stubs: tableGormStubs},
		{name: "gorm_dynamic", imports: []string{"fmt", "strings", "github.com/LautaroTiamat/dovela/contrib/gormdovela", "gorm.io/gorm"},
			fields: "\tdb *gorm.DB\n" + dynamicFields, cases: gormDynamic, extra: gormExtra, stubs: tableGormStubs},
		{name: "sql_const", imports: []string{"database/sql", "github.com/LautaroTiamat/dovela/contrib/sqldovela"},
			fields: "\tdb *sql.DB\n", cases: sqlCases, stubs: tableSQLStubs},
		{name: "sql_dynamic", imports: []string{"database/sql", "fmt", "strings", "github.com/LautaroTiamat/dovela/contrib/sqldovela"},
			fields: "\tdb *sql.DB\n" + dynamicFields, cases: sqlDynamic, extra: sqlExtra, stubs: tableSQLStubs},
		// A handle declared outside the layers: the analyzer of v1.2.0 lists
		// the tables of its constant statements by the name of the method,
		// and does not know that it runs statements.
		{name: "sql_wrapper", imports: []string{"example.com/notes/internal/dbx", "github.com/LautaroTiamat/dovela/contrib/sqldovela"},
			fields: "\tdb *dbx.DB\n", cases: wrapCases, extra: "\nvar _ = sqldovela.Conn\n",
			stubs: func(f testmod.Files) []string {
				f["internal/dbx/dbx.go"] = "// Package dbx wraps a database handle.\npackage dbx\n\nimport \"context\"\n\n// DB is a handle.\ntype DB struct{}\n\n// Exec runs a statement.\nfunc (*DB) Exec(ctx context.Context, query string, args ...any) error { return nil }\n"
				return tableSQLStubs(f)
			}},
	}
}

// tableApps are the applications whose tables are compared with v1.2.0.
func tableApps(t *testing.T) map[string]func() (testmod.Files, []string) {
	out := map[string]func() (testmod.Files, []string){
		"base": func() (testmod.Files, []string) { return testmod.Base(), nil },
		"gorm_findpage": func() (testmod.Files, []string) {
			return gormNotes(t, "gormdovela.Conn(ctx, s.db).Where(\"id > ?\", 0)"), []string{
				"require gorm.io/gorm v1.0.0", "replace gorm.io/gorm => ./third_party/gorm",
				"require github.com/LautaroTiamat/dovela/contrib/gormdovela v1.0.0",
				"replace github.com/LautaroTiamat/dovela/contrib/gormdovela => ./third_party/gormdovela",
			}
		},
		"sql_notes": func() (testmod.Files, []string) {
			body := "if err := newQueries(sqldovela.Conn(ctx, s.db)).getNote(ctx, id); err != nil {\n\t\treturn nil, err\n\t}\n\t_ = migrate\n\t_ = s.db.Ping()"
			return sqlNotes(t, body, dbtx, true), []string{
				"require github.com/LautaroTiamat/dovela/contrib/sqldovela v1.0.0",
				"replace github.com/LautaroTiamat/dovela/contrib/sqldovela => ./third_party/sqldovela",
			}
		},
		"gorm_models": func() (testmod.Files, []string) {
			f := testmod.Base()
			f["internal/memory/models.go"] = tableModels
			return f, tableGormStubs(f)
		},
	}
	for _, a := range tableAppList() {
		out[a.name] = func() (testmod.Files, []string) { return a.build(t) }
	}
	return out
}

// tableAppNamed returns one of the applications of tableAppList.
func tableAppNamed(t *testing.T, name string) tableApp {
	t.Helper()
	for _, a := range tableAppList() {
		if a.name == name {
			return a
		}
	}
	t.Fatalf("no table application %q", name)
	return tableApp{}
}

// caseTables runs the analyzer on a table application and returns the
// manifest and the tables of each case, as accessText writes them: those of
// the method of the port, which the step of the use case and the step of
// the endpoint must repeat.
func caseTables(t *testing.T, a tableApp) (*model.Manifest, map[string]string) {
	t.Helper()
	f, lines := a.build(t)
	res := run(t, f, lines...)
	if res.Manifest == nil {
		t.Fatalf("%s: no manifest: %v", a.name, res.Diagnostics)
	}
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error {
			t.Errorf("%s: %s", a.name, d)
		}
	}
	m := res.Manifest
	out := map[string]string{}
	for _, p := range m.Ports {
		if p.Name != "ports.RunStore" {
			continue
		}
		for _, pm := range p.Methods {
			out[strings.TrimPrefix(pm.Name, "Q")] = accessText(pm.Tables)
		}
	}
	for _, ep := range m.Endpoints {
		name, ok := strings.CutPrefix(ep.Handler, "RunHandler.Q")
		if !ok {
			continue
		}
		var tables []model.TableAccess
		for _, s := range ep.Flow {
			tables = append(tables, s.Tables...)
		}
		if got := accessText(tables); got != out[name] {
			t.Errorf("%s: the endpoint of %s has the tables %q and the port has %q", a.name, name, got, out[name])
		}
	}
	return m, out
}

// databaseCodes are the codes of the database that the endpoint of a case
// documents, sorted.
func databaseCodes(t *testing.T, m *model.Manifest, name string) string {
	t.Helper()
	for _, ep := range m.Endpoints {
		if ep.Handler != "RunHandler.Q"+name {
			continue
		}
		var codes []string
		for _, r := range ep.Responses {
			for _, code := range r.Codes {
				if code == "database_unavailable" || code == "transaction_conflict" {
					codes = append(codes, code)
				}
			}
		}
		sort.Strings(codes)
		return strings.Join(codes, ",")
	}
	t.Fatalf("no endpoint for the case %s", name)
	return ""
}

// tableExamples are the examples of the repository, by the name of their
// file in testdata/tables_v120. Their committed manifest is what dovela
// generate writes, as dovela check verifies in each of them.
var tableExamples = map[string]string{
	"example_bookstore":     "examples/bookstore/internal/dovelagen/dovela.manifest.json",
	"example_bookstore_sql": "examples/bookstore-sql/internal/dovelagen/dovela.manifest.json",
}

// tableChanges lists, for each file of testdata/tables_v120, the lines that
// the analyzer no longer gives ("-") and the lines it gives instead ("+"),
// with the reason. Everything else must be equal to v1.2.0.
var tableChanges = map[string][]tableChange{
	"gorm_const":   caseChanges(gormConstChanges),
	"sql_const":    caseChanges(sqlConstChanges),
	"sql_wrapper":  caseChanges(sqlConstChanges),
	"gorm_dynamic": append(caseChanges(dynamicChanges), receivedText("diagnostic warning DOV701 internal/memory/runs.go:216:34 the SQL text passed to (*gorm.DB).Exec is built from values that are not constants, which risks SQL injection")),
	"sql_dynamic":  append(caseChanges(dynamicChanges), receivedText("diagnostic warning DOV701 internal/memory/runs.go:216:52 the SQL text passed to sqldovela.Querier.ExecContext is built from values that are not constants, which risks SQL injection")),
	"gorm_models":  modelChanges,
}

// receivedText is the change of byParameter, whose only caller passes a
// constant: the text that it receives is checked there (v1.3.1).
func receivedText(was string) tableChange {
	return tableChange{why: "the text received by byParameter is checked at its calls", was: []string{was}}
}

// caseChange is the change of the tables of one case of a tableApp: the
// tables of v1.2.0 and those of today, as accessText writes them.
type caseChange struct{ name, was, today, why string }

// caseChanges gives the lines of each change: the method of the port, the
// step of the use case and the step of the endpoint. A step without tables
// has no line.
func caseChanges(list []caseChange) []tableChange {
	var out []tableChange
	for _, c := range list {
		lines := func(tables string) []string {
			l := []string{"port ports.RunStore.Q" + c.name + " tables " + tables}
			if tables != "-" {
				l = append(l,
					"usecase Runs.Q"+c.name+" step 0 call RunStore.Q"+c.name+" tables "+tables,
					"endpoint RunHandler.Q"+c.name+" step 2 call RunStore.Q"+c.name+" tables "+tables)
			}
			return l
		}
		out = append(out, tableChange{why: c.why, was: lines(c.was), today: lines(c.today)})
	}
	return out
}

// The reasons of the changes. Each one is a correction that the plan of
// v1.3.0 names: the real name of a table (D1), no alias and one operation
// for each table (D2), the constant parts of SQL built at run time (D3),
// and the names and relations of models (D4).
const (
	whyRead     = "D2: a table that a statement only reads is shown with SELECT, not with the verb of the statement"
	whyAlias    = "D2: an alias is not a table, and the table it stands for is the one written; a table only read is shown with SELECT"
	whyInto     = "D2: SELECT INTO writes the table after INTO"
	whyMerge    = "D2: MERGE writes the table after INTO and reads the one after USING"
	whyEach     = "D2: each statement of a text has its own operation"
	whyWith     = "D1: a name defined by WITH is not a table"
	whyWithOps  = "D1 and D2: a name defined by WITH is not a table; each table has the operation of the statement that reaches it"
	whyNotTable = "D1: a word that follows FROM or UPDATE without naming a table is not listed"
	whyHidden   = "D1: words inside a string or a comment are not tables"
	whyLabel    = "D1: the label SQL is not used: a table has the operation of the keyword in front of it"
	whySchema   = "D1: a name keeps its database and its schema (the dbo.Books error)"
	whyMore     = "D1: a table after a comma, after USING, or with a name that starts with # is listed"
	whyBuilt    = "D3: the tables of the constant parts of SQL text built at run time are listed"
)

// gormConstChanges are the constant statements run through GORM.
var gormConstChanges = []caseChange{
	{"Comma", "notes: SELECT", "notes: SELECT; tags: SELECT", whyMore},
	{"Conflict", "SET: INSERT; notes: INSERT", "notes: INSERT", whyNotTable},
	{"CreateAs", "notes: SQL", "notes: SELECT", whyLabel},
	{"Database", "shop: SELECT", "shop.dbo.notes: SELECT", whySchema},
	{"DeleteAlias", "notes: DELETE; tags: DELETE", "notes: DELETE; tags: SELECT", whyAlias},
	{"DeleteSub", "notes: DELETE; tags: DELETE", "notes: DELETE; tags: SELECT", whyRead},
	{"DeleteUsing", "tags: DELETE", "notes: SELECT; tags: DELETE", whyMore},
	{"Distinct", "b: SELECT; notes: SELECT", "notes: SELECT", whyNotTable},
	{"Duplicate", "notes: INSERT; text: INSERT", "notes: INSERT", whyNotTable},
	{"Event", "notes: SQL", "notes: UPDATE", whyLabel},
	{"Explain", "notes: SQL", "notes: SELECT", whyLabel},
	{"Extract", "now: SELECT", "-", whyNotTable},
	{"ExtractFrom", "created_at: SELECT; notes: SELECT", "notes: SELECT", whyNotTable},
	{"Function", "generate_series: SELECT", "-", whyNotTable},
	{"InComment", "here: SELECT; notes: SELECT; there: SELECT", "notes: SELECT", whyHidden},
	{"InString", "fake: UPDATE; notes: UPDATE; x: UPDATE", "notes: UPDATE", whyHidden},
	{"InsertSelect", "archive: INSERT; notes: INSERT", "archive: INSERT; notes: SELECT", whyRead},
	{"Merge", "SET: SQL; stock: SQL", "incoming: SELECT; stock: MERGE", whyMerge},
	{"Multi", "notes: DELETE; tags: DELETE", "notes: SELECT; tags: DELETE", whyEach},
	{"Named", "notes: SQL", "notes: SELECT", whyLabel},
	{"NoCount", "notes: SQL", "notes: UPDATE", whyLabel},
	{"Recursive", "nodes: SELECT; tree: SELECT", "nodes: SELECT", whyWith},
	{"Replace", "stock: SQL", "stock: INSERT", whyLabel},
	{"Schema", "dbo: SELECT", "dbo.Authors: SELECT; dbo.Books: SELECT", whySchema},
	{"SelectInto", "backup: SELECT; notes: SELECT", "backup: INSERT; notes: SELECT", whyInto},
	{"Show", "notes: SQL", "notes: SELECT", whyLabel},
	{"Temp", "-", "#temp: SELECT", whyMore},
	{"Top", "notes: DELETE; tags: DELETE", "notes: DELETE; tags: SELECT", whyRead},
	{"Union", "notes: SQL; tags: SQL", "notes: SELECT; tags: SELECT", whyLabel},
	{"UpdateAlias", "authors: UPDATE; b: UPDATE; books: UPDATE", "authors: SELECT; books: UPDATE", whyAlias},
	{"UpdateSelf", "notes: UPDATE; tags: UPDATE", "notes: UPDATE; tags: SELECT", whyRead},
	{"UpdateShadow", "b: UPDATE; other: UPDATE", "b: UPDATE; other: SELECT", whyRead},
	{"UpdateSub", "notes: UPDATE; tags: UPDATE", "notes: UPDATE; tags: SELECT", whyRead},
	{"With", "notes: SELECT; recent: SELECT", "notes: SELECT", whyWith},
	{"WithDelete", "notes: SELECT; old: SELECT; tags: SELECT", "notes: SELECT; tags: DELETE", whyWithOps},
	{"WithTarget", "d: SELECT; notes: SELECT", "notes: DELETE", whyWithOps},
	{"WithWrites", "archive: SELECT; moved: SELECT; notes: SELECT", "archive: INSERT; notes: DELETE", whyWithOps},
}

// sqlConstChanges are the constant statements run through database/sql, and
// through a handle that the analyzer does not know. Which statements list a
// table does not change: only the names that are aliases and the operations.
var sqlConstChanges = []caseChange{
	{"DeleteAlias", "notes: DELETE; tags: DELETE", "notes: DELETE; tags: SELECT", whyRead},
	{"DeleteSub", "notes: DELETE; tags: DELETE", "notes: DELETE; tags: SELECT", whyRead},
	{"DeleteUsing", "notes: DELETE; tags: DELETE", "notes: SELECT; tags: DELETE", whyRead},
	{"InsertSelect", "archive: INSERT; notes: INSERT", "archive: INSERT; notes: SELECT", whyRead},
	{"Merge", "incoming: MERGE; stock: MERGE", "incoming: SELECT; stock: MERGE", whyMerge},
	{"Multi", "notes: DELETE; tags: DELETE", "notes: SELECT; tags: DELETE", whyEach},
	{"SelectInto", "backup: SELECT; notes: SELECT", "backup: INSERT; notes: SELECT", whyInto},
	{"Top", "notes: DELETE; tags: DELETE", "notes: DELETE; tags: SELECT", whyRead},
	{"UpdateAlias", "authors: UPDATE; b: UPDATE; books: UPDATE", "authors: SELECT; books: UPDATE", whyAlias},
	{"UpdateSelf", "notes: UPDATE; tags: UPDATE", "notes: UPDATE; tags: SELECT", whyRead},
	{"UpdateShadow", "b: UPDATE; other: UPDATE", "b: UPDATE; other: SELECT", whyRead},
	{"UpdateSub", "notes: UPDATE; tags: UPDATE", "notes: UPDATE; tags: SELECT", whyRead},
	{"WithDelete", "notes: DELETE; tags: DELETE", "notes: SELECT; tags: DELETE", whyWithOps},
	{"WithWrites", "archive: INSERT; notes: INSERT", "archive: INSERT; notes: DELETE", whyWithOps},
}

// dynamicChanges are the statements built at run time: v1.2.0 listed no
// table for any of them. The cases that are not here still list none.
var dynamicChanges = []caseChange{
	{"BoundValue", "-", "notes: SELECT", whyBuilt},
	{"Branches", "-", "archive: SELECT; notes: SELECT", whyBuilt},
	{"Builder", "-", "notes: SELECT; tags: SELECT", whyBuilt},
	{"ConstTable", "-", "notes: SELECT", whyBuilt},
	{"Converted", "-", "notes: SELECT", whyBuilt},
	{"Glued", "-", "notes: SELECT; notes_archive: SELECT", whyBuilt},
	{"Helper", "-", "notes: SELECT; tags: SELECT", whyBuilt},
	{"LocalTable", "-", "notes: SELECT", whyBuilt},
	{"Nine", "-", "archive: SELECT; notes: SELECT; tags: SELECT", whyBuilt},
	{"Optional", "-", "notes: SELECT; tags: SELECT", whyBuilt},
	{"OrderBy", "-", "notes: SELECT", whyBuilt},
	{"PackageVar", "-", "tags: SELECT", whyBuilt},
	{"Parameter", "-", "notes: SELECT", whyBuilt},
	{"Reassigned", "-", "notes: SELECT; tags: SELECT", whyBuilt},
	{"Where", "-", "notes: SELECT", whyBuilt},
	{"Write", "-", "notes: UPDATE", whyBuilt},
	{"WriteTarget", "-", "tags: SELECT", whyBuilt},
}

// modelChanges are the changes of the data model of tableModels.
var modelChanges = []tableChange{
	{
		why: "D4: TableName that returns a package-level variable that nothing can change",
		was: []string{
			`table items column {"name":"id","field":"ID","type":"bigint","go_type":"uint","primary_key":true,"auto_increment":true}`,
			`table items model=memory.Item package=internal/memory soft_delete=false source=internal/memory/models.go:66 doc="Item is an item."`,
		},
		today: []string{
			`table items_v2 column {"name":"id","field":"ID","type":"bigint","go_type":"uint","primary_key":true,"auto_increment":true}`,
			`table items_v2 model=memory.Item package=internal/memory soft_delete=false source=internal/memory/models.go:66 doc="Item is an item."`,
		},
	},
	{
		why: "D4: an embedded struct is not a relation: its columns are columns of the table",
		was: []string{
			`table app_roles relation {"kind":"has_one","table":"app_roles","field":"Role","foreign_key":"role_id","references":"id"}`,
			`table app_users relation {"kind":"has_one","table":"stampses","field":"Stamps","foreign_key":"stamps_id","references":"id"}`,
		},
	},
	{
		why: "D4: a many2many field is not a has_many with a foreign key in the other table, which does not exist; the join table has the keys",
		was: []string{
			`table app_users relation {"kind":"has_many","table":"app_roles","field":"Roles","foreign_key":"user_id","references":"id"}`,
			`table app_users relation {"kind":"has_many","table":"app_users","field":"Friends","foreign_key":"user_id","references":"id"}`,
			`table app_users relation {"kind":"has_many","table":"items","field":"Items","foreign_key":"user_id","references":"id"}`,
			`table app_users relation {"kind":"has_many","table":"langs","field":"Languages","foreign_key":"user_id","references":"id"}`,
			`table app_users relation {"kind":"has_many","table":"profile_rows","field":"Profiles","foreign_key":"refer","references":"id"}`,
			`table langs relation {"kind":"has_many","table":"app_users","field":"Users","foreign_key":"language_id","references":"id"}`,
			`table order_items column {"name":"item_id","field":"ItemID","type":"bigint","go_type":"uint","primary_key":true,"auto_increment":true}`,
			`table order_items column {"name":"user_id","field":"UserID","type":"bigint","go_type":"uint","primary_key":true,"auto_increment":true}`,
		},
		today: []string{
			// The model OrderItem declares the join table of User.Items.
			`table order_items column {"name":"item_id","field":"ItemID","type":"bigint","go_type":"uint","primary_key":true,"auto_increment":true,"foreign_key":"items_v2.id"}`,
			`table order_items column {"name":"user_id","field":"UserID","type":"bigint","go_type":"uint","primary_key":true,"auto_increment":true,"foreign_key":"app_users.id"}`,
			`table order_items relation {"kind":"belongs_to","table":"app_users","field":"User","foreign_key":"user_id","references":"id"}`,
			`table order_items relation {"kind":"belongs_to","table":"items_v2","field":"Item","foreign_key":"item_id","references":"id"}`,
			`table user_friends column {"name":"friend_id","field":"FriendID","type":"bigint","go_type":"uint","primary_key":true,"foreign_key":"app_users.id"}`,
			`table user_friends column {"name":"user_id","field":"UserID","type":"bigint","go_type":"uint","primary_key":true,"foreign_key":"app_users.id"}`,
			`table user_friends model=memory.User.Friends package=internal/memory soft_delete=false source=internal/memory/models.go:17 doc=""`,
			`table user_friends relation {"kind":"belongs_to","table":"app_users","field":"Friend","foreign_key":"friend_id","references":"id"}`,
			`table user_friends relation {"kind":"belongs_to","table":"app_users","field":"User","foreign_key":"user_id","references":"id"}`,
			`table user_languages column {"name":"language_code","field":"LanguageCode","type":"text","go_type":"string","primary_key":true,"foreign_key":"langs.code"}`,
			`table user_languages column {"name":"user_id","field":"UserID","type":"bigint","go_type":"uint","primary_key":true,"foreign_key":"app_users.id"}`,
			`table user_languages model=memory.Language.Users package=internal/memory soft_delete=false source=internal/memory/models.go:30 doc=""`,
			`table user_languages relation {"kind":"belongs_to","table":"app_users","field":"User","foreign_key":"user_id","references":"id"}`,
			`table user_languages relation {"kind":"belongs_to","table":"langs","field":"Language","foreign_key":"language_code","references":"code"}`,
			`table user_profiles column {"name":"profile_refer","field":"ProfileRefer","type":"bigint","go_type":"uint","primary_key":true,"foreign_key":"profile_rows.user_refer"}`,
			`table user_profiles column {"name":"user_refer_id","field":"UserReferID","type":"bigint","go_type":"uint","primary_key":true,"foreign_key":"app_users.refer"}`,
			`table user_profiles model=memory.User.Profiles package=internal/memory soft_delete=false source=internal/memory/models.go:18 doc=""`,
			`table user_profiles relation {"kind":"belongs_to","table":"app_users","field":"User","foreign_key":"user_refer_id","references":"refer"}`,
			`table user_profiles relation {"kind":"belongs_to","table":"profile_rows","field":"Profile","foreign_key":"profile_refer","references":"user_refer"}`,
			`table user_roles column {"name":"role_refer","field":"RoleRefer","type":"bigint","go_type":"uint","primary_key":true,"foreign_key":"app_roles.id"}`,
			`table user_roles column {"name":"user_refer","field":"UserRefer","type":"bigint","go_type":"uint","primary_key":true,"foreign_key":"app_users.id"}`,
			`table user_roles model=memory.User.Roles package=internal/memory soft_delete=false source=internal/memory/models.go:16 doc=""`,
			`table user_roles relation {"kind":"belongs_to","table":"app_roles","field":"Role","foreign_key":"role_refer","references":"id"}`,
			`table user_roles relation {"kind":"belongs_to","table":"app_users","field":"User","foreign_key":"user_refer","references":"id"}`,
		},
	},
}

// tableChange is one correction: lines of v1.2.0 and the lines of today.
type tableChange struct {
	why        string
	was, today []string
}

func accessText(list []model.TableAccess) string {
	if len(list) == 0 {
		return "-"
	}
	var parts []string
	for _, ta := range list {
		parts = append(parts, ta.Table+": "+strings.Join(ta.Operations, ", "))
	}
	return strings.Join(parts, "; ")
}

// tablesProjection writes what a manifest says about tables, one fact a line.
func tablesProjection(m *model.Manifest, diags []analyzer.Diagnostic) string {
	var b strings.Builder
	fmt.Fprintf(&b, "simulation safe=%v reasons=%q\n", m.Simulation.Safe, m.Simulation.Reasons)
	for _, d := range diags {
		fmt.Fprintf(&b, "diagnostic %s %s %s:%d:%d %s\n", d.Severity, d.Rule, filepath.ToSlash(d.Pos.Filename), d.Pos.Line, d.Pos.Column, d.Message)
	}
	for _, t := range m.Tables {
		fmt.Fprintf(&b, "table %s model=%s package=%s soft_delete=%v source=%s doc=%q\n", t.Name, t.Model, t.Package, t.SoftDelete, t.Source, t.Doc)
		for _, c := range t.Columns {
			j, _ := json.Marshal(c)
			fmt.Fprintf(&b, "table %s column %s\n", t.Name, j)
		}
		for _, r := range t.Relations {
			j, _ := json.Marshal(r)
			fmt.Fprintf(&b, "table %s relation %s\n", t.Name, j)
		}
	}
	for _, p := range m.Ports {
		for _, pm := range p.Methods {
			fmt.Fprintf(&b, "port %s.%s tables %s\n", p.Name, pm.Name, accessText(pm.Tables))
		}
	}
	for _, uc := range m.UseCases {
		for i, s := range uc.Steps {
			if len(s.Tables) > 0 {
				fmt.Fprintf(&b, "usecase %s step %d %s %s tables %s\n", uc.ID, i, s.Kind, s.Target, accessText(s.Tables))
			}
		}
	}
	for _, ep := range m.Endpoints {
		var replies []string
		for _, r := range ep.Responses {
			replies = append(replies, fmt.Sprintf("%d[%s]", r.Status, strings.Join(r.Codes, ",")))
		}
		fmt.Fprintf(&b, "endpoint %s simulable=%v responses %s\n", ep.Handler, ep.Simulable, strings.Join(replies, " "))
		for i, s := range ep.Flow {
			if len(s.Tables) > 0 {
				fmt.Fprintf(&b, "endpoint %s step %d %s %s tables %s\n", ep.Handler, i, s.Kind, s.Target, accessText(s.Tables))
			}
		}
	}
	return b.String()
}

// TestTablesSinceV120 compares what the analyzer says about tables with the
// files written by v1.2.0.
func TestTablesSinceV120(t *testing.T) {
	t.Parallel()
	got := map[string]string{}
	apps := tableApps(t)
	names := make([]string, 0, len(apps))
	for name := range apps {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		f, lines := apps[name]()
		res := run(t, f, lines...)
		if res.Manifest == nil {
			t.Fatalf("%s: no manifest: %v", name, res.Diagnostics)
		}
		for _, d := range res.Diagnostics {
			if d.Severity == analyzer.Error {
				t.Errorf("%s: an application of v1.2.0 gets an error: %s", name, d)
			}
		}
		got[name] = tablesProjection(res.Manifest, res.Diagnostics)
	}
	for name, path := range tableExamples {
		data, err := os.ReadFile(filepath.Join(testmod.Root(), filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		m, err := model.Decode(data)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		got[name] = tablesProjection(m, nil)
	}
	dir := filepath.Join("testdata", "tables_v120")
	if os.Getenv("DOVELA_RECORD_TABLES_V120") == "1" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, text := range got {
			if err := os.WriteFile(filepath.Join(dir, name+".txt"), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	for name := range tableChanges {
		if _, ok := got[name]; !ok {
			t.Errorf("tableChanges names %q, which is not an application", name)
		}
	}
	for name, text := range got {
		data, err := os.ReadFile(filepath.Join(dir, name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		old := strings.ReplaceAll(string(data), "\r\n", "\n")
		gone, added := lineDiff(old, text)
		var wantGone, wantAdded []string
		for _, c := range tableChanges[name] {
			if c.why == "" {
				t.Errorf("%s: a change without a reason: %v", name, c)
			}
			wantGone = append(wantGone, c.was...)
			wantAdded = append(wantAdded, c.today...)
		}
		sort.Strings(wantGone)
		sort.Strings(wantAdded)
		for _, l := range gone {
			if !slices.Contains(wantGone, l) {
				t.Errorf("%s: v1.2.0 had this line and it is gone, outside the list of changes:\n- %s", name, l)
			}
		}
		for _, l := range added {
			if !slices.Contains(wantAdded, l) {
				t.Errorf("%s: this line is new since v1.2.0, outside the list of changes:\n+ %s", name, l)
			}
		}
		for _, l := range wantGone {
			if !slices.Contains(gone, l) {
				t.Errorf("%s: the list of changes says this line of v1.2.0 is gone, and it is not:\n- %s", name, l)
			}
		}
		for _, l := range wantAdded {
			if !slices.Contains(added, l) {
				t.Errorf("%s: the list of changes says this line is new, and it is not:\n+ %s", name, l)
			}
		}
	}
}

// lineDiff returns the lines of old that are not in now, and the lines of
// now that are not in old, each counted as often as it occurs, sorted.
func lineDiff(old, now string) (gone, added []string) {
	count := map[string]int{}
	for _, l := range strings.Split(old, "\n") {
		count[l]++
	}
	for _, l := range strings.Split(now, "\n") {
		if count[l] > 0 {
			count[l]--
			continue
		}
		added = append(added, l)
	}
	for l, n := range count {
		for ; n > 0; n-- {
			gone = append(gone, l)
		}
	}
	sort.Strings(gone)
	sort.Strings(added)
	return gone, added
}
