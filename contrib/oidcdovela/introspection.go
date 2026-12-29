package oidcdovela

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// Token introspection (RFC 7662) verifies the tokens that are not JWTs by
// asking the provider. It is the only path of the verifier where a string
// that anyone can send costs a request to the provider, so its limits are
// fixed and its capacity is split: the tokens the provider accepted in the
// last minutes (known tokens) have slots and a failure count of their own,
// which callers without a valid token can never take.
//
// What the split cannot give is more capacity at the provider: every token
// seen for the first time costs it a request, and a provider that limits the
// requests of the service answers 429 to known tokens as well once the limit
// is reached. So a 429 stops the tokens seen for the first time, for the time
// the provider asks for, and they come back one request at a time.
const (
	// defaultIntrospectionCache is OIDC_INTROSPECTION_CACHE when it is zero.
	defaultIntrospectionCache = 10 * time.Second
	// minIntrospectionCache and maxIntrospectionCache bound it.
	minIntrospectionCache = time.Second
	maxIntrospectionCache = 5 * time.Minute
	// maxClientID bounds a client ID (OIDC_INTROSPECTION_CLIENT_ID,
	// OIDC_CLIENT_ID).
	maxClientID = 255

	// introMaxResponse bounds the response of the endpoint.
	introMaxResponse = 64 << 10
	// introMaxAccepted and introMaxAcceptedBytes bound the accepted answers
	// kept: how many, and the bytes of all of them.
	introMaxAccepted      = 10_000
	introMaxAcceptedBytes = 16 << 20
	// introMaxRefused bounds the refused tokens remembered. They are kept
	// apart from the accepted ones, so a flood of invalid tokens cannot push
	// a valid one out.
	introMaxRefused = 2_000
	// introMaxKnown bounds the known tokens, and introKnownFor is how long a
	// token stays known after the provider last accepted it.
	introMaxKnown = 10_000
	introKnownFor = 10 * time.Minute
	// introKnownSlots and introUnknownSlots are the requests in flight for
	// known and for unknown tokens. The unknown tokens of one client address
	// have one of them at a time.
	introKnownSlots   = 24
	introUnknownSlots = 8
	// introUnknownWait is the longest an unknown token waits for the turn of
	// its address and a slot, and introUnknownWaiters how many of them wait
	// at once; the rest are answered at once.
	introUnknownWait    = time.Second
	introUnknownWaiters = 256
	// introFailures consecutive failed requests of one kind (known or
	// unknown tokens) stop the requests of that kind. Then one request at a
	// time is made (a probe), the next one introProbeEvery after a probe
	// that failed, until introReopenAnswers probes in a row got an answer.
	introFailures      = 5
	introProbeEvery    = time.Second
	introReopenAnswers = 3
	// A 429 stops the requests for unknown tokens for the Retry-After of the
	// answer, kept between introMinPause and introMaxPause, or for
	// introLimitedPause when the answer has none. A 429 that comes less than
	// introLimitedMemory after such a pause ended doubles the next one, up
	// to introMaxPause.
	introMinPause      = time.Second
	introMaxPause      = time.Minute
	introLimitedPause  = 5 * time.Second
	introLimitedMemory = time.Minute
	// introLogEvery is the least time between two warnings about failures.
	introLogEvery = time.Minute
)

// What a request that got no answer says about the endpoint.
const (
	// faultToken: nothing. The endpoint answered, but not about this token:
	// a 4xx other than the ones below, a redirect, a body over
	// introMaxResponse or one that is not an answer. Whoever sends the token
	// can cause each of them (a string that the provider, or what stands in
	// front of it, refuses to read), so they never count against the
	// endpoint: only that token gets 503.
	faultToken = iota + 1
	// faultEndpoint: it is in trouble. A request that could not be sent or
	// read, a timeout, a 5xx, or a 401 or 403 (the credentials of the
	// service were refused).
	faultEndpoint
	// faultLimited: it limits the requests of the service (a 429).
	faultLimited
)

// The two kinds of tokens that are asked about.
const (
	kindKnown = iota
	kindUnknown
)

var kindNames = [2]string{"known", "unknown"}

