package dovela

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/respond"
)

// The JSON bodies that the server writes for HTTP clients (the results of
// handlers, the problem documents and the replays of stored responses) can be
// capped (HTTP_MAX_RESPONSE_BYTES), counted in the memory budget while they
// are written (HTTP_RESPONSE_BUDGET) and compressed (HTTP_COMPRESSION,
// compress.go). All three are off by default, and then nothing in this file
// runs for a response.
//
// internal/respond announces each body to the statusWriter of the request
// before anything is written (respond.Admitter): its status, media type and
// size. The response of an invocation (Server.Invoke, gRPC, a consumed
// message), of a simulation or of a request sent from the docs is never
// announced: its transport has its own bounds, and nobody reads it slowly.
// Files (HTTP_MAX_FILE_BYTES), event streams, WebSockets and what a handler
// writes by itself are not announced either.

const (
	// minMaxResponseBytes is the smallest HTTP_MAX_RESPONSE_BYTES: bodies up
	// to this size are the small ones that every budget leaves out.
	minMaxResponseBytes = 64 << 10
	// budgetedResponse is the size over which a body takes room in the
	// budget with HTTP_RESPONSE_BUDGET: the size up to which
	// internal/respond reuses its buffers.
	budgetedResponse = 64 << 10
	// problemType is the media type of the problem documents, by which
	// they are told apart: an error is always written.
	problemType = "application/problem+json"
)

// withMaxResponseBytes caps the JSON bodies of responses (0: no cap).
func withMaxResponseBytes(n int64) Option {
	return func(s *settings) {
		if n != 0 && n < minMaxResponseBytes {
			s.errs = append(s.errs, fmt.Errorf("dovela: HTTP_MAX_RESPONSE_BYTES must be 0 (no cap) or at least %d", minMaxResponseBytes))
			return
		}
		s.maxResponseBytes = n
	}
}

// withResponseBudget makes large JSON bodies take room in the body budget
// while they are written, waiting up to wait for it (HTTP_QUEUE_TIMEOUT,
// with or without HTTP_MAX_IN_FLIGHT: the handler has run, and a short wait
// costs less than a refusal).
func withResponseBudget(wait time.Duration) Option {
	return func(s *settings) {
		if wait < 0 {
			s.errs = append(s.errs, errors.New("dovela: HTTP_QUEUE_TIMEOUT must not be negative"))
			return
		}
		s.responseBudget, s.responseWait = true, wait
	}
}

// responseOptions are the options of the settings of this file, of
// compress.go and of drain.go. HTTP_COMPRESSION_MIN_BYTES is passed, and so
// checked, only with HTTP_COMPRESSION.
func (h HTTPSettings) responseOptions() []Option {
	opts := []Option{withConnectionsDrainAt(h.ConnectionsDrainAt), withMaxResponseBytes(h.MaxResponseBytes)}
	if h.ResponseBudget {
		opts = append(opts, withResponseBudget(max(h.QueueTimeout, 0)))
	}
	if h.Compression {
		opts = append(opts, withCompression(h.CompressionMinBytes))
	}
	return opts
}

// checkResponses applies the rules of the settings of responseOptions.
func (s Settings) checkResponses() []error {
	m := responseMessages[lang.English]
	if t, ok := responseMessages[s.Language]; ok {
		m = t
	}
	var errs []error
	h := s.HTTP
	if n := h.ConnectionsDrainAt; n != 0 && (n < minDrainAt || n > maxDrainAt) {
		errs = append(errs, errors.New(m["drainAt"]))
	}
	if n := h.MaxResponseBytes; n != 0 && n < minMaxResponseBytes {
		errs = append(errs, errors.New(m["maxResponseBytes"]))
	}
	if n := h.CompressionMinBytes; h.Compression && n != 0 && (n < minCompressionMin || n > maxCompressionMin) {
		errs = append(errs, errors.New(m["compressionMin"]))
	}
	return errs
}

var responseMessages = map[string]map[string]string{
	lang.English: {
		"drainAt":          "HTTP_CONNECTIONS_DRAIN_AT must be 0 (off) or from 50 to 99",
		"maxResponseBytes": "HTTP_MAX_RESPONSE_BYTES must be 0 (no cap) or at least 65536",
		"compressionMin":   "HTTP_COMPRESSION_MIN_BYTES must be from 256 to 1048576",
	},
	lang.Spanish: {
		"drainAt":          "HTTP_CONNECTIONS_DRAIN_AT debe ser 0 (apagado) o estar entre 50 y 99",
		"maxResponseBytes": "HTTP_MAX_RESPONSE_BYTES debe ser 0 (sin tope) o al menos 65536",
		"compressionMin":   "HTTP_COMPRESSION_MIN_BYTES debe estar entre 256 y 1048576",
	},
}

// shapesResponses reports whether the server caps, counts or compresses its
// responses, so that their bodies must be announced.
func (s *settings) shapesResponses() bool {
	return s.maxResponseBytes > 0 || s.responseBudget || s.compression
}

