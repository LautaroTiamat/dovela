package asyncapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/openapi"
	"github.com/LautaroTiamat/dovela/internal/schematest"
)

// fixtures returns the manifests of testdata by name: one with event
// streams ("events"), one with WebSockets ("sockets") and one with neither
// ("none").
func fixtures(t *testing.T) map[string]*model.Manifest {
	t.Helper()
	files, err := filepath.Glob("testdata/*.manifest.json")
	if err != nil || len(files) < 3 {
		t.Fatalf("fixtures: %v %v", files, err)
	}
	out := map[string]*model.Manifest{}
	for _, f := range files {
		out[strings.TrimSuffix(filepath.Base(f), ".manifest.json")] = load(t, f)
	}
	return out
}

func load(t *testing.T, file string) *model.Manifest {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	m, err := model.Decode(raw)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return m
}

// examples returns the manifests that the examples of the repository embed,
// as generated code gives them to the runtime.
func examples(t *testing.T) map[string]*model.Manifest {
	t.Helper()
	files, _ := filepath.Glob("../../examples/*/internal/dovelagen/dovela.manifest.json")
	if len(files) < 2 {
		t.Fatalf("the manifests of the examples were not found: %v", files)
	}
	out := map[string]*model.Manifest{}
	for _, f := range files {
		out[filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(f))))] = load(t, f)
	}
	return out
}

func generate(t *testing.T, m *model.Manifest) []byte {
	t.Helper()
	out, err := Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// tree decodes a document into maps and slices.
func tree(t *testing.T, doc []byte) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(doc, &v); err != nil {
		t.Fatalf("the document is not JSON: %v", err)
	}
	return v
}

