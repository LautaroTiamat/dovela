// Package testmod builds throwaway Go modules that follow Dovela's
// conventions, for the analyzer, code generator and UI tests. Base returns a
// small valid application; tests mutate a copy of it to provoke one rule at a
// time.
package testmod

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Module is the module path of the generated applications.
const Module = "example.com/notes"

// Files maps a slash-separated path, relative to the module root, to its
// content.
type Files map[string]string

// Base returns a valid application: one endpoint, one use case, one inbound
// and one outbound port, an in-memory adapter and a domain error.
func Base() Files {
	return Files{
		"dovela.json": `{
  "version": 1,
  "app": {"name": "Notes", "version": "0.1.0", "description": "Notes for tests."},
  "output": "internal/dovelagen",
  "layers": {
    "domain": ["internal/domain"],
    "ports": ["internal/ports"],
    "application": ["internal/app"],
    "inbound": ["internal/rest"],
    "outbound": ["internal/memory"]
  },
  "security": {"default": "apikey", "apiKeyHeader": "X-API-Key"}
}
`,
		"internal/domain/note.go": `// Package domain holds notes.
package domain

import "github.com/LautaroTiamat/dovela/fault"

// ErrNoteNotFound is returned when no note has the ID.
var ErrNoteNotFound = fault.NotFound("note_not_found", "The note does not exist.")

// Note is a short text.
type Note struct {
	ID   int64
	Text string
}
`,
		"internal/ports/ports.go": `// Package ports declares the boundaries of the application.
package ports

import (
	"context"

	"example.com/notes/internal/domain"
)

// Notes manages notes.
type Notes interface {
	// Note returns one note.
	Note(ctx context.Context, id int64) (*domain.Note, error)
}

// NoteStore stores notes.
type NoteStore interface {
	// Find loads a note or fails with ErrNoteNotFound.
	Find(ctx context.Context, id int64) (*domain.Note, error)
}
`,
		"internal/app/service.go": `// Package app holds the use cases.
package app

import (
	"context"

	"example.com/notes/internal/domain"
	"example.com/notes/internal/ports"
)

// Service implements the Notes use cases.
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
}
`,
		"internal/memory/store.go": `// Package memory stores notes in memory.
package memory

import (
	"context"

	"example.com/notes/internal/domain"
)

// Store keeps notes in a map.
type Store struct {
	notes map[int64]domain.Note
}

// NewStore returns a store with one note.
func NewStore() *Store {
	return &Store{notes: map[int64]domain.Note{1: {ID: 1, Text: "hello"}}}
}

// Find loads a note.
func (s *Store) Find(ctx context.Context, id int64) (*domain.Note, error) {
	n, ok := s.notes[id]
	if !ok {
		return nil, domain.ErrNoteNotFound
	}
	return &n, nil
}
`,
		"internal/rest/notes.go": `// Package rest exposes notes over HTTP.
package rest

import (
	"context"

	"example.com/notes/internal/ports"
)

// NoteHandler serves the note endpoints.
type NoteHandler struct {
	notes ports.Notes
}

// NewNoteHandler returns the note endpoints.
func NewNoteHandler(notes ports.Notes) *NoteHandler {
	return &NoteHandler{notes: notes}
}

// Note is a note as the API returns it.
type Note struct {
	// ID identifies the note.
	ID int64 ` + "`json:\"id\" example:\"1\"`" + `
	// Text of the note.
	Text string ` + "`json:\"text\" example:\"hello\"`" + `
}

// GetNoteInput is the input of GetNote.
type GetNoteInput struct {
	// ID of the note.
	ID int64 ` + "`path:\"id\" validate:\"min=1\"`" + `
}

// GetNote returns one note.
//
//dovela:route GET /notes/{id}
func (h *NoteHandler) GetNote(ctx context.Context, in GetNoteInput) (Note, error) {
	n, err := h.notes.Note(ctx, in.ID)
	if err != nil {
		return Note{}, err
	}
	return Note{ID: n.ID, Text: n.Text}, nil
}
`,
	}
}

// Clone returns a copy of f that can be changed without touching f.
func (f Files) Clone() Files {
	c := make(Files, len(f))
	for k, v := range f {
		c[k] = v
	}
	return c
}

// Replace replaces the single occurrence of old in path, failing the test
// when old is not there exactly once.
func (f Files) Replace(t testing.TB, path, old, new string) {
	t.Helper()
	if n := strings.Count(f[path], old); n != 1 {
		t.Fatalf("testmod: %q occurs %d times in %s", old, n, path)
	}
	f[path] = strings.Replace(f[path], old, new, 1)
}

// Root is the absolute path of the Dovela repository.
func Root() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(filepath.Dir(filepath.Dir(file)))
}

// Write writes f as a module in a new temporary directory and returns it.
// The module requires Dovela through a replace directive that points at this
// repository. Extra lines are appended to go.mod (for more replaces).
func Write(t testing.TB, f Files, gomodExtra ...string) string {
	t.Helper()
	dir := t.TempDir()
	root := filepath.ToSlash(Root())
	gomod := "module " + Module + "\n\ngo 1.26.0\n\nrequire github.com/LautaroTiamat/dovela v1.0.0\n\n" +
		"replace github.com/LautaroTiamat/dovela => " + root + "\n"
	for _, l := range gomodExtra {
		gomod += l + "\n"
	}
	sum, err := os.ReadFile(filepath.Join(Root(), "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	all := f.Clone()
	if _, ok := all["go.mod"]; !ok {
		all["go.mod"] = gomod
	}
	if _, ok := all["go.sum"]; !ok {
		all["go.sum"] = string(sum)
	}
	for p, content := range all {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
