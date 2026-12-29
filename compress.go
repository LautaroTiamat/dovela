package dovela

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Compression (HTTP_COMPRESSION): a JSON body that internal/respond
// announced (response.go) is sent compressed with gzip when the client
// accepts it and nothing in the request or the response forbids it. The
// header of such a response is held back until its body comes, because the
// body decides the headers: Content-Encoding and Content-Length when it is
// compressed, and Vary.
//
// Compressing a response that holds a secret next to text that an attacker
// chose reveals the secret through the size of the response (BREACH), when
// the attacker can make the victim send requests. From a web page that takes
// a credential that the browser attaches by itself, so a request with one is
// never answered compressed: a cookie that the endpoint reads, a client
// certificate, or an Authorization header that is not a bearer token.

const (
	// defaultCompressionMin, minCompressionMin and maxCompressionMin are the
	// default and the bounds of HTTP_COMPRESSION_MIN_BYTES.
	defaultCompressionMin = 1 << 10
	minCompressionMin     = 256
	maxCompressionMin     = 1 << 20
	// compressorBytes is the memory that one gzip writer holds once it has
	// been used, rounded up (1.17 MiB with Go 1.26, less with Go 1.27).
	compressorBytes = 5 << 18
	// maxCompressors is the most responses compressed at once, and
	// memCompressShare the part of the memory limit that their writers may
	// take together.
	maxCompressors   = 16
	memCompressShare = 16
	// maxAcceptCodings is how many codings of Accept-Encoding are read; a
	// request that lists more is answered without compression.
	maxAcceptCodings = 32
	// maxGzipPadding is the longest comment added to the gzip header.
	maxGzipPadding = 64
	// gzipBudgetShare is the part of the body budget that the compressed
	// copies of large bodies may take together: the rest stays for the
	// bodies of requests, whatever slow readers of compressed responses do.
	gzipBudgetShare = 4
	// minGzipBuffer is the first size of the buffer of a compressed body.
	minGzipBuffer = 4 << 10
)

// withCompression turns on the compression of JSON responses of at least
// min bytes (0: 1024).
func withCompression(min int) Option {
	return func(s *settings) {
		switch {
		case min == 0:
			min = defaultCompressionMin
		case min < minCompressionMin || min > maxCompressionMin:
			s.errs = append(s.errs, fmt.Errorf("dovela: HTTP_COMPRESSION_MIN_BYTES must be from %d to %d", minCompressionMin, maxCompressionMin))
			return
		}
		s.compression, s.compressionMin = true, min
	}
}

// compressors is how many responses the server compresses at once: one for
// each processor, at most maxCompressors, and no more than fit in
// 1/memCompressShare of the memory limit, when it is known. A response that
// finds every compressor busy is sent as it is, which bounds both the memory
// and the processor time that compression takes. 0 without compression, or
// when the limit has no room for one.
func (s *settings) compressors(limit int64) int {
	if !s.compression {
		return 0
	}
	n := min(runtime.GOMAXPROCS(0), maxCompressors)
	if limit > 0 {
		n = min(n, int(limit/memCompressShare/compressorBytes))
	}
	return n
}

// compressorMemory is the part of the memory limit that the compressors
// take, which planMemory leaves out of what it shares among connections.
func (s *settings) compressorMemory(limit int64) int64 {
	return int64(s.compressors(limit)) * compressorBytes
}

// gzipPool holds the gzip writers of a server: a fixed number of them, made
// when first used and kept.
type gzipPool struct {
	free chan *gzip.Writer
}

func newGzipPool(n int) *gzipPool {
	p := &gzipPool{free: make(chan *gzip.Writer, n)}
	for range n {
		p.free <- nil
	}
	return p
}

// gzipBodies holds the compressed bodies whose buffers are small.
var gzipBodies = sync.Pool{New: func() any { return new(gzipBody) }}

// errNotSmaller stops a compression whose output reaches the size of its
// input, and errNoGzipRoom one whose output finds no room in the budget.
var (
	errNotSmaller = errors.New("dovela: the compressed body is not smaller")
	errNoGzipRoom = errors.New("dovela: no room for the compressed body")
)

// gzipBody is a compressed body, held until it is written. Its buffer grows
// by doubling, never past the size that the output must stay under. From
// 64 KiB on, the whole buffer is counted in the body budget before it is
// made, so the budget always covers what is held.
type gzipBody struct {
	b    []byte
	max  int // the output must not be longer
	srv  *Server
	held int64 // room taken in the body budget: the capacity of b
}

func (g *gzipBody) Write(p []byte) (int, error) {
	need := len(g.b) + len(p)
	if need > g.max {
		return 0, errNotSmaller
	}
	if need > cap(g.b) {
		size := min(max(2*cap(g.b), need, minGzipBuffer), g.max)
		if !g.reserve(int64(size)) {
			return 0, errNoGzipRoom
		}
		grown := make([]byte, len(g.b), size)
		copy(grown, g.b)
		g.b = grown
	}
	g.b = append(g.b, p...)
	return len(p), nil
}

