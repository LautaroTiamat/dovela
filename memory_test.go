package dovela

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/rt"
)

// fakeCgroup makes the limits of the container those of files, for the
// rest of the test.
func fakeCgroup(t *testing.T, self string, files map[string]string) {
	t.Helper()
	m := fstest.MapFS{}
	for name, data := range files {
		m[name] = &fstest.MapFile{Data: []byte(data)}
	}
	oldFS, oldSelf := cgroupFS, selfCgroup
	cgroupFS = m
	selfCgroup = func() ([]byte, error) { return []byte(self), nil }
	t.Cleanup(func() { cgroupFS, selfCgroup = oldFS, oldSelf })
}

// keepGoLimit restores the memory limit of the Go runtime after the test.
func keepGoLimit(t *testing.T) {
	t.Helper()
	old := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(old) })
}

const mib = 1 << 20

func TestDetectCgroupV2(t *testing.T) {
	fakeCgroup(t, "0::/\n", map[string]string{
		"cgroup.controllers": "cpu memory",
		"memory.max":         "268435456\n",
		"memory.current":     "100000000\n",
		"memory.stat":        "anon 1\nfile 2\ninactive_file 30000000\nactive_file 5\n",
	})
	src := detectCgroup()
	if src.limit != 256*mib || src.name != "cgroup" {
		t.Fatalf("limit %d from %q", src.limit, src.name)
	}
	if used, ok := src.usage(); !ok || used != 70000000 {
		t.Errorf("used %d %v: the file cache the kernel can drop does not count", used, ok)
	}

	// The tightest limit among the cgroup and its parents, and the use of
	// the cgroup that sets it.
	fakeCgroup(t, "0::/kubepods/pod1/ctr\n", map[string]string{
		"cgroup.controllers":               "memory",
		"kubepods/pod1/ctr/memory.max":     "max",
		"kubepods/pod1/ctr/memory.current": "5",
		"kubepods/pod1/memory.max":         "536870912",
		"kubepods/pod1/memory.current":     "400000000",
		"kubepods/memory.max":              "1073741824",
	})
	src = detectCgroup()
	if used, _ := src.usage(); src.limit != 512*mib || used != 400000000 {
		t.Errorf("limit %d, used %d", src.limit, used)
	}

	// No limit: the use is still known.
	fakeCgroup(t, "0::/a\n", map[string]string{"cgroup.controllers": "memory", "a/memory.max": "max", "a/memory.current": "42"})
	if src = detectCgroup(); src.limit != 0 || src.usage == nil {
		t.Errorf("no limit: %+v", src)
	} else if used, _ := src.usage(); used != 42 {
		t.Errorf("used %d", used)
	}

	// A path that tries to leave the hierarchy stays inside it.
	fakeCgroup(t, "0::/../../etc\n", map[string]string{"cgroup.controllers": "memory", "memory.max": "33554432", "memory.current": "1"})
	if src = detectCgroup(); src.limit != 32*mib {
		t.Errorf("limit %d", src.limit)
	}
}

func TestDetectCgroupV1(t *testing.T) {
	fakeCgroup(t, "12:cpu,cpuacct:/docker/abc\n4:memory:/docker/abc\n", map[string]string{
		"memory/memory.limit_in_bytes": "536870912",
		"memory/memory.usage_in_bytes": "300000000",
		"memory/memory.stat":           "cache 9\ntotal_inactive_file 100000000\n",
	})
	src := detectCgroup()
	if used, _ := src.usage(); src.limit != 512*mib || used != 200000000 {
		t.Errorf("limit %d, used %d", src.limit, used)
	}
	fakeCgroup(t, "4:memory:/\n", map[string]string{
		"memory/memory.limit_in_bytes": "9223372036854771712",
		"memory/memory.usage_in_bytes": "7",
	})
	if src = detectCgroup(); src.limit != 0 || src.usage == nil {
		t.Errorf("no limit: %+v", src)
	}
	fakeCgroup(t, "", nil)
	if src = detectCgroup(); src.limit != 0 || src.usage != nil {
		t.Errorf("no cgroup: %+v", src)
	}
}

