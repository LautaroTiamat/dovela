package codegen_test

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// tick writes struct tags with ~ instead of the backtick.
func tick(s string) string { return strings.ReplaceAll(s, "~", "`") }

// analyzed runs the analyzer and the generator on f, which must be valid.
func analyzed(t *testing.T, f testmod.Files) (dir string, m *model.Manifest, files map[string]string) {
	t.Helper()
	dir = testmod.Write(t, f)
	res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range res.Diagnostics {
		if d.Severity == analyzer.Error {
			t.Fatalf("unexpected diagnostic: %v", d)
		}
	}
	out, err := codegen.Generate(res)
	if err != nil {
		t.Fatal(err)
	}
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	files = map[string]string{}
	for _, x := range out.Files {
		files[x.Name] = string(x.Data)
	}
	return dir, res.Manifest, files
}

func goRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// requests is an e2e test that sends each {method, URL, body, want}, where
// want is the status and the names of the invalid fields.
const requests = `package e2e
import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)
const key = "test-key-0123456789-0123456789-0123456789"
func TestRequests(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil { t.Fatal(err) }
	for _, c := range [][4]string{
CASES
	} {
		r := httptest.NewRequest(c[0], c[1], strings.NewReader(c[2]))
		r.Header.Set("X-API-Key", key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		got := fmt.Sprint(w.Code)
		var p struct{ Errors []struct{ Field string } }
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		for _, e := range p.Errors { got += " " + e.Field }
		if got != c[3] { t.Errorf("%s %s %s = %s, want %s\n%s", c[0], c[1], c[2], got, c[3], w.Body) }
	}
}
`

func withRequests(f testmod.Files, cases ...string) {
	f["internal/e2e/e2e_test.go"] = strings.Replace(requests, "CASES", strings.Join(cases, ",\n")+",", 1)
}

