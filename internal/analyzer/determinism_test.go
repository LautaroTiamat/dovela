package analyzer_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// TestDeterministicAcrossFiles spreads the handlers of one tag over many
// files. Packages are parsed in parallel, so anything ordered by token.Pos
// across files changed between runs and made dovela check fail at random.
func TestDeterministicAcrossFiles(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	var want []string
	for i := range 12 {
		name := fmt.Sprintf("Ping%02d", i)
		f[fmt.Sprintf("internal/rest/h%02d.go", i)] = fmt.Sprintf(`package rest

import "context"

// %[1]s answers a ping.
//
//dovela:route GET /ping/%[2]d
func (h *NoteHandler) %[1]s(ctx context.Context) error { return nil }
`, name, i)
		want = append(want, "NoteHandler."+name)
	}
	want = append(want, "NoteHandler.GetNote") // notes.go sorts after h11.go
	dir := testmod.Write(t, f)
	for run := range 6 {
		res := analyze(t, dir)
		for _, d := range res.Diagnostics {
			t.Fatalf("unexpected diagnostic: %s", d)
		}
		var got []string
		for _, ep := range res.Manifest.Endpoints {
			got = append(got, ep.Handler)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("run %d: endpoints in order\n%s\nwant\n%s", run, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func analyze(t *testing.T, dir string) *analyzer.Result {
	t.Helper()
	res, err := analyzer.Run(analyzer.Options{Dir: dir, Version: "test"})
	if err != nil {
		t.Fatalf("analyzer.Run: %v", err)
	}
	return res
}

// TestDigestIgnoresLineEndings checks out the same sources with CRLF line
// endings, as git does on Windows: the manifest must not change.
func TestDigestIgnoresLineEndings(t *testing.T) {
	t.Parallel()
	lf := testmod.Base()
	crlf := testmod.Files{}
	for k, v := range lf {
		crlf[k] = strings.ReplaceAll(v, "\n", "\r\n")
	}
	a := analyze(t, testmod.Write(t, lf)).Manifest.SourceDigest
	b := analyze(t, testmod.Write(t, crlf)).Manifest.SourceDigest
	if a == "" || a != b {
		t.Fatalf("digest with LF %s, with CRLF %s", a, b)
	}
}

// TestDeterministicInlineErrors spreads inline errors, kind conflicts and
// tables of functions over many files: the manifest and the diagnostics are
// the same on every run.
func TestDeterministicInlineErrors(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f[domain] += sizeErrors
	for i := range 8 {
		kind := "Conflict"
		if i%2 == 1 {
			kind = "Forbidden"
		}
		f[fmt.Sprintf("internal/app/c%02d.go", i)] = fmt.Sprintf(`package app

import (
	"example.com/notes/internal/domain"
	"github.com/LautaroTiamat/dovela/fault"
)

var table%[1]d = map[string]func(int64) error{"x": func(id int64) error {
	if id == %[1]d {
		return fault.%[2]s("shared_code", "Shared %[1]d.")
	}
	return domain.ErrTooBig
}}

func check%[1]d(id int64) error { return table%[1]d["x"](id) }
`, i, kind)
	}
	var calls string
	for i := range 8 {
		calls += fmt.Sprintf("\tif err := check%d(id); err != nil {\n\t\treturn nil, err\n\t}\n", i)
	}
	f.Replace(t, app, "\treturn s.store.Find(ctx, id)", calls+"\treturn s.store.Find(ctx, id)")
	dir := testmod.Write(t, f)
	var first string
	for run := range 4 {
		res := analyze(t, dir)
		var b strings.Builder
		for _, d := range res.Diagnostics {
			b.WriteString(d.String() + "\n")
		}
		for _, e := range res.Manifest.Errors {
			fmt.Fprintf(&b, "%+v\n", e)
		}
		fmt.Fprintf(&b, "%v\n", endpoint(res.Manifest, "notes.get").Errors)
		if run == 0 {
			first = b.String()
			if !strings.Contains(first, "shared_code") || !strings.Contains(first, "too_big") || !strings.Contains(first, "DOV401") {
				t.Fatalf("unexpected result:\n%s", first)
			}
			continue
		}
		if b.String() != first {
			t.Fatalf("run %d differs:\n%s\nfirst:\n%s", run, b.String(), first)
		}
	}
}
