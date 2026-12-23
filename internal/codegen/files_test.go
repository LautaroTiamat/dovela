package codegen_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// filesApp is the test application with two endpoints that answer with
// files: one returns dovela.File, the other dovela.Response[dovela.File].
func filesApp() testmod.Files {
	f := testmod.Base()
	f["internal/rest/files.go"] = `package rest

import (
	"context"
	"net/http"

	"github.com/LautaroTiamat/dovela"
)

// ExportNotes returns the notes as a CSV file.
//
//dovela:route GET /notes/export
//dovela:file text/csv application/pdf
func (h *NoteHandler) ExportNotes(ctx context.Context) (dovela.File, error) {
	return dovela.File{Name: "notes.csv", ContentType: "text/csv; charset=utf-8", Data: []byte("id,text\n1,hello\n")}, nil
}

// NoteLabel returns the label of the notes as a PDF.
//
//dovela:route GET /notes/label
//dovela:file application/pdf
//dovela:header ETag Version of the label.
//dovela:header Cache-Control How the label may be cached.
func (h *NoteHandler) NoteLabel(ctx context.Context) (dovela.Response[dovela.File], error) {
	return dovela.Response[dovela.File]{
		Header: http.Header{"Etag": {` + "`" + `"v1"` + "`" + `}, "Cache-Control": {"private, no-cache"}},
		Body:   dovela.File{Name: "label.pdf", ContentType: "application/pdf", Data: []byte("%PDF-1.7"), Inline: true},
	}, nil
}
`
	return f
}

// filesE2E calls both file endpoints of filesApp through the generated
// server.
const filesE2E = `package e2e_test

import (
	"net/http/httptest"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)

const key = "test-key-0123456789-0123456789-0123456789"

func TestFiles(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path, inm string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-API-Key", key)
		if inm != "" {
			r.Header.Set("If-None-Match", inm)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}
	w := get("/notes/export", "")
	if w.Code != 200 || w.Body.String() != "id,text\n1,hello\n" || w.Header().Get("Content-Type") != "text/csv; charset=utf-8" ||
		w.Header().Get("Content-Length") != "16" || w.Header().Get("Content-Disposition") != ` + "`" + `attachment; filename="notes.csv"` + "`" + ` {
		t.Errorf("export: %d %v %q", w.Code, w.Header(), w.Body)
	}
	w = get("/notes/label", "")
	if w.Code != 200 || w.Body.String() != "%PDF-1.7" || w.Header().Get("Content-Disposition") != ` + "`" + `inline; filename="label.pdf"` + "`" + ` ||
		w.Header().Get("Cache-Control") != "private, no-cache" || w.Header().Get("Etag") != ` + "`" + `"v1"` + "`" + ` {
		t.Errorf("label: %d %v %q", w.Code, w.Header(), w.Body)
	}
	w = get("/notes/label", ` + "`" + `"v1"` + "`" + `)
	if w.Code != 304 || w.Body.Len() != 0 || w.Header().Get("Content-Disposition") != "" || w.Header().Get("Content-Type") != "" {
		t.Errorf("not modified: %d %v %q", w.Code, w.Header(), w.Body)
	}
}
`

// Generated code answers a file with dovela.ServeFile, with the declared
// types, and the module builds and serves the files.
func TestGeneratedFileRoute(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	f := filesApp()
	f["internal/e2e/e2e_test.go"] = filesE2E
	dir := testmod.Write(t, f)
	out := generate(t, dir)
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	routes, err := os.ReadFile(dir + "/internal/dovelagen/zz_dovela_routes.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`return dovela.ServeFile(w, r, 200, 0, nil, out, "text/csv", "application/pdf")`,
		`return dovela.ServeFile(w, r, 200, out.Status, out.Header, out.Body, "application/pdf")`,
	} {
		if !strings.Contains(string(routes), want) {
			t.Errorf("the routes lack %s:\n%s", want, routes)
		}
	}
	cmd := exec.Command(gobin, "test", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test in the generated module failed: %v\n%s", err, b)
	}
}
