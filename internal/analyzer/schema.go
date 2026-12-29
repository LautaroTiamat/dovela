package analyzer

import (
	"encoding/json"
	"fmt"
	"go/constant"
	"go/types"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// schemaBuilder converts Go types to JSON Schemas, registering named structs
// as reusable components.
type schemaBuilder struct {
	a       *analysis
	scope   ruleScope         // which validate tags count (rules_scope.go)
	byType  map[string]string // type identity string -> component name
	names   map[string]string // component name -> type identity string
	schemas map[string]*model.Schema
	order   []string
	open    map[*types.Named]bool // named types being expanded, to stop at recursive ones
	// dirs holds what the directives of each type declaration say
	// (//dovela:schema, //dovela:enum, //dovela:noenum), read once.
	dirs map[*types.TypeName]*typeDirs
	// types holds the type of each component that is built from the fields
	// of a struct. exactRequired and exactNullable are
	// schemas.responseRequired and schemas.responseNullable of dovela.json:
	// only finish sets them, while it builds again the types that are only
	// sent, so every schema built before it is the one of a program
	// without them.
	types                        map[string]*types.Named
	exactRequired, exactNullable bool
	// asParam is set while paramSchema builds the schema of a parameter.
	asParam bool
}

func newSchemaBuilder(a *analysis) *schemaBuilder {
	return &schemaBuilder{a: a, byType: map[string]string{}, names: map[string]string{}, schemas: map[string]*model.Schema{}, open: map[*types.Named]bool{}}
}

// list returns the components in a stable order.
func (b *schemaBuilder) list() []model.Schema {
	names := append([]string(nil), b.order...)
	sort.Strings(names)
	out := make([]model.Schema, 0, len(names))
	for _, n := range names {
		out = append(out, *b.schemas[n])
	}
	return out
}

// ref returns a reference to t: a component name for named structs, an inline
// schema otherwise.
func (b *schemaBuilder) ref(t types.Type) *model.TypeRef {
	s := b.schema(t, nil, "", "")
	r := &model.TypeRef{GoType: typeName(t)}
	if s.Ref != "" && !s.Nullable {
		r.Name = s.Ref
		return r
	}
	r.Schema = &s
	return r
}

// bodyRef is ref for the body of a request, whose field may have rules: a list
// with a minimum. It is never null, even when its type is a pointer.
func (b *schemaBuilder) bodyRef(t types.Type, rules []ValidationRule) *model.TypeRef {
	r := b.ref(t)
	if r.Schema == nil {
		return r
	}
	b.applyRules(r.Schema, t, rules)
	if r.Schema.Nullable { // a body of null is refused, as a missing one
		r.Schema.Nullable = false
		if r.Schema.Ref != "" {
			r.Name, r.Schema = r.Schema.Ref, nil
		}
	}
	return r
}

// paramSchema builds the schema of a path/query/header parameter.
//
// A parameter is read from text by the kind of its Go type, never through the
// methods that encode the type in JSON. So what //dovela:schema, or the
// values of //dovela:enum on a type that encodes itself, say about the JSON
// of the type is not said of a parameter: it is documented as what the
// server reads (named).
func (b *schemaBuilder) paramSchema(t types.Type, rules []ValidationRule, example, def string) model.Schema {
	b.asParam = true
	defer func() { b.asParam = false }()
	return b.schema(t, rules, example, def)
}

// paramKind returns the schema of a parameter of type n when the directives
// of n describe a JSON form that the parameter does not have: the schema of
// the Go kind, which is what the server reads. ok is false for every other
// type, whose parameter schema is the one it always had.
func (b *schemaBuilder) paramKind(n *types.Named) (s model.Schema, ok bool) {
	d := b.a.typeDirectives(n.Origin().Obj())
	if d == nil || d.schema == nil && !(d.enum != nil && hasMarshal(n)) {
		return model.Schema{}, false
	}
	basic, isBasic := n.Underlying().(*types.Basic)
	if !isBasic {
		return model.Schema{}, false
	}
	s = basicSchema(basic)
	s.Description = b.typeDoc(n)
	return s, true
}

func typeKey(t types.Type) string { return types.TypeString(t, nil) }

// componentName chooses a unique, readable name for a named type.
func (b *schemaBuilder) componentName(n *types.Named) string {
	key := typeKey(n)
	if name, ok := b.byType[key]; ok {
		return name
	}
	name := n.Obj().Name()
	if args := n.TypeArgs(); args != nil && args.Len() > 0 {
		var parts []string
		for i := 0; i < args.Len(); i++ {
			parts = append(parts, shortName(args.At(i)))
		}
		name += "Of" + strings.Join(parts, "And")
	}
	name = asciiName(name)
	if prev, taken := b.names[name]; taken && prev != key {
		name = asciiName(upperFirst(n.Obj().Pkg().Name())) + name
		for i := 2; b.names[name] != "" && b.names[name] != key; i++ {
			name = asciiName(n.Obj().Name()) + strconv.Itoa(i)
		}
	}
	b.byType[key], b.names[name] = name, key
	return name
}

// asciiName writes a Go name with the characters that OpenAPI allows in the
// name of a component, A-Z a-z 0-9 . _ -: Dirección is Direccion.
func asciiName(name string) string {
	const accented, plain = "áàâäãåéèêëíìîïóòôöõúùûüñçýÿÁÀÂÄÃÅÉÈÊËÍÌÎÏÓÒÔÖÕÚÙÛÜÑÇÝ", "aaaaaaeeeeiiiiooooouuuuncyyAAAAAAEEEEIIIIOOOOOUUUUNCY"
	var b strings.Builder
	for _, r := range name {
		switch i := strings.IndexRune(accented, r); {
		case r < utf8.RuneSelf:
			b.WriteRune(r)
		case i >= 0:
			b.WriteByte(plain[utf8.RuneCountInString(accented[:i])])
		default:
			fmt.Fprintf(&b, "u%04X", r)
		}
	}
	return b.String()
}

func shortName(t types.Type) string {
	switch x := types.Unalias(t).(type) {
	case *types.Named:
		return x.Obj().Name()
	case *types.Pointer:
		return shortName(x.Elem())
	case *types.Slice:
		return shortName(x.Elem()) + "List"
	case *types.Map:
		return shortName(x.Elem()) + "Map"
	case *types.Basic:
		return upperFirst(x.Name())
	}
	return "Value"
}

// upperFirst puts the first letter of an identifier in title case. For
// identifiers it gives what the deprecated strings.Title gave, which named
// these schemas before, so the names do not change.
func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToTitle(r)) + s[n:]
}

