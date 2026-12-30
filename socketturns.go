package dovela

import (
	"context"
	"sync"
)

// Messages of a WebSocket that are handled at once (live.Socket.Concurrency).
//
// A connection always could hold two messages: the one being handled, and the
// next one, which waits. That does not change. Every message that is handled
// next to another one takes what a request would: room for its bytes in the
// budget of request bodies, and a place among the requests of its client
// (HTTP_MAX_IN_FLIGHT_PER_CLIENT). Without them it waits for a message of its
// connection to be done, so a socket always goes on, at worst one message at
// a time, and never fails for it.
//
// The room comes from the budget and from a share of it, half of the budget:
// the one of the routes with extended limits (bodyshare.go) when there are
// any, else one of the WebSockets alone. An ordinary request always finds the
// other half free of both.
//
// Once a message is handled it gives back its place among the requests, and
// its room but for the size of its answer, which may wait for the client to
// read. It keeps its turn until then.

// maxSocketConcurrency is the largest live.Socket.Concurrency.
const maxSocketConcurrency = 64

// turns are the messages in progress of a socket.
type turns struct {
	most  int
	freed chan struct{} // a message was done
	next  chan struct{} // the message handed over has its turn: read another

	mu      sync.Mutex
	running int
	first   bool // the message that takes no room of its own is in progress
}

func newTurns(most int) *turns {
	return &turns{most: min(max(most, 1), maxSocketConcurrency), freed: make(chan struct{}, 1), next: make(chan struct{}, 1)}
}

// taken waits until the message just handed over has its turn. It returns
// false when no more messages are handled.
func (t *turns) taken(stop <-chan struct{}) bool {
	select {
	case <-t.next:
		return true
	case <-stop:
		return false
	}
}

// turn waits until m may be handled next to the messages in progress, and
// returns the room it took and what to call when it is done; ok is false if the conversation ended
// meanwhile. Only the goroutine of receive calls it.
func (so *socket) turn(m inbound) (room *messageRoom, done func(), ok bool) {
	t := so.turns
	for {
		if so.st.ctx.Err() != nil {
			return nil, nil, false
		}
		if room, done := so.start(int64(cap(m.data))); done != nil {
			wake(t.next)
			return room, done, true
		}
		select {
		case <-t.freed:
		case <-so.stop:
			return nil, nil, false
		case <-so.st.ctx.Done():
			return nil, nil, false
		}
	}
}

// start takes a turn for a message of size bytes; done is nil when there is
// none.
func (so *socket) start(size int64) (room *messageRoom, done func()) {
	t := so.turns
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running >= t.most {
		return nil, nil
	}
	first := !t.first
	if first {
		t.first, room = true, &messageRoom{}
	} else if room = so.room(size); room == nil {
		return nil, nil
	}
	t.running++
	return room, func() {
		room.give()
		t.mu.Lock()
		t.running--
		if first {
			t.first = false
		}
		t.mu.Unlock()
		wake(t.freed)
	}
}

// messageRoom is what a message that is handled next to another one holds
// besides its turn. The zero value holds nothing, as the first message does.
type messageRoom struct {
	srv   *Server // nil when it holds nothing
	bytes int64
	leave func() // gives back the place of its client; nil without one
}

// room takes what a message that is handled next to another one needs; nil
// when there is none for now.
func (so *socket) room(size int64) *messageRoom {
	s := so.st.s
	if s.underPressure() {
		return nil
	}
	r := &messageRoom{srv: s}
	if g := s.clients; g != nil {
		key := s.gaugeKey(so.st.ctx)
		if !g.enter(key, s.settings.maxInFlightPerClient) {
			return nil
		}
		r.leave = func() { g.leave(key) }
	}
	if s.bodies != nil {
		if takeBoth(context.Background(), s.socketShare(), s.bodies, size, 0) != nil {
			r.give()
			return nil
		}
		memWatch.bodies.Add(size)
		r.bytes = size
	}
	return r
}

// answered gives back what the message took, but for the n bytes of its
// answer. An answer larger than its message is counted also when that passes
// the maximum: it exists already, and others then wait for it.
func (r *messageRoom) answered(n int64) {
	if r.leave != nil {
		r.leave()
		r.leave = nil
	}
	if r.srv == nil || r.srv.bodies == nil {
		return
	}
	giveBoth(r.srv.socketShare(), r.srv.bodies, r.bytes-n)
	memWatch.bodies.Add(n - r.bytes)
	r.bytes = n
}

// give gives back all that is left.
func (r *messageRoom) give() { r.answered(0) }

// socketShare is the half of the body budget that the messages take their
// room from too; nil without a budget.
func (s *Server) socketShare() *bodyBudget {
	if s.extendedBodies != nil {
		return s.extendedBodies
	}
	return s.socketBodies
}
