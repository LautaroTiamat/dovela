// Command dovela is the Dovela code generator and checker.
//
// Install it as a tool of your module and run it with `go tool dovela`:
//
//	go get -tool github.com/LautaroTiamat/dovela/cmd/dovela
//
// Commands:
//
//	dovela new       create a new project: a service with SQL Server and Docker
//	dovela init      create dovela.json for this module
//	dovela generate  check the architecture rules and generate code (fails on violations)
//	dovela check     like generate, but only verifies that the generated code is up to date (for CI)
//	dovela build     generate, then run `go build` with the remaining arguments
//	dovela openapi   print the OpenAPI 3.1 document
//	dovela asyncapi  print the AsyncAPI 3.0 document of the event streams and the WebSockets
//	dovela diagram   print a diagram (flow, sequence, er, architecture) as SVG or Mermaid
//	dovela rules     list the rules Dovela enforces
//	dovela version   print the Dovela version
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/asyncapi"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/config"
	"github.com/LautaroTiamat/dovela/internal/diagram"
	"github.com/LautaroTiamat/dovela/internal/openapi"
	"github.com/LautaroTiamat/dovela/internal/scaffold"
)

// errFailed signals that diagnostics were already printed.
var errFailed = errors.New("failed")

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	cmd, rest := args[0], args[1:]
	var err error
	switch cmd {
	case "new":
		err = cmdNew(rest, stdout)
	case "init":
		err = cmdInit(rest, stdout)
	case "generate", "gen":
		err = cmdGenerate(rest, stdout, stderr)
	case "check":
		err = cmdCheck(rest, stdout, stderr)
	case "build":
		err = cmdBuild(rest, stdout, stderr)
	case "openapi":
		err = cmdOpenAPI(rest, stdout, stderr)
	case "asyncapi":
		err = cmdAsyncAPI(rest, stdout, stderr)
	case "diagram":
		err = cmdDiagram(rest, stdout, stderr)
	case "rules":
		cmdRules(stdout)
	case "version", "--version", "-version":
		fmt.Fprintf(stdout, "dovela %s\n", dovela.Version)
	case "help", "-h", "--help", "-help":
		usage(stdout)
	default:
		fmt.Fprintf(stderr, "dovela: unknown command %q\n\n", cmd)
		usage(stderr)
		return 2
	}
	if err != nil {
		if !errors.Is(err, errFailed) {
			fmt.Fprintf(stderr, "dovela: %s\n", errorText(err))
		}
		return 1
	}
	return 0
}

