package codegen_test

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/codegen"
	"github.com/LautaroTiamat/dovela/internal/openapi"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// describedApp is the test application with two endpoints that use the
// directives that describe an API: alternatives of scopes, dates and a media
// type of their own.
func describedApp() testmod.Files {
	f := testmod.Base()
	f["internal/rest/described.go"] = tick(`package rest

import (
	"context"
	"net/http"

	"github.com/LautaroTiamat/dovela"
)

// OldNote returns a note in its second format.
//
//dovela:route GET /notes/old
//dovela:id notes.old
//dovela:security apikey bearer
//dovela:scope notes
//dovela:anyscope notes.read notes.admin
//dovela:deprecation 2026-06-01
//dovela:sunset 2027-01-01T09:00:00-03:00
//dovela:produces application/vnd.acme.note.v2+json
func (h *NoteHandler) OldNote(ctx context.Context) (Note, error) {
	return Note{ID: 1, Text: "old"}, nil
}

// MakeNoteInput is the input of MakeNote.
type MakeNoteInput struct {
	// Body is the note.
	Body Note ~body:""~
}

// MakeNote creates a note.
//
//dovela:route POST /notes/made
//dovela:id notes.make
//dovela:security none
//dovela:status 201
//dovela:header Location Where the note is.
//dovela:produces application/vnd.acme.note+json
func (h *NoteHandler) MakeNote(ctx context.Context, in MakeNoteInput) (dovela.Response[Note], error) {
	return dovela.Response[Note]{Header: http.Header{"Location": {"/notes/2"}}, Body: Note{ID: 2, Text: in.Body.Text}}, nil
}
`)
	return f
}

