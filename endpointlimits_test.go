package dovela

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/rt"
)

// limitedEndpoint is one endpoint of an application that declares limits:
// what the manifest says about it, and its handler. Without a handler the
// endpoint has no route.
type limitedEndpoint struct {
	model.Endpoint
	handle func(http.ResponseWriter, *http.Request) error
}

// limitsApp is the application of eps, as generated code hands it to New.
func limitsApp(t *testing.T, eps ...limitedEndpoint) App {
	t.Helper()
	m := model.Manifest{Schema: 1, Generator: "dovela test", App: model.AppInfo{Name: "Limits", Version: "1.0.0", Module: "example.com/limits"},
		Simulation: model.Simulation{Safe: true}}
	var routes []Route
	for _, e := range eps {
		ep := e.Endpoint
		if ep.Security == "" {
			ep.Security = model.SecurityNone
		}
		if ep.Status == 0 {
			ep.Status = http.StatusOK
		}
		ep.Simulable = true
		m.Endpoints = append(m.Endpoints, ep)
		if e.handle != nil {
			routes = append(routes, Route{ID: ep.ID, Method: ep.Method, Path: ep.Path, Security: ep.Security, Handle: e.handle})
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return App{Manifest: b, Routes: routes}
}

// limitsServer serves eps, without the rate limit of the server.
func limitsServer(t *testing.T, eps []limitedEndpoint, opts ...Option) *Server {
	t.Helper()
	srv, err := New(limitsApp(t, eps...), append([]Option{quiet(), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// The endpoints of these tests: id is also the path. A nil handler of
// jsonEndpoint and uploadEndpoint reads the body as generated code does.
func plainEndpoint(id string, l *model.Limits, h func(http.ResponseWriter, *http.Request) error) limitedEndpoint {
	return limitedEndpoint{model.Endpoint{ID: id, Method: http.MethodGet, Path: "/" + id, Limits: l}, h}
}

func jsonEndpoint(id string, l *model.Limits, h func(http.ResponseWriter, *http.Request) error) limitedEndpoint {
	if h == nil {
		h = readNote
	}
	return limitedEndpoint{model.Endpoint{ID: id, Method: http.MethodPost, Path: "/" + id, Body: &model.TypeRef{Name: "Note", GoType: "notes.Note"}, Limits: l}, h}
}

func uploadEndpoint(id string, l *model.Limits, h func(http.ResponseWriter, *http.Request) error) limitedEndpoint {
	if h == nil {
		h = readCSV
	}
	return limitedEndpoint{model.Endpoint{ID: id, Method: http.MethodPost, Path: "/" + id, UploadTypes: []string{"text/csv"}, Limits: l}, h}
}

// readNote decodes a note, as generated code does, and answers the length of
// its text.
func readNote(w http.ResponseWriter, r *http.Request) error {
	var n struct {
		Text string `json:"text"`
	}
	if err := rt.DecodeJSON(r, &n); err != nil {
		return err
	}
	_, err := io.WriteString(w, strconv.Itoa(len(n.Text)))
	return err
}

// readCSV reads the file of the body, as generated code does, and answers
// its length.
func readCSV(w http.ResponseWriter, r *http.Request) error {
	var f Upload
	if err := ReadUpload(r, &f, "text/csv"); err != nil {
		return err
	}
	_, err := io.WriteString(w, strconv.Itoa(len(f.Data)))
	return err
}

// noteOf is the JSON of a note whose text has n bytes.
func noteOf(n int) string { return `{"text":"` + strings.Repeat("a", n) + `"}` }

// unsized hides the length of a body, which is then sent in chunks.
type unsized struct{ io.Reader }

// sendBody sends body to target of h, with its length when sized.
func sendBody(h http.Handler, target, contentType, body string, sized bool) *httptest.ResponseRecorder {
	var rd io.Reader = strings.NewReader(body)
	if !sized {
		rd = unsized{rd}
	}
	r := httptest.NewRequest(http.MethodPost, target, rd)
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// codeOf is the problem code of w, or "" when w is not a problem.
func codeOf(w *httptest.ResponseRecorder) string {
	var p problem
	if json.Unmarshal(w.Body.Bytes(), &p) != nil {
		return ""
	}
	return p.Code
}

// serveProto serves eps over proto ("HTTP/1.1", in clear, or "HTTP/2", over
// TLS) on a local port, and returns its base URL and a client for it.
func serveProto(t *testing.T, proto string, eps []limitedEndpoint, opts ...Option) (base string, client *http.Client) {
	t.Helper()
	if proto != "HTTP/2" {
		addr := serveOn(t, limitsServer(t, eps, opts...))
		client = &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{}}
		t.Cleanup(client.CloseIdleConnections)
		return "http://" + addr, client
	}
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	cert := writeCert(t, certFile, keyFile, 1, time.Now().Add(24*time.Hour))
	addr := serveOn(t, limitsServer(t, eps, append(opts, withTLS(certFile, keyFile))...))
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	client = &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true,
	}}
	t.Cleanup(client.CloseIdleConnections)
	base = "https://" + addr
	connect(t, client, base)
	return base, client
}

// connect opens the HTTP/2 connection that the requests of client share.
//
// net/http gives the TLS handshake the shortest of the read and write
// timeouts of the server. A test that sets one to a fifth of a second would
// fail with EOF or a broken pipe, before its endpoint is reached, when the
// machine is busy for that long during the handshake. So the connection is
// made here, trying again when the handshake was late, and the test then
// measures requests alone.
func connect(t *testing.T, client *http.Client, base string) {
	t.Helper()
	var err error
	for range 50 {
		var resp *http.Response
		if resp, err = client.Get(base + "/healthz"); err == nil {
			if textOf(t, resp); resp.StatusCode != http.StatusOK {
				t.Fatalf("connecting: %d", resp.StatusCode)
			}
			return
		}
	}
	t.Fatalf("connecting: %v", err)
}

var bothProtos = []string{"HTTP/1.1", "HTTP/2"}

// checkProto fails the test when resp did not come over proto.
func checkProto(t *testing.T, proto string, resp *http.Response) {
	t.Helper()
	if want := map[string]int{"HTTP/1.1": 1, "HTTP/2": 2}[proto]; resp.ProtoMajor != want {
		t.Fatalf("the response came over %s, want %s", resp.Proto, proto)
	}
}

// textOf reads the body of resp and closes it.
func textOf(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the response: %v", err)
	}
	return string(b)
}

// problemCode is the problem code of a response body.
func problemCode(body string) string {
	var p problem
	_ = json.Unmarshal([]byte(body), &p)
	return p.Code
}

func ms(n int64) *model.Limits { return &model.Limits{TimeoutMS: n} }

// untilDone answers 503 timeout once the time of the handler is up.
func untilDone(w http.ResponseWriter, r *http.Request) error {
	<-r.Context().Done()
	return r.Context().Err()
}

// The limits of the manifest become those of the route: the timeout of the
// handler, the deadlines, the write deadline that follows a longer timeout,
// and whether the route is extended.
func TestResolveLimits(t *testing.T) {
	t.Parallel()
	srv := limitsServer(t, nil) // 30s handler, 15s read, 35s write, 1 MiB bodies
	second := time.Second
	for _, c := range []struct {
		name string
		ep   model.Endpoint
		want routeLimits
	}{
		{"none", model.Endpoint{}, routeLimits{}},
		{"empty", model.Endpoint{Limits: &model.Limits{}}, routeLimits{}},
		{"shorter", model.Endpoint{Limits: ms(2000)}, routeLimits{handler: 2 * second}},
		{"equal", model.Endpoint{Limits: ms(30_000)}, routeLimits{handler: 30 * second}},
		{"longer", model.Endpoint{Limits: ms(300_000)}, routeLimits{handler: 300 * second, write: 305 * second, extended: true}},
		{"a millisecond longer", model.Endpoint{Limits: ms(30_001)}, routeLimits{handler: 30*second + time.Millisecond, write: 35*second + time.Millisecond, extended: true}},
		{"shorter with a write", model.Endpoint{Limits: &model.Limits{TimeoutMS: 2000, WriteTimeoutMS: 5000}}, routeLimits{handler: 2 * second, write: 5 * second}},
		{"write at the server's", model.Endpoint{Limits: &model.Limits{TimeoutMS: 2000, WriteTimeoutMS: 35_000}}, routeLimits{handler: 2 * second, write: 35 * second}},
		{"write over the server's", model.Endpoint{Limits: &model.Limits{TimeoutMS: 2000, WriteTimeoutMS: 35_001}}, routeLimits{handler: 2 * second, write: 35*second + time.Millisecond, extended: true}},
		{"longer with a write", model.Endpoint{Limits: &model.Limits{TimeoutMS: 120_000, WriteTimeoutMS: 180_000}}, routeLimits{handler: 120 * second, write: 180 * second, extended: true}},
		{"read within the server's", model.Endpoint{Body: &model.TypeRef{}, Limits: &model.Limits{TimeoutMS: 20_000, ReadTimeoutMS: 15_000}}, routeLimits{handler: 20 * second, read: 15 * second}},
		{"read over the server's", model.Endpoint{Body: &model.TypeRef{}, Limits: &model.Limits{TimeoutMS: 20_000, ReadTimeoutMS: 15_001}}, routeLimits{handler: 20 * second, read: 15*second + time.Millisecond, extended: true}},
		{"lower body", model.Endpoint{Body: &model.TypeRef{}, Limits: &model.Limits{MaxBodyBytes: 4096}}, routeLimits{body: 4096}},
		{"body at the server's", model.Endpoint{Body: &model.TypeRef{}, Limits: &model.Limits{MaxBodyBytes: 1 << 20}}, routeLimits{body: 1 << 20}},
		{"raised body", model.Endpoint{UploadTypes: []string{"text/csv"}, Limits: &model.Limits{MaxBodyBytes: 1<<20 + 1}}, routeLimits{body: 1<<20 + 1, extended: true}},
	} {
		c.ep.ID, c.ep.Security = "x", model.SecurityNone
		got, err := srv.resolveLimits(&c.ep)
		if err != nil || got != c.want {
			t.Errorf("%s: %+v, %v, want %+v", c.name, got, err, c.want)
		}
		o := &routeOptions{limits: got}
		wantHandler, wantWrite := 30*second, 35*second
		if c.want.handler > 0 {
			wantHandler = c.want.handler
		}
		if c.want.write > 0 {
			wantWrite = c.want.write
		}
		if srv.handlerTimeout(o) != wantHandler || srv.writeBound(o) != wantWrite {
			t.Errorf("%s: the handler gets %s and the response %s", c.name, srv.handlerTimeout(o), srv.writeBound(o))
		}
	}
	// Rate limits, one of each kind; with the setting off there are none.
	limited := &model.Endpoint{ID: "sessions.create", Security: model.SecurityAPIKey, Limits: &model.Limits{RateLimits: []model.RateLimit{
		{Requests: 5, WindowSeconds: 60, Burst: 7, By: model.RateByIP}, {Requests: 1000, WindowSeconds: 3600, Burst: 2, By: model.RateByCaller}}}}
	want := routeLimits{rates: routeRates{
		ip:     routeRate{RateLimit{5.0 / 60, 7}, "route:sessions.create:"},
		caller: routeRate{RateLimit{1000.0 / 3600, 2}, "route:sessions.create:"}}}
	if got, err := srv.resolveLimits(limited); err != nil || got != want {
		t.Errorf("rate limits: %+v, %v, want %+v", got, err, want)
	}
	if got, err := limitsServer(t, nil, withEndpointRateLimits(false)).resolveLimits(limited); err != nil || got != (routeLimits{}) {
		t.Errorf("with the setting off: %+v, %v", got, err)
	}
	// One that this runtime does not know is refused, never dropped.
	limited.Limits.RateLimits[0].By = "tenant"
	_, err := srv.resolveLimits(limited)
	if err == nil || !strings.Contains(err.Error(), "endpoint sessions.create: invalid limits in the manifest") || !strings.HasSuffix(err.Error(), "; regenerate the code") {
		t.Errorf("a rate limit: %v", err)
	}
}

// An endpoint with a shorter timeout is cut at its own, with the 503 of any
// timeout.
func TestEndpointTimeoutShorter(t *testing.T) {
	t.Parallel()
	work := func(w http.ResponseWriter, r *http.Request) error {
		select {
		case <-time.After(400 * time.Millisecond):
		case <-r.Context().Done():
			return r.Context().Err()
		}
		_, err := io.WriteString(w, "done")
		return err
	}
	srv := limitsServer(t, []limitedEndpoint{plainEndpoint("fast", ms(50), work), plainEndpoint("slow", nil, work)},
		withTimeouts(requestTimeouts{Handler: 30 * time.Second, Write: 35 * time.Second}))
	start := time.Now()
	w := do(srv.Handler(), "GET", "/fast", nil)
	if took := time.Since(start); w.Code != http.StatusServiceUnavailable || problemOf(t, w).Code != "timeout" || took < 50*time.Millisecond || took > 350*time.Millisecond {
		t.Errorf("%d %s after %s", w.Code, w.Body, took)
	}
	// The other endpoint keeps the time of the server.
	if w := do(srv.Handler(), "GET", "/slow", nil); w.Code != http.StatusOK || w.Body.String() != "done" {
		t.Errorf("an endpoint without a timeout: %d %s", w.Code, w.Body)
	}
}

// An endpoint with a longer timeout goes on after the timeout of the server,
// and its response is written after the write timeout of the server.
func TestEndpointTimeoutLonger(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("0123456789", 1000)
	work := func(w http.ResponseWriter, r *http.Request) error {
		select {
		case <-time.After(500 * time.Millisecond):
		case <-r.Context().Done():
			return r.Context().Err()
		}
		_, err := io.WriteString(w, body)
		return err
	}
	for _, proto := range bothProtos {
		base, client := serveProto(t, proto, []limitedEndpoint{plainEndpoint("long", ms(5000), work), plainEndpoint("short", nil, work)},
			withTimeouts(requestTimeouts{Handler: 100 * time.Millisecond, Write: 200 * time.Millisecond}))
		resp, err := client.Get(base + "/long")
		if err != nil {
			t.Fatalf("%s: %v", proto, err)
		}
		checkProto(t, proto, resp)
		if got := textOf(t, resp); resp.StatusCode != http.StatusOK || got != body {
			t.Errorf("%s: %d with %d bytes", proto, resp.StatusCode, len(got))
		}
		resp, err = client.Get(base + "/short")
		if err != nil {
			t.Fatalf("%s: without the directive: %v", proto, err)
		}
		if got := textOf(t, resp); resp.StatusCode != http.StatusServiceUnavailable || problemCode(got) != "timeout" {
			t.Errorf("%s: without the directive: %d %s", proto, resp.StatusCode, got)
		}
	}
}

// slowBody sends first, then rest after gap, as the body of a request.
func slowBody(first, rest string, gap time.Duration) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		_, _ = io.WriteString(pw, first)
		time.Sleep(gap)
		_, _ = io.WriteString(pw, rest)
		_ = pw.Close()
	}()
	return pr
}

// read= gives the body of the endpoint more time than the server gives every
// body; without it, a slow body is body_timeout, as always.
func TestEndpointReadTimeout(t *testing.T) {
	t.Parallel()
	note := noteOf(2000)
	for _, proto := range bothProtos {
		base, client := serveProto(t, proto, []limitedEndpoint{
			jsonEndpoint("patient", &model.Limits{TimeoutMS: 20_000, ReadTimeoutMS: 20_000}, nil),
			jsonEndpoint("strict", nil, nil),
			jsonEndpoint("tight", &model.Limits{TimeoutMS: 20_000, ReadTimeoutMS: 150}, nil),
		}, withTimeouts(requestTimeouts{Read: 250 * time.Millisecond}))
		post := func(path string, gap time.Duration) (int, string) {
			req, err := http.NewRequest(http.MethodPost, base+path, slowBody(note[:1000], note[1000:], gap))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", proto, path, err)
			}
			checkProto(t, proto, resp)
			return resp.StatusCode, textOf(t, resp)
		}
		if status, body := post("/patient", 800*time.Millisecond); status != http.StatusOK || body != "2000" {
			t.Errorf("%s: with read=: %d %s", proto, status, body)
		}
		if status, body := post("/strict", 800*time.Millisecond); status != http.StatusBadRequest || problemCode(body) != "body_timeout" {
			t.Errorf("%s: without read=: %d %s", proto, status, body)
		}
		// A shorter read= cuts a body that the server would have waited for.
		if status, body := post("/tight", 800*time.Millisecond); status != http.StatusBadRequest || problemCode(body) != "body_timeout" {
			t.Errorf("%s: with a short read=: %d %s", proto, status, body)
		}
	}
}