// at follows keys from v; nil when one is missing.
func at(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func members(v any) []string {
	m, _ := v.(map[string]any)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// The documents of the fixtures, byte for byte. Record them again with
// ASYNCAPI_RECORD=1 after a change that is meant to change them.
func TestGolden(t *testing.T) {
	for name, m := range fixtures(t) {
		got := generate(t, m)
		file := filepath.Join("testdata", name+".asyncapi.json")
		if os.Getenv("ASYNCAPI_RECORD") != "" {
			if err := os.WriteFile(file, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: the document changed; if that is intended, record it with ASYNCAPI_RECORD=1\n%s", name, got)
		}
	}
}

// Two runs give the same bytes, also from two decodings of the manifest, and
// the output ends with one line break and is indented with two spaces.
func TestDeterministic(t *testing.T) {
	for _, file := range []string{"testdata/events.manifest.json", "testdata/sockets.manifest.json"} {
		m := load(t, file)
		a, b, c := generate(t, m), generate(t, m), generate(t, load(t, file))
		if !bytes.Equal(a, b) || !bytes.Equal(a, c) {
			t.Errorf("%s: the output changes between runs", file)
		}
		if !bytes.HasSuffix(a, []byte("}\n")) || bytes.HasSuffix(a, []byte("\n\n")) || !bytes.HasPrefix(a, []byte("{\n  \"asyncapi\": \"3.0.0\",\n")) {
			t.Errorf("%s: the output is not indented JSON with a final line break", file)
		}
	}
}

// Without streams the document is valid and empty; with them, nothing of an
// endpoint that is not a stream appears: not its ID, its path or a schema
// that only it uses.
func TestOnlyStreams(t *testing.T) {
	fx := fixtures(t)
	if Has(fx["none"]) || !Has(fx["events"]) || !Has(fx["sockets"]) || Has(nil) || Has(&model.Manifest{}) {
		t.Error("Has is wrong about a fixture")
	}
	none := tree(t, generate(t, fx["none"]))
	if ch, ok := none["channels"].(map[string]any); !ok || len(ch) != 0 {
		t.Errorf("channels without streams: %v", none["channels"])
	}
	if ops, ok := none["operations"].(map[string]any); !ok || len(ops) != 0 {
		t.Errorf("operations without streams: %v", none["operations"])
	}
	if got := members(at(none, "components")); !slices.Equal(got, []string{"schemas"}) {
		t.Errorf("components without streams: %v", got)
	}
	if got := members(at(none, "components", "schemas")); !slices.Equal(got, []string{"DovelaProblem"}) {
		t.Errorf("schemas without streams: %v", got)
	}

	doc := generate(t, fx["events"])
	for _, absent := range []string{"stock.list", `"/stock"`, "StockPage", "Owner", "FollowRequest", "Lists the stock"} {
		if bytes.Contains(doc, []byte(absent)) {
			t.Errorf("%q, of an endpoint that is not a stream, is in the document", absent)
		}
	}
	events := tree(t, doc)
	if got := members(events["channels"]); !slices.Equal(got, []string{"clock.ticks", "files.follow", "stock.watch"}) {
		t.Errorf("channels: %v", got)
	}
	if got := members(at(events, "components", "schemas")); !slices.Equal(got, []string{"DovelaProblem", "Entry", "Kind", "Label", "StockChange"}) {
		t.Errorf("schemas: %v", got)
	}
}

// What the document says of each kind of endpoint, member by member.
func TestContents(t *testing.T) {
	fx := fixtures(t)
	events, sockets := tree(t, generate(t, fx["events"])), tree(t, generate(t, fx["sockets"]))

	// The identity of the application, with the fallbacks of OpenAPI.
	if at(events, "info", "title") != "Depot" || at(events, "info", "version") != "2.1.0" || at(events, "info", "description") != "The stock of a depot, as it changes." {
		t.Errorf("info: %v", events["info"])
	}
	if at(sockets, "info", "title") != "example.com/tills" || at(sockets, "info", "version") != "0.0.0" || at(sockets, "info", "description") != nil {
		t.Errorf("info without a name: %v", sockets["info"])
	}
	if events["defaultContentType"] != "application/json" || events["servers"] != nil {
		t.Errorf("content type %v, servers %v", events["defaultContentType"], events["servers"])
	}

	// An event stream: the address, its parameter, the three messages and
	// the HTTP binding with the query.
	watch := at(events, "channels", "stock.watch")
	if at(watch, "address") != "/stock/{shelf}/events" || at(watch, "parameters", "shelf", "description") != "Shelf is the number of the shelf." ||
		at(watch, "bindings") != nil || !strings.HasPrefix(at(watch, "description").(string), "Each event is called") {
		t.Errorf("stock.watch: %v", watch)
	}
	if strings.Contains(at(watch, "description").(string), "Binary") {
		t.Error("an event stream speaks of binary messages")
	}
	if got := members(at(watch, "messages")); !slices.Equal(got, []string{"event", "problem", "reset"}) {
		t.Errorf("messages of an event stream: %v", got)
	}
	if at(watch, "messages", "event", "payload", "$ref") != "#/components/schemas/StockChange" ||
		at(watch, "messages", "reset", "payload", "type") != "null" || at(watch, "messages", "reset", "name") != "dovela.reset" ||
		at(watch, "messages", "problem", "payload", "$ref") != "#/components/schemas/DovelaProblem" || at(watch, "messages", "problem", "name") != "dovela.problem" {
		t.Errorf("messages of stock.watch: %v", at(watch, "messages"))
	}
	send := at(events, "operations", "stock.watch.send")
	if at(send, "action") != "send" || at(send, "channel", "$ref") != "#/channels/stock.watch" || at(send, "summary") != "Sends the stock of a shelf as it changes." ||
		at(send, "bindings", "http", "method") != "GET" || at(send, "bindings", "http", "bindingVersion") != "0.3.0" ||
		at(send, "security") != nil || at(send, "x-dovela-scopes") != nil {
		t.Errorf("stock.watch.send: %v", send)
	}
	query := at(send, "bindings", "http", "query")
	if at(query, "type") != "object" || !slices.Equal(members(at(query, "properties")), []string{"kind", "since"}) ||
		fmt.Sprint(at(query, "required")) != "[kind]" || at(query, "properties", "since", "description") != "Since leaves out older changes." ||
		at(query, "properties", "since", "format") != "date-time" || at(query, "properties", "kind", "$ref") != "#/components/schemas/Kind" {
		t.Errorf("query of stock.watch: %v", query)
	}
	if at(events, "operations", "stock.watch.receive") != nil {
		t.Error("an event stream has a receive operation")
	}
	if got := fmt.Sprint(at(send, "tags")); got != "[map[name:Stock]]" {
		t.Errorf("tags: %s", got)
	}

	// A POST stream below a wildcard, with both schemes and scopes; its body
	// is not described.
	follow, followSend := at(events, "channels", "files.follow"), at(events, "operations", "files.follow.send")
	if at(follow, "address") != "/files/{path}" || at(follow, "parameters", "path", "description") != "Path is the folder." || at(follow, "description") != nil {
		t.Errorf("files.follow: %v", follow)
	}
	if at(followSend, "bindings", "http", "method") != "POST" || fmt.Sprint(at(followSend, "x-dovela-scopes")) != "[files:read files:follow]" ||
		fmt.Sprint(at(followSend, "security")) != "[map[$ref:#/components/securitySchemes/apiKey] map[$ref:#/components/securitySchemes/bearer]]" {
		t.Errorf("files.follow.send: %v", followSend)
	}
	if at(follow, "messages", "event", "payload", "type") != "array" || at(follow, "messages", "event", "payload", "items", "$ref") != "#/components/schemas/Entry" {
		t.Errorf("an output without a name: %v", at(follow, "messages", "event"))
	}

	// A stream without an output type has no event message, and "{$}" is
	// not part of an address.
	ticks := at(events, "channels", "clock.ticks")
	if at(ticks, "address") != "/clock/" || at(ticks, "parameters") != nil || !slices.Equal(members(at(ticks, "messages")), []string{"problem", "reset"}) {
		t.Errorf("clock.ticks: %v", ticks)
	}
	if got := fmt.Sprint(at(events, "operations", "clock.ticks.send", "messages")); got != "[map[$ref:#/channels/clock.ticks/messages/reset] map[$ref:#/channels/clock.ticks/messages/problem]]" {
		t.Errorf("messages of clock.ticks.send: %s", got)
	}
	if at(events, "operations", "clock.ticks.send", "bindings", "http", "query") != nil {
		t.Error("a binding has a query without parameters")
	}

	// The schemes, as the manifest names the header; no word about
	// subprotocols without a WebSocket.
	schemes := at(events, "components", "securitySchemes")
	if fmt.Sprint(at(schemes, "apiKey")) != "map[in:header name:X-Depot-Key type:httpApiKey]" ||
		fmt.Sprint(at(schemes, "bearer")) != "map[bearerFormat:JWT scheme:bearer type:http]" {
		t.Errorf("security schemes: %v", schemes)
	}

	// A WebSocket: the six frames, both operations, and the binding with the
	// query, the headers and the cookies.
	open := at(sockets, "channels", "tills.open")
	if at(open, "address") != "/tills/{id}" || at(open, "description") != "Each message is a sale.\n\n"+deprecatedNote+"\n\n"+binaryNote {
		t.Errorf("tills.open: %v %q", at(open, "address"), at(open, "description"))
	}
	if got := members(at(open, "messages")); !slices.Equal(got, []string{"event", "message", "ok", "position", "problem", "reset"}) {
		t.Errorf("messages of a WebSocket: %v", got)
	}
	msg := at(open, "messages", "message", "payload")
	if at(msg, "type") != "object" || at(msg, "additionalProperties") != false || fmt.Sprint(at(msg, "required")) != "[data]" ||
		at(msg, "properties", "id", "maxLength") != float64(64) || at(msg, "properties", "id", "description") != "At most 64 bytes in UTF-8. It comes back in re." ||
		at(msg, "properties", "data", "$ref") != "#/components/schemas/Sale" {
		t.Errorf("message frame: %v", msg)
	}
	for frame, want := range map[string]string{
		"event":    `{"properties":{"data":{"$ref":"#/components/schemas/StockChange"},"event":{"type":"string"},"id":{"type":"string"}},"required":["data"],"type":"object"}`,
		"position": `{"properties":{"id":{"type":"string"}},"required":["id"],"type":"object"}`,
		"ok":       `{"properties":{"event":{"const":"dovela.ok"},"re":{"type":"string"}},"required":["re","event"],"type":"object"}`,
		"reset":    `{"properties":{"event":{"const":"dovela.reset"},"id":{"type":"string"}},"required":["event"],"type":"object"}`,
		"problem":  `{"properties":{"data":{"$ref":"#/components/schemas/DovelaProblem"},"event":{"const":"dovela.problem"},"re":{"type":"string"}},"required":["event","data"],"type":"object"}`,
	} {
		got, _ := json.Marshal(at(open, "messages", frame, "payload"))
		if string(got) != want {
			t.Errorf("%s frame:\n%s\nwant\n%s", frame, got, want)
		}
	}
	ws := at(open, "bindings", "ws")
	if at(ws, "method") != "GET" || at(ws, "bindingVersion") != "0.1.0" ||
		!slices.Equal(members(at(ws, "query", "properties")), []string{"after", "shop"}) || fmt.Sprint(at(ws, "query", "required")) != "[shop]" ||
		!slices.Equal(members(at(ws, "headers", "properties")), []string{"Cookie", "X-Till-Zone"}) || fmt.Sprint(at(ws, "headers", "required")) != "[X-Till-Zone]" {
		t.Errorf("ws binding: %v", ws)
	}
	if at(ws, "query", "properties", "shop", "$ref") != "#/components/schemas/ShopID" || at(sockets, "components", "schemas", "ShopID", "format") != "uuid" {
		t.Error("the schema of a query parameter is not in the components")
	}
	// Cookies have no member in a binding: they are in an extension of it.
	if got, _ := json.Marshal(at(ws, "x-dovela-cookies")); string(got) != `{"properties":{"session":{"type":"string"}},"type":"object"}` {
		t.Errorf("cookies of a WebSocket: %s", got)
	}
	if got, _ := json.Marshal(at(followSend, "bindings", "http", "x-dovela-cookies")); string(got) !=
		`{"properties":{"visitor":{"description":"Visitor is the session of the browser.","minLength":16,"type":"string"}},"required":["visitor"],"type":"object"}` {
		t.Errorf("cookies of an event stream: %s", got)
	}
	for _, binding := range []any{at(sockets, "channels", "chat.talk", "bindings", "ws"), at(events, "operations", "stock.watch.send", "bindings", "http")} {
		if binding == nil || at(binding, "x-dovela-cookies") != nil {
			t.Errorf("cookies without a cookie parameter: %v", binding)
		}
	}
	sendMsgs, recvMsgs := fmt.Sprint(at(sockets, "operations", "tills.open.send", "messages")), fmt.Sprint(at(sockets, "operations", "tills.open.receive", "messages"))
	if sendMsgs != "[map[$ref:#/channels/tills.open/messages/event] map[$ref:#/channels/tills.open/messages/position] map[$ref:#/channels/tills.open/messages/ok] map[$ref:#/channels/tills.open/messages/reset] map[$ref:#/channels/tills.open/messages/problem]]" ||
		recvMsgs != "[map[$ref:#/channels/tills.open/messages/message]]" {
		t.Errorf("messages of the operations:\n%s\n%s", sendMsgs, recvMsgs)
	}
	for _, id := range []string{"tills.open.send", "tills.open.receive"} {
		op := at(sockets, "operations", id)
		if at(op, "action") != strings.TrimPrefix(id, "tills.open.") || at(op, "bindings") != nil || at(op, "x-dovela-deprecated") != true ||
			fmt.Sprint(at(op, "security")) != "[map[$ref:#/components/securitySchemes/apiKey]]" || fmt.Sprint(at(op, "x-dovela-scopes")) != "[tills:use]" {
			t.Errorf("%s: %v", id, op)
		}
	}

	// A WebSocket without events sends no event frame, and one without a
	// description keeps the sentence about binary messages.
	talk := at(sockets, "channels", "chat.talk")
	if !slices.Equal(members(at(talk, "messages")), []string{"message", "ok", "position", "problem", "reset"}) || at(talk, "description") != binaryNote {
		t.Errorf("chat.talk: %v", talk)
	}
	if at(talk, "messages", "message", "payload", "properties", "data", "properties", "text", "maxLength") != float64(500) {
		t.Errorf("a message type without a name: %v", at(talk, "messages", "message"))
	}
	if at(talk, "bindings", "ws", "query") != nil || at(talk, "bindings", "ws", "headers") != nil {
		t.Errorf("a binding without parameters: %v", at(talk, "bindings"))
	}

	// With a WebSocket, both schemes say how a browser sends the credential;
	// the header has its default name.
	schemes = at(sockets, "components", "securitySchemes")
	if at(schemes, "apiKey", "name") != "X-API-Key" || !strings.Contains(at(schemes, "apiKey", "description").(string), "dovela.apikey.") ||
		!strings.Contains(at(schemes, "bearer", "description").(string), "dovela.bearer.") {
		t.Errorf("security schemes with a WebSocket: %v", schemes)
	}
}

// refs returns every "$ref" of v.
func refs(v any, found []string) []string {
	switch v := v.(type) {
	case map[string]any:
		for k, sub := range v {
			if s, ok := sub.(string); ok && k == "$ref" {
				found = append(found, s)
			} else {
				found = refs(sub, found)
			}
		}
	case []any:
		for _, sub := range v {
			found = refs(sub, found)
		}
	}
	return found
}

// deref returns what the reference names in doc, as RFC 6901 reads it in a
// URI fragment.
func deref(doc map[string]any, ref string) (any, bool) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, false
	}
	var node any = doc
	for _, token := range strings.Split(ref[2:], "/") {
		token, err := url.PathUnescape(token)
		if err != nil {
			return nil, false
		}
		token = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
		m, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}
		if node, ok = m[token]; !ok {
			return nil, false
		}
	}
	return node, true
}

