package dovela

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// Draining (HTTP_CONNECTIONS_DRAIN_AT): at the cap on connections, the
// listener makes room by closing whatever connection is idle at that
// instant, also one that went idle a millisecond ago and whose client is
// about to send its next request, which that client sees as a reset. With a
// threshold below the cap, connections end earlier and in order: first the
// ones that nobody is waiting on, then, if that is not enough, at the end of
// a response over HTTP/1.1, where a client expects it. An HTTP/2 connection
// is never told to end: it carries many requests at once, and the ones that
// the client has just sent on it would be lost.

const (
	// minDrainAt and maxDrainAt bound HTTP_CONNECTIONS_DRAIN_AT, a percentage
	// of the cap on connections; 0 turns it off.
	minDrainAt = 50
	maxDrainAt = 99
	// drainIdle is how long a connection must have been idle before a drain
	// closes it. A younger one is left alone: its client is likely to send
	// the next request, and closing it is the reset that draining avoids.
	drainIdle = time.Second
	// drainEvery is how often the connections are looked through at most.
	drainEvery = 100 * time.Millisecond
)

// withConnectionsDrainAt sets the share of the cap on connections, in
// percent, from which the listener drains (0: never).
func withConnectionsDrainAt(percent int) Option {
	return func(s *settings) {
		if percent != 0 && (percent < minDrainAt || percent > maxDrainAt) {
			s.errs = append(s.errs, errors.New("dovela: HTTP_CONNECTIONS_DRAIN_AT must be 0 (off) or from 50 to 99"))
			return
		}
		s.drainAt = percent
	}
}

// drainer is the part of a limitListener that drains.
type drainer struct {
	at      int           // connections from which it drains; 0 never
	percent int           // the setting
	idle    time.Duration // drainIdle (shorter in tests)
	scan    atomic.Int64  // when the connections were last looked through, in Unix nanoseconds
	close   atomic.Bool   // what that look found: responses end their connection
	// long counts the connections that stay open for as long as their
	// clients want and that a drain cannot end: the ones that carry an
	// event stream or a WebSocket (limitConn.hold).
	long atomic.Int64
}

// drainFrom makes l drain from percent of its cap on: from that many
// connections, and never from fewer than two, since one connection alone is
// not a cap about to be reached.
func (l *limitListener) drainFrom(percent int) {
	if percent > 0 {
		d := &l.draining
		d.at, d.percent, d.idle = min(cap(l.sem), max(2, cap(l.sem)*percent/100)), percent, drainIdle
	}
}

// threshold is the number of open connections from which l drains now. The
// setting is a share of the connections that requests can use: an event
// stream or a WebSocket holds its connection for as long as the client
// wants, and no drain can end it, so each of them takes one from the cap and
// one from the count. Otherwise a server with many of them would stay at the
// threshold for good, and end the connection of every response.
func (l *limitListener) threshold() int {
	d := &l.draining
	n := min(max(int(d.long.Load()), 0), cap(l.sem))
	if n == 0 {
		return d.at
	}
	return min(cap(l.sem), n+max(2, (cap(l.sem)-n)*d.percent/100))
}

// hold notes that c carries an event stream or a WebSocket, until the
// function it returns is called: a drain leaves such a connection out of its
// count (threshold). A connection with several streams, as HTTP/2 allows, is
// one connection. Without draining it does nothing.
func (c *limitConn) hold() (release func()) {
	d := &c.l.draining
	if d.at == 0 {
		return func() {}
	}
	if c.streams.Add(1) == 1 {
		d.long.Add(1)
	}
	return func() {
		if c.streams.Add(-1) == 0 {
			d.long.Add(-1)
		}
	}
}

// streamConn returns the connection of the request of ctx when a listener
// that drains tracks it.
func streamConn(ctx context.Context) *limitConn {
	nc, _ := ctx.Value(connKey{}).(net.Conn)
	if u, ok := nc.(interface{ NetConn() net.Conn }); ok { // TLS
		nc = u.NetConn()
	}
	c, _ := nc.(*limitConn)
	return c
}

// drain reports whether the response that starts now must be the last one of
// its connection. Under the threshold it reads one counter and says no. At
// or over it, at most every drainEvery, it first closes connections that
// nobody is waiting on, until the count is under the threshold: the ones
// idle for longer than drainIdle, the longest first, then the ones that have
// waited for their first request longer than the grace of makeRoom. A
// connection with a request in progress, one that has answered a request
// and is not idle yet, or an idle one that received bytes within drainIdle
// (net/http calls it idle until the whole header of its next request is
// here) is never closed here. Only when that was not enough does it say
// yes, until the next look says otherwise.
func (l *limitListener) drain(now time.Time) bool {
	d := &l.draining
	if d.at == 0 || len(l.sem) < d.at {
		return false
	}
	at := l.threshold()
	if len(l.sem) < at {
		return false
	}
	t := now.UnixNano()
	if last := d.scan.Load(); t-last < int64(drainEvery) || !d.scan.CompareAndSwap(last, t) {
		return d.close.Load()
	}
	over := len(l.sem) - at + 1
	var victims []*limitConn
	l.mu.Lock()
	for el := l.idle.Front(); el != nil && len(victims) < over; {
		c := el.Value.(*limitConn)
		if now.Sub(c.since) <= d.idle {
			break // the ones behind it went idle later
		}
		el = el.Next()
		if t-c.got.Load() <= int64(d.idle) {
			continue // its next request is arriving
		}
		l.unplace(c)
		victims = append(victims, c)
	}
	for el := l.pending.Front(); el != nil && len(victims) < over; {
		c := el.Value.(*limitConn)
		if now.Sub(c.since) <= l.grace {
			break
		}
		el = el.Next()
		if c.served {
			continue // its last response may still be on its way
		}
		l.unplace(c)
		victims = append(victims, c)
	}
	l.mu.Unlock()
	for _, c := range victims {
		_ = c.Close()
	}
	last := len(l.sem) >= at
	d.close.Store(last)
	return last
}

// mark makes the response of r the last one of its connection while drain
// says so: Connection: close ends an HTTP/1.1 connection after the response.
// Over HTTP/2 the same header would make the connection send GOAWAY and drop
// the requests that the client sent on it meanwhile; a client can repeat
// those only when it can send their bodies again, and a proxy that forwards
// a body as it arrives cannot. So an HTTP/2 response is never marked: such
// a connection ends only when nobody uses it (the look of drain runs for its
// responses too). The handshake of a WebSocket, and a response that already
// says what happens to its connection, are left alone as well.
func (l *limitListener) mark(w http.ResponseWriter, r *http.Request) {
	if d := &l.draining; d.at == 0 || len(l.sem) < d.at || !l.drain(time.Now()) || r.ProtoMajor != 1 {
		return
	}
	if h := w.Header(); h.Get("Connection") == "" && !hasToken(r.Header, "Connection", "upgrade") {
		h.Set("Connection", "close")
	}
}
