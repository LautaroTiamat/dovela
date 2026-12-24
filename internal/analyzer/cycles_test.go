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

// The tests of error helpers that call each other in a cycle: a kind or a
// message that a call inside the cycle sets is followed back to the helpers
// of the cycle before that call.

// cycleRun runs the base application, whose use case returns the cases of
// sw in a switch on the ID, with extra added to the use case file and dom to
// the domain.
func cycleRun(t *testing.T, dom, sw, extra string) *analyzer.Result {
	t.Helper()
	f := testmod.Base()
	f[domain] += dom
	f.Replace(t, app, "\t\"context\"\n", "\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tswitch id {\n"+sw+"\n\t}\n\treturn s.store.Find(ctx, id)")
	f[app] += "\nvar _ = fault.KindConflict\n" + extra
	return run(t, f)
}

// otherKinds returns the kinds that DOV401 reports for code, beyond the one
// the catalog keeps, sorted.
func otherKinds(res *analyzer.Result, code string) []string {
	var got []string
	prefix := fmt.Sprintf("error code %q is created here with the kind ", code)
	for _, d := range diagsOf(res, "DOV401") {
		if rest, ok := strings.CutPrefix(d.Message, prefix); ok {
			kind, _, _ := strings.Cut(rest, ",")
			got = append(got, kind)
		}
	}
	slices.Sort(got)
	return got
}

// noErrors fails the test on any diagnostic of the error severity.
func noErrors(t *testing.T, res *analyzer.Result) {
	t.Helper()
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error {
			t.Errorf("unexpected error: %s", d)
		}
	}
}

// The helpers of the cycles of TestErrorHelperCycleKinds.
const (
	cycleTwo = `
func c(code string, kind fault.Kind, again bool) error {
	if again {
		return a(code)
	}
	return fault.New(kind, code, "C.")
}

func a(code string) error { return c(code, fault.KindConflict, false) }
`
	cycleThree = `
func c3(code string, kind fault.Kind, n int) error {
	if n > 0 {
		return b3(code, n-1)
	}
	return fault.New(kind, code, "C3.")
}

func a3(code string, kind fault.Kind, n int) error { return c3(code, kind, n) }

func b3(code string, n int) error { return a3(code, fault.KindConflict, n) }
`
)

