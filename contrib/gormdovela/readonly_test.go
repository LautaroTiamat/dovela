package gormdovela

import (
	"os"
	"strings"
	"testing"
)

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
		"SELECT 1 /*! DROP TABLE t */",
		// A batch of SQL Server has no semicolons.
		"SELECT 1 DELETE FROM t",
		"SELECT 1 EXEC purge",
		"SELECT 1 EXECUTE purge",
		"SELECT 1 MERGE t USING s ON t.id = s.id WHEN NOT MATCHED THEN DO NOTHING",
		"SELECT 1 CREATE TABLE u (a int)",
		"SELECT 1 GRANT SELECT ON t TO u",
		"SELECT 1 REPLACE INTO t VALUES (1)",
		"SELECT 1DELETE FROM t",
		// After a semicolon, only a read keeps the text a read.
		"SELECT 1;\n\n-- then\nCALL purge()",
		"SELECT 1; (DELETE FROM t)",
		"SELECT 1; \"x\"",
		"SELECT 1; [x]",
		"SELECT 1; 2",
		"SELECT 1; ?",
		"SELECT 1; t.select",
		"SELECT 1; TRUNCATE TABLE t",
		"SELECT 1; REPLACE t VALUES (1)",
		"SELECT 1; VACUUM",
		// Not sure: the word may be the name of a column.
		"SELECT update FROM t",
		"SELECT insert FROM t",
		"SELECT id FROM t WHERE [my delete] = 1",
		"SELECT :delete FROM t",
		"SELECT #into FROM t",
		"SELECT a FROM t UPDATE",
		"SELECT a FROM t FOR SHARE; UPDATE t SET a = 1",
		"SELECT 1 FOR (UPDATE t SET a = 1)",
		"SELECT 1 FOR, UPDATE t SET a = 1",
		"SELECT a FROM t FOR\u00a0UPDATE",
		// A backslash before a quote ends the string or not, by the database.
		"SELECT 'a\\'', 1; DELETE FROM t; SELECT 'b', '\\''",
		"SELECT \"a\\\"; DELETE FROM t; SELECT \"",
		"SELECT a FROM t WHERE a LIKE ? ESCAPE '\\'; DELETE FROM t WHERE a = '\\'",
		// Names that only some databases read as names.
		"SELECT `a'b` FROM t; DELETE FROM t WHERE `x'y` = 1",
		"SELECT [a]] DELETE FROM t --] FROM t",
		"SELECT [a FROM t; DELETE FROM t",
		"SELECT $x$ FROM t; DELETE FROM t --$x$",
		"SELECT 1 -- x\r\n; DELETE FROM t",
	}, queriesThatWrite...)
	for _, sql := range writes {
		if readOnly(sql) {
			t.Errorf("%q is taken as a read", sql)
		}
	}
	reads := append([]string{
		"SELECT t.update, @insert, \"t\".delete, [t].[into] FROM t",
		"SELECT $1, $2 FROM t WHERE a = ?",
		"SELECT $x",
		"SELECT 1;",
		"SELECT 1; ; (SELECT 2);\n-- end",
		"SELECT 1; WITH n AS (SELECT 2) SELECT * FROM n; VALUES (1); SHOW TABLES",
		"SELECT 1 -- insert",
		"SELECT 1 -- insert\r\n FROM t",
		"SELECT 1 --",
		"SELECT [delete], [dbo].[update] FROM t",
		"SELECT id FROM t FOR UPDATE OF t NOWAIT",
		"SELECT id FROM t FOR /* lock */ UPDATE",
		"SELECT 'a''b', \"c\"\"d\", `e``f`, `g\\h` FROM t",
		"SELECT a$b, 1.5e3, 0x1F FROM t",
		"SELECT updated_at FROM t WHERE deleted_at IS NULL AND inserted > 1",
		"select id from t where name = 'it''s -- not a comment' and x = 1",
		// With a word that writes, the strings are read: a backslash that
		// every database reads in the same way is not a doubt.
		"SELECT a FROM t WHERE b = 'x\\\\' FOR UPDATE",
		"SELECT a FROM t WHERE b ~ '^\\d+$' AND c = 'drop' FOR UPDATE",
		"SELECT a[1], b[2:3], c[i - 1] FROM t FOR UPDATE",
		"SELECT `id`, `name` FROM `t` WHERE `t`.`deleted_at` IS NULL FOR UPDATE",
		"SELECT a FROM t OPTION (MERGE UNION)",
		"SELECT a FROM t WHERE b = 'año' FOR UPDATE",
	}, readsOnly...)
	for _, sql := range reads {
		if !readOnly(sql) {
			t.Errorf("%q is taken as a write", sql)
		}
	}
}

// TestReadOnlyIsLinear: a long text costs in proportion to its length.
func TestReadOnlyIsLinear(t *testing.T) {
	for _, piece := range []string{"[a] ", "; ", "/* x */ ", "'a' ", "-- x\n", "x.delete "} {
		sql := "SELECT 1 FOR UPDATE " + strings.Repeat(piece, 1<<18)
		if !readOnly(sql) {
			t.Errorf("%q repeated is taken as a write", piece)
		}
	}
}

// TestReadOnlySameInBothModules: contrib/sqldovela and contrib/gormdovela
// each have a copy of readonly.go, because neither module needs the other.
func TestReadOnlySameInBothModules(t *testing.T) {
	var files [2]string
	for i, module := range []string{"sqldovela", "gormdovela"} {
		data, err := os.ReadFile("../" + module + "/readonly.go")
		if err != nil {
			t.Skip("the other module is not next to this one: ", err)
		}
		files[i] = strings.Replace(string(data), "package "+module+"\n", "package x\n", 1)
	}
	if files[0] != files[1] {
		t.Error("contrib/sqldovela/readonly.go and contrib/gormdovela/readonly.go differ: change both")
	}
}
