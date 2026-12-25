package analyzer

import (
	"errors"
	"fmt"
	"go/types"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/rt"
)

// The binding tags of v1.3.0: options after the name ("ids,comma"), names
// with dots and brackets, parameters of types that read themselves from text,
// and lists whose elements arrive in one value.

// binding is a parsed binding tag.
type binding struct {
	Name  string
	Comma bool // the option comma
	Date  bool // the option date
}

// InForm is the source of a field of a multipart form. No tag of an input
// binds it here: the parser and the generated binding know the source for the
// analysis of forms, which reads the form tag itself.
const InForm = "form"

// errBindingName is an empty or invalid parameter name in a binding tag.
var errBindingName = errors.New("empty or invalid name")

var (
	// pathNameRe matches what a path tag has always taken as a name. The
	// wildcards of a route are identifiers, so a name with "-" binds nothing.
	pathNameRe = regexp.MustCompile(`^[A-Za-z_-][A-Za-z0-9_-]*$`)
	// queryNameRe matches a query name: after the first character it may
	// also hold ".", "[" and "]", as in filter[name], ids[] and page.size.
	queryNameRe = regexp.MustCompile(`^[A-Za-z_-][A-Za-z0-9_.\[\]-]*$`)
	// gofrsUUIDRe matches the import paths of github.com/gofrs/uuid.
	gofrsUUIDRe = regexp.MustCompile(`^github\.com/gofrs/uuid(/v[0-9]+)?$`)
)

// maxFormName is the longest name of a form field, in bytes.
const maxFormName = 64

// formName reports whether s names a field of a form: 1 to 64 printable
// ASCII characters without space, double quote, comma and backslash.
func formName(s string) bool {
	if s == "" || len(s) > maxFormName {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c > '~' || c == '"' || c == ',' || c == '\\' {
			return false
		}
	}
	return true
}

// parseBinding parses the value of a path, query, header, cookie or form tag:
// a name and, after commas, options. For header the whole tag is the name,
// since a header tag has always been read so. An invalid name is
// errBindingName; any other error describes an option, and the binding then
// still carries the name.
func parseBinding(src, tag string) (binding, error) {
	if src == InHeader {
		if tag == "" {
			return binding{}, errBindingName
		}
		return binding{Name: tag}, nil
	}
	name, opts, hasOpts := strings.Cut(tag, ",")
	var valid bool
	switch src {
	case InPath:
		valid = pathNameRe.MatchString(name)
	case InQuery:
		valid = queryNameRe.MatchString(name)
	case InCookie:
		valid = cookieNameRe.MatchString(name)
	case InForm:
		valid = formName(name)
	}
	if !valid {
		return binding{}, errBindingName
	}
	b := binding{Name: name}
	if !hasOpts {
		return b, nil
	}
	for _, opt := range strings.Split(opts, ",") {
		var set *bool
		switch opt {
		case "comma":
			set = &b.Comma
		case "date":
			set = &b.Date
		default:
			return b, fmt.Errorf("unknown option %q in the %s tag", opt, src)
		}
		if *set {
			return b, fmt.Errorf("option %q is repeated in the %s tag", opt, src)
		}
		*set = true
	}
	return b, nil
}

// bindingOptionsHint names the options of a binding tag.
const bindingOptionsHint = "the options are comma (query lists) and date (time.Time in path, query and cookie)"

// checkBindingOptions reports an option that does not fit the source or the
// type of the field: date needs time.Time; comma needs a slice in a query or
// a form.
func checkBindingOptions(src string, t types.Type, b binding) error {
	if b.Date && !isTime(scalarOf(t)) {
		return errors.New("the option date applies to time.Time parameters")
	}
	if b.Comma {
		if _, list := types.Unalias(t).(*types.Slice); !list || (src != InQuery && src != InForm) {
			return errors.New("the option comma applies to query parameters of a slice type")
		}
	}
	return nil
}

