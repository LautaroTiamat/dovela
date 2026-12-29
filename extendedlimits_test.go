package dovela

import (
	"bufio"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/live"
	"github.com/LautaroTiamat/dovela/rt"
)

// startupLogs is what New logs for eps in production.
func startupLogs(t *testing.T, eps []limitedEndpoint, opts ...Option) string {
	t.Helper()
	logs := &syncBuffer{}
	opts = append([]Option{WithLogger(slog.New(slog.NewTextHandler(logs, nil))), withRateLimit(0, 0), func(s *settings) { s.production = true }}, opts...)
	if _, err := New(limitsApp(t, eps...), opts...); err != nil {
		t.Fatal(err)
	}
	return logs.String()
}

// A file larger than the share of the endpoints with extended limits takes
// the whole share, and the budget counts it whole, as it does on any other
// endpoint: the directive never makes a file count for less.
func TestFileLargerThanShare(t *testing.T) {
	t.Parallel()
	const kib = 1 << 10
	const size = 900 * kib
	srv := limitsServer(t, []limitedEndpoint{
		fileEndpoint("export", ms(300_000)), fileEndpoint("download", nil),
		jsonEndpoint("import", patient(), nil), jsonEndpoint("notes", nil, nil),
	}, withMaxBodyBytes(512*kib), withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 50*time.Millisecond))
	h := srv.Handler()
	if srv.bodies.max != 1<<20 || srv.extendedBodies.max != 512*kib {
		t.Fatalf("the budget is %d and the share %d", srv.bodies.max, srv.extendedBodies.max)
	}
	for _, c := range []struct {
		target string
		share  int64 // what the share counts while the file is written
	}{{"/download", 0}, {"/export", 512 * kib}} {
		open := make(chan struct{})
		file := make(chan *stalledWriter, 1)
		go func() {
			w := &stalledWriter{ResponseRecorder: httptest.NewRecorder(), open: open}
			h.ServeHTTP(w, httptest.NewRequest("GET", c.target+"?n="+strconv.Itoa(size), nil))
			file <- w
		}()
		eventually(t, c.target+": the file holds its room", func() bool { return inUse(srv.bodies) != 0 })
		if all, share := inUse(srv.bodies), inUse(srv.extendedBodies); all != size || share != c.share {
			t.Errorf("%s: a file of %d bytes counts %d in the budget and %d in the share, want %d and %d", c.target, size, all, share, size, c.share)
		}
		// What is left of the budget is what the file leaves, on any endpoint.
		if w := sendBody(h, "/notes", "application/json", noteWith("", 500*kib), true); w.Code != http.StatusServiceUnavailable || codeOf(w) != "overloaded" {
			t.Errorf("%s: a body that does not fit next to the file: %d %s", c.target, w.Code, w.Body)
		}
		if w := sendBody(h, "/notes", "application/json", noteWith("", 64*kib), true); w.Code != http.StatusOK {
			t.Errorf("%s: a body that fits next to the file: %d %s", c.target, w.Code, w.Body)
		}
		// The share is full only when the file is one of an extended endpoint.
		want := http.StatusOK
		if c.share != 0 {
			want = http.StatusServiceUnavailable
		}
		if w := sendBody(h, "/import", "application/json", noteWith("", 64*kib), true); w.Code != want {
			t.Errorf("%s: a body of an extended endpoint next to the file: %d %s, want %d", c.target, w.Code, w.Body, want)
		}
		close(open)
		if w := <-file; w.Code != http.StatusOK || w.Body.Len() != size {
			t.Errorf("%s: the file: %d with %d bytes", c.target, w.Code, w.Body.Len())
		}
		eventually(t, c.target+": all the room is given back", func() bool { return inUse(srv.bodies) == 0 && inUse(srv.extendedBodies) == 0 })
	}

	// A file larger than the whole budget waits for all of it, and for the
	// whole share.
	if w := do(h, "GET", "/export?n="+strconv.Itoa(2<<20), nil); w.Code != http.StatusOK || w.Body.Len() != 2<<20 {
		t.Errorf("a file larger than the budget: %d with %d bytes", w.Code, w.Body.Len())
	}
	if inUse(srv.bodies) != 0 || inUse(srv.extendedBodies) != 0 {
		t.Errorf("room held after the files: %d and %d", inUse(srv.bodies), inUse(srv.extendedBodies))
	}
}

