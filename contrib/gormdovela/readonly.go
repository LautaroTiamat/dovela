package gormdovela

import (
	"strings"

	"github.com/LautaroTiamat/dovela/trace"
)

// This file is the same in contrib/sqldovela and contrib/gormdovela, but for
// the name of the package: change both. A test compares them.

// readOnly reports whether a statement only reads: trace.DescribeSQL names it
// SELECT, SHOW or VALUES, and nothing in its text may write (mayWrite). When
// any other statement fails outside a transaction after it was sent, its
// outcome is in doubt.
func readOnly(sql string) bool {
	op, _ := trace.DescribeSQL(sql)
	return (op == "select" || op == "show" || op == "values") && !mayWrite(sql)
}

// sqlWrites are the words of a statement that writes, or that runs one. A
// text that starts as a read may hold one of them:
//
//   - a WITH that holds an INSERT, UPDATE, DELETE or MERGE, as in
//     WITH n AS (INSERT … RETURNING id) SELECT id FROM n;
//   - SELECT … INTO, which creates or fills a table;
//   - a batch of SQL Server, which needs no semicolon between its
//     statements: SELECT 1 TRUNCATE TABLE t.
var sqlWrites = map[string]bool{
	"insert": true, "update": true, "delete": true, "merge": true, "into": true, "replace": true,
	"exec": true, "execute": true, "call": true,
	"truncate": true, "drop": true, "create": true, "alter": true, "grant": true, "revoke": true, "deny": true,
	"restore": true, "dbcc": true, "writetext": true, "updatetext": true,
}

// suspect reports whether the text, read as it is, without strings, quoted
// names or comments, has a word of sqlWrites or a semicolon with more text
// after it. A text without them is a read, however the database reads its
// quotes, backslashes and comments.
func suspect(sql string) bool {
	for i := 0; i < len(sql); {
		c := sql[i]
		switch {
		case c == ';':
			for i++; i < len(sql) && isSQLSpace(sql[i]); i++ {
			}
			if i < len(sql) {
				return true
			}
		case isSQLWord(c):
			j := i
			for j < len(sql) && isSQLWord(sql[j]) {
				j++
			}
			for i < j && sql[i] >= '0' && sql[i] <= '9' {
				i++ // "1DELETE" is a number and a word
			}
			if j-i >= 4 && j-i <= 10 && sqlWrites[strings.ToLower(sql[i:j])] {
				return true
			}
			i = j
		default:
			i++
		}
	}
	return false
}

func isSQLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

func isSQLWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// mayWrite reports whether a statement that starts as a read may write all
// the same.
//
// A text without a word that writes and without a second statement is a read
// (suspect). Any other text is a read only when it is certain that each of
// those words is inside a string, a quoted name or a comment, or is a name,
// and that every statement after a semicolon starts with SELECT, WITH, VALUES
// or SHOW. It is certain only where every database reads the text in the same
// way. Where they do not, the text may write:
//
//   - a backslash before the quote that would end a string, which MySQL
//     takes as a part of the string;
//   - "--" without a space after it, which MySQL does not take as a comment,
//     and "#", which only MySQL does;
//   - a comment inside a comment, which PostgreSQL and SQL Server nest, and a
//     comment that MySQL or MariaDB run ("/*!", "/*M!");
//   - a carriage return inside a "--" comment, which ends it for PostgreSQL;
//   - "$$" and "$tag$", which open a string only for PostgreSQL;
//   - brackets and backquotes around anything but plain names, which are
//     names for some databases and are read as text by others;
//   - a string, a name or a comment that does not end.
//
// A word that is also the name of a column counts as a write ("SELECT update
// FROM t"), but not after the dot of a qualified name or after "@". A byte
// that is not ASCII ends a word: the no-break space is a space for SQL
// Server. SELECT … FOR UPDATE only locks rows, MERGE JOIN is a hint, and
// REPLACE( is a function, so they are reads. A function that writes when a
// SELECT calls it is not seen.
func mayWrite(sql string) bool {
	if !suspect(sql) {
		return false
	}
	prev := ""     // the word before this one, when only spaces and comments are between them
	first := false // a statement starts here, after a semicolon
	name := false  // the token before is a name: a word or a quoted name
	part := false  // the next word is a name: it follows the dot of a name, or "@"
	for i := 0; i < len(sql); {
		c := sql[i]
		switch {
		case isSQLSpace(c):
			i++
		case c == '-' && strings.HasPrefix(sql[i:], "--"):
			if i+2 < len(sql) && !isSQLSpace(sql[i+2]) {
				return true
			}
			end := len(sql)
			if n := strings.IndexByte(sql[i:], '\n'); n >= 0 {
				end = i + n + 1
			}
			if r := strings.IndexByte(sql[i:end], '\r'); r >= 0 && i+r+2 != end {
				return true
			}
			i = end
		case c == '#':
			return true
		case c == '/' && strings.HasPrefix(sql[i:], "/*"):
			n := strings.Index(sql[i+2:], "*/")
			if n < 0 {
				return true
			}
			body := sql[i+2 : i+2+n]
			if strings.HasPrefix(body, "!") || strings.HasPrefix(body, "M!") || strings.Contains(body, "/*") {
				return true
			}
			i += n + 4
		case c == '\'' || c == '"':
			j := i + 1
			for {
				if j >= len(sql) {
					return true
				}
				if sql[j] == '\\' {
					// MySQL reads the backslash and the byte after it as one.
					if j+1 >= len(sql) || sql[j+1] == c {
						return true
					}
					j += 2
					continue
				}
				if sql[j] == c {
					if j+1 < len(sql) && sql[j+1] == c {
						j += 2 // a doubled quote stands for itself
						continue
					}
					break
				}
				j++
			}
			if first {
				return true
			}
			i, prev, name, part = j+1, "", c == '"', false
		case c == '`' || c == '[':
			shut := byte('`')
			if c == '[' {
				shut = ']'
			}
			n := strings.IndexByte(sql[i+1:], shut)
			if n < 0 || first {
				return true
			}
			body := sql[i+1 : i+1+n]
			if strings.ContainsAny(body, "'\"`#;\\[$") || strings.Contains(body, "--") || strings.Contains(body, "/*") {
				return true
			}
			if strings.ContainsAny(body, " \t\r\n\f\v") && suspect(body) {
				return true // "[my delete]": a name, or text with the word
			}
			i, prev, name, part = i+n+2, "", true, false
		case c == '$':
			// "$1" is a parameter.
			if i+1 >= len(sql) || sql[i+1] < '0' || sql[i+1] > '9' {
				return true
			}
			i, prev, name, part = i+1, "", false, false
		case c >= '0' && c <= '9':
			if first {
				return true
			}
			for i < len(sql) && sql[i] >= '0' && sql[i] <= '9' {
				i++
			}
			prev, name, part = "", false, false
		case isSQLWord(c):
			j := i
			for j < len(sql) && (isSQLWord(sql[j]) || sql[j] == '$') {
				j++
			}
			w := strings.ToLower(sql[i:j])
			if first && w != "select" && w != "with" && w != "values" && w != "show" {
				return true
			}
			if !part && sqlWrites[w] {
				switch w {
				case "update": // FOR UPDATE, FOR NO KEY UPDATE
					if prev != "for" && prev != "key" {
						return true
					}
				case "merge": // INNER MERGE JOIN, OPTION (MERGE JOIN), OPTION (MERGE UNION)
					if next := nextSQLWord(sql[j:]); next != "join" && next != "union" {
						return true
					}
				case "replace": // REPLACE(name, 'a', 'b')
					if rest := strings.TrimLeft(sql[j:], " \t\r\n"); !strings.HasPrefix(rest, "(") {
						return true
					}
				default:
					return true
				}
			}
			i, prev, first, name, part = j, w, false, true, false
		case c == '.':
			i, prev, part, name = i+1, "", name, false
		case c == '@':
			i, prev, part, name = i+1, "", true, false
		case c == ';':
			i, prev, first, name, part = i+1, "", true, false, false
		case c == '(':
			i, prev, name, part = i+1, "", false, false
		case c >= 0x80:
			// A letter for some databases and a space for others.
			i, prev, name, part = i+1, "", false, false
		default:
			if first {
				return true
			}
			i, prev, name, part = i+1, "", false, false
		}
	}
	return false
}

// nextSQLWord returns the first word of s in lower case, after its spaces,
// or "" when s does not start with one.
func nextSQLWord(s string) string {
	s = strings.TrimLeft(s, " \t\r\n")
	n := 0
	for n < len(s) && n < 8 && isSQLWord(s[n]) {
		n++
	}
	return strings.ToLower(s[:n])
}