type digest = [sha256.Size]byte

// introspector asks the introspection endpoint and remembers its answers.
type introspector struct {
	v      *Verifier
	client *http.Client  // v.client, never following a redirect
	wait   time.Duration // introUnknownWait; shortened by tests
	// addr returns the group of the client address of a call; replaced by
	// tests.
	addr  func(ctx context.Context) string
	known chan struct{} // the slots of known tokens

	mu sync.Mutex
	// accepted holds the answers that passed every check, as the bytes the
	// provider sent: each call decodes its own claims from them.
	accepted map[digest]introAccepted
	bytes    int // of the bodies in accepted
	// refused holds the reason each refused token was refused for.
	refused map[digest]introRefused
	// knownAt holds when the provider last accepted each known token.
	knownAt map[digest]time.Time
	// flights are the requests in progress, by token: callers with the same
	// token share one.
	flights map[digest]*introFlight
	// busy holds the client addresses with a request for an unknown token in
	// flight: at most introUnknownSlots, so it is the slots as well.
	busy map[string]struct{}
	// waiting holds the unknown tokens that wait for a turn, oldest first.
	waiting list.List // of *introWaiter
	gate    [2]introGate
	// limitedUntil is the end of the last pause that a 429 asked for and
	// limitedFor its length, for the next one.
	limitedUntil time.Time
	limitedFor   time.Duration
	// logged holds the last warning about a failure of the endpoint, and
	// about a token that got no answer.
	logged [2]time.Time
}

type introAccepted struct {
	body  []byte
	until time.Time
}

type introRefused struct {
	reason string
	until  time.Time
}

// introFlight is one question to the endpoint. body and err are set before
// done is closed.
type introFlight struct {
	done chan struct{}
	body []byte // an answer that passed every check
	err  error  // a refusal, or ErrAuthUnavailable
}

// introWaiter is an unknown token that waits for a turn.
type introWaiter struct {
	key   string        // its client address
	ready chan struct{} // closed, under mu, when the turn is given or refused
	gone  bool          // set before ready is closed: the turn was refused
	elem  *list.Element
}

// introGate is the fail-fast of one kind of tokens. Closed, it counts the
// consecutive failed requests. Open, it lets no request through before
// until, and then one at a time (a probe), until introReopenAnswers probes in
// a row got an answer. One answer does not close it: the requests that
// waited behind it would all go at once to an endpoint that has just come
// back.
type introGate struct {
	failures int       // closed: the consecutive failed requests
	open     bool      // requests are stopped, except the probes
	until    time.Time // open: no probe before
	probing  bool      // open: a probe is in flight
	good     int       // open: the probes answered in a row
}

// allow reports whether a request may be made at now (ok), and whether it is
// a probe: the request that made it clears probing when it ends.
func (g *introGate) allow(now time.Time) (probe, ok bool) {
	if !g.open {
		return false, true
	}
	if g.probing || now.Before(g.until) {
		return false, false
	}
	g.probing = true
	return true, true
}

// answered records a request that got an answer at now. While the gate is
// open only the answers to probes count, and not during a pause that began
// after the probe left: the others are of requests sent before.
func (g *introGate) answered(now time.Time, probe bool) {
	switch {
	case !g.open:
		g.failures = 0
	case probe && !now.Before(g.until):
		if g.good++; g.good >= introReopenAnswers {
			*g = introGate{}
		}
	}
}

// failed records a failed request that counts against the endpoint.
func (g *introGate) failed(now time.Time, probe bool) {
	switch {
	case !g.open:
		if g.failures++; g.failures >= introFailures {
			g.shut(now.Add(introProbeEvery))
		}
	case probe:
		g.shut(now.Add(introProbeEvery))
	}
}

// shut opens the gate, or keeps it open, with no probe before until.
func (g *introGate) shut(until time.Time) {
	g.open, g.good = true, 0
	if until.After(g.until) {
		g.until = until
	}
}

