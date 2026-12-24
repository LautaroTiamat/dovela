package analyzer_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The tests of how declared errors reach the endpoints: duplicate and
// aliased declarations, errors kept in fields and tables, helpers called
// through interfaces, typed codes and the codes the endpoints list.

// catalogEntry returns the entry of code in the error catalog, or fails.
func catalogEntry(t *testing.T, res *analyzer.Result, code string) model.ErrorDef {
	t.Helper()
	if res.Manifest == nil {
		t.Fatalf("no manifest: %v", res.Diagnostics)
	}
	i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == code })
	if i < 0 {
		t.Fatalf("%s is not in the catalog: %+v", code, res.Manifest.Errors)
	}
	return res.Manifest.Errors[i]
}

// messagesOf returns the messages of the diagnostics of rule.
func messagesOf(res *analyzer.Result, rule string) []string {
	var out []string
	for _, d := range diagsOf(res, rule) {
		out = append(out, d.Message)
	}
	return out
}

// TestDuplicateDeclarationOrder: a plain declaration and an extended one of
// the same code give the same result whichever comes first, in one file or
// across packages: the extended one is an alias of the plain one, with no
// error, and the endpoints that return either document the code. Two plain
// declarations are still an error.
func TestDuplicateDeclarationOrder(t *testing.T) {
	t.Parallel()
	const (
		plain    = "\n// ErrLocked is returned for locked notes.\nvar ErrLocked = fault.Conflict(\"note_locked\", \"Locked.\")\n"
		extended = "\n// ErrLockedJob is returned while a job holds a note.\nvar ErrLockedJob = fault.Conflict(\"note_locked\", \"Locked.\").WithDetail(\"A job holds it.\")\n"
	)
	for name, c := range map[string]struct{ dom, app string }{
		"plain first":                    {dom: plain + extended},
		"extended first":                 {dom: extended + plain},
		"extended in an earlier package": {dom: plain, app: extended},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f[domain] += c.dom
			ret := "domain.ErrLockedJob"
			if c.app != "" {
				// The application package comes before the domain in the
				// order of the packages, so the extended declaration is met
				// first.
				f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
				f[app] += c.app
				ret = "ErrLockedJob"
			}
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif id == 3 {\n\t\treturn nil, "+ret+"\n\t}\n\tif id == 4 {\n\t\treturn nil, domain.ErrLocked\n\t}\n\treturn s.store.Find(ctx, id)")
			res := run(t, f)
			clean(t, res, "DOV401", "DOV404")
			if got := noteErrors(t, res); !slices.Contains(got, "note_locked") {
				t.Errorf("notes.get errors: %v", got)
			}
			if e := catalogEntry(t, res, "note_locked"); e.Var != "domain.ErrLocked" || e.Message != "Locked." {
				t.Errorf("note_locked: %+v", e)
			}
		})
	}
	t.Run("two plain declarations", func(t *testing.T) {
		t.Parallel()
		f := testmod.Base()
		f[domain] += plain + strings.ReplaceAll(plain, "ErrLocked ", "ErrLockedToo ")
		got := diagsOf(run(t, f), "DOV401")
		if len(got) != 1 || got[0].Severity != analyzer.Error || got[0].Message != `error code "note_locked" is already declared by domain.ErrLocked` {
			t.Errorf("DOV401: %v", got)
		}
	})
	t.Run("extended with another kind", func(t *testing.T) {
		t.Parallel()
		f := testmod.Base()
		f[domain] += "\n// ErrMissingJob is returned when a job lost a note.\nvar ErrMissingJob = fault.NotFound(\"note_locked\", \"Missing.\").WithDetail(\"A job lost it.\")\n" + plain
		res := run(t, f)
		got := diagsOf(res, "DOV401")
		want := `error code "note_locked" is created here with the kind not_found, and declared by domain.ErrLocked with the kind conflict`
		if len(got) != 1 || got[0].Severity != analyzer.Warning || got[0].Message != want || !strings.Contains(got[0].Hint, "each kind of problem its own code") {
			t.Errorf("DOV401: %v, want %q", got, want)
		}
		if e := catalogEntry(t, res, "note_locked"); e.Kind != "conflict" {
			t.Errorf("note_locked: %+v", e)
		}
	})
}

