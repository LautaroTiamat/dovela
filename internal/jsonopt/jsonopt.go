// Package jsonopt carries the server's JSON decoding options in the request
// context, from the middleware to rt.DecodeJSON.
package jsonopt

import "context"

type caseSensitiveKey struct{}

// WithCaseSensitiveNames returns a context in which rt.DecodeJSON compares
// the names of an object case-sensitively when it looks for duplicates
// (dovela.WithJSONCaseSensitiveNames).
func WithCaseSensitiveNames(ctx context.Context) context.Context {
	return context.WithValue(ctx, caseSensitiveKey{}, true)
}

// CaseSensitiveNames reports whether ctx asks for case-sensitive names.
func CaseSensitiveNames(ctx context.Context) bool {
	v, _ := ctx.Value(caseSensitiveKey{}).(bool)
	return v
}
