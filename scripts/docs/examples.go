//go:build ignore

// Command examples compiles the Go blocks of the READMEs and docs/ (in both
// languages: README.es.md and docs/es/ are checked too), so that an
// example that names something Dovela does not have fails here instead of in
// the editor of whoever copies it. CI runs it, from the root of the repository:
//
//	go run scripts/docs/examples.go
//
// It writes each block to a package of a temporary module that uses this
// checkout, type-checks them all, and reports what is wrong at its line of the
// document. A block is compiled as it is written, except that:
//
//   - "..." and "…", alone on a line or between braces, stand for code left out;
//     a function may lack its return if a comment that starts with them says why;
//   - the packages it uses without importing them are imported (see packageOf),
//     and the usual variables of the docs (ctx, svc, tel…) exist (see given);
//   - unused variables and imports, and a last brace left out, are accepted.
//
// What else an example takes from the application around it is declared in
// context.txtar, next to this file. An example that needs nothing more works
// without an entry there.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/txtar"
)

const (
	dovela      = "github.com/LautaroTiamat/dovela"
	app         = "example.com/app"
	contextFile = "scripts/docs/context.txtar"
)

// packageOf is the import path of the packages the examples use without
// importing them, by name. Those of example.com/app are in context.txtar.
var packageOf = map[string]string{}

func init() {
	for _, p := range []string{
		"bytes", "context", "database/sql", "encoding/csv", "encoding/json", "errors", "fmt", "iter", "log", "log/slog", "net/http", "net/netip", "slices", "strconv", "strings", "testing", "time",
		"gorm.io/gorm",
		dovela, dovela + "/etag", dovela + "/fault", dovela + "/live", dovela + "/messaging", dovela + "/page", dovela + "/rt", dovela + "/schedule",
		dovela + "/contrib/gormdovela", dovela + "/contrib/gormdovela/postgres", dovela + "/contrib/gormdovela/sqlserver",
		dovela + "/contrib/grpcdovela", dovela + "/contrib/kafkadovela", dovela + "/contrib/oidcdovela", dovela + "/contrib/oteldovela",
		dovela + "/contrib/rabbitdovela", dovela + "/contrib/redisdovela", dovela + "/contrib/redisdovela/streams",
		dovela + "/contrib/sqldovela", dovela + "/contrib/sqldovela/outbox", dovela + "/contrib/sqldovela/queue", dovela + "/contrib/sqldovela/tasks",
		dovela + "/contrib/wsdovela",
		app + "/app", app + "/domain", app + "/given", app + "/ports", app + "/queries", app + "/repo", app + "/dovelagen",
	} {
		packageOf[path.Base(p)] = p
	}
	packageOf["redis"] = "github.com/redis/go-redis/v9"
}

// given are the variables every example may use: the one called x is X of
// example.com/app/given, in context.txtar.
var given = []string{"ctx", "hub", "routes", "srv", "store", "svc", "tel"}

// block is a Go block of a document.
type block struct {
	file string
	line int // of its first line of code
	code string
}

func (b block) String() string { return fmt.Sprintf("%s:%d", b.file, b.line) }

// setting is what context.txtar adds to an example.
type setting struct {
	name    string // of its section
	line    int
	decls   string
	returns string // the results of the function around its statements
	wrap    string // the code around it, with @ in its place
	used    bool
}

func main() {
	problems, n, err := check()
	if err != nil {
		fmt.Fprintln(os.Stderr, "examples:", err)
		os.Exit(2)
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Println(p)
		}
		fmt.Printf("\nexamples: %d problems in the Go blocks of the docs. Fix the document or, if the example\n"+
			"takes something from the application around it, declare it in %s.\n", len(problems), contextFile)
		os.Exit(1)
	}
	fmt.Printf("examples: the %d Go blocks of the docs compile\n", n)
}

func check() (problems []string, n int, err error) {
	root, err := os.Getwd()
	if err != nil {
		return nil, 0, err
	}
	blocks, err := readBlocks()
	if err != nil {
		return nil, 0, fmt.Errorf("run it from the root of the repository: %w", err)
	}
	settings, files, err := readContext()
	if err != nil {
		return nil, 0, err
	}
	dir, err := os.MkdirTemp("", "dovela-docs-")
	if err != nil {
		return nil, 0, err
	}
	defer os.RemoveAll(dir)

	for i, b := range blocks {
		s, err := settingOf(b, blocks, settings)
		if err != nil {
			return nil, 0, err
		}
		src, err := source(b, s)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		files[fmt.Sprintf("examples/%d/example.go", i)] = src
	}
	for _, s := range settings {
		if !s.used {
			problems = append(problems, fmt.Sprintf("%s:%d: no example contains the text of this section: %s", contextFile, s.line, s.name))
		}
	}
	if files["go.mod"], err = module(root); err != nil {
		return nil, 0, err
	}
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, 0, err
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return nil, 0, err
		}
	}
	env := append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	// With -e, a package that does not exist is reported at its example.
	tidy := exec.Command("go", "mod", "tidy", "-e")
	tidy.Dir, tidy.Env = dir, env
	if out, err := tidy.CombinedOutput(); err != nil {
		return nil, 0, fmt.Errorf("go mod tidy: %w\n%s", err, out)
	}
	found, err := typeCheck(dir, env, blocks)
	return append(problems, found...), len(blocks), err
}

