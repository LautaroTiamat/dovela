package dovela

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

// Principal is the authenticated caller of a request. Handlers read it with
// PrincipalFrom and pass what the use case needs (a user ID, a tenant) as
// plain values: services do not depend on how callers authenticate.
type Principal struct {
	// Scheme is how the caller authenticated: "apikey", "bearer", or
	// "simulation" for a docs simulation (which skips authentication).
	Scheme string
	// Subject identifies the caller: the subject of the token, "apikey:N"
	// for the Nth key of API_KEYS (from 1), or "apikey:<name>" for a key
	// of API_KEYS_NAMED; neither reveals the key.
	Subject string
	// Scopes are the scopes the token grants. The keys of API_KEYS have
	// none: such a key is a trusted service credential and is not checked
	// against //dovela:scope. A named key has the scopes it was given, and
	// is checked against them when it has any. A simulation has the scopes
	// of its endpoint. Do not modify them.
	Scopes []string
	// Claims are the verified claims of the token, for checks of your own
	// (a tenant, a role). Nil for API keys. Do not modify them.
	Claims map[string]any
}

// HasScope reports whether p was granted scope.
func (p Principal) HasScope(scope string) bool { return slices.Contains(p.Scopes, scope) }

type principalKey struct{}

// PrincipalFrom returns the authenticated caller of the request of ctx. ok is
// false on endpoints with //dovela:security none.
func PrincipalFrom(ctx context.Context) (p Principal, ok bool) {
	pp, _ := ctx.Value(principalKey{}).(*Principal)
	if pp == nil {
		return Principal{}, false
	}
	return *pp, true
}

// ContextWithPrincipal returns a copy of ctx carrying p, as Dovela does for
// authenticated requests. Use it to test handlers that call PrincipalFrom.
func ContextWithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, &p)
}

// TokenVerifier verifies a bearer token and returns its caller, with the
// scopes the token grants. Dovela checks the scopes an endpoint requires.
//
// Return a *fault.Error of another kind than unauthenticated to choose the
// response, such as fault.Unavailable when the keys of the issuer cannot be
// fetched; any other error is answered 401 invalid_token. The text of the
// error goes to the access log (auth_error), never to the client, so it must
// not contain the token.
//
// contrib/oidcdovela provides one for any OpenID Connect provider.
type TokenVerifier func(ctx context.Context, token string) (Principal, error)

// WithBearer sets the verifier of the bearer tokens of endpoints with
// //dovela:security bearer (or apikey bearer).
func WithBearer(v TokenVerifier) Option {
	return func(s *settings) {
		if v == nil {
			s.errs = append(s.errs, errors.New("dovela: WithBearer requires a verifier"))
			return
		}
		s.bearer = v
	}
}

// maxTokenBytes bounds the bearer tokens handed to the verifier.
const maxTokenBytes = 8 << 10

// Errors of bearer authentication.
var (
	errInvalidToken      = fault.Unauthenticated("invalid_token", "The access token is missing, invalid or expired.")
	errInsufficientScope = fault.Forbidden("insufficient_scope", "The access token does not grant the scopes this operation requires.")
	// ErrAuthUnavailable is what a TokenVerifier returns when it cannot
	// verify tokens for now (the issuer's keys cannot be fetched): 503
	// auth_unavailable.
	ErrAuthUnavailable = fault.Unavailable("auth_unavailable", "The access token cannot be verified right now. Retry in a few seconds.").WithRetryAfter(5 * time.Second)
)

// routeAuth is the authentication of one route, resolved when the server is
// built.
type routeAuth struct {
	key       bool   // accepts API keys
	bearer    bool   // accepts bearer tokens (and a verifier is configured)
	keyHeader string // canonical API key header
	keyName   string // the API key header as configured
	scopes    []string
	// anyScopes are scopes of which the caller must also hold at least one
	// (Route.AnyScopes). Empty: no such requirement.
	anyScopes []string
}

func (a *routeAuth) secured() bool { return a.key || a.bearer }

// maxAnyScopes bounds Route.AnyScopes, as the analyzer bounds
// //dovela:anyscope.
const maxAnyScopes = 16

// grantsAny reports whether p meets the any-of requirement of the route: the
// route has none, or p holds one of the alternatives.
func (a *routeAuth) grantsAny(p Principal) bool {
	if len(a.anyScopes) == 0 {
		return true
	}
	return slices.ContainsFunc(a.anyScopes, p.HasScope)
}

// missingAny is the reason, for the access log, of a caller that holds none
// of the alternatives.
func (a *routeAuth) missingAny() string {
	return truncateReason("missing one of the scopes " + strings.Join(a.anyScopes, " "))
}

