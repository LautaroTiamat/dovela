package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The tests of the codes that endpoints, use cases and the catalog list.

// withAppImports is withChecks with more imports in the file of the use case.
func withAppImports(t *testing.T, imports, before, extra string) testmod.Files {
	t.Helper()
	f := withChecks(t, before, extra)
	f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n"+imports)
	return f
}

// TestIdempotencyCodeInline: with http.idempotency, an error created inside
// a function with one of the codes of the Idempotency-Key gets the DOV401 of
// Dovela's own codes at the place that names the code, and the catalog has
// the code once. Without the field, the code is the application's own.
func TestIdempotencyCodeInline(t *testing.T) {
	t.Parallel()
	const handler = `
// Add adds a note.
//
//dovela:route POST /notes
func (h *NoteHandler) Add(ctx context.Context) error { return fault.Conflict("idempotency_in_progress", "Busy.") }
`
	files := func() testmod.Files { return withRest("\t\"github.com/LautaroTiamat/dovela/fault\"\n", handler) }
	count := func(res *analyzer.Result) (n int, builtin bool) {
		for _, e := range res.Manifest.Errors {
			if e.Code == "idempotency_in_progress" {
				n++
				builtin = e.Builtin
			}
		}
		return n, builtin
	}

	res := run(t, withIdempotencyDocs(t, files()))
	noErrors(t, res)
	got := diagsOf(res, "DOV401")
	want := `error code "idempotency_in_progress" is created here, and it is one of Dovela's own`
	if len(got) != 1 || got[0].Message != want || got[0].Pos.Line == 0 || !strings.HasSuffix(got[0].Pos.Filename, "extra.go") {
		t.Errorf("DOV401: %v, want %q at its place", got, want)
	}
	for _, d := range diagsOf(res, "DOV400") {
		if strings.Contains(d.Message, "idempotency_in_progress") {
			t.Errorf("DOV400: %s", d)
		}
	}
	if n, builtin := count(res); n != 1 || !builtin {
		t.Errorf("catalog: %d entries, builtin %v", n, builtin)
	}

	// Without http.idempotency the code is not one of Dovela's: as in v1.1.1.
	res = run(t, files())
	noErrors(t, res)
	if got := diagsOf(res, "DOV401"); len(got) != 0 {
		t.Errorf("DOV401: %v", got)
	}
	if got := messagesOf(res, "DOV400"); !slices.Contains(got, `error "idempotency_in_progress" is created inside a function instead of in a package-level variable`) {
		t.Errorf("DOV400: %v", got)
	}
	if n, builtin := count(res); n != 1 || builtin {
		t.Errorf("catalog: %d entries, builtin %v", n, builtin)
	}
}

// TestWrappedVarFirstW: a variable that wraps errors with fmt.Errorf stands
// for the argument of the first %w, which errors.As finds first.
func TestWrappedVarFirstW(t *testing.T) {
	t.Parallel()
	for format, c := range map[string]struct {
		args string
		want string
	}{
		"%v: %w":        {"domain.ErrTooSmall, domain.ErrTooBig", "too_big"},
		"%w: %v":        {"domain.ErrTooSmall, domain.ErrTooBig", "too_small"},
		"%[2]w %[1]v":   {"domain.ErrTooSmall, domain.ErrTooBig", "too_big"},
		"100%%: %v, %w": {"domain.ErrTooSmall, domain.ErrTooBig", "too_big"},
		"%*v %w":        {"3, domain.ErrTooSmall, domain.ErrTooBig", "too_big"},
	} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			f := withAppImports(t, "\t\"fmt\"\n", "\tif id == 3 {\n\t\treturn nil, errW\n\t}",
				"\nvar errW = fmt.Errorf(\""+format+"\", "+c.args+")\n")
			res := run(t, f)
			noErrors(t, res)
			other := "too_small"
			if c.want == other {
				other = "too_big"
			}
			if got := noteErrors(t, res); !slices.Contains(got, c.want) || slices.Contains(got, other) {
				t.Errorf("notes.get errors: %v, want %s and not %s", got, c.want, other)
			}
		})
	}
}

// TestAliasStoredAgain: a variable declared as another error and assigned
// again elsewhere is a container of errors: the endpoints that return it
// document every error stored in it.
func TestAliasStoredAgain(t *testing.T) {
	t.Parallel()
	res := run(t, withChecks(t, "\tif id == 3 {\n\t\treturn nil, cur\n\t}",
		"\nvar cur error = domain.ErrTooSmall\n\nfunc init() { cur = domain.ErrTooBig }\n"))
	clean(t, res, "DOV404")
	if got := noteErrors(t, res); !hasAll(got, "too_small", "too_big") {
		t.Errorf("notes.get errors: %v", got)
	}
	// Without another store, the variable stands for the error.
	res = run(t, withChecks(t, "\tif id == 3 {\n\t\treturn nil, cur\n\t}", "\nvar cur error = domain.ErrTooSmall\n"))
	clean(t, res, "DOV403")
	if got := noteErrors(t, res); !slices.Contains(got, "too_small") || slices.Contains(got, "too_big") {
		t.Errorf("notes.get errors: %v", got)
	}
}

