package rt_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/rt"
)

func TestViolationsKeepFirstProblemPerField(t *testing.T) {
	v := new(rt.Violations)
	if v.Err() != nil {
		t.Fatal("empty violations returned an error")
	}
	var n int8
	rt.ParseInt(v, "n", "999", &n) // overflows int8
	rt.Min(v, "n", n, 1)           // would also fail, but n already has a problem
	rt.Required(v, "name", "")
	err := v.Err()
	if !errors.Is(err, rt.ErrInvalidInput) {
		t.Fatalf("Err() = %v", err)
	}
	fe, _ := fault.As(err)
	fields := fe.Fields()
	if len(fields) != 2 || fields[0].Field != "n" || fields[0].Rule != "type" || fields[1].Field != "name" {
		t.Errorf("fields = %+v", fields)
	}
}

func TestParse(t *testing.T) {
	v := new(rt.Violations)
	var i int64
	var u uint16
	var f float64
	var b bool
	var tm time.Time
	if !rt.ParseInt(v, "i", " -42 ", &i) || i != -42 {
		t.Errorf("ParseInt = %d", i)
	}
	if rt.ParseUint(v, "u", "-1", &u) || rt.ParseUint(v, "u2", "70000", &u) {
		t.Error("ParseUint accepted a negative or overflowing value")
	}
	for _, bad := range []string{"NaN", "Inf", "-Inf", "1e400", "x"} {
		if rt.ParseFloat(v, "f-"+bad, bad, &f) {
			t.Errorf("ParseFloat accepted %q", bad)
		}
	}
	if !rt.ParseBool(v, "b", "1", &b) || !b {
		t.Error("ParseBool(1)")
	}
	if !rt.ParseTime(v, "t", "2024-02-03T04:05:06Z", &tm) || tm.Year() != 2024 {
		t.Error("ParseTime")
	}
	if rt.ParseTime(v, "t2", "2024-02-03", &tm) {
		t.Error("ParseTime accepted a date without time")
	}
	q := url.Values{"a": {""}, "b": {"x", "y"}, "c": {"", "z"}}
	if _, ok := rt.Lookup(q, "a"); ok {
		t.Error("an empty query value counts as sent")
	}
	if s, ok := rt.Lookup(q, "b"); !ok || s != "x" {
		t.Error("Lookup takes the first value")
	}
	if got := rt.Values(q, "c"); len(got) != 1 || got[0] != "z" {
		t.Errorf("Values = %v", got)
	}
	if rt.Field("", "a") != "a" || rt.Field("a", "b") != "a.b" || rt.Index("a", 2) != "a[2]" {
		t.Error("field paths")
	}
}

func TestValidators(t *testing.T) {
	cases := []struct {
		name string
		fn   func(v *rt.Violations)
		ok   bool
	}{
		{"maxlen counts runes", func(v *rt.Violations) { rt.MaxLen(v, "f", "ñandú", 5) }, true},
		{"maxlen", func(v *rt.Violations) { rt.MaxLen(v, "f", "abcdef", 5) }, false},
		{"minlen", func(v *rt.Violations) { rt.MinLen(v, "f", "ab", 3) }, false},
		{"len", func(v *rt.Violations) { rt.Len(v, "f", "abc", 3) }, true},
		{"min", func(v *rt.Violations) { rt.Min(v, "f", 0.5, 1) }, false},
		{"max", func(v *rt.Violations) { rt.Max(v, "f", 10, 10) }, true},
		{"items", func(v *rt.Violations) { rt.MaxItems(v, "f", 3, 2) }, false},
		{"oneof", func(v *rt.Violations) { rt.OneOf(v, "f", "c", "a", "b") }, false},
		{"oneof ok", func(v *rt.Violations) { rt.OneOf(v, "f", "a", "a", "b") }, true},
		{"email", func(v *rt.Violations) { rt.Email(v, "f", "ana@example.com") }, true},
		{"email display name", func(v *rt.Violations) { rt.Email(v, "f", "Ana <ana@example.com>") }, false},
		{"url", func(v *rt.Violations) { rt.URL(v, "f", "https://example.com/x") }, true},
		{"url scheme", func(v *rt.Violations) { rt.URL(v, "f", "javascript:alert(1)") }, false},
		{"url relative", func(v *rt.Violations) { rt.URL(v, "f", "/x") }, false},
		{"pattern", func(v *rt.Violations) { rt.Pattern(v, "f", "12a", regexp.MustCompile(`^[0-9]+$`)) }, false},
		{"required zero", func(v *rt.Violations) { rt.Required(v, "f", 0) }, false},
		{"required len", func(v *rt.Violations) { rt.RequiredLen(v, "f", 0) }, false},
	}
	for _, c := range cases {
		v := new(rt.Violations)
		c.fn(v)
		if (v.Len() == 0) != c.ok {
			t.Errorf("%s: violations = %d, want ok=%v", c.name, v.Len(), c.ok)
		}
	}
}

