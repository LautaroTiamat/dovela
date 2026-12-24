package analyzer_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// idempotencyHandlers are endpoints of every method, a POST marked
// //dovela:noidempotency and a POST that answers with a file.
const idempotencyHandlers = `
// Add adds a note.
//
//dovela:route POST /notes
func (h *NoteHandler) Add(ctx context.Context) error { return nil }

// Edit changes a note.
//
//dovela:route PATCH /notes/{id}
func (h *NoteHandler) Edit(ctx context.Context, in GetNoteInput) error { return nil }

// Put replaces a note.
//
//dovela:route PUT /notes/{id}
func (h *NoteHandler) Put(ctx context.Context, in GetNoteInput) error { return nil }

// Remove deletes a note.
//
//dovela:route DELETE /notes/{id}
func (h *NoteHandler) Remove(ctx context.Context, in GetNoteInput) error { return nil }

// Renew renews the session.
//
//dovela:route POST /renew
//dovela:noidempotency a replay would not carry the new cookie
func (h *NoteHandler) Renew(ctx context.Context) error { return nil }

// Export exports the notes.
//
//dovela:route POST /export
//dovela:file text/csv
func (h *NoteHandler) Export(ctx context.Context) (dovela.File, error) { return dovela.File{}, nil }
`

var idempotencyCodes = map[string]int{
	"invalid_idempotency_key": 400,
	"idempotency_in_progress": 409,
	"idempotency_key_reused":  422,
	"dependency_unavailable":  503,
}

// withIdempotencyDocs turns on http.idempotency in dovela.json.
func withIdempotencyDocs(t *testing.T, f testmod.Files) testmod.Files {
	f.Replace(t, cfg, `"security":`, `"http": {"idempotency": true},
  "security":`)
	return f
}

