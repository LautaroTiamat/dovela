package analyzer

import (
	"go/types"
	"reflect"
	"sort"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// Where the validate tags of v1.3.0 count.
//
// Release v1.2.0 read a validate tag in two ways. Where a request reads the
// value (a parameter, a JSON body, the message of a WebSocket), a tag that
// did not parse stopped the analysis or the generation. In the schema of a
// struct, which is built for every type, also for one that is only sent, a
// tag that did not parse was ignored as a whole, required included. So an
// application may return a type whose tags are those of another library
// (validate:"required,uuid", validate:"gt=0") and build with v1.2.0.
//
// The schemas of existing endpoints do not change, so the rule names that
// came with v1.3.0 count only where v1.2.0 refused them: in the parameters,
// in the body field itself, and in the struct types whose fields the
// generated validation checks (validatedTypes). Everywhere else a v1.3.0 tag
// is still ignored as a whole.

// ruleScope is the part of the schema builder that decides it.
type ruleScope struct {
	// honour says whether the struct being converted takes v1.3.0 tags.
	// structSchema sets it for a named struct; an anonymous struct has the
	// one of the type or of the body that contains it.
	honour bool
	// current is the component being built, or nil outside of one.
	current *types.Named
	// deferred are the components in which a v1.3.0 tag was ignored, by
	// name. A type may be built as an output before a later route reads it
	// as a body, so settleRules builds again the ones that a request reads.
	deferred map[string]*types.Named
	// settled is set once every route is known: only then is the set of the
	// types that a request reads complete.
	settled bool

	read, validated map[string]bool
}

// enter starts the conversion of the struct of owner and returns the function
// that ends it. With a nil owner, an anonymous struct, nothing changes.
func (b *schemaBuilder) enter(owner *types.Named) func() {
	if owner == nil {
		return func() {}
	}
	honour, current := b.scope.honour, b.scope.current
	b.scope.honour, b.scope.current = b.honours(owner), owner
	return func() { b.scope.honour, b.scope.current = honour, current }
}

// honours reports whether the struct type n takes v1.3.0 tags: it is a type
// that a request reads, and one whose fields generated validation checks.
// Before every route is known the answer is no, and settleRules corrects it.
func (b *schemaBuilder) honours(n *types.Named) bool {
	if !b.scope.settled {
		return false
	}
	key := typeKey(n)
	return b.a.readTypes()[key] && b.a.validatedTypes()[key]
}

// fieldRules returns the levels of the validate tag of a struct field, for
// its schema. A tag that does not parse is ignored, as it always was. So is a
// v1.3.0 tag outside the types that take them, which is what v1.2.0 did with
// it: it did not know its rules.
func (b *schemaBuilder) fieldRules(tag string) [][]ValidationRule {
	if rules, err := parseRules120(tag); err == nil {
		if rules == nil {
			return nil
		}
		return [][]ValidationRule{rules}
	}
	levels, err := ParseRuleLevels(tag)
	if err != nil {
		return nil
	}
	if b.scope.honour {
		return levels
	}
	if n := b.scope.current; n != nil && !b.scope.settled {
		if b.scope.deferred == nil {
			b.scope.deferred = map[string]*types.Named{}
		}
		b.scope.deferred[b.componentName(n)] = n
	}
	return nil
}

// readBodyRef is bodyRef for a body field with the levels of its tag. The
// field is read from a request, so the anonymous structs of its type take
// v1.3.0 tags; the named ones are decided one by one.
func (b *schemaBuilder) readBodyRef(t types.Type, levels [][]ValidationRule) *model.TypeRef {
	honour := b.scope.honour
	b.scope.honour = true
	defer func() { b.scope.honour = honour }()
	r := b.bodyRef(t, firstLevel(levels))
	if r.Schema != nil {
		applyElemRules(r.Schema, t, levels)
	}
	return r
}

// settleRules builds again, in place, the components in which a v1.3.0 tag
// was ignored and whose type a request reads. It runs once every route is
// known, before the components are listed. The name, the Go type and the
// description of a component stay; the named structs inside it are components
// already, so none is created.
func (b *schemaBuilder) settleRules() {
	b.scope.settled = true
	names := make([]string, 0, len(b.scope.deferred))
	for name := range b.scope.deferred {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		n, old := b.scope.deferred[name], b.schemas[name]
		st, ok := n.Underlying().(*types.Struct)
		if !ok || old == nil || !b.honours(n) {
			continue
		}
		s := b.structSchema(st, n)
		if len(s.Properties) == 0 {
			s = opaque(n, s)
		}
		s.Name, s.GoType, s.Description = old.Name, old.GoType, old.Description
		*old = s
	}
}

// readTypes returns the named struct types that a request reads, keyed by
// typeKey: every one reachable from the type of a JSON body field or from the
// message type of a WebSocket, through pointers, slices, arrays, map values,
// the struct fields that JSON encodes (exported and not json:"-"; embedded
// structs included) and type arguments. It is computed once, from the routes
// that were accepted, so it is complete only when all of them are known.
func (a *analysis) readTypes() map[string]bool {
	a.readSets()
	return a.schemas.scope.read
}

// validatedTypes returns the types of readTypes whose fields the generated
// validation checks: the named structs that the generator reaches from a body
// or a message the way it walks them (see value and fields in
// internal/codegen), which is through pointers, slices, arrays, map values
// and the fields that it validates. It leaves out what readTypes holds
// besides: a type that is only a type argument, and the type of a field that
// encoding/json reads but no validation reaches, because another field has
// its JSON name or its Go name.
//
// These are the types on which release v1.2.0 refused a tag with a rule it
// did not know (the analysis with DOV107, or the generation), so the rules of
// v1.3.0 are free to mean something on them. On every other type such a tag
// was accepted and ignored, and stays so.
func (a *analysis) validatedTypes() map[string]bool {
	a.readSets()
	return a.schemas.scope.validated
}

// readSets computes readTypes and validatedTypes.
func (a *analysis) readSets() {
	sc := &a.schemas.scope
	if sc.read != nil {
		return
	}
	sc.read, sc.validated = map[string]bool{}, map[string]bool{}
	open := map[string]bool{}
	for _, r := range a.routes {
		if r.Message != nil {
			readWalk(r.Message, sc.read, open)
			validatedWalk(r.Message, sc.validated, open)
		}
		if r.Input == nil {
			continue
		}
		for _, f := range r.Input.Fields {
			if f.Source == InBody && !f.Upload {
				readWalk(f.Type, sc.read, open)
				validatedWalk(f.Type, sc.validated, open)
			}
		}
	}
}

// readWalk adds to read the named struct types reachable from t. open holds
// the named types that are not structs and are being walked, which may lead
// back to themselves (type Tree map[string]Tree).
func readWalk(t types.Type, read, open map[string]bool) {
	switch x := types.Unalias(t).(type) {
	case *types.Pointer:
		readWalk(x.Elem(), read, open)
	case *types.Slice:
		readWalk(x.Elem(), read, open)
	case *types.Array:
		readWalk(x.Elem(), read, open)
	case *types.Map:
		readWalk(x.Elem(), read, open)
	case *types.Named:
		key := typeKey(x)
		if read[key] || open[key] {
			return
		}
		for i := 0; i < x.TypeArgs().Len(); i++ {
			readWalk(x.TypeArgs().At(i), read, open)
		}
		if st, ok := x.Underlying().(*types.Struct); ok {
			read[key] = true
			readFields(st, read, open)
			return
		}
		open[key] = true
		readWalk(x.Underlying(), read, open)
		delete(open, key)
	case *types.Struct:
		readFields(x, read, open)
	}
}

// readFields walks the fields of st that JSON encodes.
func readFields(st *types.Struct, read, open map[string]bool) {
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		if name, opts, _ := strings.Cut(reflect.StructTag(st.Tag(i)).Get("json"), ","); name == "-" && opts == "" {
			continue
		}
		if !f.Exported() && !(f.Embedded() && embedsStruct(f.Type())) {
			continue
		}
		readWalk(f.Type(), read, open)
	}
}