// limited records a 429 received at now: the provider limits the requests of
// the service, and the tokens nobody vouched for are the ones that stop.
// pause is the Retry-After of the answer, or zero. mu must be held.
func (in *introspector) limited(now time.Time, pause time.Duration) {
	if pause <= 0 {
		pause = introLimitedPause
	}
	pause = min(max(pause, introMinPause), introMaxPause)
	switch {
	case now.Before(in.limitedUntil):
		// Already stopped: the answer is to a request sent before, or for a
		// known token. The pause is not shortened.
		in.limitedFor = max(in.limitedFor, pause)
	case now.Sub(in.limitedUntil) < introLimitedMemory && !in.limitedUntil.IsZero():
		// Limited again soon after the requests came back: whatever sends
		// the tokens is still there.
		in.limitedFor = min(max(pause, 2*in.limitedFor), introMaxPause)
		pause = in.limitedFor
	default:
		in.limitedFor = pause
	}
	if until := now.Add(pause); until.After(in.limitedUntil) {
		in.limitedUntil = until
	}
	in.gate[kindUnknown].shut(in.limitedUntil)
}

// retryAfter reads the Retry-After header of a response: seconds, or a date
// (RFC 9110). It returns zero when there is none or it cannot be read, and
// at least one nanosecond otherwise. The caller bounds the result.
func retryAfter(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	var d time.Duration
	if strings.Trim(v, "0123456789") == "" {
		if len(v) > 9 {
			return 1 << 62 // more seconds than a duration holds
		}
		n, _ := strconv.Atoi(v)
		d = time.Duration(n) * time.Second
	} else {
		at, err := http.ParseTime(v)
		if err != nil {
			return 0
		}
		d = at.Sub(now)
	}
	return max(d, time.Nanosecond)
}

func newIntrospector(v *Verifier) *introspector {
	client := *v.client
	// The token is a credential: it goes to the address the operator wrote
	// and nowhere else.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &introspector{
		v:        v,
		client:   &client,
		wait:     introUnknownWait,
		addr:     func(ctx context.Context) string { return addressKey(dovela.ClientIP(ctx)) },
		known:    make(chan struct{}, introKnownSlots),
		accepted: map[digest]introAccepted{},
		refused:  map[digest]introRefused{},
		knownAt:  map[digest]time.Time{},
		flights:  map[digest]*introFlight{},
		busy:     map[string]struct{}{},
	}
}

