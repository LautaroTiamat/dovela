package dovela

import (
	"bytes"
	"container/heap"
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/clientkey"
	"github.com/LautaroTiamat/dovela/internal/membody"
	"github.com/LautaroTiamat/dovela/internal/respond"
	"github.com/LautaroTiamat/dovela/internal/secretname"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/rt"
)

// Idempotency keys: a client that sends a POST or PATCH with an
// Idempotency-Key header and does not get an answer (a timeout, a dropped
// connection) can send the same request again with the same key. The
// operation runs once: the retry gets the stored response, with
// Idempotent-Replayed: true, instead of creating a second order or charging
// twice.
//
// WithIdempotency turns it on; requests without the header behave as before.

// IdempotencyStore keeps the outcome of the requests sent with an
// Idempotency-Key (see WithIdempotency). It must be safe for concurrent use;
// a store shared by several replicas, such as the one of
// contrib/redisdovela, must make Begin atomic.
//
// Keys are opaque, at most 64 characters; Dovela derives them from the
// caller, the operation and the client's key, so they reveal neither.
type IdempotencyStore interface {
	// Begin claims key for the request described by claim (Fingerprint and
	// Owner set, Response nil) for lockTTL, unless key is held already. When
	// it is, Begin claims nothing and returns what the store holds: a
	// request still running (Response nil) or a completed one.
	Begin(ctx context.Context, key string, claim IdempotencyEntry, lockTTL time.Duration) (existing IdempotencyEntry, claimed bool, err error)
	// Complete stores entry (its Response set) under key for ttl, if the
	// claim of entry.Owner still holds key; otherwise it does nothing.
	Complete(ctx context.Context, key string, entry IdempotencyEntry, ttl time.Duration) error
	// Release forgets key if the claim of owner still holds it, so that the
	// request can be retried.
	Release(ctx context.Context, key, owner string) error
}

// IdempotencyEntry is what an IdempotencyStore keeps under a key.
type IdempotencyEntry struct {
	// Fingerprint is the SHA-256 (hex) of the request that claimed the key:
	// its path, query and body. A retry must match it.
	Fingerprint string
	// Owner identifies the claim of the request that holds the key.
	Owner string
	// Response is the stored response once the request completed; nil while
	// it runs.
	Response *IdempotentResponse
}

// IdempotentResponse is a stored response, replayed to retries.
type IdempotentResponse struct {
	// Status is the HTTP status of the response.
	Status int
	// Header holds the headers worth replaying (Content-Type, Location,
	// ETag, the endpoint's documented headers…), never Set-Cookie.
	Header http.Header
	Body   []byte
}

// Limits of idempotency.
const (
	// defaultIdempotencyTTL is how long a completed response is replayed.
	defaultIdempotencyTTL = 24 * time.Hour
	// maxIdempotencyKeyLength is the longest Idempotency-Key accepted.
	maxIdempotencyKeyLength = 255
	// maxIdempotentResponseBytes is the largest response body stored for
	// replay. A larger response is sent but not stored: its key is released
	// and a retry runs the operation again.
	maxIdempotentResponseBytes = 1 << 20
	// maxIdempotentErrorBytes is the largest body of a response other than
	// 2xx stored for replay. Error responses are cheap to provoke, so a
	// larger one is not stored: a retry runs the operation again, which a
	// refused request allows.
	maxIdempotentErrorBytes = 64 << 10
)

// Errors of idempotent requests.
var (
	// errIdempotencyKeyInvalid: the Idempotency-Key header is empty, longer
	// than 255 characters, sent twice or not printable ASCII.
	errIdempotencyKeyInvalid = fault.Invalid("invalid_idempotency_key", "The Idempotency-Key header must be 1 to 255 printable ASCII characters.")
	// errIdempotencyInProgress: a request with the same key is still
	// running; retry after Retry-After.
	errIdempotencyInProgress = fault.Conflict("idempotency_in_progress", "A request with this Idempotency-Key is still being processed. Retry later.").WithRetryAfter(time.Second)
	// errIdempotencyKeyReused: the key was used for a different request (another
	// body, path or query).
	errIdempotencyKeyReused = fault.Unprocessable("idempotency_key_reused", "This Idempotency-Key was already used for a different request.")
	// errIdempotencyResponseUnavailable: the operation of the key ran, the
	// server refused to send its response (HTTP_MAX_RESPONSE_BYTES,
	// HTTP_RESPONSE_BUDGET) and the response is too large to store. The key
	// keeps this error in its place, so that a retry does not run the
	// operation again.
	errIdempotencyResponseUnavailable = fault.Conflict("idempotency_response_unavailable", "The request with this Idempotency-Key was completed, but its response could not be sent and is too large to keep. The request was not run again.")
)

