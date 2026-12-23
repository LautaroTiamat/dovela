package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The tests of function values, generic code, error helpers and the rules
// DOV402, DOV403 and DOV404.

// sizeErrors are two domain errors that the checks of the tests return.
const sizeErrors = `
// ErrTooSmall is returned for IDs below one.
var ErrTooSmall = fault.Invalid("too_small", "The ID is too small.")

// ErrTooBig is returned for IDs above 100.
var ErrTooBig = fault.Invalid("too_big", "The ID is too big.")
`

// withChecks adds sizeErrors to the domain and code to the use case: before
// runs at the start of Note (with ctx and id), and extra is added to the
// file of the use case.
func withChecks(t *testing.T, before, extra string) testmod.Files {
	t.Helper()
	f := testmod.Base()
	f[domain] += sizeErrors
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", before+"\n\treturn s.store.Find(ctx, id)")
	f[app] += extra
	return f
}

// noteErrors returns the codes that notes.get documents.
func noteErrors(t *testing.T, res *analyzer.Result) []string {
	t.Helper()
	if res.Manifest == nil {
		t.Fatalf("no manifest: %v", res.Diagnostics)
	}
	ep := endpoint(res.Manifest, "notes.get")
	if ep == nil {
		t.Fatal("no notes.get")
	}
	return ep.Errors
}

// clean fails the test on any diagnostic of the given rules.
func clean(t *testing.T, res *analyzer.Result, rules ...string) {
	t.Helper()
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error || slices.Contains(rules, d.Rule) {
			t.Errorf("unexpected diagnostic: %s", d)
		}
	}
}

// hasAll reports whether list holds every code.
func hasAll(list []string, codes ...string) bool {
	for _, c := range codes {
		if !slices.Contains(list, c) {
			return false
		}
	}
	return true
}

const checkMin = `
func checkMin(id int64) error {
	if id < 1 {
		return domain.ErrTooSmall
	}
	return nil
}
`

// TestDispatchTableIsFollowed: a package-level table of functions documents
// the errors of every function stored in it.
func TestDispatchTableIsFollowed(t *testing.T) {
	t.Parallel()
	f := withChecks(t, "\tif err := validators[\"min\"](id); err != nil {\n\t\treturn nil, err\n\t}", checkMin+`
// validators check a note ID by name.
var validators = map[string]func(int64) error{
	"min": checkMin,
	"max": func(id int64) error {
		if id > 100 {
			return domain.ErrTooBig
		}
		return nil
	},
}
`)
	res := run(t, f)
	clean(t, res, "DOV403", "DOV404")
	if got := noteErrors(t, res); !hasAll(got, "too_small", "too_big") {
		t.Errorf("notes.get errors: %v", got)
	}
}

// TestFuncFieldSetInConstructor: a field filled by the constructor, with a
// literal or inside a composite literal, documents its functions.
func TestFuncFieldSetInConstructor(t *testing.T) {
	t.Parallel()
	f := withChecks(t, "\tif err := s.check(id); err != nil {\n\t\treturn nil, err\n\t}\n\tif err := s.defs[\"a\"].check(id); err != nil {\n\t\treturn nil, err\n\t}", checkMin+`
type def struct{ check func(int64) error }
`)
	f.Replace(t, app, "store ports.NoteStore\n}", "store ports.NoteStore\n\tcheck func(int64) error\n\tdefs  map[string]def\n}")
	f.Replace(t, app, "return &Service{store: store}", `return &Service{store: store, defs: map[string]def{"a": {check: checkMin}}, check: func(id int64) error {
		if id > 100 {
			return domain.ErrTooBig
		}
		return nil
	}}`)
	res := run(t, f)
	clean(t, res, "DOV403", "DOV404")
	if got := noteErrors(t, res); !hasAll(got, "too_small", "too_big") {
		t.Errorf("notes.get errors: %v", got)
	}
}

// TestFuncFieldSetOutsideLayers: a field that only main sets is reported
// where an endpoint calls it.
func TestFuncFieldSetOutsideLayers(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, app, "store ports.NoteStore\n}", "store ports.NoteStore\n\t// OnRead runs before each read; main sets it.\n\tOnRead func(ctx context.Context) error\n}")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif err := s.OnRead(ctx); err != nil {\n\t\treturn nil, err\n\t}\n\treturn s.store.Find(ctx, id)")
	res := run(t, f)
	got := diagsOf(res, "DOV403")
	if len(got) != 1 || !strings.Contains(got[0].Message, "Service.OnRead is set outside the layers") || got[0].Severity != analyzer.Warning || got[0].Hint == "" {
		t.Fatalf("DOV403: %v", got)
	}
	if !strings.Contains(got[0].Message, "the call of s.OnRead is not followed") {
		t.Errorf("message: %s", got[0].Message)
	}
}

// TestRegisteredFunctions: functions stored by a parameter of a function
// are followed at its calls; with no call in the layers, the call through
// the table is reported.
func TestRegisteredFunctions(t *testing.T) {
	t.Parallel()
	const registry = checkMin + `
var registry = map[string]func(int64) error{}

// Register adds a check.
func Register(name string, fn func(int64) error) { registry[name] = fn }
`
	call := "\tif err := registry[\"r\"](id); err != nil {\n\t\treturn nil, err\n\t}"
	t.Run("registered in the layers", func(t *testing.T) {
		t.Parallel()
		f := withChecks(t, call, registry)
		f.Replace(t, app, "return &Service{store: store}", "Register(\"r\", checkMin)\n\treturn &Service{store: store}")
		res := run(t, f)
		clean(t, res, "DOV403", "DOV404")
		if got := noteErrors(t, res); !slices.Contains(got, "too_small") {
			t.Errorf("notes.get errors: %v", got)
		}
	})
	t.Run("registered by main", func(t *testing.T) {
		t.Parallel()
		f := withChecks(t, call, registry)
		res := run(t, f)
		got := diagsOf(res, "DOV403")
		if len(got) != 1 || !strings.Contains(got[0].Message, "registry gets the parameter fn of Register, which is called outside the layers") {
			t.Fatalf("DOV403: %v", got)
		}
	})
}

