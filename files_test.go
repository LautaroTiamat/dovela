package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/sim"
)

// fileReply is what the handler of a test file endpoint answers: the status
// and headers of a dovela.Response, and the file.
type fileReply struct {
	status int
	header http.Header
	file   File
}

// fileManifest has one endpoint, files.get, that answers with files of the
// given types and documents an ETag.
func fileManifest(method string, types ...string) string {
	ts, _ := json.Marshal(types)
	return fmt.Sprintf(`{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Files", "version": "1.0.0", "module": "example.com/files"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "files.get", "method": %q, "path": "/file", "summary": "Returns a file.", "security": "none", "status": 200, "file_types": %s,
     "responses": [{"status": 200, "description": "The file.", "headers": [{"name": "ETag"}]}]}
  ]
}`, method, ts)
}

// fileApp serves files.get with reply, as generated code does: the
// handler's result goes to ServeFile with the declared types. runs counts
// the calls of the handler.
func fileApp(t *testing.T, method string, types []string, reply func(r *http.Request) fileReply, opts ...Option) (*Server, *atomic.Int64) {
	t.Helper()
	runs := &atomic.Int64{}
	routes := []Route{{ID: "files.get", Method: method, Path: "/file", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
		runs.Add(1)
		f := reply(r)
		return ServeFile(w, r, http.StatusOK, f.status, f.header, f.file, types...)
	}}}
	srv, err := New(App{Manifest: []byte(fileManifest(method, types...)), Routes: routes}, append([]Option{quiet(), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, runs
}

// serveOne answers f, for the declared types, to a request of method.
func serveOne(t *testing.T, method string, types []string, f fileReply, opts ...Option) *httptest.ResponseRecorder {
	t.Helper()
	srv, _ := fileApp(t, http.MethodGet, types, func(*http.Request) fileReply { return f }, opts...)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(method, "/file", nil))
	return w
}

const apiPolicy = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'"

// A file goes through the whole chain with the headers that Dovela builds
// from it, and the security headers of every response.
func TestServeFileHeaders(t *testing.T) {
	t.Parallel()
	for name, data := range map[string][]byte{
		"small": []byte("\ufeffid,name\n1,a\n"),
		"empty": {},
		"large": bytes.Repeat([]byte("x"), 5000),
	} {
		w := serveOne(t, http.MethodGet, []string{"text/csv"}, fileReply{file: File{Name: "piezas 2026.csv", ContentType: "text/csv; charset=utf-8", Data: data}})
		h := w.Header()
		if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), data) {
			t.Errorf("%s: %d %q", name, w.Code, w.Body)
		}
		for k, want := range map[string]string{
			"Content-Type":            "text/csv; charset=utf-8",
			"Content-Length":          fmt.Sprint(len(data)),
			"Content-Disposition":     `attachment; filename="piezas 2026.csv"`,
			"X-Content-Type-Options":  "nosniff",
			"Cache-Control":           "no-store",
			"Content-Security-Policy": apiPolicy,
			"X-Frame-Options":         "DENY",
		} {
			if got := h.Get(k); got != want {
				t.Errorf("%s: %s is %q, want %q", name, k, got, want)
			}
		}
	}
}

// Inline is honored for passive types only. Every other type is an
// attachment, sandboxed and never framed.
func TestServeFileInlineOnlyPassive(t *testing.T) {
	t.Parallel()
	for _, mt := range []string{"application/pdf", "text/plain", "text/csv", "image/png", "image/jpeg", "image/gif", "image/webp", "image/avif"} {
		w := serveOne(t, http.MethodGet, []string{mt}, fileReply{file: File{Name: "a", ContentType: mt, Data: []byte("x"), Inline: true}})
		if got := w.Header().Get("Content-Disposition"); got != `inline; filename="a"` {
			t.Errorf("%s: %q", mt, got)
		}
		if mt != "application/pdf" && w.Header().Get("Content-Security-Policy") != apiPolicy {
			t.Errorf("%s: policy %q", mt, w.Header().Get("Content-Security-Policy"))
		}
	}
	for _, mt := range []string{"text/html", "application/xhtml+xml", "image/svg+xml", "text/xml", "application/xml", "text/javascript", "application/octet-stream", "application/x-unknown"} {
		for _, inline := range []bool{true, false} {
			w := serveOne(t, http.MethodGet, []string{mt}, fileReply{file: File{Name: "a", ContentType: mt, Data: []byte("<script>1</script>"), Inline: inline}})
			h := w.Header()
			if w.Code != 200 || h.Get("Content-Disposition") != `attachment; filename="a"` ||
				h.Get("Content-Security-Policy") != activeFilePolicy || h.Get("X-Frame-Options") != "DENY" || h.Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("%s inline=%v: %d %v", mt, inline, w.Code, h)
			}
		}
	}
}