// readBlocks returns the Go blocks of the READMEs, docs/*.md and docs/es/*.md.
func readBlocks() ([]block, error) {
	docs, err := filepath.Glob("docs/*.md")
	if err != nil {
		return nil, err
	}
	es, err := filepath.Glob("docs/es/*.md")
	if err != nil {
		return nil, err
	}
	var out []block
	for _, f := range append(append([]string{"README.md", "README.es.md"}, docs...), es...) {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var b *block
		for i, l := range strings.Split(string(data), "\n") {
			switch fence := strings.TrimSpace(l); {
			case b == nil && (fence == "```go" || strings.HasPrefix(fence, "```go ")):
				b = &block{file: filepath.ToSlash(f), line: i + 2}
			case b != nil && fence == "```":
				out = append(out, *b)
				b = nil
			case b != nil:
				b.code += l + "\n"
			}
		}
		if b != nil {
			return nil, fmt.Errorf("%s: the Go block is not closed", b)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("there are no Go blocks in README.md and docs")
	}
	return out, nil
}

// readContext returns the sections of context.txtar: what it adds to examples,
// and the files of example.com/app.
func readContext() ([]*setting, map[string]string, error) {
	data, err := os.ReadFile(filepath.FromSlash(contextFile))
	if err != nil {
		return nil, nil, err
	}
	var settings []*setting
	files := map[string]string{}
	line := 1 + bytes.Count(txtar.Parse(data).Comment, []byte("\n"))
	for _, f := range txtar.Parse(data).Files {
		text := string(f.Data)
		if strings.HasSuffix(f.Name, ".go") {
			files[f.Name] = fmt.Sprintf("//line %s:%d\n%s", contextFile, line+1, text)
		} else {
			s := &setting{name: f.Name, line: line, decls: text}
			for l := range strings.SplitSeq(text, "\n") {
				if v, ok := strings.CutPrefix(l, "//returns "); ok {
					s.returns = v
				}
				if v, ok := strings.CutPrefix(l, "//wrap "); ok {
					s.wrap = v
				}
			}
			settings = append(settings, s)
		}
		line += 1 + strings.Count(text, "\n")
	}
	return settings, files, nil
}

// settingOf returns what context.txtar adds to b, or nil. A section is called
// "<document>: <text>": the text is in that block of the document and in no
// other, so that it still finds it when blocks are added or moved. The section
// of an English document also serves its Spanish version, whose code is the
// same (only its comments are translated).
func settingOf(b block, blocks []block, settings []*setting) (*setting, error) {
	var found *setting
	for _, s := range settings {
		file, text, _ := strings.Cut(s.name, ": ")
		if file != english(b.file) || !strings.Contains(b.code, text) {
			continue
		}
		for _, o := range blocks {
			if o != b && o.file == b.file && strings.Contains(o.code, text) {
				return nil, fmt.Errorf("%s:%d: the text of this section is in two examples, %s and %s", contextFile, s.line, b, o)
			}
		}
		if found != nil {
			return nil, fmt.Errorf("%s:%d: %s already has the section of line %d", contextFile, s.line, b, found.line)
		}
		found, s.used = s, true
	}
	return found, nil
}

// english returns the English document of a Spanish one, and any other
// document as it is.
func english(file string) string {
	if file == "README.es.md" {
		return "README.md"
	}
	if rest, ok := strings.CutPrefix(file, "docs/es/"); ok {
		return "docs/" + rest
	}
	return file
}

var (
	leftOutBraces = regexp.MustCompile(`\{ ?(?:\.\.\.|…) ?\}`)
	leftOutLine   = regexp.MustCompile(`(?m)^(\s*)(?:\.\.\.|…)[ \t]*$`)
	leftOutNote   = regexp.MustCompile(`(?m)^\s+// (?:\.\.\.|…)`)
	importGroup   = regexp.MustCompile(`(?ms)^import \((.*?)^\)$`)
	importOne     = regexp.MustCompile(`(?m)^import ((?:\S+ )?"[^"]+")$`)
	returnError   = regexp.MustCompile(`(?m)^\s*return err$`)
	returnServer  = regexp.MustCompile(`(?m)^\s*return (?:nil, err|dovelagen\.New\(.*)$`)
)

// source returns the file of an example.
func source(b block, s *setting) (string, error) {
	if s == nil {
		s = &setting{}
	}
	code := leftOutBraces.ReplaceAllString(b.code, "{ panic(0) }")
	code = leftOutLine.ReplaceAllString(code, "${1}panic(0)")
	// The imports move to the top; their lines stay, empty.
	var imports string
	code = importGroup.ReplaceAllStringFunc(code, func(m string) string {
		imports += importGroup.FindStringSubmatch(m)[1] + "\n"
		return strings.Repeat("\n", strings.Count(m, "\n"))
	})
	code = importOne.ReplaceAllStringFunc(code, func(m string) string {
		imports += importOne.FindStringSubmatch(m)[1] + "\n"
		return ""
	})
	if s.wrap != "" {
		before, after, _ := strings.Cut(s.wrap, "@")
		code = before + code + after
	}
	body, err := arrange(b, s, code)
	if err != nil {
		return "", err
	}
	if s.decls != "" {
		body = fmt.Sprintf("//line %s:%d\n%s\n", contextFile, s.line+1, s.decls) + body
	}
	more, err := missing(imports, body)
	if err != nil {
		return "", fmt.Errorf("%s: %w", b, err)
	}
	return "package example\n\nimport (\n" + imports + ")\n" + more + body, nil
}

// arrange puts the statements of an example in a function. An example holds
// declarations, statements, or declarations and then statements.
func arrange(b block, s *setting, code string) (string, error) {
	returns := s.returns
	if returns == "" {
		switch {
		case returnServer.MatchString(code):
			returns = "(*dovela.Server, error)"
		case returnError.MatchString(code):
			returns = "error"
		}
	}
	lines := strings.SplitAfter(code, "\n")
	var problem error
	farthest := -1
	for _, end := range []string{"", "}\n"} {
		for cut := len(lines); cut >= 0; cut-- {
			if cut < len(lines) && cut > 0 && !startsStatement(lines[cut]) {
				continue
			}
			top, rest := strings.Join(lines[:cut], ""), strings.Join(lines[cut:], "")
			var out string
			if strings.TrimSpace(rest) == "" {
				out = fmt.Sprintf("//line %s:%d\n%s%s\n", b.file, b.line, numbered(top), end)
			} else {
				out = fmt.Sprintf("//line %s:%d\n%s\nfunc _() %s {\n//line %s:%d\n%s%s\npanic(0)\n}\n",
					b.file, b.line, top, returns, b.file, b.line+cut, rest, end)
			}
			fset := token.NewFileSet()
			_, err := parser.ParseFile(fset, "example.go", "package example\n"+out, 0)
			if err == nil {
				return out, nil
			}
			// The attempt that understood the most explains it best.
			if end == "" {
				if l := errorLine(err); l >= farthest {
					farthest, problem = l, err
				}
			}
		}
	}
	return "", problem
}

// errorLine is the line of the first syntax error of err.
func errorLine(err error) int {
	if p, ok := err.(interface{ Unwrap() []error }); ok && len(p.Unwrap()) > 0 {
		err = p.Unwrap()[0]
	}
	var line int
	if _, rest, ok := strings.Cut(err.Error(), ".md:"); ok {
		fmt.Sscanf(rest, "%d", &line)
	}
	return line
}

// startsStatement tells whether the statements of an example may begin at l.
func startsStatement(l string) bool {
	return l != "" && !strings.ContainsAny(l[:1], " \t\r\n})")
}

var signature = regexp.MustCompile(`(?m)^(func \(\w+ \S+\) \w+)(\(.*)$`)

// numbered makes the names of a list of signatures without bodies different,
// as the list of the shapes a handler may have.
func numbered(code string) string {
	f, err := parser.ParseFile(token.NewFileSet(), "", "package example\n"+code, 0)
	if err != nil || len(f.Decls) < 2 {
		return code
	}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); !ok || fn.Body != nil {
			return code
		}
	}
	n := 0
	return signature.ReplaceAllStringFunc(code, func(m string) string {
		n++
		p := signature.FindStringSubmatch(m)
		return fmt.Sprintf("%s%d%s", p[1], n, p[2])
	})
}

