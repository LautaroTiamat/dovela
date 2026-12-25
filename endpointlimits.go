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

// limitWarnings tells, in production, that an endpoint lets a client hold a
// connection and room of the body budget for longer than the settings of the
// server allow while nothing caps the requests of one client.
func (s *Server) limitWarnings() {
	st := &s.settings
	if !st.production || st.maxInFlightPerClient > 0 {
		return
	}
	var first string
	var hold time.Duration
	extended := 0
	for i := range s.manifest.Endpoints {
		ep := &s.manifest.Endpoints[i]
		l, err := s.resolveLimits(ep)
		if err != nil || !l.extended {
			continue
		}
		if extended++; extended == 1 {
			first = ep.ID
		}
		o := &routeOptions{limits: l}
		hold = max(hold, s.handlerTimeout(o), s.writeBound(o), l.read)
	}
	if extended == 0 {
		return
	}
	more := ""
	if extended > 1 {
		more = fmt.Sprintf(" (and %d more)", extended-1)
	}
	st.logger.Warn(fmt.Sprintf("dovela: endpoint %s%s lets a client hold a connection and body memory for up to %s, and HTTP_MAX_IN_FLIGHT_PER_CLIENT is off: one client can fill the share of the body budget that such endpoints use", first, more, hold))
}
