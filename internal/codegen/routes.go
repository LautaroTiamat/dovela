package codegen

import (
	"bytes"
	"fmt"
	"go/types"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
)

// routesFile renders one route adapter per endpoint plus the validators of
// the body types they decode.
func (g *generator) routesFile() ([]byte, error) {
	if len(g.res.Routes) == 0 {
		return nil, nil
	}
	im := g.imports()
	vg := &validation{g: g, im: im, rt: im.add(dovelaModule+"/rt", "rt"), funcs: map[string]string{}, patterns: map[string]string{}, memo: map[string]bool{}}
	httpN := im.add("net/http", "http")
	dovelaN := im.add(dovelaModule, "dovela")
	traceN := im.add(dovelaModule+"/trace", "trace")

	var b bytes.Buffer
	for i, r := range g.res.Routes {
		g.route(&b, vg, r, g.routeFuncs[i], httpN, dovelaN, traceN)
	}
	for len(vg.queue) > 0 {
		n := vg.queue[0]
		vg.queue = vg.queue[1:]
		vg.validatorFunc(&b, n)
	}
	if vg.err != nil {
		return nil, vg.err
	}
	if len(vg.patOrder) > 0 {
		re := im.add("regexp", "regexp")
		b.WriteString("// Patterns of validate:\"pattern=...\" rules, compiled once.\nvar (\n")
		for _, p := range vg.patOrder {
			fmt.Fprintf(&b, "\t%s = %s.MustCompile(%s)\n", vg.patterns[p], re, strconv.Quote(p))
		}
		b.WriteString(")\n")
	}
	return g.file(RoutesFile, im, &b, "")
}