// WithIdempotency turns on Idempotency-Key support for POST and PATCH
// endpoints: a request that carries the header runs once per caller and key,
// and its retries within ttl (0: 24 hours) get the stored
// response. A nil store keeps responses in memory, bounded, which suits a
// single replica; several replicas need a shared store
// (contrib/redisdovela).
//
// Keys are scoped to the authenticated caller (anonymous callers of public
// endpoints, to their client address: the IPv4 address or the IPv6 /64, as
// the rate limit counts them) and to the operation. A retry with another
// body gets 422 idempotency_key_reused; one sent while the first still runs
// gets 409 idempotency_in_progress. Responses with status 5xx or 429, error
// responses with a body over 64 KiB, and requests that panic or whose client
// went away, are not stored: the client may retry them. Simulations from the
// docs never use the store. An endpoint with //dovela:noidempotency ignores
// the header, so every request runs. On an endpoint that reads cookies
// (cookie:"name"), the values of those cookies are part of the key. On one
// that reads the whole Cookie header (header:"Cookie", in any letter case),
// the whole header is. For anonymous callers, so are the header parameters
// that carry a credential: Authorization, Proxy-Authorization, the API key
// header, and headers whose name looks like a secret (X-Refresh-Token,
// X-Client-Secret). Other header parameters are not, so a retry that
// changes them still gets the stored response.
func WithIdempotency(store IdempotencyStore, ttl time.Duration) Option {
	return func(s *settings) {
		if ttl < 0 {
			s.errs = append(s.errs, errors.New("dovela: WithIdempotency needs a ttl >= 0"))
			return
		}
		if ttl == 0 {
			ttl = defaultIdempotencyTTL
		}
		if store == nil {
			store = NewMemoryIdempotencyStore(0, 0)
		}
		s.idempotency = &idempotencyConfig{store: store, ttl: ttl}
	}
}

type idempotencyConfig struct {
	store IdempotencyStore
	ttl   time.Duration
}

// replayedHeaders are the response headers stored for replay, besides the
// ones the endpoint documents.
var replayedHeaders = []string{"Content-Type", "Content-Language", "Content-Encoding", "Content-Location", "Location", "Etag", "Last-Modified", "Link", "Preference-Applied"}

