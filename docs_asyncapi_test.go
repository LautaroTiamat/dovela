package dovela

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// streamsManifest is testManifest with an event stream and a WebSocket,
// which is what the AsyncAPI document describes.
const streamsManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "items.get", "method": "GET", "path": "/items/{id}", "summary": "Returns one item.", "security": "apikey", "status": 200,
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}]},
    {"id": "items.list", "method": "GET", "path": "/items", "summary": "Lists items.", "security": "none", "status": 200},
    {"id": "items.watch", "method": "GET", "path": "/items/events", "summary": "Sends the items as they change.", "tag": "Items", "security": "none", "status": 200,
     "stream": true, "output": {"name": "Item", "go_type": "rest.Item"}},
    {"id": "items.edit", "method": "GET", "path": "/items/edit", "summary": "Edits items together.", "tag": "Items", "security": "apikey", "scopes": ["items:write"], "status": 101,
     "stream": true, "output": {"name": "Item", "go_type": "rest.Item"}, "message": {"name": "Item", "go_type": "rest.Item"}}
  ],
  "schemas": [{"name": "Item", "type": "object", "properties": [{"name": "id", "schema": {"type": "integer"}}]}]
}`

func streamsApp() App {
	return App{Manifest: []byte(streamsManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: testRoutes()}
}

var (
	docsMasks  = regexp.MustCompile(`(name="dovela-csrf" content="|name="csrf" value=")[^"]+"`)
	requestIDs = regexp.MustCompile(`"request_id":"[0-9a-f]+"`)
	asOpenAPI  = strings.NewReplacer("asyncapi", "openapi", "AsyncAPI", "OpenAPI")
)

// likeOpenAPI is what a response to a request for the AsyncAPI document
// would be if the request had named the OpenAPI document, without what
// changes on every response.
func likeOpenAPI(w *httptest.ResponseRecorder) string {
	var b strings.Builder
	fmt.Fprintln(&b, w.Code)
	for _, k := range []string{"Content-Type", "Cache-Control", "Location", "Content-Disposition", "Content-Encoding", "Vary", "X-Content-Type-Options",
		"Content-Security-Policy", "X-Frame-Options", "Cross-Origin-Resource-Policy", "Cross-Origin-Opener-Policy", "Referrer-Policy", "WWW-Authenticate", "Allow"} {
		fmt.Fprintf(&b, "%s: %s\n", k, asOpenAPI.Replace(strings.Join(w.Header()[k], " | ")))
	}
	fmt.Fprintln(&b, len(w.Header()), "headers")
	if w.Code != http.StatusOK {
		b.WriteString(requestIDs.ReplaceAllString(docsMasks.ReplaceAllString(asOpenAPI.Replace(w.Body.String()), `${1}-"`), `"request_id":"-"`))
	}
	return b.String()
}