// lowerFirst puts the first letter of s in lower case.
func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToLower(r)) + s[n:]
}

// schema converts t. rules/example/def decorate the result (field-level data).
func (b *schemaBuilder) schema(t types.Type, rules []ValidationRule, example, def string) model.Schema {
	var s model.Schema
	switch x := types.Unalias(t).(type) {
	case *types.Pointer:
		s = b.schema(x.Elem(), nil, "", "")
		if s.Ref != "" {
			s = model.Schema{Ref: s.Ref}
		}
		s.Nullable = true
	case *types.Named:
		s = b.named(x)
	case *types.Basic:
		s = basicSchema(x)
	case *types.Slice:
		if e, ok := x.Elem().Underlying().(*types.Basic); ok && e.Kind() == types.Byte {
			s = model.Schema{Type: "string", Format: "byte", Nullable: b.exactNullable}
			break
		}
		items := b.schema(x.Elem(), nil, "", "")
		s = model.Schema{Type: "array", Items: &items, Nullable: b.exactNullable} // a nil list is null
	case *types.Array:
		items := b.schema(x.Elem(), nil, "", "")
		n := int(x.Len())
		s = model.Schema{Type: "array", Items: &items, MinItems: &n, MaxItems: &n}
	case *types.Map:
		v := b.schema(x.Elem(), nil, "", "")
		s = model.Schema{Type: "object", AdditionalProperties: &v, Nullable: b.exactNullable} // a nil map is null
	case *types.Struct:
		s = b.structSchema(x, nil)
	case *types.Interface:
		s = model.Schema{Description: "Any JSON value."}
	default:
		s = model.Schema{}
	}
	s.GoType = typeName(t)
	b.applyRules(&s, t, rules)
	if example != "" {
		s.Example = b.literal(t, example)
	}
	if def != "" {
		s.Default = b.literal(t, def)
	}
	if list, ok := types.Unalias(t).Underlying().(*types.Slice); ok && s.Type == "array" {
		// The tag of a list may hold one element: that is how the default of a
		// repeated query parameter is written.
		if _, ok := s.Example.([]any); example != "" && !ok {
			s.Example = []any{b.literal(list.Elem(), example)}
		}
		if def != "" {
			s.Default = []any{b.literal(list.Elem(), def)}
		}
	}
	return s
}

