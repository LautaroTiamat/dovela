package analyzer

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// sqlTextCases are functions that build text and call use. want holds the
// possible texts of the argument of each call of use, in the order of the
// source and separated by " ; ": the texts of one argument are separated by
// " | ", with ¿ for each part that is not known, or are "none" when they are
// past a bound or the call is never reached.
var sqlTextCases = []struct{ name, body, want string }{
	{"Constant", `use("SELECT 1")`, "SELECT 1"},
	{"NamedConstant", `use("SELECT * FROM " + table)`, "SELECT * FROM notes"},
	{"Parameter", `use("SELECT * FROM notes WHERE " + p)`, "SELECT * FROM notes WHERE ¿"},
	{"Field", `use(s.field)`, "¿"},
	{"Number", `use(fmt.Sprintf("LIMIT %d", n))`, "LIMIT ¿"},
	{"Format", `use(fmt.Sprintf("SELECT * FROM %s WHERE id = %d AND x = %v%%", table, 7, "a"))`, "SELECT * FROM notes WHERE id = 7 AND x = a%"},
	{"FormatFlags", `use(fmt.Sprintf("%5s|%-d|%q|%x", table, 1, table, 2))`, "¿|¿|¿|¿"},
	{"FormatIndexes", `use(fmt.Sprintf("%[1]s %s", table, table))`, "¿ ¿"},
	{"FormatWidthArgument", `use(fmt.Sprintf("%*d %s", 1, 2, table))`, "¿ ¿"},
	{"FormatMissing", `use(fmt.Sprintf("%s %s", table))`, "notes ¿"},
	{"FormatEndsInVerb", `use(fmt.Sprintf("FROM notes %", table))`, "FROM notes ¿"},
	{"FormatNotConstant", `use(fmt.Sprintf(p, table))`, "¿"},
	{"FormatString", `t := "notes"
	use(fmt.Sprintf("FROM %s n", t))`, "FROM notes n"},
	{"FormatNotString", `use(fmt.Sprintf("FROM %s %v", s, flag))`, "FROM ¿ ¿"},
	{"FormatStringer", `use(fmt.Sprintf("SELECT * FROM %s", notesName))`, "SELECT * FROM ¿"},
	{"FormatStringerValue", `use(fmt.Sprintf("SELECT * FROM %v", notesName))`, "SELECT * FROM ¿"},
	{"FormatEnum", `use(fmt.Sprintf("SELECT * FROM notes_%v", north) + fmt.Sprintf("%d", north))`, "SELECT * FROM notes_¿"},
	{"FormatError", `use(fmt.Sprintf("FROM %s", failed))`, "FROM ¿"},
	{"FormatNamedConstant", `use(fmt.Sprintf("FROM %s_%d", plainName, plainNumber))`, "FROM notes_7"},
	{"FormatPointerStringer", `use(fmt.Sprintf("FROM %s", pointerName))`, "FROM notes"},
	{"Alternatives", `q := "a"
	if flag {
		q = "b"
	}
	use(q)`, "a | b"},
	{"Added", `q := "FROM notes"
	if flag {
		q += " WHERE x"
	}
	use(q)`, "FROM notes | FROM notes WHERE x"},
	{"AddedToName", `q := "FROM notes"
	q += "_archive"
	use(q)`, "FROM notes_archive"},
	{"AddedInBothBranches", `q := "SELECT * FROM "
	if flag {
		q += "notes "
	} else {
		q += "tags "
	}
	use(q)`, "SELECT * FROM notes  | SELECT * FROM tags "},
	// A branch that adds to a variable with more than one text, left by
	// branches before it, adds after a part that is not known: the two
	// conditions may exclude each other.
	{"AddedInTwoBranches", `q := "SELECT * FROM "
	if p == "a" {
		q += "notes"
	}
	if p == "b" {
		q += "tags"
	}
	use(q)`, "SELECT * FROM  | SELECT * FROM notes | SELECT * FROM ¿tags | SELECT * FROM notes¿tags"},
	{"AddedInTwoBranchesApart", `q := "FROM notes"
	if flag {
		q += " JOIN tags"
	}
	if n > 0 {
		q += " WHERE x"
	}
	use(q)`, "FROM notes | FROM notes JOIN tags | FROM notes ¿ WHERE x | FROM notes JOIN tags ¿ WHERE x"},
	{"AssignedInTwoBranches", `q := "FROM "
	if flag {
		q = q + "notes"
	}
	if n > 0 {
		q = fmt.Sprintf("%s_old %s", q, "x")
	}
	use(q)`, "FROM  | FROM notes | FROM ¿_old x | FROM notes¿_old x"},
	{"AddedInBranchOfBranch", `q := "FROM "
	if flag {
		q += "notes"
		if n > 0 {
			q += "_old"
		}
	}
	use(q)`, "FROM  | FROM notes | FROM notes_old"},
	{"AddedTwiceInOneBranch", `q := "FROM "
	if flag {
		q = "FROM a"
	}
	if n > 0 {
		q += " b"
		q += "c"
	}
	use(q)`, "FROM  | FROM a | FROM  ¿ bc | FROM a ¿ bc"},
	{"BuilderInTwoBranches", `var b strings.Builder
	b.WriteString("FROM ")
	if flag {
		b.WriteString("notes")
	}
	if n > 0 {
		fmt.Fprintf(&b, "tags")
	}
	use(b.String())`, "FROM  | FROM notes | FROM ¿tags | FROM notes¿tags"},
	{"AddedInSwitchAfterBranch", `q := "FROM "
	if flag {
		q += "notes"
	}
	switch p {
	case "a":
		q += "tags"
	}
	use(q)`, "FROM  | FROM notes | FROM ¿tags | FROM notes¿tags"},
	{"AddedInElseAfterBranch", `q := "FROM "
	if flag {
		q += "notes"
	}
	if n > 0 {
		q = "x"
	} else {
		q += "tags"
	}
	use(q)`, "x | FROM ¿tags | FROM notes¿tags"},
	{"AddedAfterUse", `q := "FROM notes"
	use(q)
	q += "_archive"
	use(q)`, "FROM notes ; FROM notes_archive"},
	{"AssignedInBranchThatReturns", `q := "a"
	if flag {
		q = "b"
		use(q)
		return
	}
	use(q)`, "b ; a"},
	{"NeverReached", `q := "a"
	return
	use(q + p)`, "none"},
	{"Shadowed", `q := "a"
	if flag {
		q := "b"
		use(q + p)
	}
	use(q + p)`, "b¿ ; a¿"},
	{"Swapped", `a, b := "1", "2"
	a, b = b, a
	use(a + b + p)`, "21¿"},
	{"Switch", `q := "a"
	switch n {
	case 1:
		q += "1"
	case 2:
		q += "2"
		break
	default:
		q = "d"
	}
	use(q + p)`, "a1¿ | d¿ | a2¿"},
	{"SwitchBreak", `q := "a"
	switch {
	case flag:
		if n == 1 {
			q = "b"
			break
		}
		q = "c"
	}
	use(q + p)`, "a¿ | c¿ | b¿"},
	{"Select", `q := "a"
	select {
	case q = <-ch:
	case <-done:
		q += "b"
	}
	use(q + p)`, "¿ | ab¿"},
	{"Goto", `q := "FROM notes"
	if flag {
		goto end
	}
	q += "_archive"
end:
	use(q + p)`, "¿"},
	{"Loop", `q := "SELECT * FROM notes WHERE 1 = 1"
	for i := 0; i < n; i++ {
		q += " AND x = ?"
		use(q)
	}
	use(q)`, "SELECT * FROM notes WHERE 1 = 1 ¿ AND x = ? ; SELECT * FROM notes WHERE 1 = 1 ¿"},
	{"LoopAddsToName", `q := "SELECT * FROM notes"
	for range n {
		q += "_x"
	}
	use(q)`, "SELECT * FROM notes¿"},
	{"LoopThenName", `q := "SELECT * FROM notes"
	for range n {
		q += " JOIN tags t"
	}
	use(q)
	q += "_x"
	use(q)`, "SELECT * FROM notes ¿ ; SELECT * FROM notes¿_x"},
	{"LoopAssigns", `q := ""
	for i := 0; i < 2; i++ {
		if i == 1 {
			q += "_archive"
		}
		if i == 0 {
			q = "SELECT * FROM notes"
		}
	}
	use(q)`, "¿"},
	{"LoopBreak", `q := "a"
	for {
		if flag {
			q += " b"
			break
		}
		q += " c"
	}
	use(q + p)`, "a ¿ b¿"},
	{"LoopContinue", `q := "a"
	for _, c := range p {
		if c == 'x' {
			continue
		}
		q += " b"
	}
	use(q + ".c")`, "a¿.c"},
	{"LoopVariable", `for _, name := range []string{"notes", "tags"} {
		use("FROM " + name)
	}`, "FROM ¿"},
	{"LoopOwnVariable", `for range n {
		q := "FROM notes"
		if flag {
			q += " n"
		}
		use(q)
	}`, "FROM notes | FROM notes n"},
	{"Literal", `q := "FROM notes"
	f := func(r string) {
		t := q + " n"
		use(t + r)
	}
	f(p)`, "FROM notes n¿"},
	{"LiteralChanges", `var q string
	add := func() { q += "_archive" }
	q = "SELECT * FROM notes"
	add()
	use(q)`, "¿"},
	{"LiteralReadsChanged", `q := "FROM notes"
	f := func() { use(q) }
	q += "_archive"
	f()`, "¿"},
	{"LiteralReturns", `q := "a"
	f := func() string {
		if flag {
			return "x"
		}
		return "y"
	}
	use(q + f())`, "a¿"},
	{"Deferred", `q := "FROM notes"
	defer use(q)
	q += "_archive"`, "FROM notes"},
	{"DeferredResult", `use(deferred())`, "¿"},
	{"DeferredResultOfConstant", `use(deferredConstant())`, "¿"},
	{"AddedWithPlus", `q := "a"
	q = q + " b" + p
	use(q)`, "a b¿"},
	{"AddedWithSprintf", `q := "a"
	q = fmt.Sprintf("%s WHERE %s", q, p)
	use(q)`, "a WHERE ¿"},
	{"AddedBeforeAssigned", `q := "a"
	q += " b"
	q = "c"
	use(q)`, "c"},
	{"Declared", `var q string
	q += "x"
	use(q)`, "x"},
	{"AddedToParameter", `p += " x"
	use(p)`, "¿ x"},
	{"SelfReference", `q := "a"
	q = "b" + q
	use(q)`, "ba"},
	{"AddressTaken", `q := "a"
	fill(&q)
	use(q)`, "¿"},
	{"Builder", `var b strings.Builder
	b.WriteString("SELECT ")
	b.WriteString(p)
	b.WriteByte(' ')
	fmt.Fprintf(&b, "FROM %s", table)
	use(b.String())`, "SELECT ¿ FROM notes"},
	{"Buffer", `b := new(bytes.Buffer)
	b.WriteString("a")
	b.WriteRune(',')
	use(b.String())`, "a,"},
	{"BuilderJoint", `var b strings.Builder
	b.WriteString("FROM notes")
	if flag {
		b.WriteString("_old")
	}
	use(b.String())`, "FROM notes | FROM notes_old"},
	{"BuilderReset", `var b strings.Builder
	b.WriteString("SELECT * FROM notes")
	use(b.String())
	b.Reset()
	b.WriteString("DELETE FROM tags")
	use(b.String())`, "SELECT * FROM notes ; DELETE FROM tags"},
	{"BufferTruncate", `b := new(bytes.Buffer)
	b.WriteString("SELECT * FROM notes_archive")
	b.Truncate(19)
	use(b.String())`, "¿"},
	{"BuilderPointerPassed", `b := &strings.Builder{}
	b.WriteString("SELECT * FROM notes")
	grow(b)
	use(b.String())`, "¿"},
	{"BuilderCopied", `b := &strings.Builder{}
	b.WriteString("SELECT * FROM notes")
	c := b
	c.WriteString("_archive")
	use(b.String())
	use(c.String())`, "¿ ; ¿"},
	{"BuilderAssigned", `b := &strings.Builder{}
	b.WriteString("SELECT * FROM notes")
	b = sb
	use(b.String())`, "¿"},
	{"BuilderMethodValue", `var b strings.Builder
	b.WriteString("FROM notes")
	add := b.WriteString
	add("_archive")
	use(b.String())`, "¿"},
	{"BuilderInLiteral", `var b strings.Builder
	b.WriteString("FROM notes")
	func() { b.WriteString("_archive") }()
	use(b.String())`, "¿"},
	{"BuilderDeferred", `var b strings.Builder
	b.WriteString("FROM notes")
	defer b.WriteString("_archive")
	use(b.String())`, "¿"},
	{"BuilderReadDeferred", `var b strings.Builder
	b.WriteString("FROM notes")
	defer use(b.String())
	b.WriteString("_archive")`, "¿"},
	{"BuilderAssignedEmpty", `var b strings.Builder
	b.WriteString("FROM notes")
	b = strings.Builder{}
	b.WriteString("FROM tags")
	use(b.String())`, "¿"},
	{"PointerBuilder", `b := &strings.Builder{}
	b.WriteString("FROM notes")
	fmt.Fprintf(b, " %s", "n")
	use(b.String())`, "FROM notes n"},
	{"PointerBuilderInIf", `b := &strings.Builder{}
	b.WriteString("FROM notes")
	if _, err := fmt.Fprint(b, "_archive"); err != nil {
		return
	}
	use(b.String())`, "FROM notes¿"},
	{"BuilderFprintInExpression", `var b strings.Builder
	b.WriteString("FROM notes")
	use(b.String() + first(fmt.Fprint(&b, "_archive")))`, "¿"},
	{"PointerBuilderInExpression", `b := &strings.Builder{}
	b.WriteString("FROM notes")
	use(b.String() + first(fmt.Fprint(b, "_archive")))`, "¿"},
	{"BuilderInExpression", `var b strings.Builder
	b.WriteString("FROM notes")
	use(b.String() + first(b.WriteString("_archive")))`, "¿"},
	{"BuilderInLoop", `var b strings.Builder
	b.WriteString("INSERT INTO notes (a) VALUES ")
	for i := range n {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("(?)")
	}
	use(b.String())`, "INSERT INTO notes (a) VALUES ¿"},
	{"BuilderResetInLoop", `var b strings.Builder
	for range n {
		b.Reset()
		b.WriteString("FROM notes")
		use(b.String())
	}
	use(b.String())`, "FROM notes ; ¿"},
	{"BuilderLen", `var b strings.Builder
	b.WriteString("FROM notes")
	b.Grow(b.Len() + b.Cap())
	use(b.String())`, "FROM notes"},
	{"BuilderWrite", `var b strings.Builder
	b.WriteString("FROM ")
	b.Write([]byte(p))
	fmt.Fprint(&b, " n")
	fmt.Fprintf(&b, p)
	use(b.String())`, "FROM ¿"},
	{"BuilderPassed", `var b strings.Builder
	grow(&b)
	b.WriteString("x")
	use(b.String())`, "¿"},
	{"BuilderParameter", `sb.WriteString("x")
	use(sb.String())`, "¿"},
	{"Conversion", `use(string(query("a" + p)))`, "a¿"},
	{"Helper", `use(base() + " WHERE 1 = 1")`, "SELECT * FROM notes WHERE 1 = 1"},
	{"HelperOfParameter", `use(where("x"))`, "SELECT * FROM notes WHERE ¿"},
	{"HelperBranches", `use(either(flag))`, "FROM a | FROM b"},
	{"HelperTwoResults", `q, args := build(p)
	_ = args
	use(q)`, "SELECT * FROM notes WHERE ¿"},
	{"OtherTwoResults", `q, found := strings.CutPrefix(p, "x")
	_ = found
	use(q)`, "¿"},
	{"HelperNamedResult", `use(named())`, "SELECT 1"},
	{"HelperMethod", `use("FROM " + s.name())`, "FROM notes"},
	{"HelperRecursive", `use(loop(3))`, "¿"},
	{"HelperRecursiveThroughOther", `use(ping(3) + "|" + aside())`, "¿|x¿"},
	{"HelperFourDeep", `use(h2())`, "5432"},
	{"HelperFiveDeep", `use(h1())`, "¿"},
	{"HelperReturnsVariable", `use(built(flag))`, "SELECT * FROM notes | SELECT * FROM notes WHERE x"},
	{"HelperReturnsHelper", `q, args := rebuilt(p)
	_ = args
	use(q)`, "SELECT * FROM notes WHERE ¿"},
	{"HelperNeverReturns", `use(fails())`, "¿"},
	{"FunctionValue", `f := base
	use(f())`, "¿"},
	{"Interface", `use(namer.name())`, "¿"},
	{"OtherPackage", `use(strings.ToUpper("from notes"))`, "¿"},
	{"PackageVariable", `use("FROM " + global)`, "FROM tags"},
	{"PackageVariableChanged", `use("FROM " + changed)`, "FROM ¿"},
	{"PackageVariableExported", `use("FROM " + Exported)`, "FROM ¿"},
	{"EightTexts", `a := "1"
	if flag {
		a = "2"
	}
	b := "w"
	switch n {
	case 1:
		b = "x"
	case 2:
		b = "y"
	case 3:
		b = "z"
	}
	use(a + b)`, "1w | 1x | 1y | 1z | 2w | 2x | 2y | 2z"},
	{"NineTexts", `a := "1"
	switch n {
	case 1:
		a = "2"
	case 2:
		a = "3"
	}
	b := "x"
	switch n {
	case 1:
		b = "y"
	case 2:
		b = "z"
	}
	use(a + b)`, "1¿ | 2¿ | 3¿"},
	{"NineTextsOfOneTable", `q := "SELECT * FROM notes"
	switch n {
	case 1:
		q += " WHERE a = 1"
	case 2:
		q += " WHERE a = 2"
	case 3:
		q += " WHERE a = 3"
	case 4:
		q += " WHERE a = 4"
	case 5:
		q += " WHERE a = 5"
	case 6:
		q += " WHERE a = 6"
	case 7:
		q += " WHERE a = 7"
	case 8:
		q += " ORDER BY a"
	}
	use(q)
	use(q + "_x")`, "SELECT * FROM notes ¿ ; SELECT * FROM notes¿_x"},
	{"NineTextsOfNineTables", `q := "SELECT * FROM notes"
	switch n {
	case 1:
		q += "1"
	case 2:
		q += "2"
	case 3:
		q += "3"
	case 4:
		q += "4"
	case 5:
		q += "5"
	case 6:
		q += "6"
	case 7:
		q += "7"
	case 8:
		q += "8"
	}
	use(q)`, "SELECT * FROM notes¿"},
	{"LongText", `use(long)`, "none"},
	{"LongSum", `use(half + half)`, "none"},
	{"LongVariable", `q := half
	q += half
	use(q)
	use(table)
	t := table
	use(t)`, "none ; notes ; notes"},
}