// TestParameterCallsAreFollowedAtCallers: a call through a parameter is not
// reported; the functions passed to it are documented where they are passed.
func TestParameterCallsAreFollowedAtCallers(t *testing.T) {
	t.Parallel()
	f := withChecks(t, "\tif err := apply(id, func(id int64) error { return domain.ErrTooBig }); err != nil {\n\t\treturn nil, err\n\t}", `
func apply(id int64, f func(int64) error) error { return f(id) }
`)
	res := run(t, f)
	clean(t, res, "DOV403", "DOV404")
	if got := noteErrors(t, res); !slices.Contains(got, "too_big") {
		t.Errorf("notes.get errors: %v", got)
	}
}

// TestLocalFromTable: a local variable that takes a function from a table,
// directly, with the comma-ok form or in a range loop, is followed.
func TestLocalFromTable(t *testing.T) {
	t.Parallel()
	const tables = checkMin + `
var checks = map[string]func(int64) error{"min": checkMin}

var hooks = []func(int64) error{func(id int64) error { return domain.ErrTooBig }}
`
	cases := []struct{ name, body string }{
		{"direct", "\th := checks[\"min\"]\n\tif err := h(id); err != nil {\n\t\treturn nil, err\n\t}"},
		{"comma ok", "\th, ok := checks[\"min\"]\n\tif !ok {\n\t\treturn nil, domain.ErrNoteNotFound\n\t}\n\tif err := h(id); err != nil {\n\t\treturn nil, err\n\t}"},
		{"comma ok, declared", "\tvar h, ok = checks[\"min\"]\n\tif ok {\n\t\tif err := h(id); err != nil {\n\t\t\treturn nil, err\n\t\t}\n\t}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := withChecks(t, c.body+"\n\tfor _, hook := range hooks {\n\t\tif err := hook(id); err != nil {\n\t\t\treturn nil, err\n\t\t}\n\t}", tables)
			res := run(t, f)
			clean(t, res, "DOV403", "DOV404")
			if got := noteErrors(t, res); !hasAll(got, "too_small", "too_big") {
				t.Errorf("notes.get errors: %v", got)
			}
		})
	}
}

// TestTypeAssertedFunction: a function taken from an interface value is
// not followed, with the comma-ok form too.
func TestTypeAssertedFunction(t *testing.T) {
	t.Parallel()
	f := withChecks(t, "\tvar v any = checkMin\n\th, ok := v.(func(int64) error)\n\tif ok {\n\t\tif err := h(id); err != nil {\n\t\t\treturn nil, err\n\t\t}\n\t}", checkMin)
	res := run(t, f)
	got := diagsOf(res, "DOV403")
	if len(got) != 1 || !strings.Contains(got[0].Message, "the call of h is not followed: h gets a value that the analyzer cannot follow") {
		t.Fatalf("DOV403: %v", got)
	}
}

// TestFuncTypeAdapter: a method of a function type that calls its receiver,
// as http.HandlerFunc does, is followed where the function is converted.
func TestFuncTypeAdapter(t *testing.T) {
	t.Parallel()
	f := withChecks(t, "\tif err := CheckFunc(checkMin).Check(id); err != nil {\n\t\treturn nil, err\n\t}", checkMin+`
// CheckFunc adapts a function to a check.
type CheckFunc func(int64) error

// Check runs f.
func (f CheckFunc) Check(id int64) error { return f(id) }
`)
	res := run(t, f)
	clean(t, res, "DOV403", "DOV404")
	if got := noteErrors(t, res); !slices.Contains(got, "too_small") {
		t.Errorf("notes.get errors: %v", got)
	}
}

// TestTableCycle: two tables whose functions read each other: a reader of
// either documents the codes of both.
func TestTableCycle(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"tableA", "tableB"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			f := withChecks(t, "\tif err := "+table+"[\"x\"](id); err != nil {\n\t\treturn nil, err\n\t}", `
var tableA = map[string]func(int64) error{}

var tableB = map[string]func(int64) error{}

func init() {
	tableA["x"] = func(id int64) error {
		if id == 0 {
			return tableB["x"](id)
		}
		return domain.ErrTooSmall
	}
	tableB["x"] = func(id int64) error {
		if id == 1 {
			return tableA["x"](id)
		}
		return domain.ErrTooBig
	}
}
`)
			res := run(t, f)
			clean(t, res, "DOV403", "DOV404")
			if got := noteErrors(t, res); !hasAll(got, "too_small", "too_big") {
				t.Errorf("notes.get errors: %v", got)
			}
		})
	}
}

// validator is a generic interface of the domain and an implementation.
const validator = `
// Validator checks a value.
type Validator[T any] interface {
	// Validate checks v.
	Validate(v T) error
}

// IDCheck checks note IDs.
type IDCheck struct{}

// Validate checks an ID.
func (IDCheck) Validate(id int64) error {
	if id > 100 {
		return ErrTooBig
	}
	return nil
}
`

// TestTypeParameterInstanceEdges: a call through a type parameter reaches
// the method of the type argument.
func TestTypeParameterInstanceEdges(t *testing.T) {
	t.Parallel()
	f := withChecks(t, "\tif err := run(domain.IDCheck{}, id); err != nil {\n\t\treturn nil, err\n\t}", `
func run[T any, V domain.Validator[T]](v V, x T) error { return v.Validate(x) }
`)
	f[domain] += validator
	res := run(t, f)
	clean(t, res, "DOV403", "DOV404")
	if got := noteErrors(t, res); !slices.Contains(got, "too_big") {
		t.Errorf("notes.get errors: %v", got)
	}
}

