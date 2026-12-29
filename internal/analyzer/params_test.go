package analyzer_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// textTypes are types that read themselves from text, and some that look
// like them.
const textTypes = `
// UUID is an ID, as the uuid packages declare it.
type UUID [16]byte

// UnmarshalText reads it.
func (u *UUID) UnmarshalText(b []byte) error { return nil }

// Money is an amount, with a value receiver.
type Money map[string]int64

// UnmarshalText reads it.
func (m Money) UnmarshalText(b []byte) error { return nil }

// Stamp is a moment.
type Stamp struct{ time.Time }

// Octet is a byte.
type Octet byte

// Flag is a boolean that writes itself as text.
type Flag bool

// MarshalText writes it.
func (f Flag) MarshalText() ([]byte, error) { return []byte("on"), nil }

// Level is a number with UnmarshalText.
type Level int

// UnmarshalText is not called for a parameter.
func (l *Level) UnmarshalText(b []byte) error { return nil }

// Word is a string with UnmarshalText.
type Word string

// UnmarshalText is not called for a parameter.
func (w *Word) UnmarshalText(b []byte) error { return nil }

// Odd has an UnmarshalText of another shape.
type Odd struct{}

// UnmarshalText takes a string.
func (o *Odd) UnmarshalText(s string) error { return nil }

// Box is generic.
type Box[T any] struct{ v T }

// UnmarshalText reads it.
func (b *Box[T]) UnmarshalText(text []byte) error { return nil }

type hidden [4]byte

func (h *hidden) UnmarshalText(b []byte) error { return nil }

var (
	_ = netip.Addr{}
	_ slog.Level
	_ json.Number
)
`

// withParams is withInput with the text types, and time and net/netip
// imported.
func withParams(t *testing.T, fields string) testmod.Files {
	t.Helper()
	f := withInput(t, fields, textTypes)
	f.Replace(t, rest, "\t\"context\"\n", "\t\"context\"\n\t\"encoding/json\"\n\t\"log/slog\"\n\t\"net/netip\"\n\t\"time\"\n")
	return f
}

func param(ep *model.Endpoint, in, name string) *model.Param {
	for i, p := range ep.Params {
		if p.In == in && p.Name == name {
			return &ep.Params[i]
		}
	}
	return nil
}

