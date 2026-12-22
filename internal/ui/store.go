package ui

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Store keeps the docs state that replicas share. It mirrors
// dovela.DocsStore, which the dovela package passes as it is.
type Store interface {
	Get(ctx context.Context, key string) (value []byte, ok bool, err error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Take(ctx context.Context, key string) (value []byte, ok bool, err error)
	Delete(ctx context.Context, key string) error
	Increment(ctx context.Context, key string, delta int64, window time.Duration) (int64, error)
}

// With a Store, the docs keep under these keys:
//
//   - "session:<hex SHA-256 of the token>": the session (storedSession, JSON),
//     for its absolute lifetime. The token itself is never stored.
//   - "seen:<hex SHA-256 of the token>": when the session was last used (Unix
//     milliseconds), for the idle timeout, written at most once a minute. A
//     session without it has ended; keeping it apart means that refreshing it
//     cannot bring back a session another replica just signed out.
//   - "fail:<client>" and "fail:*": sign-in attempts of one client (an IPv4
//     address or an IPv6 /56) and of all of them, counted in a window of
//     loginWindow that starts with the first attempt.
//   - "start:<client>": the single sign-ons one client started, counted
//     the same way.
//
// The CSRF token of a stored session is derived from its token (csrfToken),
// so the store holds no secret a reader could replay.
const (
	// storeTimeout bounds the store calls of a request, so a store that hangs
	// cannot hold docs requests.
	storeTimeout = 2 * time.Second
	// seenEvery is how often a session's last use is written.
	seenEvery      = time.Minute
	globalFailKey  = "fail:*"
	maxFailKeySize = 64
)

// storedSession is a session as the store keeps it.
type storedSession struct {
	Created time.Time `json:"created"`
	Method  string    `json:"method"`
	Reader  *Reader   `json:"reader,omitempty"`
}

func sessionKey(sum [32]byte) string { return "session:" + hex.EncodeToString(sum[:]) }
func seenKey(sum [32]byte) string    { return "seen:" + hex.EncodeToString(sum[:]) }

// failKey is the store key of the sign-in attempts of ip.
func failKey(ip string) string { return clientStoreKey("fail:", ip) }

// startKey is the store key of the single sign-ons ip started.
func startKey(ip string) string { return clientStoreKey("start:", ip) }

// clientStoreKey is the store key of ip's client after prefix.
func clientStoreKey(prefix, ip string) string {
	k := failureKey(ip)
	if len(k) > maxFailKeySize {
		sum := sha256.Sum256([]byte(k))
		k = "h:" + hex.EncodeToString(sum[:])
	}
	return prefix + k
}

// csrfToken derives the CSRF token of a stored session from its token, which
// only the reader's cookie holds: it cannot be computed from the digest the
// store keeps.
func csrfToken(tok string) string {
	m := hmac.New(sha256.New, []byte(tok))
	m.Write([]byte("dovela docs csrf"))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func millis(t time.Time) []byte { return strconv.AppendInt(nil, t.UnixMilli(), 10) }

func storeContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), storeTimeout)
}

// current returns the session of r, or nil when there is none. Only the
// store fails; without one this is lookup.
func (d *docs) current(r *http.Request) (*session, error) {
	if d.cfg.Store == nil {
		s, _, _ := d.lookup(r)
		return s, nil
	}
	c, err := r.Cookie(d.cookieName(r))
	if err != nil || c.Value == "" || len(c.Value) > 128 {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(c.Value))
	ctx, cancel := storeContext(r)
	defer cancel()
	seen, ok, err := d.cfg.Store.Get(ctx, seenKey(sum))
	if err != nil || !ok {
		return nil, err
	}
	raw, ok, err := d.cfg.Store.Get(ctx, sessionKey(sum))
	if err != nil || !ok {
		return nil, err
	}
	var st storedSession
	ms, perr := strconv.ParseInt(string(seen), 10, 64)
	if perr != nil || json.Unmarshal(raw, &st) != nil || st.Created.IsZero() || (st.Method == MethodSSO) != (st.Reader != nil) ||
		(st.Method != MethodSSO && st.Method != MethodKey) {
		return nil, nil // not a session the docs wrote
	}
	s := &session{csrf: csrfToken(c.Value), created: st.Created, seen: time.UnixMilli(ms), lifetime: sessionLifetime, reader: st.Reader}
	if st.Reader != nil {
		s.lifetime = ssoLifetime
	}
	now := time.Now()
	if s.expired(now) {
		// Its keys expire on their own; deleting them early is a courtesy.
		_ = d.cfg.Store.Delete(ctx, sessionKey(sum))
		_ = d.cfg.Store.Delete(ctx, seenKey(sum))
		return nil, nil
	}
	if now.Sub(s.seen) >= seenEvery {
		if err := d.cfg.Store.Set(ctx, seenKey(sum), millis(now), sessionIdle); err != nil {
			return nil, err
		}
		s.seen = now
	}
	return s, nil
}

