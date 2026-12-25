package codegen_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The files under testdata/v120 were written by the generator of release
// v1.2.0 (generation 3) and are never recorded again: they are what an
// application that uses none of the later features must keep getting.

// oldParams is an endpoint with every parameter form of v1.2.0, and a body
// with rules. Its handler answers what it was given.
const oldParams = `package rest

import (
	"context"
	"time"
)

// Level is a basic type with UnmarshalText, which a parameter never calls.
type Level int

// UnmarshalText reads any text as 99.
func (l *Level) UnmarshalText(b []byte) error { *l = 99; return nil }

// OldInput has every parameter form of v1.2.0.
type OldInput struct {
	// NoteID is in the path.
	NoteID int64 ~path:"note_id" validate:"min=1"~
	// Page is optional.
	Page *int ~query:"page"~
	// Tags is a list with a default.
	Tags []string ~query:"tag" default:"a,b" validate:"max=5"~
	// IDs is a list of numbers.
	IDs []int64 ~query:"id"~
	// Caller is a header.
	Caller string ~header:"X-Caller" default:"nobody"~
	// Session is a cookie.
	Session string ~cookie:"sid"~
	// Since is a time.
	Since time.Time ~query:"since"~
	// Until is an optional time.
	Until *time.Time ~header:"X-Until"~
	// Level is read as a number.
	Level Level ~query:"level" default:"1" validate:"max=50"~
	// Levels are read as numbers.
	Levels []Level ~query:"levels"~
	// On is a flag.
	On bool ~query:"on"~
	// Ratio is a float.
	Ratio float64 ~query:"ratio" validate:"max=1"~
	// Count is small.
	Count uint8 ~header:"X-Count"~
}

// OldOutput is what Old was given.
type OldOutput struct {
	// NoteID is in the path.
	NoteID int64 ~json:"note_id"~
	// Page is optional.
	Page *int ~json:"page"~
	// Tags is a list.
	Tags []string ~json:"tags"~
	// IDs is a list of numbers.
	IDs []int64 ~json:"ids"~
	// Caller is a header.
	Caller string ~json:"caller"~
	// Session is a cookie.
	Session string ~json:"session"~
	// Since is a time.
	Since time.Time ~json:"since"~
	// Until is an optional time.
	Until *time.Time ~json:"until"~
	// Level is a number.
	Level int ~json:"level"~
	// Levels are numbers.
	Levels []int ~json:"levels"~
	// On is a flag.
	On bool ~json:"on"~
	// Ratio is a float.
	Ratio float64 ~json:"ratio"~
	// Count is small.
	Count uint8 ~json:"count"~
}

// Old answers its input.
//
//dovela:route GET /old/{note_id}
func (h *NoteHandler) Old(ctx context.Context, in OldInput) (OldOutput, error) {
	out := OldOutput{NoteID: in.NoteID, Page: in.Page, Tags: in.Tags, IDs: in.IDs, Caller: in.Caller, Session: in.Session,
		Since: in.Since, Until: in.Until, Level: int(in.Level), On: in.On, Ratio: in.Ratio, Count: in.Count}
	for _, l := range in.Levels {
		out.Levels = append(out.Levels, int(l))
	}
	return out, nil
}

// OldItem is a line of an order.
type OldItem struct {
	// Qty is how many.
	Qty int ~json:"qty" validate:"min=1"~
}

// OldBody is a body with rules.
type OldBody struct {
	// Title of it.
	Title string ~json:"title" validate:"required,max=5"~
	// Items of it.
	Items []OldItem ~json:"items" validate:"max=3"~
	// Prices by currency.
	Prices map[string]OldItem ~json:"prices" validate:"max=2"~
	// Tags of it.
	Tags []string ~json:"tags" validate:"max=2"~
	// Mail of the buyer.
	Mail string ~json:"mail" validate:"email"~
}

// OldBodyInput is the input of PutOld.
type OldBodyInput struct {
	// Body is the order.
	Body OldBody ~body:""~
}

// PutOld checks a body.
//
//dovela:route POST /old
func (h *NoteHandler) PutOld(ctx context.Context, in OldBodyInput) error { return nil }
`

