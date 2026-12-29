// Package ui serves the protected documentation UI: endpoint reference, flow
// and sequence diagrams, data model, architecture map, error catalog,
// try-it console with traced requests, and simulations that always roll back.
//
// Security model:
//   - Everything except the login page and static assets requires a session.
//     Operators unlock the docs with an access key (compared in constant time),
//     or sign in with an identity provider (Config.SignIn, single sign-on),
//     holding one of Config.ReadRoles; failed attempts are rate limited per
//     client IP.
//   - Sessions are random 256-bit tokens held in an HttpOnly cookie: over
//     HTTPS a __Host- cookie (Secure, Path=/, bound to this host), over plain
//     HTTP one scoped to the docs prefix (Secure unless explicitly disabled).
//     It is SameSite=Strict, or Lax with single sign-on, whose redirect back
//     from the provider is a cross-site navigation. The server keeps only
//     their SHA-256 digests, in memory or in Config.Store, which replicas
//     share; they expire after an idle period and an absolute lifetime.
//   - With SendRoles or SimulateRoles, only readers holding one of the roles
//     may send live requests or run simulations; the server enforces it.
//     Choosing the caller of a simulation needs one of SimulateAsRoles and
//     single sign-on; by default nobody may.
//     DeadLetterRoles guard the dead-letter page the same way, reading
//     included: it shows message payloads. So do TaskRoles the scheduled
//     tasks, whose errors it shows.
//   - State-changing requests need the session's CSRF token and a same-origin
//     Origin / Sec-Fetch-Site. Pages carry the token masked with a fresh
//     random pad on every response, so compressing them leaks nothing
//     (BREACH).
//   - Pages are served with a strict Content-Security-Policy: no inline
//     scripts or styles, no third-party origins. Authenticated responses are
//     never cached.
//
// The UI is server-rendered and works without JavaScript; app.js adds
// in-place navigation, search, the try-it console and other enhancements.
package ui

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela/internal/clientkey"
	"github.com/LautaroTiamat/dovela/internal/diagram"
	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

//go:embed assets templates
var files embed.FS

// Config configures the docs UI.
type Config struct {
	Prefix       string
	AccessKey    string
	SecureCookie bool
	Title        string
	Logger       *slog.Logger
	APIKeyHeader string
	// Language is the default language of the UI ("en" or "es"); readers may
	// switch it. Empty means English.
	Language string
	// APILanguage is the language of Dovela's own messages in API responses
	// (APP_LANGUAGE); the error catalog shows those messages.
	APILanguage string
	// Simulate runs a simulation; nil when simulations are unavailable.
	Simulate func(ctx context.Context, id string, req sim.Request) (*sim.Result, error)
	// Send runs a real, traced request for the reader of r; nil when the
	// console should not offer it.
	Send func(r *http.Request, id string, req sim.Request) (*sim.Result, error)
	// ClientIP returns the client address the server trusts for r.
	ClientIP func(r *http.Request) string
	// SignIn signs readers in with an identity provider (single sign-on);
	// nil offers the access key only. With SignIn, AccessKey may be empty.
	SignIn SignIn
	// ReadRoles lists the roles a reader signed in with SignIn must hold
	// one of to read the docs at all; "*" lets every account the provider
	// signs in read them. Required with SignIn. Sessions opened with the
	// access key are not affected.
	ReadRoles []string
	// SendRoles and SimulateRoles list the roles allowed to send live
	// requests and to run simulations. Empty allows every signed-in reader;
	// otherwise only readers signed in with SignIn who hold one of the roles
	// may, and sessions opened with the access key may not.
	SendRoles     []string
	SimulateRoles []string
	// SimulateAsRoles list the roles allowed to choose the caller that a
	// simulation runs as (its subject, scopes and claims). Empty allows
	// nobody, "*" every reader signed in with SignIn who may simulate; a
	// session opened with the access key never may. See maySimulateAs.
	SimulateAsRoles []string
	// DeadLetters, when set, adds the dead-letter page: the messages
	// consumers gave up on, to requeue or discard. DeadLetterRoles list the
	// roles allowed to see and manage them, as SendRoles do for sending.
	DeadLetters     DeadLetters
	DeadLetterRoles []string
	// Tasks, when set, adds the page of the scheduled tasks, to run, pause or
	// resume them. TaskRoles list the roles allowed to see and manage them.
	Tasks     Tasks
	TaskRoles []string
	// OnAction, when set, is called for every sign-in, failed sign-in,
	// sign-out, traced send, simulation, dead letters requeued or discarded,
	// and scheduled task run, paused or resumed.
	OnAction func(ctx context.Context, a Action)
	// HTTPS reports whether r reached the server over HTTPS, directly or
	// through a trusted proxy. The session cookie is then named with the
	// __Host- prefix. Nil means never.
	HTTPS func(r *http.Request) bool
	// Store keeps the sessions and the count of sign-in attempts, shared by
	// replicas; nil keeps them in this process (see store.go).
	Store Store
}