func TestPlanMemory(t *testing.T) {
	keepGoLimit(t)
	debug.SetMemoryLimit(math.MaxInt64)
	t.Setenv("GOMEMLIMIT", "")
	fakeCgroup(t, "0::/\n", map[string]string{"cgroup.controllers": "memory", "memory.max": "268435456", "memory.current": "1"})
	plan := func(opts ...Option) memoryPlan {
		s := defaultSettings()
		for _, o := range opts {
			o(&s)
		}
		if err := errors.Join(s.errs...); err != nil {
			t.Fatal(err)
		}
		return s.planMemory()
	}

	p := plan(withMemory(memoryConfig{guard: true}))
	if p.limit != 256*mib || p.goLimit != 192*mib || p.conns != 128 || p.body != 32*mib || p.socket != 64<<10 || p.usage == nil {
		t.Errorf("from the container: %+v", p)
	}
	// What is set stays.
	p = plan(withMemory(memoryConfig{guard: true, bodyMemory: 3 * mib, socketBuffer: 8192}), withMaxConnections(10))
	if p.conns != 10 || p.body != 3*mib || p.socket != 8192 {
		t.Errorf("set: %+v", p)
	}
	// A body limit larger than the share of bodies: one body fits.
	if p = plan(withMemory(memoryConfig{guard: true}), withMaxBodyBytes(100*mib)); p.body != 100*mib {
		t.Errorf("large bodies: %d", p.body)
	}
	// Small limits keep a few connections.
	if p = plan(withMemory(memoryConfig{guard: true, limit: 16 * mib})); p.limit != 16*mib || p.conns != memMinConnections {
		t.Errorf("small: %+v", p)
	}
	// GOMEMLIMIT, or a limit set by the application, is left alone.
	t.Setenv("GOMEMLIMIT", "100MiB")
	if p = plan(withMemory(memoryConfig{guard: true})); p.goLimit != 0 || p.conns != 128 {
		t.Errorf("GOMEMLIMIT: %+v", p)
	}
	t.Setenv("GOMEMLIMIT", "")
	debug.SetMemoryLimit(50 * mib)
	if p = plan(withMemory(memoryConfig{guard: true})); p.goLimit != 0 {
		t.Errorf("set in code: %+v", p)
	}
	// Off, or without a limit: only what is set.
	for name, c := range map[string]memoryConfig{"off": {bodyMemory: 2 * mib}, "no limit": {guard: true, bodyMemory: 2 * mib}} {
		if name == "no limit" {
			fakeCgroup(t, "0::/\n", map[string]string{"cgroup.controllers": "memory", "memory.current": "1"})
		}
		if p = plan(withMemory(c)); p.usage != nil || p.limit != 0 || p.conns != 0 || p.body != 2*mib || p.socket != 0 || p.goLimit != 0 {
			t.Errorf("%s: %+v", name, p)
		}
	}
	// MEMORY_LIMIT without a cgroup: the use of the Go runtime.
	fakeCgroup(t, "", nil)
	if p = plan(withMemory(memoryConfig{guard: true, limit: 64 * mib})); p.limit != 64*mib || p.usage == nil || p.source != "MEMORY_LIMIT" {
		t.Errorf("MEMORY_LIMIT: %+v", p)
	} else if used, ok := p.usage(); !ok || used <= 0 {
		t.Errorf("Go runtime use %d %v", used, ok)
	}
	if err := errors.Join(func() []error { s := defaultSettings(); withMemory(memoryConfig{limit: -1})(&s); return s.errs }()...); err == nil {
		t.Error("a negative limit is accepted")
	}
}

func TestMemoryStreams(t *testing.T) {
	fakeCgroup(t, "0::/\n", map[string]string{"cgroup.controllers": "memory", "memory.max": "268435456", "memory.current": "1"})
	// With the cap on connections the guard chose, streams leave a quarter
	// of the connections to requests.
	if srv := notes(t, nil, withMemory(memoryConfig{guard: true})); srv.settings.streams.max != 96 || srv.mem.conns != 128 {
		t.Errorf("automatic: %d streams, %d connections", srv.settings.streams.max, srv.mem.conns)
	}
	if srv := notes(t, nil, withMemory(memoryConfig{guard: true}), withStreams(50, 10, time.Hour, time.Second)); srv.settings.streams.max != 50 {
		t.Errorf("fewer streams: %d", srv.settings.streams.max)
	}
	// A cap set by hand is the application's choice; streamWarnings tells
	// when they do not fit.
	if srv := notes(t, nil, withMemory(memoryConfig{guard: true}), withMaxConnections(200)); srv.settings.streams.max != 1000 || srv.mem.conns != 200 {
		t.Errorf("set by hand: %d streams, %d connections", srv.settings.streams.max, srv.mem.conns)
	}
	if srv := notes(t, nil); srv.settings.streams.max != 1000 || srv.mem.conns != 0 {
		t.Errorf("no guard: %d streams, %d connections", srv.settings.streams.max, srv.mem.conns)
	}
}