// The policy of an active type cannot be changed by the handler: the origin
// of the API never runs a script. A passive type may be framed by the front
// end if the handler says so.
func TestServeFileActiveTypeKeepsPolicy(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"Content-Security-Policy", "content-security-policy", "X-Frame-Options"} {
		w := serveOne(t, http.MethodGet, []string{"text/html"}, fileReply{header: http.Header{k: {"frame-ancestors 'self'"}}, file: File{Name: "a.html", ContentType: "text/html", Data: []byte("<p>")}})
		if w.Code != 500 || strings.Contains(w.Body.String(), "<p>") || w.Header().Get("Content-Disposition") != "" {
			t.Errorf("%s on text/html: %d %v %q", k, w.Code, w.Header(), w.Body)
		}
	}
	framed := "default-src 'none'; frame-ancestors 'self'; base-uri 'none'"
	w := serveOne(t, http.MethodGet, []string{"text/plain"}, fileReply{
		header: http.Header{"Content-Security-Policy": {framed}, "X-Frame-Options": {"SAMEORIGIN"}},
		file:   File{Name: "a.txt", ContentType: "text/plain", Data: []byte("a"), Inline: true},
	})
	if w.Code != 200 || w.Header().Get("Content-Security-Policy") != framed || w.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Errorf("text/plain framed: %d %v", w.Code, w.Header())
	}
}

// An inline PDF gets the policy that lets the viewer load it; an attachment
// keeps the API's, and a handler's own policy wins.
func TestServeFileInlinePDFPolicy(t *testing.T) {
	t.Parallel()
	pdf := func(inline bool, h http.Header) string {
		w := serveOne(t, http.MethodGet, []string{"application/pdf"}, fileReply{header: h, file: File{Name: "a.pdf", ContentType: "application/pdf", Data: []byte("%PDF"), Inline: inline}})
		return w.Header().Get("Content-Security-Policy")
	}
	if got := pdf(true, nil); got != inlinePDFPolicy {
		t.Errorf("inline: %q", got)
	}
	if got := pdf(false, nil); got != apiPolicy {
		t.Errorf("attachment: %q", got)
	}
	own := "default-src 'none'; object-src 'self'; frame-ancestors 'self'; base-uri 'none'"
	if got := pdf(true, http.Header{"Content-Security-Policy": {own}}); got != own {
		t.Errorf("the handler's: %q", got)
	}
	for _, p := range []string{inlinePDFPolicy, activeFilePolicy} {
		if !strings.Contains(p, "default-src 'none'") || !strings.Contains(p, "frame-ancestors 'none'") || strings.Contains(p, "script-src") {
			t.Errorf("policy %q relaxes scripts or framing", p)
		}
	}
}