// The room that the body of the request holds counts toward its file, in
// the budget and in the share, each up to what it holds.
func TestFileRoomCountsOwnBody(t *testing.T) {
	t.Parallel()
	const kib = 1 << 10
	srv := limitsServer(t, []limitedEndpoint{fileEndpoint("export", ms(300_000)), fileEndpoint("download", nil)},
		withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 0))
	bg := context.Background()
	for _, c := range []struct {
		name               string
		extended           bool
		body, file         int64
		wantAll, wantShare int64 // held by the body and the file together
	}{
		{"extended, larger than the share", true, 300 * kib, 900 * kib, 900 * kib, 512 * kib},
		{"extended, within the share", true, 100 * kib, 400 * kib, 400 * kib, 400 * kib},
		{"extended, smaller than its body", true, 300 * kib, 200 * kib, 300 * kib, 300 * kib},
		{"extended, larger than the budget", true, 0, 4 << 20, 1 << 20, 512 * kib},
		{"extended, the share held by the body", true, 512 * kib, 900 * kib, 900 * kib, 512 * kib},
		{"plain", false, 300 * kib, 900 * kib, 900 * kib, 0},
		{"plain, larger than the budget", false, 0, 4 << 20, 1 << 20, 0},
	} {
		g := &bodyGuard{srv: srv, ctx: bg}
		opts := &routeOptions{}
		bodyShare := int64(0)
		if c.extended {
			opts.limits.extended = true
			g.share = srv.extendedBodies
			bodyShare = c.body
		}
		if err := g.reserve(c.body); err != nil || g.held != c.body {
			t.Fatalf("%s: the body: %v, %d held", c.name, err, g.held)
		}
		ctx := context.WithValue(bg, infoKey, &requestInfo{opts: opts, body: g})
		release, err := srv.reserveFile(ctx, c.file)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if all, share := inUse(srv.bodies), inUse(srv.extendedBodies); all != c.wantAll || share != c.wantShare {
			t.Errorf("%s: the budget counts %d and the share %d, want %d and %d", c.name, all, share, c.wantAll, c.wantShare)
		}
		release()
		if all, share := inUse(srv.bodies), inUse(srv.extendedBodies); all != c.body || share != bodyShare {
			t.Errorf("%s: after the file, the budget counts %d and the share %d, want %d and %d", c.name, all, share, c.body, bodyShare)
		}
		g.release()
		if inUse(srv.bodies) != 0 || inUse(srv.extendedBodies) != 0 {
			t.Fatalf("%s: room held at the end: %d and %d", c.name, inUse(srv.bodies), inUse(srv.extendedBodies))
		}
	}

	// With no room for the file in the budget, the share is given back.
	if err := srv.bodies.take(bg, 600*kib, 0); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(bg, infoKey, &requestInfo{opts: &routeOptions{limits: routeLimits{extended: true}}})
	if _, err := srv.reserveFile(ctx, 900*kib); err != ErrOverloaded || inUse(srv.extendedBodies) != 0 || inUse(srv.bodies) != 600*kib {
		t.Errorf("a file without room: %v, %d and %d", err, inUse(srv.bodies), inUse(srv.extendedBodies))
	}
	srv.bodies.give(600 * kib)
}

