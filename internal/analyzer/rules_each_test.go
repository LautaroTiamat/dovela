package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// probeTypes are types for the fields of a body.
const probeTypes = `
// Elem is a struct.
type Elem struct {
	// N of it.
	N int ~json:"n"~
}

// Code is a number that writes itself in another form.
type Code int

// MarshalJSON writes it as a string.
func (c Code) MarshalJSON() ([]byte, error) { return []byte("\"c\""), nil }

// Codes is a list that writes itself in another form.
type Codes []int

// MarshalJSON writes it as a string.
func (c Codes) MarshalJSON() ([]byte, error) { return []byte("\"c\""), nil }

// Label is a string that writes itself.
type Label string

// MarshalText writes it.
func (l Label) MarshalText() ([]byte, error) { return []byte(l), nil }
`

// probe returns an application whose POST /probe reads a body with fields.
func probe(fields string) testmod.Files {
	f := testmod.Base()
	types := "// Probe is a body.\ntype Probe struct {\n" + fields + "\n}\n" + strings.ReplaceAll(probeTypes, "~", "`")
	f["internal/rest/probe.go"] = strings.Replace(bodyHandler, "%s", types, 1)
	return f
}

// errorsOf returns the errors of res.
func errorsOf(res *analyzer.Result) []analyzer.Diagnostic {
	var out []analyzer.Diagnostic
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error {
			out = append(out, d)
		}
	}
	return out
}