func (g *generator) route(b *bytes.Buffer, vg *validation, r *analyzer.Route, fn, httpN, dovelaN, traceN string) {
	ep := r.Endpoint
	im, rt := vg.im, vg.rt
	handlerNode := g.res.Graph.Handlers[r.Handler]
	fmt.Fprintf(b, "// %s serves %s: %s %s.\n", fn, ep.ID, ep.Method, ep.Path)
	fmt.Fprintf(b, "func %s(h %s) %s.Route {\n", fn, im.typ(handlerNode.Result), dovelaN)
	fmt.Fprintf(b, "\treturn %s.Route{\n\t\tID: %q,\n\t\tMethod: %q,\n\t\tPath: %q,\n\t\tSecurity: %q,\n", dovelaN, ep.ID, ep.Method, ep.Path, ep.Security)
	if len(ep.Scopes) > 0 {
		q := make([]string, len(ep.Scopes))
		for i, s := range ep.Scopes {
			q[i] = strconv.Quote(s)
		}
		fmt.Fprintf(b, "\t\tScopes: []string{%s},\n", strings.Join(q, ", "))
	}
	fmt.Fprintf(b, "\t\tHandle: func(w %s.ResponseWriter, r *%s.Request) error {\n", httpN, httpN)

	var body strings.Builder
	call := "ctx"
	if in := r.Input; in != nil {
		call = "ctx, in"
		fmt.Fprintf(&body, "var in %s\n", im.typ(in.Type))
		var bind, check strings.Builder
		hasQuery := false
		var bodyField *analyzer.InputField
		for _, f := range in.Fields {
			if f.Source == analyzer.InBody {
				bodyField = f
				continue
			}
			if f.Source == analyzer.InQuery {
				hasQuery = true
			}
			vg.bind(&bind, f, "q")
			if f.Text {
				vg.textValue(&check, f)
			} else {
				vg.value(&check, f.Type, "in."+f.GoPath, strconv.Quote(f.Param), f.Rules, true)
			}
		}
		if bodyField != nil && !bodyField.Upload {
			vg.value(&check, bodyField.Type, "in."+bodyField.GoPath, `""`, bodyField.Rules, true)
		}
		needV := bind.Len() > 0 || check.Len() > 0
		if needV {
			fmt.Fprintf(&body, "v := %s.NewViolations(r)\n", rt)
		}
		if hasQuery {
			body.WriteString("q := r.URL.Query()\n")
		}
		body.WriteString(bind.String())
		switch {
		case bodyField != nil && bodyField.Upload:
			fmt.Fprintf(&body, "if err := %s.ReadUpload(r, &in.%s%s); err != nil {\nreturn err\n}\n", dovelaN, bodyField.GoPath, fileTypesArgs(ep.UploadTypes))
		case bodyField != nil:
			fmt.Fprintf(&body, "if err := %s.DecodeJSON(r, &in.%s); err != nil {\nreturn err\n}\n", rt, bodyField.GoPath)
		}
		body.WriteString(check.String())
		if needV {
			body.WriteString("if err := v.Err(); err != nil {\nreturn err\n}\n")
		}
	}
	fmt.Fprintf(&body, "ctx, span := %s.Start(r.Context(), %s.LayerInbound, %q)\n", traceN, traceN, ep.Handler)
	method := r.Method.Name()
	noBody := ep.Status == http.StatusNoContent || ep.Status == http.StatusResetContent
	switch {
	case r.File && r.Response:
		fmt.Fprintf(&body, "out, err := h.%s(%s)\nspan.End(err)\nif err != nil {\nreturn err\n}\nreturn %s.ServeFile(w, r, %d, out.Status, out.Header, out.Body%s)\n", method, call, dovelaN, ep.Status, fileTypesArgs(ep.FileTypes))
	case r.File:
		fmt.Fprintf(&body, "out, err := h.%s(%s)\nspan.End(err)\nif err != nil {\nreturn err\n}\nreturn %s.ServeFile(w, r, %d, 0, nil, out%s)\n", method, call, dovelaN, ep.Status, fileTypesArgs(ep.FileTypes))
	case noBody && r.Output != nil && !r.Response && !r.Stream:
		fmt.Fprintf(&body, "_, err := h.%s(%s)\nspan.End(err)\nif err != nil {\nreturn err\n}\nreturn %s.WriteEmpty(w, %d)\n", method, call, rt, ep.Status)
	case r.Output == nil:
		fmt.Fprintf(&body, "err := h.%s(%s)\nspan.End(err)\nif err != nil {\nreturn err\n}\nreturn %s.WriteEmpty(w, %d)\n", method, call, rt, ep.Status)
	case r.Message != nil:
		fmt.Fprintf(&body, "out, err := h.%s(%s)\nspan.End(err)\nif err != nil {\nreturn err\n}\n", method, call)
		var check strings.Builder
		vg.value(&check, r.Message, "(*in)", `""`, nil, true)
		fmt.Fprintf(&body, "return %s.ServeSocket(w, r, %q, out, func(r *%s.Request, message []byte, in *%s) error {\n", dovelaN, ep.Handler+" message", httpN, im.typ(r.Message))
		if check.Len() == 0 {
			fmt.Fprintf(&body, "return %s.DecodeMessage(r, message, in)\n})\n", rt)
		} else {
			fmt.Fprintf(&body, "if err := %s.DecodeMessage(r, message, in); err != nil {\nreturn err\n}\nv := %s.NewViolations(r)\n%sreturn v.Err()\n})\n", rt, rt, check.String())
		}
	case r.Stream:
		fmt.Fprintf(&body, "out, err := h.%s(%s)\nspan.End(err)\nif err != nil {\nreturn err\n}\nreturn %s.ServeEvents(w, r, out)\n", method, call, dovelaN)
	case r.Response:
		fmt.Fprintf(&body, "out, err := h.%s(%s)\nspan.End(err)\nif err != nil {\nreturn err\n}\nreturn %s.WriteResponse(w, %d, out.Status, out.Header, out.Body)\n", method, call, rt, ep.Status)
	default:
		fmt.Fprintf(&body, "out, err := h.%s(%s)\nspan.End(err)\nif err != nil {\nreturn err\n}\nreturn %s.WriteJSON(w, %d, out)\n", method, call, rt, ep.Status)
	}
	b.WriteString(body.String())
	b.WriteString("\t\t},\n\t}\n}\n\n")
}

// validation emits binding and validation code.
type validation struct {
	g        *generator
	im       *imports
	rt       string
	funcs    map[string]string // type key -> validator function
	queue    []*types.Named
	patterns map[string]string // expression -> variable
	patOrder []string
	memo     map[string]bool // has, by type
	loops    int
	err      error
}

// ───────────────────────────── binding ─────────────────────────────

