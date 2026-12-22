package grpcdovela

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/LautaroTiamat/dovela"
)

const maxUint64 = "18446744073709551615"

const ledgerManifest = `{"schema":1,"generator":"t","app":{"name":"Ledger","version":"1.0.0","module":"x/y"},"security":{"api_key_header":"X-API-Key"},
"schemas":[{"name":"Entry","type":"object","properties":[
  {"name":"id","schema":{"type":"integer","format":"uint64","minimum":0}},
  {"name":"delta","schema":{"type":"integer","format":"int64"}},
  {"name":"refs","schema":{"type":"array","items":{"type":"integer","format":"uint64"}}},
  {"name":"totals","schema":{"type":"object","additional_properties":{"type":"integer","format":"uint64"}}}]}],
"endpoints":[{"id":"entries.put","method":"PUT","path":"/entries/{id}","summary":"Stores an entry.","security":"none","status":200,
  "params":[{"name":"id","in":"path","field":"ID","schema":{"type":"integer","format":"uint64"},"required":true},
            {"name":"after","in":"query","field":"After","schema":{"type":"array","items":{"type":"integer","format":"uint64"}}}],
  "body":{"name":"Entry","go_type":"x.Entry","schema":{"ref":"Entry"}},
  "output":{"name":"Entry","go_type":"x.Entry","schema":{"ref":"Entry"}}}]}`

// The whole range of a uint64 goes through: in parameters, fields, lists and
// maps, of requests and responses.
func TestUint64(t *testing.T) {
	var target string
	srv, err := dovela.New(dovela.App{Manifest: []byte(ledgerManifest), Routes: []dovela.Route{{ID: "entries.put", Method: "PUT", Path: "/entries/{id}", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error {
			target = r.URL.RequestURI()
			_, err := io.Copy(w, r.Body)
			return err
		}}}},
		append(testSettings(apiKey).Options(), dovela.WithLogger(quiet()))...)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"delta":-9223372036854775808,"id":` + maxUint64 + `,"refs":[0,9223372036854775808,` + maxUint64 + `],"totals":{"a":` + maxUint64 + `}}`
	h := start(t, srv, Settings{})
	out, err := h.call(t.Context(), "EntriesPut", `{"id":`+maxUint64+`,"after":[1,`+maxUint64+`],"body":`+body+`}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := jsonOf(t, out); got != body {
		t.Errorf("got %s, want %s", got, body)
	}
	if want := "/entries/" + maxUint64 + "?after=1&after=" + maxUint64; target != want {
		t.Errorf("target %s, want %s", target, want)
	}
	src, err := Proto(srv, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"optional uint64 id = ", "optional int64 delta = ", "repeated uint64 refs = ", "map<string, uint64> totals = ", "repeated uint64 after = "} {
		if !strings.Contains(src, want) {
			t.Errorf("missing %q in:\n%s", want, src)
		}
	}
	entry := h.c.desc.Messages().ByName("Entry")
	for _, bad := range []string{`{"id":-1}`, `{"id":1.5}`, `{"id":18446744073709551616}`, `{"id":"1"}`, `{"delta":9223372036854775808}`, `{"refs":[-1]}`} {
		v, err := decodeJSON([]byte(bad))
		if err != nil {
			t.Fatal(err)
		}
		if err := h.c.fromJSON(dynamicpb.NewMessage(entry), v); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