// The manifest, the routes and the OpenAPI document carry what the
// directives declare, and the endpoint without them is generated as before.
func TestDescribed(t *testing.T) {
	t.Parallel()
	_, m, files := analyzed(t, describedApp())
	routes := files["zz_dovela_routes.go"]
	for _, want := range []string{
		"\t\tScopes:    []string{\"notes\"},\n\t\tAnyScopes: []string{\"notes.read\", \"notes.admin\"},\n",
		`return rt.WriteResponseAs(w, "application/vnd.acme.note.v2+json", 200, 0, nil, out)`,
		`return rt.WriteResponseAs(w, "application/vnd.acme.note+json", 201, out.Status, out.Header, out.Body)`,
		`return rt.WriteJSON(w, 200, out)`,
	} {
		if !strings.Contains(routes, want) {
			t.Errorf("the routes lack %q:\n%s", want, routes)
		}
	}
	if strings.Count(routes, "AnyScopes") != 1 || strings.Count(routes, "WriteResponseAs") != 2 || strings.Contains(routes, "2026") || strings.Contains(routes, "Sunset") {
		t.Errorf("the routes of the other endpoints changed, or carry the dates:\n%s", routes)
	}
	var old, made, get bool
	for _, ep := range m.Endpoints {
		switch ep.ID {
		case "notes.old":
			old = slices.Equal(ep.Scopes, []string{"notes"}) && slices.Equal(ep.AnyScopes, []string{"notes.read", "notes.admin"}) && ep.Deprecated &&
				ep.Deprecation == "2026-06-01T00:00:00Z" && ep.Sunset == "2027-01-01T12:00:00Z" && ep.Produces == "application/vnd.acme.note.v2+json"
		case "notes.make":
			made = ep.AnyScopes == nil && !ep.Deprecated && ep.Deprecation == "" && ep.Sunset == "" && ep.Produces == "application/vnd.acme.note+json"
		case "notes.get":
			get = ep.AnyScopes == nil && !ep.Deprecated && ep.Deprecation == "" && ep.Sunset == "" && ep.Produces == ""
		}
	}
	if !old || !made || !get {
		t.Errorf("the manifest: old %t, make %t, get %t: %+v", old, made, get, m.Endpoints)
	}
	doc, err := openapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"application/vnd.acme.note.v2+json": {`, `"application/vnd.acme.note+json": {`, `"x-dovela-deprecation": "2026-06-01T00:00:00Z"`,
		`"x-dovela-sunset": "2027-01-01T12:00:00Z"`, `"Deprecation": {`, `"Sunset": {`,
	} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("the document lacks %s", want)
		}
	}
	if got := spec(t, string(doc), "paths|/notes/old|get|security"); got != `[{"apiKey":[]},{"bearer":["notes","notes.read"]},{"bearer":["notes","notes.admin"]}]` {
		t.Errorf("security of notes.old: %s", got)
	}
}

// describedE2E calls the endpoints of describedApp through the generated
// server.
const describedE2E = `package e2e_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)

const (
	key        = "test-key-0123456789-0123456789-0123456789"
	oldType    = "application/vnd.acme.note.v2+json"
	madeType   = "application/vnd.acme.note+json"
	deprecated = "@1780272000"
	sunset     = "Fri, 01 Jan 2027 12:00:00 GMT"
	challenge  = ` + "`" + `Bearer error="insufficient_scope", scope="notes notes.read"` + "`" + `
)

// verify reads a token as the list of its scopes, separated by "+".
func verify(_ context.Context, tok string) (dovela.Principal, error) {
	if tok == "bad" {
		return dovela.Principal{}, errors.New("expired")
	}
	return dovela.Principal{Subject: "ana", Scopes: strings.Split(tok, "+")}, nil
}

func TestDescribed(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, append(s.Options(), dovela.WithBearer(verify), dovela.WithIdempotency(nil, time.Hour))...)
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, path, body string, header ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}
	dates := func(what string, h http.Header) {
		t.Helper()
		if len(h.Values("Deprecation")) != 1 || h.Get("Deprecation") != deprecated || len(h.Values("Sunset")) != 1 || h.Get("Sunset") != sunset {
			t.Errorf("%s: Deprecation %q, Sunset %q", what, h.Values("Deprecation"), h.Values("Sunset"))
		}
	}

	// One of the alternatives, besides the scope that is always required.
	for _, tok := range []string{"notes+notes.read", "notes+notes.admin", "notes.admin+x+notes"} {
		w := send("GET", "/notes/old", "", "Authorization", "Bearer "+tok)
		if w.Code != 200 || w.Header().Get("Content-Type") != oldType || w.Body.String() != "{\"id\":1,\"text\":\"old\"}\n" {
			t.Errorf("token %s: %d %v %q", tok, w.Code, w.Header(), w.Body)
		}
		dates("token "+tok, w.Header())
	}
	for _, tok := range []string{"notes", "notes.read", "notes.read+notes.admin", "x"} {
		w := send("GET", "/notes/old", "", "Authorization", "Bearer "+tok)
		if w.Code != 403 || w.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(w.Body.String(), "insufficient_scope") ||
			w.Header().Get("WWW-Authenticate") != challenge {
			t.Errorf("token %s: %d %v %q", tok, w.Code, w.Header(), w.Body)
		}
		dates("refused token "+tok, w.Header())
	}
	// A key of API_KEYS has no scopes to check.
	if w := send("GET", "/notes/old", "", "X-API-Key", key); w.Code != 200 || w.Header().Get("Content-Type") != oldType {
		t.Errorf("key: %d %v", w.Code, w.Header())
	}
	w := send("GET", "/notes/old", "")
	if w.Code != 401 || w.Header().Get("Content-Type") != "application/problem+json" {
		t.Errorf("no credentials: %d %v", w.Code, w.Header())
	}
	dates("no credentials", w.Header())

	// The declared type of a dovela.Response, and of its replay.
	first := send("POST", "/notes/made", ` + "`" + `{"id":0,"text":"new"}` + "`" + `, "Idempotency-Key", "k-1")
	again := send("POST", "/notes/made", ` + "`" + `{"id":0,"text":"new"}` + "`" + `, "Idempotency-Key", "k-1")
	for name, w := range map[string]*httptest.ResponseRecorder{"first": first, "replay": again} {
		if w.Code != 201 || w.Header().Get("Content-Type") != madeType || w.Header().Get("Location") != "/notes/2" || w.Body.String() != "{\"id\":2,\"text\":\"new\"}\n" {
			t.Errorf("%s: %d %v %q", name, w.Code, w.Header(), w.Body)
		}
		if w.Header().Get("Deprecation") != "" || w.Header().Get("Sunset") != "" {
			t.Errorf("%s: dates of another endpoint: %v", name, w.Header())
		}
	}
	if first.Header().Get("Idempotent-Replayed") != "" || again.Header().Get("Idempotent-Replayed") != "true" {
		t.Errorf("replay: %v %v", first.Header(), again.Header())
	}
	// Its errors are problems.
	if w := send("POST", "/notes/made", "{"); w.Code != 400 || w.Header().Get("Content-Type") != "application/problem+json" {
		t.Errorf("malformed body: %d %v", w.Code, w.Header())
	}

	// The endpoint without the directives answers as before.
	w = send("GET", "/notes/1", "", "X-API-Key", key)
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" && ct != "application/problem+json" || w.Header().Get("Deprecation") != "" || w.Header().Get("Sunset") != "" {
		t.Errorf("notes.get: %d %v", w.Code, w.Header())
	}

	// Other transports.
	op, ok := srv.Operation("notes.old")
	if !ok || len(op.Scopes) != 1 || op.Scopes[0] != "notes" || len(op.AnyScopes) != 2 || op.AnyScopes[0] != "notes.read" || op.AnyScopes[1] != "notes.admin" || !op.Deprecated {
		t.Errorf("operation: %+v", op)
	}
	res, err := srv.Invoke(context.Background(), dovela.Call{Operation: "notes.old", Header: http.Header{"Authorization": {"Bearer notes+notes.admin"}}})
	if err != nil || res.Status != 200 || res.Header.Get("Content-Type") != oldType || string(res.Body) != "{\"id\":1,\"text\":\"old\"}\n" {
		t.Errorf("Invoke: %v %+v", err, res)
	}
	dates("Invoke", res.Header)
	res, err = srv.Invoke(context.Background(), dovela.Call{Operation: "notes.old", Header: http.Header{"Authorization": {"Bearer notes"}}})
	if err != nil || res.Status != 403 || res.Problem() == nil || res.Problem().Code != "insufficient_scope" {
		t.Errorf("Invoke without an alternative: %v %+v", err, res)
	}
}
`

// The module generated for describedApp builds, and its server enforces the
// alternatives and sends the dates and the media types.
func TestGeneratedDescribedRoutes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go command not found")
	}
	t.Parallel()
	f := describedApp()
	f["internal/e2e/e2e_test.go"] = describedE2E
	dir := testmod.Write(t, f)
	if err := codegen.Write(generate(t, dir)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gobin, "test", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test in the generated module failed: %v\n%s", err, b)
	}
}
