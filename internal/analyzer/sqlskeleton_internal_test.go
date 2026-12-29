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

// sqlTextCases are functions that build text. Each one ends with a call of
// use, and want holds the possible texts of its argument, separated by " | ",
// with ¿ for each part that is not known, or "none" when the texts are past
// a bound.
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
	{"Alternatives", `q := "a"
	if flag {
		q = "b"
	}
	use(q)`, "a | b"},
	{"Added", `q := "FROM notes"
	if flag {
		q += " WHERE x"
	}
	use(q)`, "FROM notes WHERE x"},
	{"AddedToName", `q := "FROM notes"
	q += "_archive"
	use(q)`, "FROM notes¿_archive"},
	{"AddedWithPlus", `q := "a"
	q = q + " b" + p
	use(q)`, "a b¿"},
	{"AddedWithSprintf", `q := "a"
	q = fmt.Sprintf("%s WHERE %s", q, p)
	use(q)`, "a WHERE ¿"},
	{"AddedBeforeAssigned", `q := "a"
	q += " b"
	q = "c"
	use(q)`, "a b | c"},
	{"Declared", `var q string
	q += "x"
	use(q)`, "x"},
	{"AddedToParameter", `p += " x"
	use(p)`, "¿ x"},
	{"SelfReference", `q := "a"
	q = "b" + q
	use(q)`, "a | b¿"},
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
	use(b.String())`, "FROM notes¿_old"},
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
	{"HelperRecursive", `use(loop(3))`, "a | ¿b"},
	{"HelperFourDeep", `use(h2())`, "5432"},
	{"HelperFiveDeep", `use(h1())`, "¿4321"},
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
	use(a + b)`, "none"},
	{"LongText", `use(long)`, "none"},
	{"LongSum", `use(half + half)`, "none"},
	{"ManyHelpers", `use(` + strings.Repeat("base() + ", maxSQLBodies) + `base())`, "none"},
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
		fmt.Fprintf(&src, "\nfunc case%s(p string, n int, flag bool, s holder, namer names, sb *strings.Builder) {\n\t%s\n}\n", c.name, c.body)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src.String(), parser.ParseComments)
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
	show := func(texts []string) string {
		if texts == nil {
			return "none"
		}
		return strings.ReplaceAll(strings.Join(texts, " | "), sqlUnknownText, "¿")
	}
	// The argument of the call of use in each function, read in the order
	// of the cases and then in the opposite order: what is read first does
	// not change what the next one gives.
	read := func(c struct{ name, body, want string }) string {
		fn, _ := pkg.Scope().Lookup("case" + c.name).(*types.Func)
		var arg ast.Expr
		ast.Inspect(a.funcs[fn].decl.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "use" {
					arg = call.Args[0]
				}
			}
			return true
		})
		return show(a.sqlTextsOf(fn, arg))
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

// TestSQLCross: the texts of two parts, the bound on their number and on
// their length, and the place where a part that may be missing meets a name.
func TestSQLCross(t *testing.T) {
	t.Parallel()
	if got := sqlCross([]string{"a", "b"}, []string{"1", "2"}, false); strings.Join(got, " ") != "a1 a2 b1 b2" {
		t.Errorf("sqlCross = %q", got)
	}
	if got := sqlCross([]string{"a", "a"}, []string{"1"}, false); strings.Join(got, " ") != "a1" {
		t.Errorf("repeated texts: %q", got)
	}
	if got := sqlCross([]string{"1", "2", "3"}, []string{"1", "2", "3"}, false); got != nil {
		t.Errorf("nine texts: %q", got)
	}
	if got := sqlCross(nil, []string{"1"}, false); got != nil {
		t.Errorf("texts past a bound stay past it: %q", got)
	}
	if got := sqlCross([]string{strings.Repeat("a", maxSQLTextBytes)}, []string{"b"}, false); got != nil {
		t.Errorf("a text longer than the bound: %d bytes", len(got[0]))
	}
	for _, c := range []struct{ x, y, want string }{
		{"FROM notes", "_old", "FROM notes¿_old"},
		{"FROM notes", " WHERE x", "FROM notes WHERE x"},
		{"FROM notes ", "n", "FROM notes n"},
		{"FROM dbo", ".notes", "FROM dbo¿.notes"},
		{"FROM dbo.", "notes", "FROM dbo.¿notes"},
		{"FROM \"a", "b\"", "FROM \"a¿b\""},
		{"", "x", "x"},
		{"x", "", "x"},
	} {
		got := sqlCross([]string{c.x}, []string{c.y}, true)
		if len(got) != 1 || strings.ReplaceAll(got[0], sqlUnknownText, "¿") != c.want {
			t.Errorf("sqlCross(%q, %q, joint) = %q, want %q", c.x, c.y, got, c.want)
		}
	}
}
