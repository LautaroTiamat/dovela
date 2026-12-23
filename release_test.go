package dovela

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
)

// TestModulesReleaseTogether keeps the modules of this repository in
// lockstep, as docs/RELEASING.md requires. Every module requires the other Dovela
// modules at this module's Version (dovela new does the same), replaces them
// with their directories so tests run against this commit, and declares the
// same minimum Go version.
//
// Outside a checkout of the repository (in the module cache, which holds the
// root module alone) there is nothing to compare and the test is skipped.
func TestModulesReleaseTogether(t *testing.T) {
	const root = "github.com/LautaroTiamat/dovela"
	own := parseMod(t, "go.mod")
	paths, _ := filepath.Glob(filepath.Join("contrib", "*", "go.mod"))
	examples, _ := filepath.Glob(filepath.Join("examples", "*", "go.mod"))
	nested, _ := filepath.Glob(filepath.Join("messaging", "go.mod"))
	// The site is never tagged, but it builds the docs with this module.
	site, _ := filepath.Glob(filepath.Join("site", "go.mod"))
	nested = append(nested, site...)
	paths = append(append(paths, examples...), nested...)
	if len(paths) == 0 {
		t.Skip("not a checkout of the repository")
	}

	// The directory of every module, by module path.
	dirs := map[string]string{root: "."}
	mods := map[string]*modfile.File{}
	for _, p := range paths {
		f := parseMod(t, p)
		dirs[f.Module.Mod.Path] = filepath.Dir(p)
		mods[p] = f
	}

	for p, f := range mods {
		if f.Go == nil || f.Go.Version != own.Go.Version {
			t.Errorf("%s: go directive must be %s, like the root module", p, own.Go.Version)
		}
		replaced := map[string]string{}
		for _, r := range f.Replace {
			replaced[r.Old.Path] = filepath.Clean(filepath.Join(filepath.Dir(p), r.New.Path))
		}
		for _, r := range f.Require {
			path := r.Mod.Path
			if path != root && !strings.HasPrefix(path, root+"/") {
				continue
			}
			want := "v" + Version
			if r.Mod.Version != want {
				t.Errorf("%s: requires %s %s; it is released as %s", p, path, r.Mod.Version, want)
			}
			if dir, ok := dirs[path]; !ok {
				t.Errorf("%s: requires %s, which is not a module of this repository", p, path)
			} else if replaced[path] != filepath.Clean(dir) {
				t.Errorf("%s: %s must be replaced by its directory %s, so tests run against this commit", p, path, dir)
			}
		}
	}
}

// TestSecurityToolVersions keeps the gosec of CI and of
// scripts/security/security.sh the same, so both judge the code alike
// against scripts/security/baseline.txt. Skipped outside a checkout.
func TestSecurityToolVersions(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("scripts", "security", "security.sh"))
	if err != nil {
		t.Skip("not a checkout of the repository")
	}
	ci, err := os.ReadFile(filepath.Join(".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var version string
	for line := range strings.SplitSeq(string(script), "\n") {
		if v, ok := strings.CutPrefix(line, "gosec_version="); ok {
			version = strings.TrimSpace(v)
		}
	}
	if version == "" {
		t.Fatal("security.sh sets no gosec_version")
	}
	if want := "github.com/securego/gosec/v2/cmd/gosec@" + version + " "; !strings.Contains(string(ci), want) {
		t.Errorf("ci.yml must run %s, the gosec of security.sh", strings.TrimSpace(want))
	}
}

func parseMod(t *testing.T, path string) *modfile.File {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := modfile.Parse(path, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f
}
