package analyzer

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The analyzer's reader of SQL text: the tables of a statement, without the
// names that are aliases, and the operation of each table.
//
// It reads the same table references as trace.DescribeSQL, which is what
// release v1.2.0 used for database/sql and what the traces show at run time,
// and it has its own copy of that lexer: the lexer of package trace is not
// exported, and trace is a public package that runs in applications. The
// tests keep the two in step.
//
// The reader is total. It takes any text, never panics, keeps at most
// maxSQLTokens tokens and does work in proportion to them, so that odd or
// very long text in a program cannot make dovela check slow.

// sqlUnknown stands, in the text of a statement, for a part that is known
// only when the program runs (see sqlTextsOf). A word or a quoted name that
// holds it is never a keyword, a table or an alias.
//
// The reader takes such a part to be a value, a condition, a name, a part
// of a name or nothing. A table is listed only when it is also a table of
// the text without the part and of the text with a name in its place
// (readSQL), and no name of one part is listed when the part may define a
// name of WITH.
const sqlUnknown = '\uFFFC'

const sqlUnknownText = string(sqlUnknown)

// Operations of a table, as the manifests of every release name them.
const (
	opSelect = "SELECT"
	opInsert = "INSERT"
	opUpdate = "UPDATE"
	opDelete = "DELETE"
	opMerge  = "MERGE"
)

// sqlRead is what the reader found in a text.
type sqlRead struct {
	// verb is the operation of the statement as trace.DescribeSQL gives it:
	// the first word in lower case, or for WITH the verb of the main
	// statement. It is "" when the first word is not known.
	verb string
	// tables are the tables of the text, sorted by name, each with its
	// operations, sorted.
	tables []model.TableAccess
	// notTables are the names that trace.DescribeSQL reads as tables and the
	// reader left out, in lower case: an alias of a table of the same
	// statement where the written table is named, and the word after a USING
	// that is not the one of DELETE or MERGE.
	notTables []string
	// lone are the written tables that trace.DescribeSQL does not read: the
	// one of DELETE notes WHERE ... and of MERGE stock USING ..., without
	// FROM and INTO.
	lone []string
	// tokens and work count what the reader did, for the tests.
	tokens, work int
}

// sqlTables returns the operation of the statement in sql and the tables
// that it reads and writes: the references of trace.DescribeSQL, without
// the names that are aliases.
func sqlTables(sql string) (verb string, tables []model.TableAccess) {
	r := readSQL(sql, false)
	return r.verb, r.tables
}

// readSQL reads the text of one or more statements.
//
// The tables are the names after FROM, JOIN, INTO, USING and UPDATE, with
// the exclusions of trace.DescribeSQL: names defined by WITH, table
// functions, subqueries, EXTRACT(... FROM ...), IS DISTINCT FROM, ON
// CONFLICT DO UPDATE, FOR UPDATE and ON DUPLICATE KEY UPDATE. A name keeps
// its qualifier and its case, without quotes.
//
// USING names a table only in a statement with DELETE or MERGE, and not
// inside CONVERT(... USING ...) or CHAR(... USING ...).
//
// The name after UPDATE, the names between DELETE and FROM, and the names
// of the list of DELETE FROM a, b USING ... and of DELETE FROM b FROM ...,
// are looked up among the aliases of the same query of the same statement:
// an alias is not a table, and the table it stands for is the one written.
// A written name of one part is also the table of that name with a
// qualifier, as in UPDATE books SET ... FROM dbo.books.
//
// The operation of a table comes from the keyword in front of it: INSERT
// after INTO (MERGE after MERGE INTO), UPDATE after UPDATE, DELETE for the
// tables of the list after DELETE FROM, and SELECT for every other
// reference. A table that a statement writes is shown as written only, also
// where the same statement reads it. No table that v1.2.0 showed as written
// is shown as only read: when the reader cannot tell which table a
// statement that writes changes, the tables get the operation of the
// statement, which is what v1.2.0 gave to every table. That is so for the
// tables of the query of DELETE TOP (10) FROM notes, and for every table
// joined between UPDATE and SET, as in UPDATE a JOIN b ON ... SET, where the
// SET list, which is not read, tells which ones are written.
//
// The table of DELETE notes WHERE ... and of MERGE stock USING ..., as SQL
// Server writes them without FROM and INTO, is read too (sqlRead.lone). For
// database/sql it is listed only in a statement that lists another table,
// which is where v1.2.0 listed tables.
//
// wide adds the references that the reader of v1.2.0 for GORM found and
// trace.DescribeSQL does not have: a table followed by a hint, as in notes
// (NOLOCK); a table named statistics; a table read inside the definition of
// a name of WITH that is not recursive and has the same name; UPDATE of a
// table after ON or DO, as in SET NOCOUNT ON UPDATE notes SET; and, in the
// parts of the text that the reader cannot be sure about, the names that
// v1.2.0 found there (see legacy). It also reads the tables that follow a
// subquery in a FROM list. In this mode a name of WITH belongs to the
// statement that defines it, and not to the statements after a semicolon.
func readSQL(sql string, wide bool) sqlRead {
	out := readSQLText(sql, wide, false)
	if len(out.tables) == 0 || !strings.ContainsRune(sql, sqlUnknown) {
		return out
	}
	// A part that is not known: a table is listed only when it is a table
	// whatever the part is, as far as the reader can try. It is read again
	// without the part and with a name in its place.
	for _, part := range []string{"", "zz9q"} {
		other := readSQLText(strings.ReplaceAll(sql, sqlUnknownText, part), wide, part == "")
		out.work += other.work
		kept := out.tables[:0]
		for _, t := range out.tables {
			for _, o := range other.tables {
				if o.Table == t.Table {
					kept = append(kept, t)
					break
				}
			}
		}
		out.tables = kept
	}
	return out
}

