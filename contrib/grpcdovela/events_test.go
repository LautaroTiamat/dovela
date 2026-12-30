package grpcdovela

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/live"
)

// feedManifest is an application of streams of events: with typed data, with
// a scalar, with a list after a body, and without data. Two of its types are
// called like messages of its new methods.
const feedManifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Feed", "version": "1.0.0", "description": "Sends prices.", "module": "example.com/feed"},
  "security": {"api_key_header": "X-API-Key"},
  "schemas": [
    {"name": "Tick", "type": "object", "description": "A price.", "properties": [
      {"name": "n", "schema": {"type": "integer", "format": "int64"}},
      {"name": "text", "schema": {"type": "string"}},
      {"name": "at", "schema": {"type": "string", "format": "date-time"}},
      {"name": "small", "schema": {"type": "integer", "format": "int32"}},
      {"name": "by", "schema": {"type": "object", "additional_properties": {"type": "integer", "format": "int64"}}}
    ]},
    {"name": "FeedWatchEvent", "type": "object", "properties": [{"name": "w", "schema": {"type": "string"}}]}
  ],
  "endpoints": [
    {"id": "feed.watch", "method": "GET", "path": "/feed/{topic}/events", "summary": "Follows a topic.", "description": "Resumes from Last-Event-ID.", "security": "apikey bearer", "status": 200, "stream": true,
     "params": [{"name": "topic", "in": "path", "field": "Topic", "schema": {"type": "string"}, "required": true},
                {"name": "Last-Event-ID", "in": "header", "field": "Last", "schema": {"type": "string"}, "description": "The last event received."}],
     "output": {"name": "Tick", "go_type": "feed.Tick", "schema": {"ref": "Tick"}}},
    {"id": "feed.open", "method": "GET", "path": "/feed/open", "summary": "Follows everything.", "security": "none", "status": 200, "stream": true, "deprecated": true,
     "output": {"go_type": "string", "schema": {"type": "string"}}},
    {"id": "feed.pick", "method": "POST", "path": "/feed/pick", "summary": "Follows what the body says.", "security": "none", "status": 200, "stream": true,
     "body": {"name": "Tick", "go_type": "feed.Tick", "schema": {"ref": "Tick"}},
     "output": {"go_type": "[]feed.Tick", "schema": {"type": "array", "items": {"ref": "Tick"}}}},
    {"id": "feed.bell", "method": "GET", "path": "/feed/bell", "summary": "Rings.", "security": "none", "status": 200, "stream": true},
    {"id": "feed.last", "method": "GET", "path": "/feed/last", "summary": "Returns the last one.", "security": "none", "status": 200,
     "output": {"name": "FeedWatchEvent", "go_type": "feed.FeedWatchEvent", "schema": {"ref": "FeedWatchEvent"}}}
  ]
}`

type tick struct {
	N    int64  `json:"n"`
	Text string `json:"text,omitempty"`
}

type ticks = live.Events[any]

// feed is the application of feedManifest: every stream sends what watch
// returns.
type feed struct {
	watch func(r *http.Request) (ticks, error)

	mu    sync.Mutex
	open  int
	ended []dovela.StreamEvent
}

func (f *feed) server(t testing.TB, s dovela.Settings, opts ...dovela.Option) *dovela.Server {
	t.Helper()
	stream := func(w http.ResponseWriter, r *http.Request) error {
		events, err := f.watch(r)
		if err != nil {
			return err
		}
		return dovela.ServeEvents(w, r, events)
	}
	srv, err := dovela.New(dovela.App{Manifest: []byte(feedManifest), Routes: []dovela.Route{
		{ID: "feed.watch", Method: "GET", Path: "/feed/{topic}/events", Security: "apikey bearer", Handle: stream},
		{ID: "feed.open", Method: "GET", Path: "/feed/open", Security: "none", Handle: stream},
		{ID: "feed.pick", Method: "POST", Path: "/feed/pick", Security: "none", Handle: stream},
		{ID: "feed.bell", Method: "GET", Path: "/feed/bell", Security: "none", Handle: stream},
		{ID: "feed.last", Method: "GET", Path: "/feed/last", Security: "none", Handle: func(w http.ResponseWriter, _ *http.Request) error {
			_, err := io.WriteString(w, `{"w":"x"}`)
			return err
		}},
	}}, append(append(s.Options(), dovela.WithLogger(quiet()), dovela.WithObserver(dovela.Observer{
		StreamStart: func(context.Context, dovela.StreamEvent) { f.mu.Lock(); f.open++; f.mu.Unlock() },
		StreamEnd: func(_ context.Context, e dovela.StreamEvent) {
			f.mu.Lock()
			f.open--
			f.ended = append(f.ended, e)
			f.mu.Unlock()
		},
	})), opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// reasons waits for n streams to have ended and returns why.
func (f *feed) reasons(t testing.TB, n int) []string {
	t.Helper()
	for range 12000 {
		f.mu.Lock()
		if len(f.ended) >= n && f.open == 0 {
			var list []string
			for _, e := range f.ended {
				list = append(list, e.Reason)
			}
			f.ended = nil
			f.mu.Unlock()
			slices.Sort(list)
			return list
		}
		f.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fewer than %d streams ended", n)
	return nil
}

func (f *feed) running() int { f.mu.Lock(); defer f.mu.Unlock(); return f.open }

func feedSettings() dovela.Settings {
	s := rateLimited(testSettings(apiKey), 0, 0)
	s.HTTP.BodyMemory = 64 << 20
	return s
}

// send returns a stream of these events.
func send(events ...live.Event[any]) func(*http.Request) (ticks, error) {
	return func(*http.Request) (ticks, error) {
		return func(yield func(live.Event[any], error) bool) {
			for _, e := range events {
				if !yield(e, nil) {
					return
				}
			}
		}, nil
	}
}

// follow sends n events and waits for the stream to end.
func follow(n int) func(*http.Request) (ticks, error) {
	return func(r *http.Request) (ticks, error) {
		return func(yield func(live.Event[any], error) bool) {
			for i := range n {
				if !yield(live.Event[any]{ID: strconv.Itoa(i), Data: tick{N: int64(i)}}, nil) {
					return
				}
			}
			<-r.Context().Done()
		}, nil
	}
}

// flood sends events of size bytes for as long as somebody takes them.
func flood(size int) func(*http.Request) (ticks, error) {
	text := strings.Repeat("x", size)
	return func(*http.Request) (ticks, error) {
		return func(yield func(live.Event[any], error) bool) {
			for i := int64(0); yield(live.Event[any]{Data: tick{N: i, Text: text}}, nil); i++ {
			}
		}, nil
	}
}

// startTCP is start over a real TCP listener.
func startTCP(t testing.TB, srv *dovela.Server, s Settings, opts ...Option) (*harness, string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := New(s, append([]Option{WithListener(lis), WithLogger(quiet())}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, tr: tr, done: make(chan error, 1)}
	go func() { h.done <- tr.Serve(context.Background(), srv) }()
	if h.c, err = describeFor(srv.App(), srv.Operations(), s); err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	h.conn = dialTCP(t, addr)
	t.Cleanup(func() {
		_ = h.conn.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tr.Shutdown(ctx)
		if err := <-h.done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return h, addr
}

func dialTCP(t testing.TB, addr string, opts ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient(addr, append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// listen opens a stream on conn.
func (h *harness) listen(ctx context.Context, conn *grpc.ClientConn, name, params string) grpc.ClientStream {
	h.t.Helper()
	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, "/"+h.c.pkg+"."+h.c.service+"/"+name)
	if err != nil {
		h.t.Fatal(err)
	}
	h.send(stream, name, part{params: params, bare: true})
	return stream
}

// next reads a message of a stream as JSON.
func (h *harness) next(stream grpc.ClientStream, name string) (string, error) {
	_, md := h.method(name)
	msg := dynamicpb.NewMessage(md.Output())
	if err := stream.RecvMsg(msg); err != nil {
		return "", err
	}
	v, err := h.c.toJSON(msg)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(v)
	return string(b), err
}

// rest reads a stream to its end.
func (h *harness) rest(stream grpc.ClientStream, name string) (list []string, err error) {
	for {
		m, err := h.next(stream, name)
		if err == io.EOF {
			return list, nil
		}
		if err != nil {
			return list, err
		}
		list = append(list, m)
	}
}

func sameGoroutines(t *testing.T, before int) {
	t.Helper()
	for i := 0; runtime.NumGoroutine() > before; i++ {
		if i > 1000 {
			buf := make([]byte, 1<<20)
			t.Errorf("%d goroutines, %d before\n%s", runtime.NumGoroutine(), before, buf[:runtime.Stack(buf, true)])
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ───────────────────────── GRPC_EVENTS: the contract ─────────────────────────

func TestEventsContract(t *testing.T) {
	srv := (&feed{}).server(t, feedSettings())
	text, err := Proto(srv, Settings{Events: true})
	if err != nil {
		t.Fatal(err)
	}
	c, err := describeFor(srv.App(), srv.Operations(), Settings{Events: true})
	if err != nil {
		t.Fatal(err)
	}
	desc, err := proto.MarshalOptions{Deterministic: true}.Marshal(protodesc.ToFileDescriptorProto(c.desc))
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "../events/feed.proto", []byte(text))
	golden(t, "../events/feed.desc.hex", []byte(hex.EncodeToString(desc)+"\n"))
	for _, want := range []string{
		"rpc FeedWatch(FeedWatchRequest) returns (stream FeedWatchEvent2);",
		"optional string last_event_id",
		"optional string id = 30895;", "optional string event = 69676;", "  Tick data = 202946;", "  optional string data = 202946;", "  repeated Tick data = 202946;",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the contract has no %q:\n%s", want, text)
		}
	}
	for _, m := range c.methods {
		md := c.methodDesc(m)
		if events := m.name != "FeedLast"; md.IsStreamingServer() != events || md.IsStreamingClient() {
			t.Errorf("%s: streaming %v, %v", m.name, md.IsStreamingClient(), md.IsStreamingServer())
		}
	}
	// Without the setting they are left out, and a WebSocket always is.
	off, err := Proto(srv, Settings{Files: true})
	if err != nil || strings.Contains(off, "FeedWatch(") || strings.Contains(off, "stream") {
		t.Errorf("without GRPC_EVENTS (%v):\n%s", err, off)
	}
	ops := append(srv.Operations(), dovela.Operation{ID: "feed.desk", Method: "GET", Path: "/feed/desk", Stream: true, Message: &dovela.Schema{Type: "string"}},
		dovela.Operation{ID: "feed.replay", Method: "POST", Path: "/feed/replay", Stream: true, UploadTypes: []string{"text/csv"}})
	with, err := describeFor(srv.App(), ops, Settings{Events: true, Files: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := with.proto(srv.App()); strings.Contains(got, "FeedDesk") || strings.Contains(got, "FeedReplay") {
		t.Errorf("a WebSocket or an upload is published as a stream of events:\n%s", got)
	}
}

// contained checks that every method and message of small is in big, the
// same.
func contained(t *testing.T, what string, small, big *contract) {
	t.Helper()
	for i := range small.desc.Messages().Len() {
		was := small.desc.Messages().Get(i)
		now := big.desc.Messages().ByName(was.Name())
		if now == nil || !proto.Equal(protodesc.ToDescriptorProto(was), protodesc.ToDescriptorProto(now)) {
			t.Errorf("%s: message %s changed: %v", what, was.Name(), now)
		}
	}
	for _, m := range small.methods {
		was := protodesc.ToMethodDescriptorProto(small.methodDesc(m))
		now := big.desc.Services().Get(0).Methods().ByName(protoreflect.Name(m.name))
		if now == nil || !proto.Equal(was, protodesc.ToMethodDescriptorProto(now)) {
			t.Errorf("%s: method %s changed: %v", what, m.name, now)
		}
	}
}

// Neither setting renames what was published without it, whichever was turned
// on first, also when the types of the application are called like the
// messages of the new methods.
func TestEventsKeepNames(t *testing.T) {
	object := func(name, field string) *dovela.Schema {
		return &dovela.Schema{Name: name, Type: "object", Properties: []dovela.Property{{Name: field, Schema: &dovela.Schema{Type: "string", Format: "date-time"}}}}
	}
	twisted := []dovela.Operation{
		{ID: "b.watch", Method: "GET", Path: "/b", Stream: true, Output: object("AGetRequest", "x")},
		{ID: "c.watch", Method: "GET", Path: "/c", Stream: true, Output: object("AGetResponse", "y")},
		{ID: "a.get", Method: "GET", Path: "/a", FileTypes: []string{"text/csv"}},
		{ID: "a.put", Method: "POST", Path: "/a", UploadTypes: []string{"text/csv"}, Output: object("BWatchEvent", "z")},
		{ID: "a.old", Method: "GET", Path: "/old", Output: object("CWatchEvent", "o")},
	}
	depot := depotServer(t, &depot{}, testSettings(apiKey))
	feed := (&feed{}).server(t, feedSettings())
	for name, app := range map[string]struct {
		info dovela.AppInfo
		ops  []dovela.Operation
	}{
		"depot":   {depot.App(), depot.Operations()},
		"feed":    {feed.App(), feed.Operations()},
		"twisted": {feed.App(), twisted},
	} {
		of := func(s Settings) *contract {
			c, err := describeFor(app.info, app.ops, s)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return c
		}
		none, files, events, both := of(Settings{}), of(Settings{Files: true}), of(Settings{Events: true}), of(Settings{Files: true, Events: true})
		contained(t, name+": GRPC_FILES on v1.2.0", none, files)
		contained(t, name+": GRPC_EVENTS on v1.2.0", none, events)
		contained(t, name+": GRPC_EVENTS on GRPC_FILES", files, both)
		contained(t, name+": GRPC_FILES on GRPC_EVENTS", events, both)
		// Nothing of the operations with files is left in the contract without
		// them.
		if text := events.proto(app.info); strings.Contains(text, "bytes data") || name == "twisted" && (strings.Contains(text, "message APut") || !strings.Contains(text, "AGetRequest2")) {
			t.Errorf("%s with GRPC_EVENTS alone:\n%s", name, text)
		}
	}
	// What is wrong with an operation that is not published stops nothing.
	broken := append(slices.Clone(twisted[:1]), dovela.Operation{ID: "d.get", Method: "GET", Path: "/d", FileTypes: []string{"text/csv"},
		Params: []dovela.Parameter{{Name: "a-b", In: "query", Schema: &dovela.Schema{Type: "string"}}, {Name: "a_b", In: "query", Schema: &dovela.Schema{Type: "string"}}}},
		dovela.Operation{ID: "b_watch", Method: "GET", Path: "/e", FileTypes: []string{"text/csv"}})
	if _, err := describeFor(feed.App(), broken, Settings{Events: true}); err != nil {
		t.Error(err)
	}
	if _, err := describeFor(feed.App(), broken, Settings{Events: true, Files: true}); err == nil {
		t.Error("two operations with one method were published")
	}
}

// ─────────────────────────── GRPC_EVENTS: the calls ──────────────────────────

func TestEventStream(t *testing.T) {
	at := "2026-01-02T03:04:05Z"
	f := &feed{}
	f.watch = func(r *http.Request) (ticks, error) {
		return send(
			live.Event[any]{ID: "e-1", Kind: live.Position},
			live.Event[any]{ID: "e-2", Name: "price", Data: map[string]any{"n": 1<<60 + 1, "text": "two\nlines", "at": at, "by": map[string]int{"a": 1}}},
			live.Event[any]{ID: "e-3", Data: tick{N: 2, Text: r.PathValue("topic") + " " + r.Header.Get("Last-Event-ID")}},
			live.Event[any]{Data: nil},
			live.Event[any]{ID: "e-4", Kind: live.Reset},
			live.Event[any]{Kind: live.Reset},
			live.Event[any]{Kind: live.Position},
		)(r)
	}
	h, _ := startTCP(t, f.server(t, feedSettings()), Settings{Events: true})
	ctx := withKey(t.Context(), "x-request-id", "r-7")
	stream := h.listen(ctx, h.conn, "FeedWatch", `{"topic": "gold", "Last-Event-ID": "e-0"}`)
	header, err := stream.Header()
	if err != nil || fmt.Sprint(header.Get("x-request-id")) != "[r-7]" {
		t.Errorf("header %v, %v", header, err)
	}
	got, err := h.rest(stream, "FeedWatch")
	want := []string{
		`{"id":"e-1"}`,
		`{"data":{"at":"` + at + `","by":{"a":1},"n":1152921504606846977,"text":"two\nlines"},"event":"price","id":"e-2"}`,
		`{"data":{"n":2,"text":"gold e-0"},"event":"message","id":"e-3"}`,
		`{"event":"message"}`,
		`{"event":"dovela.reset","id":"e-4"}`,
		`{"event":"dovela.reset"}`,
		`{}`,
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%v\n%s\nwant\n%s", err, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := f.reasons(t, 1); got[0] != "done" {
		t.Error(got)
	}

	// The other shapes of data.
	f.watch = send(live.Event[any]{Name: "a", Data: "x"})
	if got, err := h.rest(h.listen(t.Context(), h.conn, "FeedOpen", ""), "FeedOpen"); err != nil || fmt.Sprint(got) != `[{"data":"x","event":"a"}]` {
		t.Error(got, err)
	}
	f.watch = func(r *http.Request) (ticks, error) {
		var in tick
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			return nil, err
		}
		return send(live.Event[any]{Data: []tick{in, in}}, live.Event[any]{Data: []tick{}})(r)
	}
	if got, err := h.rest(h.listen(t.Context(), h.conn, "FeedPick", `{"body": {"n": 5}}`), "FeedPick"); err != nil || fmt.Sprint(got) != `[{"data":[{"n":5},{"n":5}],"event":"message"} {"event":"message"}]` {
		t.Error(got, err)
	}
	f.watch = send(live.Event[any]{Data: "not documented"})
	if got, err := h.rest(h.listen(t.Context(), h.conn, "FeedBell", ""), "FeedBell"); err != nil || fmt.Sprint(got) != `[{"event":"message"}]` {
		t.Error(got, err)
	}
	// Unary methods go on as before.
	if out, err := h.call(t.Context(), "FeedLast", `{}`); err != nil || out["w"] != "x" {
		t.Error(out, err)
	}
}

func TestEventStreamHeartbeat(t *testing.T) {
	f := &feed{watch: follow(0)}
	s := feedSettings()
	s.HTTP.StreamHeartbeat = 30 * time.Millisecond
	h, _ := startTCP(t, f.server(t, s), Settings{Events: true, ReadTimeout: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream := h.listen(ctx, h.conn, "FeedOpen", "")
	for i := range 5 { // longer than the read timeout, which is for the request
		if m, err := h.next(stream, "FeedOpen"); m != "{}" || err != nil {
			t.Fatalf("message %d: %q, %v", i, m, err)
		}
	}
	cancel()
	if got := f.reasons(t, 1); got[0] != "client" {
		t.Error(got)
	}
}

// How each stream ends for the client.
func TestEventStreamEnds(t *testing.T) {
	one := live.Event[any]{ID: "1", Data: tick{N: 1}}
	fails := func(err error) func(*http.Request) (ticks, error) {
		return func(*http.Request) (ticks, error) {
			return func(yield func(live.Event[any], error) bool) { _ = yield(one, nil) && yield(one, err) }, nil
		}
	}
	f := &feed{}
	s := feedSettings()
	s.HTTP.StreamMaxDuration = 300 * time.Millisecond
	h, _ := startTCP(t, f.server(t, s), Settings{Events: true})
	key := withKey(t.Context())
	for name, c := range map[string]struct {
		watch  func(*http.Request) (ticks, error)
		ctx    context.Context
		events int
		want   string // outcome
		text   string
		reason string
	}{
		"done":  {send(one), key, 1, "OK", "", "done"},
		"error": {fails(fault.Conflict("feed_closed", "The feed is closed.")), key, 1, "Aborted feed_closed", "The feed is closed.", "error"},
		"panic": {func(*http.Request) (ticks, error) {
			return func(yield func(live.Event[any], error) bool) { yield(one, nil); panic("kaboom") }, nil
		}, key, 1, "Internal internal_error", "", "error"},
		"cut on purpose": {func(*http.Request) (ticks, error) {
			return func(yield func(live.Event[any], error) bool) { yield(one, nil); panic(http.ErrAbortHandler) }, nil
		}, key, 1, "Internal", "internal error", "error"},
		"a panic before the start": {func(*http.Request) (ticks, error) { panic("kaboom") }, key, 0, "Internal internal_error", "", ""},
		"max_duration":             {follow(1), key, 1, "Unavailable", "grpcdovela: the stream ended (max_duration): connect again", "max_duration"},
		"no credential":            {follow(1), t.Context(), 0, "Unauthenticated invalid_api_key", "", ""},
		"refused": {func(*http.Request) (ticks, error) {
			return nil, fault.Unavailable("feed_down", "The feed is down.").WithRetryAfter(3 * time.Second)
		}, key, 0, "Unavailable feed_down", "The feed is down.", ""},
	} {
		f.watch = c.watch
		got, err := h.rest(h.listen(c.ctx, h.conn, "FeedWatch", `{"topic": "a"}`), "FeedWatch")
		if len(got) != c.events || outcome(err) != c.want || c.text != "" && status.Convert(err).Message() != c.text {
			t.Errorf("%s: %d events, %s (%v)", name, len(got), outcome(err), err)
		}
		if name == "refused" && !strings.Contains(fmt.Sprint(status.Convert(err).Details()), "seconds:3") {
			t.Errorf("no RetryInfo: %v", status.Convert(err).Details())
		}
		if c.reason != "" {
			if got := f.reasons(t, 1); got[0] != c.reason {
				t.Errorf("%s: the observer says %v", name, got)
			}
		}
	}
	// The client's own ends.
	f.watch = follow(1)
	short, cancel := context.WithTimeout(key, 100*time.Millisecond)
	defer cancel()
	if _, err := h.rest(h.listen(short, h.conn, "FeedWatch", `{"topic": "a"}`), "FeedWatch"); outcome(err) != "DeadlineExceeded" {
		t.Error(err)
	}
	if got := f.reasons(t, 1); got[0] != "client" {
		t.Error(got)
	}
	if _, err := h.rest(h.listen(key, h.conn, "FeedWatch", ""), "FeedWatch"); outcome(err) != "InvalidArgument" {
		t.Error("no path parameter:", err)
	}
}

// The application ends the streams of a caller over gRPC too.
func TestEventStreamEndedByTheApplication(t *testing.T) {
	subject := make(chan string, 1)
	f := &feed{watch: func(r *http.Request) (ticks, error) {
		p, _ := dovela.PrincipalFrom(r.Context())
		subject <- p.Subject
		return follow(1)(r)
	}}
	srv := f.server(t, feedSettings())
	h, _ := startTCP(t, srv, Settings{Events: true})
	stream := h.listen(withKey(t.Context()), h.conn, "FeedWatch", `{"topic": "a"}`)
	if _, err := h.next(stream, "FeedWatch"); err != nil {
		t.Fatal(err)
	}
	if n := srv.EndStreams(<-subject); n != 1 {
		t.Errorf("%d streams ended", n)
	}
	const text = "grpcdovela: the stream ended (ended): connect again"
	if _, err := h.rest(stream, "FeedWatch"); outcome(err) != "Unavailable" || status.Convert(err).Message() != text {
		t.Error(err)
	}
	if got := f.reasons(t, 1); got[0] != "ended" {
		t.Error(got)
	}
}

// A client that does not read is let go a second after its access ends, and
// not after all the time that it has to read.
func TestEventStreamEndedDeafClient(t *testing.T) {
	subject := make(chan string, 1)
	f := &feed{watch: func(r *http.Request) (ticks, error) {
		p, _ := dovela.PrincipalFrom(r.Context())
		subject <- p.Subject
		return flood(8 << 10)(r)
	}}
	s := feedSettings()
	s.HTTP.StreamWriteTimeout = time.Minute
	srv := f.server(t, s)
	_, addr := startTCP(t, srv, Settings{Events: true})
	h, _ := startTCP(t, srv, Settings{Events: true})
	deaf := dialTCP(t, addr, grpc.WithInitialWindowSize(65535), grpc.WithInitialConnWindowSize(65535))
	stream := h.listen(withKey(t.Context()), deaf, "FeedWatch", `{"topic": "a"}`)
	if _, err := h.next(stream, "FeedWatch"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // the windows fill
	began := time.Now()
	if n := srv.EndStreams(<-subject); n != 1 {
		t.Errorf("%d streams ended", n)
	}
	if got := f.reasons(t, 1); got[0] != "ended" || time.Since(began) > 5*time.Second {
		t.Errorf("%v after %s", got, time.Since(began))
	}
	if _, err := h.rest(stream, "FeedWatch"); outcome(err) == "OK" || err == nil {
		t.Error("the client takes it for a whole stream")
	}
}

// Every reason of the server, and one that this version does not know, has a
// status, and only a stream that sent everything is OK.
func TestEventStreamStatus(t *testing.T) {
	h := &handler{srv: (&feed{}).server(t, feedSettings()), log: quiet(), m: &method{}}
	problem := []byte(`{"status":401,"code":"invalid_token","title":"Unauthorized"}`)
	gone := status.Error(codes.Canceled, "from gRPC")
	for _, c := range []struct {
		res     dovela.Result
		sink    eventSink
		closing bool
		want    string
	}{
		{dovela.Result{Status: 200, StreamEnd: "done"}, eventSink{}, false, "OK"},
		{dovela.Result{Status: 200, StreamEnd: "done"}, eventSink{}, true, "OK"},
		{dovela.Result{Status: 200, StreamEnd: "done"}, eventSink{err: errors.New("x")}, false, "Internal"},
		{dovela.Result{Status: 200, StreamEnd: "client"}, eventSink{}, false, "Canceled"},
		{dovela.Result{Status: 200, StreamEnd: "client"}, eventSink{err: gone}, false, "Canceled"},
		{dovela.Result{Status: 200, StreamEnd: "slow"}, eventSink{err: errors.New("x")}, false, "Canceled"},
		{dovela.Result{Status: 200, StreamEnd: "client"}, eventSink{}, true, "Unavailable"},
		{dovela.Result{Status: 499}, eventSink{}, true, "Unavailable"},
		{dovela.Result{Status: 499}, eventSink{}, false, "Canceled http_499"},
		{dovela.Result{Status: 200, StreamEnd: "client"}, eventSink{mismatch: true}, true, "Internal"},
		{dovela.Result{Status: 401, StreamEnd: "credentials", Body: problem}, eventSink{}, false, "Unauthenticated invalid_token"},
		{dovela.Result{Status: 401, StreamEnd: "credentials", Body: problem}, eventSink{}, true, "Unauthenticated invalid_token"},
		{dovela.Result{Status: 200, StreamEnd: "max_duration"}, eventSink{}, false, "Unavailable"},
		{dovela.Result{Status: 200, StreamEnd: "shutdown"}, eventSink{}, false, "Unavailable"},
		{dovela.Result{Status: 200, StreamEnd: "ended"}, eventSink{}, false, "Unavailable"},
		{dovela.Result{Status: 200, StreamEnd: "something new"}, eventSink{}, false, "Unavailable"},
		{dovela.Result{Status: 200}, eventSink{}, false, "Internal"},
	} {
		c.res.Header = http.Header{}
		if got := outcome(h.ended(t.Context(), &c.res, &c.sink, c.closing)); got != c.want {
			t.Errorf("%d %q, closing %v, sink %v: %s, want %s", c.res.Status, c.res.StreamEnd, c.closing, c.sink.err, got, c.want)
		}
	}
	late, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	if got := outcome(h.ended(late, &dovela.Result{Status: 200, StreamEnd: "client"}, &eventSink{}, false)); got != "DeadlineExceeded" {
		t.Error("past the deadline of the client:", got)
	}
}

// Events that the contract cannot carry end the call as a failure of the
// server, and the log tells why without the data.
func TestEventStreamBadData(t *testing.T) {
	for name, c := range map[string]struct {
		e    live.Event[any]
		log  string
		data string
	}{
		"type":   {live.Event[any]{Data: map[string]any{"n": "s3cret"}}, "n: want int64, got a string", "s3cret"},
		"range":  {live.Event[any]{Data: map[string]any{"small": 98765432101}}, "small: the value does not fit 32 bits", "98765432101"},
		"whole":  {live.Event[any]{Data: map[string]any{"n": 1.2345}}, "n: the value is not a 64-bit integer", "1.2345"},
		"date":   {live.Event[any]{Data: map[string]any{"at": "s3cret"}}, "at: the value is not a date-time", "s3cret"},
		"far":    {live.Event[any]{Data: map[string]any{"at": "0000-01-01T00:00:00Z"}}, "at: the value is outside the dates", "0000-01-01"},
		"key":    {live.Event[any]{Data: map[string]any{"by": map[string]any{"ana\"s3cret": "x"}}}, "by: [key]: want int64", "s3cret"},
		"both":   {live.Event[any]{Data: map[string]any{"by": map[string]any{"s3cret": 1.5}}}, "by: [key]: the value is not a 64-bit integer", "s3cret"},
		"object": {live.Event[any]{Data: "s3cret"}, "want an object", "s3cret"},
		"id":     {live.Event[any]{ID: "\xffs3cret", Data: tick{}}, "not valid UTF-8", "s3cret"},
		"name":   {live.Event[any]{Name: "\xffs3cret", Data: tick{}}, "not valid UTF-8", "s3cret"},
	} {
		// As the last event, which must not make the call a success, and
		// before others.
		for _, after := range []int{0, 1} {
			var book logBook
			f := &feed{watch: send(append([]live.Event[any]{{Data: tick{N: 1}}, c.e}, slices.Repeat([]live.Event[any]{{Data: tick{N: 2}}}, after)...)...)}
			h, _ := startTCP(t, f.server(t, feedSettings()), Settings{Events: true}, WithLogger(book.logger()))
			got, err := h.rest(h.listen(withKey(t.Context(), "x-request-id", "r-9"), h.conn, "FeedWatch", `{"topic": "a"}`), "FeedWatch")
			if len(got) != 1 || outcome(err) != "Internal" || status.Convert(err).Message() != "internal error" {
				t.Errorf("%s: %v, %v", name, got, err)
			}
			if ends := f.reasons(t, 1); ends[0] != "error" {
				t.Errorf("%s: recorded as %s", name, ends[0])
			}
			log := strings.ReplaceAll(book.String(), `\"`, `"`)
			if !strings.Contains(log, "level=ERROR") || !strings.Contains(log, "request_id=r-9") || !strings.Contains(log, c.log) || strings.Contains(log, c.data) {
				t.Errorf("%s: %s", name, log)
			}
		}
	}
}

// What a call may send before anyone is authenticated has the bounds of a
// unary call.
func TestEventStreamBeforeAuth(t *testing.T) {
	f := &feed{watch: func(*http.Request) (ticks, error) { t.Error("the handler ran"); return nil, nil }}
	h, _ := startTCP(t, f.server(t, feedSettings()), Settings{Events: true, ReadTimeout: 100 * time.Millisecond, MaxMessageElements: 5, MaxMessageBytes: 1000})
	path := "/feed.v1.FeedService/"
	// A call that sends nothing.
	stream, err := h.conn.NewStream(t.Context(), &grpc.StreamDesc{ServerStreams: true}, path+"FeedWatch")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.RecvMsg(dynamicpb.NewMessage(h.c.desc.Messages().ByName("FeedWatchEvent2"))); outcome(err) != "Canceled" {
		t.Error("nothing sent:", err)
	}
	by := `{"body": {"by": {"a": 1, "b": 2, "c": 3}}}`
	if _, err := h.rest(h.listen(t.Context(), h.conn, "FeedPick", by), "FeedPick"); outcome(err) != "ResourceExhausted" || !strings.Contains(err.Error(), "GRPC_MAX_MESSAGE_ELEMENTS") {
		t.Error("too many elements:", err)
	}
	if _, err := h.rest(h.listen(t.Context(), h.conn, "FeedPick", `{"body": {"text": "`+strings.Repeat("x", 2000)+`"}}`), "FeedPick"); outcome(err) != "ResourceExhausted" {
		t.Error("too large:", err)
	}
	if s := (Settings{Events: true}); !s.hardened() || !(Settings{Files: true}).hardened() || (Settings{}).hardened() {
		t.Error("the receive path")
	}
	// The gate is free: as many calls as slots, and more, still pass it.
	f.watch = send(live.Event[any]{Data: []tick{}})
	for range 2 * (Settings{Events: true}).withDefaults().decodeSlots() {
		if _, err := h.rest(h.listen(t.Context(), h.conn, "FeedPick", ""), "FeedPick"); err != nil {
			t.Fatal(err)
		}
	}
}

// Streams over gRPC and HTTP share the limits, and a place comes back when the
// stream ends.
func TestEventStreamLimits(t *testing.T) {
	f := &feed{watch: follow(1)}
	s := feedSettings()
	s.HTTP.MaxStreams, s.HTTP.MaxStreamsPerClient = 3, 2
	srv := f.server(t, s)
	h, _ := startTCP(t, srv, Settings{Events: true})
	hs := httptest.NewServer(srv.Handler())
	defer func() { hs.CloseClientConnections(); hs.Close() }()
	res, err := http.Get(hs.URL + "/feed/open")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	open := func(ctx context.Context, name, params string) (func(), error) {
		ctx, cancel := context.WithCancel(ctx)
		stream := h.listen(ctx, h.conn, name, params)
		_, err := h.next(stream, name)
		if md, _ := stream.Header(); err != nil && len(md["x-request-id"]) != 1 {
			t.Error("the metadata of a refusal is", md)
		}
		return cancel, err
	}
	f.watch = func(r *http.Request) (ticks, error) {
		return func(yield func(live.Event[any], error) bool) {
			yield(live.Event[any]{Kind: live.Position, ID: "1"}, nil)
			<-r.Context().Done()
		}, nil
	}
	first, err := open(t.Context(), "FeedOpen", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(t.Context(), "FeedOpen", ""); outcome(err) != "ResourceExhausted too_many_streams" {
		t.Error("over the limit of the client:", err)
	}
	keyed, err := open(withKey(t.Context()), "FeedWatch", `{"topic": "a"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(withKey(t.Context()), "FeedWatch", `{"topic": "a"}`); outcome(err) != "Unavailable overloaded" {
		t.Error("over the limit of all:", err)
	}
	first()
	for i := 0; f.running() > 2; i++ {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // the place is given back after the observer
	again, err := open(t.Context(), "FeedOpen", "")
	if err != nil {
		t.Error("a place that was left is not given:", err)
	}
	again()
	keyed()
	_ = res.Body.Close()
	f.reasons(t, 4)
}

// A client that leaves in the middle ends its stream, whichever way, and the
// others on the connection go on. Nothing is left.
func TestEventStreamClientLeaves(t *testing.T) {
	const streams = 60
	f := &feed{watch: func(r *http.Request) (ticks, error) {
		return func(yield func(live.Event[any], error) bool) {
			for i := int64(0); ; i++ {
				if !yield(live.Event[any]{Data: strconv.FormatInt(i, 10)}, nil) {
					return
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(5 * time.Millisecond):
				}
			}
		}, nil
	}}
	h, addr := startTCP(t, f.server(t, feedSettings()), Settings{Events: true})
	f2 := f.watch
	f.watch = send(live.Event[any]{Data: "x"})
	if _, err := h.rest(h.listen(t.Context(), h.conn, "FeedOpen", ""), "FeedOpen"); err != nil { // the connection exists
		t.Fatal(err)
	}
	f.reasons(t, 1)
	f.watch = f2
	before := runtime.NumGoroutine()

	other := dialTCP(t, addr)
	var wg, read sync.WaitGroup
	for i := range streams {
		ctx, cancel := context.WithCancel(t.Context())
		conn := h.conn
		if i%3 == 0 {
			conn = other
		}
		stream := h.listen(ctx, conn, "FeedOpen", "")
		read.Add(1)
		wg.Go(func() {
			defer func() { cancel() }()
			defer read.Done()
			for n := range 5 + i%7 {
				m, err := h.next(stream, "FeedOpen")
				if want := fmt.Sprintf(`{"data":"%d","event":"message"}`, n); err != nil || m != want {
					t.Errorf("stream %d: %s, %v; want %s", i, m, err, want)
					return
				}
			}
			if conn == other { // cut with its connection
				wg.Go(func() { _, _ = h.rest(stream, "FeedOpen") })
				cancel = func() {}
			}
		})
	}
	read.Wait()
	_ = other.Close()
	wg.Wait()
	for _, r := range f.reasons(t, streams) {
		if r != "client" {
			t.Errorf("a stream ended as %s", r)
		}
	}
	sameGoroutines(t, before)
}

// A stream that was cut goes on where it was: over a hub, no event is lost and
// none comes twice.
func TestEventStreamResume(t *testing.T) {
	const events = 500
	hub := live.NewHub[any](live.WithHistory(2 * events))
	defer hub.Close()
	f := &feed{watch: func(r *http.Request) (ticks, error) {
		return hub.Subscribe(r.Context(), r.Header.Get("Last-Event-ID"), r.PathValue("topic")), nil
	}}
	h, addr := startTCP(t, f.server(t, feedSettings()), Settings{Events: true})
	_, md := h.method("FeedWatch")
	fs := md.Output().Fields()
	ready := make(chan struct{})
	go func() {
		<-ready
		for i := range events {
			_ = hub.Publish(context.Background(), "gold", "", tick{N: int64(i)})
			if i%10 == 0 {
				time.Sleep(time.Millisecond)
			}
		}
	}()
	var got []int64
	last, cuts := "", 0
	once := sync.OnceFunc(func() { close(ready) })
	for len(got) < events {
		conn := dialTCP(t, addr)
		ctx, cancel := context.WithCancel(withKey(t.Context()))
		params, _ := json.Marshal(map[string]string{"topic": "gold", "Last-Event-ID": last})
		if last == "" {
			params = []byte(`{"topic": "gold"}`)
		}
		stream := h.listen(ctx, conn, "FeedWatch", string(params))
		for range 40 {
			msg := dynamicpb.NewMessage(md.Output())
			if err := stream.RecvMsg(msg); err != nil {
				t.Fatal(err)
			}
			if name := msg.Get(fs.ByName(eventName)).String(); name == resetEvent {
				t.Fatal("reset")
			}
			if id := msg.Get(fs.ByName(eventID)).String(); id != "" {
				last = id
				once()
			}
			if msg.Has(fs.ByName(eventData)) {
				data := msg.Get(fs.ByName(eventData)).Message()
				got = append(got, data.Get(data.Descriptor().Fields().ByName("n")).Int())
			}
			if len(got) == events {
				break
			}
		}
		cuts++
		if cuts%2 == 0 {
			cancel()
		}
		_ = conn.Close() // with events on their way
		cancel()
	}
	for i, n := range got {
		if n != int64(i) {
			t.Fatalf("event %d is number %d, after %d cuts", i, n, cuts)
		}
	}
	if cuts < 5 {
		t.Errorf("%d cuts", cuts)
	}
	for range 1000 {
		if hub.Subscribers() == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Errorf("%d subscribers are left", hub.Subscribers())
}

// The stop of the transport, or of the whole server, ends the streams at once
// and tells the clients to connect again.
func TestEventStreamShutdown(t *testing.T) {
	const streams = 50
	for _, whole := range []bool{false, true} {
		f := &feed{watch: follow(3)}
		var srv *dovela.Server
		var h *harness
		stop := func() error { return h.tr.Shutdown(context.Background()) }
		before := runtime.NumGoroutine()
		if whole {
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			tr, err := New(Settings{Events: true}, WithListener(lis), WithLogger(quiet()))
			if err != nil {
				t.Fatal(err)
			}
			srv = f.server(t, feedSettings(), dovela.WithTransport(tr))
			web, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			served := make(chan error, 1)
			go func() { served <- srv.Serve(ctx, web) }()
			h = &harness{t: t, tr: tr, conn: dialTCP(t, lis.Addr().String())}
			if h.c, err = describeFor(srv.App(), srv.Operations(), Settings{Events: true}); err != nil {
				t.Fatal(err)
			}
			waitServing(t, tr)
			stop = func() error { cancel(); return <-served }
		} else {
			h, _ = startTCP(t, f.server(t, feedSettings()), Settings{Events: true})
		}
		var list []grpc.ClientStream
		for range streams {
			stream := h.listen(t.Context(), h.conn, "FeedBell", "")
			for range 3 {
				if _, err := h.next(stream, "FeedBell"); err != nil {
					t.Fatal(err)
				}
			}
			list = append(list, stream)
		}
		began := time.Now()
		if err := stop(); err != nil {
			t.Error(err)
		}
		if took := time.Since(began); took > 3*time.Second {
			t.Errorf("the shutdown took %s", took)
		}
		for i, stream := range list {
			got, err := h.rest(stream, "FeedBell")
			if len(got) != 0 || outcome(err) != "Unavailable" || !strings.Contains(err.Error(), "the stream ended (shutdown): connect again") {
				t.Errorf("whole server %v, stream %d: %d events, %v", whole, i, len(got), err)
			}
		}
		for _, r := range f.reasons(t, streams) {
			if r != "shutdown" && (whole || r != "client") {
				t.Errorf("a stream ended as %s", r)
			}
		}
		_ = h.conn.Close()
		if whole {
			sameGoroutines(t, before+1) // the one of os/signal, for the process
		}
	}
}

// A panic in the stream that an interceptor wrapped does not stop the process
// nor end the call with OK, also at the last event.
func TestEventSendPanics(t *testing.T) {
	var sends atomic.Int64
	f := &feed{watch: send(slices.Repeat([]live.Event[any]{{Data: "x"}}, 3)...)}
	h, _ := startTCP(t, f.server(t, feedSettings()), Settings{Events: true},
		WithServerOptions(grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			return next(srv, panicStream{ss, &sends})
		})))
	got, err := h.rest(h.listen(t.Context(), h.conn, "FeedOpen", ""), "FeedOpen")
	if len(got) != 2 || outcome(err) != "Internal internal_error" {
		t.Errorf("%d events, %v", len(got), err)
	}
	if got := f.reasons(t, 1); got[0] != "error" {
		t.Error(got)
	}
	if got, err := h.rest(h.listen(t.Context(), h.conn, "FeedOpen", ""), "FeedOpen"); len(got) != 3 || err != nil {
		t.Errorf("after the panic: %d events, %v", len(got), err)
	}
}