// looksLikeJWT reports whether token has the shape of a signed JWT: three
// segments separated by dots, the first of which is unpadded base64url that
// starts a JSON object. Such a token is verified locally and never sent to
// the introspection endpoint, whatever the result, so a caller cannot choose
// the path of a JWT. The test is wider than what the JWT parser accepts on
// purpose: no token that it can read is ever introspected.
func looksLikeJWT(token string) bool {
	head, rest, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	_, sig, ok := strings.Cut(rest, ".")
	if !ok || strings.Contains(sig, ".") {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(head)
	if err != nil {
		return false
	}
	for _, c := range raw {
		switch c {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return c == '{'
	}
	return false
}

// addressKey groups client addresses as Dovela's limits do: the address
// itself for IPv4 and its /64 for IPv6, the block one subscriber usually
// gets. Anything else is returned as it is, so the calls without an address
// (a messaging route, Server.Invoke) form one group.
func addressKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || a.Unmap().Is4() {
		return ip
	}
	p, err := a.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}

// introspect verifies a token that is not a JWT: from the cache, or by
// asking the provider.
func (v *Verifier) introspect(ctx context.Context, token string) (dovela.Principal, error) {
	in := v.intro
	d := sha256.Sum256([]byte(token))
	now := v.now()
	in.mu.Lock()
	if a, ok := in.accepted[d]; ok {
		if now.Before(a.until) {
			in.mu.Unlock()
			// The checks run again with the time of this call, on claims
			// decoded for this call.
			p, err := v.principalOf(a.body)
			if err != nil {
				in.mu.Lock()
				in.refuse(d, err.Error(), v.now())
				in.mu.Unlock()
			}
			return p, err
		}
		in.dropAccepted(d)
	}
	if r, ok := in.refused[d]; ok {
		if now.Before(r.until) {
			in.mu.Unlock()
			return dovela.Principal{}, errors.New(r.reason)
		}
		delete(in.refused, d)
	}
	f := in.flights[d]
	if f == nil {
		kind := kindUnknown
		if at, ok := in.knownAt[d]; ok {
			if now.Sub(at) <= introKnownFor {
				kind = kindKnown
			} else {
				delete(in.knownAt, d)
			}
		}
		g := &in.gate[kind]
		probe, ok := g.allow(now)
		if !ok {
			err := errors.New("introspection: the endpoint is failing and was not asked")
			if kind == kindUnknown && now.Before(in.limitedUntil) {
				err = errors.New("introspection: the endpoint limits the requests (429) and is not asked about tokens seen for the first time for now")
			}
			in.mu.Unlock()
			return dovela.Principal{}, unavailable(err)
		}
		var key string
		var w *introWaiter
		if kind == kindUnknown {
			key = in.addr(ctx)
			if !in.take(key) {
				// A probe does not wait: while it did, no other could go.
				if probe || in.waiting.Len() >= introUnknownWaiters {
					err := errors.New("introspection: too many tokens seen for the first time are waiting")
					if probe {
						g.probing = false
						err = errors.New("introspection: no free request slot")
					}
					in.mu.Unlock()
					return dovela.Principal{}, unavailable(err)
				}
				w = &introWaiter{key: key, ready: make(chan struct{})}
				w.elem = in.waiting.PushBack(w)
			}
		}
		f = &introFlight{done: make(chan struct{})}
		in.flights[d] = f
		// The request outlives the call that started it: others with the
		// same token wait for it.
		go in.run(context.WithoutCancel(ctx), f, d, token, kind, probe, key, w)
	}
	in.mu.Unlock()
	select {
	case <-f.done:
	case <-ctx.Done():
		return dovela.Principal{}, unavailable(ctx.Err())
	}
	if f.err != nil {
		return dovela.Principal{}, f.err
	}
	return v.principalOf(f.body)
}

// take gives the address key a slot of the unknown tokens if it has no
// request in flight and a slot is free. mu must be held.
func (in *introspector) take(key string) bool {
	if _, busy := in.busy[key]; busy || len(in.busy) >= introUnknownSlots {
		return false
	}
	in.busy[key] = struct{}{}
	return true
}

// dismiss answers the unknown tokens that wait for a turn, without one: the
// requests for unknown tokens have been stopped. mu must be held.
func (in *introspector) dismiss() {
	for e := in.waiting.Front(); e != nil; e = in.waiting.Front() {
		w := in.waiting.Remove(e).(*introWaiter)
		w.gone = true
		close(w.ready)
	}
}

// leave returns the slot of the address key and gives the turn to the
// oldest waiters that can take one. mu must be held.
func (in *introspector) leave(key string) {
	delete(in.busy, key)
	for e := in.waiting.Front(); e != nil && len(in.busy) < introUnknownSlots; {
		next := e.Next()
		if w := e.Value.(*introWaiter); in.take(w.key) {
			in.waiting.Remove(e)
			close(w.ready)
		}
		e = next
	}
}

// enter waits for the slot the request needs and reports whether it got
// one: a known token until ctx ends, an unknown one that has to wait (w)
// for at most in.wait.
func (in *introspector) enter(ctx context.Context, kind int, w *introWaiter) bool {
	if kind == kindKnown {
		select {
		case in.known <- struct{}{}:
			return true
		case <-ctx.Done():
			return false
		}
	}
	if w == nil {
		return true // taken when the request was registered
	}
	t := time.NewTimer(in.wait)
	defer t.Stop()
	select {
	case <-w.ready:
		return !w.gone
	case <-t.C:
	case <-ctx.Done():
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	select {
	case <-w.ready: // given, or refused, while this side gave up
		return !w.gone
	default:
	}
	in.waiting.Remove(w.elem)
	return false
}

// run asks the endpoint about one token, within OIDC_HTTP_TIMEOUT, the wait
// for a slot included, and records the outcome.
func (in *introspector) run(ctx context.Context, f *introFlight, d digest, token string, kind int, probe bool, key string, w *introWaiter) {
	v := in.v
	ctx, cancel := context.WithTimeout(ctx, v.s.HTTPTimeout)
	defer cancel()

	var (
		body   []byte
		fault  int           // what a failed request says about the endpoint
		pause  time.Duration // the Retry-After of a 429
		err    error
		asked  bool
		claims map[string]any
		reason string // why the token is refused; "" when it is not
	)
	if in.enter(ctx, kind, w) {
		asked = true
		body, fault, pause, err = in.ask(ctx, token)
		if err == nil {
			// A JSON object with a boolean active is an answer; anything
			// else is a failed request.
			if json.Unmarshal(body, &claims) != nil {
				claims = nil
			}
			if _, ok := claims["active"].(bool); !ok {
				fault, err = faultToken, errors.New("introspection: the response is not a JSON object with a boolean active")
			}
		}
		if err == nil {
			if _, perr := v.answer(claims); perr != nil {
				reason = perr.Error()
			}
		}
	} else {
		err = errors.New("introspection: no free request slot")
	}

	now := v.now()
	var warn bool
	in.mu.Lock()
	g := &in.gate[kind]
	if probe {
		g.probing = false
	}
	switch {
	case !asked:
	case err != nil:
		// A failure that the token itself may have caused says nothing
		// about the endpoint: it neither counts nor ends a count.
		if fault != faultToken {
			g.failed(now, probe)
		}
		if fault == faultLimited {
			in.limited(now, pause)
		}
		which := 0
		if fault == faultToken {
			which = 1
		}
		if warn = now.Sub(in.logged[which]) >= introLogEvery || in.logged[which].IsZero(); warn {
			in.logged[which] = now
		}
	default:
		g.answered(now, probe)
		if reason != "" {
			in.refuse(d, reason, now)
		} else {
			in.accept(d, body, claims, now)
		}
	}
	delete(in.flights, d)
	if in.gate[kindUnknown].open {
		// Before the slot is returned: no turn is given while they are
		// stopped.
		in.dismiss()
	}
	if asked && kind == kindUnknown {
		in.leave(key)
	}
	in.mu.Unlock()
	if asked && kind == kindKnown {
		<-in.known
	}

	switch {
	case !warn:
	case fault == faultToken:
		v.log.Warn("oidcdovela: the introspection endpoint gave no answer about a token; the request that carries it gets 503", "tokens", kindNames[kind], "error", err)
	default:
		v.log.Warn("oidcdovela: token introspection failed; tokens that are not cached get 503", "tokens", kindNames[kind], "error", err)
	}
	switch {
	case err != nil:
		f.err = unavailable(err)
	case reason != "":
		f.err = errors.New(reason)
	default:
		f.body = body
	}
	close(f.done)
}

// ask sends the token to the endpoint and returns the body of a 200
// response of at most introMaxResponse bytes. Otherwise it returns an error
// with what the failure says about the endpoint (faultToken, faultEndpoint
// or faultLimited) and, for a 429, its Retry-After.
func (in *introspector) ask(ctx context.Context, token string) ([]byte, int, time.Duration, error) {
	s := in.v.s
	form := url.Values{"token": {token}, "token_type_hint": {"access_token"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.IntrospectionURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, faultEndpoint, 0, errors.New("introspection: the request cannot be built")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if s.IntrospectionClientID != "" {
		// RFC 6749 §2.3.1: both are form-encoded before Basic encoding.
		req.SetBasicAuth(url.QueryEscape(s.IntrospectionClientID), url.QueryEscape(s.IntrospectionClientSecret))
	}
	resp, err := in.client.Do(req)
	if err != nil {
		return nil, faultEndpoint, 0, fmt.Errorf("introspection: %w", err)
	}
	defer resp.Body.Close()
	if code := resp.StatusCode; code != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, introMaxResponse))
		err := fmt.Errorf("introspection: the endpoint answered %d %s", code, http.StatusText(code))
		switch {
		case code == http.StatusTooManyRequests:
			return nil, faultLimited, retryAfter(resp.Header, in.v.now()), err
		case code >= 500 || code == http.StatusUnauthorized || code == http.StatusForbidden:
			return nil, faultEndpoint, 0, err
		}
		return nil, faultToken, 0, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, introMaxResponse+1))
	if err != nil {
		return nil, faultEndpoint, 0, fmt.Errorf("introspection: %w", err)
	}
	if len(body) > introMaxResponse {
		return nil, faultToken, 0, errors.New("introspection: response larger than 64 KiB")
	}
	// A copy of its exact size: the bytes may be kept, and are counted.
	return bytes.Clone(body), 0, 0, nil
}

