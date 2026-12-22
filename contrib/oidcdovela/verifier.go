package oidcdovela

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/LautaroTiamat/dovela"
)

const (
	// keysTTL is how long fetched keys are used before they are fetched
	// again; if that fetch fails, the old keys stay in use. The discovery
	// document is read again with the first fetch past this age too, so a
	// provider that moves its jwks_uri is followed.
	keysTTL = time.Hour
	// minRefresh is the least time between two fetches: an unknown key ID
	// (a rotated key, or a forged token) fetches again at most this often.
	minRefresh = 10 * time.Second
	// maxResponse bounds the discovery document and the key set.
	maxResponse = 1 << 20
	// maxRedirects bounds the redirects followed for one document, as the
	// default policy of net/http does.
	maxRedirects = 10
)

// Verifier verifies bearer tokens; Verify is a dovela.TokenVerifier. It is
// safe for concurrent use.
type Verifier struct {
	s      Settings
	algs   []jose.SignatureAlgorithm
	client *http.Client
	log    *slog.Logger
	now    func() time.Time

	mu         sync.RWMutex
	inflight   chan struct{}     // closed when the fetch in progress ends; nil if none
	jwksURL    string            // from the settings or discovery
	discovered time.Time         // when jwksURL was read from the discovery document
	keys       []jose.JSONWebKey // usable public signing keys
	fetched    time.Time         // when keys were fetched
	tried      time.Time         // last fetch attempt
	lastErr    error             // of the last attempt
}

// Option changes how a Verifier talks to the provider and reports problems.
type Option func(*Verifier)

// WithHTTPClient makes the verifier fetch the provider's documents with c,
// for a proxy, client certificates or a transport of your own. OIDC_CA_FILE
// is then not used: configure c's transport instead. Each request is still
// bounded by OIDC_HTTP_TIMEOUT. A nil c keeps the default client.
//
// The verifier uses a copy of c (c itself is never changed) that refuses a
// redirect from https to another scheme, and then applies c's own
// CheckRedirect, if any.
func WithHTTPClient(c *http.Client) Option {
	return func(v *Verifier) {
		if c != nil {
			v.client = c
		}
	}
}

// WithLogger sets the logger of the verifier's warnings (keys that cannot be
// fetched). Setup uses the service's logger; New, slog.Default.
func WithLogger(log *slog.Logger) Option {
	return func(v *Verifier) {
		if log != nil {
			v.log = log
		}
	}
}