// resolveAuth checks that a route's schemes can be served by the configured
// credentials and returns its authentication.
func (s *Server) resolveAuth(r Route, header string) (*routeAuth, error) {
	sec := r.Security
	if sec == "" {
		sec = model.SecurityNone
	}
	canon, ok := model.ParseSecurity(sec)
	if !ok {
		return nil, errors.New("dovela: route " + r.ID + ": invalid security " + strconv.Quote(r.Security))
	}
	wantKey := model.HasScheme(canon, model.SecurityAPIKey)
	wantBearer := model.HasScheme(canon, model.SecurityBearer)
	haveKey, haveBearer := len(s.keyring.Load().keys) > 0, s.settings.bearer != nil
	a := &routeAuth{
		keyHeader: http.CanonicalHeaderKey(header), keyName: header,
		scopes: slices.Clone(r.Scopes), anyScopes: slices.Clone(r.AnyScopes),
	}
	switch {
	case wantKey && wantBearer:
		if !haveKey && !haveBearer {
			return nil, errors.New("dovela: some endpoints require an API key or a bearer token but neither is configured; set API_KEYS or use dovela.WithBearer")
		}
		a.key, a.bearer = haveKey, haveBearer
	case wantKey:
		if !haveKey {
			return nil, errors.New("dovela: some endpoints require an API key but none is configured; set API_KEYS")
		}
		a.key = true
	case wantBearer:
		if !haveBearer {
			return nil, errors.New("dovela: some endpoints require a bearer token but no verifier is configured; use dovela.WithBearer (contrib/oidcdovela provides one)")
		}
		a.bearer = true
	}
	if len(a.scopes) > 0 || len(a.anyScopes) > 0 {
		if !wantKey && !wantBearer {
			return nil, errors.New("dovela: route " + r.ID + ": scopes need apikey or bearer security")
		}
		s.scopedRoutes = true
	}
	// The generator checks the alternatives; a route built by hand gets the
	// same checks, since the challenge of a 403 quotes one of them.
	if len(a.anyScopes) > maxAnyScopes {
		return nil, errors.New("dovela: route " + r.ID + ": AnyScopes lists " + strconv.Itoa(len(a.anyScopes)) + " scopes; the limit is " + strconv.Itoa(maxAnyScopes))
	}
	for _, sc := range a.anyScopes {
		if !model.ValidScope(sc) {
			return nil, errors.New("dovela: route " + r.ID + ": invalid scope " + strconv.Quote(sc) + " in AnyScopes")
		}
	}
	return a, nil
}

// authenticate checks the credentials of req for route a. A bearer token
// wins over an API key when both are accepted and sent.
func (s *Server) authenticate(req *http.Request, a *routeAuth, ri *requestInfo) (Principal, error) {
	if sim.IsSimulation(req.Context()) {
		// Simulations skip authentication (a docs session and its CSRF
		// token stand for it) and run with the scopes the endpoint requires.
		scopes := slices.Clone(a.scopes)
		if len(a.anyScopes) > 0 {
			// The first alternative only, the one that the challenge names:
			// the alternatives are often levels, and a simulation must not
			// run as the most privileged one by default.
			scopes = append(scopes, a.anyScopes[0])
		}
		return Principal{Scheme: "simulation", Subject: "simulation", Scopes: scopes}, nil
	}
	if a.bearer {
		if tok, ok := bearerToken(req.Header); ok {
			return s.verifyToken(req.Context(), tok, a, ri)
		}
	}
	if a.key {
		if k := firstHeader(req.Header, a.keyHeader); k != "" || !a.bearer {
			return s.checkKey(k, a, ri)
		}
	}
	return Principal{}, errInvalidToken
}