// TestErrorHelperCycleKinds: a call of a helper of a cycle documents its
// code with the kind of its arguments, which the catalog keeps, and reports
// each kind that a call further along the cycle sets (DOV401), through
// cycles of two and three functions, from a caller outside the cycle, and
// with the kind parameters swapped. A kind passed on unchanged adds nothing,
// and neither does a call of a recursive helper to itself.
func TestErrorHelperCycleKinds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, sw, extra string
		code, kind      string   // the code and the kind the catalog keeps
		others          []string // the kinds reported with DOV401
	}{
		{
			name: "two functions", extra: cycleTwo,
			sw:   `case 3: return nil, c("note_c", fault.KindNotFound, id > 9)`,
			code: "note_c", kind: "not_found", others: []string{"conflict"},
		},
		{
			name: "outside the cycle of two", extra: cycleTwo,
			sw:   `case 3: return nil, a("note_a")`,
			code: "note_a", kind: "conflict",
		},
		{
			name: "three functions", extra: cycleThree,
			sw:   `case 3: return nil, c3("note_c3", fault.KindNotFound, 1)`,
			code: "note_c3", kind: "not_found", others: []string{"conflict"},
		},
		{
			name: "middle of three functions", extra: cycleThree,
			sw:   `case 3: return nil, a3("note_a3", fault.KindInvalid, 1)`,
			code: "note_a3", kind: "invalid", others: []string{"conflict"},
		},
		{
			name: "function that sets the kind", extra: cycleThree,
			sw:   `case 3: return nil, b3("note_b3", 1)`,
			code: "note_b3", kind: "conflict",
		},
		{
			name: "caller outside the cycle", extra: cycleThree + "\nfunc w3(code string) error { return c3(code, fault.KindUnavailable, 2) }\n",
			sw:   `case 3: return nil, w3("note_w3")`,
			code: "note_w3", kind: "unavailable", others: []string{"conflict"},
		},
		{
			name: "swapped kinds",
			sw:   `case 3: return nil, pk("note_pk", fault.KindNotFound, fault.KindConflict, true)`,
			extra: `
func pk(code string, k1, k2 fault.Kind, again bool) error {
	if again {
		return pq(code, k2, k1)
	}
	return fault.New(k1, code, "PK.")
}

func pq(code string, k1, k2 fault.Kind) error { return pk(code, k1, k2, false) }
`,
			code: "note_pk", kind: "not_found", others: []string{"conflict"},
		},
		{
			name: "many kinds",
			sw:   `case 3: return nil, mk("note_mk", fault.KindInvalid, 0)`,
			extra: `
func mk(code string, kind fault.Kind, n int) error {
	switch n {
	case 1:
		return mk1(code)
	case 2:
		return mk2(code)
	case 3:
		return mk3(code, fault.KindTooLarge)
	}
	return fault.New(kind, code, "MK.")
}

func mk1(code string) error { return mk(code, fault.KindConflict, 0) }

func mk2(code string) error { return mk(code, fault.KindNotFound, 0) }

func mk3(code string, kind fault.Kind) error { return mk(code, kind, 0) }
`,
			code: "note_mk", kind: "invalid", others: []string{"conflict", "not_found", "too_large"},
		},
		{
			name: "default through another function",
			sw:   `case 3: return nil, md("note_md", fault.KindNotFound)`,
			extra: `
func md(code string, kind fault.Kind) error {
	if kind == 0 {
		return mdDefault(code)
	}
	return fault.New(kind, code, "MD.")
}

func mdDefault(code string) error { return md(code, fault.KindConflict) }
`,
			code: "note_md", kind: "not_found", others: []string{"conflict"},
		},
		{
			name: "kind passed on unchanged",
			sw:   `case 3: return nil, pc("note_pc", fault.KindNotFound, true)`,
			extra: `
func pc(code string, kind fault.Kind, again bool) error {
	if again {
		return pa(code, kind)
	}
	return fault.New(kind, code, "PC.")
}

func pa(code string, kind fault.Kind) error { return pc(code, kind, false) }
`,
			code: "note_pc", kind: "not_found",
		},
		{
			name: "same kind",
			sw:   `case 3: return nil, sk("note_sk", fault.KindConflict, true)`,
			extra: `
func sk(code string, kind fault.Kind, again bool) error {
	if again {
		return sa(code)
	}
	return fault.New(kind, code, "SK.")
}

func sa(code string) error { return sk(code, fault.KindConflict, false) }
`,
			code: "note_sk", kind: "conflict",
		},
		{
			name: "call of the helper to itself",
			sw:   `case 3: return nil, sm("note_sm", fault.KindInvalid, 1)`,
			extra: `
func sm(code string, kind fault.Kind, n int) error {
	if kind == 0 {
		return sm(code, fault.KindConflict, n)
	}
	if n > 0 {
		return so(code)
	}
	return fault.New(kind, code, "SM.")
}

func so(code string) error { return sm(code, fault.KindNotFound, 0) }
`,
			code: "note_sm", kind: "invalid", others: []string{"not_found"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := cycleRun(t, "", tt.sw, tt.extra)
			clean(t, res, "DOV402", "DOV403", "DOV404")
			if got := noteErrors(t, res); !slices.Contains(got, tt.code) {
				t.Errorf("notes.get errors: %v", got)
			}
			i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == tt.code })
			if i < 0 || res.Manifest.Errors[i].Kind != tt.kind || res.Manifest.Errors[i].Var != "" {
				t.Fatalf("%s: want the kind %s: %+v", tt.code, tt.kind, res.Manifest.Errors)
			}
			if got := otherKinds(res, tt.code); !slices.Equal(got, tt.others) {
				t.Errorf("DOV401 kinds of %s: %v, want %v", tt.code, got, tt.others)
			}
			for _, d := range diagsOf(res, "DOV401") {
				if !strings.Contains(d.Message, fmt.Sprintf("with the kind %s at ", tt.kind)) {
					t.Errorf("DOV401 against another kind: %s", d)
				}
			}
			if got := diagsOf(res, "DOV400"); len(got) != 1 {
				t.Errorf("DOV400: %v", got)
			}
		})
	}
}

