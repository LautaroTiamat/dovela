package analyzer_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// exact turns on the two switches of dovela.json given.
func exact(t *testing.T, f testmod.Files, required, nullable bool) testmod.Files {
	t.Helper()
	f = f.Clone()
	f.Replace(t, "dovela.json", `"version": 1,`, fmt.Sprintf(`"version": 1, "schemas": {"responseRequired": %t, "responseNullable": %t},`, required, nullable))
	return f
}

// property returns the property name of the component, and whether the
// component lists it as required.
func property(t *testing.T, m *model.Manifest, comp, name string) (model.Schema, bool) {
	t.Helper()
	c := component(m, comp)
	if c == nil {
		t.Fatalf("no component %s", comp)
	}
	for _, p := range c.Properties {
		if p.Name == name {
			return p.Schema, slices.Contains(c.Required, name)
		}
	}
	t.Fatalf("%s has no property %s: %+v", comp, name, c.Properties)
	return model.Schema{}, false
}

const exactTypes = `// Part is a part of a report.
type Part struct {
	// N is a number.
	N int ` + "`json:\"n\"`" + `
	// Tags of the part.
	Tags []string ` + "`json:\"tags\"`" + `
}

// Base is embedded by value.
type Base struct {
	// Kind of the report.
	Kind string ` + "`json:\"kind\"`" + `
	// Since is optional.
	Since string ` + "`json:\"since,omitempty\"`" + `
}

// Extra is embedded by pointer.
type Extra struct {
	// Owner of the report.
	Owner string ` + "`json:\"owner\"`" + `
}

// Names is a list with a name.
type Names []string

// Odds decides by itself when it is zero.
type Odds []int

// IsZero reports whether it is left out.
func (o Odds) IsZero() bool { return len(o) == 1 }

// Code encodes itself.
type Code struct{ n int }

// MarshalText encodes it.
func (c Code) MarshalText() ([]byte, error) { return nil, nil }

// Page is a page of items.
type Page[T any] struct {
	// Items of the page.
	Items []T ` + "`json:\"items\"`" + `
	// Next page, when there is one.
	Next *string ` + "`json:\"next,omitempty\"`" + `
}

// Node is a node of a tree.
type Node struct {
	// Name of the node.
	Name string ` + "`json:\"name\"`" + `
	// Children of the node.
	Children []*Node ` + "`json:\"children\"`" + `
	// Parent of the node.
	Parent *Node ` + "`json:\"parent,omitempty\"`" + `
}

// Report is what the endpoint returns.
type Report struct {
	Base
	*Extra
	// Plain is always written.
	Plain int ` + "`json:\"plain\"`" + `
	// Untagged has no tag.
	Untagged string
	// Empty is left out when it is zero.
	Empty int ` + "`json:\"empty,omitempty\"`" + `
	// Zero is left out when it is zero.
	Zero int ` + "`json:\"zero,omitzero\"`" + `
	// Hidden is never written.
	Hidden int ` + "`json:\"-\"`" + `
	// Needed has a rule.
	Needed []string ` + "`json:\"needed\" validate:\"required\"`" + `
	// NeededEmpty has a rule and is left out.
	NeededEmpty *int ` + "`json:\"needed_empty,omitempty\" validate:\"required\"`" + `
	// List of numbers.
	List []int ` + "`json:\"list\"`" + `
	// ListEmpty is left out when it is empty.
	ListEmpty []int ` + "`json:\"list_empty,omitempty\"`" + `
	// ListZero is left out when it is nil.
	ListZero []int ` + "`json:\"list_zero,omitzero\"`" + `
	// Map of numbers.
	Map map[string]int ` + "`json:\"map\"`" + `
	// MapEmpty is left out when it is empty.
	MapEmpty map[string]int ` + "`json:\"map_empty,omitempty\"`" + `
	// Bytes of the report.
	Bytes []byte ` + "`json:\"bytes\"`" + `
	// Names of the report.
	Names Names ` + "`json:\"names\"`" + `
	// Odds is left out when it says so.
	Odds Odds ` + "`json:\"odds,omitzero\"`" + `
	// OddsEmpty is left out when it is empty.
	OddsEmpty Odds ` + "`json:\"odds_empty,omitempty,omitzero\"`" + `
	// Pointer to a number.
	Pointer *int ` + "`json:\"pointer\"`" + `
	// PointerEmpty is left out when it is nil.
	PointerEmpty *int ` + "`json:\"pointer_empty,omitempty\"`" + `
	// PointerList points to a list.
	PointerList *[]int ` + "`json:\"pointer_list,omitempty\"`" + `
	// Nested lists.
	Nested [][]int ` + "`json:\"nested,omitempty\"`" + `
	// Groups of lists.
	Groups map[string][]int ` + "`json:\"groups,omitempty\"`" + `
	// Pointers in a list.
	Pointers []*int ` + "`json:\"pointers,omitempty\"`" + `
	// Fixed has three numbers.
	Fixed [3]int ` + "`json:\"fixed\"`" + `
	// Part of the report.
	Part Part ` + "`json:\"part\"`" + `
	// PartPointer is another part.
	PartPointer *Part ` + "`json:\"part_pointer\"`" + `
	// PartEmpty is left out when it is nil.
	PartEmpty *Part ` + "`json:\"part_empty,omitempty\"`" + `
	// Code of the report.
	Code Code ` + "`json:\"code\"`" + `
	// CodePointer is left out when it is nil.
	CodePointer *Code ` + "`json:\"code_pointer,omitempty\"`" + `
	// Any value.
	Any any ` + "`json:\"any\"`" + `
	// Inline is a struct without a name.
	Inline struct {
		// Tags of it.
		Tags []string ` + "`json:\"tags\"`" + `
	} ` + "`json:\"inline\"`" + `
	// Page of parts.
	Page Page[Part] ` + "`json:\"page\"`" + `
	// Tree of the report.
	Tree Node ` + "`json:\"tree\"`" + `
}
`