func inputField(res *analyzer.Result, gopath string) *analyzer.InputField {
	for _, r := range res.Routes {
		if r.Input == nil {
			continue
		}
		for _, f := range r.Input.Fields {
			if f.GoPath == gopath {
				return f
			}
		}
	}
	return nil
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// A parameter of a type with UnmarshalText is a string in the documents,
// inline, and binds in every source.
func TestTextParameters(t *testing.T) {
	t.Parallel()
	f := withParams(t, "\t// Owner of it.\n\tOwner UUID `query:\"owner\" validate:\"required\" example:\"7f9c\"`\n"+
		"\t// From this address.\n\tFrom netip.Addr `header:\"X-From\"`\n"+
		"\t// Seen is a cookie.\n\tSeen *Stamp `cookie:\"seen\"`\n"+
		"\t// Price is optional.\n\tPrice *Money `query:\"price\" example:\"12.50\"`\n"+
		"\t// Boxed is generic.\n\tBoxed *Box[int] `query:\"boxed\"`\n"+
		"\t// IDs are many.\n\tIDs []UUID `query:\"ids\" validate:\"required,min=1,max=20\" example:\"7f9c\"`\n"+
		"\t// Hops are many.\n\tHops []netip.Addr `header:\"X-Hops\" validate:\"len=3\" example:\"192.0.2.1, 192.0.2.2\"`")
	f.Replace(t, rest, "\tID int64 `path:\"id\" validate:\"min=1\"`", "\tID UUID `path:\"id\"`")
	f.Replace(t, rest, "h.notes.Note(ctx, in.ID)", "h.notes.Note(ctx, int64(in.ID[0]))")
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.get")
	for _, c := range []struct{ in, name, schema string }{
		{"path", "id", `{"type":"string","description":"Is an ID, as the uuid packages declare it.","go_type":"rest.UUID"}`},
		{"query", "owner", `{"type":"string","description":"Is an ID, as the uuid packages declare it.","example":"7f9c","go_type":"rest.UUID"}`},
		{"header", "X-From", `{"type":"string","go_type":"netip.Addr"}`},
		{"cookie", "seen", `{"type":"string","format":"date-time","description":"Is a moment.","nullable":true,"go_type":"*rest.Stamp"}`},
		// The example stays the text of the tag: it is not read as a number.
		{"query", "price", `{"type":"string","description":"Is an amount, with a value receiver.","nullable":true,"example":"12.50","go_type":"*rest.Money"}`},
		{"query", "boxed", `{"type":"string","description":"Is generic.","nullable":true,"go_type":"*rest.Box[int]"}`},
		{"query", "ids", `{"type":"array","items":{"type":"string","description":"Is an ID, as the uuid packages declare it.","go_type":"rest.UUID"},"min_items":1,"max_items":20,"example":["7f9c"],"go_type":"[]rest.UUID"}`},
		{"header", "X-Hops", `{"type":"array","items":{"type":"string","go_type":"netip.Addr"},"min_items":3,"max_items":3,"example":["192.0.2.1","192.0.2.2"],"go_type":"[]netip.Addr"}`},
	} {
		p := param(ep, c.in, c.name)
		if p == nil {
			t.Errorf("no %s parameter %s", c.in, c.name)
			continue
		}
		if got := asJSON(p.Schema); got != c.schema {
			t.Errorf("%s %s: schema\n got %s\nwant %s", c.in, c.name, got, c.schema)
		}
		if p.Separator != "" {
			t.Errorf("%s %s has the separator %q", c.in, c.name, p.Separator)
		}
	}
	if p := param(ep, "query", "owner"); p == nil || !p.Required {
		t.Errorf("owner is not required: %+v", p)
	}
	// No type became a component.
	if len(res.Manifest.Schemas) != 1 || res.Manifest.Schemas[0].Name != "Note" {
		t.Errorf("components: %+v", res.Manifest.Schemas)
	}
	for _, name := range []string{"ID", "Owner", "From", "Seen", "Price", "Boxed", "IDs", "Hops"} {
		if fld := inputField(res, name); fld == nil || !fld.Text || fld.Date || fld.Split != "" {
			t.Errorf("field %s: %+v", name, fld)
		}
	}
	if fld := inputField(res, "IDs"); !fld.CountFirst() {
		t.Error("a list of text values is not counted first")
	}
}

// A basic type keeps the parser it has always had, whatever methods it has:
// the documents and the generated code of such a field do not change.
func TestBasicTypesWithUnmarshalTextAreNotText(t *testing.T) {
	t.Parallel()
	res := run(t, withParams(t, "\t// Level of it.\n\tLevel Level `query:\"level\" default:\"3\" validate:\"min=1,max=9\"`\n"+
		"\t// Word of it.\n\tWord Word `header:\"X-Word\" validate:\"max=5\"`\n"+
		"\t// Levels of it.\n\tLevels []Level `query:\"levels\"`\n"+
		"\t// At a time.\n\tAt time.Time `query:\"at\"`"))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.get")
	for name, want := range map[string]string{
		"level":  `{"type":"integer","format":"int64","description":"Is a number with UnmarshalText.","minimum":1,"maximum":9,"default":3,"go_type":"rest.Level"}`,
		"levels": `{"type":"array","items":{"type":"integer","format":"int64","description":"Is a number with UnmarshalText.","go_type":"rest.Level"},"go_type":"[]rest.Level"}`,
		"at":     `{"type":"string","format":"date-time","go_type":"time.Time"}`,
	} {
		if p := param(ep, "query", name); p == nil || asJSON(p.Schema) != want {
			t.Errorf("%s: %s", name, asJSON(p))
		}
	}
	if p := param(ep, "header", "X-Word"); p == nil || p.Schema.Type != "string" || p.Schema.MaxLength == nil {
		t.Errorf("X-Word: %s", asJSON(p))
	}
	for _, name := range []string{"Level", "Word", "Levels", "At"} {
		if fld := inputField(res, name); fld == nil || fld.Text || fld.Date || fld.Split != "" || fld.CountFirst() {
			t.Errorf("field %s is read in a new way: %+v", name, fld)
		}
	}
}

// What a text parameter cannot have, and the types that are not text types.
func TestTextParameterErrors(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ field, rule, want string }{
		"another signature":      {"X Odd `query:\"x\"`", "DOV106", "has unsupported type rest.Odd"},
		"pointer to another":     {"X *Odd `query:\"x\"`", "DOV106", "has unsupported type *rest.Odd"},
		"struct without method":  {"X struct{} `query:\"x\"`", "DOV106", "has unsupported type struct{}"},
		"pointer in the path":    {"X *UUID `query:\"x\"`\n\t// P is documented.\n\tP *UUID `path:\"p\"`", "DOV106", "path parameter \"p\" of GetNoteInput.P has unsupported type *rest.UUID"},
		"list in a cookie":       {"X []UUID `cookie:\"x\" validate:\"max=3\"`", "DOV106", "has unsupported type []rest.UUID"},
		"list of pointers":       {"X []*UUID `query:\"x\" validate:\"max=3\"`", "DOV106", "has unsupported type []*rest.UUID"},
		"pointer to a list":      {"X *[]UUID `query:\"x\" validate:\"max=3\"`", "DOV106", "has unsupported type *[]rest.UUID"},
		"default":                {"X UUID `query:\"x\" default:\"7f9c\"`", "DOV106", "GetNoteInput.X cannot have a default: rest.UUID is read with UnmarshalText, which analysis cannot run"},
		"default of a list":      {"X []UUID `query:\"x\" default:\"7f9c\" validate:\"max=3\"`", "DOV106", "cannot have a default: rest.UUID is read with UnmarshalText"},
		"default of a pointer":   {"X *UUID `query:\"x\" default:\"7f9c\"`", "DOV106", "GetNoteInput.X cannot have a default"},
		"rule len":               {"X UUID `query:\"x\" validate:\"len=16\"`", "DOV107", "GetNoteInput.X: rule len does not apply to rest.UUID, which is read with UnmarshalText; only required applies"},
		"rule after required":    {"X UUID `query:\"x\" validate:\"required,max=16\"`", "DOV107", "rule max does not apply to rest.UUID, which is read with UnmarshalText; only required applies"},
		"rule on a pointer":      {"X *Money `query:\"x\" validate:\"min=1\"`", "DOV107", "rule min does not apply to rest.Money, which is read with UnmarshalText; only required applies"},
		"rule email":             {"X Stamp `query:\"x\" validate:\"email\"`", "DOV107", "rule email does not apply to rest.Stamp"},
		"element rule on a list": {"X []UUID `query:\"x\" validate:\"max=3,email\"`", "DOV107", "rule email applies to strings"},
		"list without a bound":   {"X []UUID `query:\"x\"`", "DOV106", "query parameter \"x\" of GetNoteInput.X is a list without an upper bound"},
		"list with min only":     {"X []netip.Addr `query:\"x\" validate:\"required,min=1\"`", "DOV106", "is a list without an upper bound"},
		"unexported type":        {"X *hidden `query:\"x\"`", "DOV106", "uses the unexported type rest.hidden"},
		"unexported argument":    {"X *Box[hidden] `query:\"x\"`", "DOV106", "uses the unexported type rest.hidden"},
		"unexported in a list":   {"X []Box[[]hidden] `query:\"x\" validate:\"max=3\"`", "DOV106", "uses the unexported type rest.hidden"},
		"two fields of one name": {"X UUID `query:\"x\"`\n\t// Y is documented.\n\tY UUID `query:\"x\"`", "DOV106", "both bind the query parameter \"x\""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := run(t, withParams(t, "\t// X is documented.\n\t"+c.field))
			var errs []analyzer.Diagnostic
			for _, d := range res.Diagnostics {
				if d.Severity == analyzer.Error {
					errs = append(errs, d)
				}
			}
			if len(errs) != 1 || errs[0].Rule != c.rule || !strings.Contains(errs[0].Message, c.want) {
				t.Errorf("errors %v, want one %s with %q", errs, c.rule, c.want)
			}
		})
	}
	// A plain field of an unexported text type needs no name in generated
	// code, like a plain field of an unexported basic type.
	for _, d := range run(t, withParams(t, "\t// X is documented.\n\tX hidden `query:\"x\"`")).Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
}

