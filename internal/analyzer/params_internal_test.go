package analyzer

import (
	"errors"
	"go/token"
	"go/types"
	"strings"
	"testing"
)

func TestParseBinding(t *testing.T) {
	long := strings.Repeat("n", 64)
	for _, c := range []struct {
		src, tag string
		want     binding
		err      string // "name" for errBindingName, or a part of the message
	}{
		// Path: the names it has always taken, and the option date.
		{InPath, "id", binding{Name: "id"}, ""},
		{InPath, "note_id", binding{Name: "note_id"}, ""},
		{InPath, "day,date", binding{Name: "day", Date: true}, ""},
		{InPath, "", binding{}, "name"},
		{InPath, "a.b", binding{}, "name"},
		{InPath, "a[]", binding{}, "name"},
		{InPath, "1a", binding{}, "name"},
		{InPath, ",date", binding{}, "name"},

		// Query: "." "[" "]" after the first character, and both options.
		{InQuery, "page", binding{Name: "page"}, ""},
		{InQuery, "page-size", binding{Name: "page-size"}, ""},
		{InQuery, "-x", binding{Name: "-x"}, ""},
		{InQuery, "_x", binding{Name: "_x"}, ""},
		{InQuery, "page.size", binding{Name: "page.size"}, ""},
		{InQuery, "filter[name]", binding{Name: "filter[name]"}, ""},
		{InQuery, "ids[]", binding{Name: "ids[]"}, ""},
		{InQuery, "a]b[", binding{Name: "a]b["}, ""},
		{InQuery, "ids,comma", binding{Name: "ids", Comma: true}, ""},
		{InQuery, "from,date", binding{Name: "from", Date: true}, ""},
		{InQuery, "days,comma,date", binding{Name: "days", Comma: true, Date: true}, ""},
		{InQuery, "days,date,comma", binding{Name: "days", Comma: true, Date: true}, ""},
		{InQuery, "ids[],comma", binding{Name: "ids[]", Comma: true}, ""},
		{InQuery, "", binding{}, "name"},
		{InQuery, ".a", binding{}, "name"},
		{InQuery, "[a]", binding{}, "name"},
		{InQuery, "]", binding{}, "name"},
		{InQuery, "1a", binding{}, "name"},
		{InQuery, "a b", binding{}, "name"},
		{InQuery, "a&b", binding{}, "name"},
		{InQuery, "a=b", binding{}, "name"},
		{InQuery, "a%5B", binding{}, "name"},
		{InQuery, "ñ", binding{}, "name"},
		{InQuery, ",comma", binding{}, "name"},
		{InQuery, " ids,comma", binding{}, "name"},
		{InQuery, "ids,", binding{Name: "ids"}, `unknown option "" in the query tag`},
		{InQuery, "ids, comma", binding{Name: "ids"}, `unknown option " comma" in the query tag`},
		{InQuery, "ids,Comma", binding{Name: "ids"}, `unknown option "Comma" in the query tag`},
		{InQuery, "ids,csv", binding{Name: "ids"}, `unknown option "csv" in the query tag`},
		{InQuery, "ids,comma,comma", binding{Name: "ids", Comma: true}, `option "comma" is repeated in the query tag`},
		{InQuery, "d,date,comma,date", binding{Name: "d", Comma: true, Date: true}, `option "date" is repeated in the query tag`},
		{InQuery, "ids,comma,", binding{Name: "ids", Comma: true}, `unknown option "" in the query tag`},

		// Header: the whole tag is the name, whatever it holds.
		{InHeader, "X-Tags", binding{Name: "X-Tags"}, ""},
		{InHeader, "X-From,date", binding{Name: "X-From,date"}, ""},
		{InHeader, "X-Tags,comma", binding{Name: "X-Tags,comma"}, ""},
		{InHeader, "X From", binding{Name: "X From"}, ""},
		{InHeader, ",", binding{Name: ","}, ""},
		{InHeader, "", binding{}, "name"},

		// Cookie: a token, and the option date.
		{InCookie, "__Host-session", binding{Name: "__Host-session"}, ""},
		{InCookie, "a.b|c", binding{Name: "a.b|c"}, ""},
		{InCookie, "seen,date", binding{Name: "seen", Date: true}, ""},
		{InCookie, "s,comma", binding{Name: "s", Comma: true}, ""}, // refused by checkBindingOptions
		{InCookie, "", binding{}, "name"},
		{InCookie, "a b", binding{}, "name"},
		{InCookie, "a;b", binding{}, "name"},
		{InCookie, "a[0]", binding{}, "name"},
		{InCookie, "s,x", binding{Name: "s"}, `unknown option "x" in the cookie tag`},

		// Form: 1 to 64 printable characters without space, quote, comma and
		// backslash, and both options.
		{InForm, "f", binding{Name: "f"}, ""},
		{InForm, long, binding{Name: long}, ""},
		{InForm, "user[address][street]", binding{Name: "user[address][street]"}, ""},
		{InForm, "a.b-c_d:e;f=g&h%i!~", binding{Name: "a.b-c_d:e;f=g&h%i!~"}, ""},
		{InForm, "day,date", binding{Name: "day", Date: true}, ""},
		{InForm, "tags,comma", binding{Name: "tags", Comma: true}, ""},
		{InForm, "days,comma,date", binding{Name: "days", Comma: true, Date: true}, ""},
		{InForm, long + "n", binding{}, "name"},
		{InForm, "", binding{}, "name"},
		{InForm, "a b", binding{}, "name"},
		{InForm, `a"b`, binding{}, "name"},
		{InForm, `a\b`, binding{}, "name"},
		{InForm, "a\x00b", binding{}, "name"},
		{InForm, "a\tb", binding{}, "name"},
		{InForm, "a\x7fb", binding{}, "name"},
		{InForm, "ñ", binding{}, "name"},
		{InForm, ",date", binding{}, "name"},
		{InForm, "a,b", binding{Name: "a"}, `unknown option "b" in the form tag`},

		// A source that binds no parameter has no valid name.
		{InBody, "x", binding{}, "name"},
		{"", "x", binding{}, "name"},
	} {
		got, err := parseBinding(c.src, c.tag)
		switch {
		case got != c.want:
			t.Errorf("parseBinding(%q, %q) = %+v, want %+v", c.src, c.tag, got, c.want)
		case c.err == "" && err != nil, c.err == "name" && !errors.Is(err, errBindingName):
			t.Errorf("parseBinding(%q, %q): error %v, want %q", c.src, c.tag, err, c.err)
		case c.err != "" && c.err != "name" && (err == nil || err.Error() != c.err || errors.Is(err, errBindingName)):
			t.Errorf("parseBinding(%q, %q): error %v, want %q", c.src, c.tag, err, c.err)
		}
	}
}

