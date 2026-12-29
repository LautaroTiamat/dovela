package codegen_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// lineOf returns "path:line" of the first line of f[path] that contains text.
func lineOf(t *testing.T, f testmod.Files, path, text string) string {
	t.Helper()
	for i, line := range strings.Split(f[path], "\n") {
		if strings.Contains(line, text) {
			return fmt.Sprintf("%s:%d", path, i+1)
		}
	}
	t.Fatalf("no %q in %s", text, path)
	return ""
}

// refusals generates f, which must pass the rules and be refused by the
// generator, and returns the diagnostics as "file:line: RULE: message".
func refusals(t *testing.T, f testmod.Files) (lines []string, refused *codegen.Refused) {
	t.Helper()
	res, err := analyzer.Run(analyzer.Options{Dir: testmod.Write(t, f), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range res.Diagnostics {
		if d.Rule == "DOV140" {
			t.Errorf("the analysis itself reports DOV140: %v", d)
		}
		if d.Severity == analyzer.Error {
			t.Fatalf("the rules do not pass: %v", d)
		}
	}
	out, err := codegen.Generate(res)
	if !errors.As(err, &refused) {
		t.Fatalf("Generate = %v, %v, want a *codegen.Refused", out, err)
	}
	if out != nil {
		t.Error("a refused program has output")
	}
	for _, d := range refused.Diagnostics {
		if d.Severity != analyzer.Error || d.Hint == "" {
			t.Errorf("diagnostic without a hint, or not an error: %+v", d)
		}
		lines = append(lines, fmt.Sprintf("%s:%d: %s: %s", d.Pos.Filename, d.Pos.Line, d.Rule, d.Message))
	}
	return lines, refused
}

// A program that passes the rules but whose generated package could not
// compile is refused with DOV140 at the declaration to change, as it was
// refused before with a plain message.
func TestRefusedWithDiagnostics(t *testing.T) {
	const rest, memory = "internal/rest/notes.go", "internal/memory/store.go"
	handler := testmod.Base()
	handler[rest] = strings.ReplaceAll(handler[rest], "NoteHandler struct", "noteHandler struct")
	handler[rest] = strings.ReplaceAll(handler[rest], "*NoteHandler", "*noteHandler")
	handler[rest] = strings.ReplaceAll(handler[rest], "&NoteHandler", "&noteHandler")
	handler[rest] = strings.ReplaceAll(handler[rest], "// NoteHandler serves", "// noteHandler serves")

	input := testmod.Base()
	input[rest] = strings.ReplaceAll(input[rest], "GetNoteInput", "getNoteInput")

	leaf := testmod.Base()
	leaf.Replace(t, memory, "// NewStore returns a store with one note.\nfunc NewStore() *Store {", "type options struct{ size int }\n\n// NewStore returns a store with one note.\nfunc NewStore(o options) *Store {")

	validator := withRest("", "type item struct { N int ~json:\"n\" validate:\"min=1\"~ }\n\n// PIn is read.\ntype PIn struct { Body item ~body:\"\"~ }\n\n// Post posts.\n//\n//dovela:route POST /m\nfunc (h *NoteHandler) Post(ctx context.Context, in PIn) error { return nil }\n")

	message := withRest("\"github.com/LautaroTiamat/dovela/live\"\n", "type cmd struct { A string ~json:\"a\"~ }\n\n// Msg is read.\ntype Msg[T any] struct { V T ~json:\"v\"~ }\n\n// Sock opens.\n//\n//dovela:route GET /ws\nfunc (h *NoteHandler) Sock(ctx context.Context) (live.Socket[Msg[cmd], string], error) { return live.Socket[Msg[cmd], string]{}, nil }\n")

	nested := withRest("\"example.com/notes/internal/rest/internal/dto\"\n", "// Ping pings.\n//\n//dovela:route GET /m\nfunc (h *NoteHandler) Ping(ctx context.Context, in dto.In) error { return nil }\n")
	nested["internal/rest/internal/dto/d.go"] = tick("// Package dto has inputs.\npackage dto\n\n// In is read.\ntype In struct { N int ~query:\"n\"~ }\n")

	// Three failures in one program: all are reported, sorted by file.
	several := input.Clone()
	several.Replace(t, memory, "// NewStore returns a store with one note.\nfunc NewStore() *Store {", "type options struct{ size int }\n\n// NewStore returns a store with one note.\nfunc NewStore(o options) *Store {")
	several["internal/rest/x.go"] = validator["internal/rest/x.go"]

	cases := map[string]struct {
		files testmod.Files
		want  []string
	}{
		"handler": {handler, []string{lineOf(t, handler, rest, "type noteHandler struct") + ": DOV140: handler type noteHandler must be exported"}},
		"input":   {input, []string{lineOf(t, input, rest, "type getNoteInput struct") + ": DOV140: input type getNoteInput of NoteHandler.GetNote must be exported"}},
		"leaf":    {leaf, []string{lineOf(t, leaf, memory, "type options struct") + ": DOV140: dependency options (memory.options) has an unexported type"}},
		"body with rules": {validator, []string{
			lineOf(t, validator, "internal/rest/x.go", "type item struct") + ": DOV140: body type rest.item has validation rules, so it must be exported"}},
		"message": {message, []string{
			lineOf(t, message, "internal/rest/x.go", "type cmd struct") + ": DOV140: message type rest.Msg[rest.cmd] of NoteHandler.Sock must be exported, and so must its type arguments"}},
		"internal package": {nested, []string{
			lineOf(t, nested, "internal/rest/internal/dto/d.go", "type In struct") + ": DOV140: package example.com/notes/internal/rest/internal/dto is internal to another directory, so the generated package example.com/notes/internal/dovelagen cannot import it"}},
		"several": {several, []string{
			lineOf(t, several, memory, "type options struct") + ": DOV140: dependency options (memory.options) has an unexported type",
			lineOf(t, several, rest, "type getNoteInput struct") + ": DOV140: input type getNoteInput of NoteHandler.GetNote must be exported",
			lineOf(t, several, "internal/rest/x.go", "type item struct") + ": DOV140: body type rest.item has validation rules, so it must be exported",
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, refused := refusals(t, c.files)
			if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
			// The error text keeps one line for each message.
			text := refused.Error()
			if !strings.HasPrefix(text, "cannot generate code:\n  ") || strings.Count(text, "\n  ") != len(c.want) {
				t.Errorf("Error() = %q", text)
			}
		})
	}
}

// An unexported output type is not refused: generated code never names it.
func TestUnexportedOutputGenerates(t *testing.T) {
	t.Parallel()
	f := testmod.Base()
	f["internal/rest/notes.go"] = strings.ReplaceAll(f["internal/rest/notes.go"], "Note{", "note{")
	f["internal/rest/notes.go"] = strings.ReplaceAll(f["internal/rest/notes.go"], "(Note, error)", "(note, error)")
	f.Replace(t, "internal/rest/notes.go", "// Note is a note as the API returns it.\ntype Note struct", "type note struct")
	dir, _, _ := analyzed(t, f)
	goRun(t, dir, "build", "./...")
}