const sqlTextSource = `package p

import (
	"bytes"
	"fmt"
	"strings"
)

const table = "notes"

var global = "tags"

var changed = "x"

var Exported = "y"

func init() { changed = "z" }

type query string

type holder struct{ field string }

func (holder) name() string { return "notes" }

type names interface{ name() string }

func use(string) {}

func first(int, error) string { return "" }

type tableName string

func (tableName) String() string { return "app_notes" }

const notesName tableName = "notes"

type region int

func (region) String() string { return "north" }

const north region = 1

type failure string

func (failure) Error() string { return "tags" }

const failed failure = "notes"

type plain string

const plainName plain = "notes"

type number int

const plainNumber number = 7

type pointerStringer string

func (*pointerStringer) String() string { return "tags" }

const pointerName pointerStringer = "notes"

func deferredConstant() (q string) {
	defer func() { q += "_archive" }()
	return "SELECT * FROM notes"
}

func deferred() (q string) {
	defer func() { q += "_archive" }()
	q = "SELECT * FROM notes"
	return q
}

func ping(n int) string {
	if n == 0 {
		return "a"
	}
	return pong(n - 1)
}

func pong(n int) string { return ping(n) + "b" }

func aside() string { return "x" + ping(1) }

func built(filter bool) string {
	q := "SELECT * FROM notes"
	if filter {
		q += " WHERE x"
	}
	return q
}

func rebuilt(cond string) (string, []any) { return build(cond) }

func fails() string { panic("no") }

func fill(*string) {}

func grow(*strings.Builder) {}

func base() string { return "SELECT * FROM notes" }

func where(cond string) string { return base() + " WHERE " + cond }

func build(cond string) (string, []any) { return "SELECT * FROM notes WHERE " + cond, nil }

func either(first bool) string {
	if first {
		return "FROM a"
	}
	return "FROM b"
}

func named() (q string) {
	q = "SELECT 1"
	return
}

func loop(n int) string {
	if n == 0 {
		return "a"
	}
	return loop(n-1) + "b"
}

func h1() string { return h2() + "1" }
func h2() string { return h3() + "2" }
func h3() string { return h4() + "3" }
func h4() string { return h5() + "4" }
func h5() string { return "5" }

var _ = bytes.NewBuffer
var _ = fmt.Sprint
`

