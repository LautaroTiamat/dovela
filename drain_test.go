package dovela

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// rawClient is one HTTP/1.1 connection that the test drives by hand: it
// never dials again and never sends a request twice.
type rawClient struct {
	c net.Conn
	r *bufio.Reader
}

func rawDial(t *testing.T, addr string) *rawClient {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return &rawClient{c: c, r: bufio.NewReader(c)}
}

func (c *rawClient) send(t *testing.T, target string, header ...string) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\nHost: api.test\r\n", target)
	for i := 0; i+1 < len(header); i += 2 {
		fmt.Fprintf(&b, "%s: %s\r\n", header[i], header[i+1])
	}
	b.WriteString("\r\n")
	if _, err := io.WriteString(c.c, b.String()); err != nil {
		t.Fatalf("%s: %v", target, err)
	}
}

// receive reads one response and its whole body.
func (c *rawClient) receive(t *testing.T) (*http.Response, []byte) {
	t.Helper()
	_ = c.c.SetReadDeadline(time.Now().Add(10 * time.Second))
	resp, err := http.ReadResponse(c.r, nil)
	if err != nil {
		t.Fatalf("no response: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("body: %v", err)
	}
	_ = resp.Body.Close()
	return resp, body
}

func (c *rawClient) get(t *testing.T, target string, header ...string) (*http.Response, []byte) {
	t.Helper()
	c.send(t, target, header...)
	return c.receive(t)
}

// closed reports whether the server closed the connection, waiting up to
// wait for it.
func (c *rawClient) closed(wait time.Duration) bool {
	_ = c.c.SetReadDeadline(time.Now().Add(wait))
	_, err := c.r.Peek(1)
	if err == nil {
		return false
	}
	ne, ok := err.(net.Error)
	return !ok || !ne.Timeout()
}

// drainApp serves GET /items, which waits for the channel named by its
// "hold" parameter when it has one, and counts its runs.
type drainApp struct {
	addr    string
	entered chan string
	holds   map[string]chan struct{}
	mu      sync.Mutex
	runs    map[string]int
	total   atomic.Int64
}

func newDrainApp(t *testing.T, opts ...Option) *drainApp {
	t.Helper()
	a := &drainApp{entered: make(chan string, 100), holds: map[string]chan struct{}{}, runs: map[string]int{}}
	for _, name := range []string{"busy", "a", "b"} {
		a.holds[name] = make(chan struct{})
	}
	srv, err := New(App{Manifest: []byte(testManifest), Routes: []Route{
		{ID: "items.get", Method: "GET", Path: "/items/{id}", Security: "apikey", Handle: func(http.ResponseWriter, *http.Request) error { return nil }},
		{ID: "items.list", Method: "GET", Path: "/items", Security: "none", Handle: func(w http.ResponseWriter, r *http.Request) error {
			a.total.Add(1)
			if name := r.URL.Query().Get("hold"); name != "" {
				a.mu.Lock()
				a.runs[name]++
				a.mu.Unlock()
				a.entered <- name
				<-a.holds[name]
			}
			_, err := io.WriteString(w, "[]")
			return err
		}},
	}}, append([]Option{quiet(), withAPIKeys(testKey), withRateLimit(0, 0)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	a.addr = serveOn(t, srv)
	return a
}

// busy opens n connections whose requests stay in progress until the test
// ends or release is called.
func (a *drainApp) busy(t *testing.T, n int) (conns []*rawClient, release func()) {
	t.Helper()
	for range n {
		c := rawDial(t, a.addr)
		c.send(t, "/items?hold=busy")
		a.wait(t, "busy")
		conns = append(conns, c)
	}
	var once sync.Once
	release = func() { once.Do(func() { close(a.holds["busy"]) }) }
	t.Cleanup(release)
	return conns, release
}

func (a *drainApp) wait(t *testing.T, name string) {
	t.Helper()
	select {
	case got := <-a.entered:
		if got != name {
			t.Fatalf("request %q arrived, want %q", got, name)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("request %q did not arrive", name)
	}
}

// With a cap of 10 connections and a threshold of 50 %, the responses that
// start while 5 connections are open, none of which can go, end their
// connection; with 4 open nothing changes.
func TestDrainMarksAtTheThreshold(t *testing.T) {
	t.Parallel()
	a := newDrainApp(t, withMaxConnections(10), withConnectionsDrainAt(50))
	held, release := a.busy(t, 3)
	fourth := rawDial(t, a.addr)
	for range 3 {
		if resp, _ := fourth.get(t, "/items"); resp.StatusCode != 200 || resp.Close || resp.Header.Get("Connection") != "" {
			t.Fatalf("under the threshold: %d, Connection %q", resp.StatusCode, resp.Header.Get("Connection"))
		}
	}
	fourth.send(t, "/items?hold=busy")
	a.wait(t, "busy")
	held = append(held, fourth)

	for i := range 3 {
		c := rawDial(t, a.addr)
		resp, body := c.get(t, "/items")
		// http.ReadResponse turns "Connection: close" into resp.Close.
		if resp.StatusCode != 200 || string(body) != "[]" || !resp.Close {
			t.Fatalf("connection %d at the threshold: %d %q, close %t", i, resp.StatusCode, body, resp.Close)
		}
		if !c.closed(5 * time.Second) {
			t.Fatalf("connection %d: the server did not close it after the response", i)
		}
	}
	// The requests that started under the threshold are answered as always.
	release()
	for i, c := range held {
		if resp, _ := c.receive(t); resp.StatusCode != 200 || resp.Close {
			t.Errorf("held connection %d: %d, close %t", i, resp.StatusCode, resp.Close)
		}
	}
}

// Without the setting, and without a cap on connections, no response ends
// its connection.
func TestDrainOffByDefault(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string][]Option{
		"cap without draining": {withMaxConnections(10)},
		"draining without cap": {withConnectionsDrainAt(50)},
	} {
		a := newDrainApp(t, opts...)
		a.busy(t, 9)
		c := rawDial(t, a.addr)
		for range 3 {
			if resp, _ := c.get(t, "/items"); resp.StatusCode != 200 || resp.Close || resp.Header.Get("Connection") != "" {
				t.Fatalf("%s: %d, Connection %q", name, resp.StatusCode, resp.Header.Get("Connection"))
			}
		}
	}
}

// One client holds half of the cap with connections that it does not use. A
// second client that works on one keep-alive connection is never told to
// close it: the unused ones go first.
func TestDrainClosesUnusedConnectionsFirst(t *testing.T) {
	t.Parallel()
	// Four connections can go idle after a request under the threshold of
	// five (the response of a fifth would end it); five can wait without
	// ever sending one.
	for kind, n := range map[string]int{"idle after a request": 4, "never sent a request": 5} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			a := newDrainApp(t, withMaxConnections(10), withConnectionsDrainAt(50))
			var parked []*rawClient
			for range n {
				c := rawDial(t, a.addr)
				if kind == "idle after a request" {
					if resp, _ := c.get(t, "/items"); resp.StatusCode != 200 || resp.Close {
						t.Fatalf("%d, close %t", resp.StatusCode, resp.Close)
					}
				}
				parked = append(parked, c)
				time.Sleep(10 * time.Millisecond) // an order among them
			}
			time.Sleep(drainIdle + 300*time.Millisecond)
			worker := rawDial(t, a.addr)
			for i := range 100 {
				resp, body := worker.get(t, "/items")
				if resp.StatusCode != 200 || string(body) != "[]" || resp.Close || resp.Header.Get("Connection") != "" {
					t.Fatalf("request %d of the working client: %d %q, Connection %q", i, resp.StatusCode, body, resp.Header.Get("Connection"))
				}
				time.Sleep(5 * time.Millisecond)
			}
			if worker.closed(50 * time.Millisecond) {
				t.Fatal("the connection of the working client was closed")
			}
			// With the working client there were n+1 connections and a
			// threshold of five: the ones parked the longest went, as many as
			// needed to be under it, and no more.
			for i, c := range parked[:n-3] {
				if !c.closed(5 * time.Second) {
					t.Errorf("parked connection %d is still open", i)
				}
			}
			for i, c := range parked[n-3:] {
				if c.closed(20 * time.Millisecond) {
					t.Errorf("parked connection %d was closed, more than needed", n-3+i)
				}
			}
		})
	}
}

// A connection that went idle a moment ago is not closed by the look: its
// client is about to use it. The response says so instead.
func TestDrainLeavesFreshIdleConnections(t *testing.T) {
	t.Parallel()
	a := newDrainApp(t, withMaxConnections(10), withConnectionsDrainAt(50))
	var idle []*rawClient
	for range 4 {
		c := rawDial(t, a.addr)
		c.get(t, "/items")
		idle = append(idle, c)
	}
	start := time.Now()
	waiting := rawDial(t, a.addr) // has sent nothing yet, within the grace
	time.Sleep(200 * time.Millisecond)
	sixth := rawDial(t, a.addr)
	if resp, _ := sixth.get(t, "/items"); !resp.Close {
		t.Fatal("six connections, none that can go, and the response does not end its connection")
	}
	for _, c := range idle {
		c.send(t, "/items")
	}
	if time.Since(start) > drainIdle-100*time.Millisecond {
		t.Skip("the machine is too slow for this test: the connections have been idle for a second")
	}
	waiting.send(t, "/items")
	for i, c := range append(idle, waiting) {
		if resp, body := c.receive(t); resp.StatusCode != 200 || string(body) != "[]" {
			t.Errorf("connection %d: %d %q", i, resp.StatusCode, body)
		}
	}
}

// Clients that reuse connections lose no request while the server drains.
// Over HTTP/1.1 every response ends its connection, and the client dials
// again after it. Over HTTP/2 no response says so, and the client keeps its
// connection. Each request runs once.
func TestDrainLosesNoRequest(t *testing.T) {
	t.Parallel()
	for name, client := range map[string]func(*testing.T) *http.Client{"HTTP/1.1": http1Client, "HTTP/2": h2cClient} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newDrainApp(t, withMaxConnections(10), withConnectionsDrainAt(50), withH2C())
			a.busy(t, 4)
			c := client(t)
			conns := map[string]bool{}
			const requests = 40
			for i := range requests {
				before := a.total.Load()
				req, err := http.NewRequest("GET", "http://"+a.addr+"/items", nil)
				if err != nil {
					t.Fatal(err)
				}
				req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
					conns[info.Conn.LocalAddr().String()] = true
				}}))
				resp, err := c.Do(req)
				if err != nil {
					t.Fatalf("request %d: %v", i, err)
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil || resp.StatusCode != 200 || string(body) != "[]" {
					t.Fatalf("request %d: %d %q %v", i, resp.StatusCode, body, err)
				}
				if ran := a.total.Load() - before; ran != 1 {
					t.Fatalf("request %d ran %d times", i, ran)
				}
			}
			switch {
			case name == "HTTP/1.1" && len(conns) < requests/4:
				// The connections did end: the client needed several.
				t.Errorf("%d connections for %d requests", len(conns), requests)
			case name == "HTTP/2" && len(conns) != 1:
				t.Errorf("%d connections for %d requests: an HTTP/2 connection was told to end", len(conns), requests)
			}
		})
	}
}