// TestEmbeddedGenericUseCase: a use case that embeds an instance of a
// generic type documents the errors of its type arguments.
func TestEmbeddedGenericUseCase(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f[domain] += sizeErrors + validator
	f.Replace(t, app, `// Service implements the Notes use cases.
type Service struct {
	store ports.NoteStore
}

// NewService returns the use cases.
func NewService(store ports.NoteStore) *Service {
	return &Service{store: store}
}

// Note returns one note.
func (s *Service) Note(ctx context.Context, id int64) (*domain.Note, error) {
	return s.store.Find(ctx, id)
}`, `// Service implements the Notes use cases.
type Service struct {
	*service[int64, domain.IDCheck]
}

// NewService returns the use cases.
func NewService(store ports.NoteStore) *Service {
	return &Service{&service[int64, domain.IDCheck]{store: store}}
}

type service[T ~int64, V domain.Validator[T]] struct {
	v     V
	store ports.NoteStore
}

// Note returns one note.
func (s *service[T, V]) Note(ctx context.Context, id int64) (*domain.Note, error) {
	if err := s.v.Validate(T(id)); err != nil {
		return nil, err
	}
	return s.store.Find(ctx, id)
}`)
	res := run(t, f)
	clean(t, res, "DOV403", "DOV404")
	if got := noteErrors(t, res); !slices.Contains(got, "too_big") {
		t.Errorf("notes.get errors: %v", got)
	}
	i := slices.IndexFunc(res.Manifest.UseCases, func(u model.UseCase) bool { return u.Method == "Note" })
	if i < 0 || !slices.Contains(res.Manifest.UseCases[i].Errors, "too_big") {
		t.Errorf("use cases: %+v", res.Manifest.UseCases)
	}
}

// TestGenericInterfaceInstance: a field of an instance of a generic
// interface reaches its implementations.
func TestGenericInterfaceInstance(t *testing.T) {
	t.Parallel()
	f := withChecks(t, "\tif err := s.v.Validate(id); err != nil {\n\t\treturn nil, err\n\t}", "")
	f[domain] += validator
	f.Replace(t, app, "store ports.NoteStore\n}", "store ports.NoteStore\n\tv     domain.Validator[int64]\n}")
	f.Replace(t, app, "return &Service{store: store}", "return &Service{store: store, v: domain.IDCheck{}}")
	res := run(t, f)
	clean(t, res, "DOV403", "DOV404")
	if got := noteErrors(t, res); !slices.Contains(got, "too_big") {
		t.Errorf("notes.get errors: %v", got)
	}
}

// TestGenericInterfaceInGenericCode: a method of a generic interface whose
// type arguments are still type parameters is reported.
func TestGenericInterfaceInGenericCode(t *testing.T) {
	t.Parallel()
	f := withChecks(t, "\tif err := (gen[int64]{v: domain.IDCheck{}}).check(id); err != nil {\n\t\treturn nil, err\n\t}", `
type gen[T any] struct{ v domain.Validator[T] }

func (g gen[T]) check(x T) error { return g.v.Validate(x) }
`)
	f[domain] += validator
	res := run(t, f)
	got := diagsOf(res, "DOV403")
	if len(got) != 1 || !strings.Contains(got[0].Message, "Validate is a method of domain.Validator[T], an interface with type parameters of generic code") || !strings.Contains(got[0].Hint, "type parameter") {
		t.Fatalf("DOV403: %v", got)
	}
}

// TestDynamicCallsOnlyWhereReached: a call that nothing reaches, or whose
// function returns no error, is not reported.
func TestDynamicCallsOnlyWhereReached(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ field, extra string }{
		"not reached": {"OnRead func(ctx context.Context) error", "\nfunc (s *Service) unused(ctx context.Context) error { return s.OnRead(ctx) }\n"},
		"no error":    {"OnRead func(ctx context.Context) bool", "\n// Ready reports whether reads may run.\nfunc (s *Service) Ready(ctx context.Context) bool { return s.OnRead(ctx) }\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f.Replace(t, app, "store ports.NoteStore\n}", "store ports.NoteStore\n\t// OnRead is set by main.\n\t"+c.field+"\n}")
			f[app] += c.extra
			if name == "no error" {
				f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\t_ = s.Ready(ctx)\n\treturn s.store.Find(ctx, id)")
			}
			res := run(t, f)
			clean(t, res, "DOV403")
		})
	}
}

// TestReturnsDirective: //dovela:returns names the errors of a call that is
// not followed and silences DOV403, on the statement or on the function.
func TestReturnsDirective(t *testing.T) {
	t.Parallel()
	const call = "\tif err := s.OnRead(ctx); err != nil {\n\t\treturn nil, err\n\t}"
	cases := []struct {
		name, doc, above string
		want             bool // note_archived is documented
		dov100           int
	}{
		{"statement", "", "\t//dovela:returns note_archived\n", true, 0},
		{"end of line", "", "", true, 0},
		{"function", "//\n//dovela:returns note_archived\n", "", true, 0},
		{"empty", "", "\t//dovela:returns\n", false, 0},
		{"unknown code", "", "\t//dovela:returns note_nope note_archived\n", true, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f[domain] += "\n// ErrArchived is returned for archived notes.\nvar ErrArchived = fault.Conflict(\"note_archived\", \"The note is archived.\")\n"
			f.Replace(t, app, "store ports.NoteStore\n}", "store ports.NoteStore\n\t// OnRead is set by main.\n\tOnRead func(ctx context.Context) error\n}")
			body := c.above + call
			if c.name == "end of line" {
				body = strings.Replace(call, "err != nil {", "err != nil { //dovela:returns note_archived", 1)
			}
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", body+"\n\treturn s.store.Find(ctx, id)")
			f.Replace(t, app, "// Note returns one note.\n", "// Note returns one note.\n"+c.doc)
			res := run(t, f)
			clean(t, res, "DOV403", "DOV404")
			if got := slices.Contains(noteErrors(t, res), "note_archived"); got != c.want {
				t.Errorf("note_archived documented: %v, want %v", got, c.want)
			}
			if got := diagsOf(res, "DOV100"); len(got) != c.dov100 || c.dov100 > 0 && !strings.Contains(got[0].Message, `"note_nope"`) {
				t.Errorf("DOV100: %v", got)
			}
			if slices.Contains(noteErrors(t, res), "note_nope") {
				t.Error("an unknown code is documented")
			}
		})
	}
}