// The AsyncAPI document follows the access rules of the OpenAPI document in
// every configuration and for every caller: the docs on or off, the access
// key, single sign-on with and without the roles of DOCS_READ_ROLES, and the
// defaults of production.
func TestDocsAsyncAPIAccess(t *testing.T) {
	admin := DocsReader{Subject: "u-1", Roles: []string{"docs-read"}}
	customer := DocsReader{Subject: "u-2", Roles: []string{"customer"}}
	production := func(enabled *bool) []Option {
		s := DefaultSettings()
		s.Env, s.APIKeys, s.Docs.Enabled, s.Docs.AccessKey = "production", []string{testKey}, enabled, docsKey
		return append(s.Options(), quiet())
	}
	on, n := true, 0
	for name, c := range map[string]struct {
		opts   []Option
		signIn *fakeSignIn
		key    bool
		served bool // whether the docs exist at all
	}{
		"the access key":                   {opts: []Option{withDocs(docsConfig{AccessKey: docsKey})}, key: true, served: true},
		"single sign-on for every account": {signIn: &fakeSignIn{}, served: true},
		"single sign-on with read roles":   {signIn: &fakeSignIn{}, key: true, served: true},
		"no docs":                          {},
		"the defaults of production":       {opts: production(nil)},
		"production with the docs on":      {opts: production(&on), key: true, served: true},
		"the defaults of development": {opts: func() []Option {
			s := DefaultSettings()
			s.APIKeys, s.Docs.AccessKey = []string{testKey}, docsKey
			return append(s.Options(), quiet())
		}(), key: true, served: true},
	} {
		opts := append([]Option{quiet(), withAPIKeys(testKey)}, c.opts...)
		switch name {
		case "single sign-on for every account":
			opts = append(opts, withDocs(docsConfig{SignIn: c.signIn, ReadRoles: anyReader}))
		case "single sign-on with read roles":
			opts = append(opts, withDocs(docsConfig{AccessKey: docsKey, SignIn: c.signIn, ReadRoles: []string{"docs-read", "admin"}}))
		}
		srv, err := New(streamsApp(), opts...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		h := srv.Handler()
		// Each request comes from another address: the rate limit of a
		// client is not what is compared here.
		from := func(c *client) *client {
			n++
			c.ip = fmt.Sprintf("10.9.%d.%d", n>>8&255, n&255)
			return c
		}
		callers := map[string]*client{"anonymous": {h: h}, "a stale cookie": {h: h, cookies: map[string]*http.Cookie{"dovela_docs": {Name: "dovela_docs", Value: "nobody"}}}}
		if c.key {
			in := &client{h: h}
			from(in).login(t)
			callers["the access key"] = in
			out := &client{h: h}
			from(out).login(t)
			if w := from(out).do("POST", "/_dovela/logout", nil, map[string]string{"X-Dovela-CSRF": from(out).csrf(t), "Sec-Fetch-Site": "same-origin"}); w.Code != http.StatusSeeOther {
				t.Fatalf("%s: logout %d", name, w.Code)
			}
			callers["signed out"] = out
		}
		if c.signIn != nil {
			c.signIn.as(admin)
			in := &client{h: h}
			from(in).sso(t, "/")
			callers["a reader with a read role"] = in
			if name == "single sign-on with read roles" {
				c.signIn.as(customer)
				refused := &client{h: h}
				from(refused).do("GET", "/_dovela/login/sso", nil, nil)
				if w := from(refused).do("GET", "/_dovela/login/callback", nil, nil); w.Code != http.StatusForbidden {
					t.Fatalf("a reader without a read role: %d", w.Code)
				}
				callers["a reader without a read role"] = refused
			}
		}
		for who, caller := range callers {
			allowed := who == "the access key" || who == "a reader with a read role"
			for _, method := range []string{"GET", "HEAD", "POST"} {
				for _, suffix := range []string{"", "?download=1"} {
					a := from(caller).do(method, "/_dovela/asyncapi.json"+suffix, nil, nil)
					o := from(caller).do(method, "/_dovela/openapi.json"+suffix, nil, nil)
					if got, want := likeOpenAPI(a), likeOpenAPI(o); got != want {
						t.Errorf("%s, %s, %s %s:\n%s\nand for the OpenAPI document:\n%s", name, who, method, suffix, got, want)
					}
					// What the comparison stands on.
					var want int
					switch {
					case !c.served:
						want = http.StatusNotFound
					case allowed && method != "POST":
						want = http.StatusOK
					case allowed:
						want = http.StatusNotFound
					case method == "GET":
						want = http.StatusSeeOther
					default:
						want = http.StatusUnauthorized
					}
					if o.Code != want {
						t.Errorf("%s, %s, %s %s: the OpenAPI document answers %d, want %d", name, who, method, suffix, o.Code, want)
					}
					if a.Code == http.StatusOK && method == "GET" && !strings.HasPrefix(a.Body.String(), "{\n  \"asyncapi\": \"3.0.0\",") {
						t.Errorf("%s, %s: the document is %s", name, who, a.Body)
					}
					if !allowed && (strings.Contains(a.Body.String(), "items.watch") || strings.Contains(a.Body.String(), "3.0.0")) {
						t.Errorf("%s, %s, %s: a caller without a session is shown an operation", name, who, method)
					}
				}
			}
		}
	}
}

// What a reader gets from the AsyncAPI document is in the OpenAPI document
// that the same reader gets: every operation and every schema. The example
// was generated by v1.2.0, so this is also what an application gets without
// generating again.
func TestDocsAsyncAPIWithinOpenAPI(t *testing.T) {
	const dir = "examples/bookstore/internal/dovelagen/"
	manifest, err := os.ReadFile(dir + "dovela.manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	api, err := os.ReadFile(dir + "dovela.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(App{Manifest: manifest, OpenAPI: api}, quiet(), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: docsKey}))
	if err != nil {
		t.Fatal(err)
	}
	c := &client{h: srv.Handler()}
	c.login(t)
	var async, open map[string]any
	if err := json.Unmarshal(c.do("GET", "/_dovela/asyncapi.json", nil, nil).Body.Bytes(), &async); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(c.do("GET", "/_dovela/openapi.json", nil, nil).Body.Bytes(), &open); err != nil {
		t.Fatal(err)
	}
	get := func(v any, keys ...string) any {
		for _, k := range keys {
			m, _ := v.(map[string]any)
			v = m[k]
		}
		return v
	}
	same := func(a, b any) bool {
		x, _ := json.Marshal(a)
		y, _ := json.Marshal(b)
		return a != nil && string(x) == string(y)
	}
	operations := map[string]any{}
	for _, item := range get(open, "paths").(map[string]any) {
		for _, op := range item.(map[string]any) {
			operations[get(op, "operationId").(string)] = op
		}
	}
	channels := get(async, "channels").(map[string]any)
	if len(channels) != 2 || channels["books.watch_stock"] == nil || channels["books.till"] == nil {
		t.Fatalf("channels of the bookstore: %v", channels)
	}
	for id, ch := range channels {
		if operations[id] == nil {
			t.Errorf("channel %s is no operation of the OpenAPI document", id)
		}
		if get(ch, "address") != map[string]string{"books.watch_stock": "/api/v1/books/stock/events", "books.till": "/api/v1/books/till"}[id] {
			t.Errorf("address of %s: %v", id, get(ch, "address"))
		}
	}
	schemas := get(async, "components", "schemas").(map[string]any)
	if len(schemas) != 3 {
		t.Errorf("schemas of the streams of the bookstore: %v", schemas)
	}
	for name, s := range schemas {
		if !same(s, get(open, "components", "schemas", name)) {
			t.Errorf("schema %s is not the one of the OpenAPI document", name)
		}
	}
	till := get(operations["books.till"], "responses", "101")
	if !same(get(channels["books.till"], "messages", "message", "payload", "properties", "data"), get(till, "x-dovela-message-data")) ||
		!same(get(channels["books.till"], "messages", "event", "payload", "properties", "data"), get(till, "x-dovela-event-data")) ||
		!same(get(channels["books.watch_stock"], "messages", "event", "payload"), get(operations["books.watch_stock"], "responses", "200", "content", "text/event-stream", "x-dovela-event-data")) {
		t.Error("the types of the messages and the events are not the ones of the OpenAPI document")
	}
	// The same security: the till takes an API key, the stream is open.
	if got := fmt.Sprint(get(async, "operations", "books.till.receive", "security")); got != "[map[$ref:#/components/securitySchemes/apiKey]]" {
		t.Errorf("security of books.till.receive: %s", got)
	}
	if get(async, "operations", "books.watch_stock.send", "security") != nil || !same(get(async, "components", "securitySchemes", "apiKey", "name"), get(open, "components", "securitySchemes", "apiKey", "name")) {
		t.Error("the security of the document is not the one of the OpenAPI document")
	}
}