// Every reference of a document names something that the document has.
func TestRefsResolve(t *testing.T) {
	docs := map[string]*model.Manifest{}
	for name, m := range fixtures(t) {
		docs[name] = m
	}
	for name, m := range examples(t) {
		docs["example "+name] = m
	}
	docs["odd names"] = oddNames()
	for name, m := range docs {
		doc := tree(t, generate(t, m))
		all := refs(doc, nil)
		if name == "events" && len(all) < 20 {
			t.Fatalf("only %d references found: the scan is broken", len(all))
		}
		for _, r := range all {
			if _, ok := deref(doc, r); !ok {
				t.Errorf("%s: %s names nothing", name, r)
			}
		}
	}
}

// A reference to a schema that the manifest lacks is no error: it is
// written as it is, and the rest of the document is complete.
func TestDanglingRef(t *testing.T) {
	m := &model.Manifest{Schema: 1, App: model.AppInfo{Name: "Dangling"}, Endpoints: []model.Endpoint{{
		ID: "a.watch", Method: "GET", Path: "/a", Security: "none", Stream: true,
		Output: &model.TypeRef{Name: "Gone"},
		Params: []model.Param{{Name: "q", In: "query", Schema: model.Schema{Ref: "AlsoGone"}}},
	}, {
		ID: "a.talk", Method: "GET", Path: "/b", Security: "none", Stream: true,
		Message: &model.TypeRef{Name: "Half"}, Output: &model.TypeRef{},
	}}, Schemas: []model.Schema{{Name: "Half", Type: "object", Properties: []model.Property{{Name: "x", Schema: model.Schema{Ref: "Missing"}}}}}}
	doc := tree(t, generate(t, m))
	if at(doc, "channels", "a.watch", "messages", "event", "payload", "$ref") != "#/components/schemas/Gone" ||
		at(doc, "operations", "a.watch.send", "bindings", "http", "query", "properties", "q", "$ref") != "#/components/schemas/AlsoGone" ||
		at(doc, "components", "schemas", "Half", "properties", "x", "$ref") != "#/components/schemas/Missing" {
		t.Errorf("the references were not kept: %v", doc)
	}
	if got := members(at(doc, "components", "schemas")); !slices.Equal(got, []string{"DovelaProblem", "Half"}) {
		t.Errorf("schemas: %v", got)
	}
	// A type reference with neither a name nor a schema is any value.
	if payload, ok := at(doc, "channels", "a.talk", "messages", "event", "payload", "properties", "data").(map[string]any); !ok || len(payload) != 0 {
		t.Errorf("an empty type reference: %v", at(doc, "channels", "a.talk", "messages", "event"))
	}
}

