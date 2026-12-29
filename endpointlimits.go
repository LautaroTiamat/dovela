package dovela

import (
	"fmt"
	"net/http"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// Limits of one endpoint. //dovela:timeout and //dovela:maxbody replace, for
// their endpoint, the timeouts and the body size of the server. They travel
// in the manifest (model.Limits); New resolves them once per route
// (routeLimits) and refuses a manifest whose limits are not valid, so that
// a limit is never dropped without notice.
//
// A longer deadline or a larger body lets one request hold room of the body
// budget for longer, or take more of it, than the settings of the server
// allow. Routes with such limits are "extended": together they take at most
// half of the budget (bodyshare.go), and HTTP_MAX_IN_FLIGHT_PER_CLIENT caps
// how many requests one client holds (clientlimits.go).

// limitOptions fills the limits of the route of o.
func (s *Server) limitOptions(o *routeOptions) error {
	if o.ep == nil {
		return nil
	}
	l, err := s.resolveLimits(o.ep)
	if err != nil {
		return err
	}
	o.limits = l
	return nil
}

// resolveLimits turns the limits that ep declares in the manifest into those
// of its route. Limits that the generator would not have written are an
// error.
func (s *Server) resolveLimits(ep *model.Endpoint) (routeLimits, error) {
	l := ep.Limits
	if l == nil {
		return routeLimits{}, nil
	}
	invalid := func(why any) (routeLimits, error) {
		return routeLimits{}, fmt.Errorf("dovela: endpoint %s: invalid limits in the manifest: %v; regenerate the code", ep.ID, why)
	}
	if err := l.Valid(model.ShapeOf(ep)); err != nil {
		return invalid(err)
	}
	if len(l.RateLimits) > 0 {
		// No generator of this version writes them, and a limit that is not
		// applied must not look as if it were.
		return invalid("rate limits, which this runtime does not apply")
	}
	t := s.settings.timeouts
	out := routeLimits{
		handler: time.Duration(l.TimeoutMS) * time.Millisecond,
		read:    time.Duration(l.ReadTimeoutMS) * time.Millisecond,
		write:   time.Duration(l.WriteTimeoutMS) * time.Millisecond,
		body:    l.MaxBodyBytes,
	}
	if out.write == 0 && out.handler > t.Handler {
		// The response, or the 503 of a timeout, is written after the
		// handler: the margin that the settings keep is kept.
		out.write = out.handler + (t.Write - t.Handler)
	}
	out.extended = out.body > s.settings.maxBodyBytes || out.read > t.Read || out.write > t.Write
	return out, nil
}

// handlerTimeout is the time that the handler of the route gets.
func (s *Server) handlerTimeout(opts *routeOptions) time.Duration {
	if d := opts.limits.handler; d > 0 {
		return d
	}
	return s.settings.timeouts.Handler
}

// writeBound is the longest that a request of the route may take to be
// answered: no request outlives it.
func (s *Server) writeBound(opts *routeOptions) time.Duration {
	if d := opts.limits.write; d > 0 {
		return d
	}
	return s.settings.timeouts.Write
}

// keepDeadlines is what applyTimeouts returns when it left the read deadline
// of the connection alone.
func keepDeadlines() {}

// applyTimeouts gives the connection of req the deadlines of its route, from
// now: the write deadline, and the read deadline while the body is still to
// be read. It returns what to call once the handler has returned.
//
// The read deadline is set only when a body remains: with none, net/http
// reads the connection in the background to notice a client that left, and
// takes a deadline that passes as a closed connection, which cancels the
// context of the handler. net/http clears the read deadline itself when the
// body reaches its end.
//
// A handler that answers without reading the whole body leaves net/http to
// read some of the rest before the answer is sent, under the deadline in
// force. The function returned brings that deadline back to the one of the
// server, so a client that sends nothing more does not hold the connection
// for the time the endpoint gave its body. It is called when the handler has
// returned and before its error is written, since an answer that does not
// fit in the buffer of net/http is sent, and the rest of the body read, as
// it is written. It does nothing once the body has ended, for the reason
// above, and nothing the second time.
//
// Transports without deadlines (Server.Invoke, simulations, requests sent
// from the documentation) are left as they are.
func (s *Server) applyTimeouts(w http.ResponseWriter, req *http.Request, opts *routeOptions) (restore func()) {
	l := &opts.limits
	if l.read == 0 && l.write == 0 {
		return keepDeadlines
	}
	rc := http.NewResponseController(w)
	now := time.Now()
	if l.write > 0 {
		_ = rc.SetWriteDeadline(now.Add(l.write))
	}
	ri := info(req.Context())
	if l.read == 0 || ri == nil || ri.body == nil || ri.body.read != 0 || ri.body.err != nil {
		return keepDeadlines
	}
	until := now.Add(l.read)
	if rc.SetReadDeadline(until) != nil {
		return keepDeadlines
	}
	body, restored := ri.body, false
	return func() {
		if restored || body.ended {
			return
		}
		restored = true
		if server := time.Now().Add(s.settings.timeouts.Read); server.Before(until) {
			_ = rc.SetReadDeadline(server)
		}
	}
}

// limitWarnings tells, in production, what the endpoints with extended
// limits let a client hold that nothing caps:
//
//   - a connection and room of the body budget for longer than the settings
//     of the server allow, while nothing caps the requests of one client;
//   - the room of the body of an event stream for as long as the stream is
//     open, when the streams that one client may open can fill the share;
//   - more than the share, for a file larger than it.
func (s *Server) limitWarnings() {
	st := &s.settings
	if !st.production {
		return
	}
	var requests, streams, files extendedEndpoints
	var hold time.Duration
	var streamBody int64
	for i := range s.manifest.Endpoints {
		ep := &s.manifest.Endpoints[i]
		l, err := s.resolveLimits(ep)
		if err != nil || !l.extended {
			continue
		}
		o := &routeOptions{limits: l}
		if ep.Stream {
			// A stream is extended by its body limit alone. It is not a
			// request in flight, and its body keeps its room until it ends.
			streams.add(ep.ID)
			streamBody = max(streamBody, l.body)
			continue
		}
		requests.add(ep.ID)
		hold = max(hold, s.handlerTimeout(o), s.writeBound(o), l.read)
		if len(ep.FileTypes) > 0 {
			files.add(ep.ID)
		}
	}
	if requests.n > 0 && st.maxInFlightPerClient == 0 {
		st.logger.Warn(fmt.Sprintf("dovela: endpoint %s lets a client hold a connection and body memory for up to %s, and HTTP_MAX_IN_FLIGHT_PER_CLIENT is off: one client can fill the share of the body budget that such endpoints use", requests, hold))
	}
	share := s.extendedBodies
	if share == nil {
		return
	}
	if most := int64(st.streams.perClient); streams.n > 0 && streamBody > 0 && (most == 0 || most > share.max/streamBody) {
		open := "with no bound (HTTP_STREAM_MAX_DURATION is 0)"
		if d := st.streams.maxDuration; d > 0 {
			open = fmt.Sprintf("for up to %s (HTTP_STREAM_MAX_DURATION)", d)
		}
		st.logger.Warn(fmt.Sprintf("dovela: endpoint %s is an event stream that takes bodies of up to %d bytes (//dovela:maxbody), and a stream holds the room of its body while it is open, %s; HTTP_MAX_IN_FLIGHT_PER_CLIENT does not count streams, and HTTP_MAX_STREAMS_PER_CLIENT (%d) lets one client fill the share of the body budget that such endpoints use (%d bytes)", streams, streamBody, open, st.streams.perClient, share.max))
	}
	if files.n > 0 && st.maxFileBytes > share.max {
		st.logger.Warn(fmt.Sprintf("dovela: endpoint %s answers with files of up to %d bytes (HTTP_MAX_FILE_BYTES), more than the share of the body budget that the endpoints with longer deadlines or larger bodies use (%d bytes): a larger file takes the whole share, and its own size of the budget, while it is written; lower HTTP_MAX_FILE_BYTES, or raise HTTP_BODY_MEMORY or MEMORY_LIMIT", files, st.maxFileBytes, share.max))
	}
}

// extendedEndpoints names the endpoints that a warning of limitWarnings is
// about: the first one, and how many more.
type extendedEndpoints struct {
	first string
	n     int
}

func (e *extendedEndpoints) add(id string) {
	if e.n++; e.n == 1 {
		e.first = id
	}
}

func (e extendedEndpoints) String() string {
	if e.n > 1 {
		return fmt.Sprintf("%s (and %d more)", e.first, e.n-1)
	}
	return e.first
}
