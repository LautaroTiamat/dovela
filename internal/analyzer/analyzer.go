// Package analyzer statically analyzes a Dovela application: it loads the
// packages declared in dovela.json, enforces the architecture rules and
// extracts everything the generator and the docs need (routes, inputs,
// use-case flows, errors, ports, persistence models, dependency graph).
package analyzer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/packages"

	"github.com/LautaroTiamat/dovela/internal/config"
	"github.com/LautaroTiamat/dovela/internal/model"
)

// Import paths Dovela recognizes.
const (
	dovelaModule  = "github.com/LautaroTiamat/dovela"
	faultPkg      = dovelaModule + "/fault"
	dovelaPkg     = dovelaModule
	gormPkg       = "gorm.io/gorm"
	gormDovelaPkg = dovelaModule + "/contrib/gormdovela"
	pagePkg       = dovelaModule + "/page"
)

// Options configures a run.
type Options struct {
	// Dir is any directory inside the module; dovela.json is read from the module root.
	Dir string
	// Version is the Dovela version recorded in the manifest.
	Version string
}

// Result is the outcome of an analysis.
type Result struct {
	Root        string
	Module      string
	Config      *config.Config
	OutDir      string
	OutPkg      string
	OutName     string
	Manifest    *model.Manifest
	Diagnostics []Diagnostic
	Routes      []*Route
	Graph       *Graph
	Fset        *token.FileSet
}

type funcDecl struct {
	decl *ast.FuncDecl
	pkg  *packages.Package
	file *ast.File
}

type typeDecl struct {
	spec *ast.TypeSpec
	gen  *ast.GenDecl
	pkg  *packages.Package
	file *ast.File
}

type analysis struct {
	opts    Options
	cfg     *config.Config
	root    string
	module  string
	outPkg  string
	fset    *token.FileSet
	d       *diags
	pkgs    []*packages.Package
	layerOf map[string]string
	funcs   map[*types.Func]*funcDecl
	types_  map[*types.TypeName]*typeDecl
	cmaps   map[*ast.File]ast.CommentMap
	named   []*types.Named // every named non-alias type declared in a layer

	errVars  map[*types.Var]*model.ErrorDef
	errOrder []*model.ErrorDef
	errPos   map[string]token.Pos // where the error of each code is declared
	// ruleWarned holds the positions warnRule reported.
	ruleWarned map[token.Pos]bool
	ports      map[*types.Named]*portInfo
	portOrder  []*portInfo
	// ifaceMethods caches interfaceMethods.
	ifaceMethods map[token.Pos]ifaceMethod
	models       map[*types.Named]*model.Table
	modelList    []*types.Named
	usesGorm     bool
	usesSQL      bool // the module imports contrib/sqldovela
	usesCursor   bool // some endpoint reads a pagination cursor (invalid_cursor)
	unsafeDB     []string
	reachMemo    map[*types.Func]map[string]bool
	implMemo     map[*types.Interface][]types.Type // implMethods
	// derivedMemo caches derivesFromParams.
	derivedMemo map[*types.Func]bool
	accessMemo  map[*types.Func][]model.TableAccess
	schemas     *schemaBuilder
	ctorList    []*ctor
	ctorsDone   bool
	// outside caches outsideImpls.
	outside     []types.Type
	outsideDone bool

	routes   []*Route
	useCases map[string]*model.UseCase
	ucOrder  []string
	graph    *Graph
	edges    map[archEdge]int

	// Indexes of the security checks (security.go), built on first use.
	spotIdx    map[*ast.File]*spotIndex
	fieldIdx   map[token.Pos]*ast.Field
	modImports map[string][]string
}