// A path field that is rejected is reported once: the route is not also
// reported as lacking a field for its parameter.
func TestRejectedPathFieldIsReportedOnce(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ field, rule string }{
		"type":           {"ID *UUID `path:\"id\"`", "DOV106"},
		"type of v1.2.0": {"ID []int `path:\"id\"`", "DOV106"},
		"rule":           {"ID int64 `path:\"id\" validate:\"bogus\"`", "DOV107"},
		"rule misfit":    {"ID int64 `path:\"id\" validate:\"email\"`", "DOV107"},
		"default":        {"ID int64 `path:\"id\" default:\"1\"`", "DOV106"},
		"option":         {"ID int64 `path:\"id,date\"`", "DOV106"},
		"unknown option": {"ID int64 `path:\"id,x\"`", "DOV106"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := withParams(t, "")
			f.Replace(t, rest, "ID int64 `path:\"id\" validate:\"min=1\"`", c.field)
			f.Replace(t, rest, "h.notes.Note(ctx, in.ID)", "h.notes.Note(ctx, 1)")
			res := run(t, f)
			if len(res.Diagnostics) != 1 || res.Diagnostics[0].Rule != c.rule || res.Diagnostics[0].Severity != analyzer.Error {
				t.Errorf("diagnostics %v, want one %s", res.Diagnostics, c.rule)
			}
		})
	}
	// A parameter that no field names is still reported, and so is a field
	// that names a parameter the route lacks, accepted or not.
	f := withParams(t, "")
	f.Replace(t, rest, "ID int64 `path:\"id\" validate:\"min=1\"`", "ID int64 `path:\"note\"`")
	if got := diagnosticsOf(run(t, f), "DOV105"); len(got) != 2 {
		t.Errorf("another name: %v, want two DOV105", got)
	}
	f = withParams(t, "")
	f.Replace(t, rest, "ID int64 `path:\"id\" validate:\"min=1\"`", "ID *int64 `path:\"note\"`")
	f.Replace(t, rest, "h.notes.Note(ctx, in.ID)", "h.notes.Note(ctx, 1)")
	res := run(t, f)
	if len(diagnosticsOf(res, "DOV105")) != 1 || len(diagnosticsOf(res, "DOV106")) != 1 {
		t.Errorf("a rejected field of another name: %v, want the DOV106 and the DOV105 of {id}", res.Diagnostics)
	}
	// An invalid name claims nothing.
	f = withParams(t, "")
	f.Replace(t, rest, "ID int64 `path:\"id\" validate:\"min=1\"`", "ID int64 `path:\"\"`")
	res = run(t, f)
	if len(diagnosticsOf(res, "DOV105")) != 1 || len(diagnosticsOf(res, "DOV106")) != 1 {
		t.Errorf("an empty name: %v", res.Diagnostics)
	}
}

