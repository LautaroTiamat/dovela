package dovela

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"path"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LautaroTiamat/dovela/internal/membody"
)

// A server keeps within the memory of its process (MEMORY_GUARD, on by
// default). Without a cap, a burst of large requests takes more memory than
// a container has and the kernel kills the process, dropping every request
// in progress. What the process may use is the limit of its container
// (cgroup) or MEMORY_LIMIT, and each part gets a share of it:
//
//   - the Go runtime collects garbage harder as its memory nears 75 % of the
//     limit (debug.SetMemoryLimit), unless GOMEMLIMIT or the application
//     set one;
//   - connections are capped (HTTP_MAX_CONNECTIONS, one per 2 MiB, of which
//     event streams and WebSockets may hold three quarters) and the
//     buffers the operating system keeps for each are small
//     (HTTP_SOCKET_BUFFER, 64 KiB): those buffers count against the limit
//     of the container but not against the one of Go, and grow to several
//     MiB per connection on their own;
//   - request bodies being read share a budget (HTTP_BODY_MEMORY, an
//     eighth of the limit): a body over it waits HTTP_QUEUE_TIMEOUT for
//     room, then gets 503 overloaded. Files that handlers answer with
//     (dovela.File) take room in the same budget while they are written;
//   - the memory in use is checked every 100 ms, as the container counts
//     it. Over 90 % of the limit, new requests get 503 overloaded and bodies
//     being read are stopped, until it is back under 85 %.

const (
	memShedAt         = 90       // percent of the limit: requests refused
	memResumeAt       = 85       // percent of the limit: requests taken again
	memPerConnection  = 2 << 20  // bytes of the limit for each connection
	memMinConnections = 32       // fewest connections of the automatic cap
	memBodyShare      = 8        // the body budget is 1/memBodyShare of the limit
	memSocketBuffer   = 64 << 10 // buffer of each direction of a connection
	memMinLimit       = 16 << 20 // smallest MEMORY_LIMIT accepted
	memMinSocket      = 4 << 10  // smallest HTTP_SOCKET_BUFFER accepted
	memFreeEvery      = 2 * time.Second
	// bodyGranule is how much of the body budget a request takes at a time:
	// small bodies take one, so the budget is not counted on every read.
	bodyGranule = 4 << 10
)

// memSample is how often the memory in use is checked.
var memSample = 100 * time.Millisecond

// memoryConfig is what Settings say about memory (withMemory).
type memoryConfig struct {
	guard        bool
	limit        int64
	bodyMemory   int64
	socketBuffer int
}

func withMemory(c memoryConfig) Option {
	return func(s *settings) {
		if c.limit < 0 || c.bodyMemory < 0 || c.socketBuffer < 0 {
			s.errs = append(s.errs, errors.New("dovela: MEMORY_LIMIT, HTTP_BODY_MEMORY and HTTP_SOCKET_BUFFER must not be negative"))
			return
		}
		s.memory = c
	}
}

// memoryPlan is how a server keeps within its memory, worked out by New.
type memoryPlan struct {
	limit   int64  // bytes the process may use; 0 when not known
	source  string // where limit comes from
	usage   func() (int64, bool)
	goLimit int64 // the memory limit to give the Go runtime; 0 leaves it
	conns   int   // cap on connections; 0 none
	body    int64 // budget of request bodies; 0 none
	socket  int   // buffer size of each connection; 0 the system's
}

// planMemory applies the guard to the settings: what is set stays, what is
// not comes from the limit.
func (s *settings) planMemory() memoryPlan {
	c := s.memory
	p := memoryPlan{conns: s.maxConnections, body: c.bodyMemory, socket: c.socketBuffer}
	if !c.guard {
		return p
	}
	src := detectMemory(c.limit)
	if src.limit <= 0 || src.usage == nil {
		return p
	}
	p.limit, p.source, p.usage = src.limit, src.name, src.usage
	if v, set := os.LookupEnv("GOMEMLIMIT"); (!set || strings.TrimSpace(v) == "") && debug.SetMemoryLimit(-1) == math.MaxInt64 {
		p.goLimit = p.limit - p.limit/4 // 75 %
	}
	if p.conns == 0 {
		p.conns = int(max(memMinConnections, (p.limit-s.compressorMemory(p.limit))/s.connShare()))
	}
	if p.body == 0 {
		p.body = max(p.limit/memBodyShare, s.maxBodyBytes)
	}
	if p.socket == 0 {
		p.socket = memSocketBuffer
	}
	return p
}