// Session, login and preference limits.
const (
	cookieName      = "dovela_docs"
	hostCookieName  = "__Host-dovela_docs" // over HTTPS: host-only, Secure, Path=/
	langCookie      = "dovela_docs_lang"
	themeCookie     = "dovela_docs_theme"
	prefMaxAge      = 365 * 24 * 60 * 60
	sessionIdle     = time.Hour
	sessionLifetime = 12 * time.Hour
	// ssoLifetime bounds a session opened with single sign-on: the reader's
	// roles are read once, at sign-in, so they are read again at least this
	// often.
	ssoLifetime    = 8 * time.Hour
	maxSessions    = 1000
	loginWindow    = 15 * time.Minute
	loginFailures  = 10
	maxFailureKeys = 10_000 // clients with recent failed sign-ins kept in memory
	// globalFailures is how many sign-in attempts of all clients together
	// in loginWindow put the sign-in under pressure: from then on, until
	// fewer than that many are recent, each client may make
	// pressureAttempts in loginWindow instead of loginFailures. Many
	// addresses cannot add up to a brute force, and nobody is locked out:
	// an operator with the right key still signs in on the first try.
	globalFailures   = 1000
	pressureAttempts = 1
	// ssoStarts bounds the single sign-ons a client may start in
	// loginWindow: each one may keep state in the store until it expires.
	ssoStarts   = 20
	gzipMinSize = 1024
)

// CSP of every docs response.
const csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

type session struct {
	csrf     string
	created  time.Time
	seen     time.Time
	lifetime time.Duration
	reader   *Reader // nil for a session opened with the access key
}

// expired reports whether s ended by now: idle too long, or too old.
func (s *session) expired(now time.Time) bool {
	return now.Sub(s.seen) > sessionIdle || now.Sub(s.created) > s.lifetime
}

type docs struct {
	cfg      Config
	m        *model.Manifest
	groups   []tagGroup
	openapi  []byte
	asyncapi []byte // nil without streams, or when it could not be built
	manifest []byte
	keyHash  [32]byte
	tmpl     *template.Template
	cache    *diagramCache
	assets   map[string]*asset
	logger   *slog.Logger

	mu       sync.Mutex
	sessions map[[32]byte]*session
	failures map[string][]time.Time
	recent   []time.Time // the last globalFailures counted sign-in attempts, oldest first
	starts   map[string][]time.Time
}

// New returns the docs handler, to be mounted at cfg.Prefix + "/".
func New(cfg Config, m *model.Manifest, openapi []byte) (http.Handler, error) {
	if cfg.AccessKey == "" && cfg.SignIn == nil || cfg.AccessKey != "" && len(cfg.AccessKey) < 32 {
		return nil, errors.New("dovela: docs access key too short")
	}
	if cfg.SignIn != nil && len(cfg.ReadRoles) == 0 {
		return nil, errors.New("dovela: docs single sign-on needs the roles that may read the docs (or * for every account)")
	}
	if cfg.Prefix == "" || !strings.HasPrefix(cfg.Prefix, "/") || strings.HasSuffix(cfg.Prefix, "/") {
		return nil, errors.New("dovela: docs prefix must start with / and not end with /")
	}
	if cfg.Language == "" {
		cfg.Language = lang.English
	}
	if !lang.Supported(cfg.Language) {
		return nil, errors.New("dovela: unsupported docs language " + cfg.Language)
	}
	if cfg.APILanguage == "" {
		cfg.APILanguage = lang.English
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.ClientIP == nil {
		cfg.ClientIP = func(r *http.Request) string { return r.RemoteAddr }
	}
	if cfg.Title == "" {
		cfg.Title = m.App.Name
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	assets, err := loadAssets()
	if err != nil {
		return nil, err
	}
	d := &docs{
		cfg: cfg, m: m, groups: groupEndpoints(m), openapi: openapi, manifest: raw,
		keyHash:  sha256.Sum256([]byte(cfg.AccessKey)),
		assets:   assets,
		logger:   cfg.Logger,
		sessions: map[[32]byte]*session{},
		failures: map[string][]time.Time{},
		starts:   map[string][]time.Time{},
	}
	d.asyncapi = buildAsyncAPI(m, cfg.Logger)
	d.cache = newDiagramCache(d.diagramModel())
	d.tmpl, err = template.New("").Funcs(d.funcs()).ParseFS(files, "templates/*.html")
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", d.loginPage)
	mux.HandleFunc("POST /login", d.login)
	mux.HandleFunc("GET /login/sso", d.ssoStart)
	mux.HandleFunc("GET /login/callback", d.ssoCallback)
	mux.HandleFunc("GET /assets/{name}", d.asset)

	mux.Handle("POST /logout", d.signOut())
	mux.Handle("GET /{$}", d.auth(d.overview, false))
	mux.Handle("GET /endpoints/{id}", d.auth(d.endpoint, false))
	mux.Handle("GET /model", d.auth(d.dataModel, false))
	mux.Handle("GET /architecture", d.auth(d.architecture, false))
	mux.Handle("GET /errors", d.auth(d.errorsPage, false))
	mux.Handle("GET /search.json", d.auth(d.searchIndex, false))
	mux.Handle("GET /openapi.json", d.auth(d.openAPI, false))
	mux.Handle("GET /asyncapi.json", d.auth(d.asyncAPI, false))
	mux.Handle("GET /manifest.json", d.auth(d.manifestJSON, false))
	mux.Handle("GET /diagrams/{name}", d.auth(d.diagramFile, false))
	mux.Handle("POST /api/simulate/{id}", d.auth(d.simulate, true))
	mux.Handle("POST /api/send/{id}", d.auth(d.send, true))
	mux.Handle("GET /dead-letters", d.auth(d.deadLettersPage, false))
	mux.Handle("POST /dead-letters", d.auth(d.deadLettersAct, true))
	mux.Handle("GET /tasks", d.auth(d.tasksPage, false))
	mux.Handle("POST /tasks", d.auth(d.tasksAct, true))
	mux.Handle("/", d.auth(func(w http.ResponseWriter, r *http.Request, _ *session) {
		d.notFound(w, r)
	}, false))

	inner := http.StripPrefix(cfg.Prefix, d.preferences(mux))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		// Every resource of the docs is their own (or data: images), so the
		// pages can refuse to embed anything that does not opt in.
		h.Set("Cross-Origin-Embedder-Policy", "require-corp")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		// Browsers send "Origin: null" on form posts under "no-referrer", which would
		// fail the same-origin check of sign-in; "same-origin" still sends no
		// referrer to other sites.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		inner.ServeHTTP(w, r)
	}), nil
}