// The formats of the well-known text types are matched by import path and
// name. In a body the same types keep the schema they had.
func TestTextFormats(t *testing.T) {
	t.Parallel()
	stub := func(f testmod.Files, dir, module, pkgDir, pkg, typ, under string) {
		f["third_party/"+dir+"/go.mod"] = "module " + module + "\n\ngo 1.26.0\n"
		f["third_party/"+dir+"/"+pkgDir+pkg+".go"] = "// Package " + pkg + " is a stub.\npackage " + pkg + "\n\n// " + typ + " is a value.\ntype " + typ + " " + under + "\n\n" +
			"// UnmarshalText reads it.\nfunc (x *" + typ + ") UnmarshalText(b []byte) error { return nil }\n\n// MarshalText writes it.\nfunc (x " + typ + ") MarshalText() ([]byte, error) { return nil, nil }\n"
	}
	f := withParams(t, "\t// A is documented.\n\tA guuid.UUID `query:\"a\"`\n"+
		"\t// B is documented.\n\tB *fuuid.UUID `query:\"b\"`\n"+
		"\t// C is documented.\n\tC []fuuid5.UUID `query:\"c\" validate:\"max=5\"`\n"+
		"\t// D is documented.\n\tD civil.Date `query:\"d\"`\n"+
		"\t// E is documented.\n\tE decimal.Decimal `query:\"e\" example:\"12.50\"`\n"+
		"\t// F is documented.\n\tF Stamp `query:\"f\"`\n"+
		"\t// G is documented.\n\tG netip.Addr `query:\"g\"`\n"+
		"\t// H is documented.\n\tH civil.Time `query:\"h\"`\n"+
		"\t// I is documented.\n\tI UUID `query:\"i\"`\n"+
		"\t// J is documented.\n\tJ other.UUID `query:\"j\"`")
	f.Replace(t, rest, "\t\"context\"\n", "\t\"context\"\n\n\t\"cloud.google.com/go/civil\"\n\tfuuid \"github.com/gofrs/uuid\"\n\tfuuid5 \"github.com/gofrs/uuid/v5\"\n\tguuid \"github.com/google/uuid\"\n\t\"github.com/shopspring/decimal\"\n\tother \"example.org/other/uuid\"\n")
	// The same types in a body.
	f[rest] += "\n// Order is a body.\ntype Order struct {\n\t// ID of it.\n\tID guuid.UUID `json:\"id\"`\n\t// Day of it.\n\tDay civil.Date `json:\"day\"`\n\t// Total of it.\n\tTotal decimal.Decimal `json:\"total\"`\n}\n\n" +
		"// OrderInput is an input.\ntype OrderInput struct {\n\t// Body is the order.\n\tBody Order `body:\"\"`\n}\n\n// PutOrder stores an order.\n//\n//dovela:route POST /orders\nfunc (h *NoteHandler) PutOrder(ctx context.Context, in OrderInput) error { return nil }\n"
	// The types as their packages declare them.
	stub(f, "google", "github.com/google/uuid", "", "uuid", "UUID", "[16]byte")
	stub(f, "gofrs", "github.com/gofrs/uuid", "", "uuid", "UUID", "[16]byte")
	stub(f, "gofrs5", "github.com/gofrs/uuid/v5", "", "uuid", "UUID", "[16]byte")
	stub(f, "gcloud", "cloud.google.com/go", "civil/", "civil", "Date", "struct{ Year, Month, Day int }")
	f["third_party/gcloud/civil/time.go"] = "package civil\n\n// Time is a time of day.\ntype Time struct{ h int }\n\n// UnmarshalText reads it.\nfunc (x *Time) UnmarshalText(b []byte) error { return nil }\n"
	stub(f, "decimal", "github.com/shopspring/decimal", "", "decimal", "Decimal", "struct{ exp int32 }")
	stub(f, "other", "example.org/other", "uuid/", "uuid", "UUID", "[16]byte")
	var extra []string
	for mod, dir := range map[string]string{"github.com/google/uuid": "google", "github.com/gofrs/uuid": "gofrs", "github.com/gofrs/uuid/v5": "gofrs5",
		"cloud.google.com/go": "gcloud", "github.com/shopspring/decimal": "decimal", "example.org/other": "other"} {
		version := "v1.0.0"
		if strings.HasSuffix(mod, "/v5") {
			version = "v5.0.0"
		}
		extra = append(extra, "require "+mod+" "+version, "replace "+mod+" => ./third_party/"+dir)
	}
	res := run(t, f, extra...)
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.get")
	for name, want := range map[string]string{"a": "uuid", "b": "uuid", "d": "date", "e": "decimal", "f": "date-time", "g": "", "h": "", "i": "", "j": ""} {
		p := param(ep, "query", name)
		// Only a pointer is nullable, as the pointer parameters of the basic
		// types are.
		if p == nil || p.Schema.Type != "string" || p.Schema.Format != want || p.Schema.Ref != "" || p.Schema.Nullable != strings.HasPrefix(p.Schema.GoType, "*") {
			t.Errorf("%s: schema %s, want a string of format %q", name, asJSON(p), want)
		}
	}
	if p := param(ep, "query", "c"); p == nil || p.Schema.Type != "array" || p.Schema.Items == nil || p.Schema.Items.Format != "uuid" || p.Schema.Format != "" {
		t.Errorf("c: %s", asJSON(p))
	}
	if p := param(ep, "query", "e"); p.Schema.Example != "12.50" {
		t.Errorf("e: example %#v, want the text of the tag", p.Schema.Example)
	}
	// Bodies keep the schemas that v1.2.0 gave these types: no format, and a
	// struct is a component.
	got := map[string]string{}
	for _, s := range res.Manifest.Schemas {
		got[s.Name] = asJSON(s)
	}
	for name, want := range map[string]string{
		"Order": `{"name":"Order","type":"object","description":"Is a body.","properties":[{"name":"id","schema":{"type":"string","description":"ID of it.","go_type":"uuid.UUID"}},` +
			`{"name":"day","schema":{"description":"Day of it.","ref":"Date"}},{"name":"total","schema":{"description":"Total of it.","ref":"Decimal"}}],"go_type":"rest.Order"}`,
		"Date": `{"name":"Date","type":"object","properties":[{"name":"Year","schema":{"type":"integer","format":"int64","go_type":"int"}},{"name":"Month","schema":{"type":"integer","format":"int64","go_type":"int"}},` +
			`{"name":"Day","schema":{"type":"integer","format":"int64","go_type":"int"}}],"go_type":"civil.Date"}`,
		"Decimal": `{"name":"Decimal","type":"string","go_type":"decimal.Decimal"}`,
	} {
		if got[name] != want {
			t.Errorf("component %s:\n got %s\nwant %s", name, got[name], want)
		}
	}
	if len(got) != 4 { // and Note
		t.Errorf("components: %v", got)
	}
}

