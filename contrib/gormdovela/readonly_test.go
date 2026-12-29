package gormdovela

import "testing"

// TestReadOnly: the statements that may write are not reads, whatever
// trace.DescribeSQL names them, and a doubt counts as a write.
func TestReadOnly(t *testing.T) {
	writes := append([]string{
		"INSERT INTO t (a) VALUES (1) RETURNING id",
		"UPDATE t SET a = 1",
		"EXEC purge",
		"CALL purge()",
		"",
		// "--" is not a comment for MySQL without a space after it, and
		// MySQL runs the text of a comment that starts with "/*!".
		"SELECT 1--1; DELETE FROM t",
		"SELECT 1 /*! ; DELETE FROM t */",
		// A batch of SQL Server has no semicolons.
		"SELECT 1 DELETE FROM t",
		"SELECT 1 EXEC purge",
		"SELECT 1 EXECUTE purge",
		"SELECT 1 MERGE t USING s ON t.id = s.id WHEN NOT MATCHED THEN DO NOTHING",
		// After a semicolon, only a read keeps the text a read.
		"SELECT 1;\n\n-- then\nCALL purge()",
		"SELECT 1; (DELETE FROM t)",
		"SELECT 1; \"x\"",
		"SELECT 1; 2",
		"SELECT 1; ?",
		"SELECT 1; t.select",
		"SELECT 1; TRUNCATE TABLE t",
		// Not sure: the word may be the name of a column.
		"SELECT update FROM t",
		"SELECT insert FROM t",
		"SELECT id FROM t WHERE [my delete] = 1",
		"SELECT a FROM t UPDATE",
		"SELECT a FROM t FOR SHARE; UPDATE t SET a = 1",
		"SELECT 1 FOR (UPDATE t SET a = 1)",
		"SELECT 1 FOR, UPDATE t SET a = 1",
		// A backslash before a quote ends the string or not, by the database.
		"SELECT 'a\\'', 1; DELETE FROM t; SELECT 'b', '\\''",
		"SELECT $x",
		"SELECT \"a\\\"; DELETE FROM t; SELECT \"",
	}, queriesThatWrite...)
	for _, sql := range writes {
		if readOnly(sql) {
			t.Errorf("%q is taken as a read", sql)
		}
	}
	reads := append([]string{
		"SELECT t.update, :delete, @insert, #into FROM t",
		"SELECT $1, $2 FROM t WHERE a = ?",
		"SELECT 1;",
		"SELECT 1; ; (SELECT 2);\n-- end",
		"SELECT 1; WITH n AS (SELECT 2) SELECT * FROM n; VALUES (1); SHOW TABLES",
		"SELECT 1 -- insert",
		"SELECT 1 --",
		"SELECT [delete], [dbo].[update] FROM t",
		"SELECT id FROM t FOR UPDATE OF t NOWAIT",
		"SELECT id FROM t FOR /* lock */ UPDATE",
		"SELECT 'a''b', \"c\"\"d\", `e``f`, `g\\h` FROM t",
		"SELECT a$b, 1.5e3, 0x1F FROM t",
		"SELECT updated_at FROM t WHERE deleted_at IS NULL AND inserted > 1",
		"select id from t where name = 'it''s -- not a comment' and x = 1",
	}, readsOnly...)
	for _, sql := range reads {
		if !readOnly(sql) {
			t.Errorf("%q is taken as a write", sql)
		}
	}
}