// readSQLText reads sql as it is (see readSQL). parted is set for a text
// from which the parts that are not known were taken out.
func readSQLText(sql string, wide, parted bool) sqlRead {
	r := &sqlReader{wide: wide, parted: parted}
	r.lex(sql)
	r.index()
	out := sqlRead{verb: r.verb(0, len(r.toks)).word, tokens: len(r.toks)}
	r.walk()
	if wide && !strings.ContainsRune(sql, sqlUnknown) {
		// Only for text that is all known: v1.2.0 listed no table of text
		// built at run time.
		r.legacy(sql)
	}
	names := make([]string, 0, len(r.found))
	for name := range r.found {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ops := make([]string, 0, len(r.found[name]))
		for op := range r.found[name] {
			ops = append(ops, op)
		}
		sort.Strings(ops)
		out.tables = append(out.tables, model.TableAccess{Table: name, Operations: ops})
	}
	sort.Strings(r.notTables)
	sort.Strings(r.lone)
	out.notTables, out.lone, out.work = r.notTables, r.lone, r.work
	return out
}

type sqlTokKind uint8

const (
	sqlWord   sqlTokKind = iota // a keyword or an unquoted identifier
	sqlQuoted                   // "name", `name` or [name]
	sqlOther                    // literals, parameters and punctuation
	sqlHole                     // a word or a quoted name with a part that is not known
)

type sqlTok struct {
	kind sqlTokKind
	text string
	kw   string // a word in lower case, "" for the other kinds
}

// sqlSpan is a part of the text.
type sqlSpan struct{ from, to int }

// sqlRef is one reference to a table.
type sqlRef struct {
	name  string
	fold  string // name in lower case
	alias string // in lower case, "" without one
	op    string
	// group is the index of the innermost open parenthesis around the
	// reference, -1 outside every one: the references of one query have
	// the same group.
	group int
	at    int // index of the first token of the name
	// target is set for a written name of one part that may be an alias of
	// a table of the same query: the name after UPDATE, and a name of the
	// list of DELETE FROM.
	target bool
	// lone is set for a written table that trace.DescribeSQL does not read
	// (see sqlRead.lone).
	lone bool
	// sure is set for a written table that the reader is sure about.
	sure bool
	// hidden references are not listed: a written table whose name is not
	// known, the alias of a subquery, or a name of WITH that is read.
	hidden bool
	// open and shut are the parentheses of a subquery, for the reference that
	// holds its alias: FROM (SELECT ...) x. open is 0 for any other one.
	open, shut int
	// cte is the name of WITH, in lower case, that the reference reads.
	cte string
}

// sqlWritten is a part of a statement whose tables are written: a subquery
// or the definition of a name of WITH that the statement updates or deletes
// from.
type sqlWritten struct {
	open, shut int
	op         string
}

// maxSQLWritten bounds the parts of one statement that are followed from a
// written alias or name of WITH to their tables. Past it every table of the
// statement gets its operation.
const maxSQLWritten = 16

// sqlCTE is the definition of one name of WITH.
type sqlCTE struct {
	open, shut int // the parentheses of the definition
	recursive  bool
}

// sqlDeleteHead is what stands between DELETE and its FROM.
type sqlDeleteHead struct {
	targets []string // in lower case
	unknown bool     // a target is not known
}

type sqlReader struct {
	wide bool
	// parted: the parts that are not known were taken out of the text, so a
	// FROM list may have an item with nothing in it, as in FROM , notes.
	parted bool
	toks   []sqlTok
	// doubt are the parts of the text that the reader did not read and
	// cannot be sure about (see sqlDoubt).
	doubt []sqlSpan

	holesTo []int          // for each index, the tokens before it that are not known
	match   []int          // for "(", the index of its ")" or len(toks)
	group   []int          // for each token, the index of the innermost "(" around it, or -1
	opener  map[int]string // for "(", the word in front of it, in lower case
	// ctes are the names defined by WITH, by statement and name. A name
	// belongs to the statement that defines it; for database/sql, as in
	// trace.DescribeSQL, to the whole text (statement 0).
	ctes map[sqlRefKey][]sqlCTE
	// cteHole is set, by statement, when WITH defines a name that is not
	// known: any name of one part may be that name.
	cteHole map[int]bool
	// stmt is the index of the first token of the statement being read, or
	// 0 for database/sql.
	stmt int
	// updating are the queries, by group, between UPDATE and SET of an
	// UPDATE of several tables, as in UPDATE a JOIN b ON ... SET.
	updating map[int]bool
	// writes is set when the statement being read has DELETE or MERGE,
	// whose USING names a table.
	writes bool
	listed map[int]bool           // the starts of the items of the FROM lists that were read
	delete map[int]*sqlDeleteHead // by the index of the FROM of a DELETE
	// mergeInto has the INTO of MERGE TOP (n) INTO.
	mergeInto map[int]bool
	// pending are the written tables of the statements, for database/sql,
	// in which trace.DescribeSQL finds no table: DELETE notes; SELECT * FROM
	// tags. They are listed when the text lists another table.
	pending []sqlRef

	refs      []sqlRef     // of the statement being read
	delTarget []sqlRef     // names between DELETE and FROM, of the statement being read
	cteWrites []sqlRef     // names of WITH that the statement writes
	holes     map[int]bool // groups with an alias that is not known, of the statement being read
	found     map[string]map[string]bool
	notTables []string
	lone      []string
	work      int
}

// maxSQLTokens bounds the work done on a very long statement, as in package
// trace.
const maxSQLTokens = 10000

// sqlInFunction are the functions whose arguments use FROM.
var sqlInFunction = map[string]bool{"extract": true, "substring": true, "trim": true, "overlay": true, "position": true}

// sqlNotTable are words that may follow the keywords the reader looks at
// without naming a table.
var sqlNotTable = map[string]bool{
	"set": true, "select": true, "values": true, "where": true, "default": true, "statistics": true,
}

// sqlAliasEnd are the keywords that end a table reference, so they are never
// read as its alias.
var sqlAliasEnd = map[string]bool{
	"where": true, "join": true, "left": true, "right": true, "inner": true, "outer": true, "cross": true,
	"full": true, "natural": true, "on": true, "using": true, "group": true, "order": true, "limit": true,
	"offset": true, "having": true, "union": true, "except": true, "intersect": true, "window": true,
	"for": true, "fetch": true, "set": true, "values": true, "returning": true, "output": true,
	"select": true, "with": true, "default": true, "tablesample": true,
}