// principalOf decodes an answer of the endpoint and returns its caller,
// after every check, with the time of the call. It is the one function used
// after a request and on a cache hit, so each call gets claims and scopes of
// its own.
func (v *Verifier) principalOf(answer []byte) (dovela.Principal, error) {
	var claims map[string]any
	if err := json.Unmarshal(answer, &claims); err != nil {
		return dovela.Principal{}, errors.New("introspection: the response is not a JSON object")
	}
	return v.answer(claims)
}

// answer checks a decoded answer of the endpoint and returns its caller.
// active is the provider's statement about expiry, so exp is optional here,
// unlike in a JWT; the audience is not.
func (v *Verifier) answer(claims map[string]any) (dovela.Principal, error) {
	if active, _ := claims["active"].(bool); !active {
		return dovela.Principal{}, errors.New("token not active")
	}
	if iss, ok := claims["iss"]; ok {
		if s, _ := iss.(string); s != v.s.Issuer {
			return dovela.Principal{}, fmt.Errorf("token issued by %q, want %q", truncate(s), v.s.Issuer)
		}
	}
	if tt, ok := claims["token_type"]; ok {
		// Keeps refresh tokens and tokens bound to a key out, where the
		// provider reports them.
		if s, _ := tt.(string); !strings.EqualFold(s, "bearer") {
			return dovela.Principal{}, fmt.Errorf("token type %q, want bearer", truncate(s))
		}
	}
	now := v.now()
	at, skew := float64(now.UnixNano())/float64(time.Second), v.s.ClockSkew.Seconds()
	for _, name := range [...]string{"exp", "nbf", "iat"} {
		raw, ok := claims[name]
		if !ok {
			continue
		}
		n, ok := raw.(float64)
		switch {
		case !ok:
			return dovela.Principal{}, fmt.Errorf("token %s is not a number", name)
		case name == "exp" && at-skew > n:
			return dovela.Principal{}, errors.New("token expired at " + unixText(n))
		case name == "nbf" && at+skew < n:
			return dovela.Principal{}, errors.New("token not valid now: not valid yet (nbf)")
		case name == "iat" && at+skew < n:
			return dovela.Principal{}, errors.New("token not valid now: issued in the future (iat)")
		}
	}
	if err := v.audienceOK(claims); err != nil {
		return dovela.Principal{}, err
	}
	// An introspected token belongs to OIDC_ISSUER.
	return v.principal(claims, &v.issuerKeys)
}