func basicSchema(x *types.Basic) model.Schema {
	switch {
	case x.Info()&types.IsBoolean != 0:
		return model.Schema{Type: "boolean"}
	case x.Info()&types.IsInteger != 0:
		s := model.Schema{Type: "integer"}
		switch x.Kind() {
		case types.Int32, types.Int16, types.Int8, types.Uint8, types.Uint16:
			s.Format = "int32"
		case types.Uint, types.Uint64:
			s.Format = model.FormatUint64
		default:
			s.Format = "int64"
		}
		if x.Info()&types.IsUnsigned != 0 {
			zero := 0.0
			s.Minimum = &zero
		}
		return s
	case x.Info()&types.IsFloat != 0:
		f := "double"
		if x.Kind() == types.Float32 {
			f = "float"
		}
		return model.Schema{Type: "number", Format: f}
	case x.Info()&types.IsString != 0:
		return model.Schema{Type: "string"}
	}
	return model.Schema{}
}

// named converts a named type: well-known types inline, structs as components,
// other named types as their underlying schema plus enum values found in
// constants of that type.
func (b *schemaBuilder) named(n *types.Named) model.Schema {
	if b.asParam {
		if s, ok := b.paramKind(n); ok {
			return s
		}
	}
	if s, ok := b.override(n); ok {
		// //dovela:schema says what the type writes. The schema stays
		// where it was: a struct is a component under its name, any other
		// type is inline.
		if _, isStruct := n.Underlying().(*types.Struct); !isStruct {
			return s
		}
		name := b.componentName(n)
		if _, done := b.schemas[name]; !done {
			s.Name, s.GoType = name, typeName(n)
			b.schemas[name] = &s
			b.order = append(b.order, name)
		}
		return model.Schema{Ref: name}
	}
	if o := n.Obj(); o.Pkg() != nil {
		switch o.Pkg().Path() + "." + o.Name() {
		case "time.Time":
			return model.Schema{Type: "string", Format: "date-time"}
		case "time.Duration":
			return model.Schema{Type: "integer", Format: "int64", Description: "Duration in nanoseconds."}
		case "encoding/json.Number":
			return model.Schema{Type: "number"}
		case "encoding/json.RawMessage", "encoding/json/jsontext.Value":
			// One type under two names: since Go 1.27 json.RawMessage is an
			// alias of jsontext.Value, and the documents must not depend on
			// the version of Go that generated them.
			return model.Schema{Description: "Any JSON value."}
		case "gorm.io/gorm.DeletedAt":
			return model.Schema{Type: "string", Format: "date-time", Nullable: true}
		}
	}
	if _, ok := n.Underlying().(*types.Struct); ok {
		name := b.componentName(n)
		if _, done := b.schemas[name]; !done {
			b.schemas[name] = &model.Schema{Name: name} // placeholder breaks recursion
			b.order = append(b.order, name)
			if b.types == nil {
				b.types = map[string]*types.Named{}
			}
			b.types[name] = n
			s := b.structSchema(n.Underlying().(*types.Struct), n)
			if len(s.Properties) == 0 {
				s = opaque(n, s)
			}
			s.Name, s.GoType = name, typeName(n)
			s.Description = b.typeDoc(n)
			*b.schemas[name] = s
		}
		return model.Schema{Ref: name}
	}
	if hasMarshal(n) {
		return model.Schema{Type: "string", Description: b.typeDoc(n), Enum: b.enumOf(n, nil)}
	}
	if b.open[n] { // type Tree map[string]Tree
		return model.Schema{Description: "Nested " + n.Obj().Name() + "."}
	}
	b.open[n] = true
	s := b.schema(n.Underlying(), nil, "", "")
	delete(b.open, n)
	s.Description = b.typeDoc(n)
	if enum := b.enumOf(n, b.enumValues); len(enum) > 0 {
		s.Enum = enum
	}
	return s
}

