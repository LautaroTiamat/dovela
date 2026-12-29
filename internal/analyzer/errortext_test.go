package analyzer_test

import (
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// errorTextApp is the base application with what the cases of DOV706 need
// in its outbound adapter: the imports, error types of the layers, of a
// package of the module outside the layers and of another module, and a
// function marked //dovela:public.
func errorTextApp(t *testing.T) (testmod.Files, []string) {
	t.Helper()
	f := testmod.Base()
	f.Replace(t, memory, "\t\"context\"\n\n\t\"example.com/notes/internal/domain\"\n",
		"\t\"context\"\n\t\"errors\"\n\t\"fmt\"\n\t\"log\"\n\t\"log/slog\"\n\t\"strconv\"\n\t\"strings\"\n\n"+
			"\t\"example.com/notes/internal/domain\"\n\t\"example.com/notes/internal/validate\"\n\t\"example.org/driver\"\n\t\"github.com/LautaroTiamat/dovela/fault\"\n")
	f[memory] += `
var (
	_ = errors.New
	_ = fmt.Sprint
	_ = log.Printf
	_ = slog.Default
	_ = strconv.Itoa
	_ = strings.TrimSpace
	_ fault.Kind
	_ validate.Problem
	_ driver.Error
)

const archived = "The note is archived."

// lookupError is an error that the adapter writes.
type lookupError struct{ id int64 }

func (e *lookupError) Error() string { return "no note " + strconv.FormatInt(e.id, 10) }

// coded is an error with a code, of any package.
type coded interface {
	error
	Code() string
}

func describe(err error) string { return err.Error() }

// explain sends the text of a validation error, which is written for people.
//
//dovela:public the validation library writes its messages for the client
func explain(err error) *fault.Error {
	return domain.ErrNoteNotFound.WithDetail(err.Error())
}
`
	f[domain] += `
// RuleError is a broken rule of the domain.
type RuleError struct {
	// Rule names the rule.
	Rule string
}

// Error describes the broken rule.
func (e *RuleError) Error() string { return "the rule " + e.Rule + " is broken" }
`
	f["internal/validate/validate.go"] = `// Package validate checks notes. It is in no layer.
package validate

// Problem is a problem with a note.
type Problem struct{ Field string }

// Error describes the problem.
func (p *Problem) Error() string { return p.Field + " is not valid" }
`
	f["third_party/driver/go.mod"] = "module example.org/driver\n\ngo 1.26.0\n"
	f["third_party/driver/driver.go"] = `// Package driver is a test stub of a database driver.
package driver

// Error is an error of the driver.
type Error struct{ Query string }

// Error describes the failure.
func (e *Error) Error() string { return "driver: " + e.Query }
`
	// Code that the analyzer does not read: a test file and the generated
	// package.
	f["internal/memory/store_test.go"] = "package memory\n\nimport (\n\t\"example.com/notes/internal/domain\"\n\t\"github.com/LautaroTiamat/dovela/fault\"\n)\n\n" +
		"func detail(err error) *fault.Error { return domain.ErrNoteNotFound.WithDetail(err.Error()) }\n"
	f["internal/dovelagen/extra.go"] = "package dovelagen\n\nimport \"github.com/LautaroTiamat/dovela/fault\"\n\n" +
		"func detail(e *fault.Error, err error) *fault.Error { return e.WithDetail(err.Error()) }\n"
	return f, []string{"require example.org/driver v1.0.0", "replace example.org/driver => ./third_party/driver"}
}

const errorTextParams = "ctx context.Context, err error, id int64, name string, fe *fault.Error, re *domain.RuleError, le *lookupError, pe *validate.Problem, de *driver.Error, ce coded"

// TestErrorText: the text of an error that is not a fault error, sent in
// the detail, a field message, an extension or the message of a fault error,
// is reported at the value (DOV706). The text that the application writes,
// the cause kept with Wrap and the text that only reaches a log are not.
func TestErrorText(t *testing.T) {
	t.Parallel()
	const e = "domain.ErrNoteNotFound"
	cases := []stmtCase{
		// Reported.
		{"detail", `_ = ` + e + `.WithDetail(err.Error())`, 1, "through WithDetail,", "//dovela:public"},
		{"concatenated", `_ = ` + e + `.WithDetail("bad: " + err.Error())`, 1, "through WithDetail,", ""},
		{"formatted", `_ = ` + e + `.WithDetail(fmt.Sprintf("%v", err))`, 1, "", ""},
		{"formatted with %s", `_ = ` + e + `.WithDetail(fmt.Sprintf("find %d: %s", id, err))`, 1, "", ""},
		{"formatted text", `_ = ` + e + `.WithDetail(fmt.Sprintf("%q", err.Error()))`, 1, "", ""},
		{"Sprint", `_ = ` + e + `.WithDetail(fmt.Sprint(err))`, 1, "", ""},
		{"Sprintln", `_ = ` + e + `.WithDetail(fmt.Sprintln("find:", err))`, 1, "", ""},
		{"local variable", "detail := err.Error()\n\t_ = " + e + ".WithDetail(detail)", 1, "", ""},
		{"appended to a variable", "msg := \"find failed\"\n\tmsg += \": \" + err.Error()\n\t_ = " + e + ".WithDetail(msg)", 1, "", ""},
		{"assigned in a branch", "msg := \"find failed\"\n\tif id > 0 {\n\t\tmsg = err.Error()\n\t}\n\t_ = " + e + ".WithDetail(msg)", 1, "", ""},
		{"four variables", "a := err.Error()\n\tb := a\n\tc := b\n\td := c\n\t_ = " + e + ".WithDetail(d)", 1, "", ""},
		{"extension", `_ = ` + e + `.WithExtension("cause", err.Error())`, 1, "through WithExtension,", ""},
		{"field", `_ = ` + e + `.WithField("isbn", err.Error())`, 1, "through WithField,", ""},
		{"field error", `_ = fault.FieldError{Field: "isbn", Message: err.Error()}`, 1, "through FieldError.Message,", ""},
		{"field error by position", `_ = fault.FieldError{"isbn", "format", err.Error()}`, 1, "through FieldError.Message,", ""},
		{"pointer to a field error", `_ = &fault.FieldError{Message: "isbn: " + err.Error()}`, 1, "through FieldError.Message,", ""},
		{"list of field errors", `_ = ` + e + `.WithFieldErrors([]fault.FieldError{{Field: "isbn", Message: err.Error()}}...)`, 1, "through FieldError.Message,", ""},
		{"constructor", `_ = fault.Invalid("bad_note", err.Error())`, 1, "through the message of fault.Invalid,", ""},
		{"fault.New", `_ = fault.New(fault.KindConflict, "note_conflict", "conflict: "+err.Error())`, 1, "through the message of fault.New,", ""},
		{"strings function", `_ = ` + e + `.WithDetail(strings.TrimSpace(err.Error()))`, 1, "", ""},
		{"strings function with more arguments", `_ = ` + e + `.WithDetail(strings.ReplaceAll(err.Error(), "\n", " "))`, 1, "", ""},
		{"parentheses and a conversion", `_ = ` + e + `.WithDetail(string((err.Error())))`, 1, "", ""},
		{"unwrapped", `_ = ` + e + `.WithDetail(errors.Unwrap(err).Error())`, 1, "", ""},
		{"type of another module", `_ = ` + e + `.WithDetail(de.Error())`, 1, "", ""},
		{"value of another module, formatted", `_ = ` + e + `.WithDetail(fmt.Sprintf("%v", de))`, 1, "", ""},
		{"another interface", `_ = ` + e + `.WithDetail(ce.Error())`, 1, "", ""},
		{"in a closure", `func() { _ = ` + e + `.WithDetail(err.Error()) }()`, 1, "", ""},
		{"two values in a statement", `_ = ` + e + `.WithDetail(err.Error()).WithExtension("cause", err.Error())`, 2, "", ""},
		{"directive of another rule", "//dovela:logsafe it is not a secret\n\t_ = " + e + ".WithDetail(err.Error())", 1, "", ""},

		// Not reported: text that the application writes.
		{"constant", `_ = ` + e + `.WithDetail("The note was archived.")`, 0, "", ""},
		{"named constant", `_ = ` + e + `.WithDetail(archived + " Ask its owner.")`, 0, "", ""},
		{"number", `_ = ` + e + `.WithDetail(strconv.FormatInt(id, 10))`, 0, "", ""},
		{"formatted number", `_ = ` + e + `.WithDetail(fmt.Sprintf("note %d is archived", id))`, 0, "", ""},
		{"parameter", `_ = ` + e + `.WithDetail(name)`, 0, "", ""},
		{"strings function of a constant", `_ = ` + e + `.WithDetail(strings.Repeat("-", 3))`, 0, "", ""},
		// Not reported: the cause is kept, and never sent.
		{"wrapped", `_ = ` + e + `.Wrap(err)`, 0, "", ""},
		{"wrapped with a fixed detail", `_ = ` + e + `.WithDetail("The store did not answer.").Wrap(err)`, 0, "", ""},
		{"wrapped with fmt.Errorf", `_ = ` + e + `.Wrap(fmt.Errorf("find %d: %w", id, err))`, 0, "", ""},
		{"errors.Is branch", "if errors.Is(err, " + e + ") {\n\t\t_ = " + e + ".WithDetail(\"The note is gone.\")\n\t}", 0, "", ""},
		{"text read to decide", "if strings.Contains(err.Error(), \"duplicate\") {\n\t\t_ = " + e + ".WithDetail(\"The note already exists.\")\n\t}", 0, "", ""},
		// Not reported: the text goes to a log, or to another error.
		{"logged with slog", "slog.Error(\"find failed\", \"error\", err.Error())\n\t_ = " + e + ".WithDetail(\"Try again later.\")", 0, "", ""},
		{"logged with log", "log.Printf(\"find %d: %v\", id, err)\n\t_ = " + e + ".WithDetail(\"Try again later.\")", 0, "", ""},
		{"a variable that is logged", "cause := err.Error()\n\tslog.Error(\"find failed\", \"error\", cause)\n\t_ = " + e + ".WithDetail(\"Try again later.\")", 0, "", ""},
		{"errors.New", `_ = errors.New("find: " + err.Error())`, 0, "", ""},
		{"fmt.Errorf", `_ = fmt.Errorf("find: %s", err.Error())`, 0, "", ""},
		// Not reported: errors whose text is written for the client or by
		// the application.
		{"fault error", `_ = ` + e + `.WithDetail(fe.Error())`, 0, "", ""},
		{"fault error held by value", "v := *fe\n\t_ = " + e + ".WithDetail(v.Error())", 0, "", ""},
		{"fault error variable", `_ = fault.Invalid("bad_note", ` + e + `.Error())`, 0, "", ""},
		{"message of a fault error", `_ = ` + e + `.WithDetail(fe.Message())`, 0, "", ""},
		{"fault error, formatted", `_ = ` + e + `.WithDetail(fmt.Sprintf("%v", fe))`, 0, "", ""},
		{"error type of the domain", `_ = ` + e + `.WithDetail(re.Error())`, 0, "", ""},
		{"error type of the domain, formatted", `_ = ` + e + `.WithDetail(fmt.Sprint(re))`, 0, "", ""},
		{"error type of the adapter", `_ = ` + e + `.WithDetail(le.Error())`, 0, "", ""},
		{"error type of the module, outside the layers", `_ = ` + e + `.WithDetail(pe.Error())`, 0, "", ""},
		// Not reported: places that are not sent as text of the error.
		{"field name", `_ = ` + e + `.WithField(name, "is not valid")`, 0, "", ""},
		{"type of the error", `_ = ` + e + `.WithDetail(fmt.Sprintf("%T", err))`, 0, "", ""},
		{"type and text of the error", `_ = ` + e + `.WithDetail(fmt.Sprintf("%[1]T: %[1]v", err))`, 1, "", ""},
		{"operand printed as a number", `_ = ` + e + `.WithDetail(fmt.Sprintf("%d", id))`, 0, "", ""},
		// Not reported: the limits of the check.
		{"result of a function", `_ = ` + e + `.WithDetail(describe(err))`, 0, "", ""},
		{"five variables", "a := err.Error()\n\tb := a\n\tc := b\n\td := c\n\tg := d\n\t_ = " + e + ".WithDetail(g)", 0, "", ""},
		{"variable with a fixed text", "detail := \"Try again later.\"\n\t_ = err.Error()\n\t_ = " + e + ".WithDetail(detail)", 0, "", ""},
		// Not reported: //dovela:public.
		{"public above the statement", "//dovela:public the driver error is a validation message\n\t_ = " + e + ".WithDetail(err.Error())", 0, "", ""},
		{"public on the line", `_ = ` + e + `.WithDetail(err.Error()) //dovela:public a validation message`, 0, "", ""},
		{"public on a line of the statement", "_ = " + e + ".\n\t\tWithDetail(err.Error()) //dovela:public a validation message", 0, "", ""},
		{"public above an if", "//dovela:public a validation message\n\tif id > 0 {\n\t\tname = err.Error()\n\t}\n\t_ = name", 0, "", ""},
	}
	at := map[string]string{
		"detail":                  "err.Error()",
		"concatenated":            `"bad: "`,
		"formatted":               "fmt.Sprintf",
		"local variable":          "detail)",
		"appended to a variable":  "msg)",
		"extension":               "err.Error()",
		"field":                   "err.Error()",
		"field error":             "err.Error()",
		"field error by position": "err.Error()",
		"list of field errors":    "err.Error()",
		"constructor":             "err.Error()",
		"fault.New":               `"conflict: "`,
		"strings function":        "strings.TrimSpace",
		"unwrapped":               "errors.Unwrap",
		"in a closure":            "err.Error()",
		"another interface":       "ce.Error()",
		"type of another module":  "de.Error()",
	}
	f, extra := errorTextApp(t)
	res := runStmtsAt(t, f, memory, errorTextParams, "DOV706", cases, at, extra...)
	want := 0
	for _, c := range cases {
		want += c.want
	}
	got := diagnosticsOf(res, "DOV706")
	if len(got) != want {
		// The function marked //dovela:public, the test file and the
		// generated package add none.
		t.Errorf("%d DOV706 diagnostics in the application, want %d: %v", len(got), want, got)
	}
	for _, d := range got {
		if d.Severity != analyzer.Warning || !strings.Contains(d.Hint, "Wrap(err)") {
			t.Errorf("DOV706 must be a warning with the hint: %s", d)
		}
	}
	// //dovela:public on a statement and on a function is a known placement.
	if got := diagnosticsOf(res, "DOV100"); len(got) != 0 {
		t.Errorf("DOV100: %v", got)
	}
}

// The second value of the two in one statement is reported where it is.
func TestErrorTextPositions(t *testing.T) {
	t.Parallel()
	f, extra := errorTextApp(t)
	f[memory] += "\nfunc both(err error) *fault.Error {\n\treturn domain.ErrNoteNotFound.WithDetail(err.Error()).\n\t\tWithExtension(\"cause\", \"x\"+err.Error())\n}\n"
	lines := strings.Split(f[memory], "\n")
	first := 0
	for i, l := range lines {
		if strings.HasPrefix(l, "func both(") {
			first = i + 2 // the line of the return, counted from 1
		}
	}
	got := diagnosticsOf(run(t, f, extra...), "DOV706")
	if len(got) != 2 {
		t.Fatalf("DOV706: %v, want 2", got)
	}
	col := func(line int, part string) int { return strings.Index(lines[line-1], part) + 1 }
	if d := got[0]; d.Pos.Filename != memory || d.Pos.Line != first || d.Pos.Column != col(first, "err.Error()") || !strings.Contains(d.Message, "WithDetail") {
		t.Errorf("first diagnostic at %s:%d:%d: %s", d.Pos.Filename, d.Pos.Line, d.Pos.Column, d)
	}
	if d := got[1]; d.Pos.Line != first+1 || d.Pos.Column != col(first+1, `"x"`) || !strings.Contains(d.Message, "WithExtension") {
		t.Errorf("second diagnostic at %d:%d: %s", d.Pos.Line, d.Pos.Column, d)
	}
}

// The check reads every layer: a handler and a use case are reported too.
func TestErrorTextEveryLayer(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, rest, "\tif err != nil {\n\t\treturn Note{}, err\n\t}", "\tif err != nil {\n\t\treturn Note{}, domain.ErrNoteNotFound.WithDetail(err.Error())\n\t}")
	f.Replace(t, rest, "\t\"example.com/notes/internal/ports\"\n", "\t\"example.com/notes/internal/domain\"\n\t\"example.com/notes/internal/ports\"\n")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tn, err := s.store.Find(ctx, id)\n\tif err != nil {\n\t\treturn nil, domain.ErrNoteNotFound.WithExtension(\"cause\", err.Error())\n\t}\n\treturn n, nil")
	res := run(t, f)
	got := diagnosticsOf(res, "DOV706")
	if len(got) != 2 || got[0].Pos.Filename != app || got[1].Pos.Filename != rest {
		t.Fatalf("DOV706: %v, want one in the use case and one in the handler", got)
	}
	if analyzer.HasErrors(res.Diagnostics) {
		t.Errorf("unexpected errors: %v", res.Diagnostics)
	}
}

// TestErrorTextOfTheModule: an error that the module declares with a
// constant text holds nothing internal, although its type is error. Its
// text is not reported; the text of any other error value still is.
func TestErrorTextOfTheModule(t *testing.T) {
	t.Parallel()
	const e = "domain.ErrNoteNotFound"
	cases := []stmtCase{
		// Not reported: the text is a constant of the module.
		{"error of the domain", `_ = ` + e + `.WithDetail(domain.ErrISBN.Error())`, 0, "", ""},
		{"error of the package", `_ = ` + e + `.WithField("isbn", errChecksum.Error())`, 0, "", ""},
		{"declared with fmt.Errorf", `_ = ` + e + `.WithDetail("locked: " + domain.ErrLocked.Error())`, 0, "", ""},
		{"formatted", `_ = ` + e + `.WithDetail(fmt.Sprintf("%v (%d)", domain.ErrISBN, id))`, 0, "", ""},
		{"printed", `_ = ` + e + `.WithDetail(fmt.Sprint(domain.ErrISBN))`, 0, "", ""},
		{"made in place", `_ = ` + e + `.WithDetail(errors.New("the ISBN is not valid").Error())`, 0, "", ""},
		{"through a variable", "detail := domain.ErrISBN.Error()\n\t_ = " + e + ".WithDetail(detail)", 0, "", ""},
		// Reported: the text is not a constant, or the analyzer does not
		// see where the value comes from.
		{"declared with a format", `_ = ` + e + `.WithDetail(domain.ErrWrapped.Error())`, 1, "", ""},
		{"declared with a call", `_ = ` + e + `.WithDetail(errOpened.Error())`, 1, "", ""},
		{"made in place from a value", `_ = ` + e + `.WithDetail(errors.New(name).Error())`, 1, "", ""},
		{"copy in a local variable", "cause := domain.ErrISBN\n\t_ = " + e + ".WithDetail(cause.Error())", 1, "", ""},
		{"result of a function of the domain", `_ = ` + e + `.WithDetail(domain.CheckISBN(name).Error())`, 1, "", ""},
		{"error of a package outside the layers", `_ = ` + e + `.WithDetail(validate.ErrEmpty.Error())`, 1, "", ""},
		{"error of another module", `_ = ` + e + `.WithDetail(driver.ErrBusy.Error())`, 1, "", ""},
		{"another module, formatted", `_ = ` + e + `.WithDetail(fmt.Sprintf("%v", driver.ErrBusy))`, 1, "", ""},
	}
	f, extra := errorTextApp(t)
	f["internal/domain/isbn.go"] = `package domain

import (
	"errors"
	"fmt"
)

// The errors of an ISBN.
var (
	// ErrISBN is a wrong ISBN.
	ErrISBN = errors.New("the ISBN is not valid")
	// ErrLocked is a locked note.
	ErrLocked = fmt.Errorf("the note is locked")
	// ErrWrapped carries another error.
	ErrWrapped = fmt.Errorf("check: %w", ErrISBN)
)

// CheckISBN checks an ISBN.
func CheckISBN(s string) error {
	if s == "" {
		return ErrISBN
	}
	return nil
}
`
	f[memory] += "\nvar (\n\terrChecksum = errors.New(\"the checksum is wrong\")\n\terrOpened   = open()\n)\n\nfunc open() error { return nil }\n"
	f["internal/validate/validate.go"] += "\n// ErrEmpty is an empty value.\nvar ErrEmpty = errors.New(\"empty\")\n"
	f.Replace(t, "internal/validate/validate.go", "package validate\n", "package validate\n\nimport \"errors\"\n")
	f["third_party/driver/driver.go"] += "\n// ErrBusy is a busy connection.\nvar ErrBusy = errors.New(\"driver: busy on host db-1\")\n"
	f.Replace(t, "third_party/driver/driver.go", "package driver\n", "package driver\n\nimport \"errors\"\n")
	res := runStmts(t, f, memory, errorTextParams, "DOV706", cases, extra...)
	want := 0
	for _, c := range cases {
		want += c.want
	}
	if got := diagnosticsOf(res, "DOV706"); len(got) != want {
		t.Errorf("%d DOV706 diagnostics in the application, want %d: %v", len(got), want, got)
	}
}

// A call can give a function all its arguments, f(g()): the rule finds no
// text in the results of g, and reads the other arguments as before.
func TestErrorTextWithTupleArguments(t *testing.T) {
	t.Parallel()
	const e = "domain.ErrNoteNotFound"
	const extra = `
func pair() (string, string) { return "note_gone", "The note is gone." }

func format() (string, error) { return "%v", errors.New("x") }

func faultAndText() (*fault.Error, string) { return domain.ErrNoteNotFound, "detail" }
`
	cases := []stmtCase{
		{"field from one call", `_ = ` + e + `.WithField(pair())`, 0, "", ""},
		{"constructor from one call", `_ = fault.NotFound(pair())`, 0, "", ""},
		{"format and operand from one call", `_ = ` + e + `.WithDetail(fmt.Sprintf(format()))`, 0, "", ""},
		{"method expression from one call", `_ = (*fault.Error).WithDetail(faultAndText())`, 0, "", ""},
		{"error text next to such a call", `_ = ` + e + `.WithField(pair()).WithDetail(err.Error())`, 1, "through WithDetail,", ""},
	}
	f, lines := errorTextApp(t)
	f[memory] += extra
	runStmts(t, f, memory, errorTextParams, "DOV706", cases, lines...)
}
