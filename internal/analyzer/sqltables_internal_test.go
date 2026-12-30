package analyzer

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/trace"
)

// legacyNames are the tables that v1.2.0 listed for a text passed to GORM:
// its whole reader, kept here to compare.
func legacyNames(sql string) []string {
	var out []string
	for _, m := range sqlTableRe.FindAllStringSubmatch(sql, -1) {
		if !slices.Contains(out, m[2]) {
			out = append(out, m[2])
		}
	}
	sort.Strings(out)
	return out
}

// sqlStatements are statements with what the reader gives for them: the
// verb, the tables for database/sql (strict), the tables for GORM when they
// differ (wide), and the names that v1.2.0 listed for GORM and that are no
// longer listed (gone). Every name in gone is a name that was wrong: an
// alias, a name of WITH, the qualifier or a piece of a name, or a word that
// is not a table.
var sqlStatements = []struct{ sql, verb, strict, wide, gone string }{
	// The statements of trace.TestDescribeSQL.
	{sql: "SELECT id, title FROM books WHERE id = $1", verb: "select", strict: "books: SELECT"},
	{sql: "select * from public.books b join authors a on a.id = b.author_id", verb: "select", strict: "authors: SELECT; public.books: SELECT", gone: "public"},
	{sql: `SELECT * FROM "Books" AS b, "sales"."Orders" o WHERE b.id = o.book_id`, verb: "select", strict: "Books: SELECT; sales.Orders: SELECT"},
	{sql: "SELECT * FROM [dbo].[books] WITH (NOLOCK)", verb: "select", strict: "dbo.books: SELECT", gone: "dbo"},
	{sql: "SELECT * FROM `shop`.`books` LIMIT 1", verb: "select", strict: "shop.books: SELECT", gone: "shop"},
	{sql: "-- name: GetBook :one\nSELECT id FROM books WHERE id = ? /* comment FROM nope */", verb: "select", strict: "books: SELECT", gone: "nope"},
	{sql: "INSERT INTO books (title, price) VALUES (@p1, @p2) RETURNING id", verb: "insert", strict: "books: INSERT"},
	{sql: "INSERT INTO stock SELECT * FROM incoming", verb: "insert", strict: "incoming: SELECT; stock: INSERT"},
	{sql: "INSERT INTO books (id) VALUES ($1) ON CONFLICT (id) DO UPDATE SET title = EXCLUDED.title", verb: "insert", strict: "books: INSERT", gone: "SET"},
	{sql: "INSERT INTO books (id) VALUES (?) ON DUPLICATE KEY UPDATE title = VALUES(title)", verb: "insert", strict: "books: INSERT", gone: "title"},
	{sql: "UPDATE ONLY books SET stock = stock - 1 WHERE id = :id", verb: "update", strict: "books: UPDATE", gone: "ONLY"},
	{sql: "update books set title = 'FROM fake JOIN x' where id = 1", verb: "update", strict: "books: UPDATE", gone: "fake, x"},
	{sql: "DELETE FROM sales USING books WHERE sales.book_id = books.id", verb: "delete", strict: "books: SELECT; sales: DELETE"},
	{sql: "SELECT * FROM books FOR UPDATE", verb: "select", strict: "books: SELECT"},
	{sql: "SELECT EXTRACT(YEAR FROM created_at), SUBSTRING(title FROM 2 FOR 3), TRIM(BOTH FROM title) FROM books", verb: "select", strict: "books: SELECT", gone: "created_at, title"},
	{sql: "SELECT a IS DISTINCT FROM b FROM books", verb: "select", strict: "books: SELECT", gone: "b"},
	{sql: "SELECT * FROM generate_series(1, 10) g JOIN LATERAL (SELECT 1) x ON true", verb: "select", strict: "-", gone: "LATERAL, generate_series"},
	{sql: "SELECT * FROM (SELECT id FROM books) sub", verb: "select", strict: "books: SELECT"},
	{sql: "WITH recent AS (SELECT * FROM books WHERE year > 2020), top (id) AS MATERIALIZED (SELECT id FROM recent) DELETE FROM sales WHERE book_id IN (SELECT id FROM top)", verb: "delete", strict: "books: SELECT; sales: DELETE", gone: "recent, top"},
	{sql: "WITH RECURSIVE tree AS (SELECT id FROM nodes UNION ALL SELECT n.id FROM nodes n JOIN tree t ON n.parent = t.id) SELECT * FROM tree", verb: "select", strict: "nodes: SELECT", gone: "tree"},
	{sql: "(SELECT id FROM a) UNION (SELECT id FROM b)", verb: "select", strict: "a: SELECT; b: SELECT"},
	{sql: "MERGE INTO stock AS s USING incoming AS i ON s.id = i.id WHEN MATCHED THEN UPDATE SET qty = i.qty;", verb: "merge", strict: "incoming: SELECT; stock: MERGE", gone: "SET"},
	{sql: "SELECT * FROM a JOIN b USING (id)", verb: "select", strict: "a: SELECT; b: SELECT"},
	{sql: "SELECT * FROM #temp", verb: "select", strict: "#temp: SELECT"},
	{sql: "SELECT $$ FROM x $$, 'it''s FROM y' FROM z", verb: "select", strict: "z: SELECT", gone: "x, y"},
	{sql: "SELECT 1::int FROM t1, t2", verb: "select", strict: "t1: SELECT; t2: SELECT"},
	{sql: "CALL refresh_totals()", verb: "call", strict: "-"},
	{sql: "EXEC dbo.Refresh @id = 1", verb: "exec", strict: "-"},
	{sql: "SELECT 1", verb: "select", strict: "-"},
	{sql: "", verb: "", strict: "-"},
	{sql: "  ", verb: "", strict: "-"},
	{sql: "/* unterminated", verb: "", strict: "-"},
	{sql: "SELECT * FROM \"unterminated", verb: "select", strict: "unterminate: SELECT", wide: "unterminated: SELECT"},
	{sql: "SELECT * FROM [unterminated", verb: "select", strict: "unterminated: SELECT"},
	{sql: "SELECT 'unterminated FROM x", verb: "select", strict: "-", wide: "x: SELECT"},
	{sql: "SELECT * FROM libros_año", verb: "select", strict: "libros_año: SELECT", gone: "libros_a"},
	{sql: "# comment\nSELECT 1 FROM t", verb: "select", strict: "t: SELECT"},

	// Names.
	{sql: "SELECT * FROM dbo.Books b JOIN [dbo].[Authors] a ON a.id = b.author_id", verb: "select", strict: "dbo.Authors: SELECT; dbo.Books: SELECT", gone: "dbo"},
	{sql: "SELECT * FROM `Notes` JOIN `tags` ON 1 = 1", verb: "select", strict: "Notes: SELECT; tags: SELECT"},
	{sql: "SELECT * FROM shop.dbo.notes", verb: "select", strict: "shop.dbo.notes: SELECT", gone: "shop"},
	{sql: "SELECT * FROM [Order Details] d", verb: "select", strict: "Order Details: SELECT", gone: "Order"},

	// Aliases, and the table that is written.
	{sql: "UPDATE b SET title = 'x' FROM books b JOIN authors a ON a.id = b.author_id", verb: "update", strict: "authors: SELECT; books: UPDATE", gone: "b"},
	{sql: "UPDATE books AS b SET title = ''", verb: "update", strict: "books: UPDATE"},
	// Which of the tables joined between UPDATE and SET are written is in the
	// SET list: all of them keep the operation of the statement, as in v1.2.0.
	{sql: "UPDATE notes n JOIN tags t ON t.note_id = n.id SET n.text = ''", verb: "update", strict: "notes: UPDATE; tags: UPDATE"},
	{sql: "UPDATE authors a JOIN books b ON b.author_id = a.id SET b.title = a.name", verb: "update", strict: "authors: UPDATE; books: UPDATE"},
	{sql: "UPDATE books b INNER JOIN tags t ON t.book_id = b.id LEFT JOIN shelves s ON s.id = b.shelf_id SET b.n = 1, t.n = 2 WHERE s.id IN (SELECT shelf_id FROM audit JOIN users u ON 1 = 1)", verb: "update", strict: "audit: SELECT; books: UPDATE; shelves: UPDATE; tags: UPDATE; users: SELECT"},
	{sql: "UPDATE notes n JOIN (SELECT note_id FROM tags JOIN labels l ON 1 = 1) s ON s.note_id = n.id SET n.text = (SELECT max(name) FROM authors JOIN books ON 1 = 1)", verb: "update", strict: "authors: SELECT; books: SELECT; labels: SELECT; notes: UPDATE; tags: SELECT"},
	{sql: "UPDATE a JOIN b ON 1 = 1 SET a.x = 1; SELECT * FROM c JOIN d ON 1 = 1", verb: "update", strict: "a: UPDATE; b: UPDATE; c: SELECT; d: SELECT"},
	// After SET, a join is not one of the updated tables.
	{sql: "UPDATE a JOIN b ON 1 = 1 SET a.x = 1 FROM c JOIN d ON 1 = 1", verb: "update", strict: "a: UPDATE; b: UPDATE; c: SELECT; d: SELECT"},
	// DELETE FROM with a list, and with a second FROM or USING: every name of
	// the list is deleted from, and a name that is an alias stands for its
	// table.
	{sql: "DELETE FROM books, tags USING books JOIN tags ON tags.book_id = books.id", verb: "delete", strict: "books: DELETE; tags: DELETE"},
	{sql: "DELETE FROM b FROM dbo.books b JOIN authors a ON a.id = b.author_id", verb: "delete", strict: "authors: SELECT; dbo.books: DELETE", gone: "b, dbo"},
	{sql: "DELETE FROM b USING books AS b JOIN authors a ON a.id = b.author_id", verb: "delete", strict: "authors: SELECT; books: DELETE", gone: "b"},
	{sql: "DELETE FROM books FROM dbo.books JOIN authors a ON a.id = books.author_id", verb: "delete", strict: "authors: SELECT; books: DELETE; dbo.books: DELETE", gone: "dbo"},
	{sql: "DELETE b FROM shop.books b", verb: "delete", strict: "shop.books: DELETE", gone: "shop"},
	// Not SQL: a FROM before a comma is read as an alias, as trace.DescribeSQL
	// reads it, so that no name of v1.2.0 is lost.
	{sql: "DELETE FROM A FROM,B", verb: "delete", strict: "A: DELETE; B: DELETE"},
	// A written name of one part is also the table of that name with a
	// qualifier.
	{sql: "UPDATE books SET title = a.name FROM dbo.books JOIN authors a ON a.id = books.author_id", verb: "update", strict: "authors: SELECT; books: UPDATE; dbo.books: UPDATE", gone: "dbo"},
	// DELETE and MERGE without FROM and INTO, as SQL Server allows. For
	// database/sql the table is listed with the other tables of the statement.
	{sql: "DELETE notes WHERE id IN (SELECT id FROM tags)", verb: "delete", strict: "notes: DELETE; tags: SELECT"},
	{sql: "DELETE notes WHERE id = 1", verb: "delete", strict: "-", wide: "notes: DELETE"},
	{sql: "DELETE dbo.notes", verb: "delete", strict: "-", wide: "dbo.notes: DELETE"},
	{sql: "DELETE notes OUTPUT deleted.id INTO archive", verb: "delete", strict: "archive: INSERT; notes: DELETE"},
	{sql: "MERGE stock AS s USING incoming AS i ON s.id = i.id WHEN MATCHED THEN UPDATE SET qty = i.qty", verb: "merge", strict: "incoming: SELECT; stock: MERGE", gone: "SET"},
	{sql: "MERGE TOP (10) dbo.stock USING (SELECT * FROM incoming) i ON 1 = 1 WHEN MATCHED THEN DELETE", verb: "merge", strict: "dbo.stock: MERGE; incoming: SELECT"},
	{sql: "SELECT * FROM a INNER MERGE JOIN b ON 1 = 1", verb: "select", strict: "a: SELECT; b: SELECT"},
	{sql: "UPDATE dbo.notes SET x = 1 FROM dbo.notes n JOIN tags t ON 1 = 1", verb: "update", strict: "dbo.notes: UPDATE; tags: SELECT", gone: "dbo"},
	{sql: "UPDATE b SET x = (SELECT max(y) FROM other b)", verb: "update", strict: "b: UPDATE; other: SELECT"},
	{sql: "UPDATE notes SET text = '' FROM notes JOIN tags t ON t.note_id = notes.id", verb: "update", strict: "notes: UPDATE; tags: SELECT"},
	{sql: "UPDATE notes SET x = 1 OUTPUT inserted.id INTO audit WHERE id = 1", verb: "update", strict: "audit: INSERT; notes: UPDATE"},
	{sql: "DELETE b FROM books b JOIN authors a ON a.id = b.author_id", verb: "delete", strict: "authors: SELECT; books: DELETE"},
	{sql: "DELETE t1, t2 FROM t1 JOIN t2 ON t1.id = t2.id JOIN t3 ON 1 = 1", verb: "delete", strict: "t1: DELETE; t2: DELETE; t3: SELECT"},
	{sql: "DELETE FROM notes WHERE id IN (SELECT id FROM notes WHERE id > 1)", verb: "delete", strict: "notes: DELETE"},
	{sql: "DELETE FROM notes WHERE id IN (SELECT note_id FROM tags)", verb: "delete", strict: "notes: DELETE; tags: SELECT"},
	{sql: "DELETE FROM notes OUTPUT deleted.id INTO archive", verb: "delete", strict: "archive: INSERT; notes: DELETE"},
	{sql: "INSERT INTO notes (text) SELECT text FROM notes WHERE id = 1", verb: "insert", strict: "notes: INSERT"},
	{sql: "SELECT * INTO backup FROM notes", verb: "select", strict: "backup: INSERT; notes: SELECT"},
	{sql: "REPLACE INTO stock (id) VALUES (1)", verb: "replace", strict: "stock: INSERT"},
	{sql: "MERGE INTO stock USING (SELECT * FROM incoming) i ON 1 = 1 WHEN NOT MATCHED THEN INSERT (id) VALUES (i.id)", verb: "merge", strict: "incoming: SELECT; stock: MERGE"},

	// More than one statement.
	{sql: "DELETE FROM tags; SELECT * FROM notes", verb: "delete", strict: "notes: SELECT; tags: DELETE"},
	{sql: "SELECT * FROM notes; UPDATE notes SET text = ''; DELETE FROM notes", verb: "select", strict: "notes: DELETE, SELECT, UPDATE"},
	{sql: "INSERT INTO a SELECT * FROM b; INSERT INTO b SELECT * FROM a", verb: "insert", strict: "a: INSERT, SELECT; b: INSERT, SELECT"},
	{sql: "UPDATE b SET x = 1 FROM books b; UPDATE b SET x = 1", verb: "update", strict: "b: UPDATE; books: UPDATE"},

	// Names defined by WITH.
	{sql: "WITH moved AS (DELETE FROM notes RETURNING *) INSERT INTO archive SELECT * FROM moved", verb: "insert", strict: "archive: INSERT; notes: DELETE", gone: "moved"},
	{sql: "WITH d AS (SELECT id FROM notes) DELETE FROM d WHERE id > 1", verb: "delete", strict: "notes: DELETE", gone: "d"},
	{sql: "WITH u AS (SELECT * FROM notes n JOIN tags t ON 1 = 1) UPDATE u SET x = 1", verb: "update", strict: "notes: UPDATE; tags: UPDATE", gone: "u"},
	{sql: "WITH notes AS (SELECT * FROM notes WHERE id > 1) SELECT * FROM notes", verb: "select", strict: "-", wide: "notes: SELECT"},
	{sql: "WITH RECURSIVE notes AS (SELECT 1 UNION ALL SELECT n FROM notes) SELECT * FROM notes", verb: "select", strict: "-", gone: "notes"},
	// For GORM a name of WITH belongs to its statement.
	{sql: "WITH notes AS (SELECT 1) SELECT * FROM notes; DELETE FROM notes WHERE id = 1", verb: "select", strict: "-", wide: "notes: DELETE"},
	{sql: "SELECT * FROM c; WITH c AS (SELECT * FROM notes) SELECT * FROM c; UPDATE c SET x = 1", verb: "select", strict: "notes: SELECT", wide: "c: SELECT, UPDATE; notes: SELECT"},
	{sql: "WITH c AS (SELECT 1) SELECT * FROM (SELECT 1; SELECT 2) x JOIN c ON 1 = 1", verb: "select", strict: "-", gone: "c"},

	// Joins and subqueries.
	{sql: "SELECT * FROM notes n, tags t WHERE t.note_id = n.id", verb: "select", strict: "notes: SELECT; tags: SELECT"},
	{sql: "SELECT * FROM a CROSS JOIN b NATURAL JOIN c LEFT OUTER JOIN d ON 1 = 1", verb: "select", strict: "a: SELECT; b: SELECT; c: SELECT; d: SELECT"},
	{sql: "SELECT * FROM ONLY notes n, LATERAL (SELECT 1) x", verb: "select", strict: "notes: SELECT", gone: "ONLY"},
	{sql: "SELECT * FROM notes WHERE EXISTS (SELECT 1 FROM tags t, (SELECT 1 FROM audit) a)", verb: "select", strict: "audit: SELECT; notes: SELECT; tags: SELECT"},

	// Words that are not tables.
	{sql: "SELECT * FROM notes FOR NO KEY UPDATE", verb: "select", strict: "notes: SELECT"},
	{sql: "SELECT OVERLAY(a PLACING b FROM 1), POSITION('x' IN text), TRIM(LEADING 'x' FROM text) FROM notes", verb: "select", strict: "notes: SELECT", gone: "text"},
	{sql: "CREATE TABLE t (id INT REFERENCES p (id) ON UPDATE CASCADE ON DELETE CASCADE)", verb: "create", strict: "-", gone: "CASCADE"},
	{sql: "MERGE INTO stock USING incoming_rows(1) AS i ON 1 = 1 WHEN MATCHED THEN DELETE", verb: "merge", strict: "stock: MERGE"},
	{sql: "DELETE FROM notes USING unnest(?) AS ids (id) WHERE notes.id = ids.id", verb: "delete", strict: "notes: DELETE"},
	{sql: "TRUNCATE TABLE notes", verb: "truncate", strict: "-"},
	// USING names a table only in DELETE and MERGE.
	{sql: "SELECT CONVERT(name USING utf8mb4) FROM notes", verb: "select", strict: "notes: SELECT"},
	{sql: "SELECT CONVERT(name USING utf8mb4)", verb: "select", strict: "-"},
	{sql: "DELETE FROM notes WHERE CHAR(120 USING ascii) = CONVERT(text USING utf8mb4)", verb: "delete", strict: "notes: DELETE"},
	{sql: "ALTER TABLE notes ALTER COLUMN a TYPE int USING a::int", verb: "alter", strict: "-"},
	// The statement before it is a DELETE: this one is not.
	{sql: "DELETE FROM tags; ALTER TABLE notes ALTER COLUMN n TYPE int USING n::int", verb: "delete", strict: "tags: DELETE"},
	{sql: "SELECT * FROM notes JOIN tags USING (id); SELECT 1 USING x", verb: "select", strict: "notes: SELECT; tags: SELECT"},
	{sql: "EXPLAIN SELECT * FROM notes", verb: "explain", strict: "notes: SELECT"},

	// What the reader of v1.2.0 for GORM found and trace.DescribeSQL does
	// not: it is kept for GORM.
	{sql: "SELECT * FROM notes (NOLOCK) WHERE id = 1", verb: "select", strict: "-", wide: "notes: SELECT"},
	{sql: "SELECT * FROM notes WITH (NOLOCK) JOIN tags (NOLOCK, READPAST) ON 1 = 1", verb: "select", strict: "notes: SELECT", wide: "notes: SELECT; tags: SELECT"},
	{sql: "SELECT * FROM notes (INDEX(ix_notes))", verb: "select", strict: "-", wide: "notes: SELECT"},
	{sql: "SELECT * FROM notes WITH (INDEX = ix_notes, FORCESEEK(ix_notes(id))) JOIN tags (INDEX(1), NOLOCK) ON 1 = 1 JOIN f (INDEX) ON 1 = 1", verb: "select", strict: "notes: SELECT", wide: "f: SELECT; notes: SELECT; tags: SELECT"},
	{sql: "SELECT * FROM notes (INDEX(SELECT 1))", verb: "select", strict: "-", wide: "notes: SELECT"},
	{sql: "SELECT * FROM statistics", verb: "select", strict: "-", wide: "statistics: SELECT"},
	{sql: "SET NOCOUNT ON UPDATE notes SET text = ''", verb: "set", strict: "-", wide: "notes: UPDATE"},
	{sql: "CREATE EVENT e ON SCHEDULE EVERY 1 DAY DO UPDATE notes SET text = ''", verb: "create", strict: "-", wide: "notes: UPDATE"},
	{sql: `SELECT 'it\'s' FROM notes`, verb: "select", strict: "-", wide: "notes: SELECT"},
	{sql: `EXPLAIN SELECT 'it\'s' FROM notes`, verb: "explain", strict: "-", wide: "notes: SQL"},
	{sql: "SELECT a # b FROM notes", verb: "select", strict: "-", wide: "notes: SELECT"},
	{sql: "SELECT ARRAY[(SELECT max(y) FROM tags)] FROM notes", verb: "select", strict: "notes: SELECT", wide: "notes: SELECT; tags: SELECT"},
	{sql: "DELETE TOP (10) FROM notes WHERE id IN (SELECT note_id FROM tags)", verb: "delete", strict: "notes: DELETE; tags: SELECT"},
	{sql: "INSERT archive SELECT * FROM notes", verb: "insert", strict: "notes: INSERT"},
	// The written name is the alias of a subquery or a name of WITH: the
	// tables below it are written, and the alias is not a table.
	{sql: "DELETE x FROM (SELECT *, ROW_NUMBER() OVER (PARTITION BY title ORDER BY id) rn FROM notes) x WHERE rn > 1", verb: "delete", strict: "notes: DELETE"},
	{sql: "UPDATE x SET a = 1 FROM (SELECT TOP 5 * FROM notes ORDER BY id) AS x", verb: "update", strict: "notes: UPDATE", gone: "x"},
	{sql: "WITH c AS (SELECT * FROM notes), d AS (SELECT * FROM c) DELETE FROM d", verb: "delete", strict: "notes: DELETE", gone: "c, d"},
	{sql: "WITH c AS (SELECT * FROM notes), d AS (SELECT * FROM c) UPDATE d SET a = 1", verb: "update", strict: "notes: UPDATE", gone: "c, d"},
	{sql: "WITH c AS (SELECT * FROM notes) DELETE x FROM c x", verb: "delete", strict: "notes: DELETE", gone: "c"},
	{sql: "WITH c AS (SELECT * FROM notes) DELETE c FROM c WHERE id = 1", verb: "delete", strict: "notes: DELETE", gone: "c"},
	{sql: "WITH c AS (SELECT * FROM notes) UPDATE x SET a = 1 FROM c x JOIN tags t ON t.id = x.id", verb: "update", strict: "notes: UPDATE; tags: SELECT", gone: "c, x"},
	{sql: "WITH c AS (SELECT * FROM (SELECT * FROM notes) q) DELETE FROM c", verb: "delete", strict: "notes: DELETE", gone: "c"},
	{sql: "UPDATE x SET a = 1 FROM (SELECT n.id FROM notes n JOIN (SELECT * FROM tags) t ON t.id = n.id) x", verb: "update", strict: "notes: UPDATE; tags: UPDATE", gone: "x"},
	{sql: "DELETE x FROM (SELECT id FROM notes) x WHERE id IN (SELECT id FROM tags)", verb: "delete", strict: "notes: DELETE; tags: SELECT"},
	// In doubt, every table has the operation of the statement, as in v1.2.0.
	{sql: "DELETE x FROM (SELECT 1 AS id) x JOIN notes n ON n.id = x.id", verb: "delete", strict: "notes: DELETE"},
	{sql: "DELETE x FROM OPENJSON(@ids) x WHERE x.value IN (SELECT id FROM notes)", verb: "delete", strict: "notes: DELETE", gone: "OPENJSON"},
	{sql: "WITH c AS (SELECT 1 AS id) DELETE FROM c WHERE id IN (SELECT id FROM notes)", verb: "delete", strict: "notes: DELETE", gone: "c"},
	// MERGE with hints after the table and TOP before INTO.
	{sql: "MERGE dbo.stock WITH (HOLDLOCK) AS s USING incoming AS i ON s.id = i.id WHEN MATCHED THEN DELETE", verb: "merge", strict: "dbo.stock: MERGE; incoming: SELECT"},
	{sql: "MERGE INTO stock WITH (HOLDLOCK) AS s USING incoming AS i ON s.id = i.id WHEN MATCHED THEN DELETE", verb: "merge", strict: "incoming: SELECT; stock: MERGE"},
	{sql: "MERGE TOP (5) INTO stock USING incoming ON stock.id = incoming.id WHEN MATCHED THEN DELETE", verb: "merge", strict: "incoming: SELECT; stock: MERGE"},
	// A statement without FROM lists its table when the text lists another.
	{sql: "DELETE notes; SELECT * FROM tags", verb: "delete", strict: "notes: DELETE; tags: SELECT"},
	{sql: "SELECT * FROM tags; DELETE notes WHERE id = 1", verb: "select", strict: "notes: DELETE; tags: SELECT"},
}