// The read deadline of the endpoint is for its body alone. Once the body was
// read, or when there is none, the deadline that passes must not end the
// request: over HTTP/1.1, net/http would take it for a client that left and
// cancel the handler.
func TestEndpointReadDeadlineOnlyWithBody(t *testing.T) {
	t.Parallel()
	alive := func(w http.ResponseWriter, r *http.Request) error {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return err
		}
		select {
		case <-time.After(600 * time.Millisecond):
		case <-r.Context().Done():
			_, err = io.WriteString(w, "canceled after the body: "+r.Context().Err().Error())
			return err
		}
		_, err = io.WriteString(w, "alive "+strconv.Itoa(len(b)))
		return err
	}
	for _, proto := range bothProtos {
		base, client := serveProto(t, proto, []limitedEndpoint{jsonEndpoint("import", &model.Limits{TimeoutMS: 10_000, ReadTimeoutMS: 150}, alive)})
		for name, body := range map[string]io.Reader{"a body read at once": strings.NewReader("0123456789"), "no body": http.NoBody, "a body in chunks": unsized{strings.NewReader("0123456789")}} {
			req, err := http.NewRequest(http.MethodPost, base+"/import", body)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("%s, %s: %v", proto, name, err)
			}
			checkProto(t, proto, resp)
			want := "alive 10"
			if body == http.NoBody {
				want = "alive 0"
			}
			if got := textOf(t, resp); resp.StatusCode != http.StatusOK || got != want {
				t.Errorf("%s, %s: %d %q, want %q", proto, name, resp.StatusCode, got, want)
			}
		}
	}
}

