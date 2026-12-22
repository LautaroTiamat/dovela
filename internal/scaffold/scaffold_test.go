package scaffold

import (
	"bytes"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func data(t *testing.T) Data {
	t.Helper()
	d, err := NewData("/work/My Tasks", "example.com/team/my-tasks", "1.2.3", "v1.31.2")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestNewData(t *testing.T) {
	d := data(t)
	want := Data{Module: "example.com/team/my-tasks", Name: "my-tasks", Title: "My tasks", DBName: "my_tasks", Version: "1.2.3", GORM: "v1.31.2"}
	if d != want {
		t.Errorf("got %+v, want %+v", d, want)
	}
	if d, err := NewData("orders", "", "1.0.0", "v1"); err != nil || d.Module != "orders" {
		t.Errorf("the module defaults to the name: %+v %v", d, err)
	}
	if d, err := NewData("master", "", "1.0.0", "v1"); err != nil || d.DBName != "master_db" {
		t.Errorf("the database of SQL Server itself: %+v %v", d, err)
	}
	for _, dir := range []string{"123", "---", "ñ", strings.Repeat("a", 42)} {
		if _, err := NewData(dir, "", "1.0.0", "v1"); err == nil {
			t.Errorf("directory %q accepted", dir)
		}
	}
	for _, m := range []string{"a b", "../x", "x/../y", "x//y", "/x", "x\ny", strings.Repeat("m", 201)} {
		if _, err := NewData("tasks", m, "1.0.0", "v1"); err == nil {
			t.Errorf("module %q accepted", m)
		}
	}
}

func TestFiles(t *testing.T) {
	files, err := Files(data(t))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, f := range files {
		seen[f.Path] = true
		if strings.HasSuffix(f.Path, ".tmpl") || bytes.Contains(f.Content, []byte("<no value>")) {
			t.Errorf("%s: not rendered", f.Path)
		}
		if bytes.Contains(f.Content, []byte("\r")) {
			t.Errorf("%s: has CR line endings", f.Path)
		}
		if strings.HasSuffix(f.Path, ".sh") != (f.Mode == 0o755) {
			t.Errorf("%s: mode %v", f.Path, f.Mode)
		}
		if strings.HasSuffix(f.Path, ".go") {
			if _, err := parser.ParseFile(token.NewFileSet(), f.Path, f.Content, parser.ParseComments); err != nil {
				t.Errorf("%s: %v", f.Path, err)
			}
			if formatted, err := format.Source(f.Content); err == nil && !bytes.Equal(formatted, f.Content) {
				t.Errorf("%s is not gofmt-formatted", f.Path)
			}
			if !bytes.Contains(f.Content, []byte("example.com/team/my-tasks/internal")) && strings.HasPrefix(f.Path, "internal/") && !strings.HasPrefix(f.Path, "internal/domain") {
				t.Errorf("%s does not import the module's packages", f.Path)
			}
		}
	}
	for _, p := range []string{"go.mod", "dovela.json", ".env.example", ".gitignore", ".gitattributes", ".dockerignore", "Dockerfile", "docker-compose.yml", "README.md", "cmd/api/main.go", "db/migrate.sh", "deploy/secrets.sh"} {
		if !seen[p] {
			t.Errorf("missing %s", p)
		}
	}
}

func TestWrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my-tasks")
	files, err := Write(dir, data(t))
	if err != nil || len(files) == 0 {
		t.Fatalf("write: %d files, %v", len(files), err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err != nil || !bytes.HasPrefix(b, []byte("module example.com/team/my-tasks\n")) {
		t.Errorf("go.mod: %s %v", b, err)
	}
	if _, err := Write(dir, data(t)); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("wrote over a project: %v", err)
	}
}