// embedsStruct reports whether an embedded field of type t has its fields
// flattened by encoding/json: a struct, or a pointer to one.
func embedsStruct(t types.Type) bool {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	_, ok := t.Underlying().(*types.Struct)
	return ok
}

// validatedWalk adds to validated the named struct types that generated
// validation reaches from a value of type t. It follows the descent of the
// generator step by step (value in internal/codegen/routes.go), without the
// shortcut that skips a type no rule is reachable from. open holds the named
// types that are not structs and are being walked, as in readWalk.
func validatedWalk(t types.Type, validated, open map[string]bool) {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		validatedWalk(p.Elem(), validated, open)
		return
	}
	if isTime(t) {
		return
	}
	if n, ok := t.(*types.Named); ok {
		if _, isStruct := n.Underlying().(*types.Struct); !isStruct {
			key := typeKey(n)
			if open[key] {
				return
			}
			open[key] = true
			defer delete(open, key)
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Slice:
		validatedWalk(u.Elem(), validated, open)
	case *types.Array:
		validatedWalk(u.Elem(), validated, open)
	case *types.Map:
		validatedWalk(u.Elem(), validated, open)
	case *types.Struct:
		if n, ok := t.(*types.Named); ok {
			key := typeKey(n)
			if validated[key] {
				return
			}
			validated[key] = true
		}
		validatedFields(u, t, false, ShadowedFields(u), "", validated, open)
	}
}

// validatedFields follows fields in internal/codegen/routes.go: the fields of
// st, a struct of type self, that generated code validates. The fields of an
// unexported embedded struct are promoted into self; shadowed are the fields
// of the outermost struct that encoding/json ignores, and at is the path of
// st in it.
func validatedFields(st *types.Struct, self types.Type, promoted bool, shadowed map[string]bool, at string, validated, open map[string]bool) {
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		name, opts, _ := strings.Cut(reflect.StructTag(st.Tag(i)).Get("json"), ",")
		if name == "-" && opts == "" {
			continue
		}
		if f.Embedded() && name == "" {
			if es, ok := f.Type().Underlying().(*types.Struct); ok && !f.Exported() {
				validatedFields(es, self, true, shadowed, at+f.Name()+".", validated, open)
				continue
			}
			if embedsStruct(f.Type()) && f.Exported() {
				under := false
				for p := range shadowed {
					under = under || strings.HasPrefix(p, at+f.Name()+".")
				}
				if !under {
					validatedWalk(f.Type(), validated, open)
					continue
				}
				// Checked in place, without the validator of its type, which
				// would also check the shadowed fields.
				et := f.Type()
				if p, ok := types.Unalias(et).(*types.Pointer); ok {
					et = p.Elem()
				}
				validatedFields(et.Underlying().(*types.Struct), et, false, shadowed, at+f.Name()+".", validated, open)
				continue
			}
		}
		if !f.Exported() || shadowed[at+f.Name()] {
			continue
		}
		if promoted {
			if obj, _, _ := types.LookupFieldOrMethod(self, false, f.Pkg(), f.Name()); obj != f {
				continue
			}
		}
		validatedWalk(f.Type(), validated, open)
	}
}