// What a tag of v1.3.0 cannot say. Every problem is an error of DOV107: such
// a tag is new, so nothing of it is left to a warning.
func TestElementRuleErrors(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ field, want string }{
		"each alone":               {"Tags []string `json:\"tags\" validate:\"each\"`", "Probe.Tags: rule each needs at least one rule after it"},
		"each at the end":          {"Tags []string `json:\"tags\" validate:\"max=3,each\"`", "rule each needs at least one rule after it"},
		"each with an argument":    {"Tags []string `json:\"tags\" validate:\"each=2,max=3\"`", "rule each takes no argument"},
		"each on a string":         {"Name string `json:\"name\" validate:\"each,max=3\"`", "Probe.Name: rule each applies to lists and maps, not to string"},
		"each on a number":         {"N *int `json:\"n\" validate:\"each,max=3\"`", "rule each applies to lists and maps, not to int"},
		"each on a struct":         {"E Elem `json:\"e\" validate:\"each,required\"`", "rule each applies to lists and maps, not to rest.Elem"},
		"each on bytes":            {"Data []byte `json:\"data\" validate:\"each,max=3\"`", "rule each does not apply to []byte"},
		"each too deep":            {"Tags []string `json:\"tags\" validate:\"each,each,max=3\"`", "rule each applies to lists and maps, not to string"},
		"each on a self-encoder":   {"L Codes `json:\"l\" validate:\"each,gt=0\"`", "rule each does not apply to rest.Codes, which encodes itself"},
		"unknown after each":       {"Tags []string `json:\"tags\" validate:\"each,bogus\"`", "unknown validation rule \"bogus\""},
		"uuid on a number":         {"N int `json:\"n\" validate:\"uuid\"`", "Probe.N: rule uuid applies to strings"},
		"date on a list":           {"L []string `json:\"l\" validate:\"date\"`", "rule date applies to strings"},
		"hostname on a bool":       {"B bool `json:\"b\" validate:\"hostname\"`", "rule hostname applies to strings"},
		"ip on a struct":           {"E Elem `json:\"e\" validate:\"ip\"`", "rule ip applies to strings"},
		"alpha on a map":           {"M map[string]string `json:\"m\" validate:\"alpha\"`", "rule alpha applies to strings"},
		"gt on a string":           {"S string `json:\"s\" validate:\"gt=0\"`", "Probe.S: rule gt applies to numbers"},
		"lt on a list":             {"L []int `json:\"l\" validate:\"lt=3\"`", "rule lt applies to numbers"},
		"gt out of range":          {"N int8 `json:\"n\" validate:\"gt=300\"`", "rule gt=300: "},
		"lt below unsigned":        {"N uint `json:\"n\" validate:\"lt=-1\"`", "rule lt=-1: "},
		"gt not a number":          {"N int `json:\"n\" validate:\"gt=x\"`", "rule gt=x: "},
		"gt float for an int":      {"N int `json:\"n\" validate:\"gt=1.5\"`", "rule gt=1.5: "},
		"lt not finite":            {"N float64 `json:\"n\" validate:\"lt=Inf\"`", "rule lt=Inf: "},
		"maxutf16 on a list":       {"L []string `json:\"l\" validate:\"maxutf16=3\"`", "rule maxutf16 applies to strings"},
		"maxutf16 negative":        {"S string `json:\"s\" validate:\"maxutf16=-1\"`", "rule maxutf16=-1 needs a non-negative integer"},
		"maxutf16 fraction":        {"S string `json:\"s\" validate:\"maxutf16=1.5\"`", "rule maxutf16=1.5 needs a non-negative integer"},
		"maxutf16 too large":       {"S string `json:\"s\" validate:\"maxutf16=99999999999999999999\"`", "needs a non-negative integer"},
		"unique without a bound":   {"Tags []string `json:\"tags\" validate:\"unique\"`", "Probe.Tags: rule unique needs max or len on the same list"},
		"unique with min only":     {"Tags []string `json:\"tags\" validate:\"min=1,unique\"`", "rule unique needs max or len on the same list"},
		"unique bound elsewhere":   {"Tags [][]string `json:\"tags\" validate:\"max=3,each,unique\"`", "rule unique needs max or len on the same list"},
		"unique on a map":          {"M map[string]string `json:\"m\" validate:\"max=3,unique\"`", "rule unique applies to lists, not to map[string]string"},
		"unique on a string":       {"S string `json:\"s\" validate:\"max=3,unique\"`", "rule unique applies to lists, not to string"},
		"unique on an element":     {"Tags []string `json:\"tags\" validate:\"max=3,each,max=3,unique\"`", "rule unique applies to lists, not to string"},
		"unique of structs":        {"L []Elem `json:\"l\" validate:\"max=3,unique\"`", "rule unique applies to lists of strings, numbers or booleans, not of rest.Elem"},
		"unique of pointers":       {"L []*string `json:\"l\" validate:\"max=3,unique\"`", "rule unique applies to lists of strings, numbers or booleans, not of *string"},
		"unique of lists":          {"L [][]string `json:\"l\" validate:\"max=3,unique\"`", "rule unique applies to lists of strings, numbers or booleans, not of []string"},
		"unique of any":            {"L []any `json:\"l\" validate:\"max=3,unique\"`", "rule unique applies to lists of strings, numbers or booleans, not of "},
		"unique of bytes":          {"Data []byte `json:\"data\" validate:\"max=3,unique\"`", "rule unique does not apply to []byte"},
		"element misfit":           {"Tags []string `json:\"tags\" validate:\"each,gt=0\"`", "Probe.Tags: rule gt applies to numbers"},
		"old rule misfit, element": {"Ns []int `json:\"ns\" validate:\"each,email\"`", "rule email applies to strings"},
		"old rule misfit, field":   {"N int `json:\"n\" validate:\"email,gt=0\"`", "rule email applies to strings"},
		"old argument, element":    {"Ns []int8 `json:\"ns\" validate:\"each,max=300\"`", "not a valid int8"},
		"map value misfit":         {"M map[string]int `json:\"m\" validate:\"each,uuid\"`", "rule uuid applies to strings"},
		"through a pointer":        {"P *[]string `json:\"p\" validate:\"each,gt=1\"`", "rule gt applies to numbers"},
		"second level misfit":      {"G [][]int `json:\"g\" validate:\"each,each,alpha\"`", "rule alpha applies to strings"},
		"list rule on an element":  {"Tags []string `json:\"tags\" validate:\"each,each,min=1\"`", "rule each applies to lists and maps, not to string"},
		"self-encoder":             {"C Code `json:\"c\" validate:\"gt=0\"`", "Probe.C: rule gt does not apply to rest.Code, which encodes itself: only required applies"},
		"self-encoder, old rule":   {"C Code `json:\"c\" validate:\"min=1,lt=9\"`", "rule min does not apply to rest.Code, which encodes itself: only required applies"},
		"self-encoder element":     {"Cs []Code `json:\"cs\" validate:\"each,gt=0\"`", "rule gt does not apply to rest.Code, which encodes itself: only required applies"},
		"self-encoder pointer":     {"C *Code `json:\"c\" validate:\"required,lt=5\"`", "rule lt does not apply to rest.Code, which encodes itself: only required applies"},
		"inside an anonymous":      {"In struct {\n\t\t// L of it.\n\t\tL []string `json:\"l\" validate:\"unique\"`\n\t} `json:\"in\"`", "Probe.In.L: rule unique needs max or len"},
		"unexported field":         {"hidden []string `validate:\"each\"`", "Probe.hidden: rule each needs at least one rule after it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := run(t, probe("\t// It is documented.\n\t"+c.field))
			errs := errorsOf(res)
			if len(errs) != 1 || errs[0].Rule != "DOV107" || !strings.Contains(errs[0].Message, c.want) {
				t.Errorf("errors %v, want one DOV107 with %q", errs, c.want)
			}
			for _, d := range res.Diagnostics {
				if d.Severity != analyzer.Error {
					t.Errorf("a warning besides: %s", d)
				}
			}
		})
	}
}

