package dovela

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// scannedName matches the files that code scanners read as the containers,
// the pipelines or the infrastructure of the project where they find them.
var scannedName = regexp.MustCompile(`(?i)(dockerfile|containerfile|compose|jenkinsfile|chart|kustomization|\.ya?ml$|\.ya?ml\.|\.tf$|\.tf\.|\.tfvars|\.hcl$|\.bicep$)`)

// "go mod vendor" copies every file of the package directories that an
// application uses, and the files that those packages embed. None of them may
// look like a container build or a pipeline: scanners would report it as a
// finding of the application.
func TestVendoredFilesAreNotScanned(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"Dockerfile": true, "Dockerfile.tmpl": true, "api.dockerfile": true, "docker-compose.yml.tmpl": true, "ci.yaml": true, "main.tf": true,
		"image.tmpl": false, "services.tmpl": false, "README.md": false, "dovela.json.tmpl": false, "compress.go": false,
	} {
		if scannedName.MatchString(name) != want {
			t.Fatalf("scannedName on %s: want %v", name, want)
		}
	}
	packages := map[string]bool{}
	var others []string
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// examples, site and scripts are never imported by an application.
			switch {
			case p == "examples", p == "site", p == "scripts", d.Name() == "testdata", p != "." && strings.HasPrefix(d.Name(), ".") && !strings.Contains(p, "template"):
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".go") {
			if !strings.HasSuffix(p, "_test.go") {
				packages[filepath.Dir(p)] = true
			}
			return nil
		}
		others = append(others, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, p := range others {
		// Below a package it may be embedded; the root is a package too, and
		// only its own files count.
		vendored := filepath.Dir(p) == "."
		for d := filepath.Dir(p); d != "."; d = filepath.Dir(d) {
			vendored = vendored || packages[d]
		}
		if !vendored {
			continue
		}
		checked++
		if scannedName.MatchString(filepath.Base(p)) {
			t.Errorf("%s reaches the vendor directory of applications, where scanners read it as theirs: rename it or move it out of the package", filepath.ToSlash(p))
		}
	}
	if checked < 20 {
		t.Errorf("only %d files checked", checked)
	}
}