// Run analyzes the module that contains opts.Dir.
func Run(opts Options) (*Result, error) {
	root, module, err := findModule(opts.Dir)
	if err != nil {
		return nil, err
	}
	a := &analysis{
		opts: opts, root: root, module: module,
		d:          &diags{root: root},
		layerOf:    map[string]string{},
		funcs:      map[*types.Func]*funcDecl{},
		types_:     map[*types.TypeName]*typeDecl{},
		cmaps:      map[*ast.File]ast.CommentMap{},
		errVars:    map[*types.Var]*model.ErrorDef{},
		ports:      map[*types.Named]*portInfo{},
		models:     map[*types.Named]*model.Table{},
		reachMemo:  map[*types.Func]map[string]bool{},
		implMemo:   map[*types.Interface][]types.Type{},
		accessMemo: map[*types.Func][]model.TableAccess{},
		useCases:   map[string]*model.UseCase{},
	}
	res := &Result{Root: root, Module: module}
	cfg, err := config.Load(root)
	if err != nil {
		a.d.errorf(token.NoPos, "DOV001", "", "%v", err)
		res.Diagnostics = a.d.sorted()
		return res, nil
	}
	a.cfg = cfg
	a.outPkg = module + "/" + cfg.Output
	res.Config, res.OutDir, res.OutPkg, res.OutName = cfg, filepath.Join(root, filepath.FromSlash(cfg.Output)), a.outPkg, filepath.Base(cfg.Output)

	if err := a.load(); err != nil {
		return nil, err
	}
	res.Fset = a.fset
	if HasErrors(a.d.list) {
		res.Diagnostics = a.d.sorted()
		return res, nil
	}
	a.schemas = newSchemaBuilder(a)
	a.edges = a.checkImports()
	a.checkIndirectImports()
	a.checkStrayDirectives()
	a.collectErrors()
	a.collectPorts()
	a.collectModels()
	a.detectSQL()
	a.checkUnitOfWork()
	a.checkSQLUnitOfWork()
	a.collectRoutes()
	a.collectUseCases()
	a.buildFlows()
	a.buildGraph()
	a.checkDocs()
	a.checkSecurity()

	res.Manifest = a.manifest()
	res.Routes = a.routes
	res.Graph = a.graph
	res.Diagnostics = a.d.sorted()
	return res, nil
}

// findModule walks up from dir to the directory holding go.mod.
func findModule(dir string) (root, module string, err error) {
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	for d := dir; ; d = filepath.Dir(d) {
		data, err := os.ReadFile(filepath.Join(d, "go.mod"))
		if err == nil {
			if module := modfile.ModulePath(data); module != "" {
				return d, module, nil
			}
			return "", "", fmt.Errorf("%s/go.mod has no module line", d)
		}
		if filepath.Dir(d) == d {
			return "", "", fmt.Errorf("no go.mod found above %s", dir)
		}
	}
}

