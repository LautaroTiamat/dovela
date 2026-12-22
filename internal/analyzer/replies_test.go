package analyzer_test

import (
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/analyzer"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

const restFile = "internal/rest/notes.go"

// fresh adds a handler that returns dovela.Response, with the given directives.
func fresh(t *testing.T, directives string) testmod.Files {
	f := testmod.Base()
	f.Replace(t, restFile, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela\"\n")
	f[restFile] += "\n// Fresh returns one note unless the client has it.\n//\n//dovela:route GET /fresh/{id}\n" + directives +
		"func (h *NoteHandler) Fresh(ctx context.Context, in GetNoteInput) (dovela.Response[Note], error) {\n" +
		"\treturn dovela.Response[Note]{}, nil\n}\n"
	return f
}

func endpoint(m *model.Manifest, id string) *model.Endpoint {
	for i := range m.Endpoints {
		if m.Endpoints[i].ID == id {
			return &m.Endpoints[i]
		}
	}
	return nil
}

// TestResponseAndHeaderDirectives: //dovela:response documents another status
// and //dovela:header a header of every success response.
func TestResponseAndHeaderDirectives(t *testing.T) {
	t.Parallel()
	res := run(t, fresh(t, "//dovela:response 304 The client already has\n//dovela:response 202\n//dovela:header ETag Version of the note.\n//dovela:header Cache-Status\n"))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.fresh")
	if ep == nil {
		t.Fatal("notes.fresh missing")
	}
	var got []int
	for _, r := range ep.Responses {
		got = append(got, r.Status)
	}
	if len(got) < 3 || got[0] != 200 || got[1] != 202 || got[2] != 304 {
		t.Fatalf("statuses %v: the default first, then the declared ones in order", got)
	}
	ok, accepted, notModified := ep.Responses[0], ep.Responses[1], ep.Responses[2]
	if notModified.Body != nil || notModified.Description != "The client already has" || accepted.Body == nil {
		t.Errorf("304 has no body and keeps its text, 202 carries the output: %+v %+v", notModified, accepted)
	}
	want := []model.Header{{Name: "ETag", Description: "Version of the note."}, {Name: "Cache-Status"}}
	for _, r := range []model.Reply{ok, accepted, notModified} {
		if len(r.Headers) != 2 || r.Headers[0] != want[0] || r.Headers[1] != want[1] {
			t.Errorf("%d headers %+v", r.Status, r.Headers)
		}
	}
	for _, r := range ep.Responses[3:] {
		if !r.Problem || len(r.Headers) != 0 {
			t.Errorf("error responses carry no declared headers: %+v", r)
		}
	}
	// Endpoints without the directives are documented as before.
	if get := endpoint(res.Manifest, "notes.get"); get == nil || len(get.Responses[0].Headers) != 0 || get.Responses[1].Status < 400 {
		t.Errorf("notes.get changed: %+v", get)
	}
}

func TestResponseDirectiveErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T) testmod.Files{
		"error status":   func(t *testing.T) testmod.Files { return fresh(t, "//dovela:response 404 Gone\n") },
		"not a number":   func(t *testing.T) testmod.Files { return fresh(t, "//dovela:response abc\n") },
		"default status": func(t *testing.T) testmod.Files { return fresh(t, "//dovela:response 200\n") },
		"twice":          func(t *testing.T) testmod.Files { return fresh(t, "//dovela:response 304\n//dovela:response 304\n") },
		"bad header":     func(t *testing.T) testmod.Files { return fresh(t, "//dovela:header E(Tag)\n") },
		"empty header":   func(t *testing.T) testmod.Files { return fresh(t, "//dovela:header\n") },
		"header twice":   func(t *testing.T) testmod.Files { return fresh(t, "//dovela:header ETag\n//dovela:header etag\n") },
		"without Response": func(t *testing.T) testmod.Files {
			f := testmod.Base()
			f.Replace(t, restFile, "//dovela:route GET", "//dovela:response 304\n//dovela:route GET")
			return f
		},
		"header without Response": func(t *testing.T) testmod.Files {
			f := testmod.Base()
			f.Replace(t, restFile, "//dovela:route GET", "//dovela:header ETag\n//dovela:route GET")
			return f
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := run(t, mk(t))
			var all []string
			for _, d := range res.Diagnostics {
				if d.Rule == "DOV100" {
					return
				}
				all = append(all, d.String())
			}
			t.Errorf("want DOV100, got:\n%s", strings.Join(all, "\n"))
		})
	}
}

// A GET that documents an ETag gets the 304 the runtime answers, without
// declaring it; other endpoints do not.
func TestAutomaticNotModified(t *testing.T) {
	t.Parallel()
	res := run(t, fresh(t, "//dovela:header ETag Version of the note.\n"))
	for _, d := range res.Diagnostics {
		t.Errorf("unexpected diagnostic: %s", d)
	}
	ep := endpoint(res.Manifest, "notes.fresh")
	if len(ep.Responses) < 2 || ep.Responses[1].Status != 304 || ep.Responses[1].Description != analyzer.NotModifiedText ||
		ep.Responses[1].Body != nil || len(ep.Responses[1].Headers) != 1 {
		t.Errorf("responses %+v", ep.Responses)
	}
	res = run(t, fresh(t, "//dovela:header Cache-Status\n"))
	for _, r := range endpoint(res.Manifest, "notes.fresh").Responses {
		if r.Status == 304 {
			t.Error("no ETag, no 304")
		}
	}
}
