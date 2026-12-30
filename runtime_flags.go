package dovela

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// flagWarnings tells, at start-up, when what dovela.json makes the docs say
// differs from what the settings make the server do: the docs of an API are
// a promise to its clients. Each warning is logged at most once, and none
// holds the value of a setting.
//
// Only what the manifest alone shows is checked. The flags about the
// database and the circuit breakers are not: which integration the
// application uses is not known here, and breakers that are off with their
// errors documented are a valid choice.
func (s *Server) flagWarnings() {
	m := s.manifest
	if m == nil || len(m.Endpoints) == 0 {
		return
	}
	st := &s.settings
	promised, candidates, plain, overloaded := false, false, false, false
	for i := range m.Endpoints {
		ep := &m.Endpoints[i]
		promised = promised || ep.IdempotencyKey
		if (ep.Method == http.MethodPost || ep.Method == http.MethodPatch) && !ep.NoIdempotency && !ep.Stream {
			candidates = true
		}
		if !ep.Stream && len(ep.FileTypes) == 0 {
			plain = true
			overloaded = overloaded || slices.Contains(ep.Errors, ErrOverloaded.Code()) ||
				slices.ContainsFunc(ep.Responses, func(r model.Reply) bool { return slices.Contains(r.Codes, ErrOverloaded.Code()) })
		}
	}
	switch {
	case promised && st.idempotency == nil:
		st.logger.Warn("dovela: the docs promise Idempotency-Key (http.idempotency in dovela.json), but HTTP_IDEMPOTENCY is off: the header is ignored and every retry runs the operation again")
	case !promised && st.idempotency != nil && candidates && generatorAtLeast(m.Generator, 1, 2):
		st.logger.Warn("dovela: HTTP_IDEMPOTENCY is on, but the docs do not show Idempotency-Key: set http.idempotency in dovela.json and regenerate")
	}
	if st.maxInFlight > 0 && plain && !overloaded {
		st.logger.Warn("dovela: HTTP_MAX_IN_FLIGHT is set, but the docs do not list 503 overloaded: set resilience.overload in dovela.json and regenerate")
	}
}

// generatorAtLeast reports whether the generator of a manifest ("dovela
// 1.2.0", "dovela v1.3.0-rc.1") is of version major.minor or later. A text
// that is not a version, such as the one of a development build, is not.
func generatorAtLeast(generator string, major, minor int) bool {
	v, ok := strings.CutPrefix(generator, "dovela ")
	if !ok {
		return false
	}
	parts := strings.SplitN(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".", 3)
	if len(parts) < 2 {
		return false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || maj < 0 || min < 0 {
		return false
	}
	return maj > major || (maj == major && min >= minor)
}
