package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/textclean"
)

// Limits of the identity a simulation may run as.
const (
	MaxSubject     = 512      // bytes of As.Subject
	MaxScopes      = 50       // entries of As.Scopes
	MaxClaimsBytes = 16 << 10 // As.Claims as compact JSON
)

// As is the caller that a simulation runs as, chosen by a reader of the docs
// who is allowed to: the handler sees it in place of the caller of a plain
// simulation. It lives in the context of the simulated request and nowhere
// else, so a client of the API cannot send one.
type As struct {
	// Subject is the subject of the caller.
	Subject string `json:"subject"`
	// Scopes are the scopes of the caller. Nil keeps the scopes of a plain
	// simulation; an empty list means no scope.
	Scopes []string `json:"scopes,omitempty"`
	// Claims are the claims of the caller, or nil.
	Claims map[string]any `json:"claims,omitempty"`
}

// InputError reports a part of a request of the console that was refused
// before the handler ran: the identity to simulate as, or a cookie field.
// It never holds the value that was refused.
type InputError struct {
	// Reason is one of the Reason constants.
	Reason string
}

func (e *InputError) Error() string { return "dovela: the console request was refused: " + e.Reason }

// Reasons of an InputError.
const (
	ReasonSubject     = "as_subject"   // empty, over MaxSubject, or with characters that do not show
	ReasonScopes      = "as_scopes"    // over MaxScopes, or one that is not a scope
	ReasonClaims      = "as_claims"    // over MaxClaimsBytes
	ReasonAsOnSend    = "as_on_send"   // a real request cannot run as a chosen caller
	ReasonCookieName  = "cookie_name"  // a cookie that the endpoint does not declare
	ReasonCookieValue = "cookie_value" // a value that a cookie cannot hold
	ReasonCookieSize  = "cookie_size"  // too many cookies, or too long
)

// Validate checks the bounds of a. A subject has 1 to MaxSubject bytes of
// valid UTF-8, no space around it and no character that does not show
// (control and format characters, line separators), so that a log line or
// an audit record shows exactly what it holds. Scopes are scope tokens
// (model.ValidScope), at most MaxScopes. Claims take at most MaxClaimsBytes
// as compact JSON.
func (a *As) Validate() error {
	s := a.Subject
	if s == "" || len(s) > MaxSubject || strings.TrimSpace(s) != s || textclean.Clean(s, "", 0) != s {
		return &InputError{Reason: ReasonSubject}
	}
	if len(a.Scopes) > MaxScopes {
		return &InputError{Reason: ReasonScopes}
	}
	for _, sc := range a.Scopes {
		if !model.ValidScope(sc) {
			return &InputError{Reason: ReasonScopes}
		}
	}
	if a.Claims != nil {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		// The encoder adds a line break, which is not part of the object.
		if err := enc.Encode(a.Claims); err != nil || b.Len()-1 > MaxClaimsBytes {
			return &InputError{Reason: ReasonClaims}
		}
	}
	return nil
}

// asKey carries the identity a simulation runs as.
type asKey struct{}

// Identity returns the caller that the simulation of ctx runs as, or nil:
// outside a simulation, and in a simulation whose reader chose none.
func Identity(ctx context.Context) *As {
	if !IsSimulation(ctx) {
		return nil
	}
	a, _ := ctx.Value(asKey{}).(*As)
	return a
}

// HasCaller reports whether ep authenticates its callers: only then its
// handler has a caller, which a simulation can replace with a chosen one.
func HasCaller(ep *model.Endpoint) bool {
	return model.HasScheme(ep.Security, model.SecurityAPIKey) || model.HasScheme(ep.Security, model.SecurityBearer)
}
