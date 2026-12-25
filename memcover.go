package dovela

import (
	"fmt"
	"strings"
)

// Memory cover: a setting that lets a connection or a request hold more
// memory than its default allows is counted by the memory plan (planMemory),
// or New refuses it. Only the part above the default is counted: with every
// value at its default nothing here computes or refuses anything, and the
// plan is the one of the releases that had constants.

// connShare is the part of the memory limit that planMemory gives one
// connection: 2 MiB, and more when the header size or the HTTP/2 streams
// are raised. A raised header size adds the text of the headers being read
// and their parsed copy; each HTTP/2 stream over 100 adds one block of
// headers, on a server that speaks HTTP/2.
func (s *settings) connShare() int64 {
	share := int64(memPerConnection)
	h := int64(s.maxHeaderBytes)
	if h > defaultMaxHeaderBytes {
		share += 2 * (h - defaultMaxHeaderBytes)
	}
	if n := s.h2Streams; n > defaultH2Streams && s.servesHTTP2() {
		share += int64(n-defaultH2Streams) * h
	}
	return share
}

// raisedConnSettings names the settings that raise connShare, with their
// values, for the errors of checkMemoryCover; plural tells whether they are
// two.
func (s *settings) raisedConnSettings() (names string, plural bool) {
	var raised []string
	if s.maxHeaderBytes > defaultMaxHeaderBytes {
		raised = append(raised, fmt.Sprintf("HTTP_MAX_HEADER_BYTES (%d)", s.maxHeaderBytes))
	}
	if s.h2Streams > defaultH2Streams && s.servesHTTP2() {
		raised = append(raised, fmt.Sprintf("HTTP_H2_MAX_CONCURRENT_STREAMS (%d)", s.h2Streams))
	}
	return strings.Join(raised, " and "), len(raised) > 1
}

// checkMemoryCover refuses, in New, the raised values that the plan cannot
// cover. Every connection of the cap can make the process hold its headers
// before any request is checked, so a raised size never runs without a cap
// on connections, and the cap must keep the product within the limit. Each
// error says what to set.
func (s *Server) checkMemoryCover() error {
	st := &s.settings
	share := st.connShare()
	if extra := share - memPerConnection; extra > 0 {
		raised, plural := st.raisedConnSettings()
		// "needs", "takes" and "adds" of one setting, or of two.
		verb := func(v string) string {
			if plural {
				return v
			}
			return v + "s"
		}
		floor := int64(memMinConnections) * share
		switch {
		case s.mem.conns == 0 && !st.memory.guard:
			return fmt.Errorf("dovela: %s %s a cap on connections: set HTTP_MAX_CONNECTIONS (MEMORY_GUARD is off, so no cap comes from a memory limit)", raised, verb("need"))
		case s.mem.conns == 0:
			return fmt.Errorf("dovela: %s %s a cap on connections: set HTTP_MAX_CONNECTIONS, or MEMORY_LIMIT (%d or more), or run with a container memory limit of that size", raised, verb("need"), floor)
		case st.maxConnections == 0 && s.mem.limit/share < memMinConnections:
			return fmt.Errorf("dovela: %s %s %d bytes of the memory limit for each connection, and the limit (%d) covers fewer than the %d connections that the automatic cap never goes under: raise the limit to %d or more (MEMORY_LIMIT or the container), or set HTTP_MAX_CONNECTIONS to %d or less",
				raised, verb("take"), share, s.mem.limit, memMinConnections, floor, max(1, s.mem.limit/4/extra))
		case st.maxConnections > 0 && s.mem.limit > 0 && int64(st.maxConnections)*extra > s.mem.limit/4:
			return fmt.Errorf("dovela: %s %s %d bytes to each of the %d connections of HTTP_MAX_CONNECTIONS, more than a quarter of the memory limit (%d): set HTTP_MAX_CONNECTIONS to %d or less, or raise the limit to %d or more (MEMORY_LIMIT or the container)",
				raised, verb("add"), extra, st.maxConnections, s.mem.limit, max(1, s.mem.limit/4/extra), 4*int64(st.maxConnections)*extra)
		}
	}
	if n := st.idempotencyCap(); st.idempotency != nil && n > maxIdempotentResponseBytes {
		// The copy of a response over 1 MiB takes room in the body budget
		// while the request stores it (idempotencyRecorder).
		switch {
		case s.bodies == nil:
			return fmt.Errorf("dovela: HTTP_IDEMPOTENCY_MAX_BYTES (%d) needs a budget of request bodies, which counts the copy of a response over 1 MiB until it is stored: set HTTP_BODY_MEMORY to %d or more, or MEMORY_LIMIT, or run with a container memory limit", n, 2*n)
		case s.mem.body < 2*n:
			return fmt.Errorf("dovela: HTTP_IDEMPOTENCY_MAX_BYTES (%d) needs a budget of request bodies of twice its size, and the budget is %d: set HTTP_BODY_MEMORY to %d or more, or lower HTTP_IDEMPOTENCY_MAX_BYTES to %d or less", n, s.mem.body, 2*n, s.mem.body/2)
		}
	}
	return nil
}