// TestSQLTexts: what the analyzer follows of text built at run time, part by
// part, and the bounds.
func TestSQLTexts(t *testing.T) {
	t.Parallel()
	var src strings.Builder
	src.WriteString(sqlTextSource)
	fmt.Fprintf(&src, "\nconst long = %q\n\nconst half = %q\n", strings.Repeat("a", maxSQLTextBytes+1), strings.Repeat("a", maxSQLTextBytes/2+1))
	for _, c := range sqlTextCases {
		fmt.Fprintf(&src, "\nfunc case%s(p string, n int, flag bool, s holder, namer names, sb *strings.Builder, ch chan string, done chan bool) {\n\t%s\n}\n", c.name, c.body)
	}
	a, pkg := sqlTextAnalysis(t, src.String())
	show := sqlShow
	// The argument of each call of use in each function, read in the order
	// of the cases and then in the opposite order: what is read first does
	// not change what the next one gives.
	read := func(c struct{ name, body, want string }) string {
		fn, _ := pkg.Scope().Lookup("case" + c.name).(*types.Func)
		var got []string
		ast.Inspect(a.funcs[fn].decl.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "use" {
					got = append(got, show(a.sqlTextsOf(fn, call.Args[0])))
				}
			}
			return true
		})
		return strings.Join(got, " ; ")
	}
	for _, c := range sqlTextCases {
		if got := read(c); got != c.want {
			t.Errorf("%s: texts %q, want %q", c.name, got, c.want)
		}
	}
	for i := len(sqlTextCases) - 1; i >= 0; i-- {
		if c := sqlTextCases[i]; read(c) != c.want {
			t.Errorf("%s: texts %q when read after the others, want %q", c.name, read(c), c.want)
		}
	}
}

