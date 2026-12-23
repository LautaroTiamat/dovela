// Package fault defines transport-agnostic application errors.
//
// Domain and application code declare their errors as package-level variables:
//
//	var ErrBookNotFound = fault.NotFound("book_not_found", "The book does not exist.")
//
// Dovela discovers these variables at build time, documents them (OpenAPI, docs
// UI, flow diagrams) and, at run time, maps their Kind to a transport status
// (for HTTP: 404 for KindNotFound, 409 for KindConflict, and so on).
//
// The package depends only on the standard library (and on a small internal
// package of Dovela that has no dependencies), so importing it from the
// innermost layer of a hexagonal architecture does not couple the domain to
// HTTP or to Dovela's runtime.
package fault

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/faultinfo"
)

func init() {
	faultinfo.DroppedExtensions = func(err error) []string {
		if e, ok := err.(*Error); ok {
			return append([]string(nil), e.dropped...)
		}
		return nil
	}
}

// Kind classifies an error by what the caller can do about it. The set of kinds
// is closed: new kinds may be added in minor versions, existing ones never change
// meaning.
type Kind uint8

// Error kinds. The comment of each kind names its HTTP mapping.
const (
	KindInternal             Kind = iota // An unexpected failure (500).
	KindInvalid                          // The input is malformed or fails validation (400).
	KindUnauthenticated                  // Credentials are missing or wrong (401).
	KindForbidden                        // The caller may not perform the operation (403).
	KindNotFound                         // The addressed resource does not exist (404).
	KindConflict                         // The operation conflicts with the current state (409).
	KindTooLarge                         // The request payload is too large (413).
	KindUnprocessable                    // The input is well formed but breaks a business rule (422).
	KindRateLimited                      // The caller sent too many requests (429).
	KindUnavailable                      // A dependency is temporarily unavailable (503).
	KindPreconditionFailed               // A condition of the request (If-Match) does not hold (412).
	KindPreconditionRequired             // The request must be conditional and is not (428).
	KindNotImplemented                   // The operation is not offered by this deployment (501).
)

var kindNames = [...]string{
	KindInternal:        "internal",
	KindInvalid:         "invalid",
	KindUnauthenticated: "unauthenticated",
	KindForbidden:       "forbidden",
	KindNotFound:        "not_found",
	KindConflict:        "conflict",
	KindTooLarge:        "too_large",
	KindUnprocessable:   "unprocessable",
	KindRateLimited:     "rate_limited",
	KindUnavailable:     "unavailable",

	KindPreconditionFailed:   "precondition_failed",
	KindPreconditionRequired: "precondition_required",
	KindNotImplemented:       "not_implemented",
}

// String returns the stable snake_case name of the kind ("not_found").
func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return "internal"
}

// ParseKind returns the kind with the given String name.
func ParseKind(name string) (Kind, bool) {
	for k, n := range kindNames {
		if n == name {
			return Kind(k), true
		}
	}
	return KindInternal, false
}

// FieldError describes a problem with one input field.
type FieldError struct {
	// Field is the path of the field as the client sent it ("items[2].quantity").
	Field string `json:"field"`
	// Rule is the name of the rule that failed ("required", "max"), if any.
	Rule string `json:"rule,omitempty"`
	// Message explains the problem to a human.
	Message string `json:"message"`
}

// Error is an application error with a stable machine-readable code.
//
// Errors are immutable: WithDetail, WithField, WithExtension and Wrap return
// copies, and errors.Is matches a copy against the variable it was derived
// from (by code).
type Error struct {
	kind    Kind
	code    string
	message string
	detail  string
	fields  []FieldError
	cause   error
	retry   time.Duration
	ext     []extension
	// dropped names the extensions that WithExtension left out, for the
	// debug log of the runtime (see package faultinfo).
	dropped []string
}

// extension is one extension member set with WithExtension.
type extension struct{ name, value string }

// Limits of the extension members of an error.
const (
	maxExtensions         = 16
	maxExtensionName      = 60
	maxExtensionValueSize = 256
)

