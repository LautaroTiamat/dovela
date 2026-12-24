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
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/rt"
)

// uploadManifest has one endpoint, files.upload, that takes a file of the
// given types as its body.
func uploadManifest(types ...string) string {
	ts, _ := json.Marshal(types)
	return fmt.Sprintf(`{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Uploads", "version": "1.0.0", "module": "example.com/uploads"},
  "security": {"api_key_header": "X-API-Key"},
  "simulation": {"safe": true},
  "endpoints": [
    {"id": "files.upload", "method": "POST", "path": "/upload", "summary": "Takes a file.", "security": "none", "status": 200, "simulable": true, "upload_types": %s,
     "responses": [{"status": 200, "description": "The file."}]}
  ]
}`, ts)
}

// uploaded is what the handler of uploadApp answers: what it got.
type uploaded struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Data string `json:"data"`
}

// uploadApp serves files.upload as generated code does: ReadUpload with the
// declared types, then the handler, which answers what it got. runs counts
// the calls of the handler.
func uploadApp(t *testing.T, types []string, opts ...Option) (*Server, *atomic.Int64) {
	t.Helper()
	runs := &atomic.Int64{}
	routes := []Route{{ID: "files.upload", Method: http.MethodPost, Path: "/upload", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
		var in struct{ File Upload }
		if err := ReadUpload(r, &in.File, types...); err != nil {
			return err
		}
		runs.Add(1)
		return rt.WriteJSON(w, http.StatusOK, uploaded{Name: in.File.Name, Type: in.File.ContentType, Data: string(in.File.Data)})
	}}}
	srv, err := New(App{Manifest: []byte(uploadManifest(types...)), Routes: routes}, append([]Option{quiet(), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv, runs
}

// upload sends body to h with the headers given (name, value, ...).
func upload(h http.Handler, body string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func uploadedOf(t *testing.T, w *httptest.ResponseRecorder) uploaded {
	t.Helper()
	var u uploaded
	if err := json.Unmarshal(w.Body.Bytes(), &u); err != nil {
		t.Fatalf("not what the handler got: %d %q", w.Code, w.Body)
	}
	return u
}

// The handler gets the bytes, the type as the client sent it (normalized)
// and a name reduced to its last element, without control characters. A
// missing or unreadable name is empty.
func TestReadUpload(t *testing.T) {
	t.Parallel()
	srv, _ := uploadApp(t, []string{"text/csv", "application/pdf"})
	h := srv.Handler()
	cases := []struct {
		name, ct, cd string
		want         uploaded
	}{
		{"plain", "text/csv", `attachment; filename="books.csv"`, uploaded{Name: "books.csv", Type: "text/csv"}},
		{"case and charset", "Text/CSV;Charset=UTF-8", "", uploaded{Type: "text/csv; charset=UTF-8"}},
		{"second type", "application/pdf", `inline; filename=report.pdf`, uploaded{Name: "report.pdf", Type: "application/pdf"}},
		{"path", "text/csv", `attachment; filename="../../etc/passwd"`, uploaded{Name: "passwd", Type: "text/csv"}},
		{"windows path", "text/csv", `attachment; filename="C:\\Users\\a\\b.csv"`, uploaded{Name: "b.csv", Type: "text/csv"}},
		{"dots only", "text/csv", `attachment; filename=".."`, uploaded{Type: "text/csv"}},
		{"utf-8", "text/csv", `attachment; filename*=UTF-8''r%C3%A9sum%C3%A9%0A.csv`, uploaded{Name: "résumé_.csv", Type: "text/csv"}},
		{"reserved", "text/csv", `attachment; filename="a<b>:c.csv"`, uploaded{Name: "a_b__c.csv", Type: "text/csv"}},
		{"malformed disposition", "text/csv", `attachment; filename="open`, uploaded{Type: "text/csv"}},
	}
	for _, c := range cases {
		w := upload(h, "id,title\n1,Dune\n", "Content-Type", c.ct, "Content-Disposition", c.cd)
		c.want.Data = "id,title\n1,Dune\n"
		if got := uploadedOf(t, w); w.Code != 200 || got != c.want {
			t.Errorf("%s: %d %+v, want %+v", c.name, w.Code, got, c.want)
		}
	}
	two := upload(h, "x", "Content-Type", "text/csv", "Content-Disposition", `attachment; filename="a.csv"`, "Content-Disposition", `attachment; filename="b.csv"`)
	if got := uploadedOf(t, two); got.Name != "" {
		t.Errorf("two names: %+v", got)
	}
}

// A type that the endpoint does not declare is refused with 415
// unsupported_upload_type, which names the accepted types in the problem and
// in Accept, before the body is read or the handler runs. JSON keeps its own
// code, unsupported_media_type, with 400.
func TestReadUploadRefusesTypes(t *testing.T) {
	t.Parallel()
	srv, runs := uploadApp(t, []string{"text/csv", "application/pdf"})
	h := srv.Handler()
	for name, header := range map[string][]string{
		"none":      nil,
		"other":     {"Content-Type", "text/html"},
		"json":      {"Content-Type", "application/json"},
		"malformed": {"Content-Type", "text/csv; charset"},
		"twice":     {"Content-Type", "text/csv", "Content-Type", "text/html"},
		"wildcard":  {"Content-Type", "text/*"},
		"form":      {"Content-Type", "multipart/form-data; boundary=x"},
	} {
		w := upload(h, "<script>", header...)
		p := problemOf(t, w)
		if w.Code != http.StatusUnsupportedMediaType || p.Code != "unsupported_upload_type" || p.Status != 415 ||
			!strings.Contains(p.Detail, "(text/csv, application/pdf)") || w.Header().Get("Accept") != "text/csv, application/pdf" {
			t.Errorf("%s: %d %+v %v", name, w.Code, p, w.Header())
		}
	}
	if runs.Load() != 0 {
		t.Errorf("the handler ran %d times", runs.Load())
	}
	es, _ := uploadApp(t, []string{"text/csv"}, withLanguage("es"))
	if p := problemOf(t, upload(es.Handler(), "x", "Content-Type", "text/html")); !strings.HasPrefix(p.Detail, "El cuerpo de la solicitud debe ser un archivo") {
		t.Errorf("Spanish: %q", p.Detail)
	}
	if rt.ErrUnsupportedMediaType.Code() != "unsupported_media_type" || errUnsupportedUpload.status != 415 {
		t.Error("the codes of the two refusals changed")
	}
}

// An empty body is body_required; a body over HTTP_MAX_BODY_BYTES is
// body_too_large, and closes the connection.
func TestReadUploadSize(t *testing.T) {
	t.Parallel()
	srv, runs := uploadApp(t, []string{"text/csv"}, withMaxBodyBytes(100))
	h := srv.Handler()
	if w := upload(h, "", "Content-Type", "text/csv"); w.Code != 400 || problemOf(t, w).Code != "body_required" {
		t.Errorf("empty: %d %s", w.Code, w.Body)
	}
	w := upload(h, strings.Repeat("x", 101), "Content-Type", "text/csv")
	if w.Code != http.StatusRequestEntityTooLarge || problemOf(t, w).Code != "body_too_large" || w.Header().Get("Connection") != "close" {
		t.Errorf("too large: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := upload(h, strings.Repeat("x", 100), "Content-Type", "text/csv"); w.Code != 200 || len(uploadedOf(t, w).Data) != 100 {
		t.Errorf("at the limit: %d", w.Code)
	}
	if runs.Load() != 1 {
		t.Errorf("runs %d", runs.Load())
	}
}

// failingBody fails with err after sending some bytes.
type failingBody struct {
	sent bool
	err  error
}

func (b *failingBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, "id,title\n"), nil
	}
	return 0, b.err
}

func (b *failingBody) Close() error { return nil }

// A body that cannot be read to its end never reaches the handler: a body
// too slow is body_timeout, a body cut short is invalid_input.
func TestReadUploadBrokenBody(t *testing.T) {
	t.Parallel()
	srv, runs := uploadApp(t, []string{"text/csv"})
	for err, code := range map[error]string{os.ErrDeadlineExceeded: "body_timeout", io.ErrUnexpectedEOF: "invalid_input"} {
		r := httptest.NewRequest(http.MethodPost, "/upload", nil)
		r.Body, r.ContentLength = &failingBody{err: err}, 100
		r.Header.Set("Content-Type", "text/csv")
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if p := problemOf(t, w); w.Code != 400 || p.Code != code {
			t.Errorf("%v: %d %+v", err, w.Code, p)
		}
	}
	if runs.Load() != 0 {
		t.Errorf("the handler got part of a file %d times", runs.Load())
	}
}

// The upload waits for room in the memory budget of bodies: a client that
// leaves while it waits is a closed request (499), not counted as refused;
// with no room in time, 503 overloaded, counted. The room of an upload is
// held while its handler runs, and given back after.
func TestReadUploadMemory(t *testing.T) {
	events := make(chan RequestEvent, 4)
	srv, runs := uploadApp(t, []string{"text/csv"}, withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 5*time.Second), observed(events))
	if err := srv.bodies.take(context.Background(), 1<<20, 0); err != nil {
		t.Fatal(err)
	}
	refused := Memory().Refused
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	r := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader("id\n1\n")).WithContext(ctx)
	r.Header.Set("Content-Type", "text/csv")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	if e := <-events; e.Status != 499 || e.Code != "client_closed_request" || w.Body.Len() != 0 {
		t.Errorf("client gone: %+v %q", e, w.Body)
	}
	if Memory().Refused != refused || runs.Load() != 0 {
		t.Errorf("a client that left counted as refused for memory, or ran: %d", runs.Load())
	}
	srv.bodies.give(1 << 20)

	srv, _ = uploadApp(t, []string{"text/csv"}, withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 20*time.Millisecond))
	if err := srv.bodies.take(context.Background(), 1<<20, 0); err != nil {
		t.Fatal(err)
	}
	w = upload(srv.Handler(), "id\n1\n", "Content-Type", "text/csv")
	if w.Code != 503 || problemOf(t, w).Code != "overloaded" || w.Header().Get("Retry-After") == "" || Memory().Refused != refused+1 {
		t.Errorf("no room: %d %q refused %d", w.Code, w.Body, Memory().Refused-refused)
	}
	srv.bodies.give(1 << 20)
	if w := upload(srv.Handler(), strings.Repeat("x", 40<<10), "Content-Type", "text/csv"); w.Code != 200 {
		t.Errorf("room again: %d", w.Code)
	}
	if srv.bodies.used != 0 {
		t.Errorf("room left taken after the request: %d", srv.bodies.used)
	}
}

