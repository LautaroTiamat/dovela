package sqldovela

import (
	"strings"

	"github.com/LautaroTiamat/dovela/trace"
)

// readOnly reports whether a statement only reads: trace.DescribeSQL names it
// SELECT, SHOW or VALUES, and nothing in its text may write (mayWrite). When
// any other statement fails outside a transaction after it was sent, its
// outcome is in doubt.
func readOnly(sql string) bool {
	op, _ := trace.DescribeSQL(sql)
	return (op == "select" || op == "show" || op == "values") && !mayWrite(sql)
}

// mayWrite reports whether a statement that starts as a read may write all
// the same:
//
//   - a WITH that holds an INSERT, UPDATE, DELETE or MERGE, as in
//     WITH n AS (INSERT … RETURNING id) SELECT id FROM n;
//   - SELECT … INTO, which creates or fills a table;
//   - another statement after a semicolon that is not a read, or an EXEC in
//     a batch of SQL Server.
//
// It looks for those words in the whole text, outside strings, quoted names
// and comments, and it answers true when it is not sure: a word that is also
// the name of a column ("SELECT update FROM t"), a string with a backslash
// or between dollar signs, whose end depends on the database, and a string
// or a comment that does not end. SELECT … FOR UPDATE only locks rows, so it
// is a read. A function that writes when a SELECT calls it is not seen.
//
// contrib/gormdovela has the same function: change both.
func mayWrite(sql string) bool {
	word := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
	}
	prev := ""     // the word before this one, when only spaces and comments are between them
	first := false // a statement starts here, after a semicolon
	for i := 0; i < len(sql); {
		c := sql[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '-' && strings.HasPrefix(sql[i:], "--") && (i+2 == len(sql) || strings.IndexByte(" \t\r\n", sql[i+2]) >= 0):
			// MySQL takes "--" as a comment only before a space.
			n := strings.IndexByte(sql[i:], '\n')
			if n < 0 {
				return false
			}
			i += n + 1
		case c == '/' && strings.HasPrefix(sql[i:], "/*!"):
			i += 3 // MySQL runs what this comment holds
		case c == '/' && strings.HasPrefix(sql[i:], "/*"):
			n := strings.Index(sql[i+2:], "*/")
			if n < 0 {
				return true
			}
			i += n + 4
		case c == '\'' || c == '"' || c == '`':
			j := i + 1
			for ; j < len(sql); j++ {
				if sql[j] == '\\' && c != '`' {
					return true
				}
				if sql[j] == c {
					break // a doubled quote reads as two strings, one after the other
				}
			}
			if j >= len(sql) || first {
				return true
			}
			i, prev = j+1, ""
		case c == '$':
			// "$1" is a parameter; "$$" and "$tag$" open a string of PostgreSQL.
			if i+1 >= len(sql) || sql[i+1] < '0' || sql[i+1] > '9' {
				return true
			}
			i, prev = i+2, ""
		case c >= '0' && c <= '9':
			if first {
				return true
			}
			for i < len(sql) && (sql[i] >= '0' && sql[i] <= '9' || sql[i] == '.') {
				i++
			}
			prev = ""
		case word(c):
			j := i
			for j < len(sql) && (word(sql[j]) || sql[j] == '$') {
				j++
			}
			w := strings.ToLower(sql[i:j])
			// A name: after a dot, a parameter or a variable, or in brackets.
			name := i > 0 && (strings.IndexByte(".:@#", sql[i-1]) >= 0 || sql[i-1] == '[' && j < len(sql) && sql[j] == ']')
			if first && w != "select" && w != "with" && w != "values" && w != "show" {
				return true
			}
			if !name {
				switch w {
				case "insert", "delete", "merge", "into", "exec", "execute":
					return true
				case "update":
					if prev != "for" && prev != "key" { // FOR UPDATE, FOR NO KEY UPDATE
						return true
					}
				}
			}
			i, prev, first = j, w, false
		case c == ';':
			i, prev, first = i+1, "", true
		case c == '(':
			i, prev = i+1, ""
		default:
			if first {
				return true
			}
			i, prev = i+1, ""
		}
	}
	return false
}
