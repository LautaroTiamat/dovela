package ui

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/asyncapi"
	"github.com/LautaroTiamat/dovela/internal/model"
)

const asyncKey = "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"

// streamManifest has an endpoint of each kind: a request, an event stream
// and a WebSocket.
func streamManifest() *model.Manifest {
	note := &model.TypeRef{Name: "Note", GoType: "rest.Note"}
	return &model.Manifest{
		Schema: 1, App: model.AppInfo{Name: "Notes", Version: "1.0.0"},
		Endpoints: []model.Endpoint{
			{ID: "notes.get", Method: "GET", Path: "/notes/{id}", Summary: "Returns a note.", Tag: "Notes", Security: "apikey", Status: 200, Output: note,
				Responses: []model.Reply{{Status: 200, Description: "Success.", Body: note}}},
			{ID: "notes.watch", Method: "GET", Path: "/notes/events", Summary: "Sends the notes as they change.", Tag: "Notes", Security: "none", Status: 200, Stream: true, Output: note,
				Responses: []model.Reply{{Status: 200, Description: "Success.", Body: note}}},
			{ID: "notes.edit", Method: "GET", Path: "/notes/edit", Summary: "Edits notes together.", Tag: "Notes", Security: "apikey", Status: 101, Stream: true, Output: note,
				Message:   &model.TypeRef{Name: "Edit", GoType: "rest.Edit"},
				Responses: []model.Reply{{Status: 101, Description: "The WebSocket is open.", Body: note}}},
		},
		Schemas: []model.Schema{
			{Name: "Note", Type: "object", Properties: []model.Property{{Name: "text", Schema: model.Schema{Type: "string"}}}},
			{Name: "Edit", Type: "object", Properties: []model.Property{{Name: "text", Schema: model.Schema{Type: "string"}}}},
		},
	}
}

// plainManifest is streamManifest without its streams.
func plainManifest() *model.Manifest {
	m := streamManifest()
	m.Endpoints = m.Endpoints[:1]
	return m
}

// reader is a browser signed in to the docs.
type reader struct {
	h       http.Handler
	cookies []*http.Cookie
}

func asyncDocs(t *testing.T, m *model.Manifest, log *slog.Logger) http.Handler {
	t.Helper()
	h, err := New(Config{Prefix: "/_dovela", AccessKey: asyncKey, Logger: log}, m, []byte(`{"openapi":"3.1.0"}`))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// signIn opens a session with the access key, in language l.
func signIn(t *testing.T, h http.Handler, l string) *reader {
	t.Helper()
	login := httptest.NewRequest("POST", "/_dovela/login", strings.NewReader(url.Values{"key": {asyncKey}}.Encode()))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	login.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, login)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("login: %d", w.Code)
	}
	return &reader{h: h, cookies: append(w.Result().Cookies(), &http.Cookie{Name: langCookie, Value: l})}
}

func (rd *reader) do(method, path string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/_dovela"+path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	for _, c := range rd.cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	rd.h.ServeHTTP(w, r)
	return w
}

// masks are what changes from one response of a page to the next: the CSRF
// token is masked with a fresh pad each time.
var masks = regexp.MustCompile(`(name="dovela-csrf" content="|name="csrf" value=")[^"]+"`)

func unmasked(body string) string { return masks.ReplaceAllString(body, `${1}-"`) }

// The pages of the docs that have the side bar.
var shellPages = []string{"/", "/endpoints/notes.get", "/endpoints/notes.watch", "/endpoints/notes.edit", "/model", "/architecture", "/errors", "/nothing"}