// TestErrorHelperCycleSelfCalls: a call of a helper to itself is not
// followed back, even when it moves the code to another code parameter, so
// the output is the one of v1.1.1. In a helper that also calls another
// function of a cycle, only the call of the other function adds a kind.
func TestErrorHelperCycleSelfCalls(t *testing.T) {
	t.Parallel()
	type want struct {
		kind   string   // the kind the catalog keeps
		others []string // the kinds reported with DOV401
	}
	tests := []struct {
		name, sw, extra string
		codes           map[string]want
	}{
		{
			name: "codes swapped",
			sw:   `case 3: return nil, tp("note_tp", "note_tq", fault.KindNotFound, true)`,
			extra: `
func tp(code, other string, kind fault.Kind, swap bool) error {
	if swap {
		return tp(other, code, fault.KindConflict, false)
	}
	return fault.New(kind, code, "TP.")
}
`,
			codes: map[string]want{"note_tp": {kind: "not_found"}, "note_tq": {kind: "conflict"}},
		},
		{
			name: "default code",
			sw:   `case 3: return nil, two("note_t1", "note_t2", fault.KindNotFound)`,
			extra: `
func two(code, fb string, kind fault.Kind) error {
	if kind == 0 {
		return two(fb, code, fault.KindConflict)
	}
	return fault.New(kind, code, "T.")
}
`,
			codes: map[string]want{"note_t1": {kind: "not_found"}, "note_t2": {kind: "conflict"}},
		},
		{
			name: "codes swapped in a cycle",
			sw:   `case 3: return nil, ts("note_ts", "note_tu", fault.KindNotFound, 1)`,
			extra: `
func ts(code, other string, kind fault.Kind, n int) error {
	switch n {
	case 1:
		return ts(other, code, fault.KindConflict, 0)
	case 2:
		return tw(code)
	}
	return fault.New(kind, code, "TS.")
}

func tw(code string) error { return ts(code, "note_tv", fault.KindForbidden, 0) }
`,
			codes: map[string]want{
				"note_ts": {kind: "not_found", others: []string{"forbidden"}},
				"note_tu": {kind: "conflict", others: []string{"forbidden"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := cycleRun(t, "", tt.sw, tt.extra)
			clean(t, res, "DOV402", "DOV403", "DOV404")
			for code, w := range tt.codes {
				if got := noteErrors(t, res); !slices.Contains(got, code) {
					t.Errorf("notes.get errors: %v", got)
				}
				i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == code })
				if i < 0 || res.Manifest.Errors[i].Kind != w.kind {
					t.Fatalf("%s: want the kind %s: %+v", code, w.kind, res.Manifest.Errors)
				}
				if got := otherKinds(res, code); !slices.Equal(got, w.others) {
					t.Errorf("DOV401 kinds of %s: %v, want %v", code, got, w.others)
				}
			}
		})
	}
}