// The option date reads a time.Time as a day.
func TestDateParameters(t *testing.T) {
	t.Parallel()
	f := withParams(t, "\t// From this day.\n\tFrom time.Time `query:\"from,date\" default:\"2024-01-31\" example:\"2024-02-29\" validate:\"required\"`\n"+
		"\t// Seen is a cookie.\n\tSeen *time.Time `cookie:\"seen,date\"`\n"+
		"\t// Days are many.\n\tDays []time.Time `query:\"days,comma,date\" validate:\"max=31\" default:\"2024-01-01, 2024-01-02\" example:\"2024-03-01,2024-03-02\"`\n"+
		"\t// Each is repeated.\n\tEach []time.Time `query:\"each,date\" default:\"2024-01-01\"`\n"+
		"\t// At is a moment.\n\tAt time.Time `query:\"at\" default:\"2024-01-31T10:00:00Z\"`")
	f.Replace(t, rest, "//dovela:route GET /notes/{id}", "//dovela:route GET /notes/{id}/{day}")
	f.Replace(t, rest, "\t// ID of the note.\n", "\t// Day of it.\n\tDay time.Time `path:\"day,date\"`\n\t// ID of the note.\n")
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.get")
	for _, c := range []struct{ in, name, schema string }{
		{"path", "day", `{"type":"string","format":"date","go_type":"time.Time"}`},
		{"query", "from", `{"type":"string","format":"date","example":"2024-02-29","default":"2024-01-31","go_type":"time.Time"}`},
		{"cookie", "seen", `{"type":"string","format":"date","nullable":true,"go_type":"*time.Time"}`},
		{"query", "days", `{"type":"array","items":{"type":"string","format":"date","go_type":"time.Time"},"max_items":31,"example":["2024-03-01","2024-03-02"],"default":["2024-01-01","2024-01-02"],"go_type":"[]time.Time"}`},
		{"query", "each", `{"type":"array","items":{"type":"string","format":"date","go_type":"time.Time"},"default":["2024-01-01"],"go_type":"[]time.Time"}`},
		// Without the option, a time is a date-time as before.
		{"query", "at", `{"type":"string","format":"date-time","default":"2024-01-31T10:00:00Z","go_type":"time.Time"}`},
	} {
		if p := param(ep, c.in, c.name); p == nil || asJSON(p.Schema) != c.schema {
			t.Errorf("%s %s:\n got %s\nwant %s", c.in, c.name, asJSON(p), c.schema)
		}
	}
	if p := param(ep, "query", "days"); p.Separator != "," {
		t.Errorf("days: separator %q", p.Separator)
	}
	if p := param(ep, "query", "each"); p.Separator != "" {
		t.Errorf("each: separator %q", p.Separator)
	}
	for name, want := range map[string][3]bool{"Day": {true, false, false}, "From": {true, false, false}, "Seen": {true, false, false},
		"Days": {true, true, true}, "Each": {true, false, false}, "At": {false, false, false}} {
		fld := inputField(res, name)
		if fld == nil || fld.Text || fld.Date != want[0] || (fld.Split == ",") != want[1] || fld.CountFirst() != want[2] {
			t.Errorf("field %s: %+v", name, fld)
		}
	}
	// The name of the field is the name without its options.
	if fld := inputField(res, "Days"); fld.Param != "days" {
		t.Errorf("Days binds %q", fld.Param)
	}

	for name, c := range map[string]struct{ field, want string }{
		"not a time":            {"X string `query:\"x,date\"`", "GetNoteInput.X: the option date applies to time.Time parameters"},
		"a number":              {"X int `query:\"x,date\"`", "the option date applies to time.Time parameters"},
		"a type with a time":    {"X Stamp `query:\"x,date\"`", "the option date applies to time.Time parameters"},
		"default with a time":   {"X time.Time `query:\"x,date\" default:\"2024-01-01T00:00:00Z\"`", "invalid default \"2024-01-01T00:00:00Z\": not a date in the form 2006-01-02"},
		"default not a day":     {"X time.Time `query:\"x,date\" default:\"2024-02-30\"`", "invalid default \"2024-02-30\""},
		"default of a list":     {"X []time.Time `query:\"x,date,comma\" validate:\"max=5\" default:\"2024-01-01,2024-1-2\"`", "invalid default"},
		"example not a day":     {"X time.Time `query:\"x,date\" example:\"tomorrow\"`", "invalid example \"tomorrow\": not a date in the form 2006-01-02"},
		"example of a list":     {"X []time.Time `query:\"x,comma,date\" validate:\"max=5\" example:\"2024-01-01,x\"`", "invalid example"},
		"date-only default":     {"X time.Time `query:\"x\" default:\"2024-01-01\"`", "invalid default \"2024-01-01\": not a time in RFC 3339 format"},
		"unknown option":        {"X time.Time `query:\"x,day\"`", "GetNoteInput.X: unknown option \"day\" in the query tag"},
		"repeated option":       {"X time.Time `query:\"x,date,date\"`", "option \"date\" is repeated in the query tag"},
		"an option in a cookie": {"X time.Time `cookie:\"x,time\"`", "unknown option \"time\" in the cookie tag"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := run(t, withParams(t, "\t// X is documented.\n\t"+c.field))
			if len(res.Diagnostics) != 1 || res.Diagnostics[0].Rule != "DOV106" || res.Diagnostics[0].Severity != analyzer.Error || !strings.Contains(res.Diagnostics[0].Message, c.want) {
				t.Errorf("diagnostics %v, want one DOV106 with %q", res.Diagnostics, c.want)
			}
		})
	}
}

