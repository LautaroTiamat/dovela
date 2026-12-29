package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// withStream is the test module with an event stream.
func withStream(t *testing.T) string {
	t.Helper()
	f := testmod.Base()
	const rest = "internal/rest/notes.go"
	f.Replace(t, rest, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/live\"\n")
	f[rest] += strings.ReplaceAll(`
// WatchInput is the input of Watch.
type WatchInput struct {
	// ID of the note.
	ID int64 ~path:"id" validate:"min=1"~
	// Since leaves out older changes.
	Since string ~query:"since" validate:"max=40"~
}

// Watch sends the note as it changes.
//
//dovela:route GET /notes/{id}/events
//dovela:security none
func (h *NoteHandler) Watch(ctx context.Context, in WatchInput) (live.Events[Note], error) {
	n, err := h.notes.Note(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	return func(yield func(live.Event[Note], error) bool) {
		_ = yield(live.Event[Note]{ID: "1", Name: "changed", Data: Note{ID: n.ID, Text: n.Text}}, nil)
	}, nil
}
`, "~", "`")
	return testmod.Write(t, f)
}

// asyncapi prints the document of the event streams of the module, to
// standard output or to a file, and a document without channels for a module
// that has none.
func TestAsyncAPI(t *testing.T) {
	dir := withStream(t)
	code, out, errs := cli("asyncapi", "-C", dir)
	if code != 0 || errs != "" {
		t.Fatalf("asyncapi: %d %s", code, errs)
	}
	var doc struct {
		AsyncAPI string
		Info     struct{ Title string }
		Channels map[string]struct {
			Address    string
			Parameters map[string]struct{ Description string }
			Messages   map[string]struct{ Payload map[string]any }
		}
		Operations map[string]struct {
			Action   string
			Bindings struct {
				HTTP struct {
					Method string
					Query  struct{ Properties map[string]any }
				}
			}
		}
		Components struct{ Schemas map[string]any }
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("the output is not JSON: %v\n%s", err, out)
	}
	watch := doc.Channels["notes.watch"]
	if doc.AsyncAPI != "3.0.0" || doc.Info.Title == "" || len(doc.Channels) != 1 || watch.Address != "/notes/{id}/events" ||
		watch.Parameters["id"].Description == "" || watch.Messages["event"].Payload["$ref"] != "#/components/schemas/Note" {
		t.Errorf("the document:\n%s", out)
	}
	send := doc.Operations["notes.watch.send"]
	if len(doc.Operations) != 1 || send.Action != "send" || send.Bindings.HTTP.Method != "GET" || send.Bindings.HTTP.Query.Properties["since"] == nil {
		t.Errorf("the operation:\n%s", out)
	}
	if doc.Components.Schemas["Note"] == nil || doc.Components.Schemas["DovelaProblem"] == nil || len(doc.Components.Schemas) != 2 {
		t.Errorf("the schemas: %v", doc.Components.Schemas)
	}
	// The same bytes on every run, and in a file with -o.
	file := filepath.Join(t.TempDir(), "asyncapi.json")
	if code, quiet, errs := cli("asyncapi", "-o", file, "-C", dir); code != 0 || quiet != "" {
		t.Errorf("asyncapi -o: %d %q %s", code, quiet, errs)
	}
	if written, err := os.ReadFile(file); err != nil || !bytes.Equal(written, []byte(out)) {
		t.Errorf("the file is not the document: %v", err)
	}

	// A module without streams: a valid document that describes nothing.
	plain := testmod.Write(t, testmod.Base())
	code, out, errs = cli("asyncapi", "-C", plain)
	if code != 0 || !strings.Contains(out, `"asyncapi": "3.0.0"`) || !strings.Contains(out, `"channels": {}`) || !strings.Contains(out, `"operations": {}`) || strings.Contains(out, "notes.get") {
		t.Errorf("asyncapi without streams: %d %s\n%s", code, errs, out)
	}
}

// asyncapi fails as openapi does: on its flags, outside a module, and on
// the rules, with the same diagnostics.
func TestAsyncAPIFailsAsOpenAPI(t *testing.T) {
	dir := withStream(t)
	p := filepath.Join(dir, "internal", "rest", "notes.go")
	src, _ := os.ReadFile(p)
	_ = os.WriteFile(p, bytes.Replace(src, []byte(`validate:"min=1"`), []byte(`validate:"bogus"`), 1), 0o644)
	for _, args := range [][]string{{"-C", dir}, {"-bogus"}, {"-C", t.TempDir()}, {"-o"}} {
		ac, aout, aerr := cli(append([]string{"asyncapi"}, args...)...)
		oc, oout, oerr := cli(append([]string{"openapi"}, args...)...)
		if ac == 0 || ac != oc || aout != oout || strings.ReplaceAll(aerr, "asyncapi", "openapi") != oerr {
			t.Errorf("%v: asyncapi %d %q %q, openapi %d %q %q", args, ac, aout, aerr, oc, oout, oerr)
		}
	}
	if _, _, errs := cli("asyncapi", "-C", dir); !strings.Contains(errs, "DOV107") {
		t.Errorf("the diagnostics of the rules: %s", errs)
	}
}

// The help lists the command, and every line it had before is still there.
func TestUsageListsAsyncAPI(t *testing.T) {
	_, help, _ := cli("help")
	for _, line := range []string{
		"  asyncapi   print the AsyncAPI 3.0 document of the event streams and the WebSockets\n",
		"  new        create a new project: new [-module path] <dir>\n",
		"  init       create dovela.json for this module\n",
		"  generate   check the architecture rules and generate code (fails on violations)\n",
		"  check      verify the rules and that generated code is up to date (for CI)\n",
		"  build      generate, then run \"go build\" with the remaining arguments\n",
		"  openapi    print the OpenAPI 3.1 document\n",
		"  diagram    print a diagram: flow <endpoint-id>, sequence <endpoint-id>, er, architecture\n",
		"  rules      list the rules Dovela enforces\n",
		"  version    print the Dovela version\n",
	} {
		if strings.Count(help, line) != 1 {
			t.Errorf("the help has this line %d times: %s", strings.Count(help, line), line)
		}
	}
	if code, _, errs := cli("asyncapy"); code != 2 || !strings.Contains(errs, `unknown command "asyncapy"`) {
		t.Errorf("a misspelled command: %d %s", code, errs)
	}
}