// sqlAfterUpdate are the words that follow the table of an UPDATE statement
// and its alias.
var sqlAfterUpdate = map[string]bool{
	"set": true, "join": true, "inner": true, "left": true, "right": true, "cross": true, "natural": true,
	"full": true, "straight_join": true, "with": true, "from": true,
}

// sqlHints are the table hints of SQL Server, as in FROM notes (NOLOCK).
// INDEX and FORCESEEK may have arguments (see hints).
var sqlHints = map[string]bool{
	"nolock": true, "readuncommitted": true, "readcommitted": true, "readcommittedlock": true,
	"repeatableread": true, "serializable": true, "snapshot": true, "holdlock": true, "updlock": true,
	"xlock": true, "rowlock": true, "paglock": true, "tablock": true, "tablockx": true, "readpast": true,
	"nowait": true, "forceseek": true, "forcescan": true, "noexpand": true, "index": true,
}

// sqlJoins are the words that start a join.
var sqlJoins = map[string]bool{
	"join": true, "inner": true, "left": true, "right": true, "cross": true, "natural": true, "full": true,
	"straight_join": true,
}

// sqlWithOption are the words after a WITH that does not define names: WITH
// TIES, WITH ROLLUP, WITH CHECK OPTION, WITH TIME ZONE, WITH ORDINALITY...
var sqlWithOption = map[string]bool{
	"ties": true, "rollup": true, "cube": true, "check": true, "time": true, "local": true, "ordinality": true,
	"no": true, "data": true, "grant": true, "admin": true,
}

// sqlUsingFunction are the functions whose arguments use USING.
var sqlUsingFunction = map[string]bool{"convert": true, "char": true}

// lex splits the text into tokens, leaving out comments and the contents of
// string literals. It is the lexer of trace.DescribeSQL, plus sqlUnknown
// and the list of the parts that it cannot be sure about.
func (r *sqlReader) lex(s string) {
	i, last := 0, 0 // last is where the token before the one being read starts
	for i < len(s) && len(r.toks) < maxSQLTokens {
		c := s[i]
		at, before := i, len(r.toks)
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case c == '-' && strings.HasPrefix(s[i:], "--"):
			i = sqlLineEnd(s, i)
		case c == '#' && i+1 < len(s) && (s[i+1] == ' ' || s[i+1] == '\t'):
			end := sqlLineEnd(s, i) // a comment of MySQL
			r.doubt = append(r.doubt, sqlSpan{i, end})
			i = end
		case c == '/' && strings.HasPrefix(s[i:], "/*"):
			if end := strings.Index(s[i+2:], "*/"); end >= 0 {
				i += end + 4
			} else {
				r.doubt = append(r.doubt, sqlSpan{i, len(s)})
				i = len(s)
			}
		case c == '\'':
			end, shut := sqlClosing(s, i, '\'')
			if !shut {
				r.doubt = append(r.doubt, sqlSpan{i, len(s)})
			}
			i = end
			r.toks = append(r.toks, sqlTok{kind: sqlOther, text: "''"})
		case c == '"' || c == '`':
			end, shut := sqlClosing(s, i, c)
			if !shut && r.wide {
				// A name that is never closed is not a name. v1.2.0 read
				// the word after FROM "; the keyword is the token before.
				r.doubt = append(r.doubt, sqlSpan{last, len(s)})
				r.toks = append(r.toks, sqlTok{kind: sqlOther, text: "''"})
				i = end
				break
			}
			name := s[i+1 : max(i+1, end-1)]
			if !shut && strings.ContainsRune(s[i:end], sqlUnknown) {
				name = sqlUnknownText // the last byte, left out, may be a part of it
			}
			r.quoted(strings.ReplaceAll(name, string([]byte{c, c}), string(c)))
			i = end
		case c == '[':
			end := strings.IndexByte(s[i:], ']')
			if end < 0 && r.wide {
				r.doubt = append(r.doubt, sqlSpan{last, len(s)}) // as for a quote
				r.toks = append(r.toks, sqlTok{kind: sqlOther, text: "''"})
				i = len(s)
				break
			}
			if end < 0 {
				end = len(s) - i
			} else if strings.ContainsAny(s[i:i+end], " \t\r\n") {
				// An array of PostgreSQL may hold a query; a name of SQL
				// Server with a space is rare.
				r.doubt = append(r.doubt, sqlSpan{i + 1, i + end})
			}
			r.quoted(s[i+1 : i+end])
			i += end + 1
		case c == '$' && i+1 < len(s) && s[i+1] == '$':
			if end := strings.Index(s[i+2:], "$$"); end >= 0 {
				i += end + 4
			} else {
				r.doubt = append(r.doubt, sqlSpan{i, len(s)})
				i = len(s)
			}
			r.toks = append(r.toks, sqlTok{kind: sqlOther, text: "''"})
		case sqlWordStart(s, i):
			j, hole := i, false
			for j < len(s) {
				c, n := utf8.DecodeRuneInString(s[j:])
				if c == sqlUnknown {
					hole = true
				} else if c != '_' && c != '$' && c != '#' && !unicode.IsLetter(c) && !unicode.IsDigit(c) {
					break
				}
				j += n
			}
			if hole {
				r.toks = append(r.toks, sqlTok{kind: sqlHole})
			} else {
				r.toks = append(r.toks, sqlTok{kind: sqlWord, text: s[i:j], kw: strings.ToLower(s[i:j])})
			}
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
				n = j - i // one for a lone colon, as in a :: cast
			}
			r.toks = append(r.toks, sqlTok{kind: sqlOther, text: s[i : i+n]})
			i += n
		}
		if len(r.toks) > before {
			last = at
		}
	}
	if i < len(s) {
		r.doubt = append(r.doubt, sqlSpan{i, len(s)}) // past the last token that is kept
	}
}

