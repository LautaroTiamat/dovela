package sim

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/rt"
)

// The docs console has one text field for each parameter. A list in one of
// the forms that came with v1.3.0 is written there as the client sends it,
// "1, 2,3", and reaches the endpoint as its elements; a name with brackets
// or a dot is the name of the query parameter, encoded in the URL.
func TestListAndBracketParameters(t *testing.T) {
	t.Parallel()
	ep := &model.Endpoint{ID: "notes.list", Method: http.MethodGet, Path: "/notes", Simulable: true, Params: []model.Param{
		{Name: "ids[]", In: "query", Field: "IDs", Separator: ",", Schema: model.Schema{Type: "array", Items: &model.Schema{Type: "integer"}}},
		{Name: "filter[name]", In: "query", Field: "Name", Schema: model.Schema{Type: "string"}},
		{Name: "page.size", In: "query", Field: "Size", Schema: model.Schema{Type: "integer"}},
		{Name: "X-Tags", In: "header", Field: "Tags", Schema: model.Schema{Type: "array", Items: &model.Schema{Type: "string"}}},
	}}
	var ids, tags []string
	var name, size string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		ids, _ = rt.SplitValues(q, "ids[]", ",", 10)
		tags, _ = rt.HeaderValues(r.Header, "X-Tags", 10)
		name, _ = rt.Lookup(q, "filter[name]")
		size, _ = rt.Lookup(q, "page.size")
		w.WriteHeader(http.StatusNoContent)
	})
	res, err := Trace(context.Background(), handler, ep, Request{
		Query:   map[string]string{"ids[]": "1, 2,3", "filter[name]": "a&b=c", "page.size": "20"},
		Headers: map[string]string{"X-Tags": `a, "b, c" ,d`},
	}, "192.0.2.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != http.StatusNoContent {
		t.Fatalf("status %d", res.Status)
	}
	if strings.Join(ids, "|") != "1|2|3" {
		t.Errorf("ids[] = %q", ids)
	}
	if strings.Join(tags, "|") != `a|"b, c"|d` {
		t.Errorf("X-Tags = %q", tags)
	}
	if name != "a&b=c" || size != "20" {
		t.Errorf("filter[name] = %q, page.size = %q", name, size)
	}
	if want := "http://dovela.simulation/notes?filter%5Bname%5D=a%26b%3Dc&ids%5B%5D=1%2C+2%2C3&page.size=20"; res.URL != want {
		t.Errorf("URL %s, want %s", res.URL, want)
	}
}