func schemaNamed(t *testing.T, m *model.Manifest, name string) model.Schema {
	t.Helper()
	for _, s := range m.Schemas {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no schema %s", name)
	return model.Schema{}
}

// TestBodyRulesFollowEncodingJSON: "required" holds for any type, and the
// fields that encoding/json ignores are neither checked nor documented.
func TestBodyRulesFollowEncodingJSON(t *testing.T) {
	f := testmod.Base()
	f["internal/rest/x.go"] = tick(`package rest

import (
	"context"
	"time"
)

// UUID is an ID, as google/uuid declares it.
type UUID [16]byte

// UnmarshalText decodes it.
func (u *UUID) UnmarshalText(b []byte) error { copy(u[:], b); return nil }

// Addr is an address.
type Addr struct {
	// Street name.
	Street string ~json:"street"~
	// Lines make it impossible to compare.
	Lines []string ~json:"lines"~
}

// Order is a body.
type Order struct {
	// Customer who buys.
	Customer UUID ~json:"customer" validate:"required"~
	// Meta is anything.
	Meta any ~json:"meta" validate:"required"~
	// Addr to send to.
	Addr Addr ~json:"addr" validate:"required"~
	// Pos on the map.
	Pos [2]float64 ~json:"pos" validate:"required"~
	// At what time.
	At time.Time ~json:"at" validate:"required"~
	// Size is at most ten.
	Size int ~json:"size" validate:"max=010"~
}

// OrderInput is an input.
type OrderInput struct {
	// Body is the order.
	Body Order ~body:""~
}

// PutOrder stores an order.
//
//dovela:route POST /orders
func (h *NoteHandler) PutOrder(ctx context.Context, in OrderInput) error { return nil }

// Base is the common part.
type Base struct {
	// Title of it.
	Title string ~json:"title" validate:"required,max=5"~
	// N is a number.
	N int ~json:"n" validate:"min=1"~
}

// Draft replaces the title.
type Draft struct {
	// Title is a number here.
	Title *int ~json:"title"~
	*Base
}

// DraftInput is an input.
type DraftInput struct {
	// Body is the draft.
	Body Draft ~body:""~
}

// PutDraft stores a draft.
//
//dovela:route POST /drafts
func (h *NoteHandler) PutDraft(ctx context.Context, in DraftInput) error { return nil }
`)
	withRequests(f,
		"{`POST`, `/orders`, `{}`, `400 customer meta addr pos at`}",
		"{`POST`, `/orders`, `{\"customer\":\"abc\",\"meta\":{\"a\":1},\"addr\":{\"lines\":[\"x\"]},\"pos\":[0,1],\"at\":\"2026-01-02T03:04:05Z\",\"size\":9}`, `204`}",
		"{`POST`, `/orders`, `{\"customer\":\"abc\",\"meta\":1,\"addr\":{\"street\":\"x\"},\"pos\":[0,1],\"at\":\"2026-01-02T03:04:05Z\",\"size\":11}`, `400 size`}",
		"{`POST`, `/drafts`, `{\"title\":7,\"n\":1}`, `204`}",
		"{`POST`, `/drafts`, `{\"title\":7,\"n\":0}`, `400 n`}",
		"{`POST`, `/drafts`, `{}`, `204`}",
	)
	dir, m, _ := analyzed(t, f)
	draft := schemaNamed(t, m, "Draft")
	if len(draft.Properties) != 2 || draft.Properties[0].Schema.Type != "integer" || len(draft.Required) != 0 {
		t.Errorf("Draft is documented as %+v", draft)
	}
	goRun(t, dir, "test", "./internal/e2e")
}

// TestSelfDescribingTypes: recursive types end, and types that encode
// themselves are not documented as empty objects.
func TestSelfDescribingTypes(t *testing.T) {
	f := testmod.Base()
	f["internal/rest/x.go"] = tick(`package rest

import (
	"context"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// Tree is nested.
type Tree map[string]Tree

// Node embeds itself.
type Node struct {
	*Node
	// V is the value.
	V int ~json:"v"~
}

// Money is an amount.
type Money struct{ cents int64 }

// MarshalJSON encodes it.
func (m Money) MarshalJSON() ([]byte, error) { return []byte("1"), nil }

// Stamp is a time.
type Stamp struct{ time.Time }

// Out is the output.
type Out struct {
	// Tree of it.
	Tree Tree ~json:"tree"~
	// Node of it.
	Node Node ~json:"node"~
	// Price of it.
	Price Money ~json:"price"~
	// At what time.
	At Stamp ~json:"at"~
}

// ListInput is an input.
type ListInput struct {
	// IDs to list.
	IDs []int ~query:"ids" default:"1"~
}

// List élite things.
//
//dovela:route GET /things
func (h *NoteHandler) List(ctx context.Context, in ListInput) (Out, error) { return Out{}, nil }

// élite is what the next one lists.
//
//dovela:route GET /elite
func (h *NoteHandler) Elite(ctx context.Context) (Out, error) { return Out{}, nil }

// PatchInput is an input.
type PatchInput struct {
	// NoteID names the note.
	NoteID int64 ~path:"note_id"~
}

// PatchNote changes a note.
//
//dovela:route PATCH /notes/{note_id}
//dovela:response 205 Start again
func (h *NoteHandler) PatchNote(ctx context.Context, in PatchInput) (dovela.Response[Out], error) {
	return dovela.Response[Out]{}, nil
}

// Drop answers nothing.
//
//dovela:route POST /drop
//dovela:status 204
func (h *NoteHandler) Drop(ctx context.Context) (Out, error) { return Out{}, nil }

// VHandler has value methods.
type VHandler struct{}

// NewVHandler returns a pointer.
func NewVHandler() *VHandler { return &VHandler{} }

// Count counts.
//
//dovela:route GET /v
func (h VHandler) Count(ctx context.Context) (int, error) { return 1, nil }
`)
	f["go.mod"] = "module example.com/notes // Deprecated: use v2.\n\ngo 1.26.0\n\nrequire github.com/LautaroTiamat/dovela v1.0.0\n\nreplace github.com/LautaroTiamat/dovela => " + testmod.Root() + "\n"
	withRequests(f, "{`GET`, `/v`, ``, `200`}", "{`GET`, `/notes/1`, ``, `200`}", "{`PUT`, `/notes/1`, ``, `405`}")
	dir, m, files := analyzed(t, f)
	if n := schemaNamed(t, m, "Node"); len(n.Properties) != 1 || n.Properties[0].Name != "v" {
		t.Errorf("Node: %+v", n)
	}
	if s := schemaNamed(t, m, "Money"); s.Type != "" {
		t.Errorf("Money: %+v", s)
	}
	if s := schemaNamed(t, m, "Stamp"); s.Type != "string" || s.Format != "date-time" {
		t.Errorf("Stamp: %+v", s)
	}
	for _, ep := range m.Endpoints {
		for _, r := range ep.Responses {
			if (r.Status == 204 || r.Status == 205) && r.Body != nil {
				t.Errorf("%s documents a body for %d", ep.ID, r.Status)
			}
		}
		if len(ep.Params) == 1 && ep.Params[0].Name == "ids" {
			if d, ok := ep.Params[0].Schema.Default.([]any); !ok || len(d) != 1 {
				t.Errorf("default of ids: %#v", ep.Params[0].Schema.Default)
			}
		}
		if strings.Contains(ep.Summary, "\uFFFD") || ep.Path == "/elite" && !strings.Contains(ep.Responses[0].Description, "élite") {
			t.Errorf("summary %q, %q", ep.Summary, ep.Responses[0].Description)
		}
	}
	api := files["dovela.openapi.json"]
	if strings.Contains(api, "{note_id}") || strings.Contains(api, `"note_id"`) || strings.Count(api, `"/notes/{id}"`) != 1 {
		t.Error("OpenAPI lists /notes/{id} and /notes/{note_id} as two paths")
	}
	goRun(t, dir, "test", "./internal/e2e")
}

// TestBadParameters: what generated code could not compile or run is
// reported.
func TestBadParameters(t *testing.T) {
	for _, c := range []struct{ fields, want string }{
		{"	// Sort keys.\n	Sort []sortKey ~query:\"sort\"~", "unexported type"},
		{"	// Dir of it.\n	Dir *sortKey ~query:\"dir\"~", "unexported type"},
		{"	// A page.\n	A int ~query:\"page\"~\n	// B page.\n	B int ~query:\"page\"~", "both bind"},
		{"	// A key.\n	A string ~header:\"X-Key\"~\n	// B key.\n	B string ~header:\"x-key\"~", "both bind"},
		{"	// Since when.\n	Since time.Time ~query:\"since\" default:\"garbage\"~", "invalid default"},
	} {
		f := testmod.Base()
		f["internal/rest/x.go"] = tick("package rest\n\nimport (\n\t\"context\"\n\t\"time\"\n)\n\nvar _ time.Time\n\ntype sortKey string\n\n// LInput is an input.\ntype LInput struct {\n" + c.fields +
			"\n}\n\n// L lists.\n//\n//dovela:route GET /l\nfunc (h *NoteHandler) L(ctx context.Context, in LInput) error { return nil }\n")
		res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, f), Version: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(res.Diagnostics, func(d analyzer.Diagnostic) bool {
			return d.Rule == "DOV106" && strings.Contains(d.Message, c.want)
		}) {
			t.Errorf("%s: diagnostics %v, want %q", c.fields, res.Diagnostics, c.want)
		}
	}
}