// A content type that is not declared, or not a media type, is a bug of the
// server: 500, nothing of the file, and the cause in the log.
func TestServeFileContentTypeChecked(t *testing.T) {
	t.Parallel()
	for ct, cause := range map[string]string{
		"application/pdf":         "is not one that //dovela:file declares",
		"":                        "is not a media type",
		"csv":                     "is not one that //dovela:file declares",
		"text/csv\r\nX-Evil: 1":   "is not a media type",
		"text/csv; a=1; a=2":      "is not a media type",
		"text/csv; charset=\"a\n": "is not a media type",
	} {
		logs := &logBuffer{}
		w := serveOne(t, http.MethodGet, []string{"text/csv"}, fileReply{file: File{Name: "a.csv", ContentType: ct, Data: []byte("secret")}},
			WithLogger(slog.New(slog.NewTextHandler(logs, nil))))
		if w.Code != 500 || !strings.Contains(w.Body.String(), "internal_error") || strings.Contains(w.Body.String(), "secret") ||
			w.Header().Get("Content-Disposition") != "" || w.Header().Get("X-Evil") != "" {
			t.Errorf("%q: %d %v %q", ct, w.Code, w.Header(), w.Body)
		}
		if !strings.Contains(logs.String(), cause) {
			t.Errorf("%q: the log lacks %q:\n%s", ct, cause, logs)
		}
	}
	w := serveOne(t, http.MethodGet, []string{"text/csv"}, fileReply{file: File{ContentType: "TEXT/CSV; Charset=UTF-8", Data: []byte("a")}})
	if w.Code != 200 || w.Header().Get("Content-Type") != "text/csv; charset=UTF-8" || w.Header().Get("Content-Disposition") != "attachment" {
		t.Errorf("case: %d %v", w.Code, w.Header())
	}
	// A parameter value with a line break is encoded, never sent as it is.
	w = serveOne(t, http.MethodGet, []string{"text/csv"}, fileReply{file: File{ContentType: "text/csv; charset*=utf-8''a%0D%0AX-Evil%3A%201", Data: []byte("a")}})
	if ct := w.Header().Get("Content-Type"); w.Code != 200 || strings.ContainsAny(ct, "\r\n") || w.Header().Get("X-Evil") != "" {
		t.Errorf("encoded parameter: %d %q", w.Code, ct)
	}
}

// The handler cannot set the headers that Dovela builds from the File; the
// others it sets are kept, X-Content-Type-Options excepted.
func TestServeFileOwnedHeaders(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"Content-Type", "content-length", "Content-Disposition"} {
		w := serveOne(t, http.MethodGet, []string{"text/csv"}, fileReply{header: http.Header{k: {"x"}}, file: File{ContentType: "text/csv", Data: []byte("a")}})
		if w.Code != 500 {
			t.Errorf("%s: %d", k, w.Code)
		}
	}
	w := serveOne(t, http.MethodGet, []string{"text/csv"}, fileReply{
		header: http.Header{"X-Content-Type-Options": {"off"}, "Cache-Control": {"private, no-cache"}, "Etag": {`"v1"`}, "Vary": {"Accept-Language"}},
		file:   File{ContentType: "text/csv", Data: []byte("a")},
	})
	h := w.Header()
	if w.Code != 200 || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "private, no-cache" || h.Get("Etag") != `"v1"` ||
		!strings.Contains(strings.Join(h.Values("Vary"), ","), "Accept-Language") {
		t.Errorf("%d %v", w.Code, h)
	}
}

// HTTP_MAX_FILE_BYTES caps the file; without a server, the default applies.
func TestServeFileLimit(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]int{10: 200, 11: 500} {
		logs := &logBuffer{}
		w := serveOne(t, http.MethodGet, []string{"text/plain"}, fileReply{file: File{Name: "big.txt", ContentType: "text/plain", Data: bytes.Repeat([]byte("x"), n)}},
			withMaxFileBytes(10), WithLogger(slog.New(slog.NewTextHandler(logs, nil))))
		if w.Code != want {
			t.Errorf("%d bytes: %d", n, w.Code)
		}
		if want == 500 && !strings.Contains(logs.String(), `the file \"big.txt\" has 11 bytes, over HTTP_MAX_FILE_BYTES (10)`) {
			t.Errorf("log: %s", logs)
		}
	}
	direct := func(n int) error {
		return ServeFile(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), 200, 0, nil,
			File{ContentType: "text/plain", Data: make([]byte, n)}, "text/plain")
	}
	if err := direct(defaultMaxFileBytes); err != nil {
		t.Errorf("16 MiB: %v", err)
	}
	if err := direct(defaultMaxFileBytes + 1); err == nil || !strings.Contains(err.Error(), "HTTP_MAX_FILE_BYTES (16777216)") {
		t.Errorf("over 16 MiB: %v", err)
	}
	s := defaultSettings()
	withMaxFileBytes(0)(&s)
	if len(s.errs) != 1 {
		t.Errorf("0 is refused: %v", s.errs)
	}
}

