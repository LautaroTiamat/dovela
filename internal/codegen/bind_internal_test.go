package codegen

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// formFields declares the fields that TestBindFormSource binds.
const formFields = `
	One   int
	Ptr   *int64
	Def   string
	Plain []string
	Comma []int64
	Day   time.Time
	Days  []time.Time
	Addr  netip.Addr
	PAddr *netip.Addr
	Addrs []netip.Addr
	Flag  bool
	Sum   big.Int
	IP    net.IP
`

// bindProgram runs the snippets that bind emitted, in a function that has a
// form variable with a Values field, against sample values.
const bindProgram = `package main

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http/httptest"
	"net/url"

	"github.com/LautaroTiamat/dovela/fault"
)

IMPORTS

type input struct {FIELDS}

type formData struct{ Values url.Values }

func bindForm(form formData) (input, error) {
	var in input
	v := rt.NewViolations(httptest.NewRequest("POST", "/", nil))
SNIPPETS
	return in, v.Err()
}

func main() {
	for _, values := range []url.Values{
		{"one": {"5"}, "ptr": {"7"}, "def": {"d"}, "plain": {"a,b", "", "c"}, "comma": {"1, 2", "3"}, "day": {"2024-01-05"}, "days": {"2024-01-01,2024-01-02"},
			"addr": {"192.0.2.1"}, "paddr": {"::1"}, "addrs": {"192.0.2.1", "192.0.2.2"}, "flag": {"true"}, "sum": {"12"}, "ip": {"192.0.2.9"}},
		{},
		{"one": {"x"}, "comma": {"1,2,3,4,5,6"}, "day": {"2024-13-01"}, "days": {"2024-01-01,x"}, "addr": {"zz"}, "addrs": {"192.0.2.1", "192.0.2.2", "zz"}, "plain": {"a", "b", "c", "d"}},
	} {
		in, err := bindForm(formData{Values: values})
		out, _ := json.Marshal(&in)
		fmt.Printf("%s", out)
		if fe, ok := fault.As(err); ok {
			for _, f := range fe.Fields() {
				fmt.Printf(" %s:%s", f.Field, f.Rule)
			}
		}
		fmt.Println()
	}
}
`

