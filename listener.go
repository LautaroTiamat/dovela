package dovela

import (
	"container/list"
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// withMaxConnections caps the connections the server holds open at once
// (n = 0, the default, means no cap). When n connections are open and
// another client connects, the server makes room: it closes the keep-alive
// connection that has been idle the longest or, when none is idle, the one
// that has waited the longest for its request without sending it (headers
// still arriving after pendingGrace), so that neither clients parked on idle
// connections nor slow senders of headers can keep new clients out. When no
// connection can give way, the new client waits until one closes, goes idle
// or overstays (later clients wait in the operating system's queue) instead
// of exhausting file descriptors and memory. Requests in progress are never
// cut: the request timeouts bound them. MaxInFlight is the cap on requests.
func withMaxConnections(n int) Option {
	return func(s *settings) {
		if n < 0 {
			s.errs = append(s.errs, errors.New("dovela: HTTP_MAX_CONNECTIONS must be 0 or more"))
			return
		}
		s.maxConnections = n
	}
}

// pendingGrace is how long a connection may wait for its request before it
// gives way to a new client when the cap is reached. A client on a slow
// network sends its headers well within it; a slow sender of headers
// (slowloris) holds a slot for no longer.
const pendingGrace = time.Second

// limitListener accepts at most cap(sem) connections at once. With its
// connState as the http.Server's ConnState hook, and serving called around
// each request, it closes the connection idle the longest, or the one
// waiting the longest for its request, to make room for a new one.
type limitListener struct {
	net.Listener
	sem     chan struct{}
	done    chan struct{}
	once    sync.Once
	changed chan struct{} // receives when a connection may give way (buffered, 1)
	grace   time.Duration

	mu      sync.Mutex
	idle    list.List // of *limitConn, idle the longest first
	pending list.List // of *limitConn waiting for a request, the longest first

	// draining ends connections before the cap is reached (drain.go).
	draining drainer
}

func newLimitListener(n int) *limitListener {
	return &limitListener{sem: make(chan struct{}, n), done: make(chan struct{}), changed: make(chan struct{}, 1), grace: pendingGrace}
}

func limitListen(l net.Listener, n int) *limitListener {
	ll := newLimitListener(n)
	ll.Listener = l
	return ll
}

// Accept waits for a connection, then for a free slot, closing a connection
// that can give way to free one.
func (l *limitListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	for {
		select {
		case l.sem <- struct{}{}:
			return l.track(c), nil
		default:
		}
		closed, wait := l.makeRoom(time.Now())
		if closed {
			continue
		}
		var timer *time.Timer
		var expired <-chan time.Time
		if wait > 0 {
			timer = time.NewTimer(wait)
			expired = timer.C
		}
		select {
		case l.sem <- struct{}{}:
			stopTimer(timer)
			return l.track(c), nil
		case <-l.changed:
		case <-expired:
		case <-l.done:
			stopTimer(timer)
			_ = c.Close()
			return nil, net.ErrClosed
		}
		stopTimer(timer)
	}
}

func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}

// track wraps a connection that took a slot: it waits for its request.
func (l *limitListener) track(nc net.Conn) *limitConn {
	c := &limitConn{Conn: nc, l: l}
	l.mu.Lock()
	l.place(c, &l.pending, time.Now())
	l.mu.Unlock()
	return c
}

// Close stops the listener and wakes an Accept waiting for a slot.
func (l *limitListener) Close() error {
	err := l.Listener.Close()
	l.once.Do(func() { close(l.done) })
	return err
}

// makeRoom closes the connection idle the longest or, without one, the one
// that has waited longer than the grace for its request. Otherwise wait is
// how long until the oldest waiting connection overstays (0 with none).
func (l *limitListener) makeRoom(now time.Time) (closed bool, wait time.Duration) {
	l.mu.Lock()
	var victim *limitConn
	if el := l.idle.Front(); el != nil {
		victim = el.Value.(*limitConn)
	} else if el := l.pending.Front(); el != nil {
		c := el.Value.(*limitConn)
		if age := now.Sub(c.since); age >= l.grace {
			victim = c
		} else {
			wait = l.grace - age
		}
	}
	if victim != nil {
		l.unplace(victim)
	}
	l.mu.Unlock()
	if victim == nil {
		return false, wait
	}
	_ = victim.Close()
	return true, 0
}