// TestErrorAlias: a package-level variable that is another declared error,
// as is, with the type error, in a group, wrapped by fmt.Errorf with %w or
// through another alias, stands for that error: the endpoints that return it
// document the code, and DOV404 does not report the error as stored. A
// comparison with the alias documents nothing, and an alias of an error that
// is not a fault error names no code.
func TestErrorAlias(t *testing.T) {
	t.Parallel()
	const dom = "\n// ErrLate is returned for late notes.\nvar ErrLate = fault.Conflict(\"note_late\", \"Late.\")\n"
	for name, c := range map[string]struct {
		decl, ret string
		want      bool
	}{
		"as is":              {decl: "var ErrAlias = domain.ErrLate", ret: "return nil, ErrAlias", want: true},
		"typed":              {decl: "var ErrAlias error = domain.ErrLate", ret: "return nil, ErrAlias", want: true},
		"in a group":         {decl: "var (\n\tErrOther = domain.ErrNoteNotFound\n\tErrAlias = domain.ErrLate\n)", ret: "return nil, ErrAlias", want: true},
		"wrapped":            {decl: "var ErrAlias = fmt.Errorf(\"notes: %w\", domain.ErrLate)", ret: "return nil, ErrAlias", want: true},
		"wrapped after text": {decl: "var ErrAlias = fmt.Errorf(\"notes %d: %w\", 3, domain.ErrLate.WithDetail(\"x\"))", ret: "return nil, ErrAlias", want: true},
		"alias of an alias":  {decl: "var ErrAlias = ErrFirst\n\nvar ErrFirst = domain.ErrLate", ret: "return nil, ErrAlias", want: true},
		"only compared":      {decl: "var ErrAlias = domain.ErrLate", ret: "if errors.Is(ctx.Err(), ErrAlias) {\n\t\treturn nil, ctx.Err()\n\t}"},
		"not a fault error":  {decl: "var ErrAlias = io.EOF", ret: "return nil, ErrAlias"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f[domain] += dom
			f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\t\"errors\"\n\t\"fmt\"\n\t\"io\"\n")
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif id == 3 {\n\t\t"+c.ret+"\n\t}\n\treturn s.store.Find(ctx, id)")
			f[app] += "\nvar _, _, _ = errors.Is, fmt.Errorf, io.EOF\n\n" + c.decl + "\n"
			res := run(t, f)
			clean(t, res, "DOV403")
			if got := noteErrors(t, res); slices.Contains(got, "note_late") != c.want {
				t.Errorf("notes.get errors: %v", got)
			}
			for _, m := range messagesOf(res, "DOV404") {
				if strings.Contains(m, "stored") {
					t.Errorf("DOV404: %s", m)
				}
			}
		})
	}
}

// TestErrorHelperVariableDuplicate: a package-level variable set by an error
// helper with a code that another variable declares stands for that one, so
// the endpoints that return it document the code and DOV404 does not say
// that only its initializer returns the error. A kind of its own is
// reported.
func TestErrorHelperVariableDuplicate(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		helper string
		kinds  []string // the kinds reported with DOV401
	}{
		"same kind":    {helper: "func h6(code string) error { return fault.Conflict(code, \"H6.\") }"},
		"another kind": {helper: "func h6(code string) error { return fault.NotFound(code, \"H6.\") }", kinds: []string{"not_found"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testmod.Base()
			f[domain] += "\n// ErrD6 is returned for d6 notes.\nvar ErrD6 = fault.Conflict(\"note_d6\", \"D6.\")\n"
			f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
			f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif id == 3 {\n\t\treturn nil, ErrH6\n\t}\n\treturn s.store.Find(ctx, id)")
			f[app] += "\n" + c.helper + "\n\n// ErrH6 is the d6 error.\nvar ErrH6 = h6(\"note_d6\")\n"
			res := run(t, f)
			clean(t, res, "DOV404")
			if got := noteErrors(t, res); !slices.Contains(got, "note_d6") {
				t.Errorf("notes.get errors: %v", got)
			}
			if got := otherKinds(res, "note_d6"); !slices.Equal(got, c.kinds) {
				t.Errorf("DOV401 kinds: %v, want %v", got, c.kinds)
			}
			if got := messagesOf(res, "DOV401"); !slices.Contains(got, `error code "note_d6" is already declared by domain.ErrD6`) {
				t.Errorf("DOV401: %v", got)
			}
		})
	}
}