func reporting() testmod.Files {
	return withRest("", exactTypes+"\n"+exportHandler("", "Report", "return Report{}, nil"))
}

// schemas.responseRequired lists, in the types that are only sent, the
// properties that encoding/json always writes.
func TestResponseRequired(t *testing.T) {
	t.Parallel()
	res := run(t, exact(t, reporting(), true, false))
	onlyRules(t, res)
	m := res.Manifest
	for comp, want := range map[string][]string{
		// In the order of the fields. Extra is embedded by pointer: when it
		// is nil, its fields are not written.
		// needed_empty has the rule required and omitempty: it is left out
		// when it is nil, whatever the rule says of a request.
		"Report":     {"kind", "plain", "Untagged", "needed", "list", "map", "bytes", "names", "pointer", "fixed", "part", "part_pointer", "code", "any", "inline", "page", "tree"},
		"Part":       {"n", "tags"},
		"Node":       {"name", "children"},
		"PageOfPart": {"items"},
		"Note":       {"id", "text"},
	} {
		c := component(m, comp)
		if c == nil || !slices.Equal(c.Required, want) {
			t.Errorf("%s: required %q, want %q", comp, c.Required, want)
		}
	}
	// A type that encodes itself is not described by its fields.
	if c := component(m, "Code"); c == nil || c.Type != "string" || len(c.Required) != 0 {
		t.Errorf("Code: %+v", c)
	}
	// The struct without a name follows the type that contains it.
	if inline, _ := property(t, m, "Report", "inline"); !slices.Equal(inline.Required, []string{"tags"}) {
		t.Errorf("inline: %+v", inline)
	}
	// Alone, it leaves what can be null as it was.
	off := run(t, reporting()).Manifest
	for _, c := range m.Schemas {
		before := component(off, c.Name)
		if before == nil {
			t.Fatalf("%s is new", c.Name)
		}
		with := c
		with.Required = before.Required
		for i := range with.Properties {
			if with.Properties[i].Name == "inline" {
				p := with.Properties[i]
				p.Schema.Required = nil
				with.Properties = slices.Clone(with.Properties)
				with.Properties[i] = p
			}
		}
		if got, want := asText(t, with), asText(t, before); got != want {
			t.Errorf("%s changed more than its required list:\n%s\n%s", c.Name, got, want)
		}
	}
}

