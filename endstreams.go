package dovela

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/LautaroTiamat/dovela/internal/sim"
)

// accessGrace is how long a write in progress may still take once the access
// of its caller has ended: EndStreams, or credentials that are not valid any
// more. Nothing that waits behind it is sent.
const accessGrace = time.Second

// EndStreams ends the event streams and the WebSockets that the callers with
// this subject (Principal.Subject, of any scheme) have open in this replica,
// also the event streams that other transports serve, and returns how many
// open ones it ended.
// It does not ban anyone: the client may connect again, and is authenticated
// and authorized as in any request, so change first what decides whether it
// may, such as its role, and call EndStreams then.
//
//	if err := users.Block(ctx, id); err != nil {
//		return err
//	}
//	srv.EndStreams(id)
//
// No further event is sent, also of those that wait for the client, and a
// write in progress is cut after a second. A WebSocket is closed with the code
// 1001 once the messages in progress are handled and answered. The reason in
// the access log and in StreamEvent is "ended".
//
// A stream that is about to start is not counted. If its caller was already
// authenticated it is authenticated again, or the stream ends as soon as it
// starts: none stays open with what the caller could do before.
//
// It does not wait for the streams to end. The subject is compared whole. It
// returns 0 for an empty subject, as streams without a caller have none, and
// before the server serves and after it stops, as there are no streams. For
// all the replicas, see docs/REALTIME.md.
func (s *Server) EndStreams(subject string) int {
	if subject == "" {
		return 0
	}
	s.streams.ends.Add(1) // before of: see admitStream
	ended := 0
	for _, st := range s.streams.of(subject) {
		if st.endNow() {
			ended++
		}
	}
	return ended
}

// register makes st one of the streams of subject until the function that it
// returns is called.
func (s *streamSet) register(st *stream, subject string) (unregister func()) {
	if subject == "" {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bySubject == nil {
		s.bySubject = map[string]map[*stream]struct{}{}
	}
	if s.bySubject[subject] == nil {
		s.bySubject[subject] = map[*stream]struct{}{}
	}
	s.bySubject[subject][st] = struct{}{}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if delete(s.bySubject[subject], st); len(s.bySubject[subject]) == 0 {
			delete(s.bySubject, subject)
		}
	}
}

// of returns the streams of subject.
func (s *streamSet) of(subject string) []*stream {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*stream, 0, len(s.bySubject[subject]))
	for st := range s.bySubject[subject] {
		out = append(out, st)
	}
	return out
}

// admitStream makes st one of the streams of the caller of req, before the
// handler looks at what the caller may do, until the function that it returns
// is called. A call to EndStreams since ends was read, which was before the
// caller was authenticated, could not see the stream: the caller is then
// authenticated again. From here on EndStreams sees it. ok is false when the
// caller is refused, which is answered.
func (s *Server) admitStream(w http.ResponseWriter, req *http.Request, st *stream, ends uint64) (_ *http.Request, unregister func(), ok bool) {
	unregister = func() {}
	ctx := req.Context()
	p, known := PrincipalFrom(ctx)
	if !known || p.Subject == "" || sim.IsSimulation(ctx) {
		return req, unregister, true
	}
	for {
		unregister = s.streams.register(st, p.Subject)
		now := s.streams.ends.Load()
		if now == ends {
			return req, unregister, true
		}
		if !st.auth.secured() {
			// The caller comes from a middleware, which cannot be asked again.
			st.life.Lock()
			st.ending = true
			st.life.Unlock()
			return req, unregister, true
		}
		ends = now
		again, err := s.authenticate(req, st.auth, info(ctx))
		if err != nil {
			challenge(w.Header(), st.auth, err, info(ctx))
			s.writeError(w, req, err)
			return req, unregister, false
		}
		same := again.Subject == p.Subject
		p = again
		if ri := info(ctx); ri != nil {
			ri.scheme, ri.subject = p.Scheme, p.Subject
		}
		req = req.WithContext(ContextWithPrincipal(ctx, p))
		if same || p.Subject == "" {
			return req, unregister, true
		}
		unregister()
	}
}

// endNow ends the stream for EndStreams, and reports whether it was open and
// this call ended it. Before the stream begins its handler is a request like
// any other: canceling it would be an error of the client's request, so begin
// ends it.
func (st *stream) endNow() bool {
	st.life.Lock()
	again, begun := st.ending || st.finished, st.begun
	st.ending = true
	st.life.Unlock()
	if again || !begun {
		return false
	}
	st.cancel(errStreamEnded)
	return context.Cause(st.ctx) == errStreamEnded
}

// accessOver reports whether the stream ended because its caller may no
// longer have it.
func (st *stream) accessOver() bool {
	cause := context.Cause(st.ctx)
	var revoked revokedError
	return cause != nil && (cause == errStreamEnded || errors.As(cause, &revoked))
}

// accessWatch checks the credentials of the caller of a stream every so often.
// It is not part of pump, whose writes may wait for a client that reads slowly.
type accessWatch struct {
	stop     chan struct{}
	done     chan struct{}
	checking atomic.Bool
}

func (st *stream) watchAccess(every time.Duration) *accessWatch {
	a := &accessWatch{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(a.done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-a.stop:
				return
			case <-st.ctx.Done():
				return
			case <-t.C:
			}
			a.checking.Store(true)
			select {
			case <-a.stop: // after end looked at checking
				return
			default:
			}
			if err := st.recheck(); err != nil {
				st.cancel(revokedError{err})
				return
			}
			a.checking.Store(false)
		}
	}()
	return a
}

// end stops the checks, also one in progress, and waits for it.
func (a *accessWatch) end(st *stream) {
	close(a.stop)
	if a.checking.Load() {
		st.cancel(nil) // which is done with it
	}
	<-a.done
}

// startWrite announces a write to cutWrite, with what leaves it accessGrace
// from now on, and reports whether the access of the caller has ended.
func (st *stream) startWrite(shorten func()) (over bool) {
	st.writing.Lock()
	defer st.writing.Unlock()
	st.shorten, st.shortened = shorten, false
	if st.accessOver() {
		shorten()
		st.shortened = true
	}
	return st.shortened
}

func (st *stream) endWrite() {
	st.writing.Lock()
	defer st.writing.Unlock()
	st.shorten = nil
}

// cutWrite runs when the stream ends. If that is because the access of the
// caller ended, the write in progress gets no more than accessGrace.
func (st *stream) cutWrite() {
	st.writing.Lock()
	defer st.writing.Unlock()
	if st.shorten != nil && !st.shortened && st.accessOver() {
		st.shorten()
		st.shortened = true
	}
}

// settle corrects the reason with what happened while the last of the stream
// was sent. A caller whose access ended is told apart from one that does not
// read, also when the write had to be cut.
func (st *stream) settle() {
	cause := context.Cause(st.ctx)
	var revoked revokedError
	switch {
	case cause == errStreamEnded:
		st.reason = "ended"
	case errors.As(cause, &revoked):
		if st.reason != "credentials" {
			st.reason = "credentials"
			st.failed(revoked.error)
		}
	case st.slow:
		st.reason = "slow"
	}
}