// takeEach takes an amount from each budget, or nothing from either.
func TestTakeEach(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	part, all := newBodyBudget(100), newBodyBudget(200)
	if err := takeEach(ctx, part, all, 100, 150, 0); err != nil || inUse(part) != 100 || inUse(all) != 150 {
		t.Fatalf("an amount of each: %v, %d and %d", err, inUse(part), inUse(all))
	}
	// Nothing to take from the part: the budget alone.
	if err := takeEach(ctx, part, all, 0, 50, 0); err != nil || inUse(part) != 100 || inUse(all) != 200 {
		t.Errorf("nothing from the part: %v, %d and %d", err, inUse(part), inUse(all))
	}
	all.give(200)
	part.give(100)
	// Room in the part and none in the whole: the part is given back.
	if err := all.take(ctx, 100, 0); err != nil {
		t.Fatal(err)
	}
	if err := takeEach(ctx, part, all, 60, 150, 0); err != errNoRoom || inUse(part) != 0 || inUse(all) != 100 {
		t.Errorf("over the whole: %v, %d and %d", err, inUse(part), inUse(all))
	}
	// Without a part.
	if err := takeEach(ctx, nil, all, 60, 100, 0); err != nil || inUse(all) != 200 {
		t.Errorf("without a part: %v, %d", err, inUse(all))
	}
}

// In production the server says at startup that the files of an endpoint
// with extended limits can be larger than the share that such endpoints
// use.
func TestLargeFileWarning(t *testing.T) {
	t.Parallel()
	budget := withMemory(memoryConfig{bodyMemory: 4 << 20})
	extended := []limitedEndpoint{fileEndpoint("reports.export", ms(300_000)), fileEndpoint("reports.print", ms(300_000)), fileEndpoint("download", nil)}
	const warning = "dovela: endpoint reports.export (and 1 more) answers with files of up to 16777216 bytes (HTTP_MAX_FILE_BYTES), more than the share of the body budget that the endpoints with longer deadlines or larger bodies use (2097152 bytes): a larger file takes the whole share, and its own size of the budget, while it is written; lower HTTP_MAX_FILE_BYTES, or raise HTTP_BODY_MEMORY or MEMORY_LIMIT"
	if got := startupLogs(t, extended, budget); !strings.Contains(got, warning) {
		t.Errorf("files larger than the share: %s", got)
	}
	// The cap on the requests of one client does not change it: one file
	// is enough.
	if got := startupLogs(t, extended, budget, withMaxInFlightPerClient(20)); !strings.Contains(got, warning) {
		t.Errorf("with the cap per client: %s", got)
	}
	for name, got := range map[string]string{
		"files within the share":        startupLogs(t, extended, budget, withMaxFileBytes(2<<20)),
		"a larger budget":               startupLogs(t, extended, withMemory(memoryConfig{bodyMemory: 32 << 20})),
		"no budget":                     startupLogs(t, extended),
		"files of an ordinary endpoint": startupLogs(t, []limitedEndpoint{fileEndpoint("download", nil), jsonEndpoint("import", patient(), nil)}, budget),
	} {
		if strings.Contains(got, "answers with files") {
			t.Errorf("%s: %s", name, got)
		}
	}
	logs := &syncBuffer{}
	if _, err := New(limitsApp(t, extended...), WithLogger(slog.New(slog.NewTextHandler(logs, nil))), withRateLimit(0, 0), budget); err != nil || strings.Contains(logs.String(), "answers with files") {
		t.Errorf("outside production: %v %s", err, logs.String())
	}
}

// openStream is an event stream opened with a POST and a note: its first
// event carries the length of the text, and it stays open until its client
// leaves.
func openStream(id string, l *model.Limits) limitedEndpoint {
	e := jsonEndpoint(id, l, func(w http.ResponseWriter, r *http.Request) error {
		var n struct {
			Text string `json:"text"`
		}
		if err := rt.DecodeJSON(r, &n); err != nil {
			return err
		}
		return ServeEvents(w, r, live.Events[item](func(yield func(live.Event[item], error) bool) {
			// The input is in use for as long as the stream is.
			if yield(live.Event[item]{ID: "1", Data: item{N: len(n.Text)}}, nil) {
				<-r.Context().Done()
			}
		}))
	})
	e.Stream = true
	return e
}