// TestCycleLooseKind: a call of a helper of a cycle whose kind is not a
// constant is documented with the kind that a helper of the cycle sets, and
// DOV402 says so; a helper outside any cycle still says that no endpoint
// documents the code.
func TestCycleLooseKind(t *testing.T) {
	t.Parallel()
	res := cycleRun(t, "", "\tcase 3:\n\t\tk := fault.KindNotFound\n\t\tif ctx == nil {\n\t\t\tk = fault.KindInvalid\n\t\t}\n\t\treturn nil, c(\"note_f1\", k, id > 9)", cycleTwo)
	noErrors(t, res)
	want := `the kind of error "note_f1" is not a constant, so endpoints document it only with the kind conflict that a helper of its cycle sets`
	if got := messagesOf(res, "DOV402"); !slices.Equal(got, []string{want}) {
		t.Errorf("DOV402: %v, want %q", got, want)
	}
	if got := noteErrors(t, res); !slices.Contains(got, "note_f1") {
		t.Errorf("notes.get errors: %v", got)
	}
	catalogHas(t, res, "note_f1", "conflict", "C.")

	// A function that passes its code on with a kind that is not a
	// constant: its calls are documented with the kind of the cycle.
	res = cycleRun(t, "", `case 3: return nil, w("note_w")`, cycleTwo+`
func w(code string) error {
	k := fault.KindNotFound
	if code == "" {
		k = fault.KindInvalid
	}
	return c(code, k, false)
}
`)
	want = "the kind of this error is not a constant, so endpoints document its codes only with the kind conflict that a helper of its cycle sets"
	if got := messagesOf(res, "DOV402"); !slices.Equal(got, []string{want}) {
		t.Errorf("DOV402: %v, want %q", got, want)
	}
	if got := noteErrors(t, res); !slices.Contains(got, "note_w") {
		t.Errorf("notes.get errors: %v", got)
	}

	res = cycleRun(t, "", "\tcase 3:\n\t\tk := fault.KindNotFound\n\t\tif ctx == nil {\n\t\t\tk = fault.KindInvalid\n\t\t}\n\t\treturn nil, ofKind(\"note_f2\", k)", "\nfunc ofKind(code string, kind fault.Kind) error { return fault.New(kind, code, \"K.\") }\n")
	want = `the kind of error "note_f2" is not a constant, so no endpoint documents it`
	if got := messagesOf(res, "DOV402"); !slices.Equal(got, []string{want}) {
		t.Errorf("DOV402: %v, want %q", got, want)
	}
	if got := noteErrors(t, res); slices.Contains(got, "note_f2") {
		t.Errorf("notes.get errors: %v", got)
	}
}

// TestInlineBuiltinCode: an error created inside a function, directly or
// through a helper, with one of Dovela's own codes gets one DOV401 warning
// at the place that names the code, even when the helper creates it with
// two kinds.
func TestInlineBuiltinCode(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ sw, extra string }{
		"inline": {sw: `case 3: return nil, fault.Conflict("invalid_input", "Mine.")`},
		"helper": {sw: `case 3: return nil, conflictOf("invalid_input")`, extra: "\nfunc conflictOf(code string) error { return fault.Conflict(code, \"Mine.\") }\n"},
		"two kinds": {sw: `case 3: return nil, twoKinds("invalid_input", id > 9)`, extra: `
func twoKinds(code string, gone bool) error {
	if gone {
		return fault.NotFound(code, "Gone.")
	}
	return fault.Conflict(code, "Mine.")
}
`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := cycleRun(t, "", c.sw, c.extra)
			noErrors(t, res)
			got := diagsOf(res, "DOV401")
			want := `error code "invalid_input" is created here, and it is one of Dovela's own`
			if len(got) != 1 || got[0].Message != want || got[0].Severity != analyzer.Warning || !strings.Contains(got[0].Hint, "Dovela answers this code itself") {
				t.Fatalf("DOV401: %v, want %q", got, want)
			}
			if got[0].Pos.Line == 0 {
				t.Errorf("DOV401 has no position: %v", got[0])
			}
		})
	}
	// An application code gets no such warning.
	res := cycleRun(t, "", `case 3: return nil, fault.Conflict("note_mine", "Mine.")`, "")
	if got := diagsOf(res, "DOV401"); len(got) != 0 {
		t.Errorf("DOV401: %v", got)
	}
}