// With streams, the document is served to a signed-in reader as the OpenAPI
// document is: same headers, same answers to every method, and the bytes
// that the generator gives.
func TestAsyncAPIServed(t *testing.T) {
	m := streamManifest()
	want, err := asyncapi.Generate(m)
	if err != nil {
		t.Fatal(err)
	}
	h := asyncDocs(t, m, nil)
	rd := signIn(t, h, "en")

	w := rd.do("GET", "/asyncapi.json")
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), want) {
		t.Fatalf("GET: %d\n%s", w.Code, w.Body)
	}
	for k, v := range map[string]string{
		"Content-Type": "application/json; charset=utf-8", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff",
		"Vary": "Accept-Encoding", "Content-Security-Policy": csp, "Content-Disposition": "", "Content-Encoding": "",
		"Cross-Origin-Resource-Policy": "same-origin", "X-Robots-Tag": "noindex, nofollow", "Referrer-Policy": "same-origin",
	} {
		if got := w.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if d := rd.do("GET", "/asyncapi.json?download=1"); d.Header().Get("Content-Disposition") != `attachment; filename="asyncapi.json"` || !bytes.Equal(d.Body.Bytes(), want) {
		t.Errorf("download: %d %q", d.Code, d.Header().Get("Content-Disposition"))
	}
	if d := rd.do("GET", "/asyncapi.json?download="); d.Header().Get("Content-Disposition") != "" {
		t.Error("an empty download parameter asks for a download")
	}
	z := rd.do("GET", "/asyncapi.json", "Accept-Encoding", "gzip")
	zr, err := gzip.NewReader(z.Body)
	if err != nil || z.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip: %v %v", err, z.Header())
	}
	if plain, _ := io.ReadAll(zr); !bytes.Equal(plain, want) {
		t.Error("the compressed document is another one")
	}
	if hd := rd.do("HEAD", "/asyncapi.json"); hd.Code != http.StatusOK || hd.Body.Len() != 0 {
		t.Errorf("HEAD: %d with %d bytes", hd.Code, hd.Body.Len())
	}

	// Side by side with the OpenAPI document, signed in and not: the same
	// status, the same headers and, when it is not the document, the same
	// body.
	anonymous := &reader{h: h}
	swap := strings.NewReplacer("asyncapi", "openapi", "AsyncAPI", "OpenAPI")
	for _, who := range []*reader{rd, anonymous} {
		for _, method := range []string{"GET", "HEAD", "POST", "PUT", "DELETE", "OPTIONS"} {
			for _, suffix := range []string{"", "?download=1", "/", "/x", "?lang=es", "?theme=dark"} {
				a, o := who.do(method, "/asyncapi.json"+suffix), who.do(method, "/openapi.json"+suffix)
				if a.Code != o.Code {
					t.Errorf("%s %s (signed in: %v): %d, and %d for OpenAPI", method, suffix, who == rd, a.Code, o.Code)
				}
				ah, oh := a.Header().Clone(), o.Header().Clone()
				for k, vs := range ah {
					for i := range vs {
						vs[i] = swap.Replace(vs[i])
					}
					if strings.Join(vs, "|") != strings.Join(oh[k], "|") && k != "Set-Cookie" {
						t.Errorf("%s %s (signed in: %v): header %s is %q, and %q for OpenAPI", method, suffix, who == rd, k, vs, oh[k])
					}
				}
				if len(ah) != len(oh) {
					t.Errorf("%s %s (signed in: %v): headers %v, and %v for OpenAPI", method, suffix, who == rd, ah, oh)
				}
				if a.Code != http.StatusOK && unmasked(swap.Replace(a.Body.String())) != unmasked(swap.Replace(o.Body.String())) {
					t.Errorf("%s %s (signed in: %v): the body differs from the one for OpenAPI", method, suffix, who == rd)
				}
			}
		}
	}
	// Nobody learns without a session whether the document exists.
	if a := anonymous.do("GET", "/asyncapi.json"); a.Code != http.StatusSeeOther || a.Header().Get("Location") != "/_dovela/login?next=%2Fasyncapi.json" || bytes.Contains(a.Body.Bytes(), []byte(`"3.0.0"`)) {
		t.Errorf("anonymous: %d %q", a.Code, a.Header().Get("Location"))
	}
	if a := anonymous.do("HEAD", "/asyncapi.json"); a.Code != http.StatusUnauthorized {
		t.Errorf("anonymous HEAD: %d", a.Code)
	}
}