// missing returns the imports and the given variables that body uses and does
// not declare.
func missing(imports, body string) (string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "example.go", "package example\nimport (\n"+imports+")\n"+body, parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	declared := map[string]bool{}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				declared[d.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.ImportSpec:
					name := path.Base(strings.Trim(s.Path.Value, `"`))
					if s.Name != nil {
						name = s.Name.Name
					}
					declared[name] = true
				case *ast.TypeSpec:
					declared[s.Name.Name] = true
				case *ast.ValueSpec:
					for _, n := range s.Names {
						declared[n.Name] = true
					}
				}
			}
		}
	}
	var packages, vars []string
	var visit func(ast.Node) bool
	visit = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok && ast.IsExported(n.Sel.Name) && packageOf[x.Name] != "" && !declared[x.Name] {
				declared[x.Name] = true
				packages = append(packages, x.Name)
			}
			ast.Inspect(n.X, visit)
			return false
		case *ast.Ident:
			if slices.Contains(given, n.Name) && !declared[n.Name] {
				declared[n.Name] = true
				vars = append(vars, n.Name)
			}
		}
		return true
	}
	ast.Inspect(f, visit)
	var out strings.Builder
	for _, p := range packages {
		fmt.Fprintf(&out, "import %s %q\n", p, packageOf[p])
	}
	if len(vars) > 0 {
		fmt.Fprintf(&out, "import given %q\n", app+"/given")
	}
	for _, v := range vars {
		fmt.Fprintf(&out, "var %s = given.%s%s\n", v, strings.ToUpper(v[:1]), v[1:])
	}
	return out.String(), nil
}

