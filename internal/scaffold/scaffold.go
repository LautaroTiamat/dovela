// Package scaffold writes a new Dovela project: a service with one resource
// (tasks) that shows every convention, SQL Server, migrations and Docker. It
// backs `dovela new`.
package scaffold

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"text/template"
	"unicode"
)

//go:embed all:template
var templates embed.FS

// renamed are the templates whose name is not the one of the file they write.
// "go mod vendor" copies the templates into the applications that vendor
// Dovela, and scanners take a file named after a Dockerfile or a Compose file
// for one of the application.
var renamed = map[string]string{
	"image":    "Dockerfile",
	"services": "docker-compose.yml",
}

// Data fills the templates.
type Data struct {
	Module  string // Go module path
	Name    string // short name: lower case letters, digits and dashes
	Title   string // display name, for the docs
	DBName  string // database name: Name with underscores
	Version string // Dovela version, without the "v"
	GORM    string // GORM version, with the "v"
}

var (
	nameRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)
	moduleRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~-]*(/[A-Za-z0-9._~-]+)*$`)
)

// NewData derives the template data of a project created in dir. An empty
// module defaults to the directory name.
func NewData(dir, module, version, gorm string) (Data, error) {
	base := filepath.Base(filepath.Clean(dir))
	name := strings.Trim(strings.Map(func(r rune) rune {
		r = unicode.ToLower(r)
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, base), "-")
	for strings.Contains(name, "--") {
		name = strings.ReplaceAll(name, "--", "-")
	}
	if !nameRe.MatchString(name) {
		return Data{}, fmt.Errorf("the directory name %q must start with a letter and use letters, digits and dashes (at most 41)", base)
	}
	if module == "" {
		module = name
	}
	if !moduleRe.MatchString(module) || strings.Contains(module, "..") || len(module) > 200 {
		return Data{}, fmt.Errorf("invalid module path %q", module)
	}
	db := strings.ReplaceAll(name, "-", "_")
	if slices.Contains([]string{"master", "model", "msdb", "tempdb"}, db) {
		db += "_db" // the first ones belong to SQL Server
	}
	title := strings.ReplaceAll(name, "-", " ")
	title = strings.ToUpper(title[:1]) + title[1:]
	return Data{
		Module: module, Name: name, Title: title,
		DBName: db, Version: version, GORM: gorm,
	}, nil
}

// File is a file of the new project.
type File struct {
	Path    string // slash-separated, relative to the project
	Content []byte
	Mode    os.FileMode
}

// Files renders the project.
func Files(d Data) ([]File, error) {
	var out []File
	err := fs.WalkDir(templates, "template", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		raw, err := templates.ReadFile(p)
		if err != nil {
			return err
		}
		t, err := template.New(p).Option("missingkey=error").Parse(string(raw))
		if err != nil {
			return err
		}
		var b bytes.Buffer
		if err := t.Execute(&b, d); err != nil {
			return err
		}
		rel := strings.TrimSuffix(strings.TrimPrefix(p, "template/"), ".tmpl")
		if name, ok := renamed[rel]; ok {
			rel = name
		}
		mode := os.FileMode(0o644)
		if path.Ext(rel) == ".sh" {
			mode = 0o755
		}
		out = append(out, File{Path: rel, Content: b.Bytes(), Mode: mode})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

// Write renders the project into dir, which must not exist or be empty.
func Write(dir string, d Data) ([]File, error) {
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return nil, fmt.Errorf("%s is not empty; choose a new directory", dir)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	files, err := Files(d)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, f.Content, f.Mode); err != nil {
			return nil, err
		}
	}
	return files, nil
}