// unmarshalText returns the method UnmarshalText([]byte) error of *n,
// promoted ones included, or nil.
func unmarshalText(n *types.Named) *types.Func {
	sel := types.NewMethodSet(types.NewPointer(n)).Lookup(nil, "UnmarshalText")
	if sel == nil {
		return nil
	}
	fn, _ := sel.Obj().(*types.Func)
	sig, _ := sel.Type().(*types.Signature)
	if fn == nil || sig == nil || sig.Variadic() || sig.Params().Len() != 1 || sig.Results().Len() != 1 {
		return nil
	}
	if !types.Identical(sig.Params().At(0).Type(), types.NewSlice(types.Typ[types.Byte])) || !isError(sig.Results().At(0).Type()) {
		return nil
	}
	return fn
}

// isTextParam reports whether a parameter of the scalar type t is read with
// its UnmarshalText (a text type). Strings, booleans, numbers, the named types
// based on them and time.Time are never text types, whatever methods they
// have: they keep the parser they have always had.
func isTextParam(t types.Type) bool {
	if isScalar(t) {
		return false
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	switch n.Underlying().(type) {
	case *types.Interface, *types.Pointer:
		return false
	}
	return unmarshalText(n) != nil
}

// textFormat returns the OpenAPI format of a well-known text type, or "".
func textFormat(n *types.Named) string {
	if pkg := n.Obj().Pkg(); pkg != nil {
		switch path, name := pkg.Path(), n.Obj().Name(); {
		case name == "UUID" && (path == "github.com/google/uuid" || gofrsUUIDRe.MatchString(path)):
			return "uuid"
		case name == "Date" && path == "cloud.google.com/go/civil":
			return "date"
		case name == "Decimal" && path == "github.com/shopspring/decimal":
			return "decimal"
		}
	}
	// A type that embeds time.Time reads what time.Time reads.
	if fn := unmarshalText(n); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "time" {
		return "date-time"
	}
	return ""
}

// unnameable returns a type that the generated package cannot name in the
// text type t: t itself or one of its type arguments, when unexported.
func unnameable(t types.Type) types.Type {
	switch x := types.Unalias(t).(type) {
	case *types.Named:
		if x.Obj().Pkg() != nil && !x.Obj().Exported() {
			return x
		}
		for i := 0; i < x.TypeArgs().Len(); i++ {
			if bad := unnameable(x.TypeArgs().At(i)); bad != nil {
				return bad
			}
		}
	case *types.Pointer:
		return unnameable(x.Elem())
	case *types.Slice:
		return unnameable(x.Elem())
	case *types.Array:
		return unnameable(x.Elem())
	case *types.Map:
		if bad := unnameable(x.Key()); bad != nil {
			return bad
		}
		return unnameable(x.Elem())
	}
	return nil
}

// isList reports whether the field is a list: a slice type without a name.
func (f *InputField) isList() bool {
	_, ok := types.Unalias(f.Type).(*types.Slice)
	return ok
}

// CountFirst reports whether f is a list in one of the forms that came with
// v1.3.0: a comma list, a header list, a list of text values or a list of a
// form. Such a list declares its bound (ListBound), and generated code counts
// its elements before it converts any.
func (f *InputField) CountFirst() bool {
	return f.isList() && (f.Split != "" || f.Text || f.Source == InHeader || f.Source == InForm)
}

// ListBound returns the most elements the rules of f allow: the smaller of
// its max and len, and the name of that rule. ok is false without either.
func (f *InputField) ListBound() (n int, rule string, ok bool) {
	for _, r := range f.Rules {
		if r.Name != "max" && r.Name != "len" {
			continue
		}
		if m, err := strconv.Atoi(r.Arg); err == nil && m >= 0 && (!ok || m < n) {
			n, rule, ok = m, r.Name, true
		}
	}
	return n, rule, ok
}

// Elems returns the elements of s, the default or the example of the list f,
// split as generated code splits a value of the parameter. A list that is not
// sent in one value has the one element s.
func (f *InputField) Elems(s string) []string {
	var vals []string
	switch {
	case !f.isList():
	case f.Source == InHeader:
		vals, _ = rt.HeaderValues(http.Header{"X": {s}}, "X", math.MaxInt)
		return vals
	case f.Split != "":
		vals, _ = rt.SplitValues(url.Values{"x": {s}}, "x", f.Split, math.MaxInt)
		return vals
	}
	return []string{s}
}

// checkTagValue verifies that s, the default or the example of f, is what a
// client could send: every element parses as the type of the field, and a
// list is not longer than its bound.
func (f *InputField) checkTagValue(s string) error {
	elems := f.Elems(s)
	if len(elems) == 0 {
		return errors.New("it holds no element")
	}
	if n, rule, ok := f.ListBound(); ok && f.CountFirst() && len(elems) > n {
		return fmt.Errorf("it holds %d elements, more than %s=%d allows", len(elems), rule, n)
	}
	for _, e := range elems {
		if f.Date {
			if !rt.ParseDate(new(rt.Violations), "", e, new(time.Time)) {
				return errors.New("not a date in the form 2006-01-02")
			}
			continue
		}
		if err := checkLiteral(scalarOf(f.Type), e); err != nil {
			return err
		}
	}
	return nil
}

// checkParamRules verifies that the rules of the parameter f fit its type.
// A text value takes only required: its type is opaque here, even when it is
// based on a list or a struct. On a list of text values the rules of a list
// apply to the list.
func checkParamRules(f *InputField) error {
	if !f.Text || f.isList() {
		return checkRules(f.Type, f.Rules)
	}
	for _, r := range f.Rules {
		if r.Name != "required" {
			return fmt.Errorf("rule %s does not apply to %s, which is read with UnmarshalText; only required applies", r.Name, typeName(scalarOf(f.Type)))
		}
	}
	return nil
}

// textParam builds the schema of a parameter of the text type n: a string,
// with the format of a well-known type. It is never a component, and the
// schema of n in a body is not this one.
func (b *schemaBuilder) textParam(n *types.Named, example string) model.Schema {
	s := model.Schema{Type: "string", Format: textFormat(n), Description: b.typeDoc(n), GoType: typeName(n)}
	if example != "" {
		s.Example = example // as written: 12.50 is not a number here
	}
	return s
}

// paramSchemaOf builds the schema of the parameter that f binds. A field in
// a form that v1.2.0 had gets the schema it has always had.
func (b *schemaBuilder) paramSchemaOf(f *InputField) model.Schema {
	split := f.isList() && (f.Split != "" || f.Source == InHeader)
	if !f.Text && !f.Date && !split {
		return b.paramSchema(f.Type, f.Rules, f.Example, f.Default)
	}
	var s model.Schema
	switch {
	case !f.Text && split:
		// The example and the default hold a list: they are set below.
		s = b.schema(f.Type, f.Rules, "", "")
	case !f.Text:
		s = b.schema(f.Type, f.Rules, f.Example, f.Default)
	case f.isList():
		items := b.textParam(namedOf(scalarOf(f.Type)), "")
		s = model.Schema{Type: "array", Items: &items, GoType: typeName(f.Type)}
		applyRules(&s, f.Type, f.Rules)
	default:
		s = b.textParam(namedOf(scalarOf(f.Type)), f.Example)
		s.GoType = typeName(f.Type)
	}
	if f.Date {
		if s.Items != nil {
			s.Items.Format = "date"
		} else {
			s.Format = "date"
		}
	}
	if f.isList() && (f.Text || split) {
		elem := scalarOf(f.Type)
		list := func(tag string) any {
			if tag == "" {
				return nil
			}
			var out []any
			for _, e := range f.Elems(tag) {
				if f.Text {
					out = append(out, e)
				} else {
					out = append(out, literal(elem, e))
				}
			}
			if out == nil {
				return nil
			}
			return out
		}
		s.Example, s.Default = list(f.Example), list(f.Default)
	}
	return s
}
