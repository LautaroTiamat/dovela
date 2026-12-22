// Package tracehook gives the server what package trace does not export.
package tracehook

import "context"

// EndOpen ends the spans still open in the request of ctx with err, the
// innermost first. Package trace sets it.
var EndOpen func(ctx context.Context, err error)