// New returns an error of the given kind. Code must be a stable snake_case
// identifier ("book_not_found"); message is a human-readable sentence.
func New(kind Kind, code, message string) *Error {
	return &Error{kind: kind, code: code, message: message}
}

// Invalid returns a KindInvalid error.
func Invalid(code, message string) *Error { return New(KindInvalid, code, message) }

// Unauthenticated returns a KindUnauthenticated error.
func Unauthenticated(code, message string) *Error { return New(KindUnauthenticated, code, message) }

// Forbidden returns a KindForbidden error.
func Forbidden(code, message string) *Error { return New(KindForbidden, code, message) }

// NotFound returns a KindNotFound error.
func NotFound(code, message string) *Error { return New(KindNotFound, code, message) }

// Conflict returns a KindConflict error.
func Conflict(code, message string) *Error { return New(KindConflict, code, message) }

// TooLarge returns a KindTooLarge error.
func TooLarge(code, message string) *Error { return New(KindTooLarge, code, message) }

// Unprocessable returns a KindUnprocessable error.
func Unprocessable(code, message string) *Error { return New(KindUnprocessable, code, message) }

// RateLimited returns a KindRateLimited error.
func RateLimited(code, message string) *Error { return New(KindRateLimited, code, message) }

// Unavailable returns a KindUnavailable error.
func Unavailable(code, message string) *Error { return New(KindUnavailable, code, message) }

// PreconditionFailed returns a KindPreconditionFailed error, for a request
// whose condition no longer holds: an If-Match that names an outdated version.
func PreconditionFailed(code, message string) *Error {
	return New(KindPreconditionFailed, code, message)
}

// PreconditionRequired returns a KindPreconditionRequired error, for a write
// that must name the version it read (If-Match) and does not.
func PreconditionRequired(code, message string) *Error {
	return New(KindPreconditionRequired, code, message)
}

// NotImplemented returns a KindNotImplemented error, for an operation that
// this deployment does not offer at all, whoever calls it: a feature turned
// off, or one whose tables the database lacks. Clients should not retry it.
// For a dependency that is down for now, use Unavailable.
func NotImplemented(code, message string) *Error { return New(KindNotImplemented, code, message) }

// Internal returns a KindInternal error.
func Internal(code, message string) *Error { return New(KindInternal, code, message) }

// Kind returns the kind of the error.
func (e *Error) Kind() Kind { return e.kind }

// Code returns the stable machine-readable code.
func (e *Error) Code() string { return e.code }

// Message returns the human-readable message.
func (e *Error) Message() string { return e.message }

// Detail returns the occurrence-specific detail set with WithDetail.
func (e *Error) Detail() string { return e.detail }

// Fields returns a copy of the field errors set with WithField.
func (e *Error) Fields() []FieldError { return append([]FieldError(nil), e.fields...) }

// Error implements the error interface: "code: message (detail): cause".
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(e.code)
	b.WriteString(": ")
	b.WriteString(e.message)
	if e.detail != "" {
		b.WriteString(" (")
		b.WriteString(e.detail)
		b.WriteString(")")
	}
	if e.cause != nil {
		b.WriteString(": ")
		b.WriteString(e.cause.Error())
	}
	return b.String()
}

// Unwrap returns the cause set with Wrap.
func (e *Error) Unwrap() error { return e.cause }

// Is reports whether target is a *Error with the same code, so that a copy made
// with WithDetail, WithField or Wrap still matches the original variable.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.code == e.code
}

func (e *Error) clone() *Error {
	c := *e
	c.fields = append([]FieldError(nil), e.fields...)
	c.ext = append([]extension(nil), e.ext...)
	c.dropped = append([]string(nil), e.dropped...)
	return &c
}

// WithDetail returns a copy carrying an occurrence-specific detail
// ("book 42"). Details are shown to clients: never put secrets in them.
func (e *Error) WithDetail(detail string) *Error {
	c := e.clone()
	c.detail = detail
	return c
}