// The pages of an application with streams link to the document in both
// languages and still need nothing that the policy of the docs forbids. The
// document has the headers of the other documents of the docs.
func TestDocsAsyncAPIPages(t *testing.T) {
	srv, err := New(streamsApp(), quiet(), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: docsKey}))
	if err != nil {
		t.Fatal(err)
	}
	for l, text := range map[string]string{"en": "Download AsyncAPI", "es": "Descargar AsyncAPI"} {
		c := &client{h: srv.Handler(), ip: "192.0.2." + map[string]string{"en": "10", "es": "11"}[l]}
		c.do("GET", "/_dovela/login?lang="+l, nil, nil)
		c.login(t)
		for _, p := range []string{"/_dovela/", "/_dovela/endpoints/items.watch", "/_dovela/endpoints/items.edit", "/_dovela/model", "/_dovela/errors", "/_dovela/nope"} {
			body := c.do("GET", p, nil, nil).Body.String()
			if !strings.Contains(body, `href="/_dovela/asyncapi.json?download=1" download>`) || !strings.Contains(body, "AsyncAPI 3.0</a>") {
				t.Errorf("%s %s: no link to the document", l, p)
			}
			if (p == "/_dovela/") != strings.Contains(body, text+"</a>") {
				t.Errorf("%s %s: the button %q is on the wrong page", l, p, text)
			}
			checkNoInlineCode(t, l+" "+p, body)
		}
		doc, manifest := c.do("GET", "/_dovela/asyncapi.json?download=1", nil, nil), c.do("GET", "/_dovela/manifest.json", nil, nil)
		if doc.Code != http.StatusOK || doc.Header().Get("Content-Type") != "application/json; charset=utf-8" || doc.Header().Get("Cache-Control") != "no-store" ||
			doc.Header().Get("X-Content-Type-Options") != "nosniff" || doc.Header().Get("X-Frame-Options") == "" || !strings.Contains(doc.Header().Get("Content-Security-Policy"), "default-src 'none'") {
			t.Errorf("%s: headers of the document: %d %v", l, doc.Code, doc.Header())
		}
		for k, v := range manifest.Header() {
			if got := doc.Header()[k]; k != "Content-Disposition" && k != "X-Request-Id" && strings.Join(got, "|") != strings.Join(v, "|") {
				t.Errorf("%s: header %s is %q, and %q for the manifest", l, k, got, v)
			}
		}
		if len(doc.Header()) != len(manifest.Header()) {
			t.Errorf("%s: the document has %d headers and the manifest %d", l, len(doc.Header()), len(manifest.Header()))
		}
	}
}

