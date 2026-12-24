package codegen_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// uploadsApp is the test application with an endpoint that takes a file as
// its body, next to a query parameter with a rule.
func uploadsApp() testmod.Files {
	f := testmod.Base()
	f["internal/rest/uploads.go"] = `package rest

import (
	"context"
	"strconv"

	"github.com/LautaroTiamat/dovela"
)

// ImportNotesInput is the input of ImportNotes.
type ImportNotesInput struct {
	// File is the file of notes.
	File dovela.Upload ` + "`body:\"\"`" + `
	// Limit is the most notes to read.
	Limit int ` + "`query:\"limit\" default:\"10\" validate:\"min=1,max=100\"`" + `
}

// ImportResult describes the file received.
type ImportResult struct {
	// Name of the file.
	Name string ` + "`json:\"name\"`" + `
	// Type of the file.
	Type string ` + "`json:\"type\"`" + `
	// Size of the file.
	Size string ` + "`json:\"size\"`" + `
}

// ImportNotes reads a file of notes.
//
//dovela:route POST /notes/import
//dovela:accepts text/csv application/pdf
func (h *NoteHandler) ImportNotes(ctx context.Context, in ImportNotesInput) (ImportResult, error) {
	return ImportResult{Name: in.File.Name, Type: in.File.ContentType, Size: strconv.Itoa(len(in.File.Data))}, nil
}
`
	return f
}

// uploadsE2E calls the upload endpoint of uploadsApp through the generated
// server.
const uploadsE2E = `package e2e_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)

const key = "test-key-0123456789-0123456789-0123456789"

func TestUploads(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	post := func(query, ct, cd, body string) (int, map[string]string) {
		r := httptest.NewRequest("POST", "/notes/import"+query, strings.NewReader(body))
		r.Header.Set("X-API-Key", key)
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		if cd != "" {
			r.Header.Set("Content-Disposition", cd)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		got := map[string]string{}
		for k, v := range out {
			if s, ok := v.(string); ok {
				got[k] = s
			}
		}
		return w.Code, got
	}
	code, out := post("", "Text/CSV; Charset=UTF-8", ` + "`" + `attachment; filename="../../etc/notes.csv"` + "`" + `, "id,text\n1,hello\n")
	if code != 200 || out["name"] != "notes.csv" || out["type"] != "text/csv; charset=UTF-8" || out["size"] != "16" {
		t.Errorf("upload: %d %v", code, out)
	}
	if code, out := post("", "application/json", "", "{}"); code != 415 || out["code"] != "unsupported_upload_type" {
		t.Errorf("JSON: %d %v", code, out)
	}
	if code, out := post("", "text/csv", "", ""); code != 400 || out["code"] != "body_required" {
		t.Errorf("empty: %d %v", code, out)
	}
	if code, out := post("?limit=0", "text/csv", "", "x"); code != 400 || out["code"] != "invalid_input" {
		t.Errorf("rule of the query: %d %v", code, out)
	}
}
`

// Generated code reads an upload with dovela.ReadUpload, with the declared
// types, and the module builds and serves it.
func TestGeneratedUploadRoute(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	f := uploadsApp()
	f["internal/e2e/e2e_test.go"] = uploadsE2E
	dir := testmod.Write(t, f)
	out := generate(t, dir)
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	routes, err := os.ReadFile(dir + "/internal/dovelagen/zz_dovela_routes.go")
	if err != nil {
		t.Fatal(err)
	}
	want := `if err := dovela.ReadUpload(r, &in.File, "text/csv", "application/pdf"); err != nil {`
	if !strings.Contains(string(routes), want) || strings.Contains(string(routes), "DecodeJSON") {
		t.Errorf("the routes lack %s, or decode JSON:\n%s", want, routes)
	}
	cmd := exec.Command(gobin, "test", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test in the generated module failed: %v\n%s", err, b)
	}
}