// ───────────────────────────── preferences ─────────────────────────────

// Themes a reader may choose; "system" follows the operating system.
var themes = map[string]bool{"system": true, "light": true, "dark": true}

// language is the reader's language: their cookie, else the configured default.
func (d *docs) language(r *http.Request) string {
	if c, err := r.Cookie(langCookie); err == nil && lang.Supported(c.Value) {
		return c.Value
	}
	return d.cfg.Language
}

// theme is the reader's color scheme choice.
func theme(r *http.Request) string {
	if c, err := r.Cookie(themeCookie); err == nil && themes[c.Value] {
		return c.Value
	}
	return "system"
}

// preferences handles ?lang= and ?theme= on any page: it stores the choice in
// a cookie and redirects to the same address without the parameter, so the
// switches work without JavaScript and URLs stay clean. Unknown values are
// ignored.
func (d *docs) preferences(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || (!r.URL.Query().Has("lang") && !r.URL.Query().Has("theme")) {
			next.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		if l := q.Get("lang"); lang.Supported(l) {
			d.prefCookie(w, langCookie, l, true)
		}
		if t := q.Get("theme"); themes[t] {
			// Readable by app.js, which switches the theme in place.
			d.prefCookie(w, themeCookie, t, false)
		}
		q.Del("lang")
		q.Del("theme")
		target := d.cfg.Prefix + safeNext(r.URL.Path)
		if len(q) > 0 {
			target += "?" + q.Encode()
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, target, http.StatusSeeOther)
	})
}

func (d *docs) prefCookie(w http.ResponseWriter, name, value string, httpOnly bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     d.cfg.Prefix + "/",
		MaxAge:   prefMaxAge,
		HttpOnly: httpOnly,
		Secure:   d.cfg.SecureCookie,
		SameSite: http.SameSiteLaxMode,
	})
}

// ───────────────────────────── sessions ─────────────────────────────

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("dovela: crypto/rand failed: " + err.Error())
	}
	return b
}

func token() string { return base64.RawURLEncoding.EncodeToString(randomBytes(32)) }

// maskToken returns tok XORed with a fresh random pad, pad first. Every page
// carries a different string for the same token.
func maskToken(tok string) string {
	pad := randomBytes(len(tok))
	out := make([]byte, 2*len(tok))
	copy(out, pad)
	for i := range len(tok) {
		out[len(tok)+i] = tok[i] ^ pad[i]
	}
	return base64.RawURLEncoding.EncodeToString(out)
}

// unmaskToken reverses maskToken.
func unmaskToken(masked string) (string, bool) {
	b, err := base64.RawURLEncoding.DecodeString(masked)
	if err != nil || len(b) == 0 || len(b)%2 != 0 || len(b) > 256 {
		return "", false
	}
	n := len(b) / 2
	out := make([]byte, n)
	for i := range n {
		out[i] = b[n+i] ^ b[i]
	}
	return string(out), true
}

// newSession opens a session: for reader, signed in with single sign-on, or
// for the access key when reader is nil.
func (d *docs) newSession(reader *Reader) (string, *session) {
	t := token()
	now := time.Now()
	s := &session{csrf: token(), created: now, seen: now, lifetime: sessionLifetime, reader: reader}
	if reader != nil {
		s.lifetime = ssoLifetime
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweepLocked(now)
	if len(d.sessions) >= maxSessions {
		// Drop the least recently used session.
		var oldest [32]byte
		var when time.Time
		for k, v := range d.sessions {
			if when.IsZero() || v.seen.Before(when) {
				oldest, when = k, v.seen
			}
		}
		delete(d.sessions, oldest)
	}
	d.sessions[sha256.Sum256([]byte(t))] = s
	return t, s
}

func (d *docs) sweepLocked(now time.Time) {
	for k, s := range d.sessions {
		if s.expired(now) {
			delete(d.sessions, k)
		}
	}
	sweepTimes(d.failures, now)
	sweepTimes(d.starts, now)
}

func (d *docs) lookup(r *http.Request) (*session, [32]byte, bool) {
	c, err := r.Cookie(d.cookieName(r))
	if err != nil || c.Value == "" || len(c.Value) > 128 {
		return nil, [32]byte{}, false
	}
	key := sha256.Sum256([]byte(c.Value))
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[key]
	if !ok {
		return nil, key, false
	}
	if s.expired(now) {
		delete(d.sessions, key)
		return nil, key, false
	}
	s.seen = now
	return s, key, true
}

// https reports whether r reached the server over HTTPS.
func (d *docs) https(r *http.Request) bool { return d.cfg.HTTPS != nil && d.cfg.HTTPS(r) }

// cookieName is the name of the session cookie for r: over HTTPS the
// __Host- prefix makes browsers refuse it unless it is Secure, has Path=/
// and no Domain, so a sibling subdomain can neither set nor overwrite it.
func (d *docs) cookieName(r *http.Request) string {
	if d.https(r) {
		return hostCookieName
	}
	return cookieName
}

// cookie sets (or, with maxAge -1, clears) the session cookie.
func (d *docs) cookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	c := &http.Cookie{
		Name:     cookieName,
		Value:    value,
		Path:     d.cfg.Prefix + "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   d.cfg.SecureCookie,
		SameSite: http.SameSiteStrictMode,
	}
	if d.cfg.SignIn != nil {
		// The provider sends the browser back with a cross-site navigation,
		// and the redirect into the docs that follows it would not carry a
		// Strict cookie. Lax cookies travel only on top-level GETs from
		// other sites, which change nothing; every POST still needs the CSRF
		// token and a same-origin request.
		c.SameSite = http.SameSiteLaxMode
	}
	if d.https(r) {
		c.Name, c.Path, c.Secure = hostCookieName, "/", true
	}
	http.SetCookie(w, c)
}