// FuzzParseBinding: the parser never panics; a name it accepts outside a
// header never holds a comma, and is one the source can carry; a header tag
// never yields an option; and without an error the name and its options spell
// the tag.
func FuzzParseBinding(f *testing.F) {
	for _, s := range []string{"id", "ids,comma", "day,date", "d,comma,date", "filter[name]", "a.b", "X-From,date", "", ",", "a,,b", "a,comma,comma", "\x00", `a"b\c`, strings.Repeat("x", 65)} {
		for i := range 5 {
			f.Add(i, s)
		}
	}
	sources := []string{InPath, InQuery, InHeader, InCookie, InForm}
	f.Fuzz(func(t *testing.T, i int, tag string) {
		src := sources[uint(i)%uint(len(sources))]
		b, err := parseBinding(src, tag)
		if src == InHeader {
			if b.Comma || b.Date || (err == nil) != (tag != "") || err == nil && b.Name != tag {
				t.Fatalf("header %q: %+v, %v", tag, b, err)
			}
			return
		}
		if errors.Is(err, errBindingName) {
			if b != (binding{}) {
				t.Fatalf("%s %q: an invalid name gave %+v", src, tag, b)
			}
			return
		}
		if b.Name == "" || strings.ContainsAny(b.Name, ", \t\r\n\"\\\x00") || !strings.HasPrefix(tag, b.Name) {
			t.Fatalf("%s %q: name %q", src, tag, b.Name)
		}
		if src == InForm && len(b.Name) > 64 {
			t.Fatalf("form %q: a name of %d bytes", tag, len(b.Name))
		}
		if err != nil {
			return
		}
		spelled := map[string]bool{b.Name: true, b.Name + ",comma": b.Comma && !b.Date, b.Name + ",date": b.Date && !b.Comma,
			b.Name + ",comma,date": b.Comma && b.Date, b.Name + ",date,comma": b.Comma && b.Date}
		if !spelled[tag] || tag == b.Name && (b.Comma || b.Date) {
			t.Fatalf("%s %q was read as %+v", src, tag, b)
		}
	})
}