// TestErrorsThroughAnyCall: the codes and steps of an endpoint include what
// it reaches through recursion, method values, closures and generics.
func TestErrorsThroughAnyCall(t *testing.T) {
	f := testmod.Base()
	f.Replace(t, "dovela.json", `"security": {`, `"resilience": {"breakers": true}, "security": {`)
	f["internal/domain/e.go"] = `package domain

import "github.com/LautaroTiamat/dovela/fault"

var (
	// ErrA is a.
	ErrA = fault.Conflict("err_a", "A.")
	// ErrB is b.
	ErrB = fault.Conflict("err_b", "B.")
	// ErrC is c.
	ErrC = fault.Conflict("err_c", "C.")
)
`
	f["internal/memory/u.go"] = `package memory

import "context"

// UoW runs units of work.
type UoW struct{}

// NewUoW returns it.
func NewUoW() *UoW { return &UoW{} }

// WithinTx runs fn.
func (*UoW) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error { return fn(ctx) }
`
	f["internal/app/x.go"] = `package app

import (
	"context"

	"example.com/notes/internal/domain"
	"example.com/notes/internal/ports"
)

// X implements Extra.
type X struct {
	uow   ports.UnitOfWork
	store ports.NoteStore
}

// NewX returns it.
func NewX(uow ports.UnitOfWork, store ports.NoteStore) *X { return &X{uow, store} }

// MethodValue passes a method.
func (x *X) MethodValue(ctx context.Context) error { return x.uow.WithinTx(ctx, x.place) }
func (x *X) place(ctx context.Context) error {
	if _, err := x.store.Find(ctx, 1); err != nil {
		return err
	}
	return domain.ErrA
}
func retry(fn func() error) error { return fn() }

// Closure passes a closure to a helper.
func (x *X) Closure(ctx context.Context) error {
	return retry(func() error { _, err := x.store.Find(ctx, 1); return err })
}

// Apple starts at even.
func (x *X) Apple(ctx context.Context) error { return x.even(ctx, 3) }

// Berry starts at odd.
func (x *X) Berry(ctx context.Context) error { return x.odd(ctx, 3) }
func (x *X) even(ctx context.Context, n int) error {
	if n > 0 {
		return x.odd(ctx, n-1)
	}
	return domain.ErrA
}
func (x *X) odd(ctx context.Context, n int) error {
	if n > 0 {
		return x.even(ctx, n-1)
	}
	return domain.ErrB
}

// Nested calls a port when there is no error.
func (x *X) Nested(ctx context.Context) error {
	var err error
	if err == nil {
		_, err = x.store.Find(ctx, 2)
		return err
	}
	return nil
}
func two[A, B any](a A) (b B, err error) { return b, domain.ErrC }

// Generic calls a generic function.
func (x *X) Generic(ctx context.Context) error { _, err := two[int, string](1); return err }

func (x *X) s0(ctx context.Context) { x.s1(ctx); x.s1(ctx); x.s1(ctx) }
func (x *X) s1(ctx context.Context) { x.s2(ctx); x.s2(ctx); x.s2(ctx) }
func (x *X) s2(ctx context.Context) { x.s3(ctx); x.s3(ctx); x.s3(ctx) }
func (x *X) s3(ctx context.Context) { x.s4(ctx); x.s4(ctx); x.s4(ctx) }
func (x *X) s4(ctx context.Context) { x.s5(ctx); x.s5(ctx); x.s5(ctx) }
func (x *X) s5(ctx context.Context) { x.s6(ctx); x.s6(ctx); x.s6(ctx) }
func (x *X) s6(ctx context.Context) { x.s7(ctx); x.s7(ctx); x.s7(ctx) }
func (x *X) s7(ctx context.Context) { _, _ = x.store.Find(ctx, 1) }

// Fans out.
func (x *X) Fans(ctx context.Context) error { x.s0(ctx); return nil }
`
	methods := []string{"MethodValue", "Closure", "Apple", "Berry", "Nested", "Generic", "Fans"}
	var p, h strings.Builder
	p.WriteString("package ports\n\nimport \"context\"\n\n// UnitOfWork runs atomically.\ntype UnitOfWork interface {\n\t// WithinTx runs fn.\n\tWithinTx(ctx context.Context, fn func(ctx context.Context) error) error\n}\n\n// Extra has more.\ntype Extra interface {\n")
	h.WriteString("package rest\n\nimport (\n\t\"context\"\n\n\t\"example.com/notes/internal/ports\"\n)\n\n// XHandler serves them.\ntype XHandler struct{ x ports.Extra }\n\n// NewXHandler returns it.\nfunc NewXHandler(x ports.Extra) *XHandler { return &XHandler{x} }\n")
	for _, m := range methods {
		fmt.Fprintf(&p, "\t// %[1]s does.\n\t%[1]s(ctx context.Context) error\n", m)
		fmt.Fprintf(&h, "\n// %[1]s does.\n//\n//dovela:route GET /x/%[1]s\nfunc (h *XHandler) %[1]s(ctx context.Context) error { return h.x.%[1]s(ctx) }\n", m)
	}
	p.WriteString("}\n")
	f["internal/ports/u.go"], f["internal/rest/x.go"] = p.String(), h.String()

	_, m, _ := analyzed(t, f)
	want := map[string]struct {
		errors string
		step   string
	}{
		"MethodValue": {"err_a note_not_found", model.StepTxBegin},
		"Closure":     {"note_not_found", model.StepCall},
		"Apple":       {"err_a err_b", ""},
		"Berry":       {"err_a err_b", ""},
		"Nested":      {"note_not_found", model.StepCall},
		"Generic":     {"err_c", ""},
		"Fans":        {"note_not_found", model.StepCall},
	}
	for _, ep := range m.Endpoints {
		w, ok := want[strings.TrimPrefix(ep.Path, "/x/")]
		if !ok {
			continue
		}
		var domainErrs []string
		for _, c := range ep.Errors {
			if strings.HasPrefix(c, "err_") || c == "note_not_found" {
				domainErrs = append(domainErrs, c)
			}
		}
		if got := strings.Join(domainErrs, " "); got != w.errors {
			t.Errorf("%s: errors %q, want %q", ep.Path, got, w.errors)
		}
		if w.step != "" && !slices.ContainsFunc(ep.Flow, func(s model.Step) bool { return s.Kind == w.step }) {
			t.Errorf("%s: no %s step", ep.Path, w.step)
		}
		finds := slices.ContainsFunc(ep.Flow, func(s model.Step) bool { return s.Target == "NoteStore.Find" })
		refused := slices.ContainsFunc(ep.Responses, func(r model.Reply) bool { return slices.Contains(r.Codes, "dependency_unavailable") })
		if strings.Contains(w.errors, "note_not_found") && (!finds || !refused) {
			t.Errorf("%s: calls the store %v, documents dependency_unavailable %v", ep.Path, finds, refused)
		}
		if len(ep.Flow) > 400 {
			t.Errorf("%s: %d steps", ep.Path, len(ep.Flow))
		}
	}
}