// An upload is idempotent like a JSON body, and its fingerprint holds the
// media type and the name: the same bytes sent as another type or under
// another name with the same key are another request (422). A type that the
// endpoint refuses is refused before the key is claimed.
func TestReadUploadIdempotency(t *testing.T) {
	t.Parallel()
	srv, runs := uploadApp(t, []string{"text/csv", "text/plain"}, WithIdempotency(nil, 0))
	h := srv.Handler()
	send := func(ct, name string) *httptest.ResponseRecorder {
		return upload(h, "id\n1\n", "Idempotency-Key", "k1", "Content-Type", ct, "Content-Disposition", `attachment; filename="`+name+`"`)
	}
	if w := upload(h, "id\n1\n", "Idempotency-Key", "k1", "Content-Type", "text/html"); w.Code != 415 {
		t.Fatalf("refused type: %d", w.Code)
	}
	first := send("text/csv", "a.csv")
	again := send("text/csv", "a.csv")
	if first.Code != 200 || again.Code != 200 || again.Header().Get("Idempotent-Replayed") != "true" || runs.Load() != 1 {
		t.Errorf("replay: %d %d %v, runs %d", first.Code, again.Code, again.Header(), runs.Load())
	}
	for _, w := range []*httptest.ResponseRecorder{send("text/plain", "a.csv"), send("text/csv", "b.csv"), send("text/csv; charset=utf-8", "a.csv")} {
		if w.Code != 422 || problemOf(t, w).Code != "idempotency_key_reused" {
			t.Errorf("another upload with the same key: %d %s", w.Code, w.Body)
		}
	}
	if runs.Load() != 1 {
		t.Errorf("runs %d", runs.Load())
	}
	// The fingerprints of JSON requests do not change.
	r := httptest.NewRequest(http.MethodPost, "/notes?a=1", nil)
	if requestFingerprint(r, []byte(`{}`)) == uploadFingerprint(r, []byte(`{}`), "") {
		t.Error("an upload has the fingerprint of a JSON request")
	}
	if a, b := uploadFingerprint(r, []byte("ab"), "c"), uploadFingerprint(r, []byte("b"), "ca"); a == b {
		t.Error("two uploads share a fingerprint")
	}
}

