package analyzer_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/trace"
)

// writtenStatements are constant statements with the table that each one
// writes, and other statements that the reader of v1.2.0 for GORM or for
// database/sql read better than the first reader of v1.3.0 did. sql holds
// the tables through database/sql and through a handle that the analyzer
// does not know, and gorm those through GORM when they differ.
var writtenStatements = []struct{ name, text, sql, gorm string }{
	// UPDATE of several tables: which ones are written is in the SET list,
	// so all of them keep the operation of the statement, as in v1.2.0.
	{"UpdateJoin", "UPDATE authors a JOIN books b ON b.author_id = a.id SET b.title = a.name", "authors: UPDATE; books: UPDATE", ""},
	{"UpdateJoinBoth", "UPDATE books b JOIN tags t ON t.book_id = b.id SET b.n = 1, t.n = 2", "books: UPDATE; tags: UPDATE", ""},
	// DELETE FROM a list, and with a second FROM or USING.
	{"DeleteList", "DELETE FROM books, tags USING books JOIN tags ON tags.book_id = books.id", "books: DELETE; tags: DELETE", ""},
	{"DeleteFromFrom", "DELETE FROM b FROM dbo.books b JOIN authors a ON a.id = b.author_id", "authors: SELECT; dbo.books: DELETE", ""},
	{"DeleteFromUsing", "DELETE FROM b USING books AS b JOIN authors a ON a.id = b.author_id", "authors: SELECT; books: DELETE", ""},
	{"UpdateQualified", "UPDATE books SET title = a.name FROM dbo.books JOIN authors a ON a.id = books.author_id", "authors: SELECT; books: UPDATE; dbo.books: UPDATE", ""},
	// DELETE and MERGE without FROM and INTO.
	{"DeleteNoFrom", "DELETE notes WHERE id IN (SELECT id FROM tags)", "notes: DELETE; tags: SELECT", ""},
	{"DeleteNoFromAlone", "DELETE notes WHERE id = 1", "-", "notes: DELETE"},
	{"MergeNoInto", "MERGE stock AS s USING incoming AS i ON s.id = i.id WHEN MATCHED THEN UPDATE SET qty = i.qty", "incoming: SELECT; stock: MERGE", ""},
	// USING that names no table. The statement that lists nothing else keeps
	// the name of v1.2.0 for database/sql (see sinceV12).
	{"ConvertUsing", "SELECT CONVERT(name USING utf8mb4) FROM notes", "notes: SELECT", ""},
	{"ConvertOnly", "SELECT CONVERT(name USING utf8mb4)", "utf8mb4: SELECT", "-"},
	{"AlterUsing", "ALTER TABLE notes ALTER COLUMN a TYPE int USING a::int", "-", ""},
	// A hint with an argument, and a name of WITH in another statement.
	{"IndexHint", "SELECT * FROM notes (INDEX(ix_notes))", "-", "notes: SELECT"},
	{"WithThenDelete", "WITH notes AS (SELECT 1) SELECT * FROM notes; DELETE FROM notes WHERE id = 1", "-", "notes: DELETE"},
	// The written name is the alias of a subquery or a name of WITH: the
	// tables below it are the ones written.
	{"DeleteDerived", "DELETE x FROM (SELECT *, ROW_NUMBER() OVER (PARTITION BY title ORDER BY id) rn FROM notes) x WHERE rn > 1", "notes: DELETE", ""},
	{"UpdateDerived", "UPDATE x SET a = 1 FROM (SELECT TOP 5 * FROM notes ORDER BY id) AS x", "notes: UPDATE", ""},
	{"DeleteWithChain", "WITH c AS (SELECT * FROM notes), d AS (SELECT * FROM c) DELETE FROM d", "notes: DELETE", ""},
	{"UpdateWithChain", "WITH c AS (SELECT * FROM notes), d AS (SELECT * FROM c) UPDATE d SET a = 1", "notes: UPDATE", ""},
	{"DeleteWithAlias", "WITH c AS (SELECT * FROM notes) DELETE x FROM c x", "notes: DELETE", ""},
	{"UpdateWithAlias", "WITH c AS (SELECT * FROM notes) UPDATE x SET a = 1 FROM c x JOIN tags t ON t.id = x.id", "notes: UPDATE; tags: SELECT", ""},
	{"DeleteWithDerived", "WITH c AS (SELECT * FROM (SELECT * FROM notes) q) DELETE FROM c", "notes: DELETE", ""},
	// MERGE with a hint, and a DELETE without FROM before another statement.
	{"MergeHint", "MERGE dbo.stock WITH (HOLDLOCK) AS s USING incoming AS i ON s.id = i.id WHEN MATCHED THEN DELETE", "dbo.stock: MERGE; incoming: SELECT", ""},
	{"MergeTopInto", "MERGE TOP (5) INTO stock USING incoming ON stock.id = incoming.id WHEN MATCHED THEN DELETE", "incoming: SELECT; stock: MERGE", ""},
	{"DeleteThenSelect", "DELETE notes; SELECT * FROM tags", "notes: DELETE; tags: SELECT", ""},
}

