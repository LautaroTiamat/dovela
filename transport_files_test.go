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
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/respond"
	"github.com/LautaroTiamat/dovela/rt"
)

// transferManifest has an upload behind an API key, a file, a file answered
// to a POST (for idempotency) and a file response written by hand.
const transferManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Transfer", "version": "1.0.0", "module": "example.com/transfer"},
  "security": {"api_key_header": "X-API-Key"},
  "endpoints": [
    {"id": "files.put", "method": "POST", "path": "/files", "summary": "Takes a file.", "security": "apikey", "status": 200, "upload_types": ["text/csv", "text/plain"]},
    {"id": "files.get", "method": "GET", "path": "/files/{id}", "summary": "Returns a file.", "security": "none", "status": 200, "file_types": ["text/csv", "text/html"],
     "params": [{"name": "id", "in": "path", "field": "ID", "schema": {"type": "string"}, "required": true}],
     "responses": [{"status": 200, "description": "The file.", "headers": [{"name": "ETag"}]}]},
    {"id": "files.make", "method": "POST", "path": "/files/make", "summary": "Makes a file.", "security": "none", "status": 200, "file_types": ["text/csv"]},
    {"id": "files.raw", "method": "GET", "path": "/raw", "summary": "Writes a file by hand.", "security": "none", "status": 200, "file_types": ["text/csv"]}
  ]
}`

// transfer is the application of transferManifest.
type transfer struct {
	srv *Server
	// reply is what files.get and files.make answer.
	reply func(r *http.Request) fileReply
	// puts and gets count the handlers that ran; seen is the last request
	// of a file operation.
	puts, gets atomic.Int64
	seen       atomic.Pointer[http.Request]
}

func transferApp(t testing.TB, opts ...Option) *transfer {
	t.Helper()
	a := &transfer{reply: func(*http.Request) fileReply {
		return fileReply{file: File{Name: "a.csv", ContentType: "text/csv", Data: []byte("id\n1\n")}}
	}}
	file := func(types ...string) func(w http.ResponseWriter, r *http.Request) error {
		return func(w http.ResponseWriter, r *http.Request) error {
			a.gets.Add(1)
			a.seen.Store(r)
			f := a.reply(r)
			return ServeFile(w, r, http.StatusOK, f.status, f.header, f.file, types...)
		}
	}
	routes := []Route{
		{ID: "files.put", Method: "POST", Path: "/files", Security: "apikey", Handle: func(w http.ResponseWriter, r *http.Request) error {
			var up Upload
			if err := ReadUpload(r, &up, "text/csv", "text/plain"); err != nil {
				return err
			}
			a.puts.Add(1)
			return rt.WriteJSON(w, http.StatusOK, uploaded{Name: up.Name, Type: up.ContentType, Data: string(up.Data)})
		}},
		{ID: "files.get", Method: "GET", Path: "/files/{id}", Security: "none", Handle: file("text/csv", "text/html")},
		{ID: "files.make", Method: "POST", Path: "/files/make", Security: "none", Handle: file("text/csv")},
		{ID: "files.raw", Method: "GET", Path: "/raw", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			// What no part of this runtime does: a file in two writes.
			w.Header().Set("Content-Type", "text/csv")
			w.Header().Set("Content-Disposition", `attachment; filename="raw.csv"`)
			if r.URL.Query().Get("length") != "" {
				w.Header().Set("Content-Length", "10")
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("id\n"))
			_, _ = w.Write([]byte("1\n"))
			return nil
		}},
	}
	srv, err := New(App{Manifest: []byte(transferManifest), Routes: routes}, append([]Option{quiet(), withAPIKeys(testKey), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	a.srv = srv
	return a
}

// put calls files.put with the API key.
func (a *transfer) put(ctx context.Context, c Call) *Result {
	c.Operation = "files.put"
	if c.Header == nil {
		c.Header = http.Header{}
	}
	if c.Header.Get("X-Api-Key") == "" {
		c.Header.Set("X-Api-Key", testKey)
	}
	res, err := a.srv.Invoke(ctx, c)
	if err != nil {
		panic(err)
	}
	return res
}

func uploadedIn(t *testing.T, res *Result) uploaded {
	t.Helper()
	var u uploaded
	if err := json.Unmarshal(res.Body, &u); err != nil || res.Status != 200 {
		t.Fatalf("not what the handler got: %d %q", res.Status, res.Body)
	}
	return u
}

func codeOf(res *Result) string {
	if p := res.Problem(); p != nil {
		return fmt.Sprintf("%d %s", p.Status, p.Code)
	}
	return fmt.Sprintf("%d", res.Status)
}

// bodyUsed is the room taken in the body budget of srv.
func bodyUsed(srv *Server) int64 {
	srv.bodies.mu.Lock()
	defer srv.bodies.mu.Unlock()
	return srv.bodies.used
}

// An upload given to Invoke reaches the handler as one sent over HTTP does:
// the bytes, the type normalized and the name cleaned; and it is refused with
// the same problems.
func TestInvokeUpload(t *testing.T) {
	t.Parallel()
	a := transferApp(t, withMaxBodyBytes(1000), withMemory(memoryConfig{bodyMemory: 1 << 20}))
	ctx := t.Context()

	got := uploadedIn(t, a.put(ctx, Call{Upload: &Upload{ContentType: "text/csv; charset=UTF-8", Name: `C:\tmp\..\informe año` + "\x00" + `.csv`, Data: []byte("id\n1\n")}}))
	if got.Name != "informe año_.csv" || got.Type != "text/csv; charset=UTF-8" || got.Data != "id\n1\n" {
		t.Errorf("upload: %+v", got)
	}
	// A name keeps its end, cleaned: the base name and the extension.
	long := strings.Repeat("d/", 1<<19) + strings.Repeat("n", 2000) + ".csv"
	if got := uploadedIn(t, a.put(ctx, Call{Upload: &Upload{ContentType: "text/csv", Name: long, Data: []byte("x")}})); got.Name != respond.FileName(long[len(long)-1024:]) || len(got.Name) != 255 {
		t.Errorf("long name: %d bytes %q", len(got.Name), got.Name)
	}
	if got := uploadedIn(t, a.put(ctx, Call{Upload: &Upload{ContentType: "text/plain", Data: []byte("x")}})); got.Name != "" || got.Type != "text/plain" {
		t.Errorf("no name: %+v", got)
	}

	for name, tc := range map[string]struct {
		call Call
		want string
	}{
		"undeclared type":  {Call{Upload: &Upload{ContentType: "text/html", Data: []byte("x")}}, "415 unsupported_upload_type"},
		"no type":          {Call{Upload: &Upload{Data: []byte("x")}}, "415 unsupported_upload_type"},
		"malformed type":   {Call{Upload: &Upload{ContentType: "text/csv; =", Data: []byte("x")}}, "415 unsupported_upload_type"},
		"type of 256":      {Call{Upload: &Upload{ContentType: "text/csv; a=" + strings.Repeat("b", 244), Data: []byte("x")}}, "415 unsupported_upload_type"},
		"empty":            {Call{Upload: &Upload{ContentType: "text/csv"}}, "400 body_required"},
		"empty, not nil":   {Call{Upload: &Upload{ContentType: "text/csv", Data: []byte{}}}, "400 body_required"},
		"over the limit":   {Call{Upload: &Upload{ContentType: "text/csv", Data: bytes.Repeat([]byte("x"), 1001)}}, "413 body_too_large"},
		"at the limit":     {Call{Upload: &Upload{ContentType: "text/csv", Data: bytes.Repeat([]byte("x"), 1000)}}, "200"},
		"type of 255":      {Call{Upload: &Upload{ContentType: "text/csv; a=" + strings.Repeat("b", 243), Data: []byte("x")}}, "200"},
		"encoded":          {Call{Header: http.Header{"Content-Encoding": {"gzip"}}, Upload: &Upload{ContentType: "text/csv", Data: []byte("x")}}, "415 unsupported_content_encoding"},
		"wrong credential": {Call{Header: http.Header{"X-Api-Key": {"no"}}, Upload: &Upload{ContentType: "text/csv", Data: []byte("x")}}, "401 invalid_api_key"},
	} {
		if got := codeOf(a.put(ctx, tc.call)); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}

	// The headers of the call never choose the file's type or name, and Body
	// is not the file.
	res := a.put(ctx, Call{
		Header: http.Header{"Content-Type": {"text/plain"}, "Content-Disposition": {`attachment; filename="forged.txt"`}},
		Body:   []byte("not the file"),
		Upload: &Upload{ContentType: "text/csv", Data: []byte("id\n")},
	})
	if got := uploadedIn(t, res); got.Name != "" || got.Type != "text/csv" || got.Data != "id\n" {
		t.Errorf("headers of the call chose the file: %+v", got)
	}
	if used := bodyUsed(a.srv); used != 0 {
		t.Errorf("room left taken in the body budget: %d", used)
	}
}

// probeBody is an UploadBody that tells how it was read.
type probeBody struct {
	r     io.Reader
	reads atomic.Int64
	bytes atomic.Int64
	// each runs before every Read.
	each func(n int64)
}

func (p *probeBody) Read(b []byte) (int, error) {
	if p.each != nil {
		p.each(p.reads.Load())
	}
	p.reads.Add(1)
	n, err := p.r.Read(b)
	p.bytes.Add(int64(n))
	return n, err
}

// errAfter reads data and then fails with err.
type errAfter struct {
	data []byte
	err  error
}

func (e *errAfter) Read(p []byte) (int, error) {
	if len(e.data) == 0 {
		return 0, e.err
	}
	n := copy(p, e.data)
	e.data = e.data[n:]
	return n, nil
}

// An UploadBody is read only once the caller may send the file, through the
// guard of bodies, and its errors are the ones of an HTTP body.
func TestInvokeUploadBody(t *testing.T) {
	events := make(chan RequestEvent, 16)
	a := transferApp(t, withMaxBodyBytes(64<<10), withMemory(memoryConfig{bodyMemory: 1 << 20}), observed(events), withRateLimit(0.001, 2))
	ctx := t.Context()
	csv := &Upload{ContentType: "text/csv", Name: "a.csv", Data: []byte("ignored")}
	event := func() RequestEvent {
		t.Helper()
		select {
		case e := <-events:
			return e
		case <-time.After(5 * time.Second):
			t.Fatal("no request event")
			return RequestEvent{}
		}
	}

	// Read after authentication, in the budget while it is read.
	var during int64
	content := bytes.Repeat([]byte("0123456789abcdef"), 2<<10) // 32 KiB
	body := &probeBody{r: bytes.NewReader(content)}
	body.each = func(int64) {
		if body.bytes.Load() >= 16<<10 && during == 0 {
			during = bodyUsed(a.srv)
		}
	}
	got := uploadedIn(t, a.put(ctx, Call{Upload: csv, UploadBody: body}))
	if got.Data != string(content) || got.Name != "a.csv" {
		t.Errorf("the handler got %d bytes as %q", len(got.Data), got.Name)
	}
	if during < 16<<10 || during > 1<<20 || bodyUsed(a.srv) != 0 {
		t.Errorf("body budget: %d while reading, %d after", during, bodyUsed(a.srv))
	}
	event()

	// Never read for a caller that is refused.
	for name, tc := range map[string]struct {
		call Call
		want string
	}{
		"no credential":    {Call{Header: http.Header{"X-Api-Key": {"wrong"}}, Upload: csv}, "401 invalid_api_key"},
		"undeclared type":  {Call{Upload: &Upload{ContentType: "image/png"}}, "415 unsupported_upload_type"},
		"no type":          {Call{Upload: &Upload{}}, "415 unsupported_upload_type"},
		"content encoding": {Call{Header: http.Header{"Content-Encoding": {"br"}}, Upload: csv}, "415 unsupported_content_encoding"},
	} {
		body := &probeBody{r: strings.NewReader("id\n")}
		tc.call.UploadBody = body
		if got := codeOf(a.put(ctx, tc.call)); got != tc.want || body.reads.Load() != 0 || a.puts.Load() != 1 {
			t.Errorf("%s: %s after %d reads, want %s and none", name, got, body.reads.Load(), tc.want)
		}
		event()
	}
	// The rate limit per IP: two calls of this address pass, the third does not.
	limited := Call{RemoteAddr: "198.51.100.9:4000", Upload: csv}
	for i := range 3 {
		body := &probeBody{r: strings.NewReader("id\n")}
		limited.UploadBody = body
		want, reads := "200", true
		if i == 2 {
			want, reads = "429 rate_limited", false
		}
		if got := codeOf(a.put(ctx, limited)); got != want || (body.reads.Load() > 0) != reads {
			t.Errorf("call %d of a limited address: %s after %d reads", i, got, body.reads.Load())
		}
		event()
	}
	// Memory pressure: refused before anything is read.
	a.srv.mem.limit = 1 // as if it watched
	memWatch.pressure.Store(true)
	body = &probeBody{r: strings.NewReader("id\n")}
	if got := codeOf(a.put(ctx, Call{Upload: csv, UploadBody: body})); got != "503 overloaded" || body.reads.Load() != 0 {
		t.Errorf("under pressure: %s after %d reads", got, body.reads.Load())
	}
	memWatch.pressure.Store(false)
	a.srv.mem.limit = 0
	event()

	// Over the limit: at most one byte more than the limit is asked for.
	body = &probeBody{r: bytes.NewReader(make([]byte, 1<<20))}
	if got := codeOf(a.put(ctx, Call{Upload: csv, UploadBody: body})); got != "413 body_too_large" || body.bytes.Load() > 64<<10+1 {
		t.Errorf("over the limit: %s after %d bytes", got, body.bytes.Load())
	}
	if e := event(); e.Status != 413 {
		t.Errorf("over the limit: %+v", e)
	}

	// A file that stops arriving, as a transport reports it.
	slow := fmt.Errorf("transport: the file did not arrive: %w", os.ErrDeadlineExceeded)
	if got := codeOf(a.put(ctx, Call{Upload: csv, UploadBody: &errAfter{data: []byte("id\n"), err: slow}})); got != "400 body_timeout" {
		t.Errorf("a slow file: %s", got)
	}
	if e := event(); e.Status != 400 || e.Code != "body_timeout" {
		t.Errorf("a slow file: %+v", e)
	}
	// Any other failure: the handler never gets part of a file.
	if got := codeOf(a.put(ctx, Call{Upload: csv, UploadBody: &errAfter{data: []byte("id\n"), err: errors.New("connection reset")}})); got != "400 invalid_input" {
		t.Errorf("a broken file: %s", got)
	}
	event()
	// The caller left: the context is canceled and the read says so.
	gone, cancel := context.WithCancel(ctx)
	left := &probeBody{r: &errAfter{data: []byte("id\n"), err: context.Canceled}}
	left.each = func(n int64) {
		if n == 1 {
			cancel()
		}
	}
	res := a.put(gone, Call{Upload: csv, UploadBody: left})
	if e := event(); e.Status != 499 || e.Code != "client_closed_request" || res.Status != 499 {
		t.Errorf("a caller that left: %+v, result %d", e, res.Status)
	}
	// An end without bytes.
	if got := codeOf(a.put(ctx, Call{Upload: csv, UploadBody: strings.NewReader("")})); got != "400 body_required" {
		t.Errorf("an empty file: %s", got)
	}
	if a.puts.Load() != 3 || bodyUsed(a.srv) != 0 {
		t.Errorf("the handler ran %d times; %d bytes left taken", a.puts.Load(), bodyUsed(a.srv))
	}
}

// An UploadBody alone is not an upload: the call is refused as before.
func TestInvokeUploadBodyNeedsUpload(t *testing.T) {
	t.Parallel()
	a := transferApp(t)
	body := &probeBody{r: strings.NewReader("id\n")}
	res, err := a.srv.Invoke(t.Context(), Call{Operation: "files.put", Header: http.Header{"X-Api-Key": {testKey}, "Content-Type": {"text/csv"}}, UploadBody: body})
	if !errors.Is(err, ErrUploadOperation) || res != nil || a.puts.Load() != 0 || body.reads.Load() != 0 {
		t.Errorf("Invoke: %v %v, runs %d, reads %d", res, err, a.puts.Load(), body.reads.Load())
	}
	// And a file operation without a sink, whatever else the call brings.
	res, err = a.srv.Invoke(t.Context(), Call{Operation: "files.get", Path: map[string]string{"id": "1"}, Upload: &Upload{ContentType: "text/csv"}})
	if !errors.Is(err, ErrFileOperation) || res != nil || a.gets.Load() != 0 {
		t.Errorf("Invoke: %v %v, runs %d", res, err, a.gets.Load())
	}
	// Operations without a file or an upload ignore the new fields.
	srv := notesServer(t, nil)
	called := false
	res, err = srv.Invoke(t.Context(), Call{Operation: "notes.special", Upload: &Upload{ContentType: "text/csv", Data: []byte("x")}, UploadBody: body,
		FileSink: func(http.Header, File) error { called = true; return nil }})
	if err != nil || res.Status != 200 || called || body.reads.Load() != 0 {
		t.Errorf("an operation without files: %v %v, sink %v", res, err, called)
	}
}

// Idempotency keys work for uploads through Invoke as over HTTP: the same
// file is replayed, another file, type or name with the same key is refused.
func TestInvokeUploadIdempotent(t *testing.T) {
	t.Parallel()
	a := transferApp(t, WithIdempotency(nil, 0))
	ctx := t.Context()
	send := func(key string, up Upload, stream bool) *Result {
		c := Call{Header: http.Header{"Idempotency-Key": {key}}, Upload: &up}
		if stream {
			c.UploadBody, c.Upload.Data = bytes.NewReader(up.Data), nil
		}
		return a.put(ctx, c)
	}
	for _, stream := range []bool{false, true} {
		key := fmt.Sprintf("k-%v", stream)
		file := Upload{ContentType: "text/csv", Name: "a.csv", Data: []byte("id\n1\n")}
		runs := a.puts.Load()
		first, again := send(key, file, stream), send(key, file, stream)
		if first.Status != 200 || again.Status != 200 || again.Header.Get("Idempotent-Replayed") != "true" || !bytes.Equal(first.Body, again.Body) || a.puts.Load() != runs+1 {
			t.Errorf("stream %v: replay %d %d %v, runs %d", stream, first.Status, again.Status, again.Header, a.puts.Load()-runs)
		}
		// The same key arrives the other way too: it is the same request.
		if other := send(key, file, !stream); other.Header.Get("Idempotent-Replayed") != "true" {
			t.Errorf("stream %v: the same file given the other way: %s", stream, codeOf(other))
		}
		for name, other := range map[string]Upload{
			"another file": {ContentType: "text/csv", Name: "a.csv", Data: []byte("id\n2\n")},
			"another type": {ContentType: "text/plain", Name: "a.csv", Data: []byte("id\n1\n")},
			"another name": {ContentType: "text/csv", Name: "b.csv", Data: []byte("id\n1\n")},
		} {
			if got := codeOf(send(key, other, stream)); got != "422 idempotency_key_reused" {
				t.Errorf("stream %v, %s: %s", stream, name, got)
			}
		}
		if a.puts.Load() != runs+1 {
			t.Errorf("stream %v: the handler ran %d times", stream, a.puts.Load()-runs)
		}
	}
}

// goroutineID tells goroutines apart.
func goroutineID() string {
	var buf [64]byte
	return strings.Fields(string(buf[:runtime.Stack(buf[:], false)]))[1]
}

// The file of an operation goes to the sink, with the headers of the
// response, and never into the Result.
func TestInvokeFile(t *testing.T) {
	t.Parallel()
	a := transferApp(t, withMaxFileBytes(1000), WithIdempotency(nil, 0))
	ctx := t.Context()
	type delivery struct {
		header    http.Header
		file      File
		goroutine string
	}
	var got []delivery
	sink := func(h http.Header, f File) error {
		f.Data = bytes.Clone(f.Data)
		got = append(got, delivery{h.Clone(), f, goroutineID()})
		return nil
	}
	get := func(c Call) *Result {
		t.Helper()
		got = nil
		if c.Operation == "" {
			c.Operation, c.Path = "files.get", map[string]string{"id": "7"}
		}
		c.FileSink = sink
		res, err := a.srv.Invoke(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	a.reply = func(*http.Request) fileReply {
		return fileReply{header: http.Header{"Etag": {`"v1"`}}, file: File{Name: "informe año.csv", ContentType: "text/csv; charset=utf-8", Inline: true, Data: []byte("id\n1\n")}}
	}
	res := get(Call{Header: http.Header{"Range": {"bytes=0-1"}, "If-Range": {`"v1"`}}})
	if len(got) != 1 || res.Status != 200 || res.Body != nil || !res.OK() || res.Problem() != nil {
		t.Fatalf("file: %d deliveries, result %d %q", len(got), res.Status, res.Body)
	}
	d := got[0]
	if d.file.Name != "informe año.csv" || d.file.ContentType != "text/csv; charset=utf-8" || !d.file.Inline || string(d.file.Data) != "id\n1\n" || d.goroutine != goroutineID() {
		t.Errorf("the sink got %+v on goroutine %s", d.file, d.goroutine)
	}
	if d.header.Get("X-Request-Id") == "" || d.header.Get("Etag") != `"v1"` || !strings.HasPrefix(d.header.Get("Content-Disposition"), "inline") {
		t.Errorf("headers of the sink: %v", d.header)
	}
	if res.Header.Get("Content-Length") != "" || res.Header.Get("Content-Disposition") == "" || res.Header.Get("X-Request-Id") != d.header.Get("X-Request-Id") {
		t.Errorf("headers of the result: %v", res.Header)
	}
	if r := a.seen.Load(); r.Header.Get("Range") != "" || r.Header.Get("If-Range") != "" {
		t.Errorf("a range reached the handler: %v", r.Header)
	}

	// An attachment of an active type, without a name, empty.
	a.reply = func(*http.Request) fileReply { return fileReply{file: File{ContentType: "text/html"}} }
	if res := get(Call{}); len(got) != 1 || got[0].file.Name != "" || got[0].file.Inline || got[0].file.ContentType != "text/html" || len(got[0].file.Data) != 0 || res.Status != 200 {
		t.Errorf("an empty file: %+v, result %d", got, res.Status)
	}

	// Responses without a file never reach the sink.
	for name, tc := range map[string]struct {
		reply  fileReply
		header http.Header
		want   string
	}{
		"204":                 {reply: fileReply{status: 204}, want: "204"},
		"304":                 {reply: fileReply{header: http.Header{"Etag": {`"v1"`}}, file: File{ContentType: "text/csv", Data: []byte("x")}}, header: http.Header{"If-None-Match": {`"v1"`}}, want: "304"},
		"redirect":            {reply: fileReply{status: 303, header: http.Header{"Location": {"/files/8"}}}, want: "303 http_303"},
		"problem":             {reply: fileReply{file: File{ContentType: "image/png", Data: []byte("x")}}, want: "500 internal_error"},
		"file with a 404":     {reply: fileReply{status: 404, file: File{ContentType: "text/csv", Data: []byte("x")}}, want: "404 http_404"},
		"over the file limit": {reply: fileReply{file: File{ContentType: "text/csv", Data: make([]byte, 1001)}}, want: "500 internal_error"},
	} {
		a.reply = func(*http.Request) fileReply { return tc.reply }
		res := get(Call{Header: tc.header})
		if s := codeOf(res); s != tc.want || len(got) != 0 {
			t.Errorf("%s: %s with %d deliveries, want %s and none", name, s, len(got), tc.want)
		}
		if name == "file with a 404" && res.Body != nil {
			t.Errorf("%s: the bytes were kept: %q", name, res.Body)
		}
		// The same status as over HTTP.
		w := do(a.srv.Handler(), "GET", "/files/7", map[string]string{"If-None-Match": tc.header.Get("If-None-Match")})
		if w.Code != res.Status {
			t.Errorf("%s: %d through Invoke, %d over HTTP", name, res.Status, w.Code)
		}
	}

	// A stored response is replayed to the sink like the first answer.
	a.reply = func(*http.Request) fileReply {
		return fileReply{file: File{Name: "made.csv", ContentType: "text/csv", Data: []byte("made\n")}}
	}
	runs := a.gets.Load()
	for i, replayed := range []string{"", "true"} {
		res := get(Call{Operation: "files.make", Header: http.Header{"Idempotency-Key": {"k1"}}})
		if len(got) != 1 || res.Status != 200 || res.Body != nil || string(got[0].file.Data) != "made\n" || got[0].file.Name != "made.csv" ||
			got[0].header.Get("Idempotent-Replayed") != replayed || res.Header.Get("Idempotent-Replayed") != replayed {
			t.Errorf("call %d with a key: %+v, result %d %v", i, got, res.Status, res.Header)
		}
	}
	if a.gets.Load() != runs+1 {
		t.Errorf("the handler ran %d times", a.gets.Load()-runs)
	}

	// The error of the sink does not change the result.
	failed := errors.New("the client went away")
	res, err := a.srv.Invoke(ctx, Call{Operation: "files.make", FileSink: func(http.Header, File) error { return failed }})
	if err != nil || res.Status != 200 || res.Body != nil {
		t.Errorf("a failing sink: %v %v", res, err)
	}
}

// While the sink runs, the file holds its room in the body budget, which
// HTTP requests share; after it, the room is back.
func TestInvokeFileBudget(t *testing.T) {
	a := transferApp(t, withMemory(memoryConfig{bodyMemory: 1000}), withMaxInFlight(0, 30*time.Millisecond))
	a.reply = func(*http.Request) fileReply {
		return fileReply{file: File{ContentType: "text/csv", Data: bytes.Repeat([]byte("x"), 800)}}
	}
	ctx := t.Context()
	before := Memory().Bodies
	entered, release := make(chan int64), make(chan struct{})
	done := make(chan *Result, 1)
	go func() {
		res, err := a.srv.Invoke(ctx, Call{Operation: "files.get", Path: map[string]string{"id": "1"}, FileSink: func(_ http.Header, f File) error {
			entered <- Memory().Bodies - before
			<-release
			return nil
		}})
		if err != nil {
			panic(err)
		}
		done <- res
	}()
	if held := <-entered; held != 800 || bodyUsed(a.srv) != 800 {
		t.Errorf("inside the sink: %d bytes counted, %d taken of the budget", held, bodyUsed(a.srv))
	}
	// No room for a second file, nor for an HTTP upload: the budget is one.
	refused := Memory().Refused
	second, err := a.srv.Invoke(ctx, Call{Operation: "files.get", Path: map[string]string{"id": "2"}, FileSink: func(http.Header, File) error {
		t.Error("the second sink ran without room")
		return nil
	}})
	if err != nil || codeOf(second) != "503 overloaded" || second.Problem().RetryAfter <= 0 {
		t.Errorf("a second file: %v %v", second, err)
	}
	r := httptest.NewRequest("POST", "/files", strings.NewReader(strings.Repeat("y", 500)))
	r.Header.Set("Content-Type", "text/csv")
	r.Header.Set("X-Api-Key", testKey)
	w := httptest.NewRecorder()
	a.srv.Handler().ServeHTTP(w, r)
	if w.Code != 503 || problemOf(t, w).Code != "overloaded" || Memory().Refused != refused+2 {
		t.Errorf("an HTTP upload while the file is sent: %d %s", w.Code, w.Body)
	}
	close(release)
	if res := <-done; res.Status != 200 || bodyUsed(a.srv) != 0 || Memory().Bodies != before {
		t.Errorf("after the sink: %d, %d bytes taken, %d counted", res.Status, bodyUsed(a.srv), Memory().Bodies-before)
	}
	// Room again.
	if res := a.put(ctx, Call{Upload: &Upload{ContentType: "text/csv", Data: bytes.Repeat([]byte("y"), 500)}}); res.Status != 200 {
		t.Errorf("an upload after the file: %s", codeOf(res))
	}
}

// A file response written in more than one piece, which this runtime never
// does, is not delivered as a file: the call ends as a failure of the server,
// and still as a result.
func TestInvokeFilePartialWrite(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	a := transferApp(t, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	for query, deliveries := range map[string]int{"": 1, "1": 0} {
		n := 0
		var first []byte
		res, err := a.srv.Invoke(t.Context(), Call{Operation: "files.raw", Query: map[string][]string{"length": {query}}, FileSink: func(_ http.Header, f File) error {
			n++
			first = bytes.Clone(f.Data)
			return nil
		}})
		if err != nil || res == nil {
			t.Fatalf("length %q: %v %v", query, res, err)
		}
		p := res.Problem()
		if res.Status != 500 || p == nil || p.Code != "internal_error" || p.RequestID == "" || p.RequestID != res.Header.Get("X-Request-Id") || res.Header.Get("Content-Disposition") != "" {
			t.Errorf("length %q: %d %s %v", query, res.Status, res.Body, res.Header)
		}
		if n != deliveries || (n == 1 && string(first) != "id\n") {
			t.Errorf("length %q: %d deliveries (%q), want %d", query, n, first, deliveries)
		}
	}
	if out := logs.String(); strings.Count(out, "a file response was written in parts") != 2 || !strings.Contains(out, "operation=files.raw") {
		t.Errorf("logs: %s", out)
	}
	// Over HTTP the same route is served as before.
	if w := do(a.srv.Handler(), "GET", "/raw", nil); w.Code != 200 || w.Body.String() != "id\n1\n" {
		t.Errorf("over HTTP: %d %q", w.Code, w.Body)
	}
}

// FuzzInvokeUpload gives Invoke an upload with any name and media type, as a
// gRPC client or a message can: nothing panics, the handler gets the name
// cleaned and bounded, and a type that is not a declared one is refused.
func FuzzInvokeUpload(f *testing.F) {
	for _, s := range []string{"a.csv", "", "../../etc/passwd", `C:\x\y.csv`, "informe año.csv", "a\r\nX-Api-Key: k", strings.Repeat("n", 3000) + ".csv",
		`"; filename="b`, "a%00b", "\xff\xfe", " . ", "text/csv", "text/csv; charset=utf-8", "text/plain;a=\"b\"", "TEXT/CSV", "text/html", ";", "a/b; c"} {
		f.Add(s, s)
	}
	fuzzUploadOnce.Do(func() { fuzzUploadOnce.app = transferApp(f) })
	a := fuzzUploadOnce.app
	f.Fuzz(func(t *testing.T, name, contentType string) {
		res := a.put(context.Background(), Call{Upload: &Upload{Name: name, ContentType: contentType, Data: []byte("x")}})
		switch res.Status {
		case 200:
			var u uploaded
			if err := json.Unmarshal(res.Body, &u); err != nil {
				t.Fatalf("%q: %s", name, res.Body)
			}
			tail := name
			if len(tail) > maxInvokedUploadName {
				tail = tail[len(tail)-maxInvokedUploadName:]
			}
			if want := respond.FileName(tail); u.Name != want || len(u.Name) > 255 {
				t.Fatalf("name %q reached the handler as %q, want %q", name, u.Name, want)
			}
			if !strings.HasPrefix(strings.ToLower(u.Type), "text/csv") && !strings.HasPrefix(strings.ToLower(u.Type), "text/plain") {
				t.Fatalf("type %q accepted as %q", contentType, u.Type)
			}
		case 415:
		default:
			t.Fatalf("name %q, type %q: %d %s", name, contentType, res.Status, res.Body)
		}
	})
}

var fuzzUploadOnce struct {
	sync.Once
	app *transfer
}