// parseFunc returns the rt parser for the scalar type t of the parameter f.
func (vg *validation) parseFunc(f *analyzer.InputField, t types.Type) string {
	switch {
	case f.Text:
		return vg.rt + ".ParseText"
	case f.Date:
		return vg.rt + ".ParseDate"
	}
	if isTimeType(t) {
		return vg.rt + ".ParseTime"
	}
	b := t.Underlying().(*types.Basic)
	switch {
	case b.Info()&types.IsBoolean != 0:
		return vg.rt + ".ParseBool"
	case b.Info()&types.IsUnsigned != 0:
		return vg.rt + ".ParseUint"
	case b.Info()&types.IsInteger != 0:
		return vg.rt + ".ParseInt"
	case b.Info()&types.IsFloat != 0:
		return vg.rt + ".ParseFloat"
	default:
		return vg.rt + ".ParseString"
	}
}

// bind emits the code that reads the parameter f into the input. values is
// the Go expression of the url.Values that a query or a form field is read
// from: "q" for the query of the request.
func (vg *validation) bind(b *strings.Builder, f *analyzer.InputField, values string) {
	target := "in." + f.GoPath
	name := strconv.Quote(f.Param)
	t := types.Unalias(f.Type)
	if s, ok := t.(*types.Slice); ok && f.CountFirst() {
		vg.bindCounted(b, f, s.Elem(), values)
		return
	}
	switch f.Source {
	case analyzer.InPath:
		fmt.Fprintf(b, "%s(v, %s, r.PathValue(%s), &%s)\n", vg.parseFunc(f, t), name, name, target)
		return
	case analyzer.InQuery, analyzer.InForm:
		if s, ok := t.(*types.Slice); ok {
			elem := s.Elem()
			b.WriteString("{\n")
			fmt.Fprintf(b, "vals := %s.Values(%s, %s)\n", vg.rt, values, name)
			if f.Default != "" {
				fmt.Fprintf(b, "if len(vals) == 0 {\nvals = []string{%s}\n}\n", strconv.Quote(f.Default))
			}
			fmt.Fprintf(b, "for i, raw := range vals {\nvar x %s\nif %s(v, %s.Index(%s, i), raw, &x) {\n%s = append(%s, x)\n}\n}\n}\n",
				vg.im.typ(elem), vg.parseFunc(f, elem), vg.rt, name, target, target)
			return
		}
		fmt.Fprintf(b, "if raw, ok := %s.Lookup(%s, %s); ok {\n", vg.rt, values, name)
	case analyzer.InHeader:
		fmt.Fprintf(b, "if raw := r.Header.Get(%s); raw != \"\" {\n", name)
	case analyzer.InCookie:
		fmt.Fprintf(b, "if raw, ok := %s.Cookie(v, r, %s); ok {\n", vg.rt, name)
	}
	if p, ok := t.(*types.Pointer); ok {
		fmt.Fprintf(b, "var x %s\nif %s(v, %s, raw, &x) {\n%s = &x\n}\n", vg.im.typ(p.Elem()), vg.parseFunc(f, p.Elem()), name, target)
	} else {
		fmt.Fprintf(b, "%s(v, %s, raw, &%s)\n", vg.parseFunc(f, t), name, target)
	}
	if f.Default != "" {
		fmt.Fprintf(b, "} else {\n%s(v, %s, %s, &%s)\n", vg.parseFunc(f, t), name, strconv.Quote(f.Default), target)
	}
	b.WriteString("}\n")
}