// New returns a verifier for s, which must be enabled and valid (Check). It
// does not contact the provider: keys are fetched on first use.
func New(s Settings, opts ...Option) (*Verifier, error) {
	if !s.Enabled() {
		return nil, errors.New("oidcdovela: OIDC_ISSUER is not set")
	}
	s = s.withDefaults()
	if err := s.Check(dovela.Settings{}); err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if s.CAFile != "" {
		pem, err := os.ReadFile(s.CAFile)
		if err != nil {
			return nil, fmt.Errorf("oidcdovela: OIDC_CA_FILE: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("oidcdovela: OIDC_CA_FILE holds no PEM certificate")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	v := &Verifier{
		s:       s,
		client:  &http.Client{Timeout: s.HTTPTimeout, Transport: tr},
		log:     slog.Default(),
		now:     time.Now,
		jwksURL: s.JWKSURL,
	}
	for _, a := range s.Algorithms {
		v.algs = append(v.algs, jose.SignatureAlgorithm(a))
	}
	for _, o := range opts {
		o(v)
	}
	v.client = keepHTTPS(v.client)
	return v, nil
}

// keepHTTPS returns a copy of c that refuses a redirect from https to
// another scheme: the discovery document and the keys decide which tokens
// are accepted, so they must never be read over plain http once https was
// asked for. Other redirects (https to https, or http to https during local
// development) go on to c's own CheckRedirect, or to the default limit of
// ten redirects. c is not changed: it may be shared with other code.
func keepHTTPS(c *http.Client) *http.Client {
	cp := *c
	next := c.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if prev := via[len(via)-1]; prev.URL.Scheme == "https" && req.URL.Scheme != "https" {
			return fmt.Errorf("refused a redirect from https to %s://%s: it would leave https", req.URL.Scheme, truncate(req.URL.Host))
		}
		if next != nil {
			return next(req, via)
		}
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		return nil
	}
	return &cp
}

// Ready reports whether the provider's keys are loaded; Setup registers it
// as the readiness check "oidc".
func (v *Verifier) Ready(ctx context.Context) error {
	if v == nil {
		return nil
	}
	_, err := v.keySet(ctx, false)
	return err
}

// Verify checks a bearer token and returns its caller.
func (v *Verifier) Verify(ctx context.Context, token string) (dovela.Principal, error) {
	tok, err := jwt.ParseSigned(token, v.algs)
	if err != nil {
		return dovela.Principal{}, fmt.Errorf("not a signed JWT with an accepted algorithm: %w", err)
	}
	h := tok.Headers[0]
	if v.s.TokenType != "" && !sameType(h.ExtraHeaders[jose.HeaderType], v.s.TokenType) {
		return dovela.Principal{}, fmt.Errorf("token type %v, want %s", h.ExtraHeaders[jose.HeaderType], v.s.TokenType)
	}
	keys, err := v.keySet(ctx, false)
	if err != nil {
		return dovela.Principal{}, err
	}
	cands := candidates(keys, h)
	if len(cands) == 0 && h.KeyID != "" {
		// An unknown key: the provider may have rotated its keys.
		if keys, err = v.keySet(ctx, true); err != nil {
			return dovela.Principal{}, err
		}
		cands = candidates(keys, h)
	}
	if len(cands) == 0 {
		return dovela.Principal{}, fmt.Errorf("no key of the provider matches kid %q and alg %s", h.KeyID, h.Algorithm)
	}
	var std jwt.Claims
	var all map[string]any
	verify := func() bool {
		for i := range cands {
			if tok.Claims(&cands[i], &std, &all) == nil {
				return true
			}
		}
		return false
	}
	verified := verify()
	if !verified {
		// The provider may have changed the key under the same key ID, or
		// sign without one.
		fresh, err := v.keySet(ctx, true)
		if err != nil {
			return dovela.Principal{}, err
		}
		if &fresh[0] != &keys[0] { // fetched again
			cands = candidates(fresh, h)
			verified = verify()
		}
	}
	if !verified {
		return dovela.Principal{}, errors.New("invalid signature")
	}
	if std.Expiry == nil {
		return dovela.Principal{}, errors.New("token without exp")
	}
	err = std.ValidateWithLeeway(jwt.Expected{Issuer: v.s.Issuer, AnyAudience: v.s.Audience, Time: v.now()}, v.s.ClockSkew)
	switch {
	case errors.Is(err, jwt.ErrExpired):
		return dovela.Principal{}, fmt.Errorf("token expired at %s", std.Expiry.Time().UTC().Format(time.RFC3339))
	case errors.Is(err, jwt.ErrInvalidIssuer):
		return dovela.Principal{}, fmt.Errorf("token issued by %q, want %q", truncate(std.Issuer), v.s.Issuer)
	case errors.Is(err, jwt.ErrInvalidAudience):
		return dovela.Principal{}, fmt.Errorf("token audience %q, want one of %q", truncate(strings.Join(std.Audience, ",")), strings.Join(v.s.Audience, ","))
	case err != nil:
		return dovela.Principal{}, fmt.Errorf("token not valid now: %w", err)
	}
	sub, _ := lookup(all, v.s.SubjectClaim).(string)
	if sub == "" {
		return dovela.Principal{}, fmt.Errorf("token without %s", v.s.SubjectClaim)
	}
	var scopes []string
	for _, c := range v.s.ScopesClaim {
		for _, sc := range values(lookup(all, c)) {
			if !slices.Contains(scopes, sc) {
				scopes = append(scopes, sc)
			}
		}
	}
	return dovela.Principal{Subject: sub, Scopes: scopes, Claims: all}, nil
}

// candidates returns the keys that may have signed a token with header h.
func candidates(keys []jose.JSONWebKey, h jose.Header) []jose.JSONWebKey {
	var out []jose.JSONWebKey
	for _, k := range keys {
		if (h.KeyID == "" || k.KeyID == h.KeyID) && (k.Algorithm == "" || k.Algorithm == h.Algorithm) {
			out = append(out, k)
		}
	}
	return out
}

// keySet returns the cached keys. It fetches them when there are none, when
// they are older than keysTTL, or when refresh asks (an unknown key ID, or a
// signature that no key verifies), at
// most once every minRefresh, and one fetch at a time.
//
// Keys that are only old stay in use while a fetch runs in the background, so
// a provider that hangs never delays requests that cached keys can verify.
// Callers that need the fetch (no keys yet, or an unknown key ID) wait for it
// until ctx ends.
func (v *Verifier) keySet(ctx context.Context, refresh bool) ([]jose.JSONWebKey, error) {
	now := v.now()
	v.mu.Lock()
	keys, lastErr := v.keys, v.lastErr
	due := keys == nil || refresh || now.Sub(v.fetched) > keysTTL
	done := v.inflight
	if !due || (done == nil && now.Sub(v.tried) < minRefresh) {
		v.mu.Unlock()
		if keys == nil {
			return nil, unavailable(lastErr)
		}
		return keys, nil
	}
	if done == nil {
		done = v.startFetch(ctx)
	}
	v.mu.Unlock()
	if keys != nil && !refresh {
		return keys, nil
	}
	select {
	case <-done:
	case <-ctx.Done():
		if keys != nil {
			return keys, nil
		}
		return nil, unavailable(ctx.Err())
	}
	v.mu.RLock()
	keys, lastErr = v.keys, v.lastErr
	v.mu.RUnlock()
	if keys == nil {
		return nil, unavailable(lastErr)
	}
	return keys, nil
}

// startFetch fetches the keys in the background and returns a channel closed
// when the fetch ends. v.mu must be held. The fetch outlives the request that
// started it: others may be waiting for it.
func (v *Verifier) startFetch(ctx context.Context) chan struct{} {
	done := make(chan struct{})
	v.inflight, v.tried = done, v.now()
	go func() {
		defer close(done)
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), v.s.HTTPTimeout)
		defer cancel()
		nks, err := v.load(fctx)
		v.mu.Lock()
		if err == nil {
			v.keys, v.fetched, v.lastErr = nks, v.now(), nil
		} else {
			v.lastErr = err
		}
		v.inflight = nil
		v.mu.Unlock()
		if err != nil {
			v.log.Warn("oidcdovela: cannot fetch the provider's keys", "issuer", v.s.Issuer, "error", err)
		}
	}()
	return done
}