// An interceptor that hides the context of the transport leaves no way to end
// a call whose client does not read: it is refused.
func TestEventsNeedTheContextOfTheTransport(t *testing.T) {
	f := &feed{watch: follow(1)}
	h, _ := startTCP(t, f.server(t, feedSettings()), Settings{Events: true},
		WithServerOptions(grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			return next(srv, foreignStream{ss})
		})))
	if _, err := h.rest(h.listen(t.Context(), h.conn, "FeedOpen", ""), "FeedOpen"); outcome(err) != "Internal" {
		t.Error(err)
	}
}

func TestEventInterceptorsNoted(t *testing.T) {
	pass := grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		return next(ctx, req)
	})
	for text, s := range map[string]Settings{
		"the event methods of GRPC_EVENTS (they":                                 {Events: true},
		"the upload, file and event methods of GRPC_FILES and GRPC_EVENTS (they": {Events: true, Files: true},
	} {
		var book logBook
		h, _ := startTCP(t, (&feed{}).server(t, feedSettings()), s, WithServerOptions(pass), WithLogger(book.logger()))
		for range 2 {
			if _, err := h.call(t.Context(), "FeedLast", `{}`); err != nil {
				t.Fatal(err)
			}
		}
		if book.count(text) != 1 {
			t.Errorf("%q:\n%s", text, book.String())
		}
	}
}