// opaque replaces the schema s of a struct without JSON fields that encodes
// itself: an amount, or a struct that embeds time.Time.
func opaque(n *types.Named, s model.Schema) model.Schema {
	method := func(name string) types.Object {
		obj, _, _ := types.LookupFieldOrMethod(types.NewPointer(n), true, n.Obj().Pkg(), name)
		return obj
	}
	switch m := method("MarshalJSON"); {
	case m != nil && m.Pkg() != nil && m.Pkg().Path() == "time":
		return model.Schema{Type: "string", Format: "date-time"}
	case m != nil:
		return model.Schema{}
	case method("MarshalText") != nil:
		return model.Schema{Type: "string"}
	}
	return s
}

func (b *schemaBuilder) typeDoc(n *types.Named) string {
	td := b.a.types_[n.Origin().Obj()]
	if td == nil {
		return ""
	}
	doc := docText(td.spec.Doc)
	if doc == "" && len(td.gen.Specs) == 1 {
		doc = docText(td.gen.Doc)
	}
	return firstSentence(doc, n.Obj().Name())
}

// enumValues collects the constants of type n declared in its package.
func (b *schemaBuilder) enumValues(n *types.Named) []string {
	pkg := n.Obj().Pkg()
	if pkg == nil {
		return nil
	}
	var out []string
	integers := 0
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
			integers++
		}
	}
	if integers == 1 {
		return nil // a limit, such as const MaxPrice Cents = 1000000
	}
	sort.Strings(out)
	return out
}

// structSchema converts struct fields following encoding/json rules.
func (b *schemaBuilder) structSchema(st *types.Struct, owner *types.Named) model.Schema {
	defer b.enter(owner)()
	s := model.Schema{Type: "object"}
	b.structFields(&s, st, owner, ShadowedFields(st), "", map[*types.Named]bool{owner: true})
	return s
}