// TestErrorHelperInvalidCodeOnce: a package-level variable set by a helper
// with an invalid code is reported once, also when another helper of the
// function reaches the variable, in a cycle or in a chain.
func TestErrorHelperInvalidCodeOnce(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, dom string }{
		{name: "cycle", dom: `
func vc(code string, kind fault.Kind, again bool) *fault.Error {
	if again {
		return va(code)
	}
	return fault.New(kind, code, "VC.")
}

func va(code string) *fault.Error { return vc(code, fault.KindConflict, false) }

// ErrBad is returned for bad notes.
var ErrBad = vc("note-Bad", fault.KindNotFound, false)
`},
		{name: "chain", dom: `
func cf(code, msg string) *fault.Error { return fault.Conflict(code, msg) }

func lk(code string, again bool) *fault.Error {
	if again {
		return cf(code, "Locked.")
	}
	return fault.Conflict(code, "Lk.")
}

// ErrBad is returned for bad notes.
var ErrBad = lk("note-Bad", false)
`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := cycleRun(t, tt.dom, `case 3: return nil, domain.ErrBad`, "")
			clean(t, res, "DOV401", "DOV402", "DOV403", "DOV404")
			got := diagsOf(res, "DOV400")
			if len(got) != 1 || got[0].Message != `invalid error code "note-Bad"` {
				t.Errorf("DOV400: %v", got)
			}
		})
	}
}

// TestErrorHelperCycleMessages: a call that passes a message that is not a
// constant to a helper of a cycle documents the constant message that a call
// further along the cycle sets with the same kind, and a constant message of
// the call is kept. A message that the cycle sets with another kind is not
// documented for the kind of the call.
func TestErrorHelperCycleMessages(t *testing.T) {
	t.Parallel()
	res := cycleRun(t, "", `case 3: return nil, cm("note_given", "Given.", id > 9)
case 4: return nil, cm("note_dyn", dynamic, id > 9)
case 5: return nil, am("note_am")
case 6: return nil, mc("note_mc", fault.KindNotFound, dynamic, id > 9)`, `
var dynamic = "Dynamic."

func mc(code string, kind fault.Kind, msg string, again bool) error {
	if again {
		return ma(code)
	}
	return fault.New(kind, code, msg)
}

func ma(code string) error { return mc(code, fault.KindConflict, "Locked.", false) }

func cm(code, msg string, again bool) error {
	if again {
		return am(code)
	}
	return fault.Conflict(code, msg)
}

func am(code string) error { return cm(code, "Locked.", false) }
`)
	clean(t, res, "DOV402", "DOV403", "DOV404")
	if got := noteErrors(t, res); !hasAll(got, "note_given", "note_dyn", "note_am", "note_mc") {
		t.Errorf("notes.get errors: %v", got)
	}
	catalogHas(t, res, "note_given", "conflict", "Given.")
	catalogHas(t, res, "note_dyn", "conflict", "Locked.")
	catalogHas(t, res, "note_am", "conflict", "Locked.")
	catalogHas(t, res, "note_mc", "not_found", "")
	if got := otherKinds(res, "note_mc"); !slices.Equal(got, []string{"conflict"}) {
		t.Errorf("DOV401 kinds of note_mc: %v", got)
	}
	if got := diagsOf(res, "DOV401"); len(got) != 1 {
		t.Errorf("DOV401: %v", got)
	}
}