// TestSQLWiden: the texts that are too many become the start that they
// share, and the part after it is one that cannot change the last name of
// that start only when none of the texts goes on with a name.
func TestSQLWiden(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		texts []string
		want  string
	}{
		{[]string{"FROM notes WHERE a", "FROM notes WHERE b"}, "FROM notes WHERE ¿"},
		{[]string{"FROM notes", "FROM notes WHERE b"}, "FROM notes ¿"},
		{[]string{"FROM notes", "FROM notes_old"}, "FROM notes¿"},
		{[]string{"FROM notes n", "FROM notes.x"}, "FROM notes¿"},
		{[]string{"FROM notes n", "FROM notes(1)"}, "FROM notes¿"},
		{[]string{"FROM notes n", "FROM notes" + sqlUnknownText}, "FROM notes¿"},
		{[]string{"FROM notes n", "FROM notes" + string(sqlApart)}, "FROM notes¿"},
		{[]string{"FROM é1", "FROM è2"}, "FROM ¿"},
		{[]string{"a", "b"}, "¿"},
		{[]string{"", "b"}, "¿"},
		{[]string{"same"}, "same"},
	} {
		got := sqlSettle(sqlWiden(c.texts))
		if len(got) != 1 || strings.ReplaceAll(got[0], sqlUnknownText, "¿") != c.want {
			t.Errorf("sqlWiden(%q) = %q, want %q", c.texts, got, c.want)
		}
	}
	// What follows the part decides whether the name in front of it is whole.
	for _, c := range []struct{ text, want string }{
		{"FROM notes" + string(sqlApart), "FROM notes ¿"},
		{"FROM notes" + string(sqlApart) + " n", "FROM notes ¿ n"},
		{"FROM notes" + string(sqlApart) + "_old", "FROM notes¿_old"},
		{"FROM notes" + string(sqlApart) + ".x", "FROM notes¿.x"},
		{"FROM notes" + string(sqlApart) + "(1)", "FROM notes¿(1)"},
		{"FROM notes" + string(sqlApart) + string(sqlApart), "FROM notes¿ ¿"},
		{"FROM notes" + string(sqlApart) + sqlUnknownText, "FROM notes¿¿"},
		{"FROM notes", "FROM notes"},
	} {
		if got := strings.ReplaceAll(sqlSettle([]string{"x", c.text})[1], sqlUnknownText, "¿"); got != c.want {
			t.Errorf("sqlSettle(%q) = %q, want %q", c.text, got, c.want)
		}
	}
	if sqlSettle(nil) != nil {
		t.Error("texts past a bound stay past it")
	}
}

