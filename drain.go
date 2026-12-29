package dovela

import (
	"errors"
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
// a response, where a client expects it.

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
	at    int           // connections from which it drains; 0 never
	idle  time.Duration // drainIdle (shorter in tests)
	scan  atomic.Int64  // when the connections were last looked through, in Unix nanoseconds
	close atomic.Bool   // what that look found: responses end their connection
}

// drainFrom makes l drain from percent of its cap on.
func (l *limitListener) drainFrom(percent int) {
	if percent > 0 {
		l.draining.at, l.draining.idle = max(1, cap(l.sem)*percent/100), drainIdle
	}
}

// drain reports whether the response that starts now must be the last one of
// its connection. Under the threshold it reads one counter and says no. At
// or over it, at most every drainEvery, it first closes connections that
// nobody is waiting on, until the count is under the threshold: the ones
// idle for longer than drainIdle, the longest first, then the ones that have
// waited for their first request longer than the grace of makeRoom. A
// connection with a request in progress, or one that has answered a request
// and is not idle yet, is never closed here. Only when that was not enough
// does it say yes, until the next look says otherwise.
func (l *limitListener) drain(now time.Time) bool {
	d := &l.draining
	if d.at == 0 || len(l.sem) < d.at {
		return false
	}
	t := now.UnixNano()
	if last := d.scan.Load(); t-last < int64(drainEvery) || !d.scan.CompareAndSwap(last, t) {
		return d.close.Load()
	}
	over := len(l.sem) - d.at + 1
	var victims []*limitConn
	l.mu.Lock()
	for el := l.idle.Front(); el != nil && len(victims) < over; {
		c := el.Value.(*limitConn)
		if now.Sub(c.since) <= d.idle {
			break // the ones behind it went idle later
		}
		el = el.Next()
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
	last := len(l.sem) >= d.at
	d.close.Store(last)
	return last
}

// mark makes the response of r the last one of its connection while drain
// says so: Connection: close ends an HTTP/1.1 connection after the response,
// and makes an HTTP/2 connection send GOAWAY, finish the requests it carries
// and take no new one. The handshake of a WebSocket, and a response that
// already says what happens to its connection, are left alone.
func (l *limitListener) mark(w http.ResponseWriter, r *http.Request) {
	if d := &l.draining; d.at == 0 || len(l.sem) < d.at || !l.drain(time.Now()) {
		return
	}
	if h := w.Header(); h.Get("Connection") == "" && !hasToken(r.Header, "Connection", "upgrade") {
		h.Set("Connection", "close")
	}
}
