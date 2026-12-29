package grpcdovela

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthgrpc "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
)

const apiKey = "grpc-test-api-key-0123456789"

const shopManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Shop", "version": "2.3.0", "description": "Sells things.", "module": "example.com/shop"},
  "security": {"api_key_header": "X-API-Key"},
  "schemas": [
    {"name": "Item", "type": "object", "description": "Something for sale.", "required": ["name"], "properties": [
      {"name": "id", "schema": {"type": "integer", "format": "int64"}},
      {"name": "name", "schema": {"type": "string", "description": "Shown in the catalog."}},
      {"name": "price", "schema": {"type": "number", "format": "double"}},
      {"name": "weight", "schema": {"type": "number", "format": "float"}},
      {"name": "qty", "schema": {"type": "integer", "format": "int32"}},
      {"name": "inStock", "schema": {"type": "boolean"}},
      {"name": "createdAt", "schema": {"type": "string", "format": "date-time"}},
      {"name": "photo", "schema": {"type": "string", "format": "byte"}},
      {"name": "tags", "schema": {"type": "array", "items": {"type": "string"}}},
      {"name": "attrs", "schema": {"type": "object", "additional_properties": {"type": "string"}}},
      {"name": "related", "schema": {"type": "object", "additional_properties": {"ref": "Item"}}},
      {"name": "parts", "schema": {"type": "array", "items": {"ref": "Item"}}},
      {"name": "parent", "schema": {"ref": "Item", "nullable": true}},
      {"name": "extra", "schema": {}},
      {"name": "meta", "schema": {"type": "object"}},
      {"name": "dims", "schema": {"type": "object", "properties": [{"name": "w", "schema": {"type": "integer", "format": "int64"}}, {"name": "h", "schema": {"type": "integer", "format": "int64"}}]}},
      {"name": "matrix", "schema": {"type": "array", "items": {"type": "array", "items": {"type": "integer", "format": "int64"}}}}
    ]}
  ],
  "endpoints": [
    {"id": "items.get", "method": "GET", "path": "/items/{id}", "summary": "Returns an item.", "description": "By ID.", "security": "apikey", "status": 200,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "integer", "format": "int64"}, "required": true},
                {"name": "X-Tenant", "in": "header", "field": "Tenant", "schema": {"type": "string"}, "description": "The tenant."}],
     "output": {"name": "Item", "go_type": "shop.Item", "schema": {"ref": "Item"}}},
    {"id": "items.list", "method": "GET", "path": "/items", "summary": "Lists items.", "security": "none", "status": 200,
     "params": [{"name": "tag", "in": "query", "field": "Tag", "schema": {"type": "array", "items": {"type": "string"}}},
                {"name": "limit", "in": "query", "field": "Limit", "schema": {"type": "integer", "format": "int32"}},
                {"name": "since", "in": "query", "field": "Since", "schema": {"type": "string", "format": "date-time"}}],
     "output": {"go_type": "[]shop.Item", "schema": {"type": "array", "items": {"ref": "Item"}}}},
    {"id": "items.create", "method": "POST", "path": "/items", "summary": "Creates an item.", "security": "none", "status": 201,
     "body": {"name": "Item", "go_type": "shop.Item", "schema": {"ref": "Item"}},
     "output": {"name": "Item", "go_type": "shop.Item", "schema": {"ref": "Item"}}},
    {"id": "items.delete", "method": "DELETE", "path": "/items/{id}", "summary": "Deletes an item.", "security": "none", "status": 204, "deprecated": true,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}]},
    {"id": "items.count", "method": "GET", "path": "/count", "summary": "Counts items.", "security": "none", "status": 200,
     "output": {"go_type": "int64", "schema": {"type": "integer", "format": "int64"}}},
    {"id": "items.echo", "method": "POST", "path": "/echo", "summary": "Echoes tags.", "security": "none", "status": 200,
     "body": {"go_type": "[]string", "schema": {"type": "array", "items": {"type": "string"}}},
     "output": {"go_type": "[]string", "schema": {"type": "array", "items": {"type": "string"}}}},
    {"id": "items.summary", "method": "GET", "path": "/summary", "summary": "Sums up.", "security": "none", "status": 200,
     "output": {"go_type": "struct", "schema": {"type": "object", "properties": [{"name": "total", "schema": {"type": "integer", "format": "int64"}}]}}},
    {"id": "items.bad", "method": "GET", "path": "/bad", "summary": "Answers what its schema does not allow.", "security": "none", "status": 200,
     "output": {"name": "Item", "go_type": "shop.Item", "schema": {"ref": "Item"}}},
    {"id": "items.watch", "method": "GET", "path": "/items/events", "summary": "Only over HTTP.", "security": "none", "status": 200, "stream": true,
     "output": {"name": "Item", "go_type": "shop.Item", "schema": {"ref": "Item"}}}
  ]
}`

const fullItem = `{"id":9007199254740993,"name":"lamp","price":12.5,"weight":1.5,"qty":3,"inStock":true,"createdAt":"2026-12-15T10:20:30.123456789Z",
"photo":"AQID","tags":["a","b"],"attrs":{"color":"red"},"related":{"x":{"name":"bulb"}},"parts":[{"name":"base","parts":[{"name":"screw"}]}],
"parent":{"name":"set"},"extra":{"any":[1,"two",true,null]},"meta":{"k":{"n":1}},"dims":{"w":3,"h":4},"matrix":[[1,2],[3]]}`

func shopRoutes() []dovela.Route {
	write := func(w http.ResponseWriter, status int, body string) error {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, err := io.WriteString(w, body)
		return err
	}
	return []dovela.Route{
		{ID: "items.get", Method: "GET", Path: "/items/{id}", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			switch r.PathValue("id") {
			case "404":
				return fault.NotFound("item_not_found", "The item does not exist.")
			case "2":
				// What the operation sees as the User-Agent of the call.
				b, _ := json.Marshal(map[string]any{"id": 2, "name": "ua=" + dovela.UserAgent(r.Context())})
				return write(w, 200, string(b))
			case "1":
				w.Header().Set("ETag", `"v1"`)
				var item map[string]any
				_ = json.Unmarshal([]byte(fullItem), &item)
				item["name"] = r.Header.Get("X-Tenant") + "|" + r.Header.Get("Accept-Language") + "|" + r.Header.Get("If-None-Match") + "|" + r.Header.Get("X-Custom")
				b, _ := json.Marshal(item)
				// Keep the exact int64 of the fixture.
				return write(w, 200, strings.Replace(string(b), "9007199254740992", "9007199254740993", 1))
			}
			return write(w, 200, `{"id":`+r.PathValue("id")+`,"name":"x"}`)
		}},
		{ID: "items.list", Method: "GET", Path: "/items", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			q := r.URL.Query()
			out := []map[string]any{}
			for _, tag := range q["tag"] {
				out = append(out, map[string]any{"name": tag + "@" + q.Get("limit") + "@" + q.Get("since")})
			}
			b, _ := json.Marshal(out)
			return write(w, 200, string(b))
		}},
		{ID: "items.create", Method: "POST", Path: "/items", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			b, _ := io.ReadAll(r.Body)
			var in map[string]any
			if err := json.Unmarshal(b, &in); err != nil {
				return fault.Invalid("invalid_body", "The body is not JSON.")
			}
			if in["name"] == nil {
				return fault.Invalid("invalid_input", "The input is not valid.").WithField("name", "is required")
			}
			w.Header().Set("Location", "/items/7")
			return write(w, 201, string(b))
		}},
		{ID: "items.delete", Method: "DELETE", Path: "/items/{id}", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			switch r.PathValue("id") {
			case "busy":
				return fault.Unavailable("busy", "Try later.").WithRetryAfter(3 * time.Second)
			case "taken":
				return fault.Conflict("taken", "Taken.")
			case "off":
				return fault.NotImplemented("deletes_off", "Deletes are not offered here.")
			case "legacy":
				return fault.Conflict("taken", "Taken.").WithExtension("legacy_code", "204").WithExtension("request_id", "forged")
			}
			w.WriteHeader(204)
			return nil
		}},
		{ID: "items.count", Method: "GET", Path: "/count", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return write(w, 200, "42")
		}},
		{ID: "items.echo", Method: "POST", Path: "/echo", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			b, _ := io.ReadAll(r.Body)
			return write(w, 200, string(b))
		}},
		{ID: "items.summary", Method: "GET", Path: "/summary", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return write(w, 200, `{"total":5}`)
		}},
		{ID: "items.bad", Method: "GET", Path: "/bad", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			return write(w, 200, `{"qty":99999999999}`)
		}},
	}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func shopServer(t testing.TB, opts ...dovela.Option) *dovela.Server {
	t.Helper()
	return shopServerWith(t, testSettings(apiKey), opts...)
}

// shopServerWith is shopServer with settings s.
func shopServerWith(t testing.TB, s dovela.Settings, opts ...dovela.Option) *dovela.Server {
	t.Helper()
	srv, err := dovela.New(dovela.App{Manifest: []byte(shopManifest), Routes: shopRoutes()},
		append(append(s.Options(), dovela.WithLogger(quiet())), opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

type harness struct {
	t    testing.TB
	c    *contract
	conn *grpc.ClientConn
	tr   *Transport
	done chan error
	lis  *bufconn.Listener
}

func start(t testing.TB, srv *dovela.Server, s Settings, opts ...Option) *harness {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	tr, err := New(s, append([]Option{WithListener(lis), WithLogger(quiet())}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, tr: tr, done: make(chan error, 1), lis: lis}
	go func() { h.done <- tr.Serve(context.Background(), srv) }()
	h.c, err = describeFor(srv.App(), srv.Operations(), s)
	if err != nil {
		t.Fatal(err)
	}
	h.conn, err = grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = h.conn.Close()
		_ = tr.Shutdown(context.Background())
		if err := <-h.done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return h
}

// call invokes a method with a request built from JSON and returns the
// response as JSON.
func (h *harness) call(ctx context.Context, name string, req string, opts ...grpc.CallOption) (map[string]any, error) {
	h.t.Helper()
	var m *method
	for _, x := range h.c.methods {
		if x.name == name {
			m = x
		}
	}
	if m == nil {
		h.t.Fatalf("no method %s", name)
	}
	md := h.c.methodDesc(m)
	in, out := dynamicpb.NewMessage(md.Input()), dynamicpb.NewMessage(md.Output())
	v, err := decodeJSON([]byte(req))
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.c.fromJSON(in, v); err != nil {
		h.t.Fatal(err)
	}
	if err := h.conn.Invoke(ctx, "/"+h.c.pkg+"."+h.c.service+"/"+name, in, out, opts...); err != nil {
		return nil, err
	}
	if out.Descriptor().FullName() == wktEmpty {
		return map[string]any{}, nil
	}
	return h.c.toJSON(out)
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCalls(t *testing.T) {
	h := start(t, shopServer(t), Settings{})
	ctx := metadata.AppendToOutgoingContext(t.Context(), "x-api-key", apiKey, "accept-language", "es", "if-none-match", `"v1"`, "x-custom", "c", "grpc-trace-bin", "x")

	var header metadata.MD
	got, err := h.call(ctx, "ItemsGet", `{"id": 1, "X-Tenant": "acme"}`, grpc.Header(&header))
	if err != nil {
		t.Fatal(err)
	}
	if got["name"] != "acme|es||c" {
		t.Fatalf("headers the handler saw: %v", got["name"])
	}
	if header.Get("etag")[0] != `"v1"` || len(header.Get("x-request-id")) != 1 {
		t.Fatalf("header metadata: %v", header)
	}
	var want map[string]any
	d := json.NewDecoder(strings.NewReader(fullItem))
	d.UseNumber()
	_ = d.Decode(&want)
	want["name"] = got["name"]
	// Every type survives the round trip; Value holds numbers as doubles.
	want["extra"] = map[string]any{"any": []any{1.0, "two", true, nil}}
	want["meta"] = map[string]any{"k": map[string]any{"n": 1.0}}
	want["matrix"] = []any{[]any{1.0, 2.0}, []any{3.0}}
	if g, w := normalize(t, got), normalize(t, want); g != w {
		t.Fatalf("item:\n got %s\nwant %s", g, w)
	}
	if fmt.Sprint(got["id"]) != "9007199254740993" {
		t.Fatalf("int64 lost precision: %v", got["id"])
	}

	// Query arrays, int32 and timestamps as query values.
	got, err = h.call(t.Context(), "ItemsList", `{"tag": ["a", "b"], "limit": 5, "since": "2026-01-02T03:04:05Z"}`)
	if err != nil {
		t.Fatal(err)
	}
	if s := jsonOf(t, got); s != `{"items":[{"name":"a@5@2026-01-02T03:04:05Z"},{"name":"b@5@2026-01-02T03:04:05Z"}]}` {
		t.Fatalf("list: %s", s)
	}
	got, err = h.call(t.Context(), "ItemsList", `{}`)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty list: %v %v", got, err)
	}

	// Body.
	got, err = h.call(t.Context(), "ItemsCreate", `{"body": {"name": "desk", "qty": 0, "tags": []}}`, grpc.Header(&header))
	if err != nil {
		t.Fatal(err)
	}
	// An explicit zero survives (optional fields have presence); an empty
	// list is absent.
	if s := jsonOf(t, got); s != `{"name":"desk","qty":0}` || header.Get("location")[0] != "/items/7" {
		t.Fatalf("create: %s %v", s, header)
	}
	// Scalars, wrapped outputs, unnamed objects, empty bodies.
	if got, err = h.call(t.Context(), "ItemsCount", `{}`); err != nil || jsonOf(t, got) != `{"value":42}` {
		t.Fatalf("count: %v %v", got, err)
	}
	if got, err = h.call(t.Context(), "ItemsEcho", `{"body": ["x"]}`); err != nil || jsonOf(t, got) != `{"items":["x"]}` {
		t.Fatalf("echo: %v %v", got, err)
	}
	if got, err = h.call(t.Context(), "ItemsEcho", `{}`); err != nil || len(got) != 0 {
		t.Fatalf("echo empty: %v %v", got, err)
	}
	if got, err = h.call(t.Context(), "ItemsSummary", `{}`); err != nil || jsonOf(t, got) != `{"total":5}` {
		t.Fatalf("summary: %v %v", got, err)
	}
	if got, err = h.call(t.Context(), "ItemsDelete", `{"id": "3"}`); err != nil || len(got) != 0 {
		t.Fatalf("delete: %v %v", got, err)
	}
}

func normalize(t *testing.T, v any) string {
	t.Helper()
	var x any
	d := json.NewDecoder(strings.NewReader(jsonOf(t, v)))
	d.UseNumber()
	if err := d.Decode(&x); err != nil {
		t.Fatal(err)
	}
	return jsonOf(t, x)
}

func TestErrors(t *testing.T) {
	h := start(t, shopServer(t), Settings{})
	auth := metadata.AppendToOutgoingContext(t.Context(), "x-api-key", apiKey)

	check := func(name string, err error, code codes.Code, reason string) *status.Status {
		t.Helper()
		st, _ := status.FromError(err)
		if st.Code() != code {
			t.Fatalf("%s: code %v, want %v (%v)", name, st.Code(), code, err)
		}
		if reason != "" {
			var info *errdetails.ErrorInfo
			for _, d := range st.Details() {
				if i, ok := d.(*errdetails.ErrorInfo); ok {
					info = i
				}
			}
			if info == nil || info.Reason != reason || info.Domain != "Shop" || info.Metadata["request_id"] == "" {
				t.Fatalf("%s: error info %v", name, info)
			}
		}
		return st
	}
	_, err := h.call(t.Context(), "ItemsGet", `{"id": 1}`)
	check("no key", err, codes.Unauthenticated, "invalid_api_key")
	_, err = h.call(auth, "ItemsGet", `{"id": 404}`)
	st := check("not found", err, codes.NotFound, "item_not_found")
	if st.Message() != "The item does not exist." {
		t.Fatalf("message %q", st.Message())
	}
	_, err = h.call(auth, "ItemsGet", `{}`)
	check("missing path parameter", err, codes.InvalidArgument, "")

	_, err = h.call(t.Context(), "ItemsCreate", `{"body": {"qty": 1}}`)
	st = check("invalid", err, codes.InvalidArgument, "invalid_input")
	var br *errdetails.BadRequest
	for _, d := range st.Details() {
		if b, ok := d.(*errdetails.BadRequest); ok {
			br = b
		}
	}
	if br == nil || br.FieldViolations[0].Field != "name" || br.FieldViolations[0].Description != "is required" {
		t.Fatalf("bad request: %v", br)
	}
	_, err = h.call(t.Context(), "ItemsCreate", `{}`)
	check("no body", err, codes.InvalidArgument, "")

	_, err = h.call(t.Context(), "ItemsDelete", `{"id": "busy"}`)
	st = check("busy", err, codes.Unavailable, "busy")
	var ri *errdetails.RetryInfo
	for _, d := range st.Details() {
		if r, ok := d.(*errdetails.RetryInfo); ok {
			ri = r
		}
	}
	if ri == nil || ri.RetryDelay.AsDuration() != 3*time.Second {
		t.Fatalf("retry info: %v", ri)
	}
	_, err = h.call(t.Context(), "ItemsDelete", `{"id": "taken"}`)
	check("conflict", err, codes.Aborted, "taken")
	_, err = h.call(t.Context(), "ItemsDelete", `{"id": ".."}`)
	check("dot segment", err, codes.InvalidArgument, "")

	// An operation that the deployment does not offer.
	_, err = h.call(t.Context(), "ItemsDelete", `{"id": "off"}`)
	if st := check("not implemented", err, codes.Unimplemented, "deletes_off"); st.Message() != "Deletes are not offered here." {
		t.Fatalf("message %q", st.Message())
	}
	// Extensions travel in ErrorInfo with a prefix of their own, so that one
	// named request_id never replaces the request ID.
	_, err = h.call(t.Context(), "ItemsDelete", `{"id": "legacy"}`)
	st = check("extensions", err, codes.Aborted, "taken")
	for _, d := range st.Details() {
		if i, ok := d.(*errdetails.ErrorInfo); ok {
			if i.Metadata["ext_legacy_code"] != "204" || i.Metadata["ext_request_id"] != "forged" || i.Metadata["request_id"] == "forged" || len(i.Metadata) != 3 {
				t.Fatalf("metadata %v", i.Metadata)
			}
		}
	}

	// A response its schema does not allow is an internal error.
	_, err = h.call(t.Context(), "ItemsBad", `{}`)
	if st := check("bad response", err, codes.Internal, ""); st.Message() != "internal error" {
		t.Fatalf("message %q", st.Message())
	}
	// An unknown method.
	err = h.conn.Invoke(t.Context(), "/shop.v2.ShopService/Nope", dynamicpb.NewMessage(h.c.desc.Messages().Get(0)), dynamicpb.NewMessage(h.c.desc.Messages().Get(0)))
	check("unknown method", err, codes.Unimplemented, "")
}

func TestInterceptorsAndRateLimit(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	ic := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		mu.Lock()
		seen = append(seen, info.FullMethod)
		mu.Unlock()
		return next(ctx, req)
	}
	limited := rateLimited(testSettings(apiKey), 0.001, 1)
	h := start(t, shopServerWith(t, limited), Settings{}, WithServerOptions(grpc.UnaryInterceptor(ic)))
	// A peer without an address (bufconn, a unix socket) is limited as the
	// local host: one call, then RESOURCE_EXHAUSTED.
	if _, err := h.call(t.Context(), "ItemsCount", `{}`); err != nil {
		t.Fatal(err)
	}
	_, err := h.call(t.Context(), "ItemsCount", `{}`)
	if st, _ := status.FromError(err); st.Code() != codes.ResourceExhausted {
		t.Fatalf("second call: %v", err)
	}
	// Behind a trusted local proxy, x-forwarded-for names the client.
	limited.HTTP.TrustedProxies = []string{"127.0.0.1"}
	h = start(t, shopServerWith(t, limited), Settings{})
	for _, client := range []string{"203.0.113.1", "203.0.113.2"} {
		ctx := metadata.AppendToOutgoingContext(t.Context(), "x-forwarded-for", client)
		if _, err := h.call(ctx, "ItemsCount", `{}`); err != nil {
			t.Fatalf("%s: %v", client, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != "/shop.v2.ShopService/ItemsCount" {
		t.Fatalf("interceptor saw %v", seen)
	}
}

// The limits that an endpoint declares apply to its calls over gRPC: by the
// address of the client, and by the caller that the call authenticates.
func TestEndpointRateLimit(t *testing.T) {
	manifest := shopManifest
	for id, by := range map[string]string{"items.count": "ip", "items.get": "caller"} {
		from := `{"id": "` + id + `", `
		if strings.Count(manifest, from) != 1 {
			t.Fatalf("%s is not in the manifest once", id)
		}
		manifest = strings.Replace(manifest, from, from+`"limits": {"rate_limits": [{"requests": 1, "window_seconds": 3600, "burst": 1, "by": "`+by+`"}]}, `, 1)
	}
	s := testSettings(apiKey, strings.Repeat("k", 40))
	s.HTTP.TrustedProxies = []string{"127.0.0.1"} // bufconn: the local host
	srv, err := dovela.New(dovela.App{Manifest: []byte(manifest), Routes: shopRoutes()}, append(s.Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	h := start(t, srv, Settings{})
	for _, c := range []struct {
		call, req, header, value string
		want                     codes.Code
	}{
		{"ItemsCount", "{}", "x-forwarded-for", "203.0.113.1", codes.OK},
		{"ItemsCount", "{}", "x-forwarded-for", "203.0.113.1", codes.ResourceExhausted},
		{"ItemsCount", "{}", "x-forwarded-for", "203.0.113.2", codes.OK},
		{"ItemsGet", `{"id": 7}`, "x-api-key", apiKey, codes.OK},
		{"ItemsGet", `{"id": 7}`, "x-api-key", apiKey, codes.ResourceExhausted},
		{"ItemsGet", `{"id": 7}`, "x-api-key", strings.Repeat("k", 40), codes.OK},
		{"ItemsList", "{}", "x-forwarded-for", "203.0.113.1", codes.OK}, // has no limit
	} {
		_, err := h.call(metadata.AppendToOutgoingContext(t.Context(), c.header, c.value), c.call, c.req)
		if got := status.Code(err); got != c.want {
			t.Errorf("%s with %s: %s (%v), want %s", c.call, c.header, got, err, c.want)
		}
	}
}

func TestHealth(t *testing.T) {
	oldCache := healthCache
	healthCache = 0
	defer func() { healthCache = oldCache }()
	var down atomic.Bool
	down.Store(true)
	srv := shopServer(t, dovela.WithHealthCheck("db", func(context.Context) error {
		if down.Load() {
			return errors.New("db down")
		}
		return nil
	}))
	h := start(t, srv, Settings{})
	hc := healthgrpc.NewHealthClient(h.conn)
	res, err := hc.Check(t.Context(), &healthgrpc.HealthCheckRequest{})
	if err != nil || res.Status != healthgrpc.HealthCheckResponse_NOT_SERVING {
		t.Fatalf("check: %v %v", res, err)
	}
	down.Store(false)
	res, err = hc.Check(t.Context(), &healthgrpc.HealthCheckRequest{Service: "shop.v2.ShopService"})
	if err != nil || res.Status != healthgrpc.HealthCheckResponse_SERVING {
		t.Fatalf("check: %v %v", res, err)
	}
	if _, err := hc.Check(t.Context(), &healthgrpc.HealthCheckRequest{Service: "other"}); status.Code(err) != codes.NotFound {
		t.Fatalf("unknown service: %v", err)
	}

	old := healthPoll
	healthPoll = 10 * time.Millisecond
	defer func() { healthPoll = old }()
	unknown, err := hc.Watch(t.Context(), &healthgrpc.HealthCheckRequest{Service: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := unknown.Recv(); err != nil || r.Status != healthgrpc.HealthCheckResponse_SERVICE_UNKNOWN {
		t.Fatalf("watch unknown: %v %v", r, err)
	}
	w, err := hc.Watch(t.Context(), &healthgrpc.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := w.Recv(); err != nil || r.Status != healthgrpc.HealthCheckResponse_SERVING {
		t.Fatalf("watch: %v %v", r, err)
	}
	down.Store(true)
	if r, err := w.Recv(); err != nil || r.Status != healthgrpc.HealthCheckResponse_NOT_SERVING {
		t.Fatalf("watch change: %v %v", r, err)
	}
	down.Store(false)
	if r, err := w.Recv(); err != nil || r.Status != healthgrpc.HealthCheckResponse_SERVING {
		t.Fatalf("watch back: %v %v", r, err)
	}
	// Shutdown ends the streams with NOT_SERVING, without waiting for them.
	sctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := h.tr.Shutdown(sctx); err != nil {
		t.Fatal(err)
	}
	if r, err := w.Recv(); err != nil || r.Status != healthgrpc.HealthCheckResponse_NOT_SERVING {
		t.Fatalf("watch at shutdown: %v %v", r, err)
	}
}

// TestHealthIsBounded checks that health calls, which need no credentials,
// share one readiness result and cannot open watchers without limit.
func TestHealthIsBounded(t *testing.T) {
	var runs atomic.Int32
	srv := shopServer(t, dovela.WithHealthCheck("db", func(context.Context) error { runs.Add(1); return nil }))
	h := start(t, srv, Settings{})
	hc := healthgrpc.NewHealthClient(h.conn)
	for range 20 {
		if res, err := hc.Check(t.Context(), &healthgrpc.HealthCheckRequest{}); err != nil || res.Status != healthgrpc.HealthCheckResponse_SERVING {
			t.Fatalf("check: %v %v", res, err)
		}
	}
	if runs.Load() != 1 {
		t.Fatalf("20 checks ran the readiness checks %d times", runs.Load())
	}
	old := maxWatchers
	maxWatchers = 1
	defer func() { maxWatchers = old }()
	w, err := hc.Watch(t.Context(), &healthgrpc.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Recv(); err != nil {
		t.Fatal(err)
	}
	w2, err := hc.Watch(t.Context(), &healthgrpc.HealthCheckRequest{})
	if err == nil {
		_, err = w2.Recv()
	}
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("second watcher: %v", err)
	}
}

func TestReflection(t *testing.T) {
	on, off := true, false
	h := start(t, shopServer(t), Settings{Reflection: &on})
	rc := reflectionv1.NewServerReflectionClient(h.conn)
	stream, err := rc.ServerReflectionInfo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ask := func(req *reflectionv1.ServerReflectionRequest) *reflectionv1.ServerReflectionResponse {
		t.Helper()
		if err := stream.Send(req); err != nil {
			t.Fatal(err)
		}
		res, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := ask(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_ListServices{}})
	var names []string
	for _, s := range res.GetListServicesResponse().GetService() {
		names = append(names, s.Name)
	}
	if !strings.Contains(strings.Join(names, " "), "shop.v2.ShopService") || !strings.Contains(strings.Join(names, " "), "grpc.health.v1.Health") {
		t.Fatalf("services: %v", names)
	}
	res = ask(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_FileContainingSymbol{FileContainingSymbol: "shop.v2.ShopService"}})
	if fds := res.GetFileDescriptorResponse().GetFileDescriptorProto(); len(fds) == 0 {
		t.Fatalf("no descriptors: %v", res)
	}
	res = ask(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_FileByFilename{FileByFilename: "google/protobuf/timestamp.proto"}})
	if len(res.GetFileDescriptorResponse().GetFileDescriptorProto()) == 0 {
		t.Fatalf("well-known file: %v", res)
	}
	// Other files linked into the binary stay private.
	res = ask(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_FileByFilename{FileByFilename: "google/rpc/error_details.proto"}})
	if res.GetErrorResponse() == nil {
		t.Fatalf("private file served: %v", res)
	}
	res = ask(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_FileContainingSymbol{FileContainingSymbol: "google.rpc.ErrorInfo"}})
	if res.GetErrorResponse() == nil {
		t.Fatalf("private symbol served: %v", res)
	}
	res = ask(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_FileContainingSymbol{FileContainingSymbol: "grpc.health.v1.Health"}})
	if len(res.GetFileDescriptorResponse().GetFileDescriptorProto()) == 0 {
		t.Fatalf("health service: %v", res)
	}

	h2 := start(t, shopServer(t), Settings{Reflection: &off})
	stream2, err := reflectionv1.NewServerReflectionClient(h2.conn).ServerReflectionInfo(t.Context())
	if err == nil {
		_, err = stream2.Recv()
	}
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("reflection off: %v", err)
	}
}

func TestContract(t *testing.T) {
	srv := shopServer(t)
	c, err := describe(srv.App(), srv.Operations(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if c.pkg != "shop.v2" || c.service != "ShopService" || c.file != "shop/v2/service.proto" {
		t.Fatalf("names: %s %s %s", c.pkg, c.service, c.file)
	}
	item := c.desc.Messages().ByName("Item")
	f := item.Fields().ByName("created_at")
	if f.JSONName() != "createdAt" || f.Message().FullName() != wktTimestamp {
		t.Fatalf("created_at: %v", f)
	}
	if f := item.Fields().ByName("qty"); !f.HasPresence() || f.Kind() != protoreflect.Int32Kind {
		t.Fatal("qty")
	}
	if f := item.Fields().ByName("related"); !f.IsMap() || f.MapValue().Message().FullName() != "shop.v2.Item" {
		t.Fatal("related")
	}
	if f := item.Fields().ByName("matrix"); f.Message().FullName() != wktValue || f.IsList() {
		t.Fatal("matrix")
	}
	if f := item.Fields().ByName("meta"); f.Message().FullName() != wktStruct {
		t.Fatal("meta")
	}
	if f := item.Fields().ByName("dims"); f.Message().FullName() != "shop.v2.ItemDims" {
		t.Fatalf("dims: %v", f.Message().FullName())
	}
	for i := range item.Fields().Len() {
		if n := item.Fields().Get(i).Number(); n < 1 || n >= 1<<18 || (n >= 19000 && n <= 19999) {
			t.Fatalf("number %d", n)
		}
	}

	// Numbers do not depend on the order of the fields.
	reordered := strings.Replace(shopManifest, "{\"name\": \"id\", \"schema\": {\"type\": \"integer\", \"format\": \"int64\"}},\n      ", "", 1)
	if reordered == shopManifest {
		t.Fatal("the fixture changed")
	}
	reordered = strings.Replace(reordered, `"properties": [
      {"name": "name"`, `"properties": [{"name": "zzz", "schema": {"type": "string"}}, {"name": "id", "schema": {"type": "integer", "format": "int64"}},
      {"name": "name"`, 1)
	srv2, err := dovela.New(dovela.App{Manifest: []byte(reordered), Routes: shopRoutes()}, append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := describe(srv2.App(), srv2.Operations(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	item2 := c2.desc.Messages().ByName("Item")
	if item2.Fields().Get(0).Name() != "zzz" || item2.Fields().Get(1).Name() != "id" {
		t.Fatal("the fields were not reordered")
	}
	for _, name := range []protoreflect.Name{"id", "name", "parent", "matrix"} {
		if item.Fields().ByName(name).Number() != item2.Fields().ByName(name).Number() {
			t.Fatalf("%s renumbered", name)
		}
	}

	// Custom names.
	c3, err := describe(srv.App(), srv.Operations(), "acme.shop.v9", "Catalog")
	if err != nil || c3.desc.Services().Get(0).FullName() != "acme.shop.v9.Catalog" {
		t.Fatalf("custom: %v", err)
	}
	if _, err := describe(srv.App(), srv.Operations(), "Bad-Package", ""); err == nil {
		t.Fatal("bad package accepted")
	}
	if _, err := describe(srv.App(), srv.Operations(), "", "lower"); err == nil {
		t.Fatal("bad service accepted")
	}
	// Operations whose names collide.
	ops := srv.Operations()
	ops = append(ops, ops[0])
	ops[len(ops)-1].ID = "items_get"
	if _, err := describe(srv.App(), ops, "", ""); err == nil || !strings.Contains(err.Error(), "ItemsGet") {
		t.Fatalf("method collision: %v", err)
	}
	// Fields whose names collide.
	ops = srv.Operations()
	ops[0].Params = append(ops[0].Params, dovela.Parameter{Name: "x_tenant", In: "query", Schema: &dovela.Schema{Type: "string"}})
	if _, err := describe(srv.App(), ops, "", ""); err == nil || !strings.Contains(err.Error(), "x_tenant") {
		t.Fatalf("field collision: %v", err)
	}
}

func TestProto(t *testing.T) {
	srv := shopServer(t)
	src, err := Proto(srv, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	// GRPCDOVELA_PROTO_OUT names a directory to write the file to, to check
	// it with protoc or buf.
	if dir := os.Getenv("GRPCDOVELA_PROTO_OUT"); dir != "" {
		path := filepath.Join(dir, "shop", "v2", "service.proto")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{
		"// Code generated by grpcdovela from the operations of Shop 2.3.0. DO NOT EDIT.",
		`syntax = "proto3";`,
		"package shop.v2;",
		`import "google/protobuf/empty.proto";`,
		`import "google/protobuf/struct.proto";`,
		`import "google/protobuf/timestamp.proto";`,
		"// Sells things.\nservice ShopService {",
		"  // Returns an item.\n  //\n  // By ID.\n  //\n  // Operation items.get: GET /items/{id}.\n  rpc ItemsGet(ItemsGetRequest) returns (Item);",
		"rpc ItemsDelete(ItemsDeleteRequest) returns (google.protobuf.Empty) {\n    option deprecated = true;\n  }",
		"rpc ItemsList(ItemsListRequest) returns (ItemsListResponse);",
		"// Something for sale.\nmessage Item {",
		"  // Shown in the catalog.\n  optional string name = ",
		"  map<string, string> attrs = ",
		"  map<string, Item> related = ",
		"  repeated Item parts = ",
		"  google.protobuf.Timestamp created_at = ",
		`  optional bool in_stock = `,
		`[json_name = "X-Tenant"]`,
		"  repeated string tag = ",
		"  Item body = ",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("missing %q in:\n%s", want, src)
		}
	}
	if strings.Contains(src, `json_name = "createdAt"`) {
		t.Errorf("default JSON names are not repeated:\n%s", src)
	}
	if _, err := Proto(srv, Settings{Package: "BAD"}); err == nil {
		t.Fatal("bad package accepted")
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{"books.sell": "BooksSell", "page_size": "PageSize", "Bookstore SQL": "BookstoreSQL", "1x": "X1x", "": "X"} {
		if got := pascal(in); got != want {
			t.Errorf("pascal(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"createdAt": "created_at", "X-Tenant": "x_tenant", "HTTPCode": "http_code", "id": "id", "a--b": "a_b", "9lives": "f_9lives", "_": "f_"} {
		if got := snake(in); got != want {
			t.Errorf("snake(%q) = %q, want %q", in, got, want)
		}
	}
	for app, want := range map[dovela.AppInfo]string{
		{Name: "Bookstore SQL", Version: "1.4.0"}: "bookstore_sql.v1",
		{Name: "Shop", Version: "v3.0.0"}:         "shop.v3",
		{Name: "Shop", Version: "dev"}:            "shop.v1",
		{Name: "42 Things"}:                       "app42_things.v1",
	} {
		if got := defaultPackage(app); got != want {
			t.Errorf("defaultPackage(%v) = %q, want %q", app, got, want)
		}
	}
	if lowerCamel("in_stock") != "inStock" || lowerCamel("x_1") != "x1" {
		t.Error("lowerCamel")
	}
	// Numbers stay in range, out of the reserved one.
	for i := range 50_000 {
		if n := fieldNumber(fmt.Sprintf("f%d", i), 0); n < 1 || n >= 1<<18 || (n >= 19000 && n <= 19999) {
			t.Fatalf("number %d", n)
		}
	}
	// Two names with the same number: an error naming both, whatever the
	// order, and the other fields keep their numbers.
	byNumber := map[int32]string{}
	var a, b string
	for i := 0; a == ""; i++ {
		name := fmt.Sprintf("f%d", i)
		n := fieldNumber(name, 0)
		if other, ok := byNumber[n]; ok {
			a, b = other, name
		}
		byNumber[n] = name
	}
	for _, order := range [][]string{{a, b, "other"}, {"other", b, a}} {
		bl := &builder{}
		msg := &message{name: "M"}
		for _, name := range order {
			msg.fields = append(msg.fields, &field{json: name})
		}
		bl.number(msg)
		if len(bl.errs) != 1 || !strings.Contains(bl.errs[0].Error(), a) || !strings.Contains(bl.errs[0].Error(), b) {
			t.Fatalf("collision of %s and %s: %v", a, b, bl.errs)
		}
		for _, f := range msg.fields {
			if f.json == "other" && f.number != fieldNumber("other", 0) {
				t.Fatal("renumbered")
			}
		}
	}
}

func TestCodes(t *testing.T) {
	for st, want := range map[int]codes.Code{400: codes.InvalidArgument, 401: codes.Unauthenticated, 403: codes.PermissionDenied, 404: codes.NotFound,
		405: codes.Unimplemented, 409: codes.Aborted, 410: codes.NotFound, 412: codes.FailedPrecondition, 413: codes.ResourceExhausted, 415: codes.InvalidArgument,
		418: codes.FailedPrecondition, 422: codes.InvalidArgument, 428: codes.FailedPrecondition, 429: codes.ResourceExhausted, 499: codes.Canceled,
		500: codes.Internal, 501: codes.Unimplemented, 502: codes.Unavailable, 503: codes.Unavailable, 504: codes.DeadlineExceeded, 599: codes.Internal, 302: codes.Unknown} {
		if got := codeOf(st); got != want {
			t.Errorf("codeOf(%d) = %v, want %v", st, got, want)
		}
	}
}

func TestConversionErrors(t *testing.T) {
	srv := shopServer(t)
	c, err := describe(srv.App(), srv.Operations(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	item := c.desc.Messages().ByName("Item")
	for _, bad := range []string{
		`{"name": 1}`, `{"qty": "x"}`, `{"qty": 1.5}`, `{"qty": 3000000000}`, `{"price": true}`, `{"inStock": "yes"}`,
		`{"photo": "%%%"}`, `{"photo": 1}`, `{"createdAt": "yesterday"}`, `{"createdAt": 5}`, `{"tags": "a"}`, `{"tags": [1]}`,
		`{"attrs": []}`, `{"attrs": {"a": 1}}`, `{"related": {"x": 1}}`, `{"parts": [1]}`, `{"meta": []}`, `[]`,
	} {
		v, err := decodeJSON([]byte(bad))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.fromJSON(dynamicpb.NewMessage(item), v); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	// Nulls are absent, including inside lists and maps.
	v, _ := decodeJSON([]byte(`{"name": null, "tags": ["a", null], "attrs": {"k": null}, "parts": [null]}`))
	m := dynamicpb.NewMessage(item)
	if err := c.fromJSON(m, v); err != nil {
		t.Fatal(err)
	}
	out, err := c.toJSON(m)
	if err != nil || jsonOf(t, out) != `{"tags":["a"]}` {
		t.Fatalf("%v %v", out, err)
	}
	// Values JSON cannot carry.
	m = dynamicpb.NewMessage(item)
	m.Set(item.Fields().ByName("price"), protoreflect.ValueOfFloat64(posInf()))
	if _, err := c.toJSON(m); err == nil {
		t.Fatal("infinity accepted")
	}
	m = dynamicpb.NewMessage(item)
	ts := m.Mutable(item.Fields().ByName("created_at")).Message()
	ts.Set(ts.Descriptor().Fields().ByName("nanos"), protoreflect.ValueOfInt32(-1))
	if _, err := c.toJSON(m); err == nil {
		t.Fatal("invalid timestamp accepted")
	}
}

func posInf() float64 { return math.Inf(1) }

func TestRequestConversionErrors(t *testing.T) {
	h := start(t, shopServer(t), Settings{})
	// A body that JSON cannot carry fails before the operation runs.
	m := h.c.methods[2] // ItemsCreate
	md := h.c.methodDesc(m)
	in := dynamicpb.NewMessage(md.Input())
	body := in.Mutable(md.Input().Fields().ByName("body")).Message()
	body.Set(body.Descriptor().Fields().ByName("price"), protoreflect.ValueOfFloat64(posInf()))
	err := h.conn.Invoke(t.Context(), "/shop.v2.ShopService/ItemsCreate", in, dynamicpb.NewMessage(md.Output()))
	if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "body.price") {
		t.Fatalf("infinite price: %v", err)
	}
	// A timestamp parameter out of range.
	m = h.c.methods[1] // ItemsList
	md = h.c.methodDesc(m)
	in = dynamicpb.NewMessage(md.Input())
	ts := in.Mutable(md.Input().Fields().ByName("since")).Message()
	ts.Set(ts.Descriptor().Fields().ByName("seconds"), protoreflect.ValueOfInt64(1<<62))
	err = h.conn.Invoke(t.Context(), "/shop.v2.ShopService/ItemsList", in, dynamicpb.NewMessage(md.Output()))
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("timestamp: %v", err)
	}
}

func TestSettings(t *testing.T) {
	dev := dovela.Settings{Env: "development"}
	prod := dovela.Settings{Env: "production", Language: "es"}
	if err := (Settings{}).Check(prod); err != nil {
		t.Fatal(err)
	}
	if (Settings{}).Enabled() || !(Settings{Port: 9090}).Enabled() {
		t.Fatal("Enabled")
	}
	if err := (Settings{Port: 9090}).Check(dev); err != nil {
		t.Fatal(err)
	}
	// Check leaves the TLS of production to Setup, which knows whether
	// WithTLSConfig gives it: dovela.Run calls Check before the application
	// can pass the option.
	if err := (Settings{Port: 9090}).Check(prod); err != nil {
		t.Fatalf("Check of plaintext in production: %v", err)
	}
	if _, err := Setup(dovela.NewService(t.Context(), prod, quiet()), Settings{Port: 9090}); err == nil || !strings.Contains(err.Error(), "producción") {
		t.Fatalf("Setup of plaintext in production: %v", err)
	}
	if err := (Settings{Port: 9090, Plaintext: true}).Check(prod); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Settings{
		{Port: 70000}, {Port: 1, TLSCertFile: "c"}, {Port: 1, ClientCAFile: "ca"}, {Port: 1, Package: "Bad"},
		{Port: 1, Service: "bad"}, {Port: 1, MaxMessageBytes: -1}, {Port: 1, DecodeMemoryBytes: -1},
	} {
		if err := bad.Check(dev); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if _, err := New(Settings{}); err == nil {
		t.Fatal("New without a port")
	}
	// The time to send a file has bounds of its own, with a message of its
	// own; 0 is the default.
	for lang, want := range map[string]string{"en": "GRPC_WRITE_TIMEOUT must be between 1ms and 5m", "es": "GRPC_WRITE_TIMEOUT debe estar entre 1ms y 5m"} {
		for _, d := range []time.Duration{-1, time.Hour, 5*time.Minute + 1} {
			err := (Settings{Port: 1, WriteTimeout: d}).Check(dovela.Settings{Env: "development", Language: lang})
			if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "GRPC_READ_TIMEOUT") {
				t.Errorf("%s, write timeout %d: %v", lang, d, err)
			}
		}
	}
	for _, d := range []time.Duration{0, time.Millisecond, 5 * time.Minute} {
		if err := (Settings{Port: 1, WriteTimeout: d}).Check(dev); err != nil {
			t.Errorf("write timeout %s: %v", d, err)
		}
	}
	if got := (Settings{}).withDefaults().WriteTimeout; got != 35*time.Second {
		t.Errorf("the default write timeout is %s", got)
	}
}

func TestTLS(t *testing.T) {
	dir := t.TempDir()
	cert, key := writeCert(t, dir, "server")
	ca, _ := writeCert(t, dir, "ca")
	if _, err := New(Settings{Port: 1, TLSCertFile: cert, TLSKeyFile: key, ClientCAFile: ca}); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Settings{Port: 1, TLSCertFile: cert}); err == nil {
		t.Fatal("cert without key")
	}
	if _, err := New(Settings{Port: 1, TLSCertFile: cert, TLSKeyFile: cert}); err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("bad key: %v", err)
	}
	if _, err := New(Settings{Port: 1, TLSCertFile: cert, TLSKeyFile: key, ClientCAFile: filepath.Join(dir, "missing")}); err == nil {
		t.Fatal("missing CA")
	}
	if _, err := New(Settings{Port: 1, TLSCertFile: cert, TLSKeyFile: key, ClientCAFile: key}); err == nil {
		t.Fatal("CA file without certificates")
	}
	// A TLS configuration of its own takes the place of the files, also for
	// the production check of Setup.
	tr, err := New(Settings{Port: 1}, WithTLSConfig(&tls.Config{}))
	if err != nil || tr.creds == nil {
		t.Fatalf("WithTLSConfig: %v", err)
	}
	prod := dovela.NewService(t.Context(), dovela.Settings{Env: "production"}, quiet())
	if tr, err := Setup(prod, Settings{Port: 1}, WithTLSConfig(&tls.Config{})); err != nil || tr.creds == nil {
		t.Fatalf("Setup with WithTLSConfig: %v", err)
	}
}

// A renewed certificate is served without a restart; files written halfway
// keep the one loaded before.
func TestTLSReload(t *testing.T) {
	old := certReloadEvery
	certReloadEvery = 0
	t.Cleanup(func() { certReloadEvery = old })
	dir := t.TempDir()
	cert, key := writeCert(t, dir, "server")
	f := &certFiles{cert: cert, key: key}
	cn := func() string {
		t.Helper()
		c, err := f.get(nil)
		if err != nil {
			t.Fatal(err)
		}
		x, err := x509.ParseCertificate(c.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		return x.Subject.CommonName
	}
	if cn() != "server" {
		t.Fatal("first certificate")
	}
	renewed, renewedKey := writeCert(t, t.TempDir(), "renewed")
	later := time.Now().Add(time.Minute)
	for src, dst := range map[string]string{renewed: cert, renewedKey: key} {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dst, later, later); err != nil {
			t.Fatal(err)
		}
	}
	if cn() != "renewed" {
		t.Fatal("not reloaded")
	}
	later = later.Add(time.Minute)
	if err := os.WriteFile(key, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(key, later, later)
	if cn() != "renewed" {
		t.Fatal("a broken key replaced the certificate")
	}
	if _, err := (&certFiles{cert: cert, key: key}).get(nil); err == nil || strings.Contains(err.Error(), "half") {
		t.Fatalf("broken files at start: %v", err)
	}
}

func writeCert(t *testing.T, dir, name string) (certFile, keyFile string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"localhost"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func TestSetupAndLifecycle(t *testing.T) {
	svc := dovela.NewService(t.Context(), dovela.Settings{Env: "production", Language: "en"}, quiet())
	if tr, err := Setup(svc, Settings{}); tr != nil || err != nil {
		t.Fatalf("off: %v %v", tr, err)
	}
	if _, err := Setup(svc, Settings{Port: 9090}); err == nil {
		t.Fatal("plaintext in production accepted")
	}
	tr, err := Setup(svc, Settings{Port: 9090, Plaintext: true})
	if err != nil || tr == nil || *tr.settings.Reflection || len(svc.Options()) != len(dovela.NewService(t.Context(), svc.Settings, quiet()).Options())+1 {
		t.Fatalf("setup: %v", err)
	}
	dev := dovela.NewService(t.Context(), dovela.Settings{Env: "development"}, quiet())
	if tr, _ := Setup(dev, Settings{Port: 9090}); !*tr.settings.Reflection || tr.Name() != "grpc" {
		t.Fatal("reflection is off in development")
	}
	staging := dovela.NewService(t.Context(), dovela.Settings{Env: "test"}, quiet())
	if tr, _ := Setup(staging, Settings{Port: 9090}); *tr.settings.Reflection {
		t.Fatal("reflection is on outside development")
	}
	// New checks the settings too, also without a port.
	if _, err := New(Settings{ClientCAFile: "ca.pem"}, WithListener(bufconn.Listen(1<<10))); err == nil {
		t.Fatal("a client CA without a certificate accepted")
	}

	// Shutdown before Serve: Serve returns at once.
	srv := shopServer(t)
	lis := bufconn.Listen(1 << 10)
	tr, _ = New(Settings{}, WithListener(lis), WithLogger(quiet()))
	if err := tr.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := tr.Serve(t.Context(), srv); err != nil {
		t.Fatal(err)
	}
	// Serving twice.
	h := start(t, srv, Settings{})
	waitServing(t, h.tr)
	if err := h.tr.Serve(t.Context(), srv); err == nil {
		t.Fatal("served twice")
	}
	// A bad package fails New.
	if _, err := New(Settings{Package: "Bad"}, WithListener(bufconn.Listen(1<<10))); err == nil {
		t.Fatal("bad package accepted")
	}
	// A port in use fails Serve.
	used, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer used.Close()
	tr, _ = New(Settings{Port: used.Addr().(*net.TCPAddr).Port}, WithLogger(quiet()))
	if err := tr.Serve(t.Context(), srv); err == nil {
		_ = tr.Shutdown(t.Context())
		// Some systems let two sockets share a port; nothing to check then.
		t.Log("the port could be shared")
	}
}

func waitServing(t *testing.T, tr *Transport) {
	t.Helper()
	for range 200 {
		if tr.serving.Load() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("not serving")
}

func TestServeOverTCPWithTheServer(t *testing.T) {
	// The transport runs inside ListenAndServe and stops with it.
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := New(Settings{}, WithListener(lis), WithLogger(quiet()))
	if err != nil {
		t.Fatal(err)
	}
	srv := shopServerWith(t, rateLimited(testSettings(apiKey), 0.001, 1), dovela.WithTransport(tr))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe(ctx, "127.0.0.1:0") }()
	waitServing(t, tr)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c, _ := describe(srv.App(), srv.Operations(), "", "")
	md := c.methodDesc(c.methods[4]) // ItemsCount
	invoke := func() error {
		return conn.Invoke(t.Context(), "/shop.v2.ShopService/ItemsCount", dynamicpb.NewMessage(md.Input()), dynamicpb.NewMessage(md.Output()))
	}
	if err := invoke(); err != nil {
		t.Fatal(err)
	}
	// Over TCP the peer's IP is limited like an HTTP client's.
	if err := invoke(); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("second call: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestParamStrings(t *testing.T) {
	srv := shopServer(t)
	c, _ := describe(srv.App(), srv.Operations(), "", "")
	item := c.desc.Messages().ByName("Item")
	for name, tc := range map[protoreflect.Name]struct {
		v    protoreflect.Value
		want string
	}{
		"in_stock": {protoreflect.ValueOfBool(true), "true"},
		"price":    {protoreflect.ValueOfFloat64(0.1), "0.1"},
		"weight":   {protoreflect.ValueOfFloat32(0.1), "0.1"},
		"photo":    {protoreflect.ValueOfBytes([]byte{1, 2, 3}), "AQID"},
		"qty":      {protoreflect.ValueOfInt32(-4), "-4"},
		"name":     {protoreflect.ValueOfString("a b"), "a b"},
	} {
		got, err := paramString(item.Fields().ByName(name), tc.v)
		if err != nil || got != tc.want {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	if _, err := paramString(item.Fields().ByName("dims"), protoreflect.ValueOfMessage(dynamicpb.NewMessage(item.Fields().ByName("dims").Message()))); err == nil {
		t.Error("an object parameter accepted")
	}
}

func TestShutdownCancelsCallsInProgress(t *testing.T) {
	entered := make(chan struct{})
	block := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	h := start(t, shopServer(t), Settings{}, WithServerOptions(grpc.UnaryInterceptor(block)))
	errc := make(chan error, 1)
	go func() {
		_, err := h.call(context.Background(), "ItemsCount", `{}`)
		errc <- err
	}()
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := h.tr.Shutdown(ctx); err == nil || !strings.Contains(err.Error(), "canceled at shutdown") {
		t.Fatalf("shutdown: %v", err)
	}
	if err := <-errc; err == nil {
		t.Fatal("the call succeeded")
	}
}

func TestMessageNamesDoNotCollide(t *testing.T) {
	srv := shopServer(t)
	ops := srv.Operations()
	// A named type called like a request message of another operation.
	ops[4].Output = &dovela.Schema{Name: "ItemsGetRequest", Type: "object", Properties: []dovela.Property{{Name: "n", Schema: &dovela.Schema{Type: "integer"}}}}
	c, err := describe(srv.App(), ops, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if c.methods[4].out != "shop.v2.ItemsGetRequest2" || c.desc.Messages().ByName("ItemsGetRequest2").Fields().ByName("n").Kind() != protoreflect.Int64Kind {
		t.Fatalf("out %s", c.methods[4].out)
	}
}

// TestFieldNumbersAreFrozen pins the numbers of a few names: the hash is part
// of the wire contract, and changing it would break every generated client.
func TestFieldNumbersAreFrozen(t *testing.T) {
	for name, want := range map[string]int32{"id": 30895, "body": 176224, "title": 121635, "items": 82478, "value": 189538, "created_at": 40200,
		"data": 202946, "content_type": 129257, "name": 123189, "content_encoding": 106144, "event": 69676} {
		if got := fieldNumber(name, 0); got != want {
			t.Errorf("fieldNumber(%q) = %d, want %d", name, got, want)
		}
	}
}

// TestMessageElementLimit sends requests whose elements cost little on the
// wire and much in memory: past MaxMessageElements they are refused before
// they are decoded, whoever sends them.
func TestMessageElementLimit(t *testing.T) {
	h := start(t, shopServer(t), Settings{MaxMessageElements: 1000})
	var m *method
	for _, x := range h.c.methods {
		if x.name == "ItemsCreate" {
			m = x
		}
	}
	md := h.c.methodDesc(m)
	withParts := func(n int) *dynamicpb.Message {
		req := dynamicpb.NewMessage(md.Input())
		body := req.Mutable(md.Input().Fields().ByName("body")).Message()
		body.Set(body.Descriptor().Fields().ByName("name"), protoreflect.ValueOfString("kit"))
		l := body.Mutable(body.Descriptor().Fields().ByName("parts")).List()
		for range n {
			l.Append(protoreflect.ValueOfMessage(l.NewElement().Message()))
		}
		return req
	}
	full := "/" + h.c.pkg + "." + h.c.service + "/ItemsCreate"
	if err := h.conn.Invoke(t.Context(), full, withParts(500), dynamicpb.NewMessage(md.Output())); err != nil {
		t.Fatalf("500 parts: %v", err)
	}
	err := h.conn.Invoke(t.Context(), full, withParts(5000), dynamicpb.NewMessage(md.Output()))
	if st, _ := status.FromError(err); st.Code() != codes.ResourceExhausted || !strings.Contains(st.Message(), "GRPC_MAX_MESSAGE_ELEMENTS") {
		t.Fatalf("5000 parts: %v", err)
	}
	// Other services keep the standard codec.
	if _, err := healthgrpc.NewHealthClient(h.conn).Check(t.Context(), &healthgrpc.HealthCheckRequest{}); err != nil {
		t.Fatal(err)
	}
}

// The requests decoded at once before authentication fit in
// GRPC_DECODE_MEMORY_BYTES at GRPC_MAX_MESSAGE_ELEMENTS each.
func TestDecodeSlots(t *testing.T) {
	procs := max(4, runtime.GOMAXPROCS(0))
	for _, tc := range []struct {
		s    Settings
		want int
	}{
		{Settings{}.withDefaults(), min(10, procs)}, // 256 MiB / (100000 × 256 B)
		{Settings{MaxMessageElements: 100_000, DecodeMemoryBytes: 2 * 100_000 * bytesPerElement}, 2},
		{Settings{MaxMessageElements: 100_000, DecodeMemoryBytes: 1}, 1},
		{Settings{MaxMessageElements: 1000, DecodeMemoryBytes: 256 << 20}, procs},
		{Settings{MaxMessageElements: math.MaxInt, DecodeMemoryBytes: math.MaxInt64}, 1},
		{Settings{MaxMessageElements: 1, DecodeMemoryBytes: math.MaxInt64}, procs},
	} {
		if got := tc.s.decodeSlots(); got != tc.want {
			t.Errorf("%d elements, %d bytes: %d slots, want %d", tc.s.MaxMessageElements, tc.s.DecodeMemoryBytes, got, tc.want)
		}
	}
}

// probeAddr calls probe when the handler reads the peer's address, which it
// does when it converts a request.
type probeAddr struct{ probe func() }

func (probeAddr) Network() string  { return "tcp" }
func (a probeAddr) String() string { a.probe(); return "192.0.2.1:1234" }

// A request takes its slot of the gate once it was read. It is converted while
// it holds it, and the slot is free before the operation and the interceptors
// run.
func TestDecodeGate(t *testing.T) {
	srv := shopServer(t)
	c, err := describe(srv.App(), srv.Operations(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	g := make(gate, 1)
	sd := c.serviceDesc(srv, quiet(), g)
	var handle func(any, context.Context, func(any) error, grpc.UnaryServerInterceptor) (any, error)
	for _, m := range sd.Methods {
		if m.MethodName == "ItemsCount" {
			handle = m.Handler
		}
	}
	var seen []string
	note := func(where string) { seen = append(seen, fmt.Sprintf("%s:%d", where, len(g))) }
	converted := false
	ctx := peer.NewContext(t.Context(), &peer.Peer{Addr: probeAddr{func() {
		// The first read is the conversion's; others come later.
		if !converted {
			converted = true
			note("convert")
		}
	}}})
	dec := func(any) error { note("read"); return nil }
	ic := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		note("interceptor")
		return next(ctx, req)
	}
	for _, tc := range []struct {
		ic   grpc.UnaryServerInterceptor
		want string
	}{
		{nil, "read:0 convert:1"},
		{ic, "read:0 interceptor:0 convert:1"},
	} {
		seen, converted = nil, false
		_, _ = handle(nil, ctx, dec, tc.ic)
		if got := strings.Join(seen, " "); got != tc.want || len(g) != 0 {
			t.Errorf("interceptor %v: %s, %d slots taken after; want %s", tc.ic != nil, got, len(g), tc.want)
		}
	}
	// A request refused by the codec frees its slot too.
	refuse := func(v any) error { v.(*request).refused = errNotProtobuf; return nil }
	if _, err := handle(nil, ctx, refuse, nil); err != errNotProtobuf || len(g) != 0 {
		t.Fatalf("refused: %v, %d slots taken", err, len(g))
	}
	if _, err := handle(nil, ctx, func(any) error { return io.ErrUnexpectedEOF }, nil); err != io.ErrUnexpectedEOF || len(g) != 0 {
		t.Fatalf("decoding error: %v, %d slots taken", err, len(g))
	}
}

// rawCodec sends and receives bytes as they are, as a client may.
type rawCodec struct{}

func (rawCodec) Name() string { return "proto" }

func (rawCodec) Marshal(v any) (mem.BufferSlice, error) {
	return mem.BufferSlice{mem.SliceBuffer(*v.(*[]byte))}, nil
}

func (rawCodec) Unmarshal(d mem.BufferSlice, v any) error {
	*v.(*[]byte) = d.Materialize()
	return nil
}

// TestMalformedMapEntry sends a map entry with a valid key followed by the
// key again with the wrong wire type, which panics the protobuf decoder (found
// by FuzzRequest). The server refuses it and keeps serving.
func TestMalformedMapEntry(t *testing.T) {
	h := start(t, shopServer(t), Settings{})
	var m *method
	for _, x := range h.c.methods {
		if x.name == "ItemsCreate" {
			m = x
		}
	}
	md := h.c.methodDesc(m).Input()
	body := md.Fields().ByName("body")
	attrs := body.Message().Fields().ByName("attrs")
	if !attrs.IsMap() {
		t.Fatal("attrs is not a map")
	}
	entry := protowire.AppendTag(nil, 1, protowire.BytesType)
	entry = protowire.AppendString(entry, "k")
	entry = protowire.AppendTag(entry, 1, protowire.Fixed64Type)
	entry = protowire.AppendFixed64(entry, 0)
	item := protowire.AppendTag(nil, attrs.Number(), protowire.BytesType)
	item = protowire.AppendBytes(item, entry)
	req := protowire.AppendTag(nil, body.Number(), protowire.BytesType)
	req = protowire.AppendBytes(req, item)

	full := "/" + h.c.pkg + "." + h.c.service + "/ItemsCreate"
	var out []byte
	err := h.conn.Invoke(t.Context(), full, &req, &out, grpc.ForceCodecV2(rawCodec{}))
	if st, _ := status.FromError(err); st.Code() != codes.InvalidArgument || !strings.Contains(st.Message(), "not valid protobuf") {
		t.Fatalf("malformed map entry: %v", err)
	}
	if _, err := healthgrpc.NewHealthClient(h.conn).Check(t.Context(), &healthgrpc.HealthCheckRequest{}); err != nil {
		t.Fatalf("after: %v", err)
	}
	// The same entry with a valid key and value is accepted.
	entry = protowire.AppendTag(nil, 1, protowire.BytesType)
	entry = protowire.AppendString(entry, "k")
	entry = protowire.AppendTag(entry, 2, protowire.BytesType)
	entry = protowire.AppendString(entry, "v")
	left := 100
	if countElements(entry, attrs.Message(), &left, 0) != fits {
		t.Fatal("a valid entry")
	}
}

func TestCountElements(t *testing.T) {
	for _, c := range []struct {
		kind protoreflect.Kind
		v    []byte
		want int
	}{
		{protoreflect.Int64Kind, []byte{1, 0x80, 1, 2}, 3},
		{protoreflect.Fixed32Kind, make([]byte, 12), 3},
		{protoreflect.DoubleKind, make([]byte, 16), 2},
		{protoreflect.StringKind, []byte("abc"), 0},
	} {
		if got := packedLen(c.kind, c.v); got != c.want {
			t.Errorf("packedLen(%v) = %d, want %d", c.kind, got, c.want)
		}
	}
	// Malformed input is left to proto.Unmarshal; unknown fields count once.
	left := 10
	if countElements([]byte{0xff}, nil, &left, 0) != fits || countElements([]byte{0x08, 0x01, 0x12, 0x01}, nil, &left, 0) != fits || left != 8 {
		t.Fatalf("left %d", left)
	}
	left = 1
	if countElements([]byte{0x08, 0x01, 0x08, 0x02}, nil, &left, 0) != tooMany {
		t.Fatal("over the limit")
	}
	for k, want := range map[protoreflect.Kind]protowire.Type{
		protoreflect.BoolKind: protowire.VarintType, protoreflect.EnumKind: protowire.VarintType, protoreflect.Sint64Kind: protowire.VarintType,
		protoreflect.FloatKind: protowire.Fixed32Type, protoreflect.Sfixed64Kind: protowire.Fixed64Type,
		protoreflect.StringKind: protowire.BytesType, protoreflect.MessageKind: protowire.BytesType, protoreflect.GroupKind: protowire.StartGroupType,
	} {
		if got := wireType(k); got != want {
			t.Errorf("wireType(%v) = %v, want %v", k, got, want)
		}
	}
}

// The user-agent metadata names the gRPC library of the client, not the end
// user: an operation never sees it as its User-Agent.
func TestUserAgentNotPassed(t *testing.T) {
	h := start(t, shopServer(t), Settings{})
	ctx := metadata.AppendToOutgoingContext(t.Context(), "x-api-key", apiKey, "user-agent", "forged/1")
	got, err := h.call(ctx, "ItemsGet", `{"id": 2}`)
	if err != nil {
		t.Fatal(err)
	}
	if got["name"] != "ua=" {
		t.Fatalf("the operation saw %v", got["name"])
	}
}
