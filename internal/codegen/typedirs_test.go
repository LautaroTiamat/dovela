package codegen_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/openapi"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// declaredParamsApp is the test application with an endpoint whose query
// parameters and output are of types that say what their JSON is: an amount
// that JSON carries as a decimal string, and a state that JSON carries as a
// word.
func declaredParamsApp() testmod.Files {
	f := testmod.Base()
	f["internal/rest/declared.go"] = tick(`package rest

import (
	"context"
	"strconv"
)

// Cents is an amount, sent as text with two decimals.
//
//dovela:schema string format=decimal
type Cents int64

// MarshalJSON writes the amount as text.
func (c Cents) MarshalJSON() ([]byte, error) {
	s := strconv.FormatInt(int64(c%100), 10)
	if len(s) < 2 {
		s = "0" + s
	}
	return []byte(strconv.Quote(strconv.FormatInt(int64(c/100), 10) + "." + s)), nil
}

// Status is a state. JSON carries its name.
//
//dovela:enum pending paid
type Status int

// MarshalText writes the name of the state.
func (s Status) MarshalText() ([]byte, error) {
	return []byte([...]string{"pending", "paid"}[s]), nil
}

// FindInput is the input of Find.
type FindInput struct {
	// Min is the least amount.
	Min Cents ~query:"min" example:"150"~
	// Status is the state.
	Status Status ~query:"status" example:"1"~
}

// Found is what Find answers.
type Found struct {
	// Min is the least amount.
	Min Cents ~json:"min"~
	// Status is the state.
	Status Status ~json:"status"~
}

// Find answers with its input.
//
//dovela:route GET /notes/find
//dovela:id notes.find
//dovela:security none
func (h *NoteHandler) Find(ctx context.Context, in FindInput) (Found, error) {
	return Found{Min: in.Min, Status: in.Status}, nil
}
`)
	return f
}

// declaredParamsE2E sends to the generated server what the document says of
// the parameters of declaredParamsApp, and what it says of the JSON.
const declaredParamsE2E = `package e2e_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)

func TestDeclaredParameters(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{"test-key-0123456789-0123456789-0123456789"}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	send := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/notes/find?"+query, nil))
		return w
	}
	// The documented values: integers, as the examples of the document.
	if w := send("min=150&status=1"); w.Code != 200 || w.Body.String() != "{\"min\":\"1.50\",\"status\":\"paid\"}\n" {
		t.Errorf("the documented values: %d %q", w.Code, w.Body)
	}
	// The JSON form is not what a parameter is read from.
	for _, query := range []string{"min=1.50", "status=paid", "min=%221.50%22"} {
		if w := send(query); w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_input") {
			t.Errorf("%s: %d %q", query, w.Code, w.Body)
		}
	}
	op, ok := srv.Operation("notes.find")
	if !ok || len(op.Params) != 2 {
		t.Fatalf("operation: %+v", op)
	}
	for _, p := range op.Params {
		if p.Schema == nil || p.Schema.Type != "integer" {
			t.Errorf("parameter %s: %+v", p.Name, p.Schema)
		}
	}
}
`

// A parameter of a type with //dovela:schema, or with the values of
// //dovela:enum on a type that encodes itself, is documented as what the
// server reads: the Go kind. The generated server accepts the documented
// values and refuses the JSON form, which the properties of a body keep.
func TestGeneratedParametersOfDeclaredTypes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	f := declaredParamsApp()
	f["internal/e2e/e2e_test.go"] = declaredParamsE2E
	dir, m, _ := analyzed(t, f)
	raw, err := openapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	if got, want := spec(t, doc, "paths|/notes/find|get|parameters"),
		`[{"description":"Min is the least amount.","in":"query","name":"min","schema":{"description":"Is an amount, sent as text with two decimals.","examples":[150],"format":"int64","type":"integer"}},`+
			`{"description":"Status is the state.","in":"query","name":"status","schema":{"description":"Is a state.","examples":[1],"format":"int64","type":"integer"}}]`; got != want {
		t.Errorf("the parameters:\n%s\nwant:\n%s", got, want)
	}
	if got, want := spec(t, doc, "components|schemas|Found|properties"),
		`{"min":{"description":"Min is the least amount.","format":"decimal","type":"string"},"status":{"description":"Status is the state.","enum":["pending","paid"],"type":"string"}}`; got != want {
		t.Errorf("the properties:\n%s\nwant:\n%s", got, want)
	}
	cmd := exec.Command(gobin, "test", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test in the generated module failed: %v\n%s", err, b)
	}
}