// What a tag of v1.3.0 may say, where the cases above come close to it.
func TestElementRulesAccepted(t *testing.T) {
	t.Parallel()
	res := run(t, probe(strings.Join([]string{
		"\t// A is documented.\n\tA []string `json:\"a\" validate:\"len=2,unique\"`",
		"\t// B is documented.\n\tB [4]bool `json:\"b\" validate:\"unique\"`",
		"\t// C is documented.\n\tC []Label `json:\"c\" validate:\"max=3,unique,each,alpha\"`",
		"\t// D is documented.\n\tD []Code `json:\"d\" validate:\"max=3,each,required\"`",
		"\t// E is documented.\n\tE *Code `json:\"e\" validate:\"required\"`",
		"\t// F is documented.\n\tF map[string]*[]float32 `json:\"f\" validate:\"each,required,max=2,unique,each,gt=0.5,lt=1e3\"`",
		"\t// G is documented.\n\tG []Elem `json:\"g\" validate:\"each,required\"`",
		"\t// H is documented.\n\tH Label `json:\"h\" validate:\"hostname,maxutf16=0\"`",
		"\t// I is documented.\n\tI uint8 `json:\"i\" validate:\"gt=0,lt=255\"`",
		"\t// J is documented.\n\tJ []uint8 `json:\"j\" validate:\"required\"`",
		"\t// K is documented.\n\tK [][]string `json:\"k\" validate:\"each,max=3,unique\"`",
		// Go values that are equal were equal in JSON, so the documents may say it.
		"\t// L is documented.\n\tL []Code `json:\"l\" validate:\"max=3,unique\"`",
	}, "\n")))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
}

