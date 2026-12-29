package analyzer

import (
	"slices"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/respond"
)

// The directives of a handler that describe its API beyond the route:
// //dovela:anyscope, //dovela:deprecation, //dovela:sunset and
// //dovela:produces. A wrong use is DOV142, an error: a release that did not
// know them refused them as unknown directives of a function. Each function
// gets every directive of the handler and takes its own; a directive with an
// error sets nothing.

// maxAnyScopes bounds the alternatives of //dovela:anyscope. The runtime
// checks the same bound on every route (resolveAuth).
const maxAnyScopes = 16

// called returns the directives of ds called name.
func called(ds []directive, name string) []directive {
	var out []directive
	for _, d := range ds {
		if d.name == name {
			out = append(out, d)
		}
	}
	return out
}

// anyScopeDirective reads //dovela:anyscope into ep.AnyScopes: scopes of
// which the caller must be granted at least one, besides every scope of
// //dovela:scope. It runs after the security and the scopes of ep are known.
func (a *analysis) anyScopeDirective(ep *model.Endpoint, ds []directive) {
	found := called(ds, "anyscope")
	if len(found) == 0 {
		return
	}
	if len(found) > 1 {
		// One list for each handler: several lines would read as "one of
		// each", which this release does not offer.
		a.d.errorf(found[1].pos, "DOV142", "list the alternatives on one line: the caller needs one of them", "//dovela:anyscope is declared twice on %s", ep.Handler)
		return
	}
	d := found[0]
	if !model.HasScheme(ep.Security, model.SecurityBearer) && !model.HasScheme(ep.Security, model.SecurityAPIKey) {
		a.d.errorf(d.pos, "DOV142", "scopes are checked on bearer tokens and named API keys: add //dovela:security apikey, bearer or apikey bearer", "%s: //dovela:anyscope on a public endpoint", ep.Handler)
		return
	}
	scopes := strings.Fields(d.args)
	ok := true
	switch {
	case len(scopes) < 2:
		a.d.errorf(d.pos, "DOV142", "with a single scope, use //dovela:scope", "//dovela:anyscope needs at least two scopes")
		return
	case len(scopes) > maxAnyScopes:
		a.d.errorf(d.pos, "DOV142", "require a broader scope, or check the caller in the handler with PrincipalFrom", "//dovela:anyscope lists %d scopes; the limit is %d", len(scopes), maxAnyScopes)
		return
	}
	for i, sc := range scopes {
		switch {
		case !model.ValidScope(sc):
			a.d.errorf(d.pos, "DOV142", "scopes are printable ASCII without spaces, quotes or backslashes", "invalid scope %q in //dovela:anyscope", sc)
			ok = false
		case slices.Contains(scopes[:i], sc):
			a.d.errorf(d.pos, "DOV142", "list each alternative once", "scope %q is listed twice in //dovela:anyscope", sc)
			ok = false
		case slices.Contains(ep.Scopes, sc):
			// Every caller that passes //dovela:scope holds it, so the list
			// of alternatives would restrict nothing.
			a.d.errorf(d.pos, "DOV142", "remove it from one of the two directives", "scope %q is already required by //dovela:scope, so //dovela:anyscope is always met", sc)
			ok = false
		}
	}
	if ok {
		ep.AnyScopes = scopes
	}
}

// dateHint is the hint of a date that cannot be read.
const dateHint = "write a day, as 2027-01-01 (midnight UTC), or an RFC 3339 time with its zone, as 2027-01-01T09:00:00-03:00"

// lifecycleDirectives reads //dovela:deprecation and //dovela:sunset into
// ep.Deprecation and ep.Sunset, as RFC 3339 in UTC. The runtime sends them in
// the Deprecation and Sunset headers. A deprecation date marks the endpoint
// deprecated, as //dovela:deprecated does.
func (a *analysis) lifecycleDirectives(ep *model.Endpoint, ds []directive) {
	date := func(name string) (time.Time, bool) {
		found := called(ds, name)
		if len(found) == 0 {
			return time.Time{}, false
		}
		if len(found) > 1 {
			a.d.errorf(found[1].pos, "DOV142", "declare one date", "//dovela:%s is declared twice on %s", name, ep.Handler)
			return time.Time{}, false
		}
		t, ok := parseDay(found[0].args)
		if !ok {
			a.d.errorf(found[0].pos, "DOV142", dateHint, "invalid date %q in //dovela:%s", found[0].args, name)
		}
		return t, ok
	}
	deprecation, deprecated := date("deprecation")
	sunset, sunsets := date("sunset")
	if deprecated && sunsets && sunset.Before(deprecation) {
		a.d.errorf(called(ds, "sunset")[0].pos, "DOV142", "an endpoint is deprecated first and stops working later (RFC 9745)",
			"the sunset date of %s (%s) is before its deprecation date (%s)", ep.Handler, sunset.Format(time.RFC3339), deprecation.Format(time.RFC3339))
		return
	}
	if deprecated {
		ep.Deprecated, ep.Deprecation = true, deprecation.Format(time.RFC3339)
	}
	if sunsets {
		ep.Sunset = sunset.Format(time.RFC3339)
	}
}

// producesDirective reads //dovela:produces into ep.Produces: the media type
// of the JSON bodies of the success responses, in place of application/json.
// It runs after the output and the replies of the handler are known.
func (a *analysis) producesDirective(r *Route, ds []directive) {
	found := called(ds, "produces")
	if len(found) == 0 {
		return
	}
	ep := r.Endpoint
	d := found[0]
	if len(found) > 1 || len(strings.Fields(d.args)) > 1 {
		if len(found) > 1 {
			d = found[1]
		}
		a.d.errorf(d.pos, "DOV142", "an endpoint answers with one type: Dovela does not negotiate", "//dovela:produces declares more than one media type on %s", ep.Handler)
		return
	}
	if !respond.VendorJSON(d.args) {
		a.d.errorf(d.pos, "DOV142", "declare one JSON type of your own, in lower case and without parameters, as application/vnd.acme.book+json; application/json is the default and application/problem+json is the type of errors", "invalid media type %q in //dovela:produces", d.args)
		return
	}
	// A JSON body: the output of the handler, on the default status or on
	// another one that //dovela:response declares.
	body := ep.Output != nil && !bodiless(ep.Status) ||
		slices.ContainsFunc(r.extra, func(reply model.Reply) bool { return reply.Body != nil })
	if r.File || r.Stream || r.Output == nil || !body {
		a.d.errorf(d.pos, "DOV142", "the directive names the media type of the JSON that the handler returns; for a file use //dovela:file", "//dovela:produces on %s, which does not answer with a JSON body", ep.Handler)
		return
	}
	ep.Produces = d.args
}
