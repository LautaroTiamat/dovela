package dovela

import (
	"bytes"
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
// compressed, a weak ETag, and Vary.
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

// gzipBuffers holds the buffers of compressed bodies, the small ones.
var gzipBuffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// errNotSmaller stops a compression whose output reaches the size of its
// input.
var errNotSmaller = errors.New("dovela: the compressed body is not smaller")

// cappedBuffer is a buffer that refuses to grow past max bytes.
type cappedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		return 0, errNotSmaller
	}
	return c.buf.Write(p)
}

// gzipBody is a compressed body, held until it is written.
type gzipBody struct {
	buf  *bytes.Buffer
	srv  *Server
	held int64 // room taken in the body budget
}

// release gives back the buffer, and the room it took in the body budget.
func (g *gzipBody) release() {
	if g.held > 0 {
		g.srv.bodies.give(g.held)
		memWatch.bodies.Add(-g.held)
	}
	if g.buf.Cap() <= budgetedResponse {
		gzipBuffers.Put(g.buf)
	}
}

// compress returns b compressed with gzip, or nil when it is to be sent as
// it is: the result is not smaller, every compressor is busy, or the result
// is large and the body budget has no room for it. A compressed body over
// 64 KiB takes room in the body budget, when there is one, until it is
// written: it stays in memory next to the original for as long as the
// client takes to read it.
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
	buf := gzipBuffers.Get().(*bytes.Buffer)
	buf.Reset()
	out := &cappedBuffer{buf: buf, max: len(b) - 1}
	if zw == nil {
		zw, _ = gzip.NewWriterLevel(out, gzip.BestSpeed) // the level is valid
	} else {
		zw.Reset(out)
	}
	zw.Comment = gzipPadding()
	_, err := zw.Write(b)
	if err == nil {
		err = zw.Close()
	}
	zw.Reset(io.Discard) // keeps nothing of the response
	s.gzip.free <- zw
	g := &gzipBody{buf: buf, srv: s}
	if err != nil {
		g.release()
		return nil
	}
	if n := int64(buf.Len()); n > budgetedResponse && s.bodies != nil {
		if s.bodies.take(context.Background(), n, 0) != nil {
			g.release()
			return nil
		}
		memWatch.bodies.Add(n)
		g.held = n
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
// a response that started already, or another status than the one announced
// (the 304 of a conditional request, which is never touched).
func (w *statusWriter) hold(code int) bool {
	w.announced = false
	if w.wrote || code != w.bodyStatus {
		return false
	}
	w.held, w.status, w.wrote = true, code, true
	return true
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
// allows it when it has no Content-Encoding and no Content-Range, and b is
// the whole body that was announced. Such a response depends on
// Accept-Encoding, compressed or not, and says so in Vary. A compressed one
// has the length of the compressed bytes, and its strong ETag becomes weak:
// the bytes are no longer the ones that the validator named.
func (w *statusWriter) writeHeld(b []byte) (int, error) {
	h := w.ResponseWriter.Header()
	if len(b) != w.bodySize || len(h["Content-Encoding"]) > 0 || len(h["Content-Range"]) > 0 {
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
	h["Content-Length"] = []string{strconv.Itoa(z.buf.Len())}
	weakenETag(h)
	w.flushHeld()
	n, err := w.ResponseWriter.Write(z.buf.Bytes())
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

// weakenETag makes a strong ETag of h weak ("abc" becomes W/"abc"). A weak
// one stays as it is.
func weakenETag(h http.Header) {
	strong := func(t string) bool { return strings.HasPrefix(t, `"`) }
	tags := h["Etag"]
	if !slices.ContainsFunc(tags, strong) {
		return
	}
	weak := make([]string, len(tags)) // a new slice: the old one may be the handler's
	for i, t := range tags {
		if strong(t) {
			t = "W/" + t
		}
		weak[i] = t
	}
	h["Etag"] = weak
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
