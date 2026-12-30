package dovela

import "context"

// EndStreams ends the event streams and the WebSockets that the callers with
// this subject (Principal.Subject, of any scheme) have open in this replica,
// also the event streams that other transports serve, and returns how many.
// It does not ban anyone: the client may connect again, and is authenticated
// and authorized as in any request, so change first what decides whether it
// may, such as its role, and call EndStreams then.
//
//	if err := users.Block(ctx, id); err != nil {
//		return err
//	}
//	srv.EndStreams(id)
//
// A stream ends as one that reached HTTP_STREAM_MAX_DURATION does: the events
// stop, and a WebSocket is closed with the code 1001 once the messages in
// progress are handled and answered. The reason in the access log and in
// StreamEvent is "ended". One that is about to start ends as soon as it does.
//
// It does not wait for the streams to end. The subject is compared whole. It
// returns 0 for an empty subject, as streams without a caller have none, and
// before the server serves and after it stops, as there are no streams. For
// all the replicas, see docs/REALTIME.md.
func (s *Server) EndStreams(subject string) int {
	if subject == "" {
		return 0
	}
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

// endNow ends the stream for EndStreams, and reports whether it was this call
// that did. Before the stream begins its handler is a request like any other:
// canceling it would be an error of the client's request, so begin ends it.
func (st *stream) endNow() bool {
	st.mu.Lock()
	again, begun := st.ending, st.begun
	st.ending = true
	st.mu.Unlock()
	if again || st.ctx.Err() != nil {
		return false
	}
	if begun {
		st.cancel(errStreamEnded)
		return context.Cause(st.ctx) == errStreamEnded
	}
	return true
}