var expression = regexp.MustCompile(`\{([^{}]*)\}`)

// structure checks what the text of the AsyncAPI 3.0.0 specification asks
// of a document and its JSON Schema cannot express.
func structure(doc map[string]any) (problems []string) {
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if doc["asyncapi"] != Version {
		bad("asyncapi is %v", doc["asyncapi"])
	}
	if _, ok := at(doc, "info", "title").(string); !ok {
		bad("info.title is missing")
	}
	if _, ok := at(doc, "info", "version").(string); !ok {
		bad("info.version is missing")
	}
	channels, _ := doc["channels"].(map[string]any)
	operations, _ := doc["operations"].(map[string]any)
	if channels == nil || operations == nil {
		bad("channels or operations are missing")
	}
	usedSchemes, usedMessages := map[string]bool{}, map[string]bool{}
	for id, ch := range channels {
		address, _ := at(ch, "address").(string)
		params, hasParams := at(ch, "parameters").(map[string]any)
		inAddress := map[string]bool{}
		for _, m := range expression.FindAllStringSubmatch(address, -1) {
			inAddress[m[1]] = true
			if _, ok := params[m[1]]; !ok {
				bad("channel %s: the address has {%s} and no parameter for it", id, m[1])
			}
		}
		// "It MUST be present only when the address contains Channel Address
		// Expressions."
		if hasParams && len(inAddress) == 0 {
			bad("channel %s has parameters and no expression in its address", id)
		}
		for name, p := range params {
			if !inAddress[name] {
				bad("channel %s: parameter %s is not in the address", id, name)
			}
			if at(p, "schema") != nil {
				bad("channel %s: parameter %s has a schema, which AsyncAPI 3 removed", id, name)
			}
		}
		if msgs, _ := at(ch, "messages").(map[string]any); len(msgs) == 0 {
			bad("channel %s has no messages", id)
		}
		for name, binding := range map[string]any{"query": at(ch, "bindings", "ws", "query"), "headers": at(ch, "bindings", "ws", "headers"), "x-dovela-cookies": at(ch, "bindings", "ws", "x-dovela-cookies")} {
			// "This schema MUST be of type object and have a properties key."
			if binding != nil && (at(binding, "type") != "object" || at(binding, "properties") == nil) {
				bad("channel %s: %s of the ws binding is not an object schema with properties", id, name)
			}
		}
	}
	for id, op := range operations {
		action, _ := at(op, "action").(string)
		channel, _ := at(op, "channel", "$ref").(string)
		if action != "send" && action != "receive" {
			bad("operation %s: action %q", id, action)
		}
		target, ok := deref(doc, channel)
		if !ok || !strings.HasPrefix(channel, "#/channels/") {
			bad("operation %s: its channel %q is not a channel of the document", id, channel)
			continue
		}
		// Operation IDs are the channel ID and the action.
		found := false
		for cid, ch := range channels {
			if same(ch, target) && id == cid+"."+action {
				found = true
			}
		}
		if !found {
			bad("operation %s is not <channel>.%s", id, action)
		}
		msgs, _ := at(op, "messages").([]any)
		if len(msgs) == 0 {
			bad("operation %s has no messages", id)
		}
		for _, m := range msgs {
			// "It MUST contain a subset of the messages defined in the
			// channel referenced in this operation."
			r, _ := at(m, "$ref").(string)
			if _, ok := deref(doc, r); !ok || !strings.HasPrefix(r, channel+"/messages/") {
				bad("operation %s: message %q is not a message of its channel", id, r)
			}
			if usedMessages[r] {
				bad("message %s is in two operations", r)
			}
			usedMessages[r] = true
		}
		if query := at(op, "bindings", "http", "query"); query != nil && (at(query, "type") != "object" || at(query, "properties") == nil) {
			bad("operation %s: the query of the http binding is not an object schema with properties", id)
		}
		if cookies := at(op, "bindings", "http", "x-dovela-cookies"); cookies != nil && (at(cookies, "type") != "object" || at(cookies, "properties") == nil) {
			bad("operation %s: the cookies of the http binding are not an object schema with properties", id)
		}
		if d, has := op.(map[string]any)["x-dovela-deprecated"]; has && d != true {
			bad("operation %s: x-dovela-deprecated is %v", id, d)
		}
		if action == "receive" && at(target, "bindings", "ws") == nil {
			bad("operation %s receives on a channel that is not a WebSocket", id)
		}
		security, has := at(op, "security").([]any)
		if has && len(security) == 0 {
			bad("operation %s has an empty security list", id)
		}
		for _, s := range security {
			r, _ := at(s, "$ref").(string)
			if _, ok := deref(doc, r); !ok || !strings.HasPrefix(r, "#/components/securitySchemes/") {
				bad("operation %s: security %q is not a scheme of the document", id, r)
			}
			usedSchemes[strings.TrimPrefix(r, "#/components/securitySchemes/")] = true
		}
		for k := range op.(map[string]any) {
			if strings.HasPrefix(k, "x-") && k != "x-dovela-scopes" && k != "x-dovela-any-scopes" && k != "x-dovela-deprecated" {
				bad("operation %s has the extension %s", id, k)
			}
		}
	}
	// Every message of a channel is sent or received by an operation.
	for id, ch := range channels {
		msgs, _ := at(ch, "messages").(map[string]any)
		for key := range msgs {
			if r := "#/channels/" + pointer(id) + "/messages/" + key; !usedMessages[r] {
				bad("message %s is in no operation", r)
			}
		}
	}
	schemes, _ := at(doc, "components", "securitySchemes").(map[string]any)
	for name := range schemes {
		if !usedSchemes[name] {
			bad("security scheme %s is not used", name)
		}
	}
	if at(doc, "components", "schemas", "DovelaProblem") == nil {
		bad("DovelaProblem is missing")
	}
	// Nothing is in the components that the rest does not lead to.
	reached := map[string]bool{"DovelaProblem": true}
	pending := refs(map[string]any{"c": doc["channels"], "o": doc["operations"]}, nil)
	for len(pending) > 0 {
		r := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		name, ok := strings.CutPrefix(r, "#/components/schemas/")
		if !ok || reached[name] {
			continue
		}
		reached[name] = true
		pending = refs(at(doc, "components", "schemas", name), pending)
	}
	schemas, _ := at(doc, "components", "schemas").(map[string]any)
	for name := range schemas {
		if !reached[name] {
			bad("schema %s is in the components and nothing uses it", name)
		}
	}
	sort.Strings(problems)
	return problems
}