// reserve takes room in the body budget for a buffer of size bytes in all,
// without waiting. Up to 64 KiB nothing is taken. The compressed copies of
// a server take at most 1/gzipBudgetShare of the budget together.
func (g *gzipBody) reserve(size int64) bool {
	b := g.srv.bodies
	if b == nil || size <= budgetedResponse {
		return true
	}
	more := size - g.held
	if g.srv.gzipHeld.Add(more) > b.max/gzipBudgetShare || b.take(context.Background(), more, 0) != nil {
		g.srv.gzipHeld.Add(-more)
		return false
	}
	memWatch.bodies.Add(more)
	g.held = size
	return true
}

// release gives back the buffer, and the room it took in the body budget.
func (g *gzipBody) release() {
	if g.held > 0 {
		g.srv.bodies.give(g.held)
		g.srv.gzipHeld.Add(-g.held)
		memWatch.bodies.Add(-g.held)
		g.held = 0
	}
	g.srv = nil
	if cap(g.b) <= budgetedResponse {
		g.b = g.b[:0]
		gzipBodies.Put(g)
	}
}

// compress returns b compressed with gzip, or nil when it is to be sent as
// it is: the result is not smaller, every compressor is busy, or the result
// is large and the body budget has no room for it. A compressed body whose
// buffer is over 64 KiB takes room in the body budget, when there is one,
// until it is written: it stays in memory next to the original for as long
// as the client takes to read it. These copies take at most a quarter of the
// budget together, so that slow readers of compressed responses cannot use
// up the room of request bodies.
//
// The gzip header carries a comment of random length, so that the size of
// the response does not tell the exact size of the compressed body. It adds
// noise that many requests can average out: it raises the cost of what the
// rules of mayCompress do not see, and replaces none of them.
func (s *Server) compress(b []byte) *gzipBody {
	var zw *gzip.Writer
	select {
	case zw = <-s.gzip.free:
	default:
		return nil
	}
	g := gzipBodies.Get().(*gzipBody)
	g.b, g.max, g.srv = g.b[:0], len(b)-1, s
	if zw == nil {
		zw, _ = gzip.NewWriterLevel(g, gzip.BestSpeed) // the level is valid
	} else {
		zw.Reset(g)
	}
	zw.Comment = gzipPadding()
	_, err := zw.Write(b)
	if err == nil {
		err = zw.Close()
	}
	zw.Reset(io.Discard) // keeps nothing of the response
	s.gzip.free <- zw
	if err != nil {
		g.release()
		return nil
	}
	return g
}

// gzipPad is what the comment of a gzip header is cut from.
var gzipPad = strings.Repeat("x", maxGzipPadding)

// gzipPadding returns a comment of 1 to 64 bytes, of a length drawn from the
// random source of the system.
func gzipPadding() string {
	var b [1]byte
	_, _ = rand.Read(b[:]) // never fails
	return gzipPad[:1+int(b[0])%maxGzipPadding]
}

// mayCompress reports whether the request of w, and the status of its
// response, allow a compressed body. Not for a partial response or a request
// for one (Range): the ranges are of the bytes as they are. And not for a
// request with a credential that a browser attaches by itself (BREACH): a
// client certificate, an Authorization header that is not a bearer token
// (Basic, Digest, Negotiate), or an endpoint that reads cookies.
func (w *statusWriter) mayCompress(status int) bool {
	r := w.r
	if status == http.StatusPartialContent || len(r.Header["Range"]) > 0 || hasClientCert(r) {
		return false
	}
	for _, a := range r.Header["Authorization"] {
		if scheme, _, _ := strings.Cut(strings.TrimLeft(a, " \t"), " "); !strings.EqualFold(scheme, "Bearer") {
			return false
		}
	}
	if ri := info(r.Context()); ri != nil && w.s.cookieRoutes[ri.route] {
		return false
	}
	return true
}

// hold keeps back the header of the body that AdmitBody noted, until its
// Write. It reports false for any other header, which is written as it is:
// a response that started already, or another status than the one announced.
// The 304 of a conditional request, which answers in place of that body,
// gets the Vary that the body would have had (RFC 9110, 15.4.5), and nothing
// else of it is touched.
func (w *statusWriter) hold(code int) bool {
	w.announced = false
	if w.wrote || code != w.bodyStatus {
		if h := w.ResponseWriter.Header(); !w.wrote && code == http.StatusNotModified && !sentAsItIs(h) {
			addVary(h, "Accept-Encoding")
		}
		return false
	}
	w.held, w.status, w.wrote = true, code, true
	return true
}

// sentAsItIs reports whether a response with the headers h is never
// compressed, whatever the client accepts, so that it does not depend on
// Accept-Encoding:
//
//   - it has a coding already, or is a part of a body (Content-Range);
//   - it has a strong ETag, which names these very bytes: a client sends it
//     back in If-Match, and a compressed body would need another tag;
//   - it carries a digest of its bytes (Content-Digest, Repr-Digest, and the
//     older Digest and Content-MD5), which compression would make false;
//   - its handler forbids changes with Cache-Control: no-transform.
func sentAsItIs(h http.Header) bool {
	if len(h["Content-Encoding"]) > 0 || len(h["Content-Range"]) > 0 || len(h["Content-Digest"]) > 0 ||
		len(h["Repr-Digest"]) > 0 || len(h["Digest"]) > 0 || len(h["Content-Md5"]) > 0 {
		return true
	}
	for _, t := range h["Etag"] {
		if !strings.HasPrefix(strings.TrimLeft(t, " \t"), "W/") {
			return true
		}
	}
	for _, v := range h["Cache-Control"] {
		for d := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(d), "no-transform") {
				return true
			}
		}
	}
	return false
}