func (s *Server) verifyToken(ctx context.Context, tok string, a *routeAuth, ri *requestInfo) (Principal, error) {
	reject := func(reason string) (Principal, error) {
		if ri != nil {
			ri.tokenSent, ri.authErr = true, truncateReason(reason)
		}
		return Principal{}, errInvalidToken
	}
	if tok == "" {
		return reject("empty bearer token")
	}
	if len(tok) > maxTokenBytes {
		return reject("bearer token larger than 8 KiB")
	}
	if !token68(tok) {
		return reject("malformed bearer token")
	}
	// The handler timeout starts after authentication, so the verifier gets
	// a deadline of its own: a hung verifier must not hold the request until
	// the write timeout.
	vctx, cancel := context.WithTimeout(ctx, s.settings.timeouts.Handler)
	p, err := s.settings.bearer(vctx, tok)
	expired := vctx.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil && expired {
		if ri != nil {
			ri.authErr = "the token verifier did not answer in time"
		}
		return Principal{}, ErrAuthUnavailable
	}
	if err != nil {
		if fe, ok := fault.As(err); ok && fe.Kind() != fault.KindUnauthenticated {
			if ri != nil {
				ri.authErr = truncateReason(err.Error())
			}
			return Principal{}, err
		}
		return reject(err.Error())
	}
	p.Scheme = model.SecurityBearer
	for _, sc := range a.scopes {
		if !p.HasScope(sc) {
			if ri != nil {
				ri.authErr = "missing scope " + sc
				ri.scheme, ri.subject = p.Scheme, p.Subject
			}
			return Principal{}, errInsufficientScope
		}
	}
	if !a.grantsAny(p) {
		if ri != nil {
			ri.authErr = a.missingAny()
			ri.scheme, ri.subject = p.Scheme, p.Subject
		}
		return Principal{}, errInsufficientScope
	}
	return p, nil
}

// challenge sets the WWW-Authenticate headers of an authentication failure
// (RFC 9110 §11.6.1, RFC 6750 §3).
func challenge(h http.Header, a *routeAuth, err error, ri *requestInfo) {
	switch {
	case errors.Is(err, errInsufficientScope):
		// RFC 6750 defines the challenge for bearer tokens only; a named
		// API key without the scopes gets the 403 alone.
		if a.bearer {
			// A set that is enough: every scope of the route and, when it
			// asks for one of several, the first of them.
			scope := strings.Join(a.scopes, " ")
			if len(a.anyScopes) > 0 {
				if scope != "" {
					scope += " "
				}
				scope += a.anyScopes[0]
			}
			h.Add("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+scope+`"`)
		}
	case errors.Is(err, errUnauthenticated), errors.Is(err, errInvalidToken):
		if a.key {
			h.Add("WWW-Authenticate", `ApiKey header="`+a.keyName+`"`)
		}
		if a.bearer {
			if ri != nil && ri.tokenSent {
				h.Add("WWW-Authenticate", `Bearer error="invalid_token"`)
			} else {
				h.Add("WWW-Authenticate", `Bearer`)
			}
		}
	}
}

// bearerToken returns the token of an Authorization: Bearer header. ok is
// false when the request carries no such header.
func bearerToken(h http.Header) (string, bool) {
	v := firstHeader(h, "Authorization")
	const prefix = "bearer"
	if len(v) < len(prefix) || !strings.EqualFold(v[:len(prefix)], prefix) {
		return "", false
	}
	rest := v[len(prefix):]
	if rest == "" {
		return "", true
	}
	if rest[0] != ' ' {
		return "", false // another scheme, such as "Bearerx"
	}
	return strings.TrimLeft(rest, " "), true
}

// token68 reports whether t has the syntax of RFC 9110 token68, which covers
// JWTs and opaque tokens.
func token68(t string) bool {
	i := 0
	for i < len(t) {
		c := t[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' || c == '+' || c == '/') {
			break
		}
		i++
	}
	if i == 0 {
		return false
	}
	for i < len(t) && t[i] == '=' {
		i++
	}
	return i == len(t)
}

func truncateReason(s string) string {
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}

// checkKey authenticates an API key: one of the configured keys that has
// not expired nor been revoked and, when it has scopes, grants those of the
// route.
func (s *Server) checkKey(provided string, a *routeAuth, ri *requestInfo) (Principal, error) {
	k, expired := s.matchKey(provided)
	if r := s.revocations; r != nil {
		r.due()
		// Every key was compared first: a revoked key takes as long, and
		// is answered the same, as an unknown one.
		if k != nil && r.revoked(k.name) {
			if ri != nil {
				ri.authErr = "revoked API key " + k.subject
			}
			return Principal{}, errUnauthenticated
		}
	}
	if k == nil {
		if expired != nil && ri != nil {
			ri.authErr = "expired API key " + expired.subject
		}
		return Principal{}, errUnauthenticated
	}
	p := Principal{Scheme: model.SecurityAPIKey, Subject: k.subject, Scopes: k.scopes}
	if k.scopes != nil {
		for _, sc := range a.scopes {
			if !p.HasScope(sc) {
				if ri != nil {
					ri.authErr = "missing scope " + sc
					ri.scheme, ri.subject = p.Scheme, p.Subject
				}
				return Principal{}, errInsufficientScope
			}
		}
		if !a.grantsAny(p) {
			if ri != nil {
				ri.authErr = a.missingAny()
				ri.scheme, ri.subject = p.Scheme, p.Subject
			}
			return Principal{}, errInsufficientScope
		}
	}
	return p, nil
}