// module returns a go.mod that uses the modules of this checkout.
func module(root string) (string, error) {
	mods := []string{"go.mod", "messaging/go.mod"}
	contrib, err := filepath.Glob("contrib/*/go.mod")
	if err != nil {
		return "", err
	}
	out := new(modfile.File)
	if err := out.AddModuleStmt(app); err != nil {
		return "", err
	}
	for i, p := range append(mods, contrib...) {
		data, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		f, err := modfile.Parse(p, data, nil)
		if err != nil {
			return "", err
		}
		if i == 0 {
			if err := out.AddGoStmt(f.Go.Version); err != nil {
				return "", err
			}
		}
		if err := out.AddRequire(f.Module.Mod.Path, "v0.0.0"); err != nil {
			return "", err
		}
		if err := out.AddReplace(f.Module.Mod.Path, "", filepath.ToSlash(filepath.Join(root, filepath.Dir(p))), ""); err != nil {
			return "", err
		}
		// The versions this repository is tested with.
		for _, r := range f.Require {
			if !strings.HasPrefix(r.Mod.Path+"/", dovela+"/") {
				out.AddNewRequire(r.Mod.Path, r.Mod.Version, r.Indirect)
			}
		}
	}
	data, err := out.Format()
	return string(data), err
}

// typeCheck returns what is wrong with the packages of dir.
func typeCheck(dir string, env []string, blocks []block) ([]string, error) {
	pkgs, err := packages.Load(&packages.Config{
		Dir: dir, Env: env,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedTypesSizes,
	}, "./...")
	if err != nil {
		return nil, err
	}
	var out []string
	checked := 0
	for _, p := range pkgs {
		if p.Types != nil && len(p.Syntax) > 0 {
			checked++
		}
		var b *block // of this package, if it is an example
		if n, err := strconv.Atoi(path.Base(p.PkgPath)); err == nil && n < len(blocks) {
			b = &blocks[n]
		}
		for _, e := range p.TypeErrors {
			// A soft one is an unused variable or import.
			if e.Soft || b != nil && e.Msg == "missing return" && leftOutNote.MatchString(b.code) {
				continue
			}
			at := e.Fset.Position(e.Pos)
			where := fmt.Sprintf("%s:%d", documentPath(at.Filename), at.Line)
			if b != nil && filepath.Base(at.Filename) == "example.go" {
				where = b.String() // one of the imports, which are out of their place
			}
			out = append(out, where+": "+e.Msg)
		}
		for _, e := range p.Errors {
			// The others are what go build says of the same package, with the
			// unused variables.
			if e.Kind == packages.ParseError || len(p.Syntax) == 0 {
				out = append(out, e.Error())
			}
		}
	}
	if checked == 0 && len(out) == 0 {
		return nil, errors.New("nothing was checked")
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// documentPath undoes what the parser does with the relative path of a //line
// comment: it joins it to the directory of the file.
func documentPath(p string) string {
	p = filepath.ToSlash(p)
	for _, root := range []string{"/docs/", "/README.md", "/README.es.md", "/" + path.Dir(contextFile) + "/"} {
		if i := strings.LastIndex(p, root); i >= 0 {
			return p[i+1:]
		}
	}
	return p
}
