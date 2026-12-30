package dovela

import "sync"

// Messages of a WebSocket that are handled at once (live.Socket.Concurrency).
//
// A connection always could hold two messages: the one being handled, and the
// next one, which waits. That does not change. Every message that is handled
// next to another one takes what a request would: room for its bytes in the
// budget of request bodies, and a place among the requests of its client
// (HTTP_MAX_IN_FLIGHT_PER_CLIENT). Without them it waits for a message of its
// connection to be done, so a socket always goes on, at worst one message at
// a time, and never fails for it.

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
// returns what to call when it is done; ok is false if the conversation ended
// meanwhile. Only the goroutine of receive calls it.
func (so *socket) turn(m inbound) (done func(), ok bool) {
	t := so.turns
	for {
		if so.st.ctx.Err() != nil {
			return nil, false
		}
		if done := so.start(int64(cap(m.data))); done != nil {
			wake(t.next)
			return done, true
		}
		select {
		case <-t.freed:
		case <-so.stop:
			return nil, false
		case <-so.st.ctx.Done():
			return nil, false
		}
	}
}

// start takes a turn for a message of size bytes; nil when there is none.
func (so *socket) start(size int64) (done func()) {
	t := so.turns
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running >= t.most {
		return nil
	}
	first := !t.first
	give := func() {}
	if first {
		t.first = true
	} else if give = so.room(size); give == nil {
		return nil
	}
	t.running++
	return func() {
		give()
		t.mu.Lock()
		t.running--
		if first {
			t.first = false
		}
		t.mu.Unlock()
		wake(t.freed)
	}
}

// room takes what a message that is handled next to another one needs; nil
// when there is none for now.
func (so *socket) room(size int64) (give func()) {
	s := so.st.s
	if s.underPressure() {
		return nil
	}
	leave := func() {}
	if g := s.clients; g != nil {
		key := s.gaugeKey(so.st.ctx)
		if !g.enter(key, s.settings.maxInFlightPerClient) {
			return nil
		}
		leave = func() { g.leave(key) }
	}
	if s.bodies == nil {
		return leave
	}
	if !s.bodies.takeSpare(size) {
		leave()
		return nil
	}
	memWatch.bodies.Add(size)
	return func() {
		s.bodies.give(size)
		memWatch.bodies.Add(-size)
		leave()
	}
}

// takeSpare takes n bytes if half of the budget stays free, for work that can
// go on without them: it never leaves a request without room for its body.
func (b *bodyBudget) takeSpare(n int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used+n > b.max/2 {
		return false
	}
	b.used += n
	return true
}
