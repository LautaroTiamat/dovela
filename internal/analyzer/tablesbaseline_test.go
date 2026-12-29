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

// tableApps are the applications whose tables are compared with v1.2.0.
func tableApps(t *testing.T) map[string]func() (testmod.Files, []string) {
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
	apps := []tableApp{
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
	for _, a := range apps {
		out[a.name] = func() (testmod.Files, []string) { return a.build(t) }
	}
	return out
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
var tableChanges = map[string][]tableChange{}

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