// An event stream that is opened with a body keeps the room of that body
// while it is open: its handler still has the input. That is so with and
// without a raised limit, as it was before the limits of one endpoint.
func TestStreamBodyHeldWhileOpen(t *testing.T) {
	t.Parallel()
	const kib = 1 << 10
	srv := limitsServer(t, []limitedEndpoint{openStream("watch", maxBody(512*kib)), openStream("plain", nil), uploadEndpoint("import", maxBody(256*kib), nil), jsonEndpoint("notes", nil, nil)},
		withMaxBodyBytes(64*kib), withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 50*time.Millisecond), withMaxInFlightPerClient(1))
	addr := serveOn(t, srv)
	post := func(path, contentType, body string) (int, string) {
		t.Helper()
		resp, err := http.Post("http://"+addr+path, contentType, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, problemCode(textOf(t, resp))
	}
	for _, c := range []struct {
		path       string
		size       int
		all, share int64
		extended   int // the status of another extended endpoint meanwhile
	}{
		{"/watch", 500 * kib, 500 * kib, 500 * kib, http.StatusServiceUnavailable},
		{"/plain", 60 * kib, 60 * kib, 0, http.StatusOK},
	} {
		resp, err := http.Post("http://"+addr+c.path, "application/json", strings.NewReader(noteWith("", c.size)))
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			t.Fatalf("%s: %d %s", c.path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		for br := bufio.NewReader(resp.Body); ; {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("%s: the stream ended: %v", c.path, err)
			}
			if strings.HasPrefix(line, "data:") {
				break
			}
		}
		if all, share := inUse(srv.bodies), inUse(srv.extendedBodies); all != c.all || share != c.share {
			t.Errorf("%s: an open stream holds %d of the budget and %d of the share, want %d and %d", c.path, all, share, c.all, c.share)
		}
		// The stream is not a request in flight of its client.
		if srv.clients.size() != 0 {
			t.Errorf("%s: the stream counts among the requests of its client", c.path)
		}
		if status, code := post("/import", "text/csv", strings.Repeat("x", 100*kib)); status != c.extended {
			t.Errorf("%s: an extended endpoint meanwhile: %d %s, want %d", c.path, status, code, c.extended)
		}
		if status, code := post("/notes", "application/json", noteWith("", 60*kib)); status != http.StatusOK {
			t.Errorf("%s: an ordinary endpoint meanwhile: %d %s", c.path, status, code)
		}
		resp.Body.Close()
		eventually(t, c.path+": the room is given back when the stream ends", func() bool { return inUse(srv.bodies) == 0 && inUse(srv.extendedBodies) == 0 })
	}
}

// The warnings of production tell the truth about a stream with a raised
// body limit: it holds its room for the life of the stream, the cap on the
// requests of one client does not count it, and the streams of one client
// are what can fill the share.
func TestStreamBodyWarning(t *testing.T) {
	t.Parallel()
	const kib = 1 << 10
	budget := withMemory(memoryConfig{bodyMemory: 1 << 20})
	small := withMaxBodyBytes(64 * kib)
	eps := []limitedEndpoint{openStream("watch", maxBody(256*kib)), openStream("follow", maxBody(128*kib)), openStream("plain", nil)}
	const warning = "dovela: endpoint watch (and 1 more) is an event stream that takes bodies of up to 262144 bytes (//dovela:maxbody), and a stream holds the room of its body while it is open, for up to 1h0m0s (HTTP_STREAM_MAX_DURATION); HTTP_MAX_IN_FLIGHT_PER_CLIENT does not count streams, and HTTP_MAX_STREAMS_PER_CLIENT (100) lets one client fill the share of the body budget that such endpoints use (524288 bytes)"
	for name, opts := range map[string][]Option{
		"the defaults":              {budget, small},
		"with the cap per client":   {budget, small, withMaxInFlightPerClient(20)},
		"three streams of a client": {budget, small, tune(func(s *streamSettings) { s.perClient = 3 })},
	} {
		got := startupLogs(t, eps, opts...)
		want := warning
		if name == "three streams of a client" {
			want = strings.Replace(warning, "(100)", "(3)", 1)
		}
		if !strings.Contains(got, want) {
			t.Errorf("%s: %s", name, got)
		}
		// A stream is not among the endpoints whose requests a client holds
		// for the time of a request.
		if strings.Contains(got, "lets a client hold") {
			t.Errorf("%s: the streams are reported as requests: %s", name, got)
		}
	}
	if got := startupLogs(t, eps, budget, small, tune(func(s *streamSettings) { s.maxDuration, s.perClient = 0, 0 })); !strings.Contains(got, "while it is open, with no bound (HTTP_STREAM_MAX_DURATION is 0); HTTP_MAX_IN_FLIGHT_PER_CLIENT does not count streams, and HTTP_MAX_STREAMS_PER_CLIENT (0) lets one client fill") {
		t.Errorf("no bound: %s", got)
	}
	for name, got := range map[string]string{
		"two streams of a client fit": startupLogs(t, eps, budget, small, tune(func(s *streamSettings) { s.perClient = 2 })),
		"no raised stream":            startupLogs(t, eps[2:], budget, small),
		"a lower limit":               startupLogs(t, []limitedEndpoint{openStream("watch", maxBody(16*kib))}, budget, small),
	} {
		if strings.Contains(got, "is an event stream") {
			t.Errorf("%s: %s", name, got)
		}
	}
	// Next to a request endpoint, each kind has its own warning, with its
	// own time.
	got := startupLogs(t, append(eps[:1:1], uploadEndpoint("import", maxBody(128*kib), nil)), budget, small)
	if !strings.Contains(got, "dovela: endpoint import lets a client hold a connection and body memory for up to 35s,") || !strings.Contains(got, "dovela: endpoint watch is an event stream that takes bodies of up to 262144 bytes") {
		t.Errorf("a stream and an upload: %s", got)
	}
	logs := &syncBuffer{}
	if _, err := New(limitsApp(t, eps...), WithLogger(slog.New(slog.NewTextHandler(logs, nil))), withRateLimit(0, 0), budget, small); err != nil || strings.Contains(logs.String(), "is an event stream") {
		t.Errorf("outside production: %v %s", err, logs.String())
	}
}