// errorText returns the message of err without a leading "dovela: ": the
// command adds that prefix itself, and some errors of the packages it calls
// (the manifest, the runtime) already carry it.
func errorText(err error) string {
	return strings.TrimPrefix(err.Error(), "dovela: ")
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Dovela turns a hexagonal Go application into a documented, secured HTTP service.

Usage:
  go tool dovela <command> [flags]

Commands:
  new        create a new project: new [-module path] <dir>
  init       create dovela.json for this module
  generate   check the architecture rules and generate code (fails on violations)
  check      verify the rules and that generated code is up to date (for CI)
  build      generate, then run "go build" with the remaining arguments
  openapi    print the OpenAPI 3.1 document
  asyncapi   print the AsyncAPI 3.0 document of the event streams and the WebSockets
  diagram    print a diagram: flow <endpoint-id>, sequence <endpoint-id>, er, architecture
  rules      list the rules Dovela enforces
  version    print the Dovela version

init, generate, check, openapi, asyncapi and diagram accept -C <dir> to run inside
another directory of the module; build accepts it as its first argument.
`)
}

// analyze runs the analyzer and prints its diagnostics. It fails when there
// are errors.
func analyze(dir string, stderr io.Writer) (*analyzer.Result, error) {
	res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: dovela.Version})
	if err != nil {
		return nil, err
	}
	errs, warns := 0, 0
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error {
			errs++
		} else {
			warns++
		}
		fmt.Fprintln(stderr, relDiag(d, dir))
	}
	if errs > 0 {
		fmt.Fprintf(stderr, "\ndovela: %d error(s), %d warning(s). Fix the errors above; `go tool dovela rules` explains each rule.\n", errs, warns)
		return nil, errFailed
	}
	return res, nil
}

func relDiag(d analyzer.Diagnostic, dir string) string {
	if d.Pos.Filename != "" {
		if abs, err := filepath.Abs(dir); err == nil {
			if rel, err := filepath.Rel(abs, d.Pos.Filename); err == nil && !strings.HasPrefix(rel, "..") {
				d.Pos.Filename = rel
			}
		}
	}
	return d.String()
}

func dirFlag(fs *flag.FlagSet) *string {
	return fs.String("C", ".", "run as if started in `dir`")
}

// gormVersion is the GORM release new projects require.
const gormVersion = "v1.31.2"

func cmdNew(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	module := fs.String("module", "", "Go module `path` (default: the directory name)")
	dirs, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(dirs) != 1 {
		return errors.New("usage: dovela new [-module path] <dir>")
	}
	dir := dirs[0]
	d, err := scaffold.NewData(dir, *module, dovela.Version, gormVersion)
	if err != nil {
		return err
	}
	files, err := scaffold.Write(dir, d)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "created %s (module %s, %d files)\n\nNext steps:\n", dir, d.Module, len(files))
	fmt.Fprintf(stdout, "  cd %s\n", dir)
	fmt.Fprint(stdout, `  cp .env.example .env               # then fill in the secrets
  docker compose run --rm generate   # dependencies + generated code
  docker compose up -d --build       # SQL Server, migrations and the API

Then open http://localhost:8080/_dovela. README.md explains the layout.
`)
	return nil
}

// parseInterspersed parses flags that may come before or after the
// positional arguments, as in `dovela new myapp -module example.com/myapp`,
// and returns the positional arguments. The flag package stops at the first
// non-flag argument, so parsing resumes after each one. Everything after "--"
// is positional.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positional, nil
		}
		if consumed := args[:len(args)-len(rest)]; len(consumed) > 0 && consumed[len(consumed)-1] == "--" {
			return append(positional, rest...), nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

func cmdInit(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	dir := dirFlag(fs)
	name := fs.String("name", "", "application name (default: the module's last path element)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, module, err := moduleRoot(*dir)
	if err != nil {
		return err
	}
	path := filepath.Join(root, config.FileName)
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists", path)
	}
	app := *name
	if app == "" {
		app = appName(module)
	}
	if !config.ValidName(app) {
		return fmt.Errorf("invalid application name %q: use letters, digits, spaces, dots, dashes and underscores (up to 64), as in -name \"My shop\"", app)
	}
	layers := config.Layers{
		Domain:      []string{"internal/domain/..."},
		Ports:       []string{"internal/ports/..."},
		Application: []string{"internal/app/..."},
		Inbound:     []string{"internal/adapters/http/..."},
		Outbound:    []string{"internal/adapters/db/..."},
	}
	if err := os.WriteFile(path, config.Template(app, layers), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "created %s\nEdit the layer paths to match your packages, then run `go tool dovela generate`.\n", path)
	return nil
}

// appName derives the name of an application from its module path: shop for
// example.com/shop/v2.
func appName(path string) string {
	if prefix, _, ok := module.SplitPathVersion(path); ok {
		path = prefix
	}
	name := path[strings.LastIndex(path, "/")+1:]
	return strings.ReplaceAll(name, "~", "-")
}

func moduleRoot(dir string) (string, string, error) {
	d, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	for {
		data, err := os.ReadFile(filepath.Join(d, "go.mod"))
		if err == nil {
			if module := modfile.ModulePath(data); module != "" {
				return d, module, nil
			}
			return "", "", fmt.Errorf("%s has no module line", filepath.Join(d, "go.mod"))
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", "", errors.New("no go.mod found; run inside a Go module")
		}
		d = parent
	}
}

func generate(dir string, stderr io.Writer) (*codegen.Output, *analyzer.Result, error) {
	res, err := analyze(dir, stderr)
	if err != nil {
		return nil, nil, err
	}
	out, err := codegen.Generate(res)
	if refused := (*codegen.Refused)(nil); errors.As(err, &refused) {
		// The rules pass, but the generated package could not compile
		// (DOV140): the same report as for a rule.
		warns := 0
		for _, d := range res.Diagnostics {
			if d.Severity == analyzer.Warning {
				warns++
			}
		}
		for _, d := range refused.Diagnostics {
			fmt.Fprintln(stderr, relDiag(d, dir))
		}
		fmt.Fprintf(stderr, "\ndovela: %d error(s), %d warning(s). Fix the errors above; `go tool dovela rules` explains each rule.\n", len(refused.Diagnostics), warns)
		return nil, nil, errFailed
	}
	if err != nil {
		return nil, nil, err
	}
	return out, res, nil
}

func cmdGenerate(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	dir := dirFlag(fs)
	quiet := fs.Bool("q", false, "print nothing on success")
	if err := fs.Parse(args); err != nil {
		return err
	}
	out, res, err := generate(*dir, stderr)
	if err != nil {
		return err
	}
	if err := codegen.Write(out); err != nil {
		return err
	}
	if !*quiet {
		rel, _ := filepath.Rel(res.Root, out.Dir)
		fmt.Fprintf(stdout, "dovela: generated %s (%d endpoints, %d use cases, %d ports, %d tables)\n",
			filepath.ToSlash(rel), len(res.Manifest.Endpoints), len(res.Manifest.UseCases), len(res.Manifest.Ports), len(res.Manifest.Tables))
	}
	return nil
}

func cmdCheck(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	dir := dirFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	out, _, err := generate(*dir, stderr)
	if err != nil {
		return err
	}
	stale, err := codegen.Stale(out)
	if err != nil {
		return err
	}
	if len(stale) > 0 {
		fmt.Fprintf(stderr, "dovela: generated code is out of date:\n  %s\nRun `go tool dovela generate` and commit the result.\n", strings.Join(stale, "\n  "))
		return errFailed
	}
	fmt.Fprintln(stdout, "dovela: rules pass and generated code is up to date")
	return nil
}

func cmdBuild(args []string, stdout, stderr io.Writer) error {
	dir := "."
	if len(args) >= 2 && args[0] == "-C" {
		dir, args = args[1], args[2:]
	}
	if err := cmdGenerate([]string{"-C", dir, "-q"}, stdout, stderr); err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"./..."}
	}
	cmd := exec.Command("go", append([]string{"build"}, args...)...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, stdout, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build: %w", err)
	}
	return nil
}

func cmdOpenAPI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("openapi", flag.ContinueOnError)
	dir := dirFlag(fs)
	outFile := fs.String("o", "", "write to `file` instead of standard output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	res, err := analyze(*dir, stderr)
	if err != nil {
		return err
	}
	spec, err := openapi.Generate(res.Manifest)
	if err != nil {
		return err
	}
	return emit(*outFile, spec, stdout)
}

// cmdAsyncAPI prints the AsyncAPI document of the event streams and the
// WebSockets. An application without any gets a document without channels.
func cmdAsyncAPI(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("asyncapi", flag.ContinueOnError)
	dir := dirFlag(fs)
	outFile := fs.String("o", "", "write to `file` instead of standard output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	res, err := analyze(*dir, stderr)
	if err != nil {
		return err
	}
	spec, err := asyncapi.Generate(res.Manifest)
	if err != nil {
		return err
	}
	return emit(*outFile, spec, stdout)
}

func emit(file string, data []byte, stdout io.Writer) error {
	if file == "" {
		_, err := stdout.Write(data)
		return err
	}
	return os.WriteFile(file, data, 0o644)
}

func cmdDiagram(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("diagram", flag.ContinueOnError)
	dir := dirFlag(fs)
	format := fs.String("format", "svg", "output format: svg or mermaid")
	outFile := fs.String("o", "", "write to `file` instead of standard output")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: dovela diagram [-format svg|mermaid] [-o file] flow|sequence <endpoint-id> | er | architecture")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return errFailed
	}
	if *format != "svg" && *format != "mermaid" {
		return fmt.Errorf("unknown format %q (use svg or mermaid)", *format)
	}
	res, err := analyze(*dir, stderr)
	if err != nil {
		return err
	}
	m := res.Manifest
	mermaid := *format == "mermaid"
	var text string
	switch kind := rest[0]; kind {
	case "flow", "sequence":
		if len(rest) < 2 {
			return fmt.Errorf("%s needs an endpoint ID; available: %s", kind, endpointIDs(res))
		}
		ep, ok := m.Endpoint(rest[1])
		if !ok {
			return fmt.Errorf("no endpoint %q; available: %s", rest[1], endpointIDs(res))
		}
		switch {
		case kind == "flow" && mermaid:
			text = diagram.FlowMermaid(m, ep, "en")
		case kind == "flow":
			text = diagram.FlowSVG(m, ep, "en")
		case mermaid:
			text = diagram.SequenceMermaid(m, ep, "en")
		default:
			text = diagram.SequenceSVG(m, ep, "en")
		}
	case "er":
		if mermaid {
			text = diagram.ERMermaid(m, "en")
		} else {
			text = diagram.ERSVG(m, "en")
		}
	case "architecture", "arch":
		if mermaid {
			text = diagram.ArchitectureMermaid(m, "en")
		} else {
			text = diagram.ArchitectureSVG(m, "en")
		}
	default:
		return fmt.Errorf("unknown diagram %q (use flow, sequence, er or architecture)", kind)
	}
	if !mermaid {
		// Files and terminals have no stylesheet: embed the diagram styles.
		text = diagram.Standalone(text)
	}
	return emit(*outFile, []byte(text), stdout)
}

func endpointIDs(res *analyzer.Result) string {
	var ids []string
	for _, ep := range res.Manifest.Endpoints {
		ids = append(ids, ep.ID)
	}
	sort.Strings(ids)
	return strings.Join(ids, ", ")
}

func cmdRules(stdout io.Writer) {
	for _, r := range analyzer.Rules {
		fmt.Fprintf(stdout, "%s  %s\n        %s\n", r.ID, r.Title, r.Description)
	}
}