// Without streams nothing changes: the path is the 404 of any path that the
// docs do not have, for every caller and method, and no page names the
// document.
func TestAsyncAPIWithoutStreams(t *testing.T) {
	h := asyncDocs(t, plainManifest(), nil)
	other := strings.NewReplacer("asyncapi.json", "nothing00.json")
	for _, l := range []string{"en", "es"} {
		rd := signIn(t, h, l)
		for _, who := range []*reader{rd, {h: h}} {
			for _, method := range []string{"GET", "HEAD", "POST"} {
				for _, suffix := range []string{"", "?download=1"} {
					a, n := who.do(method, "/asyncapi.json"+suffix), who.do(method, "/nothing00.json"+suffix)
					if a.Code != n.Code || unmasked(other.Replace(a.Body.String())) != unmasked(n.Body.String()) || other.Replace(a.Header().Get("Location")) != n.Header().Get("Location") {
						t.Errorf("%s %s %s (signed in: %v): %d, and %d for a path that does not exist", l, method, suffix, who == rd, a.Code, n.Code)
					}
					if len(a.Header()) != len(n.Header()) || a.Header().Get("Content-Type") != n.Header().Get("Content-Type") || a.Header().Get("Content-Disposition") != "" {
						t.Errorf("%s %s %s: headers %v, and %v for a path that does not exist", l, method, suffix, a.Header(), n.Header())
					}
				}
			}
		}
		if w := rd.do("GET", "/asyncapi.json"); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), tr(l, "nf.title")) {
			t.Errorf("%s: %d", l, w.Code)
		}
		for _, p := range append([]string{"/search.json", "/manifest.json", "/openapi.json"}, shellPages[:1]...) {
			if body := rd.do("GET", p).Body.String(); strings.Contains(strings.ToLower(body), "asyncapi") {
				t.Errorf("%s %s names the document", l, p)
			}
		}
		for _, p := range shellPages {
			if body := rd.do("GET", p).Body.String(); strings.Contains(strings.ToLower(body), "asyncapi") || !strings.Contains(body, "OpenAPI 3.1</a>") {
				t.Errorf("%s %s names the document, or lost the link to OpenAPI", l, p)
			}
		}
	}
}

// The links to the document, in both languages: one in the side bar of
// every page, after the one of OpenAPI, and a button on the overview. They
// are plain links with a text, which need no script.
func TestAsyncAPILinks(t *testing.T) {
	h := asyncDocs(t, streamManifest(), nil)
	icon := string((&page{Prefix: "/_dovela", Asset: assetVersion}).Icon("download"))
	side := `<a href="/_dovela/asyncapi.json?download=1" download>` + icon + `AsyncAPI 3.0</a>`
	for l, text := range map[string]string{"en": "Download AsyncAPI", "es": "Descargar AsyncAPI"} {
		rd := signIn(t, h, l)
		button := `<a class="btn" href="/_dovela/asyncapi.json?download=1" download>` + icon + text + `</a>`
		for _, p := range shellPages {
			body := rd.do("GET", p).Body.String()
			if strings.Count(body, side) != 1 {
				t.Errorf("%s %s: the side bar has the link %d times", l, p, strings.Count(body, side))
				continue
			}
			foot := body[strings.Index(body, `<div class="side-foot">`):]
			foot = foot[:strings.Index(foot, "</div>")]
			openAPI, asyncAPI, manifest := strings.Index(foot, "openapi.json"), strings.Index(foot, "asyncapi.json"), strings.Index(foot, "manifest.json")
			if openAPI < 0 || openAPI > asyncAPI || asyncAPI > manifest {
				t.Errorf("%s %s: the links of the side bar are out of order:\n%s", l, p, foot)
			}
			if n := strings.Count(body, button); n != 0 && p != "/" || n != 1 && p == "/" {
				t.Errorf("%s %s: the button is there %d times", l, p, n)
			}
			if n := strings.Count(body, "asyncapi.json"); p != "/" && n != 1 || p == "/" && n != 2 {
				t.Errorf("%s %s: %d links to the document", l, p, n)
			}
		}
		// The sign-in page says nothing about the document.
		if body := (&reader{h: h}).do("GET", "/login").Body.String(); strings.Contains(strings.ToLower(body), "asyncapi") {
			t.Errorf("%s: the sign-in page names the document", l)
		}
	}
}

// failing makes the generator fail in the way f does until the test ends.
func failing(t *testing.T, f func(*model.Manifest) ([]byte, error)) {
	t.Helper()
	old := generateAsyncAPI
	generateAsyncAPI = f
	t.Cleanup(func() { generateAsyncAPI = old })
}