// load loads the layer packages, classifies them and indexes their declarations.
func (a *analysis) load() error {
	var patterns []string
	seen := map[string]bool{}
	for _, pats := range a.cfg.Layers.Map() {
		for _, p := range pats {
			q := "./" + p
			if !seen[q] {
				seen[q] = true
				patterns = append(patterns, q)
			}
		}
	}
	sort.Strings(patterns)
	a.fset = token.NewFileSet()
	a.d.fset = a.fset
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedImports | packages.NeedTypes |
			packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedModule,
		Dir:  a.root,
		Fset: a.fset,
	}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		return fmt.Errorf("loading packages: %w", err)
	}
	matched := map[string]bool{}
	for _, p := range pkgs {
		if p.PkgPath == a.outPkg || strings.HasPrefix(p.PkgPath, a.outPkg+"/") {
			continue
		}
		if !strings.HasPrefix(p.PkgPath, a.module+"/") && p.PkgPath != a.module {
			continue
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p.PkgPath, a.module), "/")
		var layers []string
		for _, layer := range config.Order {
			for _, pat := range a.cfg.Layers.Map()[layer] {
				if config.Match(pat, rel) {
					matched[layer+"\x00"+pat] = true
					layers = append(layers, layer)
					break
				}
			}
		}
		if len(layers) == 0 {
			continue
		}
		if len(layers) > 1 {
			a.d.errorf(token.NoPos, "DOV004", "make the layer patterns of dovela.json disjoint", "package %s matches several layers: %s", rel, strings.Join(layers, ", "))
		}
		a.layerOf[p.PkgPath] = layers[0]
		a.reportIgnoredFiles(p, rel)
		for _, e := range p.Errors {
			a.d.list = append(a.d.list, Diagnostic{Severity: Error, Rule: "DOV002", Pos: parseErrPos(a.root, e.Pos), Message: e.Msg})
		}
		if len(p.Errors) == 0 {
			a.pkgs = append(a.pkgs, p)
		}
	}
	for _, layer := range config.Order {
		for _, pat := range a.cfg.Layers.Map()[layer] {
			if !matched[layer+"\x00"+pat] {
				a.d.errorf(token.NoPos, "DOV003", "fix the pattern in dovela.json or create the package", "layer %q pattern %q matches no package", layer, pat)
			}
		}
	}
	sort.Slice(a.pkgs, func(i, j int) bool { return a.pkgs[i].PkgPath < a.pkgs[j].PkgPath })
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			a.cmaps[f] = ast.NewCommentMap(a.fset, f, f.Comments)
			for _, decl := range f.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					if fn, ok := p.TypesInfo.Defs[d.Name].(*types.Func); ok {
						a.funcs[fn] = &funcDecl{decl: d, pkg: p, file: f}
					}
				case *ast.GenDecl:
					if d.Tok != token.TYPE {
						continue
					}
					for _, s := range d.Specs {
						ts := s.(*ast.TypeSpec)
						tn, ok := p.TypesInfo.Defs[ts.Name].(*types.TypeName)
						if !ok {
							continue
						}
						a.types_[tn] = &typeDecl{spec: ts, gen: d, pkg: p, file: f}
						if n, ok := tn.Type().(*types.Named); ok && !tn.IsAlias() {
							a.named = append(a.named, n)
						}
					}
				}
			}
		}
	}
	return nil
}

// reportIgnoredFiles warns about the Go files of a layer package that the
// build leaves out because of their build constraints: a //go:build line or a
// file name such as x_windows.go. Dovela loads the packages like `go build`
// does on the platform it runs on, without extra tags, so the code in those
// files is neither checked nor wired, and `dovela check` could answer
// differently on another platform. Test files and the conventional
// "//go:build ignore" programs are not reported.
func (a *analysis) reportIgnoredFiles(p *packages.Package, rel string) {
	for _, f := range p.IgnoredFiles {
		if !strings.HasSuffix(f, ".go") || strings.HasSuffix(f, "_test.go") || ignoredOnPurpose(f) {
			continue
		}
		pos := token.Position{Filename: f, Line: 1, Column: 1}
		if r, err := filepath.Rel(a.root, f); err == nil && !strings.HasPrefix(r, "..") {
			pos.Filename = filepath.ToSlash(r)
		}
		a.d.list = append(a.d.list, Diagnostic{
			Severity: Warning, Rule: "DOV005", Pos: pos,
			Message: fmt.Sprintf("%s of package %s is excluded by build constraints, so Dovela does not analyze it", filepath.Base(f), rel),
			Hint:    "keep layer code free of build tags and OS-specific file names; Dovela sees only the files of the default build for this platform",
		})
	}
}

// ignoredOnPurpose reports whether a Go file carries "//go:build ignore", the
// convention for programs that are never part of their package (go:generate
// helpers, for instance).
func ignoredOnPurpose(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "package ") {
			break
		}
		if !constraint.IsGoBuild(line) {
			continue
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			return false
		}
		tag, ok := expr.(*constraint.TagExpr)
		return ok && tag.Tag == "ignore"
	}
	return false
}

