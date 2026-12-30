package codegen_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The output of v1.2.0, kept in testdata/v120: the manifest, the OpenAPI
// document, the routes and the trace decorators that the release generated
// for the applications of v120Fixtures. An application that uses nothing
// that a later release of v1 adds must get the same files from it.
//
// The files were written by the commands of v1.2.0 itself: its tree (git
// archive v1.2.0) with a test in internal/codegen that ran analyzer.Run with
// Version "test" and codegen.Generate on the same four applications, and
// wrote every generated file. The fixtures are the ones of that release:
// TestV120FixturesUseNoNewDirective keeps them so.

// v120Fixtures are the applications of the comparison, by the name of their
// directory in testdata/v120.
func v120Fixtures(t *testing.T) map[string]testmod.Files {
	breakers := testmod.Base()
	breakers.Replace(t, "dovela.json", `"security":`, "\"resilience\": {\"breakers\": true},\n  \"security\":")
	return map[string]testmod.Files{"base": testmod.Base(), "files": filesApp(), "uploads": uploadsApp(), "breakers": breakers}
}

// v120Files are the generated files of the comparison, with their kind for
// stripV130. zz_dovela_app.go is not one of them: it carries the generation
// of the code, which changes with every release that adds to it.
var v120Files = map[string]string{
	"dovela.manifest.json": "manifest",
	"dovela.openapi.json":  "openapi",
	"zz_dovela_routes.go":  "routes",
	"zz_dovela_trace.go":   "trace",
}

// addition is something that v1.3.0 adds to a generated file of every
// application, also one that uses no new feature. For the manifest and the
// OpenAPI document, path is a path of keys separated by "|", where "*" is
// every key of an object or every element of a list, and the key that the
// path ends in is removed. For the Go files, path is a regular expression,
// and the lines that match are removed.
type addition struct{ kind, path string }

// v130Additions is the list of them. It is empty: no release after v1.2.0
// changed the output of an application that turns nothing on. A lane whose
// specification lets a key change for every application adds its entry here,
// and nowhere else, so that this file is the one place that says what the
// output of an existing application may gain.
var v130Additions = []addition{}

// stripV130 removes from a generated file what v1.3.0 adds to the output of
// an application that uses no new feature. kind is "manifest", "openapi",
// "routes" or "trace". A kind without additions is returned as it is, and the
// comparison is then byte for byte; a JSON document with additions is
// returned in a canonical form, so both sides of a comparison go through it.
func stripV130(t *testing.T, kind string, doc []byte) []byte {
	t.Helper()
	return strip(t, v130Additions, kind, doc)
}

func strip(t *testing.T, additions []addition, kind string, doc []byte) []byte {
	t.Helper()
	var mine []addition
	for _, a := range additions {
		if a.kind == kind {
			mine = append(mine, a)
		}
	}
	if len(mine) == 0 {
		return doc
	}
	if kind == "routes" || kind == "trace" {
		lines := strings.SplitAfter(string(doc), "\n")
		for _, a := range mine {
			re := regexp.MustCompile(a.path)
			lines = slices.DeleteFunc(lines, func(line string) bool { return re.MatchString(strings.TrimSuffix(line, "\n")) })
		}
		return []byte(strings.Join(lines, ""))
	}
	var v any
	if err := json.Unmarshal(doc, &v); err != nil {
		t.Fatalf("%s: %v", kind, err)
	}
	for _, a := range mine {
		remove(v, strings.Split(a.path, "|"))
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// remove deletes from v the key that path ends in.
func remove(v any, path []string) {
	switch x := v.(type) {
	case []any:
		if path[0] == "*" {
			for _, e := range x {
				step(e, path)
			}
		}
	case map[string]any:
		if path[0] == "*" {
			for key, e := range x {
				if len(path) == 1 {
					delete(x, key)
					continue
				}
				remove(e, path[1:])
			}
			return
		}
		if len(path) == 1 {
			delete(x, path[0])
			return
		}
		remove(x[path[0]], path[1:])
	}
}

// step moves past the element of a list.
func step(e any, path []string) {
	if len(path) > 1 {
		remove(e, path[1:])
	}
}

// The applications of v1.2.0 get from this release the files that v1.2.0
// generated for them, but for what v130Additions lists.
func TestV120OutputKept(t *testing.T) {
	t.Parallel()
	for name, f := range v120Fixtures(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, f), Version: "test"})
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range res.Diagnostics {
				// Also no new warning: v1.2.0 reported nothing on them.
				t.Errorf("unexpected diagnostic: %s", d)
			}
			out, err := codegen.Generate(res)
			if err != nil {
				t.Fatal(err)
			}
			seen := 0
			for _, file := range out.Files {
				kind, compared := v120Files[file.Name]
				if !compared {
					if file.Name != "zz_dovela_app.go" {
						t.Errorf("%s is a file that v1.2.0 did not generate", file.Name)
					}
					continue
				}
				seen++
				golden := file.Name
				if strings.HasSuffix(golden, ".go") {
					golden += ".golden"
				}
				want, err := os.ReadFile(filepath.Join("testdata", "v120", name, golden))
				if err != nil {
					t.Fatal(err)
				}
				if got, want := stripV130(t, kind, file.Data), stripV130(t, kind, want); !bytes.Equal(got, want) {
					t.Errorf("%s differs from the one that v1.2.0 generated:\n%s", file.Name, firstDifference(got, want))
				}
			}
			if seen != len(v120Files) {
				t.Errorf("%d of the %d files of v1.2.0 were generated", seen, len(v120Files))
			}
		})
	}
}