// bodiless is an endpoint that binds no body.
func bodiless(id, method string, l *model.Limits) limitedEndpoint {
	return limitedEndpoint{model.Endpoint{ID: id, Method: method, Path: "/" + id, Limits: l}, func(w http.ResponseWriter, _ *http.Request) error {
		_, err := w.Write([]byte("done"))
		return err
	}}
}

// The idempotency check reads the body of a POST or PATCH that carries a
// key, also on an endpoint that binds none. On an endpoint with extended
// limits that body takes its room from the share, so the budget must hold
// two of them: a request that is answered without the directive is never
// refused for memory because of it.
func TestIdempotentBodyOnExtendedEndpoint(t *testing.T) {
	t.Parallel()
	const kib = 1 << 10
	idempotent := func() Option { return WithIdempotency(NewMemoryIdempotencyStore(100, 1<<20), time.Hour) }
	small := []Option{withMaxBodyBytes(512 * kib), withMemory(memoryConfig{bodyMemory: 512 * kib}), withMaxInFlight(0, 50*time.Millisecond)}
	send := func(srv *Server, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/run", strings.NewReader(strings.Repeat("x", 300*kib)))
		r.Header.Set("Content-Type", "text/plain")
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w
	}

	// Without the directive the request is answered.
	plain := limitsServer(t, []limitedEndpoint{bodiless("run", http.MethodPost, nil)}, append([]Option{idempotent()}, small...)...)
	if w := send(plain, "plain-1"); w.Code != http.StatusOK {
		t.Fatalf("without limits: %d %s", w.Code, w.Body)
	}

	// With it, the same budget is refused at startup: the share could never
	// hold that body.
	long := []limitedEndpoint{bodiless("run", http.MethodPost, ms(300_000))}
	_, err := New(limitsApp(t, long...), append([]Option{quiet(), withRateLimit(0, 0), idempotent()}, small...)...)
	const want = "dovela: endpoint run holds bodies of up to 524288 bytes (the body of a request with an Idempotency-Key is read): the body budget must be at least twice that (1048576) and is 524288; raise HTTP_BODY_MEMORY or MEMORY_LIMIT, or lower the limits of the endpoint"
	if err == nil || err.Error() != want {
		t.Fatalf("New: %v\nwant %s", err, want)
	}
	// Without idempotency nothing reads that body, and the budget is enough.
	if _, err := New(limitsApp(t, long...), append([]Option{quiet(), withRateLimit(0, 0)}, small...)...); err != nil {
		t.Errorf("without idempotency: %v", err)
	}

	// With a budget of two bodies, the request is answered every time.
	srv := limitsServer(t, long, idempotent(), withMaxBodyBytes(512*kib), withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 50*time.Millisecond))
	for i := range 3 {
		if w := send(srv, "long-"+strconv.Itoa(i)); w.Code != http.StatusOK || w.Body.String() != "done" {
			t.Errorf("with a budget of two bodies: %d %s", w.Code, w.Body)
		}
	}
	if inUse(srv.bodies) != 0 || inUse(srv.extendedBodies) != 0 {
		t.Errorf("room held at the end: %d and %d", inUse(srv.bodies), inUse(srv.extendedBodies))
	}
}

