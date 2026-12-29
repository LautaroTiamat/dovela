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
//
// A generation is also raised when the manifest starts to carry what an
// earlier runtime would ignore without notice. What each generation added:
//
//	1: the first generated code
//	2: cookie inputs (rt.Cookie) and file responses (dovela.ServeFile)
//	3: uploads (dovela.ReadUpload)
//	4: limits of one endpoint in the manifest (//dovela:timeout, //dovela:maxbody, //dovela:ratelimit)
//	4: dovela.Route.AnyScopes (//dovela:anyscope), rt.WriteResponseAs (//dovela:produces), and the deprecation and sunset dates in the manifest (//dovela:deprecation, //dovela:sunset)
const (
	// Generation is the generation of the code this release of Dovela
	// generates. It grows when the generator starts to use runtime API that
	// earlier releases lack.
	Generation = 4
	// MinGeneration is the oldest generated code this runtime runs. Within
	// a major version it grows only when a security fix needs the code
	// regenerated (see docs/COMPATIBILITY.md).
	MinGeneration = 1
)

// EnforceGeneration holds the generation checks of generated code. It has no
// other use.
type EnforceGeneration uint
