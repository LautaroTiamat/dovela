package codegen_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

func generate(t *testing.T, dir string) *codegen.Output {
	t.Helper()
	res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range res.Diagnostics {
		t.Fatalf("unexpected diagnostic: %s", d)
	}
	out, err := codegen.Generate(res)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGenerateIsDeterministic(t *testing.T) {
	t.Parallel()
	dir := testmod.Write(t, testmod.Base())
	a, b := generate(t, dir), generate(t, dir)
	if len(a.Files) != len(b.Files) {
		t.Fatalf("file count differs: %d vs %d", len(a.Files), len(b.Files))
	}
	names := map[string]bool{}
	for i := range a.Files {
		fa, fb := a.Files[i], b.Files[i]
		names[fa.Name] = true
		if fa.Name != fb.Name || !bytes.Equal(fa.Data, fb.Data) {
			t.Errorf("%s differs between two runs", fa.Name)
		}
		if strings.HasSuffix(fa.Name, ".go") && !bytes.HasPrefix(fa.Data, []byte(codegen.Header)) {
			t.Errorf("%s lacks the generated-code header", fa.Name)
		}
	}
	for _, want := range []string{"zz_dovela_app.go", "zz_dovela_routes.go", "zz_dovela_trace.go", "dovela.manifest.json", "dovela.openapi.json"} {
		if !names[want] {
			t.Errorf("%s was not generated", want)
		}
	}
}

func TestStale(t *testing.T) {
	t.Parallel()
	dir := testmod.Write(t, testmod.Base())
	out := generate(t, dir)
	if stale, err := codegen.Stale(out); err != nil || len(stale) == 0 {
		t.Fatalf("before writing: stale = %v, %v; want every file", stale, err)
	}
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	if stale, err := codegen.Stale(out); err != nil || len(stale) != 0 {
		t.Fatalf("after writing: stale = %v, %v; want none", stale, err)
	}
	// Line endings rewritten by a checkout on Windows do not count as changes.
	p := filepath.Join(out.Dir, "zz_dovela_app.go")
	data, _ := os.ReadFile(p)
	_ = os.WriteFile(p, bytes.ReplaceAll(data, []byte("\n"), []byte("\r\n")), 0o644)
	if stale, _ := codegen.Stale(out); len(stale) != 0 {
		t.Errorf("CRLF endings made %v stale", stale)
	}
	_ = os.WriteFile(p, append(data, "// edited\n"...), 0o644)
	if stale, _ := codegen.Stale(out); len(stale) != 1 {
		t.Errorf("a hand edit gave stale = %v, want the edited file", stale)
	}
	// An obsolete generated file is removed on the next write.
	old := filepath.Join(out.Dir, "zz_dovela_old.go")
	_ = os.WriteFile(old, []byte(codegen.Header+"package dovelagen\n"), 0o644)
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("an obsolete generated file was kept")
	}
}

// e2eTest exercises the generated server over HTTP. It is compiled inside the
// generated module, so it proves the generated code builds and behaves.
const e2eTest = `package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)

const key = "test-key-0123456789-0123456789-0123456789"

func TestServer(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	cases := []struct {
		path, key string
		status    int
		contains  string
	}{
		{"/notes/1", "", 401, "invalid_api_key"},
		{"/notes/1", "wrong", 401, "invalid_api_key"},
		{"/notes/1", key, 200, ` + "`" + `"text":"hello"` + "`" + `},
		{"/notes/2", key, 404, "note_not_found"},
		{"/notes/0", key, 400, "invalid_input"},
		{"/notes/abc", key, 400, "invalid_input"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", c.path, nil)
		if c.key != "" {
			r.Header.Set("X-API-Key", c.key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.contains) {
			t.Errorf("GET %s: %d %s, want %d containing %q", c.path, w.Code, w.Body, c.status, c.contains)
		}
		if c.status >= 400 && w.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("GET %s: content type %q, want application/problem+json", c.path, w.Header().Get("Content-Type"))
		}
	}
	var doc map[string]any
	if err := json.Unmarshal(dovelagen.OpenAPI(), &doc); err != nil || doc["openapi"] == nil {
		t.Errorf("OpenAPI() is not an OpenAPI document: %v", err)
	}
	r := httptest.NewRequest("POST", "/notes/1", nil)
	r.Header.Set("X-API-Key", key)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /notes/1: %d, want 405", w.Code)
	}
}
`

func TestGeneratedCodeRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	f := testmod.Base()
	f["internal/e2e/e2e_test.go"] = e2eTest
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
	cmd = exec.Command(gobin, "vet", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go vet in the generated module failed: %v\n%s", err, out)
	}
}

// breakersTest runs the generated server of an application whose outbound
// port fails, with resilience.breakers in dovela.json.
const breakersTest = `package e2e_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)

const key = "test-key-0123456789-0123456789-0123456789"

func TestBreaker(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	s.Breakers.MinCalls = 2
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) (int, string) {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-API-Key", key)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	// Answers of the dependency, however many, keep the breaker closed.
	for i := 0; i < 5; i++ {
		if code, _ := get("/notes/2"); code != 404 {
			t.Fatalf("not found: %d", code)
		}
	}
	// They count as successes: 5 failures after them reach half the calls.
	for i := 0; i < 5; i++ {
		if code, _ := get("/notes/99"); code != 500 {
			t.Fatalf("failing store: %d", code)
		}
	}
	for _, p := range []string{"/notes/99", "/notes/1"} {
		if code, body := get(p); code != 503 || !strings.Contains(body, "dependency_unavailable") {
			t.Errorf("GET %s with the breaker open: %d %s", p, code, body)
		}
	}
}
`

func TestGeneratedBreakersRun(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	f := testmod.Base()
	f.Replace(t, "dovela.json", `"security":`, `"resilience": {"breakers": true},
  "security":`)
	f.Replace(t, "internal/memory/store.go", "\tn, ok := s.notes[id]\n", "\tif id == 99 {\n\t\treturn nil, errors.New(\"dial tcp: connection refused\")\n\t}\n\tn, ok := s.notes[id]\n")
	f.Replace(t, "internal/memory/store.go", "\t\"context\"\n", "\t\"context\"\n\t\"errors\"\n")
	f["internal/e2e/e2e_test.go"] = breakersTest
	dir := testmod.Write(t, f)
	out := generate(t, dir)
	for _, file := range out.Files {
		switch file.Name {
		case "zz_dovela_trace.go":
			src := string(file.Data)
			if !strings.Contains(src, `rt.CircuitStart(ctx, "NoteStore")`) {
				t.Errorf("the outbound port is not guarded:\n%s", src)
			}
			if strings.Count(src, "CircuitStart") != 1 {
				t.Errorf("only outbound ports are guarded:\n%s", src)
			}
		case "dovela.manifest.json":
			if !bytes.Contains(file.Data, []byte(`"dependency_unavailable"`)) {
				t.Error("the manifest does not document dependency_unavailable")
			}
		}
	}
	if err := codegen.Write(out); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gobin, "test", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test in the generated module failed: %v\n%s", err, out)
	}
	cmd = exec.Command(gobin, "vet", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go vet in the generated module failed: %v\n%s", err, out)
	}
}

// Without resilience.breakers the decorators do not change.
func TestNoBreakersByDefault(t *testing.T) {
	t.Parallel()
	out := generate(t, testmod.Write(t, testmod.Base()))
	for _, file := range out.Files {
		if bytes.Contains(file.Data, []byte("CircuitStart")) || bytes.Contains(file.Data, []byte("dependency_unavailable")) || bytes.Contains(file.Data, []byte(`"overloaded"`)) {
			t.Errorf("%s mentions breakers without resilience in dovela.json", file.Name)
		}
	}
}