// HEAD gets the headers of the file, its length included, without the body.
func TestServeFileHEAD(t *testing.T) {
	t.Parallel()
	w := serveOne(t, http.MethodHead, []string{"text/csv"}, fileReply{file: File{Name: "a.csv", ContentType: "text/csv", Data: []byte("1,2\n")}})
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "4" || w.Header().Get("Content-Disposition") == "" {
		t.Errorf("%d %v %q", w.Code, w.Header(), w.Body)
	}
}

// A GET that tags its file answers 304 to a client that has it, without the
// headers that describe the body.
func TestServeFileNotModified(t *testing.T) {
	t.Parallel()
	srv, _ := fileApp(t, http.MethodGet, []string{"text/csv"}, func(*http.Request) fileReply {
		return fileReply{header: http.Header{"Etag": {`"v1"`}, "Cache-Control": {"private, no-cache"}}, file: File{Name: "a.csv", ContentType: "text/csv", Data: []byte("a")}}
	})
	for inm, want := range map[string]int{`"v1"`: 304, `W/"v1"`: 304, `"v2"`: 200} {
		r := httptest.NewRequest("GET", "/file", nil)
		r.Header.Set("If-None-Match", inm)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		h := w.Header()
		switch {
		case w.Code != want:
			t.Errorf("%s: %d", inm, w.Code)
		case want == 304 && (w.Body.Len() != 0 || h.Get("Content-Type") != "" || h.Get("Content-Length") != "" || h.Get("Content-Disposition") != "" || h.Get("Etag") != `"v1"`):
			t.Errorf("%s: %v %q", inm, h, w.Body)
		case want == 200 && (w.Body.String() != "a" || h.Get("Content-Disposition") == ""):
			t.Errorf("%s: %v %q", inm, h, w.Body)
		}
	}
}

// Status 204, 205 and 304, and a redirect with the zero File, have no body: a
// 303 to object storage works. A redirect with a file sends the file.
func TestServeFileEmptyResponses(t *testing.T) {
	t.Parallel()
	loc := http.Header{"Location": {"https://storage.example/a.pdf"}}
	for name, c := range map[string]struct {
		reply  fileReply
		status int
		body   string
	}{
		"303":           {fileReply{status: 303, header: loc}, 303, ""},
		"204":           {fileReply{status: 204, file: File{ContentType: "text/csv", Data: []byte("a")}}, 204, ""},
		"303 with file": {fileReply{status: 303, header: loc, file: File{ContentType: "text/csv", Data: []byte("a")}}, 303, "a"},
		"201":           {fileReply{status: 201, file: File{ContentType: "text/csv", Data: []byte("b")}}, 201, "b"},
		"101":           {fileReply{status: 101}, 500, ""},
	} {
		w := serveOne(t, http.MethodGet, []string{"text/csv"}, c.reply)
		if w.Code != c.status || (c.status != 500 && w.Body.String() != c.body) {
			t.Errorf("%s: %d %q", name, w.Code, w.Body)
		}
		if c.status == 303 && w.Header().Get("Location") != loc.Get("Location") {
			t.Errorf("%s: %v", name, w.Header())
		}
		if c.body == "" && w.Header().Get("Content-Disposition") != "" {
			t.Errorf("%s: %v", name, w.Header())
		}
	}
}

// failingWriter fails every write, as a connection that the client closed.
type failingWriter struct{ *httptest.ResponseRecorder }

func (f failingWriter) Write([]byte) (int, error) { return 0, errors.New("connection reset") }

