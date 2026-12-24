package dovela

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/rt"
)

const responsesManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Responses", "version": "1.0.0", "module": "example.com/responses"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "r.json", "method": "GET", "path": "/json", "summary": "Answers JSON.", "security": "none", "status": 200},
    {"id": "r.file", "method": "GET", "path": "/file", "summary": "Answers a file.", "security": "none", "status": 200, "file_types": ["text/csv"]},
    {"id": "r.raw", "method": "GET", "path": "/raw", "summary": "Writes a status by itself.", "security": "none", "status": 200},
    {"id": "r.body", "method": "POST", "path": "/body", "summary": "Reads a body.", "security": "none", "status": 204}
  ]
}`

// responsesApp answers, as generated code does, with the status and headers
// in the query (status, cl for a Content-Length, location) and a body of n
// bytes, or none for n=0.
func responsesApp(t *testing.T, opts ...Option) *Server {
	t.Helper()
	reply := func(r *http.Request) (int, http.Header, int) {
		q := r.URL.Query()
		status, _ := strconv.Atoi(q.Get("status"))
		n, _ := strconv.Atoi(q.Get("n"))
		h := http.Header{}
		if cl := q.Get("cl"); cl != "" {
			h.Set("Content-Length", cl)
		}
		if loc := q.Get("location"); loc != "" {
			h.Set("Location", loc)
		}
		return status, h, n
	}
	routes := []Route{
		{ID: "r.json", Method: "GET", Path: "/json", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			status, h, n := reply(r)
			var body any = struct{ Text string }{}
			if n > 0 {
				body = struct{ Text string }{strings.Repeat("x", n)}
			}
			return rt.WriteResponse(w, http.StatusOK, status, h, body)
		}},
		{ID: "r.file", Method: "GET", Path: "/file", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			status, h, n := reply(r)
			var f File
			if n > 0 {
				f = File{ContentType: "text/csv", Data: []byte(strings.Repeat("x", n))}
			}
			return ServeFile(w, r, http.StatusOK, status, h, f, "text/csv")
		}},
		{ID: "r.raw", Method: "GET", Path: "/raw", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			status, _, _ := reply(r)
			w.WriteHeader(status)
			return nil
		}},
		{ID: "r.body", Method: "POST", Path: "/body", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			var in struct{ Text string }
			if err := rt.DecodeJSON(r, &in); err != nil {
				return err
			}
			return rt.WriteEmpty(w, http.StatusNoContent)
		}},
	}
	srv, err := New(App{Manifest: []byte(responsesManifest), Routes: routes}, append([]Option{quiet(), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// fetch sends GET path to the server over a real connection, without
// following redirects, and reads the whole body.
func fetch(t *testing.T, base, path string) (*http.Response, string, error) {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(base + path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

// A status over 999 is not an HTTP status. net/http panics on it after the
// logs have counted it as written, and the client used to get a 200 with an
// empty or cut body. It is now a 500 problem, as a 1xx status is; statuses
// up to 999 are sent as before.
func TestResponseStatusOver999(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(responsesApp(t).Handler())
	defer ts.Close()
	for _, path := range []string{
		"/json?status=1000", "/json?status=1000&n=5000", "/json?status=5000",
		"/file?status=1000&n=100", "/file?status=5000&n=100",
		// A route that writes the status by itself: the recovery answers 500.
		"/raw?status=1000",
	} {
		resp, body, err := fetch(t, ts.URL, path)
		if err != nil || resp.StatusCode != 500 || !strings.Contains(body, `"internal_error"`) {
			t.Errorf("%s: %d %q %v", path, resp.StatusCode, body, err)
		}
	}
	for path, want := range map[string]int{
		"/json?status=299&n=10": 299, "/json?status=999&n=10": 999, "/json?status=599&n=3000": 599,
		"/file?status=299&n=10": 299, "/file?status=999&n=10": 999,
		"/raw?status=599": 599,
	} {
		resp, body, err := fetch(t, ts.URL, path)
		if err != nil || resp.StatusCode != want || strings.Contains(body, "internal_error") {
			t.Errorf("%s: %d %q %v", path, resp.StatusCode, body, err)
		}
	}
}

// A Content-Length that the handler sets on a response without a body (a
// redirect with a zero body, 205) is dropped: the client would wait for
// bytes that never come. The other headers stay, and 304 keeps its length,
// which may describe the representation.
func TestEmptyResponseDropsContentLength(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(responsesApp(t).Handler())
	defer ts.Close()
	for _, route := range []string{"/json", "/file"} {
		for _, status := range []int{301, 302, 303, 307, 308, 205, 204} {
			path := route + "?status=" + strconv.Itoa(status) + "&cl=10&location=/elsewhere"
			resp, body, err := fetch(t, ts.URL, path)
			if err != nil || resp.StatusCode != status || body != "" {
				t.Errorf("%s: %d %q %v", path, resp.StatusCode, body, err)
			}
			if status != 204 && status != 205 && resp.Header.Get("Location") != "/elsewhere" {
				t.Errorf("%s: Location %q", path, resp.Header.Get("Location"))
			}
			if cl := resp.Header.Get("Content-Length"); cl == "10" {
				t.Errorf("%s: Content-Length %q", path, cl)
			}
		}
		// A redirect with a body is unchanged: its length is that of the body.
		path := route + "?status=303&n=4&location=/elsewhere"
		if resp, body, err := fetch(t, ts.URL, path); err != nil || resp.StatusCode != 303 || body == "" {
			t.Errorf("%s: %d %q %v", path, resp.StatusCode, body, err)
		}
	}
	srv := responsesApp(t)
	for _, route := range []string{"/json", "/file"} {
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, httptest.NewRequest("GET", route+"?status=304&cl=10", nil))
		if w.Code != 304 || w.Header().Get("Content-Length") != "10" {
			t.Errorf("%s 304: %d %v", route, w.Code, w.Header())
		}
	}
}

// observed sends the end of every request to events.
func observed(events chan<- RequestEvent) Option {
	return WithObserver(Observer{RequestEnd: func(_ context.Context, e RequestEvent) { events <- e }})
}

// A client that goes away while its file waits for room in the memory
// budget is a request closed by the client (499), not a refusal for memory;
// a request whose time is up while it waits gets 503 timeout. Neither counts
// in Memory().Refused, and no room is left taken. With no room in time, the
// refusal is the same as before.
func TestServeFileWaitEndsWithRequest(t *testing.T) {
	events := make(chan RequestEvent, 4)
	srv := responsesApp(t, withMemory(memoryConfig{bodyMemory: 1000}), withMaxInFlight(0, 5*time.Second),
		withTimeouts(requestTimeouts{Handler: 100 * time.Millisecond}), observed(events))
	if err := srv.bodies.take(context.Background(), 1000, 0); err != nil {
		t.Fatal(err)
	}
	defer srv.bodies.give(1000)

	refused := Memory().Refused
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	w := httptest.NewRecorder()
	start := time.Now()
	srv.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/file?n=500", nil).WithContext(ctx))
	if e := <-events; e.Status != 499 || e.Code != "client_closed_request" || w.Body.Len() != 0 || time.Since(start) > 2*time.Second {
		t.Errorf("client gone: %+v %q after %v", e, w.Body, time.Since(start))
	}
	if Memory().Refused != refused {
		t.Errorf("a client that left counted as refused for memory")
	}

	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/file?n=500", nil))
	if e := <-events; w.Code != 503 || e.Code != "timeout" || !strings.Contains(w.Body.String(), `"timeout"`) {
		t.Errorf("time up: %d %+v %q", w.Code, e, w.Body)
	}
	if Memory().Refused != refused {
		t.Errorf("a request whose time was up counted as refused for memory")
	}
	if srv.bodies.used != 1000 {
		t.Errorf("room left taken: %d", srv.bodies.used)
	}
}

// No room within HTTP_QUEUE_TIMEOUT is still a refusal for memory: 503
// overloaded, counted in Memory().Refused.
func TestServeFileNoRoomStillRefused(t *testing.T) {
	srv := responsesApp(t, withMemory(memoryConfig{bodyMemory: 1000}), withMaxInFlight(0, 20*time.Millisecond))
	if err := srv.bodies.take(context.Background(), 1000, 0); err != nil {
		t.Fatal(err)
	}
	defer srv.bodies.give(1000)
	refused := Memory().Refused
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/file?n=500", nil))
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"overloaded"`) || w.Header().Get("Retry-After") == "" {
		t.Errorf("no room: %d %v %q", w.Code, w.Header(), w.Body)
	}
	if Memory().Refused != refused+1 {
		t.Errorf("refused %d, want %d", Memory().Refused, refused+1)
	}
}