// A manifest written by hand, with a stream that has no output type and a
// reference to a schema that it lacks, starts with the docs on and gets its
// document.
func TestNewWithHandWrittenStreams(t *testing.T) {
	const manifest = `{"schema": 1, "app": {"name": "Hand"}, "endpoints": [
	  {"id": "a.watch", "method": "GET", "path": "/a/{id...}", "security": "bearer", "stream": true},
	  {"id": "a.talk", "path": "/b", "stream": true, "message": {"name": "Gone"}, "output": {"schema": {"type": "array", "items": {"ref": "AlsoGone"}}},
	   "params": [{"name": "q", "in": "query", "schema": {"ref": "Missing"}}]},
	  {"stream": true}
	]}`
	srv, err := New(App{Manifest: []byte(manifest), OpenAPI: []byte(`{}`)}, quiet(), withDocs(docsConfig{AccessKey: docsKey}))
	if err != nil {
		t.Fatal(err)
	}
	c := &client{h: srv.Handler()}
	c.login(t)
	w := c.do("GET", "/_dovela/asyncapi.json", nil, nil)
	var doc struct {
		Channels   map[string]any
		Operations map[string]any
	}
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %v", w.Code, err)
	}
	if len(doc.Channels) != 3 || len(doc.Operations) != 4 || !strings.Contains(w.Body.String(), `"$ref": "#/components/schemas/Gone"`) || !strings.Contains(w.Body.String(), `"address": "/a/{id}"`) {
		t.Errorf("the document: %s", w.Body)
	}
	if page := c.do("GET", "/_dovela/", nil, nil); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "asyncapi.json") {
		t.Errorf("the overview: %d", page.Code)
	}
}