// The document adds its two links to the pages and changes nothing else:
// without them, each page is the page of the same application whose
// document could not be built.
func TestAsyncAPIOnlyAddsLinks(t *testing.T) {
	with := asyncDocs(t, streamManifest(), nil)
	failing(t, func(*model.Manifest) ([]byte, error) { return nil, errors.New("no document") })
	without := asyncDocs(t, streamManifest(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	icon := string((&page{Prefix: "/_dovela", Asset: assetVersion}).Icon("download"))
	for _, l := range []string{"en", "es"} {
		a, b := signIn(t, with, l), signIn(t, without, l)
		links := strings.NewReplacer(
			"\n    <a href=\"/_dovela/asyncapi.json?download=1\" download>"+icon+"AsyncAPI 3.0</a>", "",
			"\n      <a class=\"btn\" href=\"/_dovela/asyncapi.json?download=1\" download>"+icon+tr(l, "ov.asyncapi")+"</a>", "",
		)
		for _, p := range shellPages {
			got, want := a.do("GET", p), b.do("GET", p)
			if got.Code != want.Code || unmasked(links.Replace(got.Body.String())) != unmasked(want.Body.String()) {
				t.Errorf("%s %s: the page differs in more than the links to the document", l, p)
			}
			if !strings.Contains(got.Body.String(), "asyncapi.json") || strings.Contains(want.Body.String(), "asyncapi") {
				t.Errorf("%s %s: the link is on the wrong page", l, p)
			}
		}
	}
}

// The document is documentation and can never stop a service: when the
// generator fails or panics, New succeeds, says so once in the log, the path
// is the 404 it was and no page links to it.
func TestAsyncAPINeverStopsNew(t *testing.T) {
	var nothing *model.Manifest
	for name, f := range map[string]func(*model.Manifest) ([]byte, error){
		"an error":            func(*model.Manifest) ([]byte, error) { return nil, errors.New("the generator failed") },
		"a panic":             func(*model.Manifest) ([]byte, error) { panic("the generator failed") },
		"a panic of an error": func(*model.Manifest) ([]byte, error) { panic(errors.New("the generator failed")) },
		"a runtime panic":     func(*model.Manifest) ([]byte, error) { return []byte(nothing.App.Name), nil },
		"bytes and an error": func(*model.Manifest) ([]byte, error) {
			return []byte(`{"asyncapi":"3.0.0"}`), errors.New("the generator failed")
		},
	} {
		failing(t, f)
		var logs bytes.Buffer
		h, err := New(Config{Prefix: "/_dovela", AccessKey: asyncKey, Logger: slog.New(slog.NewTextHandler(&logs, nil))}, streamManifest(), []byte("{}"))
		if err != nil {
			t.Fatalf("%s stopped New: %v", name, err)
		}
		const line = `level=WARN msg="dovela: the AsyncAPI document could not be built; it is not served"`
		if strings.Count(logs.String(), line) != 1 || strings.Count(logs.String(), "\n") != 1 {
			t.Errorf("%s: the log is\n%s", name, logs.String())
		}
		if name != "a runtime panic" && !strings.Contains(logs.String(), `error="the generator failed"`) {
			t.Errorf("%s: the log does not say what failed:\n%s", name, logs.String())
		}
		rd := signIn(t, h, "en")
		if w := rd.do("GET", "/asyncapi.json"); w.Code != http.StatusNotFound || !strings.Contains(w.Header().Get("Content-Type"), "text/html") || strings.Contains(w.Body.String(), "3.0.0") {
			t.Errorf("%s: the path answers %d", name, w.Code)
		}
		for _, p := range shellPages {
			if strings.Contains(strings.ToLower(rd.do("GET", p).Body.String()), "asyncapi") {
				t.Errorf("%s: %s links to a document that is not served", name, p)
			}
		}
	}

	// Without streams the generator does not run at all.
	failing(t, func(*model.Manifest) ([]byte, error) { panic("the generator ran") })
	var logs bytes.Buffer
	if _, err := New(Config{Prefix: "/_dovela", AccessKey: asyncKey, Logger: slog.New(slog.NewTextHandler(&logs, nil))}, plainManifest(), []byte("{}")); err != nil || logs.Len() != 0 {
		t.Errorf("without streams: %v, log %q", err, logs.String())
	}
}

// The document is built once: requests serve the same bytes and never run
// the generator.
func TestAsyncAPIBuiltOnce(t *testing.T) {
	calls := 0
	failing(t, func(m *model.Manifest) ([]byte, error) {
		calls++
		return asyncapi.Generate(m)
	})
	rd := signIn(t, asyncDocs(t, streamManifest(), nil), "en")
	first := rd.do("GET", "/asyncapi.json").Body.String()
	for range 20 {
		if rd.do("GET", "/asyncapi.json?download=1").Body.String() != first {
			t.Fatal("the document changed between requests")
		}
	}
	if calls != 1 {
		t.Errorf("the generator ran %d times", calls)
	}
}
