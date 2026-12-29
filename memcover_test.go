package dovela

import (
	"errors"
	"strings"
	"testing"
)

func TestConnShare(t *testing.T) {
	tlsOn := func(s *settings) { s.tlsCert, s.tlsKey = "tls.crt", "tls.key" }
	for name, c := range map[string]struct {
		opts []Option
		want int64
	}{
		"defaults":      {nil, 2 << 20},
		"header 4096":   {[]Option{withMaxHeaderBytes(4096)}, 2 << 20},
		"header 32768":  {[]Option{withMaxHeaderBytes(32768)}, 2 << 20},
		"header 32769":  {[]Option{withMaxHeaderBytes(32769)}, 2<<20 + 2},
		"header 65536":  {[]Option{withMaxHeaderBytes(65536)}, 2<<20 + 2*32768},
		"header 262144": {[]Option{withMaxHeaderBytes(262144)}, 2<<20 + 2*(262144-32768)},
		// Over HTTP/2 a connection holds the headers of all its requests:
		// with a raised value the whole product counts, twice, and must fit
		// in a quarter of the limit.
		"streams 250, a listener of the app": {[]Option{withH2Streams(250)}, 4 * 2 * 250 * 32768},
		"streams 250, h2c":                   {[]Option{withH2Streams(250), withH2C()}, 4 * 2 * 250 * 32768},
		"streams 250, TLS":                   {[]Option{withH2Streams(250), tlsOn}, 4 * 2 * 250 * 32768},
		"streams 101, TLS":                   {[]Option{withH2Streams(101), tlsOn}, 4 * 2 * 101 * 32768},
		"streams 100, h2c":                   {[]Option{withH2Streams(100), withH2C()}, 2 << 20},
		"streams 1, h2c":                     {[]Option{withH2Streams(1), withH2C()}, 2 << 20},
		"both, h2c":                          {[]Option{withMaxHeaderBytes(262144), withH2Streams(250), withH2C()}, 4 * 2 * 250 * 262144},
		"small header, streams 250":          {[]Option{withMaxHeaderBytes(4096), withH2Streams(250), withH2C()}, 4 * 2 * 250 * 4096},
		"header 262144, streams 250":         {[]Option{withMaxHeaderBytes(262144), withH2Streams(250)}, 4 * 2 * 250 * 262144},
		"header 65536, h2c":                  {[]Option{withMaxHeaderBytes(65536), withH2C()}, 4 * 2 * 100 * 65536},
		"header 32769, TLS":                  {[]Option{withMaxHeaderBytes(32769), tlsOn}, 4 * 2 * 100 * 32769},
		"header 65536, 10 streams, TLS":      {[]Option{withMaxHeaderBytes(65536), withH2Streams(10), tlsOn}, 4 * 2 * 10 * 65536},
		// With few streams the count of HTTP/1.1 is the larger one.
		"header 262144, 1 stream, TLS": {[]Option{withMaxHeaderBytes(262144), withH2Streams(1), tlsOn}, 2<<20 + 2*(262144-32768)},
		"header 32769, 1 stream, h2c":  {[]Option{withMaxHeaderBytes(32769), withH2Streams(1), withH2C()}, 2<<20 + 2},
	} {
		st := defaultSettings()
		for _, o := range c.opts {
			o(&st)
		}
		if err := errors.Join(st.errs...); err != nil {
			t.Fatal(name, err)
		}
		if got := st.connShare(); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	if st := defaultSettings(); st.connShare() != memPerConnection {
		t.Error("the defaults do not give the share of v1.2.0")
	}
}

// The automatic cap on connections goes down as a connection may hold more.
func TestPlanMemoryCountsHeaders(t *testing.T) {
	keepGoLimit(t)
	fakeCgroup(t, "0::/\n", map[string]string{"cgroup.controllers": "memory", "memory.max": "268435456", "memory.current": "1"})
	conns := func(opts ...Option) int {
		st := defaultSettings()
		for _, o := range append([]Option{withMemory(memoryConfig{guard: true})}, opts...) {
			o(&st)
		}
		return st.planMemory().conns
	}
	for name, c := range map[string]struct {
		opts []Option
		want int
	}{
		"defaults":         {nil, 128},
		"header 4096":      {[]Option{withMaxHeaderBytes(4096)}, 128},
		"header 65536":     {[]Option{withMaxHeaderBytes(65536)}, 124},
		"header 262144":    {[]Option{withMaxHeaderBytes(262144)}, 105},
		"streams 250":      {[]Option{withH2Streams(250)}, memMinConnections},
		"streams 250, h2c": {[]Option{withH2Streams(250), withH2C()}, memMinConnections},
		"the floor":        {[]Option{withMaxHeaderBytes(262144), withH2Streams(250), withH2C()}, memMinConnections},
		"set by hand":      {[]Option{withMaxHeaderBytes(262144), withMaxConnections(500)}, 500},
		// 268435456 / 4 / (2 × streams × header bytes)
		"header 65536, 10 streams, h2c":  {[]Option{withMaxHeaderBytes(65536), withH2Streams(10), withH2C()}, 51},
		"header 40000, 25 streams, h2c":  {[]Option{withMaxHeaderBytes(40000), withH2Streams(25), withH2C()}, 33},
		"header 262144, 4 streams, h2c":  {[]Option{withMaxHeaderBytes(262144), withH2Streams(4), withH2C()}, 32},
		"header 262144, 1 stream, h2c":   {[]Option{withMaxHeaderBytes(262144), withH2Streams(1), withH2C()}, 105},
		"header 32768, 100 streams, h2c": {[]Option{withH2C()}, 128},
		"header 32768, 50 streams, h2c":  {[]Option{withH2Streams(50), withH2C()}, 128},
	} {
		if got := conns(c.opts...); got != c.want {
			t.Errorf("%s: %d connections, want %d", name, got, c.want)
		}
	}
}

// New refuses a raised value that no cap on connections covers, and says
// what to set; with the defaults it refuses nothing.
func TestMemoryCover(t *testing.T) {
	keepGoLimit(t)
	fakeCgroup(t, "", nil) // no limit of a container: only MEMORY_LIMIT
	build := func(opts ...Option) error {
		_, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{quiet(), withAPIKeys(testKey)}, opts...)...)
		return err
	}
	guard := func(limit int64) Option { return withMemory(memoryConfig{guard: true, limit: limit}) }
	const share = 2<<20 + 2*(262144-32768) // of HTTP_MAX_HEADER_BYTES=262144
	header := withMaxHeaderBytes(262144)
	for name, c := range map[string]struct {
		opts []Option
		want []string // parts of the error; nil: accepted
	}{
		// With the defaults nothing is checked, whatever the plan.
		"defaults, nothing known":       {nil, nil},
		"defaults, guard":               {[]Option{guard(0)}, nil},
		"defaults, small limit":         {[]Option{guard(16 * mib)}, nil},
		"defaults, huge cap, small lim": {[]Option{guard(16 * mib), withMaxConnections(1_000_000)}, nil},
		"lower header":                  {[]Option{withMaxHeaderBytes(4096)}, nil},
		"fewer streams, h2c":            {[]Option{withH2Streams(10), withH2C()}, nil},
		"h2c":                           {[]Option{withH2C(), guard(16 * mib), withMaxConnections(1_000_000)}, nil},

		// (a) no cap on connections at all.
		"header, no cap, no guard": {[]Option{header}, []string{"HTTP_MAX_HEADER_BYTES (262144) needs a cap on connections: set HTTP_MAX_CONNECTIONS", "MEMORY_GUARD is off"}},
		"header, no cap, guard":    {[]Option{header, guard(0)}, []string{"HTTP_MAX_HEADER_BYTES (262144) needs a cap on connections: set HTTP_MAX_CONNECTIONS, or MEMORY_LIMIT (81788928 or more), or run with a container memory limit"}},
		"header 32769, no cap":     {[]Option{withMaxHeaderBytes(32769), guard(0)}, []string{"HTTP_MAX_HEADER_BYTES (32769) needs a cap on connections"}},
		"streams, h2c, no cap":     {[]Option{withH2Streams(101), withH2C(), guard(0)}, []string{"HTTP_H2_MAX_CONCURRENT_STREAMS (101) needs a cap on connections"}},
		"both, no cap":             {[]Option{header, withH2Streams(250), withH2C()}, []string{"HTTP_MAX_HEADER_BYTES (262144) and HTTP_H2_MAX_CONCURRENT_STREAMS (250) need a cap on connections"}},
		// Raised streams say that the server speaks HTTP/2, whatever listens.
		"streams, no h2c, no cap": {[]Option{withH2Streams(250)}, []string{"HTTP_H2_MAX_CONCURRENT_STREAMS (250) needs a cap on connections: set HTTP_MAX_CONNECTIONS", "MEMORY_GUARD is off"}},
		"header, h2c, no cap":     {[]Option{header, withH2C(), guard(0)}, []string{"HTTP_MAX_HEADER_BYTES (262144) needs a cap on connections: set HTTP_MAX_CONNECTIONS, or MEMORY_LIMIT (6710886400 or more)"}},
		// A cap set by hand without a known limit: the operator chose both.
		"header, cap, no limit":       {[]Option{header, withMaxConnections(100_000)}, nil},
		"header, cap, guard no limit": {[]Option{header, guard(0), withMaxConnections(100_000)}, nil},

		// (b) the automatic cap would go under its floor.
		"header, limit one byte short": {[]Option{header, guard(32*share - 1)}, []string{"HTTP_MAX_HEADER_BYTES (262144) takes 2555904 bytes of the memory limit for each connection", "raise the limit to 81788928 or more", "HTTP_MAX_CONNECTIONS to 44 or less"}},
		"header, limit just enough":    {[]Option{header, guard(32 * share)}, nil},
		"header, large limit":          {[]Option{header, guard(1024 * mib)}, nil},

		// (c) a cap set by hand whose extra memory is over a quarter of the limit.
		"header, 146 connections, 256 MiB": {[]Option{header, guard(256 * mib), withMaxConnections(146)}, nil},
		"header, 147 connections, 256 MiB": {[]Option{header, guard(256 * mib), withMaxConnections(147)}, []string{"HTTP_MAX_HEADER_BYTES (262144) adds 458752 bytes to each of the 147 connections of HTTP_MAX_CONNECTIONS", "set HTTP_MAX_CONNECTIONS to 146 or less", "raise the limit to 269746176 or more"}},

		// Over HTTP/2: streams × header bytes, twice, for each connection.
		// (d) the automatic cap: a quarter of the limit must cover 32 connections.
		"header, h2c, 256 MiB": {[]Option{header, withH2C(), guard(256 * mib)}, []string{
			"HTTP_MAX_HEADER_BYTES (262144): over HTTP/2 a connection holds the headers of 100 requests at once, which the memory plan counts as 52428800 bytes (HTTP_H2_MAX_CONCURRENT_STREAMS × HTTP_MAX_HEADER_BYTES, twice)",
			"a quarter of the memory limit (268435456) covers fewer than the 32 connections that the automatic cap never goes under",
			"lower HTTP_H2_MAX_CONCURRENT_STREAMS to 4 or less, or set HTTP_MAX_CONNECTIONS to 1 or less, or raise the limit to 6710886400 or more"}},
		"header, h2c, 4 streams, 256 MiB":   {[]Option{header, withH2C(), withH2Streams(4), guard(256 * mib)}, nil},
		"header, h2c, 5 streams, 256 MiB":   {[]Option{header, withH2C(), withH2Streams(5), guard(256 * mib)}, []string{"lower HTTP_H2_MAX_CONCURRENT_STREAMS to 4 or less"}},
		"header, h2c, limit just enough":    {[]Option{header, withH2C(), guard(6710886400)}, nil},
		"header, h2c, limit one byte short": {[]Option{header, withH2C(), guard(6710886400 - 1)}, []string{"raise the limit to 6710886400 or more"}},
		"header 32769, h2c, 256 MiB":        {[]Option{withMaxHeaderBytes(32769), withH2C(), guard(256 * mib)}, []string{"HTTP_MAX_HEADER_BYTES (32769): over HTTP/2", "lower HTTP_H2_MAX_CONCURRENT_STREAMS to 31 or less, or set HTTP_MAX_CONNECTIONS to 10 or less, or raise the limit to 838886400 or more"}},
		"header 32769, h2c, 31 streams":     {[]Option{withMaxHeaderBytes(32769), withH2C(), withH2Streams(31), guard(256 * mib)}, nil},
		"streams, h2c, 256 MiB":             {[]Option{withH2Streams(250), withH2C(), guard(256 * mib)}, []string{"HTTP_H2_MAX_CONCURRENT_STREAMS (250): over HTTP/2 a connection holds the headers of 250 requests at once, which the memory plan counts as 16384000 bytes", "lower HTTP_H2_MAX_CONCURRENT_STREAMS to 100 or less, or set HTTP_MAX_CONNECTIONS to 4 or less, or raise the limit to 2097152000 or more"}},
		"streams, a listener of the app":    {[]Option{withH2Streams(250), guard(256 * mib)}, []string{"HTTP_H2_MAX_CONCURRENT_STREAMS (250): over HTTP/2"}},
		"streams, h2c, large limit":         {[]Option{withH2Streams(250), withH2C(), guard(2097152000)}, nil},
		"both, h2c, 256 MiB":                {[]Option{header, withH2Streams(250), withH2C(), guard(256 * mib)}, []string{"HTTP_MAX_HEADER_BYTES (262144) and HTTP_H2_MAX_CONCURRENT_STREAMS (250): over HTTP/2", "lower HTTP_H2_MAX_CONCURRENT_STREAMS to 4 or less"}},
		// A limit too small for 32 connections of HTTP/1.1 too: fewer streams are no way out.
		"header, h2c, 1 stream, small limit": {[]Option{header, withH2C(), withH2Streams(1), guard(64 * mib)}, []string{"takes 2555904 bytes of the memory limit for each connection", "set HTTP_MAX_CONNECTIONS to 32 or less"}},
		// (e) a cap set by hand.
		"streams, 10000 connections":     {[]Option{withH2Streams(250), guard(256 * mib), withMaxConnections(10_000)}, []string{"over HTTP/2 a connection holds the headers of 250 requests", "and the 10000 connections of HTTP_MAX_CONNECTIONS take more than a quarter of the memory limit (268435456): lower HTTP_H2_MAX_CONCURRENT_STREAMS to 100 or less, or set HTTP_MAX_CONNECTIONS to 4 or less, or raise the limit to 655360000000 or more"}},
		"streams, h2c, 4 connections":    {[]Option{withH2Streams(250), withH2C(), guard(256 * mib), withMaxConnections(4)}, nil},
		"streams, h2c, 5 connections":    {[]Option{withH2Streams(250), withH2C(), guard(256 * mib), withMaxConnections(5)}, []string{"set HTTP_MAX_CONNECTIONS to 4 or less", "raise the limit to 327680000 or more"}},
		"header, h2c, 1 connection":      {[]Option{header, withH2C(), guard(256 * mib), withMaxConnections(1)}, nil},
		"header, h2c, 2 connections":     {[]Option{header, withH2C(), guard(256 * mib), withMaxConnections(2)}, []string{"lower HTTP_H2_MAX_CONCURRENT_STREAMS to 64 or less, or set HTTP_MAX_CONNECTIONS to 1 or less, or raise the limit to 419430400 or more"}},
		"header, h2c, 2 conns, 64 strms": {[]Option{header, withH2C(), withH2Streams(64), guard(256 * mib), withMaxConnections(2)}, nil},
		"header, h2c, 200 connections":   {[]Option{header, withH2C(), guard(256 * mib), withMaxConnections(200)}, []string{"set HTTP_MAX_CONNECTIONS to 1 or less"}},
		"header, h2c, cap, no limit":     {[]Option{header, withH2C(), withMaxConnections(100_000)}, nil},
	} {
		err := build(c.opts...)
		if c.want == nil {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		for _, part := range c.want {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("%s: %v\n\twithout %q", name, err, part)
			}
		}
	}
	// What each error says to set is accepted.
	if err := build(header, guard(0), withMaxConnections(44)); err != nil {
		t.Error(err)
	}
	if err := build(header, guard(32*share-1), withMaxConnections(44)); err != nil {
		t.Error(err)
	}
	if err := build(header, guard(269746176), withMaxConnections(147)); err != nil {
		t.Error(err)
	}
}