type body struct {
	Name string `json:"name"`
	Age  int    `json:"age"`
}

func decode(ct, payload string, limit int64) error {
	r := httptest.NewRequest("POST", "/", strings.NewReader(payload))
	if ct != "" {
		r.Header.Set("Content-Type", ct)
	}
	if limit > 0 {
		r.Body = http.MaxBytesReader(httptest.NewRecorder(), r.Body, limit)
	}
	var b body
	return rt.DecodeJSON(r, &b)
}

func TestDecodeJSON(t *testing.T) {
	for _, c := range []struct {
		name, ct, payload string
		limit             int64
		want              error
		field             string
	}{
		{"ok", "application/json", `{"name":"a","age":3}`, 0, nil, ""},
		{"problem+json suffix", "application/merge-patch+json; charset=utf-8", `{"name":"a"}`, 0, nil, ""},
		{"no content type", "", `{}`, 0, rt.ErrUnsupportedMediaType, ""},
		{"form post", "application/x-www-form-urlencoded", `name=a`, 0, rt.ErrUnsupportedMediaType, ""},
		{"empty", "application/json", ``, 0, rt.ErrBodyRequired, ""},
		{"syntax", "application/json", `{"name":`, 0, rt.ErrInvalidJSON, ""},
		{"unknown field", "application/json", `{"admin":true}`, 0, rt.ErrInvalidJSON, "admin"},
		// A long unknown name is not echoed whole: a client could get
		// a response as large as its request.
		{"long unknown field", "application/json", `{"` + strings.Repeat("a", 100_000) + `":1}`, 0, rt.ErrInvalidJSON, strings.Repeat("a", 64) + "…"},
		{"long unknown field cut at a character", "application/json", `{"` + strings.Repeat("a", 63) + "é" + strings.Repeat("b", 10) + `":1}`, 0, rt.ErrInvalidJSON, strings.Repeat("a", 63) + "…"},
		{"unknown field of 64 bytes", "application/json", `{"` + strings.Repeat("a", 64) + `":1}`, 0, rt.ErrInvalidJSON, strings.Repeat("a", 64)},
		{"wrong type", "application/json", `{"age":"x"}`, 0, rt.ErrInvalidJSON, "age"},
		{"trailing data", "application/json", `{"name":"a"} {"name":"b"}`, 0, rt.ErrInvalidJSON, ""},
		{"too large", "application/json", `{"name":"` + strings.Repeat("a", 100) + `"}`, 16, rt.ErrBodyTooLarge, ""},
		{"duplicate name", "application/json", `{"name":"a","name":"b"}`, 0, rt.ErrInvalidJSON, ""},
		{"duplicate name in another case", "application/json", `{"name":"a","Name":"b"}`, 0, rt.ErrInvalidJSON, ""},
		{"duplicate escaped name", "application/json", `{"age":1,"age":2}`, 0, rt.ErrInvalidJSON, ""},
		{"invalid UTF-8", "application/json", "{\"name\":\"\xff\"}", 0, rt.ErrInvalidJSON, ""},
		{"unpaired surrogate", "application/json", `{"name":"\ud800"}`, 0, rt.ErrInvalidJSON, ""},
		{"surrogate pair", "application/json", `{"name":"😀"}`, 0, nil, ""},
	} {
		err := decode(c.ct, c.payload, c.limit)
		if c.want == nil {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
			continue
		}
		if c.field != "" {
			fe, _ := fault.As(err)
			if f := fe.Fields(); len(f) != 1 || f[0].Field != c.field {
				t.Errorf("%s: fields %+v, want %s", c.name, f, c.field)
			}
		}
	}
}

