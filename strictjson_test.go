package dovela

import (
	"net/http"
	"testing"

	"github.com/LautaroTiamat/dovela/rt"
)

// Request bodies are strict JSON: duplicate names (ignoring case) are
// refused unless WithJSONCaseSensitiveNames, which still refuses exact ones.
func TestStrictJSONBodies(t *testing.T) {
	newApp := func(opts ...Option) http.Handler {
		srv, err := New(App{Manifest: []byte(idemManifest), Routes: []Route{{ID: "orders.quote", Method: "POST", Path: "/quotes", Security: "none",
			Handle: func(w http.ResponseWriter, r *http.Request) error {
				var in struct {
					Tags map[string]string `json:"tags"`
				}
				if err := rt.DecodeJSON(r, &in); err != nil {
					return err
				}
				return rt.WriteJSON(w, http.StatusOK, in)
			}}}}, append([]Option{quiet(), withRateLimit(0, 0)}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		return srv.Handler()
	}
	for _, c := range []struct {
		body          string
		strict, exact int
	}{
		{`{"tags":{"a":"1","b":"2"}}`, 200, 200},
		{`{"tags":{"a":"1","A":"2"}}`, 400, 200},
		{`{"tags":{"a":"1","a":"2"}}`, 400, 400},
		{`{"tags":{"a":"1"},"Tags":{}}`, 400, 200},
		{"{\"tags\":{\"a\":\"\xff\"}}", 400, 400},
	} {
		for _, exact := range []bool{false, true} {
			h, want := newApp(), c.strict
			if exact {
				h, want = newApp(WithJSONCaseSensitiveNames()), c.exact
			}
			w := send(h, "POST", "/quotes", c.body, nil)
			if w.Code != want {
				t.Errorf("%q (case-sensitive %v): %d, want %d: %s", c.body, exact, w.Code, want, w.Body)
			}
			if w.Code == 400 && problemOf(t, w).Code != "invalid_json" {
				t.Errorf("%q: %s", c.body, w.Body)
			}
		}
	}
}