func unavailable(cause error) error {
	if cause == nil {
		cause = errors.New("keys not loaded yet")
	}
	return dovela.ErrAuthUnavailable.Wrap(cause)
}

// load discovers the key set URL if needed and fetches the keys. Without
// OIDC_JWKS_URL the discovery document is read on the first fetch, and again
// on the first fetch once the URL it gave is older than keysTTL. If reading
// it again fails, the URL it gave before stays in use.
func (v *Verifier) load(ctx context.Context) ([]jose.JSONWebKey, error) {
	v.mu.RLock()
	jwksURL, discovered := v.jwksURL, v.discovered
	v.mu.RUnlock()
	if v.s.JWKSURL == "" && (jwksURL == "" || v.now().Sub(discovered) > keysTTL) {
		u, err := v.discover(ctx)
		switch {
		case err == nil:
			jwksURL = u
			v.mu.Lock()
			v.jwksURL, v.discovered = u, v.now()
			v.mu.Unlock()
		case jwksURL == "":
			return nil, err
		default:
			v.log.Warn("oidcdovela: cannot read the discovery document again; the key set URL it gave before stays in use", "issuer", v.s.Issuer, "error", err)
		}
	}
	// Each key on its own: a set may hold keys of types this library does not
	// know (another curve, a post-quantum algorithm), which RFC 7517 section 5
	// says to ignore. Decoded together, one would refuse the whole set.
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := v.get(ctx, jwksURL, &set); err != nil {
		return nil, fmt.Errorf("keys: %w", err)
	}
	var keys []jose.JSONWebKey
	for _, raw := range set.Keys {
		var k jose.JSONWebKey
		if err := k.UnmarshalJSON(raw); err != nil {
			v.log.Warn("oidcdovela: skipped a key of the provider that cannot be read; tokens signed with it are refused", "issuer", v.s.Issuer, "error", err)
			continue
		}
		if k.Use != "" && k.Use != "sig" || !k.Valid() {
			continue
		}
		pub := k.Public() // a private key published by mistake is never used as such
		if !pub.Valid() {
			continue
		}
		keys = append(keys, pub)
	}
	if len(keys) == 0 {
		return nil, errors.New("keys: the key set has no usable signing key")
	}
	return keys, nil
}

// discover reads the key set URL (jwks_uri) from the discovery document.
func (v *Verifier) discover(ctx context.Context) (string, error) {
	var doc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := v.get(ctx, strings.TrimSuffix(v.s.Issuer, "/")+"/.well-known/openid-configuration", &doc); err != nil {
		return "", fmt.Errorf("discovery: %w", err)
	}
	if doc.Issuer != v.s.Issuer {
		return "", fmt.Errorf("discovery: the provider says its issuer is %q, not %q", truncate(doc.Issuer), v.s.Issuer)
	}
	if !strings.HasPrefix(doc.JWKSURI, "https://") && !(strings.HasPrefix(doc.JWKSURI, "http://") && strings.HasPrefix(v.s.Issuer, "http://")) {
		return "", fmt.Errorf("discovery: jwks_uri %q is not an https URL", truncate(doc.JWKSURI))
	}
	return doc.JWKSURI, nil
}

// get fetches a JSON document of at most maxResponse bytes.
func (v *Verifier) get(ctx context.Context, url string, dst any) error {
	ctx, cancel := context.WithTimeout(ctx, v.s.HTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return err
	}
	if len(body) > maxResponse {
		return fmt.Errorf("GET %s: response larger than 1 MiB", url)
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	return nil
}

// lookup returns a claim by its name, or else follows it as a dotted path
// ("realm_access.roles"). The name is tried first because namespaced claims
// are URLs with dots ("https://example.com/roles").
func lookup(claims map[string]any, path string) any {
	if v, ok := claims[path]; ok {
		return v
	}
	var cur any = claims
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[part]
	}
	return cur
}

// values reads a scope claim: a space-separated string or an array of
// strings.
func values(v any) []string {
	switch x := v.(type) {
	case string:
		return strings.Fields(x)
	case []any:
		var out []string
		for _, e := range x {
			if s, ok := e.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// sameType compares a typ header with the configured type, ignoring case
// and the "application/" prefix (RFC 9068 §2.1).
func sameType(got any, want string) bool {
	s, _ := got.(string)
	norm := func(t string) string { return strings.TrimPrefix(strings.ToLower(t), "application/") }
	return s != "" && norm(s) == norm(want)
}

// truncate bounds values copied from tokens or provider responses into
// error messages.
func truncate(s string) string {
	if len(s) > 100 {
		return s[:100] + "…"
	}
	return s
}