// A write that fails is not an error of the handler: the client went away,
// and the access log has the bytes written, below ERROR.
func TestServeFileWriteError(t *testing.T) {
	t.Parallel()
	w := failingWriter{httptest.NewRecorder()}
	if err := ServeFile(w, httptest.NewRequest("GET", "/", nil), 200, 0, nil, File{ContentType: "text/csv", Data: []byte("a")}, "text/csv"); err != nil {
		t.Errorf("ServeFile: %v", err)
	}
	if w.Code != 200 {
		t.Errorf("status %d", w.Code)
	}

	logs := &logBuffer{}
	srv, _ := fileApp(t, http.MethodGet, []string{"text/csv"}, func(*http.Request) fileReply {
		return fileReply{file: File{ContentType: "text/csv", Data: []byte("a,b\n")}}
	}, WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	w = failingWriter{httptest.NewRecorder()}
	srv.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/file", nil))
	out := logs.String()
	if w.Code != 200 || !strings.Contains(out, `"msg":"request"`) || !strings.Contains(out, `"status":200`) {
		t.Errorf("access log of a failed write: %d\n%s", w.Code, out)
	}
	if strings.Contains(out, `"level":"ERROR"`) {
		t.Errorf("a client that went away is logged as an error:\n%s", out)
	}
}

// The room that the body of a request holds counts toward its file: a POST
// that read a body answers a file as large as the whole budget, and all the
// room comes back.
func TestServeFileCountsBodyRoom(t *testing.T) {
	t.Parallel()
	const budget = 64 << 10
	srv, runs := fileApp(t, http.MethodPost, []string{"text/csv"}, func(r *http.Request) fileReply {
		if _, err := io.ReadAll(r.Body); err != nil {
			t.Errorf("body: %v", err)
		}
		return fileReply{file: File{ContentType: "text/csv", Data: bytes.Repeat([]byte("x"), budget)}}
	}, withMemory(memoryConfig{bodyMemory: budget}))
	srv.settings.queueTimeout = 5 * time.Second
	for _, body := range []string{`{"a":1}`, strings.Repeat("y", budget-100), ""} {
		start := time.Now()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/file", rd))
		if w.Code != 200 || w.Body.Len() != budget || time.Since(start) > 2*time.Second {
			t.Errorf("body of %d bytes: %d after %v: %.80s", len(body), w.Code, time.Since(start), w.Body)
		}
		if srv.bodies.take(context.Background(), budget, 0) != nil {
			t.Fatalf("body of %d bytes: the room was not given back", len(body))
		}
		srv.bodies.give(budget)
	}
	if runs.Load() != 3 {
		t.Errorf("runs %d", runs.Load())
	}
}

// The docs console runs a file endpoint, simulated or sent, and shows what
// the file is, never its bytes.
func TestDocsRunFileEndpoint(t *testing.T) {
	t.Parallel()
	manifest := strings.Replace(fileManifest(http.MethodGet, "text/html"), `"status": 200,`, `"simulable": true, "status": 200,`, 1)
	manifest = strings.Replace(manifest, `"endpoints":`, `"simulation": {"safe": true}, "endpoints":`, 1)
	routes := []Route{{ID: "files.get", Method: http.MethodGet, Path: "/file", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
		return ServeFile(w, r, http.StatusOK, 0, nil, File{Name: "résumé.html", ContentType: "text/html", Data: []byte("<script>alert(1)</script>")}, "text/html")
	}}}
	srv, err := New(App{Manifest: []byte(manifest), Routes: routes}, quiet(), withRateLimit(0, 0), WithSimulator(&rollbackSim{}))
	if err != nil {
		t.Fatal(err)
	}
	simulate := srv.simulationFunc()
	if simulate == nil {
		t.Fatal("no simulation")
	}
	simulated, err := simulate(context.Background(), "files.get", sim.Request{})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := srv.sendFunc()(httptest.NewRequest("POST", "/_dovela/send", nil), "files.get", sim.Request{})
	if err != nil {
		t.Fatal(err)
	}
	for name, res := range map[string]*sim.Result{"simulated": simulated, "sent": sent} {
		f := res.File
		if res.Status != 200 || f == nil || f.Name != "résumé.html" || f.ContentType != "text/html" || f.Size != 25 || f.Disposition != "attachment" {
			t.Errorf("%s: %d %+v", name, res.Status, f)
		}
		if len(res.Body) != 0 || res.BodyJSON != "" || res.BodyText != "" {
			t.Errorf("%s: the bytes were kept: %+v", name, res)
		}
	}
}