// schemas.responseNullable says, in the types that are only sent, exactly
// which properties can be null.
func TestResponseNullable(t *testing.T) {
	t.Parallel()
	res := run(t, exact(t, reporting(), false, true))
	onlyRules(t, res)
	m := res.Manifest
	for name, want := range map[string]bool{
		// needed has the rule required, which nothing checks on a response:
		// a nil list is written as null.
		"plain": false, "needed": true, "needed_empty": false,
		"list": true, "list_empty": false, "list_zero": false,
		"map": true, "map_empty": false, "bytes": true, "names": true, "odds": true, "odds_empty": false,
		"pointer": true, "pointer_empty": false, "pointer_list": true,
		"nested": false, "groups": false, "pointers": false, "fixed": false,
		"part": false, "part_pointer": true, "part_empty": false,
		"code": false, "code_pointer": true, "any": false, "inline": false, "page": false, "tree": false,
	} {
		if p, _ := property(t, m, "Report", name); p.Nullable != want {
			t.Errorf("%s: nullable %t, want %t (%s)", name, p.Nullable, want, asText(t, p))
		}
	}
	// What is inside a list or a map is never left out.
	nested, _ := property(t, m, "Report", "nested")
	groups, _ := property(t, m, "Report", "groups")
	pointers, _ := property(t, m, "Report", "pointers")
	if nested.Items == nil || !nested.Items.Nullable || groups.AdditionalProperties == nil || !groups.AdditionalProperties.Nullable || pointers.Items == nil || !pointers.Items.Nullable {
		t.Errorf("elements: %s %s %s", asText(t, nested), asText(t, groups), asText(t, pointers))
	}
	if list, _ := property(t, m, "Report", "list"); list.Items == nil || list.Items.Nullable {
		t.Errorf("list: %s", asText(t, list))
	}
	if inline, _ := property(t, m, "Report", "inline"); len(inline.Properties) != 1 || !inline.Properties[0].Schema.Nullable {
		t.Errorf("inline: %s", asText(t, inline))
	}
	for comp, props := range map[string]map[string]bool{
		"Part":       {"n": false, "tags": true},
		"Node":       {"name": false, "children": true, "parent": false},
		"PageOfPart": {"items": true, "next": false},
	} {
		for name, want := range props {
			if p, _ := property(t, m, comp, name); p.Nullable != want {
				t.Errorf("%s.%s: nullable %t, want %t", comp, name, p.Nullable, want)
			}
		}
	}
	// Alone, it requires nothing more.
	off := run(t, reporting()).Manifest
	for _, c := range m.Schemas {
		if before := component(off, c.Name); before == nil || !slices.Equal(c.Required, before.Required) {
			t.Errorf("%s: required %q", c.Name, c.Required)
		}
	}
	if report := component(m, "Report"); !slices.Equal(report.Required, []string{"needed", "needed_empty"}) {
		t.Errorf("required %q", report.Required)
	}
}

// Off, which is the default, nothing changes, whatever the group says, and
// the result does not depend on the run.
func TestResponseSchemasOff(t *testing.T) {
	t.Parallel()
	plain := run(t, reporting())
	onlyRules(t, plain)
	off := run(t, exact(t, reporting(), false, false))
	if got, want := schemasJSON(t, off.Manifest), schemasJSON(t, plain.Manifest); got != want {
		t.Errorf("the group alone changed the schemas:\n%s\n%s", got, want)
	}
	if report := component(plain.Manifest, "Report"); !slices.Equal(report.Required, []string{"needed", "needed_empty"}) {
		t.Errorf("required %q", report.Required)
	}
	if list, _ := property(t, plain.Manifest, "Report", "list"); list.Nullable {
		t.Error("a list is nullable")
	}
	on, again := run(t, exact(t, reporting(), true, true)), run(t, exact(t, reporting(), true, true))
	if a, b := asText(t, on.Manifest.Schemas)+asText(t, on.Manifest.Endpoints), asText(t, again.Manifest.Schemas)+asText(t, again.Manifest.Endpoints); a != b {
		t.Error("two runs differ")
	}
	if schemasJSON(t, on.Manifest) == schemasJSON(t, plain.Manifest) {
		t.Error("the switches change nothing")
	}
}

// The output of an endpoint that is not a component: a list or a map at the
// top is null when the handler returns nil.
func TestResponseNullableOutputs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, output, result string
		nullable             bool
		check                func(s *model.Schema) bool
	}{
		{"list", "[]Part", "nil", true, func(s *model.Schema) bool { return s.Type == "array" && s.Items.Ref == "Part" && !s.Items.Nullable }},
		{"map", "map[string]Part", "nil", true, func(s *model.Schema) bool { return s.Type == "object" && s.AdditionalProperties.Ref == "Part" }},
		{"list of pointers", "[]*Part", "nil", true, func(s *model.Schema) bool { return s.Items.Nullable }},
		{"named list", "Names", "nil", true, func(s *model.Schema) bool { return s.Type == "array" }},
		{"pointer", "*Part", "nil", true, func(s *model.Schema) bool { return s.Ref == "Part" }},
		{"number", "int", "0", false, func(s *model.Schema) bool { return s.Type == "integer" }},
		{"response", "dovela.Response[[]Part]", "dovela.Response[[]Part]{}", true, func(s *model.Schema) bool { return s.Type == "array" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			files := withRest("", exactTypes+"\n"+exportHandler("", c.output, "return "+c.result+", nil"))
			on := run(t, exact(t, files, false, true))
			onlyRules(t, on)
			out := endpoint(on.Manifest, "notes.export").Output
			if out == nil || out.Schema == nil || out.Schema.Nullable != c.nullable || !c.check(out.Schema) {
				t.Fatalf("output: %s", asText(t, out))
			}
			// The reply of the success status shares it.
			var body *model.TypeRef
			for _, r := range endpoint(on.Manifest, "notes.export").Responses {
				if r.Status == 200 {
					body = r.Body
				}
			}
			if asText(t, body) != asText(t, out) {
				t.Errorf("the response has %s", asText(t, body))
			}
			// Required alone leaves the output as it was.
			plain, required := run(t, files), run(t, exact(t, files, true, false))
			if a, b := asText(t, endpoint(required.Manifest, "notes.export").Output), asText(t, endpoint(plain.Manifest, "notes.export").Output); a != b {
				t.Errorf("responseRequired changed the output: %s, was %s", a, b)
			}
		})
	}
	// The data of the events of a stream.
	t.Run("stream", func(t *testing.T) {
		t.Parallel()
		f := watching(t, "//dovela:route GET /watch\n", "live.Events[[]Note]")
		res := run(t, exact(t, f, false, true))
		out := endpoint(res.Manifest, "notes.watch").Output
		if out == nil || out.Schema == nil || !out.Schema.Nullable || out.Schema.Type != "array" {
			t.Errorf("output: %s", asText(t, out))
		}
	})
}

