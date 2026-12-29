package grpcdovela

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/LautaroTiamat/dovela"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// declaredManifest is the manifest of an application whose types say what
// their JSON is with //dovela:schema: every kind, on a struct (a component
// with its name) and on another type (inline in the property), as a field, in
// a list, in a map and as a whole output. Its schemas are the file
// testdata/declared_schemas.json, which a test of the analyzer
// (TestSchemaDirectiveSchemasOfGRPC in internal/analyzer) keeps equal to what
// the analyzer writes for those types.
func declaredManifest(t *testing.T) []byte {
	t.Helper()
	schemas, err := os.ReadFile(filepath.Join("testdata", "declared_schemas.json"))
	if err != nil {
		t.Fatal(err)
	}
	endpoints := []string{`{"id": "docs.put", "method": "PUT", "path": "/doc", "summary": "Answers with what it got.", "security": "none", "status": 200, "body": {"name": "Doc", "go_type": "rest.Doc"}, "output": {"name": "Doc", "go_type": "rest.Doc"}}`}
	for _, e := range [][2]string{{"total", "Money"}, {"maybe", "MaybeMoney"}, {"pair", "Pair"}, {"loose", "Loose"}, {"sum", "Amount"}, {"count", "Count"}, {"doc", "Doc"}} {
		endpoints = append(endpoints, `{"id": "docs.`+e[0]+`", "method": "GET", "path": "/`+e[0]+`", "summary": "Answers with one value.", "security": "none", "status": 200, "output": {"name": "`+e[1]+`", "go_type": "rest.`+e[1]+`"}}`)
	}
	return []byte(`{"schema": 1, "generator": "dovela test", "app": {"name": "Shop", "version": "1.0.0", "module": "example.com/shop"},
		"security": {"api_key_header": "X-API-Key"}, "schemas": ` + string(schemas) + `, "endpoints": [` + strings.Join(endpoints, ",") + `]}`)
}

// declaredApp serves declaredManifest: PUT /doc answers with the body it got,
// and each GET endpoint with the JSON that the test sets for its path.
type declaredApp struct {
	mu      sync.Mutex
	got     []byte
	answers map[string]string
}

func (a *declaredApp) routes() []dovela.Route {
	write := func(w http.ResponseWriter, body []byte) error {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, err := w.Write(body)
		return err
	}
	routes := []dovela.Route{{ID: "docs.put", Method: "PUT", Path: "/doc", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return err
		}
		a.mu.Lock()
		a.got = bytes.Clone(body)
		a.mu.Unlock()
		return write(w, body)
	}}}
	for _, name := range []string{"total", "maybe", "pair", "loose", "sum", "count", "doc"} {
		routes = append(routes, dovela.Route{ID: "docs." + name, Method: "GET", Path: "/" + name, Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			a.mu.Lock()
			body := a.answers[r.URL.Path]
			a.mu.Unlock()
			return write(w, []byte(body))
		}})
	}
	return routes
}

func (a *declaredApp) answer(path, body string) {
	a.mu.Lock()
	a.answers[path] = body
	a.mu.Unlock()
}

func (a *declaredApp) received() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.got
}