// http.idempotency documents the Idempotency-Key header and its errors on
// the POST and PATCH endpoints that accept it; without it nothing changes.
func TestIdempotencyDocs(t *testing.T) {
	t.Parallel()
	before := run(t, withRest("", idempotencyHandlers))
	onlyRules(t, before)
	after := run(t, withIdempotencyDocs(t, withRest("", idempotencyHandlers)))
	onlyRules(t, after)

	for _, ep := range before.Manifest.Endpoints {
		if ep.IdempotencyKey {
			t.Errorf("%s accepts Idempotency-Key without http.idempotency", ep.ID)
		}
		for code := range idempotencyCodes {
			if slices.Contains(replyCodes(&ep), code) {
				t.Errorf("%s lists %s without http.idempotency", ep.ID, code)
			}
		}
	}
	for code := range idempotencyCodes {
		if slices.ContainsFunc(before.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == code }) {
			t.Errorf("the catalog lists %s without http.idempotency", code)
		}
		if !slices.ContainsFunc(after.Manifest.Errors, func(e model.ErrorDef) bool {
			return e.Code == code && e.Builtin && e.Status == idempotencyCodes[code]
		}) {
			t.Errorf("the catalog lacks %s", code)
		}
	}
	for id, want := range map[string]bool{
		"notes.add": true, "notes.edit": true, "notes.export": true,
		"notes.get": false, "notes.put": false, "notes.remove": false, "notes.renew": false,
	} {
		ep := endpoint(after.Manifest, id)
		if ep == nil {
			t.Fatalf("no endpoint %s in %+v", id, after.Manifest.Endpoints)
		}
		if ep.IdempotencyKey != want {
			t.Errorf("%s: IdempotencyKey %v, want %v", id, ep.IdempotencyKey, want)
		}
		for code, status := range idempotencyCodes {
			listed := slices.ContainsFunc(ep.Responses, func(r model.Reply) bool { return r.Status == status && slices.Contains(r.Codes, code) })
			if listed != want {
				t.Errorf("%s: %d %s listed %v, want %v", id, status, code, listed, want)
			}
		}
	}
	// The header is documented, never bound: binders do not change.
	if !slices.EqualFunc(endpoint(before.Manifest, "notes.add").Params, endpoint(after.Manifest, "notes.add").Params, func(a, b model.Param) bool { return a.Name == b.Name }) {
		t.Error("http.idempotency changed the parameters of notes.add")
	}

	raw, err := openapi.Generate(before.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Idempotency-Key") || strings.Contains(string(raw), "Idempotent-Replayed") {
		t.Error("OpenAPI lists idempotency keys without http.idempotency")
	}
	raw, err = openapi.Generate(after.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name, In string
				Required bool
				Schema   map[string]any
			}
			Responses map[string]struct {
				Headers map[string]json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	keyParam := func(path, method string) bool {
		for _, p := range doc.Paths[path][method].Parameters {
			if p.Name == "Idempotency-Key" {
				if p.In != "header" || p.Required || p.Schema["minLength"] != 1.0 || p.Schema["maxLength"] != 255.0 || p.Schema["pattern"] != "^[ -~]+$" {
					t.Errorf("%s %s: %+v", method, path, p)
				}
				return true
			}
		}
		return false
	}
	for _, c := range []struct {
		path, method string
		want         bool
	}{
		{"/notes", "post", true}, {"/notes/{id}", "patch", true}, {"/export", "post", true},
		{"/notes/{id}", "get", false}, {"/notes/{id}", "put", false}, {"/notes/{id}", "delete", false}, {"/renew", "post", false},
	} {
		if got := keyParam(c.path, c.method); got != c.want {
			t.Errorf("%s %s: Idempotency-Key parameter %v, want %v", c.method, c.path, got, c.want)
		}
	}
	// POST /notes takes no input, so its 400, 409 and 422 hold only errors
	// answered before the key is claimed, which are never replays. The 400
	// of PATCH also holds invalid_input, which is stored.
	if _, ok := doc.Paths["/notes/{id}"]["patch"].Responses["400"].Headers["Idempotent-Replayed"]; !ok {
		t.Error("the 400 of PATCH /notes/{id} has no Idempotent-Replayed")
	}
	add := doc.Paths["/notes"]["post"].Responses
	for status, want := range map[string]bool{"204": true, "400": false, "409": false, "422": false, "429": false, "503": false} {
		r, ok := add[status]
		if !ok {
			t.Fatalf("POST /notes has no %s", status)
		}
		if _, got := r.Headers["Idempotent-Replayed"]; got != want {
			t.Errorf("POST /notes %s: Idempotent-Replayed %v, want %v", status, got, want)
		}
	}
	if _, ok := add["409"].Headers["Retry-After"]; !ok {
		t.Error("the 409 of POST /notes has no Retry-After")
	}
	if _, ok := doc.Paths["/export"]["post"].Responses["200"].Headers["Content-Disposition"]; !ok {
		t.Error("the file lost its Content-Disposition")
	}
	if _, ok := doc.Paths["/notes/{id}"]["get"].Responses["200"].Headers["Idempotent-Replayed"]; ok {
		t.Error("GET lists Idempotent-Replayed")
	}
}

// Event streams ignore Idempotency-Key: they list neither the header nor its
// errors, and an application whose only POST is a stream has none in its
// catalog.
func TestIdempotencyDocsSkipStreams(t *testing.T) {
	t.Parallel()
	res := run(t, withIdempotencyDocs(t, watching(t, "//dovela:route POST /watch\n", "live.Events[Note]")))
	onlyRules(t, res)
	ep := endpoint(res.Manifest, "notes.watch")
	if ep == nil || !ep.Stream || ep.IdempotencyKey {
		t.Fatalf("%+v", ep)
	}
	for code := range idempotencyCodes {
		if slices.Contains(replyCodes(ep), code) {
			t.Errorf("the stream lists %s", code)
		}
		if slices.ContainsFunc(res.Manifest.Errors, func(e model.ErrorDef) bool { return e.Code == code }) {
			t.Errorf("the catalog lists %s", code)
		}
	}
}