// TestPortsWithTheSameName: two modules may name their ports alike; neither
// loses its use cases or shares the circuit breaker of the other.
func TestPortsWithTheSameName(t *testing.T) {
	f := testmod.Base()
	f["dovela.json"] = strings.NewReplacer(
		`"internal/ports"`, `"internal/ports", "internal/orders/ports"`,
		`"internal/app"`, `"internal/app", "internal/orders/app"`,
		`"internal/memory"`, `"internal/memory", "internal/orders/store"`,
		`"security": {`, `"resilience": {"breakers": true}, "security": {`).Replace(f["dovela.json"])
	f["internal/orders/ports/p.go"] = "// Package ports of orders.\npackage ports\n\nimport \"context\"\n\n// Notes of orders.\ntype Notes interface {\n\t// Note counts the notes of orders.\n\tNote(ctx context.Context) (int, error)\n}\n\n// NoteStore of orders.\ntype NoteStore interface {\n\t// Find counts.\n\tFind(ctx context.Context) (int, error)\n}\n"
	f["internal/orders/app/a.go"] = "// Package app of orders.\npackage app\n\nimport (\n\t\"context\"\n\n\t\"example.com/notes/internal/orders/ports\"\n)\n\n// Orders counts.\ntype Orders struct{ s ports.NoteStore }\n\n// NewOrders returns it.\nfunc NewOrders(s ports.NoteStore) *Orders { return &Orders{s} }\n\n// Note counts.\nfunc (o *Orders) Note(ctx context.Context) (int, error) { return o.s.Find(ctx) }\n"
	f["internal/orders/store/a.go"] = "// Package store of orders.\npackage store\n\nimport \"context\"\n\n// Orders stores.\ntype Orders struct{}\n\n// NewOrders returns it.\nfunc NewOrders() *Orders { return &Orders{} }\n\n// Find counts.\nfunc (o *Orders) Find(ctx context.Context) (int, error) { return 3, nil }\n"
	f["internal/rest/x.go"] = "package rest\n\nimport (\n\t\"context\"\n\n\t\"example.com/notes/internal/orders/ports\"\n)\n\n// OrderHandler serves orders.\ntype OrderHandler struct{ x ports.Notes }\n\n// NewOrderHandler returns it.\nfunc NewOrderHandler(x ports.Notes) *OrderHandler { return &OrderHandler{x} }\n\n// Count counts.\n//\n//dovela:route GET /orders/count\nfunc (h *OrderHandler) Count(ctx context.Context) (int, error) { return h.x.Note(ctx) }\n"
	withRequests(f, "{`GET`, `/orders/count`, ``, `200`}", "{`GET`, `/notes/1`, ``, `200`}")
	dir, m, files := analyzed(t, f)
	ids := map[string]string{}
	for _, u := range m.UseCases {
		ids[u.ID] = u.Package
	}
	if len(ids) != 2 || ids["internal.orders.ports.Notes.Note"] != "internal/orders/app" || ids["internal.ports.Notes.Note"] != "internal/app" {
		t.Errorf("use cases: %v", ids)
	}
	trace := files[codegen.TraceFile]
	for _, port := range []string{"internal.ports.NoteStore", "internal.orders.ports.NoteStore"} {
		if strings.Count(trace, fmt.Sprintf("CircuitStart(ctx, %q)", port)) != 1 {
			t.Errorf("%s has no breaker of its own", port)
		}
	}
	goRun(t, dir, "test", "./internal/e2e")
}
