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

// memCoverPart: the memory that the raised values add on all the connections
// of the cap must fit in one part in memCoverPart of the memory limit.
const memCoverPart = 4

// countsHTTP2 reports whether the memory plan counts the server as one that
// speaks HTTP/2: the server of ListenAndServe does (TLS files or withH2C), or
// HTTP_H2_MAX_CONCURRENT_STREAMS is raised, which only a server that speaks
// HTTP/2 has a reason to set, whatever listens. A raised header size alone
// on a server without TLS files and without withH2C is counted as HTTP/1.1:
// it needs a cap on connections, and with one a TLS listener that the
// application gives to Serve does not reach HTTP/2, because net/http does
// not see the TLS connection behind the one that counts toward the cap
// (TestCapKeepsListenerOfTheApplicationOnHTTP1 pins it).
func (s *settings) countsHTTP2() bool {
	return s.servesHTTP2() || s.h2Streams > defaultH2Streams
}

// connExtra is what the memory plan counts for one connection when
// HTTP_MAX_HEADER_BYTES or HTTP_H2_MAX_CONCURRENT_STREAMS is raised; 0 with
// neither over its default.
//
// Over HTTP/1.1 a connection reads one request at a time: the part of its
// headers over the default, twice (the text being read and its parsed copy).
//
// Over HTTP/2 (h2) a connection holds the headers of every request it runs
// at once, and net/http has parsed them before any code of the application
// sees the request: nothing can refuse them earlier. With a raised value the
// plan counts all of them, the streams times the header size, twice: parsed
// headers take up to three times their size when they are many and small,
// and each request holds a few KiB more.
func (s *settings) connExtra(h2 bool) int64 {
	h := int64(s.maxHeaderBytes)
	switch {
	case h2 && (h > defaultMaxHeaderBytes || s.h2Streams > defaultH2Streams):
		return 2 * int64(s.h2Streams) * h
	case h > defaultMaxHeaderBytes:
		return 2 * (h - defaultMaxHeaderBytes)
	}
	return 0
}

// connShare is the part of the memory limit that planMemory gives one
// connection: 2 MiB, more with a raised header size, and on a server that
// speaks HTTP/2 enough for the headers of all the connections (connExtra) to
// fit in a quarter of the limit.
func (s *settings) connShare() int64 {
	share := memPerConnection + s.connExtra(false)
	if s.countsHTTP2() {
		share = max(share, memCoverPart*s.connExtra(true))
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
	if s.h2Streams > defaultH2Streams {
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
	if err := s.connCover(); err != nil {
		return err
	}
	if err := s.streamCover(); err != nil {
		return err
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

// connCover is the part of checkMemoryCover about connections.
func (s *Server) connCover() error {
	st := &s.settings
	h2 := st.countsHTTP2()
	extra := st.connExtra(h2)
	if extra == 0 {
		return nil
	}
	raised, plural := st.raisedConnSettings()
	// "needs", "takes" and "adds" of one setting, or of two.
	verb := func(v string) string {
		if plural {
			return v
		}
		return v + "s"
	}
	share := st.connShare()
	floor := int64(memMinConnections) * share
	limit, part := s.mem.limit, s.mem.limit/memCoverPart
	// streams is the largest HTTP_H2_MAX_CONCURRENT_STREAMS that conns
	// connections can have; 0 when lowering it is no way out.
	streams := func(conns int64) int64 {
		n := part / conns / (2 * int64(st.maxHeaderBytes))
		if st.maxHeaderBytes <= defaultMaxHeaderBytes {
			n = max(n, defaultH2Streams) // at the default nothing is counted
		}
		if n >= int64(st.h2Streams) || limit/(memPerConnection+st.connExtra(false)) < memMinConnections {
			return 0
		}
		return n
	}
	// ways joins what can be set: fewer streams, fewer connections, more memory.
	ways := func(conns, streams, limit int64) string {
		var w []string
		if streams > 0 {
			w = append(w, fmt.Sprintf("lower HTTP_H2_MAX_CONCURRENT_STREAMS to %d or less", streams))
		}
		if conns > 0 {
			w = append(w, fmt.Sprintf("set HTTP_MAX_CONNECTIONS to %d or less", conns))
		}
		return strings.Join(append(w, fmt.Sprintf("raise the limit to %d or more (MEMORY_LIMIT or the container)", limit)), ", or ")
	}
	const overHTTP2 = "over HTTP/2 a connection holds the headers of %d requests at once, which the memory plan counts as %d bytes (HTTP_H2_MAX_CONCURRENT_STREAMS × HTTP_MAX_HEADER_BYTES, twice)"
	auto := st.maxConnections == 0
	switch {
	case s.mem.conns == 0 && !st.memory.guard:
		return fmt.Errorf("dovela: %s %s a cap on connections: set HTTP_MAX_CONNECTIONS (MEMORY_GUARD is off, so no cap comes from a memory limit)", raised, verb("need"))
	case s.mem.conns == 0:
		return fmt.Errorf("dovela: %s %s a cap on connections: set HTTP_MAX_CONNECTIONS, or MEMORY_LIMIT (%d or more), or run with a container memory limit of that size", raised, verb("need"), floor)
	case auto && h2 && part/extra < memMinConnections:
		return fmt.Errorf("dovela: %s: "+overHTTP2+", and a quarter of the memory limit (%d) covers fewer than the %d connections that the automatic cap never goes under: %s",
			raised, st.h2Streams, extra, limit, memMinConnections, ways(part/extra, streams(memMinConnections), floor))
	case auto && limit/share < memMinConnections:
		return fmt.Errorf("dovela: %s %s %d bytes of the memory limit for each connection, and the limit (%d) covers fewer than the %d connections that the automatic cap never goes under: raise the limit to %d or more (MEMORY_LIMIT or the container), or set HTTP_MAX_CONNECTIONS to %d or less",
			raised, verb("take"), share, limit, memMinConnections, floor, max(1, part/extra))
	case !auto && limit > 0 && int64(st.maxConnections)*extra > part && h2:
		return fmt.Errorf("dovela: %s: "+overHTTP2+", and the %d connections of HTTP_MAX_CONNECTIONS take more than a quarter of the memory limit (%d): %s",
			raised, st.h2Streams, extra, st.maxConnections, limit, ways(part/extra, streams(int64(st.maxConnections)), memCoverPart*int64(st.maxConnections)*extra))
	case !auto && limit > 0 && int64(st.maxConnections)*extra > part:
		return fmt.Errorf("dovela: %s %s %d bytes to each of the %d connections of HTTP_MAX_CONNECTIONS, more than a quarter of the memory limit (%d): set HTTP_MAX_CONNECTIONS to %d or less, or raise the limit to %d or more (MEMORY_LIMIT or the container)",
			raised, verb("add"), extra, st.maxConnections, limit, max(1, part/extra), memCoverPart*int64(st.maxConnections)*extra)
	}
	return nil
}