// A type that a request also reads keeps its schema, and DOV141 says so, once
// for each type and only when the schema would have changed.
func TestResponseTypesAlsoRead(t *testing.T) {
	t.Parallel()
	const hint = "declare one type for the request and one for the response to document the response exactly"
	body := func(typ string) string {
		return importHandler("", "\t// Body is what it takes.\n\tBody "+typ+" `body:\"\"`")
	}
	read := func(files testmod.Files, required, nullable bool) ([]string, *model.Manifest, *model.Manifest) {
		res := run(t, exact(t, files, required, nullable))
		onlyRules(t, res, "DOV141")
		for _, d := range diagnosticsOf(res, "DOV141") {
			if d.Hint != hint || d.Pos.Filename != "internal/rest/extra.go" && d.Pos.Filename != "internal/rest/notes.go" || d.Pos.Line == 0 {
				t.Errorf("%+v", d)
			}
		}
		return diagnostics(res, "DOV141"), res.Manifest, run(t, files).Manifest
	}
	kept := func(on, off *model.Manifest, names ...string) {
		t.Helper()
		for _, name := range names {
			if a, b := asText(t, component(on, name)), asText(t, component(off, name)); a != b {
				t.Errorf("%s changed: %s, was %s", name, a, b)
			}
		}
	}
	changed := func(on, off *model.Manifest, names ...string) {
		t.Helper()
		for _, name := range names {
			if a, b := asText(t, component(on, name)), asText(t, component(off, name)); a == b {
				t.Errorf("%s did not change: %s", name, a)
			}
		}
	}
	msg := func(typ, which string) string {
		return "warning: type " + typ + " is sent in responses and read from requests, so schemas." + which + " leaves its schema as it is"
	}

	t.Run("body", func(t *testing.T) {
		t.Parallel()
		files := withRest("", exactTypes+"\n"+exportHandler("", "Report", "return Report{}, nil")+"\n"+body("Part"))
		got, on, off := read(files, true, true)
		if !slices.Equal(got, []string{msg("Part", "responseRequired and schemas.responseNullable")}) {
			t.Errorf("%q", got)
		}
		kept(on, off, "Part")
		changed(on, off, "Report", "Node", "PageOfPart")
		if got, _, _ := read(files, true, false); !slices.Equal(got, []string{msg("Part", "responseRequired")}) {
			t.Errorf("%q", got)
		}
		if got, _, _ := read(files, false, true); !slices.Equal(got, []string{msg("Part", "responseNullable")}) {
			t.Errorf("%q", got)
		}
		// Off: no warning.
		if res := run(t, files); len(diagnostics(res, "DOV141")) != 0 {
			t.Errorf("%q", diagnostics(res, "DOV141"))
		}
	})
	t.Run("nested, in a list and in a generic type", func(t *testing.T) {
		t.Parallel()
		// The body is a page of nodes; a node has nodes.
		files := withRest("", exactTypes+"\n"+exportHandler("", "Report", "return Report{}, nil")+"\n"+body("map[string][]*Page[Node]"))
		got, on, off := read(files, true, true)
		// Page[Node] is only read: nothing to say of it.
		if !slices.Equal(got, []string{msg("Node", "responseRequired and schemas.responseNullable")}) {
			t.Errorf("%q", got)
		}
		// Page[Node] is read and Page[Part] is not: they are two types.
		kept(on, off, "Node", "PageOfNode")
		changed(on, off, "Report", "Part", "PageOfPart")
	})
	t.Run("a field that JSON does not read", func(t *testing.T) {
		t.Parallel()
		decls := "// Taken is what the endpoint takes.\ntype Taken struct {\n\t// Name of it.\n\tName string `json:\"name\"`\n\t// Part is not read.\n\tPart Part `json:\"-\"`\n\tpart Part\n}\n\nvar _ = Taken{}.part\n"
		files := withRest("", exactTypes+decls+"\n"+exportHandler("", "Report", "return Report{}, nil")+"\n"+body("Taken"))
		got, on, off := read(files, true, true)
		if len(got) != 0 {
			t.Errorf("%q", got)
		}
		changed(on, off, "Part", "Report")
		kept(on, off, "Taken") // it is only read
	})
	t.Run("nothing to gain", func(t *testing.T) {
		t.Parallel()
		decls := "// Both is read and sent, and every field is left out when empty.\ntype Both struct {\n\t// Name of it.\n\tName string `json:\"name,omitempty\"`\n\t// Tags of it.\n\tTags []string `json:\"tags,omitempty\"`\n}\n"
		files := withRest("", decls+"\n"+exportHandler("", "Both", "return Both{}, nil")+"\n"+body("Both"))
		got, on, off := read(files, true, true)
		if len(got) != 0 {
			t.Errorf("%q", got)
		}
		kept(on, off, "Both")
	})
	t.Run("an upload", func(t *testing.T) {
		t.Parallel()
		files := withRest("", exactTypes+"\n"+exportHandler("", "Report", "return Report{}, nil")+"\n"+
			importHandler("//dovela:accepts text/csv\n", "\t// File is the file.\n\tFile dovela.Upload `body:\"\"`"))
		got, on, off := read(files, true, true)
		if len(got) != 0 {
			t.Errorf("%q", got)
		}
		changed(on, off, "Report", "Part")
	})
	t.Run("the messages of a WebSocket", func(t *testing.T) {
		t.Parallel()
		f := conversing(t, "//dovela:route GET /desk\n", "live.Socket[Order, Order]", "live.Socket[Order, Order]{Receive: func(ctx context.Context, o Order) error { _, err := h.notes.Note(ctx, o.ID); return err }}", "")
		res := run(t, exact(t, f, true, true))
		got := diagnostics(res, "DOV141")
		if !slices.Equal(got, []string{msg("Order", "responseRequired and schemas.responseNullable")}) {
			t.Errorf("%q", got)
		}
		kept(res.Manifest, run(t, f).Manifest, "Order")
	})
	t.Run("a type that describes itself", func(t *testing.T) {
		t.Parallel()
		decls := "// Money is an amount.\n//\n//dovela:schema string format=decimal\ntype Money struct {\n\t// Cents of it.\n\tCents []int `json:\"cents\"`\n}\n" + marshalJSON("Money") +
			"\n// Stamp has fields and encodes itself.\ntype Stamp struct {\n\t// At is when.\n\tAt []int `json:\"at\"`\n}\n" + marshalJSON("Stamp") +
			"\n// Bill is what the endpoint returns.\ntype Bill struct {\n\t// Total of the bill.\n\tTotal Money `json:\"total\"`\n\t// Stamp of the bill.\n\tStamp Stamp `json:\"stamp\"`\n}\n"
		files := withRest("", decls+"\n"+exportHandler("", "Bill", "return Bill{}, nil"))
		got, on, off := read(files, true, true)
		if len(got) != 0 {
			t.Errorf("%q", got)
		}
		kept(on, off, "Money", "Stamp")
		changed(on, off, "Bill")
		if c := component(on, "Bill"); !slices.Equal(c.Required, []string{"total", "stamp"}) {
			t.Errorf("%+v", c)
		}
	})
}