// A slice of bytes is a parameter only where v1.2.0 took it, as a repeated
// query parameter: the documents describe it as one base64 string, which no
// list is. A header and a form refuse it.
func TestParamTypeOKBytes(t *testing.T) {
	octet := types.NewNamed(types.NewTypeName(token.NoPos, types.NewPackage("example.com/x", "x"), "Octet", nil), types.Typ[types.Uint8], nil)
	for _, elem := range []types.Type{types.Typ[types.Byte], types.Typ[types.Uint8], octet, types.NewAlias(types.NewTypeName(token.NoPos, nil, "B", nil), types.Typ[types.Byte])} {
		list := types.NewSlice(elem)
		for src, want := range map[string]bool{InQuery: true, InHeader: false, InForm: false, InCookie: false, InPath: false} {
			if got := paramTypeOK(src, list); got != want {
				t.Errorf("paramTypeOK(%s, %s) = %v, want %v", src, list, got, want)
			}
		}
		if !byteList(list) || byteList(elem) || !paramTypeOK(InHeader, elem) {
			t.Errorf("%s: a slice of bytes %v, the byte itself %v", list, byteList(list), byteList(elem))
		}
	}
	for _, elem := range []types.Type{types.Typ[types.Int8], types.Typ[types.Uint16], types.Typ[types.String], types.Typ[types.Rune]} {
		list := types.NewSlice(elem)
		if byteList(list) || !paramTypeOK(InHeader, list) || !paramTypeOK(InForm, list) {
			t.Errorf("%s is refused", list)
		}
	}
}