// WithField returns a copy with one more field error.
func (e *Error) WithField(field, message string) *Error {
	c := e.clone()
	c.fields = append(c.fields, FieldError{Field: field, Message: message})
	return c
}

// WithFieldErrors returns a copy with the given field errors appended.
func (e *Error) WithFieldErrors(fields ...FieldError) *Error {
	c := e.clone()
	c.fields = append(c.fields, fields...)
	return c
}

// Wrap returns a copy whose cause is err. The cause is logged, never sent to
// clients.
func (e *Error) Wrap(err error) *Error {
	c := e.clone()
	c.cause = err
	return c
}

// WithRetryAfter returns a copy that tells clients when to try again: the
// response carries a Retry-After header with d rounded up to whole seconds.
// It suits KindUnavailable and KindRateLimited errors; d <= 0 removes it.
func (e *Error) WithRetryAfter(d time.Duration) *Error {
	c := e.clone()
	c.retry = max(d, 0)
	return c
}

// WithExtension returns a copy with one more extension member (RFC 9457): a
// value that clients read by name from the "extensions" object of the problem
// document, such as the code of a legacy system ("legacy_code": "204").
// Setting a name again replaces its value. Extensions are shown to clients:
// never put secrets, err.Error() or the text of a driver in them.
//
// The name must be snake_case (a lower-case letter, then lower-case letters,
// digits and '_'), at most 60 bytes; the value valid UTF-8 of at most 256
// bytes; and an error holds at most 16 extensions. A name or value that breaks
// these rules, and a 17th name, are left out: the copy has the extensions of
// e, and the runtime logs the names it left out at DEBUG level. The analyzer
// reports constant names and values that break the rules (DOV405).
func (e *Error) WithExtension(name, value string) *Error {
	c := e.clone()
	if !validExtensionName(name) || len(value) > maxExtensionValueSize || !utf8.ValidString(value) {
		c.drop(name)
		return c
	}
	for i := range c.ext {
		if c.ext[i].name == name {
			c.ext[i].value = value
			c.kept(name)
			return c
		}
	}
	if len(c.ext) == maxExtensions {
		c.drop(name)
		return c
	}
	c.ext = append(c.ext, extension{name, value})
	c.kept(name)
	return c
}

// kept forgets that the extension name was left out before: a later valid
// value of the same name is sent, so the debug log must not list it.
func (e *Error) kept(name string) {
	if len(e.dropped) == 0 {
		return
	}
	e.dropped = slices.DeleteFunc(e.dropped, func(n string) bool { return n == name })
	if len(e.dropped) == 0 {
		e.dropped = nil
	}
}

// drop records that the extension name was left out, up to maxExtensions
// names.
func (e *Error) drop(name string) {
	if len(e.dropped) < maxExtensions {
		e.dropped = append(e.dropped, name)
	}
}

// Extensions returns a copy of the extension members set with WithExtension,
// by name, or nil when there are none.
func (e *Error) Extensions() map[string]string {
	if len(e.ext) == 0 {
		return nil
	}
	m := make(map[string]string, len(e.ext))
	for _, x := range e.ext {
		m[x.name] = x.value
	}
	return m
}

// validExtensionName reports whether s is a snake_case name of at most
// maxExtensionName bytes.
func validExtensionName(s string) bool {
	if s == "" || len(s) > maxExtensionName || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// RetryAfter returns the delay set with WithRetryAfter, or 0.
func (e *Error) RetryAfter() time.Duration { return e.retry }

// As returns the first *Error in err's chain.
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// KindOf returns the kind of the first *Error in err's chain, or KindInternal.
func KindOf(err error) Kind {
	if e, ok := As(err); ok {
		return e.kind
	}
	return KindInternal
}

// CodeOf returns the code of the first *Error in err's chain, or "".
func CodeOf(err error) string {
	if e, ok := As(err); ok {
		return e.code
	}
	return ""
}