// A list may arrive in one value: with the option comma in a query, and
// always in a header. Both declare how long they may be.
func TestListParameters(t *testing.T) {
	t.Parallel()
	res := run(t, withParams(t, "\t// IDs are many.\n\tIDs []int64 `query:\"ids,comma\" validate:\"required,max=100\" default:\"1, 2,,3\" example:\"4,5\"`\n"+
		"\t// Tags are many.\n\tTags []string `header:\"X-Tags\" validate:\"max=20\" default:\"a, \\\"b, c\\\"\" example:\"x, y\"`\n"+
		"\t// Exact has a length.\n\tExact []bool `query:\"exact,comma\" validate:\"len=2\"`\n"+
		"\t// Both has two bounds.\n\tBoth []Word `header:\"X-Both\" validate:\"max=9,len=4\"`\n"+
		"\t// Plain is repeated.\n\tPlain []string `query:\"plain\" default:\"a,b\" example:\"c,d\"`"))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.get")
	for _, c := range []struct{ in, name, separator, schema string }{
		{"query", "ids", ",", `{"type":"array","items":{"type":"integer","format":"int64","go_type":"int64"},"max_items":100,"example":[4,5],"default":[1,2,3],"go_type":"[]int64"}`},
		{"header", "X-Tags", "", `{"type":"array","items":{"type":"string","go_type":"string"},"max_items":20,"example":["x","y"],"default":["a","\"b, c\""],"go_type":"[]string"}`},
		{"query", "exact", ",", `{"type":"array","items":{"type":"boolean","go_type":"bool"},"min_items":2,"max_items":2,"go_type":"[]bool"}`},
		// A list without the option is what it was: one element in its tags.
		{"query", "plain", "", `{"type":"array","items":{"type":"string","go_type":"string"},"example":["c,d"],"default":["a,b"],"go_type":"[]string"}`},
	} {
		p := param(ep, c.in, c.name)
		if p == nil || asJSON(p.Schema) != c.schema || p.Separator != c.separator {
			t.Errorf("%s %s:\n got %s\nwant %s with the separator %q", c.in, c.name, asJSON(p), c.schema, c.separator)
		}
	}
	if p := param(ep, "query", "ids"); !p.Required {
		t.Error("ids is not required")
	}
	for name, want := range map[string]struct {
		n    int
		rule string
	}{"IDs": {100, "max"}, "Tags": {20, "max"}, "Exact": {2, "len"}, "Both": {4, "len"}} {
		fld := inputField(res, name)
		n, rule, ok := fld.ListBound()
		if !fld.CountFirst() || !ok || n != want.n || rule != want.rule {
			t.Errorf("%s: bound %d by %s (%v), counted first %v", name, n, rule, ok, fld.CountFirst())
		}
	}
	if fld := inputField(res, "Plain"); fld.CountFirst() || fld.Split != "" {
		t.Errorf("a repeated list is read in a new way: %+v", fld)
	}
	if got := inputField(res, "IDs").Elems("1, 2,,3"); strings.Join(got, "|") != "1|2|3" {
		t.Errorf("elements of the default: %q", got)
	}

	for name, c := range map[string]struct{ field, want string }{
		"comma, not a list":       {"X string `query:\"x,comma\"`", "GetNoteInput.X: the option comma applies to query parameters of a slice type"},
		"comma on a pointer":      {"X *int `query:\"x,comma\"`", "the option comma applies to query parameters of a slice type"},
		"comma in a cookie":       {"X string `cookie:\"x,comma\"`", "the option comma applies to query parameters of a slice type"},
		"comma list in a cookie":  {"X []string `cookie:\"x,comma\" validate:\"max=3\"`", "has unsupported type []string"},
		"comma without a bound":   {"X []int `query:\"x,comma\"`", "query parameter \"x\" of GetNoteInput.X is a list without an upper bound"},
		"comma with min":          {"X []int `query:\"x,comma\" validate:\"min=1\"`", "is a list without an upper bound"},
		"header without a bound":  {"X []string `header:\"X-List\"`", "header parameter \"X-List\" of GetNoteInput.X is a list without an upper bound"},
		"default over the bound":  {"X []int `query:\"x,comma\" validate:\"max=2\" default:\"1,2,3\"`", "invalid default \"1,2,3\": it holds 3 elements, more than max=2 allows"},
		"default over len":        {"X []string `header:\"X-List\" validate:\"max=5,len=1\" default:\"a, b\"`", "it holds 2 elements, more than len=1 allows"},
		"default of no element":   {"X []int `query:\"x,comma\" validate:\"max=2\" default:\", ,\"`", "invalid default \", ,\": it holds no element"},
		"default of another type": {"X []int `query:\"x,comma\" validate:\"max=5\" default:\"1,two\"`", "invalid default \"1,two\": not a valid int"},
		"list of lists":           {"X [][]int `query:\"x,comma\" validate:\"max=5\"`", "has unsupported type [][]int"},
		"header list of pointers": {"X []*string `header:\"X-List\" validate:\"max=5\"`", "has unsupported type []*string"},
		"pointer to a list":       {"X *[]string `header:\"X-List\" validate:\"max=5\"`", "has unsupported type *[]string"},
		// A default that a request without the parameter could not pass.
		"default under len":     {"X []string `header:\"X-List\" validate:\"len=2\" default:\"a\"`", "invalid default \"a\": it holds 1 elements, fewer than len=2 asks for"},
		"default under min":     {"X []int `query:\"x,comma\" validate:\"min=3,max=5\" default:\"1,2\"`", "invalid default \"1,2\": it holds 2 elements, fewer than min=3 asks for"},
		"default over max, min": {"X []int `query:\"x,comma\" validate:\"min=1,max=2\" default:\"1,2,3\"`", "it holds 3 elements, more than max=2 allows"},
		// A slice of bytes is one base64 string in the documents: not a list.
		"header list of bytes":       {"X []byte `header:\"X-Sig\" validate:\"max=64\"`", "header parameter \"X-Sig\" of GetNoteInput.X has unsupported type []byte"},
		"header list of uint8":       {"X []uint8 `header:\"X-Sig\" validate:\"max=64\"`", "has unsupported type []uint8"},
		"header list of named bytes": {"X []Octet `header:\"X-Sig\" validate:\"max=64\"`", "has unsupported type []rest.Octet"},
		"comma list of bytes":        {"X []byte `query:\"raw,comma\" validate:\"max=64\"`", "query parameter \"raw\" of GetNoteInput.X has unsupported type []byte"},
		"comma list of named bytes":  {"X []Octet `query:\"raw,comma\" validate:\"max=64\"`", "has unsupported type []rest.Octet"},
		// A type that encodes itself is a string in the documents, and a
		// parameter reads its number.
		"header list of slog.Level": {"X []slog.Level `header:\"X-Levels\" validate:\"max=3\"`", "header parameter \"X-Levels\" of GetNoteInput.X has unsupported type []slog.Level"},
		"comma list of slog.Level":  {"X []slog.Level `query:\"l,comma\" validate:\"max=3\"`", "has unsupported type []slog.Level"},
		"comma list of json.Number": {"X []json.Number `query:\"n,comma\" validate:\"max=3\"`", "has unsupported type []json.Number"},
		"header list of a flag":     {"X []Flag `header:\"X-Flags\" validate:\"max=3\"`", "has unsupported type []rest.Flag"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := run(t, withParams(t, "\t// X is documented.\n\t"+c.field))
			if len(res.Diagnostics) != 1 || res.Diagnostics[0].Rule != "DOV106" || res.Diagnostics[0].Severity != analyzer.Error || !strings.Contains(res.Diagnostics[0].Message, c.want) {
				t.Errorf("diagnostics %v, want one DOV106 with %q", res.Diagnostics, c.want)
			}
		})
	}
	// What v1.2.0 took, it takes: these types as a repeated query parameter,
	// with the schema they have always had, and a default that does not pass
	// the rules of its list. No diagnostic.
	old := run(t, withParams(t, "\t// A is documented.\n\tA []byte `query:\"a\"`\n"+
		"\t// B is documented.\n\tB []slog.Level `query:\"b\"`\n"+
		"\t// C is documented.\n\tC []Octet `query:\"c\" validate:\"max=3\"`\n"+
		"\t// D is documented.\n\tD []string `query:\"d\" validate:\"min=2\" default:\"one\"`\n"+
		"\t// E is documented.\n\tE slog.Level `header:\"X-Level\"`"))
	for _, d := range old.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
	for name, want := range map[string]string{
		"a": `{"type":"string","format":"byte","go_type":"[]byte"}`,
		"b": `{"type":"array","items":{"type":"string","go_type":"slog.Level"},"go_type":"[]slog.Level"}`,
		"c": `{"type":"string","format":"byte","max_items":3,"go_type":"[]rest.Octet"}`,
		"d": `{"type":"array","items":{"type":"string","go_type":"string"},"min_items":2,"default":["one"],"go_type":"[]string"}`,
	} {
		if p := param(endpoint(old.Manifest, "notes.get"), "query", name); p == nil || asJSON(p.Schema) != want || p.Separator != "" {
			t.Errorf("%s: %s, want the schema of v1.2.0 %s", name, asJSON(p), want)
		}
	}
	for _, name := range []string{"A", "B", "C", "D"} {
		if fld := inputField(old, name); fld == nil || fld.CountFirst() {
			t.Errorf("%s is read in a new way: %+v", name, fld)
		}
	}
	// A comma in the path is refused twice over: the type and the route.
	f := withParams(t, "")
	f.Replace(t, rest, "ID int64 `path:\"id\" validate:\"min=1\"`", "ID int64 `path:\"id,comma\"`")
	if ds := run(t, f).Diagnostics; len(ds) != 1 || !strings.Contains(ds[0].Message, "the option comma applies to query parameters of a slice type") {
		t.Errorf("comma in the path: %v", ds)
	}
	// The whole Cookie header is still reported when it is read as a list.
	expectRule(t, withParams(t, "\t// Raw is documented.\n\tRaw []string `header:\"Cookie\" validate:\"max=50\"`"), "DOV116", 1)
}