func TestMemorySettingsChecked(t *testing.T) {
	s := DefaultSettings()
	if !s.Memory.Guard || s.Memory.Limit != 0 || s.HTTP.BodyMemory != 0 || s.HTTP.SocketBuffer != 0 {
		t.Fatalf("defaults: %+v %+v", s.Memory, s.HTTP)
	}
	s.HTTP.BodyMemory = 1000
	s.HTTP.SocketBuffer = 100
	s.Memory.Limit = 1 << 20
	err := s.check()
	for _, want := range []string{"HTTP_BODY_MEMORY (1000)", "HTTP_SOCKET_BUFFER", "MEMORY_LIMIT"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no error about %s: %v", want, err)
		}
	}
	s.Language = "es"
	if err := s.check(); err == nil || !strings.Contains(err.Error(), "nunca entraría") {
		t.Errorf("in Spanish: %v", err)
	}
}

func TestBodyBudget(t *testing.T) {
	b := newBodyBudget(100)
	ctx := context.Background()
	if b.take(ctx, 60, 0) != nil || !errors.Is(b.take(ctx, 50, 0), errNoRoom) || b.take(ctx, 40, 0) != nil {
		t.Fatal("the budget does not add up")
	}
	// A waiter gets the room given back.
	got := make(chan error)
	go func() { got <- b.take(ctx, 50, 5*time.Second) }()
	time.Sleep(10 * time.Millisecond)
	b.give(60)
	if err := <-got; err != nil {
		t.Errorf("the waiter did not get the room given back: %v", err)
	}
	// Waits end in time, or with the request, and say which.
	start := time.Now()
	if err := b.take(ctx, 30, 20*time.Millisecond); !errors.Is(err, errNoRoom) || time.Since(start) < 20*time.Millisecond {
		t.Errorf("the wait did not last until its end: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := b.take(cctx, 30, time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled request: %v", err)
	}
	dctx, dcancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer dcancel()
	if err := b.take(dctx, 30, time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a request whose time is up: %v", err)
	}
	b.give(90)
	if b.used != 0 || b.freed != nil {
		t.Errorf("used %d", b.used)
	}
}

const noteManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Notes", "version": "1.0.0", "module": "example.com/notes"},
  "schemas": [{"name": "Note", "type": "object", "properties": [{"name": "text", "schema": {"type": "string"}}]}],
  "endpoints": [
    {"id": "notes.create", "method": "POST", "path": "/notes", "summary": "Creates a note.", "security": "none", "status": 200,
     "body": {"name": "Note", "go_type": "notes.Note", "schema": {"ref": "Note"}}}
  ]
}`

// notes serves POST /notes, which decodes its body and answers its length.
// A body that starts with "hold" is answered only once release is closed.
func notes(t *testing.T, release chan struct{}, opts ...Option) *Server {
	t.Helper()
	routes := []Route{{ID: "notes.create", Method: "POST", Path: "/notes", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
		var n struct {
			Text string `json:"text"`
		}
		if err := rt.DecodeJSON(r, &n); err != nil {
			return err
		}
		if strings.HasPrefix(n.Text, "hold") {
			<-release
		}
		_, err := io.WriteString(w, strconv.Itoa(len(n.Text)))
		return err
	}}}
	srv, err := New(App{Manifest: []byte(noteManifest), Routes: routes}, append([]Option{quiet(), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func postNote(h http.Handler, text string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/notes", strings.NewReader(`{"text":"`+text+`"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestBodyMemory(t *testing.T) {
	release := make(chan struct{})
	srv := notes(t, release, withMemory(memoryConfig{bodyMemory: 64 << 10}), withMaxInFlight(0, 50*time.Millisecond))
	h := srv.Handler()
	before := Memory()

	// A body of 40 KiB holds its room while its request runs.
	held := make(chan *httptest.ResponseRecorder)
	go func() { held <- postNote(h, "hold"+strings.Repeat("a", 40<<10)) }()
	deadline := time.Now().Add(5 * time.Second)
	for Memory().Bodies-before.Bodies < 40<<10 {
		if time.Now().After(deadline) {
			t.Fatal("the held body takes no room")
		}
		time.Sleep(time.Millisecond)
	}
	// Small bodies still fit; another large one does not, after waiting.
	if w := postNote(h, "small"); w.Code != http.StatusOK {
		t.Errorf("a small body: %d %s", w.Code, w.Body)
	}
	start := time.Now()
	w := postNote(h, strings.Repeat("b", 40<<10))
	if p := problemOf(t, w); w.Code != http.StatusServiceUnavailable || p.Code != "overloaded" ||
		w.Header().Get("Retry-After") == "" || w.Header().Get("Connection") != "close" {
		t.Errorf("no room: %d %+v %v", w.Code, p, w.Header())
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Error("the request did not wait for room")
	}
	if Memory().Refused <= before.Refused {
		t.Error("the refusal is not counted")
	}
	close(release)
	if w := <-held; w.Code != http.StatusOK || w.Body.String() != strconv.Itoa(4+40<<10) {
		t.Errorf("the held body: %d %s", w.Code, w.Body)
	}
	if w := postNote(h, strings.Repeat("c", 40<<10)); w.Code != http.StatusOK {
		t.Errorf("after the room was given back: %d", w.Code)
	}
	if got := Memory().Bodies; got != before.Bodies {
		t.Errorf("bodies hold %d bytes after their requests", got-before.Bodies)
	}

	// The size limit is the server's, with or without a budget.
	srv = notes(t, nil, withMaxBodyBytes(100))
	if w := postNote(srv.Handler(), strings.Repeat("d", 200)); w.Code != http.StatusRequestEntityTooLarge || w.Header().Get("Connection") != "close" {
		t.Errorf("too large: %d %v", w.Code, w.Header())
	}
	if w := postNote(srv.Handler(), "fits"); w.Code != http.StatusOK || w.Body.String() != "4" {
		t.Errorf("fits: %d %s", w.Code, w.Body)
	}
}

func TestMemoryPressure(t *testing.T) {
	srv := notes(t, nil)
	h := srv.Handler()
	srv.mem.limit = 1 // as if it watched
	memWatch.pressure.Store(true)
	t.Cleanup(func() { memWatch.pressure.Store(false) })
	before := Memory().Refused

	w := postNote(h, "x")
	if p := problemOf(t, w); w.Code != http.StatusServiceUnavailable || p.Code != "overloaded" || w.Header().Get("Connection") != "close" {
		t.Errorf("under pressure: %d %+v %v", w.Code, p, w.Header())
	}
	if w := do(h, "GET", "/healthz", nil); w.Code != http.StatusOK {
		t.Errorf("health check under pressure: %d", w.Code)
	}
	if Memory().Refused != before+1 {
		t.Errorf("refused %d", Memory().Refused-before)
	}

	// A body being read when memory runs out is stopped.
	r := httptest.NewRequest("POST", "/notes", nil)
	rec := httptest.NewRecorder()
	g := &bodyGuard{rc: io.NopCloser(strings.NewReader("abc")), w: rec, ctx: r.Context(), srv: srv, limit: 10}
	if _, err := g.Read(make([]byte, 8)); !errors.Is(err, ErrOverloaded) || rec.Header().Get("Connection") != "close" {
		t.Errorf("read under pressure: %v", err)
	}

	// A server that does not watch memory goes on.
	other := notes(t, nil)
	if w := postNote(other.Handler(), "x"); w.Code != http.StatusOK {
		t.Errorf("a server without a guard: %d", w.Code)
	}
	memWatch.pressure.Store(false)
	if w := postNote(h, "x"); w.Code != http.StatusOK {
		t.Errorf("after the pressure: %d", w.Code)
	}
}

func TestBodyInMemory(t *testing.T) {
	srv := notes(t, nil, withMemory(memoryConfig{bodyMemory: 1 << 20}))
	res, err := srv.Invoke(context.Background(), Call{Operation: "notes.create", Body: []byte(`{"text":"invoked"}`)})
	if err != nil || res.Status != http.StatusOK || string(res.Body) != "7" {
		t.Fatalf("invoke: %v %+v", err, res)
	}
	if Memory().Bodies != 0 {
		t.Errorf("bodies hold %d bytes", Memory().Bodies)
	}
	srv = notes(t, nil, withMaxBodyBytes(10))
	res, err = srv.Invoke(context.Background(), Call{Operation: "notes.create", Body: []byte(`{"text":"too long for it"}`)})
	if err != nil || res.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("too large: %v %+v", err, res)
	}
	// Read in parts after all, it still stops at the limit.
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/notes", nil)
	g := &bodyGuard{rc: io.NopCloser(bytes.NewReader([]byte("0123456789abc"))), w: rec, ctx: r.Context(), srv: srv, limit: 10}
	b, err := io.ReadAll(g)
	var mbe *http.MaxBytesError
	if string(b) != "0123456789" || !errors.As(err, &mbe) {
		t.Errorf("read %q, %v", b, err)
	}
	if _, ok, err := g.InMemory(); ok || err == nil {
		t.Error("a body read in part is handed over")
	}
}