// sameOrigin rejects cross-site state-changing requests. A browser's own
// Sec-Fetch-Site, which pages cannot set, settles it: "same-origin" is
// accepted whatever the Host header says, so a proxy that rewrites Host
// (nginx's default proxy_pass) does not break the docs. Without it (older
// browsers), the Origin must name this host.
func sameOrigin(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	switch site {
	case "same-origin":
		return true
	case "", "none":
	default:
		return false
	}
	o := r.Header.Get("Origin")
	if o == "null" {
		// An opaque origin (a strict referrer policy, a sandboxed frame), and
		// no Sec-Fetch-Site to vouch for it.
		return false
	}
	if o != "" {
		u, err := url.Parse(o)
		if err != nil || u.Host != r.Host {
			return false
		}
	}
	return true
}

type authed func(w http.ResponseWriter, r *http.Request, s *session)

// auth requires a session; mutating requests also need the CSRF token.
func (d *docs) auth(next authed, mutating bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api := mutating || strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/search.json" || r.Method != http.MethodGet
		s, err := d.current(r)
		if err != nil {
			d.unavailable(w, r, err, api)
			return
		}
		if s == nil {
			if api {
				d.jsonError(w, r, http.StatusUnauthorized, "unauthenticated", "api.unauthenticated")
				return
			}
			target := d.cfg.Prefix + "/login"
			if p := r.URL.Path; p != "/" && p != "" {
				target += "?" + url.Values{"next": {p}}.Encode()
			}
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		if mutating {
			masked := r.Header.Get("X-Dovela-CSRF")
			if masked == "" {
				r.Body = http.MaxBytesReader(w, r.Body, 4096)
				masked = r.PostFormValue("csrf")
			}
			tok, valid := unmaskToken(masked)
			if !sameOrigin(r) || !valid || subtle.ConstantTimeCompare([]byte(tok), []byte(s.csrf)) != 1 {
				d.jsonError(w, r, http.StatusForbidden, "csrf", "api.csrf")
				return
			}
		}
		next(w, r, s)
	})
}

// failureKey groups sign-in failures by client: one IPv4 address, or one
// IPv6 /56, the block a home connection usually gets, so rotating addresses
// inside it does not reset the count.
func failureKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || a.Unmap().Is4() {
		return clientkey.Of(ip)
	}
	p, err := a.WithZone("").Prefix(56)
	if err != nil {
		return ip
	}
	return p.String()
}

// verdict is the outcome of counting a sign-in attempt (attempt, allow).
type verdict int

const (
	admitted  verdict = iota // counted: the key or the callback is checked
	limited                  // the client made loginFailures attempts in loginWindow
	pressured                // under pressure, the client made its pressureAttempts
)

// attempt counts a sign-in attempt of ip before its key is compared, and
// returns whether it may go ahead. Checking and counting under one lock
// means concurrent attempts cannot all pass the check before any of them is
// counted. A successful attempt is taken back with succeeded.
//
// Each client may make loginFailures attempts in loginWindow. While the
// clients together made globalFailures, each may make only
// pressureAttempts: a botnet gets one guess per address, and an operator
// with the right key still gets in.
func (d *docs) attempt(ip string) verdict {
	key := failureKey(ip)
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	recent := recentLocked(d.failures, key, now)
	i := 0
	for i < len(d.recent) && now.Sub(d.recent[i]) >= loginWindow {
		i++
	}
	d.recent = d.recent[i:]
	switch {
	case len(recent) >= loginFailures:
		return limited
	case len(d.recent) >= globalFailures && len(recent) >= pressureAttempts:
		return pressured
	}
	d.countLocked(key, now)
	return admitted
}

// startSSO counts a single sign-on that ip starts, and reports whether it
// may: ssoStarts in loginWindow.
func (d *docs) startSSO(ip string) bool {
	key := failureKey(ip)
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(recentLocked(d.starts, key, now)) >= ssoStarts {
		return false
	}
	rememberLocked(d.starts, key, now)
	return true
}