// A stored file is replayed with its type, name and policy; a file over the
// 1 MiB that idempotency stores is sent, and a retry runs the handler again.
func TestServeFileIdempotentReplay(t *testing.T) {
	t.Parallel()
	big := false
	srv, runs := fileApp(t, http.MethodPost, []string{"text/html", "text/csv"}, func(*http.Request) fileReply {
		if big {
			return fileReply{file: File{Name: "big.csv", ContentType: "text/csv", Data: bytes.Repeat([]byte("x"), 1<<20+1)}}
		}
		return fileReply{status: 201, file: File{Name: "report.html", ContentType: "text/html", Data: []byte("<p>report</p>")}}
	}, WithIdempotency(nil, 0))
	post := func(key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/file", nil)
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}
	first, again := post("k1"), post("k1")
	for _, k := range []string{"Content-Type", "Content-Disposition", "Content-Security-Policy", "X-Frame-Options"} {
		if first.Header().Get(k) == "" || again.Header().Get(k) != first.Header().Get(k) {
			t.Errorf("%s: %q, replayed %q", k, first.Header().Get(k), again.Header().Get(k))
		}
	}
	if again.Code != 201 || again.Body.String() != "<p>report</p>" || again.Header().Get("Idempotent-Replayed") != "true" || runs.Load() != 1 {
		t.Errorf("replay: %d %v %q, runs %d", again.Code, again.Header(), again.Body, runs.Load())
	}
	big = true
	if w := post("k2"); w.Code != 200 || w.Body.Len() != 1<<20+1 {
		t.Errorf("big: %d %d", w.Code, w.Body.Len())
	}
	if w := post("k2"); w.Header().Get("Idempotent-Replayed") != "" || runs.Load() != 3 {
		t.Errorf("a big file is not stored: %v, runs %d", w.Header(), runs.Load())
	}
}

// Invoke refuses an operation that answers with a file before anything runs.
func TestInvokeFileOperation(t *testing.T) {
	t.Parallel()
	srv, runs := fileApp(t, http.MethodGet, []string{"text/csv"}, func(*http.Request) fileReply {
		return fileReply{file: File{ContentType: "text/csv", Data: []byte("a")}}
	})
	res, err := srv.Invoke(context.Background(), Call{Operation: "files.get"})
	if !errors.Is(err, ErrFileOperation) || res != nil || runs.Load() != 0 {
		t.Errorf("Invoke: %v %v, runs %d", res, err, runs.Load())
	}
}

// Operations describe the file of an operation by its media types, without
// an output schema.
func TestOperationsFileTypes(t *testing.T) {
	t.Parallel()
	srv, _ := fileApp(t, http.MethodGet, []string{"text/csv", "application/pdf"}, func(*http.Request) fileReply { return fileReply{} })
	op, ok := srv.Operation("files.get")
	if !ok || strings.Join(op.FileTypes, " ") != "text/csv application/pdf" || op.Output != nil {
		t.Errorf("%+v", op)
	}
}

// A front end on another origin reads the name of a file: CORS exposes
// Content-Disposition when an endpoint answers with files.
func TestCORSExposesContentDisposition(t *testing.T) {
	t.Parallel()
	expose := func(srv *Server) string {
		r := httptest.NewRequest("GET", "/file", nil)
		r.Header.Set("Origin", "https://app.example")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w.Header().Get("Access-Control-Expose-Headers")
	}
	srv, _ := fileApp(t, http.MethodGet, []string{"text/csv"}, func(*http.Request) fileReply {
		return fileReply{file: File{ContentType: "text/csv"}}
	}, withCORS("https://app.example"))
	if got := expose(srv); !strings.Contains(got, "Content-Disposition") {
		t.Errorf("with files: %q", got)
	}
	if got := corsExposeHeaders(nil); strings.Contains(got, "Content-Disposition") {
		t.Errorf("without files: %q", got)
	}
}