// sqlWorkCases are functions whose text took time that grew with a power of
// two of their size, or with its square, to read. want is as in sqlTextCases
// for the last call of use, and work bounds what the reader may do.
var sqlWorkCases = []struct {
	name string
	body func() string
	want string
	work int
}{
	{"Doubled", func() string {
		// v1 := v0 + v0; v2 := v1 + v1; ...
		var b strings.Builder
		b.WriteString("v0 := \"ab\" + p\n")
		for i := 1; i <= 40; i++ {
			fmt.Fprintf(&b, "v%d := v%d + v%d\n", i, i-1, i-1)
		}
		b.WriteString("use(v40)")
		return b.String()
	}, "none", 1 << 19},
	{"AssignedFromEachOther", func() string {
		// Eleven variables that a switch assigns from each other.
		var b strings.Builder
		for i := range 11 {
			fmt.Fprintf(&b, "v%d := \"%d\"\n", i, i)
		}
		b.WriteString("for range n {\nswitch n {\n")
		for i := range 11 {
			fmt.Fprintf(&b, "case %d:\nv%d = v%d + v%d\n", i, i, (i+1)%11, (i+2)%11)
		}
		b.WriteString("}\n}\nswitch n {\n")
		for i := range 11 {
			fmt.Fprintf(&b, "case %d:\nv%d = v%d + v%d\n", i, i, (i+1)%11, (i+2)%11)
		}
		b.WriteString("}\nuse(v0 + p)")
		return b.String()
	}, "¿", 1 << 14},
	{"ManyRuns", func() string {
		// q += ...; use(q), 800 times.
		var b strings.Builder
		b.WriteString("q := \"SELECT * FROM notes WHERE 1 = 1\"\n")
		for range 800 {
			b.WriteString("q += \" AND a = ?\"\nuse(q)\n")
		}
		return b.String()
	}, "SELECT * FROM notes WHERE 1 = 1" + strings.Repeat(" AND a = ?", 800), 1 << 22},
	{"TooManyRuns", func() string {
		var b strings.Builder
		b.WriteString("q := \"SELECT * FROM notes WHERE 1 = 1\"\n")
		for range 4000 {
			b.WriteString("q += \" AND a = ?\"\nuse(q)\n")
		}
		return b.String()
	}, "none", maxSQLWork + 1<<16},
	{"NestedCalls", func() string {
		return "use(" + strings.Repeat("fmt.Sprintf(\"%s\", ", 300) + "p" + strings.Repeat(")", 300) + ")"
	}, "¿", 1 << 18},
	{"NestedHelpers", func() string {
		return "use(" + strings.Repeat("where(", 300) + "p" + strings.Repeat(")", 300) + ")"
	}, "SELECT * FROM notes WHERE ¿", 1 << 16},
	{"Branches", func() string {
		// Two texts after each if: a power of two of texts in all.
		var b strings.Builder
		b.WriteString("q := \"SELECT * FROM notes WHERE 1 = 1\"\n")
		for range 60 {
			b.WriteString("if flag {\nq += \" AND a = 1\"\n} else {\nq += \" AND b = 2\"\n}\n")
		}
		b.WriteString("use(q)")
		return b.String()
	}, "SELECT * FROM notes WHERE 1 = 1" + strings.Repeat(" AND ¿", 15), 1 << 18},
	{"BranchesInOneExpression", func() string {
		var b strings.Builder
		b.WriteString("a := \"x\"\nif flag {\na = \"y\"\n}\nuse(a")
		for range 200 {
			b.WriteString(" + \" \" + a")
		}
		b.WriteString(")")
		return b.String()
	}, "¿x x x | ¿x x y | ¿x y x | ¿x y y | ¿y x x | ¿y x y | ¿y y x | ¿y y y", 1 << 18},
	{"AssignedBothWays", func() string {
		return "a, b := \"x\", \"y\"\nfor range n {\na, b = a+b, b+a\n}\n" + strings.Repeat("a, b = a+b, b+a\n", 60) + "use(a)"
	}, "none", 1 << 22},
	{"LongSum", func() string {
		return "use(\"a\"" + strings.Repeat(" + p + \"a\"", 3000) + ")"
	}, "none", maxSQLStmtWork + 1<<16},
	{"ManyLiterals", func() string {
		var b strings.Builder
		b.WriteString("q := \"SELECT * FROM notes\"\n")
		b.WriteString(strings.Repeat("func() {\n", 200) + "use(q + p)\n" + strings.Repeat("}()\n", 200))
		b.WriteString("use(q)")
		return b.String()
	}, "SELECT * FROM notes", 1 << 16},
	{"ManyVariablesAndBranches", func() string {
		var b strings.Builder
		for i := range 300 {
			fmt.Fprintf(&b, "v%d := \"%d\"\n", i, i)
		}
		for i := range 300 {
			fmt.Fprintf(&b, "if n == %d {\nv%d += \"x\"\n}\n", i, i)
		}
		b.WriteString("use(v0")
		for i := 1; i < 300; i++ {
			fmt.Fprintf(&b, ", v%d", i)
		}
		b.WriteString(")")
		return b.String()
	}, "0 | 0x", 1 << 19},
}

