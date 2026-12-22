package codegen_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// nestedHandlers adds endpoints whose bodies are a recursive type and a map
// of structs, the shapes whose rules used to be skipped.
const nestedHandlers = `package rest

import "context"

// Tree is a node of a tree.
type Tree struct {
	// Name of the node.
	Name string ` + "`json:\"name\" validate:\"required\"`" + `
	// Child leads to the next node.
	Child *Child ` + "`json:\"child,omitempty\"`" + `
}

// Child points back to a tree; it has no rules of its own.
type Child struct {
	// Tree is the subtree.
	Tree *Tree ` + "`json:\"tree,omitempty\"`" + `
}

// Item is a value of the item map.
type Item struct {
	// Name of the item.
	Name string ` + "`json:\"name\" validate:\"required,min=3\"`" + `
}

// TreeInput is the input of PutTree.
type TreeInput struct {
	// Body is the tree.
	Body Tree ` + "`body:\"\"`" + `
}

// ItemsInput is the input of PutItems.
type ItemsInput struct {
	// Body maps codes to items.
	Body map[string]Item ` + "`body:\"\"`" + `
}

// PointerInput is the input of PutPointer.
type PointerInput struct {
	// Body is an optional item.
	Body *Item ` + "`body:\"\"`" + `
}

// PutTree stores a tree.
//
//dovela:route POST /trees
func (h *NoteHandler) PutTree(ctx context.Context, in TreeInput) error { return nil }

// PutItems stores items.
//
//dovela:route POST /items
func (h *NoteHandler) PutItems(ctx context.Context, in ItemsInput) error { return nil }

// PutPointer stores an item given by pointer.
//
//dovela:route POST /pointer
func (h *NoteHandler) PutPointer(ctx context.Context, in PointerInput) error {
	_ = in.Body.Name // a nil body would panic here
	return nil
}

type meta struct {
	// Label is required.
	Label string ` + "`json:\"label\" validate:\"required\"`" + `
}

// Base is embedded by pointer, so its fields are flattened.
type Base struct {
	// Code is required.
	Code string ` + "`json:\"code\" validate:\"required\"`" + `
}

// Promoted embeds an unexported struct and a pointer to an exported one.
type Promoted struct {
	meta
	*Base
}

// PromotedInput is the input of PutPromoted.
type PromotedInput struct {
	// Body is the value.
	Body Promoted ` + "`body:\"\"`" + `
}

type paging struct {
	// Page is the page.
	Page int ` + "`query:\"page\" default:\"1\" validate:\"min=1\"`" + `
}

// PagedInput is the input of Paged.
type PagedInput struct {
	paging
}

// PutPromoted stores a value with promoted fields.
//
//dovela:route POST /promoted
func (h *NoteHandler) PutPromoted(ctx context.Context, in PromotedInput) error { return nil }

// Paged reads a page.
//
//dovela:route GET /paged
func (h *NoteHandler) Paged(ctx context.Context, in PagedInput) error { return nil }
`

const nestedTest = `package e2e_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)

const key = "test-key-0123456789-0123456789-0123456789"

func TestNestedRules(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path, body string
		status     int
		contains   string
	}{
		{"/trees", ` + "`" + `{"name":"a","child":{"tree":{"name":""}}}` + "`" + `, 400, "child.tree.name"},
		{"/trees", ` + "`" + `{"name":"a","child":{"tree":{"name":"b"}}}` + "`" + `, 204, ""},
		{"/items", ` + "`" + `{"ab":{"name":""}}` + "`" + `, 400, "[ab].name"},
		{"/items", ` + "`" + `{"ab":{"name":"x"}}` + "`" + `, 400, "[ab].name"},
		{"/items", ` + "`" + `{"ab":{"name":"xyz"}}` + "`" + `, 204, ""},
		{"/pointer", "null", 400, "body_required"},
		{"/pointer", ` + "`" + `{"name":"xyz"}` + "`" + `, 204, ""},
		{"/promoted", ` + "`" + `{"label":"","code":"c"}` + "`" + `, 400, "label"},
		{"/promoted", ` + "`" + `{"label":"l","code":""}` + "`" + `, 400, "code"},
		{"/promoted", ` + "`" + `{"label":"l","code":"c"}` + "`" + `, 204, ""},
		{"/promoted", ` + "`" + `{"label":"l"}` + "`" + `, 204, ""},
		{"/paged?page=0", "", 400, "page"},
		{"/paged", "", 204, ""},
	}
	for _, c := range cases {
		method := "POST"
		if c.body == "" {
			method = "GET"
		}
		r := httptest.NewRequest(method, c.path, strings.NewReader(c.body))
		r.Header.Set("X-API-Key", key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.contains) {
			t.Errorf("%s %s %s: %d %s, want %d containing %q", method, c.path, c.body, w.Code, w.Body, c.status, c.contains)
		}
	}
}
`

// Rules inside recursive types and map values run, and a null body is
// refused, in the generated code.
func TestNestedValidationRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	f := testmod.Base()
	f["internal/rest/nested.go"] = nestedHandlers
	f["internal/e2e/e2e_test.go"] = nestedTest
	dir := testmod.Write(t, f)
	if err := codegen.Write(generate(t, dir)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gobin, "test", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test in the generated module failed: %v\n%s", err, out)
	}
}
