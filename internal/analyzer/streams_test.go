package analyzer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// watching adds a handler whose first result is out.
func watching(t *testing.T, directives, out string) testmod.Files {
	f := testmod.Base()
	f.Replace(t, restFile, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\t\"iter\"\n\n\t\"github.com/LautaroTiamat/dovela/live\"\n")
	f[restFile] += "\nvar _ iter.Seq[int]\nvar _ live.Kind\n\n// Watch sends the notes as they change.\n//\n" + directives +
		"func (h *NoteHandler) Watch(ctx context.Context) (" + out + ", error) {\n\treturn nil, nil\n}\n"
	return f
}

// A handler that returns live.Events[T], under any of its names, is a stream
// whose events carry T.
func TestStreams(t *testing.T) {
	t.Parallel()
	for _, out := range []string{"live.Events[Note]", "iter.Seq2[live.Event[Note], error]"} {
		res := run(t, watching(t, "//dovela:route POST /watch\n", out))
		for _, d := range res.Diagnostics {
			t.Errorf("unexpected diagnostic: %s", d)
		}
		ep := endpoint(res.Manifest, "notes.watch")
		if ep == nil || !ep.Stream || ep.Status != 200 || ep.Output == nil || ep.Output.Name != "Note" {
			t.Fatalf("%+v", ep)
		}
		for status, code := range map[int]string{429: "too_many_streams", 503: "overloaded"} {
			if !slices.ContainsFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == code && e.Builtin }) {
				t.Errorf("%s is not in the catalog", code)
			}
			for _, r := range ep.Responses {
				if r.Status == status && !slices.Contains(r.Codes, code) {
					t.Errorf("%d without %s: %v", status, code, r.Codes)
				}
			}
		}
		if last := ep.Flow[len(ep.Flow)-1]; last.Text != "Send the events as they come" {
			t.Error(last.Text)
		}
		if get := endpoint(res.Manifest, "notes.get"); get.Stream || strings.Contains(strings.Join(get.Responses[len(get.Responses)-1].Codes, " "), "overloaded") {
			t.Errorf("notes.get changed: %+v", get)
		}
	}
	for _, e := range run(t, testmod.Base()).Manifest.Errors {
		if e.Code == "too_many_streams" || e.Code == "overloaded" {
			t.Errorf("%s in an application without streams", e.Code)
		}
	}
}

func TestInvalidStreams(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ directives, out, rule, text string }{
		"method":   {"//dovela:route PUT /watch\n", "live.Events[Note]", "DOV101", "GET or a POST"},
		"status":   {"//dovela:route GET /watch\n//dovela:status 202\n", "live.Events[Note]", "DOV101", "always answers 200"},
		"header":   {"//dovela:route GET /watch\n//dovela:header ETag\n", "live.Events[Note]", "DOV100", "does not return dovela.Response"},
		"data":     {"//dovela:route GET /watch\n", "live.Events[chan int]", "DOV111", "not JSON-encodable"},
		"iterator": {"//dovela:route GET /watch\n", "iter.Seq2[Note, error]", "DOV111", "not JSON-encodable"},
	} {
		res := run(t, watching(t, c.directives, c.out))
		if !slices.ContainsFunc(res.Diagnostics, func(d analyzer.Diagnostic) bool {
			return d.Rule == c.rule && strings.Contains(d.Message, c.text)
		}) {
			t.Errorf("%s: %v", name, res.Diagnostics)
		}
	}
}

// Secrets in events are reported as in any response.
func TestStreamSecrets(t *testing.T) {
	t.Parallel()
	f := watching(t, "//dovela:route GET /watch\n", "live.Events[Login]")
	f[restFile] += "\n// Login is an event.\ntype Login struct {\n\t// Password of the user.\n\tPassword string `json:\"password\"`\n}\n"
	if res := run(t, f); !slices.ContainsFunc(res.Diagnostics, func(d analyzer.Diagnostic) bool { return d.Rule == "DOV702" }) {
		t.Error(res.Diagnostics)
	}
}