// TestSQLTables: the verb, the tables and the operation of each table, for
// database/sql and for GORM, and the names of v1.2.0 that are gone.
func TestSQLTables(t *testing.T) {
	t.Parallel()
	for _, c := range sqlStatements {
		verb, tables := sqlTables(c.sql)
		if verb != c.verb || sqlAccessText(tables) != c.strict {
			t.Errorf("sqlTables(%q) = %q, %q; want %q, %q", c.sql, verb, sqlAccessText(tables), c.verb, c.strict)
		}
		wide := readSQL(c.sql, true)
		want := c.wide
		if want == "" {
			want = c.strict
		}
		if got := sqlAccessText(wide.tables); got != want {
			t.Errorf("readSQL(%q, wide) = %q, want %q", c.sql, got, want)
		}
		var gone []string
		for _, name := range legacyNames(c.sql) {
			if !slices.ContainsFunc(wide.tables, func(ta model.TableAccess) bool { return ta.Table == name }) {
				gone = append(gone, name)
			}
		}
		if got := strings.Join(gone, ", "); got != c.gone {
			t.Errorf("%q: the names of v1.2.0 that GORM no longer lists are %q, want %q", c.sql, got, c.gone)
		}
		if problem := sqlReadProblem(c.sql); problem != "" {
			t.Errorf("%q: %s", c.sql, problem)
		}
	}
}