// A tag that v1.2.0 accepted is checked as v1.2.0 checked it. Under a named
// list type a rule that does not fit its field is a warning, and analysis
// stops there; the same misfit in a tag of v1.3.0 is an error.
func TestOldMisfitStaysAWarning(t *testing.T) {
	t.Parallel()
	list := func(tag string) testmod.Files {
		f := testmod.Base()
		f["internal/rest/probe.go"] = strings.Replace(bodyHandler, "%s",
			"// Probe is a list.\ntype Probe []Item\n\n// Item is an element.\ntype Item struct {\n\t// N of it.\n\tN int `json:\"n\" validate:\""+tag+"\"`\n}", 1)
		return f
	}
	res := run(t, list("email,min=-1"))
	if errs := errorsOf(res); len(errs) != 0 || len(res.Diagnostics) != 1 || res.Diagnostics[0].Rule != "DOV107" ||
		!strings.Contains(res.Diagnostics[0].Message, "rule email applies to strings") {
		t.Errorf("a tag of v1.2.0: %v", res.Diagnostics)
	}
	for _, tag := range []string{"email,gt=0", "email,uuid", "gt=0,email", "uuid"} {
		res := run(t, list(tag))
		if errs := errorsOf(res); len(errs) != 1 || errs[0].Rule != "DOV107" || len(res.Diagnostics) != 1 {
			t.Errorf("%s: %v", tag, res.Diagnostics)
		}
	}
	// On a struct that is a body itself the misfit of v1.2.0 is an error, as
	// it was.
	res = run(t, probe("\t// N is documented.\n\tN int `json:\"n\" validate:\"email,min=-1\"`"))
	if errs := errorsOf(res); len(errs) != 1 || !strings.Contains(errs[0].Message, "rule email applies to strings") {
		t.Errorf("a body struct: %v", res.Diagnostics)
	}
}