// TestWrittenTablesStayWritten: a table that a statement writes is shown as
// written through the three kinds of handle, and the responses that an
// endpoint documents are those of v1.2.0.
func TestWrittenTablesStayWritten(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct{ app, call, close string }{
		{"gorm_const", "gormdovela.Conn(ctx, s.db).Exec(", ")"},
		{"sql_const", "_, _ = sqldovela.Conn(ctx, s.db).ExecContext(ctx, ", ")"},
		{"sql_wrapper", "_ = s.db.Exec(ctx, ", ")"},
	} {
		a := tableAppNamed(t, kind.app)
		a.cases = nil
		for _, st := range writtenStatements {
			a.cases = append(a.cases, tableCase{st.name, kind.call + strconv.Quote(st.text) + kind.close})
		}
		m, got := caseTables(t, a)
		for _, st := range writtenStatements {
			want := st.sql
			if kind.app == "gorm_const" && st.gorm != "" {
				want = st.gorm
			}
			if got[st.name] != want {
				t.Errorf("%s %s: tables %q, want %q", kind.app, st.name, got[st.name], want)
			}
			// A handle that the analyzer does not know reaches the database
			// when v1.2.0 found a table in the statement; the others always do.
			codes := "database_unavailable,transaction_conflict"
			if kind.app == "sql_wrapper" {
				switch op, tables := trace.DescribeSQL(st.text); {
				case len(tables) == 0, op != "select" && op != "insert" && op != "update" && op != "delete" && op != "merge":
					codes = ""
				}
			}
			if got := databaseCodes(t, m, st.name); got != codes {
				t.Errorf("%s %s: the endpoint documents %q, want %q", kind.app, st.name, got, codes)
			}
		}
	}
}

