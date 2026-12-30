package dovela

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestGeneratorAtLeast(t *testing.T) {
	for generator, want := range map[string]bool{
		"dovela 1.2.0": true, "dovela 1.2.1": true, "dovela 1.3.0": true, "dovela 1.10.0": true, "dovela 2.0.0": true, "dovela v1.2.0": true,
		"dovela 1.3.0-rc.1": true, "dovela 1.2": true,
		"dovela 1.1.1": false, "dovela 1.0.0": false, "dovela 0.9.0": false, "dovela test": false, "dovela ": false, "dovela": false, "": false,
		"dovela dev": false, "dovela (devel)": false, "strata 1.2.0": false, "dovela 1": false, "dovela x.2.0": false, "dovela 1.x.0": false,
		"dovela -1.5.0": false, "dovela 1.-2.0": false, "1.2.0": false,
	} {
		if got := generatorAtLeast(generator, 1, 2); got != want {
			t.Errorf("%q: %t", generator, got)
		}
	}
}

// The start-up warnings about dovela.json flags that disagree with the
// settings, from the manifest alone.
func TestFlagWarnings(t *testing.T) {
	const (
		promised = "the docs promise Idempotency-Key"
		hidden   = "the docs do not show Idempotency-Key"
		overload = "the docs do not list 503 overloaded"
	)
	manifest := func(generator string, endpoints ...string) string {
		return fmt.Sprintf(`{"schema": 1, "generator": %q, "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"},
			"security": {"api_key_header": "X-API-Key"}, "endpoints": [%s]}`, generator, strings.Join(endpoints, ","))
	}
	endpoint := func(id, method, extra string) string {
		return fmt.Sprintf(`{"id": %q, "method": %q, "path": "/%s", "summary": "Does it.", "security": "none", "status": 200%s}`, id, method, id, extra)
	}
	const busy = `, "responses": [{"status": 503, "description": "Busy.", "problem": true, "codes": ["overloaded"]}]`
	get, post := endpoint("a.get", "GET", ""), endpoint("a.post", "POST", "")
	idempotency, inFlight := WithIdempotency(nil, 0), withMaxInFlight(10, time.Second)
	for name, c := range map[string]struct {
		manifest string
		opts     []Option
		want     []string
	}{
		"agreement, nothing on":         {manifest("dovela 1.3.0", get, post), nil, nil},
		"agreement, idempotency":        {manifest("dovela 1.3.0", get, endpoint("a.post", "POST", `, "idempotency_key": true`)), []Option{idempotency}, nil},
		"promised, off":                 {manifest("dovela 1.3.0", get, endpoint("a.post", "POST", `, "idempotency_key": true`)), nil, []string{promised}},
		"promised, off, old generator":  {manifest("dovela test", endpoint("a.post", "POST", `, "idempotency_key": true`)), nil, []string{promised}},
		"on, not shown":                 {manifest("dovela 1.2.0", get, post), []Option{idempotency}, []string{hidden}},
		"on, not shown, PATCH":          {manifest("dovela 1.3.0", endpoint("a.patch", "PATCH", "")), []Option{idempotency}, []string{hidden}},
		"on, old generator":             {manifest("dovela 1.1.1", get, post), []Option{idempotency}, nil},
		"on, generator without version": {manifest("dovela test", get, post), []Option{idempotency}, nil},
		"on, nothing to show":           {manifest("dovela 1.3.0", get, endpoint("a.put", "PUT", "")), []Option{idempotency}, nil},
		"on, only noidempotency":        {manifest("dovela 1.3.0", endpoint("a.post", "POST", `, "no_idempotency": true`)), []Option{idempotency}, nil},
		"on, only a stream":             {manifest("dovela 1.3.0", endpoint("a.post", "POST", `, "stream": true`)), []Option{idempotency}, nil},
		"on, one shown":                 {manifest("dovela 1.3.0", post, endpoint("b.post", "POST", `, "idempotency_key": true`)), []Option{idempotency}, nil},

		"in flight, listed":            {manifest("dovela 1.3.0", endpoint("a.get", "GET", busy)), []Option{inFlight}, nil},
		"in flight, declared":          {manifest("dovela 1.3.0", endpoint("a.get", "GET", `, "errors": ["overloaded"]`)), []Option{inFlight}, nil},
		"in flight, not listed":        {manifest("dovela 1.3.0", get, post), []Option{inFlight}, []string{overload}},
		"in flight, old generator":     {manifest("dovela test", get), []Option{inFlight}, []string{overload}},
		"in flight, one lists it":      {manifest("dovela 1.3.0", get, endpoint("b.get", "GET", busy)), []Option{inFlight}, nil},
		"in flight, only streams list": {manifest("dovela 1.3.0", get, endpoint("b.get", "GET", `, "stream": true`+busy)), []Option{inFlight}, []string{overload}},
		"in flight, only files list":   {manifest("dovela 1.3.0", get, endpoint("b.get", "GET", `, "file_types": ["application/pdf"]`+busy)), []Option{inFlight}, []string{overload}},
		"in flight, streams only":      {manifest("dovela 1.3.0", endpoint("b.get", "GET", `, "stream": true`+busy)), []Option{inFlight}, nil},
		"no in flight, not listed":     {manifest("dovela 1.3.0", get, post), nil, nil},
		"both disagree":                {manifest("dovela 1.3.0", get, post), []Option{idempotency, inFlight}, []string{hidden, overload}},
		"both disagree, the other way": {manifest("dovela 1.3.0", get, endpoint("a.post", "POST", `, "idempotency_key": true`)), []Option{inFlight}, []string{promised, overload}},
		"no endpoints":                 {manifest("dovela 1.3.0"), []Option{idempotency, inFlight}, nil},
	} {
		var routes []Route
		for _, id := range []string{"a.get GET", "a.post POST", "a.patch PATCH", "a.put PUT", "b.get GET", "b.post POST"} {
			f := strings.Fields(id)
			if strings.Contains(c.manifest, `"id": "`+f[0]+`"`) {
				routes = append(routes, Route{ID: f[0], Method: f[1], Path: "/" + f[0], Security: "none", Handle: func(http.ResponseWriter, *http.Request) error { return nil }})
			}
		}
		rec := &records{}
		_, err := New(App{Manifest: []byte(c.manifest), Routes: routes}, append([]Option{WithLogger(slog.New(slog.NewTextHandler(rec, nil)))}, c.opts...)...)
		if err != nil {
			t.Fatal(name, err)
		}
		logged := rec.logged()
		for _, w := range []string{promised, hidden, overload} {
			want := 0
			if strings.Contains(strings.Join(c.want, "\n"), w) {
				want = 1
			}
			if got := strings.Count(logged, w); got != want {
				t.Errorf("%s: warning %q %d times, want %d\n%s", name, w, got, want, logged)
			}
		}
		if strings.Count(logged, "level=WARN") != len(c.want) {
			t.Errorf("%s: warnings:\n%s", name, logged)
		}
	}
}