// recentLocked returns the times of key in m that fall in loginWindow, and
// forgets the older ones.
func recentLocked(m map[string][]time.Time, key string, now time.Time) []time.Time {
	var recent []time.Time
	for _, t := range m[key] {
		if now.Sub(t) < loginWindow {
			recent = append(recent, t)
		}
	}
	if len(recent) == 0 {
		delete(m, key) // nothing to remember
	} else {
		m[key] = recent
	}
	return recent
}

// rememberLocked adds now to the times of key in m. Memory stays bounded
// however many addresses an attacker uses: past maxFailureKeys clients,
// stale ones are forgotten first, then arbitrary ones.
func rememberLocked(m map[string][]time.Time, key string, now time.Time) {
	if _, ok := m[key]; !ok && len(m) >= maxFailureKeys {
		sweepTimes(m, now)
		for k := range m {
			if len(m) < maxFailureKeys {
				break
			}
			delete(m, k)
		}
	}
	m[key] = append(m[key], now)
}

// sweepTimes forgets the clients of m without a time in loginWindow.
func sweepTimes(m map[string][]time.Time, now time.Time) {
	for k, ts := range m {
		if len(ts) == 0 || now.Sub(ts[len(ts)-1]) > loginWindow {
			delete(m, k)
		}
	}
}

// succeeded takes back the attempt counted for a correct key.
func (d *docs) succeeded(ip string) {
	key := failureKey(ip)
	d.mu.Lock()
	defer d.mu.Unlock()
	if ts := d.failures[key]; len(ts) > 0 {
		if d.failures[key] = ts[:len(ts)-1]; len(ts) == 1 {
			delete(d.failures, key)
		}
	}
	if n := len(d.recent); n > 0 {
		d.recent = d.recent[:n-1]
	}
}

func (d *docs) countLocked(key string, now time.Time) {
	if len(d.recent) >= globalFailures {
		// Under pressure only the latest attempts matter: the window keeps
		// globalFailures of them, so memory stays bounded.
		d.recent = d.recent[1:]
	}
	d.recent = append(d.recent, now)
	rememberLocked(d.failures, key, now)
}

// refuse answers a sign-in attempt that v did not admit, on the sign-in
// page p.
func (d *docs) refuse(w http.ResponseWriter, r *http.Request, p *page, v verdict) {
	w.Header().Set("Retry-After", "900")
	p.Error = p.T("login.err.limited")
	if v == pressured {
		p.Error = p.T("login.err.pressure")
	}
	d.render(w, r, http.StatusTooManyRequests, "login", p)
}

// safeNext keeps post-login redirects inside the docs: a clean absolute
// path, without dot segments (which could climb out of the prefix). Docs
// paths are already decoded and never need the characters that browsers or
// routers reinterpret, so a value with a backslash, a percent sign ("%2e%2e",
// "%2f"), "?" or "#" (which hide a dot segment from path.Clean: "/..#") or a
// control character (which browsers drop from URLs) leads to the overview.
func safeNext(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsAny(next, `\%?#`) {
		return "/"
	}
	for _, c := range next {
		if c < 0x20 || c == 0x7f {
			return "/"
		}
	}
	clean := path.Clean(next)
	if strings.HasSuffix(next, "/") && clean != "/" {
		clean += "/"
	}
	return clean
}

func (d *docs) loginPage(w http.ResponseWriter, r *http.Request) {
	s, err := d.current(r)
	if err != nil {
		d.unavailable(w, r, err, false)
		return
	}
	if s != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, d.cfg.Prefix+safeNext(r.URL.Query().Get("next")), http.StatusSeeOther)
		return
	}
	p := d.page(r, nil, "title.signin", "login")
	p.Next = safeNext(r.URL.Query().Get("next"))
	d.render(w, r, http.StatusOK, "login", p)
}

func (d *docs) login(w http.ResponseWriter, r *http.Request) {
	if d.cfg.AccessKey == "" {
		// Single sign-on only: there is no key to compare with.
		d.notFound(w, r)
		return
	}
	ip := d.cfg.ClientIP(r)
	p := d.page(r, nil, "title.signin", "login")
	if !sameOrigin(r) {
		p.Error = p.T("login.err.origin")
		d.render(w, r, http.StatusForbidden, "login", p)
		return
	}
	v, err := d.allow(r, ip)
	if err != nil {
		d.unavailable(w, r, err, false)
		return
	}
	if v != admitted {
		d.refuse(w, r, p, v)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	key := r.PostFormValue("key")
	p.Next = safeNext(r.PostFormValue("next"))
	sum := sha256.Sum256([]byte(key))
	if subtle.ConstantTimeCompare(sum[:], d.keyHash[:]) != 1 {
		d.logger.Warn("dovela: docs sign-in failed", "ip", ip)
		d.record(r, Action{Kind: ActionSignInFailed, Method: MethodKey, Status: http.StatusUnauthorized, Reason: ReasonInvalidKey})
		p.Error = p.T("login.err.invalid")
		d.render(w, r, http.StatusUnauthorized, "login", p)
		return
	}
	d.forgive(r, ip)
	t, err := d.openSession(r, nil)
	if err != nil {
		d.unavailable(w, r, err, false)
		return
	}
	d.cookie(w, r, t, int(sessionLifetime/time.Second))
	d.logger.Info("dovela: docs sign-in", "ip", ip)
	d.record(r, Action{Kind: ActionSignIn, Method: MethodKey, Status: http.StatusSeeOther})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, d.cfg.Prefix+p.Next, http.StatusSeeOther)
}