// Query names may hold dots and brackets after the first character.
func TestParameterNames(t *testing.T) {
	t.Parallel()
	res := run(t, withParams(t, "\t// A is documented.\n\tA string `query:\"filter[name]\"`\n"+
		"\t// B is documented.\n\tB []int `query:\"ids[]\"`\n"+
		"\t// C is documented.\n\tC int `query:\"page.size\" default:\"20\"`\n"+
		"\t// D is documented.\n\tD string `query:\"a]b[.-_\"`\n"+
		"\t// E is documented.\n\tE []int `query:\"e[],comma\" validate:\"max=3\"`"))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
	if got, want := paramNames(endpoint(res.Manifest, "notes.get")), "query:filter[name] query:ids[] query:page.size query:a]b[.-_ query:e[] path:id"; got != want {
		t.Errorf("parameters %q, want %q", got, want)
	}
	for _, tag := range []string{"query:\".a\"", "query:\"[a]\"", "query:\"a b\"", "query:\"a&b\"", "query:\"a=b\"", "query:\"a/b\"", "query:\"\"", "query:\",comma\"",
		"path:\"a.b\"", "path:\"a[]\"", "cookie:\"a[]\"", "cookie:\"\"", "header:\"\""} {
		res := run(t, withParams(t, "\t// X is documented.\n\tX string `"+tag+"`"))
		ds := diagnosticsOf(res, "DOV106")
		if len(ds) != 1 || ds[0].Severity != analyzer.Error || !strings.Contains(ds[0].Message, "empty or invalid") {
			t.Errorf("%s: %v", tag, ds)
		}
	}
	// A comma after a query name starts the options.
	if ds := run(t, withParams(t, "\t// X is documented.\n\tX string `query:\"a,b\"`")).Diagnostics; len(ds) != 1 || !strings.Contains(ds[0].Message, "unknown option \"b\" in the query tag") ||
		!strings.Contains(ds[0].Hint, "comma (query lists) and date") {
		t.Errorf("an unknown option: %v", ds)
	}
}