// The types of the truth test: what the analyzer reads is written from these
// declarations, so the schema and the values are of the same types.
type (
	// TruthPart is a part.
	TruthPart struct {
		N    int      `json:"n"`
		Tags []string `json:"tags"`
		Opt  *int     `json:"opt,omitempty"`
	}
	// TruthBase is embedded by value.
	TruthBase struct {
		Kind  string `json:"kind"`
		Since string `json:"since,omitempty"`
	}
	// TruthExtra is embedded by pointer.
	TruthExtra struct {
		Owner string   `json:"owner"`
		Roles []string `json:"roles"`
	}
	// TruthNode is a node of a tree.
	TruthNode struct {
		Name     string       `json:"name"`
		Children []*TruthNode `json:"children"`
		Parent   *TruthNode   `json:"parent,omitempty"`
	}
	// TruthReport has a field of every kind.
	TruthReport struct {
		TruthBase
		*TruthExtra
		Plain        int `json:"plain"`
		Untagged     string
		Empty        int                  `json:"empty,omitempty"`
		Zero         int                  `json:"zero,omitzero"`
		Hidden       int                  `json:"-"`
		Text         string               `json:"text,omitempty"`
		Flag         bool                 `json:"flag"`
		Ratio        float64              `json:"ratio"`
		Quoted       int64                `json:"quoted,string"`
		List         []int                `json:"list"`
		ListEmpty    []int                `json:"list_empty,omitempty"`
		ListZero     []int                `json:"list_zero,omitzero"`
		Map          map[string]int       `json:"map"`
		MapEmpty     map[string]int       `json:"map_empty,omitempty"`
		MapZero      map[string]int       `json:"map_zero,omitzero"`
		Bytes        []byte               `json:"bytes"`
		BytesEmpty   []byte               `json:"bytes_empty,omitempty"`
		Pointer      *int                 `json:"pointer"`
		PointerEmpty *int                 `json:"pointer_empty,omitempty"`
		PointerZero  *int                 `json:"pointer_zero,omitzero"`
		PointerList  *[]int               `json:"pointer_list,omitempty"`
		PointerPtr   **int                `json:"pointer_ptr,omitempty"`
		Nested       [][]int              `json:"nested,omitempty"`
		Groups       map[string][]int     `json:"groups,omitempty"`
		Pointers     []*int               `json:"pointers,omitempty"`
		PointerMap   map[string]*int      `json:"pointer_map"`
		Fixed        [2]int               `json:"fixed"`
		FixedLists   [2][]int             `json:"fixed_lists"`
		Part         TruthPart            `json:"part"`
		PartEmpty    TruthPart            `json:"part_empty,omitempty"`
		PartPointer  *TruthPart           `json:"part_pointer"`
		PartOpt      *TruthPart           `json:"part_opt,omitempty"`
		Parts        []TruthPart          `json:"parts"`
		PartMap      map[string]TruthPart `json:"part_map,omitempty"`
		Any          any                  `json:"any"`
		AnyEmpty     any                  `json:"any_empty,omitempty"`
		Odds         TruthOdds            `json:"odds,omitzero"`
		Tree         TruthNode            `json:"tree"`
		Inline       struct {
			Tags []string `json:"tags"`
			Opt  *int     `json:"opt,omitempty"`
		} `json:"inline"`
		// Fields with the rule of a request, which nothing checks on what
		// the service sends.
		RuleList []int `json:"rule_list" validate:"required"`
		RuleOpt  []int `json:"rule_opt,omitempty" validate:"required"`
		RulePtr  *int  `json:"rule_ptr" validate:"required"`
	}
)