// signOut signs out. A session that expired has nothing to protect, so its
// stale cookie is cleared without the CSRF token, which the reader's page no
// longer matches; a live session still needs the token, so another site
// cannot sign the reader out.
func (d *docs) signOut() http.Handler {
	live := d.auth(d.logout, true)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, err := d.current(r)
		if err != nil {
			d.unavailable(w, r, err, true)
			return
		}
		if s != nil {
			live.ServeHTTP(w, r)
			return
		}
		// A post from another site carries no cookie, so a live session looks
		// expired here: clearing the cookie would sign the reader out.
		if sameOrigin(r) {
			d.cookie(w, r, "", -1)
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, d.cfg.Prefix+"/login", http.StatusSeeOther)
	})
}

func (d *docs) logout(w http.ResponseWriter, r *http.Request, s *session) {
	if err := d.closeSession(r); err != nil {
		// The session lives on: say so, and keep the cookie for a retry.
		d.unavailable(w, r, err, true)
		return
	}
	d.cookie(w, r, "", -1)
	d.record(r, Action{Kind: ActionSignOut, Method: s.method(), Subject: s.subject(), Status: http.StatusSeeOther})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, d.cfg.Prefix+"/login", http.StatusSeeOther)
}

// ───────────────────────────── responses ─────────────────────────────

var gzipPool = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return w
}}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		enc, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(enc), "gzip") && strings.TrimSpace(strings.ReplaceAll(q, " ", "")) != "q=0" {
			return true
		}
	}
	return false
}