// idempotentHandle wraps the handler of a POST or PATCH route with
// idempotency keys, or returns nil when they do not apply.
func (s *Server) idempotentHandle(r Route, opts *routeOptions) func(http.ResponseWriter, *http.Request) error {
	cfg := s.settings.idempotency
	if cfg == nil || (r.Method != http.MethodPost && r.Method != http.MethodPatch) {
		return nil
	}
	keep := slices.Clone(replayedHeaders)
	var cookies []string     // the cookies the endpoint reads: part of the key
	wholeCookie := false     // the endpoint reads the whole Cookie header: part of the key
	var credentials []string // its header parameters that carry a credential: part of the key of anonymous callers
	var uploadTypes []string // the endpoint takes a file as its body (dovela.Upload)
	if ep, ok := s.manifest.Endpoint(r.ID); ok {
		if ep.NoIdempotency {
			return nil // //dovela:noidempotency: the header is ignored
		}
		uploadTypes = ep.UploadTypes
		if len(ep.FileTypes) > 0 {
			// A replayed file keeps its name and its disposition, and the
			// policy that ServeFile chose for its type: without them, a file
			// of an active type would lose its sandbox.
			keep = append(keep, "Content-Disposition", "Content-Security-Policy", "X-Frame-Options")
		}
		for _, p := range ep.Params {
			if p.In == "cookie" {
				cookies = append(cookies, p.Name)
			}
			wholeCookie = wholeCookie || p.CookieHeader()
			raw := strings.TrimSpace(p.Name)
			if name := http.CanonicalHeaderKey(raw); p.In == "header" && !p.CookieHeader() &&
				s.credentialHeader(raw) && !slices.Contains(credentials, name) {
				credentials = append(credentials, name)
			}
		}
		for _, rep := range ep.Responses {
			for _, h := range rep.Headers {
				if c := http.CanonicalHeaderKey(h.Name); c != "Set-Cookie" && c != "X-Request-Id" && !slices.Contains(keep, c) {
					keep = append(keep, c)
				}
			}
		}
	}
	// Claims expire on their own when a replica dies mid-request; no request
	// outlives the write timeout, or the one of its endpoint. A claim never
	// ends before the time that the handler has, whatever the ttl: a retry
	// would run the handler again while the first request still runs.
	lock := max(min(s.writeBound(opts), cfg.ttl), s.handlerTimeout(opts))
	next := r.Handle
	return func(w http.ResponseWriter, req *http.Request) error {
		vals := req.Header.Values("Idempotency-Key")
		if len(vals) == 0 || sim.IsSimulation(req.Context()) {
			return next(w, req)
		}
		if len(vals) > 1 || !validIdempotencyKey(vals[0]) {
			return errIdempotencyKeyInvalid
		}
		var ct string
		if len(uploadTypes) > 0 {
			// A file of a type that the endpoint refuses is refused before
			// its body is read, and never stored.
			var err error
			if ct, err = uploadType(req.Header, uploadTypes); err != nil {
				return err
			}
		}
		body, err := readRaw(req)
		if err != nil {
			if len(uploadTypes) > 0 {
				return uploadReadError(err)
			}
			return jsonReadError(req, err)
		}
		if len(uploadTypes) > 0 && len(body) == 0 {
			// An empty upload is refused before the key is claimed, as
			// ReadUpload would refuse it, so the retry with the file runs.
			return rt.ErrBodyRequired
		}
		req = req.WithContext(req.Context())
		again := membody.New(body)
		req.Body = again
		if ri := info(req.Context()); ri != nil && ri.body != nil {
			ri.body.again = again // the room of the body stands for these bytes now
		}

		ctx := req.Context()
		key := idempotencyKey(ctx, r, vals[0], cookieInputs(req, cookies, wholeCookie), credentialInputs(req, credentials))
		fingerprint := requestFingerprint(req, body)
		if len(uploadTypes) > 0 {
			fingerprint = uploadFingerprint(req, body, ct)
		}
		claim := IdempotencyEntry{Fingerprint: fingerprint, Owner: rand.Text()}
		existing, claimed, err := cfg.store.Begin(ctx, key, claim, lock)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.idempotencyFailed(ctx, r.ID, err)
			return ErrDependencyUnavailable.WithRetryAfter(time.Second)
		}
		s.idempotencyAnswered(ctx)
		if !claimed {
			switch {
			case existing.Fingerprint != claim.Fingerprint:
				return errIdempotencyKeyReused
			case existing.Response == nil:
				return errIdempotencyInProgress
			}
			return replay(w, existing.Response)
		}

		rec := &idempotencyRecorder{ResponseWriter: w, keep: keep, srv: s, share: s.shareOf(ctx)}
		defer rec.release()
		finished := false
		defer func() {
			if !finished { // a panic: the client may retry
				s.endIdempotent(ctx, cfg, key, claim, nil)
			}
		}()
		err = next(rec, req)
		if err != nil && !rec.wrote {
			// Render the error here, so that it is stored like any response.
			s.writeError(rec, req, err)
			err = nil
		}
		finished = true
		if rec.kept && rec.overflow && rec.status < 300 {
			s.recordUnsent(req, r.ID, rec)
		}
		s.endIdempotent(ctx, cfg, key, claim, rec)
		return err
	}
}

// idempotencyFailed logs a failure of the idempotency store. While the store
// is down every request with a key fails the same way, so the first failure is
// logged and then at most one a minute, with the number of failures not logged
// in between; those are logged at debug level.
func (s *Server) idempotencyFailed(ctx context.Context, route string, err error) {
	s.idemFailing.Store(true)
	level := slog.LevelError
	if errors.Is(err, errIdempotencyStoreFull) {
		level = slog.LevelWarn // a flood of requests, not an outage
	}
	now, last := time.Now().UnixNano(), s.idemWarned.Load()
	if (last != 0 && now-last < int64(time.Minute)) || !s.idemWarned.CompareAndSwap(last, now) {
		s.idemUnlogged.Add(1)
		s.settings.logger.DebugContext(ctx, "dovela: the idempotency store failed", "route", route, "error", err, "request_id", RequestID(ctx))
		return
	}
	s.settings.logger.Log(ctx, level, "dovela: the idempotency store failed; requests with an Idempotency-Key get 503 until it answers",
		"route", route, "error", err, "request_id", RequestID(ctx), "unlogged_failures", s.idemUnlogged.Swap(0))
}