// The message names every setting that was raised.
func TestRaisedConnSettings(t *testing.T) {
	st := defaultSettings()
	withMaxHeaderBytes(65536)(&st)
	withH2Streams(200)(&st)
	withH2C()(&st)
	if got, plural := st.raisedConnSettings(); got != "HTTP_MAX_HEADER_BYTES (65536) and HTTP_H2_MAX_CONCURRENT_STREAMS (200)" || !plural {
		t.Error(got)
	}
	st = defaultSettings()
	withH2Streams(101)(&st)
	if got, plural := st.raisedConnSettings(); got != "HTTP_H2_MAX_CONCURRENT_STREAMS (101)" || plural {
		t.Error(got)
	}
}

// A stored response over 1 MiB takes room in the body budget, so New wants
// one of twice the size.
func TestMemoryCoverIdempotency(t *testing.T) {
	keepGoLimit(t)
	fakeCgroup(t, "", nil)
	build := func(opts ...Option) error {
		_, err := New(App{Manifest: []byte(testManifest), Routes: testRoutes()}, append([]Option{quiet(), withAPIKeys(testKey)}, opts...)...)
		return err
	}
	size := func(n int64) Option { return func(s *settings) { s.idemMaxBytes = n } }
	on := WithIdempotency(nil, 0)
	budget := func(n int64) Option { return withMemory(memoryConfig{bodyMemory: n}) }
	for name, c := range map[string]struct {
		opts []Option
		want string
	}{
		"default":                     {[]Option{on}, ""},
		"1 MiB":                       {[]Option{on, size(1 << 20)}, ""},
		"smaller":                     {[]Option{on, size(1024)}, ""},
		"4 MiB, off":                  {[]Option{size(4 << 20)}, ""},
		"4 MiB, no budget":            {[]Option{on, size(4 << 20)}, "HTTP_IDEMPOTENCY_MAX_BYTES (4194304) needs a budget of request bodies"},
		"1 MiB + 1, no budget":        {[]Option{on, size(1<<20 + 1)}, "set HTTP_BODY_MEMORY to 2097154 or more"},
		"4 MiB, budget one short":     {[]Option{on, size(4 << 20), budget(8<<20 - 1)}, "needs a budget of request bodies of twice its size, and the budget is 8388607: set HTTP_BODY_MEMORY to 8388608 or more"},
		"4 MiB, budget of twice":      {[]Option{on, size(4 << 20), budget(8 << 20)}, ""},
		"16 MiB, budget from a limit": {[]Option{on, size(16 << 20), withMemory(memoryConfig{guard: true, limit: 256 * mib})}, ""},
		"16 MiB, small limit":         {[]Option{on, size(16 << 20), withMemory(memoryConfig{guard: true, limit: 128 * mib})}, "the budget is 16777216"},
		"too small":                   {[]Option{on, size(1023)}, "HTTP_IDEMPOTENCY_MAX_BYTES must be from 1024 to 16777216"},
		"too large":                   {[]Option{on, size(16<<20 + 1), budget(64 << 20)}, "HTTP_IDEMPOTENCY_MAX_BYTES must be from 1024 to 16777216"},
		"too small, off":              {[]Option{size(5)}, ""},
		"negative, off":               {[]Option{size(-1)}, ""},
		"negative":                    {[]Option{on, size(-1)}, "HTTP_IDEMPOTENCY_MAX_BYTES must be from 1024 to 16777216"},
	} {
		err := build(c.opts...)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}