// A header tag has no options: the whole tag is the name, as before. A name
// that no HTTP request can carry still binds, with a warning.
func TestHeaderTagsHaveNoOptions(t *testing.T) {
	t.Parallel()
	for tag, name := range map[string]string{"X-From,date": "X-From,date", "X-Tags,comma": "X-Tags,comma", "X From": "X From", " X-Padded": " X-Padded", "X-Día": "X-Día"} {
		res := run(t, withParams(t, "\t// X is documented.\n\tX string `header:\""+tag+"\" default:\"d\"`"))
		if len(res.Diagnostics) != 1 {
			t.Errorf("%s: %v, want one warning", tag, res.Diagnostics)
			continue
		}
		d := res.Diagnostics[0]
		if d.Rule != "DOV106" || d.Severity != analyzer.Warning || !strings.Contains(d.Message, "is not a valid header name: no HTTP request can carry it") || !strings.Contains(d.Hint, "header tags take no options") {
			t.Errorf("%s: %s (%s)", tag, d, d.Hint)
		}
		// What the documents say is what v1.2.0 said.
		p := param(endpoint(res.Manifest, "notes.get"), "header", name)
		if p == nil || asJSON(p) != `{"name":`+asJSON(name)+`,"in":"header","field":"X","schema":{"type":"string","default":"d","go_type":"string"},"description":"X is documented."}` {
			t.Errorf("%s: parameter %s", tag, asJSON(p))
		}
		if fld := inputField(res, "X"); fld == nil || fld.Param != name || fld.Date || fld.Split != "" || fld.Text {
			t.Errorf("%s: field %+v", tag, fld)
		}
	}
	// The option date on a time.Time header is the same: the name, and a
	// date-time.
	res := run(t, withParams(t, "\t// X is documented.\n\tX time.Time `header:\"X-Day,date\"`"))
	if p := param(endpoint(res.Manifest, "notes.get"), "header", "X-Day,date"); p == nil || p.Schema.Format != "date-time" || len(res.Diagnostics) != 1 || res.Diagnostics[0].Severity != analyzer.Warning {
		t.Errorf("a date in a header: %s, %v", asJSON(p), res.Diagnostics)
	}
	// Names that are tokens get no warning.
	for _, tag := range []string{"X-Caller", "x_y.z", "!#$%&'*+-.^_|~09"} {
		for _, d := range run(t, withParams(t, "\t// X is documented.\n\tX string `header:\""+tag+"\"`")).Diagnostics {
			t.Errorf("%s: unexpected %s", tag, d)
		}
	}
}

// A date in a header is a type that reads it, as docs/CONVENTIONS.md shows: a
// struct that embeds time.Time and has its own UnmarshalText is a text type,
// with no format, since it does not read what time.Time reads.
func TestHeaderDateWithATextType(t *testing.T) {
	t.Parallel()
	f := withParams(t, "\t// Since is the first day.\n\tSince Day `header:\"X-Since\"`\n\t// Until is the last day.\n\tUntil *Day `header:\"X-Until\" validate:\"required\"`")
	f[rest] += "\n// Day is a day, written as 2006-01-02.\ntype Day struct{ time.Time }\n\n// UnmarshalText reads a day.\nfunc (d *Day) UnmarshalText(text []byte) error {\n" +
		"\tt, err := time.Parse(time.DateOnly, string(text))\n\td.Time = t\n\treturn err\n}\n"
	res := run(t, f)
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.get")
	if p := param(ep, "header", "X-Since"); p == nil || asJSON(p.Schema) != `{"type":"string","description":"Is a day, written as 2006-01-02.","go_type":"rest.Day"}` || p.Required {
		t.Errorf("X-Since: %s", asJSON(p))
	}
	if p := param(ep, "header", "X-Until"); p == nil || p.Schema.Type != "string" || p.Schema.Format != "" || !p.Schema.Nullable || !p.Required {
		t.Errorf("X-Until: %s", asJSON(p))
	}
	if fld := inputField(res, "Since"); fld == nil || !fld.Text || fld.Date {
		t.Errorf("Since: %+v", fld)
	}
}

// A cookie tag next to another binding tag binds nothing, with the warning it
// has always had, also when it holds an option: it is not read.
func TestIgnoredCookieTagWithOptionsStaysIgnored(t *testing.T) {
	t.Parallel()
	for _, tag := range []string{"cookie:\"seen,date\"", "cookie:\"seen,bogus\"", "cookie:\"a b,comma\""} {
		res := run(t, withParams(t, "\t// At is documented.\n\tAt time.Time `query:\"at\" "+tag+"`"))
		if len(res.Diagnostics) != 1 || res.Diagnostics[0].Severity != analyzer.Warning || !strings.Contains(res.Diagnostics[0].Message, "the cookie tag of input field GetNoteInput.At is ignored: the field has another binding tag") {
			t.Errorf("%s: %v", tag, res.Diagnostics)
		}
		ep := endpoint(res.Manifest, "notes.get")
		if p := param(ep, "query", "at"); p == nil || p.Schema.Format != "date-time" || strings.Contains(paramNames(ep), "cookie") {
			t.Errorf("%s: parameters %s", tag, paramNames(ep))
		}
	}
	// A form tag binds nothing in an input: alone it is no binding tag.
	res := run(t, withParams(t, "\t// F is documented.\n\tF string `form:\"f\"`"))
	if ds := diagnosticsOf(res, "DOV106"); len(ds) != 1 || ds[0].Severity != analyzer.Error || !strings.Contains(ds[0].Message, "needs exactly one binding tag") {
		t.Errorf("a form tag alone: %v", res.Diagnostics)
	}
	res = run(t, withParams(t, "\t// F is documented.\n\tF string `query:\"f\" form:\"f,date\"`"))
	if len(res.Diagnostics) != 0 || param(endpoint(res.Manifest, "notes.get"), "query", "f") == nil {
		t.Errorf("a form tag next to a query tag: %v", res.Diagnostics)
	}
}
