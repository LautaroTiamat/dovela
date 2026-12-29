package main

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/testmod"
)

func cli(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestVersionAndRules(t *testing.T) {
	if code, out, _ := cli("version"); code != 0 || !strings.Contains(out, "1.") {
		t.Errorf("version: %d %q", code, out)
	}
	if code, out, _ := cli("rules"); code != 0 || !strings.Contains(out, "DOV500") {
		t.Errorf("rules: %d %q", code, out)
	}
	if code, _, _ := cli("no-such-command"); code == 0 {
		t.Error("an unknown command succeeded")
	}
}

func TestGenerateCheckAndFailures(t *testing.T) {
	dir := testmod.Write(t, testmod.Base())
	if code, _, errs := cli("check", "-C", dir); code == 0 {
		t.Errorf("check passed before generating: %s", errs)
	}
	if code, _, errs := cli("generate", "-q", "-C", dir); code != 0 {
		t.Fatalf("generate: %d %s", code, errs)
	}
	if code, _, errs := cli("check", "-C", dir); code != 0 {
		t.Fatalf("check after generate: %d %s", code, errs)
	}
	for _, args := range [][]string{
		{"openapi", "-C", dir},
		{"diagram", "-C", dir, "flow", "notes.get"},
		{"diagram", "-C", dir, "-format", "mermaid", "sequence", "notes.get"},
		{"diagram", "-C", dir, "er"},
		{"diagram", "-C", dir, "architecture"},
	} {
		if code, out, errs := cli(args...); code != 0 || out == "" {
			t.Errorf("%v: %d %s", args, code, errs)
		}
	}
	if code, _, _ := cli("diagram", "-C", dir, "flow", "nope.nope"); code == 0 {
		t.Error("a diagram of an unknown endpoint succeeded")
	}

	// Breaking a rule fails the build with a compiler-style diagnostic.
	p := filepath.Join(dir, "internal", "rest", "notes.go")
	src, _ := os.ReadFile(p)
	_ = os.WriteFile(p, bytes.Replace(src, []byte(`validate:"min=1"`), []byte(`validate:"bogus"`), 1), 0o644)
	code, _, errs := cli("check", "-C", dir)
	if code == 0 || !strings.Contains(errs, "DOV107") || !strings.Contains(errs, "notes.go:") {
		t.Errorf("check with a broken rule: %d %s", code, errs)
	}
	if code, _, _ := cli("generate", "-C", dir); code == 0 {
		t.Error("generate succeeded with a broken rule")
	}
}

// A program that passes the rules but that the generator refuses gets the
// report of a rule from generate and check: the position, DOV140, the hint,
// the summary and exit status 1. The commands that do not generate code keep
// working for it.
func TestGeneratorRefusal(t *testing.T) {
	f := testmod.Base()
	f["internal/rest/notes.go"] = strings.ReplaceAll(f["internal/rest/notes.go"], "GetNoteInput", "getNoteInput")
	// One warning of the analysis, to see it counted in the summary.
	f["internal/domain/note.go"] += "\ntype Tag struct{}\n"
	dir := testmod.Write(t, f)
	for _, cmd := range []string{"generate", "check"} {
		code, out, errs := cli(cmd, "-C", dir)
		if code != 1 || out != "" {
			t.Errorf("%s: exit %d, output %q", cmd, code, out)
		}
		for _, want := range []string{
			"internal/rest/notes.go:29:6: error DOV140: input type getNoteInput of NoteHandler.GetNote must be exported\n",
			"\thint: export the type: the generated package declares a variable of it\n",
			"warning DOV600",
			"\ndovela: 1 error(s), 1 warning(s). Fix the errors above; `go tool dovela rules` explains each rule.\n",
		} {
			if !strings.Contains(errs, want) {
				t.Errorf("%s: no %q in:\n%s", cmd, want, errs)
			}
		}
		if strings.Contains(errs, "cannot generate code") {
			t.Errorf("%s printed the plain error too:\n%s", cmd, errs)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "internal", "dovelagen")); err == nil {
		t.Error("a refused program wrote generated code")
	}
	if code, out, errs := cli("openapi", "-C", dir); code != 0 || !strings.Contains(out, `"openapi": "3.1.0"`) {
		t.Errorf("openapi of a refused program: %d %s", code, errs)
	}
	if code, out, _ := cli("rules"); code != 0 || !strings.Contains(out, "DOV140  Type that generated code cannot use") {
		t.Errorf("rules does not list DOV140: %s", out)
	}
}

func TestInit(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/fresh\n\ngo 1.26.0\n"), 0o644)
	if code, _, errs := cli("init", "-C", dir); code != 0 {
		t.Fatalf("init: %d %s", code, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "dovela.json")); err != nil {
		t.Fatal("init did not write dovela.json")
	}
	if code, _, _ := cli("init", "-C", dir); code == 0 {
		t.Error("init overwrote an existing dovela.json")
	}
}

// The name comes from the module, without its major version, and must be one
// that dovela.json accepts.
func TestInitName(t *testing.T) {
	for module, want := range map[string]string{
		"example.com/shop/v2":   `"name": "shop"`,
		"example.com/~me/app~x": `"name": "app-x"`,
		"shop":                  `"name": "shop"`,
	} {
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+module+"\n\ngo 1.26.0\n"), 0o644)
		if code, _, errs := cli("init", "-C", dir); code != 0 {
			t.Fatalf("init in %s: %d %s", module, code, errs)
		}
		if data, _ := os.ReadFile(filepath.Join(dir, "dovela.json")); !strings.Contains(string(data), want) {
			t.Errorf("%s: no %s in %s", module, want, data)
		}
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module shop\n\ngo 1.26.0\n"), 0o644)
	if code, _, errs := cli("init", "-C", dir, "-name", "Me & Co"); code == 0 || !strings.Contains(errs, "invalid application name") {
		t.Errorf("init accepted a name that dovela.json refuses: %d %s", code, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "dovela.json")); err == nil {
		t.Error("init wrote a dovela.json that does not load")
	}
}