// TestSQLTablesUnknownParts: a table is listed only when all of its name is
// known, and a part that is not known never makes another name a table.
func TestSQLTablesUnknownParts(t *testing.T) {
	t.Parallel()
	const u = sqlUnknownText
	for _, c := range []struct{ sql, want string }{
		{"SELECT * FROM notes WHERE " + u, "notes: SELECT"},
		// WITH that defines no name.
		{"SELECT TOP 5 WITH TIES * FROM notes WHERE " + u + " AND a = 1", "notes: SELECT"},
		{"SELECT a, count(*) FROM notes GROUP BY a WITH ROLLUP HAVING " + u + " AND a = 1", "notes: SELECT"},
		{"SELECT " + u + " FROM notes", "notes: SELECT"},
		{"SELECT * FROM notes WHERE x = '" + u + "'", "notes: SELECT"},
		{"SELECT * FROM notes /* " + u + " */ JOIN tags ON 1 = 1", "notes: SELECT; tags: SELECT"},
		{"SELECT * FROM notes WHERE id = :" + u, "notes: SELECT"},
		{"SELECT * FROM notes LIMIT 1" + u, "notes: SELECT"},
		{"SELECT * FROM notes " + u, "notes: SELECT"},
		{"SELECT * FROM notes, " + u, "notes: SELECT"},
		// After a part that is not known, a comma and a name prove nothing:
		// the part may be an ORDER BY, and the name a column.
		{"SELECT * FROM " + u + ", notes", "-"},
		{"SELECT * FROM notes " + u + ", id DESC", "notes: SELECT"},
		{"SELECT * FROM notes n " + u + ", id LIMIT 10", "notes: SELECT"},
		{"SELECT * FROM notes" + u + ", id", "-"},
		{"SELECT * FROM notes n, tags " + u + ", created_at", "notes: SELECT; tags: SELECT"},
		{"SELECT * FROM (SELECT 1) s " + u + ", notes", "-"},
		{"SELECT * FROM (SELECT " + u + ") s, notes", "-"},
		{"SELECT * FROM notes " + u + " JOIN tags t ON 1 = 1", "notes: SELECT; tags: SELECT"},
		{"DELETE x FROM (SELECT * FROM notes) " + u + " WHERE 1 = 1", "notes: DELETE"},
		{"SELECT * FROM " + u, "-"},
		{"SELECT * FROM notes_" + u, "-"},
		{"SELECT * FROM " + u + "_notes", "-"},
		{"SELECT * FROM " + u + ".notes", "-"},
		{"SELECT * FROM dbo." + u, "-"},
		{"SELECT * FROM \"notes_" + u + "\" JOIN tags ON 1 = 1", "tags: SELECT"},
		{"SELECT * FROM [notes " + u + "] JOIN tags ON 1 = 1", "tags: SELECT"},
		{"SELECT * FROM notes" + u + " JOIN tags t ON 1 = 1", "tags: SELECT"},
		{"SELECT * FROM " + u + " n JOIN tags t ON 1 = 1", "tags: SELECT"},
		{"SELECT * " + u + " notes", "-"},
		{u + " FROM notes", "-"},
		{u, "-"},
		{"SELECT * FROM notes; " + u + " FROM tags", "notes: SELECT"},
		{"INSERT INTO notes" + u + " (text) VALUES (?)", "-"},
		{"INSERT INTO " + u + " SELECT * FROM notes", "notes: SELECT"},
		{"UPDATE " + u + " SET x = (SELECT max(y) FROM tags)", "tags: SELECT"},
		{"DELETE FROM " + u + " WHERE id IN (SELECT note_id FROM tags)", "tags: SELECT"},
		{"UPDATE notes SET text = ? WHERE " + u, "notes: UPDATE"},
		{"UPDATE b SET x = 1 FROM books b WHERE " + u, "books: UPDATE"},
		// The alias that is not known may be b: the table of the statement
		// has its operation, as every table had in v1.2.0.
		{"UPDATE b SET x = 1 FROM books " + u, "books: UPDATE"},
		{"DELETE " + u + " FROM notes n JOIN tags t ON 1 = 1", "notes: DELETE; tags: DELETE"},
		// The alias of a table that is not known is not a table.
		{"UPDATE b SET x = 1 FROM " + u + " b JOIN authors a ON 1 = 1", "authors: SELECT"},
		{"UPDATE b SET x = 1 FROM dbo." + u + " AS b, authors", "-"},
		{"DELETE b FROM " + u + " b JOIN authors a ON 1 = 1", "authors: SELECT"},
		// A name of WITH that is not known may be any name of one part.
		{"WITH " + u + " AS (SELECT * FROM notes) SELECT * FROM tags JOIN dbo.audit ON 1 = 1", "dbo.audit: SELECT"},
		{"WITH c AS (SELECT * FROM notes), x" + u + " (id) AS (SELECT 1) DELETE FROM tags", "-"},
		// A part between WITH and the statement may define any name.
		{"WITH " + u + " SELECT * FROM c JOIN dbo.notes n ON 1 = 1", "dbo.notes: SELECT"},
		{"WITH a AS (SELECT 1) " + u + " SELECT * FROM c JOIN dbo.notes n ON 1 = 1", "dbo.notes: SELECT"},
		{"WITH " + u + " c AS (SELECT * FROM c) SELECT * FROM tags", "-"},
		{"WITH c " + u + " AS (SELECT 1) SELECT * FROM c", "-"},
		{"SELECT * FROM notes n WHERE EXISTS (WITH " + u + " SELECT 1 FROM c) ", "-"},
		{"SELECT * FROM notes ORDER BY id FETCH FIRST 3 ROWS WITH TIES " + u, "notes: SELECT"},
		{"SELECT * FROM notes WITH (NOLOCK) WHERE " + u, "notes: SELECT"},
		{"WITH c AS (SELECT * FROM notes WHERE " + u + ") SELECT * FROM c JOIN tags ON 1 = 1", "notes: SELECT; tags: SELECT"},
		{"WITH c AS (SELECT 1) SELECT * FROM c WHERE " + u + "; SELECT * FROM tags " + u, "tags: SELECT"},
		// A table is listed only when it is one also without the part.
		{"SELECT * FROM a " + u + ".b JOIN tags ON 1 = 1", "tags: SELECT"},
		{"SELECT * FROM f " + u + "(1) JOIN tags ON 1 = 1", "tags: SELECT"},
		{"SELECT * FROM \"x\"" + u + "\"y\" JOIN tags ON 1 = 1", "tags: SELECT"},
		{"-" + u + "- FROM notes\nSELECT * FROM tags", "tags: SELECT"},
		{"SELECT * FROM tags -" + u + "- JOIN notes ON 1 = 1", "tags: SELECT"},
		// b may be the alias that is not known.
		{"DELETE FROM b " + u + " FROM dbo.books " + u + " JOIN authors a ON 1 = 1", "authors: DELETE; dbo.books: DELETE"},
		{"DELETE FROM b " + u + " FROM dbo.books b JOIN authors a ON 1 = 1", "authors: SELECT; dbo.books: DELETE"},
		{"DELETE FROM b FROM dbo.books " + u + " JOIN authors a ON 1 = 1", "authors: DELETE; dbo.books: DELETE"},
		{"SELECT * FROM tags /" + u + "* JOIN notes ON 1 = 1 */", "tags: SELECT"},
		{"SELECT * FROM notes n, " + u + ", tags", "notes: SELECT"},
		{"DELETE FROM notes " + u + " WHERE id IN (SELECT note_id FROM tags)", "notes: DELETE; tags: SELECT"},
	} {
		for _, wide := range []bool{false, true} {
			r := readSQL(c.sql, wide)
			if got := sqlAccessText(r.tables); got != c.want {
				t.Errorf("readSQL(%q, wide %v) = %q, want %q", c.sql, wide, got, c.want)
			}
		}
		if problem := sqlReadProblem(c.sql); problem != "" {
			t.Errorf("%q: %s", c.sql, problem)
		}
	}
	if verb, _ := sqlTables(u + " FROM notes"); verb != "" {
		t.Errorf("the verb of a statement whose first word is not known is %q", verb)
	}
}