// bufferConn records the buffers set on it.
type bufferConn struct {
	net.Conn
	read, write int
}

func (c *bufferConn) SetReadBuffer(n int) error  { c.read = n; return nil }
func (c *bufferConn) SetWriteBuffer(n int) error { c.write = n; return nil }

type oneConn struct {
	net.Listener
	c net.Conn
}

func (l oneConn) Accept() (net.Conn, error) { return l.c, nil }

func TestBufferListener(t *testing.T) {
	c := &bufferConn{}
	got, err := bufferListener{Listener: oneConn{c: c}, size: 8192}.Accept()
	if err != nil || got != net.Conn(c) || c.read != 8192 || c.write != 8192 {
		t.Errorf("buffers %d/%d, %v", c.read, c.write, err)
	}
}

// logBuffer is a logger whose output a test reads while the server writes.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func TestMemoryWatch(t *testing.T) {
	keepGoLimit(t)
	debug.SetMemoryLimit(math.MaxInt64)
	t.Setenv("GOMEMLIMIT", "")
	old := memSample
	memSample = time.Millisecond
	t.Cleanup(func() { memSample = old })
	var mu sync.Mutex
	used := int64(10 * mib)
	fakeCgroup(t, "0::/\n", map[string]string{"cgroup.controllers": "memory", "memory.max": "104857600", "memory.current": "1"})
	logs := &logBuffer{}
	srv := notes(t, nil, WithLogger(slog.New(slog.NewTextHandler(logs, nil))), withMemory(memoryConfig{guard: true}))
	srv.mem.usage = func() (int64, bool) { mu.Lock(); defer mu.Unlock(); return used, true }
	set := func(n int64) { mu.Lock(); used = n; mu.Unlock() }
	wait := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s; logs:\n%s", what, logs)
			}
		}
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error)
	go func() { served <- srv.Serve(ctx, l) }()
	wait("the limit is not watched", func() bool { return Memory().Limit == 100*mib && Memory().Used == 10*mib })
	if got := debug.SetMemoryLimit(-1); got != 75*mib {
		t.Errorf("Go memory limit %d", got)
	}
	if s := logs.String(); !strings.Contains(s, "memory guard on") || !strings.Contains(s, "max_connections=50") ||
		!strings.Contains(s, "max_streams=38") || !strings.Contains(s, "body_memory=13107200") {
		t.Errorf("startup log:\n%s", s)
	}
	// The connections the cap and the buffers apply to.
	resp, err := http.Post("http://"+l.Addr().String()+"/notes", "application/json", strings.NewReader(`{"text":"abc"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("served: %d", resp.StatusCode)
	}

	set(91 * mib)
	wait("no pressure over 90 %", func() bool { return Memory().Pressure })
	set(87 * mib)
	time.Sleep(20 * time.Millisecond)
	if !Memory().Pressure {
		t.Error("the pressure ended over 85 %")
	}
	set(80 * mib)
	wait("the pressure did not end", func() bool { return !Memory().Pressure })
	// The end is logged right after it is seen.
	wait("the pressure is not logged", func() bool {
		s := logs.String()
		return strings.Contains(s, "memory nearly exhausted") && strings.Contains(s, "memory back under its limit")
	})

	cancel()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if m := Memory(); m.Limit != 0 || m.Used != 0 || m.Pressure {
		t.Errorf("after the server stopped: %+v", m)
	}
}

func TestDecodeOverloaded(t *testing.T) {
	r := httptest.NewRequest("POST", "/notes", io.NopCloser(errReader{ErrOverloaded}))
	r.Header.Set("Content-Type", "application/json")
	var v struct{}
	if err := rt.DecodeJSON(r, &v); !errors.Is(err, ErrOverloaded) {
		t.Errorf("DecodeJSON: %v", err)
	}
	if fe, ok := fault.As(rt.DecodeJSON(r, &v)); !ok || fe.Code() != "overloaded" {
		t.Errorf("not a fault: %v", fe)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
