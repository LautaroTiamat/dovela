package codegen_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// kindTypes are the types of the parameters of TestParametersReadWhatTheyDocument.
const kindTypes = `
// Level is a number with UnmarshalText, read as a number.
type Level int

// UnmarshalText is not called for a parameter.
func (l *Level) UnmarshalText(b []byte) error { return nil }

// Word is a string.
type Word string

// Octet is a byte.
type Octet byte

// Moment is another name of time.Time.
type Moment = time.Time

// Code is four letters.
type Code [4]byte

// UnmarshalText reads it.
func (c *Code) UnmarshalText(b []byte) error { return nil }

// Stamp is a moment that reads what time.Time reads.
type Stamp struct{ time.Time }

// Labels is a set, with a value receiver.
type Labels map[string]bool

// UnmarshalText reads it.
func (l Labels) UnmarshalText(b []byte) error { return nil }

// Flag is a boolean that writes itself as text.
type Flag bool

// MarshalText writes it.
func (f Flag) MarshalText() ([]byte, error) { return []byte("on"), nil }

// Name is a string that writes itself as text.
type Name string

// MarshalText writes it.
func (n Name) MarshalText() ([]byte, error) { return []byte(n), nil }

// Box is generic.
type Box[T any] struct{ V T }

// UnmarshalText reads it.
func (b *Box[T]) UnmarshalText(text []byte) error { return nil }
`

// parserSchema is what each parser of rt reads, as the documents say it: the
// type of the schema and, where the parser decides it, the format.
var parserSchema = map[string]struct {
	typ    string
	format string // "*" is any format
}{
	"ParseBool":   {"boolean", ""},
	"ParseInt":    {"integer", "*"},
	"ParseUint":   {"integer", "*"},
	"ParseFloat":  {"number", "*"},
	"ParseString": {"string", ""},
	"ParseTime":   {"string", "date-time"},
	"ParseDate":   {"string", "date"},
	"ParseText":   {"string", "*"},
}

