package dovela

import (
	"context"
	"fmt"
	"hash/maphash"
	"net/http"
	"sync"

	"github.com/LautaroTiamat/dovela/internal/clientkey"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

// Limits per client. A client is the authenticated caller, or the client
// address when the request is not authenticated.

// clientKey is the key under which the limits by address count the client
// at ip: the address for IPv4, and its block of HTTP_RATE_LIMIT_IPV6_PREFIX
// bits (/64 by default) for IPv6. The scope of the idempotency keys of
// anonymous callers does not use it: it is part of what is stored, and stays
// the /64.
func (s *Server) clientKey(ip string) string {
	if bits := s.settings.clientPrefix; bits != 0 {
		return clientkey.OfPrefix(ip, bits)
	}
	return clientkey.Of(ip)
}

// The IPv6 blocks that may count as one client. A narrower one than /64
// would let one subscriber escape the limits, and a wider one than /48 holds
// many of them.
const (
	minClientPrefix = 48
	maxClientPrefix = 64
)

// withClientPrefix counts the IPv6 clients by their block of that many bits
// (HTTP_RATE_LIMIT_IPV6_PREFIX), for providers that give a /56 or a /48 to
// each subscriber. 0 is the default, 64.
func withClientPrefix(bits int) Option {
	return func(s *settings) {
		if bits != 0 && (bits < minClientPrefix || bits > maxClientPrefix) {
			s.errs = append(s.errs, fmt.Errorf("dovela: HTTP_RATE_LIMIT_IPV6_PREFIX must be from %d to %d, got %d", minClientPrefix, maxClientPrefix, bits))
			return
		}
		s.clientPrefix = bits
	}
}

// withMaxInFlightPerClient caps the requests of one client that the server
// handles at the same time (HTTP_MAX_IN_FLIGHT_PER_CLIENT). A request over
// the cap is refused at once with 429 rate_limited: it is the client's own
// doing, not the load of the server, and a queue per client would let it
// hold more of the server, not less. Event streams and WebSockets have their
// own cap (HTTP_MAX_STREAMS_PER_CLIENT). 0 (the default) turns it off.
func withMaxInFlightPerClient(n int) Option {
	return func(s *settings) {
		if n < 0 {
			s.errs = append(s.errs, fmt.Errorf("dovela: HTTP_MAX_IN_FLIGHT_PER_CLIENT must not be negative, got %d", n))
			return
		}
		s.maxInFlightPerClient = n
	}
}

// clientShards is the number of locks that a clientGauge spreads its keys
// over.
const clientShards = 64

// clientGauge counts what each client holds at the same time. A key leaves
// the gauge when its count is back to zero, so it never holds more keys than
// there is work in progress.
type clientGauge struct {
	seed   maphash.Seed
	shards [clientShards]struct {
		mu sync.Mutex
		n  map[string]int32
	}
}

func newClientGauge() *clientGauge { return &clientGauge{seed: maphash.MakeSeed()} }

// enter counts one more for key, unless it already holds most: it reports
// whether it did. Every enter that returns true needs its leave.
func (g *clientGauge) enter(key string, most int) bool {
	sh := &g.shards[maphash.String(g.seed, key)%clientShards]
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if int(sh.n[key]) >= most {
		return false
	}
	if sh.n == nil {
		sh.n = map[string]int32{}
	}
	sh.n[key]++
	return true
}

// leave gives back what one enter of key counted.
func (g *clientGauge) leave(key string) {
	sh := &g.shards[maphash.String(g.seed, key)%clientShards]
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.n[key] <= 1 {
		delete(sh.n, key)
		return
	}
	sh.n[key]--
}

// size is the number of keys that the gauge holds.
func (g *clientGauge) size() int {
	n := 0
	for i := range g.shards {
		sh := &g.shards[i]
		sh.mu.Lock()
		n += len(sh.n)
		sh.mu.Unlock()
	}
	return n
}

// notCounted is what enterClient returns for a request that the cap does not
// count.
func notCounted() {}

// gaugeKey is the key of the client of ctx in the gauge.
func (s *Server) gaugeKey(ctx context.Context) string {
	if p, ok := PrincipalFrom(ctx); ok {
		return p.Scheme + ":" + p.Subject
	}
	return "ip:" + s.clientKey(ClientIP(ctx))
}

// enterClient counts the request among those of its client, and refuses it
// with 429 rate_limited when the client already holds
// HTTP_MAX_IN_FLIGHT_PER_CLIENT of them. ctx is the context of the request
// after authentication. release gives the place back once the response is
// written. Simulations are not counted, nor the calls of Server.Invoke that
// have neither a caller nor an address.
func (s *Server) enterClient(ctx context.Context, w http.ResponseWriter, req *http.Request) (release func(), ok bool) {
	g := s.clients
	if g == nil || sim.IsSimulation(ctx) {
		return notCounted, true
	}
	if _, authenticated := PrincipalFrom(ctx); !authenticated {
		if inv := invocationOf(ctx); inv != nil && inv.internal {
			return notCounted, true
		}
	}
	key := s.gaugeKey(ctx)
	if !g.enter(key, s.settings.maxInFlightPerClient) {
		return nil, s.refuseRate(w, req, "in_flight", 1)
	}
	return func() { g.leave(key) }, true
}