// quoted adds a quoted name.
func (r *sqlReader) quoted(name string) {
	if strings.ContainsRune(name, sqlUnknown) {
		r.toks = append(r.toks, sqlTok{kind: sqlHole})
		return
	}
	r.toks = append(r.toks, sqlTok{kind: sqlQuoted, text: name})
}

func sqlWordStart(s string, i int) bool {
	c, _ := utf8.DecodeRuneInString(s[i:])
	return c == '_' || c == '#' || c == sqlUnknown || unicode.IsLetter(c)
}

func sqlLineEnd(s string, i int) int {
	if end := strings.IndexByte(s[i:], '\n'); end >= 0 {
		return i + end + 1
	}
	return len(s)
}

// sqlClosing returns the index after the quote that closes the one at s[i],
// where a doubled quote stands for itself, and whether there is one.
func sqlClosing(s string, i int, q byte) (int, bool) {
	for j := i + 1; j < len(s); j++ {
		if s[j] == q {
			if j+1 < len(s) && s[j+1] == q {
				j++
				continue
			}
			return j + 1, true
		}
	}
	return len(s), false
}

// index pairs the parentheses and finds the names defined by WITH.
func (r *sqlReader) index() {
	toks := r.toks
	n := len(toks)
	r.match, r.group, r.holesTo = make([]int, n), make([]int, n), make([]int, n+1)
	r.opener = map[int]string{}
	var open []int
	for i, t := range toks {
		r.holesTo[i+1] = r.holesTo[i]
		if t.kind == sqlHole {
			r.holesTo[i+1]++
		}
		r.group[i] = -1
		if len(open) > 0 {
			r.group[i] = open[len(open)-1]
		}
		switch t.text {
		case "(":
			r.match[i] = n
			if i > 0 {
				r.opener[i] = toks[i-1].kw
			}
			open = append(open, i)
		case ")":
			if len(open) > 0 {
				r.match[open[len(open)-1]] = i
				open = open[:len(open)-1]
			}
		}
	}
	// name AS ( ... ) and name (columns) AS ( ... )
	r.ctes, r.cteHole = map[sqlRefKey][]sqlCTE{}, map[int]bool{}
	recursive := false
	stmt := 0
	// defining has the groups in which a WITH is open: from WITH to the verb
	// of its statement, a part that is not known may define a name.
	defining := map[int]bool{}
	for i := 0; i+2 < n; i++ {
		r.work++
		if toks[i].kind == sqlOther && toks[i].text == ";" && r.group[i] < 0 {
			clear(defining)
			if r.wide {
				stmt = i + 1
			}
		}
		switch toks[i].kw {
		case "with":
			recursive = toks[i+1].kw == "recursive"
			if toks[i+1].text != "(" && !sqlWithOption[toks[i+1].kw] {
				defining[r.group[i]] = true
			}
		case "select", "insert", "update", "delete", "merge":
			delete(defining, r.group[i])
		}
		hole := toks[i].kind == sqlHole
		if hole && defining[r.group[i]] {
			r.cteHole[stmt] = true // WITH <?> SELECT ..., WITH a AS (...) <?> SELECT ...
		}
		if !hole && (toks[i].kind != sqlWord && toks[i].kind != sqlQuoted || toks[i].kw == "as") {
			continue
		}
		j := i + 1
		if toks[j].text == "(" {
			j = r.after(j)
		}
		if j+1 < n && toks[j].kw == "as" {
			k := j + 1
			for k < n && (toks[k].kw == "not" || toks[k].kw == "materialized") {
				r.work++
				k++
			}
			if k < n && toks[k].text == "(" && (i == 0 || toks[i-1].kw == "with" || toks[i-1].kw == "recursive" || toks[i-1].text == ",") {
				if hole {
					r.cteHole[stmt] = true
					continue
				}
				key := sqlRefKey{stmt, strings.ToLower(toks[i].text)}
				r.ctes[key] = append(r.ctes[key], sqlCTE{open: k, shut: r.match[k], recursive: recursive})
			}
		}
	}
}

// after returns the index after the parenthesis group that starts at i.
func (r *sqlReader) after(i int) int {
	if m := r.match[i]; m < len(r.toks) {
		return m + 1
	}
	return len(r.toks)
}

// sqlVerb is the verb of a statement and the index of its token.
type sqlVerb struct {
	word string
	at   int
	// hole is set when the first word of the statement is not known.
	hole bool
}

// verb returns the operation of the statement in toks[from:to], as
// trace.DescribeSQL does for a whole text.
func (r *sqlReader) verb(from, to int) sqlVerb {
	toks := r.toks
	i := from
	for i < to && toks[i].text == "(" {
		r.work++
		i++
	}
	if i >= to || toks[i].kind != sqlWord {
		return sqlVerb{at: i, hole: i < to && toks[i].kind == sqlHole}
	}
	if toks[i].kw != "with" {
		return sqlVerb{word: toks[i].kw, at: i}
	}
	depth := 0
	for j := i + 1; j < to; j++ {
		r.work++
		switch toks[j].text {
		case "(":
			depth++
		case ")":
			depth--
		}
		if depth == 0 {
			switch k := toks[j].kw; k {
			case "select", "insert", "update", "delete", "merge":
				return sqlVerb{word: k, at: j}
			}
		}
	}
	return sqlVerb{word: "select", at: i}
}