// TestComparisonsDoNotCount: an error that is only compared is not
// returned, unless the branch returns the compared error.
func TestComparisonsDoNotCount(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, body string
		want       bool // note_lost is documented
	}{
		{"errors.Is", "if errors.Is(err, domain.ErrLost) {\n\t\treturn nil, domain.ErrNoteNotFound\n\t}", false},
		{"errors.As", "var fe *fault.Error\n\tif errors.As(err, &fe) && fe == domain.ErrLost {\n\t\treturn nil, domain.ErrNoteNotFound\n\t}", false},
		{"equal", "if err == domain.ErrLost {\n\t\treturn nil, domain.ErrNoteNotFound\n\t}", false},
		{"not equal", "if domain.ErrLost != err {\n\t\treturn nil, domain.ErrNoteNotFound\n\t}", false},
		{"switch", "switch err {\n\tcase domain.ErrLost:\n\t\treturn nil, domain.ErrNoteNotFound\n\t}", false},
		{"code", "_, _ = err, domain.ErrLost.Code()", false},
		{"is method", "_ = domain.ErrLost.Is(err)", false},
		{"fault.CodeOf", "_, _ = err, fault.CodeOf(domain.ErrLost)", false},
		{"returned after errors.Is", "if errors.Is(err, domain.ErrLost) {\n\t\treturn nil, err\n\t}", true},
		{"wrapped after errors.Is", "if errors.Is(err, domain.ErrLost) {\n\t\treturn nil, fmt.Errorf(\"find: %w\", err)\n\t}", true},
		{"returned after equal", "if err == domain.ErrLost {\n\t\treturn nil, err\n\t}", true},
		{"returned in a case", "switch err {\n\tcase domain.ErrLost:\n\t\treturn nil, err\n\t}", true},
		{"returned in a case of errors.Is", "switch {\n\tcase errors.Is(err, domain.ErrLost):\n\t\treturn nil, err\n\t}", true},
		{"with detail", "if err != nil {\n\t\treturn nil, domain.ErrLost.WithDetail(\"d\")\n\t}", true},
		{"returned", "if err != nil {\n\t\treturn nil, domain.ErrLost\n\t}", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f[domain] += "\n// ErrLost is returned when a note was lost.\nvar ErrLost = fault.NotFound(\"note_lost\", \"The note was lost.\")\n"
			f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\t\"errors\"\n\t\"fmt\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\t_, err := s.store.Find(ctx, id)\n\t"+c.body+"\n\treturn s.store.Find(ctx, id)")
			f[app] += "\nvar (\n\t_ = errors.Is\n\t_ = fmt.Errorf\n\t_ = fault.CodeOf\n)\n"
			res := run(t, f)
			clean(t, res)
			if got := slices.Contains(noteErrors(t, res), "note_lost"); got != c.want {
				t.Errorf("note_lost documented: %v, want %v", got, c.want)
			}
		})
	}
}

// TestInlineErrorsAreDocumented: an error created inside a function with
// constant values is in the catalog, and the responses document it.
func TestInlineErrorsAreDocumented(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
	f.Replace(t, memory, "n, ok := s.notes[id]", "if id == 7 {\n\t\treturn nil, fault.Conflict(\"note_locked\", \"The note is locked.\")\n\t}\n\tn, ok := s.notes[id]")
	res := run(t, f)
	clean(t, res, "DOV402", "DOV403", "DOV404")
	warns := diagsOf(res, "DOV400")
	if len(warns) != 1 || warns[0].Severity != analyzer.Warning || warns[0].Message != `error "note_locked" is created inside a function instead of in a package-level variable` || !strings.Contains(warns[0].Hint, "errors.Is") {
		t.Fatalf("DOV400: %v", warns)
	}
	i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == "note_locked" })
	if i < 0 {
		t.Fatalf("note_locked is not in the catalog: %+v", res.Manifest.Errors)
	}
	if e := res.Manifest.Errors[i]; e.Var != "" || e.Status != 409 || e.Kind != "conflict" || e.Message != "The note is locked." || !strings.HasPrefix(e.Source, "internal/memory/store.go:") || e.Package != "internal/memory" || e.Builtin {
		t.Errorf("note_locked: %+v", e)
	}
	ep := endpoint(res.Manifest, "notes.get")
	if !slices.ContainsFunc(ep.Responses, func(r model.Reply) bool { return r.Status == 409 && slices.Contains(r.Codes, "note_locked") }) {
		t.Errorf("notes.get responses: %+v", ep.Responses)
	}
}

// TestInlineKindConflict: one code created with two kinds, inside functions
// or against its declaration, is a DOV401 warning; the first kind wins.
func TestInlineKindConflict(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
	f.Replace(t, memory, "n, ok := s.notes[id]", `switch id {
	case 7:
		return nil, fault.Conflict("note_locked", "")
	case 8:
		return nil, fault.Forbidden("note_locked", "The note is locked.")
	case 9:
		return nil, fault.Conflict("note_not_found", "Gone.")
	}
	n, ok := s.notes[id]`)
	res := run(t, f)
	clean(t, res, "DOV402")
	got := diagsOf(res, "DOV401")
	if len(got) != 2 {
		t.Fatalf("DOV401: %v", got)
	}
	for _, d := range got {
		if d.Severity != analyzer.Warning {
			t.Errorf("not a warning: %s", d)
		}
	}
	if !strings.Contains(got[0].Message, `error code "note_locked" is created here with the kind forbidden, and with the kind conflict at internal/memory/store.go:`) {
		t.Errorf("first: %s", got[0].Message)
	}
	if got[1].Message != `error code "note_not_found" is created here with the kind conflict, and declared by domain.ErrNoteNotFound with the kind not_found` {
		t.Errorf("second: %s", got[1].Message)
	}
	i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == "note_locked" })
	if i < 0 || res.Manifest.Errors[i].Kind != "conflict" || res.Manifest.Errors[i].Message != "The note is locked." {
		t.Errorf("note_locked: the first kind and the first constant message win: %+v", res.Manifest.Errors)
	}
}