// ───────────────────────────── the limit and its use ─────────────────────────────

// memorySource is where the limit of the process and its use are read.
type memorySource struct {
	limit int64
	name  string
	usage func() (int64, bool)
}

// cgroupFS and selfCgroup are where the limits of the container are read;
// tests replace them.
var (
	cgroupFS   fs.FS = os.DirFS("/sys/fs/cgroup")
	selfCgroup       = func() ([]byte, error) { return os.ReadFile("/proc/self/cgroup") }
)

// detectMemory returns the limit of the process: explicit when it is not 0,
// else the one of its cgroup. Use is read from the cgroup when there is one,
// else from the Go runtime, which knows only its own memory.
func detectMemory(explicit int64) memorySource {
	cg := detectCgroup()
	switch {
	case explicit > 0 && cg.usage != nil:
		return memorySource{limit: explicit, name: "MEMORY_LIMIT", usage: cg.usage}
	case explicit > 0:
		return memorySource{limit: explicit, name: "MEMORY_LIMIT", usage: goUsage}
	}
	return cg
}

// detectCgroup reads the memory limit of the cgroup of the process, the
// tightest among it and its parents, and returns how to read the use of the
// cgroup that sets it. usage is set without a limit when the use can be read.
func detectCgroup() memorySource {
	self, err := selfCgroup()
	if err != nil {
		return memorySource{}
	}
	if _, err := fs.Stat(cgroupFS, "cgroup.controllers"); err == nil {
		return cgroupV2(self)
	}
	return cgroupV1(self)
}

// cgroupV2 follows "0::/path" of /proc/self/cgroup up to the root.
func cgroupV2(self []byte) memorySource {
	dir := "."
	for line := range strings.Lines(string(self)) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			dir = cleanDir(p)
		}
	}
	src := memorySource{}
	for d := dir; ; d = path.Dir(d) {
		if limit, ok := readBytes(path.Join(d, "memory.max")); ok && limit > 0 && (src.limit == 0 || limit < src.limit) {
			src = memorySource{limit: limit, name: "cgroup", usage: cgroupUsage(path.Join(d, "memory.current"), path.Join(d, "memory.stat"), "inactive_file")}
		}
		if src.usage == nil && fileExists(path.Join(d, "memory.current")) {
			src.usage = cgroupUsage(path.Join(d, "memory.current"), path.Join(d, "memory.stat"), "inactive_file")
		}
		if d == "." {
			break
		}
	}
	return src
}

// cgroupV1 reads the memory controller of /proc/self/cgroup, or the root of
// its hierarchy, which is the container's own in a container.
func cgroupV1(self []byte) memorySource {
	dirs := []string{"memory"}
	for line := range strings.Lines(string(self)) {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) == 3 && containsField(parts[1], "memory") {
			if d := cleanDir(parts[2]); d != "." {
				dirs = []string{"memory/" + d, "memory"}
			}
		}
	}
	for _, d := range dirs {
		limit, ok := readBytes(path.Join(d, "memory.limit_in_bytes"))
		if !ok {
			continue
		}
		usage := cgroupUsage(path.Join(d, "memory.usage_in_bytes"), path.Join(d, "memory.stat"), "total_inactive_file")
		if limit <= 0 || limit >= 1<<62 { // no limit
			return memorySource{usage: usage}
		}
		return memorySource{limit: limit, name: "cgroup", usage: usage}
	}
	return memorySource{}
}