// same reports whether a and b are the same decoded value.
func same(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// valid lists the manifests whose documents must be valid AsyncAPI: the
// fixtures, the examples and hand-written manifests with odd contents.
func valid(t *testing.T) map[string]*model.Manifest {
	t.Helper()
	docs := map[string]*model.Manifest{"odd names": oddNames(), "sparse": sparse(), "empty": {Schema: 1}}
	for name, m := range fixtures(t) {
		docs[name] = m
	}
	for name, m := range examples(t) {
		docs["example "+name] = m
	}
	return docs
}

func TestStructure(t *testing.T) {
	for name, m := range valid(t) {
		for _, p := range structure(tree(t, generate(t, m))) {
			t.Errorf("%s: %s", name, p)
		}
	}
	// The check notices what it is there for.
	broken := map[string]func(doc map[string]any){
		"is not a message of its channel": func(doc map[string]any) {
			at(doc, "operations", "stock.watch.send", "messages").([]any)[0].(map[string]any)["$ref"] = "#/channels/clock.ticks/messages/reset"
		},
		"is not a channel of the document": func(doc map[string]any) {
			at(doc, "operations", "stock.watch.send", "channel").(map[string]any)["$ref"] = "#/channels/stock.gone"
		},
		"no parameter for it": func(doc map[string]any) {
			delete(at(doc, "channels", "stock.watch").(map[string]any), "parameters")
		},
		"no expression in its address": func(doc map[string]any) {
			at(doc, "channels", "clock.ticks").(map[string]any)["parameters"] = map[string]any{"x": map[string]any{}}
		},
		"is in no operation": func(doc map[string]any) {
			op := at(doc, "operations", "stock.watch.send").(map[string]any)
			op["messages"] = op["messages"].([]any)[:1]
		},
		"nothing uses it": func(doc map[string]any) {
			at(doc, "components", "schemas").(map[string]any)["Orphan"] = map[string]any{"type": "string"}
		},
		"is not used": func(doc map[string]any) {
			at(doc, "components", "securitySchemes").(map[string]any)["other"] = map[string]any{"type": "http", "scheme": "bearer"}
		},
		"is not <channel>.send": func(doc map[string]any) {
			ops := doc["operations"].(map[string]any)
			ops["watch"] = ops["stock.watch.send"]
			delete(ops, "stock.watch.send")
		},
		"has the extension": func(doc map[string]any) {
			at(doc, "operations", "stock.watch.send").(map[string]any)["x-other"] = true
		},
	}
	for want, breakIt := range broken {
		doc := tree(t, generate(t, fixtures(t)["events"]))
		breakIt(doc)
		if got := strings.Join(structure(doc), "\n"); !strings.Contains(got, want) {
			t.Errorf("a document that %q was accepted:\n%s", want, got)
		}
	}
}

// officialSchema is the JSON Schema of AsyncAPI 3.0.0 as the AsyncAPI
// Initiative publishes it, unchanged:
//
//	https://github.com/asyncapi/spec-json-schemas, schemas/3.0.0.json,
//	commit 1ae5c69d7679f1925a20ab93fd2c7faeef0916cf
//	SHA-256 1786a007ac00344a8f529e5a6fc5db786b0be6757e0b94a8b95a8a6a52b7fe9a
//
// It is licensed under the Apache License 2.0; its LICENSE and NOTICE are
// next to it. It is test data: nothing of it is compiled into Dovela.
const officialSchema = "testdata/official/asyncapi-3.0.0.json"

// The documents are valid against the official JSON Schema of AsyncAPI
// 3.0.0, and the validator used here rejects documents that are not.
func TestOfficialSchema(t *testing.T) {
	schema, err := schematest.Load(officialSchema)
	if err != nil {
		t.Fatal(err)
	}
	check := func(doc any) []string {
		problems, err := schema.Validate(doc)
		if err != nil {
			t.Fatal(err)
		}
		return problems
	}
	for name, m := range valid(t) {
		for _, p := range check(tree(t, generate(t, m))) {
			t.Errorf("%s: %s", name, p)
		}
	}
	for name, file := range map[string]string{"events": "testdata/events.asyncapi.json", "sockets": "testdata/sockets.asyncapi.json", "none": "testdata/none.asyncapi.json"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range check(tree(t, raw)) {
			t.Errorf("golden %s: %s", name, p)
		}
	}

	// Each change makes a document that the specification does not allow.
	obj := func(v any, keys ...string) map[string]any { return at(v, keys...).(map[string]any) }
	invalid := map[string]func(doc map[string]any){
		"no version":               func(doc map[string]any) { delete(doc, "asyncapi") },
		"another version":          func(doc map[string]any) { doc["asyncapi"] = "2.6.0" },
		"no title":                 func(doc map[string]any) { delete(obj(doc, "info"), "title") },
		"unknown root member":      func(doc map[string]any) { doc["paths"] = map[string]any{} },
		"address that is a number": func(doc map[string]any) { obj(doc, "channels", "tills.open")["address"] = 7.0 },
		"unknown channel member":   func(doc map[string]any) { obj(doc, "channels", "tills.open")["operationId"] = "x" },
		"parameter with a schema": func(doc map[string]any) {
			obj(doc, "channels", "tills.open", "parameters", "id")["schema"] = map[string]any{"type": "string"}
		},
		"unknown message member": func(doc map[string]any) { obj(doc, "channels", "tills.open", "messages", "ok")["payloads"] = true },
		"payload of an unknown type": func(doc map[string]any) {
			obj(doc, "channels", "tills.open", "messages", "position", "payload")["type"] = "objet"
		},
		"negative maxLength": func(doc map[string]any) {
			obj(doc, "channels", "tills.open", "messages", "message", "payload", "properties", "id")["maxLength"] = -1.0
		},
		"required that is not a list": func(doc map[string]any) {
			obj(doc, "channels", "tills.open", "messages", "ok", "payload")["required"] = "re"
		},
		"ws binding of another version": func(doc map[string]any) {
			obj(doc, "channels", "tills.open", "bindings", "ws")["bindingVersion"] = "9.9.9"
		},
		"ws binding with a bad method": func(doc map[string]any) { obj(doc, "channels", "tills.open", "bindings", "ws")["method"] = "PUT" },
		"ws binding with a new member": func(doc map[string]any) {
			obj(doc, "channels", "tills.open", "bindings", "ws")["cookies"] = map[string]any{}
		},
		"http binding with a bad method": func(doc map[string]any) {
			obj(doc, "operations", "tills.events.send", "bindings", "http")["method"] = "FETCH"
		},
		"http binding with a type, as in 0.2.0": func(doc map[string]any) {
			obj(doc, "operations", "tills.events.send", "bindings", "http")["type"] = "request"
		},
		"action publish":              func(doc map[string]any) { obj(doc, "operations", "tills.open.send")["action"] = "publish" },
		"operation without a channel": func(doc map[string]any) { delete(obj(doc, "operations", "tills.open.send"), "channel") },
		"channel that is not a $ref":  func(doc map[string]any) { obj(doc, "operations", "tills.open.send")["channel"] = "tills.open" },
		"inline message of an operation": func(doc map[string]any) {
			obj(doc, "operations", "tills.open.send")["messages"] = []any{map[string]any{"payload": map[string]any{}}}
		},
		"unknown operation member": func(doc map[string]any) { obj(doc, "operations", "tills.open.send")["scopes"] = []any{"a"} },
		"tag without a name": func(doc map[string]any) {
			obj(doc, "operations", "tills.open.send")["tags"] = []any{map[string]any{"title": "x"}}
		},
		"security that is a string": func(doc map[string]any) { obj(doc, "operations", "tills.open.send")["security"] = []any{"apiKey"} },
		"reference with a space": func(doc map[string]any) {
			obj(doc, "operations", "tills.open.send", "channel")["$ref"] = "#/channels/tills open"
		},
		"api key scheme of OpenAPI": func(doc map[string]any) { obj(doc, "components", "securitySchemes", "apiKey")["type"] = "apiKey" },
		"api key in the body":       func(doc map[string]any) { obj(doc, "components", "securitySchemes", "apiKey")["in"] = "body" },
		"bearer without a scheme":   func(doc map[string]any) { delete(obj(doc, "components", "securitySchemes", "bearer"), "scheme") },
		"schema that is a number":   func(doc map[string]any) { obj(doc, "components", "schemas")["Sale"] = 7.0 },
		"unknown component":         func(doc map[string]any) { obj(doc, "components")["responses"] = map[string]any{} },
	}
	for name, breakIt := range invalid {
		doc := tree(t, generate(t, fixtures(t)["sockets"]))
		breakIt(doc)
		if len(check(doc)) == 0 {
			t.Errorf("a document with %s was accepted", name)
		}
	}
	if unknown := schema.Unsupported(); len(unknown) > 0 {
		t.Errorf("the validator does not know these keywords of the schema, so it proved less than it says: %v", unknown)
	}
}

// oddNames is a manifest whose names and texts hold everything that could
// break out of a string, a reference or a page.
func oddNames() *model.Manifest {
	const hostile = "</script><script>alert(1)</script> \" ' & \u2028 \\ \x00 \xff <!-- ]]>"
	return &model.Manifest{
		Schema:   1,
		App:      model.AppInfo{Name: hostile, Version: hostile, Description: hostile},
		Security: model.Security{APIKeyHeader: hostile},
		Endpoints: []model.Endpoint{{
			ID: "a/b~c d%{e}#\"<x>\u00e9", Method: "GET", Path: "/a/{" + "weird name" + "}/{x...}", Summary: hostile, Description: hostile, Tag: hostile,
			Security: "apikey bearer", Scopes: []string{hostile}, Stream: true, Status: 200,
			Responses: []model.Reply{{Status: 200, Description: hostile, Body: &model.TypeRef{Name: "Odd.Name-1_"}}},
			Params: []model.Param{
				{Name: "weird name", In: "path", Description: hostile},
				{Name: hostile, In: "query", Description: hostile, Required: true, Schema: model.Schema{Type: "string", Example: hostile, Default: hostile, Enum: []string{hostile}, Pattern: "^a$", Description: hostile}},
			},
			Output: &model.TypeRef{Name: "Odd.Name-1_"},
		}, {
			ID: "</script>\" \u2028\\\x00<!--", Method: "GET", Path: hostile, Summary: hostile, Tag: "t", Security: "bearer", Stream: true, Status: 101,
			Responses: []model.Reply{{Status: 101, Description: hostile}},
			Message:   &model.TypeRef{Schema: &model.Schema{Type: "object", Description: hostile, Properties: []model.Property{{Name: hostile, Schema: model.Schema{Type: "string", Example: hostile}}}}},
			Params:    []model.Param{{Name: hostile, In: "header", Schema: model.Schema{Type: "string"}}},
		}},
		Schemas: []model.Schema{{Name: "Odd.Name-1_", Type: "object", Description: hostile, Properties: []model.Property{{Name: hostile, Schema: model.Schema{Type: "string", Description: hostile}}}}},
	}
}

// sparse is a hand-written manifest that leaves out what generated ones
// always have, and repeats what they never repeat.
func sparse() *model.Manifest {
	return &model.Manifest{Schema: 1, Endpoints: []model.Endpoint{
		{Stream: true},
		{ID: "dup", Stream: true, Method: "get", Path: "/{a}/{a}", Output: &model.TypeRef{}},
		{ID: "dup", Stream: true, Method: "GET", Path: "/second", Message: &model.TypeRef{}},
		{ID: "brew", Stream: true, Method: "BREW", Path: "/x/{$}", Message: &model.TypeRef{}, Security: "apikey apikey bogus"},
		{ID: "socket.post", Stream: true, Method: "post", Path: "{$}", Message: &model.TypeRef{Name: "Twice"}, Scopes: []string{"a"},
			Params: []model.Param{
				{Name: "p", In: "query", Required: true, Schema: model.Schema{Type: "string"}},
				{Name: "p", In: "query", Required: true, Schema: model.Schema{Type: "integer"}},
				{Name: "b", In: "path"},
			}},
		{ID: "dup.send", Stream: true, Path: "/y"},
	}, Schemas: []model.Schema{
		{Name: "Twice", Type: "object", Properties: []model.Property{{Name: "a", Schema: model.Schema{Ref: "First"}}}},
		{Name: "Twice", Type: "object", Properties: []model.Property{{Name: "b", Schema: model.Schema{Ref: "Second"}}}},
		{Name: "First", Type: "string"}, {Name: "Second", Type: "string"}, {Name: "", Type: "string"}, {Name: "Unused", Type: "string"},
	}}
}

// No name, description or example can leave its string: the document is
// JSON that carries each text as it was given, and nothing in it is markup
// that a page could run.
func TestHostileTexts(t *testing.T) {
	const want = "</script><script>alert(1)</script> \" ' & \u2028 \\ \x00 \ufffd <!-- ]]>" // invalid UTF-8 becomes U+FFFD
	raw := generate(t, oddNames())
	doc := tree(t, raw)
	if at(doc, "info", "title") != want || at(doc, "info", "description") != want {
		t.Errorf("the texts did not come back as given: %q", at(doc, "info", "title"))
	}
	id := "a/b~c d%{e}#\"<x>\u00e9"
	ch := at(doc, "channels", id)
	if ch == nil || at(ch, "summary") != want || at(ch, "description") != want {
		t.Fatalf("channel %q: %v", id, ch)
	}
	wantRef := "#/channels/a~1b~0c%20d%25%7Be%7D%23%22%3Cx%3E%C3%A9"
	if got := at(doc, "operations", id+".send", "channel", "$ref"); got != wantRef {
		t.Errorf("reference to the channel:\n%v\nwant\n%s", got, wantRef)
	}
	if got, ok := deref(doc, wantRef+"/messages/event"); !ok || at(got, "payload", "$ref") != "#/components/schemas/Odd.Name-1_" {
		t.Errorf("the reference does not lead to the message: %v", got)
	}
	if at(doc, "operations", id+".send", "bindings", "http", "query", "properties", want, "examples") == nil {
		t.Error("the parameter with an odd name is missing")
	}
	if got := fmt.Sprint(at(doc, "operations", id+".send", "x-dovela-scopes")); got != "["+want+"]" {
		t.Errorf("scopes: %q", got)
	}
	// A line of the output never ends inside a string, and control
	// characters are escaped: what a text holds cannot start a new member.
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Count(strings.ReplaceAll(strings.ReplaceAll(line, `\\`, ""), `\"`, ""), `"`)%2 != 0 {
			t.Fatalf("a line ends inside a string: %s", line)
		}
	}
	if bytes.ContainsAny(raw, "\x00\r") || bytes.Contains(raw, []byte("\u2028")) {
		t.Error("a control character or a line separator is written raw")
	}
}

