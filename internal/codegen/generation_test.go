package codegen_test

import (
	"bufio"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
	"github.com/LautaroTiamat/dovela/rt"
)

var record = flag.Bool("record", false, "record the Dovela API that generated code uses in testdata/generated_api.txt")

// TestGenerationChecks builds generated code that claims a generation outside
// the runtime's range, both ways, and expects the build to stop on the
// generation check rather than anywhere else.
func TestGenerationChecks(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a generated module")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	base := testmod.Base()
	base["internal/e2e/e2e_test.go"] = e2eTest
	dir := testmod.Write(t, base)
	out := generate(t, dir)
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(out.Dir, "zz_dovela_app.go")
	src, err := os.ReadFile(app)
	if err != nil {
		t.Fatal(err)
	}
	g := strconv.Itoa(rt.Generation)
	tooOld := "rt.EnforceGeneration(" + g + " - rt.MinGeneration)"
	tooNew := "rt.EnforceGeneration(rt.Generation - " + g + ")"
	for _, want := range []string{tooOld, tooNew} {
		if !strings.Contains(string(src), want) {
			t.Fatalf("the generated code lacks %s:\n%s", want, src)
		}
	}
	build := func() (string, error) {
		cmd := exec.Command(gobin, "build", "./...")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
		b, err := cmd.CombinedOutput()
		return string(b), err
	}
	if b, err := build(); err != nil {
		t.Fatalf("the generated code does not build: %v\n%s", err, b)
	}
	// Code of the generation before this one, with its manifest, is what an
	// application has right after it upgrades the runtime and before it
	// generates again. It builds, and it answers as it did: the manifest
	// declares nothing of what this generation added, so every route gets the
	// settings of the server.
	if rt.MinGeneration >= rt.Generation {
		t.Fatal("no earlier generation is supported: this test would prove nothing")
	}
	earlier := strconv.Itoa(rt.Generation - 1)
	kept := strings.Replace(string(src), tooOld, "rt.EnforceGeneration("+earlier+" - rt.MinGeneration)", 1)
	kept = strings.Replace(kept, tooNew, "rt.EnforceGeneration(rt.Generation - "+earlier+")", 1)
	if strings.Contains(kept, tooOld) || strings.Contains(kept, tooNew) {
		t.Fatal("the generation checks were not rewritten")
	}
	if err := os.WriteFile(app, []byte(kept), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(out.Dir, "dovela.manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(manifest), "\"limits\"") {
		t.Fatalf("the manifest of an application without limits declares them:\n%s", manifest)
	}
	if b, err := build(); err != nil {
		t.Fatalf("code of generation %s does not build: %v\n%s", earlier, err, b)
	}
	run := exec.Command(gobin, "test", "-count=1", "./...")
	run.Dir = dir
	run.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if b, err := run.CombinedOutput(); err != nil {
		t.Fatalf("code of generation %s does not answer as before: %v\n%s", earlier, err, b)
	}
	for name, c := range map[string]struct{ old, new, comment string }{
		"code newer than the runtime": {tooNew, "rt.EnforceGeneration(rt.Generation - " + strconv.Itoa(rt.Generation+1) + ")", "upgrade Dovela"},
		"code older than the runtime": {tooOld, "rt.EnforceGeneration(" + strconv.Itoa(rt.MinGeneration-1) + " - rt.MinGeneration)", "regenerate it"},
	} {
		if err := os.WriteFile(app, []byte(strings.Replace(string(src), c.old, c.new, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		b, err := build()
		if err == nil {
			t.Fatalf("%s: the build passed", name)
		}
		// The error names the line of the check, whose comment says what to do.
		line := 0
		for i, l := range strings.Split(strings.Replace(string(src), c.old, c.new, 1), "\n") {
			if strings.Contains(l, c.new) {
				if !strings.Contains(l, c.comment) {
					t.Errorf("%s: the check's line does not say %q: %s", name, c.comment, l)
				}
				line = i + 1
			}
		}
		if !strings.Contains(b, fmt.Sprintf("zz_dovela_app.go:%d:", line)) || strings.Count(strings.TrimSpace(b), "\n") > 2 {
			t.Errorf("%s: want one error, on zz_dovela_app.go:%d:\n%s", name, line, b)
		}
	}
}

// TestGeneratedAPIRecorded keeps the list of Dovela API that generated code
// uses, with the generation that first used each name. When the generator
// starts to use a name that the last release of Dovela lacks, rt.Generation
// must grow, or code generated now would compile against that release only
// to fail on the missing name. The list cannot tell when a name was added, so
// a new entry is a question for the author of the change.
func TestGeneratedAPIRecorded(t *testing.T) {
	t.Parallel()
	used := map[string]bool{}
	// The code generated for the test application, with and without the
	// features that change it (breakers, file responses, uploads, the directives
	// that describe an API), and the committed
	// code of the examples.
	base := testmod.Base()
	breakers := testmod.Base()
	breakers.Replace(t, "dovela.json", `"security":`, `"resilience": {"breakers": true},
  "security":`)
	for _, f := range []testmod.Files{base, breakers, filesApp(), uploadsApp(), describedApp()} {
		for _, file := range generate(t, testmod.Write(t, f)).Files {
			if strings.HasSuffix(file.Name, ".go") {
				collectAPI(t, file.Name, file.Data, used)
			}
		}
	}
	examples, _ := filepath.Glob(filepath.Join(testmod.Root(), "examples", "*", "internal", "dovelagen", "*.go"))
	for _, p := range examples {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		collectAPI(t, p, data, used)
	}
	if len(used) == 0 {
		t.Fatal("no Dovela API found in generated code")
	}
	// Package rt exists for generated code, and the fixtures cannot reach
	// every branch of the generator: every exported name of rt counts as
	// used, so a new helper is a question for its author too.
	rtAPI(t, filepath.Join(testmod.Root(), "rt"), used)

	const path = "testdata/generated_api.txt"
	recorded := readRecorded(t, path)
	if *record {
		var lines []string
		for name := range used {
			g, ok := recorded[name]
			if !ok {
				g = rt.Generation
			}
			lines = append(lines, fmt.Sprintf("%d %s", g, name))
		}
		slices.Sort(lines)
		head := "# The Dovela API that generated code uses, with the generation (rt.Generation)\n# that first used it. TestGeneratedAPIRecorded checks it; see docs/RELEASING.md.\n"
		if err := os.WriteFile(path, []byte(head+strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	var missing, gone []string
	for name := range used {
		if _, ok := recorded[name]; !ok {
			missing = append(missing, name)
		}
	}
	for name, g := range recorded {
		if !used[name] {
			gone = append(gone, name)
		}
		if g > rt.Generation {
			t.Errorf("%s is recorded for generation %d, but rt.Generation is %d: raise it", name, g, rt.Generation)
		}
	}
	slices.Sort(missing)
	slices.Sort(gone)
	if len(missing) > 0 {
		t.Errorf("generated code uses Dovela API that is not recorded:\n  %s\n"+
			"If the last release of Dovela lacks any of it, raise rt.Generation first. "+
			"Then run `go test ./internal/codegen -run TestGeneratedAPIRecorded -record`.", strings.Join(missing, "\n  "))
	}
	if len(gone) > 0 {
		t.Errorf("generated code no longer uses:\n  %s\nRun `go test ./internal/codegen -run TestGeneratedAPIRecorded -record`.", strings.Join(gone, "\n  "))
	}
}

// dovelaPackage tells whether path is a package of the Dovela module that
// generated code may import, and returns its short name.
func dovelaPackage(path string) (string, bool) {
	const module = "github.com/LautaroTiamat/dovela"
	if path == module {
		return "dovela", true
	}
	rest, ok := strings.CutPrefix(path, module+"/")
	if !ok || strings.Contains(rest, "/") || rest == "examples" || rest == "contrib" || rest == "messaging" || rest == "internal" {
		return "", false
	}
	return rest, true
}

// collectAPI adds to used the names of Dovela packages that a generated file
// refers to (rt.DecodeJSON), and the fields its composite literals of Dovela
// types set (dovela.Route.Handle).
func collectAPI(t *testing.T, name string, data []byte, used map[string]bool) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), name, data, 0)
	if err != nil {
		t.Fatal(err)
	}
	pkgs := map[string]string{}
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		short, ok := dovelaPackage(p)
		if !ok {
			continue
		}
		local := filepath.Base(p)
		if p == "github.com/LautaroTiamat/dovela" {
			local = "dovela"
		}
		if im.Name != nil {
			local = im.Name.Name
		}
		pkgs[local] = short
	}
	qualified := func(e ast.Expr) (string, bool) {
		if ix, ok := e.(*ast.IndexExpr); ok {
			e = ix.X
		}
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return "", false
		}
		short, ok := pkgs[id.Name]
		if !ok {
			return "", false
		}
		return short + "." + sel.Sel.Name, true
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if q, ok := qualified(n); ok {
				used[q] = true
			}
		case *ast.CompositeLit:
			if q, ok := qualified(n.Type); ok {
				for _, el := range n.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok {
							used[q+"."+k.Name] = true
						}
					}
				}
			}
		}
		return true
	})
}