// walk reads the references of every statement of the text.
func (r *sqlReader) walk() {
	toks := r.toks
	n := len(toks)
	r.listed, r.delete, r.found = map[int]bool{}, map[int]*sqlDeleteHead{}, map[string]map[string]bool{}
	start := 0
	for i := 0; i < n; i++ {
		r.work++
		t := toks[i]
		if t.kind == sqlOther && t.text == ";" && r.group[i] < 0 {
			r.flush(start, i)
			start = i + 1
			if r.wide {
				r.stmt = start
			}
			continue
		}
		if t.kind != sqlWord {
			continue
		}
		switch t.kw {
		case "from", "join":
			r.from(i)
		case "into", "using": // INSERT INTO t, MERGE INTO t USING s, DELETE FROM t USING s
			name, next, hole, extra := r.qualified(i+1, t.kw)
			call := next < n && toks[next].text == "("
			if t.kw == "using" && call {
				continue
			}
			if name == "" && !hole {
				continue
			}
			if t.kw == "using" && (!r.writes || sqlUsingFunction[r.opener[r.group[i]]]) {
				// CONVERT(name USING utf8mb4), ALTER TABLE ... USING a::int,
				// CREATE INDEX i USING BTREE ON t: not a table.
				if !hole {
					r.notTables = append(r.notTables, strings.ToLower(name))
				}
				continue
			}
			ref := sqlRef{name: name, op: opSelect, group: r.group[i], at: i + 1}
			if t.kw == "into" {
				ref.op, ref.sure = opInsert, true
				if i > 0 && toks[i-1].kw == "merge" || r.mergeInto[i] {
					ref.op = opMerge
				}
			}
			if !call {
				_, ref.alias = r.alias(next, ref.group)
			}
			r.add(ref, hole, extra)
		case "update":
			r.update(i)
		case "delete":
			r.writes = true
			r.deleteHead(i)
		case "merge":
			r.writes = true
			r.merge(i)
		case "set":
			delete(r.updating, r.group[i])
		}
	}
	r.flush(start, n)
	if len(r.found) > 0 {
		for _, ref := range r.pending {
			r.work++
			ops := r.found[ref.name]
			if ops == nil {
				ops = map[string]bool{}
				r.found[ref.name] = ops
			}
			ops[ref.op] = true
			r.lone = append(r.lone, ref.name)
		}
	}
}

// holeIn reports whether a token of toks[from:to] is not known.
func (r *sqlReader) holeIn(from, to int) bool {
	n := len(r.toks)
	return r.holesTo[min(to, n)] > r.holesTo[min(from, n)]
}

// from reads the references after the FROM or JOIN at i.
//
// A list goes on after a comma only when all of the item before it is known:
// after a part that is not known, a comma and a name prove nothing, as in
// FROM notes <?>, id where the part is an ORDER BY.
func (r *sqlReader) from(i int) {
	toks := r.toks
	n := len(toks)
	kw := toks[i].kw
	g := r.group[i]
	if g >= 0 && sqlInFunction[r.opener[g]] {
		return // EXTRACT(YEAR FROM x), SUBSTRING(s FROM 2)...
	}
	if kw == "from" && i > 0 && (toks[i-1].kw == "distinct" || toks[i-1].kw == "is") {
		return // IS DISTINCT FROM
	}
	head := r.delete[i]
	if head != nil {
		for _, target := range head.targets {
			r.delTarget = append(r.delTarget, sqlRef{fold: target, group: g})
		}
	}
	extra := false
	for j, first := i+1, true; ; first = false {
		r.work++
		for j < n && (toks[j].kw == "only" || toks[j].kw == "lateral") {
			r.work++
			j++
		}
		// A FROM that starts inside the list of an earlier one would read
		// the rest of that list again: every item is read once.
		again := kw == "from" && r.listed[j]
		if again && !(first && head != nil) {
			return
		}
		if kw == "from" {
			r.listed[j] = true
		}
		name, next, hole, more := r.qualified(j, kw)
		extra = extra || more
		if name == "" && !hole && r.parted && j < n && toks[j].text == "," {
			j++ // the item was a table that is not known
			continue
		}
		if name == "" && !hole {
			if j >= n || toks[j].kind != sqlOther || toks[j].text != "(" {
				return
			}
			// A subquery. Its alias is not a table: a statement that writes
			// the alias writes the tables of the subquery (flush).
			after, alias := r.alias(r.after(j), g)
			if alias != "" {
				r.refs = append(r.refs, sqlRef{alias: alias, group: g, at: j, hidden: true, open: j, shut: r.match[j]})
			}
			// For GORM the list goes on after it, as in
			// FROM (SELECT ...) s, notes: v1.2.0 missed the tables after a
			// comma, and trace.DescribeSQL stops here.
			if !r.wide || kw != "from" || after >= n || toks[after].text != "," || r.holeIn(j, after) {
				return
			}
			extra = true
			j = after + 1
			continue
		}
		if next < n && toks[next].text == "(" {
			// A table function, or a table with hints.
			if !r.wide || hole || !r.hints(next) {
				return
			}
			extra = true
			next = r.after(next)
		}
		ref := sqlRef{name: name, op: opSelect, group: g, at: j}
		switch {
		case head != nil && len(head.targets) == 0 && !head.unknown:
			// DELETE FROM a, b USING ...: every name of the list is deleted
			// from. A name of one part may be an alias of the tables that
			// follow, as in DELETE FROM b FROM books b.
			ref.op, ref.sure, ref.target = opDelete, true, next == j+1
		case kw == "join" && r.updating[g]:
			// UPDATE a JOIN b ON ... SET: which of the two is written is in
			// the SET list, which is not read. Both have the operation of
			// the statement, as in v1.2.0.
			ref.op, ref.sure = opUpdate, true
		}
		if ref.target {
			// The second FROM of DELETE FROM b FROM books b is not the alias
			// of b, unless a comma follows it: it cannot start a list then,
			// and trace.DescribeSQL reads it as the alias. Its own alias, when
			// it is not known, does not make the name an alias: DELETE FROM
			// notes <?> WHERE ...
			if next < n && (toks[next].kw != "from" || next+1 < n && toks[next+1].text == ",") {
				next, ref.alias = r.alias(next, -2)
			}
		} else {
			next, ref.alias = r.alias(next, g)
		}
		r.add(ref, hole, extra)
		if kw == "join" || again {
			return
		}
		if next >= n || toks[next].text != "," || r.holeIn(j, next) {
			return
		}
		j = next + 1 // FROM a, b
	}
}

