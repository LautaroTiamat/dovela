package rt

// Generated code and the runtime must match: code written by a newer release
// of Dovela may call helpers that an older runtime lacks. Every generated
// package states the generation of its code, g, with two constants that the
// compiler checks:
//
//	const (
//		_ = rt.EnforceGeneration(g - rt.MinGeneration)
//		_ = rt.EnforceGeneration(rt.Generation - g)
//	)
//
// When g is outside [MinGeneration, Generation], one of them is negative,
// which the unsigned EnforceGeneration cannot hold. The build then stops on
// that line, next to a comment that says what to do, instead of on a helper
// that does not exist.
const (
	// Generation is the generation of the code this release of Dovela
	// generates. It grows when the generator starts to use runtime API that
	// earlier releases lack.
	Generation = 1
	// MinGeneration is the oldest generated code this runtime runs. Within
	// a major version it grows only when a security fix needs the code
	// regenerated (see docs/COMPATIBILITY.md).
	MinGeneration = 1
)

// EnforceGeneration holds the generation checks of generated code. It has no
// other use.
type EnforceGeneration uint