func TestNew(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Todo_API")
	code, out, errs := cli("new", "-module", "example.com/todo", dir)
	if code != 0 || !strings.Contains(out, "module example.com/todo") || !strings.Contains(out, "Next steps") {
		t.Fatalf("new: %d %s %s", code, out, errs)
	}
	mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil || !strings.Contains(string(mod), "module example.com/todo\n") {
		t.Fatalf("go.mod: %s %v", mod, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "docker-compose.yml")); !strings.Contains(string(b), "name: todo-api\n") {
		t.Error("the project name does not come from the directory")
	}
	if code, _, errs := cli("new", dir); code == 0 || !strings.Contains(errs, "not empty") {
		t.Errorf("new over an existing project: %d %s", code, errs)
	}
	if code, _, _ := cli("new"); code == 0 {
		t.Error("new without a directory succeeded")
	}
}

// Flags may follow the directory: the flag package alone would stop at it.
func TestNewFlagsAfterDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "myapp")
	code, out, errs := cli("new", dir, "-module", "example.com/myapp")
	if code != 0 || !strings.Contains(out, "module example.com/myapp") {
		t.Fatalf("new <dir> -module: %d %s %s", code, out, errs)
	}
	if code, _, _ := cli("new", filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")); code == 0 {
		t.Error("new with two directories succeeded")
	}
}

func TestParseInterspersed(t *testing.T) {
	for _, c := range []struct {
		args       []string
		module     string
		positional string
	}{
		{[]string{"-module", "m", "dir"}, "m", "dir"},
		{[]string{"dir", "-module", "m"}, "m", "dir"},
		{[]string{"dir", "--", "-module", "m"}, "", "dir -module m"},
		{[]string{"-module=m", "--", "-dir"}, "m", "-dir"},
	} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		module := fs.String("module", "", "")
		got, err := parseInterspersed(fs, c.args)
		if err != nil || *module != c.module || strings.Join(got, " ") != c.positional {
			t.Errorf("%q: module %q, positional %q, %v", c.args, *module, got, err)
		}
	}
}

// Errors of the code generator are printed with a single "dovela:" prefix.
func TestErrorPrefixOnce(t *testing.T) {
	f := testmod.Base()
	// An unexported parameter type cannot be named by the generated package:
	// the report of a rule (DOV140), with the prefix of the summary once.
	f.Replace(t, "internal/memory/store.go", "// NewStore returns a store with one note.\nfunc NewStore() *Store {", "type options struct{}\n\n// NewStore returns a store with one note.\nfunc NewStore(o options) *Store {")
	dir := testmod.Write(t, f)
	code, _, errs := cli("generate", "-C", dir)
	if code != 1 || !strings.Contains(errs, "error DOV140: dependency ") || !strings.Contains(errs, "has an unexported type") ||
		strings.Count(errs, "dovela: ") != 1 || strings.Contains(errs, "dovela: dovela:") {
		t.Errorf("generate: %d %s", code, errs)
	}
	if got := errorText(errors.New("dovela: invalid manifest")); got != "invalid manifest" {
		t.Errorf("errorText = %q", got)
	}
}