// hints reports whether the parenthesis group at i holds only table hints.
func (r *sqlReader) hints(i int) bool {
	toks := r.toks
	shut := r.match[i]
	if shut >= len(toks) || shut == i+1 {
		return false
	}
	for j := i + 1; j < shut; j++ {
		r.work++
		if toks[j].text == "," {
			continue
		}
		if !sqlHints[toks[j].kw] {
			return false
		}
		if toks[j].kw != "index" && toks[j].kw != "forceseek" || j+1 >= shut {
			continue
		}
		// INDEX(ix_notes), INDEX = ix_notes, FORCESEEK(ix_notes(id))
		switch toks[j+1].text {
		case "(":
			j = r.match[j+1]
		case "=":
			j += 2
		}
	}
	return true
}

// update reads the table of the UPDATE at i.
func (r *sqlReader) update(i int) {
	toks := r.toks
	n := len(toks)
	extra := false
	if i > 0 {
		switch toks[i-1].kw {
		case "for", "key", "no":
			return // FOR UPDATE, ON DUPLICATE KEY UPDATE, FOR NO KEY UPDATE
		case "do", "on":
			// ON CONFLICT DO UPDATE, ON UPDATE CASCADE. v1.2.0 for GORM
			// also found the statement of SET NOCOUNT ON UPDATE notes SET.
			if !r.wide {
				return
			}
			extra = true
		}
	}
	j := i + 1
	for j < n && toks[j].kw == "only" {
		r.work++
		j++
	}
	name, next, hole, _ := r.qualified(j, "update")
	if name == "" && !hole || sqlNotTable[strings.ToLower(name)] {
		return
	}
	g := r.group[i]
	end, _ := r.alias(next, -2)
	ref := sqlRef{name: name, op: opUpdate, group: g, at: j, target: next == j+1}
	ref.sure = end < n && (sqlAfterUpdate[toks[end].kw] || toks[end].text == ",")
	if extra && !(end < n && toks[end].kw == "set") {
		return
	}
	if end < n && sqlJoins[toks[end].kw] {
		if r.updating == nil {
			r.updating = map[int]bool{}
		}
		r.updating[g] = true
	}
	r.add(ref, hole, extra)
}

// merge reads the table of the MERGE at i when INTO is left out, as SQL
// Server allows: MERGE stock AS s USING incoming AS i ON ..., also with TOP
// (n) before the table and with hints after it.
func (r *sqlReader) merge(i int) {
	toks := r.toks
	n := len(toks)
	j := i + 1
	if j+1 < n && toks[j].kw == "top" && toks[j+1].text == "(" {
		j = r.after(j + 1)
	}
	if j >= n || toks[j].kw == "into" {
		if j < n && j > i+1 {
			if r.mergeInto == nil {
				r.mergeInto = map[int]bool{}
			}
			r.mergeInto[j] = true // MERGE TOP (5) INTO stock
		}
		return
	}
	name, next, hole, _ := r.qualified(j, "merge")
	if name == "" && !hole {
		return
	}
	g := r.group[i]
	ref := sqlRef{name: name, op: opMerge, group: g, at: j, sure: true, lone: true}
	if next+1 < n && toks[next].kw == "with" && toks[next+1].text == "(" {
		next = r.after(next + 1) // MERGE stock WITH (HOLDLOCK) AS s USING ...
	}
	end, _ := r.alias(next, -2)
	if end >= n || toks[end].kw != "using" {
		return // INNER MERGE JOIN, and anything else that is not this statement
	}
	r.add(ref, hole, false)
}

// deleteHead reads what stands between the DELETE at i and its FROM.
func (r *sqlReader) deleteHead(i int) {
	toks := r.toks
	n := len(toks)
	if i > 0 && toks[i-1].kw == "on" {
		return // ON DELETE CASCADE
	}
	head := &sqlDeleteHead{}
	j := i + 1
	for range 16 { // names; more than a statement has
		r.work++
		if j >= n {
			return
		}
		if toks[j].kw == "from" {
			r.delete[j] = head
			return
		}
		name, next, hole, _ := r.qualified(j, "delete")
		if name == "" && !hole {
			return
		}
		if j == i+1 && r.afterDelete(next) {
			// DELETE notes WHERE ..., as SQL Server allows.
			r.add(sqlRef{name: name, op: opDelete, group: r.group[i], at: j, sure: true, lone: true}, hole, false)
			return
		}
		head.unknown = head.unknown || hole
		if !hole {
			head.targets = append(head.targets, strings.ToLower(name))
		}
		j = next
		if j < n && toks[j].text == "," {
			j++
		}
	}
}

// afterDelete reports whether the token at i ends the name of the table of
// a DELETE without FROM: the end of the statement, or WHERE, OUTPUT or
// RETURNING.
func (r *sqlReader) afterDelete(i int) bool {
	if i >= len(r.toks) {
		return true
	}
	switch t := r.toks[i]; {
	case t.kind == sqlOther:
		return t.text == ";" && r.group[i] < 0
	case t.kind == sqlWord:
		return t.kw == "where" || t.kw == "output" || t.kw == "returning"
	}
	return false
}

// qualified reads a possibly qualified name (schema.table) that starts at
// toks[i], after the keyword kw; it returns it without quotes, and the index
// after it. hole reports a name with a part that is not known: it has no
// text. extra reports a name that trace.DescribeSQL does not read.
func (r *sqlReader) qualified(i int, kw string) (name string, next int, hole, extra bool) {
	toks := r.toks
	n := len(toks)
	from := i
	for i < n && (toks[i].kind == sqlWord || toks[i].kind == sqlQuoted || toks[i].kind == sqlHole) {
		r.work++
		if toks[i].kind == sqlWord && i == from && sqlNotTable[toks[i].kw] {
			if !r.wide || toks[i].kw != "statistics" || kw == "update" || kw == "delete" {
				return "", i, false, false
			}
			extra = true // a table named statistics
		}
		hole = hole || toks[i].kind == sqlHole
		i++
		if i+1 < n && toks[i].text == "." {
			i++
			continue
		}
		break
	}
	if hole || i == from {
		return "", i, hole, false
	}
	if i == from+1 {
		return toks[from].text, i, false, extra
	}
	var b strings.Builder
	for j := from; j < i; j += 2 {
		if j > from {
			b.WriteByte('.')
		}
		b.WriteString(toks[j].text)
	}
	return b.String(), i, false, extra
}