// An empty upload is refused before its Idempotency-Key is claimed: the retry
// with the file and the same key runs the handler.
func TestEmptyUploadKeepsIdempotencyKey(t *testing.T) {
	t.Parallel()
	srv, runs := uploadApp(t, []string{"text/csv"}, WithIdempotency(nil, 0))
	h := srv.Handler()
	if w := upload(h, "", "Idempotency-Key", "k1", "Content-Type", "text/csv"); w.Code != 400 || problemOf(t, w).Code != "body_required" {
		t.Fatalf("empty upload: %d %s", w.Code, w.Body)
	}
	if w := upload(h, "id\n1\n", "Idempotency-Key", "k1", "Content-Type", "text/csv"); w.Code != 200 || uploadedOf(t, w).Data != "id\n1\n" {
		t.Errorf("retry with the file: %d %s", w.Code, w.Body)
	}
	if runs.Load() != 1 {
		t.Errorf("runs %d", runs.Load())
	}
}

// An endpoint whose manifest lists no upload types ("upload_types": [])
// takes JSON: a request with an Idempotency-Key is not refused as an upload.
func TestIdempotencyEmptyUploadTypes(t *testing.T) {
	t.Parallel()
	routes := []Route{{ID: "files.upload", Method: http.MethodPost, Path: "/upload", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
		var in map[string]any
		if err := rt.DecodeJSON(r, &in); err != nil {
			return err
		}
		return rt.WriteJSON(w, http.StatusOK, in)
	}}}
	srv, err := New(App{Manifest: []byte(uploadManifest([]string{}...)), Routes: routes}, quiet(), withRateLimit(0, 0), WithIdempotency(nil, 0))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	for _, replayed := range []string{"", "true"} {
		w := upload(h, `{"a":1}`, "Idempotency-Key", "k1", "Content-Type", "application/json")
		if w.Code != 200 || w.Header().Get("Idempotent-Replayed") != replayed {
			t.Errorf("JSON request: %d %v %s", w.Code, w.Header(), w.Body)
		}
	}
}