// pointer writes one token of a JSON Pointer in a URI fragment.
func TestPointer(t *testing.T) {
	for in, want := range map[string]string{
		"books.watch_stock": "books.watch_stock",
		"a/b":               "a~1b",
		"a~b":               "a~0b",
		"~1":                "~01",
		"a b":               "a%20b",
		"50%":               "50%25",
		"{id}":              "%7Bid%7D",
		"é":                 "%C3%A9",
		"a#b?c":             "a%23b?c",
		"":                  "",
	} {
		got := pointer(in)
		if got != want {
			t.Errorf("pointer(%q) = %q, want %q", in, got, want)
		}
		back, err := url.PathUnescape(got)
		if back = strings.ReplaceAll(strings.ReplaceAll(back, "~1", "/"), "~0", "~"); err != nil || back != in {
			t.Errorf("pointer(%q) = %q reads back as %q", in, got, back)
		}
	}
}

// The security of an operation, for every value of an endpoint.
func TestOperationSecurity(t *testing.T) {
	for _, c := range []struct {
		security string
		scopes   []string
		want     string
	}{
		{"none", nil, `{}`},
		{"", nil, `{}`},
		{"apikey", nil, `{"security":[{"$ref":"#/components/securitySchemes/apiKey"}]}`},
		{"bearer", nil, `{"security":[{"$ref":"#/components/securitySchemes/bearer"}]}`},
		{"apikey bearer", nil, `{"security":[{"$ref":"#/components/securitySchemes/apiKey"},{"$ref":"#/components/securitySchemes/bearer"}]}`},
		{"bearer", []string{"a:read", "b"}, `{"security":[{"$ref":"#/components/securitySchemes/bearer"}],"x-dovela-scopes":["a:read","b"]}`},
		{"apikey", []string{"a"}, `{"security":[{"$ref":"#/components/securitySchemes/apiKey"}],"x-dovela-scopes":["a"]}`},
		{"none", []string{"a"}, `{"x-dovela-scopes":["a"]}`},
	} {
		o := newObj()
		operationSecurity(o, &model.Endpoint{Security: c.security, Scopes: c.scopes})
		if got, _ := marshal(o); string(got) != c.want {
			t.Errorf("security %q, scopes %v:\n%s\nwant\n%s", c.security, c.scopes, got, c.want)
		}
	}
	// Only the schemes that a stream uses are in the components.
	m := &model.Manifest{Schema: 1, Endpoints: []model.Endpoint{
		{ID: "a", Stream: true, Security: "bearer"}, {ID: "b", Security: "apikey"},
	}}
	if got := members(at(tree(t, generate(t, m)), "components", "securitySchemes")); !slices.Equal(got, []string{"bearer"}) {
		t.Errorf("security schemes: %v", got)
	}
}

