package analyzer_test

import (
	"slices"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The tests of the behaviors that docs/CONVENTIONS.md, "Many similar
// endpoints", states for services with many resources: generic adapters,
// shared ports, generic outputs and the default IDs of Spanish names.

// TestGenericOutboundAdapter: a constructor of the outbound layer that
// returns an instance of a generic type as the port is wired, and the errors
// of the generic method are documented.
func TestGenericOutboundAdapter(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f[memory] = `// Package memory stores values in memory.
package memory

import (
	"context"

	"example.com/notes/internal/domain"
	"example.com/notes/internal/ports"
)

// Repo keeps the values of one resource in a map.
type Repo[T any] struct {
	rows map[int64]T
}

// NewStore returns the note store.
func NewStore() ports.NoteStore {
	return &Repo[domain.Note]{rows: map[int64]domain.Note{}}
}

// Find loads a value.
func (r *Repo[T]) Find(ctx context.Context, id int64) (*T, error) {
	v, ok := r.rows[id]
	if !ok {
		return nil, domain.ErrNoteNotFound
	}
	return &v, nil
}
`
	res := run(t, f)
	clean(t, res, "DOV200", "DOV403", "DOV404")
	if got := noteErrors(t, res); !slices.Contains(got, "note_not_found") {
		t.Errorf("notes.get errors: %v", got)
	}
}

// TestSharedPortDocumentsUnion: an endpoint that calls one port method for
// every resource documents the errors of every resource, whatever value it
// passes.
func TestSharedPortDocumentsUnion(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f[domain] += `
// ErrTagNotFound is returned when no tag has the ID.
var ErrTagNotFound = fault.NotFound("tag_not_found", "The tag does not exist.")
`
	f[ports] += `
// Masters reads the master data of every resource.
type Masters interface {
	// Check fails when the row of the resource does not exist.
	Check(ctx context.Context, resource string, id int64) error
}
`
	f.Replace(t, app, "store ports.NoteStore\n}", "store   ports.NoteStore\n\tmasters ports.Masters\n}")
	f.Replace(t, app, "func NewService(store ports.NoteStore) *Service {\n\treturn &Service{store: store}", "func NewService(store ports.NoteStore, masters ports.Masters) *Service {\n\treturn &Service{store: store, masters: masters}")
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", "\tif err := s.masters.Check(ctx, \"notes\", id); err != nil {\n\t\treturn nil, err\n\t}\n\treturn s.store.Find(ctx, id)")
	f["internal/memory/masters.go"] = `package memory

import (
	"context"

	"example.com/notes/internal/domain"
)

// Masters checks the rows of every resource.
type Masters struct{}

// NewMasters returns the checks.
func NewMasters() *Masters { return &Masters{} }

// Check fails when the row of the resource does not exist.
func (m *Masters) Check(ctx context.Context, resource string, id int64) error {
	if id > 0 {
		return nil
	}
	switch resource {
	case "notes":
		return domain.ErrNoteNotFound
	default:
		return domain.ErrTagNotFound
	}
}
`
	res := run(t, f)
	clean(t, res, "DOV403", "DOV404")
	if got := noteErrors(t, res); !hasAll(got, "note_not_found", "tag_not_found") {
		t.Errorf("notes.get errors: %v, want the errors of both resources", got)
	}
}

// TestGenericOutputSchemas: an instance of a generic type is a schema named
// after the type and its arguments, and a generic alias takes the name of the
// type that it stands for. page.Result keeps the Go names of its fields.
func TestGenericOutputSchemas(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f[domain] += "\n// Item wraps one value.\ntype Item[T any] struct {\n\t// Value is the wrapped value.\n\tValue T `json:\"value\"`\n}\n"
	f.Replace(t, rest, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/page\"\n\t\"example.com/notes/internal/domain\"\n")
	f.Replace(t, rest, "func (h *NoteHandler) GetNote(ctx context.Context, in GetNoteInput) (Note, error) {\n\tn, err := h.notes.Note(ctx, in.ID)\n\tif err != nil {\n\t\treturn Note{}, err\n\t}\n\treturn Note{ID: n.ID, Text: n.Text}, nil\n}",
		"func (h *NoteHandler) GetNote(ctx context.Context, in GetNoteInput) (domain.Item[Note], error) {\n\tn, err := h.notes.Note(ctx, in.ID)\n\tif err != nil {\n\t\treturn domain.Item[Note]{}, err\n\t}\n\treturn domain.Item[Note]{Value: Note{ID: n.ID, Text: n.Text}}, nil\n}")
	f[rest] += "\n// Page is a page of results.\ntype Page[T any] = page.Result[T]\n" + `
// CreateNotesInput is the input of CreateNotes.
type CreateNotesInput struct {
	// Body holds the notes.
	Body Page[Note] ` + "`body:\"\"`" + `
}

// CreateNotes adds notes.
//
//dovela:route POST /notes
func (h *NoteHandler) CreateNotes(ctx context.Context, in CreateNotesInput) (Page[Note], error) {
	return in.Body, nil
}
`
	res := run(t, f)
	clean(t, res)
	get, create := endpoint(res.Manifest, "notes.get"), endpoint(res.Manifest, "notes.create")
	if get == nil || create == nil {
		t.Fatalf("endpoints: %+v", res.Manifest.Endpoints)
	}
	if get.Output == nil || get.Output.Name != "ItemOfNote" {
		t.Errorf("notes.get output: %+v, want ItemOfNote", get.Output)
	}
	for _, ref := range []*model.TypeRef{create.Output, create.Body} {
		if ref == nil || ref.Name != "ResultOfNote" {
			t.Errorf("notes.create: %+v, want ResultOfNote", ref)
		}
	}
	i := slices.IndexFunc(res.Manifest.Schemas, func(s model.Schema) bool { return s.Name == "ResultOfNote" })
	if i < 0 {
		t.Fatalf("no ResultOfNote schema: %+v", res.Manifest.Schemas)
	}
	var names []string
	for _, p := range res.Manifest.Schemas[i].Properties {
		names = append(names, p.Name)
	}
	if !hasAll(names, "Items", "Total", "Page") || len(names) != 3 {
		t.Errorf("ResultOfNote properties: %v, want Items, Total and Page", names)
	}
	if slices.ContainsFunc(res.Manifest.Schemas, func(s model.Schema) bool { return s.Name == "PageOfNote" }) {
		t.Error("the schema takes the name of the alias")
	}
}

// TestDefaultIDsOfSpanishNames: the default IDs and tags come from English
// plurals. The docs quote these IDs, and default IDs never change within a
// major version (docs/COMPATIBILITY.md).
func TestDefaultIDsOfSpanishNames(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	for _, h := range []struct{ typ, method, path string }{
		{"ClientesHandler", "GetClientes", "/clientes/{id}"},
		{"ClienteHandler", "ObtenerCliente", "/cliente/{id}"},
		{"SucursalHandler", "ListarSucursales", "/sucursales/{id}"},
	} {
		f[rest] += `
// ` + h.typ + ` serves notes under another name.
type ` + h.typ + ` struct {
	notes ports.Notes
}

// New` + h.typ + ` returns the endpoints.
func New` + h.typ + `(notes ports.Notes) *` + h.typ + ` {
	return &` + h.typ + `{notes: notes}
}

// ` + h.method + ` returns one note.
//
//dovela:route GET ` + h.path + `
func (h *` + h.typ + `) ` + h.method + `(ctx context.Context, in GetNoteInput) (Note, error) {
	n, err := h.notes.Note(ctx, in.ID)
	if err != nil {
		return Note{}, err
	}
	return Note{ID: n.ID, Text: n.Text}, nil
}
`
	}
	res := run(t, f)
	clean(t, res)
	for _, want := range []struct{ path, id, tag string }{
		{"/clientes/{id}", "clienteses.get", "Clienteses"},
		{"/cliente/{id}", "clientes.obtener", "Clientes"},
		{"/sucursales/{id}", "sucursals.listar_sucursales", "Sucursals"},
	} {
		i := slices.IndexFunc(res.Manifest.Endpoints, func(ep model.Endpoint) bool { return ep.Path == want.path })
		if i < 0 {
			t.Errorf("no endpoint %s", want.path)
			continue
		}
		if ep := res.Manifest.Endpoints[i]; ep.ID != want.id || ep.Tag != want.tag {
			t.Errorf("%s: ID %q and tag %q, want %q and %q", want.path, ep.ID, ep.Tag, want.id, want.tag)
		}
	}
}