// A handler that answers without reading the body leaves net/http to read
// some of the rest of it before the answer is sent. That happens under the
// read deadline of the server again, not under the long one that the
// endpoint gave its body: a client that sent part of a body and then nothing
// gets its answer, and the connection is closed, in the time of the server.
func TestEndpointReadDeadlineRestored(t *testing.T) {
	t.Parallel()
	refuse := func(http.ResponseWriter, *http.Request) error { return errItemNotFound }
	for _, proto := range bothProtos {
		base, client := serveProto(t, proto, []limitedEndpoint{jsonEndpoint("import", &model.Limits{TimeoutMS: 60_000, ReadTimeoutMS: 60_000}, refuse)},
			withTimeouts(requestTimeouts{Read: 200 * time.Millisecond}))
		pr, pw := io.Pipe()
		go func() { _, _ = io.WriteString(pw, `{"text":"the rest never comes`) }()
		// The rest never comes. The pipe is closed in the end, so that a
		// client left waiting for its answer fails the test and does not
		// hold it.
		giveUp := time.AfterFunc(10*time.Second, func() { _ = pw.CloseWithError(io.ErrClosedPipe) })
		req, err := http.NewRequest(http.MethodPost, base+"/import", pr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		start := time.Now()
		resp, err := client.Do(req)
		took := time.Since(start)
		if err != nil {
			giveUp.Stop()
			_ = pw.Close()
			t.Fatalf("%s: no answer after %s: %v", proto, took, err)
		}
		checkProto(t, proto, resp)
		if got := textOf(t, resp); resp.StatusCode != http.StatusNotFound || problemCode(got) != "item_not_found" {
			t.Errorf("%s: %d %s", proto, resp.StatusCode, got)
		}
		if took > 3*time.Second {
			t.Errorf("%s: the answer took %s: the body kept the deadline of the endpoint", proto, took)
		}
		if proto == "HTTP/1.1" && !resp.Close {
			t.Errorf("%s: the connection stays open with a body that was not read", proto)
		}
		giveUp.Stop()
		_ = pw.Close()
	}
}

// The same over a raw connection: the answer arrives and the server closes
// the connection, with the client still holding its side open. An answer too
// long for the buffer of net/http is sent while it is written, which is when
// the rest of the body is read: the deadline of the server is back by then.
func TestEndpointReadDeadlineRestoredConnection(t *testing.T) {
	t.Parallel()
	short := func(http.ResponseWriter, *http.Request) error { return errItemNotFound }
	long := func(http.ResponseWriter, *http.Request) error {
		return fault.NotFound("item_not_found", strings.Repeat("The item does not exist. ", 400))
	}
	for name, refuse := range map[string]func(http.ResponseWriter, *http.Request) error{"a short answer": short, "a long answer": long} {
		addr := serveOn(t, limitsServer(t, []limitedEndpoint{jsonEndpoint("import", &model.Limits{TimeoutMS: 60_000, ReadTimeoutMS: 60_000}, refuse)},
			withTimeouts(requestTimeouts{Read: 200 * time.Millisecond})))
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		start := time.Now()
		if _, err := io.WriteString(conn, "POST /import HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n8\r\n{\"text\":\r\n"); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("%s: none after %s: %v", name, time.Since(start), err)
		}
		if got := textOf(t, resp); resp.StatusCode != http.StatusNotFound || problemCode(got) != "item_not_found" {
			t.Errorf("%s: %d %s", name, resp.StatusCode, got)
		}
		if _, err := br.ReadByte(); err != io.EOF {
			t.Errorf("%s: the connection is not closed: %v", name, err)
		}
		if took := time.Since(start); took > 3*time.Second {
			t.Errorf("%s: the connection was held for %s", name, took)
		}
	}
}