// TestDocumentedCodesHaveEntries: the endpoints, the use cases and the
// ports list only codes that the error catalog has, not an invalid code or a
// code whose kind is not a constant, which DOV400 and DOV402 report.
func TestDocumentedCodesHaveEntries(t *testing.T) {
	t.Parallel()
	res := cycleRun(t, "", `case 3: return nil, h3("Bad-Code")
	case 4: return nil, fault.Conflict("Bad-Inline", "Bad.")
	case 5:
		k := fault.KindInvalid
		if ctx == nil {
			k = fault.KindConflict
		}
		return nil, fault.New(k, "note_kv", "KV.")
	case 6: return nil, h3("note_good")`, "\nfunc h3(code string) error { return fault.Conflict(code, \"H3.\") }\n")
	noErrors(t, res)
	if len(diagsOf(res, "DOV400")) == 0 || len(diagsOf(res, "DOV402")) == 0 {
		t.Fatalf("diagnostics: %v", res.Diagnostics)
	}
	known := map[string]bool{}
	for _, e := range res.Manifest.Errors {
		known[e.Code] = true
	}
	check := func(where string, codes []string) {
		t.Helper()
		for _, c := range codes {
			if !known[c] {
				t.Errorf("%s lists %q, which is not in the catalog", where, c)
			}
		}
		if !slices.Contains(codes, "note_good") {
			t.Errorf("%s errors: %v", where, codes)
		}
	}
	check("notes.get", noteErrors(t, res))
	for _, uc := range res.Manifest.UseCases {
		check("use case "+uc.ID, uc.Errors)
	}
}

// TestHelperThroughInterface: a call of an error helper through a method of
// an interface or of a type parameter names the codes of the helper, as a
// static call does. A helper called only through a function value is still
// reported, with a message that says why.
func TestHelperThroughInterface(t *testing.T) {
	t.Parallel()
	const maker = `
type errMaker interface{ make(code string) error }

type maker struct{}

func (maker) make(code string) error { return fault.Conflict(code, "B2.") }
`
	for name, c := range map[string]struct{ sw, extra, code string }{
		"interface":      {sw: "case 3:\n\t\tvar e errMaker = maker{}\n\t\treturn nil, e.make(\"note_b2\")", extra: maker, code: "note_b2"},
		"type parameter": {sw: `case 3: return nil, viaParam(maker{})`, extra: maker + "\nfunc viaParam[M errMaker](m M) error { return m.make(\"note_tp\") }\n", code: "note_tp"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := cycleRun(t, "", c.sw, c.extra)
			clean(t, res, "DOV402", "DOV403")
			if got := noteErrors(t, res); !slices.Contains(got, c.code) {
				t.Errorf("notes.get errors: %v", got)
			}
			catalogHas(t, res, c.code, "conflict", "B2.")
		})
	}
	t.Run("function value", func(t *testing.T) {
		t.Parallel()
		res := cycleRun(t, "", "case 3:\n\t\tg := h9\n\t\treturn nil, g(\"note_h9\")", "\nfunc h9(code string) error { return fault.Conflict(code, \"H9.\") }\n")
		want := "the code of this error is a parameter of h9, and the analyzer follows no call of it, so no endpoint documents it"
		if got := messagesOf(res, "DOV402"); !slices.Equal(got, []string{want}) {
			t.Errorf("DOV402: %v, want %q", got, want)
		}
	})
}

// TestTypedCodeHelper: a helper whose code parameter has a string type of
// the application, converted with string(code), documents the codes of its
// calls, with an untyped or a typed constant, through another helper and
// with a typed message parameter.
func TestTypedCodeHelper(t *testing.T) {
	t.Parallel()
	const typed = `
// Code is an error code.
type Code string

// NoteTyped is a typed code.
const NoteTyped Code = "note_typed"

func h4(code Code) error { return fault.Conflict(string(code), "H4.") }

func lockedOf(c Code) error { return h4(c) }

// Msg is a message.
type Msg string

func withMsg(code Code, msg Msg) error { return fault.Invalid(string(code), string(msg)) }
`
	res := cycleRun(t, "", `case 3: return nil, h4("note_h4")
	case 4: return nil, h4(NoteTyped)
	case 5: return nil, lockedOf("note_chain")
	case 6: return nil, withMsg("note_msg", "Typed.")`, typed)
	clean(t, res, "DOV402")
	if got := noteErrors(t, res); !hasAll(got, "note_h4", "note_typed", "note_chain", "note_msg") {
		t.Errorf("notes.get errors: %v", got)
	}
	catalogHas(t, res, "note_typed", "conflict", "H4.")
	catalogHas(t, res, "note_msg", "invalid", "Typed.")
}