// TestBindFormSource: bind reads a query field and a form field with the same
// code, from the url.Values that its last argument names. The analysis of
// multipart forms passes "form.Values" there; the snippets it would get are
// compiled and run here.
func TestBindFormSource(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "f.go", "package f\n\nimport (\n\t\"math/big\"\n\t\"net\"\n\t\"net/netip\"\n\t\"time\"\n)\n\ntype F struct {"+formFields+"}\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := (&types.Config{Importer: importer.ForCompiler(fset, "source", nil)}).Check("example.com/f", fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatal(err)
	}
	st := pkg.Scope().Lookup("F").Type().Underlying().(*types.Struct)
	typeOf := func(name string) types.Type {
		for i := 0; i < st.NumFields(); i++ {
			if st.Field(i).Name() == name {
				return st.Field(i).Type()
			}
		}
		t.Fatalf("no field %s", name)
		return nil
	}
	rules := func(s string) []analyzer.ValidationRule {
		r, err := analyzer.ParseRules(s)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	fields := []*analyzer.InputField{
		{GoPath: "One", Param: "one"},
		{GoPath: "Ptr", Param: "ptr"},
		{GoPath: "Def", Param: "def", Default: "dflt"},
		{GoPath: "Plain", Param: "plain", Default: "x,y", Rules: rules("max=3")},
		{GoPath: "Comma", Param: "comma", Split: ",", Default: "4, 5", Rules: rules("max=5")},
		{GoPath: "Day", Param: "day", Date: true, Default: "2024-02-29"},
		{GoPath: "Days", Param: "days", Date: true, Split: ",", Rules: rules("len=2")},
		{GoPath: "Addr", Param: "addr", Text: true},
		{GoPath: "PAddr", Param: "paddr", Text: true},
		{GoPath: "Addrs", Param: "addrs", Text: true, Rules: rules("max=2")},
		{GoPath: "Flag", Param: "flag"},
		// Types that == cannot compare: required looks at them with reflect.
		{GoPath: "Sum", Param: "sum", Text: true, Rules: rules("required")},
		{GoPath: "IP", Param: "ip", Text: true, Rules: rules("required")},
	}
	emit := func(source, values string) (string, *imports) {
		im := newImports("example.com/notes")
		vg := &validation{im: im, rt: im.add(dovelaModule+"/rt", "rt")}
		var b strings.Builder
		for _, f := range fields {
			f.Source, f.Type = source, typeOf(f.GoPath)
			vg.bind(&b, f, values)
		}
		for _, f := range fields {
			if f.Text {
				vg.textValue(&b, f)
			}
		}
		if vg.err != nil {
			t.Fatal(vg.err)
		}
		return b.String(), im
	}
	form, im := emit(analyzer.InForm, "form.Values")
	for _, want := range []string{
		`if raw, ok := rt.Lookup(form.Values, "one"); ok {`,
		`rt.ParseString(v, "def", "dflt", &in.Def)`,
		`vals, n1 := rt.SplitValues(form.Values, "plain", "", 3)`,
		`vals, n1 = []string{"x,y"}, 1`,
		`vals, n1 := rt.SplitValues(form.Values, "comma", ",", 5)`,
		`vals, n1 = []string{"4", "5"}, 2`,
		`rt.ParseDate(v, "day", raw, &in.Day)`,
		`rt.ParseDate(v, "day", "2024-02-29", &in.Day)`,
		`vals, n1 := rt.SplitValues(form.Values, "days", ",", 2)`,
		`rt.LenItems(v, "days", n1, 2)`,
		`rt.ParseText(v, "addr", raw, &in.Addr)`,
		`vals, n1 := rt.SplitValues(form.Values, "addrs", "", 2)`,
		`rt.Required(v, "sum", !reflect.ValueOf(&in.Sum).Elem().IsZero())`,
		`rt.Required(v, "ip", !reflect.ValueOf(&in.IP).Elem().IsZero())`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("the binding of the form lacks %s:\n%s", want, form)
		}
	}
	if strings.Contains(form, "(q,") {
		t.Errorf("the binding of the form reads the query:\n%s", form)
	}
	// A query field is the same code, with q: every list but the plain one of
	// a basic type, which a query reads as it always has.
	query, _ := emit(analyzer.InQuery, "q")
	plain := "{\nvals := rt.Values(q, \"plain\")\nif len(vals) == 0 {\nvals = []string{\"x,y\"}\n}\nfor i, raw := range vals {\nvar x string\nif rt.ParseString(v, rt.Index(\"plain\", i), raw, &x) {\nin.Plain = append(in.Plain, x)\n}\n}\n}\n"
	if !strings.Contains(query, plain) {
		t.Fatalf("a plain query list is not bound as in v1.2.0:\n%s", query)
	}
	counted := strings.Index(form, "{\nvals, n1 := rt.SplitValues(form.Values, \"plain\"")
	end := strings.Index(form, "{\nvals, n1 := rt.SplitValues(form.Values, \"comma\"")
	if counted < 0 || end < counted {
		t.Fatalf("the binding of the form:\n%s", form)
	}
	if got := strings.ReplaceAll(form[:counted]+plain+form[end:], "form.Values", "q"); got != query {
		t.Errorf("a query field and a form field differ in more than the values:\n%s\n\n%s", query, form)
	}

	main := strings.NewReplacer("IMPORTS", im.block(), "FIELDS", formFields, "SNIPPETS", form).Replace(bindProgram)
	dir := testmod.Write(t, testmod.Files{"main.go": main})
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run: %v\n%s\n%s", err, out, main)
	}
	want := `{"One":5,"Ptr":7,"Def":"d","Plain":["a,b","c"],"Comma":[1,2,3],"Day":"2024-01-05T00:00:00Z","Days":["2024-01-01T00:00:00Z","2024-01-02T00:00:00Z"],"Addr":"192.0.2.1","PAddr":"::1","Addrs":["192.0.2.1","192.0.2.2"],"Flag":true,"Sum":12,"IP":"192.0.2.9"}
{"One":0,"Ptr":null,"Def":"dflt","Plain":["x,y"],"Comma":[4,5],"Day":"2024-02-29T00:00:00Z","Days":null,"Addr":"","PAddr":null,"Addrs":null,"Flag":false,"Sum":0,"IP":""} sum:required ip:required
{"One":0,"Ptr":null,"Def":"dflt","Plain":null,"Comma":null,"Day":"0001-01-01T00:00:00Z","Days":["2024-01-01T00:00:00Z"],"Addr":"","PAddr":null,"Addrs":null,"Flag":false,"Sum":0,"IP":""} one:type plain:max comma:max day:type days[1]:type addr:type addrs:max sum:required ip:required
`
	if string(out) != want {
		t.Errorf("the bound forms:\n got %s\nwant %s", out, want)
	}
}