func TestCheckBindingOptions(t *testing.T) {
	named := func(pkg, name string, under types.Type) types.Type {
		return types.NewNamed(types.NewTypeName(token.NoPos, types.NewPackage(pkg, pkg), name, nil), under, nil)
	}
	tm := named("time", "Time", types.NewStruct(nil, nil))
	other := named("example.com/x", "Time", types.NewStruct(nil, nil)) // only the name
	stamp := named("example.com/x", "Stamp", tm.Underlying())
	integer, text := types.Typ[types.Int64], types.Typ[types.String]
	const (
		date  = "the option date applies to time.Time parameters"
		comma = "the option comma applies to query parameters of a slice type"
		bytes = "the option comma does not apply to a slice of bytes"
	)
	for _, c := range []struct {
		src  string
		t    types.Type
		b    binding
		want string
	}{
		{InQuery, integer, binding{}, ""},
		{InQuery, types.NewSlice(integer), binding{}, ""},
		// date: time.Time, a pointer to it, or a list of it.
		{InQuery, tm, binding{Date: true}, ""},
		{InPath, tm, binding{Date: true}, ""},
		{InCookie, types.NewPointer(tm), binding{Date: true}, ""},
		{InForm, tm, binding{Date: true}, ""},
		{InQuery, types.NewSlice(tm), binding{Date: true}, ""},
		{InQuery, types.NewSlice(tm), binding{Date: true, Comma: true}, ""},
		{InQuery, text, binding{Date: true}, date},
		{InQuery, integer, binding{Date: true}, date},
		{InQuery, other, binding{Date: true}, date},
		{InQuery, stamp, binding{Date: true}, date},
		{InQuery, types.NewSlice(text), binding{Date: true, Comma: true}, date},
		{InQuery, types.NewPointer(types.NewPointer(tm)), binding{Date: true}, date},
		// comma: a slice, in a query or a form.
		{InQuery, types.NewSlice(integer), binding{Comma: true}, ""},
		{InForm, types.NewSlice(text), binding{Comma: true}, ""},
		{InQuery, integer, binding{Comma: true}, comma},
		{InQuery, types.NewPointer(integer), binding{Comma: true}, comma},
		{InQuery, types.NewArray(integer, 3), binding{Comma: true}, comma},
		{InQuery, named("example.com/x", "IDs", types.NewSlice(integer)), binding{Comma: true}, comma},
		{InPath, types.NewSlice(integer), binding{Comma: true}, comma},
		{InCookie, types.NewSlice(integer), binding{Comma: true}, comma},
		{InHeader, types.NewSlice(integer), binding{Comma: true}, comma},
		{InCookie, text, binding{Comma: true}, comma},
		// comma: never a slice of bytes, whatever the name of the byte.
		{InQuery, types.NewSlice(types.Typ[types.Byte]), binding{Comma: true}, bytes},
		{InForm, types.NewSlice(types.Typ[types.Uint8]), binding{Comma: true}, bytes},
		{InQuery, types.NewSlice(named("example.com/x", "Octet", types.Typ[types.Uint8])), binding{Comma: true}, bytes},
		{InQuery, types.NewSlice(types.Typ[types.Int8]), binding{Comma: true}, ""},
		{InQuery, types.NewSlice(types.Typ[types.Byte]), binding{}, ""},
	} {
		err := checkBindingOptions(c.src, c.t, c.b)
		if got := map[bool]string{true: "", false: errText(err)}[err == nil]; got != c.want {
			t.Errorf("checkBindingOptions(%s, %s, %+v) = %q, want %q", c.src, c.t, c.b, got, c.want)
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// The types that are read as text are the ones that v1.2.0 refused: a basic
// type, a type based on one and time.Time keep their parser whatever methods
// they have.
func TestIsTextParam(t *testing.T) {
	pkg := types.NewPackage("example.com/x", "x")
	bytes := types.NewSlice(types.Typ[types.Byte])
	errType := types.Universe.Lookup("error").Type()
	method := func(n *types.Named, name string, ptr bool, params []types.Type, results []types.Type) {
		var recv types.Type = n
		if ptr {
			recv = types.NewPointer(n)
		}
		var ps, rs []*types.Var
		for _, p := range params {
			ps = append(ps, types.NewParam(token.NoPos, pkg, "", p))
		}
		for _, r := range results {
			rs = append(rs, types.NewParam(token.NoPos, pkg, "", r))
		}
		sig := types.NewSignatureType(types.NewParam(token.NoPos, pkg, "", recv), nil, nil, types.NewTuple(ps...), types.NewTuple(rs...), false)
		n.AddMethod(types.NewFunc(token.NoPos, pkg, name, sig))
	}
	named := func(name string, under types.Type) *types.Named {
		return types.NewNamed(types.NewTypeName(token.NoPos, pkg, name, nil), under, nil)
	}
	text := func(name string, under types.Type, ptr bool) *types.Named {
		n := named(name, under)
		method(n, "UnmarshalText", ptr, []types.Type{bytes}, []types.Type{errType})
		return n
	}
	strukt := types.NewStruct(nil, nil)
	uuid := text("UUID", types.NewArray(types.Typ[types.Byte], 16), true)
	embeds := named("Outer", types.NewStruct([]*types.Var{types.NewField(token.NoPos, pkg, "UUID", uuid, true)}, nil))
	wrongParam := named("WrongParam", strukt)
	method(wrongParam, "UnmarshalText", true, []types.Type{types.Typ[types.String]}, []types.Type{errType})
	noResult := named("NoResult", strukt)
	method(noResult, "UnmarshalText", true, []types.Type{bytes}, nil)
	wrongResult := named("WrongResult", strukt)
	method(wrongResult, "UnmarshalText", true, []types.Type{bytes}, []types.Type{types.Typ[types.Bool]})
	twoParams := named("TwoParams", strukt)
	method(twoParams, "UnmarshalText", true, []types.Type{bytes, bytes}, []types.Type{errType})
	otherName := named("OtherName", strukt)
	method(otherName, "UnmarshalJSON", true, []types.Type{bytes}, []types.Type{errType})
	iface := types.NewInterfaceType([]*types.Func{types.NewFunc(token.NoPos, pkg, "UnmarshalText",
		types.NewSignatureType(nil, nil, nil, types.NewTuple(types.NewParam(token.NoPos, pkg, "", bytes)), types.NewTuple(types.NewParam(token.NoPos, pkg, "", errType)), false))}, nil)
	iface.Complete()
	for _, c := range []struct {
		t    types.Type
		want bool
	}{
		{uuid, true},
		{text("Value", strukt, false), true},
		{text("IP", bytes, true), true},
		{text("Set", types.NewMap(types.Typ[types.String], types.Typ[types.Bool]), false), true},
		{embeds, true}, // the promoted method counts
		// A basic underlying type keeps its parser.
		{text("Level", types.Typ[types.Int], true), false},
		{text("Status", types.Typ[types.String], true), false},
		{text("Flag", types.Typ[types.Bool], true), false},
		{text("Ratio", types.Typ[types.Float64], false), false},
		// Not a method UnmarshalText([]byte) error.
		{wrongParam, false},
		{noResult, false},
		{wrongResult, false},
		{twoParams, false},
		{otherName, false},
		{named("Plain", strukt), false},
		// Never an interface, a pointer type or a type without a name.
		{named("Text", iface), false},
		{named("Ptr", types.NewPointer(uuid)), false},
		{types.NewPointer(uuid), false},
		{types.NewSlice(uuid), false},
		{strukt, false},
		{types.Typ[types.String], false},
	} {
		if got := isTextParam(c.t); got != c.want {
			t.Errorf("isTextParam(%s) = %v, want %v", c.t, got, c.want)
		}
	}
}