// idempotencyAnswered logs that the store answers again after failing, so the
// end of an outage shows in the log; the next failure is logged at once.
func (s *Server) idempotencyAnswered(ctx context.Context) {
	if !s.idemFailing.Load() || !s.idemFailing.CompareAndSwap(true, false) {
		return
	}
	s.idemWarned.Store(0)
	s.settings.logger.InfoContext(ctx, "dovela: the idempotency store answers again", "unlogged_failures", s.idemUnlogged.Swap(0))
}

// endIdempotent stores the response of a claimed key, or releases the key
// when the response is not worth replaying (rec nil after a panic).
func (s *Server) endIdempotent(ctx context.Context, cfg *idempotencyConfig, key string, claim IdempotencyEntry, rec *idempotencyRecorder) {
	// The client may be gone: the store is updated all the same.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var err error
	if rec == nil || (!rec.wrote && !rec.kept) || rec.unstorable() || rec.status >= 500 || rec.status == http.StatusTooManyRequests {
		err = cfg.store.Release(ctx, key, claim.Owner)
	} else {
		claim.Response = &IdempotentResponse{Status: rec.status, Header: rec.header, Body: rec.stored()}
		err = cfg.store.Complete(ctx, key, claim, cfg.ttl)
	}
	if err != nil {
		s.settings.logger.WarnContext(ctx, "dovela: the idempotency store failed to record a response", "error", err, "request_id", RequestID(ctx))
	}
}

// stored returns the body of the response for the store, which keeps it
// after the request ends: a copy of its own. A body that was kept after a
// refusal (KeepRefused) is the recorder's alone already, and is stored as it
// is, since a copy would need memory where the server has just found none.
// The exception is a body in a buffer much larger than itself, which the
// store would hold without counting it: at most 128 KiB, since larger bodies
// get a buffer of their size.
func (rw *idempotencyRecorder) stored() []byte {
	body := rw.body.Bytes()
	if !rw.kept || cap(body)-len(body) > len(body)/8 {
		return bytes.Clone(body)
	}
	return body
}

// unstorable reports whether the response is too large to be stored: over
// HTTP_IDEMPOTENCY_MAX_BYTES, or over 64 KiB when it is not a success.
func (rw *idempotencyRecorder) unstorable() bool {
	return rw.overflow || (rw.status >= 300 && rw.body.Len() > maxIdempotentErrorBytes)
}

// recordUnsent replaces a 2xx response that the server refused to send, and
// that is too large to store, by a small one that says so: 409
// idempotency_response_unavailable. The operation ran, and the client was
// told 500 or 503; without a stored result its retry would run the operation
// a second time. A response that is not a success is not replaced: over 64
// KiB it is not stored, sent or not, and the retry runs.
func (s *Server) recordUnsent(req *http.Request, route string, rec *idempotencyRecorder) {
	p, _ := s.describe(req, errIdempotencyResponseUnavailable)
	body, err := json.Marshal(p)
	if err != nil {
		return // the key is released, as for any response that is not stored
	}
	rec.status, rec.overflow = p.Status, false
	rec.header = http.Header{"Content-Type": {problemType}}
	rec.body = *bytes.NewBuffer(append(body, '\n'))
	s.settings.logger.WarnContext(req.Context(), "dovela: a response was refused and is too large to store under its Idempotency-Key: retries get 409 idempotency_response_unavailable, and the operation is not run again",
		"route", route, "request_id", RequestID(req.Context()))
}

// validIdempotencyKey: 1 to 255 printable ASCII characters.
func validIdempotencyKey(k string) bool {
	if k == "" || len(k) > maxIdempotencyKeyLength {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < 0x20 || k[i] > 0x7e {
			return false
		}
	}
	return true
}

// readRaw reads the whole body of req, within the server's size limit, and
// returns the error of the read as it is.
func readRaw(req *http.Request) ([]byte, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, nil
	}
	body, ok, err := membody.Of(req.Body)
	if err == nil && !ok {
		body, err = membody.ReadAll(req.Body, req.ContentLength, nil)
	}
	return body, err
}

// jsonReadError is the error that a client gets for a JSON body that could
// not be read.
func jsonReadError(req *http.Request, err error) error {
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		return err
	case req.Context().Err() != nil:
		return req.Context().Err()
	}
	if fe, ok := fault.As(err); ok { // out of memory
		return fe
	}
	return rt.ErrInvalidJSON
}