// proxy is a TCP proxy that can stop forwarding, as a network that goes away
// without closing anything.
func proxy(t *testing.T, to string) (addr string, vanish func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	pipe := func(dst, src net.Conn) {
		buf := make([]byte, 4<<10)
		for {
			n, err := src.Read(buf)
			if err != nil {
				return
			}
			select {
			case <-gone:
				<-t.Context().Done()
				return
			default:
			}
			if _, err := dst.Write(buf[:n]); err != nil {
				return
			}
		}
	}
	go func() {
		for {
			a, err := lis.Accept()
			if err != nil {
				return
			}
			b, err := net.Dial("tcp", to)
			if err != nil {
				_ = a.Close()
				return
			}
			context.AfterFunc(t.Context(), func() { _ = a.Close(); _ = b.Close() })
			go pipe(a, b)
			go pipe(b, a)
		}
	}()
	t.Cleanup(func() { _ = lis.Close() })
	return lis.Addr().String(), sync.OnceFunc(func() { close(gone) })
}

// Clients that do not read, that read slowly and that vanish, and a credential
// that is revoked, all at once on one server: these are the times that the
// server gives (15 seconds to read, 30 and a little more to check a
// credential again), so this test takes as long as the longest.
func TestEventStreamLongRunning(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the time that a client has to read and for the check of the credentials")
	}
	const silent, size = 20, 8 << 10
	f := &feed{}
	var revoked atomic.Bool
	quietly, noisily := follow(1), flood(size)
	f.watch = func(r *http.Request) (ticks, error) {
		if r.PathValue("topic") == "flood" {
			return noisily(r)
		}
		return quietly(r)
	}
	s := feedSettings()
	s.HTTP.StreamHeartbeat = time.Second
	srv := f.server(t, s, dovela.WithBearer(func(context.Context, string) (dovela.Principal, error) {
		if revoked.Load() {
			return dovela.Principal{}, errors.New("expired")
		}
		return dovela.Principal{Subject: "ana"}, nil
	}))
	h, addr := startTCP(t, srv, Settings{Events: true})
	small := []grpc.DialOption{grpc.WithInitialWindowSize(65535), grpc.WithInitialConnWindowSize(1 << 20)}
	key := withKey(t.Context())
	warm := h.listen(key, h.conn, "FeedWatch", `{"topic": "quiet"}`)
	if _, err := h.next(warm, "FeedWatch"); err != nil {
		t.Fatal(err)
	}
	before, bodies := runtime.NumGoroutine(), dovela.Memory().Bodies

	ctx, cancel := context.WithCancel(key)
	defer cancel()
	began := time.Now()
	deaf := dialTCP(t, addr, small...)
	var list []grpc.ClientStream
	for range silent {
		list = append(list, h.listen(ctx, deaf, "FeedWatch", `{"topic": "flood"}`))
	}
	via, vanish := proxy(t, addr)
	lost := dialTCP(t, via, small...)
	vanishing := h.listen(ctx, lost, "FeedWatch", `{"topic": "flood"}`)
	if _, err := h.next(vanishing, "FeedWatch"); err != nil {
		t.Fatal(err)
	}
	vanish()
	// One that takes a tenth of a second for each event of 8 KiB, on a
	// connection of its own: slow, and never cut for it.
	var slowly atomic.Int64
	slowConn := dialTCP(t, addr, small...)
	slowCtx, slowEnds := context.WithCancel(key)
	slowDone := make(chan error, 1)
	reader := h.listen(slowCtx, slowConn, "FeedWatch", `{"topic": "flood"}`)
	go func() {
		for {
			if _, err := h.next(reader, "FeedWatch"); err != nil {
				slowDone <- err
				return
			}
			slowly.Add(1)
			time.Sleep(100 * time.Millisecond)
		}
	}()
	// One whose key is revoked meanwhile.
	temporary := h.listen(metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer t"), h.conn, "FeedWatch", `{"topic": "quiet"}`)
	if _, err := h.next(temporary, "FeedWatch"); err != nil {
		t.Fatal(err)
	}
	revoked.Store(true)

	// The ones that do not read are cut after 15 seconds, and only them.
	for f.running() > 3 {
		if time.Since(began) > 25*time.Second {
			t.Fatalf("%d streams go on after %s", f.running(), time.Since(began))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if took := time.Since(began); took < 14*time.Second {
		t.Errorf("the clients that do not read were cut after %s", took)
	}
	f.mu.Lock()
	if len(f.ended) != silent+1 {
		t.Errorf("%d streams ended", len(f.ended))
	}
	for _, e := range f.ended {
		if e.Reason != "slow" {
			t.Errorf("a client that does not read ended as %s", e.Reason)
		}
		// What waited is bounded: 64 KiB in the server, as much in gRPC, and
		// the window of the client.
		if n := e.Events * size; n > 6*64<<10 {
			t.Errorf("%d bytes of events were taken for a client that does not read", n)
		}
	}
	f.mu.Unlock()
	for i, stream := range list {
		got, err := h.rest(stream, "FeedWatch")
		if outcome(err) != "Canceled" || len(got)*size > 3*64<<10 {
			t.Errorf("client %d: %d events, then %v", i, len(got), err)
		}
	}

	// The credential.
	got, err := h.rest(temporary, "FeedWatch")
	if took := time.Since(began); outcome(err) != "Unauthenticated invalid_token" || took > 40*time.Second {
		t.Errorf("after %s and %d heartbeats: %v", took, len(got), err)
	}
	if n := slowly.Load(); n < 100 {
		t.Errorf("the slow reader got %d events", n)
	}
	slowEnds()
	if err := <-slowDone; outcome(err) != "Canceled" {
		t.Error(err)
	}
	if got, err := h.next(warm, "FeedWatch"); err != nil {
		t.Errorf("the other stream of the connection: %s, %v", got, err)
	}
	cancel()
	for _, conn := range []*grpc.ClientConn{deaf, lost, slowConn} {
		_ = conn.Close()
	}
	for f.running() > 1 {
		time.Sleep(10 * time.Millisecond)
	}
	if n := dovela.Memory().Bodies; n != bodies {
		t.Errorf("%d bytes of the body budget, %d before", n, bodies)
	}
	// The pipes of the proxy, and the server's side of the connection that
	// vanished, which nobody closed, stay until the test ends.
	sameGoroutines(t, before+16)
}

// A client that does not read cannot hold the shutdown for longer than the
// time that it has.
func TestEventStreamShutdownWithDeafClient(t *testing.T) {
	const limit = 500 * time.Millisecond
	before := runtime.NumGoroutine()
	f := &feed{watch: flood(8 << 10)}
	h, addr := startTCP(t, f.server(t, feedSettings()), Settings{Events: true})
	deaf := dialTCP(t, addr, grpc.WithInitialWindowSize(65535), grpc.WithInitialConnWindowSize(65535))
	stream := h.listen(withKey(t.Context()), deaf, "FeedWatch", `{"topic": "a"}`)
	if _, err := h.next(stream, "FeedWatch"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // the windows fill
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	began := time.Now()
	if err := h.tr.Shutdown(ctx); err == nil || time.Since(began) > 5*limit {
		t.Errorf("after %s: %v", time.Since(began), err)
	}
	if got := f.reasons(t, 1); got[0] != "client" {
		t.Error(got)
	}
	if _, err := h.rest(stream, "FeedWatch"); outcome(err) != "Unavailable" {
		t.Error(err)
	}
	_, _ = deaf.Close(), h.conn.Close()
	sameGoroutines(t, before)
}

// The deadline of the client is what ends the call, not the time that it has
// to read, also when it does not read.
func TestEventStreamClientDeadline(t *testing.T) {
	const calls = 20
	for topic, watch := range map[string]func(*http.Request) (ticks, error){"quiet": follow(1), "flood": flood(8 << 10)} {
		f := &feed{watch: watch}
		ended := make(chan error, calls)
		h, addr := startTCP(t, f.server(t, feedSettings()), Settings{Events: true}, WithServerOptions(grpc.StreamInterceptor(
			func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
				err := next(srv, ss)
				ended <- err
				return err
			})))
		conn := dialTCP(t, addr, grpc.WithInitialWindowSize(65535), grpc.WithInitialConnWindowSize(1<<20))
		ctx, cancel := context.WithTimeout(withKey(t.Context()), 300*time.Millisecond)
		for range calls {
			h.listen(ctx, conn, "FeedWatch", `{"topic": "a"}`)
		}
		// The client also resets the calls at its deadline, which may arrive
		// first, and a call may reach it before its stream starts.
		got := map[string]int{}
		for range calls {
			got[outcome(<-ended)]++
		}
		if got["DeadlineExceeded"]+got["Canceled"]+got["Unavailable timeout"] != calls {
			t.Errorf("%s: %v", topic, got)
		}
		cancel()
		// Every call has returned. One may have had no time to start.
		f.mu.Lock()
		if f.open != 0 || len(f.ended) == 0 {
			t.Errorf("%s: %d streams ended and %d go on", topic, len(f.ended), f.open)
		}
		for _, e := range f.ended {
			if e.Reason != "client" {
				t.Errorf("%s: ended as %s", topic, e.Reason)
			}
		}
		f.mu.Unlock()
	}
}

// waitingStream is a stream whose messages do not leave until its call ends.
type waitingStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s waitingStream) Context() context.Context { return s.ctx }

func (s waitingStream) SendMsg(any) error {
	<-s.ctx.Done()
	time.Sleep(50 * time.Millisecond) // for a timer that must not fire
	return status.FromContextError(s.ctx.Err()).Err()
}

// A message that does not leave in time cancels its call, unless the deadline
// of the client ends it before.
func TestEventStreamWriteDeadline(t *testing.T) {
	srv := (&feed{}).server(t, feedSettings())
	c, err := describeFor(srv.App(), srv.Operations(), Settings{Events: true})
	if err != nil {
		t.Fatal(err)
	}
	out := c.desc.Services().Get(0).Methods().ByName("FeedWatch").Output()
	h := &handler{c: c, out: out, event: newEventFields(out), log: quiet()}
	for _, client := range []time.Duration{0, 20 * time.Millisecond} {
		call, cancel := context.WithCancel(t.Context())
		var deadline time.Time
		if client > 0 {
			call, cancel = context.WithTimeout(call, client)
			deadline, _ = call.Deadline()
		}
		canceled := 0
		sink := &eventSink{h: h, stream: waitingStream{ctx: call}, cancel: func() { canceled++; cancel() }, deadline: deadline}
		write, done := context.WithTimeout(call, 40*time.Millisecond)
		err := sink.event(write, live.Event[json.RawMessage]{Kind: live.Position})
		done()
		cancel()
		want, times := "Canceled", 1
		if client > 0 {
			want, times = "DeadlineExceeded", 0
		}
		if outcome(err) != want || canceled != times {
			t.Errorf("deadline of the client %s: %v, canceled %d times", client, err, canceled)
		}
	}
}

// limitedStream is the stream of an interceptor that gives calls a deadline.
type limitedStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s limitedStream) Context() context.Context { return s.ctx }

