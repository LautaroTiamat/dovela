package codegen_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// sharedStores is a package outside the layers with implementations of the
// port NoteStore.
const sharedStores = `// Package shared has stores that several applications use.
package shared

import (
	"context"

	"example.com/notes/internal/domain"
)

// Finder is what every store does.
type Finder interface {
	Find(ctx context.Context, id int64) (*domain.Note, error)
}

// Store has one note.
type Store struct{}

// NewStore returns it.
func NewStore() *Store { return &Store{} }

// Find loads a note.
func (*Store) Find(ctx context.Context, id int64) (*domain.Note, error) {
	return &domain.Note{ID: id, Text: "shared"}, nil
}

// Cache remembers the notes of another store.
type Cache struct{ next Finder }

// NewCache returns it.
func NewCache(next Finder) *Cache { return &Cache{next} }

// Find loads a note.
func (c *Cache) Find(ctx context.Context, id int64) (*domain.Note, error) { return c.next.Find(ctx, id) }

// Open returns a store without saying which.
func Open() (Finder, error) { return NewStore(), nil }
`

// withStore returns the base application with a constructor of its own in the
// outbound layer, and the shared stores.
func withStore(body string) testmod.Files {
	f := testmod.Base()
	f["internal/shared/shared.go"] = sharedStores
	f["internal/memory/store.go"] = `// Package memory wires the store.
package memory

import (
	"context"

	"example.com/notes/internal/domain"
	"example.com/notes/internal/ports"
	"example.com/notes/internal/shared"
)

var (
	_ context.Context
	_ domain.Note
	_ ports.NoteStore = shared.NewStore()
)

` + body
	return f
}