// truthRuled are the properties that a rule of a request lists as required
// although the service may leave them out: the statement of v1.2.0, which
// stays while schemas.responseRequired is off.
var truthRuled = map[string]bool{"TruthReport.rule_opt": true}

// TruthOdds decides by itself when it is zero: a nil list is not.
type TruthOdds []int

// IsZero reports whether the list is left out.
func (o TruthOdds) IsZero() bool { return len(o) == 1 }

const truthOdds = "// TruthOdds decides by itself when it is zero.\ntype TruthOdds []int\n\n// IsZero reports whether the list is left out.\nfunc (o TruthOdds) IsZero() bool { return len(o) == 1 }\n\n"

// declaration writes the declaration of the struct type t as the analyzer
// reads it.
func declaration(t reflect.Type) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// %s is a type of the truth test.\ntype %s %s\n\n", t.Name(), t.Name(), structText(t, "\t"))
	return b.String()
}

func structText(t reflect.Type, indent string) string {
	var b strings.Builder
	b.WriteString("struct {\n")
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		typ := strings.ReplaceAll(f.Type.String(), "analyzer_test.", "")
		if f.Type.Kind() == reflect.Struct && f.Type.Name() == "" {
			typ = structText(f.Type, indent+"\t")
		}
		if typ == "interface {}" {
			typ = "any"
		}
		tag := ""
		if f.Tag != "" {
			tag = " `" + string(f.Tag) + "`"
		}
		if f.Anonymous {
			fmt.Fprintf(&b, "%s%s%s\n", indent, typ, tag)
			continue
		}
		fmt.Fprintf(&b, "%s// %s is a field.\n%s%s %s%s\n", indent, f.Name, indent, f.Name, typ, tag)
	}
	b.WriteString(indent[1:] + "}")
	return b.String()
}