func TestUsage(t *testing.T) {
	if code, _, errs := cli(); code != 2 || !strings.Contains(errs, "Usage:") {
		t.Errorf("no command: %d %s", code, errs)
	}
	if code, out, _ := cli("help"); code != 0 || !strings.Contains(out, "Usage:") {
		t.Errorf("help: %d %s", code, out)
	}
}

// Every kind and format of diagram, files written with -o, the summary of
// generate, and build.
func TestOutputs(t *testing.T) {
	dir := testmod.Write(t, testmod.Base())
	if code, out, errs := cli("generate", "-C", dir); code != 0 || !strings.Contains(out, "dovela: generated") {
		t.Fatalf("generate: %d %s %s", code, out, errs)
	}
	for _, args := range [][]string{
		{"flow", "notes.get"},
		{"sequence", "notes.get"},
		{"er"},
		{"arch"},
	} {
		svg := append([]string{"diagram", "-C", dir}, args...)
		if code, out, errs := cli(svg...); code != 0 || !strings.Contains(out, "<svg") {
			t.Errorf("%v: %d %s", args, code, errs)
		}
		mermaid := append([]string{"diagram", "-C", dir, "-format", "mermaid"}, args...)
		if code, out, errs := cli(mermaid...); code != 0 || strings.Contains(out, "<svg") || out == "" {
			t.Errorf("%v as mermaid: %d %s", args, code, errs)
		}
	}

	spec, svg := filepath.Join(t.TempDir(), "openapi.json"), filepath.Join(t.TempDir(), "er.svg")
	if code, out, errs := cli("openapi", "-C", dir, "-o", spec); code != 0 || out != "" {
		t.Errorf("openapi -o: %d %q %s", code, out, errs)
	}
	if code, _, errs := cli("diagram", "-C", dir, "-o", svg, "er"); code != 0 {
		t.Errorf("diagram -o: %d %s", code, errs)
	}
	for _, f := range []string{spec, svg} {
		if info, err := os.Stat(f); err != nil || info.Size() == 0 {
			t.Errorf("%s was not written: %v", f, err)
		}
	}

	if code, _, errs := cli("build", "-C", dir); code != 0 {
		t.Errorf("build: %d %s", code, errs)
	}
}

func TestDiagramErrors(t *testing.T) {
	dir := testmod.Write(t, testmod.Base())
	for args, want := range map[string]string{
		"":                          "",
		"-format png er":            "unknown format",
		"flow":                      "needs an endpoint ID",
		"sequence nope.nope":        "no endpoint",
		"pie":                       "unknown diagram",
		"-C " + t.TempDir() + " er": "",
	} {
		argv := append([]string{"diagram"}, strings.Fields(args)...)
		if !strings.HasPrefix(args, "-C") {
			argv = append([]string{"diagram", "-C", dir}, strings.Fields(args)...)
		}
		if code, _, errs := cli(argv...); code == 0 || !strings.Contains(errs, want) {
			t.Errorf("diagram %s: %d %s", args, code, errs)
		}
	}
}

// Errors of flags, of modules and of directories end with a non-zero status.
func TestCommandErrors(t *testing.T) {
	empty := t.TempDir()
	noModule := t.TempDir()
	_ = os.WriteFile(filepath.Join(noModule, "go.mod"), []byte("go 1.26.0\n"), 0o644)
	for _, args := range [][]string{
		{"new", "-bogus"},
		{"new", "-module", "not a module", filepath.Join(t.TempDir(), "x")},
		{"init", "-bogus"},
		{"init", "-C", empty},
		{"init", "-C", noModule},
		{"generate", "-bogus"},
		{"check", "-bogus"},
		{"openapi", "-bogus"},
		{"openapi", "-C", empty},
		{"diagram", "-bogus"},
		{"build", "-C", empty},
	} {
		if code, _, _ := cli(args...); code == 0 {
			t.Errorf("%v succeeded", args)
		}
	}
}

// init finds the module from one of its subdirectories.
func TestInitInSubdirectory(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/deep\n\ngo 1.26.0\n"), 0o644)
	sub := filepath.Join(dir, "internal", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := cli("init", "-C", sub); code != 0 {
		t.Fatalf("init: %d %s", code, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "dovela.json")); err != nil {
		t.Error("init did not write dovela.json at the root of the module")
	}
}
