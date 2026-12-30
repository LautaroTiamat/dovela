package wsdovela

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/live"
	"github.com/LautaroTiamat/dovela/rt"
	"github.com/coder/websocket"
)

const manifest = `{
  "schema": 1,
  "generator": "dovela test",
  "app": {"name": "Items", "version": "1.0.0", "module": "example.com/items"},
  "endpoints": [{"id": "items.desk", "method": "GET", "path": "/desk", "summary": "Talks.", "security": "none", "status": 101, "stream": true, "message": {"name": "Item"}}],
  "schemas": [{"name": "Item", "type": "object"}]
}`

type item struct {
	N    int    `json:"n"`
	Text string `json:"text,omitempty"`
}

type fixture struct {
	addr string
	stop func() error // what the server returns
	ends chan dovela.StreamEvent
	log  *buffer
}

type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// serve runs a server whose only endpoint is socket.
func serve(t *testing.T, s Settings, change func(*dovela.Settings), socket func(context.Context) (live.Socket[item, item], error)) *fixture {
	t.Helper()
	f := &fixture{ends: make(chan dovela.StreamEvent, 100), log: &buffer{}}
	st, off := dovela.DefaultSettings(), false
	st.Docs.Enabled = &off
	if change != nil {
		change(&st)
	}
	svc := &dovela.Service{Settings: st, Logger: slog.New(slog.NewTextHandler(f.log, nil))}
	if err := Setup(svc, s); err != nil {
		t.Fatal(err)
	}
	srv, err := dovela.New(dovela.App{Manifest: []byte(manifest), Routes: []dovela.Route{{ID: "items.desk", Method: "GET", Path: "/desk", Security: "none",
		Handle: func(w http.ResponseWriter, r *http.Request) error {
			out, err := socket(r.Context())
			if err != nil {
				return err
			}
			return dovela.ServeSocket(w, r, "Desk message", out, func(r *http.Request, message []byte, in *item) error {
				return rt.DecodeMessage(r, message, in)
			})
		}}}}, svc.Options(dovela.WithObserver(dovela.Observer{StreamEnd: func(_ context.Context, e dovela.StreamEvent) { f.ends <- e }}))...)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.addr = l.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	f.stop = sync.OnceValue(func() error { cancel(); return <-done })
	t.Cleanup(func() { _ = f.stop() })
	return f
}

