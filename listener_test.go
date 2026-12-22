package dovela

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// serveUnix serves srv on a unix socket and returns a client of it.
func serveUnix(t *testing.T, srv *Server) *http.Client {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "api.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 5 * time.Second}
}

// Behind a proxy on a unix socket, the clients it reports in
// X-Forwarded-For are told apart when withTrustedProxies lists "unix";
// without it, Dovela warns at startup that they share one address.
func TestServeUnixSocket(t *testing.T) {
	for _, c := range []struct {
		name    string
		trusted []string
		limited bool // the clients share one bucket
		ip      string
		warned  bool
	}{
		{name: "trusted", trusted: []string{"10.0.0.1", "unix"}, ip: "203.0.113.1"},
		{name: "trusted, any case", trusted: []string{" UNIX "}, ip: "203.0.113.1"},
		{name: "not trusted", trusted: []string{"10.0.0.1"}, limited: true, ip: "@", warned: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logs syncLog
			var mu sync.Mutex
			var ips []string
			srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, WithLogger(logs.logger()), withAPIKeys(testKey),
				withRateLimit(1, 1), withTrustedProxies(c.trusted...),
				WithObserver(Observer{RequestStart: func(r *http.Request) context.Context {
					mu.Lock()
					ips = append(ips, ClientIP(r.Context()))
					mu.Unlock()
					return nil
				}}))
			if err != nil {
				t.Fatal(err)
			}
			client := serveUnix(t, srv)
			limited := 0
			for i := range 5 {
				req, _ := http.NewRequest("GET", "http://api/items", nil)
				req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+1))
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusTooManyRequests {
					limited++
				}
			}
			if (limited > 0) != c.limited {
				t.Errorf("%d of 5 clients limited", limited)
			}
			mu.Lock()
			if len(ips) == 0 || ips[0] != c.ip {
				t.Errorf("client IPs %v, want %s first", ips, c.ip)
			}
			mu.Unlock()
			if got := strings.Contains(logs.String(), "serving on a unix socket"); got != c.warned {
				t.Errorf("warned %v, want %v: %s", got, c.warned, logs.String())
			}
		})
	}
}

// With the connection cap reached by idle keep-alive connections, a new
// client is served: the connection idle the longest is closed for it.
func TestMaxConnectionsClosesIdle(t *testing.T) {
	const limit = 5
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withMaxConnections(limit))
	if err != nil {
		t.Fatal(err)
	}
	addr := serveOn(t, srv)
	var held []net.Conn
	t.Cleanup(func() {
		for _, c := range held {
			_ = c.Close()
		}
	})
	for range limit {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
		fmt.Fprintf(c, "GET /healthz HTTP/1.1\r\nHost: x\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	tr := &http.Transport{}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	for i := range 3 {
		resp, err := client.Get("http://" + addr + "/items")
		if err != nil {
			t.Fatalf("new client %d: %v", i, err)
		}
		_ = resp.Body.Close()
		tr.CloseIdleConnections()
	}
	// The oldest idle connections were closed: reading them ends.
	_ = held[0].SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := held[0].Read(make([]byte, 1)); err == nil {
		t.Error("the oldest idle connection is still open")
	}
}

// A connection with a request in progress is never closed for a new one:
// the new client waits for a slot.
func TestLimitListenerKeepsBusyConnections(t *testing.T) {
	base := mustListen(t)
	l := limitListen(base, 1)
	defer func() { _ = l.Close() }()
	for range 2 {
		c, err := net.Dial("tcp", base.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
	}
	first, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	l.connState(first, http.StateActive)
	l.serving(first.(*limitConn), 1)
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := l.Accept(); err == nil {
			accepted <- c
		}
	}()
	select {
	case <-accepted:
		t.Fatal("a busy connection gave way")
	case <-time.After(l.grace + 200*time.Millisecond):
	}
	// Once idle, it gives way.
	l.serving(first.(*limitConn), -1)
	l.connState(first, http.StateIdle)
	select {
	case c := <-accepted:
		_ = c.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("the idle connection did not give way")
	}
	if _, err := first.Read(make([]byte, 1)); err == nil {
		t.Error("the idle connection was not closed")
	}
}

// With the cap reached by connections that never finish their headers (a
// slowloris), a new client is served once the oldest has waited longer than
// the grace: it gives way.
func TestMaxConnectionsClosesSlowHeaders(t *testing.T) {
	const limit = 5
	srv, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, quiet(), withAPIKeys(testKey), withMaxConnections(limit))
	if err != nil {
		t.Fatal(err)
	}
	addr := serveOn(t, srv)
	var slow []net.Conn
	t.Cleanup(func() {
		for _, c := range slow {
			_ = c.Close()
		}
	})
	for range limit {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		slow = append(slow, c)
		fmt.Fprintf(c, "GET /healthz HTTP/1.1\r\nHost: x\r\n") // and never the end
	}
	time.Sleep(100 * time.Millisecond)
	tr := &http.Transport{}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 4 * time.Second}
	start := time.Now()
	resp, err := client.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("a new client behind slow senders of headers: %v", err)
	}
	_ = resp.Body.Close()
	if d := time.Since(start); d > pendingGrace+2*time.Second {
		t.Errorf("the new client waited %s", d)
	}
	// The oldest slow sender gave way: reading it ends.
	_ = slow[0].SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := slow[0].Read(make([]byte, 1)); err == nil {
		t.Error("the oldest slow sender is still open")
	}
}

// A connection whose request is being handled holds its slot however long
// the request takes; one that has not sent its request gives way after the
// grace.
func TestLimitListenerPendingGivesWay(t *testing.T) {
	base := mustListen(t)
	l := limitListen(base, 1)
	l.grace = 50 * time.Millisecond
	defer func() { _ = l.Close() }()
	for range 2 {
		c, err := net.Dial("tcp", base.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
	}
	first, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	l.connState(first, http.StateNew)
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := l.Accept(); err == nil {
			accepted <- c
		}
	}()
	select {
	case c := <-accepted:
		_ = c.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("a connection without a request did not give way")
	}
	if _, err := first.Read(make([]byte, 1)); err == nil {
		t.Error("the waiting connection was not closed")
	}
}