// idempotencyKey is the store key of a client's key: a digest of the caller,
// the operation and the key, so a key of one caller never meets another's.
// Anonymous callers are told apart by their client address, grouped as the
// rate limit groups them. The key is "<scope>:<digest>", 64 characters: the
// scope (16 hex digits) digests the caller alone, so the memory store can
// share its room fairly among callers.
//
// cookies holds the cookie inputs of the endpoint (cookieInputs): the values
// of the cookies it reads (cookie:"name") and, when it reads the whole Cookie
// header (header:"Cookie"), that header. They may be the credential of a
// caller that Dovela cannot tell apart from others behind the same address.
// They go into the digest, never into the scope, which a client could then
// choose freely. Without cookies the key is the one earlier releases
// derived, so replicas of both share their keys.
//
// credentials holds the credential header parameters of the endpoint
// (credentialInputs). For the same reason, they go into the digest of an
// anonymous caller, after the cookies. An authenticated caller is told apart
// already, so its key ignores them and stays the one of earlier releases.
func idempotencyKey(ctx context.Context, r Route, clientKey string, cookies, credentials []string) string {
	caller := "anonymous:" + clientkey.Of(ClientIP(ctx))
	p, authenticated := PrincipalFrom(ctx)
	if authenticated {
		caller = p.Scheme + ":" + p.Subject
	}
	h := sha256.New()
	for _, part := range []string{caller, r.Method, r.ID, clientKey} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	if len(cookies) > 0 {
		h.Write([]byte("cookies\x00"))
		for _, v := range cookies {
			h.Write([]byte(v))
			h.Write([]byte{0})
		}
	}
	if len(credentials) > 0 && !authenticated {
		h.Write([]byte("headers\x00"))
		for _, v := range credentials {
			h.Write([]byte(v))
			h.Write([]byte{0})
		}
	}
	if !authenticated {
		certKeyPart(ctx, h)
	}
	scope := sha256.Sum256([]byte(caller))
	return hex.EncodeToString(scope[:8]) + ":" + hex.EncodeToString(h.Sum(nil))[:47]
}

// cookieValues returns, for each name, the name and every value of that
// cookie in req, as "name=v1;v2" (no cookie value holds ";"), or nil without
// names.
func cookieValues(req *http.Request, names []string) []string {
	if len(names) == 0 {
		return nil
	}
	out := make([]string, len(names))
	for i, n := range names {
		var b strings.Builder
		b.WriteString(n)
		b.WriteByte('=')
		for j, c := range req.CookiesNamed(n) {
			if j > 0 {
				b.WriteByte(';')
			}
			b.WriteString(c.Value)
		}
		out[i] = b.String()
	}
	return out
}

// cookieInputs returns the cookie inputs of an endpoint for its key: the
// cookieValues of names and, when whole is true (the endpoint reads the whole
// Cookie header), cookieHeader last. With neither it returns nil, so the key
// stays the one of earlier releases; with names alone, it returns what they
// derived from cookieValues.
func cookieInputs(req *http.Request, names []string, whole bool) []string {
	out := cookieValues(req, names)
	if whole {
		out = append(out, cookieHeader(req))
	}
	return out
}

// cookieHeader returns the whole Cookie header of req: every value of every
// Cookie field, in order (an HTTP/1.1 client may send several fields; the
// HTTP/2 server of net/http joins them into one), as "Cookie:<count>" and then
// ":<length>:<value>" for each value. The lengths keep the boundaries
// unambiguous, whatever the values hold, and tell an absent header
// ("Cookie:0") from an empty one ("Cookie:1:0:"). No "name=..." of
// cookieValues starts with "Cookie:", as ":" is not in a cookie name.
func cookieHeader(req *http.Request) string {
	return headerInput(req, "Cookie")
}

// credentialHeader reports whether the header parameter name, as the
// manifest spells it, carries the credential of a caller: Authorization,
// Proxy-Authorization, the API key header, a header whose name looks like a
// secret, as the analyzer judges names (X-Refresh-Token, X-AuthToken,
// X-Client-Secret; not X-CSRF-Token), or a session header (X-Session,
// X-Session-Id, X-SessionId). The words of the name are read before it is
// made canonical, which would join X-AuthToken into X-Authtoken.
func (s *Server) credentialHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Authorization", "Proxy-Authorization", http.CanonicalHeaderKey(s.apiKeyHeader):
		return true
	}
	if secretname.Is(name) {
		return true
	}
	w := secretname.Words(name)
	n := len(w)
	return n > 0 && w[n-1] == "session" || n > 1 && w[n-2] == "session" && w[n-1] == "id"
}