// alias reads the alias of a table reference ("books b", "books AS b") at
// i, in the query of the group g. It returns the index after it and the
// alias in lower case.
func (r *sqlReader) alias(i, g int) (int, string) {
	toks := r.toks
	if i < len(toks) && toks[i].kw == "as" {
		i++
	}
	if i >= len(toks) {
		return i, ""
	}
	switch t := toks[i]; {
	case t.kind == sqlQuoted:
		return i + 1, strings.ToLower(t.text)
	case t.kind == sqlWord && !sqlAliasEnd[t.kw]:
		return i + 1, t.kw
	case t.kind == sqlHole:
		if r.holes == nil {
			r.holes = map[int]bool{}
		}
		r.holes[g] = true
		return i + 1, ""
	}
	return i, ""
}

// add records a reference of the statement being read.
func (r *sqlReader) add(ref sqlRef, hole, extra bool) {
	if extra && !r.wide {
		return
	}
	write := ref.op != opSelect
	if r.cteHole[r.stmt] && ref.at < len(r.toks) && r.toks[ref.at].text == ref.name {
		hole = true // it may be the name of WITH that is not known
	}
	if hole {
		// The name is not known. As the written table, it tells that none
		// of the tables that are known is the one written. With an alias,
		// it tells that the alias is not a table: UPDATE b ... FROM <?> b.
		if write {
			ref.hidden, ref.sure, ref.target = true, true, false
			r.refs = append(r.refs, ref)
		} else if ref.alias != "" {
			ref.hidden = true
			r.refs = append(r.refs, ref)
		}
		return
	}
	ref.fold = strings.ToLower(ref.name)
	if defs := r.ctes[sqlRefKey{r.stmt, ref.fold}]; len(defs) > 0 {
		own := false
		if r.wide {
			// Inside its own definition, a name that is not recursive is
			// the table of that name.
			for _, d := range defs[:min(len(defs), 8)] { // more definitions of one name are not real
				r.work++
				own = own || !d.recursive && d.open < ref.at && ref.at < d.shut
			}
		}
		if !own {
			if write {
				r.cteWrites = append(r.cteWrites, ref)
			} else {
				// Not a table. A statement that writes the name that reads
				// it, or its alias, writes the tables of its definition.
				r.refs = append(r.refs, sqlRef{fold: ref.fold, alias: ref.alias, group: ref.group, at: ref.at, hidden: true, cte: ref.fold})
			}
			return
		}
	}
	r.refs = append(r.refs, ref)
}

// sqlRefKey names a table or an alias in one query of a statement.
type sqlRefKey struct {
	group int
	name  string
}

