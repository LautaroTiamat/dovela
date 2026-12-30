package dovela

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// The body budget and the limits of one endpoint.
//
// A directive never changes the memory plan: the budget is the one that the
// operator has (HTTP_BODY_MEMORY, or an eighth of the memory limit). An
// endpoint that raises its body limit is served only when that budget is at
// least twice the limit, or New fails.
//
// Routes with extended limits (routeLimits.extended) hold their room for
// longer, or take more of it. They take it from the budget and from a share
// of it, half of the budget, so that together they never hold more than
// that half: a request on any other route always finds the other half free
// of them. By the rule above, one body of an extended route fits in the
// share. A file larger than the share is the one thing that does not: it
// takes the whole share, and its true size from the budget (reserveFile).

// takeBoth takes n bytes from part and from all, waiting up to wait in all,
// and nothing when either has no room. part is nil for a request that takes
// from the budget alone. Its errors are those of take.
func takeBoth(ctx context.Context, part, all *bodyBudget, n int64, wait time.Duration) error {
	return takeEach(ctx, part, all, n, n, wait)
}

// takeEach is takeBoth with an amount for each: fromPart bytes from part,
// when part is not nil and there is something to take from it, and fromAll
// from all.
func takeEach(ctx context.Context, part, all *bodyBudget, fromPart, fromAll int64, wait time.Duration) error {
	if part == nil || fromPart <= 0 {
		return all.take(ctx, fromAll, wait)
	}
	start := time.Now()
	if err := part.take(ctx, fromPart, wait); err != nil {
		return err
	}
	if err := all.take(ctx, fromAll, max(wait-time.Since(start), 0)); err != nil {
		part.give(fromPart)
		return err
	}
	return nil
}

// giveBoth gives back what takeBoth took.
func giveBoth(part, all *bodyBudget, n int64) {
	all.give(n)
	if part != nil {
		part.give(n)
	}
}

// giveEach gives back an amount to each: fromPart bytes to part, when it is
// not nil, and fromAll to all.
func giveEach(part, all *bodyBudget, fromPart, fromAll int64) {
	if fromAll > 0 {
		all.give(fromAll)
	}
	if part != nil && fromPart > 0 {
		part.give(fromPart)
	}
}

// mostOf is the most that one request may hold: the whole share when it
// takes from one, else the whole budget.
func mostOf(part, all *bodyBudget) int64 {
	if part != nil {
		return part.max
	}
	return all.max
}

// shareOf returns the share that the request of ctx takes its room from
// besides the budget: the one of the routes with extended limits, or nil.
func (s *Server) shareOf(ctx context.Context) *bodyBudget {
	if routeOptionsOf(ctx).limits.extended {
		return s.extendedBodies
	}
	return nil
}

// planEndpointBodies checks the limits of every endpoint of the manifest
// against the body budget, and makes the share of the routes with extended
// limits. The memory plan is not changed: a limit that the budget does not
// cover is an error.
func (s *Server) planEndpointBodies(m *model.Manifest) error {
	extended := false
	for i := range m.Endpoints {
		l, err := s.resolveLimits(&m.Endpoints[i])
		if err != nil {
			return err
		}
		extended = extended || l.extended
	}
	if !extended {
		return nil
	}
	id, bytes, raised := s.largestBodyLimit(m)
	budget := s.mem.body
	if budget == 0 {
		// No budget, nothing to share: what such a server can be made to hold
		// is its connections times the body limit, whatever the deadlines.
		// A raised limit never runs like that.
		if raised {
			return fmt.Errorf("dovela: endpoint %s takes bodies of up to %d bytes (//dovela:maxbody), more than HTTP_MAX_BODY_BYTES (%d): that needs a body budget; set HTTP_BODY_MEMORY to %d or more, or MEMORY_LIMIT", id, bytes, s.settings.maxBodyBytes, 2*bytes)
		}
		return nil
	}
	if budget < 2*bytes {
		automatic := ""
		if s.settings.memory.bodyMemory == 0 && budget == s.mem.limit/memBodyShare {
			automatic = " (an eighth of the memory limit)"
		}
		unbound := ""
		if ep, ok := m.Endpoint(id); ok && !model.ShapeOf(ep).HasBody {
			unbound = " (the body of a request with an Idempotency-Key is read)"
		}
		return fmt.Errorf("dovela: endpoint %s holds bodies of up to %d bytes%s: the body budget must be at least twice that (%d) and is %d%s; raise HTTP_BODY_MEMORY or MEMORY_LIMIT, or lower the limits of the endpoint", id, bytes, unbound, 2*bytes, budget, automatic)
	}
	s.extendedBodies = newBodyBudget(budget / 2)
	return nil
}

// largestBodyLimit returns the largest body that an endpoint with extended
// limits holds in memory, and the endpoint: its body limit, or
// HTTP_MAX_BODY_BYTES when it declares none and its body is read (readsBody);
// 0 when the body of no such endpoint is read. raised reports that some
// endpoint declares more than HTTP_MAX_BODY_BYTES.
func (s *Server) largestBodyLimit(m *model.Manifest) (id string, bytes int64, raised bool) {
	for i := range m.Endpoints {
		ep := &m.Endpoints[i]
		l, err := s.resolveLimits(ep)
		if err != nil || !l.extended || !s.readsBody(ep) {
			continue
		}
		raised = raised || l.body > s.settings.maxBodyBytes
		n := l.body
		if n == 0 {
			n = s.settings.maxBodyBytes
		}
		if n > bytes {
			id, bytes = ep.ID, n
		}
	}
	return id, bytes, raised
}

// readsBody reports whether the server reads the body of a request to ep
// into memory: for the handler, when the endpoint binds a body, or for the
// idempotency check, which reads the body of every POST and PATCH that
// carries an Idempotency-Key, bound or not (idempotentHandle).
func (s *Server) readsBody(ep *model.Endpoint) bool {
	if model.ShapeOf(ep).HasBody {
		return true
	}
	return s.settings.idempotency != nil && (ep.Method == http.MethodPost || ep.Method == http.MethodPatch) &&
		!ep.NoIdempotency && !ep.Stream
}

// Left is the most bytes that the body can still hand over (membody.Bounded).
func (g *bodyGuard) Left() int64 { return g.limit - g.read }

// Grow takes room in the budget for a buffer of n bytes that the body is
// about to be read into (membody.Bounded), on a route with extended limits:
// there the budget counts the buffer before it exists. On every other route
// the budget counts the bytes read, as it always did.
//
// What Read checks before it reads is checked here first, in the same order:
// a body that announces more than its limit is refused before any room is
// taken or waited for, as on every other route, and that is no refusal for
// memory.
func (g *bodyGuard) Grow(n int64) error {
	if g.share == nil {
		return nil
	}
	if g.err != nil {
		return g.err
	}
	if g.srv.underPressure() {
		return g.overloaded()
	}
	if g.read == 0 && g.announced > g.limit {
		return g.fail(&http.MaxBytesError{Limit: g.limit})
	}
	if err := g.reserve(n); err != nil {
		return g.refuse(err)
	}
	return nil
}