// followedCases build their SQL at run time in ways that the analyzer
// follows exactly or not at all. RUN( stands for the call that runs the
// text.
var followedCases = []struct{ name, body, want string }{
	{"Reset", `var b strings.Builder
	b.WriteString("SELECT * FROM notes")
	RUN(b.String())
	b.Reset()
	b.WriteString("DELETE FROM tags")
	RUN(b.String())`, "notes: SELECT; tags: DELETE"},
	{"Truncate", `b := new(bytes.Buffer)
	b.WriteString("SELECT * FROM notes_archive")
	b.Truncate(19)
	RUN(b.String())`, "-"},
	{"PointerPassed", `b := &strings.Builder{}
	b.WriteString("SELECT * FROM notes")
	addSuffix(b)
	RUN(b.String())`, "-"},
	{"PointerCopied", `b := &strings.Builder{}
	b.WriteString("SELECT * FROM notes")
	c := b
	c.WriteString("_archive")
	RUN(b.String())`, "-"},
	{"Stringer", `RUN(fmt.Sprintf("SELECT * FROM %s", notesName))`, "-"},
	{"Enum", `RUN(fmt.Sprintf("SELECT * FROM notes_%v", north))`, "-"},
	{"PlainConstant", `RUN(fmt.Sprintf("SELECT * FROM %s_%d", plainName, plainNumber))`, "notes_7: SELECT"},
	{"LiteralBefore", `var q string
	add := func() { q += "_archive" }
	q = "SELECT * FROM notes"
	add()
	RUN(q)`, "-"},
	{"LoopBefore", `q := ""
	for i := 0; i < 2; i++ {
		if i == 1 {
			q += "_archive"
		}
		if i == 0 {
			q = "SELECT * FROM notes"
		}
	}
	RUN(q)`, "-"},
	{"DeferredResult", `RUN(deferredName())`, "-"},
	{"BothBranches", `q := "SELECT * FROM "
	if s.strict {
		q += "notes "
	} else {
		q += "tags "
	}
	RUN(q)`, "notes: SELECT; tags: SELECT"},
	{"AddedInLoop", `q := "SELECT * FROM notes WHERE 1 = 1"
	for range 3 {
		q += " AND text <> ''"
	}
	RUN(q)`, "notes: SELECT"},
	{"NameAddedInLoop", `q := "SELECT * FROM notes"
	for range 3 {
		q += "_old"
	}
	RUN(q)`, "-"},
	{"JoinAddedInLoop", `q := "SELECT * FROM notes"
	for range 3 {
		q += " JOIN tags t ON 1 = 1"
	}
	RUN(q + " WHERE " + s.filter)`, "notes: SELECT"},
	// A part that is not known ends a FROM list: what follows a comma may be
	// a column of an ORDER BY.
	{"OrderThenColumn", `RUN("SELECT * FROM notes " + s.filter + ", id DESC")`, "notes: SELECT"},
	{"OrderInFormat", `RUN(fmt.Sprintf("SELECT * FROM notes %s, id LIMIT 10", s.filter))`, "notes: SELECT"},
	{"OrderAddedInLoop", `q := "SELECT * FROM notes"
	for i, c := range []string{"a", "b"} {
		if i == 0 {
			q += " ORDER BY " + c
		} else {
			q += ", " + c
		}
	}
	q += ", id"
	RUN(q)`, "notes: SELECT"},
	{"OrderWrittenInLoop", `var b strings.Builder
	b.WriteString("SELECT * FROM notes")
	for i, c := range []string{"a", "b"} {
		if i == 0 {
			b.WriteString(" ORDER BY " + c)
		} else {
			b.WriteString(", " + c)
		}
	}
	b.WriteString(", created_at")
	RUN(b.String())`, "notes: SELECT"},
	// Two branches whose conditions exclude each other are not put together
	// as one name, and what the second adds is not one more table of a list.
	{"ExclusiveBranches", `q := "SELECT * FROM "
	if s.filter == "a" {
		q += "notes"
	}
	if s.filter == "b" {
		q += "tags"
	}
	RUN(q)`, "notes: SELECT"},
	{"ExclusiveNot", `q := "SELECT * FROM "
	if s.filter == "a" {
		q = q + "notes"
	}
	if s.filter != "a" {
		q = fmt.Sprintf("%stags", q)
	}
	RUN(q)`, "notes: SELECT"},
	{"ExclusiveBuilder", `var b strings.Builder
	b.WriteString("SELECT * FROM ")
	if s.strict {
		b.WriteString("notes")
	}
	if !s.strict {
		b.WriteString("tags")
	}
	RUN(b.String())`, "notes: SELECT"},
	{"ExclusiveList", `q := "SELECT a"
	if s.strict {
		q += " FROM notes"
	}
	if !s.strict {
		q += ", tags"
	}
	RUN(q)`, "notes: SELECT"},
	{"ConditionsAdded", `q := "SELECT * FROM notes"
	if s.strict {
		q += " JOIN tags t ON t.note_id = notes.id"
	}
	if s.filter != "" {
		q += " WHERE text = ?"
	}
	if s.filter == "x" {
		q += " ORDER BY id"
	}
	RUN(q)`, "notes: SELECT; tags: SELECT"},
	{"WithDefinedAtRunTime", `RUN("WITH " + s.filter + " SELECT * FROM recent JOIN dbo.notes n ON 1 = 1")`, "dbo.notes: SELECT"},
}

const followedExtra = `
func addSuffix(b *strings.Builder) { b.WriteString("_archive") }

type tableName string

func (tableName) String() string { return "app_notes" }

const notesName tableName = "notes"

type region int

func (region) String() string { return "north" }

const north region = 1

type plain string

const plainName plain = "notes"

type number int

const plainNumber number = 7

func deferredName() (q string) {
	defer func() { q += "_archive" }()
	q = "SELECT * FROM notes"
	return q
}

var _ = bytes.NewBuffer
`