// bindCounted emits the binding of a list in one of the forms that came with
// v1.3.0 (a comma list, a header list, a list of text values, a list of a
// form), whose elements have the type elem. The client chooses how many
// elements it sends, on some transports with no other limit, so the code
// counts them first: over the bound that the list declares, it records the
// problem of the list and converts nothing.
func (vg *validation) bindCounted(b *strings.Builder, f *analyzer.InputField, elem types.Type, values string) {
	target := "in." + f.GoPath
	name := strconv.Quote(f.Param)
	n, rule, ok := f.ListBound()
	if !ok {
		// The analyzer requires the bound: never generate a list without it.
		if vg.err == nil {
			vg.err = fmt.Errorf("the list parameter %s of %s needs a max or len rule", f.Param, f.GoPath)
		}
		return
	}
	if eb, ok := elem.Underlying().(*types.Basic); ok && eb.Kind() == types.Byte {
		// The documents describe a slice of bytes as one string, so the
		// analyzer refuses it in these forms: never generate one.
		if vg.err == nil {
			vg.err = fmt.Errorf("the list parameter %s of %s is a slice of bytes", f.Param, f.GoPath)
		}
		return
	}
	// n1 is a name that no imported package gets (see isReserved).
	b.WriteString("{\n")
	if f.Source == analyzer.InHeader {
		fmt.Fprintf(b, "vals, n1 := %s.HeaderValues(r.Header, %s, %d)\n", vg.rt, name, n)
	} else {
		fmt.Fprintf(b, "vals, n1 := %s.SplitValues(%s, %s, %s, %d)\n", vg.rt, values, name, strconv.Quote(f.Split), n)
	}
	if f.Default != "" {
		elems := f.Elems(f.Default)
		for i, e := range elems {
			elems[i] = strconv.Quote(e)
		}
		fmt.Fprintf(b, "if n1 == 0 {\nvals, n1 = []string{%s}, %d\n}\n", strings.Join(elems, ", "), len(elems))
	}
	over := "MaxItems"
	if rule == "len" {
		over = "LenItems"
	}
	fmt.Fprintf(b, "if n1 > %d {\n%s.%s(v, %s, n1, %d)\n} else if n1 > 0 {\n%s = make([]%s, 0, n1)\n", n, vg.rt, over, name, n, target, vg.im.typ(elem))
	fmt.Fprintf(b, "for i, raw := range vals {\nvar x %s\nif %s(v, %s.Index(%s, i), raw, &x) {\n%s = append(%s, x)\n}\n}\n}\n}\n",
		vg.im.typ(elem), vg.parseFunc(f, elem), vg.rt, name, target, target)
}

// textValue emits the checks of the parameter f, whose values are read with
// the UnmarshalText of their type: required and, for a list, the rules of the
// list. It never descends into the type, which may be a struct of a library
// with validate tags that mean something else.
func (vg *validation) textValue(b *strings.Builder, f *analyzer.InputField) {
	x, name := "in."+f.GoPath, strconv.Quote(f.Param)
	required := hasRule(f.Rules, "required")
	switch t := types.Unalias(f.Type).(type) {
	case *types.Pointer:
		if required {
			fmt.Fprintf(b, "%s.Required(v, %s, %s)\n", vg.rt, name, x)
		}
	case *types.Slice:
		var guarded strings.Builder // rules skipped for an empty list
		for _, r := range f.Rules {
			switch r.Name {
			case "required":
				fmt.Fprintf(b, "%s.RequiredLen(v, %s, len(%s))\n", vg.rt, name, x)
			case "min":
				fmt.Fprintf(&guarded, "%s.MinItems(v, %s, len(%s), %s)\n", vg.rt, name, x, number(r.Arg))
			case "max":
				fmt.Fprintf(&guarded, "%s.MaxItems(v, %s, len(%s), %s)\n", vg.rt, name, x, number(r.Arg))
			case "len":
				fmt.Fprintf(&guarded, "%s.LenItems(v, %s, len(%s), %s)\n", vg.rt, name, x, number(r.Arg))
			}
		}
		if guarded.Len() > 0 {
			fmt.Fprintf(b, "if len(%s) > 0 {\n%s}\n", x, guarded.String())
		}
	default:
		if required {
			vg.nonZero(b, t, x, name)
		}
	}
}

// ───────────────────────────── validation ─────────────────────────────

func isTimeType(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "time" && n.Obj().Name() == "Time"
}

func hasRule(rules []analyzer.ValidationRule, name string) bool {
	for _, r := range rules {
		if r.Name == name {
			return true
		}
	}
	return false
}

// deref turns "(*x)" back into "x" and anything else into "&x", giving the
// address of the value expression x.
func addr(x string) string {
	if strings.HasPrefix(x, "(*") && strings.HasSuffix(x, ")") {
		return x[2 : len(x)-1]
	}
	return "&" + x
}