// The rules of the body field itself and of the parameters.
func TestElementRulesOfInputs(t *testing.T) {
	t.Parallel()
	body := func(field string) testmod.Files {
		f := probe("\t// N is documented.\n\tN int `json:\"n\"`")
		f.Replace(t, "internal/rest/probe.go", "Body Probe `body:\"\"`", field)
		return f
	}
	for name, c := range map[string]struct {
		f    testmod.Files
		want string
	}{
		"body each on a struct":  {body("Body Probe `body:\"\" validate:\"each,required\"`"), "rule each applies to lists and maps, not to rest.Probe"},
		"body old misfit":        {body("Body Probe `body:\"\" validate:\"email,uuid\"`"), "rule email applies to strings"},
		"body unique unbounded":  {body("Body []string `body:\"\" validate:\"required,unique\"`"), "rule unique needs max or len on the same list"},
		"body element misfit":    {body("Body []Probe `body:\"\" validate:\"max=3,each,uuid\"`"), "rule uuid applies to strings"},
		"body map value":         {body("Body map[string][]int `body:\"\" validate:\"each,each,alnum\"`"), "rule alnum applies to strings"},
		"query each on a scalar": {withParams(t, "\t// X is documented.\n\tX string `query:\"x\" validate:\"each,uuid\"`"), "GetNoteInput.X: rule each applies to lists and maps, not to string"},
		"query misfit":           {withParams(t, "\t// X is documented.\n\tX int `query:\"x\" validate:\"uuid\"`"), "rule uuid applies to strings"},
		"query element misfit":   {withParams(t, "\t// X is documented.\n\tX []int `query:\"x\" validate:\"each,date\"`"), "rule date applies to strings"},
		"query unique unbounded": {withParams(t, "\t// X is documented.\n\tX []int `query:\"x\" validate:\"unique\"`"), "rule unique needs max or len on the same list"},
		"header each too deep":   {withParams(t, "\t// X is documented.\n\tX []string `header:\"X-A\" validate:\"each,each,max=3\"`"), "rule each applies to lists and maps, not to string"},
		"cookie misfit":          {withParams(t, "\t// X is documented.\n\tX string `cookie:\"x\" validate:\"gt=0\"`"), "rule gt applies to numbers"},
		"path misfit":            {withParams(t, "\t// X is documented.\n\tX bool `query:\"x\" validate:\"alpha\"`"), "rule alpha applies to strings"},
		"text scalar each":       {withParams(t, "\t// X is documented.\n\tX UUID `query:\"x\" validate:\"each,required\"`"), "rule each applies to lists and maps, not to rest.UUID"},
		"text scalar rule":       {withParams(t, "\t// X is documented.\n\tX UUID `query:\"x\" validate:\"uuid\"`"), "rule uuid does not apply to rest.UUID, which is read with UnmarshalText; only required applies"},
		"text list element rule": {withParams(t, "\t// X is documented.\n\tX []UUID `query:\"x\" validate:\"max=3,each,uuid\"`"), "rule uuid does not apply to rest.UUID, which is read with UnmarshalText; only required applies"},
		"text list old element":  {withParams(t, "\t// X is documented.\n\tX []UUID `query:\"x\" validate:\"max=3,each,required,max=40\"`"), "rule max does not apply to rest.UUID, which is read with UnmarshalText; only required applies"},
		"text list unique":       {withParams(t, "\t// X is documented.\n\tX []UUID `query:\"x\" validate:\"max=3,unique\"`"), "rule unique applies to lists of strings, numbers or booleans, not of rest.UUID"},
		"text list too deep":     {withParams(t, "\t// X is documented.\n\tX []UUID `query:\"x\" validate:\"max=3,each,each,required\"`"), "rule each applies to lists and maps, not to rest.UUID"},
		"text list list rule":    {withParams(t, "\t// X is documented.\n\tX []UUID `query:\"x\" validate:\"max=3,maxutf16=4\"`"), "rule maxutf16 applies to strings"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			errs := errorsOf(run(t, c.f))
			if len(errs) != 1 || errs[0].Rule != "DOV107" || !strings.Contains(errs[0].Message, c.want) {
				t.Errorf("errors %v, want one DOV107 with %q", errs, c.want)
			}
		})
	}
	// Accepted, and in the documents: one level down for each level.
	res := run(t, withParams(t, strings.Join([]string{
		"\t// A is documented.\n\tA []string `query:\"a\" validate:\"max=3,unique,each,uuid\"`",
		"\t// B is documented.\n\tB []UUID `query:\"b\" validate:\"max=3,each,required\"`",
		"\t// C is documented.\n\tC string `header:\"X-C\" validate:\"hostname,maxutf16=64\"`",
		"\t// D is documented.\n\tD string `cookie:\"d\" validate:\"alnum\"`",
		"\t// E is documented.\n\tE *float64 `query:\"e\" validate:\"gt=0,lt=1\"`",
		"\t// F is documented.\n\tF []Word `query:\"f\" validate:\"len=2,unique,each,alpha\"`",
	}, "\n")))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
	if res.Manifest == nil {
		t.Fatal("no manifest")
	}
	ep := &res.Manifest.Endpoints[0]
	if p := param(ep, analyzer.InQuery, "a"); p == nil || !p.Schema.UniqueItems || *p.Schema.MaxItems != 3 || p.Schema.Items.Format != "uuid" {
		t.Errorf("a: %s", asJSON(p))
	}
	if p := param(ep, analyzer.InQuery, "b"); p == nil || p.Schema.UniqueItems || *p.Schema.MaxItems != 3 || p.Schema.Items.Type != "string" {
		t.Errorf("b: %s", asJSON(p))
	}
	if p := param(ep, analyzer.InHeader, "X-C"); p == nil || p.Schema.Format != "hostname" || *p.Schema.MaxLength != 64 {
		t.Errorf("X-C: %s", asJSON(p))
	}
	if p := param(ep, analyzer.InCookie, "d"); p == nil || p.Schema.Pattern != "^[A-Za-z0-9]+$" {
		t.Errorf("d: %s", asJSON(p))
	}
	if p := param(ep, analyzer.InQuery, "e"); p == nil || *p.Schema.ExclusiveMinimum != 0 || *p.Schema.ExclusiveMaximum != 1 || p.Schema.Minimum != nil || p.Schema.Maximum != nil {
		t.Errorf("e: %s", asJSON(p))
	}
	if p := param(ep, analyzer.InQuery, "f"); p == nil || !p.Schema.UniqueItems || p.Schema.Items.Pattern != "^[A-Za-z]+$" {
		t.Errorf("f: %s", asJSON(p))
	}
	if f := inputField(res, "A"); f == nil || len(f.Rules) != 2 || len(f.ElemRules) != 1 || f.ElemRules[0][0].Name != "uuid" || len(f.Levels()) != 2 {
		t.Errorf("the field A: %+v", f)
	}
}

