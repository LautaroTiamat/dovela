package dovela

import (
	"context"
	"slices"

	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/internal/ui"
)

// simulationPrincipal is the caller of a plain simulation of a route: the
// scheme and subject "simulation", with the scopes that the route requires.
// A simulation that runs as a chosen caller starts from it (simulatedAs).
func simulationPrincipal(a *routeAuth) Principal {
	scopes := slices.Clone(a.scopes)
	if len(a.anyScopes) > 0 {
		// The first alternative only, the one that the challenge names: the
		// alternatives are often levels, and a simulation must not run as
		// the most privileged one by default.
		scopes = append(scopes, a.anyScopes[0])
	}
	return Principal{Scheme: "simulation", Subject: "simulation", Scopes: scopes}
}

// simulatedAs returns p, the caller of a simulation, with the subject,
// claims and scopes that a reader of the docs chose for it
// (DOCS_SIMULATE_AS_ROLES), or p as it is when the reader chose none.
//
// The choice lives in the context of the simulated request: the docs put it
// there after checking the session, the CSRF token, the roles of the reader
// and the bounds of each value, and sim.Identity returns it only inside a
// simulation. No header, query parameter or body of a request to the API
// can set it. The scheme stays "simulation", so code, logs and limits can
// always tell the caller from an authenticated one. Scopes that the reader
// did not choose stay those of p.
func simulatedAs(ctx context.Context, p Principal) Principal {
	as := sim.Identity(ctx)
	if as == nil {
		return p
	}
	p.Subject, p.Claims = as.Subject, as.Claims
	if as.Scopes != nil {
		p.Scopes = slices.Clone(as.Scopes)
	}
	return p
}

// simulateAsWarnings logs, at start-up, what DOCS_SIMULATE_AS_ROLES opens or
// fails to do with the docs configuration d.
func (s *Server) simulateAsWarnings(d *docsConfig) {
	if len(d.SimulateAsRoles) == 0 {
		return
	}
	if d.SignIn == nil {
		s.settings.logger.Warn("dovela: DOCS_SIMULATE_AS_ROLES has no effect without single sign-on: only a reader signed in with it may choose the caller of a simulation, never a session of the access key")
		return
	}
	if slices.Contains(d.SimulateAsRoles, ui.AnyReader) {
		s.settings.logger.Warn("dovela: DOCS_SIMULATE_AS_ROLES is *: every reader who may simulate can read the data of any subject through simulations; list the roles allowed to")
	}
}
