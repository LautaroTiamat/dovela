package analyzer

import (
	"cmp"
	"encoding/json"
	"go/ast"
	"go/constant"
	"go/types"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The directives of a type declaration that describe it in the
// documentation: //dovela:schema says what a type that encodes itself writes,
// and //dovela:enum and //dovela:noenum which values it has. They change the
// schemas only: validation, binding and decoding follow the Go type.
//
// A wrong use on a type is DOV142, a warning, and the directive is then
// ignored: a release that did not know these names warned that they do
// nothing there, so a program that carries one must keep building.

// Bounds of the type directives.
const (
	maxFormatName = 32  // bytes of NAME in format=NAME
	maxEnumValues = 100 // values of //dovela:enum
	maxEnumValue  = 100 // bytes of each of them
)

// typeDirs is what the directives of one type declaration say.
type typeDirs struct {
	schema  *model.Schema // //dovela:schema: Type, Format and Nullable; nil without a valid one
	enum    []string      // the values of //dovela:enum v1 v2, as written
	enumSet bool          // //dovela:enum without values: the exported constants, however many
	noEnum  bool          // //dovela:noenum
}

// typeDirectiveNames are the directives that belong on a type declaration.
var typeDirectiveNames = map[string]bool{"schema": true, "enum": true, "noenum": true}

// typeDocs returns the comment groups that describe the type of td: the doc
// of its spec, and the doc of the declaration when it declares that type
// alone. An alias has none: it is another name of a type, not a declaration
// with a schema of its own.
func typeDocs(td *typeDecl) []*ast.CommentGroup {
	if td.spec.Assign.IsValid() {
		return nil
	}
	var out []*ast.CommentGroup
	if td.spec.Doc != nil {
		out = append(out, td.spec.Doc)
	}
	if len(td.gen.Specs) == 1 && td.gen.Doc != nil {
		out = append(out, td.gen.Doc)
	}
	return out
}

// typeDirectives returns what the directives of the declaration of tn say,
// or nil for a type that is not declared in the layers or has none. It reads
// them once, and reports what is wrong with them once.
func (a *analysis) typeDirectives(tn *types.TypeName) *typeDirs {
	td := a.types_[tn]
	if td == nil {
		return nil
	}
	b := a.schemas
	if d, ok := b.dirs[tn]; ok {
		return d
	}
	if b.dirs == nil {
		b.dirs = map[*types.TypeName]*typeDirs{}
	}
	d := a.readTypeDirectives(tn, td)
	b.dirs[tn] = d
	return d
}

func (a *analysis) readTypeDirectives(tn *types.TypeName, td *typeDecl) *typeDirs {
	var schemas, enums, noEnums []directive
	for _, cg := range typeDocs(td) {
		for _, d := range directives(cg) {
			switch d.name {
			case "schema":
				schemas = append(schemas, d)
			case "enum":
				enums = append(enums, d)
			case "noenum":
				noEnums = append(noEnums, d)
			}
		}
	}
	n, ok := tn.Type().(*types.Named)
	if len(schemas)+len(enums)+len(noEnums) == 0 || !ok {
		return nil
	}
	name := tn.Name()
	out := &typeDirs{}

	switch {
	case len(schemas) > 1:
		a.d.warnf(schemas[1].pos, "DOV142", "declare it once", "//dovela:schema is declared twice on %s; both are ignored", name)
	case len(schemas) == 1:
		d := schemas[0]
		s, ok := parseSchemaDirective(d.args)
		switch {
		case !ok:
			a.d.warnf(d.pos, "DOV142", "write //dovela:schema TYPE [format=NAME] [nullable], with TYPE one of string, integer, number, boolean, object, array, any",
				"invalid //dovela:schema %q on %s, which is ignored", d.args, name)
		case !marshals(n):
			a.d.warnf(d.pos, "DOV142", "the directive describes what a type that encodes itself writes",
				"//dovela:schema on %s is ignored: the type has no MarshalJSON or MarshalText method, so encoding/json writes it from its Go definition", name)
		default:
			out.schema = &s
		}
	}

	switch {
	case len(enums) > 0 && len(noEnums) > 0:
		a.d.warnf(max(enums[0].pos, noEnums[0].pos), "DOV142", "keep one", "//dovela:enum and //dovela:noenum are both declared on %s; both are ignored", name)
	case len(enums) > 1:
		a.d.warnf(enums[1].pos, "DOV142", "declare it once", "//dovela:enum is declared twice on %s; both are ignored", name)
	case len(noEnums) > 1:
		a.d.warnf(noEnums[1].pos, "DOV142", "declare it once", "//dovela:noenum is declared twice on %s; both are ignored", name)
	case len(noEnums) == 1:
		if noEnums[0].args != "" {
			a.d.warnf(noEnums[0].pos, "DOV142", "", "//dovela:noenum takes no arguments; it is ignored on %s", name)
			break
		}
		out.noEnum = true
	case len(enums) == 1:
		a.enumDirective(out, n, enums[0])
	}
	if out.schema == nil && out.enum == nil && !out.enumSet && !out.noEnum {
		return nil
	}
	return out
}

// enumDirective reads //dovela:enum of the type n into out, whose schema is
// already read.
func (a *analysis) enumDirective(out *typeDirs, n *types.Named, d directive) {
	name := n.Obj().Name()
	base := enumBase(n, out.schema)
	if base != "string" && base != "integer" && base != "number" {
		a.d.warnf(d.pos, "DOV142", "", "//dovela:enum on %s is ignored: only a string or a number has a list of values", name)
		return
	}
	if d.args == "" {
		switch {
		case out.schema != nil || hasMarshal(n):
			a.d.warnf(d.pos, "DOV142", "list the values as they appear in JSON: //dovela:enum a b c",
				"//dovela:enum on %s is ignored: the type encodes itself, so its constants are not what JSON carries", name)
		case len(constantValues(n)) == 0:
			a.d.warnf(d.pos, "DOV142", "list the values: //dovela:enum a b c", "//dovela:enum on %s is ignored: the type has no exported constants", name)
		default:
			out.enumSet = true
		}
		return
	}
	values, reason := parseEnumDirective(d.args, base)
	if reason != "" {
		hint := "list 1 to 100 distinct values of at most 100 bytes, separated by spaces"
		if strings.Contains(reason, " is not a") {
			hint = "the values are written as they appear in JSON"
		}
		a.d.warnf(d.pos, "DOV142", hint, "invalid //dovela:enum on %s, which is ignored: %s", name, reason)
		return
	}
	out.enum = values
}

// marshals reports whether n writes its own JSON: the method set of its
// pointer has MarshalJSON or MarshalText, its own or promoted.
func marshals(n *types.Named) bool {
	for _, name := range []string{"MarshalJSON", "MarshalText"} {
		if obj, _, _ := types.LookupFieldOrMethod(types.NewPointer(n), true, n.Obj().Pkg(), name); obj != nil {
			if _, ok := obj.(*types.Func); ok {
				return true
			}
		}
	}
	return false
}

// enumBase is the JSON type of n as far as a list of values needs it: the
// type that //dovela:schema declares, "string" for another type that encodes
// itself, the type of its Go definition otherwise. A struct, a list or a map
// has none.
func enumBase(n *types.Named, declared *model.Schema) string {
	if declared != nil {
		return declared.Type
	}
	if _, ok := n.Underlying().(*types.Struct); ok {
		return "object"
	}
	if hasMarshal(n) {
		return "string"
	}
	if b, ok := n.Underlying().(*types.Basic); ok {
		return basicSchema(b).Type
	}
	return ""
}

// parseSchemaDirective reads the arguments of //dovela:schema:
//
//	TYPE [format=NAME] [nullable]
//
// with TYPE one of string, integer, number, boolean, object, array and any,
// and NAME as [a-z][a-z0-9-]{0,31}. format= goes with string, integer and
// number only, and nullable not with any. The schema it returns has Type (""
// for any), Format and Nullable.
func parseSchemaDirective(args string) (model.Schema, bool) {
	f := strings.Fields(args)
	if len(f) == 0 || len(f) > 3 {
		return model.Schema{}, false
	}
	var s model.Schema
	switch f[0] {
	case "string", "integer", "number", "boolean", "object", "array":
		s.Type = f[0]
	case "any":
	default:
		return model.Schema{}, false
	}
	for _, tok := range f[1:] {
		name, found := strings.CutPrefix(tok, "format=")
		switch {
		case tok == "nullable":
			if s.Nullable || f[0] == "any" {
				return model.Schema{}, false
			}
			s.Nullable = true
		case found:
			if s.Format != "" || !formatName(name) || s.Type != "string" && s.Type != "integer" && s.Type != "number" {
				return model.Schema{}, false
			}
			s.Format = name
		default:
			return model.Schema{}, false
		}
	}
	return s, true
}

// formatName reports whether s names a format: [a-z][a-z0-9-]{0,31}.
func formatName(s string) bool {
	if s == "" || len(s) > maxFormatName || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// parseEnumDirective reads the values of //dovela:enum for a schema of type
// base (string, integer or number): 1 to 100 distinct values of at most 100
// bytes, written as they appear in JSON. reason says what is wrong, and is
// empty for a valid list.
func parseEnumDirective(args, base string) (values []string, reason string) {
	values = strings.Fields(args)
	if len(values) == 0 {
		return nil, "it lists no value"
	}
	if len(values) > maxEnumValues {
		return nil, "it lists " + strconv.Itoa(len(values)) + " values"
	}
	for i, v := range values {
		switch {
		case len(v) > maxEnumValue:
			return nil, "a value is longer than 100 bytes"
		case !printable(v):
			return nil, "a value has characters that cannot be shown"
		case slices.Contains(values[:i], v):
			return nil, strconv.Quote(v) + " is listed twice"
		case base == "integer" && !integerText(v):
			return nil, strconv.Quote(v) + " is not an integer"
		case base == "number" && !numberText(v):
			return nil, strconv.Quote(v) + " is not a number"
		}
	}
	return values, ""
}

// printable reports whether s is text that a page can show as it is.
func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// integerText reports whether s is an integer in base 10 as JSON writes it,
// that 64 bits hold.
func integerText(s string) bool {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return strconv.FormatInt(n, 10) == s
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && strconv.FormatUint(n, 10) == s
}

// numberText reports whether s is a JSON number that a float64 holds.
func numberText(s string) bool {
	if s == "" || s[0] != '-' && (s[0] < '0' || s[0] > '9') || !json.Valid([]byte(s)) {
		return false
	}
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// constantValues collects the exported constants of type n declared in its
// package, sorted as text: every one of them, also a single integer.
func constantValues(n *types.Named) []string {
	pkg := n.Obj().Pkg()
	if pkg == nil {
		return nil
	}
	var out []string
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		c, ok := scope.Lookup(name).(*types.Const)
		if !ok || !types.Identical(c.Type(), n) || !c.Exported() {
			continue
		}
		switch c.Val().Kind() {
		case constant.String:
			out = append(out, constant.StringVal(c.Val()))
		case constant.Int:
			out = append(out, c.Val().ExactString())
		}
	}
	slices.Sort(out)
	return out
}

// checkTypeDirectives reads the directives of every type declaration of the
// layers, so that a wrong one is reported whether or not an endpoint uses the
// type, and reports the three names in every other place: an error in the doc
// comment of a function, where an unknown directive always was one, and a
// warning elsewhere.
func (a *analysis) checkTypeDirectives() {
	onType := map[*ast.CommentGroup]bool{}
	names := make([]*types.TypeName, 0, len(a.types_))
	for tn, td := range a.types_ {
		names = append(names, tn)
		for _, cg := range typeDocs(td) {
			onType[cg] = true
		}
	}
	slices.SortFunc(names, func(x, y *types.TypeName) int { return cmp.Compare(x.Pos(), y.Pos()) })
	for _, tn := range names {
		a.typeDirectives(tn)
	}
	onFunc := map[*ast.CommentGroup]bool{}
	for _, fd := range a.funcs {
		onFunc[fd.decl.Doc] = true
	}
	for _, p := range a.pkgs {
		for _, f := range p.Syntax {
			for _, cg := range f.Comments {
				if onType[cg] {
					continue
				}
				for _, d := range directives(cg) {
					switch {
					case !typeDirectiveNames[d.name]:
					case onFunc[cg]:
						a.d.errorf(d.pos, "DOV142", "", "//dovela:%s belongs in the doc comment of a type declaration", d.name)
					default:
						a.d.warnf(d.pos, "DOV142", "", "//dovela:%s does nothing here: it belongs in the doc comment of a type declaration", d.name)
					}
				}
			}
		}
	}
}

// override returns the schema that //dovela:schema declares for n, with the
// description of the type and the values of //dovela:enum. ok is false for a
// type without a valid directive, which keeps the schema of its Go
// definition.
func (b *schemaBuilder) override(n *types.Named) (s model.Schema, ok bool) {
	d := b.a.typeDirectives(n.Origin().Obj())
	if d == nil || d.schema == nil {
		return model.Schema{}, false
	}
	s = *d.schema
	s.Description = b.typeDoc(n)
	if s.Type == "" && s.Description == "" {
		s.Description = "Any JSON value."
	}
	s.Enum = slices.Clone(d.enum)
	return s, true
}

// enumOf returns the values of the type n in the documentation: the ones of
// //dovela:enum, none with //dovela:noenum, and otherwise the constants that
// detect finds (the default rule, or nil for a type that encodes itself).
func (b *schemaBuilder) enumOf(n *types.Named, detect func(*types.Named) []string) []string {
	switch d := b.a.typeDirectives(n.Origin().Obj()); {
	case d == nil:
	case d.noEnum:
		return nil
	case d.enum != nil:
		return slices.Clone(d.enum)
	case d.enumSet:
		return constantValues(n)
	}
	if detect == nil {
		return nil
	}
	return detect(n)
}

// declaredKind returns the kind of rules (RuleKind) that fits the JSON type
// that //dovela:schema declares for t, when t, or the type it points to, has
// the directive.
func (b *schemaBuilder) declaredKind(t types.Type) (kind string, declared *model.Schema) {
	n := namedOf(t)
	if n == nil {
		return "", nil
	}
	d := b.a.typeDirectives(n.Origin().Obj())
	if d == nil || d.schema == nil {
		return "", nil
	}
	switch d.schema.Type {
	case "string":
		kind = "string"
	case "integer", "number":
		kind = "number"
	case "boolean":
		kind = "bool"
	case "array":
		kind = "list"
	case "object":
		kind = "map"
	}
	return kind, d.schema
}

// applyRules is applyRules for a field of type t. For a type with
// //dovela:schema, a rule adds its constraint only when it is a rule of the
// declared JSON type: the others bound the Go value, which the document does
// not show.
func (b *schemaBuilder) applyRules(s *model.Schema, t types.Type, rules []ValidationRule) {
	if kind, declared := b.declaredKind(t); declared != nil && kind != RuleKind(t) {
		return
	}
	applyRules(s, t, rules)
}

// literal is literal for a field of type t. For a type with //dovela:schema,
// the text of the tag is read as the declared JSON type.
func (b *schemaBuilder) literal(t types.Type, v string) any {
	_, declared := b.declaredKind(t)
	if declared == nil {
		return literal(t, v)
	}
	switch declared.Type {
	case "string":
		return v
	case "integer":
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			return n
		}
	case "number":
		// A number that JSON carries: not NaN or an infinity, which
		// ParseFloat reads and no document can hold.
		if f, err := strconv.ParseFloat(v, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
	case "boolean":
		if x, err := strconv.ParseBool(v); err == nil {
			return x
		}
	default:
		var x any
		if json.Unmarshal([]byte(v), &x) == nil {
			return x
		}
	}
	return v
}