func declaredServer(t *testing.T) (*dovela.Server, *declaredApp) {
	t.Helper()
	a := &declaredApp{answers: map[string]string{}}
	srv, err := dovela.New(dovela.App{Manifest: declaredManifest(t), Routes: a.routes()},
		append(testSettings().Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, a
}

// sameJSON reports whether two JSON texts hold the same value.
func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("%s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

// A value of a type that declares its JSON with //dovela:schema crosses gRPC
// whole, in the request and in the response: every member of an object, every
// element of a list, and a value of any type. It did not for an object when
// its schema was a named object without properties: that is a message without
// fields, so the members were dropped in both directions without an error.
func TestDeclaredSchemasCrossWhole(t *testing.T) {
	srv, a := declaredServer(t)
	h := start(t, srv, Settings{})
	for name, doc := range map[string]string{
		"one of each": `{"money":{"units":5,"cur":"ARS","parts":[1,{"a":null}],"nested":{"deep":{"x":[true,"y"]}}},"maybe":{"x":1},"pair":[1,"two",{"k":true},null],
			"loose":{"any":[1,null]},"amount":"12.50","count":7,"ratio":0.5,"flag":true,"memo":"m","attrs":{"a":1,"b":"c","c":[null]},"mask":[1,2],"level":"high",
			"moneys":[{"units":1},{"units":2,"cur":"USD"}],"by_name":{"a":{"units":3}}}`,
		"other values": `{"money":{"only":null},"maybe":{"":""},"pair":[[1],[2,[3]]],"loose":"text","amount":"","count":-9007199254740993,"ratio":-1e3,"flag":false,"memo":"",
			"attrs":{"k":{"a":{"b":1.5}}},"mask":[],"level":"","moneys":[{"a":[1,2,3]}],"by_name":{"x":{"y":"z"},"w":{"v":false}}}`,
		"a number as any": `{"loose":0}`,
		"a list as any":   `{"loose":[{"a":1},"b"]}`,
		"false as any":    `{"loose":false}`,
	} {
		t.Run(name, func(t *testing.T) {
			out, err := h.call(t.Context(), "DocsPut", `{"body": `+doc+`}`)
			if err != nil {
				t.Fatal(err)
			}
			if got := a.received(); !sameJSON(t, got, []byte(doc)) {
				t.Errorf("the endpoint got:\n%s\nwant:\n%s", got, doc)
			}
			if got := []byte(jsonOf(t, out)); !sameJSON(t, got, []byte(doc)) {
				t.Errorf("the client got:\n%s\nwant:\n%s", got, doc)
			}
		})
	}
	// An output that is one of those types alone travels in the field of the
	// message that wraps it.
	for _, c := range []struct{ method, path, body, want string }{
		{"DocsTotal", "/total", `{"units":5,"cur":"ARS","parts":[1,null]}`, `{"value":{"units":5,"cur":"ARS","parts":[1,null]}}`},
		{"DocsMaybe", "/maybe", `{"units":5}`, `{"value":{"units":5}}`},
		{"DocsPair", "/pair", `[1,"two",{"k":[null]}]`, `{"items":[1,"two",{"k":[null]}]}`},
		{"DocsPair", "/pair", `[]`, `{"items":[]}`},
		{"DocsLoose", "/loose", `{"a":[1]}`, `{"value":{"a":[1]}}`},
		{"DocsLoose", "/loose", `7`, `{"value":7}`},
		{"DocsLoose", "/loose", `""`, `{"value":""}`},
		{"DocsSum", "/sum", `"12.50"`, `{"value":"12.50"}`},
		{"DocsCount", "/count", `-9007199254740993`, `{"value":-9007199254740993}`},
	} {
		a.answer(c.path, c.body)
		out, err := h.call(t.Context(), c.method, `{}`)
		if err != nil {
			t.Errorf("%s answers %s: %v", c.path, c.body, err)
			continue
		}
		if got := jsonOf(t, out); !sameJSON(t, []byte(got), []byte(c.want)) {
			t.Errorf("%s answers %s: the client got %s, want %s", c.path, c.body, got, c.want)
		}
	}
}

// The contract gives each declared type a protobuf type that holds all its
// values: none is a message without fields.
func TestDeclaredSchemasInTheContract(t *testing.T) {
	srv, _ := declaredServer(t)
	src, err := Proto(srv, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  map<string, google.protobuf.Value> money = ",
		"  map<string, google.protobuf.Value> maybe = ",
		"  google.protobuf.Value pair = ",
		"  google.protobuf.Value loose = ",
		"  optional string amount = ",
		"  optional int64 count = ",
		"  optional double ratio = ",
		"  optional bool flag = ",
		"  optional string memo = ",
		"  map<string, google.protobuf.Value> attrs = ",
		"  google.protobuf.Value mask = ",
		"  optional string level = ",
		"  google.protobuf.Value moneys = ",
		"  google.protobuf.Value by_name = ",
		"message DocsTotalResponse {\n  // Is a value.\n  map<string, google.protobuf.Value> value = ",
		"message DocsMaybeResponse {\n  // Is a value.\n  map<string, google.protobuf.Value> value = ",
		"message DocsPairResponse {\n  // Is a value.\n  google.protobuf.Value items = ",
		"message DocsLooseResponse {\n  // Is a value.\n  google.protobuf.Value value = ",
		"message DocsSumResponse {\n  // Is a value.\n  optional string value = ",
		"message DocsCountResponse {\n  // Is a value.\n  optional int64 value = ",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("missing %q in:\n%s", want, src)
		}
	}
	for _, name := range []string{"Money", "MaybeMoney", "Pair", "Loose", "Amount", "Count", "Ratio", "Flag", "Memo"} {
		if strings.Contains(src, "message "+name+" {") {
			t.Errorf("%s is a message of its own in:\n%s", name, src)
		}
	}
}

// What protobuf cannot tell apart stays as it is for every map: an object
// without members and null are both the field left out. Nothing else of a
// declared type is left out.
func TestDeclaredSchemasWithoutMembers(t *testing.T) {
	srv, a := declaredServer(t)
	h := start(t, srv, Settings{})
	const sent = `{"money":{},"maybe":null,"pair":[],"loose":null,"amount":"","count":0,"ratio":0,"flag":false,"memo":null,"attrs":{},"mask":[],"level":"","moneys":[],"by_name":{}}`
	const want = `{"pair":[],"amount":"","count":0,"ratio":0,"flag":false,"mask":[],"level":"","moneys":[],"by_name":{}}`
	out, err := h.call(t.Context(), "DocsPut", `{"body": `+sent+`}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.received(); !sameJSON(t, got, []byte(want)) {
		t.Errorf("the endpoint got:\n%s\nwant:\n%s", got, want)
	}
	if got := []byte(jsonOf(t, out)); !sameJSON(t, got, []byte(want)) {
		t.Errorf("the client got:\n%s\nwant:\n%s", got, want)
	}
	for _, c := range [][3]string{{"DocsTotal", "/total", `{}`}, {"DocsMaybe", "/maybe", `null`}, {"DocsMaybe", "/maybe", `{}`}, {"DocsLoose", "/loose", `null`}} {
		a.answer(c[1], c[2])
		out, err := h.call(t.Context(), c[0], `{}`)
		if err != nil || len(out) != 0 {
			t.Errorf("%s answers %s: the client got %v, %v", c[1], c[2], out, err)
		}
	}
}

// An answer that is not of the declared type is an error, as for any other
// type: the client never gets a message from which the value is missing.
func TestDeclaredSchemasRefuseOtherTypes(t *testing.T) {
	srv, a := declaredServer(t)
	h := start(t, srv, Settings{})
	for _, c := range [][3]string{
		{"DocsTotal", "/total", `"text"`}, {"DocsTotal", "/total", `[1]`}, {"DocsTotal", "/total", `5`},
		{"DocsMaybe", "/maybe", `[{"a":1}]`},
		{"DocsSum", "/sum", `5`}, {"DocsSum", "/sum", `{"a":1}`},
		{"DocsCount", "/count", `"7"`}, {"DocsCount", "/count", `7.5`}, {"DocsCount", "/count", `{"a":1}`},
	} {
		a.answer(c[1], c[2])
		out, err := h.call(t.Context(), c[0], `{}`)
		if status.Code(err) != codes.Internal {
			t.Errorf("%s answers %s: the client got %v, %v", c[1], c[2], out, err)
		}
	}
	for _, doc := range []string{`{"money":"text"}`, `{"maybe":[1]}`, `{"attrs":7}`, `{"amount":5}`, `{"count":"7"}`, `{"ratio":"1"}`, `{"flag":1}`, `{"memo":{}}`, `{"level":2}`} {
		a.answer("/doc", doc)
		out, err := h.call(t.Context(), "DocsDoc", `{}`)
		if status.Code(err) != codes.Internal {
			t.Errorf("/doc answers %s: the client got %v, %v", doc, out, err)
		}
	}
}