// A body that waits for room in the budget when its client goes away is
// answered as a closed request (499), not as overloaded or invalid JSON, and
// is not counted as refused for memory. With no room in time, it is refused
// as before.
func TestBodyWaitEndsWithRequest(t *testing.T) {
	events := make(chan RequestEvent, 4)
	srv := responsesApp(t, withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 5*time.Second), observed(events))
	if err := srv.bodies.take(context.Background(), 1<<20, 0); err != nil {
		t.Fatal(err)
	}
	refused := Memory().Refused
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	r := httptest.NewRequest("POST", "/body", strings.NewReader(`{"Text":"hello"}`)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	if e := <-events; e.Status != 499 || e.Code != "client_closed_request" || w.Body.Len() != 0 {
		t.Errorf("client gone: %+v %q", e, w.Body)
	}
	if Memory().Refused != refused {
		t.Errorf("a client that left counted as refused for memory")
	}
	srv.bodies.give(1 << 20)

	// No room in time: 503 overloaded, counted.
	srv = responsesApp(t, withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 20*time.Millisecond))
	if err := srv.bodies.take(context.Background(), 1<<20, 0); err != nil {
		t.Fatal(err)
	}
	defer srv.bodies.give(1 << 20)
	r = httptest.NewRequest("POST", "/body", strings.NewReader(`{"Text":"hello"}`))
	r.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"overloaded"`) || Memory().Refused != refused+1 {
		t.Errorf("no room: %d %q refused %d", w.Code, w.Body, Memory().Refused-refused)
	}
}

// The error of a body read that ended with its context reaches the handler
// as such: errors.Is finds it.
func TestBodyWaitErrorIsContext(t *testing.T) {
	srv := responsesApp(t, withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 5*time.Second))
	if err := srv.bodies.take(context.Background(), 1<<20, 0); err != nil {
		t.Fatal(err)
	}
	defer srv.bodies.give(1 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("POST", "/body", strings.NewReader(`{}`)).WithContext(ctx)
	g := srv.guardBody(httptest.NewRecorder(), r)
	if _, err := io.ReadAll(g); !errors.Is(err, context.Canceled) {
		t.Errorf("read: %v", err)
	}
}