// TestSinceV12: the guard adds a table of v1.2.0 that the reader does not
// have, with the operation of v1.2.0, and nothing else.
func TestSinceV12(t *testing.T) {
	t.Parallel()
	r := readSQL("UPDATE b SET x = 1 FROM books b JOIN authors a ON 1 = 1", false)
	if got := sqlAccessText(sinceV12(r, []string{"b", "books", "authors"}, "UPDATE")); got != "authors: SELECT; books: UPDATE" {
		t.Errorf("an alias came back: %q", got)
	}
	if got := sqlAccessText(sinceV12(r, []string{"B", "books", "authors", "ghost"}, "UPDATE")); got != "authors: SELECT; books: UPDATE; ghost: UPDATE" {
		t.Errorf("a table of v1.2.0 that the reader does not have: %q", got)
	}
	if got := sqlAccessText(sinceV12(sqlRead{}, []string{"notes"}, "DELETE")); got != "notes: DELETE" {
		t.Errorf("a reader that finds nothing: %q", got)
	}
	// What trace.DescribeSQL reads and is not a table is not added again,
	// unless the statement would list nothing: v1.2.0 listed a table for it,
	// and an endpoint that runs it through a handle the analyzer does not
	// know documents the outages of the database because of that.
	for _, c := range []struct{ sql, want string }{
		{"SELECT CONVERT(name USING utf8mb4) FROM notes", "notes: SELECT"},
		{"SELECT CONVERT(name USING utf8mb4)", "utf8mb4: SELECT"},
		{"DELETE FROM b FROM dbo.books b JOIN authors a ON a.id = b.author_id", "authors: SELECT; dbo.books: DELETE"},
		{"DELETE FROM b USING books AS b JOIN authors a ON a.id = b.author_id", "authors: SELECT; books: DELETE"},
		{"DELETE notes WHERE id = 1", "-"},
		{"DELETE notes WHERE id IN (SELECT id FROM tags)", "notes: DELETE; tags: SELECT"},
		{"MERGE stock AS s USING incoming AS i ON s.id = i.id WHEN MATCHED THEN DELETE", "incoming: SELECT; stock: MERGE"},
	} {
		op, v12 := trace.DescribeSQL(c.sql)
		if got := sqlAccessText(sinceV12(readSQL(c.sql, false), v12, strings.ToUpper(op))); got != c.want {
			t.Errorf("sinceV12 of %q = %q, want %q (v1.2.0 read %q)", c.sql, got, c.want, v12)
		}
	}
}