// TestBuiltSQLFollowedExactly: text built at run time lists a table only
// when the analyzer follows how it is built: what it cannot follow lists
// nothing, through GORM and through database/sql.
func TestBuiltSQLFollowedExactly(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct{ app, call string }{
		{"gorm_dynamic", "gormdovela.Conn(ctx, s.db).Exec("},
		{"sql_dynamic", "_, _ = sqldovela.Conn(ctx, s.db).ExecContext(ctx, "},
	} {
		a := tableAppNamed(t, kind.app)
		a.cases = nil
		for _, c := range followedCases {
			a.cases = append(a.cases, tableCase{c.name, strings.ReplaceAll(c.body, "RUN(", kind.call)})
		}
		a.imports = append(a.imports, "bytes")
		a.extra += followedExtra
		m, got := caseTables(t, a)
		for _, c := range followedCases {
			if got[c.name] != c.want {
				t.Errorf("%s %s: tables %q, want %q", kind.app, c.name, got[c.name], c.want)
			}
			if codes := databaseCodes(t, m, c.name); codes != "database_unavailable,transaction_conflict" {
				t.Errorf("%s %s: the endpoint documents %q", kind.app, c.name, codes)
			}
		}
	}
}

// TestBuiltSQLWorkIsBounded: the three shapes whose reading took a time that
// grew with a power of two of their size, or with its square, end at once,
// through GORM and through database/sql. Without the bounds on the work of
// the reader, the first two do not end in the time of a test run.
func TestBuiltSQLWorkIsBounded(t *testing.T) {
	t.Parallel()
	var doubled, each, runs strings.Builder
	doubled.WriteString("v0 := \"SELECT * FROM notes WHERE \" + s.filter\n")
	for i := 1; i <= 40; i++ {
		doubled.WriteString("\tv" + strconv.Itoa(i) + " := v" + strconv.Itoa(i-1) + " + v" + strconv.Itoa(i-1) + "\n")
	}
	doubled.WriteString("\tRUN(v40)")
	const n = 14
	for i := range n {
		each.WriteString("v" + strconv.Itoa(i) + " := \"SELECT * FROM notes \"\n\t")
	}
	each.WriteString("switch len(s.filter) {\n")
	for i := range n {
		each.WriteString("\tcase " + strconv.Itoa(i) + ":\n\t\tv" + strconv.Itoa(i) + " = v" + strconv.Itoa((i+1)%n) + " + v" + strconv.Itoa((i+2)%n) + "\n")
	}
	each.WriteString("\t}\n\tswitch len(s.filter) {\n")
	for i := range n {
		each.WriteString("\tcase " + strconv.Itoa(i) + ":\n\t\tv" + strconv.Itoa(i) + " = v" + strconv.Itoa((i+1)%n) + " + v" + strconv.Itoa((i+2)%n) + "\n")
	}
	each.WriteString("\t}\n\tRUN(v0")
	for i := 1; i < n; i++ {
		each.WriteString(" + v" + strconv.Itoa(i))
	}
	each.WriteString(")")
	runs.WriteString("q := \"SELECT * FROM notes WHERE 1 = 1\"\n")
	for range 800 {
		runs.WriteString("\tq += \" AND a = ?\"\n\tRUN(q)\n")
	}
	runs.WriteString("\tRUN(q)")
	for _, kind := range []struct{ app, call string }{
		{"gorm_dynamic", "gormdovela.Conn(ctx, s.db).Exec("},
		{"sql_dynamic", "_, _ = sqldovela.Conn(ctx, s.db).ExecContext(ctx, "},
	} {
		a := tableAppNamed(t, kind.app)
		a.cases = []tableCase{
			{"Doubled", strings.ReplaceAll(doubled.String(), "RUN(", kind.call)},
			{"EachOther", strings.ReplaceAll(each.String(), "RUN(", kind.call)},
			{"ManyRuns", strings.ReplaceAll(runs.String(), "RUN(", kind.call)},
		}
		a.extra += "\nvar _ = fmt.Sprint\n\nvar _ strings.Builder\n"
		m, got := caseTables(t, a)
		for name, want := range map[string]string{"Doubled": "-", "EachOther": "notes: SELECT", "ManyRuns": "notes: SELECT"} {
			if got[name] != want {
				t.Errorf("%s %s: tables %q, want %q", kind.app, name, got[name], want)
			}
			if codes := databaseCodes(t, m, name); codes != "database_unavailable,transaction_conflict" {
				t.Errorf("%s %s: the endpoint documents %q", kind.app, name, codes)
			}
		}
	}
}