// TestErrorHelperCycleDeclarations: a package-level variable set by a helper
// of a cycle declares the error it declares in v1.1.1, with the same kind and
// message, even when its message is not a constant. A kind that a call
// further along the cycle sets is reported against the declaration (DOV401),
// and a message is not.
func TestErrorHelperCycleDeclarations(t *testing.T) {
	t.Parallel()
	res := cycleRun(t, `
func c3(code string, kind fault.Kind, n int) *fault.Error {
	if n > 0 {
		return b3(code, n-1)
	}
	return fault.New(kind, code, "C3.")
}

func a3(code string, kind fault.Kind, n int) *fault.Error { return c3(code, kind, n) }

func b3(code string, n int) *fault.Error { return a3(code, fault.KindConflict, n) }

func w3(code string) *fault.Error { return c3(code, fault.KindUnavailable, 2) }

// ErrA3 is returned for a3 notes.
var ErrA3 = a3("note_a3", fault.KindNotFound, 0)

// ErrB3 is returned for b3 notes.
var ErrB3 = b3("note_b3", 0)

// ErrW3 is returned for w3 notes.
var ErrW3 = w3("note_w3")

func vm(code, msg string, again bool) *fault.Error {
	if again {
		return vn(code)
	}
	return fault.Conflict(code, msg)
}

func vn(code string) *fault.Error { return vm(code, "VN.", false) }

// ErrVM is returned for vm notes.
var ErrVM = vm("note_vm", "VM.", false)

var dynamic = "Dynamic."

// ErrVD is returned for vd notes.
var ErrVD = vm("note_vd", dynamic, false)
`, `case 3: return nil, domain.ErrA3
case 4: return nil, domain.ErrB3
case 5: return nil, domain.ErrW3
case 6: return nil, domain.ErrVM
case 7: return nil, domain.ErrVD`, "")
	clean(t, res, "DOV400", "DOV402", "DOV403", "DOV404")
	if got := noteErrors(t, res); !hasAll(got, "note_a3", "note_b3", "note_w3", "note_vm", "note_vd") {
		t.Errorf("notes.get errors: %v", got)
	}
	for _, want := range []model.ErrorDef{
		{Code: "note_a3", Kind: "not_found", Message: "C3.", Var: "domain.ErrA3"},
		{Code: "note_b3", Kind: "conflict", Message: "C3.", Var: "domain.ErrB3"},
		{Code: "note_w3", Kind: "unavailable", Message: "C3.", Var: "domain.ErrW3"},
		{Code: "note_vm", Kind: "conflict", Message: "VM.", Var: "domain.ErrVM"},
		{Code: "note_vd", Kind: "conflict", Message: "", Var: "domain.ErrVD"},
	} {
		i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == want.Code })
		if i < 0 {
			t.Errorf("%s is not in the catalog", want.Code)
			continue
		}
		if e := res.Manifest.Errors[i]; e.Kind != want.Kind || e.Message != want.Message || e.Var != want.Var {
			t.Errorf("%s: %+v, want %+v", want.Code, e, want)
		}
	}
	var got []string
	for _, d := range diagsOf(res, "DOV401") {
		got = append(got, d.Message)
	}
	slices.Sort(got)
	want := []string{
		`error code "note_a3" is created here with the kind conflict, and declared by domain.ErrA3 with the kind not_found`,
		`error code "note_w3" is created here with the kind conflict, and declared by domain.ErrW3 with the kind unavailable`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("DOV401:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestErrorHelperCycleVariables: a package-level variable that declares no
// error gets nothing new from a cycle when the helpers of v1.1.1 record no
// error at its call: no error of the catalog that no endpoint uses, and no
// DOV400, also for an invalid code. Where they record one, the kind that the
// cycle sets is reported against it (DOV401).
func TestErrorHelperCycleVariables(t *testing.T) {
	t.Parallel()
	res := cycleRun(t, `
var someKind = fault.KindConflict

func oc(code string, kind fault.Kind, again bool) *fault.Error {
	if again {
		return oa(code)
	}
	return fault.New(kind, code, "OC.")
}

func oa(code string) *fault.Error { return oc(code, fault.KindForbidden, false) }

func ow(code string) *fault.Error { return oc(code, someKind, true) }

// ErrOW is returned for ow notes.
var ErrOW = ow("note_ow")

// ErrOB is returned for ow notes with a bad code.
var ErrOB = ow("Note-OB")

func tc(code string, kind fault.Kind, n int) *fault.Error {
	if n > 1 {
		return ta(code)
	}
	if n > 0 {
		return fault.New(kind, code, "TC1.")
	}
	return fault.New(fault.KindInvalid, code, "TC2.")
}

func ta(code string) *fault.Error { return tc(code, fault.KindForbidden, 0) }

func tw(code string) *fault.Error { return tc(code, fault.KindNotFound, 1) }

// ErrTW is returned for tw notes.
var ErrTW = tw("note_tw")
`, `case 3: return nil, domain.ErrOW
case 4: return nil, domain.ErrOB
case 5: return nil, domain.ErrTW`, "")
	noErrors(t, res)
	for _, e := range res.Manifest.Errors {
		if e.Code == "note_ow" || e.Code == "Note-OB" {
			t.Errorf("unexpected error of the catalog: %+v", e)
		}
	}
	if got := noteErrors(t, res); slices.Contains(got, "note_ow") {
		t.Errorf("notes.get errors: %v", got)
	}
	want := "the kind of this error is not a constant, so no endpoint documents it"
	if got := diagsOf(res, "DOV402"); len(got) != 1 || got[0].Message != want {
		t.Errorf("DOV402: %v", got)
	}
	// The DOV400 of v1.1.1: ErrTW declares nothing, since tc creates the
	// error itself in two ways.
	var dov400 []string
	for _, d := range diagsOf(res, "DOV400") {
		dov400 = append(dov400, d.Message)
	}
	if want := []string{`error "note_tw" is created in the initializer of ErrTW instead of in a package-level variable of its own`}; !slices.Equal(dov400, want) {
		t.Errorf("DOV400: %v, want %v", dov400, want)
	}
	catalogHas(t, res, "note_tw", "not_found", "TC1.")
	if got, want := otherKinds(res, "note_tw"), []string{"forbidden", "invalid"}; !slices.Equal(got, want) {
		t.Errorf("DOV401 kinds of note_tw: %v, want %v", got, want)
	}
}

// TestErrorHelperCycleUnresolvedDeclaration: a package-level variable that
// passes a kind that is not a constant to the helper that would declare its
// error declares nothing, and gets nothing from a cycle either, as in
// v1.1.1: no error of the catalog, no DOV400, also for an invalid code, and
// only the DOV402 of the kind.
func TestErrorHelperCycleUnresolvedDeclaration(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"note_k", "Note-K"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			res := cycleRun(t, `
var someKind = fault.KindConflict

func oc(code string, kind fault.Kind, again bool) *fault.Error {
	if again {
		return oa(code)
	}
	return fault.New(kind, code, "OC.")
}

func oa(code string) *fault.Error { return oc(code, fault.KindForbidden, false) }

// ErrK is returned for k notes.
var ErrK = oc("`+code+`", someKind, true)
`, `case 3: return nil, domain.ErrK`, "")
			noErrors(t, res)
			for _, e := range res.Manifest.Errors {
				if e.Code == code {
					t.Errorf("unexpected error of the catalog: %+v", e)
				}
			}
			if got := noteErrors(t, res); slices.Contains(got, code) {
				t.Errorf("notes.get errors: %v", got)
			}
			if got := diagsOf(res, "DOV400"); len(got) != 0 {
				t.Errorf("DOV400: %v", got)
			}
			if got := diagsOf(res, "DOV401"); len(got) != 0 {
				t.Errorf("DOV401: %v", got)
			}
			if got := diagsOf(res, "DOV402"); len(got) != 1 || !strings.Contains(got[0].Message, "not a constant") {
				t.Errorf("DOV402: %v", got)
			}
		})
	}
}

