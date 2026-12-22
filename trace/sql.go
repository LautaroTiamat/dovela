package trace

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// DescribeSQL reads the operation and the tables of a SQL statement from its
// text, for integrations that see only the SQL (such as contrib/sqldovela) and
// need Query.Operation and Query.Tables.
//
// operation is the statement's verb in lower case ("select", "insert",
// "update", "delete", "merge", "call"…); for a statement that starts with WITH
// it is the verb of the main statement. tables lists the tables read or
// written (FROM, JOIN, INTO, UPDATE, USING), once each, in order of appearance and as
// written, without quotes; names defined by WITH are left out. It is a
// best-effort reading of the text, not a SQL parser: dynamic SQL, table
// functions and unusual syntax may be missed.
func DescribeSQL(sql string) (operation string, tables []string) {
	toks := lexSQL(sql)
	ctes := map[string]bool{}
	for i := 0; i+2 < len(toks); i++ { // name AS ( … ) and name (cols) AS ( … )
		if (toks[i].kind != tokWord && toks[i].kind != tokQuoted) || toks[i].keyword() == "as" {
			continue
		}
		j := i + 1
		if toks[j].text == "(" {
			j = skipParens(toks, j)
		}
		if j+1 < len(toks) && toks[j].keyword() == "as" {
			k := j + 1
			for k < len(toks) && (toks[k].keyword() == "not" || toks[k].keyword() == "materialized") {
				k++
			}
			if k < len(toks) && toks[k].text == "(" && (i == 0 || toks[i-1].keyword() == "with" || toks[i-1].keyword() == "recursive" || toks[i-1].text == ",") {
				ctes[strings.ToLower(toks[i].text)] = true
			}
		}
	}

	operation = verb(toks)
	var opener []string // for each open parenthesis, the word before it
	add := func(name string) {
		if name == "" || ctes[strings.ToLower(name)] {
			return
		}
		for _, t := range tables {
			if t == name {
				return
			}
		}
		tables = append(tables, name)
	}
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch t.text {
		case "(":
			before := ""
			if i > 0 && toks[i-1].kind == tokWord {
				before = toks[i-1].keyword()
			}
			opener = append(opener, before)
			continue
		case ")":
			if len(opener) > 0 {
				opener = opener[:len(opener)-1]
			}
			continue
		}
		kw := t.keyword()
		switch kw {
		case "from", "join":
			if len(opener) > 0 && inFunction[opener[len(opener)-1]] {
				continue // EXTRACT(YEAR FROM x), SUBSTRING(s FROM 2)…
			}
			if kw == "from" && i > 0 && (toks[i-1].keyword() == "distinct" || toks[i-1].keyword() == "is") {
				continue // IS DISTINCT FROM
			}
			j := i + 1
			for {
				for j < len(toks) && (toks[j].keyword() == "only" || toks[j].keyword() == "lateral") {
					j++
				}
				name, next := qualified(toks, j)
				if name == "" || (next < len(toks) && toks[next].text == "(") {
					break // a subquery or a table function
				}
				add(name)
				if kw == "join" {
					break
				}
				next = skipAlias(toks, next)
				if next >= len(toks) || toks[next].text != "," {
					break
				}
				j = next + 1 // FROM a, b
			}
		case "into", "using": // INSERT INTO t, MERGE INTO t USING s, DELETE FROM t USING s
			if name, next := qualified(toks, i+1); name != "" && (next >= len(toks) || toks[next].text != "(") {
				add(name)
			} else if kw == "into" && name != "" {
				add(name) // INSERT INTO t (columns)
			}
		case "update":
			if i > 0 {
				switch toks[i-1].keyword() {
				case "do", "for", "key", "no", "on":
					continue // ON CONFLICT DO UPDATE, FOR UPDATE, ON DUPLICATE KEY UPDATE, ON UPDATE…
				}
			}
			j := i + 1
			for j < len(toks) && toks[j].keyword() == "only" {
				j++
			}
			if name, _ := qualified(toks, j); name != "" && !notTable[strings.ToLower(name)] {
				add(name)
			}
		}
	}
	return operation, tables
}

// inFunction are the functions whose arguments use FROM.
var inFunction = map[string]bool{"extract": true, "substring": true, "trim": true, "overlay": true, "position": true}

// notTable are words that may follow the keywords DescribeSQL looks at
// without naming a table.
var notTable = map[string]bool{
	"set": true, "select": true, "values": true, "where": true, "default": true, "statistics": true,
}

// aliasEnd are the keywords that end a table reference, so they are never
// read as its alias.
var aliasEnd = map[string]bool{
	"where": true, "join": true, "left": true, "right": true, "inner": true, "outer": true, "cross": true,
	"full": true, "natural": true, "on": true, "using": true, "group": true, "order": true, "limit": true,
	"offset": true, "having": true, "union": true, "except": true, "intersect": true, "window": true,
	"for": true, "fetch": true, "set": true, "values": true, "returning": true, "output": true,
	"select": true, "with": true, "default": true, "tablesample": true,
}

// verb returns the operation of a statement.
func verb(toks []sqlToken) string {
	i := 0
	for i < len(toks) && toks[i].text == "(" {
		i++
	}
	if i >= len(toks) || toks[i].kind != tokWord {
		return ""
	}
	first := toks[i].keyword()
	if first != "with" {
		return first
	}
	depth := 0
	for _, t := range toks[i+1:] {
		switch t.text {
		case "(":
			depth++
		case ")":
			depth--
		}
		if depth == 0 {
			switch k := t.keyword(); k {
			case "select", "insert", "update", "delete", "merge":
				return k
			}
		}
	}
	return "select"
}

