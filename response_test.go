package dovela

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	mrand "math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/respond"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/rt"
)

const shelfManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Shelf", "version": "1.0.0", "module": "example.com/shelf"},
  "security": {"api_key_header": "X-API-Key"},
  "simulation": {"safe": true},
  "endpoints": [
    {"id": "shelf.list", "method": "GET", "path": "/shelf", "summary": "Lists the shelf.", "security": "none", "status": 200, "simulable": true,
     "responses": [{"status": 200, "description": "The shelf.", "headers": [{"name": "ETag"}]}]},
    {"id": "shelf.session", "method": "GET", "path": "/session", "summary": "Lists the shelf of a session.", "security": "none", "status": 200,
     "params": [{"name": "sid", "in": "cookie", "field": "Session", "schema": {"type": "string"}}],
     "responses": [{"status": 200, "description": "The shelf.", "headers": [{"name": "ETag"}]}]},
    {"id": "shelf.make", "method": "POST", "path": "/shelf", "summary": "Fills the shelf.", "security": "none", "status": 201},
    {"id": "shelf.file", "method": "GET", "path": "/file", "summary": "Exports the shelf.", "security": "none", "status": 200, "file_types": ["application/json"]},
    {"id": "shelf.export", "method": "POST", "path": "/file", "summary": "Makes an export of the shelf.", "security": "none", "status": 200, "file_types": ["application/json"]}
  ]
}`

// shelfBody is the result of the endpoints of shelfManifest: with a text of
// n bytes its JSON has n+shelfExtra bytes.
type shelfBody struct {
	Text string `json:"text"`
}

const shelfExtra = len(`{"text":""}`) + 1

// shelf answers, as generated code does, with a JSON body whose size, status
// and headers come from the query:
//
//	n       bytes of the text of the body
//	status  the status, instead of 200 (GET) or 201 (POST)
//	etag, ce, cr, cc, vary, location
//	        the headers ETag, Content-Encoding, Content-Range, Cache-Control,
//	        Vary and Location
//	direct  a Link header that the handler sets on the response by itself
//	as      vendor: a vendor media type; raw: the handler writes the JSON by
//	        itself; nobody: a body with a status that carries none (304);
//	        problem: an error with a detail of n bytes; flush: the
//	        handler flushes before it answers; panic, abandon: the body is
//	        announced, and then the handler panics or fails; twice: the
//	        body is announced, and then answered as always; status: the
//	        body is announced, and only its status 202 is written; other:
//	        the handler announces the body and writes another one, of
//	        another size; otherstatus: the same, with the size announced
//	        and another status; flushheld: the handler announces the body,
//	        writes its status, flushes and then writes the body; noise: the
//	        text is random letters, which shrink little; pressure: the
//	        memory guard reports pressure from now on
type shelf struct {
	srv  *Server
	log  *records
	runs atomic.Int64
}

// otherBody is what the shelf writes in place of the body it announced.
var otherBody = strings.Repeat("another body ", 200)

var shelfHeaders = map[string]string{"etag": "ETag", "ce": "Content-Encoding", "cr": "Content-Range", "cc": "Cache-Control", "vary": "Vary", "location": "Location"}

func newShelf(t *testing.T, opts ...Option) *shelf {
	t.Helper()
	s := &shelf{log: &records{}}
	reply := func(w http.ResponseWriter, r *http.Request) error {
		s.runs.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		q := r.URL.Query()
		n, _ := strconv.Atoi(q.Get("n"))
		status, _ := strconv.Atoi(q.Get("status"))
		h := http.Header{}
		for param, name := range shelfHeaders {
			if v := q.Get(param); v != "" {
				h.Set(name, v)
			}
		}
		body := shelfBody{Text: strings.Repeat("x", n)}
		switch q.Get("as") {
		case "noise":
			body.Text = noise(n)
		case "pressure":
			memWatch.pressure.Store(true) // memory runs short while the request is handled
		}
		announce := func(status int) error {
			b, err := respond.Encode(body)
			if err != nil {
				return err
			}
			return b.Admit(w, status, "application/json", nil)
		}
		switch q.Get("as") {
		case "vendor":
			return respond.JSON(w, http.StatusOK, "application/vnd.shelf.v2+json; charset=utf-8", body)
		case "raw":
			w.Header().Set("Content-Type", "application/json")
			return json.NewEncoder(w).Encode(body)
		case "nobody":
			return respond.JSON(w, http.StatusNotModified, "application/json", body)
		case "problem":
			return errItemNotFound.WithDetail(body.Text)
		case "flush":
			if err := http.NewResponseController(w).Flush(); err != nil {
				return err
			}
		case "panic":
			if err := announce(http.StatusOK); err != nil {
				return err
			}
			panic("kaboom")
		case "abandon":
			if err := announce(http.StatusOK); err != nil {
				return err
			}
			return errItemNotFound
		case "twice":
			if err := announce(http.StatusOK); err != nil {
				return err
			}
		case "status":
			if err := announce(http.StatusAccepted); err != nil {
				return err
			}
			w.WriteHeader(http.StatusAccepted)
			return nil
		case "other":
			if err := announce(http.StatusOK); err != nil {
				return err
			}
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			_, err := io.WriteString(w, otherBody)
			return err
		case "otherstatus":
			if err := announce(http.StatusOK); err != nil {
				return err
			}
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusAccepted)
			_, err := io.WriteString(w, strings.Repeat("y", n+shelfExtra))
			return err
		case "flushheld":
			b, err := json.Marshal(body)
			if err != nil {
				return err
			}
			b = append(b, '\n')
			if err := announce(http.StatusAccepted); err != nil {
				return err
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			if err := http.NewResponseController(w).Flush(); err != nil {
				return err
			}
			_, err = w.Write(b)
			return err
		}
		if q.Get("direct") != "" {
			w.Header().Set("Link", q.Get("direct"))
		}
		created := http.StatusOK
		if r.Method == http.MethodPost {
			created = http.StatusCreated
		}
		return rt.WriteResponse(w, created, status, h, body)
	}
	file := func(w http.ResponseWriter, r *http.Request) error {
		s.runs.Add(1)
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		data, _ := json.Marshal(shelfBody{Text: strings.Repeat("x", n)})
		return ServeFile(w, r, http.StatusOK, 0, nil, File{Name: "shelf.json", ContentType: "application/json", Data: data}, "application/json")
	}
	routes := []Route{
		{ID: "shelf.list", Method: "GET", Path: "/shelf", Security: "none", Handle: reply},
		{ID: "shelf.session", Method: "GET", Path: "/session", Security: "none", Handle: reply},
		{ID: "shelf.make", Method: "POST", Path: "/shelf", Security: "none", Handle: reply},
		{ID: "shelf.file", Method: "GET", Path: "/file", Security: "none", Handle: file},
		{ID: "shelf.export", Method: "POST", Path: "/file", Security: "none", Handle: file},
	}
	var err error
	s.srv, err = New(App{Manifest: []byte(shelfManifest), Routes: routes}, append([]Option{
		WithLogger(slog.New(slog.NewJSONHandler(s.log, nil))), withRateLimit(0, 0), WithSimulator(&rollbackSim{}),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// noise returns n letters that are the same on every call and that
// compress to about half their size.
func noise(n int) string {
	b := make([]byte, (n+1)/2)
	_, _ = mrand.NewChaCha8([32]byte{}).Read(b)
	return hex.EncodeToString(b)[:n]
}

// sized is the query of a response whose JSON body has size bytes.
func sized(size int) string { return "n=" + strconv.Itoa(size-shelfExtra) }

func (s *shelf) request(method, target string, header ...string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	return r
}

func (s *shelf) do(method, target string, header ...string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.srv.Handler().ServeHTTP(w, s.request(method, target, header...))
	return w
}

func (s *shelf) get(target string, header ...string) *httptest.ResponseRecorder {
	return s.do("GET", target, header...)
}

// used is how much of the body budget is taken.
func (s *shelf) used() int64 {
	b := s.srv.bodies
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// inner runs GET /shelf for a body of size bytes as an invocation, as a
// simulation and as a request sent from the docs, and fails unless each of
// them gets the whole body, as it is.
func (s *shelf) inner(t *testing.T, size int) {
	t.Helper()
	n := strconv.Itoa(size - shelfExtra)
	res, err := s.srv.Invoke(t.Context(), Call{Operation: "shelf.list", Query: url.Values{"n": {n}}, Header: http.Header{"Accept-Encoding": {"gzip"}}})
	if err != nil || res.Status != 200 || len(res.Body) != size || res.Header.Get("Content-Encoding") != "" || res.Header.Get("Vary") != "" {
		t.Errorf("invocation: %v, %d bytes, header %v, error %v", res.Status, len(res.Body), res.Header, err)
	}
	req := sim.Request{Query: map[string]string{"n": n}, Headers: map[string]string{"Accept-Encoding": "gzip"}}
	simulated, err := s.srv.simulationFunc()(t.Context(), "shelf.list", req)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := s.srv.sendFunc()(httptest.NewRequest("POST", "/_dovela/send", nil), "shelf.list", req)
	if err != nil {
		t.Fatal(err)
	}
	for name, res := range map[string]*sim.Result{"simulation": simulated, "docs send": sent} {
		// The result holds the body without its last newline.
		if res.Status != 200 || res.Truncated || len(res.Body) != size-1 || res.Headers["Content-Encoding"] != "" || res.Headers["Vary"] != "" {
			t.Errorf("%s: %d, %d bytes, truncated %t, headers %v", name, res.Status, len(res.Body), res.Truncated, res.Headers)
		}
	}
}

// slowWriter is the connection of a client that reads nothing until release
// is closed, or that is gone when it is (fail).
type slowWriter struct {
	header  http.Header
	status  int
	n       int
	started chan struct{}
	release chan struct{}
	fail    error
	once    sync.Once
}

func newSlowWriter() *slowWriter {
	return &slowWriter{header: http.Header{}, started: make(chan struct{}), release: make(chan struct{})}
}

func (w *slowWriter) Header() http.Header { return w.header }

func (w *slowWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *slowWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.once.Do(func() { close(w.started) })
	<-w.release
	if w.fail != nil {
		return 0, w.fail
	}
	w.n += len(b)
	return len(b), nil
}

// serve answers r on w in the background; the channel closes when the
// request is over.
func (s *shelf) serve(w http.ResponseWriter, r *http.Request) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.srv.Handler().ServeHTTP(w, r)
	}()
	return done
}

// hold starts a response of size bytes to a client that does not read, and
// returns when its body is being written. The function it returns lets the
// client read, and waits for the end of the request.
func (s *shelf) hold(t *testing.T, size int) (finish func()) {
	t.Helper()
	w := newSlowWriter()
	done := s.serve(w, s.request("GET", "/shelf?"+sized(size)))
	select {
	case <-w.started:
	case <-done:
		t.Fatalf("the response of %d bytes was not written: status %d", size, w.status)
	}
	var once sync.Once
	finish = func() {
		once.Do(func() {
			close(w.release)
			<-done
			if w.status != 200 || w.n != size {
				t.Errorf("the slow client got %d and %d bytes, want %d", w.status, w.n, size)
			}
		})
	}
	t.Cleanup(finish)
	return finish
}

func (s *shelf) errorLines() (out []string) {
	for _, line := range strings.Split(s.log.logged(), "\n") {
		if strings.Contains(line, `"msg":"dovela: request failed"`) {
			out = append(out, line)
		}
	}
	return out
}

func TestMaxResponseBytes(t *testing.T) {
	const limit = 64 * kib
	s := newShelf(t, withMaxResponseBytes(limit))
	// At the cap the body is sent; one byte more is not.
	if w := s.get("/shelf?" + sized(limit) + "&etag=%22v1%22"); w.Code != 200 || w.Body.Len() != limit || w.Header().Get("ETag") != `"v1"` {
		t.Fatalf("a body of the cap: %d, %d bytes", w.Code, w.Body.Len())
	}
	if lines := s.errorLines(); len(lines) != 0 {
		t.Fatalf("logged %v", lines)
	}
	for name, target := range map[string]string{
		"JSON":          "/shelf?" + sized(limit+1) + "&etag=%22v1%22&cc=public,max-age=60&location=/shelf/7&vary=Origin",
		"vendor type":   "/shelf?as=vendor&" + sized(limit+1),
		"created":       "/shelf?status=202&" + sized(70*kib),
		"another range": "/shelf?status=206&cr=bytes+0-9/10&" + sized(70*kib),
	} {
		before := len(s.errorLines())
		runs := s.runs.Load()
		w := s.get(target)
		if p := problemOf(t, w); w.Code != 500 || p.Code != "internal_error" {
			t.Errorf("%s: %d %+v", name, w.Code, p)
		}
		// Nothing that the handler chose for its answer is on the error,
		// which is never cached.
		for _, h := range []string{"ETag", "Location", "Vary", "Content-Range"} {
			if v := w.Header().Get(h); v != "" {
				t.Errorf("%s: the error has %s: %s", name, h, v)
			}
		}
		if v := w.Header().Get("Cache-Control"); v != "no-store" {
			t.Errorf("%s: the error has Cache-Control: %s", name, v)
		}
		if w.Body.Len() > 1024 || s.runs.Load() != runs+1 {
			t.Errorf("%s: %d bytes, %d runs", name, w.Body.Len(), s.runs.Load()-runs)
		}
		lines := s.errorLines()
		if len(lines) != before+1 || !strings.Contains(lines[len(lines)-1], "is over HTTP_MAX_RESPONSE_BYTES (65536)") {
			t.Errorf("%s: logged %v", name, lines[before:])
		} else if name == "JSON" && !strings.Contains(lines[len(lines)-1], "response of 65537 bytes is over HTTP_MAX_RESPONSE_BYTES (65536)") {
			t.Errorf("%s: logged %s", name, lines[len(lines)-1])
		}
	}
	// What the cap does not cover: an error (it is always written), a HEAD
	// (it has no body), a file (HTTP_MAX_FILE_BYTES), what a handler writes
	// by itself, and every request that no HTTP client sent.
	before := len(s.errorLines())
	if w := s.get("/shelf?as=problem&n=" + strconv.Itoa(70*kib)); w.Code != 404 || w.Body.Len() < 70*kib || problemOf(t, w).Code != "item_not_found" {
		t.Errorf("a large problem document: %d, %d bytes", w.Code, w.Body.Len())
	}
	if w := s.do("HEAD", "/shelf?"+sized(70*kib)); w.Code != 200 {
		t.Errorf("HEAD: %d", w.Code)
	}
	if w := s.get("/shelf?as=nobody&" + sized(70*kib)); w.Code != 304 {
		t.Errorf("a status that carries no body: %d", w.Code)
	}
	if w := s.get("/file?n=" + strconv.Itoa(70*kib)); w.Code != 200 || w.Body.Len() < 70*kib {
		t.Errorf("file: %d, %d bytes", w.Code, w.Body.Len())
	}
	if w := s.get("/shelf?as=raw&" + sized(70*kib)); w.Code != 200 || w.Body.Len() != 70*kib {
		t.Errorf("written by the handler: %d, %d bytes", w.Code, w.Body.Len())
	}
	s.inner(t, 70*kib)
	if lines := s.errorLines(); len(lines) != before {
		t.Errorf("logged %v", lines[before:])
	}

	// Without the cap, the same body is sent.
	if w := newShelf(t).get("/shelf?" + sized(70*kib)); w.Code != 200 || w.Body.Len() != 70*kib {
		t.Errorf("no cap: %d, %d bytes", w.Code, w.Body.Len())
	}
}

func TestResponseBudget(t *testing.T) {
	base := Memory().Bodies
	s := newShelf(t, withMemory(memoryConfig{bodyMemory: mib}), withResponseBudget(), withMaxInFlight(100, 200*time.Millisecond))
	idle := func(when string) {
		t.Helper()
		if s.used() != 0 || Memory().Bodies != base {
			t.Fatalf("%s: %d bytes of the budget are taken (%d in Memory)", when, s.used(), Memory().Bodies-base)
		}
	}
	// A body up to 64 KiB takes nothing; a larger one takes its size while
	// it is written, and never more than the whole budget.
	for _, c := range []struct {
		size int
		want int64
	}{{64 * kib, 0}, {64*kib + 1, 64*kib + 1}, {300 * kib, 300 * kib}, {2 * mib, mib}} {
		finish := s.hold(t, c.size)
		if got := s.used(); got != c.want || Memory().Bodies-base != c.want {
			t.Errorf("a body of %d bytes takes %d of the budget (%d in Memory), want %d", c.size, got, Memory().Bodies-base, c.want)
		}
		finish()
		idle("after a body of " + strconv.Itoa(c.size))
	}

	// A slow client holds 900 KiB of the budget of 1 MiB.
	finish := s.hold(t, 900*kib)
	refused := Memory().Refused
	if w := s.get("/shelf?" + sized(100*kib)); w.Code != 200 || w.Body.Len() != 100*kib {
		t.Errorf("100 KiB next to 900: %d", w.Code)
	}
	runs, start := s.runs.Load(), time.Now()
	w := s.get("/shelf?" + sized(200*kib) + "&etag=%22v1%22&cc=public")
	if p := problemOf(t, w); w.Code != 503 || p.Code != "overloaded" || w.Header().Get("ETag") != "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("200 KiB next to 900: %d %+v %v", w.Code, p, w.Header())
	}
	if waited := time.Since(start); waited < 150*time.Millisecond {
		t.Errorf("refused after %s, without waiting for room", waited)
	}
	if got := Memory().Refused - refused; got != 1 || s.runs.Load() != runs+1 {
		t.Errorf("%d refusals counted, %d runs", got, s.runs.Load()-runs)
	}
	// A request does not wait for longer than its client.
	ctx, cancel := context.WithCancel(context.Background())
	gone := s.serve(httptest.NewRecorder(), s.request("GET", "/shelf?"+sized(200*kib)).WithContext(ctx))
	time.Sleep(20 * time.Millisecond)
	cancel()
	<-gone
	if got := Memory().Refused - refused; got != 1 {
		t.Errorf("a client that left counts as a refusal: %d", got)
	}
	// What is never counted, with the budget as full as it is: an error, a
	// HEAD, and the requests that no HTTP client sent.
	if w := s.get("/shelf?as=problem&n=" + strconv.Itoa(200*kib)); w.Code != 404 || w.Body.Len() < 200*kib {
		t.Errorf("a large problem document: %d, %d bytes", w.Code, w.Body.Len())
	}
	if w := s.do("HEAD", "/shelf?"+sized(200*kib)); w.Code != 200 {
		t.Errorf("HEAD: %d", w.Code)
	}
	s.inner(t, 200*kib)
	// A conditional request asks for room before it knows that it needs
	// none: without room it is refused too.
	if w := s.get("/shelf?"+sized(200*kib)+"&etag=%22v1%22", "If-None-Match", `"v1"`); w.Code != 503 {
		t.Errorf("conditional request without room: %d", w.Code)
	}
	if got := s.used(); got != 900*kib {
		t.Errorf("%d bytes taken while the slow client reads, want %d", got, 900*kib)
	}
	finish()
	idle("after the slow client")
	if w := s.get("/shelf?" + sized(200*kib)); w.Code != 200 || w.Body.Len() != 200*kib {
		t.Errorf("200 KiB with room: %d", w.Code)
	}
	if w := s.get("/shelf?"+sized(200*kib)+"&etag=%22v1%22", "If-None-Match", `"v1"`); w.Code != 304 || w.Body.Len() != 0 {
		t.Errorf("conditional request: %d", w.Code)
	}
	idle("after a 304")

	// The room comes back however the response ends: the client leaves
	// while the body is written, the handler panics or fails after the body
	// was announced, or writes something else.
	left := newSlowWriter()
	left.fail = errors.New("broken pipe")
	done := s.serve(left, s.request("GET", "/shelf?"+sized(500*kib)))
	<-left.started
	if got := s.used(); got != 500*kib {
		t.Errorf("%d bytes taken, want %d", got, 500*kib)
	}
	close(left.release)
	<-done
	idle("after a client that left")
	for _, as := range []string{"panic", "abandon", "other", "twice", "status"} {
		w := s.get("/shelf?as=" + as + "&" + sized(500*kib))
		if want := map[string]int{"panic": 500, "abandon": 404, "other": 200, "twice": 200, "status": 202}[as]; w.Code != want {
			t.Errorf("%s: %d, want %d", as, w.Code, want)
		}
		idle("after " + as)
	}

	// The room that the body of the request holds counts toward its
	// response: 300 KiB read and 900 KiB written are 900 KiB, not 1200.
	slow := newSlowWriter()
	r := httptest.NewRequest("POST", "/shelf?"+sized(900*kib), strings.NewReader(`{"text":"`+strings.Repeat("b", 300*kib)+`"}`))
	r.Header.Set("Content-Type", "application/json")
	done = s.serve(slow, r)
	select {
	case <-slow.started:
	case <-done:
		t.Fatalf("status %d", slow.status)
	}
	if got := s.used(); got != 900*kib {
		t.Errorf("%d bytes taken by a request of 300 KiB with a response of 900, want %d", got, 900*kib)
	}
	close(slow.release)
	<-done
	if slow.status != 201 || slow.n != 900*kib {
		t.Errorf("status %d, %d bytes", slow.status, slow.n)
	}
	idle("after a request with a body")
}

// Without a budget of bodies the setting does nothing, and says so once.
func TestResponseBudgetWithoutABudget(t *testing.T) {
	const warning = "HTTP_RESPONSE_BUDGET has no effect"
	s := newShelf(t, withResponseBudget())
	if !strings.Contains(s.log.logged(), warning) {
		t.Errorf("no warning: %s", s.log.logged())
	}
	if w := s.get("/shelf?" + sized(2*mib)); w.Code != 200 || w.Body.Len() != 2*mib {
		t.Errorf("%d, %d bytes", w.Code, w.Body.Len())
	}
	for name, opts := range map[string][]Option{"with a budget": {withResponseBudget(), withMemory(memoryConfig{bodyMemory: mib})}, "off": nil} {
		if s := newShelf(t, opts...); strings.Contains(s.log.logged(), warning) {
			t.Errorf("%s: %s", name, s.log.logged())
		}
	}
}

// A response that the server refuses to send is still the result of its
// operation: with an idempotency key, a retry gets it and nothing runs twice.
func TestRefusedResponseKeepsItsKey(t *testing.T) {
	post := func(s *shelf, key, target string) *httptest.ResponseRecorder {
		return s.do("POST", target, "Idempotency-Key", key)
	}
	replayed := func(w *httptest.ResponseRecorder) bool { return w.Header().Get("Idempotent-Replayed") == "true" }

	t.Run("budget", func(t *testing.T) {
		s := newShelf(t, WithIdempotency(nil, 0), withMemory(memoryConfig{bodyMemory: mib}), withResponseBudget(), withMaxInFlight(100, 50*time.Millisecond))
		target := "/shelf?" + sized(200*kib) + "&etag=%22v1%22&location=/shelf/7&direct=%3C/shelf/8%3E"
		finish := s.hold(t, 900*kib)
		runs := s.runs.Load()
		w := post(s, "order-1", target)
		if p := problemOf(t, w); w.Code != 503 || p.Code != "overloaded" || replayed(w) || w.Header().Get("Location") != "" {
			t.Fatalf("first attempt: %d %+v %v", w.Code, p, w.Header())
		}
		// The retry does not run the operation; while there is no room it
		// is refused like the first attempt, and the result stays.
		if w := post(s, "order-1", target); w.Code != 503 || replayed(w) {
			t.Fatalf("retry without room: %d", w.Code)
		}
		finish()
		for range 2 {
			w = post(s, "order-1", target)
			if w.Code != 201 || !replayed(w) || w.Body.Len() != 200*kib || w.Header().Get("ETag") != `"v1"` || w.Header().Get("Location") != "/shelf/7" ||
				w.Header().Get("Content-Type") != "application/json; charset=utf-8" || w.Header().Get("Link") != "</shelf/8>" {
				t.Fatalf("retry: %d, %d bytes, %v", w.Code, w.Body.Len(), w.Header())
			}
		}
		if got := s.runs.Load() - runs; got != 1 {
			t.Errorf("the operation ran %d times", got)
		}
		if s.used() != 0 {
			t.Errorf("%d bytes of the budget are taken", s.used())
		}
		// The same key with another request is still told apart.
		if w := post(s, "order-1", "/shelf?"+sized(100)); w.Code != 422 {
			t.Errorf("another request with the key: %d", w.Code)
		}
	})
	t.Run("cap", func(t *testing.T) {
		s := newShelf(t, WithIdempotency(nil, 0), withMaxResponseBytes(64*kib))
		for i := range 3 {
			if w := post(s, "order-2", "/shelf?"+sized(70*kib)); w.Code != 500 || replayed(w) || problemOf(t, w).Code != "internal_error" {
				t.Fatalf("attempt %d: %d", i, w.Code)
			}
		}
		if got := s.runs.Load(); got != 1 {
			t.Errorf("the operation ran %d times", got)
		}
		// Under the cap, keys work as always.
		for i := range 2 {
			if w := post(s, "order-3", "/shelf?"+sized(60*kib)); w.Code != 201 || replayed(w) != (i == 1) || w.Body.Len() != 60*kib {
				t.Fatalf("attempt %d under the cap: %d, replayed %t", i, w.Code, replayed(w))
			}
		}
		if got := s.runs.Load(); got != 2 {
			t.Errorf("%d runs", got)
		}
		// A stored file is not a JSON body: its replay is not capped.
		for i := range 2 {
			if w := post(s, "export-1", "/file?n="+strconv.Itoa(70*kib)); w.Code != 200 || replayed(w) != (i == 1) || w.Body.Len() < 70*kib {
				t.Fatalf("file, attempt %d: %d, replayed %t, %d bytes", i, w.Code, replayed(w), w.Body.Len())
			}
		}
		if got := s.runs.Load(); got != 3 {
			t.Errorf("%d runs", got)
		}
	})
	// A response that idempotency would not store anyway frees its key, as
	// every response over HTTP_IDEMPOTENCY_MAX_BYTES does.
	t.Run("over the idempotency cap", func(t *testing.T) {
		s := newShelf(t, WithIdempotency(nil, 0), idemSize(32*kib), withMaxResponseBytes(64*kib))
		for i := range 2 {
			if w := post(s, "order-4", "/shelf?"+sized(70*kib)); w.Code != 500 || replayed(w) {
				t.Fatalf("attempt %d: %d", i, w.Code)
			}
		}
		if got := s.runs.Load(); got != 2 {
			t.Errorf("the operation ran %d times, want 2", got)
		}
	})
	// An error of the operation itself frees the key, as before.
	t.Run("a failure", func(t *testing.T) {
		s := newShelf(t, WithIdempotency(nil, 0), withMaxResponseBytes(64*kib))
		for range 2 {
			if w := post(s, "order-5", "/shelf?as=panic&"+sized(100)); w.Code != 500 {
				t.Fatalf("%d", w.Code)
			}
		}
		if got := s.runs.Load(); got != 2 {
			t.Errorf("the operation ran %d times, want 2", got)
		}
	})
}

// With none of the settings, nothing looks at a response: the writer of a
// request announces no body.
func TestResponsesAreNotShapedByDefault(t *testing.T) {
	for name, opts := range map[string][]Option{
		"defaults":    nil,
		"other caps":  {withMaxConnections(10), withMemory(memoryConfig{bodyMemory: mib}), WithIdempotency(nil, 0)},
		"min by hand": {func(s *settings) { s.compressionMin = 4096 }},
	} {
		s := newShelf(t, opts...)
		if s.srv.settings.shapesResponses() || s.srv.gzip != nil || s.srv.cookieRoutes != nil {
			t.Errorf("%s: the server shapes its responses", name)
		}
		sw := &statusWriter{ResponseWriter: httptest.NewRecorder()}
		if free, err := sw.AdmitBody(200, "application/json", 10*mib); free != nil || err != nil || sw.announced {
			t.Errorf("%s: a body was admitted", name)
		}
		w := s.get("/shelf?"+sized(5000)+"&etag=%22v1%22", "Accept-Encoding", "gzip")
		if w.Code != 200 || w.Body.Len() != 5000 || w.Header().Get("Content-Encoding") != "" || w.Header().Get("Vary") != "" || w.Header().Get("ETag") != `"v1"` ||
			w.Header().Get("Content-Length") != "5000" {
			t.Errorf("%s: %d %v", name, w.Code, w.Header())
		}
	}
}

// The five settings of this stage: their defaults change nothing, their
// zero values are valid, and their bounds hold in the fields, in the options
// and in the variables.
func TestResponseSettings(t *testing.T) {
	d := DefaultSettings().HTTP
	if d.ConnectionsDrainAt != 0 || d.MaxResponseBytes != 0 || d.ResponseBudget || d.Compression || d.CompressionMinBytes != 1024 {
		t.Errorf("defaults: %+v", d)
	}
	zero := plainSettings()
	zero.HTTP.CompressionMinBytes = 0 // settings built by hand for v1.2.0
	for name, s := range map[string]Settings{"no variable": plainSettings(), "built for v1.2.0": zero} {
		st, err := resolve(s)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if st.drainAt != 0 || st.maxResponseBytes != 0 || st.responseBudget || st.compression || st.compressionMin != 0 || st.shapesResponses() ||
			st.compressors(256*mib) != 0 || st.compressorMemory(256*mib) != 0 {
			t.Errorf("%s: %+v", name, st)
		}
	}
	zero.HTTP.Compression = true
	if st, err := resolve(zero); err != nil || !st.compression || st.compressionMin != 1024 {
		t.Errorf("compression with a minimum of 0: %v, %d", err, st.compressionMin)
	}

	for name, c := range map[string]struct {
		change func(h *HTTPSettings)
		ok     bool
	}{
		"drain 50":       {func(h *HTTPSettings) { h.ConnectionsDrainAt = 50 }, true},
		"drain 99":       {func(h *HTTPSettings) { h.ConnectionsDrainAt = 99 }, true},
		"drain 49":       {func(h *HTTPSettings) { h.ConnectionsDrainAt = 49 }, false},
		"drain 1":        {func(h *HTTPSettings) { h.ConnectionsDrainAt = 1 }, false},
		"drain 100":      {func(h *HTTPSettings) { h.ConnectionsDrainAt = 100 }, false},
		"drain negative": {func(h *HTTPSettings) { h.ConnectionsDrainAt = -1 }, false},
		"cap 65536":      {func(h *HTTPSettings) { h.MaxResponseBytes = 65536 }, true},
		"cap 1 GiB":      {func(h *HTTPSettings) { h.MaxResponseBytes = 1 << 30 }, true},
		"cap 65535":      {func(h *HTTPSettings) { h.MaxResponseBytes = 65535 }, false},
		"cap 1":          {func(h *HTTPSettings) { h.MaxResponseBytes = 1 }, false},
		"cap negative":   {func(h *HTTPSettings) { h.MaxResponseBytes = -1 }, false},
		"budget":         {func(h *HTTPSettings) { h.ResponseBudget = true }, true},
		"minimum 256":    {func(h *HTTPSettings) { h.Compression, h.CompressionMinBytes = true, 256 }, true},
		"minimum 1 MiB":  {func(h *HTTPSettings) { h.Compression, h.CompressionMinBytes = true, 1<<20 }, true},
		"minimum 255":    {func(h *HTTPSettings) { h.Compression, h.CompressionMinBytes = true, 255 }, false},
		"minimum over":   {func(h *HTTPSettings) { h.Compression, h.CompressionMinBytes = true, 1<<20+1 }, false},
		"minimum under":  {func(h *HTTPSettings) { h.Compression, h.CompressionMinBytes = true, -1 }, false},
		// Nothing reads the minimum while compression is off.
		"unused minimum 5":        {func(h *HTTPSettings) { h.CompressionMinBytes = 5 }, true},
		"unused minimum negative": {func(h *HTTPSettings) { h.CompressionMinBytes = -1 }, true},
		"unused minimum huge":     {func(h *HTTPSettings) { h.CompressionMinBytes = 1 << 30 }, true},
	} {
		s := plainSettings()
		c.change(&s.HTTP)
		if _, err := resolve(s); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := settingsServer(t, s); (err == nil) != c.ok {
			t.Errorf("%s: New: %v", name, err)
		}
	}
	// The options refuse the same values when a server is built without Settings.
	for name, opt := range map[string]Option{
		"drain": withConnectionsDrainAt(49), "cap": withMaxResponseBytes(100), "minimum": withCompression(100), "minimum over": withCompression(2 << 20),
	} {
		if _, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), opt); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// In Spanish too.
	es := plainSettings()
	es.Language = "es"
	es.HTTP.ConnectionsDrainAt, es.HTTP.MaxResponseBytes, es.HTTP.Compression, es.HTTP.CompressionMinBytes = 10, 10, true, 10
	if _, err := resolve(es); err == nil || !strings.Contains(err.Error(), "HTTP_CONNECTIONS_DRAIN_AT debe ser") ||
		!strings.Contains(err.Error(), "HTTP_MAX_RESPONSE_BYTES debe ser") || !strings.Contains(err.Error(), "HTTP_COMPRESSION_MIN_BYTES debe estar") {
		t.Errorf("Spanish: %v", err)
	}

	// The variables fill the same fields, with the same bounds.
	for name, value := range map[string]string{"HTTP_CONNECTIONS_DRAIN_AT": "100", "HTTP_MAX_RESPONSE_BYTES": "-1"} {
		t.Setenv(name, value)
		if _, err := LoadSettings(); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s=%s: %v", name, value, err)
		}
		t.Setenv(name, "")
	}
	t.Setenv("HTTP_COMPRESSION_MIN_BYTES", "7")
	if _, err := LoadSettings(); err != nil {
		t.Errorf("an unused HTTP_COMPRESSION_MIN_BYTES: %v", err)
	}
	t.Setenv("HTTP_COMPRESSION", "true")
	if _, err := LoadSettings(); err == nil || !strings.Contains(err.Error(), "HTTP_COMPRESSION_MIN_BYTES") {
		t.Errorf("HTTP_COMPRESSION_MIN_BYTES=7 with compression: %v", err)
	}
	for name, value := range map[string]string{
		"HTTP_CONNECTIONS_DRAIN_AT": "90", "HTTP_MAX_RESPONSE_BYTES": "8388608", "HTTP_RESPONSE_BUDGET": "true", "HTTP_COMPRESSION": "true", "HTTP_COMPRESSION_MIN_BYTES": "2048",
	} {
		t.Setenv(name, value)
	}
	s, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if h := s.HTTP; h.ConnectionsDrainAt != 90 || h.MaxResponseBytes != 8<<20 || !h.ResponseBudget || !h.Compression || h.CompressionMinBytes != 2048 {
		t.Errorf("read from the environment: %+v", h)
	}
	st, err := resolve(s)
	if err != nil || st.drainAt != 90 || st.maxResponseBytes != 8<<20 || !st.responseBudget || !st.compression || st.compressionMin != 2048 || !st.shapesResponses() {
		t.Errorf("resolved: %v %+v", err, st)
	}
}

// Draining needs a cap on connections; without one the setting does nothing
// and a warning says so.
func TestDrainWarning(t *testing.T) {
	const warning = "HTTP_CONNECTIONS_DRAIN_AT has no effect"
	for name, c := range map[string]struct {
		opts   []Option
		warned bool
	}{
		"no cap":   {[]Option{withConnectionsDrainAt(90)}, true},
		"with cap": {[]Option{withConnectionsDrainAt(90), withMaxConnections(100)}, false},
		"off":      {nil, false},
	} {
		if s := newShelf(t, c.opts...); strings.Contains(s.log.logged(), warning) != c.warned {
			t.Errorf("%s: %s", name, s.log.logged())
		}
	}
}