// place puts c at the back of list in (idle or pending); l.mu held.
func (l *limitListener) place(c *limitConn, in *list.List, now time.Time) {
	if c.closed || c.in == in {
		return
	}
	l.unplace(c)
	c.in, c.elem, c.since = in, in.PushBack(c), now
}

// unplace takes c off its list; l.mu held.
func (l *limitListener) unplace(c *limitConn) {
	if c.in != nil {
		c.in.Remove(c.elem)
		c.in, c.elem = nil, nil
	}
}

// signal wakes an Accept waiting for a connection that may give way.
func (l *limitListener) signal() {
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

// conn returns the limitConn of a request's connection, if it has one.
func (l *limitListener) conn(ctx context.Context) *limitConn {
	nc, _ := ctx.Value(connKey{}).(net.Conn)
	return l.unwrap(nc)
}

// connKey holds the connection of a request (http.Server.ConnContext).
type connKey struct{}

func (l *limitListener) unwrap(nc net.Conn) *limitConn {
	if u, ok := nc.(interface{ NetConn() net.Conn }); ok { // TLS
		nc = u.NetConn()
	}
	c, ok := nc.(*limitConn)
	if !ok || c.l != l {
		return nil
	}
	return c
}

// serving counts the requests of c being handled (delta +1 when one starts,
// -1 when it ends): a connection with a request in progress never gives way.
func (l *limitListener) serving(c *limitConn, delta int) {
	l.mu.Lock()
	c.serving += delta
	c.served = true
	switch {
	case c.serving > 0:
		l.unplace(c)
	case !c.idle:
		// The response is on its way; the connection goes idle next, or
		// waits for the next request of a pipeline.
		l.place(c, &l.pending, time.Now())
	}
	l.mu.Unlock()
}

// connState tracks which connections are idle, and which wait for a request
// (http.Server.ConnState).
func (l *limitListener) connState(nc net.Conn, st http.ConnState) {
	c := l.unwrap(nc)
	if c == nil {
		return
	}
	l.mu.Lock()
	c.idle = st == http.StateIdle
	switch {
	case st == http.StateIdle:
		l.place(c, &l.idle, time.Now())
	case (st == http.StateNew || st == http.StateActive) && c.serving == 0:
		// Reading a request whose handler has not started: its headers
		// are still arriving. A connection that was already waiting keeps
		// its place.
		l.place(c, &l.pending, time.Now())
	default:
		l.unplace(c)
	}
	l.mu.Unlock()
	if st == http.StateIdle {
		l.signal()
	}
}

// limitConn frees its slot when closed, once.
type limitConn struct {
	net.Conn
	l    *limitListener
	once sync.Once
	// Guarded by l.mu: the list it is on (idle, pending or none), its place
	// there and since when, the requests being handled, whether it is idle,
	// and whether it was closed.
	in      *list.List
	elem    *list.Element
	since   time.Time
	serving int
	idle    bool
	closed  bool
	// served is set once a request of the connection reached a handler.
	served bool
	// got is when the connection last received bytes, in Unix nanoseconds;
	// kept only while the listener drains (drain.go).
	got atomic.Int64
	// streams counts the event streams and WebSockets that the connection
	// carries; kept only while the listener drains.
	streams atomic.Int32
}

// Read notes when bytes arrive, for a listener that drains: net/http calls a
// connection idle until it has read the whole header of the next request, and
// a drain must not close one whose request is on its way.
func (c *limitConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && c.l.draining.at > 0 {
		c.got.Store(time.Now().UnixNano())
	}
	return n, err
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		c.l.mu.Lock()
		c.closed = true
		c.l.unplace(c)
		c.l.mu.Unlock()
		<-c.l.sem
	})
	return err
}

// trustUnixEntry is the entry of withTrustedProxies (HTTP_TRUSTED_PROXIES)
// that trusts the peers of unix sockets.
const trustUnixEntry = "unix"

// listenerWarnings warns when the server listens on a unix socket whose peers
// are not trusted: they have no IP address, so every client would share one
// rate-limit bucket and be logged as "@".
func (s *Server) listenerWarnings(l net.Listener) {
	a := l.Addr()
	if a == nil || !strings.HasPrefix(a.Network(), "unix") || s.settings.trustUnix {
		return
	}
	s.settings.logger.Warn(`dovela: serving on a unix socket, whose clients have no IP address: they all share one rate-limit bucket and are logged as "@"; if a proxy in front sends X-Forwarded-For, add "unix" to HTTP_TRUSTED_PROXIES`, "addr", a.String())
}