// value emits the checks of rules on the value x (of type t) reported as
// field f (a Go expression), then descends into the value's structure.
// skipEmpty skips non-required rules on empty strings, lists and maps.
func (vg *validation) value(b *strings.Builder, t types.Type, x, f string, rules []analyzer.ValidationRule, skipEmpty bool) {
	t = types.Unalias(t)
	rt := vg.rt
	required := hasRule(rules, "required")
	if p, ok := t.(*types.Pointer); ok {
		if required {
			fmt.Fprintf(b, "%s.Required(v, %s, %s)\n", rt, f, x)
		}
		var inner strings.Builder
		var rest []analyzer.ValidationRule
		for _, r := range rules {
			if r.Name != "required" {
				rest = append(rest, r)
			}
		}
		vg.value(&inner, p.Elem(), "(*"+x+")", f, rest, false)
		if inner.Len() > 0 {
			fmt.Fprintf(b, "if %s != nil {\n%s}\n", x, inner.String())
		}
		return
	}
	kind := analyzer.RuleKind(t)
	var guarded strings.Builder // rules skipped for empty values
	switch kind {
	case "string":
		conv := x
		if !types.Identical(t, types.Typ[types.String]) {
			conv = "string(" + x + ")"
		}
		for _, r := range rules {
			switch r.Name {
			case "required":
				fmt.Fprintf(b, "%s.RequiredLen(v, %s, len(%s))\n", rt, f, x)
			case "min":
				fmt.Fprintf(&guarded, "%s.MinLen(v, %s, %s, %s)\n", rt, f, conv, number(r.Arg))
			case "max":
				fmt.Fprintf(&guarded, "%s.MaxLen(v, %s, %s, %s)\n", rt, f, conv, number(r.Arg))
			case "len":
				fmt.Fprintf(&guarded, "%s.Len(v, %s, %s, %s)\n", rt, f, conv, number(r.Arg))
			case "oneof":
				var vals []string
				for _, s := range strings.Fields(r.Arg) {
					vals = append(vals, strconv.Quote(s))
				}
				fmt.Fprintf(&guarded, "%s.OneOf(v, %s, %s, %s)\n", rt, f, x, strings.Join(vals, ", "))
			case "email":
				fmt.Fprintf(&guarded, "%s.Email(v, %s, %s)\n", rt, f, conv)
			case "url":
				fmt.Fprintf(&guarded, "%s.URL(v, %s, %s)\n", rt, f, conv)
			case "pattern":
				fmt.Fprintf(&guarded, "%s.Pattern(v, %s, %s, %s)\n", rt, f, conv, vg.pattern(r.Arg))
			}
		}
	case "number":
		var checks strings.Builder
		for _, r := range rules {
			switch r.Name {
			case "required":
				fmt.Fprintf(b, "%s.Required(v, %s, %s)\n", rt, f, x)
			case "min":
				fmt.Fprintf(&checks, "%s.Min(v, %s, %s, %s)\n", rt, f, x, number(r.Arg))
			case "max":
				fmt.Fprintf(&checks, "%s.Max(v, %s, %s, %s)\n", rt, f, x, number(r.Arg))
			case "oneof":
				vals := strings.Fields(r.Arg)
				for i := range vals {
					vals[i] = number(vals[i])
				}
				fmt.Fprintf(&checks, "%s.OneOf(v, %s, %s, %s)\n", rt, f, x, strings.Join(vals, ", "))
			}
		}
		if required && checks.Len() > 0 {
			// A missing value is reported once, as required.
			fmt.Fprintf(b, "if %s != 0 {\n%s}\n", x, checks.String())
		} else {
			b.WriteString(checks.String())
		}
	case "bool":
		if required {
			fmt.Fprintf(b, "%s.Required(v, %s, %s)\n", rt, f, x)
		}
	case "time":
		if required {
			fmt.Fprintf(b, "%s.Required(v, %s, !%s.IsZero())\n", rt, f, x)
		}
	case "struct", "": // "" is an interface
		if required {
			vg.nonZero(b, t, x, f)
		}
	case "list", "map":
		for _, r := range rules {
			switch r.Name {
			case "required":
				if _, ok := t.Underlying().(*types.Array); ok { // its length says nothing
					vg.nonZero(b, t, x, f)
					continue
				}
				fmt.Fprintf(b, "%s.RequiredLen(v, %s, len(%s))\n", rt, f, x)
			case "min":
				fmt.Fprintf(&guarded, "%s.MinItems(v, %s, len(%s), %s)\n", rt, f, x, number(r.Arg))
			case "max":
				fmt.Fprintf(&guarded, "%s.MaxItems(v, %s, len(%s), %s)\n", rt, f, x, number(r.Arg))
			case "len":
				fmt.Fprintf(&guarded, "%s.LenItems(v, %s, len(%s), %s)\n", rt, f, x, number(r.Arg))
			}
		}
	}
	if guarded.Len() > 0 {
		if skipEmpty || required {
			fmt.Fprintf(b, "if len(%s) > 0 {\n%s}\n", x, guarded.String())
		} else {
			b.WriteString(guarded.String())
		}
	}

	// Descend into the structure.
	if isTimeType(t) {
		return
	}
	switch u := t.Underlying().(type) {
	case *types.Slice, *types.Array:
		var elem types.Type
		if s, ok := u.(*types.Slice); ok {
			elem = s.Elem()
		} else {
			elem = u.(*types.Array).Elem()
		}
		if !vg.has(elem) {
			return
		}
		vg.loops++
		i := "i" + strconv.Itoa(vg.loops)
		var inner strings.Builder
		vg.value(&inner, elem, x+"["+i+"]", fmt.Sprintf("%s.Index(%s, %s)", rt, f, i), nil, true)
		fmt.Fprintf(b, "for %s := range %s {\n%s}\n", i, x, inner.String())
	case *types.Map:
		// Map values are not addressable: each is checked through a copy.
		if !vg.has(u.Elem()) {
			return
		}
		vg.loops++
		k, e := "k"+strconv.Itoa(vg.loops), "e"+strconv.Itoa(vg.loops)
		var inner strings.Builder
		vg.value(&inner, u.Elem(), e, fmt.Sprintf("%s.Key(%s, %s)", rt, f, k), nil, true)
		fmt.Fprintf(b, "for %s, %s := range %s {\n%s}\n", k, e, x, inner.String())
	case *types.Struct:
		if n, ok := t.(*types.Named); ok {
			if !vg.has(n) {
				return
			}
			fmt.Fprintf(b, "%s(v, %s, %s)\n", vg.validator(n), f, addr(x))
			return
		}
		vg.fields(b, u, t, false, x, f, analyzer.ShadowedFields(u), "")
	}
}