// TestComparedIndexReturned: a branch that returns the error it compared
// with an element of a table of errors returns that error, as with a field.
func TestComparedIndexReturned(t *testing.T) {
	t.Parallel()
	res := run(t, withAppImports(t, "\t\"errors\"\n", "\tif err := ctx.Err(); errors.Is(err, tb[1]) {\n\t\treturn nil, err\n\t}",
		"\nvar tb = []error{domain.ErrTooSmall, domain.ErrTooBig}\n"))
	noErrors(t, res)
	if got := noteErrors(t, res); !slices.Contains(got, "too_big") {
		t.Errorf("notes.get errors: %v", got)
	}
}

// TestErrorsAsTargetField: the field that errors.As fills is not read, so
// the error stored in it is not documented.
func TestErrorsAsTargetField(t *testing.T) {
	t.Parallel()
	res := run(t, withAppImports(t, "\t\"errors\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n",
		"\tif errors.As(ctx.Err(), &tg.fe) {\n\t\treturn nil, ctx.Err()\n\t}",
		"\ntype target struct{ fe *fault.Error }\n\nvar tg = target{fe: domain.ErrTooBig}\n"))
	noErrors(t, res)
	if got := noteErrors(t, res); slices.Contains(got, "too_big") {
		t.Errorf("notes.get errors: %v", got)
	}
}

// TestListedCodesInCatalog: a code of Dovela that the catalog leaves out,
// as too_many_streams in an application without event streams, is listed by
// no endpoint, use case or port; one that it keeps is still listed.
func TestListedCodesInCatalog(t *testing.T) {
	t.Parallel()
	res := cycleRun(t, "", `case 3: return nil, fault.Conflict("too_many_streams", "Busy.")
	case 4: return nil, fault.Invalid("invalid_input", "Mine.")`, "")
	noErrors(t, res)
	inCatalog := slices.ContainsFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == "too_many_streams" })
	if inCatalog {
		t.Fatal("too_many_streams is in the catalog")
	}
	got := noteErrors(t, res)
	if slices.Contains(got, "too_many_streams") || !slices.Contains(got, "invalid_input") {
		t.Errorf("notes.get errors: %v", got)
	}
	check := func(where string, codes []string) {
		t.Helper()
		if slices.Contains(codes, "too_many_streams") {
			t.Errorf("%s lists too_many_streams", where)
		}
	}
	for _, ep := range res.Manifest.Endpoints {
		for _, s := range ep.Flow {
			check("a step of "+ep.ID, s.Errors)
		}
	}
	for _, uc := range res.Manifest.UseCases {
		check("use case "+uc.ID, uc.Errors)
		for _, s := range uc.Steps {
			check("a step of "+uc.ID, s.Errors)
		}
	}
	for _, p := range res.Manifest.Ports {
		for _, m := range p.Methods {
			check("port method "+p.Name+"."+m.Name, m.Errors)
		}
	}
}

// TestLooseKindWithoutCycle: a helper that creates the error with a
// constant kind on one path, and with its kind parameter on another,
// documents a call whose kind is not a constant with the constant kind, and
// DOV402 does not speak of a cycle.
func TestLooseKindWithoutCycle(t *testing.T) {
	t.Parallel()
	res := cycleRun(t, "", "\tcase 3:\n\t\tk := fault.KindNotFound\n\t\tif ctx == nil {\n\t\t\tk = fault.KindInvalid\n\t\t}\n\t\treturn nil, fail(k, \"note_fk\")", `
func fail(kind fault.Kind, code string) error {
	if kind == 0 {
		return fault.Conflict(code, "C.")
	}
	return fault.New(kind, code, "F.")
}
`)
	noErrors(t, res)
	want := `the kind of error "note_fk" is not a constant, so endpoints document it only with the kind conflict that the helper also creates it with`
	if got := messagesOf(res, "DOV402"); !slices.Equal(got, []string{want}) {
		t.Errorf("DOV402: %v, want %q", got, want)
	}
	if got := noteErrors(t, res); !slices.Contains(got, "note_fk") {
		t.Errorf("notes.get errors: %v", got)
	}
}