// TestErrorHelpers: a helper that receives the code is resolved at its
// calls; a call with a code that is not a constant, and a helper that the
// layers never call, are DOV402 warnings.
func TestErrorHelpers(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\t\"strconv\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", `	switch id {
	case 3:
		return nil, invalid("note_three", "Three is not a note.")
	case 4:
		return nil, invalid("note_"+strconv.FormatInt(id, 10), "Bad.")
	case 5:
		return nil, of(fault.KindConflict, "note_five")
	}
	return s.store.Find(ctx, id)`)
	f[app] += `
func invalid(code, msg string) error { return fault.Invalid(code, msg) }

func of(kind fault.Kind, code string) error { return fault.New(kind, code, "Five.") }

func unused(code string) error { return fault.NotFound(code, "Unused.") }
`
	res := run(t, f)
	clean(t, res, "DOV403")
	if got := noteErrors(t, res); !hasAll(got, "note_three", "note_five") {
		t.Errorf("notes.get errors: %v", got)
	}
	for code, want := range map[string]model.ErrorDef{
		"note_three": {Kind: "invalid", Status: 400, Message: "Three is not a note."},
		"note_five":  {Kind: "conflict", Status: 409, Message: "Five."},
	} {
		i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == code })
		if i < 0 {
			t.Errorf("%s is not in the catalog", code)
			continue
		}
		if e := res.Manifest.Errors[i]; e.Kind != want.Kind || e.Status != want.Status || e.Message != want.Message || !strings.HasPrefix(e.Source, "internal/app/service.go:") {
			t.Errorf("%s: %+v", code, e)
		}
	}
	got := diagsOf(res, "DOV402")
	var msgs []string
	for _, d := range got {
		msgs = append(msgs, d.Message)
	}
	if len(got) != 2 || !strings.Contains(msgs[0], "invalid uses this argument as the code of an error, and it is not a constant") ||
		!strings.Contains(msgs[1], "the code of this error is a parameter of unused, which no function of the layers calls") {
		t.Errorf("DOV402: %q", msgs)
	}
}

// TestErrorDeclaredByHelper: a package-level variable set by an error
// helper declares the error: no DOV400, and the endpoints that return the
// variable, or a copy of it, document its code.
func TestErrorDeclaredByHelper(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f[domain] += `
func conflict(code, msg string) *fault.Error { return fault.Conflict(code, msg) }

// ErrLocked is returned for locked notes.
var ErrLocked = conflict("note_locked", "Locked.")

// ErrFrozen is returned for frozen notes.
var ErrFrozen = conflict("note_frozen", "Frozen.").WithDetail("Ask an administrator.")

// ErrFrozenLong is a copy with another detail.
var ErrFrozenLong = ErrFrozen.WithDetail("Try again tomorrow.")
`
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif id == 3 {\n\t\treturn nil, domain.ErrLocked\n\t}\n\tif id == 4 {\n\t\treturn nil, domain.ErrFrozenLong\n\t}\n\treturn s.store.Find(ctx, id)")
	res := run(t, f)
	clean(t, res, "DOV400", "DOV401", "DOV402", "DOV403", "DOV404")
	if got := noteErrors(t, res); !hasAll(got, "note_locked", "note_frozen") {
		t.Errorf("notes.get errors: %v", got)
	}
	i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == "note_locked" })
	if i < 0 {
		t.Fatalf("note_locked is not in the catalog: %+v", res.Manifest.Errors)
	}
	if e := res.Manifest.Errors[i]; e.Var != "domain.ErrLocked" || e.Kind != "conflict" || e.Status != 409 || e.Message != "Locked." || !strings.HasPrefix(e.Source, "internal/domain/note.go:") {
		t.Errorf("note_locked: %+v", e)
	}
}

// TestNonConstantKind: a kind that is not a constant is a DOV402 warning;
// the code is still listed, but not in the catalog.
func TestNonConstantKind(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tk := fault.KindInvalid\n\tif id > 1 {\n\t\tk = fault.KindConflict\n\t}\n\tif id > 0 {\n\t\treturn nil, fault.New(k, \"x_bad\", \"Bad.\")\n\t}\n\treturn s.store.Find(ctx, id)")
	res := run(t, f)
	got := diagsOf(res, "DOV402")
	if len(got) != 1 || got[0].Message != `the kind of error "x_bad" is not a constant, so no endpoint documents it` || !strings.Contains(got[0].Hint, "fault.KindNotFound") {
		t.Fatalf("DOV402: %v", got)
	}
	if !slices.Contains(noteErrors(t, res), "x_bad") {
		t.Error("x_bad is not listed")
	}
	if slices.ContainsFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == "x_bad" }) {
		t.Error("x_bad is in the catalog")
	}
}