// unixText formats a time of a token, in seconds, for an error message.
func unixText(n float64) string {
	if n < 0 || n > 253402300799 { // outside the years 1970 to 9999
		return "a time out of range"
	}
	return time.Unix(int64(n), 0).UTC().Format(time.RFC3339)
}

// dropAccepted forgets a cached answer. mu must be held.
func (in *introspector) dropAccepted(d digest) {
	if a, ok := in.accepted[d]; ok {
		in.bytes -= len(a.body)
		delete(in.accepted, d)
	}
}

// refuse remembers that a token is refused, and why, for
// OIDC_INTROSPECTION_CACHE. The token stops being known. mu must be held.
func (in *introspector) refuse(d digest, reason string, now time.Time) {
	in.dropAccepted(d)
	delete(in.knownAt, d)
	if _, ok := in.refused[d]; !ok && len(in.refused) >= introMaxRefused {
		for k, r := range in.refused {
			if !now.Before(r.until) {
				delete(in.refused, k)
			}
		}
		// Then arbitrary ones, with some room to spare, so that a full
		// table is not swept for every refusal.
		for k := range in.refused {
			if len(in.refused) <= introMaxRefused*9/10 {
				break
			}
			delete(in.refused, k)
		}
	}
	in.refused[d] = introRefused{reason: reason, until: now.Add(in.v.s.IntrospectionCache)}
}

