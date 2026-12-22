package codegen_test

import (
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/openapi"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The generated code of a stream of events, from the input to the events.
func TestStreams(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a generated module")
	}
	t.Parallel()
	f := testmod.Base()
	const rest = "internal/rest/notes.go"
	f.Replace(t, rest, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/live\"\n")
	f[rest] += tick(`
// WatchInput is the input of Watch.
type WatchInput struct {
	// ID of the note.
	ID int64 ~path:"id" validate:"min=1"~
	// LastEventID is the last event received.
	LastEventID string ~header:"Last-Event-ID" validate:"max=20"~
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
		_ = yield(live.Event[Note]{ID: in.LastEventID + "1", Name: "changed", Data: Note{ID: n.ID, Text: n.Text}}, nil)
	}, nil
}
`)
	withRequests(f,
		`{"GET", "/notes/1/events", "", "200"}`, `{"GET", "/notes/0/events", "", "400 id"}`, `{"GET", "/notes/9/events", "", "404"}`)
	f["internal/e2e/stream_test.go"] = `package e2e
import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"example.com/notes/internal/dovelagen"
)
func TestStream(t *testing.T) {
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	srv, err := dovelagen.New(dovelagen.Deps{}, s.Options()...)
	if err != nil { t.Fatal(err) }
	r := httptest.NewRequest("GET", "/notes/1/events", nil)
	r.Header.Set("Last-Event-ID", "7")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	if !strings.HasSuffix(w.Body.String(), "\n\nid: 71\nevent: changed\ndata: {\"id\":1,\"text\":\"hello\"}\n\n") || w.Header().Get("Content-Type") != "text/event-stream" {
		t.Errorf("%v %q", w.Header(), w.Body)
	}
}
`
	dir, m, _ := analyzed(t, f)
	goRun(t, dir, "test", "./...")

	doc, err := openapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(strings.Fields(string(doc)), "")
	if !strings.Contains(s, `"content":{"text/event-stream":{"schema":{"type":"string","description":`) ||
		!strings.Contains(s, `"x-dovela-event-data":{"$ref":"#/components/schemas/Note"}`) {
		t.Error(string(doc))
	}
}
