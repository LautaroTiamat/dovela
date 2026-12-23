// Package kinds maps fault kinds to HTTP statuses. The analyzer uses it to
// document responses at build time and the runtime uses it to answer requests,
// so both always agree.
package kinds

import (
	"net/http"

	"github.com/LautaroTiamat/dovela/fault"
)

// Status returns the HTTP status for a fault kind.
func Status(k fault.Kind) int {
	switch k {
	case fault.KindInvalid:
		return http.StatusBadRequest
	case fault.KindUnauthenticated:
		return http.StatusUnauthorized
	case fault.KindForbidden:
		return http.StatusForbidden
	case fault.KindNotFound:
		return http.StatusNotFound
	case fault.KindConflict:
		return http.StatusConflict
	case fault.KindTooLarge:
		return http.StatusRequestEntityTooLarge
	case fault.KindUnprocessable:
		return http.StatusUnprocessableEntity
	case fault.KindRateLimited:
		return http.StatusTooManyRequests
	case fault.KindUnavailable:
		return http.StatusServiceUnavailable
	case fault.KindPreconditionFailed:
		return http.StatusPreconditionFailed
	case fault.KindPreconditionRequired:
		return http.StatusPreconditionRequired
	case fault.KindNotImplemented:
		return http.StatusNotImplemented
	default:
		return http.StatusInternalServerError
	}
}

// StatusByName returns the HTTP status for a kind name ("not_found").
func StatusByName(name string) int {
	k, _ := fault.ParseKind(name)
	return Status(k)
}

// Constructors maps the fault constructor function names to their kind, so the
// analyzer can recognize `fault.NotFound("code", "msg")` declarations.
var Constructors = map[string]fault.Kind{
	"Invalid":              fault.KindInvalid,
	"Unauthenticated":      fault.KindUnauthenticated,
	"Forbidden":            fault.KindForbidden,
	"NotFound":             fault.KindNotFound,
	"Conflict":             fault.KindConflict,
	"TooLarge":             fault.KindTooLarge,
	"Unprocessable":        fault.KindUnprocessable,
	"RateLimited":          fault.KindRateLimited,
	"Unavailable":          fault.KindUnavailable,
	"PreconditionFailed":   fault.KindPreconditionFailed,
	"PreconditionRequired": fault.KindPreconditionRequired,
	"NotImplemented":       fault.KindNotImplemented,
	"Internal":             fault.KindInternal,
}
