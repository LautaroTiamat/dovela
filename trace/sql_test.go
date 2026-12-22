package trace

import (
	"slices"
	"strings"
	"testing"
)

func TestDescribeSQL(t *testing.T) {
	cases := []struct {
		sql    string
		op     string
		tables []string
	}{
		{"SELECT id, title FROM books WHERE id = $1", "select", []string{"books"}},
		{"select * from public.books b join authors a on a.id = b.author_id", "select", []string{"public.books", "authors"}},
		{`SELECT * FROM "Books" AS b, "sales"."Orders" o WHERE b.id = o.book_id`, "select", []string{"Books", "sales.Orders"}},
		{"SELECT * FROM [dbo].[books] WITH (NOLOCK)", "select", []string{"dbo.books"}},
		{"SELECT * FROM `shop`.`books` LIMIT 1", "select", []string{"shop.books"}},
		{"-- name: GetBook :one\nSELECT id FROM books WHERE id = ? /* comment FROM nope */", "select", []string{"books"}},
		{"INSERT INTO books (title, price) VALUES (@p1, @p2) RETURNING id", "insert", []string{"books"}},
		{"INSERT INTO stock SELECT * FROM incoming", "insert", []string{"stock", "incoming"}},
		{"INSERT INTO books (id) VALUES ($1) ON CONFLICT (id) DO UPDATE SET title = EXCLUDED.title", "insert", []string{"books"}},
		{"INSERT INTO books (id) VALUES (?) ON DUPLICATE KEY UPDATE title = VALUES(title)", "insert", []string{"books"}},
		{"UPDATE ONLY books SET stock = stock - 1 WHERE id = :id", "update", []string{"books"}},
		{"update books set title = 'FROM fake JOIN x' where id = 1", "update", []string{"books"}},
		{"DELETE FROM sales USING books WHERE sales.book_id = books.id", "delete", []string{"sales", "books"}},
		{"SELECT * FROM books FOR UPDATE", "select", []string{"books"}},
		{"SELECT EXTRACT(YEAR FROM created_at), SUBSTRING(title FROM 2 FOR 3), TRIM(BOTH FROM title) FROM books", "select", []string{"books"}},
		{"SELECT a IS DISTINCT FROM b FROM books", "select", []string{"books"}},
		{"SELECT * FROM generate_series(1, 10) g JOIN LATERAL (SELECT 1) x ON true", "select", nil},
		{"SELECT * FROM (SELECT id FROM books) sub", "select", []string{"books"}},
		{"WITH recent AS (SELECT * FROM books WHERE year > 2020), top (id) AS MATERIALIZED (SELECT id FROM recent) DELETE FROM sales WHERE book_id IN (SELECT id FROM top)", "delete", []string{"books", "sales"}},
		{"WITH RECURSIVE tree AS (SELECT id FROM nodes UNION ALL SELECT n.id FROM nodes n JOIN tree t ON n.parent = t.id) SELECT * FROM tree", "select", []string{"nodes"}},
		{"(SELECT id FROM a) UNION (SELECT id FROM b)", "select", []string{"a", "b"}},
		{"MERGE INTO stock AS s USING incoming AS i ON s.id = i.id WHEN MATCHED THEN UPDATE SET qty = i.qty;", "merge", []string{"stock", "incoming"}},
		{"SELECT * FROM a JOIN b USING (id)", "select", []string{"a", "b"}},
		{"SELECT * FROM #temp", "select", []string{"#temp"}},
		{"SELECT $$ FROM x $$, 'it''s FROM y' FROM z", "select", []string{"z"}},
		{"SELECT 1::int FROM t1, t2", "select", []string{"t1", "t2"}},
		{"CALL refresh_totals()", "call", nil},
		{"EXEC dbo.Refresh @id = 1", "exec", nil},
		{"SELECT 1", "select", nil},
		{"", "", nil},
		{"  ", "", nil},
		{"/* unterminated", "", nil},
		{"SELECT * FROM \"unterminated", "select", []string{"unterminate"}},
		{"SELECT * FROM [unterminated", "select", []string{"unterminated"}},
		{"SELECT 'unterminated FROM x", "select", nil},
		{"SELECT * FROM libros_año", "select", []string{"libros_año"}},
		{"# comment\nSELECT 1 FROM t", "select", []string{"t"}},
	}
	for _, c := range cases {
		op, tables := DescribeSQL(c.sql)
		if op != c.op || !slices.Equal(tables, c.tables) {
			t.Errorf("DescribeSQL(%q) = %q, %q; want %q, %q", c.sql, op, tables, c.op, c.tables)
		}
	}
}

func TestDescribeSQLBounded(t *testing.T) {
	sql := "SELECT * FROM a" + strings.Repeat(" JOIN b ON 1 = 1", 5000)
	if _, tables := DescribeSQL(sql); !slices.Equal(tables, []string{"a", "b"}) {
		t.Fatalf("tables = %q", tables)
	}
}