// Invoke refuses an upload before anything runs, and Operations describe it
// by its types, without a JSON body.
func TestInvokeUploadOperation(t *testing.T) {
	t.Parallel()
	srv, runs := uploadApp(t, []string{"text/csv", "application/pdf"})
	res, err := srv.Invoke(context.Background(), Call{Operation: "files.upload", Body: []byte("id\n1\n"), Header: http.Header{"Content-Type": {"text/csv"}}})
	if !errors.Is(err, ErrUploadOperation) || res != nil || runs.Load() != 0 {
		t.Errorf("Invoke: %v %v, runs %d", res, err, runs.Load())
	}
	op, ok := srv.Operation("files.upload")
	if !ok || strings.Join(op.UploadTypes, " ") != "text/csv application/pdf" || op.Body != nil {
		t.Errorf("%+v", op)
	}
}

// A front end on another origin names the file it uploads: CORS allows
// Content-Disposition when an endpoint takes uploads, and only then.
func TestCORSAllowsContentDisposition(t *testing.T) {
	t.Parallel()
	srv, _ := uploadApp(t, []string{"text/csv"})
	if !strings.Contains(srv.corsHeaders, "Content-Disposition") {
		t.Errorf("allowed headers: %s", srv.corsHeaders)
	}
	other, _ := fileApp(t, http.MethodGet, []string{"text/csv"}, func(*http.Request) fileReply { return fileReply{} })
	if strings.Contains(other.corsHeaders, "Content-Disposition") {
		t.Errorf("allowed without uploads: %s", other.corsHeaders)
	}
}