// An upload takes no rule at any level.
func TestUploadTakesNoElementRules(t *testing.T) {
	t.Parallel()
	for _, tag := range []string{"each,required", "each,max=3", "uuid", "max=3,unique"} {
		res := run(t, withRest("", importHandler("//dovela:accepts text/csv\n", "\t// File is documented.\n\tFile dovela.Upload `body:\"\" validate:\""+tag+"\"`")))
		if errs := errorsOf(res); len(errs) == 0 || errs[0].Rule != "DOV117" || !strings.Contains(errs[0].Message, "takes no validation rules") || len(diagnosticsOf(res, "DOV107")) != 0 {
			t.Errorf("%s: %v", tag, res.Diagnostics)
		}
	}
}

// readSetsApp reads a body and a message whose types reach others in every
// way.
const readSetsApp = `package rest

import (
	"context"

	"github.com/LautaroTiamat/dovela/live"
)

// Leaf is a field, an element and a map value.
type Leaf struct {
	// ID of it.
	ID string ~json:"id" validate:"required"~
}

// Arr is an element of an array in a map.
type Arr struct {
	// ID of it.
	ID string ~json:"id"~
}

// Mark is only the argument of a generic type.
type Mark struct {
	// ID of it.
	ID string ~json:"id"~
}

// Page is a generic type that has no field of its argument.
type Page[T any] struct {
	// N of it.
	N int ~json:"n"~
}

// Box is a generic type with a field of its argument.
type Box[T any] struct {
	// Item of it.
	Item T ~json:"item"~
}

// Boxed is in a box.
type Boxed struct {
	// ID of it.
	ID string ~json:"id"~
}

// Twin is the type of two fields that encoding/json ignores.
type Twin struct {
	// ID of it.
	ID string ~json:"id"~
}

// Tree leads back to itself without a struct.
type Tree map[string]Tree

// Node leads back to itself.
type Node struct {
	// Next of it.
	Next *Node ~json:"next"~
	// Kids of it.
	Kids []Node ~json:"kids"~
}

// Deep is the field of an embedded struct that is not exported.
type Deep struct {
	// ID of it.
	ID string ~json:"id"~
}

type hidden struct {
	// Deep of it.
	Deep Deep ~json:"deep"~
}

// Emb is embedded.
type Emb struct {
	// E of it.
	E int ~json:"e"~
}

// Skip is not in the JSON.
type Skip struct {
	// ID of it.
	ID string ~json:"id"~
}

// Priv is the type of a field that is not exported.
type Priv struct {
	// ID of it.
	ID string ~json:"id"~
}

// Inner is in an anonymous struct.
type Inner struct {
	// ID of it.
	ID string ~json:"id"~
}

// Sent is only sent.
type Sent struct {
	// ID of it.
	ID string ~json:"id"~
}

// Probe is a body.
type Probe struct {
	hidden
	Emb
	// Leaf of it.
	Leaf Leaf ~json:"leaf"~
	// Leaves of it.
	Leaves []*Leaf ~json:"leaves"~
	// ByKey of it.
	ByKey map[string][2]Arr ~json:"by_key"~
	// Page of it.
	Page Page[Mark] ~json:"page"~
	// Box of it.
	Box *Box[Boxed] ~json:"box"~
	// A is one of two fields named twin.
	A Twin ~json:"twin"~
	// B is the other.
	B Twin ~json:"twin"~
	// Tree of it.
	Tree Tree ~json:"tree"~
	// Node of it.
	Node *Node ~json:"node"~
	// Skip is not read.
	Skip Skip ~json:"-"~
	priv Priv
	// Anon of it.
	Anon struct {
		// In of it.
		In Inner ~json:"in"~
	} ~json:"anon"~
}

// ProbeInput is the input of PutProbe.
type ProbeInput struct {
	// Body is read.
	Body []Probe ~body:""~
	// Q is a parameter.
	Q string ~query:"q"~
}

// PutProbe reads a body.
//
//dovela:route POST /probe
func (h *NoteHandler) PutProbe(ctx context.Context, in ProbeInput) (Sent, error) { return Sent{}, nil }

// Said is a message.
type Said struct {
	// Word of it.
	Word Spoken ~json:"word"~
}

// Spoken is in a message.
type Spoken struct {
	// Text of it.
	Text string ~json:"text"~
}

// Talk is a WebSocket.
//
//dovela:route GET /talk
//dovela:security none
func (h *NoteHandler) Talk(ctx context.Context) (live.Socket[Said, Sent], error) {
	return live.Socket[Said, Sent]{}, nil
}
`