// A request whose body the client cannot send again (a proxy that forwards
// a body as it arrives) is lost when its connection goes away under it. With
// draining on and every response at the threshold, no such request is lost:
// over HTTP/1.1 a connection ends between two requests, and an HTTP/2
// connection, which carries several at once, is not told to end at all.
func TestDrainLosesNoStreamedRequest(t *testing.T) {
	t.Parallel()
	for name, client := range map[string]func(*testing.T) *http.Client{"HTTP/1.1": http1Client, "HTTP/2": h2cClient} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newDrainApp(t, withMaxConnections(40), withConnectionsDrainAt(50), withH2C())
			a.busy(t, 19)
			c := client(t)
			c.Timeout = 30 * time.Second
			const workers, each = 10, 40
			before := a.total.Load()
			errs := make(chan error, workers)
			for range workers {
				go func() {
					for range each {
						// A reader of no known type: the client has no way
						// to send it twice.
						req, err := http.NewRequest("GET", "http://"+a.addr+"/items", io.NopCloser(strings.NewReader("a body sent as it arrives")))
						if err != nil {
							errs <- err
							return
						}
						resp, err := c.Do(req)
						if err != nil {
							errs <- err
							return
						}
						body, err := io.ReadAll(resp.Body)
						_ = resp.Body.Close()
						if err != nil || resp.StatusCode != 200 || string(body) != "[]" {
							errs <- fmt.Errorf("%d %q %v", resp.StatusCode, body, err)
							return
						}
					}
					errs <- nil
				}()
			}
			for range workers {
				if err := <-errs; err != nil {
					t.Error(err)
				}
			}
			if ran := a.total.Load() - before; ran != workers*each {
				t.Errorf("%d requests ran, want %d", ran, workers*each)
			}
		})
	}
}