// accept remembers an answer that passed every check: its bytes, for
// OIDC_INTROSPECTION_CACHE and never past exp, and the token as known. mu
// must be held.
func (in *introspector) accept(d digest, body []byte, claims map[string]any, now time.Time) {
	delete(in.refused, d)
	in.dropAccepted(d)
	in.know(d, now)
	period := in.v.s.IntrospectionCache
	if exp, ok := claims["exp"].(float64); ok {
		if left := exp - float64(now.UnixNano())/float64(time.Second); left < period.Seconds() {
			period = time.Duration(left * float64(time.Second))
		}
	}
	if period <= 0 {
		return
	}
	if len(in.accepted) >= introMaxAccepted || in.bytes+len(body) > introMaxAcceptedBytes {
		for k, a := range in.accepted {
			if !now.Before(a.until) {
				in.dropAccepted(k)
			}
		}
		if len(in.accepted) >= introMaxAccepted || in.bytes+len(body) > introMaxAcceptedBytes {
			// Then arbitrary ones, with some room to spare.
			for k := range in.accepted {
				if len(in.accepted) <= introMaxAccepted*9/10 && in.bytes+len(body) <= introMaxAcceptedBytes*9/10 {
					break
				}
				in.dropAccepted(k)
			}
		}
	}
	in.accepted[d] = introAccepted{body: body, until: now.Add(period)}
	in.bytes += len(body)
}

// know marks a token as known from now. When the set is full it forgets the
// tokens that are no longer known, then the ones accepted longest ago. mu
// must be held.
func (in *introspector) know(d digest, now time.Time) {
	if _, ok := in.knownAt[d]; !ok && len(in.knownAt) >= introMaxKnown {
		for k, at := range in.knownAt {
			if now.Sub(at) > introKnownFor {
				delete(in.knownAt, k)
			}
		}
		if len(in.knownAt) >= introMaxKnown {
			type entry struct {
				d  digest
				at time.Time
			}
			all := make([]entry, 0, len(in.knownAt))
			for k, at := range in.knownAt {
				all = append(all, entry{k, at})
			}
			slices.SortFunc(all, func(a, b entry) int { return a.at.Compare(b.at) })
			// A sixteenth at a time, so the set is not sorted for every
			// acceptance.
			for _, e := range all[:introMaxKnown/16] {
				delete(in.knownAt, e.d)
			}
		}
	}
	in.knownAt[d] = now
}

// checkIntrospection reports what is wrong in the OIDC_INTROSPECTION_*
// settings. The client and the cache are checked only while the URL is set:
// without it introspection is off and they have no effect.
func (s Settings) checkIntrospection(production bool, msg func(en, sp string, args ...any) error) []error {
	var errs []error
	if err := checkURL("OIDC_INTROSPECTION_URL", s.IntrospectionURL, production, msg); err != nil {
		errs = append(errs, err)
	}
	if s.IntrospectionURL == "" {
		return errs
	}
	if (s.IntrospectionClientID == "") != (s.IntrospectionClientSecret == "") {
		errs = append(errs, msg("OIDC_INTROSPECTION_CLIENT_ID and OIDC_INTROSPECTION_CLIENT_SECRET go together", "OIDC_INTROSPECTION_CLIENT_ID y OIDC_INTROSPECTION_CLIENT_SECRET se definen juntas"))
	}
	if len(s.IntrospectionClientID) > maxClientID {
		errs = append(errs, msg("OIDC_INTROSPECTION_CLIENT_ID has at most 255 bytes", "OIDC_INTROSPECTION_CLIENT_ID tiene 255 bytes como máximo"))
	}
	if s.IntrospectionCache != 0 && (s.IntrospectionCache < minIntrospectionCache || s.IntrospectionCache > maxIntrospectionCache) {
		errs = append(errs, msg("OIDC_INTROSPECTION_CACHE must be between 1s and 5m (0s means the default, 10s)", "OIDC_INTROSPECTION_CACHE debe estar entre 1s y 5m (0s significa el valor por defecto, 10s)"))
	}
	return errs
}