// Security and scopes of an operation are written in operationSecurity and
// nowhere else, so that a new requirement of an endpoint has one place.
func TestSecurityHasOnePlace(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "asyncapi.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, _ := strconv.Unquote(lit.Value)
			if s == "security" || strings.Contains(s, "scopes") {
				found++
				if fn.Name.Name != "operationSecurity" {
					t.Errorf("%s writes %q: operationSecurity is the place for it", fn.Name.Name, s)
				}
			}
			return true
		})
	}
	if found < 2 {
		t.Fatalf("%d members found in operationSecurity: the scan is broken", found)
	}
}

// One source for the schemas: every schema of the components is, byte for
// byte, the one of the OpenAPI document of the same manifest, the types of
// the events and the messages are the ones that document gives in its
// extensions, and the document names no operation that OpenAPI does not.
func TestSharedWithOpenAPI(t *testing.T) {
	for name, m := range valid(t) {
		if name == "sparse" {
			continue // its endpoints repeat IDs, which OpenAPI writes once
		}
		raw, err := openapi.Generate(m)
		if err != nil {
			t.Fatal(err)
		}
		api, doc := tree(t, raw), tree(t, generate(t, m))
		for schema, got := range at(doc, "components", "schemas").(map[string]any) {
			want := at(api, "components", "schemas", schema)
			if want == nil || !same(got, want) {
				t.Errorf("%s: schema %s differs from the one of OpenAPI", name, schema)
			}
		}
		operations := map[string]map[string]any{}
		paths, _ := at(api, "paths").(map[string]any)
		for _, item := range paths {
			for _, op := range item.(map[string]any) {
				operations[at(op, "operationId").(string)] = op.(map[string]any)
			}
		}
		streams := 0
		channels, _ := at(doc, "channels").(map[string]any)
		for id, ch := range channels {
			op, ok := operations[id]
			if !ok {
				t.Errorf("%s: channel %s is no operation of OpenAPI", name, id)
				continue
			}
			streams++
			ep, _ := m.Endpoint(id)
			success := at(op, "responses", strconv.Itoa(ep.Status))
			event, message := at(success, "content", "text/event-stream", "x-dovela-event-data"), any(nil)
			if ep.Message != nil {
				event, message = at(success, "x-dovela-event-data"), at(success, "x-dovela-message-data")
				if got := at(ch, "messages", "message", "payload", "properties", "data"); !same(got, message) {
					t.Errorf("%s: the message of %s differs from x-dovela-message-data", name, id)
				}
				if got := at(ch, "messages", "event", "payload", "properties", "data"); event != nil && !same(got, event) {
					t.Errorf("%s: the event of %s differs from x-dovela-event-data", name, id)
				}
			} else if got := at(ch, "messages", "event", "payload"); event != nil && !same(got, event) {
				t.Errorf("%s: the event of %s differs from x-dovela-event-data", name, id)
			}
			// Deprecated in one document, deprecated in the other, where the
			// extension and the description say it.
			deprecated := at(op, "deprecated") == true
			for _, action := range []string{"send", "receive"} {
				if o := at(doc, "operations", id+"."+action); o != nil && (at(o, "x-dovela-deprecated") == true) != deprecated {
					t.Errorf("%s: %s.%s and OpenAPI disagree about the deprecation", name, id, action)
				}
			}
			if description, _ := at(ch, "description").(string); strings.Contains(description, deprecatedNote) != deprecated {
				t.Errorf("%s: the description of %s and OpenAPI disagree about the deprecation: %q", name, id, description)
			}
			// The cookies of one document are the cookies of the other.
			var cookies []string
			parameters, _ := at(op, "parameters").([]any)
			for _, p := range parameters {
				if at(p, "in") == "cookie" {
					cookies = append(cookies, at(p, "name").(string))
				}
			}
			sort.Strings(cookies)
			binding := at(doc, "operations", id+".send", "bindings", "http")
			if ep.Message != nil {
				binding = at(ch, "bindings", "ws")
			}
			if got := members(at(binding, "x-dovela-cookies", "properties")); !slices.Equal(got, cookies) {
				t.Errorf("%s: the cookies of %s are %v, and %v in OpenAPI", name, id, got, cookies)
			}
			// A manifest that the analyzer wrote gives the type of the events
			// to both documents or to neither.
			if (event == nil) != (at(ch, "messages", "event") == nil) {
				t.Errorf("%s: %s has an event in one document and not in the other", name, id)
			}
		}
		schemes, _ := at(doc, "components", "securitySchemes").(map[string]any)
		for scheme := range schemes {
			if at(api, "components", "securitySchemes", scheme) == nil {
				t.Errorf("%s: scheme %s is not in OpenAPI", name, scheme)
			}
		}
		if name == "example bookstore" && streams != 2 {
			t.Errorf("the bookstore has %d streams in the document, want 2", streams)
		}
	}
}