// write sends a dynamic response: never cached, gzip-compressed when the
// client accepts it and the body is worth it.
func (d *docs) write(w http.ResponseWriter, r *http.Request, status int, ctype string, body []byte) {
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Add("Vary", "Accept-Encoding")
	if len(body) >= gzipMinSize && acceptsGzip(r) {
		var buf bytes.Buffer
		zw := gzipPool.Get().(*gzip.Writer)
		zw.Reset(&buf)
		_, _ = zw.Write(body)
		_ = zw.Close()
		gzipPool.Put(zw)
		h.Set("Content-Encoding", "gzip")
		body = buf.Bytes()
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func (d *docs) jsonError(w http.ResponseWriter, r *http.Request, status int, code, key string) {
	raw, _ := json.Marshal(map[string]string{"code": code, "detail": tr(d.language(r), key)})
	d.write(w, r, status, "application/json; charset=utf-8", raw)
}

func (d *docs) render(w http.ResponseWriter, r *http.Request, status int, name string, data any) {
	var b bytes.Buffer
	if err := d.tmpl.ExecuteTemplate(&b, name, data); err != nil {
		d.logger.Error("dovela: rendering docs page", "page", name, "error", err)
		http.Error(w, "The documentation page could not be rendered.", http.StatusInternalServerError)
		return
	}
	d.write(w, r, status, "text/html; charset=utf-8", b.Bytes())
}

func (d *docs) notFound(w http.ResponseWriter, r *http.Request) {
	s, _ := d.current(r) // a store failure only hides the reader's menu
	d.render(w, r, http.StatusNotFound, "notfound", d.page(r, s, "title.notfound", ""))
}

func (d *docs) openAPI(w http.ResponseWriter, r *http.Request, _ *session) {
	if r.URL.Query().Get("download") != "" {
		w.Header().Set("Content-Disposition", `attachment; filename="openapi.json"`)
	}
	d.write(w, r, http.StatusOK, "application/json; charset=utf-8", d.openapi)
}

func (d *docs) manifestJSON(w http.ResponseWriter, r *http.Request, _ *session) {
	w.Header().Set("Content-Disposition", `attachment; filename="dovela-manifest.json"`)
	d.write(w, r, http.StatusOK, "application/json; charset=utf-8", d.manifest)
}

func (d *docs) simulate(w http.ResponseWriter, r *http.Request, s *session) {
	// The record is written on every way out, once: also when the endpoint
	// panics or aborts the request (http.ErrAbortHandler), which goes on
	// after it. By then the handler ran, as the caller that the reader chose
	// if there is one. Until there is an answer the status is 500.
	a := Action{Kind: ActionSimulate, Method: s.method(), Subject: s.subject(), Operation: r.PathValue("id"), Status: http.StatusInternalServerError}
	defer func() { d.record(r, a) }()
	a.Status = d.runSimulation(w, r, s, &a)
}

// runSimulation answers a simulation request and returns the status of the
// simulated response, or the status the docs answered with when it did not
// run. It writes in a what the record says about the caller that the reader
// chose, before the simulation runs: SimulatedAs when the simulation runs as
// that caller, and SimulatedAs with the reason ReasonNoSimulateAsRole when
// the docs refuse the choice for the roles of the reader.
func (d *docs) runSimulation(w http.ResponseWriter, r *http.Request, s *session, a *Action) int {
	id := a.Operation
	if !allowed(s, d.cfg.SimulateRoles) {
		d.jsonError(w, r, http.StatusForbidden, "forbidden", "api.simForbidden")
		return http.StatusForbidden
	}
	if d.cfg.Simulate == nil {
		d.jsonError(w, r, http.StatusNotImplemented, "simulation_unavailable", "api.simUnavailable")
		return http.StatusNotImplemented
	}
	ep, ok := d.m.Endpoint(id)
	if !ok {
		d.jsonError(w, r, http.StatusNotFound, "unknown_endpoint", "api.unknownEndpoint")
		return http.StatusNotFound
	}
	if !ep.Simulable {
		d.jsonError(w, r, http.StatusConflict, "not_simulable", "api.notSimulable")
		return http.StatusConflict
	}
	req, ok := d.runRequest(w, r)
	if !ok {
		return http.StatusBadRequest
	}
	if req.As != nil {
		// The roles first: a reader who may not choose a caller learns
		// nothing about what a valid one looks like. Only a subject that
		// passed the checks reaches a record.
		invalid := req.As.Validate()
		if !maySimulateAs(s, d.cfg.SimulateAsRoles) {
			if invalid == nil {
				a.SimulatedAs = req.As.Subject
			}
			a.Reason = ReasonNoSimulateAsRole
			d.jsonError(w, r, http.StatusForbidden, "forbidden", "api.asForbidden")
			return http.StatusForbidden
		}
		if invalid != nil {
			return d.inputError(w, r, invalid)
		}
	}
	if !d.cookiesAllowed(req) {
		return d.inputError(w, r, &sim.InputError{Reason: sim.ReasonCookieName})
	}
	if req.As != nil && sim.HasCaller(ep) {
		// From here on the handler may run as this caller. On an endpoint
		// without a caller the choice is ignored (sim.WarnAsIgnored).
		a.SimulatedAs = req.As.Subject
	}
	res, err := d.cfg.Simulate(r.Context(), id, req)
	if err != nil {
		// Refused or failed before the handler: nothing ran as the caller.
		a.SimulatedAs = ""
	}
	return d.runResult(w, r, "simulation", id, res, err)
}

// reservedCookie reports whether name is a session cookie of the docs
// themselves. The console has no field for a cookie parameter with such a
// name and refuses a value for it: the session of the reader is never
// something to type, copy or send to an endpoint.
func reservedCookie(name string) bool { return name == cookieName || name == hostCookieName }

// consoleCookies returns the cookie parameters of ep that the console has a
// field for: each declared name once, without the reserved ones.
func consoleCookies(ep *model.Endpoint) []model.Param {
	var out []model.Param
	seen := map[string]bool{}
	for _, p := range ep.Params {
		if p.In != "cookie" || reservedCookie(p.Name) || seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		out = append(out, p)
	}
	return out
}

// cookiesAllowed reports whether req names no reserved cookie. That each
// name is declared by the endpoint, and each value one a cookie can hold, is
// checked where the Cookie header is built (sim).
func (d *docs) cookiesAllowed(req sim.Request) bool {
	for name := range req.Cookies {
		if reservedCookie(name) {
			return false
		}
	}
	return true
}

// inputKeys are the texts of the reasons of a sim.InputError.
var inputKeys = map[string]string{
	sim.ReasonSubject:     "api.as.subject",
	sim.ReasonScopes:      "api.as.scopes",
	sim.ReasonClaims:      "api.as.claims",
	sim.ReasonAsOnSend:    "api.as.send",
	sim.ReasonCookieName:  "api.cookie.name",
	sim.ReasonCookieValue: "api.cookie.value",
	sim.ReasonCookieSize:  "api.cookie.size",
}

// inputError answers 400 with the reason of err, a *sim.InputError, and
// returns the status. The answer never repeats what was refused.
func (d *docs) inputError(w http.ResponseWriter, r *http.Request, err error) int {
	key := "api.invalidRequest"
	var ie *sim.InputError
	if errors.As(err, &ie) && inputKeys[ie.Reason] != "" {
		key = inputKeys[ie.Reason]
	}
	d.jsonError(w, r, http.StatusBadRequest, "invalid_request", key)
	return http.StatusBadRequest
}

// send runs a real request through the application's complete middleware
// chain and returns it with its trace. The reader's API key travels in the
// request headers, over the docs session and its CSRF check; it is used for
// this request only and never logged or stored.
func (d *docs) send(w http.ResponseWriter, r *http.Request, s *session) {
	// Recorded on every way out, like a simulation.
	a := Action{Kind: ActionSend, Method: s.method(), Subject: s.subject(), Operation: r.PathValue("id"), Status: http.StatusInternalServerError}
	defer func() { d.record(r, a) }()
	a.Status = d.runSend(w, r, s, a.Operation)
}

// runSend answers a traced send and returns the status of the real
// response, or the status the docs answered with when it did not run.
func (d *docs) runSend(w http.ResponseWriter, r *http.Request, s *session, id string) int {
	if !allowed(s, d.cfg.SendRoles) {
		d.jsonError(w, r, http.StatusForbidden, "forbidden", "api.sendForbidden")
		return http.StatusForbidden
	}
	if d.cfg.Send == nil {
		d.jsonError(w, r, http.StatusNotImplemented, "send_unavailable", "api.sendUnavailable")
		return http.StatusNotImplemented
	}
	if _, ok := d.m.Endpoint(id); !ok {
		d.jsonError(w, r, http.StatusNotFound, "unknown_endpoint", "api.unknownEndpoint")
		return http.StatusNotFound
	}
	req, ok := d.runRequest(w, r)
	if !ok {
		return http.StatusBadRequest
	}
	if req.As != nil {
		// A send is a real request, with the caller of its own credentials.
		return d.inputError(w, r, &sim.InputError{Reason: sim.ReasonAsOnSend})
	}
	if !d.cookiesAllowed(req) {
		return d.inputError(w, r, &sim.InputError{Reason: sim.ReasonCookieName})
	}
	res, err := d.cfg.Send(r, id, req)
	return d.runResult(w, r, "traced request", id, res, err)
}

// runRequest reads the request a simulation or a traced send should run.
func (d *docs) runRequest(w http.ResponseWriter, r *http.Request) (sim.Request, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var req sim.Request
	if err := dec.Decode(&req); err != nil {
		d.jsonError(w, r, http.StatusBadRequest, "invalid_request", "api.invalidRequest")
		return req, false
	}
	return req, true
}

// runResult answers with the outcome of a simulation or a traced send, and
// returns the status of the run's response (or of the docs' error).
func (d *docs) runResult(w http.ResponseWriter, r *http.Request, what, id string, res *sim.Result, err error) int {
	code, failed := "simulation_failed", "api.simFailed"
	if what != "simulation" {
		code, failed = "request_failed", "api.sendFailed"
	}
	if err != nil {
		var pe *sim.ParamError
		var ie *sim.InputError
		switch {
		case errors.As(err, &ie):
			return d.inputError(w, r, err)
		case errors.Is(err, sim.ErrNotSimulable):
			d.jsonError(w, r, http.StatusConflict, "not_simulable", "api.notSimulable")
			return http.StatusConflict
		case errors.Is(err, sim.ErrUnknownEndpoint):
			d.jsonError(w, r, http.StatusNotFound, "unknown_endpoint", "api.unknownEndpoint")
			return http.StatusNotFound
		case errors.As(err, &pe):
			raw, _ := json.Marshal(map[string]string{"code": "invalid_request", "detail": tr(d.language(r), "api.missingParam", pe.Name)})
			d.write(w, r, http.StatusBadRequest, "application/json; charset=utf-8", raw)
			return http.StatusBadRequest
		default:
			d.logger.Error("dovela: "+what+" failed", "endpoint", id, "error", err)
			d.jsonError(w, r, http.StatusInternalServerError, code, failed)
			return http.StatusInternalServerError
		}
	}
	d.logger.Info("dovela: "+what, "endpoint", id, "status", res.Status, "ip", d.cfg.ClientIP(r))
	l := d.language(r)
	for i, w := range res.Warnings {
		res.Warnings[i] = phrase(l, w)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		d.jsonError(w, r, http.StatusInternalServerError, code, failed)
		return http.StatusInternalServerError
	}
	d.write(w, r, http.StatusOK, "application/json; charset=utf-8", raw)
	return res.Status
}

// ───────────────────────────── static assets ─────────────────────────────

// asset is an embedded file, prepared once: its type, validator and a gzip
// copy when that is smaller.
type asset struct {
	data  []byte
	gz    []byte
	ctype string
	etag  string
}

// assetVersion busts caches when the embedded assets change.
var assetVersion = func() string {
	h := sha256.New()
	_ = fs.WalkDir(files, "assets", func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			b, _ := files.ReadFile(p)
			h.Write(b)
		}
		return nil
	})
	h.Write([]byte(diagram.CSS))
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

func loadAssets() (map[string]*asset, error) {
	out := map[string]*asset{}
	add := func(name string, data []byte) {
		a := &asset{data: data, ctype: mime.TypeByExtension(path.Ext(name)), etag: `"` + assetVersion + `"`}
		if a.ctype == "" {
			a.ctype = "application/octet-stream"
		}
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		_, _ = zw.Write(data)
		_ = zw.Close()
		if buf.Len() < len(data) {
			a.gz = buf.Bytes()
		}
		out[name] = a
	}
	entries, err := fs.ReadDir(files, "assets")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := files.ReadFile("assets/" + e.Name())
		if err != nil {
			return nil, err
		}
		add(e.Name(), b)
	}
	// The diagram package owns the diagram styles, so the UI and the
	// standalone SVG files can never drift apart; app.css maps its colors to
	// the theme.
	add("diagram.css", []byte(diagram.CSS))
	return out, nil
}

// asset serves an embedded file. Versioned URLs (?v=<current version>) are
// cached for a year; anything else must be revalidated.
func (d *docs) asset(w http.ResponseWriter, r *http.Request) {
	a, ok := d.assets[r.PathValue("name")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	// Each encoding is a representation of its own, with an entity tag of
	// its own; both carry the version of the assets, which is what a
	// revalidation asks about.
	body, etag, gz := a.data, a.etag, a.gz != nil && acceptsGzip(r)
	if gz {
		body, etag = a.gz, strings.TrimSuffix(a.etag, "\"")+"-gzip\""
	}
	h.Set("ETag", etag)
	h.Add("Vary", "Accept-Encoding")
	if r.URL.Query().Get("v") == assetVersion {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	if match := r.Header.Get("If-None-Match"); match != "" && (strings.TrimSpace(match) == "*" || strings.Contains(match, "\""+assetVersion)) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if gz {
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