// credentialInputs returns, for each name, the headerInput of that header
// in req, or nil without names, so keys of endpoints without credential
// header parameters stay the ones of earlier releases.
func credentialInputs(req *http.Request, names []string) []string {
	if len(names) == 0 {
		return nil
	}
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = headerInput(req, n)
	}
	return out
}

// headerInput returns every value of the header name (canonical) in req, in
// order, as "<name>:<count>" and then ":<length>:<value>" for each value.
// The lengths keep the boundaries unambiguous, whatever the values hold, and
// tell an absent header ("<name>:0") from an empty one ("<name>:1:0:").
func headerInput(req *http.Request, name string) string {
	vals := req.Header.Values(name)
	var b strings.Builder
	b.WriteString(name)
	b.WriteByte(':')
	b.WriteString(strconv.Itoa(len(vals)))
	for _, v := range vals {
		b.WriteByte(':')
		b.WriteString(strconv.Itoa(len(v)))
		b.WriteByte(':')
		b.WriteString(v)
	}
	return b.String()
}

// requestFingerprint digests what makes two requests the same: the path,
// the query and the body.
func requestFingerprint(req *http.Request, body []byte) string {
	h := sha256.New()
	h.Write([]byte(req.URL.EscapedPath()))
	h.Write([]byte{0})
	h.Write([]byte(req.URL.RawQuery))
	h.Write([]byte{0})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// replay writes a stored response. A JSON body is announced to the server
// like the one of any response, which may refuse it (response.go): nothing
// is written then, and the error is the refusal.
func replay(w http.ResponseWriter, resp *IdempotentResponse) error {
	free, err := respond.Announce(w, resp.Status, replayType(resp.Header), resp.Body)
	if err != nil {
		return err
	}
	if free != nil {
		defer free()
	}
	h := w.Header()
	for k, vs := range resp.Header {
		h[k] = slices.Clone(vs)
	}
	h.Set("Idempotent-Replayed", "true")
	w.WriteHeader(resp.Status)
	_, _ = w.Write(resp.Body)
	return nil
}

// idempotencyRecorder passes the response through and keeps a copy of its
// status, replayable headers and body (up to HTTP_IDEMPOTENCY_MAX_BYTES,
// 1 MiB by default).
type idempotencyRecorder struct {
	http.ResponseWriter
	keep     []string
	status   int
	wrote    bool
	header   http.Header
	body     bytes.Buffer
	overflow bool
	// srv gives the cap of the copy and the body budget, where a copy over
	// 1 MiB takes room; held is the room taken (idempotency_cap.go).
	// On a route with extended limits, the room also counts in share, up to
	// the whole share: heldShare is that part.
	srv       *Server
	held      int64
	share     *bodyBudget
	heldShare int64
	// kept is set when the server refused the body of the response
	// (KeepRefused, response.go): status, header and body are the ones of
	// that response, and what is written afterwards is not recorded.
	kept bool
}

func (rw *idempotencyRecorder) WriteHeader(code int) {
	if rw.wrote || code < 200 {
		rw.ResponseWriter.WriteHeader(code)
		return
	}
	if rw.kept {
		rw.ResponseWriter.WriteHeader(code)
		rw.wrote = true
		return
	}
	h := rw.Header()
	header := http.Header{}
	for _, k := range rw.keep {
		if vs := h[k]; len(vs) > 0 {
			header[k] = slices.Clone(vs)
		}
	}
	// The status is recorded once the response has it: when WriteHeader
	// panics, as net/http does on a status over 999, nothing is stored.
	rw.ResponseWriter.WriteHeader(code)
	rw.status, rw.wrote, rw.header = code, true, header
}

func (rw *idempotencyRecorder) Write(b []byte) (int, error) {
	if !rw.wrote {
		rw.WriteHeader(http.StatusOK)
	}
	if !rw.overflow && !rw.kept {
		if !rw.room(len(b)) {
			rw.overflow = true
			rw.body = bytes.Buffer{}
			rw.release()
		} else {
			rw.body.Write(b)
		}
	}
	return rw.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (rw *idempotencyRecorder) Unwrap() http.ResponseWriter { return rw.ResponseWriter }

// ───────────────────────────── memory store ─────────────────────────────

// Bounds of NewMemoryIdempotencyStore when given 0.
const (
	defaultIdempotencyEntries = 10_000
	defaultIdempotencyBytes   = 64 << 20
	// claimShare: one caller holds at most 1/claimShare of the entries as
	// requests in progress.
	claimShare = 10
)

// errIdempotencyStoreFull: the memory store has no room left that it may
// free, because requests in progress fill it.
var errIdempotencyStoreFull = errors.New("dovela: the idempotency store is full of requests in progress")

// NewMemoryIdempotencyStore returns an IdempotencyStore that keeps entries
// in memory, for a single replica. It holds at most maxEntries keys
// (0: 10,000) and maxBytes of stored responses (0: 64 MiB), so a flood of
// keys cannot exhaust memory.
//
// The room is shared fairly among callers: past either bound, the store
// forgets the oldest completed entry of the caller that holds the most, so
// one caller (an anonymous client, an API key) flooding the store forgets
// its own entries rather than the ones of others. A request still in
// progress is never forgotten, which would let a retry run it a second
// time: when such requests fill the store, or one caller already has a
// tenth of maxEntries in progress, Begin fails and the request is answered
// 503. Callers are told apart by the part of the key before its first
// colon, as Dovela derives keys; keys without one form a single caller.
func NewMemoryIdempotencyStore(maxEntries int, maxBytes int64) IdempotencyStore {
	if maxEntries <= 0 {
		maxEntries = defaultIdempotencyEntries
	}
	if maxBytes <= 0 {
		maxBytes = defaultIdempotencyBytes
	}
	return &memoryIdempotency{
		items: map[string]*memoryItem{}, scopes: map[string]*idemScope{},
		claims: list.New(), done: list.New(),
		heap:       scopeHeap{weight: max(1, maxBytes/int64(maxEntries))},
		maxEntries: maxEntries, maxBytes: maxBytes, maxClaims: max(1, maxEntries/claimShare),
		now: time.Now,
	}
}

type memoryIdempotency struct {
	mu         sync.Mutex
	items      map[string]*memoryItem
	scopes     map[string]*idemScope
	heap       scopeHeap  // the scopes, the one that holds the most first
	claims     *list.List // requests in progress, oldest first (of *memoryItem)
	done       *list.List // completed requests, oldest first (of *memoryItem)
	bytes      int64
	maxEntries int
	maxBytes   int64
	maxClaims  int // per scope
	now        func() time.Time
}

// idemScope is what one caller holds in the memory store.
type idemScope struct {
	name    string
	entries int
	claims  int
	bytes   int64
	done    *list.List // its completed requests, oldest first (of *memoryItem)
	index   int        // in the heap
}

type memoryItem struct {
	key     string
	scope   *idemScope
	entry   IdempotencyEntry
	expires time.Time
	size    int64
	global  *list.Element // in claims or done
	local   *list.Element // in scope.done; nil for a request in progress
}

func (m *memoryIdempotency) Begin(_ context.Context, key string, claim IdempotencyEntry, lockTTL time.Duration) (IdempotencyEntry, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if it, ok := m.items[key]; ok {
		if now.Before(it.expires) {
			return it.entry, false, nil
		}
		m.remove(it)
	}
	m.expire(now)
	name := scopeOf(key)
	if sc := m.scopes[name]; name != "" && sc != nil && sc.claims >= m.maxClaims {
		return IdempotencyEntry{}, false, errIdempotencyStoreFull
	}
	size := entrySize(key, claim)
	if !m.makeRoom(size) {
		return IdempotencyEntry{}, false, errIdempotencyStoreFull
	}
	m.insert(&memoryItem{key: key, entry: claim, expires: now.Add(lockTTL), size: size}, name)
	return IdempotencyEntry{}, true, nil
}

func (m *memoryIdempotency) Complete(_ context.Context, key string, entry IdempotencyEntry, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.items[key]
	if !ok {
		return nil
	}
	now := m.now()
	if it.entry.Owner != entry.Owner || !now.Before(it.expires) {
		return nil
	}
	// The claim gives way to the response, if the response fits; if not,
	// the key is released, as for a response too large to store.
	m.remove(it)
	size := entrySize(key, entry)
	if size > m.maxBytes || !m.makeRoom(size) {
		return nil
	}
	m.insert(&memoryItem{key: key, entry: entry, expires: now.Add(ttl), size: size}, scopeOf(key))
	return nil
}

func (m *memoryIdempotency) Release(_ context.Context, key, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it, ok := m.items[key]; ok && it.entry.Owner == owner {
		m.remove(it)
	}
	return nil
}

// scopeOf returns the caller part of a key: what precedes its first colon.
func scopeOf(key string) string {
	if i := strings.IndexByte(key, ':'); i > 0 {
		return key[:i]
	}
	return ""
}

// expire drops the expired entries at the front of both lists.
func (m *memoryIdempotency) expire(now time.Time) {
	for _, l := range []*list.List{m.claims, m.done} {
		for el := l.Front(); el != nil && !now.Before(el.Value.(*memoryItem).expires); el = l.Front() {
			m.remove(el.Value.(*memoryItem))
		}
	}
}

// makeRoom forgets completed entries until one more entry of size bytes
// fits within the bounds: the oldest of the caller that holds the most or,
// when that caller only has requests in progress, the oldest of all. It
// reports false when only requests in progress are left to forget.
func (m *memoryIdempotency) makeRoom(size int64) bool {
	for len(m.items)+1 > m.maxEntries || m.bytes+size > m.maxBytes {
		var victim *list.Element
		if len(m.heap.scopes) > 0 {
			victim = m.heap.scopes[0].done.Front()
		}
		if victim == nil {
			victim = m.done.Front()
		}
		if victim == nil {
			return false
		}
		m.remove(victim.Value.(*memoryItem))
	}
	return true
}

// insert adds it to the store, as a completed entry when its response is
// set, under the scope name.
func (m *memoryIdempotency) insert(it *memoryItem, name string) {
	sc := m.scopes[name]
	if sc == nil {
		sc = &idemScope{name: name, done: list.New()}
		m.scopes[name] = sc
		heap.Push(&m.heap, sc)
	}
	it.scope = sc
	if it.entry.Response != nil {
		it.global, it.local = m.done.PushBack(it), sc.done.PushBack(it)
	} else {
		it.global = m.claims.PushBack(it)
		sc.claims++
	}
	m.items[it.key] = it
	m.bytes += it.size
	sc.entries++
	sc.bytes += it.size
	heap.Fix(&m.heap, sc.index)
}

func (m *memoryIdempotency) remove(it *memoryItem) {
	sc := it.scope
	if it.local != nil {
		m.done.Remove(it.global)
		sc.done.Remove(it.local)
	} else {
		m.claims.Remove(it.global)
		sc.claims--
	}
	delete(m.items, it.key)
	m.bytes -= it.size
	sc.entries--
	sc.bytes -= it.size
	if sc.entries == 0 {
		heap.Remove(&m.heap, sc.index)
		delete(m.scopes, sc.name)
	} else {
		heap.Fix(&m.heap, sc.index)
	}
}

// scopeHeap orders the scopes by what they hold, the most first: bytes, and
// weight bytes for each entry, so that many small entries count too.
type scopeHeap struct {
	scopes []*idemScope
	weight int64
}

func (h *scopeHeap) usage(s *idemScope) int64 { return s.bytes + int64(s.entries)*h.weight }
func (h *scopeHeap) Len() int                 { return len(h.scopes) }
func (h *scopeHeap) Less(i, j int) bool       { return h.usage(h.scopes[i]) > h.usage(h.scopes[j]) }
func (h *scopeHeap) Swap(i, j int) {
	h.scopes[i], h.scopes[j] = h.scopes[j], h.scopes[i]
	h.scopes[i].index, h.scopes[j].index = i, j
}
func (h *scopeHeap) Push(x any) {
	s := x.(*idemScope)
	s.index = len(h.scopes)
	h.scopes = append(h.scopes, s)
}
func (h *scopeHeap) Pop() any {
	n := len(h.scopes) - 1
	s := h.scopes[n]
	h.scopes[n] = nil
	h.scopes = h.scopes[:n]
	return s
}

// entrySize approximates the memory an entry takes.
func entrySize(key string, e IdempotencyEntry) int64 {
	n := int64(len(key)+len(e.Fingerprint)+len(e.Owner)) + 128
	if r := e.Response; r != nil {
		n += int64(len(r.Body))
		for k, vs := range r.Header {
			n += int64(len(k))
			for _, v := range vs {
				n += int64(len(v)) + 16
			}
		}
	}
	return n
}