// On an endpoint with extended limits, a body that announces more than its
// limit gets 413 before any room is taken or waited for, also while the
// share is full: it is not a refusal for memory, and nothing invites the
// client to send it again. It is not parallel: it reads the count of the
// refusals for memory, which is one for the process.
func TestEarly413ShareFull(t *testing.T) {
	const kib = 1 << 10
	release := make(chan struct{})
	srv := limitsServer(t, []limitedEndpoint{jsonEndpoint("big", maxBody(256*kib), held(release)), uploadEndpoint("import", maxBody(256*kib), nil), uploadEndpoint("csv", nil, nil)},
		withMaxBodyBytes(64*kib), withMemory(memoryConfig{bodyMemory: 1 << 20}), withMaxInFlight(0, 2*time.Second))
	h := srv.Handler()
	check := func(when, target, contentType, body string) {
		t.Helper()
		before := Memory().Refused
		start := time.Now()
		w := sendBody(h, target, contentType, body, true)
		if w.Code != http.StatusRequestEntityTooLarge || codeOf(w) != "body_too_large" {
			t.Errorf("%s: %s: %d %s, want 413 body_too_large", when, target, w.Code, w.Body)
		}
		if took := time.Since(start); took > time.Second {
			t.Errorf("%s: %s: answered after %s: it waited for room", when, target, took)
		}
		if w.Header().Get("Retry-After") != "" || w.Header().Get("Connection") != "close" {
			t.Errorf("%s: %s: headers %v", when, target, w.Header())
		}
		if n := Memory().Refused - before; n != 0 {
			t.Errorf("%s: %s: counted as %d refusals for memory", when, target, n)
		}
	}
	all := func(when string) {
		t.Helper()
		check(when, "/import", "text/csv", strings.Repeat("x", 300*kib))
		check(when, "/big", "application/json", noteWith("", 300*kib))
		check(when, "/csv", "text/csv", strings.Repeat("x", 100*kib))
	}
	all("the share free")

	done := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { done <- sendBody(h, "/big", "application/json", noteWith("hold", 256*kib), true) }()
	}
	eventually(t, "the share is full", func() bool { return inUse(srv.extendedBodies) == 512*kib })
	all("the share full")

	// A body within its limit does wait for room there, and is refused for
	// memory when none comes.
	before := Memory().Refused
	start := time.Now()
	if w := sendBody(h, "/import", "text/csv", strings.Repeat("x", 100*kib), true); w.Code != http.StatusServiceUnavailable || codeOf(w) != "overloaded" || w.Header().Get("Retry-After") == "" {
		t.Errorf("a body within its limit on a full share: %d %s", w.Code, w.Body)
	}
	if took, n := time.Since(start), Memory().Refused-before; took < 2*time.Second || n != 1 {
		t.Errorf("a body within its limit on a full share: answered after %s, %d refusals", took, n)
	}
	close(release)
	for range 2 {
		if w := <-done; w.Code != http.StatusOK {
			t.Errorf("a held body: %d %s", w.Code, w.Body)
		}
	}
	eventually(t, "all the room is given back", func() bool { return inUse(srv.bodies) == 0 && inUse(srv.extendedBodies) == 0 })
}