// nonZero emits the check that x, of a type t that has no length, is not the
// zero value.
func (vg *validation) nonZero(b *strings.Builder, t types.Type, x, f string) {
	if types.Comparable(t) {
		fmt.Fprintf(b, "%s.Required(v, %s, %s)\n", vg.rt, f, x)
		return
	}
	fmt.Fprintf(b, "%s.Required(v, %s, !%s.ValueOf(%s).Elem().IsZero())\n", vg.rt, f, vg.im.add("reflect", "reflect"), addr(x))
}

// number is the argument of a numeric rule as a Go literal. Leading zeros are
// dropped: max=010 is ten, and 010 in Go is eight.
func number(arg string) string {
	digits := strings.TrimLeft(arg, "+-")
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return arg // a float
	}
	trimmed := strings.TrimLeft(digits, "0")
	if trimmed == "" {
		return "0"
	}
	return arg[:len(arg)-len(digits)] + trimmed
}

// fields emits the checks of every field of a struct value x whose JSON
// path prefix is the expression p; self is the type of x. The fields of an
// unexported embedded struct are promoted into x (promoted is then true), and
// one that x.Name does not select, because a shallower field shadows it, is
// skipped as encoding/json skips it. So are the shadowed ones, given by their
// path in the outermost struct, where st is at the path at.
func (vg *validation) fields(b *strings.Builder, st *types.Struct, self types.Type, promoted bool, x, p string, shadowed map[string]bool, at string) {
	for i := 0; i < st.NumFields(); i++ {
		fld := st.Field(i)
		tag := reflect.StructTag(st.Tag(i))
		name, opts, _ := strings.Cut(tag.Get("json"), ",")
		if name == "-" && opts == "" {
			continue
		}
		rules, err := analyzer.ParseRules(tag.Get("validate"))
		if err != nil {
			vg.err = fmt.Errorf("field %s: %v", fld.Name(), err)
			return
		}
		if fld.Embedded() && name == "" {
			if es, ok := fld.Type().Underlying().(*types.Struct); ok && !fld.Exported() {
				// Generated code cannot name the unexported field: select
				// its fields through x, where they are promoted.
				vg.fields(b, es, self, true, x, p, shadowed, at+fld.Name()+".")
				continue
			}
			if embeddedStruct(fld.Type()) && fld.Exported() && under(shadowed, at+fld.Name()+".") {
				// Its validator would also check the shadowed fields.
				vg.embedded(b, fld.Type(), x+"."+fld.Name(), p, rules, shadowed, at+fld.Name()+".")
				continue
			}
			if embeddedStruct(fld.Type()) && fld.Exported() {
				vg.value(b, fld.Type(), x+"."+fld.Name(), p, rules, true)
				continue
			}
		}
		if !fld.Exported() || shadowed[at+fld.Name()] {
			continue
		}
		if promoted {
			if obj, _, _ := types.LookupFieldOrMethod(self, false, fld.Pkg(), fld.Name()); obj != fld {
				continue
			}
		}
		if name == "" {
			name = fld.Name()
		}
		vg.value(b, fld.Type(), x+"."+fld.Name(), fmt.Sprintf("%s.Field(%s, %s)", vg.rt, p, strconv.Quote(name)), rules, true)
	}
}