// rtAPI adds to used the exported names of package rt in dir: functions,
// types, constants, variables and the methods of exported types.
func rtAPI(t *testing.T, dir string, used map[string]bool) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, p := range files {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if !d.Name.IsExported() {
					continue
				}
				if d.Recv == nil {
					used["rt."+d.Name.Name] = true
					continue
				}
				recv := d.Recv.List[0].Type
				if st, ok := recv.(*ast.StarExpr); ok {
					recv = st.X
				}
				if ix, ok := recv.(*ast.IndexExpr); ok {
					recv = ix.X
				}
				if id, ok := recv.(*ast.Ident); ok && id.IsExported() {
					used["rt."+id.Name+"."+d.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, sp := range d.Specs {
					switch sp := sp.(type) {
					case *ast.TypeSpec:
						if sp.Name.IsExported() {
							used["rt."+sp.Name.Name] = true
						}
					case *ast.ValueSpec:
						for _, n := range sp.Names {
							if n.IsExported() {
								used["rt."+n.Name] = true
							}
						}
					}
				}
			}
		}
	}
}

func readRecorded(t *testing.T, path string) map[string]int {
	t.Helper()
	out := map[string]int{}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return out
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		g, name, ok := strings.Cut(line, " ")
		n, err := strconv.Atoi(g)
		if !ok || err != nil {
			t.Fatalf("%s: bad line %q", path, line)
		}
		out[name] = n
	}
	return out
}