// sqlGenTables are the tables of the generated statements: how each one is
// written and its name.
var sqlGenTables = []struct{ text, name string }{
	{"notes", "notes"}, {"tags", "tags"}, {"audit_log", "audit_log"}, {"dbo.Books", "dbo.Books"},
	{"[dbo].[Authors]", "dbo.Authors"}, {"`shop`.`orders`", "shop.orders"}, {`"Users"`, "Users"},
	{"#temp", "#temp"}, {"shop.dbo.items", "shop.dbo.items"}, {"libros_año", "libros_año"},
	{`"sales"."Order Lines"`, "sales.Order Lines"}, {"[Order Details]", "Order Details"},
}

// sqlGen writes statements whose tables and operations are known because of
// how they are made.
type sqlGen struct {
	rnd   *rand.Rand
	names int
	// want are the tables of the statement being written, and strict those
	// that trace.DescribeSQL reads too: all but the ones that follow a
	// subquery in a FROM list.
	want, strict map[string]map[string]bool
}

func (g *sqlGen) one(list ...string) string { return list[g.rnd.IntN(len(list))] }

// use writes a table and records its operation.
func (g *sqlGen) use(op string) string { return g.used(op, false) }

// used is use, for a table that only the reader for GORM finds when
// wideOnly is set.
func (g *sqlGen) used(op string, wideOnly bool) string {
	t := sqlGenTables[g.rnd.IntN(len(sqlGenTables))]
	record := func(want map[string]map[string]bool) {
		if want[t.name] == nil {
			want[t.name] = map[string]bool{}
		}
		want[t.name][op] = true
	}
	record(g.want)
	if !wideOnly {
		record(g.strict)
	}
	return t.text
}