// withField adds a field of type error to the Store of the base
// application, set to value by NewStore, and makes Find return ret when the
// note does not exist.
func withField(t *testing.T, value, ret string) testmod.Files {
	t.Helper()
	f := testmod.Base()
	f[domain] += sizeErrors
	f.Replace(t, memory, "\t\"context\"\n", "\t\"context\"\n\t\"errors\"\n")
	f.Replace(t, memory, "type Store struct {\n\tnotes map[int64]domain.Note\n}", "type Store struct {\n\tnotes    map[int64]domain.Note\n\tnotFound error\n\tlastErr  error\n}\n\nvar _ = errors.Is")
	f.Replace(t, memory, "return &Store{notes: map[int64]domain.Note{1: {ID: 1, Text: \"hello\"}}}", "return &Store{notes: map[int64]domain.Note{1: {ID: 1, Text: \"hello\"}}, notFound: "+value+"}")
	f.Replace(t, memory, "\t\treturn nil, domain.ErrNoteNotFound", ret)
	return f
}

// TestStoredErrors: a declared error kept in a field or a package-level
// variable whose type holds errors counts for every read of the field or the
// variable, as the functions of a table do. A comparison with it, its Error
// method, a loop that only compares its values, the key of a map and a value
// that comes from a variable add nothing.
func TestStoredErrors(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		value, ret, extra string
		want, not         []string
	}{
		"field returned":       {value: "domain.ErrTooBig", ret: "\t\treturn nil, s.notFound", want: []string{"too_big"}},
		"field wrapped":        {value: "domain.ErrTooBig.WithDetail(\"x\")", ret: "\t\treturn nil, fmt.Errorf(\"find: %w\", s.notFound)", want: []string{"too_big"}},
		"field compared":       {value: "domain.ErrTooBig", ret: "\t\tif errors.Is(ctx.Err(), s.notFound) || ctx.Err() == s.notFound {\n\t\t\treturn nil, ctx.Err()\n\t\t}\n\t\treturn nil, domain.ErrNoteNotFound", not: []string{"too_big"}},
		"field message":        {value: "domain.ErrTooBig", ret: "\t\treturn nil, errors.New(s.notFound.Error())", not: []string{"too_big"}},
		"field from a value":   {value: "nil", ret: "\t\ts.lastErr = ctx.Err()\n\t\treturn nil, s.lastErr", not: []string{"too_big"}},
		"field of a field":     {value: "domain.ErrTooBig", ret: "\t\ts.lastErr = s.notFound\n\t\treturn nil, s.lastErr", want: []string{"too_big"}},
		"assigned in a method": {value: "nil", ret: "\t\treturn nil, s.notFound", extra: "\nfunc (s *Store) Reset() { s.notFound = domain.ErrTooSmall }\n", want: []string{"too_small"}, not: []string{"too_big"}},
		"table":                {value: "nil", ret: "\t\treturn nil, byID[id]", extra: "\nvar byID = map[int64]error{1: domain.ErrTooBig}\n", want: []string{"too_big"}},
		"key of a table":       {value: "nil", ret: "\t\treturn nil, errors.New(names[domain.ErrNoteNotFound])", extra: "\nvar names = map[error]string{domain.ErrTooBig: \"big\"}\n", not: []string{"too_big"}},
		"list in a loop":       {value: "nil", ret: "\t\tfor _, e := range all {\n\t\t\tif errors.Is(ctx.Err(), e) {\n\t\t\t\treturn nil, e\n\t\t\t}\n\t\t}\n\t\treturn nil, domain.ErrNoteNotFound", extra: "\nvar all = []error{domain.ErrTooBig}\n", want: []string{"too_big"}},
		"list only compared":   {value: "nil", ret: "\t\tfor _, e := range all {\n\t\t\tif errors.Is(ctx.Err(), e) {\n\t\t\t\treturn nil, ctx.Err()\n\t\t\t}\n\t\t}\n\t\treturn nil, domain.ErrNoteNotFound", extra: "\nvar all = []error{domain.ErrTooBig}\n", not: []string{"too_big"}},
		"set by init":          {value: "nil", ret: "\t\treturn nil, current", extra: "\nvar current error\n\nfunc init() { current = domain.ErrTooSmall }\n", want: []string{"too_small"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := withField(t, c.value, c.ret)
			f.Replace(t, memory, "\t\"errors\"\n", "\t\"errors\"\n\t\"fmt\"\n")
			f[memory] += "\nvar _ = fmt.Errorf\n" + c.extra
			res := run(t, f)
			clean(t, res, "DOV403")
			got := noteErrors(t, res)
			for _, code := range c.want {
				if !slices.Contains(got, code) {
					t.Errorf("notes.get errors: %v, want %s", got, code)
				}
			}
			for _, code := range c.not {
				if slices.Contains(got, code) {
					t.Errorf("notes.get errors: %v, without %s", got, code)
				}
			}
			for _, d := range diagsOf(res, "DOV404") {
				for _, code := range c.want {
					if strings.Contains(d.Message, `"`+code+`"`) {
						t.Errorf("DOV404: %s", d)
					}
				}
			}
		})
	}
}