// TestInlineErrorInInitializer: the DOV400 warning about an error created in
// the initializer of a package-level variable that is not an error
// declaration names that variable.
func TestInlineErrorInInitializer(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, domain, "import \"github.com/LautaroTiamat/dovela/fault\"", "import (\n\t\"fmt\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n)")
	f[domain] += `
func conflict(code, msg string) error { return fault.Conflict(code, msg) }

var errTable = map[string]error{"a": fault.NotFound("table_a", "A.")}

// ErrS lists errors.
var ErrS = []error{fault.Conflict("slice_b", "B."), conflict("slice_c", "C.")}

// ErrW wraps an error.
var ErrW = fmt.Errorf("w: %w", fault.NotFound("wrap_d", "D."))

var errA, errB = []error{fault.Invalid("pair_e", "E.")}, 1

// Check fails.
func Check() error { return fault.Invalid("func_f", "F.") }

var mkErr = func() error { return fault.NotFound("lit_g", "G.") }

var _, _, _, _ = errTable, errA, errB, mkErr
`
	res := run(t, f)
	var got []string
	for _, d := range diagsOf(res, "DOV400") {
		if d.Severity != analyzer.Warning {
			t.Errorf("not a warning: %s", d)
		}
		got = append(got, d.Message)
	}
	want := []string{
		`error "table_a" is created in the initializer of errTable instead of in a package-level variable of its own`,
		`error "slice_b" is created in the initializer of ErrS instead of in a package-level variable of its own`,
		`error "wrap_d" is created in the initializer of ErrW instead of in a package-level variable of its own`,
		`error "pair_e" is created in the initializer of errA instead of in a package-level variable of its own`,
		`error "func_f" is created inside a function instead of in a package-level variable`,
		`error "lit_g" is created inside a function instead of in a package-level variable`,
		`error "slice_c" is created in the initializer of ErrS instead of in a package-level variable of its own`,
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("DOV400:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestUnknownKind: a constant of type fault.Kind that names none of the
// kinds is a DOV402 warning that says so.
func TestUnknownKind(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif id > 0 {\n\t\treturn nil, fault.New(fault.Kind(200), \"x_odd\", \"Odd.\")\n\t}\n\treturn s.store.Find(ctx, id)")
	res := run(t, f)
	got := diagsOf(res, "DOV402")
	if len(got) != 1 || got[0].Message != `the kind of error "x_odd" is not one of the fault kinds, so no endpoint documents it` {
		t.Fatalf("DOV402: %v", got)
	}
	if slices.ContainsFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == "x_odd" }) {
		t.Error("x_odd is in the catalog")
	}
}

// TestConstantKinds: a constant of type fault.Kind that is not a selector
// of fault, such as a constant of the module or a conversion, is a constant
// kind: no DOV402, and the error is in the catalog with its kind.
func TestConstantKinds(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f[domain] += `
const lockedKind = fault.KindConflict

// ErrTyped is declared with a constant of the module.
var ErrTyped = fault.New(lockedKind, "note_typed", "Typed.")
`
	f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", `	switch id {
	case 3:
		return nil, fault.New(frozenKind, "note_frozen", "Frozen.")
	case 4:
		return nil, fault.New(fault.Kind(4), "note_gone", "Gone.")
	case 5:
		return nil, of(frozenKind, "note_five")
	case 6:
		return nil, domain.ErrTyped
	}
	return s.store.Find(ctx, id)`)
	f[app] += `
const frozenKind fault.Kind = fault.KindForbidden

func of(kind fault.Kind, code string) error { return fault.New(kind, code, "Five.") }
`
	res := run(t, f)
	clean(t, res, "DOV402", "DOV403", "DOV404")
	if got := noteErrors(t, res); !hasAll(got, "note_frozen", "note_gone", "note_five", "note_typed") {
		t.Errorf("notes.get errors: %v", got)
	}
	for code, kind := range map[string]string{"note_frozen": "forbidden", "note_gone": "not_found", "note_five": "forbidden", "note_typed": "conflict"} {
		i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == code })
		if i < 0 || res.Manifest.Errors[i].Kind != kind {
			t.Errorf("%s: want the kind %s in the catalog: %+v", code, kind, res.Manifest.Errors)
		}
	}
}

// TestErrorHelperCallForms: a recursive helper that passes on its own code
// is resolved at its other calls, and a method expression call skips the
// receiver argument.
func TestErrorHelperCallForms(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", `	switch id {
	case 3:
		return nil, retry("note_retry", 2)
	case 4:
		return nil, maker.mk(maker{}, "note_method", "Made.")
	case 5:
		return nil, maker{}.mk("note_value", "Value.")
	}
	return s.store.Find(ctx, id)`)
	f[app] += `
func retry(code string, n int) error {
	if n == 0 {
		return fault.Invalid(code, "Retried.")
	}
	return retry(code, n-1)
}

type maker struct{}

func (maker) mk(code, msg string) error { return fault.Conflict(code, msg) }
`
	res := run(t, f)
	clean(t, res, "DOV402", "DOV403", "DOV404")
	if got := noteErrors(t, res); !hasAll(got, "note_retry", "note_method", "note_value") {
		t.Errorf("notes.get errors: %v", got)
	}
	for code, msg := range map[string]string{"note_retry": "Retried.", "note_method": "Made.", "note_value": "Value."} {
		i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == code })
		if i < 0 || res.Manifest.Errors[i].Message != msg {
			t.Errorf("%s: want the message %q in the catalog: %+v", code, msg, res.Manifest.Errors)
		}
	}
}

// TestUnreachedErrors: DOV404 reports a declared error that code of the
// layers returns while nothing reaches that code.
func TestUnreachedErrors(t *testing.T) {
	t.Parallel()
	const purge = "\n// Purge removes archived notes; a scheduled task runs it.\nfunc (s *Store) Purge(ctx context.Context) error { return domain.ErrArchived }\n"
	cases := []struct {
		name, decl, memory, app string
		want                    string // the message of the warning, "" for none
	}{
		{"job only", "", purge, "", `error "note_archived" (domain.ErrArchived) is returned only by (*memory.Store).Purge, which no endpoint or use case reaches, so no endpoint documents it`},
		{"directive on the spec", "var (\n\t// ErrArchived is returned for archived notes.\n\t//dovela:unreached only the purge task returns it\n\tErrArchived = fault.Conflict(\"note_archived\", \"Archived.\")\n\t// ErrOld is old.\n\tErrOld = fault.Conflict(\"note_old\", \"Old.\")\n)\n", purge, "", ""},
		{"directive on the var", "// ErrArchived is returned for archived notes.\n//\n//dovela:unreached only the purge task returns it\nvar ErrArchived = fault.Conflict(\"note_archived\", \"Archived.\")\n", purge, "", ""},
		{"directive at the end of the line", "// ErrArchived is returned for archived notes.\nvar ErrArchived = fault.Conflict(\"note_archived\", \"Archived.\") //dovela:unreached the purge task\n", purge, "", ""},
		{"returned by nobody", "", "", "", ""},
		{"use case without handler", "", "", "\n// Archive archives a note; a consumer calls it.\nfunc (s *Service) Archive(ctx context.Context, id int64) error { return domain.ErrArchived }\n", ""},
		{"table nothing reads", "", "\nvar archivers = []func() error{func() error { return domain.ErrArchived }}\n", "", `is returned only by the initializer of archivers`},
		{"only compared", "", "\nfunc (s *Store) archived(err error) bool { return errors.Is(err, domain.ErrArchived) }\n", "", ""},
		{"table of errors", "", "\nvar byCode = map[int]error{1: domain.ErrArchived}\n", "", `error "note_archived" (domain.ErrArchived) is only stored in byCode, and the analyzer does not follow errors kept in variables, maps or fields, so no endpoint documents it`},
		{"field set by a constructor", "", "\ntype purger struct{ err error }\n\nfunc newPurger() *purger {\n\tp := &purger{}\n\tp.err = domain.ErrArchived\n\treturn p\n}\n", "", `is only stored in p.err by memory.newPurger`},
		{"field of a literal in a constructor", "", "\ntype purger struct{ err error }\n\nfunc newPurger() *purger { return &purger{err: domain.ErrArchived} }\n", "", `error "note_archived" (domain.ErrArchived) is only stored in memory.purger.err by memory.newPurger, and the analyzer does not follow`},
		{"field of a positional literal", "", "\ntype purger struct {\n\tn   int\n\terr error\n}\n\nfunc newPurger() purger { return purger{1, domain.ErrArchived} }\n", "", `is only stored in memory.purger.err by memory.newPurger`},
		{"literal of an error type", "", "\ntype purgeError struct{ cause error }\n\nfunc (e *purgeError) Error() string { return e.cause.Error() }\n\nfunc purge() error { return &purgeError{cause: domain.ErrArchived} }\n", "", `is returned only by memory.purge, which no endpoint`},
		{"stored and returned", "", "\ntype purger struct{ err error }\n\nfunc newPurger() (*purger, error) {\n\tp := &purger{}\n\tp.err = domain.ErrArchived\n\treturn p, domain.ErrArchived\n}\n", "", `is returned only by memory.newPurger, which no endpoint`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			decl := c.decl
			if decl == "" {
				decl = "// ErrArchived is returned for archived notes.\nvar ErrArchived = fault.Conflict(\"note_archived\", \"Archived.\")\n"
			}
			f[domain] += "\n" + decl
			f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"errors\"\n")
			f[memory] += "\nvar _ = errors.Is\n" + c.memory
			if c.app != "" {
				f[ports] = strings.Replace(f[ports], "\tNote(ctx context.Context, id int64) (*domain.Note, error)\n", "\tNote(ctx context.Context, id int64) (*domain.Note, error)\n\t// Archive archives a note.\n\tArchive(ctx context.Context, id int64) error\n", 1)
				f[app] += c.app
			}
			res := run(t, f)
			clean(t, res, "DOV403")
			got := diagsOf(res, "DOV404")
			switch {
			case c.want == "" && len(got) > 0:
				t.Errorf("DOV404: %v", got)
			case c.want != "" && (len(got) != 1 || !strings.Contains(got[0].Message, c.want) || got[0].Severity != analyzer.Warning || !strings.Contains(got[0].Hint, "//dovela:unreached")):
				t.Errorf("DOV404: %v, want %q", got, c.want)
			}
		})
	}
}

// TestStoredErrorTable: an error kept in a table of errors that an endpoint
// reads is not followed; DOV404 says that it is stored, not that nothing
// reaches it.
func TestStoredErrorTable(t *testing.T) {
	t.Parallel()
	f := withChecks(t, "\tif err := byCode[int(id)]; err != nil {\n\t\treturn nil, err\n\t}", "\nvar byCode = map[int]error{1: domain.ErrTooBig}\n")
	res := run(t, f)
	clean(t, res, "DOV403")
	got := diagsOf(res, "DOV404")
	if len(got) != 1 || !strings.Contains(got[0].Message, `error "too_big" (domain.ErrTooBig) is only stored in byCode`) || !strings.Contains(got[0].Hint, "return the error variable itself") {
		t.Fatalf("DOV404: %v", got)
	}
}

// TestStoredErrorField: an error that the wired constructor puts in a field
// of a struct literal, and that a method returns from the field, is not
// followed; DOV404 says where it is stored, not that the constructor returns
// it.
func TestStoredErrorField(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, memory, "type Store struct {\n\tnotes map[int64]domain.Note\n}", "type Store struct {\n\tnotes    map[int64]domain.Note\n\tnotFound error\n}")
	f.Replace(t, memory, "return &Store{notes: map[int64]domain.Note{1: {ID: 1, Text: \"hello\"}}}", "return &Store{notes: map[int64]domain.Note{1: {ID: 1, Text: \"hello\"}}, notFound: domain.ErrNoteNotFound}")
	f.Replace(t, memory, "return nil, domain.ErrNoteNotFound", "return nil, s.notFound")
	res := run(t, f)
	clean(t, res, "DOV403")
	got := diagsOf(res, "DOV404")
	want := `error "note_not_found" (domain.ErrNoteNotFound) is only stored in memory.Store.notFound by memory.NewStore, and the analyzer does not follow errors kept in variables, maps or fields, so no endpoint documents it`
	if len(got) != 1 || got[0].Message != want || !strings.Contains(got[0].Hint, "return the error variable itself") {
		t.Fatalf("DOV404: %v, want %q", got, want)
	}
}

// TestLoadErrorsDeduplicated: a compiler error is reported once, a failed
// import gives its cause, and generic aliases get a hint.
func TestLoadErrorsDeduplicated(t *testing.T) {
	t.Parallel()
	t.Run("generic alias without arguments", func(t *testing.T) {
		t.Parallel()
		f := testmod.Base()
		f["internal/domain/gen.go"] = "package domain\n\n// G is generic.\ntype G[T any] struct{ V T }\n\n// A names G.\ntype A = G\n"
		res := run(t, f)
		got := diagsOf(res, "DOV002")
		if len(got) != 1 || !strings.Contains(got[0].Message, "without instantiation") || !strings.Contains(got[0].Hint, "type Page[T any] = page.Result[T]") || got[0].Pos.Line != 7 {
			t.Fatalf("DOV002: %v", got)
		}
	})
	t.Run("missing import", func(t *testing.T) {
		t.Parallel()
		f := testmod.Base()
		f["internal/domain/missing.go"] = "package domain\n\nimport _ \"example.org/missing/pkg\"\n"
		res := run(t, f)
		got := diagsOf(res, "DOV002")
		if len(got) != 1 || !strings.Contains(got[0].Message, "no required module provides package") {
			t.Fatalf("DOV002: %v", got)
		}
	})
	t.Run("plain type error", func(t *testing.T) {
		t.Parallel()
		f := testmod.Base()
		f["internal/domain/bad.go"] = "package domain\n\nvar broken int = \"text\"\n"
		res := run(t, f)
		got := diagsOf(res, "DOV002")
		if len(got) != 1 || got[0].Hint != "" {
			t.Fatalf("DOV002: %v", got)
		}
	})
	t.Run("error of several lines", func(t *testing.T) {
		t.Parallel()
		f := testmod.Base()
		f["internal/domain/bad.go"] = "package domain\n\nfunc two(a, b int) int { return a + b }\n\nvar _ = two(1)\n"
		res := run(t, f)
		got := diagsOf(res, "DOV002")
		if len(got) != 1 || !strings.Contains(got[0].Message, "not enough arguments in call to two") || !strings.Contains(got[0].Message, "want (int, int)") {
			t.Fatalf("DOV002: %v", got)
		}
	})
}

// TestGenericHandler: a generic handler type, and a handler whose only
// constructor is generic, are DOV300 errors with their own explanation.
func TestGenericHandler(t *testing.T) {
	t.Parallel()
	t.Run("generic type", func(t *testing.T) {
		t.Parallel()
		f := testmod.Base()
		f.Replace(t, rest, "type NoteHandler struct {\n\tnotes ports.Notes\n}", "type NoteHandler[T any] struct {\n\tnotes ports.Notes\n}")
		f.Replace(t, rest, "func NewNoteHandler(notes ports.Notes) *NoteHandler {\n\treturn &NoteHandler{notes: notes}", "func NewNoteHandler[T any](notes ports.Notes) *NoteHandler[T] {\n\treturn &NoteHandler[T]{notes: notes}")
		f.Replace(t, rest, "func (h *NoteHandler) GetNote", "func (h *NoteHandler[T]) GetNote")
		res := run(t, f)
		got := diagsOf(res, "DOV300")
		if len(got) != 1 || got[0].Message != "handler NoteHandler has type parameters; a handler type cannot be generic" || !strings.Contains(got[0].Hint, "without type parameters") {
			t.Fatalf("DOV300: %v", got)
		}
	})
	t.Run("generic constructor", func(t *testing.T) {
		t.Parallel()
		f := testmod.Base()
		f.Replace(t, rest, "func NewNoteHandler(notes ports.Notes) *NoteHandler {", "func NewNoteHandler[T any](notes ports.Notes) *NoteHandler {")
		res := run(t, f)
		got := diagsOf(res, "DOV300")
		if len(got) != 1 || got[0].Message != "handler NoteHandler has no constructor" || !strings.Contains(got[0].Hint, "NewNoteHandler has type parameters") {
			t.Fatalf("DOV300: %v", got)
		}
	})
}

// TestGenericUseCaseHint: DOV200 explains that a generic type cannot be a
// use case, and how a generic adapter is returned.
func TestGenericUseCaseHint(t *testing.T) {
	t.Parallel()
	t.Run("instance returned by the constructor", func(t *testing.T) {
		t.Parallel()
		f := testmod.Base()
		f.Replace(t, app, "type Service struct {", "type Service[T any] struct {")
		f.Replace(t, app, "func NewService(store ports.NoteStore) *Service {\n\treturn &Service{store: store}", "func NewService(store ports.NoteStore) ports.Notes {\n\treturn &Service[int]{store: store}")
		f.Replace(t, app, "func (s *Service) Note", "func (s *Service[T]) Note")
		res := run(t, f)
		got := diagsOf(res, "DOV200")
		if len(got) != 1 || !strings.Contains(got[0].Hint, "NewService returns *app.Service[int], an instance of a generic type") || !strings.Contains(got[0].Hint, "struct{ *service[domain.Book] }") {
			t.Fatalf("DOV200: %v", got)
		}
	})
	t.Run("generic adapter", func(t *testing.T) {
		t.Parallel()
		f := testmod.Base()
		f.Replace(t, memory, "type Store struct {", "type Store[T any] struct {")
		f.Replace(t, memory, "// NewStore returns a store with one note.\nfunc NewStore() *Store {\n\treturn &Store{notes: map[int64]domain.Note{1: {ID: 1, Text: \"hello\"}}}\n}\n", "")
		f.Replace(t, memory, "func (s *Store) Find", "func (s *Store[T]) Find")
		res := run(t, f)
		got := diagsOf(res, "DOV200")
		if len(got) != 1 || !strings.Contains(got[0].Hint, "Store has the methods of the port, but it has type parameters: return an instance") {
			t.Fatalf("DOV200: %v", got)
		}
	})
}

// TestDynamicSQLReachesDatabase: SQL text built at run time leaves no table
// in the flow, and the endpoint still documents the database outages.
func TestDynamicSQLReachesDatabase(t *testing.T) {
	t.Parallel()
	const settings = `"database": {"outages": true, "conflicts": true},
  "security":`
	f := sqlNotes(t, "q := \"SELECT text FROM notes WHERE id = ?\"\n\tif id > 10 {\n\t\tq = s.query\n\t}\n\t_ = sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, q, id)", "", true)
	f.Replace(t, memory, "\tdb    *sql.DB\n}", "\tdb    *sql.DB\n\tquery string\n}")
	f.Replace(t, cfg, `"security":`, settings)
	res := runSQL(t, f)
	clean(t, res)
	ep := endpoint(res.Manifest, "notes.get")
	for _, code := range []string{"database_unavailable", "transaction_conflict"} {
		if !slices.ContainsFunc(ep.Responses, func(r model.Reply) bool { return r.Status == 503 && slices.Contains(r.Codes, code) }) {
			t.Errorf("notes.get does not document %s: %+v", code, ep.Responses)
		}
	}
	// Without a database call, nothing is documented.
	g := testmod.Base()
	g.Replace(t, cfg, `"security":`, settings)
	res = run(t, g)
	for _, r := range endpoint(res.Manifest, "notes.get").Responses {
		if slices.Contains(r.Codes, "database_unavailable") || slices.Contains(r.Codes, "transaction_conflict") {
			t.Errorf("an endpoint without a database documents %v", r.Codes)
		}
	}
}

// TestNestedConditionText: the condition of a check inside a branch has no
// "if " of its own.
func TestNestedConditionText(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif id > 100 {\n\t\tif id == 101 {\n\t\t\treturn nil, domain.ErrNoteNotFound\n\t\t}\n\t}\n\treturn s.store.Find(ctx, id)")
	res := run(t, f)
	clean(t, res)
	var conds []string
	for _, s := range endpoint(res.Manifest, "notes.get").Flow {
		if s.Kind == model.StepGuard {
			conds = append(conds, s.Condition)
		}
	}
	if !slices.Contains(conds, "id > 100 and id == 101") {
		t.Errorf("guard conditions: %q", conds)
	}
}