// oldParamsE2E sends requests to the endpoints of oldParams.
const oldParamsE2E = `package e2e

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)

const key = "test-key-0123456789-0123456789-0123456789"

func TestOldParams(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		method, target, body string
		header               []string
		status               int
		contains             []string
	}{
		// A list is not split on commas, and its default is one element.
		{"GET", "/old/7?tag=a,b&tag=c", "", nil, 200, []string{~"note_id":7~, ~"tags":["a,b","c"]~, ~"caller":"nobody"~, ~"level":1~, ~"page":null~, ~"ids":null~}},
		{"GET", "/old/7", "", nil, 200, []string{~"tags":["a,b"]~}},
		// A basic type with UnmarshalText is read as a number.
		{"GET", "/old/7?level=5&levels=2&levels=3", "", nil, 200, []string{~"level":5~, ~"levels":[2,3]~}},
		{"GET", "/old/7?level=high", "", nil, 400, []string{~"field":"level","rule":"type"~}},
		{"GET", "/old/7?level=51", "", nil, 400, []string{~"field":"level","rule":"max"~}},
		// Times are RFC 3339 date-times; a date alone is refused.
		{"GET", "/old/7?since=2026-01-02T03:04:05Z", "", []string{"X-Until", "2027-01-02T03:04:05Z"}, 200, []string{~"since":"2026-01-02T03:04:05Z"~, ~"until":"2027-01-02T03:04:05Z"~}},
		{"GET", "/old/7?since=2026-01-02", "", nil, 400, []string{~"field":"since","rule":"type"~}},
		{"GET", "/old/7?page=3&id=1&id=x&on=1&ratio=0.5", "", []string{"X-Caller", "ana", "X-Count", "9", "Cookie", "sid=abc"}, 400, []string{~"field":"id[1]","rule":"type"~}},
		{"GET", "/old/7?page=3&id=1&id=2&on=1&ratio=0.5", "", []string{"X-Caller", "ana", "X-Count", "9", "Cookie", "sid=abc"}, 200,
			[]string{~"page":3~, ~"ids":[1,2]~, ~"caller":"ana"~, ~"session":"abc"~, ~"on":true~, ~"ratio":0.5~, ~"count":9~}},
		{"GET", "/old/0?ratio=2", "", []string{"X-Count", "300"}, 400, []string{~"field":"X-Count","rule":"type"~, ~"field":"note_id","rule":"min"~, ~"field":"ratio","rule":"max"~}},
		{"GET", "/old/7?tag=1&tag=2&tag=3&tag=4&tag=5&tag=6", "", nil, 400, []string{~"field":"tag","rule":"max"~}},
		{"POST", "/old", ~{"title":"abc","items":[{"qty":1}],"prices":{"eur":{"qty":2}},"tags":["a",""],"mail":"a@example.com"}~, nil, 204, nil},
		{"POST", "/old", ~{"title":"abcdef","items":[{"qty":1},{"qty":0}],"prices":{"eur":{"qty":0}},"tags":["a","b","c"],"mail":"x"}~, nil, 400,
			[]string{~"field":"title","rule":"max"~, ~"field":"items[1].qty","rule":"min"~, ~"field":"prices[eur].qty","rule":"min"~, ~"field":"tags","rule":"max"~, ~"field":"mail","rule":"email"~}},
	} {
		r := httptest.NewRequest(c.method, c.target, strings.NewReader(c.body))
		r.Header.Set("X-API-Key", key)
		if c.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		for i := 0; i+1 < len(c.header); i += 2 {
			r.Header.Set(c.header[i], c.header[i+1])
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != c.status {
			t.Errorf("%s %s: status %d, want %d: %s", c.method, c.target, w.Code, c.status, w.Body)
		}
		for _, want := range c.contains {
			if !strings.Contains(w.Body.String(), want) {
				t.Errorf("%s %s: the answer lacks %s: %s", c.method, c.target, want, w.Body)
			}
		}
	}
}
`

// oldParamsApp returns the application of the fixture, with its test.
func oldParamsApp() testmod.Files {
	f := testmod.Base()
	f["internal/rest/old.go"] = tick(oldParams)
	f["internal/e2e/e2e_test.go"] = tick(oldParamsE2E)
	return f
}

// v120Dir is where the output of the v1.2.0 generator is kept.
const v120Dir = "testdata/v120"

// sinceV120 removes from a generated manifest what every release changes
// (the name of the generator and the digest of the sources), and from a
// generated Go file the generation of the code. What is left of a manifest,
// an OpenAPI document or a generated file must be what v1.2.0 wrote for an
// application that uses nothing newer. It is the one place that says what may
// differ.
func sinceV120(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	switch {
	case strings.HasSuffix(name, "dovela.manifest.json"):
		var m map[string]json.RawMessage
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		delete(m, "generator")
		delete(m, "source_digest")
		out, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return out
	case strings.HasSuffix(name, ".go"):
		lines := strings.Split(string(data), "\n")
		for i, l := range lines {
			if strings.Contains(l, "rt.EnforceGeneration(") {
				lines[i] = "\t_ = rt.EnforceGeneration(…)"
			}
		}
		return []byte(strings.Join(lines, "\n"))
	}
	return data
}

// keptSinceV120 fails when the generated file name, with the content got,
// differs from what v1.2.0 generated, want, in more than sinceV120 allows.
func keptSinceV120(t *testing.T, name string, got, want []byte) {
	t.Helper()
	g, w := strings.Split(string(sinceV120(t, name, got)), "\n"), strings.Split(string(sinceV120(t, name, want)), "\n")
	for i := 0; i < len(g) || i < len(w); i++ {
		var gl, wl string
		if i < len(g) {
			gl = g[i]
		}
		if i < len(w) {
			wl = w[i]
		}
		if gl != wl {
			t.Errorf("%s differs from what v1.2.0 generated at line %d:\n got: %s\nwant: %s", name, i+1, gl, wl)
			return
		}
	}
}