// TestParametersReadWhatTheyDocument walks every kind of type that a parameter
// can have through each source and each form of list, and compares the two
// things that are built from it apart: the schema in the manifest and in the
// OpenAPI document, and the generated code that reads the value. A list in the
// documents is read as a list, with style and explode in OpenAPI, and each
// value is read by the parser of its documented type.
//
// Two cases have never agreed, and the parameters that v1.2.0 accepts keep
// them as they are. A repeated query parameter of a slice of bytes is
// documented as one base64 string and read as a list of numbers. A type based
// on a number or a boolean that encodes itself, such as slog.Level, is
// documented as a string and read as the number (json.Number, the other way
// round). The forms of lists that came with v1.3.0 refuse both kinds of type
// (TestListParameters in the analyzer), and this test pins what the old forms
// say, so that the next form of parameter meets it.
func TestParametersReadWhatTheyDocument(t *testing.T) {
	t.Parallel()
	scalars := []string{
		"bool", "string", "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "float32", "float64", "rune", "byte",
		"Level", "Word", "Octet", "Name", "time.Time", "Moment", "time.Duration",
		"Code", "Stamp", "Labels", "Box[int]", "netip.Addr", "net.IP", "big.Int",
		"slog.Level", "Flag", "json.Number",
	}
	text := map[string]bool{"Code": true, "Stamp": true, "Labels": true, "Box[int]": true, "netip.Addr": true, "net.IP": true, "big.Int": true}
	times := map[string]bool{"time.Time": true, "Moment": true}
	bytes := map[string]bool{"uint8": true, "byte": true, "Octet": true}
	// What the documents say of a type that they do not describe as it is
	// read, and the parser that reads it.
	apart := map[string][2]string{"slog.Level": {"string", "ParseInt"}, "Flag": {"string", "ParseBool"}, "json.Number": {"number", "ParseString"}}
	type row struct {
		in, typ, tag, rules string
		frozen              bool // a slice of bytes, as v1.2.0 has it
	}
	var rows []row
	for _, s := range scalars {
		rows = append(rows,
			row{in: "query", typ: s}, row{in: "query", typ: "*" + s},
			row{in: "header", typ: s}, row{in: "header", typ: "*" + s},
			row{in: "cookie", typ: s}, row{in: "cookie", typ: "*" + s},
		)
		// Lists: repeated, with a comma, and in a header.
		bound := ""
		if text[s] {
			bound = "max=3"
		}
		rows = append(rows, row{in: "query", typ: "[]" + s, rules: bound, frozen: bytes[s]})
		if _, refused := apart[s]; !bytes[s] && !refused {
			rows = append(rows, row{in: "query", typ: "[]" + s, tag: ",comma", rules: "max=3"}, row{in: "header", typ: "[]" + s, rules: "len=2"})
		}
		if times[s] {
			rows = append(rows,
				row{in: "query", typ: s, tag: ",date"}, row{in: "query", typ: "*" + s, tag: ",date"}, row{in: "cookie", typ: s, tag: ",date"},
				row{in: "query", typ: "[]" + s, tag: ",date"}, row{in: "query", typ: "[]" + s, tag: ",comma,date", rules: "max=3"},
			)
		}
	}
	// The path takes no pointer and no list: one field for each parameter of
	// the route.
	path := []row{{in: "path", typ: "int64"}, {in: "path", typ: "Word"}, {in: "path", typ: "time.Time"}, {in: "path", typ: "time.Time", tag: ",date"},
		{in: "path", typ: "Code"}, {in: "path", typ: "uint8"}, {in: "path", typ: "float64"}, {in: "path", typ: "bool"}}
	rows = append(rows, path...)

	var fields strings.Builder
	route := "/kinds"
	for i, r := range rows {
		name := fmt.Sprintf("p%d", i)
		if r.in == "header" {
			name = fmt.Sprintf("X-P%d", i)
		}
		if r.in == "path" {
			route += "/{" + name + "}"
		}
		tag := fmt.Sprintf("%s:\"%s%s\"", r.in, name, r.tag)
		if r.rules != "" {
			tag += fmt.Sprintf(" validate:%q", r.rules)
		}
		fmt.Fprintf(&fields, "\t// F%d is documented.\n\tF%d %s `%s`\n", i, i, r.typ, tag)
	}
	f := testmod.Base()
	f["internal/rest/kinds.go"] = "package rest\n\nimport (\n\t\"context\"\n\t\"encoding/json\"\n\t\"log/slog\"\n\t\"math/big\"\n\t\"net\"\n\t\"net/netip\"\n\t\"time\"\n)\n\nvar (\n\t_ json.Number\n\t_ slog.Level\n\t_ big.Int\n\t_ net.IP\n\t_ netip.Addr\n)\n" +
		kindTypes + "\n// KindsInput has a parameter of every kind.\ntype KindsInput struct {\n" + fields.String() + "}\n\n" +
		"// Kinds reads them.\n//\n//dovela:route GET " + route + "\nfunc (h *NoteHandler) Kinds(ctx context.Context, in KindsInput) error { return nil }\n"
	dir := testmod.Write(t, f)
	res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range res.Diagnostics {
		// DOV703 warns about cookies; nothing else is expected.
		if d.Severity == analyzer.Error || d.Rule != "DOV703" {
			t.Fatalf("unexpected: %s", d)
		}
	}
	out, err := codegen.Generate(res)
	if err != nil {
		t.Fatal(err)
	}
	var routes string
	var spec []byte
	for _, file := range out.Files {
		switch file.Name {
		case codegen.RoutesFile:
			routes = string(file.Data)
		case codegen.OpenAPIFile:
			spec = file.Data
		}
	}
	var ep *model.Endpoint
	for i := range res.Manifest.Endpoints {
		if res.Manifest.Endpoints[i].Path == route {
			ep = &res.Manifest.Endpoints[i]
		}
	}
	if ep == nil || len(ep.Params) != len(rows) {
		t.Fatalf("the endpoint has not the %d parameters: %+v", len(rows), ep)
	}
	parser := regexp.MustCompile(`rt\.(Parse\w+)\(v, `)
	for i, r := range rows {
		p := ep.Params[i]
		what := fmt.Sprintf("%s %s %s%s", r.in, p.Name, r.typ, r.tag)
		if p.In != r.in || p.Field != fmt.Sprintf("F%d", i) {
			t.Fatalf("%s: parameter %d is %+v", what, i, p)
		}
		// The generated code of the field: the lines that name its
		// parameter, where its parser is called.
		quoted := `"` + p.Name + `"`
		var calls []string
		list := false
		for _, line := range strings.Split(routes, "\n") {
			if !strings.Contains(line, quoted) {
				continue
			}
			if strings.Contains(line, "rt.Index("+quoted+", i)") {
				list = true
			}
			if m := parser.FindStringSubmatch(line); m != nil {
				calls = append(calls, m[1])
			}
		}
		if len(calls) == 0 {
			t.Errorf("%s: no parser is called in the generated code", what)
			continue
		}
		for _, c := range calls[1:] {
			if c != calls[0] {
				t.Errorf("%s: two parsers, %v", what, calls)
			}
		}
		read := parserSchema[calls[0]]
		schema := p.Schema
		if r.frozen {
			// As v1.2.0: one base64 string in the documents, a list of
			// numbers in the code.
			if schema.Type != "string" || schema.Format != "byte" || !list || calls[0] != "ParseUint" {
				t.Errorf("%s: schema %s %s, list %v, parser %s; v1.2.0 has a base64 string read as a list of numbers", what, schema.Type, schema.Format, list, calls[0])
			}
			continue
		}
		if (schema.Type == "array") != list {
			t.Errorf("%s: the schema has the type %q, and the code reads a list: %v", what, schema.Type, list)
			continue
		}
		if list != strings.HasPrefix(r.typ, "[]") {
			t.Errorf("%s: read as a list: %v", what, list)
		}
		if list {
			if schema.Items == nil {
				t.Errorf("%s: a list without items", what)
				continue
			}
			schema = *schema.Items
		}
		if schema.Ref != "" {
			t.Errorf("%s: the schema is the component %s, which a parameter never is", what, schema.Ref)
			continue
		}
		if pin, ok := apart[strings.TrimLeft(r.typ, "*[]")]; ok {
			// As v1.2.0, in the forms that v1.2.0 has.
			if schema.Type != pin[0] || calls[0] != pin[1] || r.tag != "" {
				t.Errorf("%s: documented as %s, read with rt.%s; v1.2.0 has %s and rt.%s", what, schema.Type, calls[0], pin[0], pin[1])
			}
		} else if schema.Type != read.typ || read.format != "*" && schema.Format != read.format {
			t.Errorf("%s: documented as %s %q, read with rt.%s (%s %q)", what, schema.Type, schema.Format, calls[0], read.typ, read.format)
		}
		// A pointer is the one thing that makes a parameter nullable, for
		// every kind of type.
		if p.Schema.Nullable != strings.HasPrefix(r.typ, "*") {
			t.Errorf("%s: nullable is %v", what, p.Schema.Nullable)
		}
		// A list that may arrive in one value says so; no other parameter does.
		if want := map[bool]string{true: ","}[strings.Contains(r.tag, "comma")]; p.Separator != want {
			t.Errorf("%s: separator %q, want %q", what, p.Separator, want)
		}
	}
	// OpenAPI: a list has a style, and nothing else has.
	for i, r := range rows {
		p := ep.Params[i]
		at := strings.Index(string(spec), `"name": "`+p.Name+`"`)
		if at < 0 {
			t.Errorf("%s is not in the OpenAPI document", p.Name)
			continue
		}
		// The object of the parameter runs to the next one.
		rest := string(spec[at:])
		if end := strings.Index(rest[1:], `"name": "`); end >= 0 {
			rest = rest[:end+1]
		}
		list := strings.HasPrefix(r.typ, "[]") && !r.frozen
		style := ""
		switch {
		case list && r.in == "header":
			style = `"style": "simple"`
		case list:
			style = `"style": "form"`
		}
		if got := strings.Contains(rest, `"style"`); got != (style != "") || style != "" && !strings.Contains(rest, style) {
			t.Errorf("%s %s %s%s: style in OpenAPI, want %q:\n%s", r.in, p.Name, r.typ, r.tag, style, rest)
		}
		if list {
			explode := `"explode": true`
			if r.in == "header" || strings.Contains(r.tag, "comma") {
				explode = `"explode": false`
			}
			if !strings.Contains(rest, explode) || !strings.Contains(rest, `"type": "array"`) {
				t.Errorf("%s %s %s%s: want %s and an array:\n%s", r.in, p.Name, r.typ, r.tag, explode, rest)
			}
		}
	}
	// The generated package compiles with all of them.
	if testing.Short() {
		return
	}
	if _, err := exec.LookPath("go"); err != nil {
		return
	}
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	goRun(t, dir, "vet", "./...")
}

