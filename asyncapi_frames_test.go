package dovela

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/asyncapi"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/schematest"
	"github.com/LautaroTiamat/dovela/live"
)

// The AsyncAPI document describes the messages of a WebSocket and of an
// event stream in its own words (internal/asyncapi), apart from the code
// that writes and reads them (sockets.go, events.go). The tests of this file
// hold the two together: they run a real socket and a real stream, take
// every kind of message that crosses them, and check each one against the
// schema that the document of the same manifest gives for it. A change of
// the format that the document does not follow fails here.
//
// Binary messages have no schema: the document says in words what they are,
// and the test checks those words.
//
// To cover a new kind of message: describe it in internal/asyncapi, then make
// the conversation below produce it and pass it to check with its key. Until
// then frameDoc.complete fails, because the document has a message that no
// test saw.

// framesManifest has a WebSocket and an event stream whose data is typed, so
// that the data of a message is checked too.
const framesManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"},
  "endpoints": [
    {"id": "items.desk", "method": "GET", "path": "/items/desk", "summary": "Talks about items.", "security": "none", "status": 101, "stream": true,
     "message": {"name": "Item"}, "output": {"name": "Item"}},
    {"id": "items.watch", "method": "GET", "path": "/items/events", "summary": "Sends items.", "security": "none", "status": 200, "stream": true,
     "output": {"name": "Item"}}
  ],
  "schemas": [{"name": "Item", "type": "object", "required": ["n"],
    "properties": [{"name": "n", "schema": {"type": "integer"}}, {"name": "text", "schema": {"type": "string"}}]}]
}`

// frameDoc is the AsyncAPI document of a manifest, with the messages of its
// channels that the test has seen.
type frameDoc struct {
	doc    map[string]any
	schema *schematest.Schema
	seen   map[string]bool // "<channel> <message key>"
}

func newFrameDoc(t *testing.T, manifest string) *frameDoc {
	t.Helper()
	m, err := model.Decode([]byte(manifest))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := asyncapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	d := &frameDoc{seen: map[string]bool{}}
	if err := json.Unmarshal(raw, &d.doc); err != nil {
		t.Fatal(err)
	}
	d.schema = schematest.New(d.doc)
	return d
}

// at follows keys from the root of the document; nil when one is missing.
func (d *frameDoc) at(keys ...string) any {
	var v any = d.doc
	for _, k := range keys {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

// problems returns what keeps message from being the message key of the
// channel, as the document describes it; nil when it is one.
func (d *frameDoc) problems(t *testing.T, channel, key, message string) []string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(message), &v); err != nil {
		return []string{"it is not JSON: " + err.Error()}
	}
	problems, err := d.schema.ValidateAt("#/channels/"+schematest.Pointer(channel)+"/messages/"+schematest.Pointer(key)+"/payload", v)
	if err != nil {
		t.Fatalf("%s %s: %v", channel, key, err)
	}
	return problems
}

// check fails the test unless message is the message key of the channel.
func (d *frameDoc) check(t *testing.T, channel, key, message string) {
	t.Helper()
	d.seen[channel+" "+key] = true
	if problems := d.problems(t, channel, key, message); len(problems) > 0 {
		t.Errorf("%s: this is not the %q that the document describes:\n%s\n%s", channel, key, message, strings.Join(problems, "\n"))
	}
}

// complete fails the test unless every message that the document gives the
// channel was checked, and the validator knew every keyword it met.
func (d *frameDoc) complete(t *testing.T, channel string) {
	t.Helper()
	messages, _ := d.at("channels", channel, "messages").(map[string]any)
	if len(messages) == 0 {
		t.Fatalf("the document has no messages for %s", channel)
	}
	keys := make([]string, 0, len(messages))
	for key := range messages {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !d.seen[channel+" "+key] {
			t.Errorf("%s: the document describes the message %q, and no real one was checked against it", channel, key)
		}
	}
	if unknown := d.schema.Unsupported(); len(unknown) > 0 {
		t.Errorf("the validator does not know these keywords, so it proved less than it says: %v", unknown)
	}
}

// framesServer serves framesManifest: the socket and the events are the
// ones given.
func framesServer(t *testing.T, u WebSocketUpgrader, socket desk, events watch) *Server {
	t.Helper()
	srv, err := New(App{Manifest: []byte(framesManifest), Routes: []Route{
		deskRoutes(socket)[0],
		{ID: "items.watch", Method: "GET", Path: "/items/events", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			e, err := events(r.Context())
			if err != nil {
				return err
			}
			return ServeEvents(w, r, e)
		}},
	}}, quiet(), withRateLimit(0, 0), WithWebSockets(u, WebSocketOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

var errItemGone = fault.NotFound("item_not_found", "The item does not exist.")

// Every message of a WebSocket, in both directions, is the one that the
// document describes: the events, the positions and the resets that the
// server sends, the messages that it accepts, its answers to them, and the
// problem that ends the conversation. What the document calls a wrong
// message, the server refuses.
func TestAsyncAPIDescribesSocketMessages(t *testing.T) {
	const channel = "items.desk"
	d := newFrameDoc(t, framesManifest)
	fail := make(chan struct{})
	u := &wires{opened: make(chan *wire, 1)}
	binary := make(chan string, 1)
	srv := framesServer(t, binaryWires{u}, func(ctx context.Context) (live.Socket[item, item], error) {
		return live.Socket[item, item]{
			Events: func(yield func(live.Event[item], error) bool) {
				for _, e := range []live.Event[item]{
					{ID: "a-1", Kind: live.Position},
					{ID: "a-2", Name: "sold", Data: item{N: 1, Text: "one"}},
					{Data: item{N: 2}},
					{ID: "a-3", Kind: live.Reset},
					{Kind: live.Reset},
				} {
					if !yield(e, nil) {
						return
					}
				}
				select {
				case <-ctx.Done():
				case <-fail:
					yield(live.Event[item]{}, errItemGone)
				}
			},
			Receive: func(_ context.Context, in item) error {
				if in.Text == "missing" {
					return errItemGone
				}
				return nil
			},
			ReceiveBinary: func(_ context.Context, m []byte) error {
				if string(m) == "missing" {
					return errItemGone
				}
				binary <- string(m)
				return nil
			},
		}, nil
	}, nil)
	c := dial(t, srv, u, "/items/desk")

	// What the server sends by itself.
	for _, key := range []string{"position", "event", "event", "reset", "reset"} {
		d.check(t, channel, key, c.next(t))
	}

	// What the client sends, and the answer to each message. The longest id
	// is the one of the document.
	limit, _ := d.at("channels", channel, "messages", "message", "payload", "properties", "id", "maxLength").(float64)
	if limit < 1 {
		t.Fatalf("the document gives the id of a message no maxLength: %v", d.at("channels", channel, "messages", "message", "payload"))
	}
	longest := strings.Repeat("x", int(limit))
	for _, m := range []struct {
		send   string
		valid  bool   // a message, as the document describes it
		answer string // the message key of the answer; none without an id
	}{
		{`{"id":"1","data":{"n":7}}`, true, "ok"},
		{`{"data":{"n":8}}`, true, ""},
		{`{"id":"2","data":{"n":1,"text":"missing"}}`, true, "problem"},
		{`{"data":{"n":1,"text":"missing"}}`, true, "problem"},
		{`{"id":"` + longest + `","data":{"n":1}}`, true, "ok"},
		{`{"id":"` + longest + `x","data":{"n":1}}`, false, "problem"},
		{`{"id":"3","data":{"n":1},"more":1}`, false, "problem"},
		{`{"id":"4"}`, false, "problem"},
		{`{"id":5,"data":{"n":1}}`, false, "problem"},
		{`{"id":"6","data":{"n":9}}`, true, "ok"},
	} {
		problems := d.problems(t, channel, "message", m.send)
		if m.valid {
			d.check(t, channel, "message", m.send)
		} else if len(problems) == 0 {
			t.Errorf("the document accepts the message %s, and the server must refuse it", m.send)
		}
		c.in <- m.send
		if m.answer == "" {
			continue
		}
		answer := c.next(t)
		d.check(t, channel, m.answer, answer)
		if !m.valid && len(d.problems(t, channel, "ok", answer)) == 0 {
			t.Errorf("the server accepted %s, which the document does not describe: %s", m.send, answer)
		}
	}

	// The limit of the id is in bytes, which maxLength cannot say: the
	// description says it, and the server holds to it.
	description, _ := d.at("channels", channel, "messages", "message", "payload", "properties", "id", "description").(string)
	if !strings.Contains(description, strconv.Itoa(int(limit))+" bytes") {
		t.Errorf("the description of the id does not give its limit in bytes: %q", description)
	}
	c.in <- `{"id":"` + strings.Repeat("é", int(limit)) + `","data":{"n":1}}`
	if answer := c.next(t); len(d.problems(t, channel, "problem", answer)) > 0 {
		t.Errorf("an id of %d characters and twice the bytes was not refused: %s", int(limit), answer)
	}

	// A binary message is not one that the document describes, and the
	// description of the channel says so. It says too that nothing answers one
	// that works, and that the problem of one that fails has an empty re.
	about, _ := d.at("channels", channel, "description").(string)
	for _, want := range []string{"Only text messages in the dovela.v1 format are described here.", "no answer when they work", "answered with the message problem, with an empty re"} {
		if !strings.Contains(about, want) {
			t.Errorf("the description of the channel does not say %q: %q", want, about)
		}
	}
	c.in <- "bin:\x00\x01"
	if m := <-binary; m != "\x00\x01" {
		t.Errorf("the binary message arrived as %q", m)
	}
	c.in <- "bin:missing"
	answer := c.next(t) // the first thing after both: the other had no answer
	d.check(t, channel, "problem", answer)
	if !strings.HasPrefix(answer, `{"re":"","event":"dovela.problem"`) {
		t.Errorf("the answer to a binary message that failed: %s", answer)
	}

	// The problem that ends the conversation names no message.
	close(fail)
	last := c.next(t)
	d.check(t, channel, "problem", last)
	if strings.Contains(last, `"re"`) {
		t.Errorf("the problem that ends the conversation answers a message: %s", last)
	}
	c.ended(t)
	d.complete(t, channel)
}

// Every event of an event stream is the one that the document describes:
// the payload of a message is the data of the server-sent event, and the
// name of a message, when it has one, is the name of the event.
func TestAsyncAPIDescribesStreamEvents(t *testing.T) {
	const channel = "items.watch"
	d := newFrameDoc(t, framesManifest)
	srv := framesServer(t, &wires{opened: make(chan *wire, 1)}, nil, func(context.Context) (live.Events[item], error) {
		return func(yield func(live.Event[item], error) bool) {
			for _, e := range []live.Event[item]{
				{ID: "a-1", Kind: live.Position},
				{ID: "a-2", Name: "sold", Data: item{N: 1, Text: "one"}},
				{Data: item{N: 2}},
				{Kind: live.Reset},
			} {
				if !yield(e, nil) {
					return
				}
			}
			yield(live.Event[item]{}, errItemGone)
		}, nil
	})
	ts := httptest.NewServer(srv.Handler())
	defer func() { ts.CloseClientConnections(); ts.Close() }()
	resp, _ := open(t, ts.URL+"/items/events")
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	// The names that the document gives to its messages.
	named := map[string]string{}
	messages, _ := d.at("channels", channel, "messages").(map[string]any)
	for key, m := range messages {
		if name, _ := m.(map[string]any)["name"].(string); name != "" {
			named[name] = key
		}
	}
	events := 0
	for _, block := range strings.Split(string(body), "\n\n") {
		name, data, hasData := "", "", false
		for _, line := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				name = v
			}
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				data, hasData = v, true
			}
		}
		if !hasData {
			continue // the retry time, or a position: no event reaches the client
		}
		events++
		key, ok := named[name]
		if !ok {
			key = "event"
		}
		d.check(t, channel, key, data)
	}
	if events != 4 {
		t.Errorf("%d events with data, want 4:\n%s", events, body)
	}
	d.complete(t, channel)
}