// An application without an event stream and without a WebSocket has no
// document: the path answers what any other unknown path of the docs
// answers, and no page names it.
func TestDocsAsyncAPIOnlyWithStreams(t *testing.T) {
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{"openapi":"3.1.0"}`), Routes: testRoutes()},
		quiet(), withAPIKeys(testKey), withDocs(docsConfig{AccessKey: docsKey}))
	if err != nil {
		t.Fatal(err)
	}
	c := &client{h: srv.Handler(), ip: "192.0.2.20"}
	c.login(t)
	for _, q := range []string{"", "?download=1"} {
		doc, unknown := c.do("GET", "/_dovela/asyncapi.json"+q, nil, nil), c.do("GET", "/_dovela/openapi.jsonx"+q, nil, nil)
		if doc.Code != http.StatusNotFound || doc.Header().Get("Content-Disposition") != "" {
			t.Errorf("%q: %d %v", q, doc.Code, doc.Header())
		}
		if got, want := likeOpenAPI(doc), strings.ReplaceAll(likeOpenAPI(unknown), "openapi.jsonx", "openapi.json"); got != want {
			t.Errorf("%q: the path does not answer as an unknown path:\n%s\nwant\n%s", q, got, want)
		}
	}
	for _, p := range []string{"/_dovela/", "/_dovela/endpoints/items.get", "/_dovela/model", "/_dovela/errors", "/_dovela/nope"} {
		if body := c.do("GET", p, nil, nil).Body.String(); strings.Contains(strings.ToLower(body), "asyncapi") {
			t.Errorf("%s names the document", p)
		}
	}
}

// The cost of serving each document to a signed-in reader, to compare them:
// go test -run '^$' -bench DocsDocuments -benchmem .
func BenchmarkDocsDocuments(b *testing.B) {
	const dir = "examples/bookstore/internal/dovelagen/"
	manifest, err := os.ReadFile(dir + "dovela.manifest.json")
	if err != nil {
		b.Fatal(err)
	}
	api, err := os.ReadFile(dir + "dovela.openapi.json")
	if err != nil {
		b.Fatal(err)
	}
	srv, err := New(App{Manifest: manifest, OpenAPI: api}, quiet(), withAPIKeys(testKey), withRateLimit(0, 0), withDocs(docsConfig{AccessKey: docsKey}))
	if err != nil {
		b.Fatal(err)
	}
	h := srv.Handler()
	login := httptest.NewRequest("POST", "/_dovela/login", strings.NewReader("key="+docsKey))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	login.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, login)
	cookies := w.Result().Cookies()
	if w.Code != http.StatusSeeOther || len(cookies) == 0 {
		b.Fatalf("login: %d", w.Code)
	}
	for _, doc := range []string{"openapi", "asyncapi", "manifest"} {
		for _, encoding := range []string{"identity", "gzip"} {
			for _, who := range []string{"reader", "anonymous"} {
				get := func() *httptest.ResponseRecorder {
					r := httptest.NewRequest("GET", "/_dovela/"+doc+".json", nil)
					r.Header.Set("Accept-Encoding", encoding)
					if who == "reader" {
						r.AddCookie(cookies[0])
					}
					w := httptest.NewRecorder()
					h.ServeHTTP(w, r)
					return w
				}
				first := get()
				if want := map[string]int{"reader": http.StatusOK, "anonymous": http.StatusSeeOther}[who]; first.Code != want {
					b.Fatalf("%s for %s: %d", doc, who, first.Code)
				}
				b.Run(doc+"/"+encoding+"/"+who, func(b *testing.B) {
					b.ReportAllocs()
					b.SetBytes(int64(first.Body.Len()))
					b.RunParallel(func(pb *testing.PB) {
						for pb.Next() {
							get()
						}
					})
				})
			}
		}
	}
}