// openSession opens a session for reader (nil for the access key) and
// returns its token.
func (d *docs) openSession(r *http.Request, reader *Reader) (string, error) {
	if d.cfg.Store == nil {
		t, _ := d.newSession(reader)
		return t, nil
	}
	t := token()
	sum := sha256.Sum256([]byte(t))
	now := time.Now()
	st, lifetime := storedSession{Created: now, Method: MethodKey}, sessionLifetime
	if reader != nil {
		st.Method, st.Reader, lifetime = MethodSSO, reader, ssoLifetime
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return "", err
	}
	ctx, cancel := storeContext(r)
	defer cancel()
	// The session first: without its "seen" key it does not work yet.
	if err := d.cfg.Store.Set(ctx, sessionKey(sum), raw, lifetime); err != nil {
		return "", err
	}
	if err := d.cfg.Store.Set(ctx, seenKey(sum), millis(now), sessionIdle); err != nil {
		return "", err
	}
	return t, nil
}

// closeSession ends the session of r.
func (d *docs) closeSession(r *http.Request) error {
	if d.cfg.Store == nil {
		if _, key, ok := d.lookup(r); ok {
			d.mu.Lock()
			delete(d.sessions, key)
			d.mu.Unlock()
		}
		return nil
	}
	c, err := r.Cookie(d.cookieName(r))
	if err != nil || c.Value == "" || len(c.Value) > 128 {
		return nil
	}
	sum := sha256.Sum256([]byte(c.Value))
	ctx, cancel := storeContext(r)
	defer cancel()
	if err := d.cfg.Store.Delete(ctx, sessionKey(sum)); err != nil {
		return err
	}
	return d.cfg.Store.Delete(ctx, seenKey(sum))
}

// allow counts a sign-in attempt of ip before its key or callback is
// checked, and returns whether it may go ahead (see attempt). With a store,
// an attempt over a limit is taken back at once, so refused attempts count
// toward neither limit, as in memory; once "fail:*" passes globalFailures,
// a client's second attempt in its window is refused.
func (d *docs) allow(r *http.Request, ip string) (verdict, error) {
	if d.cfg.Store == nil {
		return d.attempt(ip), nil
	}
	ctx, cancel := storeContext(r)
	defer cancel()
	key := failKey(ip)
	n, err := d.cfg.Store.Increment(ctx, key, 1, loginWindow)
	if err != nil {
		return limited, err
	}
	if n > loginFailures {
		// A counter left one too high only makes the limit stricter, and
		// expires with its window.
		_, _ = d.cfg.Store.Increment(ctx, key, -1, loginWindow)
		return limited, nil
	}
	g, err := d.cfg.Store.Increment(ctx, globalFailKey, 1, loginWindow)
	if err != nil {
		_, _ = d.cfg.Store.Increment(ctx, key, -1, loginWindow)
		return limited, err
	}
	if g > globalFailures && n > pressureAttempts {
		_, _ = d.cfg.Store.Increment(ctx, key, -1, loginWindow)
		_, _ = d.cfg.Store.Increment(ctx, globalFailKey, -1, loginWindow)
		return pressured, nil
	}
	return admitted, nil
}

// mayStart counts a single sign-on that ip starts and reports whether it
// may (see startSSO). With a store the count is "start:<client>", and a
// start over the limit is taken back.
func (d *docs) mayStart(r *http.Request, ip string) (bool, error) {
	if d.cfg.Store == nil {
		return d.startSSO(ip), nil
	}
	ctx, cancel := storeContext(r)
	defer cancel()
	key := startKey(ip)
	n, err := d.cfg.Store.Increment(ctx, key, 1, loginWindow)
	if err != nil {
		return false, err
	}
	if n > ssoStarts {
		_, _ = d.cfg.Store.Increment(ctx, key, -1, loginWindow)
		return false, nil
	}
	return true, nil
}

// forgive takes back the attempt of a sign-in that succeeded (see
// succeeded).
func (d *docs) forgive(r *http.Request, ip string) {
	if d.cfg.Store == nil {
		d.succeeded(ip)
		return
	}
	ctx, cancel := storeContext(r)
	defer cancel()
	// On failure the counters stay one too high: stricter, never looser.
	_, _ = d.cfg.Store.Increment(ctx, failKey(ip), -1, loginWindow)
	_, _ = d.cfg.Store.Increment(ctx, globalFailKey, -1, loginWindow)
}

// unavailable answers 503 when the store fails: the docs refuse rather than
// guess. api selects a JSON problem instead of the sign-in page.
func (d *docs) unavailable(w http.ResponseWriter, r *http.Request, err error, api bool) {
	d.logger.Error("dovela: the docs state store failed", "path", r.URL.Path, "error", err)
	w.Header().Set("Retry-After", "5")
	if api {
		d.jsonError(w, r, http.StatusServiceUnavailable, "docs_unavailable", "api.storeUnavailable")
		return
	}
	p := d.page(r, nil, "title.signin", "login")
	p.Next = safeNext(r.URL.Query().Get("next"))
	if !strings.HasPrefix(r.URL.Path, "/login") {
		p.Next = safeNext(r.URL.Path) // a docs page: back to it once signed in
	}
	p.Error = p.T("login.err.store")
	d.render(w, r, http.StatusServiceUnavailable, "login", p)
}
