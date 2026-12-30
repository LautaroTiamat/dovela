package analyzer

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/trace"
)

// sqlAccessText writes tables as "books: UPDATE; notes: SELECT", or "-".
func sqlAccessText(list []model.TableAccess) string {
	if len(list) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(list))
	for _, ta := range list {
		parts = append(parts, ta.Table+": "+strings.Join(ta.Operations, ", "))
	}
	return strings.Join(parts, "; ")
}

// sqlWorkPerToken is the most work the reader may do for each token of a
// text, whatever the text is: its work is in proportion to the tokens.
const sqlWorkPerToken = 48

// sqlReadProblem reads sql in both ways and returns what is wrong with the
// result, or "" when everything holds:
//
//   - the reader keeps at most maxSQLTokens tokens and its work is in
//     proportion to them, plus for GORM the names that the reader of
//     v1.2.0 finds, which are fewer than the bytes of the text;
//   - it gives the same result when it reads the text again;
//   - the tables are sorted, each one once, with a name and with sorted
//     operations of the manifest, and no name holds sqlUnknown;
//   - for a text without sqlUnknown, the verb is the operation of
//     trace.DescribeSQL; every table is one of its tables, or a written
//     table that it does not read (sqlRead.lone); the tables that are
//     missing are the names the reader left out because they are not
//     tables (sqlRead.notTables); the reader lists no table where
//     trace.DescribeSQL finds none; and with the guard of v1.2.0 (sinceV12)
//     a statement lists a table exactly when trace.DescribeSQL finds one,
//     which is what keeps the documented responses of v1.2.0
//     (sqlStatementAccess), and the guard adds nothing to a statement in
//     which the reader has a table;
//   - for a text with sqlUnknown, every table is still a table without the
//     unknown parts and with a name in each of them: nothing is listed
//     that depends on the part that is not known.
func sqlReadProblem(sql string) string {
	strict, wide := readSQL(sql, false), readSQL(sql, true)
	for i, r := range []sqlRead{strict, wide} {
		mode := []string{"strict", "wide"}[i]
		if r.tokens > maxSQLTokens {
			return fmt.Sprintf("%s: %d tokens, more than %d", mode, r.tokens, maxSQLTokens)
		}
		readings := 1
		if strings.ContainsRune(sql, sqlUnknown) {
			readings = 3 // also without the unknown parts and with a name in them
		}
		if r.work > readings*(sqlWorkPerToken*(r.tokens+1)+i*len(sql)) {
			return fmt.Sprintf("%s: work %d for %d tokens", mode, r.work, r.tokens)
		}
		if again := readSQL(sql, i == 1); again.verb != r.verb || sqlAccessText(again.tables) != sqlAccessText(r.tables) || !slices.Equal(again.notTables, r.notTables) || !slices.Equal(again.lone, r.lone) {
			return fmt.Sprintf("%s: two readings differ: %q and %q", mode, sqlAccessText(r.tables), sqlAccessText(again.tables))
		}
		for j, t := range r.tables {
			if t.Table == "" || strings.ContainsRune(t.Table, sqlUnknown) {
				return fmt.Sprintf("%s: table name %q", mode, t.Table)
			}
			if j > 0 && r.tables[j-1].Table >= t.Table {
				return fmt.Sprintf("%s: tables not sorted or repeated: %q", mode, sqlAccessText(r.tables))
			}
			if len(t.Operations) == 0 || !slices.IsSorted(t.Operations) {
				return fmt.Sprintf("%s: operations of %s: %q", mode, t.Table, t.Operations)
			}
			for _, op := range t.Operations {
				switch op {
				case opSelect, opInsert, opUpdate, opDelete, opMerge:
				case "SQL":
					if i == 0 {
						return "strict: the operation SQL of v1.2.0"
					}
				default:
					return fmt.Sprintf("%s: operation %q", mode, op)
				}
			}
		}
	}
	if !strings.ContainsRune(sql, sqlUnknown) {
		op, v12 := trace.DescribeSQL(sql)
		if strict.verb != op {
			return fmt.Sprintf("verb %q, trace.DescribeSQL has %q", strict.verb, op)
		}
		names := map[string]bool{}
		for _, t := range strict.tables {
			names[t.Table] = true
			if !slices.Contains(v12, t.Table) && !slices.Contains(strict.lone, t.Table) {
				return fmt.Sprintf("table %q is not one of trace.DescribeSQL: %q", t.Table, v12)
			}
		}
		for _, name := range v12 {
			if !names[name] && !slices.Contains(strict.notTables, strings.ToLower(name)) {
				return fmt.Sprintf("table %q of trace.DescribeSQL is missing and is not a name that was left out: %q, left out %q", name, sqlAccessText(strict.tables), strict.notTables)
			}
		}
		if len(v12) == 0 && len(strict.tables) > 0 {
			return fmt.Sprintf("tables %q, trace.DescribeSQL has none", sqlAccessText(strict.tables))
		}
		guarded := sinceV12(strict, v12, strings.ToUpper(op))
		if (len(v12) == 0) != (len(guarded) == 0) {
			return fmt.Sprintf("with the guard of v1.2.0 the tables are %q, trace.DescribeSQL has %q", sqlAccessText(guarded), v12)
		}
		if got := sqlAccessText(guarded); len(strict.tables) > 0 && got != sqlAccessText(strict.tables) {
			return fmt.Sprintf("the guard of v1.2.0 added a table: %q", got)
		}
		return ""
	}
	for _, part := range []string{"", "zz9q"} {
		known := strings.ReplaceAll(sql, string(sqlUnknown), part)
		for i, r := range []sqlRead{strict, wide} {
			with := readSQLText(known, i == 1, part == "")
			for _, t := range r.tables {
				if !slices.ContainsFunc(with.tables, func(o model.TableAccess) bool { return o.Table == t.Table }) {
					return fmt.Sprintf("table %q depends on a part that is not known: with %q there the tables are %q", t.Table, part, sqlAccessText(with.tables))
				}
			}
		}
	}
	return ""
}

