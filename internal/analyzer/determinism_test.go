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