// TestSQLTextWork: the work of the reader of built text has a bound for
// each function and for each statement, and past it nothing is listed.
func TestSQLTextWork(t *testing.T) {
	t.Parallel()
	var src strings.Builder
	src.WriteString(sqlTextSource)
	for _, c := range sqlWorkCases {
		variadic := "string"
		if c.name == "ManyVariablesAndBranches" {
			variadic = "...string"
		}
		fmt.Fprintf(&src, "\nfunc use%s(%s) {}\n\nfunc work%s(p string, n int, flag bool) {\n\t%s\n}\n", c.name, variadic, c.name, strings.ReplaceAll(c.body(), "use(", "use"+c.name+"("))
	}
	// A ring of helpers and a long chain of them.
	for i := range 400 {
		fmt.Fprintf(&src, "\nfunc ring%d() string { return ring%d() + \"r\" }\n\nfunc chain%d() string { return chain%d() + \"c\" }\n", i, (i+1)%400, i, i+1)
	}
	src.WriteString("\nfunc chain400() string { return \"end\" }\n\nfunc workHelpers() {\n\tuse(ring0() + \"|\" + chain0() + \"|\" + chain397())\n}\n")
	a, pkg := sqlTextAnalysis(t, src.String())
	at := func(name, use string, first bool) (string, int) {
		fn, _ := pkg.Scope().Lookup(name).(*types.Func)
		var arg ast.Expr
		ast.Inspect(a.funcs[fn].decl.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && (arg == nil || !first) {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == use {
					arg = call.Args[0]
				}
			}
			return true
		})
		texts := a.sqlTextsOf(fn, arg)
		return sqlShow(texts), a.sqlPasses[fn].work
	}
	last := func(name, use string) (string, int) { return at(name, use, false) }
	for _, c := range sqlWorkCases {
		got, work := last("work"+c.name, "use"+c.name)
		if got != c.want {
			if len(got) > 200 {
				got = got[:200] + "..."
			}
			t.Errorf("%s: texts %q, want %q", c.name, got, c.want)
		}
		if work > c.work {
			t.Errorf("%s: work %d, more than %d", c.name, work, c.work)
		}
	}
	// What was read before the bound of the function was passed stays: it
	// does not depend on what comes after it.
	for _, name := range []string{"TooManyRuns", "ManyRuns"} {
		if got, _ := at("work"+name, "use"+name, true); got != "SELECT * FROM notes WHERE 1 = 1 AND a = ?" {
			t.Errorf("%s: the first statement: texts %q", name, got)
		}
	}
	if got, _ := last("workHelpers", "use"); got != "¿|¿|endccc" {
		t.Errorf("helpers: texts %q", got)
	}
	total := 0
	for _, p := range a.sqlPasses {
		if p != nil {
			total += p.work
		}
	}
	if total > 16<<20 {
		t.Errorf("work of every function: %d", total)
	}
}

// sqlShow writes texts as the cases of these tests have them.
func sqlShow(texts []string) string {
	if texts == nil {
		return "none"
	}
	return strings.ReplaceAll(strings.Join(texts, " | "), sqlUnknownText, "¿")
}

// sqlTextAnalysis type-checks one file as a package of the layers.
func sqlTextAnalysis(t *testing.T, src string) (*analysis, *types.Package) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{},
		Implicits: map[ast.Node]types.Object{}, Scopes: map[ast.Node]*types.Scope{},
	}
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	pkg, err := conf.Check("example.com/p", fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	loaded := &packages.Package{PkgPath: pkg.Path(), Fset: fset, Syntax: []*ast.File{file}, Types: pkg, TypesInfo: info}
	a := &analysis{
		pkgs: []*packages.Package{loaded}, funcs: map[*types.Func]*funcDecl{},
		sqlHelpers: map[*types.Func]*sqlHelperInfo{},
	}
	for _, decl := range file.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok {
			a.funcs[info.Defs[fd.Name].(*types.Func)] = &funcDecl{decl: fd, pkg: loaded, file: file}
		}
	}
	return a, pkg
}