// FuzzSQLTables: the reader of SQL takes any text, ends, and keeps what
// sqlReadProblem checks.
func FuzzSQLTables(f *testing.F) {
	for _, s := range sqlSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		if len(sql) > 1<<16 {
			t.Skip()
		}
		if problem := sqlReadProblem(sql); problem != "" {
			t.Fatalf("%s\nSQL: %q", problem, sql)
		}
	})
}

// sqlSeeds start FuzzSQLTables: each kind of statement, of quote and of
// comment, text that never closes what it opens, and the unknown part in
// each position.
var sqlSeeds = []string{
	"SELECT id, title FROM books WHERE id = $1",
	"select * from public.books b join authors a on a.id = b.author_id",
	`SELECT * FROM "Books" AS b, "sales"."Orders" o WHERE b.id = o.book_id`,
	"SELECT * FROM [dbo].[books] WITH (NOLOCK)",
	"SELECT * FROM `shop`.`books` LIMIT 1",
	"-- name: GetBook :one\nSELECT id FROM books WHERE id = ? /* comment FROM nope */",
	"INSERT INTO stock SELECT * FROM incoming",
	"INSERT INTO books (id) VALUES ($1) ON CONFLICT (id) DO UPDATE SET title = EXCLUDED.title",
	"UPDATE b SET title = 'x' FROM books b JOIN authors a ON a.id = b.author_id",
	"UPDATE books AS b SET title = :title WHERE b.id = @id",
	"DELETE b FROM books b JOIN authors a ON a.id = b.author_id",
	"DELETE FROM sales USING books WHERE sales.book_id = books.id",
	"DELETE TOP (10) FROM notes WHERE id IN (SELECT note_id FROM tags)",
	"WITH moved AS (DELETE FROM notes RETURNING *) INSERT INTO archive SELECT * FROM moved",
	"WITH RECURSIVE tree AS (SELECT id FROM nodes UNION ALL SELECT n.id FROM nodes n JOIN tree t ON n.parent = t.id) SELECT * FROM tree",
	"WITH notes AS (SELECT * FROM notes) SELECT * FROM notes",
	"MERGE INTO stock AS s USING incoming AS i ON s.id = i.id WHEN MATCHED THEN UPDATE SET qty = i.qty;",
	"SELECT * INTO backup FROM notes; DELETE FROM notes",
	"SELECT EXTRACT(YEAR FROM created_at), a IS DISTINCT FROM b FROM books FOR UPDATE",
	"SELECT $$ FROM x $$, 'it''s FROM y', 'it\\'s' FROM z",
	"SELECT * FROM notes (NOLOCK), statistics",
	"SET NOCOUNT ON UPDATE notes SET text = ''",
	"SELECT a # b FROM notes",
	"# comment\nSELECT 1 FROM t",
	"SELECT * FROM \"unterminated",
	"SELECT * FROM [unterminated",
	"SELECT 'unterminated FROM x",
	"/* unterminated",
	"SELECT * FROM [my table] WHERE x = ARRAY[(SELECT max(y) FROM t)]",
	"((((",
	"FROM from from, from from",
	"FROM A from,B",
	"DELETE FROM A FROM,B",
	"SELECT * FROM notes WHERE \uFFFC",
	"SELECT * FROM \uFFFC",
	"SELECT * FROM notes_\uFFFC",
	"SELECT * FROM \uFFFC.notes n JOIN tags \uFFFC ON 1 = 1",
	"\uFFFC FROM notes",
	"UPDATE \uFFFC SET x = (SELECT max(y) FROM tags)",
	"UPDATE b SET x = 1 FROM books \uFFFC",
	"UPDATE b SET x = 1 FROM \uFFFC b JOIN authors a ON 1 = 1",
	"DELETE \uFFFC FROM notes n JOIN tags t ON 1 = 1",
	"WITH \uFFFC AS (SELECT * FROM notes) SELECT * FROM tags",
	"SELECT * FROM notes WHERE id = :\uFFFC AND n = 1\uFFFC",
	"SELECT * FROM \"a\uFFFCb\", [c \uFFFC] ; INSERT INTO t\uFFFC SELECT * FROM notes",
	"WITH \uFFFC SELECT * FROM c JOIN dbo.notes n ON 1 = 1",
	"WITH a AS (SELECT 1) \uFFFC SELECT * FROM c; SELECT * FROM tags",
	"SELECT * FROM a \uFFFC.b, f \uFFFC(1), \"x\"\uFFFC\"y\"",
	"-\uFFFC- FROM notes\nSELECT * FROM tags /\uFFFC* FROM x */",
	"UPDATE authors a JOIN books b ON b.author_id = a.id SET b.title = a.name",
	"DELETE FROM books, tags USING books JOIN tags ON tags.book_id = books.id",
	"DELETE FROM b FROM dbo.books b JOIN authors a ON a.id = b.author_id",
	"UPDATE books SET title = a.name FROM dbo.books JOIN authors a ON a.id = books.author_id",
	"DELETE notes WHERE id IN (SELECT note_id FROM tags)",
	"MERGE stock AS s USING incoming AS i ON s.id = i.id WHEN MATCHED THEN UPDATE SET qty = i.qty",
	"SELECT CONVERT(name USING utf8mb4) FROM notes (INDEX(ix_notes), FORCESEEK)",
	"ALTER TABLE notes ALTER COLUMN a TYPE int USING a::int",
	"WITH notes AS (SELECT 1) SELECT * FROM notes; DELETE FROM notes WHERE id = 1",
	"\"INTO A\uFFFC",
	"FROM\"\uFFFC",
}