func (g *sqlGen) name(prefix string) string {
	g.names++
	return fmt.Sprintf("%s%d", prefix, g.names)
}

// noise is text between two parts of a statement that names no table.
func (g *sqlGen) noise() string {
	return g.one(" ", " ", " ", "\n", "\t", " /* FROM fake JOIN x */ ", " -- UPDATE fake SET y\n", " /* it's */ ")
}

func (g *sqlGen) cond() string {
	return g.one("x.id = $1", "y = ?", "z = @p1", "w = :name", "v = 'FROM fake JOIN nope'", "u LIKE '%''s INTO x%'",
		"EXTRACT(YEAR FROM created_at) = 2020", "a IS DISTINCT FROM b", "n = 1::int", "t = $$ UPDATE fake $$",
		"SUBSTRING(title FROM 2 FOR 3) = 'x'", "k IN (1, 2, 3)")
}

// item is one item of a FROM list: a table, with or without an alias, or a
// subquery.
func (g *sqlGen) item(depth int) string {
	text, _ := g.listed(depth, false)
	return text
}

// listed is item for a list in which a subquery came before when afterSub
// is set. sub reports a subquery.
func (g *sqlGen) listed(depth int, afterSub bool) (text string, sub bool) {
	if depth < 2 && g.rnd.IntN(6) == 0 {
		return "(" + g.query(depth+1) + ") " + g.one("", "AS ") + g.name("s"), true
	}
	return g.used(opSelect, afterSub) + g.one("", " "+g.name("a"), " AS "+g.name("a")), false
}