// flush gives the references of the statement in toks[from:to] their
// operations and adds them to the result. Every step looks the references
// up in an index, so the work stays in proportion to their number.
func (r *sqlReader) flush(from, to int) {
	refs := r.refs
	defer func() {
		r.refs, r.delTarget, r.cteWrites, r.holes = refs[:0], r.delTarget[:0], r.cteWrites[:0], nil
		r.updating, r.writes = nil, false
	}()
	verb := r.verb(from, to)
	if verb.hole || len(refs) == 0 {
		return // nothing is known about a statement whose first word is not known
	}
	if !r.wide {
		// For database/sql, a statement in which trace.DescribeSQL finds no
		// table lists none, as in v1.2.0 (see sqlStatementAccess).
		others := false
		for i := range refs {
			r.work++
			others = others || !refs[i].lone && refs[i].open == 0 && refs[i].cte == ""
		}
		if !others {
			for i := range refs {
				if refs[i].lone && !refs[i].hidden {
					r.pending = append(r.pending, refs[i])
				}
			}
			return
		}
	}
	// byLast has the qualified names by their last part: UPDATE books SET
	// ... FROM dbo.books writes dbo.books.
	byAlias, byName, byLast := map[sqlRefKey][]int{}, map[sqlRefKey][]int{}, map[sqlRefKey][]int{}
	for i := range refs {
		r.work++
		if refs[i].lone && !refs[i].hidden {
			r.lone = append(r.lone, refs[i].name)
		}
		if refs[i].target {
			continue
		}
		if refs[i].alias != "" {
			k := sqlRefKey{refs[i].group, refs[i].alias}
			byAlias[k] = append(byAlias[k], i) // also of a table that is not known
		}
		if refs[i].hidden {
			continue
		}
		k := sqlRefKey{refs[i].group, refs[i].fold}
		byName[k] = append(byName[k], i)
		if dot := strings.LastIndexByte(refs[i].fold, '.'); dot >= 0 {
			k.name = refs[i].fold[dot+1:]
			byLast[k] = append(byLast[k], i)
		}
	}
	// spans are the subqueries and the definitions of names of WITH that the
	// statement writes, through their alias or their name. followed has the
	// names of WITH whose definitions are among them, with the operation.
	var spans []sqlWritten
	followed := map[[2]string]bool{}
	with := func(name, op string) {
		if followed[[2]string{name, op}] {
			return
		}
		followed[[2]string{name, op}] = true
		defs := r.ctes[sqlRefKey{r.stmt, name}]
		for _, d := range defs[:min(len(defs), 8)] { // as in add
			r.work++
			spans = append(spans, sqlWritten{d.open, d.shut, op})
		}
	}
	// mark gives the operation op to what the reference d stands for, and
	// reports whether that is a table and not a subquery or a name of WITH.
	mark := func(d int, op string) bool {
		switch {
		case refs[d].open > 0:
			spans = append(spans, sqlWritten{refs[d].open, refs[d].shut, op})
			return false
		case refs[d].cte != "":
			with(refs[d].cte, op)
			return false
		}
		refs[d].op, refs[d].sure = op, true
		return true
	}
	// The names after UPDATE and in the list of DELETE FROM that are aliases
	// of a table of the query, or its name without the qualifier.
	resolved := map[sqlRefKey]bool{}
	tables := map[sqlRefKey]bool{} // the aliases that stand for a table
	for i := range refs {
		r.work++
		if !refs[i].target || refs[i].hidden {
			continue
		}
		k := sqlRefKey{refs[i].group, refs[i].fold}
		defs := byAlias[k]
		switch {
		case len(defs) > 0:
			if !resolved[k] {
				resolved[k] = true
				for _, d := range defs {
					r.work++
					if mark(d, refs[i].op) {
						tables[k] = true
					}
				}
				r.notTables = append(r.notTables, refs[i].fold)
			}
			refs[i].hidden, refs[i].sure = true, tables[k]
		case r.holes[refs[i].group]:
			// It may be the alias that is not known.
			refs[i].hidden, refs[i].sure = true, false
		case !resolved[k]:
			resolved[k] = true
			for _, d := range byLast[k] {
				r.work++
				refs[d].op, refs[d].sure = refs[i].op, true
			}
		}
	}
	// The names between DELETE and FROM: aliases or tables of the query.
	deleted := map[sqlRefKey]bool{}
	for _, target := range r.delTarget {
		r.work++
		k := sqlRefKey{target.group, target.fold}
		if deleted[k] {
			continue
		}
		deleted[k] = true
		if len(byAlias[k]) == 0 && len(byName[k]) == 0 {
			with(target.fold, opDelete) // DELETE c FROM c, where WITH defines c
		}
		for _, list := range [][]int{byAlias[k], byName[k], byLast[k]} {
			for _, d := range list {
				r.work++
				mark(d, opDelete)
			}
		}
	}
	// A statement that writes a name of WITH writes the tables that its
	// definition reads.
	for _, w := range r.cteWrites {
		r.work++
		with(w.fold, w.op)
	}
	// The tables of the written subqueries and definitions: every table
	// inside their parentheses, and those of the names of WITH read there.
	doubt := false
	for k := 0; k < len(spans); k++ {
		if k >= maxSQLWritten {
			doubt = true
			break
		}
		span := spans[k]
		for i := range refs {
			r.work++
			if refs[i].at <= span.open || refs[i].at >= span.shut {
				continue
			}
			switch {
			case refs[i].cte != "":
				with(refs[i].cte, span.op)
			case !refs[i].hidden:
				refs[i].op, refs[i].sure = span.op, true
			}
		}
	}
	// When the written table is not found, the tables of the query of the
	// statement get its operation, and when it has none, every table of the
	// statement does, as in v1.2.0: no statement that writes shows only
	// tables that it reads.
	op := ""
	switch verb.word {
	case "insert", "update", "delete", "merge":
		op = strings.ToUpper(verb.word)
	}
	if op != "" {
		sure := false
		for i := range refs {
			r.work++
			sure = sure || refs[i].sure && refs[i].op == op
		}
		if !sure || doubt {
			g := -1
			if verb.at < len(r.group) {
				g = r.group[verb.at]
			}
			some := false
			for i := range refs {
				r.work++
				if refs[i].group == g && !refs[i].hidden && !doubt {
					refs[i].op = op
				}
				some = some || refs[i].op == op && !refs[i].hidden
			}
			if !some || doubt {
				for i := range refs {
					r.work++
					if !refs[i].hidden {
						refs[i].op = op
					}
				}
			}
		}
	}
	// A written table is shown as written, also where the statement reads it.
	written := map[string][]string{}
	for i := range refs {
		r.work++
		if refs[i].op != opSelect && !refs[i].hidden && !contains(written[refs[i].fold], refs[i].op) {
			written[refs[i].fold] = append(written[refs[i].fold], refs[i].op)
		}
	}
	for i := range refs {
		r.work++
		ref := &refs[i]
		if ref.hidden {
			continue
		}
		ops := r.found[ref.name]
		if ops == nil {
			ops = map[string]bool{}
			r.found[ref.name] = ops
		}
		if w := written[ref.fold]; ref.op == opSelect && len(w) > 0 {
			for _, op := range w {
				ops[op] = true
			}
			continue
		}
		ops[ref.op] = true
	}
}

// The reader of v1.2.0 for the SQL text of GORM's Raw and Exec: every word
// after FROM, JOIN, INTO or UPDATE, with the first verb of the text as the
// operation of all of them, or SQL for another verb. It read aliases, the
// qualifier of a name, names of WITH and words inside strings and comments
// as tables, which is why readSQL replaced it. It still reads the parts of
// a text that readSQL cannot be sure about (legacy), so that a table that
// v1.2.0 listed there is still listed.
var (
	sqlTableRe = regexp.MustCompile(`(?i)\b(from|join|into|update)\s+["\x60\[]?([A-Za-z_][A-Za-z0-9_]*)`)
	sqlOpRe    = regexp.MustCompile(`(?i)^\s*(select|insert|update|delete|with)`)
)

// legacyOp returns the operation that v1.2.0 gave to every table of a text
// passed to GORM.
func legacyOp(sql string) string {
	if m := sqlOpRe.FindStringSubmatch(sql); m != nil {
		if op := strings.ToUpper(m[1]); op != "WITH" {
			return op
		}
		return opSelect
	}
	return "SQL"
}

// legacy adds the tables that v1.2.0 found in the parts of the text that
// the reader did not read and cannot be sure about:
//
//   - the rest of the text after a string, a quoted name, a comment or a
//     bracket that is never closed, as after the \' of MySQL, which this
//     lexer reads as the end of the string;
//   - a line after "# ", which is a comment in MySQL and an operator in
//     PostgreSQL;
//   - the text between brackets when it has a space: a name of SQL Server,
//     or an array of PostgreSQL that may hold a query;
//   - the text after the last token that the reader keeps.
//
// A table found there keeps the operation that v1.2.0 gave it. A table
// that the reader already has is not changed.
func (r *sqlReader) legacy(sql string) {
	op := ""
	for _, span := range r.doubt {
		for _, m := range sqlTableRe.FindAllStringSubmatch(sql[span.from:span.to], -1) {
			r.work++
			if r.found[m[2]] != nil {
				continue
			}
			if op == "" {
				op = legacyOp(sql)
			}
			r.found[m[2]] = map[string]bool{op: true}
		}
	}
}