func TestWriteResponse(t *testing.T) {
	w := httptest.NewRecorder()
	if err := rt.WriteResponse(w, 201, 0, http.Header{"Location": {"/x/1"}}, map[string]int{"id": 1}); err != nil {
		t.Fatal(err)
	}
	if w.Code != 201 || w.Header().Get("Location") != "/x/1" || w.Body.String() != "{\"id\":1}\n" || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Errorf("got %d %v %q", w.Code, w.Header(), w.Body)
	}
	w = httptest.NewRecorder()
	_ = rt.WriteResponse(w, 200, 204, nil, map[string]int{"id": 1})
	if w.Code != 204 || w.Body.Len() != 0 {
		t.Errorf("204 carried a body: %q", w.Body)
	}
	if err := rt.WriteJSON(httptest.NewRecorder(), 200, func() {}); err == nil {
		t.Error("an unencodable value was written")
	}
}

// The handler's headers replace those Dovela set before it, except Vary,
// which keeps Dovela's values (CORS needs Origin).
func TestWriteResponseHeaders(t *testing.T) {
	w := httptest.NewRecorder()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Origin")
	w.Header().Set("X-Request-Id", "abc")
	err := rt.WriteResponse(w, 200, 0, http.Header{
		"cache-control": {"public, max-age=60"},
		"Vary":          {"Accept-Language"},
		"Link":          {"</a>; rel=next", "</b>; rel=last"},
	}, []int{1})
	if err != nil {
		t.Fatal(err)
	}
	h := w.Header()
	if got := h.Values("Cache-Control"); len(got) != 1 || got[0] != "public, max-age=60" {
		t.Errorf("Cache-Control = %q, want the handler's only", got)
	}
	if got := h.Values("Vary"); len(got) != 2 || got[0] != "Origin" || got[1] != "Accept-Language" {
		t.Errorf("Vary = %q, want Origin kept and Accept-Language added", got)
	}
	if len(h.Values("Link")) != 2 || h.Get("X-Request-Id") != "abc" {
		t.Errorf("headers = %v", h)
	}
}

// A Content-Length that the handler sets is replaced by the length of the
// JSON body: a wrong one broke the response. Through a real server, the
// client gets the whole body with its true length.
func TestWriteResponseIgnoresContentLength(t *testing.T) {
	for _, size := range []int{1, 3000} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := rt.WriteResponse(w, 200, 0, http.Header{"Content-Length": {"1"}, "Content-Type": {"text/html"}}, strings.Repeat("a", size)); err != nil {
				t.Error(err)
			}
		}))
		res, err := srv.Client().Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		srv.Close()
		want := `"` + strings.Repeat("a", size) + `"` + "\n"
		if err != nil || string(body) != want || res.ContentLength != int64(len(want)) || res.Header.Get("Content-Type") != "application/json; charset=utf-8" {
			t.Errorf("%d: %v %d %q %q", size, err, res.ContentLength, res.Header.Get("Content-Type"), body)
		}
	}
}