// query is a SELECT statement.
func (g *sqlGen) query(depth int) string {
	var b strings.Builder
	first, afterSub := g.listed(depth, false)
	b.WriteString("SELECT" + g.noise() + g.one("*", "id, title", "count(*)", "DISTINCT id") + g.noise() + "FROM " + first)
	for g.rnd.IntN(3) == 0 {
		next, sub := g.listed(depth, afterSub)
		b.WriteString(", " + next)
		afterSub = afterSub || sub
	}
	for g.rnd.IntN(2) == 0 {
		join := g.one("JOIN", "LEFT JOIN", "INNER JOIN", "LEFT OUTER JOIN", "FULL JOIN")
		b.WriteString(g.noise() + join + " " + g.item(depth) + g.one(" ON "+g.cond(), " USING (id)"))
	}
	if g.rnd.IntN(4) == 0 {
		b.WriteString(g.noise() + "CROSS JOIN " + g.item(depth))
	}
	if g.rnd.IntN(2) == 0 {
		b.WriteString(g.noise() + "WHERE " + g.cond())
		if depth < 2 && g.rnd.IntN(3) == 0 {
			b.WriteString(" AND id IN (" + g.query(depth+1) + ")")
		}
	}
	if depth == 0 {
		b.WriteString(g.one("", "", " ORDER BY id LIMIT 10", " FOR UPDATE", " GROUP BY id HAVING count(*) > 1"))
	}
	return b.String()
}

// statement writes one statement and returns it with its verb and with its
// tables: a table that the statement writes has the operation of its
// keyword, and every other table has SELECT.
func (g *sqlGen) statement() (sql, verb string, strict, want map[string]map[string]bool) {
	g.want, g.strict = map[string]map[string]bool{}, map[string]map[string]bool{}
	in := func() string {
		if g.rnd.IntN(2) == 0 {
			return " WHERE id IN (" + g.query(1) + ")"
		}
		return g.one("", " WHERE "+g.cond())
	}
	switch g.rnd.IntN(13) {
	case 0, 1:
		sql, verb = g.query(0), "select"
	case 2:
		sql, verb = "INSERT INTO "+g.use(opInsert)+" (a, b) VALUES (?, ?)"+
			g.one("", " ON CONFLICT (id) DO UPDATE SET a = EXCLUDED.a", " ON DUPLICATE KEY UPDATE a = VALUES(a)")+g.one("", " RETURNING id"), "insert"
	case 3:
		sql, verb = "INSERT INTO "+g.use(opInsert)+g.one(" ", " (a, b) ")+g.query(0), "insert"
	case 4:
		a := g.name("a")
		sql, verb = "UPDATE "+g.one("", "ONLY ")+g.use(opUpdate)+g.one("", " "+a, " AS "+a)+g.noise()+"SET a = ?, b = 'FROM fake'"+in(), "update"
	case 5:
		sql = "UPDATE " + g.use(opUpdate) + " SET a = s.a FROM " + g.item(0)
		if g.rnd.IntN(2) == 0 {
			sql += " JOIN " + g.item(0) + " ON " + g.cond()
		}
		sql, verb = sql+" WHERE "+g.cond(), "update"
	case 6:
		a := g.name("a")
		sql, verb = "UPDATE "+a+" SET x = 1 FROM "+g.use(opUpdate)+g.one(" ", " AS ")+a+" JOIN "+g.item(0)+" ON "+g.cond()+in(), "update"
	case 7:
		sql, verb = "DELETE FROM "+g.one("", "ONLY ")+g.use(opDelete)+in(), "delete"
	case 8:
		sql, verb = "DELETE FROM "+g.use(opDelete)+" USING "+g.use(opSelect)+" WHERE "+g.cond(), "delete"
	case 9:
		a := g.name("a")
		sql, verb = "DELETE "+a+" FROM "+g.use(opDelete)+" "+a+" JOIN "+g.item(0)+" ON "+g.cond()+in(), "delete"
	case 10:
		a, s := g.name("a"), g.name("a")
		sql, verb = "MERGE INTO "+g.use(opMerge)+" AS "+a+" USING "+g.use(opSelect)+" AS "+s+" ON "+a+".id = "+s+".id"+
			" WHEN MATCHED THEN UPDATE SET x = "+s+".x WHEN NOT MATCHED THEN INSERT (x) VALUES ("+s+".x)", "merge"
	case 11:
		c := g.name("c")
		with := "WITH " + c + " AS (" + g.query(1) + ")"
		if g.rnd.IntN(2) == 0 {
			with += ", " + g.name("c") + " (id) AS " + g.one("", "MATERIALIZED ", "NOT MATERIALIZED ") + "(SELECT id FROM " + c + ")"
		}
		if g.rnd.IntN(2) == 0 {
			sql, verb = with+" SELECT * FROM "+c+" JOIN "+g.item(0)+" ON "+g.cond(), "select"
		} else {
			sql, verb = with+" DELETE FROM "+g.use(opDelete)+" WHERE id IN (SELECT id FROM "+c+")", "delete"
		}
	default:
		sql, verb = "SELECT * INTO "+g.use(opInsert)+" FROM "+g.item(0)+in(), "select"
	}
	for _, want := range []map[string]map[string]bool{g.want, g.strict} {
		for _, ops := range want {
			if len(ops) > 1 {
				delete(ops, opSelect) // a written table is shown as written
			}
		}
	}
	return sql, verb, g.strict, g.want
}

func sqlWantText(want map[string]map[string]bool) string {
	var list []model.TableAccess
	for name, ops := range want {
		ta := model.TableAccess{Table: name}
		for op := range ops {
			ta.Operations = append(ta.Operations, op)
		}
		sort.Strings(ta.Operations)
		list = append(list, ta)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Table < list[j].Table })
	return sqlAccessText(list)
}

// TestSQLTablesByConstruction: for statements of every kind, written with
// every kind of name, alias, comment, string and parameter, the reader gives
// exactly the tables and the operations that the statement was made with,
// for database/sql and for GORM, alone and after other statements. With a
// part that is not known in it, the reader lists no table that depends on
// that part.
func TestSQLTablesByConstruction(t *testing.T) {
	t.Parallel()
	g := &sqlGen{rnd: rand.New(rand.NewPCG(13, 2026))}
	check := func(sql, verb, strict, want string) {
		t.Helper()
		for _, wide := range []bool{false, true} {
			r := readSQL(sql, wide)
			expect := want
			if !wide {
				expect = strict
			}
			if got := sqlAccessText(r.tables); got != expect || r.verb != verb {
				t.Fatalf("readSQL(wide %v) = %q, %q; want %q, %q\nSQL: %s", wide, r.verb, got, verb, expect, sql)
			}
		}
		if problem := sqlReadProblem(sql); problem != "" {
			t.Fatalf("%s\nSQL: %s", problem, sql)
		}
	}
	for range 4000 {
		sql, verb, strict, want := g.statement()
		check(sql, verb, sqlWantText(strict), sqlWantText(want))
		if _, v12 := trace.DescribeSQL(sql); len(v12) < len(strict) {
			t.Fatalf("trace.DescribeSQL has %q, fewer than the tables of the statement %q\nSQL: %s", v12, sqlWantText(strict), sql)
		}
		// The same statement with a part that is not known: in any place,
		// and in the place of one of its words. No table may depend on it.
		cut := g.rnd.IntN(len(sql) + 1)
		for cut < len(sql) && !utf8.RuneStart(sql[cut]) {
			cut++
		}
		words := strings.Fields(sql)
		words[g.rnd.IntN(len(words))] = sqlUnknownText
		for _, unknown := range []string{sql[:cut] + sqlUnknownText + sql[cut:], strings.Join(words, " ")} {
			if problem := sqlReadProblem(unknown); problem != "" {
				t.Fatalf("%s\nSQL: %s", problem, unknown)
			}
		}
	}
	for range 1500 {
		all, allStrict := map[string]map[string]bool{}, map[string]map[string]bool{}
		union := func(dst, src map[string]map[string]bool) {
			for name, ops := range src {
				if dst[name] == nil {
					dst[name] = map[string]bool{}
				}
				for op := range ops {
					dst[name][op] = true
				}
			}
		}
		var parts []string
		first := ""
		for i := range 1 + g.rnd.IntN(3) {
			sql, verb, strict, want := g.statement()
			if i == 0 {
				first = verb
			}
			parts = append(parts, sql)
			union(all, want)
			union(allStrict, strict)
		}
		check(strings.Join(parts, g.one(";", "; ", ";\n", " ;\n\n")), first, sqlWantText(allStrict), sqlWantText(all))
	}
}

