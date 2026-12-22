package sim

import (
	"net/url"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// FuzzBuildURL: a simulation's path and query parameters cannot add path
// segments, a query, a fragment or another host to the endpoint's URL.
func FuzzBuildURL(f *testing.F) {
	for _, s := range []string{"1", "a/b", "../x", "?x=1", "#f", "%2F", "//evil", "a b", "\x00", "ü", "@evil"} {
		f.Add(s, s, "q")
	}
	ep := &model.Endpoint{ID: "x", Method: "GET", Path: "/items/{id}/parts", Params: []model.Param{{Name: "id", In: "path"}}}
	f.Fuzz(func(t *testing.T, id, qv, qk string) {
		u, err := buildURL(ep, Request{Path: map[string]string{"id": id}, Query: map[string]string{qk: qv}})
		if id == "" {
			if err == nil {
				t.Fatal("empty path parameter accepted")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		p, err := url.Parse(u)
		if err != nil {
			t.Fatalf("%q: %v", u, err)
		}
		if p.Host != "dovela.simulation" || p.Fragment != "" || p.User != nil {
			t.Fatalf("id %q gave %s", id, u)
		}
		segs := strings.Split(p.EscapedPath(), "/")
		if len(segs) != 4 || segs[1] != "items" || segs[3] != "parts" {
			t.Fatalf("id %q changed the path: %s", id, p.EscapedPath())
		}
		if got, _ := url.PathUnescape(segs[2]); got != id {
			t.Fatalf("id %q arrives as %q", id, got)
		}
		q := p.Query()
		if qv != "" && (len(q) != 1 || q.Get(qk) != qv) {
			t.Fatalf("query %q=%q arrives as %v", qk, qv, q)
		}
	})
}