// Statuses that cannot carry a body, and redirects without one, are sent
// empty; a 1xx is not a final response.
func TestWriteResponseBodies(t *testing.T) {
	type book struct{ ID int }
	cases := []struct {
		status int
		body   any
		empty  bool
	}{
		{205, book{ID: 1}, true},
		{304, book{ID: 1}, true},
		{303, book{}, true},
		{308, (*book)(nil), true},
		{302, book{ID: 1}, false},
		{200, book{}, false},
	}
	for _, c := range cases {
		w := httptest.NewRecorder()
		if err := rt.WriteResponse(w, 200, c.status, http.Header{"Location": {"/b/1"}}, c.body); err != nil {
			t.Fatal(err)
		}
		if w.Code != c.status || (w.Body.Len() == 0) != c.empty {
			t.Errorf("%d: code %d, body %q, want empty %v", c.status, w.Code, w.Body, c.empty)
		}
	}
	if err := rt.WriteResponse(httptest.NewRecorder(), 200, 103, nil, book{}); err == nil {
		t.Error("a 1xx was accepted as a final response")
	}
}

func TestSpanishMessages(t *testing.T) {
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"extra":1}`))
	r = r.WithContext(langContext(r))
	v := rt.NewViolations(r)
	rt.MaxLen(v, "name", "abcdef", 3)
	rt.Required(v, "id", 0)
	fe, _ := fault.As(v.Err())
	if f := fe.Fields(); f[0].Message != "debe tener como máximo 3 caracteres" || f[1].Message != "es obligatorio" {
		t.Errorf("fields = %+v", f)
	}
	r.Header.Set("Content-Type", "application/json")
	var b body
	err := rt.DecodeJSON(r, &b)
	fe, _ = fault.As(err)
	if f := fe.Fields(); len(f) != 1 || f[0].Message != "no es un campo conocido" {
		t.Errorf("DecodeJSON fields = %+v", f)
	}
	// A zero Violations keeps writing English.
	v = new(rt.Violations)
	rt.Required(v, "id", 0)
	fe, _ = fault.As(v.Err())
	if fe.Fields()[0].Message != "is required" {
		t.Error("new(Violations) is no longer English")
	}
}

// A body of null decoded into a pointer is a missing body: the handler would
// get nil and the rules of the body would never run. A struct body keeps its
// zero value, which its rules then check.
func TestDecodeJSONNull(t *testing.T) {
	type in struct{ Name string }
	decodeInto := func(dst any) error {
		r := httptest.NewRequest("POST", "/", strings.NewReader("null"))
		r.Header.Set("Content-Type", "application/json")
		return rt.DecodeJSON(r, dst)
	}
	var p *in
	if err := decodeInto(&p); !errors.Is(err, rt.ErrBodyRequired) {
		t.Errorf("null into *T: %v, want body_required", err)
	}
	var v in
	if err := decodeInto(&v); err != nil {
		t.Errorf("null into T: %v", err)
	}
}

// TestWriteResponseUnencodable: the problem document that follows must not
// carry the headers of the response that could not be written.
func TestWriteResponseUnencodable(t *testing.T) {
	w := httptest.NewRecorder()
	w.Header().Set("Cache-Control", "no-store")
	err := rt.WriteResponse(w, 200, 0, http.Header{"Cache-Control": {"public, max-age=3600"}, "Etag": {`"1"`}}, struct{ X float64 }{math.NaN()})
	if err == nil || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Etag") != "" {
		t.Errorf("err %v, headers %v", err, w.Header())
	}
}

// timeoutReader fails as a connection does when its read deadline passed.
type timeoutReader struct{}

func (timeoutReader) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }

// errReader fails every read with err.
type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// A read that ended with the request's context (the server's body guard,
// while the body waits for room in the memory budget) returns the context's
// error, which the server answers as the context says (499, 503 timeout):
// not invalid JSON, nor body_timeout.
func TestDecodeJSONContextEnded(t *testing.T) {
	for _, want := range []error{context.Canceled, context.DeadlineExceeded, fmt.Errorf("wrapped: %w", context.Canceled)} {
		r := httptest.NewRequest("POST", "/", io.MultiReader(strings.NewReader(`{"name":`), errReader{want}))
		r.Header.Set("Content-Type", "application/json")
		var dst struct{ Name string }
		err := rt.DecodeJSON(r, &dst)
		if !errors.Is(err, want) || errors.Is(err, rt.ErrBodyTimeout) || errors.Is(err, rt.ErrInvalidJSON) {
			t.Errorf("%v: got %v", want, err)
		}
	}
}

// A body that does not arrive in time is a timeout, not invalid JSON.
func TestDecodeJSONBodyTimeout(t *testing.T) {
	r := httptest.NewRequest("POST", "/", io.MultiReader(strings.NewReader(`{"name":`), timeoutReader{}))
	r.Header.Set("Content-Type", "application/json")
	var dst struct{ Name string }
	if err := rt.DecodeJSON(r, &dst); !errors.Is(err, rt.ErrBodyTimeout) {
		t.Errorf("got %v, want body_timeout", err)
	}
}

// A status over 999 is an error and writes nothing, as a 1xx status:
// net/http would panic. Statuses up to 999 are written.
func TestWriteResponseStatusRange(t *testing.T) {
	for _, status := range []int{100, 199, 1000, 5000, -1} {
		w := httptest.NewRecorder()
		if err := rt.WriteResponse(w, 200, status, http.Header{"Location": {"/x"}}, struct{ A int }{1}); err == nil || w.Header().Get("Location") != "" {
			t.Errorf("%d: %v %v", status, err, w.Header())
		}
	}
	for _, status := range []int{200, 299, 599, 999} {
		w := httptest.NewRecorder()
		if err := rt.WriteResponse(w, 200, status, nil, struct{ A int }{1}); err != nil || w.Code != status || w.Body.String() != "{\"A\":1}\n" {
			t.Errorf("%d: %v %d %q", status, err, w.Code, w.Body)
		}
	}
}

// An empty response drops the Content-Length of the handler, except a 304;
// a redirect with a body keeps the length of its body.
func TestWriteResponseEmptyContentLength(t *testing.T) {
	h := http.Header{"Content-Length": {"10"}, "Location": {"/x"}}
	for status, want := range map[int]string{301: "", 303: "", 307: "", 205: "", 204: "", 304: "10"} {
		w := httptest.NewRecorder()
		if err := rt.WriteResponse(w, 200, status, h, struct{ A int }{}); err != nil || w.Code != status || w.Header().Get("Content-Length") != want || w.Header().Get("Location") != "/x" {
			t.Errorf("%d: %v %d %v", status, err, w.Code, w.Header())
		}
	}
	w := httptest.NewRecorder()
	if err := rt.WriteResponse(w, 200, 303, h, struct{ A int }{1}); err != nil || w.Header().Get("Content-Length") == "10" || w.Body.Len() == 0 {
		t.Errorf("303 with a body: %v %v %q", err, w.Header(), w.Body)
	}
}

// WriteResponseAs is WriteResponse but for the Content-Type of a response
// that has a body.
func TestWriteResponseAs(t *testing.T) {
	const vendor = "application/vnd.acme.book.v2+json"
	type book struct {
		ID int `json:"id"`
	}
	cases := []struct {
		name            string
		defaults, given int
		header          http.Header
		body            any
		fails           bool
	}{
		{"default status", 200, 0, nil, book{ID: 1}, false},
		{"created with headers", 201, 0, http.Header{"Location": {"/b/1"}, "Cache-Control": {"no-cache"}}, book{ID: 1}, false},
		{"status of the handler", 200, 202, nil, []int{1, 2}, false},
		{"no content", 200, 204, http.Header{"ETag": {`"v1"`}}, book{ID: 1}, false},
		{"reset content", 200, 205, nil, book{ID: 1}, false},
		{"not modified", 200, 304, http.Header{"ETag": {`"v1"`}}, book{ID: 1}, false},
		{"redirect without a body", 200, 303, http.Header{"Location": {"/b/1"}}, book{}, false},
		{"redirect with a body", 200, 302, http.Header{"Location": {"/b/1"}}, book{ID: 1}, false},
		{"handler sets the type", 200, 0, http.Header{"Content-Type": {"text/html"}, "Content-Length": {"1"}}, book{ID: 1}, false},
		{"null", 200, 0, nil, nil, false},
		{"not a status", 200, 1000, nil, book{ID: 1}, true},
		{"not final", 200, 103, nil, book{ID: 1}, true},
		{"cannot be encoded", 200, 0, http.Header{"X-Set": {"1"}}, func() {}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plain, as := httptest.NewRecorder(), httptest.NewRecorder()
			for _, w := range []*httptest.ResponseRecorder{plain, as} {
				w.Header().Set("Vary", "Origin")
				w.Header().Set("X-Request-Id", "abc")
			}
			errPlain := rt.WriteResponse(plain, c.defaults, c.given, c.header.Clone(), c.body)
			errAs := rt.WriteResponseAs(as, vendor, c.defaults, c.given, c.header.Clone(), c.body)
			if (errPlain != nil) != c.fails || (errAs != nil) != c.fails || c.fails && errPlain.Error() != errAs.Error() {
				t.Fatalf("errors %v and %v, want an error: %t", errPlain, errAs, c.fails)
			}
			if plain.Code != as.Code || plain.Body.String() != as.Body.String() || plain.Flushed != as.Flushed {
				t.Errorf("%d %q, WriteResponse wrote %d %q", as.Code, as.Body, plain.Code, plain.Body)
			}
			if c.fails && (as.Body.Len() != 0 || as.Header().Get("Content-Type") != "") {
				t.Errorf("an error wrote %q %v", as.Body, as.Header())
			}
			want := plain.Header().Clone()
			if want.Get("Content-Type") != "" {
				if want.Get("Content-Type") != "application/json; charset=utf-8" {
					t.Fatalf("WriteResponse sent %q", want.Get("Content-Type"))
				}
				want.Set("Content-Type", vendor)
			}
			if got := as.Header(); !reflect.DeepEqual(got, want) {
				t.Errorf("headers %v, want %v", got, want)
			}
		})
	}

	// Any other value is not sent: the response has the type of WriteResponse.
	for _, refused := range []string{
		"", "application/json", "application/problem+json", "text/html", "image/svg+xml", "application/xhtml+xml;a=+json",
		"application/vnd.x+json; charset=utf-8", "Application/vnd.x+json", "application/vnd.X+json", "application/vnd x+json",
		"application/vnd.x+json\r\nSet-Cookie: a=b", "application/vnd.x\r\n+json", "application/+json",
		"application/" + strings.Repeat("a", 82) + "+json", "text/html+json", "text/javascript",
	} {
		w := httptest.NewRecorder()
		if err := rt.WriteResponseAs(w, refused, 200, 0, nil, book{ID: 1}); err != nil {
			t.Fatal(err)
		}
		if got := w.Header().Values("Content-Type"); len(got) != 1 || got[0] != "application/json; charset=utf-8" || w.Body.String() != "{\"id\":1}\n" {
			t.Errorf("type %q: sent %q %q", refused, got, w.Body)
		}
		if len(w.Header()) != 1 {
			t.Errorf("type %q: headers %v", refused, w.Header())
		}
	}

	// The types that generated code never passes through this function keep
	// their bytes.
	w := httptest.NewRecorder()
	if err := rt.WriteJSON(w, 200, book{ID: 1}); err != nil || w.Header().Get("Content-Type") != "application/json; charset=utf-8" || w.Body.String() != "{\"id\":1}\n" {
		t.Errorf("WriteJSON: %v %v %q", err, w.Header(), w.Body)
	}
}