// structFields adds the fields of st to s. shadowed are the fields of the
// outer struct that encoding/json ignores, at is the path of st in it, and
// open holds the embedded types on the way, which may lead back to themselves.
func (b *schemaBuilder) structFields(s *model.Schema, st *types.Struct, owner *types.Named, shadowed map[string]bool, at string, open map[*types.Named]bool) {
	docs := map[string]string{}
	if owner != nil {
		docs = b.a.fieldDocs(owner.Origin())
	}
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		tag := reflect.StructTag(st.Tag(i))
		jsonTag := tag.Get("json")
		name, opts, _ := strings.Cut(jsonTag, ",")
		if name == "-" && opts == "" {
			continue
		}
		if f.Embedded() && name == "" {
			// encoding/json flattens embedded structs and pointers to them.
			et, ptr := f.Type(), false
			if p, ok := types.Unalias(et).(*types.Pointer); ok {
				et, ptr = p.Elem(), true
			}
			if es, ok := et.Underlying().(*types.Struct); ok {
				en := namedOf(et)
				if en != nil && open[en] {
					continue
				}
				open[en] = true
				var inner model.Schema
				b.structFields(&inner, es, en, shadowed, at+f.Name()+".", open)
				delete(open, en)
				s.Properties = append(s.Properties, inner.Properties...)
				if !ptr { // a nil pointer leaves all of its fields out
					s.Required = append(s.Required, inner.Required...)
				}
				continue
			}
		}
		if !f.Exported() || shadowed[at+f.Name()] {
			continue
		}
		if name == "" {
			name = f.Name()
		}
		levels := b.fieldRules(tag.Get("validate"))
		rules := firstLevel(levels)
		ps := b.schema(f.Type(), rules, tag.Get("example"), tag.Get("default"))
		applyElemRules(&ps, f.Type(), levels)
		if b.exactNullable {
			ps.Nullable = exactNull(f.Type(), opts, ps.Nullable)
		}
		// A rule checks what a request brings. While finish builds again a
		// type that is only sent, with schemas.responseNullable, nothing
		// enforces it: the schema says what encoding/json writes.
		if hasRule(rules, "required") && !b.exactNullable {
			ps.Nullable = false // null fails the rule
		}
		desc := tag.Get("doc")
		if desc == "" {
			desc = docs[f.Name()]
		}
		if desc != "" {
			if ps.Ref != "" {
				ps = model.Schema{Ref: ps.Ref, Nullable: ps.Nullable, Description: desc}
			} else {
				ps.Description = desc
			}
		}
		if strings.Contains(opts, "string") && ps.Type != "string" {
			ps.Type, ps.Format = "string", ""
		}
		s.Properties = append(s.Properties, model.Property{Name: name, Schema: ps})
		// With schemas.responseRequired, what encoding/json always writes:
		// a field that no option of its tag leaves out, whatever its rules
		// say, since nothing checks them on what the service sends.
		if required := hasRule(rules, "required"); !b.exactRequired && required || b.exactRequired && !leftOut(opts) {
			s.Required = append(s.Required, name)
		}
	}
}

func applyRules(s *model.Schema, t types.Type, rules []ValidationRule) {
	kind := RuleKind(t)
	for _, r := range rules {
		switch r.Name {
		case "min", "max", "len":
			switch kind {
			case "string":
				n, _ := strconv.Atoi(r.Arg)
				if r.Name != "max" {
					s.MinLength = &n
				}
				if r.Name != "min" {
					s.MaxLength = &n
				}
			case "list":
				n, _ := strconv.Atoi(r.Arg)
				if r.Name != "max" {
					s.MinItems = &n
				}
				if r.Name != "min" {
					s.MaxItems = &n
				}
			case "map": // a JSON object: its size counts properties
				n, _ := strconv.Atoi(r.Arg)
				if r.Name != "max" {
					s.MinProperties = &n
				}
				if r.Name != "min" {
					s.MaxProperties = &n
				}
			case "number":
				f, _ := strconv.ParseFloat(r.Arg, 64)
				if r.Name == "min" {
					s.Minimum = &f
				} else {
					s.Maximum = &f
				}
			}
		case "oneof":
			s.Enum = strings.Fields(r.Arg)
		case "email":
			s.Format = "email"
		case "url":
			s.Format = "uri"
		case "pattern":
			s.Pattern = r.Arg
		default:
			applyNewRule(s, kind, r)
		}
	}
	applyMaxUTF16(s, kind, rules)
}

// literal converts a tag literal to a typed JSON value for examples/defaults.
func literal(t types.Type, v string) any {
	switch RuleKind(t) {
	case "number":
		// Integers as they are: a float64 rounds the ones above 2^53.
		if b, ok := scalarOf(t).Underlying().(*types.Basic); ok && b.Info()&types.IsInteger != 0 {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				return n
			}
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				return n
			}
		}
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	case "bool":
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	case "string", "time":
		if n := namedOf(t); n != nil && typeKey(n) == "encoding/json.Number" && json.Valid([]byte(v)) {
			return json.Number(v)
		}
		return v
	default:
		var x any
		if json.Unmarshal([]byte(v), &x) == nil {
			return x
		}
	}
	return v
}