// oddPackages are packages of an application named like predeclared
// identifiers of Go.
var oddPackages = map[string]string{
	"internal/make/make.go":   "// Package make has a type.\npackage make\n\n// ID is four letters.\ntype ID [4]byte\n\n// UnmarshalText reads it.\nfunc (c *ID) UnmarshalText(b []byte) error { copy(c[:], b); return nil }\n",
	"internal/cap/cap.go":     "// Package cap has a type.\npackage cap\n\n// ID is four letters.\ntype ID [4]byte\n\n// UnmarshalText reads it.\nfunc (c *ID) UnmarshalText(b []byte) error { copy(c[:], b); return nil }\n",
	"internal/int64/int64.go": "// Package int64 has a type.\npackage int64\n\n// Level is a number.\ntype Level int\n",
}

const oddInput = `package rest

import (
	"context"

	"example.com/notes/internal/cap"
	lvl "example.com/notes/internal/int64"
	"example.com/notes/internal/make"
)

// OddInput has types of packages named like predeclared identifiers.
type OddInput struct {
	// IDs are counted, so their list is made with the builtin make.
	IDs []make.ID ~query:"ids" validate:"max=3"~
	// One is of a package whose name the generated code does not use.
	One *cap.ID ~query:"one"~
	// Levels are of a package named like the type of Page.
	Levels []lvl.Level ~query:"level"~
	// Page makes the generated code name int64.
	Page *int64 ~query:"page"~
}

// OddOutput is what Odd read.
type OddOutput struct {
	// N is the number of IDs.
	N int ~json:"n"~
	// Levels of it.
	Levels []lvl.Level ~json:"levels"~
	// Page of it.
	Page *int64 ~json:"page"~
}

// Odd reads them.
//
//dovela:route GET /odd
func (h *NoteHandler) Odd(ctx context.Context, in OddInput) (OddOutput, error) {
	return OddOutput{N: len(in.IDs), Levels: in.Levels, Page: in.Page}, nil
}
`