// TestV120OutputOfOldForms generates the fixtures that use only what v1.2.0
// had, and compares every generated file with the one of v1.2.0: the
// manifest, the OpenAPI document and the code, line by line.
func TestV120OutputOfOldForms(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]testmod.Files{"base": testmod.Base(), "params": oldParamsApp()} {
		out := generate(t, testmod.Write(t, f))
		for _, file := range out.Files {
			want, err := os.ReadFile(filepath.Join(v120Dir, name, file.Name+".golden"))
			if err != nil {
				t.Fatal(err)
			}
			keptSinceV120(t, name+"/"+file.Name, file.Data, want)
		}
		if len(out.Files) != 5 {
			t.Errorf("%s: %d generated files, want 5", name, len(out.Files))
		}
	}
	routes, err := os.ReadFile(filepath.Join(v120Dir, "params", codegen.RoutesFile+".golden"))
	if err != nil {
		t.Fatal(err)
	}
	// The fixture reaches the old code of every parameter form.
	for _, want := range []string{"rt.ParseInt(v, \"note_id\", r.PathValue(\"note_id\"), &in.NoteID)", "rt.Values(q, \"tag\")", "vals = []string{\"a,b\"}",
		"rt.Lookup(q, \"page\")", "r.Header.Get(\"X-Caller\")", "rt.Cookie(v, r, \"sid\")", "rt.ParseTime(v, \"since\", raw, &in.Since)", "rt.ParseInt(v, \"level\", raw, &in.Level)"} {
		if !bytes.Contains(routes, []byte(want)) {
			t.Errorf("the routes of v1.2.0 lack %s", want)
		}
	}
}

// examplesV120 are the SHA-256 of the manifest and of the OpenAPI document
// of each example as release v1.2.0 has them, after sinceV120. The examples
// use nothing newer, so their documents stay the same.
//
// When an example changes on purpose, its documents change with it: remove
// its two lines here in the same change.
var examplesV120 = map[string]string{
	"bookstore/internal/dovelagen/dovela.manifest.json":     "9933d848f91f2fcc2f97a34feb85a18c04ca76105b11dcddc0403a23bb854cb2",
	"bookstore/internal/dovelagen/dovela.openapi.json":      "a281ed6a110cdf1caa787553e8950cabe8efac5a0c97f6c27c63a311f7e0b2c0",
	"bookstore-sql/internal/dovelagen/dovela.manifest.json": "6e5e9e13d9bbec97b85b272f52ce98ff226732ac8a6ed6231c55cf3e4097ab6f",
	"bookstore-sql/internal/dovelagen/dovela.openapi.json":  "602ac9931a3d0b14efa85390f33ba3535fc119cb4c83d897f715ae21e37be8b2",
}

// TestV120OutputOfExamples compares the committed documents of the examples
// with the ones of v1.2.0. `go tool dovela check` in each example, which CI
// runs, proves that the committed documents are the ones generated now.
func TestV120OutputOfExamples(t *testing.T) {
	t.Parallel()
	for name, want := range examplesV120 {
		data, err := os.ReadFile(filepath.Join(testmod.Root(), "examples", filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(sinceV120(t, name, data))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("examples/%s is not what v1.2.0 generated (compare with `git diff v1.2.0 -- examples/%s`): sha256 %s, want %s", name, name, got, want)
		}
	}
	if len(examplesV120) == 0 {
		t.Error("no example is compared")
	}
}

// TestGeneration3CodeRuns builds the code that v1.2.0 generated for the
// fixture, which declares generation 3, against this runtime, and runs the
// requests of the fixture on it: the same answers as the code generated now.
func TestGeneration3CodeRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	for _, gen3 := range []bool{true, false} {
		f := oldParamsApp()
		dir := testmod.Write(t, f)
		out := generate(t, dir)
		if gen3 {
			for i, file := range out.Files {
				data, err := os.ReadFile(filepath.Join(v120Dir, "params", file.Name+".golden"))
				if err != nil {
					t.Fatal(err)
				}
				out.Files[i].Data = data
			}
		}
		if err := codegen.Write(out); err != nil {
			t.Fatal(err)
		}
		app, err := os.ReadFile(filepath.Join(out.Dir, codegen.AppFile))
		if err != nil {
			t.Fatal(err)
		}
		if gen3 != bytes.Contains(app, []byte("rt.EnforceGeneration(3 - rt.MinGeneration)")) {
			t.Fatalf("generation 3 = %v, but the code says:\n%s", gen3, app)
		}
		goRun(t, dir, "test", "-count=1", "./internal/e2e")
	}
}