// cgroupUsage reads the use of a cgroup as the kernel judges it when it is
// out of memory: what it holds, without the file cache it can drop.
func cgroupUsage(current, stat, inactive string) func() (int64, bool) {
	key := []byte(inactive + " ")
	return func() (int64, bool) {
		used, ok := readBytes(current)
		if !ok {
			return 0, false
		}
		if b, err := fs.ReadFile(cgroupFS, stat); err == nil {
			for line := range bytes.Lines(b) {
				if v, found := bytes.CutPrefix(line, key); found {
					if n, err := strconv.ParseInt(string(bytes.TrimSpace(v)), 10, 64); err == nil {
						used -= n
					}
					break
				}
			}
		}
		return max(used, 0), true
	}
}

// goUsage is the memory the Go runtime holds from the system: what is known
// without a cgroup.
func goUsage() (int64, bool) {
	s := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindUint64 || s[1].Value.Kind() != metrics.KindUint64 {
		return 0, false
	}
	return int64(s[0].Value.Uint64() - s[1].Value.Uint64()), true // #nosec G115 -- memory in bytes fits
}

// readBytes reads a number of bytes from a cgroup file; "max" is no limit (0).
func readBytes(name string) (int64, bool) {
	b, err := fs.ReadFile(cgroupFS, name)
	if err != nil {
		return 0, false
	}
	s := strings.TrimSpace(string(b))
	if s == "max" {
		return 0, true
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

func fileExists(name string) bool {
	_, err := fs.Stat(cgroupFS, name)
	return err == nil
}

// cleanDir turns a cgroup path ("/a/b") into one of cgroupFS ("a/b"), or "."
// for the root. fs.FS refuses paths that would leave it.
func cleanDir(p string) string {
	p = strings.Trim(path.Clean("/"+p), "/")
	if p == "" || !fs.ValidPath(p) {
		return "."
	}
	return p
}

func containsField(list, name string) bool {
	for f := range strings.SplitSeq(list, ",") {
		if f == name {
			return true
		}
	}
	return false
}

// ───────────────────────────── the watch ─────────────────────────────

// memWatch watches the memory of the process for every server that serves
// with a limit: memory belongs to the process, not to a server.
var memWatch memoryWatch

type memoryWatch struct {
	mu    sync.Mutex
	users int
	stop  chan struct{}
	done  chan struct{}

	limit    atomic.Int64
	used     atomic.Int64
	pressure atomic.Bool
	refused  atomic.Int64 // requests refused and bodies stopped for memory
	bodies   atomic.Int64 // bytes of the bodies being read, all servers
}

// start begins to watch for a server that serves with p, and returns what
// to call when it stops. The first server sets the limit of the Go runtime
// and the thresholds.
func (m *memoryWatch) start(p memoryPlan, log *slog.Logger) (stop func()) {
	if p.usage == nil || p.limit <= 0 {
		return func() {}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users++
	if m.users == 1 {
		if p.goLimit > 0 {
			debug.SetMemoryLimit(p.goLimit)
		}
		m.limit.Store(p.limit)
		m.stop, m.done = make(chan struct{}), make(chan struct{})
		go m.run(p, log, m.stop, m.done)
	}
	return sync.OnceFunc(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.users--; m.users == 0 {
			close(m.stop)
			<-m.done
			m.pressure.Store(false)
			m.limit.Store(0)
			m.used.Store(0)
		}
	})
}

func (m *memoryWatch) run(p memoryPlan, log *slog.Logger, stop, done chan struct{}) {
	defer close(done)
	t := time.NewTicker(memSample)
	defer t.Stop()
	shedAt, resumeAt := p.limit/100*memShedAt, p.limit/100*memResumeAt
	var since, freed time.Time
	var before int64
	for {
		if used, ok := p.usage(); ok {
			m.used.Store(used)
			on := m.pressure.Load()
			switch {
			case !on && used >= shedAt:
				m.pressure.Store(true)
				since, before = time.Now(), m.refused.Load()
				log.Warn("dovela: memory nearly exhausted: new requests get 503 overloaded until it goes down",
					"used", used, "limit", p.limit)
				// Garbage the runtime has not collected yet goes now, and
				// what is free goes back to the system.
				debug.FreeOSMemory()
				freed = time.Now()
			case on && used < resumeAt:
				m.pressure.Store(false)
				log.Info("dovela: memory back under its limit: requests are taken again",
					"used", used, "limit", p.limit, "refused", m.refused.Load()-before, "lasted", time.Since(since).Round(time.Millisecond).String())
			case on && time.Since(freed) >= memFreeEvery:
				debug.FreeOSMemory()
				freed = time.Now()
			}
		}
		select {
		case <-stop:
			return
		case <-t.C:
		}
	}
}

// MemoryStats is how the process stands with its memory, as Dovela watches it
// (see MemorySettings).
type MemoryStats struct {
	// Limit is the memory the process may use, in bytes: the limit of its
	// container or MEMORY_LIMIT. 0 while no server watches memory.
	Limit int64
	// Used is the memory in use at the last check, in bytes, as the
	// container counts it: the process and the buffers of its connections,
	// without the file cache the system can drop.
	Used int64
	// Pressure is true while Used is over 90 % of Limit: new requests get
	// 503 overloaded and bodies being read are stopped, until it is back
	// under 85 %.
	Pressure bool
	// Refused counts the requests refused for memory since the process
	// started: under pressure, or with no room for their body or file
	// within HTTP_QUEUE_TIMEOUT. A request whose client left, or whose time
	// was up, while it waited for room is not counted, when the server can
	// tell: over HTTP/1.1 a client that leaves before its whole body arrived
	// is not noticed, so it still counts.
	Refused int64
	// Bodies is the memory taken by the request bodies being read and the
	// files being written (dovela.File), in bytes; HTTP_BODY_MEMORY bounds
	// it for each server.
	Bodies int64
}

// Memory returns how the process stands with its memory.
func Memory() MemoryStats {
	return MemoryStats{
		Limit: memWatch.limit.Load(), Used: memWatch.used.Load(), Pressure: memWatch.pressure.Load(),
		Refused: memWatch.refused.Load(), Bodies: memWatch.bodies.Load(),
	}
}

// underPressure reports whether s must refuse work for memory.
func (s *Server) underPressure() bool { return s.mem.limit > 0 && memWatch.pressure.Load() }

// ───────────────────────────── request bodies ─────────────────────────────

// bodyBudget bounds the bytes of the request bodies a server reads at once.
type bodyBudget struct {
	max   int64
	mu    sync.Mutex
	used  int64
	freed chan struct{} // closed when bytes are given back; nil while no one waits
}

func newBodyBudget(n int64) *bodyBudget { return &bodyBudget{max: n} }

// errNoRoom is what take returns when the budget has no room within its wait.
var errNoRoom = errors.New("dovela: no room in the body budget")

// take takes n bytes, waiting up to wait for others to give them back. It
// returns errNoRoom when they are not given back in time, and the error of
// ctx when ctx ends first: the client left, or the time of the request is up,
// which is no refusal for memory.
func (b *bodyBudget) take(ctx context.Context, n int64, wait time.Duration) error {
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		b.mu.Lock()
		if b.used+n <= b.max {
			b.used += n
			b.mu.Unlock()
			return nil
		}
		if wait <= 0 {
			b.mu.Unlock()
			return errNoRoom
		}
		if b.freed == nil {
			b.freed = make(chan struct{})
		}
		freed := b.freed
		b.mu.Unlock()
		if timer == nil {
			timer = time.NewTimer(wait)
		}
		select {
		case <-freed:
		case <-timer.C:
			return errNoRoom
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (b *bodyBudget) give(n int64) {
	b.mu.Lock()
	b.used -= n
	freed := b.freed
	b.freed = nil
	b.mu.Unlock()
	if freed != nil {
		close(freed)
	}
}

// bodyGuard is the body of a request as handlers read it: it stops at the
// size limit (HTTP_MAX_BODY_BYTES), takes room in the body budget as bytes
// arrive, and stops when the process runs out of memory. A body already in
// memory is handed over without a copy (membody.Holder).
type bodyGuard struct {
	rc    io.ReadCloser
	w     http.ResponseWriter
	ctx   context.Context
	srv   *Server
	limit int64
	read  int64 // bytes handed to the handler
	held  int64 // bytes taken from the budget
	err   error
	// announced is the Content-Length of the request, -1 without one: a body
	// that announces more than the limit is refused before it is read.
	announced int64
	// ended is set once the body was read to its end.
	ended bool
	// share is the budget that the routes with extended limits take their
	// room from as well (bodyshare.go); nil for every other route.
	share *bodyBudget
	// spent is set once nothing more can be read of the body: it was read
	// to its end, handed over whole, or it failed.
	spent bool
	// again is the copy in memory that the handler reads in place of this
	// body, when the idempotency check has read it first.
	again *membody.Reader
}

// done reports whether the handler can read no more of the body, so that
// the room it holds stands for bytes that nobody needs: the body was read to
// its end or failed, and so was the copy that the idempotency check made.
func (g *bodyGuard) done() bool {
	return (g.spent || g.err != nil) && (g.again == nil || g.again.Len() == 0)
}

func (s *Server) guardBody(w http.ResponseWriter, r *http.Request) *bodyGuard {
	return &bodyGuard{rc: r.Body, w: w, ctx: r.Context(), srv: s, limit: s.settings.maxBodyBytes, announced: r.ContentLength}
}

func (g *bodyGuard) Read(p []byte) (int, error) {
	if g.err != nil {
		return 0, g.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if g.srv.underPressure() {
		return 0, g.overloaded()
	}
	if g.read == 0 && g.announced > g.limit {
		// Too large by its own account: refused before a byte is read.
		return 0, g.fail(&http.MaxBytesError{Limit: g.limit})
	}
	left := g.limit - g.read
	if int64(len(p)) > left+1 {
		p = p[:left+1]
	}
	n, err := g.rc.Read(p)
	if err == io.EOF {
		g.ended = true
	}
	if int64(n) > left {
		g.read = g.limit
		return int(left), g.fail(&http.MaxBytesError{Limit: g.limit})
	}
	g.read += int64(n)
	if rerr := g.reserve(g.read); rerr != nil {
		return 0, g.refuse(rerr)
	}
	if err != nil {
		g.spent = true
	}
	return n, err
}

// InMemory hands over a body that is in memory, when nothing was read of it.
func (g *bodyGuard) InMemory() ([]byte, bool, error) {
	m, ok := g.rc.(*membody.Reader)
	if g.err != nil || !ok || g.read > 0 {
		return nil, false, g.err
	}
	n := int64(m.Len())
	if n > g.limit {
		return nil, false, g.fail(&http.MaxBytesError{Limit: g.limit})
	}
	if g.srv.underPressure() {
		return nil, false, g.overloaded()
	}
	if err := g.reserve(n); err != nil {
		return nil, false, g.refuse(err)
	}
	g.read, g.spent, g.ended = n, true, true
	return m.Take(), true, nil
}

// countUnread takes room for what is in memory and was not read, which stays
// there for as long as the request does.
func (g *bodyGuard) countUnread() error {
	m, ok := g.rc.(*membody.Reader)
	if !ok || m.Len() == 0 {
		return nil
	}
	if err := g.reserve(g.read + int64(m.Len())); err != nil {
		return g.refuse(err)
	}
	return nil
}

func (g *bodyGuard) Close() error { return g.rc.Close() }

// reserve takes room in the budget for need bytes in all, a granule at a
// time, and in the share of the routes with extended limits when the route
// is one. Its error is that of take.
func (g *bodyGuard) reserve(need int64) error {
	b := g.srv.bodies
	if b == nil || need <= g.held {
		return nil
	}
	want := min((need+bodyGranule-1)/bodyGranule*bodyGranule, max(need, mostOf(g.share, b)))
	if err := takeBoth(g.ctx, g.share, b, want-g.held, g.srv.settings.queueTimeout); err != nil {
		return err
	}
	memWatch.bodies.Add(want - g.held)
	g.held = want
	return nil
}

// release gives back the room of the body once the request is answered.
func (g *bodyGuard) release() {
	if g.held > 0 {
		giveBoth(g.share, g.srv.bodies, g.held)
		memWatch.bodies.Add(-g.held)
		g.held = 0
	}
}

// reserveFile takes room in the body budget for a file of n bytes that a
// handler answers with (ServeFile), while it is written: its bytes stay in
// memory until the client has them. It waits up to HTTP_QUEUE_TIMEOUT for
// room; a file larger than the whole budget waits for all of it. On a route
// with extended limits the file takes room in their share as well, and there
// a file larger than the share takes all of it: the budget still counts the
// file whole, as on any other route, so that it is never exceeded. The room
// that the body of the same request still holds counts toward the file: the
// handler has read its body, and that room is given back only when the
// response ends, so a request that waited for both could wait forever for
// a file as large as the budget. The function it returns gives the room
// back. With no room in time, the error is ErrOverloaded, a refusal for
// memory; when ctx ends first, it is the error of ctx, which the request is
// answered with (499 for a client that left, 503 timeout when its time is
// up).
func (s *Server) reserveFile(ctx context.Context, n int64) (release func(), err error) {
	b := s.bodies
	if b == nil || n <= 0 {
		return func() {}, nil
	}
	share := s.shareOf(ctx)
	n = min(n, b.max)
	fromShare := int64(0)
	if share != nil {
		fromShare = min(n, share.max)
	}
	if ri := info(ctx); ri != nil && ri.body != nil {
		n -= ri.body.held
		fromShare = max(fromShare-ri.body.held, 0)
	}
	if n <= 0 {
		return func() {}, nil
	}
	if err := takeEach(ctx, share, b, fromShare, n, s.settings.queueTimeout); err != nil {
		if errors.Is(err, errNoRoom) {
			memWatch.refused.Add(1)
			return nil, ErrOverloaded
		}
		return nil, err
	}
	memWatch.bodies.Add(n)
	return func() {
		b.give(n)
		if fromShare > 0 {
			share.give(fromShare)
		}
		memWatch.bodies.Add(-n)
	}, nil
}

// refuse stops the body when reserve fails: for memory (errNoRoom), as
// overloaded does; or because the request's context ended, with its error,
// which is no refusal for memory and is answered as the context says (499
// for a client that left).
func (g *bodyGuard) refuse(err error) error {
	if errors.Is(err, errNoRoom) {
		return g.overloaded()
	}
	return g.fail(err)
}

// overloaded stops the body for memory: the request gets 503 overloaded and
// its connection is closed, which frees what the system holds for it.
func (g *bodyGuard) overloaded() error {
	memWatch.refused.Add(1)
	return g.fail(ErrOverloaded)
}

func (g *bodyGuard) fail(err error) error {
	g.err = err
	// The rest of the body is not read: closing the connection is cheaper
	// than draining it.
	g.w.Header().Set("Connection", "close")
	return err
}

// ───────────────────────────── connections ─────────────────────────────

// bufferListener sets the buffers the operating system keeps for each
// connection it accepts. Unset, they grow to several MiB per connection
// with a client that sends faster than the server reads, or reads slower
// than it writes.
type bufferListener struct {
	net.Listener
	size int
}

func (l bufferListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if b, ok := c.(interface {
		SetReadBuffer(int) error
		SetWriteBuffer(int) error
	}); ok {
		_ = b.SetReadBuffer(l.size)
		_ = b.SetWriteBuffer(l.size)
	}
	return c, nil
}

// logMemory tells at startup how the server keeps within its memory.
func (s *Server) logMemory() {
	p := s.mem
	if p.usage == nil || p.limit <= 0 {
		return
	}
	goLimit := "GOMEMLIMIT"
	if p.goLimit > 0 {
		goLimit = strconv.FormatInt(p.goLimit, 10)
	} else if v := debug.SetMemoryLimit(-1); v != math.MaxInt64 {
		goLimit = strconv.FormatInt(v, 10)
	}
	s.settings.logger.Info("dovela: memory guard on", "limit", p.limit, "from", p.source, "go_limit", goLimit,
		"max_connections", p.conns, "max_streams", s.settings.streams.max, "body_memory", p.body, "socket_buffer", p.socket)
}