// qualified reads a possibly qualified name (schema.table) that starts at
// toks[i]; it returns it without quotes, and the index after it.
func qualified(toks []sqlToken, i int) (string, int) {
	var parts []string
	for i < len(toks) && (toks[i].kind == tokWord || toks[i].kind == tokQuoted) {
		if toks[i].kind == tokWord && len(parts) == 0 && notTable[toks[i].keyword()] {
			return "", i
		}
		parts = append(parts, toks[i].text)
		i++
		if i+1 < len(toks) && toks[i].text == "." {
			i++
			continue
		}
		break
	}
	return strings.Join(parts, "."), i
}

// skipAlias skips the alias of a table reference ("books b", "books AS b").
func skipAlias(toks []sqlToken, i int) int {
	if i < len(toks) && toks[i].keyword() == "as" {
		i++
	}
	if i < len(toks) && (toks[i].kind == tokQuoted || (toks[i].kind == tokWord && !aliasEnd[toks[i].keyword()])) {
		i++
	}
	return i
}

// skipParens returns the index after the parenthesis group that starts at i.
func skipParens(toks []sqlToken, i int) int {
	depth := 0
	for ; i < len(toks); i++ {
		switch toks[i].text {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return i
}

type tokKind uint8

const (
	tokWord   tokKind = iota // a keyword or an unquoted identifier
	tokQuoted                // "name", `name` or [name]
	tokOther                 // literals, parameters and punctuation
)

type sqlToken struct {
	kind tokKind
	text string
}

// keyword returns the token in lower case if it is a word, "" otherwise.
func (t sqlToken) keyword() string {
	if t.kind != tokWord {
		return ""
	}
	return strings.ToLower(t.text)
}

// maxSQLTokens bounds the work done on a very long statement.
const maxSQLTokens = 10000

// lexSQL splits SQL into tokens, leaving out comments and the contents of
// string literals.
func lexSQL(s string) []sqlToken {
	var toks []sqlToken
	for i := 0; i < len(s) && len(toks) < maxSQLTokens; {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case c == '-' && strings.HasPrefix(s[i:], "--"):
			i = lineEnd(s, i)
		case c == '#' && i+1 < len(s) && (s[i+1] == ' ' || s[i+1] == '\t'):
			i = lineEnd(s, i) // MySQL comment
		case c == '/' && strings.HasPrefix(s[i:], "/*"):
			if end := strings.Index(s[i+2:], "*/"); end >= 0 {
				i += end + 4
			} else {
				i = len(s)
			}
		case c == '\'':
			i = closing(s, i, '\'')
			toks = append(toks, sqlToken{kind: tokOther, text: "''"})
		case c == '"' || c == '`':
			end := closing(s, i, c)
			name := s[i+1 : max(i+1, end-1)]
			toks = append(toks, sqlToken{kind: tokQuoted, text: strings.ReplaceAll(name, string([]byte{c, c}), string(c))})
			i = end
		case c == '[':
			end := strings.IndexByte(s[i:], ']')
			if end < 0 {
				end = len(s) - i
			}
			toks = append(toks, sqlToken{kind: tokQuoted, text: s[i+1 : i+end]})
			i += end + 1
		case c == '$' && i+1 < len(s) && s[i+1] == '$':
			if end := strings.Index(s[i+2:], "$$"); end >= 0 {
				i += end + 4
			} else {
				i = len(s)
			}
			toks = append(toks, sqlToken{kind: tokOther, text: "''"})
		case isWordStart(s, i):
			j := i
			for j < len(s) {
				r, n := utf8.DecodeRuneInString(s[j:])
				if r != '_' && r != '$' && r != '#' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
					break
				}
				j += n
			}
			toks = append(toks, sqlToken{kind: tokWord, text: s[i:j]})
			i = j
		default:
			n := 1
			if c >= utf8.RuneSelf {
				_, n = utf8.DecodeRuneInString(s[i:])
			}
			if c >= '0' && c <= '9' || c == '@' || c == ':' || c == '?' || c == '$' {
				// numbers and parameters: one token up to the next separator
				j := i + 1
				for j < len(s) && (s[j] == '_' || s[j] == '.' || s[j] >= '0' && s[j] <= '9' || s[j] >= 'a' && s[j] <= 'z' || s[j] >= 'A' && s[j] <= 'Z') {
					j++
				}
				if c == ':' && j == i+1 { // :: casts and lone colons
					toks = append(toks, sqlToken{kind: tokOther, text: ":"})
					i++
					continue
				}
				n = j - i
			}
			toks = append(toks, sqlToken{kind: tokOther, text: s[i : i+n]})
			i += n
		}
	}
	return toks
}

func isWordStart(s string, i int) bool {
	r, _ := utf8.DecodeRuneInString(s[i:])
	return r == '_' || r == '#' || unicode.IsLetter(r)
}

func lineEnd(s string, i int) int {
	if end := strings.IndexByte(s[i:], '\n'); end >= 0 {
		return i + end + 1
	}
	return len(s)
}

// closing returns the index after the quote that closes the one at s[i],
// where a doubled quote stands for itself.
func closing(s string, i int, q byte) int {
	for j := i + 1; j < len(s); j++ {
		if s[j] == q {
			if j+1 < len(s) && s[j+1] == q {
				j++
				continue
			}
			return j + 1
		}
	}
	return len(s)
}