// The types that a request reads, as lane x of v1.3.0 defines them, and the
// ones among them whose fields generated validation checks.
func TestReadTypes(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f["internal/rest/probe.go"] = strings.ReplaceAll(readSetsApp, "~", "`")
	res := run(t, f)
	if errs := errorsOf(res); len(errs) != 0 {
		t.Fatal(errs)
	}
	read, validated := analyzer.ReadSets(res)
	const p = "example.com/notes/internal/rest."
	wantRead := []string{"Arr", "Box[" + p + "Boxed]", "Boxed", "Deep", "Emb", "Inner", "Leaf", "Mark", "Node", "Page[" + p + "Mark]", "Probe", "Said", "Spoken", "Twin", "hidden"}
	wantValidated := []string{"Arr", "Box[" + p + "Boxed]", "Boxed", "Deep", "Emb", "Inner", "Leaf", "Node", "Page[" + p + "Mark]", "Probe", "Said", "Spoken"}
	short := func(keys []string) []string {
		out := make([]string, len(keys))
		for i, k := range keys {
			out[i] = strings.TrimPrefix(k, p)
		}
		slices.Sort(out)
		return out
	}
	if got := short(read); !slices.Equal(got, wantRead) {
		t.Errorf("read:\n got %v\nwant %v", got, wantRead)
	}
	if got := short(validated); !slices.Equal(got, wantValidated) {
		t.Errorf("validated:\n got %v\nwant %v", got, wantValidated)
	}
	for _, k := range validated {
		if !slices.Contains(read, k) {
			t.Errorf("%s is validated and not read", k)
		}
	}
	// A file that is uploaded and the parameters read no type.
	res = run(t, withRest("", importHandler("//dovela:accepts text/csv\n", "\t// File is documented.\n\tFile dovela.Upload `body:\"\"`\n\t// Q is documented.\n\tQ string `query:\"q\"`")))
	if read, validated := analyzer.ReadSets(res); len(read) != 0 || len(validated) != 0 || len(errorsOf(res)) != 0 {
		t.Errorf("an upload reads %v and validates %v: %v", read, validated, res.Diagnostics)
	}
}

