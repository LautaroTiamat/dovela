package dovela

import (
	"bytes"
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

	"github.com/LautaroTiamat/dovela/internal/membody"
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
//	etag, ce, cr, cc, vary, location, cd, rd, dg, md5
//	        the headers ETag, Content-Encoding, Content-Range, Cache-Control,
//	        Vary, Location, Content-Digest, Repr-Digest, Digest and
//	        Content-MD5
//	gate    the handler waits, once it has read the body of the request,
//	        until the test closes the gate of the shelf
//	unread  the handler does not read the body of the request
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
	// entered receives when a request with "gate" has read its body, and
	// gate lets those requests go on.
	entered chan struct{}
	gate    chan struct{}
}

// otherBody is what the shelf writes in place of the body it announced.
var otherBody = strings.Repeat("another body ", 200)

var shelfHeaders = map[string]string{"etag": "ETag", "ce": "Content-Encoding", "cr": "Content-Range", "cc": "Cache-Control", "vary": "Vary", "location": "Location",
	"cd": "Content-Digest", "rd": "Repr-Digest", "dg": "Digest", "md5": "Content-MD5"}

func newShelf(t *testing.T, opts ...Option) *shelf {
	t.Helper()
	s := &shelf{log: &records{}, entered: make(chan struct{}, 100), gate: make(chan struct{})}
	reply := func(w http.ResponseWriter, r *http.Request) error {
		s.runs.Add(1)
		q := r.URL.Query()
		if q.Get("unread") == "" {
			_, _ = io.Copy(io.Discard, r.Body)
		}
		if q.Get("gate") != "" {
			s.entered <- struct{}{}
			<-s.gate
		}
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
	s := newShelf(t, withMemory(memoryConfig{bodyMemory: mib}), withResponseBudget(200*time.Millisecond))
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
	s := newShelf(t, withResponseBudget(0))
	if !strings.Contains(s.log.logged(), warning) {
		t.Errorf("no warning: %s", s.log.logged())
	}
	if w := s.get("/shelf?" + sized(2*mib)); w.Code != 200 || w.Body.Len() != 2*mib {
		t.Errorf("%d, %d bytes", w.Code, w.Body.Len())
	}
	for name, opts := range map[string][]Option{"with a budget": {withResponseBudget(0), withMemory(memoryConfig{bodyMemory: mib})}, "off": nil} {
		if s := newShelf(t, opts...); strings.Contains(s.log.logged(), warning) {
			t.Errorf("%s: %s", name, s.log.logged())
		}
	}
}

// A response that the server refuses to send is still the result of its
// operation: with an idempotency key, a retry gets it and nothing runs twice.
func TestRefusedResponseKeepsItsKey(t *testing.T) {
	post := func(s *shelf, key, target string, header ...string) *httptest.ResponseRecorder {
		return s.do("POST", target, append([]string{"Idempotency-Key", key}, header...)...)
	}
	replayed := func(w *httptest.ResponseRecorder) bool { return w.Header().Get("Idempotent-Replayed") == "true" }

	t.Run("budget", func(t *testing.T) {
		s := newShelf(t, WithIdempotency(nil, 0), withMemory(memoryConfig{bodyMemory: mib}), withResponseBudget(50*time.Millisecond))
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
	// A response over 1 MiB, with a raised HTTP_IDEMPOTENCY_MAX_BYTES, is
	// kept without a copy: the budget that has just refused it is not asked
	// for more.
	t.Run("budget, over 1 MiB", func(t *testing.T) {
		s := newShelf(t, WithIdempotency(nil, 0), idemSize(8*mib), withMemory(memoryConfig{bodyMemory: 16 * mib}), withResponseBudget(20*time.Millisecond))
		target := "/shelf?" + sized(2*mib)
		finish := s.hold(t, 15*mib+512*kib)
		taken := s.used()
		if w := post(s, "order-6", target); w.Code != 503 || replayed(w) {
			t.Fatalf("first attempt: %d", w.Code)
		}
		if w := post(s, "order-6", target); w.Code != 503 || s.runs.Load() != 2 { // with the slow one
			t.Fatalf("retry without room: %d, %d runs", w.Code, s.runs.Load())
		}
		if s.used() != taken {
			t.Errorf("%d bytes of the budget taken, %d before", s.used(), taken)
		}
		finish()
		if w := post(s, "order-6", target); w.Code != 201 || !replayed(w) || w.Body.Len() != 2*mib {
			t.Fatalf("retry: %d, replayed %t, %d bytes", w.Code, replayed(w), w.Body.Len())
		}
		if got := s.runs.Load(); got != 2 || s.used() != 0 {
			t.Errorf("%d runs, %d bytes taken", got, s.used())
		}
	})
	// A refused response that is too large to store leaves a record under
	// its key: the retry is told that the operation ran, and does not run
	// it again.
	for name, opts := range map[string][]Option{
		"cap, over the idempotency cap":    {idemSize(32 * kib), withMaxResponseBytes(64 * kib)},
		"budget, over the idempotency cap": {idemSize(32 * kib), withMemory(memoryConfig{bodyMemory: mib}), withResponseBudget(0)},
	} {
		t.Run(name, func(t *testing.T) {
			s := newShelf(t, append([]Option{WithIdempotency(nil, 0)}, opts...)...)
			first, runs := 500, int64(1)
			if s.srv.bodies != nil {
				finish := s.hold(t, mib)
				defer finish()
				first, runs = 503, 2
			}
			target := "/shelf?" + sized(70*kib) + "&location=/shelf/7"
			if w := post(s, "order-4", target); w.Code != first || replayed(w) {
				t.Fatalf("first attempt: %d", w.Code)
			}
			for i := range 2 {
				w := post(s, "order-4", target)
				p := problemOf(t, w)
				if w.Code != 409 || !replayed(w) || p.Code != "idempotency_response_unavailable" || p.Status != 409 || w.Header().Get("Location") != "" ||
					w.Header().Get("Retry-After") != "" || !strings.Contains(p.Detail, "was not run again") {
					t.Fatalf("retry %d: %d, replayed %t, %+v, %v", i, w.Code, replayed(w), p, w.Header())
				}
			}
			if got := s.runs.Load(); got != runs {
				t.Errorf("the operation ran %d times, want %d", got, runs)
			}
			if log := s.log.logged(); strings.Count(log, "too large to store under its Idempotency-Key") != 1 || !strings.Contains(log, `"route":"shelf.make"`) {
				t.Errorf("the log does not say it once: %s", log)
			}
			// Another request with the key is still told apart.
			if w := post(s, "order-4", "/shelf?"+sized(100)); w.Code != 422 {
				t.Errorf("another request with the key: %d", w.Code)
			}
		})
	}
	// A refused response that is not a success is not replaced: over 64 KiB
	// it is not stored, as when it is sent, and the retry runs.
	t.Run("cap, an error over 64 KiB", func(t *testing.T) {
		s := newShelf(t, WithIdempotency(nil, 0), idemSize(32*kib), withMaxResponseBytes(64*kib))
		for i := range 2 {
			if w := post(s, "order-8", "/shelf?status=404&"+sized(70*kib)); w.Code != 500 || replayed(w) {
				t.Fatalf("attempt %d: %d", i, w.Code)
			}
		}
		if got := s.runs.Load(); got != 2 || strings.Contains(s.log.logged(), "too large to store") {
			t.Errorf("the operation ran %d times, want 2: %s", got, s.log.logged())
		}
	})
	// A response that is too large to store and that the server sends is
	// not stored, as always: nothing was refused.
	t.Run("sent, over the idempotency cap", func(t *testing.T) {
		s := newShelf(t, WithIdempotency(nil, 0), idemSize(32*kib), withMaxResponseBytes(mib))
		for i := range 2 {
			if w := post(s, "order-7", "/shelf?"+sized(70*kib)); w.Code != 201 || replayed(w) {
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

// stored hands the store a body of its own, without a copy when the recorder
// kept a refused body that nobody else holds.
func TestStoredBody(t *testing.T) {
	sameArray := func(a, b []byte) bool { return &a[0] == &b[0] }
	written := &idempotencyRecorder{}
	written.body.Write(bytes.Repeat([]byte("w"), 100*kib))
	if got := written.stored(); sameArray(got, written.body.Bytes()) || len(got) != 100*kib {
		t.Error("a response that was written is stored without a copy")
	}
	// A refused body of 1 MiB in a buffer of its size: no copy.
	exact := bytes.Repeat([]byte("k"), mib)
	kept := &idempotencyRecorder{ResponseWriter: httptest.NewRecorder()}
	kept.KeepRefused(201, "application/json", nil, exact)
	if got := kept.stored(); !kept.kept || kept.overflow || !sameArray(got, exact) || len(got) != mib {
		t.Errorf("a refused body in a buffer of its size was copied (kept %t, overflow %t)", kept.kept, kept.overflow)
	}
	// One of 70 KiB in a buffer of 128 KiB: the store would hold 58 KiB
	// that it does not count.
	roomy := append(make([]byte, 0, 128*kib), bytes.Repeat([]byte("k"), 70*kib)...)
	kept = &idempotencyRecorder{ResponseWriter: httptest.NewRecorder()}
	kept.KeepRefused(201, "application/json", nil, roomy)
	if got := kept.stored(); sameArray(got, roomy) || len(got) != 70*kib || cap(got) > 80*kib {
		t.Errorf("a refused body in a larger buffer is stored with it: %d bytes in %d", len(got), cap(got))
	}
	// Over the limit of stored responses nothing is kept.
	kept = &idempotencyRecorder{ResponseWriter: httptest.NewRecorder()}
	kept.KeepRefused(201, "application/json", nil, make([]byte, mib+1))
	if !kept.overflow || kept.body.Len() != 0 {
		t.Errorf("a body over the limit: overflow %t, %d bytes kept", kept.overflow, kept.body.Len())
	}
}

// A request that sent a large body holds room for it until it ends. Its
// response does not wait for more room on top of that: the room of a body
// that was read to its end passes to the response. Requests that waited
// while they held room would wait for each other, and all be refused after
// their handlers ran.
func TestResponseBudgetAfterALargeBody(t *testing.T) {
	const budget = 4 * mib
	s := newShelf(t, withMemory(memoryConfig{bodyMemory: budget}), withResponseBudget(300*time.Millisecond),
		func(st *settings) { st.maxBodyBytes = mib })
	body := bytes.Repeat([]byte("b"), 512*kib)
	post := func(w http.ResponseWriter, target string) chan struct{} {
		return s.serve(w, httptest.NewRequest("POST", target, bytes.NewReader(body)))
	}

	// Eight requests whose bodies fill the budget, each with a response
	// larger than its body: one after another they all fit, and so they
	// do at once.
	target := "/shelf?gate=1&" + sized(600*kib)
	var ws []*httptest.ResponseRecorder
	var done []chan struct{}
	for range 8 {
		w := httptest.NewRecorder()
		ws, done = append(ws, w), append(done, post(w, target))
	}
	for range 8 {
		<-s.entered
	}
	if s.used() != budget {
		t.Fatalf("%d bytes of the budget taken by eight bodies of 512 KiB", s.used())
	}
	refused := Memory().Refused
	close(s.gate)
	for i, d := range done {
		<-d
		if w := ws[i]; w.Code != 201 || w.Body.Len() != 600*kib {
			t.Errorf("request %d: %d, %d bytes", i, w.Code, w.Body.Len())
		}
	}
	if s.runs.Load() != 8 || Memory().Refused != refused || s.used() != 0 {
		t.Errorf("%d runs, %d refused, %d bytes still taken", s.runs.Load(), Memory().Refused-refused, s.used())
	}

	// While the response is written, the request holds the room of the
	// response, not that of its body as well, and not that of its body
	// when the response is smaller.
	for _, size := range []int{600 * kib, 100 * kib} {
		slow := newSlowWriter()
		d := post(slow, "/shelf?"+sized(size))
		<-slow.started
		if got := s.used(); got != int64(size) {
			t.Errorf("a response of %d bytes after a body of 512 KiB: %d bytes taken", size, got)
		}
		close(slow.release)
		<-d
		if slow.status != 201 || s.used() != 0 {
			t.Errorf("%d, %d bytes still taken", slow.status, s.used())
		}
	}
	// A response under 64 KiB takes nothing, and the body keeps its room.
	slow := newSlowWriter()
	d := post(slow, "/shelf?"+sized(10*kib))
	<-slow.started
	if got := s.used(); got != 512*kib {
		t.Errorf("a small response after a body of 512 KiB: %d bytes taken", got)
	}
	close(slow.release)
	<-d

	// With an Idempotency-Key the check reads the body, and the handler a
	// copy of it in memory. The room passes to the response once the
	// handler has read that copy, and not before: a handler that has not
	// read it may still do so.
	si := newShelf(t, WithIdempotency(nil, 0), withMemory(memoryConfig{bodyMemory: budget}), withResponseBudget(300*time.Millisecond),
		func(st *settings) { st.maxBodyBytes = mib })
	for i, c := range []struct {
		query string
		want  int64
	}{{"", 100 * kib}, {"unread=1&", 512 * kib}} {
		slow := newSlowWriter()
		r := httptest.NewRequest("POST", "/shelf?"+c.query+sized(100*kib), bytes.NewReader(body))
		r.Header.Set("Idempotency-Key", "order-"+strconv.Itoa(i))
		d := si.serve(slow, r)
		<-slow.started
		if got := si.used(); got != c.want {
			t.Errorf("with a key, %q: %d bytes taken, want %d", c.query, got, c.want)
		}
		close(slow.release)
		<-d
		if slow.status != 201 || si.used() != 0 {
			t.Errorf("with a key, %q: %d, %d bytes still taken", c.query, slow.status, si.used())
		}
	}
}

// done tells a body that the handler can still read from one that it cannot.
func TestBodyGuardDone(t *testing.T) {
	s := newShelf(t, withMemory(memoryConfig{bodyMemory: mib}), func(st *settings) { st.maxBodyBytes = 1000 })
	guard := func(body io.Reader) *bodyGuard {
		return s.srv.guardBody(httptest.NewRecorder(), httptest.NewRequest("POST", "/shelf", body))
	}
	g := guard(strings.NewReader(strings.Repeat("b", 600)))
	if g.done() {
		t.Error("done before a byte was read")
	}
	if _, err := io.ReadFull(g, make([]byte, 600)); err != nil || g.done() {
		t.Errorf("done with the end not seen yet: %v", err)
	}
	if n, err := g.Read(make([]byte, 10)); n != 0 || err != io.EOF || !g.done() {
		t.Errorf("at the end: %d %v, done %t", n, err, g.done())
	}
	g.release()

	// A body in memory, as an invocation has, is handed over whole.
	g = guard(nil)
	g.rc = membody.New(make([]byte, 600))
	if g.done() {
		t.Error("done before the body was handed over")
	}
	if b, ok, err := g.InMemory(); len(b) != 600 || !ok || err != nil || !g.done() {
		t.Errorf("handed over: %d bytes, %t, %v, done %t", len(b), ok, err, g.done())
	}
	g.release()

	// A body that failed gives nothing more.
	g = guard(strings.NewReader(strings.Repeat("b", 2000)))
	if _, err := io.ReadAll(g); err == nil || !g.done() {
		t.Errorf("over the limit: %v, done %t", err, g.done())
	}
	g.release()
	if s.used() != 0 {
		t.Errorf("%d bytes taken", s.used())
	}
}

// reserveResponse, case by case: the room of a body that was read to its
// end passes to the response; a body that can still be read keeps its own.
func TestReserveResponse(t *testing.T) {
	const budget = mib
	base := Memory().Bodies
	s := newShelf(t, withMemory(memoryConfig{bodyMemory: budget}), withResponseBudget(30*time.Millisecond))
	b := s.srv.bodies
	request := func(held int64, spent bool) (context.Context, *bodyGuard) {
		g := &bodyGuard{srv: s.srv, spent: spent}
		if held > 0 {
			if err := b.take(context.Background(), held, 0); err != nil {
				t.Fatal(err)
			}
			memWatch.bodies.Add(held)
			g.held = held
		}
		return context.WithValue(context.Background(), infoKey, &requestInfo{body: g}), g
	}
	for name, c := range map[string]struct {
		body   int64 // room that the body holds
		spent  bool
		others int64 // room that other requests hold
		n      int64 // size of the response
		ok     bool
		during int64 // room that the request holds while the response is written
		guard  int64 // of which the body still holds
	}{
		"no body":                                {0, false, 0, 300 * kib, true, 300 * kib, 0},
		"body read, larger response":             {200 * kib, true, 0, 300 * kib, true, 300 * kib, 0},
		"body read, smaller response":            {200 * kib, true, 0, 100 * kib, true, 100 * kib, 0},
		"body read, response of the same size":   {200 * kib, true, 0, 200 * kib, true, 200 * kib, 0},
		"body read, room for the rest only":      {200 * kib, true, 700 * kib, 300 * kib, true, 300 * kib, 0},
		"body read, no room: the body gives way": {200 * kib, true, 800 * kib, 300 * kib, false, 0, 0},
		"body read, response over the budget":    {200 * kib, true, 0, 2 * mib, true, mib, 0},
		"body being read":                        {200 * kib, false, 0, 300 * kib, true, 300 * kib, 200 * kib},
		"body being read, smaller response":      {200 * kib, false, 0, 100 * kib, true, 200 * kib, 200 * kib},
		"body being read, no room":               {200 * kib, false, 750 * kib, 300 * kib, false, 200 * kib, 200 * kib},
		"body that failed":                       {200 * kib, false, 0, 300 * kib, true, 300 * kib, 0},
		// The idempotency check read the body and the handler reads its copy.
		"copy not read yet": {200 * kib, true, 0, 300 * kib, true, 300 * kib, 200 * kib},
		"copy read":         {200 * kib, true, 0, 300 * kib, true, 300 * kib, 0},
	} {
		ctx, g := request(c.body, c.spent)
		switch name {
		case "body that failed":
			g.err = errors.New("cut")
		case "copy not read yet", "copy read":
			g.again = membody.New(make([]byte, 100))
			if _, err := g.again.Read(make([]byte, 60)); err != nil {
				t.Fatal(err)
			}
			if name == "copy read" {
				g.again.Take()
			}
		}
		if err := b.take(context.Background(), c.others, 0); err != nil {
			t.Fatal(name, err)
		}
		release, err := s.srv.reserveResponse(ctx, c.n)
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrOverloaded) {
			t.Errorf("%s: %v", name, err)
		}
		if got := s.used() - c.others; got != c.during || g.held != c.guard || Memory().Bodies-base != c.during {
			t.Errorf("%s: the request holds %d bytes (%d by its body, %d in Memory), want %d and %d", name, got, g.held, Memory().Bodies-base, c.during, c.guard)
		}
		if release != nil {
			release()
		}
		g.release()
		b.give(c.others)
		if s.used() != 0 || Memory().Bodies != base {
			t.Fatalf("%s: %d bytes are still taken (%d in Memory)", name, s.used(), Memory().Bodies-base)
		}
	}

	// A response that needs more than its body held takes the rest and
	// gives nothing back on the way: a request that waits for room is not
	// woken, and cannot take what this one holds.
	ctx, g := request(200*kib, true)
	waiting := make(chan struct{})
	b.mu.Lock()
	b.freed = waiting
	b.mu.Unlock()
	release, err := s.srv.reserveResponse(ctx, 300*kib)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-waiting:
		t.Error("the room of the body was given back before the response took its own")
	default:
	}
	release()
	g.release()
	if s.used() != 0 {
		t.Errorf("%d bytes are still taken", s.used())
	}
}

// On a route with extended limits, a response takes room in the share of
// those routes as its body does, never more than the whole share, and both
// get all of it back.
func TestReserveResponseOfExtendedRoute(t *testing.T) {
	const budget, half = mib, mib / 2
	s := newShelf(t, withMemory(memoryConfig{bodyMemory: budget}), withResponseBudget(30*time.Millisecond))
	b, share := s.srv.bodies, newBodyBudget(half)
	s.srv.extendedBodies = share
	base := Memory().Bodies
	for name, c := range map[string]struct {
		body   int64 // room that the body holds
		spent  bool
		others int64 // room that other extended routes hold
		n      int64 // size of the response
		ok     bool
		all    int64 // room that the request holds in the budget meanwhile
		part   int64 // and in the share
	}{
		"no body":                                {0, false, 0, 300 * kib, true, 300 * kib, 300 * kib},
		"larger than the share":                  {0, false, 0, 700 * kib, true, 700 * kib, half},
		"larger than the budget":                 {0, false, 0, 2 * mib, true, budget, half},
		"no room in the share":                   {0, false, 300 * kib, 300 * kib, false, 0, 0},
		"body read, larger response":             {200 * kib, true, 0, 300 * kib, true, 300 * kib, 300 * kib},
		"body read, smaller response":            {200 * kib, true, 0, 100 * kib, true, 100 * kib, 100 * kib},
		"body read, larger than the share":       {200 * kib, true, 0, 700 * kib, true, 700 * kib, half},
		"body read, no room: the body gives way": {200 * kib, true, 300 * kib, 300 * kib, false, 0, 0},
		"body being read":                        {200 * kib, false, 0, 300 * kib, true, 300 * kib, 300 * kib},
		"body being read, larger than the share": {200 * kib, false, 0, 700 * kib, true, 700 * kib, half},
		"body being read, smaller response":      {200 * kib, false, 0, 100 * kib, true, 200 * kib, 200 * kib},
		"body being read, no room in the share":  {200 * kib, false, 250 * kib, 300 * kib, false, 200 * kib, 200 * kib},
	} {
		if err := takeBoth(context.Background(), share, b, c.others, 0); err != nil {
			t.Fatal(name, err)
		}
		g := &bodyGuard{srv: s.srv, spent: c.spent, share: share}
		if c.body > 0 {
			if err := takeBoth(context.Background(), share, b, c.body, 0); err != nil {
				t.Fatal(name, err)
			}
			memWatch.bodies.Add(c.body)
			g.held = c.body
		}
		ri := &requestInfo{body: g, opts: &routeOptions{}}
		ri.opts.limits.extended = true
		release, err := s.srv.reserveResponse(context.WithValue(context.Background(), infoKey, ri), c.n)
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrOverloaded) {
			t.Errorf("%s: %v", name, err)
		}
		if all, part := b.used-c.others, share.used-c.others; all != c.all || part != c.part || Memory().Bodies-base != c.all {
			t.Errorf("%s: the request holds %d bytes of the budget and %d of the share, %d in Memory; want %d and %d", name, all, part, Memory().Bodies-base, c.all, c.part)
		}
		if release != nil {
			release()
		}
		g.release()
		giveBoth(share, b, c.others)
		if b.used != 0 || share.used != 0 || Memory().Bodies != base {
			t.Fatalf("%s: %d bytes of the budget and %d of the share are still taken (%d in Memory)", name, b.used, share.used, Memory().Bodies-base)
		}
	}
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
	// A response waits for room up to HTTP_QUEUE_TIMEOUT, with or without
	// HTTP_MAX_IN_FLIGHT. Bodies and files wait only with it, as in v1.2.0.
	waits := plainSettings()
	waits.HTTP.ResponseBudget, waits.HTTP.QueueTimeout = true, 250*time.Millisecond
	if st, err := resolve(waits); err != nil || st.responseWait != 250*time.Millisecond || st.queueTimeout != 0 {
		t.Errorf("without HTTP_MAX_IN_FLIGHT: %v, a response waits %s, a body %s", err, st.responseWait, st.queueTimeout)
	}
	waits.HTTP.MaxInFlight = 10
	if st, err := resolve(waits); err != nil || st.responseWait != 250*time.Millisecond || st.queueTimeout != 250*time.Millisecond {
		t.Errorf("with HTTP_MAX_IN_FLIGHT: %v, a response waits %s, a body %s", err, st.responseWait, st.queueTimeout)
	}
	// A negative wait that nothing read in v1.2.0 is still not an error.
	waits.HTTP.MaxInFlight, waits.HTTP.QueueTimeout = 0, -time.Second
	if st, err := resolve(waits); err != nil || st.responseWait != 0 {
		t.Errorf("a negative HTTP_QUEUE_TIMEOUT without HTTP_MAX_IN_FLIGHT: %v, %s", err, st.responseWait)
	}
	if st, err := resolve(plainSettings()); err != nil || st.responseWait != 0 {
		t.Errorf("without HTTP_RESPONSE_BUDGET a response waits %s: %v", st.responseWait, err)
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