// TestPackagesNamedLikeBuiltins: a package of the application may be named
// make or int64. In a generated file that also uses the predeclared identifier
// of that name, the package gets another name, so that the file compiles. In a
// file that does not use it the package keeps its name, as it always has: no
// generated code that builds is renamed.
func TestPackagesNamedLikeBuiltins(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	f := testmod.Base()
	for name, src := range oddPackages {
		f[name] = src
	}
	f["internal/rest/odd.go"] = tick(oddInput)
	withRequests(f,
		`{"GET", "/odd?ids=abcd&ids=efgh&one=wxyz&level=3&level=4&page=7", "", "200"}`,
		`{"GET", "/odd?ids=a&ids=b&ids=c&ids=d", "", "400 ids"}`,
		`{"GET", "/odd?level=x&page=y", "", "400 level[0] page"}`,
	)
	dir := testmod.Write(t, f)
	out := generate(t, dir)
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(out.Dir, codegen.RoutesFile))
	if err != nil {
		t.Fatal(err)
	}
	routes := string(data)
	for _, want := range []string{
		// Renamed: the file uses make and int64.
		"\tint642 \"example.com/notes/internal/int64\"\n",
		"\tmake2 \"example.com/notes/internal/make\"\n",
		"in.IDs = make([]make2.ID, 0, n1)",
		"var x int642.Level",
		"var x int64\n",
		// Not renamed: the file does not use cap.
		"\t\"example.com/notes/internal/cap\"\n",
	} {
		if !strings.Contains(routes, want) {
			t.Errorf("the routes lack %q:\n%s", want, routes)
		}
	}
	goRun(t, dir, "vet", "./...")
	goRun(t, dir, "test", "-count=1", "./internal/e2e")
}