// firstDifference shows the first lines in which two files differ.
func firstDifference(got, want []byte) string {
	g, w := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	for i := range max(len(g), len(w)) {
		var a, b string
		if i < len(g) {
			a = g[i]
		}
		if i < len(w) {
			b = w[i]
		}
		if a != b {
			return "line " + strconv.Itoa(i+1) + ":\n now:    " + a + "\n v1.2.0: " + b
		}
	}
	return "no line differs"
}

// v120Directives are the directives of v1.2.0.
var v120Directives = strings.Fields("route security scope tag status response header id deprecated nosimulate noidempotency file accepts ignore primary step shared trustedsql public logsafe returns unreached")

var directiveName = regexp.MustCompile(`//dovela:([A-Za-z0-9_]+)`)

// The comparison says something only while its applications are the ones of
// v1.2.0: they use no directive that a later release adds, no setting of
// dovela.json that one adds, and the goldens are the files of that release.
func TestV120FixturesUseNoNewDirective(t *testing.T) {
	for name, f := range v120Fixtures(t) {
		for file, text := range f {
			for _, m := range directiveName.FindAllStringSubmatch(text, -1) {
				if !slices.Contains(v120Directives, m[1]) {
					t.Errorf("%s: %s uses //dovela:%s, which v1.2.0 did not have", name, file, m[1])
				}
			}
		}
		for _, key := range []string{`"schemas"`} {
			if strings.Contains(f["dovela.json"], key) {
				t.Errorf("%s: dovela.json has %s, which v1.2.0 did not have", name, key)
			}
		}
		manifest, err := os.ReadFile(filepath.Join("testdata", "v120", name, "dovela.manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(manifest, []byte(`"generator": "dovela test"`)) || bytes.Contains(manifest, []byte("\r")) {
			t.Errorf("%s: the manifest of testdata is not the one that the test of v1.2.0 wrote", name)
		}
	}
}

// stripV130 removes what its list names and nothing else.
func TestStripV130(t *testing.T) {
	const doc = `{"generator":"dovela 1","errors":[{"code":"a","extensions":[{"name":"x"}]},{"code":"b"}],
		"components":{"examples":{"problem.a":{}},"schemas":{"A":{"examples":[1]}}},
		"paths":{"/a":{"get":{"responses":{"404":{"content":{"application/problem+json":{"schema":{},"examples":{}},"application/json":{"examples":{}}}}}}}}}`
	additions := []addition{
		{"manifest", "generator"}, {"manifest", "errors|*|extensions"}, {"manifest", "missing|*|key"},
		{"openapi", "components|examples"}, {"openapi", "paths|*|*|responses|*|content|application/problem+json|examples"},
		{"routes", `^\s*AnyScopes:`},
	}
	for kind, want := range map[string]string{
		"manifest": `{"components":{"examples":{"problem.a":{}},"schemas":{"A":{"examples":[1]}}},"errors":[{"code":"a"},{"code":"b"}],"paths":{"/a":{"get":{"responses":{"404":{"content":{"application/json":{"examples":{}},"application/problem+json":{"examples":{},"schema":{}}}}}}}}}`,
		"openapi":  `{"components":{"schemas":{"A":{"examples":[1]}}},"errors":[{"code":"a","extensions":[{"name":"x"}]},{"code":"b"}],"generator":"dovela 1","paths":{"/a":{"get":{"responses":{"404":{"content":{"application/json":{"examples":{}},"application/problem+json":{"schema":{}}}}}}}}}`,
	} {
		var compact bytes.Buffer
		if err := json.Compact(&compact, strip(t, additions, kind, []byte(doc))); err != nil {
			t.Fatal(err)
		}
		if compact.String() != want {
			t.Errorf("%s:\n%s\n%s", kind, compact.String(), want)
		}
	}
	if got := strip(t, additions, "routes", []byte("a\n\tAnyScopes: nil,\nb\n")); string(got) != "a\nb\n" {
		t.Errorf("routes: %q", got)
	}
	// A kind without additions is not touched, and neither is any kind while
	// the list is empty, as it is.
	if got := strip(t, additions, "trace", []byte(doc)); string(got) != doc {
		t.Error("a kind without additions changed")
	}
	if len(v130Additions) != 0 {
		return
	}
	for _, kind := range []string{"manifest", "openapi", "routes", "trace"} {
		if got := stripV130(t, kind, []byte(doc)); string(got) != doc {
			t.Errorf("%s changed", kind)
		}
	}
}