func (f *fixture) dial(t *testing.T, o *websocket.DialOptions) *websocket.Conn {
	t.Helper()
	c, resp, err := websocket.Dial(t.Context(), "ws://"+f.addr+"/desk", o)
	if err != nil {
		t.Fatal(resp, err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	return c
}

func (f *fixture) ended(t *testing.T) dovela.StreamEvent {
	t.Helper()
	select {
	case e := <-f.ends:
		return e
	case <-time.After(10 * time.Second):
		t.Fatal("it did not end")
		return dovela.StreamEvent{}
	}
}

func send(t *testing.T, c *websocket.Conn, m string) {
	t.Helper()
	if err := c.Write(t.Context(), websocket.MessageText, []byte(m)); err != nil {
		t.Fatal(err)
	}
}

func next(t *testing.T, c *websocket.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	kind, b, err := c.Read(ctx)
	if err != nil || kind != websocket.MessageText {
		t.Fatal(kind, err)
	}
	return string(b)
}

// closed returns how the server closed c.
func closed(t *testing.T, c *websocket.Conn) websocket.CloseError {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		_, _, err := c.Read(ctx)
		if err == nil {
			continue
		}
		var ce websocket.CloseError
		if !errors.As(err, &ce) {
			t.Fatal(err)
		}
		return ce
	}
}

func receiving(f func(context.Context, item) error) func(context.Context) (live.Socket[item, item], error) {
	return func(context.Context) (live.Socket[item, item], error) {
		return live.Socket[item, item]{Receive: f}, nil
	}
}

var settings = Settings{MaxMessageBytes: 64 << 10}

// echo answers every message with an event.
func echo(ctx context.Context) (live.Socket[item, item], error) {
	c := make(chan item, 1)
	return live.Socket[item, item]{
		Events: func(yield func(live.Event[item], error) bool) {
			for {
				select {
				case i := <-c:
					if !yield(live.Event[item]{Name: "echo", Data: i}, nil) {
						return
					}
				case <-ctx.Done():
					return
				}
			}
		},
		Receive: func(ctx context.Context, in item) error {
			select {
			case c <- in:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}, nil
}

func TestConversation(t *testing.T) {
	for _, compressed := range []bool{false, true} {
		s := settings
		s.Compression = compressed
		f := serve(t, s, nil, echo)
		o := &websocket.DialOptions{Subprotocols: []string{"dovela.v1"}}
		if compressed {
			o.CompressionMode = websocket.CompressionNoContextTakeover
		}
		c, resp, err := websocket.Dial(t.Context(), "ws://"+f.addr+"/desk", o)
		if err != nil {
			t.Fatal(err)
		}
		c.SetReadLimit(1 << 20)
		if c.Subprotocol() != "dovela.v1" || resp.Header.Get("X-Request-Id") == "" || resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
			(resp.Header.Get("Sec-WebSocket-Extensions") != "") != compressed {
			t.Error(resp.Header)
		}
		text := strings.Repeat("héllo\\n", 5000)
		send(t, c, `{"id":"1","data":{"n":1,"text":"`+text+`"}}`)
		got := map[string]bool{}
		for range 2 {
			var m struct {
				Re, Event string
				Data      item
			}
			if err := json.Unmarshal([]byte(next(t, c)), &m); err != nil {
				t.Fatal(err)
			}
			got[m.Re+m.Event] = true
			if m.Event == "echo" && m.Data.Text != strings.Repeat("héllo\n", 5000) {
				t.Error("another text")
			}
		}
		if !got["echo"] || !got["1dovela.ok"] {
			t.Error(got)
		}
		if err := c.Ping(withReader(t, c)); err != nil {
			t.Error(err)
		}
		if err := c.Close(websocket.StatusNormalClosure, "bye"); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
		if e := f.ended(t); e.Reason != "client" || e.Messages != 1 || e.Events != 1 {
			t.Errorf("%+v", e)
		}
	}
}

// withReader reads c, as Ping needs, until the context ends.
func withReader(t *testing.T, c *websocket.Conn) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	go func() { _, _, _ = c.Read(context.Background()) }()
	return ctx
}

// What the connection does not take ends it, and the server goes on.
func TestRefused(t *testing.T) {
	s := settings
	s.MaxMessageBytes = 100
	f := serve(t, s, nil, echo)
	c := f.dial(t, nil)
	send(t, c, `{"data":{"n":1,"text":"`+strings.Repeat("x", 100)+`"}}`)
	if ce := closed(t, c); ce.Code != websocket.StatusMessageTooBig {
		t.Error(ce)
	}
	if e := f.ended(t); e.Reason != "refused" || e.Messages != 0 {
		t.Errorf("%+v", e)
	}
	c = f.dial(t, nil)
	if err := c.Write(t.Context(), websocket.MessageBinary, []byte(`{"data":{"n":1}}`)); err != nil {
		t.Fatal(err)
	}
	if ce := closed(t, c); ce.Code != websocket.StatusPolicyViolation || ce.Reason != "refused" {
		t.Error(ce)
	}
	if e := f.ended(t); e.Reason != "refused" {
		t.Errorf("%+v", e)
	}
	if l := f.log.String(); !strings.Contains(l, "WS_MAX_MESSAGE_BYTES") || !strings.Contains(l, "binary") || strings.Contains(l, "level=ERROR") {
		t.Error(l)
	}
	resp, err := http.Get("http://" + f.addr + "/desk")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 426 || !strings.Contains(string(b), "upgrade_required") {
		t.Error(resp.Status, string(b))
	}
}

// Binary messages reach the sockets that take them, among the others, and with
// the same limit of size.
func TestBinary(t *testing.T) {
	var _ dovela.WebSocketBinaryConn = conn{}
	for _, compressed := range []bool{false, true} {
		s := settings
		s.MaxMessageBytes, s.Compression = 1000, compressed
		got := make(chan string, 10)
		f := serve(t, s, nil, func(context.Context) (live.Socket[item, item], error) {
			return live.Socket[item, item]{
				Receive:       func(_ context.Context, in item) error { got <- fmt.Sprint(in.N); return nil },
				ReceiveBinary: func(_ context.Context, m []byte) error { got <- string(m); return nil },
			}, nil
		})
		o := &websocket.DialOptions{}
		if compressed {
			o.CompressionMode = websocket.CompressionNoContextTakeover
		}
		c := f.dial(t, o)
		large := "\x00\xff" + strings.Repeat("b", 998)
		for _, m := range []string{"\x00\xfe", "", large} {
			if err := c.Write(t.Context(), websocket.MessageBinary, []byte(m)); err != nil {
				t.Fatal(err)
			}
			send(t, c, `{"id":"1","data":{"n":7}}`)
			if a := next(t, c); a != `{"re":"1","event":"dovela.ok"}` {
				t.Error(a)
			}
			if b, n := <-got, <-got; b != m || n != "7" {
				t.Errorf("%.20q %s", b, n)
			}
		}
		if err := c.Write(t.Context(), websocket.MessageBinary, []byte(large+"b")); err != nil {
			t.Fatal(err)
		}
		if ce := closed(t, c); ce.Code != websocket.StatusMessageTooBig {
			t.Error(ce)
		}
		if e := f.ended(t); e.Reason != "refused" || e.Messages != 6 {
			t.Errorf("%+v", e)
		}
	}
}

// Read, which a dovela that knows nothing of binary messages calls, refuses
// them.
func TestReadRefusesBinary(t *testing.T) {
	read := make(chan error, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader{settings}.Upgrade(w, r, "")
		if err != nil {
			t.Error(err)
			return
		}
		_, err = c.Read(context.Background())
		read <- err
		_ = c.Close(0, "")
	}))
	defer ts.Close()
	c, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(ts.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if err := c.Write(t.Context(), websocket.MessageBinary, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := <-read; !errors.Is(err, dovela.ErrMessageRefused) || !strings.Contains(err.Error(), "binary") {
		t.Error(err)
	}
}

// Many clients whose messages are handled several at once: every message is
// answered once, whatever the order.
func TestConcurrency(t *testing.T) {
	f := serve(t, settings, nil, func(context.Context) (live.Socket[item, item], error) {
		return live.Socket[item, item]{Concurrency: 16, Receive: func(_ context.Context, in item) error {
			time.Sleep(time.Duration(in.N%5) * time.Millisecond)
			return nil
		}}, nil
	})
	var wg sync.WaitGroup
	for range 20 {
		c := f.dial(t, nil)
		wg.Go(func() {
			go func() {
				for i := range 200 {
					_ = c.Write(t.Context(), websocket.MessageText, fmt.Appendf(nil, `{"id":"%d","data":{"n":%d}}`, i, i))
				}
			}()
			seen := map[string]bool{}
			for range 200 {
				_, b, err := c.Read(t.Context())
				var m struct{ Re, Event string }
				if err != nil || json.Unmarshal(b, &m) != nil || m.Event != "dovela.ok" || seen[m.Re] {
					t.Errorf("%s %v", b, err)
					return
				}
				seen[m.Re] = true
			}
		})
	}
	wg.Wait()
	if err := f.stop(); err != nil {
		t.Error(err)
	}
}

// A connection whose writer is not the one of net/http cannot be taken, and is
// answered like any failure.
func TestNoHijack(t *testing.T) {
	r, err := http.NewRequest("GET", "/", nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="} {
		r.Header.Set(k, v)
	}
	w := &plain{}
	if _, err := (upgrader{settings}).Upgrade(w, r, ""); err == nil || w.written > 0 || w.status != 0 {
		t.Error(err, w.written, w.status)
	}
}

type plain struct{ written, status int }

func (p *plain) Header() http.Header         { return http.Header{} }
func (p *plain) Write(b []byte) (int, error) { p.written += len(b); return len(b), nil }
func (p *plain) WriteHeader(code int)        { p.status = code }

// A shutdown waits for the message in progress, whose answer arrives, and
// tells the client to connect again.
func TestShutdown(t *testing.T) {
	entered := make(chan struct{})
	var finished atomic.Bool
	f := serve(t, settings, nil, receiving(func(ctx context.Context, _ item) error {
		close(entered)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		finished.Store(true)
		return nil
	}))
	c, idle := f.dial(t, nil), f.dial(t, nil)
	send(t, c, `{"id":"1","data":{"n":1}}`)
	<-entered
	start, done := time.Now(), make(chan error, 1)
	go func() { done <- f.stop() }()
	if ce := closed(t, idle); ce.Code != websocket.StatusGoingAway || ce.Reason != "shutdown" || time.Since(start) > 300*time.Millisecond {
		t.Error(ce, time.Since(start))
	}
	if m := next(t, c); m != `{"re":"1","event":"dovela.ok"}` {
		t.Error(m)
	}
	if ce := closed(t, c); ce.Code != websocket.StatusGoingAway {
		t.Error(ce)
	}
	if err := <-done; err != nil || !finished.Load() || time.Since(start) > 3*time.Second {
		t.Error(err, finished.Load(), time.Since(start))
	}
}

// A message that does not end is canceled at the end of the shutdown timeout.
func TestShutdownTimeout(t *testing.T) {
	entered := make(chan struct{})
	canceled := make(chan error, 1)
	f := serve(t, settings, func(s *dovela.Settings) { s.HTTP.ShutdownTimeout = 300 * time.Millisecond }, receiving(func(ctx context.Context, _ item) error {
		close(entered)
		<-ctx.Done()
		canceled <- ctx.Err()
		return ctx.Err()
	}))
	c := f.dial(t, nil)
	send(t, c, `{"id":"1","data":{"n":1}}`)
	<-entered
	go func() { _, _, _ = c.Read(context.Background()) }()
	if err := f.stop(); err == nil {
		t.Error("a forced shutdown without an error")
	}
	select {
	case err := <-canceled:
		if !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	default:
		t.Error("the server returned before its message")
	}
}

// raw opens a WebSocket of which the test sees every byte.
func raw(t *testing.T, f *fixture) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", f.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	fmt.Fprintf(c, "GET /desk HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", f.addr)
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, nil)
	if err != nil || resp.StatusCode != 101 || resp.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatal(resp, err)
	}
	return c, r
}