// write= shorter than the write timeout of the server cuts the response to a
// client that does not read it; a longer one lets a slow client have all of
// it.
func TestEndpointWriteTimeout(t *testing.T) {
	t.Parallel()
	const size = 48 << 20 // more than the buffers of a connection hold
	wrote := make(chan error, 2)
	flood := func(w http.ResponseWriter, r *http.Request) error {
		chunk := make([]byte, 64<<10)
		var err error
		for sent := 0; sent < size && err == nil; sent += len(chunk) {
			_, err = w.Write(chunk)
		}
		wrote <- err
		return nil
	}
	request := func(addr, path string) net.Conn {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if _, err := io.WriteString(conn, "GET "+path+" HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		return conn
	}

	// Shorter: the write of the handler fails at the deadline of the endpoint.
	addr := serveOn(t, limitsServer(t, []limitedEndpoint{plainEndpoint("cut", &model.Limits{TimeoutMS: 100, WriteTimeoutMS: 400}, flood)}))
	start := time.Now()
	request(addr, "/cut")
	select {
	case err := <-wrote:
		if took := time.Since(start); err == nil || took > 10*time.Second {
			t.Errorf("the response to a client that does not read: %v after %s", err, took)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the handler still writes to a client that does not read: the write deadline of the endpoint did not apply")
	}

	// Longer: a client that starts to read after the write timeout of the
	// server gets the whole response, and the same client is cut on an
	// endpoint without the directive.
	addr = serveOn(t, limitsServer(t, []limitedEndpoint{plainEndpoint("whole", &model.Limits{TimeoutMS: 150, WriteTimeoutMS: 30_000}, flood), plainEndpoint("plain", nil, flood)},
		withTimeouts(requestTimeouts{Handler: 100 * time.Millisecond, Write: 300 * time.Millisecond})))
	for path, whole := range map[string]bool{"/whole": true, "/plain": false} {
		conn := request(addr, path)
		time.Sleep(900 * time.Millisecond)
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		var n int64
		if err == nil {
			n, err = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		<-wrote
		if whole && (err != nil || n != size) {
			t.Errorf("%s: a slow client got %d of %d bytes: %v", path, n, size, err)
		}
		if !whole && err == nil && n == size {
			t.Errorf("%s: a slow client got the whole response after the write timeout of the server", path)
		}
	}
}

// lockStore records for how long each idempotency key is claimed.
type lockStore struct{ locks chan time.Duration }

func (s lockStore) Begin(_ context.Context, _ string, _ IdempotencyEntry, lock time.Duration) (IdempotencyEntry, bool, error) {
	s.locks <- lock
	return IdempotencyEntry{}, true, nil
}
func (lockStore) Complete(context.Context, string, IdempotencyEntry, time.Duration) error { return nil }
func (lockStore) Release(context.Context, string, string) error                           { return nil }

// The claim of an idempotency key lasts as long as a request of its endpoint
// may: the write bound of the endpoint. Without limits it is the write
// timeout of the server, as it always was.
func TestEndpointTimeoutIdempotencyLock(t *testing.T) {
	t.Parallel()
	eps := []limitedEndpoint{
		jsonEndpoint("plain", nil, nil),
		jsonEndpoint("short", ms(2000), nil),
		jsonEndpoint("long", ms(120_000), nil),
		jsonEndpoint("written", &model.Limits{TimeoutMS: 120_000, WriteTimeoutMS: 180_000}, nil),
		jsonEndpoint("quick", &model.Limits{TimeoutMS: 1000, WriteTimeoutMS: 2000}, nil),
	}
	for _, c := range []struct {
		ttl  time.Duration
		want map[string]time.Duration
	}{
		{24 * time.Hour, map[string]time.Duration{"plain": 35 * time.Second, "short": 35 * time.Second, "long": 125 * time.Second, "written": 180 * time.Second, "quick": 2 * time.Second}},
		// A claim never ends before the time that the handler has, whatever
		// the ttl: a retry would run the handler a second time.
		{time.Minute, map[string]time.Duration{"plain": 35 * time.Second, "long": 2 * time.Minute, "written": 2 * time.Minute}},
		{10 * time.Second, map[string]time.Duration{"plain": 30 * time.Second, "short": 10 * time.Second, "long": 2 * time.Minute, "quick": 2 * time.Second}},
	} {
		store := lockStore{locks: make(chan time.Duration, 1)}
		srv := limitsServer(t, eps, WithIdempotency(store, c.ttl))
		for id, want := range c.want {
			r := httptest.NewRequest(http.MethodPost, "/"+id, strings.NewReader(noteOf(3)))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Idempotency-Key", "key-"+id)
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", id, w.Code, w.Body)
			}
			if got := <-store.locks; got != want {
				t.Errorf("ttl %s, %s: the claim lasts %s, want %s", c.ttl, id, got, want)
			}
		}
	}
}

// Server.Invoke has no connection: the timeout of the endpoint is the time
// of its handler, and the deadlines are skipped.
func TestEndpointTimeoutInvoke(t *testing.T) {
	t.Parallel()
	srv := limitsServer(t, []limitedEndpoint{
		plainEndpoint("fast", &model.Limits{TimeoutMS: 50, WriteTimeoutMS: 100}, untilDone),
		jsonEndpoint("import", &model.Limits{TimeoutMS: 120_000, ReadTimeoutMS: 60_000}, nil),
	})
	start := time.Now()
	res, err := srv.Invoke(context.Background(), Call{Operation: "fast", Transport: "test"})
	if took := time.Since(start); err != nil || res.Status != http.StatusServiceUnavailable || problemCode(string(res.Body)) != "timeout" || took > 10*time.Second {
		t.Errorf("fast: %+v, %v, after %s", res, err, took)
	}
	res, err = srv.Invoke(context.Background(), Call{Operation: "import", Body: []byte(noteOf(7)), Transport: "test", RemoteAddr: "203.0.113.7:5000"})
	if err != nil || res.Status != http.StatusOK || string(res.Body) != "7" {
		t.Errorf("import: %+v, %v", res, err)
	}
}

// Simulations and the requests that the documentation sends have no
// connection either: the timeout applies, and nothing fails for lack of
// deadlines.
func TestEndpointTimeoutSimulation(t *testing.T) {
	t.Parallel()
	var left atomic.Int64 // what the handler had left, in nanoseconds
	remaining := func(w http.ResponseWriter, r *http.Request) error {
		d, _ := r.Context().Deadline()
		left.Store(int64(time.Until(d)))
		return readNote(w, r)
	}
	srv := limitsServer(t, []limitedEndpoint{
		plainEndpoint("fast", &model.Limits{TimeoutMS: 50, WriteTimeoutMS: 100}, untilDone),
		jsonEndpoint("import", &model.Limits{TimeoutMS: 20_000, ReadTimeoutMS: 20_000}, remaining),
		jsonEndpoint("long", &model.Limits{TimeoutMS: 600_000, ReadTimeoutMS: 600_000}, remaining),
	}, WithSimulator(&rollbackSim{}))
	simulate, sendDocs := srv.simulationFunc(), srv.sendFunc()
	if simulate == nil {
		t.Fatal("no simulations")
	}
	run := map[string]func(id string, req sim.Request) (*sim.Result, error){
		"simulated": func(id string, req sim.Request) (*sim.Result, error) { return simulate(context.Background(), id, req) },
		"sent": func(id string, req sim.Request) (*sim.Result, error) {
			return sendDocs(httptest.NewRequest("POST", "/_dovela/send", nil), id, req)
		},
	}
	for name, do := range run {
		start := time.Now()
		res, err := do("fast", sim.Request{})
		if took := time.Since(start); err != nil || res.Status != http.StatusServiceUnavailable || took > 10*time.Second {
			t.Errorf("%s, fast: %+v, %v, after %s", name, res, err, took)
		}
		res, err = do("import", sim.Request{Body: json.RawMessage(noteOf(5))})
		if err != nil || res.Status != http.StatusOK || string(res.Body) != "5" && res.BodyText != "5" {
			t.Errorf("%s, import: %+v, %v", name, res, err)
		}
		if d := time.Duration(left.Load()); d < 15*time.Second || d > 20*time.Second {
			t.Errorf("%s, import: the handler has %s, want the 20s of the endpoint", name, d)
		}
	}
	// A simulation never lasts longer than simulations may, whatever the
	// endpoint says.
	if res, err := simulate(context.Background(), "long", sim.Request{Body: json.RawMessage(noteOf(5))}); err != nil || res.Status != http.StatusOK {
		t.Fatalf("long: %+v, %v", res, err)
	}
	if d := time.Duration(left.Load()); d > sim.MaxDuration {
		t.Errorf("a simulation got %s, more than simulations may last", d)
	}
}

// The production warning of extended endpoints without a cap per client.
func TestExtendedEndpointWarning(t *testing.T) {
	t.Parallel()
	eps := []limitedEndpoint{
		jsonEndpoint("imports.create", &model.Limits{TimeoutMS: 600_000, ReadTimeoutMS: 600_000}, nil),
		plainEndpoint("reports.export", ms(300_000), untilDone),
		plainEndpoint("search", ms(2000), untilDone),
	}
	production := func(s *settings) { s.production = true }
	budget := withMemory(memoryConfig{bodyMemory: 4 << 20})
	const warning = "dovela: endpoint imports.create (and 1 more) lets a client hold a connection and body memory for up to 10m5s, and HTTP_MAX_IN_FLIGHT_PER_CLIENT is off: one client can fill the share of the body budget that such endpoints use"
	logged := func(eps []limitedEndpoint, opts ...Option) string {
		logs := &syncBuffer{}
		if _, err := New(limitsApp(t, eps...), append([]Option{WithLogger(slog.New(slog.NewTextHandler(logs, nil))), withRateLimit(0, 0), budget}, opts...)...); err != nil {
			t.Fatal(err)
		}
		return logs.String()
	}
	if got := logged(eps, production); !strings.Contains(got, warning) || strings.Count(got, "HTTP_MAX_IN_FLIGHT_PER_CLIENT") != 1 {
		t.Errorf("in production: %s", got)
	}
	if got := logged(eps[:1], production); !strings.Contains(got, "dovela: endpoint imports.create lets a client hold") {
		t.Errorf("one endpoint: %s", got)
	}
	if got := logged(eps, production, withMaxInFlightPerClient(20)); strings.Contains(got, "HTTP_MAX_IN_FLIGHT_PER_CLIENT") {
		t.Errorf("with the cap: %s", got)
	}
	if got := logged(eps); strings.Contains(got, "HTTP_MAX_IN_FLIGHT_PER_CLIENT") {
		t.Errorf("outside production: %s", got)
	}
	if got := logged(eps[2:], production); strings.Contains(got, "HTTP_MAX_IN_FLIGHT_PER_CLIENT") {
		t.Errorf("without an extended endpoint: %s", got)
	}
	// An endpoint that only raises its body holds its room for the time of
	// the server.
	raised := []limitedEndpoint{uploadEndpoint("avatars.put", &model.Limits{MaxBodyBytes: 2 << 20}, nil)}
	if got := logged(raised, production); !strings.Contains(got, "dovela: endpoint avatars.put lets a client hold a connection and body memory for up to 35s,") {
		t.Errorf("a raised body: %s", got)
	}
}