// TestErrorHelperCycleDuplicateDeclaration: a package-level variable whose
// code another variable already declares declares nothing, and gets no kind
// from a cycle, as in v1.1.1. The variable that declares the code gets it.
func TestErrorHelperCycleDuplicateDeclaration(t *testing.T) {
	t.Parallel()
	res := cycleRun(t, `
func oc(code string, kind fault.Kind, again bool) *fault.Error {
	if again {
		return oa(code)
	}
	return fault.New(kind, code, "OC.")
}

func oa(code string) *fault.Error { return oc(code, fault.KindForbidden, false) }

// ErrD1 is returned for d notes.
var ErrD1 = oc("note_d", fault.KindNotFound, true)

// ErrD2 is returned for d notes too.
var ErrD2 = oc("note_d", fault.KindNotFound, true)
`, `case 3: return nil, domain.ErrD1
case 4: return nil, domain.ErrD2`, "")
	noErrors(t, res)
	clean(t, res, "DOV400", "DOV402")
	catalogHas(t, res, "note_d", "not_found", "OC.")
	var got []string
	for _, d := range diagsOf(res, "DOV401") {
		got = append(got, d.Message)
	}
	slices.Sort(got)
	want := []string{
		`error code "note_d" is already declared by domain.ErrD1`,
		`error code "note_d" is created here with the kind forbidden, and declared by domain.ErrD1 with the kind not_found`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("DOV401:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestErrorHelperCycleOnlyPath: a caller whose own kind is not a constant
// documents its code with the kind that a call inside the cycle sets, and
// the kind that is not a constant is still reported (DOV402), with that kind.
func TestErrorHelperCycleOnlyPath(t *testing.T) {
	t.Parallel()
	res := cycleRun(t, "", `case 3: return nil, ow("note_ow")`, `
var someKind = fault.KindConflict

func oc(code string, kind fault.Kind, again bool) error {
	if again {
		return oa(code)
	}
	return fault.New(kind, code, "OC.")
}

func oa(code string) error { return oc(code, fault.KindForbidden, false) }

func ow(code string) error { return oc(code, someKind, true) }
`)
	noErrors(t, res)
	clean(t, res, "DOV401", "DOV403", "DOV404")
	if got := noteErrors(t, res); !slices.Contains(got, "note_ow") {
		t.Errorf("notes.get errors: %v", got)
	}
	catalogHas(t, res, "note_ow", "forbidden", "OC.")
	want := "the kind of this error is not a constant, so endpoints document its codes only with the kind forbidden that a helper of its cycle sets"
	if got := diagsOf(res, "DOV402"); len(got) != 1 || got[0].Message != want {
		t.Errorf("DOV402: %v", got)
	}
}

// TestErrorHelperCycleUnreached: helpers of cycles that no function of the
// layers calls are reported as in v1.1.1, once for each group, even when a
// call inside the cycle sets another kind.
func TestErrorHelperCycleUnreached(t *testing.T) {
	t.Parallel()
	res := cycleRun(t, "", "", `
func uc(code string, kind fault.Kind, again bool) error {
	if again {
		return ua(code)
	}
	return fault.New(kind, code, "UC.")
}

func ua(code string) error { return uc(code, fault.KindConflict, false) }

func ub(code string) error { return uc(code, fault.KindForbidden, true) }

func vc(code string, kind fault.Kind, n int) error {
	if n > 0 {
		return vb(code, n-1)
	}
	return fault.New(kind, code, "VC.")
}

func va(code string, kind fault.Kind, n int) error { return vc(code, kind, n) }

func vb(code string, n int) error { return va(code, fault.KindConflict, n) }
`)
	noErrors(t, res)
	var got []string
	for _, d := range diagsOf(res, "DOV402") {
		got = append(got, d.Message)
	}
	slices.Sort(got)
	want := []string{
		"the code of this error is a parameter of ub, and the analyzer follows no call of it, so no endpoint documents it",
		"the code of this error is a parameter of vc, and the analyzer follows no call of it, so no endpoint documents it",
	}
	if !slices.Equal(got, want) {
		t.Errorf("DOV402:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := diagsOf(res, "DOV401"); len(got) != 0 {
		t.Errorf("DOV401: %v", got)
	}
}

// TestErrorHelperCycleStress: in a ring of many helpers, one of which creates
// the error, each sets constant kinds and messages or passes its own on.
// Every helper reaches every kind, and the work stays bounded.
func TestErrorHelperCycleStress(t *testing.T) {
	t.Parallel()
	kinds := []string{"Invalid", "Unauthenticated", "Forbidden", "NotFound", "Conflict", "TooLarge", "Unprocessable", "RateLimited", "Unavailable", "PreconditionFailed", "PreconditionRequired", "NotImplemented", "Internal"}
	const size = 60
	var b strings.Builder
	b.WriteString("\nvar dynamic = \"Dynamic.\"\n")
	for i := range size {
		next := fmt.Sprintf("r%d", (i+1)%size)
		fmt.Fprintf(&b, "\nfunc r%d(code, msg string, kind fault.Kind, n int) error {\n\tswitch n {\n", i)
		fmt.Fprintf(&b, "\tcase 0:\n\t\treturn %s(code, msg, kind, n-1)\n", next)
		fmt.Fprintf(&b, "\tcase 1:\n\t\treturn %s(code, \"R%d.\", fault.Kind%s, n-1)\n", next, i, kinds[i%len(kinds)])
		fmt.Fprintf(&b, "\tcase 2:\n\t\treturn %s(code, msg, fault.Kind%s, n-1)\n", next, kinds[(i+5)%len(kinds)])
		fmt.Fprintf(&b, "\tcase 3:\n\t\treturn %s(code, dynamic, kind, n-1)\n", next)
		if i == 0 {
			fmt.Fprintf(&b, "\tcase 4:\n\t\treturn fault.New(kind, code, msg)\n")
		}
		b.WriteString("\t}\n\treturn nil\n}\n")
	}
	start := time.Now()
	res := cycleRun(t, "", `case 3: return nil, r0("note_ring", dynamic, fault.KindInvalid, 4)
case 4: return nil, r30("note_far", "Far.", fault.KindInternal, 4)`, b.String())
	if d := time.Since(start); d > time.Minute {
		t.Errorf("the analysis took %v", d)
	}
	clean(t, res, "DOV402", "DOV403", "DOV404")
	if got := noteErrors(t, res); !hasAll(got, "note_ring", "note_far") {
		t.Errorf("notes.get errors: %v", got)
	}
	catalogHas(t, res, "note_ring", "invalid", "R0.")
	for _, code := range []string{"note_ring", "note_far"} {
		i := slices.IndexFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == code })
		if i < 0 {
			t.Fatalf("%s is not in the catalog", code)
		}
		got := otherKinds(res, code)
		if len(slices.Compact(slices.Clone(got))) != len(kinds)-1 || slices.Contains(got, res.Manifest.Errors[i].Kind) {
			t.Errorf("DOV401 kinds of %s: %v, besides %s", code, got, res.Manifest.Errors[i].Kind)
		}
	}
}

// TestErrorHelperCycleVariableCodes: a cycle adds nothing to a code of a
// package-level variable that declares no error when the helpers of v1.1.1
// record no error for that code, even when they record one for another code
// of the same call, and nothing to a call inside the initializer of a
// variable: no error of the catalog and no DOV400.
func TestErrorHelperCycleVariableCodes(t *testing.T) {
	t.Parallel()
	res := cycleRun(t, `
var someKind = fault.KindConflict

func pc(code string, kind fault.Kind, again bool) *fault.Error {
	if again {
		return pa(code)
	}
	return fault.New(kind, code, "PC.")
}

func pa(code string) *fault.Error { return pc(code, fault.KindForbidden, false) }

func two(code, other string, n int) *fault.Error {
	switch n {
	case 0:
		return fault.Conflict(other, "T1.")
	case 1:
		return fault.NotFound(other, "T2.")
	}
	return pc(code, someKind, true)
}

// ErrTwo is returned for two notes.
var ErrTwo = two("note_one", "note_two", 0)

// ErrBadTwo is returned for two notes with a bad code.
var ErrBadTwo = two("note_three", "Bad-Two", 0)

func pw(code string) *fault.Error { return pc(code, someKind, true) }

var errs = []error{pw("note_cs")}
`, `case 3: return nil, domain.ErrTwo
case 4: return nil, domain.ErrBadTwo`, "")
	noErrors(t, res)
	added := []string{"note_one", "note_three", "note_cs"}
	for _, e := range res.Manifest.Errors {
		if slices.Contains(added, e.Code) {
			t.Errorf("unexpected error of the catalog: %+v", e)
		}
	}
	for _, d := range diagsOf(res, "DOV400") {
		for _, code := range added {
			if strings.Contains(d.Message, `"`+code+`"`) {
				t.Errorf("unexpected DOV400: %s", d.Message)
			}
		}
	}
	if got := noteErrors(t, res); slices.ContainsFunc(got, func(c string) bool { return slices.Contains(added, c) }) {
		t.Errorf("notes.get errors: %v", got)
	}
}