// Clients that are no longer there, or do not read, are let go.
func TestDeadClients(t *testing.T) {
	quick := func(s *dovela.Settings) { s.HTTP.StreamHeartbeat = 100 * time.Millisecond }
	// The write timeout is 15 s: too long to wait in the short tests.
	if testing.Short() {
		t.Skip("waits for the timeouts of the network")
	}
	t.Run("silent", func(t *testing.T) {
		t.Parallel()
		f := serve(t, settings, quick, receiving(func(context.Context, item) error { return nil }))
		raw(t, f) // it never answers a ping
		start := time.Now()
		select {
		case e := <-f.ends:
			if e.Reason != "slow" {
				t.Errorf("%+v", e)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("still there")
		}
		t.Log(time.Since(start))
	})
	t.Run("unfinished message", func(t *testing.T) {
		t.Parallel()
		f := serve(t, settings, quick, receiving(func(context.Context, item) error { return nil }))
		c, _ := raw(t, f)
		_, _ = c.Write([]byte{0x81, 0xfe, 0x10, 0x00, 1, 2, 3, 4, 5}) // 4096 bytes are coming
		select {
		case e := <-f.ends:
			if e.Reason != "slow" {
				t.Errorf("%+v", e)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("still there")
		}
	})
	t.Run("not reading", func(t *testing.T) {
		t.Parallel()
		var sent atomic.Int64
		f := serve(t, settings, nil, func(context.Context) (live.Socket[item, item], error) {
			return live.Socket[item, item]{
				Events: func(yield func(live.Event[item], error) bool) {
					text := strings.Repeat("x", 8<<10)
					for yield(live.Event[item]{Data: item{Text: text}}, nil) {
						sent.Add(1)
					}
				},
				Receive: func(context.Context, item) error { return nil },
			}, nil
		})
		raw(t, f)
		select {
		case e := <-f.ends:
			if e.Reason != "slow" {
				t.Errorf("%+v", e)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("still there")
		}
		t.Logf("%d events of 8 KiB taken before it was slow", sent.Load())
	})
}

// What is not the protocol cuts the connection and nothing else.
func TestGarbage(t *testing.T) {
	var handled atomic.Int32
	f := serve(t, settings, nil, receiving(func(context.Context, item) error { handled.Add(1); return nil }))
	type garbage map[string][]byte
	t.Run("sent", func(t *testing.T) {
		for name, b := range (garbage{
			"not masked":         {0x81, 0x02, '{', '}'},
			"reserved bits":      {0xf1, 0x80, 1, 2, 3, 4},
			"reserved opcode":    {0x83, 0x80, 1, 2, 3, 4},
			"huge":               {0x81, 0xff, 0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 1, 2, 3, 4, 5},
			"negative length":    {0x81, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 1, 2, 3, 4, 5},
			"long control":       {0x89, 0xfe, 0x01, 0x00, 1, 2, 3, 4},
			"fragmented ping":    {0x09, 0x80, 1, 2, 3, 4},
			"lost continuation":  {0x80, 0x80, 1, 2, 3, 4},
			"HTTP after upgrade": []byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"),
		}) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				c, r := raw(t, f)
				_, _ = c.Write(b)
				if name == "huge" {
					_, _ = c.Write(bytes.Repeat([]byte{1}, 70<<10))
				}
				_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
				if _, err := io.Copy(io.Discard, r); err != nil {
					var ne net.Error
					if errors.As(err, &ne) && ne.Timeout() {
						t.Error("still connected")
					}
				}
				f.ended(t)
			})
		}
	})
	if handled.Load() != 0 {
		t.Error("handled", handled.Load())
	}
	if l := f.log.String(); strings.Contains(l, "panic") || strings.Contains(l, "level=ERROR") {
		t.Error(l)
	}
}