// Files take room in the memory budget of bodies while they are written:
// with no room, the client gets 503 overloaded and the room comes back.
func TestServeFileMemoryBudget(t *testing.T) {
	t.Parallel()
	srv, _ := fileApp(t, http.MethodGet, []string{"text/csv"}, func(*http.Request) fileReply {
		return fileReply{file: File{ContentType: "text/csv", Data: bytes.Repeat([]byte("x"), 200)}}
	}, withMemory(memoryConfig{bodyMemory: 100}))
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/file", nil))
		return w
	}
	// Larger than the budget: it waits for all of it, and gives it back.
	if w := get(); w.Code != 200 || w.Body.Len() != 200 {
		t.Fatalf("file over the budget: %d", w.Code)
	}
	if srv.bodies.take(context.Background(), 100, 0) != nil {
		t.Fatal("the room of the file was not given back")
	}
	w := get()
	if w.Code != 503 || !strings.Contains(w.Body.String(), "overloaded") || w.Header().Get("Content-Disposition") != "" {
		t.Errorf("no room: %d %v %q", w.Code, w.Header(), w.Body)
	}
	srv.bodies.give(100)
	if w := get(); w.Code != 200 {
		t.Errorf("room again: %d", w.Code)
	}
	if srv.bodies.take(context.Background(), 100, 0) != nil {
		t.Fatal("the room of the file was not given back")
	}
	head := httptest.NewRecorder()
	srv.Handler().ServeHTTP(head, httptest.NewRequest("HEAD", "/file", nil))
	srv.bodies.give(100)
	if head.Code != 200 {
		t.Errorf("HEAD writes no bytes, so it needs no room: %d", head.Code)
	}
}

// A file limit over an eighth of the memory is a warning at startup, for an
// application with file endpoints.
func TestFileMemoryWarning(t *testing.T) {
	t.Parallel()
	logs := &logBuffer{}
	fileApp(t, http.MethodGet, []string{"text/csv"}, func(*http.Request) fileReply { return fileReply{} },
		WithLogger(slog.New(slog.NewTextHandler(logs, nil))), withMemory(memoryConfig{guard: true, limit: 64 << 20}))
	if !strings.Contains(logs.String(), "HTTP_MAX_FILE_BYTES is over an eighth of the memory limit") {
		t.Errorf("no warning:\n%s", logs)
	}
	logs = &logBuffer{}
	fileApp(t, http.MethodGet, []string{"text/csv"}, func(*http.Request) fileReply { return fileReply{} },
		WithLogger(slog.New(slog.NewTextHandler(logs, nil))), withMemory(memoryConfig{guard: true, limit: 256 << 20}))
	if strings.Contains(logs.String(), "HTTP_MAX_FILE_BYTES") {
		t.Errorf("a warning with room:\n%s", logs)
	}
}

// HTTP_MAX_FILE_BYTES is 16 MiB by default, at least 1, and Settings built
// by hand before the field existed keep the default.
func TestSettingsMaxFileBytes(t *testing.T) {
	if got := DefaultSettings().HTTP.MaxFileBytes; got != 16<<20 {
		t.Errorf("default %d", got)
	}
	t.Setenv("HTTP_MAX_FILE_BYTES", "0")
	if _, err := LoadSettings(); err == nil || !strings.Contains(err.Error(), "HTTP_MAX_FILE_BYTES") {
		t.Errorf("0: %v", err)
	}
	t.Setenv("HTTP_MAX_FILE_BYTES", "1024")
	s, err := LoadSettings()
	if err != nil || s.HTTP.MaxFileBytes != 1024 {
		t.Fatalf("1024: %d %v", s.HTTP.MaxFileBytes, err)
	}
	st := defaultSettings()
	for _, o := range s.Options() {
		o(&st)
	}
	if st.maxFileBytes != 1024 {
		t.Errorf("option: %d", st.maxFileBytes)
	}
	hand := DefaultSettings()
	hand.HTTP.MaxFileBytes = 0
	st = defaultSettings()
	for _, o := range hand.Options() {
		o(&st)
	}
	if st.maxFileBytes != defaultMaxFileBytes || len(st.errs) != 0 {
		t.Errorf("by hand: %d %v", st.maxFileBytes, st.errs)
	}
}