// A 415 lists the accepted types in Accept, which a front end on another
// origin may read when an endpoint takes uploads.
func TestCORSExposesAccept(t *testing.T) {
	t.Parallel()
	srv, _ := uploadApp(t, []string{"text/csv"})
	if !slices.Contains(strings.Split(srv.corsExpose, ", "), "Accept") {
		t.Errorf("exposed headers: %s", srv.corsExpose)
	}
	other, _ := fileApp(t, http.MethodGet, []string{"text/csv"}, func(*http.Request) fileReply { return fileReply{} })
	if slices.Contains(strings.Split(other.corsExpose, ", "), "Accept") {
		t.Errorf("exposed without uploads: %s", other.corsExpose)
	}
}

// The docs send and simulate a file: the handler gets its bytes, its type
// and its name, as over HTTP.
func TestDocsRunUpload(t *testing.T) {
	t.Parallel()
	srv, _ := uploadApp(t, []string{"text/csv"}, WithSimulator(&rollbackSim{}))
	req := sim.Request{Upload: &sim.Upload{Name: "dir/résumé.csv", ContentType: "text/csv; charset=utf-8", Data: []byte("id\n1\n")}}
	simulated, err := srv.simulationFunc()(context.Background(), "files.upload", req)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := srv.sendFunc()(httptest.NewRequest("POST", "/_dovela/send", nil), "files.upload", req)
	if err != nil {
		t.Fatal(err)
	}
	for name, res := range map[string]*sim.Result{"simulated": simulated, "sent": sent} {
		var got uploaded
		if err := json.Unmarshal(res.Body, &got); err != nil || res.Status != 200 ||
			got != (uploaded{Name: "résumé.csv", Type: "text/csv; charset=utf-8", Data: "id\n1\n"}) {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	// Without a file, the docs send no body, and the endpoint refuses it.
	res, err := srv.sendFunc()(httptest.NewRequest("POST", "/_dovela/send", nil), "files.upload", sim.Request{})
	if err != nil || res.Status != 415 {
		t.Errorf("no file: %v %d %s", err, res.Status, res.Body)
	}
}

// syncBuffer is a log destination that tests read while servers write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Neither the bytes nor the name of an upload reach the logs, at any level.
func TestUploadNotLogged(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	srv, _ := uploadApp(t, []string{"text/csv"}, WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	h := srv.Handler()
	upload(h, "secret-content", "Content-Type", "text/csv", "Content-Disposition", `attachment; filename="secret-name.csv"`)
	upload(h, "secret-content", "Content-Type", "text/html", "Content-Disposition", `attachment; filename="secret-name.csv"`)
	upload(h, strings.Repeat("secret-content", 1<<17), "Content-Type", "text/csv")
	if s := logs.String(); strings.Contains(s, "secret") {
		t.Errorf("the logs hold the upload:\n%s", s)
	}
}