// Many clients at once, that come and go, each with its own answers.
func TestMany(t *testing.T) {
	const clients, messages = 100, 50
	f := serve(t, settings, func(s *dovela.Settings) { s.HTTP.MaxStreamsPerClient, s.HTTP.RateLimitRPS = 0, 0 }, echo)
	var wg sync.WaitGroup
	for i := range clients {
		wg.Go(func() {
			c, _, err := websocket.Dial(t.Context(), "ws://"+f.addr+"/desk", nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.CloseNow()
			echoes, oks := 0, 0
			go func() {
				for j := range messages {
					_ = c.Write(t.Context(), websocket.MessageText, fmt.Appendf(nil, `{"id":"%d","data":{"n":%d}}`, j, i*1000+j))
				}
			}()
			for echoes+oks < 2*messages {
				_, b, err := c.Read(t.Context())
				if err != nil {
					t.Error(err)
					return
				}
				var m struct {
					Re, Event string
					Data      item
				}
				_ = json.Unmarshal(b, &m)
				switch {
				case m.Event == "echo" && m.Data.N == i*1000+echoes:
					echoes++
				case m.Event == "dovela.ok" && m.Re == fmt.Sprint(oks):
					oks++
				default:
					t.Errorf("client %d after %d and %d: %s", i, echoes, oks, b)
					return
				}
			}
			if i%2 == 0 {
				_ = c.Close(websocket.StatusNormalClosure, "")
			}
		})
	}
	wg.Wait()
	for range clients {
		if e := f.ended(t); e.Reason != "client" || e.Messages != messages || e.Events != messages {
			t.Errorf("%+v", e)
		}
	}
}

func TestSettings(t *testing.T) {
	for _, l := range []string{"en", "es"} {
		if err := (Settings{MessageRPS: 1}).Check(dovela.Settings{Language: l}); err == nil || !strings.Contains(err.Error(), "WS_MESSAGE_BURST") {
			t.Error(err)
		}
	}
	if err := Setup(&dovela.Service{}, Settings{MessageRPS: 1}); err == nil {
		t.Error("accepted a rate without a burst")
	}
	if err := (Settings{}).Check(dovela.Settings{}); err != nil {
		t.Error(err)
	}
	// Without a limit of its own a message still has one.
	f := serve(t, Settings{}, nil, echo)
	c := f.dial(t, nil)
	send(t, c, `{"data":{"text":"`+strings.Repeat("x", 64<<10)+`"}}`)
	if ce := closed(t, c); ce.Code != websocket.StatusMessageTooBig {
		t.Error(ce)
	}
}