// A default that does not pass the rules of its own parameter makes every
// request without the parameter a 400. For a tag of v1.3.0 the analysis warns
// about it (DOV106). A tag of v1.2.0 with such a default passes without a
// word, as it always did.
func TestDefaultThatBreaksItsRules(t *testing.T) {
	t.Parallel()
	field := func(decl string) testmod.Files { return withParams(t, "\t// X is documented.\n\tX "+decl) }
	for name, c := range map[string]struct {
		decl, rule string
	}{
		"element":        {"[]string ~query:\"x\" default:\"nope\" validate:\"max=2,each,uuid\"~", "each,uuid"},
		"second element": {"[]string ~query:\"x,comma\" default:\"ab,c\" validate:\"max=3,each,min=2\"~", "each,min=2"},
		"unique":         {"[]int ~query:\"x,comma\" default:\"1,2,1\" validate:\"max=3,unique\"~", "unique"},
		"unique numbers": {"[]float64 ~query:\"x,comma\" default:\"1,1.0\" validate:\"max=3,unique\"~", "unique"},
		"header list":    {"[]string ~header:\"X-A\" default:\"a.example, 127.0.0.1\" validate:\"max=3,each,hostname\"~", "each,hostname"},
		"gt":             {"int ~query:\"x\" default:\"0\" validate:\"gt=0\"~", "gt=0"},
		"lt":             {"float64 ~query:\"x\" default:\"1.5\" validate:\"lt=1.5\"~", "lt=1.5"},
		"old rule first": {"int ~query:\"x\" default:\"7\" validate:\"max=5,gt=0\"~", "max=5"},
		"oneof":          {"int ~query:\"x\" default:\"3\" validate:\"gt=0,oneof=1 2\"~", "oneof=1 2"},
		"string format":  {"string ~cookie:\"x\" default:\"2024-02-30\" validate:\"date\"~", "date"},
		"string length":  {"string ~query:\"x\" default:\"abcdef\" validate:\"alpha,max=5\"~", "max=5"},
		"utf16":          {"string ~query:\"x\" default:\"😀😀\" validate:\"maxutf16=3\"~", "maxutf16=3"},
		"pattern":        {"string ~query:\"x\" default:\"Abc\" validate:\"alnum,pattern=^[a-z]+$\"~", "pattern=^[a-z]+$"},
		"list too long":  {"[]string ~query:\"x\" default:\"a\" validate:\"min=2,max=3,each,alpha\"~", "min=2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := run(t, field(strings.ReplaceAll(c.decl, "~", "`")))
			if len(res.Diagnostics) != 1 {
				t.Fatalf("diagnostics: %v", res.Diagnostics)
			}
			d := res.Diagnostics[0]
			if d.Severity == analyzer.Error || d.Rule != "DOV106" || !strings.Contains(d.Message, "does not pass the rule "+c.rule+" of the field") {
				t.Errorf("%s, want a warning of DOV106 about the rule %s", d, c.rule)
			}
		})
	}
	// Defaults that pass, and tags of v1.2.0 whose default does not.
	res := run(t, withParams(t, strings.ReplaceAll(strings.Join([]string{
		"\t// A is documented.\n\tA []string ~query:\"a,comma\" default:\"ab,cd\" validate:\"max=2,unique,each,min=2,alpha\"~",
		"\t// B is documented.\n\tB int ~query:\"b\" default:\"1\" validate:\"gt=0,lt=2\"~",
		"\t// C is documented.\n\tC float64 ~query:\"c\" default:\"0.5\" validate:\"gt=0.25,oneof=0.5 1\"~",
		"\t// D is documented.\n\tD string ~query:\"d\" default:\"192.0.2.1\" validate:\"ip\"~",
		"\t// E is documented.\n\tE string ~query:\"e\" default:\"abcdef\" validate:\"max=5\"~",
		"\t// F is documented.\n\tF int ~query:\"f\" default:\"9\" validate:\"min=1,max=5\"~",
		"\t// G is documented.\n\tG string ~query:\"g\" default:\"x\" validate:\"oneof=a b\"~",
		"\t// H is documented.\n\tH bool ~query:\"h\" default:\"true\"~",
	}, "\n"), "~", "`")))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected: %s", d)
	}
}