// A port is implemented by what an outbound constructor returns, also when
// its type is declared outside the layers and the constructor only says that
// it returns the port.
func TestPortsFromConstructors(t *testing.T) {
	t.Parallel()
	const local = "type local struct{}\n\nfunc (local) Find(ctx context.Context, id int64) (*domain.Note, error) { return nil, domain.ErrNoteNotFound }\n\n"
	cases := map[string]struct {
		body  string
		impls []string
		impl  string // in the trace of the port
		codes []string
	}{
		"direct": {
			body:  "// NewStore returns a store.\nfunc NewStore() ports.NoteStore { return shared.NewStore() }\n",
			impls: []string{"*shared.Store"}, impl: "shared.Store",
		},
		"concrete": {
			body:  "// NewStore returns a store.\nfunc NewStore() *shared.Store { return shared.NewStore() }\n",
			impls: []string{"*shared.Store"}, impl: "shared.Store",
		},
		"alias of the port": {
			body:  "type port = ports.NoteStore\n\n// NewStore returns a store.\nfunc NewStore() port { return port(shared.NewStore()) }\n",
			impls: []string{"*shared.Store"}, impl: "shared.Store",
		},
		"variables and an error": {
			body:  "// NewStore returns a store.\nfunc NewStore() (ports.NoteStore, error) {\n\tvar s ports.NoteStore = shared.NewStore()\n\tcached := s\n\tif cached != nil {\n\t\tcached = shared.NewCache(s)\n\t}\n\treturn cached, nil\n}\n",
			impls: []string{"*shared.Store", "*shared.Cache"}, impl: "ports.NoteStore",
		},
		"named result": {
			body:  "// NewStore returns a store.\nfunc NewStore() (s ports.NoteStore, err error) {\n\ts, err = shared.NewStore(), nil\n\treturn\n}\n",
			impls: []string{"*shared.Store"}, impl: "shared.Store",
		},
		"helpers": {
			body:  "func open(n int) (ports.NoteStore, error) {\n\tif n > 0 {\n\t\treturn open(n - 1)\n\t}\n\treturn shared.NewStore(), nil\n}\n\n// NewStore returns a store.\nfunc NewStore() (ports.NoteStore, error) { return open(1) }\n",
			impls: []string{"*shared.Store"}, impl: "shared.Store",
		},
		"interface of another package": {
			body:  "// NewStore returns a store.\nfunc NewStore() (ports.NoteStore, error) { return shared.Open() }\n",
			impls: nil, impl: "ports.NoteStore",
		},
		"one of the layer": {
			body:  local + "// NewStore returns a store.\nfunc NewStore() ports.NoteStore { return &local{} }\n",
			impls: []string{"memory.local"}, impl: "memory.local", codes: []string{"note_not_found"},
		},
		"local type": {
			body:  "// NewStore returns a store.\nfunc NewStore() ports.NoteStore {\n\ttype both struct{ *shared.Store }\n\treturn both{shared.NewStore()}\n}\n",
			impls: []string{"memory.both"}, impl: "memory.both",
		},
		"instance of a generic type": {
			body:  "type repo[T any] struct{ rows map[int64]*T }\n\nfunc (r *repo[T]) Find(ctx context.Context, id int64) (*T, error) {\n\tif n := r.rows[id]; n != nil {\n\t\treturn n, nil\n\t}\n\treturn nil, domain.ErrNoteNotFound\n}\n\n// NewStore returns a store.\nfunc NewStore() *repo[domain.Note] { return &repo[domain.Note]{rows: map[int64]*domain.Note{1: {}}} }\n",
			impls: []string{"*memory.repo[domain.Note]"}, impl: "memory.repo[domain.Note]", codes: []string{"note_not_found"},
		},
		"decorator": {
			body:  "// NewStore returns a store.\nfunc NewStore() *shared.Store { return shared.NewStore() }\n\n// NewCache returns a store that remembers.\n//\n//dovela:primary\nfunc NewCache(next ports.NoteStore) ports.NoteStore { return shared.NewCache(next) }\n",
			impls: []string{"*shared.Cache", "*shared.Store"}, impl: "shared.Cache",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := withStore(c.body)
			withRequests(f, `{"GET", "/notes/1", "", "STATUS"}`)
			status := "200"
			if strings.HasPrefix(c.body, "type local") {
				status = "404"
			}
			f["internal/e2e/e2e_test.go"] = strings.Replace(f["internal/e2e/e2e_test.go"], "STATUS", status, 1)
			dir, m, files := analyzed(t, f)
			var port model.Port
			for _, p := range m.Ports {
				if p.Name == "ports.NoteStore" {
					port = p
				}
			}
			if port.Direction != model.PortOutbound || !reflect.DeepEqual(port.Impls, c.impls) {
				t.Errorf("%s port implemented by %q, want %q", port.Direction, port.Impls, c.impls)
			}
			if len(port.Methods) != 1 || strings.Join(port.Methods[0].Errors, " ") != strings.Join(c.codes, " ") {
				t.Errorf("methods %+v, want the errors %v", port.Methods, c.codes)
			}
			if want := "impl: \"" + c.impl + "\"}"; !strings.Contains(files[codegen.AppFile], want) {
				t.Errorf("no %s in:\n%s", want, files[codegen.AppFile])
			}
			goRun(t, dir, "test", "./...")
		})
	}
}

// The unsigned 64-bit integers are told apart for the transports that can
// carry them; the OpenAPI document keeps the format that every client reads.
func TestUint64Schema(t *testing.T) {
	t.Parallel()
	_, m, files := analyzed(t, withRest("", "// Serial is a number.\ntype Serial uint64\n\n// Limit is the last one.\nconst (\n\tFirst Serial = 1\n\tLimit Serial = 18446744073709551615\n)\n\n// Out is sent.\ntype Out struct {\n\tA uint ~json:\"a\"~\n\tB *uint64 ~json:\"b\"~\n\tC uint32 ~json:\"c\"~\n\tD int ~json:\"d\"~\n\tE Serial ~json:\"e\"~\n}\n\n// Ping pings.\n//\n//dovela:route GET /m\nfunc (h *NoteHandler) Ping(ctx context.Context) (Out, error) { return Out{}, nil }\n"))
	var formats []string
	for _, p := range schemaNamed(t, m, "Out").Properties {
		formats = append(formats, p.Schema.Format)
	}
	if got := strings.Join(formats, " "); got != "uint64 uint64 int64 int64 uint64" {
		t.Errorf("formats %s", got)
	}
	doc := files[codegen.OpenAPIFile]
	if got := spec(t, doc, "components|schemas|Out|properties|a"); got != `{"format":"int64","minimum":0,"type":"integer"}` {
		t.Errorf("a: %s", got)
	}
	if strings.Contains(doc, "uint64") || !strings.Contains(doc, "18446744073709551615") || strings.Contains(doc, `"18446744073709551615"`) {
		t.Errorf("unexpected document:\n%s", doc)
	}
}
