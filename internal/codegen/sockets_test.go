package codegen_test

import (
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/openapi"
	"github.com/LautaroTiamat/dovela/internal/testmod"
)

// The generated code of a WebSocket, from the message to the answer.
func TestSockets(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a generated module")
	}
	t.Parallel()
	f := testmod.Base()
	const rest = "internal/rest/notes.go"
	f.Replace(t, rest, "import (\n\t\"context\"\n", "import (\n\t\"context\"\n\n\t\"github.com/LautaroTiamat/dovela/live\"\n")
	f[rest] += tick(`
// Order is a message.
type Order struct {
	// ID of the note.
	ID int64 ~json:"id" validate:"min=1"~
	// Lines of the order.
	Lines []Line ~json:"lines" validate:"max=2"~
	// Tags of the order, with rules of v1.3.0 for the list and its elements.
	Tags []string ~json:"tags" validate:"max=3,unique,each,alnum"~
}

// Line is a line of an order.
type Line struct {
	// Text of the line.
	Text string ~json:"text" validate:"required"~
}

// Free is a message without rules.
type Free struct {
	// Text of it.
	Text string ~json:"text"~
}

// DeskInput is the input of Desk.
type DeskInput struct {
	// After is the last event received.
	After string ~query:"after" validate:"max=20"~
}

// Desk talks about the notes.
//
//dovela:route GET /desk
//dovela:security none
func (h *NoteHandler) Desk(ctx context.Context, in DeskInput) (live.Socket[Order, Note], error) {
	return live.Socket[Order, Note]{Receive: func(ctx context.Context, o Order) error {
		_, err := h.notes.Note(ctx, o.ID)
		return err
	}}, nil
}

// Chat takes anything.
//
//dovela:route GET /chat
//dovela:security none
func (h *NoteHandler) Chat(ctx context.Context) (live.Socket[Free, Note], error) {
	return live.Socket[Free, Note]{Receive: func(context.Context, Free) error { return nil }}, nil
}
`)
	f["internal/e2e/socket_test.go"] = tick(`package e2e

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"example.com/notes/internal/dovelagen"
	"github.com/LautaroTiamat/dovela"
)

const key = "k7Qm2xVb9TzLr4WcNp8HsYd3Jf6Gu5Ae"

type conn struct{ in, out []string }

func (c *conn) Upgrade(w http.ResponseWriter, r *http.Request, _ string) (dovela.WebSocketConn, error) {
	w.WriteHeader(101)
	return c, nil
}

func (c *conn) Read(context.Context) ([]byte, error) {
	if len(c.in) == 0 {
		return nil, io.EOF
	}
	m := c.in[0]
	c.in = c.in[1:]
	return []byte(m), nil
}

func (c *conn) Write(_ context.Context, m []byte) error { c.out = append(c.out, string(m)); return nil }
func (c *conn) Ping(context.Context) error              { return nil }
func (c *conn) Close(int, string) error                 { return nil }

func talk(t *testing.T, path, message string) string {
	t.Helper()
	s, off := dovela.DefaultSettings(), false
	s.APIKeys, s.Docs.Enabled = []string{key}, &off
	// The others make sure that the first one was handled.
	c := &conn{in: []string{message, "{}", "{}"}}
	srv, err := dovelagen.New(dovelagen.Deps{}, append(s.Options(), dovela.WithWebSockets(c, dovela.WebSocketOptions{}))...)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", path, nil)
	for k, v := range map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="} {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	if len(c.out) == 0 {
		return w.Body.String()
	}
	return c.out[0]
}

func TestSocket(t *testing.T) {
	for _, c := range []struct{ path, message, want string }{
		{"/desk", ~{"id":"1","data":{"id":1}}~, ~{"re":"1","event":"dovela.ok"}~},
		{"/desk", ~{"id":"1","data":{"id":0}}~, ~"field":"id"~},
		{"/desk", ~{"id":"1","data":{"id":1,"lines":[{"text":"a"},{}]}}~, ~"field":"lines[1].text"~},
		{"/desk", ~{"id":"1","data":{"id":1,"tags":["a","b-"]}}~, ~"field":"tags[1]"~},
		{"/desk", ~{"id":"1","data":{"id":1,"tags":["a","a"]}}~, ~"rule":"unique"~},
		{"/desk", ~{"id":"1","data":{"id":9,"tags":["a","b2"]}}~, "note_not_found"},
		{"/desk", ~{"id":"1","data":{"id":9}}~, "note_not_found"},
		{"/desk", ~{"id":"1","data":{"x":9}}~, "invalid_json"},
		{"/desk?after=123456789012345678901", "", "invalid_input"},
		{"/chat", ~{"id":"1","data":{"text":"a"}}~, "dovela.ok"},
	} {
		if got := talk(t, c.path, c.message); !strings.Contains(got, c.want) {
			t.Errorf("%s %s: %s", c.path, c.message, got)
		}
	}
}
`)
	dir, m, _ := analyzed(t, f)
	goRun(t, dir, "vet", "./...")
	goRun(t, dir, "test", "./...")

	// A message is read from the client, so the rules of v1.3.0 count in its
	// schema as they do in a body.
	for _, p := range schemaNamed(t, m, "Order").Properties {
		if p.Name == "tags" && (!p.Schema.UniqueItems || p.Schema.Items == nil || p.Schema.Items.Pattern != "^[A-Za-z0-9]+$") {
			t.Errorf("Order.tags: %+v", p.Schema)
		}
	}

	doc, err := openapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(strings.Fields(string(doc)), "")
	if !strings.Contains(s, `"101":{"description":"TheWebSocketisopen.","x-dovela-message-data":{"$ref":"#/components/schemas/Order"},"x-dovela-event-data":{"$ref":"#/components/schemas/Note"}}`) {
		t.Error(string(doc))
	}
}