// embedded emits the checks of x, an embedded struct or a pointer to one, in
// place instead of calling the validator of its type.
func (vg *validation) embedded(b *strings.Builder, t types.Type, x, p string, rules []analyzer.ValidationRule, shadowed map[string]bool, at string) {
	ptr, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		vg.fields(b, t.Underlying().(*types.Struct), t, false, x, p, shadowed, at)
		return
	}
	if hasRule(rules, "required") {
		fmt.Fprintf(b, "%s.Required(v, %s, %s)\n", vg.rt, p, x)
	}
	var inner strings.Builder
	vg.fields(&inner, ptr.Elem().Underlying().(*types.Struct), ptr.Elem(), false, x, p, shadowed, at)
	if inner.Len() > 0 {
		fmt.Fprintf(b, "if %s != nil {\n%s}\n", x, inner.String())
	}
}

// under reports whether a path of the set starts with prefix.
func under(paths map[string]bool, prefix string) bool {
	for p := range paths {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// embeddedStruct reports whether an embedded field of type t has its fields
// flattened by encoding/json: a struct, or a pointer to one.
func embeddedStruct(t types.Type) bool {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	_, ok := t.Underlying().(*types.Struct)
	return ok
}

// has reports whether validating a value of type t checks anything: whether
// any struct reachable from t has a rule. Recursive types are followed to the
// end, so A{B *B} with B{A *A} has the rules of A.
func (vg *validation) has(t types.Type) bool {
	key := types.TypeString(t, nil)
	if r, ok := vg.memo[key]; ok {
		return r
	}
	r := analyzer.HasRules(t)
	vg.memo[key] = r
	return r
}

// validator returns (registering once) the validator function of a named struct.
func (vg *validation) validator(n *types.Named) string {
	key := types.TypeString(n, nil)
	if name, ok := vg.funcs[key]; ok {
		return name
	}
	name := "dovelaValidate" + strconv.Itoa(len(vg.funcs)+1)
	vg.funcs[key] = name
	vg.queue = append(vg.queue, n)
	if !vg.g.nameable(n) && vg.err == nil {
		vg.err = fmt.Errorf("cannot generate a validator for %s: the type must be exported", types.TypeString(n, pkgName))
	}
	return name
}

func (vg *validation) validatorFunc(b *bytes.Buffer, n *types.Named) {
	name := vg.funcs[types.TypeString(n, nil)]
	var body strings.Builder
	st := n.Underlying().(*types.Struct)
	vg.fields(&body, st, n, false, "x", "p", analyzer.ShadowedFields(st), "")
	fmt.Fprintf(b, "// %s validates a %s whose JSON path is p.\n", name, types.TypeString(n, pkgName))
	fmt.Fprintf(b, "func %s(v *%s.Violations, p string, x *%s) {\n%s}\n\n", name, vg.rt, vg.im.typ(n), body.String())
}

// pattern returns the variable holding a compiled pattern.
func (vg *validation) pattern(expr string) string {
	if v, ok := vg.patterns[expr]; ok {
		return v
	}
	v := "dovelaPattern" + strconv.Itoa(len(vg.patterns)+1)
	vg.patterns[expr] = v
	vg.patOrder = append(vg.patOrder, expr)
	return v
}

// fileTypesArgs returns the media types of a file or an upload as the last
// arguments of dovela.ServeFile or dovela.ReadUpload:
// `, "text/csv", "application/pdf"`.
func fileTypesArgs(types []string) string {
	var b strings.Builder
	for _, t := range types {
		b.WriteString(", ")
		b.WriteString(strconv.Quote(t))
	}
	return b.String()
}