// gRPC does not know the deadline that an interceptor gives to a call: a
// client that does not read is cut all the same, and one that reads gets the
// status of the deadline.
func TestEventStreamInterceptorDeadline(t *testing.T) {
	f := &feed{watch: flood(8 << 10)}
	h, addr := startTCP(t, f.server(t, feedSettings()), Settings{Events: true}, WithServerOptions(grpc.StreamInterceptor(
		func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			ctx, cancel := context.WithTimeout(ss.Context(), 500*time.Millisecond)
			defer cancel()
			return next(srv, limitedStream{ss, ctx})
		})))
	deaf := dialTCP(t, addr, grpc.WithInitialWindowSize(65535), grpc.WithInitialConnWindowSize(1<<20))
	// The deadline of the client, far away, changes nothing.
	far, cancel := context.WithTimeout(withKey(t.Context()), time.Hour)
	defer cancel()
	for _, ctx := range []context.Context{withKey(t.Context()), far} {
		h.listen(ctx, deaf, "FeedWatch", `{"topic": "a"}`)
	}
	reader := h.listen(withKey(t.Context()), h.conn, "FeedWatch", `{"topic": "a"}`)
	began := time.Now()
	if _, err := h.rest(reader, "FeedWatch"); outcome(err) != "DeadlineExceeded" {
		t.Error("a client that reads:", err)
	}
	for _, reason := range f.reasons(t, 3) {
		if reason != "client" {
			t.Error("ended as", reason)
		}
	}
	if took := time.Since(began); took > 12*time.Second { // well before the 15 seconds to read
		t.Errorf("the clients that do not read held their streams for %s", took)
	}
}

// What a stream holds of its call is bounded as over HTTP, and its header
// parameters are what a header can be.
func TestEventStreamParameterLimits(t *testing.T) {
	f := &feed{watch: func(*http.Request) (ticks, error) { t.Error("the handler ran"); return nil, errors.New("no") }}
	h, _ := startTCP(t, f.server(t, feedSettings()), Settings{Events: true})
	call := func(id string) error {
		params, _ := json.Marshal(map[string]string{"topic": "a", "Last-Event-ID": id})
		_, err := h.next(h.listen(withKey(t.Context()), h.conn, "FeedWatch", string(params)), "FeedWatch")
		return err
	}
	if err := call(strings.Repeat("x", 1_000_000)); outcome(err) != "ResourceExhausted headers_too_large" {
		t.Error(err)
	}
	if err := call("a\r\nid: 9\x00"); outcome(err) != "InvalidArgument invalid_input" {
		t.Error(err)
	}
	f.watch = follow(1)
	if err := call(strings.Repeat("x", 32<<10)); err != nil {
		t.Error("within the limit:", err)
	}
}