// planResponses prepares, in New, what the settings of responses need, and
// refuses compression that the memory limit cannot cover.
func (s *Server) planResponses() error {
	st := &s.settings
	if st.compression {
		n := st.compressors(s.mem.limit)
		if n < 1 {
			return fmt.Errorf("dovela: HTTP_COMPRESSION needs %d bytes of memory for a compressor, more than 1/%d of the memory limit (%d): raise the limit to %d or more (MEMORY_LIMIT or the container), or turn HTTP_COMPRESSION off",
				compressorBytes, memCompressShare, s.mem.limit, int64(memCompressShare)*compressorBytes)
		}
		s.gzip = newGzipPool(n)
		s.cookieRoutes = map[string]bool{}
		for i := range s.manifest.Endpoints {
			if ep := &s.manifest.Endpoints[i]; ep.ReadsCookies() {
				s.cookieRoutes[ep.ID] = true
			}
		}
	}
	if st.shapesResponses() {
		respond.EnableAdmission()
	}
	return nil
}

// responseWarnings logs the settings of responses and of draining that have
// no effect as they are.
func (s *Server) responseWarnings() {
	st := &s.settings
	if st.responseBudget && s.bodies == nil {
		st.logger.Warn("dovela: HTTP_RESPONSE_BUDGET has no effect without a budget of request bodies: set HTTP_BODY_MEMORY, or MEMORY_LIMIT, or run with a container memory limit")
	}
	if st.drainAt > 0 && s.mem.conns == 0 {
		st.logger.Warn("dovela: HTTP_CONNECTIONS_DRAIN_AT has no effect without a cap on connections: set HTTP_MAX_CONNECTIONS, or MEMORY_LIMIT, or run with a container memory limit")
	}
}

// shaping is what a statusWriter holds for a response that the server caps,
// counts or compresses.
type shaping struct {
	// s and r are the server and the request; nil when nothing of this file
	// applies to the response.
	s *Server
	r *http.Request
	// reserved gives back the room that the body holds in the budget.
	reserved func()
	// announced: the next WriteHeader (of bodyStatus) and Write (of bodySize
	// bytes) carry a body that may be compressed. held: that WriteHeader
	// came, and is kept back until the Write.
	announced  bool
	held       bool
	bodyStatus int
	bodySize   int
	// flushed: the handler flushed the response by itself (FlushError), so
	// its header may be on its way and no body is compressed any more.
	flushed bool
}

// shape makes sw announce-aware for a request that an HTTP client sent. The
// requests that the docs send for a reader are left out, like invocations.
func (s *Server) shape(sw *statusWriter, r *http.Request) {
	if r.Context().Value(hostCheckedKey{}) == nil {
		sw.s, sw.r = s, r
	}
}

// AdmitBody implements respond.Admitter. It refuses a JSON body over
// HTTP_MAX_RESPONSE_BYTES, takes room in the body budget for a large one
// (HTTP_RESPONSE_BUDGET), and notes a body that may be compressed. Problem
// documents are neither refused nor counted. A HEAD request, and a status
// that carries no body, announce nothing.
func (w *statusWriter) AdmitBody(status int, contentType string, size int) (release func(), err error) {
	s := w.s
	if s == nil || w.wrote || w.r.Method == http.MethodHead || !bodyStatus(status) || !jsonBody(contentType) {
		return nil, nil
	}
	w.unadmit() // of a body announced before and never written
	st := &s.settings
	if contentType != problemType {
		if st.maxResponseBytes > 0 && int64(size) > st.maxResponseBytes {
			return nil, fmt.Errorf("dovela: response of %d bytes is over HTTP_MAX_RESPONSE_BYTES (%d)", size, st.maxResponseBytes)
		}
		if st.responseBudget && s.bodies != nil && size > budgetedResponse {
			if w.reserved, err = s.reserveResponse(w.r.Context(), int64(size)); err != nil {
				return nil, err
			}
		}
	}
	if st.compression && size >= st.compressionMin && !w.flushed && w.mayCompress(status) {
		w.announced, w.bodyStatus, w.bodySize = true, status, size
	}
	if w.reserved == nil && !w.announced {
		return nil, nil
	}
	return w.unadmit, nil
}

// unadmit forgets the announced body and gives back its room in the budget.
func (w *statusWriter) unadmit() {
	w.announced = false
	if free := w.reserved; free != nil {
		w.reserved = nil
		free()
	}
}

// finish ends the response when the request is over: a header still held is
// written, and room still taken is given back, also after a panic.
func (w *statusWriter) finish() {
	if w.s == nil {
		return
	}
	if w.held {
		w.flushHeld()
	}
	w.unadmit()
}