// FlushError sends what the response has so far, for http.ResponseController
// and the event streams, which reach it before Unwrap. A response that was
// flushed may have sent its header: a body that comes later is written as it
// is, never compressed under a header that does not say so.
func (w *statusWriter) FlushError() error {
	if w.held {
		w.flushHeld()
	}
	w.flushed = true
	switch f := w.ResponseWriter.(type) {
	case interface{ FlushError() error }:
		return f.FlushError()
	case http.Flusher:
		f.Flush()
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// flushHeld writes the header that hold kept back, as it is.
func (w *statusWriter) flushHeld() {
	w.held = false
	w.ResponseWriter.WriteHeader(w.status)
}

// writeHeld writes the header that hold kept back and the body b, compressed
// when the response allows it and the client accepts gzip. The response
// allows it when b is the whole body that was announced and nothing in its
// headers says that it goes as it is (sentAsItIs). Such a response depends
// on Accept-Encoding, compressed or not, and says so in Vary. A compressed
// one has the length of the compressed bytes.
func (w *statusWriter) writeHeld(b []byte) (int, error) {
	h := w.ResponseWriter.Header()
	if len(b) != w.bodySize || sentAsItIs(h) {
		w.flushHeld()
		return w.Write(b)
	}
	addVary(h, "Accept-Encoding")
	var z *gzipBody
	if acceptsGzip(w.r.Header["Accept-Encoding"]) && !w.s.underPressure() {
		z = w.s.compress(b)
	}
	if z == nil {
		w.flushHeld()
		return w.Write(b)
	}
	defer z.release()
	h["Content-Encoding"] = []string{"gzip"}
	h["Content-Length"] = []string{strconv.Itoa(len(z.b))}
	w.flushHeld()
	n, err := w.ResponseWriter.Write(z.b)
	w.bytes += int64(n)
	if err != nil {
		return 0, err
	}
	return len(b), nil
}

// addVary adds name to the Vary header of h, unless it is there or Vary is
// "*" already.
func addVary(h http.Header, name string) {
	for _, v := range h["Vary"] {
		for t := range strings.SplitSeq(v, ",") {
			if t = strings.TrimSpace(t); t == "*" || strings.EqualFold(t, name) {
				return
			}
		}
	}
	h["Vary"] = append(slices.Clip(h["Vary"]), name)
}

// acceptsGzip reports whether a request with these Accept-Encoding values
// accepts a response compressed with gzip (RFC 9110, 12.5.3): it lists gzip
// with a weight over 0, or does not list gzip and lists "*" with a weight
// over 0. In doubt it says no, and the response is sent as it is, which
// every client reads: a coding listed twice with different answers, a weight
// that is not a number from 0 to 1 with at most three decimals, any other
// parameter, or more than maxAcceptCodings codings. x-gzip is not taken as
// gzip.
func acceptsGzip(values []string) bool {
	const (
		unset = iota
		yes
		no
	)
	gz, star, seen := unset, unset, 0
	for _, v := range values {
		for v != "" {
			var el string
			el, v, _ = strings.Cut(v, ",")
			name, weight, weighted := strings.Cut(el, ";")
			name = strings.Trim(name, " \t")
			if name == "" && !weighted {
				continue // an empty element of the list
			}
			if seen++; seen > maxAcceptCodings {
				return false
			}
			var which *int
			switch {
			case strings.EqualFold(name, "gzip"):
				which = &gz
			case name == "*":
				which = &star
			default:
				continue
			}
			if (!weighted || positiveWeight(weight)) && *which != no {
				*which = yes
			} else {
				*which = no
			}
		}
	}
	return gz == yes || gz == unset && star == yes
}

// positiveWeight reports whether weight, the text after the ";" of an
// element of Accept-Encoding, is a weight over 0: "q=" and a number over 0,
// up to 1, with at most three decimals.
func positiveWeight(weight string) bool {
	weight = strings.Trim(weight, " \t")
	if len(weight) < 3 || weight[0] != 'q' && weight[0] != 'Q' || weight[1] != '=' {
		return false
	}
	q := weight[2:]
	if len(q) > 5 || len(q) > 1 && q[1] != '.' {
		return false
	}
	switch q[0] {
	case '1':
		for i := 2; i < len(q); i++ {
			if q[i] != '0' {
				return false
			}
		}
		return true
	case '0':
		positive := false
		for i := 2; i < len(q); i++ {
			if q[i] < '0' || q[i] > '9' {
				return false
			}
			positive = positive || q[i] != '0'
		}
		return positive
	}
	return false
}
