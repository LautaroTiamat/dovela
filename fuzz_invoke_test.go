package dovela

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"unicode/utf8"
)

// fuzzInvokeOnce holds the server of FuzzInvoke.
var fuzzInvokeOnce struct {
	sync.Once
	srv *Server
	err error
}

// FuzzInvoke calls an operation with arbitrary path, query and header values,
// as a gRPC client or a broker message can. Whatever they hold, the call
// reaches the operation it names, with its path value intact, or is refused
// with an error:
// it never reaches another route, a health check or the docs.
func FuzzInvoke(f *testing.F) {
	for _, s := range []string{"1", "missing", ".", "..", "../special", "a/b", "%2e%2e", "../../_dovela/", "x?y=1#z", "\x00", " ", "ü", "\xff",
		"..%2fspecial", "/readyz", "a\r\nX-Api-Key: k", "{id}", "%", "a{id...}b", "_s{id...}/_s/"} {
		f.Add(s, s, s)
	}
	// Built once: the libFuzzer build of ClusterFuzzLite runs a fuzz test's
	// setup for every input.
	fuzzInvokeOnce.Do(func() {
		fuzzInvokeOnce.srv, fuzzInvokeOnce.err = New(App{Manifest: []byte(notesManifest), Routes: notesRoutes(nil)}, quiet(), withAPIKeys(testKey), withRateLimit(0, 0),
			withDocs(docsConfig{AccessKey: "fuzz-docs-access-key-0123456789abcdef"}))
	})
	srv, err := fuzzInvokeOnce.srv, fuzzInvokeOnce.err
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, id, q, header string) {
		res, err := srv.Invoke(context.Background(), Call{Operation: "notes.get", Path: map[string]string{"id": id}, Query: url.Values{"q": {q}},
			Header: http.Header{"X-Api-Key": {testKey}, "X-Tenant": {header}, "X-Request-Id": {header}, "Cookie": {header}}, Transport: "fuzz"})
		// Refused exactly when the value is empty or would not route as is.
		refuse := id == "" || cleanPath("/notes/"+id) != "/notes/"+id
		if err != nil {
			if !refuse {
				t.Fatalf("id %q refused: %v", id, err)
			}
			return
		}
		if refuse {
			t.Fatalf("id %q accepted: %d %s", id, res.Status, res.Body)
		}
		if id == "missing" {
			if p := res.Problem(); p == nil || p.Code != "item_not_found" {
				t.Fatalf("id %q: %d %s", id, res.Status, res.Body)
			}
			return
		}
		if res.Status != http.StatusOK {
			t.Fatalf("id %q reached something else: %d %s", id, res.Status, res.Body)
		}
		var body map[string]any
		if err := json.Unmarshal(res.Body, &body); err != nil {
			t.Fatalf("id %q: %v %s", id, err, res.Body)
		}
		got, _ := body["id"].(string)
		want := id
		if !utf8.ValidString(id) {
			// encoding/json replaces invalid bytes when it writes the answer.
			want = string([]rune(id))
		}
		if got != want {
			t.Fatalf("path value %q arrived as %q", id, got)
		}
		if rid := res.Header.Get("X-Request-Id"); rid == "" || len(rid) > 64 {
			t.Fatalf("request ID %q", rid)
		} else {
			for _, r := range rid {
				if r < 0x21 || r > 0x7e {
					t.Fatalf("request ID %q echoes a control or non-ASCII character", rid)
				}
			}
		}
	})
}