// truthValues are values of the report that reach every way a field is
// written: zero, empty but not nil, set, and nil inside lists and maps.
func truthValues() []TruthReport {
	one, two := 1, 2
	ptr := &one
	var nilPtr *int
	empty := TruthReport{
		TruthExtra: &TruthExtra{},
		List:       []int{}, ListEmpty: []int{}, ListZero: []int{}, Map: map[string]int{}, MapEmpty: map[string]int{}, MapZero: map[string]int{},
		Bytes: []byte{}, BytesEmpty: []byte{}, Pointer: new(int), PointerEmpty: new(int), PointerZero: new(int), PointerList: &[]int{}, PointerPtr: &nilPtr,
		Nested: [][]int{nil, {}}, Groups: map[string][]int{"a": nil, "b": {}}, Pointers: []*int{nil}, PointerMap: map[string]*int{"a": nil},
		PartPointer: &TruthPart{}, PartOpt: &TruthPart{}, Parts: []TruthPart{{}}, PartMap: map[string]TruthPart{"a": {}}, Any: []int(nil), AnyEmpty: nilPtr,
		Tree: TruthNode{Children: []*TruthNode{nil, {}}, Parent: &TruthNode{}},
	}
	var nilList []int
	full := TruthReport{
		TruthBase: TruthBase{Kind: "k", Since: "s"}, TruthExtra: &TruthExtra{Owner: "o", Roles: []string{"r"}},
		Plain: 1, Untagged: "u", Empty: 1, Zero: 1, Hidden: 1, Text: "t", Flag: true, Ratio: 1.5, Quoted: 7,
		List: []int{1}, ListEmpty: []int{1}, ListZero: []int{1}, Map: map[string]int{"a": 1}, MapEmpty: map[string]int{"a": 1}, MapZero: map[string]int{"a": 1},
		Bytes: []byte("b"), BytesEmpty: []byte("b"), Pointer: &one, PointerEmpty: &two, PointerZero: &two, PointerList: &nilList, PointerPtr: &ptr,
		Nested: [][]int{{1}}, Groups: map[string][]int{"a": {1}}, Pointers: []*int{&one}, PointerMap: map[string]*int{"a": &one},
		Fixed: [2]int{1, 2}, FixedLists: [2][]int{{1}, nil},
		Part: TruthPart{N: 1, Tags: []string{"t"}, Opt: &one}, PartEmpty: TruthPart{N: 1}, PartPointer: &TruthPart{Tags: []string{}}, PartOpt: &TruthPart{Opt: &one},
		Parts: []TruthPart{{Tags: []string{"t"}}}, PartMap: map[string]TruthPart{"a": {Opt: &one}}, Any: map[string]any{"a": nil}, AnyEmpty: "x", Odds: TruthOdds{1, 2},
		Tree: TruthNode{Name: "n", Children: []*TruthNode{{Name: "c", Children: []*TruthNode{}}}},
	}
	full.Inline.Tags, full.Inline.Opt = []string{"t"}, &one
	full.RuleList, full.RuleOpt, full.RulePtr = []int{1}, []int{1}, &one
	return []TruthReport{{}, empty, full}
}

// truth checks the JSON value v against the schema s of the manifest m, and
// records at each path whether a null and a missing property were seen.
type truth struct {
	t       *testing.T
	m       *model.Manifest
	exact   bool            // the schemas say exactly what can be null
	always  bool            // the schemas say exactly what is always written
	nulls   map[string]bool // paths of properties that were null
	missing map[string]bool // paths of properties that were left out
	present map[string]bool // paths of properties that were written
}

func (c *truth) check(path string, v any, s model.Schema) {
	nullable := s.Nullable
	if s.Ref != "" {
		comp := component(c.m, s.Ref)
		if comp == nil {
			c.t.Fatalf("%s: no component %s", path, s.Ref)
		}
		s = *comp
		path = s.Name
	}
	if v == nil {
		// Without schemas.responseNullable the schemas do not say that a
		// list or a map can be null: that is what the switch adds.
		if c.exact && !nullable && (s.Type != "" || s.Name != "") {
			c.t.Errorf("%s is null, and its schema does not say that it can be: %s", path, asText(c.t, s))
		}
		return
	}
	switch s.Type {
	case "":
		// Any JSON value.
	case "object":
		obj, ok := v.(map[string]any)
		if !ok {
			c.t.Errorf("%s is %T, want an object", path, v)
			return
		}
		if s.AdditionalProperties != nil {
			for _, e := range obj {
				c.check(path+"{}", e, *s.AdditionalProperties)
			}
			return
		}
		known := map[string]bool{}
		for _, p := range s.Properties {
			known[p.Name] = true
			at := path + "." + p.Name
			e, written := obj[p.Name]
			if !written {
				c.missing[at] = true
				if slices.Contains(s.Required, p.Name) && (c.always || !truthRuled[at]) {
					c.t.Errorf("%s is required and was not written", at)
				}
				continue
			}
			c.present[at] = true
			if e == nil {
				c.nulls[at] = true
			}
			c.check(at, e, p.Schema)
		}
		for name := range obj {
			if !known[name] {
				c.t.Errorf("%s.%s is written and is not in the schema", path, name)
			}
		}
	case "array":
		list, ok := v.([]any)
		if !ok {
			c.t.Errorf("%s is %T, want a list", path, v)
			return
		}
		if s.Items == nil {
			c.t.Fatalf("%s: a list without items", path)
		}
		for _, e := range list {
			c.check(path+"[]", e, *s.Items)
		}
	case "string":
		if _, ok := v.(string); !ok {
			c.t.Errorf("%s is %T, want a string", path, v)
		}
	case "integer", "number":
		if _, ok := v.(float64); !ok {
			c.t.Errorf("%s is %T, want a number", path, v)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			c.t.Errorf("%s is %T, want a boolean", path, v)
		}
	}
}