// TestSQLTablesBounded: text made to cost more than its length does not:
// the reader keeps a bounded number of tokens and its work is in proportion
// to them, also where trace.DescribeSQL reads the same tokens again.
func TestSQLTablesBounded(t *testing.T) {
	t.Parallel()
	const n = maxSQLTokens
	texts := map[string]string{
		"from list of keywords":    strings.Repeat("FROM from from, ", n),
		"open parentheses":         strings.Repeat("(", 2*n),
		"close parentheses":        strings.Repeat(")", 2*n),
		"pairs":                    strings.Repeat("()", n),
		"nested queries":           strings.Repeat("(SELECT * FROM t WHERE x IN ", n/8) + strings.Repeat(")", n/8),
		"names of WITH written":    "WITH " + strings.Repeat("c AS (), ", n/10) + "d AS () SELECT 1; " + strings.Repeat("INSERT INTO c; ", n/8),
		"one name of WITH read":    "WITH " + strings.Repeat("c AS (SELECT * FROM c), ", n/10) + "d AS (SELECT 1) SELECT * FROM c",
		"one name of WITH written": "WITH " + strings.Repeat("c AS (), ", n/10) + "d AS (SELECT * FROM t) " + strings.Repeat("INSERT INTO c ", n/8),
		"from inside a list":       "SELECT * FROM " + strings.Repeat("x.from y, ", n/5) + "t",
		"with in a row":            strings.Repeat("WITH c AS (SELECT * FROM c) ", n/9),
		"long qualified name":      "SELECT * FROM " + strings.Repeat("a.", n) + "a",
		"qualified keywords":       "SELECT * FROM " + strings.Repeat("from.", n) + "a",
		"delete targets":           "DELETE " + strings.Repeat("a, ", n) + "FROM t",
		"delete in a row":          strings.Repeat("DELETE a, b, c, d, e, f, g, h, i, j, k, l, m, n, o, p, q ", n/20),
		"aliases":                  "UPDATE b SET x = 1 FROM " + strings.Repeat("t b, ", n/3) + "t b",
		"alias joins":              "DELETE b FROM " + strings.Repeat("t b JOIN ", n/3) + "t b",
		"statements":               strings.Repeat("UPDATE b SET x = 1 FROM t b; ", n/10),
		"hints":                    strings.Repeat("FROM t (NOLOCK, ", n/5),
		"hint lists":               "SELECT * FROM t (" + strings.Repeat("NOLOCK, ", n/2) + "x)" + strings.Repeat(" JOIN t (NOLOCK)", n/8),
		"not materialized":         strings.Repeat("x AS NOT MATERIALIZED ", n/4),
		"only":                     "SELECT * FROM " + strings.Repeat("ONLY LATERAL ", n),
		"joins":                    "SELECT * FROM a" + strings.Repeat(" JOIN b ON 1 = 1", n/5),
		"many tables":              "SELECT * FROM t0" + sqlNumbered(" JOIN t%d ON 1 = 1", n/6),
		"quotes":                   strings.Repeat("'", 2*n+1),
		"double quotes":            strings.Repeat("\"", 2*n+1),
		"brackets":                 strings.Repeat("[", 2*n),
		"bracket names":            strings.Repeat("FROM [a b] ", n/2),
		"comments":                 strings.Repeat("/*", 2*n),
		"line comments":            strings.Repeat("-- x FROM y\n", n),
		"hash comments":            strings.Repeat("# x FROM y\n", n),
		"dollars":                  strings.Repeat("$$", 2*n+1),
		"semicolons":               strings.Repeat(";", 2*n),
		"unknown parts":            strings.Repeat(sqlUnknownText+" ", 2*n),
		"unknown tables":           "SELECT * FROM " + strings.Repeat(sqlUnknownText+", ", n),
		"unknown names of WITH":    "WITH " + strings.Repeat(sqlUnknownText+" AS (SELECT 1), ", n/7) + "c AS (SELECT 1) SELECT * FROM t",
		"not UTF-8":                strings.Repeat("\xff\xfe FROM \xef\xbf ", n),
		"zero bytes":               strings.Repeat("\x00FROM\x00t\x00", n),
		"one megabyte":             "SELECT * FROM notes WHERE x IN (" + strings.Repeat("?, ", 1<<19) + "?)",
		"past the limit":           strings.Repeat("x ", 2*n) + "FROM notes",
	}
	for name, sql := range texts {
		if problem := sqlReadProblem(sql); problem != "" {
			t.Errorf("%s: %s", name, problem)
		}
		// Twice the text is at most twice the work, plus what one statement costs.
		half := readSQL(sql[:len(sql)/2], true)
		whole := readSQL(sql, true)
		if whole.work > 2*half.work+sqlWorkPerToken*64 && whole.tokens <= 2*half.tokens+1 {
			t.Errorf("%s: work %d for the whole text and %d for half of it", name, whole.work, half.work)
		}
	}
	// The tables of a long statement are still found.
	if got := sqlAccessText(readSQL(texts["joins"], false).tables); got != "a: SELECT; b: SELECT" {
		t.Errorf("joins: %q", got)
	}
	if got := len(readSQL(texts["many tables"], true).tables); got != n/6+1 {
		t.Errorf("many tables: %d tables, want %d", got, n/6+1)
	}
	// Past the limit of tokens nothing is read for database/sql, as in
	// trace.DescribeSQL; for GORM the reader of v1.2.0 reads the rest.
	if got := sqlAccessText(readSQL(texts["past the limit"], false).tables); got != "-" {
		t.Errorf("past the limit: %q", got)
	}
	if got := sqlAccessText(readSQL(texts["past the limit"], true).tables); got != "notes: SQL" {
		t.Errorf("past the limit, for GORM: %q", got)
	}
}

func sqlNumbered(format string, n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, format, i)
	}
	return b.String()
}