// parseErrPos parses the "file:line:column" position of a packages.Error
// (line and column are optional). The file name may itself contain colons,
// as Windows paths do ("C:\app\x.go:12:3"), so the numbers are taken from the
// right and only while they are numbers.
func parseErrPos(root, pos string) token.Position {
	if pos == "" || pos == "-" {
		return token.Position{}
	}
	p := token.Position{Filename: pos}
	var nums []int
	for len(nums) < 2 {
		i := strings.LastIndexByte(p.Filename, ':')
		if i < 0 {
			break
		}
		n, err := strconv.Atoi(p.Filename[i+1:])
		if err != nil || n < 0 {
			break
		}
		nums = append(nums, n)
		p.Filename = p.Filename[:i]
	}
	switch len(nums) {
	case 1:
		p.Line = nums[0]
	case 2:
		p.Line, p.Column = nums[1], nums[0]
	}
	if rel, err := filepath.Rel(root, p.Filename); err == nil && !strings.HasPrefix(rel, "..") {
		p.Filename = filepath.ToSlash(rel)
	}
	if p.Line == 0 {
		p.Line = 1
	}
	return p
}

// layer returns the layer of the package that declares obj ("" outside layers).
func (a *analysis) layer(obj types.Object) string {
	if obj == nil || obj.Pkg() == nil {
		return ""
	}
	return a.layerOf[obj.Pkg().Path()]
}

// source returns "rel/file.go:line" for pos.
func (a *analysis) source(pos token.Pos) string {
	p := a.d.at(pos)
	if !p.IsValid() {
		return ""
	}
	return fmt.Sprintf("%s:%d", p.Filename, p.Line)
}

// before orders two declarations by file, line and column. token.Pos values
// cannot be compared across files: packages are parsed in parallel, so the
// order of files in the file set changes from run to run.
func (a *analysis) before(p, q token.Pos) bool {
	pp, qp := a.fset.Position(p), a.fset.Position(q)
	if pp.Filename != qp.Filename {
		return pp.Filename < qp.Filename
	}
	if pp.Line != qp.Line {
		return pp.Line < qp.Line
	}
	return pp.Column < qp.Column
}

// relPkg returns the import path relative to the module.
func (a *analysis) relPkg(path string) string {
	if path == a.module {
		return "."
	}
	return strings.TrimPrefix(path, a.module+"/")
}

// qualified returns "pkg.Name" for a named type, using the package name.
func qualified(n *types.Named) string {
	o := n.Obj()
	if o.Pkg() == nil {
		return o.Name()
	}
	return o.Pkg().Name() + "." + o.Name()
}

// docOf returns the doc text (directives excluded) of a declaration.
func docText(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	return strings.TrimSpace(cg.Text())
}

// firstSentence returns the first sentence of a doc text, without the
// identifier prefix Go doc comments start with ("Create creates" → "Creates").
func firstSentence(doc, ident string) string {
	doc = strings.TrimSpace(strings.ReplaceAll(doc, "\n", " "))
	if doc == "" {
		return ""
	}
	if i := strings.Index(doc, ". "); i >= 0 {
		doc = doc[:i+1]
	}
	if ident != "" && strings.HasPrefix(doc, ident+" ") {
		rest := strings.TrimPrefix(doc, ident+" ")
		if rest != "" {
			doc = upperFirst(rest)
		}
	}
	return doc
}

// eol undoes the CRLF line endings git writes on Windows checkouts, so the
// digest is the same on every platform.
func eol(b []byte) []byte { return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")) }

// digest hashes the analyzed sources, the config and the Dovela version so
// `dovela check` can tell whether generated code is stale.
func (a *analysis) digest() string {
	h := sha256.New()
	fmt.Fprintf(h, "dovela %s\n", a.opts.Version)
	if b, err := os.ReadFile(filepath.Join(a.root, config.FileName)); err == nil {
		h.Write(eol(b))
	}
	var files []string
	for _, p := range a.pkgs {
		files = append(files, p.GoFiles...)
	}
	sort.Strings(files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		b = eol(b)
		rel, _ := filepath.Rel(a.root, f)
		fmt.Fprintf(h, "%s %d\n", filepath.ToSlash(rel), len(b))
		h.Write(b)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}