// The rules of the two switches against encoding/json itself: every value of
// a type fits the schema that the analyzer gives it, a property that the
// schema requires is in every document, and a property is null only where
// the schema says so. And the other way, which is what "exactly" promises:
// what the schema calls nullable was null in some value, and what it does
// not require was left out in some value, but for what the rules leave
// understated on purpose.
func TestResponseSchemasAreTrue(t *testing.T) {
	t.Parallel()
	var decls strings.Builder
	for _, typ := range []reflect.Type{reflect.TypeFor[TruthPart](), reflect.TypeFor[TruthBase](), reflect.TypeFor[TruthExtra](), reflect.TypeFor[TruthNode](), reflect.TypeFor[TruthReport]()} {
		decls.WriteString(declaration(typ))
	}
	files := withRest("", truthOdds+decls.String()+exportHandler("", "TruthReport", "return TruthReport{}, nil"))
	for _, sw := range []struct{ required, nullable bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
		res := run(t, exact(t, files, sw.required, sw.nullable))
		onlyRules(t, res)
		c := &truth{t: t, m: res.Manifest, exact: sw.nullable, always: sw.required, nulls: map[string]bool{}, missing: map[string]bool{}, present: map[string]bool{}}
		for _, value := range truthValues() {
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatal(err)
			}
			c.check("", v, model.Schema{Ref: "TruthReport"})
		}
		if t.Failed() {
			t.Fatalf("with responseRequired %t and responseNullable %t", sw.required, sw.nullable)
		}
		if !sw.required || !sw.nullable {
			continue
		}
		// Exactly: every property of the components.
		understated := map[string]bool{
			// A struct is written also when its tag has omitempty: the rule
			// leaves it optional.
			"TruthReport.part_empty": true,
			// A type with IsZero decides when it is left out.
			"TruthReport.odds": true,
		}
		for _, comp := range res.Manifest.Schemas {
			if !strings.HasPrefix(comp.Name, "Truth") {
				continue
			}
			for _, p := range comp.Properties {
				at := comp.Name + "." + p.Name
				if !c.present[at] {
					t.Fatalf("%s was never written: the values of the test do not reach it", at)
				}
				required := slices.Contains(comp.Required, p.Name)
				if required == c.missing[at] && !understated[at] {
					t.Errorf("%s: required %t, left out in some value %t", at, required, c.missing[at])
				}
				if p.Schema.Type == "" && p.Schema.Ref == "" {
					continue // any JSON value
				}
				if p.Schema.Nullable != c.nulls[at] {
					t.Errorf("%s: nullable %t, null in some value %t", at, p.Schema.Nullable, c.nulls[at])
				}
			}
		}
	}
}

// A type that writes its own JSON keeps the nullability that its schema
// declares, whatever its Go definition is: a list that is written as a string
// is not null when it is nil, and one declared nullable stays so when the tag
// leaves the empty value out.
func TestResponseNullableOfSelfEncodingTypes(t *testing.T) {
	t.Parallel()
	decls := "// Codes is written as one string.\n//\n//dovela:schema string\ntype Codes []string\n" + marshalJSON("Codes") +
		"\n// Flags is written as a string or as null.\n//\n//dovela:schema string nullable\ntype Flags map[string]bool\n" + marshalJSON("Flags") +
		"\n// Out is the output.\ntype Out struct {\n" +
		"\t// Codes are the codes.\n\tCodes Codes `json:\"codes\"`\n" +
		"\t// Flags are the flags.\n\tFlags Flags `json:\"flags\"`\n" +
		"\t// Kept are the flags that are kept.\n\tKept Flags `json:\"kept,omitempty\"`\n" +
		"\t// Plain is a list.\n\tPlain []string `json:\"plain\"`\n}\n\n"
	res := run(t, exact(t, withRest("", decls+exportHandler("", "Out", "return Out{}, nil")), false, true))
	onlyRules(t, res)
	for name, want := range map[string]bool{"codes": false, "flags": true, "kept": true, "plain": true} {
		if p, _ := property(t, res.Manifest, "Out", name); p.Nullable != want || name != "plain" && p.Type != "string" {
			t.Errorf("%s: nullable %t, want %t (%s)", name, p.Nullable, want, asText(t, p))
		}
	}
}