// The document grows with the manifest and no faster: a schema is written
// once however many endpoints use it, and each endpoint adds a fixed amount.
func TestSizeIsLinear(t *testing.T) {
	build := func(n int) int {
		m := load(t, "testdata/sockets.manifest.json")
		base := m.Endpoints
		m.Endpoints = nil
		for i := range n {
			for _, ep := range base {
				ep.ID += strconv.Itoa(i)
				m.Endpoints = append(m.Endpoints, ep)
			}
		}
		return len(generate(t, m))
	}
	one, hundred := build(1), build(100)
	if hundred > 100*one || hundred < 50*one {
		t.Errorf("1 copy of the endpoints gives %d bytes and 100 copies give %d", one, hundred)
	}
	// A type that refers to itself is written once.
	m := load(t, "testdata/events.manifest.json")
	if n := bytes.Count(generate(t, m), []byte(`"StockChange is the stock of a book after a change."`)); n != 1 {
		t.Errorf("the description of StockChange is written %d times", n)
	}
}

func TestGenerateNil(t *testing.T) {
	if out, err := Generate(nil); err == nil || out != nil {
		t.Errorf("no manifest gave %q, %v", out, err)
	}
}

// The schemas of the document are the ones it refers to: none that only
// another endpoint uses, and none that a schema names next to a reference,
// which the reference hides.
func TestSchemasAreTheOnesReferenced(t *testing.T) {
	docs := valid(t)
	docs["next to a reference"] = &model.Manifest{Schema: 1, Endpoints: []model.Endpoint{
		{ID: "a", Stream: true, Path: "/a", Output: &model.TypeRef{Name: "A"}},
	}, Schemas: []model.Schema{
		{Name: "A", Ref: "B", Properties: []model.Property{{Name: "x", Schema: model.Schema{Ref: "C"}}}, Items: &model.Schema{Ref: "C"}},
		{Name: "B", Type: "string"}, {Name: "C", Type: "string"},
	}}
	const prefix = "#/components/schemas/"
	for name, m := range docs {
		doc := tree(t, generate(t, m))
		schemas, _ := at(doc, "components", "schemas").(map[string]any)
		reached := map[string]bool{}
		pending := refs(doc["channels"], refs(doc["operations"], []string{prefix + "DovelaProblem"}))
		for len(pending) > 0 {
			ref := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			n, ok := strings.CutPrefix(ref, prefix)
			if !ok || reached[n] {
				continue
			}
			reached[n] = true
			pending = refs(schemas[n], pending)
		}
		for n := range schemas {
			if !reached[n] {
				t.Errorf("%s: the schema %q is written and nothing refers to it", name, n)
			}
		}
		for i := range m.Schemas {
			if n := m.Schemas[i].Name; reached[n] && schemas[n] == nil {
				t.Errorf("%s: the schema %q is referred to and not written", name, n)
			}
		}
	}
	if got := members(at(tree(t, generate(t, docs["next to a reference"])), "components", "schemas")); !same(got, []string{"A", "B", "DovelaProblem"}) {
		t.Errorf("the schemas next to a reference: %v", got)
	}
}

// A deprecated endpoint says so where a reader looks: in the description of
// its channel, after the text of the endpoint, and in an extension of each
// of its operations. No other endpoint has either.
func TestDeprecated(t *testing.T) {
	fx := fixtures(t)
	events, sockets := tree(t, generate(t, fx["events"])), tree(t, generate(t, fx["sockets"]))
	if got := at(events, "channels", "clock.ticks", "description"); got != "Use the time of the events of the stock instead.\n\n"+deprecatedNote {
		t.Errorf("a deprecated event stream: %q", got)
	}
	if got := at(sockets, "channels", "tills.open", "description"); got != "Each message is a sale.\n\n"+deprecatedNote+"\n\n"+binaryNote {
		t.Errorf("a deprecated WebSocket: %q", got)
	}
	want := map[string]bool{"clock.ticks.send": true, "tills.open.send": true, "tills.open.receive": true}
	found := 0
	for _, doc := range []map[string]any{events, sockets} {
		for id, op := range at(doc, "operations").(map[string]any) {
			flag, has := op.(map[string]any)["x-dovela-deprecated"]
			if has != want[id] || has && flag != true {
				t.Errorf("%s: x-dovela-deprecated is %v", id, flag)
			}
			if has {
				found++
			}
		}
		for id, ch := range at(doc, "channels").(map[string]any) {
			description, _ := at(ch, "description").(string)
			if strings.Contains(description, deprecatedNote) != (want[id+".send"]) {
				t.Errorf("%s: %q", id, description)
			}
		}
	}
	if found != len(want) {
		t.Errorf("%d operations are deprecated, want %d", found, len(want))
	}
}