// Over HTTP/2, a response at the threshold does not end its connection: the
// requests in progress on it finish, and the next one uses it too.
func TestDrainLeavesHTTP2Connections(t *testing.T) {
	t.Parallel()
	a := newDrainApp(t, withMaxConnections(10), withConnectionsDrainAt(50), withH2C())
	a.busy(t, 4)
	client := h2cClient(t)
	var mu sync.Mutex
	used := map[string]string{}
	request := func(name string) (int, string, error) {
		target := "http://" + a.addr + "/items"
		if name != "c" {
			target += "?hold=" + name
		}
		req, err := http.NewRequest("GET", target, nil)
		if err != nil {
			return 0, "", err
		}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			mu.Lock()
			used[name] = info.Conn.LocalAddr().String()
			mu.Unlock()
		}}))
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		if resp.Header.Get("Connection") != "" || resp.Close {
			return 0, "", fmt.Errorf("the response ends its connection: %v", resp.Header)
		}
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), err
	}
	type result struct {
		status int
		body   string
		err    error
	}
	results := map[string]chan result{"a": make(chan result, 1), "b": make(chan result, 1)}
	for _, name := range []string{"a", "b"} {
		go func() {
			status, body, err := request(name)
			results[name] <- result{status, body, err}
		}()
		a.wait(t, name)
	}
	close(a.holds["a"])
	if r := <-results["a"]; r.err != nil || r.status != 200 || r.body != "[]" {
		t.Fatalf("first request: %+v", r)
	}
	time.Sleep(200 * time.Millisecond)
	close(a.holds["b"])
	if r := <-results["b"]; r.err != nil || r.status != 200 || r.body != "[]" {
		t.Fatalf("the request in progress: %+v", r)
	}
	if status, body, err := request("c"); err != nil || status != 200 || body != "[]" {
		t.Fatalf("next request: %d %q %v", status, body, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if used["a"] != used["b"] || used["c"] != used["a"] {
		t.Errorf("connections: %v", used)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runs["a"] != 1 || a.runs["b"] != 1 {
		t.Errorf("runs: %v", a.runs)
	}
}

// net/http calls a connection idle until it has read the whole header of
// its next request. A drain leaves a connection alone whose request is
// arriving, however long it was idle before, and closes the next one.
func TestDrainLeavesAConnectionThatIsSending(t *testing.T) {
	t.Parallel()
	a := newDrainApp(t, withMaxConnections(10), withConnectionsDrainAt(50))
	var parked []*rawClient
	for range 4 {
		c := rawDial(t, a.addr)
		if resp, _ := c.get(t, "/items"); resp.StatusCode != 200 || resp.Close {
			t.Fatalf("%d, close %t", resp.StatusCode, resp.Close)
		}
		parked = append(parked, c)
		time.Sleep(10 * time.Millisecond) // an order among them
	}
	time.Sleep(drainIdle + 300*time.Millisecond)
	// The one idle the longest sends half of the header of a request.
	sending := parked[0]
	if _, err := io.WriteString(sending.c, "GET /items HTTP/1.1\r\nHost: api.test\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	// A fifth connection reaches the threshold: one of the others must go.
	worker := rawDial(t, a.addr)
	if resp, _ := worker.get(t, "/items"); resp.StatusCode != 200 || resp.Close {
		t.Fatalf("the fifth connection: %d, close %t", resp.StatusCode, resp.Close)
	}
	if !parked[1].closed(5 * time.Second) {
		t.Error("the connection idle the longest after the one that is sending is still open")
	}
	if _, err := io.WriteString(sending.c, "\r\n"); err != nil {
		t.Fatalf("the rest of the header: %v", err)
	}
	if resp, body := sending.receive(t); resp.StatusCode != 200 || string(body) != "[]" {
		t.Errorf("the request that was arriving: %d %q", resp.StatusCode, body)
	}
}

// Event streams and WebSockets hold their connections for as long as their
// clients want, and no drain can end them. They are not counted, so they do
// not keep the server at the threshold, where every response would end its
// connection for good.
func TestDrainDoesNotCountStreams(t *testing.T) {
	t.Parallel()
	srv, _ := streamServer(t, forever(1), withMaxConnections(10), withConnectionsDrainAt(50))
	addr := serveOn(t, srv)
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	for i := range 5 {
		req, err := http.NewRequestWithContext(t.Context(), "GET", "http://"+addr+"/items/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("stream %d: %v %v", i, resp, err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		block(t, bufio.NewReader(resp.Body))
	}
	// Five of ten connections are streams. The threshold of the other five
	// is two of them, and never fewer: seven in all.
	worker := rawDial(t, addr)
	for i := range 5 {
		if resp, _ := worker.get(t, "/items"); resp.StatusCode != 200 || resp.Close {
			t.Fatalf("request %d next to five streams: %d, close %t", i, resp.StatusCode, resp.Close)
		}
	}
	second := rawDial(t, addr)
	if resp, _ := second.get(t, "/items"); resp.StatusCode != 200 || !resp.Close {
		t.Errorf("the seventh connection: %d, close %t", resp.StatusCode, resp.Close)
	}
}

// Event streams that share an HTTP/2 connection hold one connection, not one
// each: the connection is left out of the count once.
func TestDrainCountsAConnectionWithStreamsOnce(t *testing.T) {
	t.Parallel()
	srv, _ := streamServer(t, forever(1), withMaxConnections(10), withConnectionsDrainAt(50), withH2C())
	addr := serveOn(t, srv)
	client := h2cClient(t)
	var mu sync.Mutex
	used := map[string]bool{}
	for i := range 5 {
		req, err := http.NewRequestWithContext(t.Context(), "GET", "http://"+addr+"/items/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			mu.Lock()
			used[info.Conn.LocalAddr().String()] = true
			mu.Unlock()
		}}))
		resp, err := client.Do(req)
		if err != nil || resp.StatusCode != 200 || resp.ProtoMajor != 2 {
			t.Fatalf("stream %d: %v %v", i, resp, err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		block(t, bufio.NewReader(resp.Body))
	}
	mu.Lock()
	conns := len(used)
	mu.Unlock()
	if conns != 1 {
		t.Fatalf("the five streams use %d connections, want one", conns)
	}
	// One connection of ten carries streams. The threshold of the other
	// nine is four of them: five in all, and not the seven that five
	// connections with a stream each would give.
	for i := range 3 {
		if resp, _ := rawDial(t, addr).get(t, "/items"); resp.StatusCode != 200 || resp.Close {
			t.Fatalf("connection %d next to the one with streams: %d, close %t", i+2, resp.StatusCode, resp.Close)
		}
	}
	if resp, _ := rawDial(t, addr).get(t, "/items"); resp.StatusCode != 200 || !resp.Close {
		t.Errorf("the fifth connection: %d, close %t", resp.StatusCode, resp.Close)
	}
}

// peers holds the other end of each connection of drainListener.
var (
	peersMu sync.Mutex
	peers   = map[*limitConn]net.Conn{}
)

// drainListener is a listener of n slots that drains from percent on, with
// conns connections that wait for their first request.
func drainListener(t *testing.T, n, percent, conns int) (*limitListener, []*limitConn) {
	t.Helper()
	l := newLimitListener(n)
	l.drainFrom(percent)
	var cs []*limitConn
	for range conns {
		a, b := net.Pipe()
		t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
		l.sem <- struct{}{}
		c := l.track(a)
		peersMu.Lock()
		peers[c] = b
		peersMu.Unlock()
		t.Cleanup(func() {
			peersMu.Lock()
			delete(peers, c)
			peersMu.Unlock()
		})
		cs = append(cs, c)
	}
	return l, cs
}

func isClosed(l *limitListener, c *limitConn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return c.closed
}

func TestDrainLook(t *testing.T) {
	// request runs one request on c and leaves the connection idle.
	request := func(l *limitListener, c *limitConn) {
		l.connState(c, http.StateActive)
		l.serving(c, 1)
		l.serving(c, -1)
		l.connState(c, http.StateIdle)
	}
	closedOf := func(l *limitListener, cs []*limitConn) (out []int) {
		for i, c := range cs {
			if isClosed(l, c) {
				out = append(out, i)
			}
		}
		return out
	}
	later := func(d time.Duration) time.Time { return time.Now().Add(d) }

	t.Run("under the threshold", func(t *testing.T) {
		l, cs := drainListener(t, 10, 50, 4)
		for _, c := range cs {
			request(l, c)
		}
		if l.drain(later(time.Hour)) || len(closedOf(l, cs)) != 0 || l.draining.scan.Load() != 0 {
			t.Errorf("drained with 4 of 10 connections: closed %v", closedOf(l, cs))
		}
	})
	t.Run("off", func(t *testing.T) {
		l, cs := drainListener(t, 10, 0, 10)
		for _, c := range cs {
			request(l, c)
		}
		if l.drain(later(time.Hour)) || len(closedOf(l, cs)) != 0 {
			t.Errorf("drained without the setting: closed %v", closedOf(l, cs))
		}
		w := httptest.NewRecorder()
		l.mark(w, httptest.NewRequest("GET", "/", nil))
		if len(w.Header()) != 0 {
			t.Errorf("header %v", w.Header())
		}
	})
	t.Run("idle for long", func(t *testing.T) {
		l, cs := drainListener(t, 10, 50, 7)
		for _, i := range []int{3, 0, 1, 2, 4, 5, 6} { // 3 has been idle the longest
			request(l, cs[i])
			time.Sleep(time.Millisecond)
		}
		if l.drain(later(2 * time.Second)) {
			t.Error("the responses end their connections although idle ones could go")
		}
		// Seven with a threshold of five: three go, the longest idle first.
		if got := closedOf(l, cs); fmt.Sprint(got) != "[0 1 3]" || len(l.sem) != 4 {
			t.Errorf("closed %v, %d open", got, len(l.sem))
		}
	})
	t.Run("idle for a moment", func(t *testing.T) {
		l, cs := drainListener(t, 10, 50, 6)
		for _, c := range cs {
			request(l, c)
		}
		if !l.drain(later(drainIdle - 100*time.Millisecond)) {
			t.Error("the responses do not end their connections")
		}
		if got := closedOf(l, cs); len(got) != 0 {
			t.Errorf("closed %v, idle for less than a second", got)
		}
	})
	t.Run("the look is not repeated", func(t *testing.T) {
		l, cs := drainListener(t, 10, 50, 6)
		for _, c := range cs {
			request(l, c)
		}
		now := time.Now()
		if !l.drain(now) {
			t.Fatal("no draining with fresh idle connections")
		}
		// Within 100 ms the connections are not looked through again, even
		// when the clock says that they could go now.
		l.draining.scan.Store(now.Add(2 * time.Second).UnixNano())
		if !l.drain(now.Add(2*time.Second+drainEvery-time.Millisecond)) || len(closedOf(l, cs)) != 0 {
			t.Errorf("looked again within 100 ms: closed %v", closedOf(l, cs))
		}
		if l.drain(now.Add(2*time.Second+drainEvery)) || len(closedOf(l, cs)) != 2 {
			t.Errorf("no look after 100 ms: closed %v", closedOf(l, cs))
		}
	})
	t.Run("waiting for a first request", func(t *testing.T) {
		l, cs := drainListener(t, 10, 50, 5)
		if !l.drain(later(l.grace-100*time.Millisecond)) || len(closedOf(l, cs)) != 0 {
			t.Errorf("closed %v within the grace", closedOf(l, cs))
		}
		l.draining.scan.Store(0)
		if l.drain(later(l.grace+time.Second)) || fmt.Sprint(closedOf(l, cs)) != "[0]" {
			t.Errorf("closed %v after the grace", closedOf(l, cs))
		}
	})
	t.Run("receiving a request", func(t *testing.T) {
		l, cs := drainListener(t, 10, 50, 6)
		l.draining.idle = 50 * time.Millisecond
		for _, c := range cs {
			request(l, c)
			time.Sleep(time.Millisecond)
		}
		time.Sleep(80 * time.Millisecond)
		// Bytes arrive on the one idle the longest, and on another.
		for _, i := range []int{0, 2} {
			go func() { _, _ = peers[cs[i]].Write([]byte("GET")) }()
			if n, err := cs[i].Read(make([]byte, 3)); n != 3 || err != nil {
				t.Fatal(n, err)
			}
		}
		if l.drain(time.Now()) {
			t.Error("the responses end their connections although idle ones could go")
		}
		// Six with a threshold of five: two go, the longest idle that are
		// not receiving anything.
		if got := closedOf(l, cs); fmt.Sprint(got) != "[1 3]" {
			t.Errorf("closed %v", got)
		}
		// Once it has been silent for as long as an idle one must be, such
		// a connection goes like the others.
		time.Sleep(80 * time.Millisecond)
		l.sem <- struct{}{}
		l.sem <- struct{}{}
		l.draining.scan.Store(0)
		if l.drain(time.Now()); fmt.Sprint(closedOf(l, cs)) != "[0 1 2 3]" {
			t.Errorf("closed %v after the silence", closedOf(l, cs))
		}
	})
	t.Run("streams are not counted", func(t *testing.T) {
		l, cs := drainListener(t, 10, 50, 6)
		for _, c := range cs[:2] { // the streams: requests that do not end
			l.connState(c, http.StateActive)
			l.serving(c, 1)
		}
		for _, c := range cs[2:] {
			request(l, c)
			time.Sleep(time.Millisecond)
		}
		// A connection with two streams is one connection.
		first, again, second := cs[0].hold(), cs[0].hold(), cs[1].hold()
		if got := l.draining.long.Load(); got != 2 {
			t.Fatalf("%d connections with streams, want 2", got)
		}
		// Two streams: the threshold of the other eight is four, so six
		// in all, and one must go.
		if l.threshold() != 6 {
			t.Errorf("threshold %d", l.threshold())
		}
		if l.drain(later(time.Hour)) || fmt.Sprint(closedOf(l, cs)) != "[2]" {
			t.Errorf("closed %v", closedOf(l, cs))
		}
		// Four streams: three of the other six, seven in all.
		l.draining.long.Store(4)
		l.draining.scan.Store(0)
		if l.threshold() != 7 || l.drain(later(time.Hour)) || fmt.Sprint(closedOf(l, cs)) != "[2]" {
			t.Errorf("threshold %d, closed %v", l.threshold(), closedOf(l, cs))
		}
		for want, n := range map[int]int{0: 5, 8: 10, 9: 10, 10: 10, 50: 10, -1: 5} {
			l.draining.long.Store(int64(want))
			if got := l.threshold(); got != n {
				t.Errorf("%d streams: threshold %d, want %d", want, got, n)
			}
		}
		// A connection counts until its last stream ends.
		l.draining.long.Store(2)
		for i, release := range []func(){first, second, again} {
			release()
			if got, want := l.draining.long.Load(), []int64{2, 1, 0}[i]; got != want {
				t.Errorf("after the end of stream %d: %d connections with streams, want %d", i, got, want)
			}
		}
		// The connection of a request is found behind TLS too.
		with := func(nc net.Conn) context.Context { return context.WithValue(context.Background(), connKey{}, nc) }
		other, _ := net.Pipe()
		t.Cleanup(func() { _ = other.Close() })
		if streamConn(with(cs[2])) != cs[2] || streamConn(with(tls.Server(cs[3], &tls.Config{MinVersion: tls.VersionTLS13}))) != cs[3] ||
			streamConn(context.Background()) != nil || streamConn(with(other)) != nil {
			t.Error("the connection of a request is not found")
		}
		// A listener that does not drain counts nothing.
		plain, pcs := drainListener(t, 10, 0, 1)
		pcs[0].hold()()
		pcs[0].hold()
		if plain.draining.long.Load() != 0 || pcs[0].streams.Load() != 0 {
			t.Error("a listener that does not drain counts streams")
		}
	})
	t.Run("in use", func(t *testing.T) {
		l, cs := drainListener(t, 10, 50, 6)
		// Two with a request in progress, two whose response is on its way,
		// two reading the next request of a kept connection.
		for _, c := range cs[:2] {
			l.connState(c, http.StateActive)
			l.serving(c, 1)
		}
		for _, c := range cs[2:4] {
			l.connState(c, http.StateActive)
			l.serving(c, 1)
			l.serving(c, -1)
		}
		for _, c := range cs[4:] {
			request(l, c)
			l.connState(c, http.StateActive)
		}
		if !l.drain(later(time.Hour)) {
			t.Error("the responses do not end their connections")
		}
		if got := closedOf(l, cs); len(got) != 0 {
			t.Errorf("closed %v, all in use", got)
		}
	})
}

// The response to a WebSocket handshake, and one that already says what
// happens to its connection, are left as they are.
func TestDrainMark(t *testing.T) {
	l, _ := drainListener(t, 10, 50, 5)
	mark := func(r *http.Request, header ...string) string {
		w := httptest.NewRecorder()
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		l.mark(w, r)
		return strings.Join(w.Header().Values("Connection"), ",")
	}
	if got := mark(httptest.NewRequest("GET", "/items", nil)); got != "close" {
		t.Errorf("Connection %q", got)
	}
	h2 := httptest.NewRequest("GET", "/items", nil)
	h2.Proto, h2.ProtoMajor, h2.ProtoMinor = "HTTP/2.0", 2, 0
	if got := mark(h2); got != "" {
		t.Errorf("HTTP/2: Connection %q", got)
	}
	if got := mark(upgradeRequest("/items/desk")); got != "" {
		t.Errorf("WebSocket handshake: Connection %q", got)
	}
	if got := mark(httptest.NewRequest("GET", "/items", nil), "Connection", "keep-alive"); got != "keep-alive" {
		t.Errorf("a response with its own header: Connection %q", got)
	}
	under, _ := drainListener(t, 10, 50, 4)
	w := httptest.NewRecorder()
	under.mark(w, httptest.NewRequest("GET", "/items", nil))
	if len(w.Header()) != 0 {
		t.Errorf("under the threshold: %v", w.Header())
	}
}

func TestDrainThreshold(t *testing.T) {
	for _, c := range []struct{ conns, percent, at int }{{10, 50, 5}, {10, 99, 9}, {1, 50, 1}, {1, 99, 1}, {2, 50, 2}, {3, 50, 2}, {3, 99, 2}, {200, 90, 180}, {10, 0, 0}} {
		l := newLimitListener(c.conns)
		l.drainFrom(c.percent)
		if l.draining.at != c.at {
			t.Errorf("%d connections, %d %%: from %d, want %d", c.conns, c.percent, l.draining.at, c.at)
		}
	}
}