// TestStoredErrorInHandler: a field of the handler set by its constructor
// is followed in the inbound layer too, and the use cases that do not read
// it do not list it.
func TestStoredErrorInHandler(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f[domain] += sizeErrors
	f.Replace(t, rest, "type NoteHandler struct {\n\tnotes ports.Notes\n}", "type NoteHandler struct {\n\tnotes ports.Notes\n\ttooBig error\n}")
	f.Replace(t, rest, "return &NoteHandler{notes: notes}", "return &NoteHandler{notes: notes, tooBig: domain.ErrTooBig}")
	f.Replace(t, rest, "\t\"example.com/notes/internal/ports\"\n", "\t\"example.com/notes/internal/domain\"\n\t\"example.com/notes/internal/ports\"\n")
	f.Replace(t, rest, "\tn, err := h.notes.Note(ctx, in.ID)", "\tif in.ID > 100 {\n\t\treturn Note{}, h.tooBig\n\t}\n\tn, err := h.notes.Note(ctx, in.ID)")
	res := run(t, f)
	clean(t, res, "DOV403", "DOV404")
	if got := noteErrors(t, res); !slices.Contains(got, "too_big") {
		t.Errorf("notes.get errors: %v", got)
	}
	for _, uc := range res.Manifest.UseCases {
		if slices.Contains(uc.Errors, "too_big") {
			t.Errorf("use case %s errors: %v", uc.ID, uc.Errors)
		}
	}
}

// TestStoredErrorChainStress: a long chain of fields, each set from the one
// before it, with a read of each field, documents the error of the first
// field at every read, and the work stays bounded.
func TestStoredErrorChainStress(t *testing.T) {
	t.Parallel()
	const size = 300
	var fields, sets, reads strings.Builder
	for i := range size {
		fmt.Fprintf(&fields, "\te%d error\n", i)
		if i > 0 {
			fmt.Fprintf(&sets, "\ts.e%d = s.e%d\n", i, i-1)
		}
		fmt.Fprintf(&reads, "\tcase %d:\n\t\treturn nil, s.e%d\n", i+10, i)
	}
	f := testmod.Base()
	f[domain] += sizeErrors
	f.Replace(t, memory, "type Store struct {\n\tnotes map[int64]domain.Note\n}", "type Store struct {\n\tnotes map[int64]domain.Note\n"+fields.String()+"}\n\n// Chain sets the fields.\nfunc (s *Store) Chain() {\n\ts.e0 = domain.ErrTooBig\n"+sets.String()+"}")
	f.Replace(t, memory, "\tn, ok := s.notes[id]", "\tswitch id {\n"+reads.String()+"\t}\n\tn, ok := s.notes[id]")
	start := time.Now()
	res := run(t, f)
	if d := time.Since(start); d > time.Minute {
		t.Errorf("the analysis took %v", d)
	}
	clean(t, res, "DOV403", "DOV404")
	if got := noteErrors(t, res); !slices.Contains(got, "too_big") || slices.Contains(got, "too_small") {
		t.Errorf("notes.get errors: %v", got)
	}
}