// reserveResponse takes room in the body budget for a JSON body of n bytes
// while it is written: its bytes stay in memory until the client has them.
// It waits up to HTTP_QUEUE_TIMEOUT for room; a body larger than the whole
// budget waits for all of it. The function it returns gives the room back.
// With no room in time, the error is ErrOverloaded, a refusal for memory;
// when ctx ends first, it is the error of ctx.
//
// The body of the request holds room of its own until the request ends. Once
// that body was read to its end, the handler is done with it, and its room
// passes to the response: only what the response needs beyond it is taken,
// or what it does not need is given back. When that much is not free at
// once, the room of the body is given back first, and the response waits for
// its whole size holding nothing. Requests that waited for more room while
// they held some would wait for each other, and all be refused after their
// handlers ran. A body that can still be read keeps its room, and counts
// toward the response as it does toward a file (reserveFile).
//
// On a route with extended limits the response takes room in their share as
// well, as a file does (reserveFile): at most the whole share, and its true
// size from the budget.
func (s *Server) reserveResponse(ctx context.Context, n int64) (release func(), err error) {
	b := s.bodies
	if b == nil || n <= 0 {
		return func() {}, nil
	}
	n = min(n, b.max)
	share, fromShare := s.shareOf(ctx), int64(0)
	if share != nil {
		fromShare = min(n, share.max)
	}
	held := func(fromShare, n int64) func() {
		return func() {
			giveEach(share, b, fromShare, n)
			memWatch.bodies.Add(-n)
		}
	}
	if ri := info(ctx); ri != nil && ri.body != nil && ri.body.held > 0 {
		g := ri.body
		have, haveShare := g.held, int64(0)
		if g.share != nil {
			haveShare = have // the body took the same from both
		}
		if !g.done() {
			// Still being read: it keeps its room.
			n, fromShare = n-have, max(fromShare-haveShare, 0)
			if n <= 0 {
				return func() {}, nil
			}
		} else {
			g.held = 0 // the response owns that room from here on
			moreShare, more := max(fromShare-haveShare, 0), max(n-have, 0)
			if moreShare == 0 && more == 0 || takeEach(ctx, share, b, moreShare, more, 0) == nil {
				giveEach(g.share, b, max(haveShare-fromShare, 0), max(have-n, 0))
				memWatch.bodies.Add(n - have)
				return held(fromShare, n), nil
			}
			giveEach(g.share, b, haveShare, have)
			memWatch.bodies.Add(-have)
		}
	}
	if err := takeEach(ctx, share, b, fromShare, n, s.settings.responseWait); err != nil {
		if errors.Is(err, errNoRoom) {
			memWatch.refused.Add(1)
			return nil, ErrOverloaded
		}
		return nil, err
	}
	memWatch.bodies.Add(n)
	return held(fromShare, n), nil
}

// bodyStatus reports whether a response with the status carries a body that
// the server may cap or compress.
func bodyStatus(status int) bool {
	return status >= 200 && status <= 999 && status != http.StatusNoContent && status != http.StatusResetContent && status != http.StatusNotModified
}

// jsonBody reports whether contentType is JSON: application/json or a type
// with the +json suffix (application/problem+json, a vendor type), whatever
// its parameters.
func jsonBody(contentType string) bool {
	if i := strings.IndexByte(contentType, ';'); i >= 0 {
		contentType = contentType[:i]
	}
	contentType = strings.TrimSpace(contentType)
	const app = "application/"
	if len(contentType) <= len(app) || !strings.EqualFold(contentType[:len(app)], app) {
		return false
	}
	sub := contentType[len(app):]
	return strings.EqualFold(sub, "json") || len(sub) > len("+json") && strings.EqualFold(sub[len(sub)-len("+json"):], "+json")
}

// replayType is the media type under which a stored response is announced:
// the one of its JSON body, or "" for a file (it names itself with
// Content-Disposition), which is never capped, counted or compressed.
func replayType(h http.Header) string {
	if len(h["Content-Disposition"]) > 0 {
		return ""
	}
	return h.Get("Content-Type")
}

// KeepRefused implements respond.Keeper: the server refused the body of the
// response that the handler produced, so the client gets an error, but the
// operation ran. The recorder keeps that response as the result of the key,
// within the bounds of any stored response, and a retry gets it instead of
// running the operation again. header holds what the handler chose for the
// response and is not in the header of the writer.
func (rw *idempotencyRecorder) KeepRefused(status int, contentType string, header http.Header, body []byte) {
	if rw.wrote || rw.kept {
		return
	}
	h := rw.Header()
	kept := http.Header{}
	for _, k := range rw.keep {
		// As rt.WriteResponse merges them: each replaces what the response
		// had, except Vary, which is added to.
		vs, replaced := h[k], k == "Vary"
		for hk, hv := range header {
			if http.CanonicalHeaderKey(hk) != k {
				continue
			}
			if !replaced {
				vs, replaced = nil, true
			}
			vs = append(slices.Clip(vs), hv...)
		}
		if len(vs) > 0 {
			kept[k] = slices.Clone(vs)
		}
	}
	kept["Content-Type"] = []string{contentType}
	rw.status, rw.header, rw.kept = status, kept, true
	limit := int64(maxIdempotentResponseBytes)
	if rw.srv != nil {
		limit = rw.srv.settings.idempotencyCap()
	}
	if int64(len(body)) > limit {
		// Too large to store: the key gets a record that the operation
		// ran instead (recordUnsent).
		rw.overflow = true
		return
	}
	// No copy, and so no room to ask for where the server has just found
	// none: the encoded body exists already, and internal/respond leaves it
	// to the Keeper.
	rw.body = *bytes.NewBuffer(body)
}
