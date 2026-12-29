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

	// The keys of OIDC_ISSUER.
	issuerKeys
	// extra holds the keys of each issuer of OIDC_EXTRA_ISSUERS, by issuer;
	// empty without them. It never changes after New.
	extra map[string]*issuerKeys
	// intro introspects the tokens that are not JWTs; nil without
	// OIDC_INTROSPECTION_URL.
	intro *introspector
	// checks are the checks of WithTokenCheck, in order.
	checks []func(context.Context, dovela.Principal) error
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

// WithTokenCheck adds a check of your own that every token must pass after
// the verifier accepted it (signature or introspection, issuer, audience,
// times, subject): a list of revoked tokens (the jti claim), a disabled
// account, a required claim. check gets a copy of the caller as Verify
// would return it; Scheme is not set yet. Whatever check changes in the
// copy is discarded: a check can refuse a token, never change the caller.
// A nil error accepts the token. Any other error refuses it with 401
// invalid_token and its text goes to the access log (auth_error), so it
// must not contain a secret; a *fault.Error of another kind than
// unauthenticated, such as dovela.ErrAuthUnavailable when your store is
// down, chooses the response instead. check runs on every request, within
// the deadline of ctx, also when an introspection answer came from the
// cache. Given more than once, the checks run in order and the first error
// wins. A nil check is ignored. The docs sign-in never runs them.
func WithTokenCheck(check func(ctx context.Context, p dovela.Principal) error) Option {
	return func(v *Verifier) {
		if check != nil {
			v.checks = append(v.checks, check)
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
	// Not Check: New has no settings of the service, so the rule about
	// DOCS_READ_ROLES is not its to apply (Check and dovela.New apply it).
	// With it, a service with bearer tokens and single sign-on to the docs
	// could not start.
	if err := s.check(dovela.Settings{}, false); err != nil {
		return nil, err
	}
	v, err := newBase(s, opts)
	if err != nil {
		return nil, err
	}
	v.issuerKeys = issuerKeys{v: v, issuer: s.Issuer, fixedJWKS: s.JWKSURL, jwksURL: s.JWKSURL}
	for _, a := range s.Algorithms {
		v.algs = append(v.algs, jose.SignatureAlgorithm(a))
	}
	if len(s.ExtraIssuers) > 0 {
		v.extra = make(map[string]*issuerKeys, len(s.ExtraIssuers))
		for _, iss := range s.ExtraIssuers {
			v.extra[iss] = &issuerKeys{v: v, issuer: iss}
		}
	}
	if s.IntrospectionURL != "" {
		v.intro = newIntrospector(v)
	}
	return v, nil
}

// newBase returns a Verifier that holds only what talks to the provider and
// reports problems: the settings, the HTTP client (OIDC_CA_FILE, the
// redirect rule), the logger and the clock, with the options applied. s has
// its defaults and was checked by the caller. New builds on it; so does
// NewTokenSource, which needs no OIDC_ISSUER.
func newBase(s Settings, opts []Option) (*Verifier, error) {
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
		s:      s,
		client: &http.Client{Timeout: s.HTTPTimeout, Transport: tr},
		log:    slog.Default(),
		now:    time.Now,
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
	var p dovela.Principal
	var err error
	if v.intro != nil && !looksLikeJWT(token) {
		p, err = v.introspect(ctx, token)
	} else {
		p, err = v.verifyJWT(ctx, token)
	}
	if err != nil {
		return dovela.Principal{}, err
	}
	if len(v.checks) > 0 {
		if err := v.runChecks(ctx, p); err != nil {
			return dovela.Principal{}, err
		}
	}
	return p, nil
}

// runChecks runs the checks of WithTokenCheck on a copy of p, so that
// nothing a check writes reaches the caller that Verify returns.
func (v *Verifier) runChecks(ctx context.Context, p dovela.Principal) error {
	cp := p
	cp.Scopes = slices.Clone(p.Scopes)
	cp.Claims, _ = copyClaims(p.Claims).(map[string]any)
	for _, check := range v.checks {
		if err := check(ctx, cp); err != nil {
			return fmt.Errorf("token check: %w", err)
		}
	}
	return nil
}

// copyClaims returns a deep copy of a decoded JSON value: maps and arrays
// are copied, and the scalars encoding/json produces cannot be changed.
func copyClaims(x any) any {
	switch x := x.(type) {
	case map[string]any:
		if x == nil {
			return x
		}
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[k] = copyClaims(e)
		}
		return m
	case []any:
		if x == nil {
			return x
		}
		a := make([]any, len(x))
		for i, e := range x {
			a[i] = copyClaims(e)
		}
		return a
	}
	return x
}

// verifyJWT verifies a signed JWT with the keys of its issuer.
func (v *Verifier) verifyJWT(ctx context.Context, token string) (dovela.Principal, error) {
	tok, err := jwt.ParseSigned(token, v.algs)
	if err != nil {
		return dovela.Principal{}, fmt.Errorf("not a signed JWT with an accepted algorithm: %w", err)
	}
	h := tok.Headers[0]
	if v.s.TokenType != "" && !sameType(h.ExtraHeaders[jose.HeaderType], v.s.TokenType) {
		return dovela.Principal{}, fmt.Errorf("token type %v, want %s", h.ExtraHeaders[jose.HeaderType], v.s.TokenType)
	}
	// The keys of one issuer only. With several issuers, the issuer is
	// chosen from iss before any key is used or fetched.
	ik := &v.issuerKeys
	if len(v.extra) > 0 {
		if ik, err = v.selectIssuer(tok); err != nil {
			return dovela.Principal{}, err
		}
	}
	keys, err := ik.keySet(ctx, false)
	if err != nil {
		return dovela.Principal{}, err
	}
	cands := candidates(keys, h)
	if len(cands) == 0 && h.KeyID != "" {
		// An unknown key: the provider may have rotated its keys.
		if keys, err = ik.keySet(ctx, true); err != nil {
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
		fresh, err := ik.keySet(ctx, true)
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
	if err := v.validate(std, all, ik.issuer); err != nil {
		return dovela.Principal{}, err
	}
	return v.principal(all, ik)
}

// validate checks the verified claims of a JWT of issuer: exp (required),
// iss, the audience, nbf and iat.
func (v *Verifier) validate(std jwt.Claims, all map[string]any, issuer string) error {
	if std.Expiry == nil {
		return errors.New("token without exp")
	}
	want := jwt.Expected{Issuer: issuer, Time: v.now()}
	own := v.ownAudienceClaim()
	if !own {
		want.AnyAudience = v.s.Audience
	}
	err := std.ValidateWithLeeway(want, v.s.ClockSkew)
	switch {
	case errors.Is(err, jwt.ErrExpired):
		return fmt.Errorf("token expired at %s", std.Expiry.Time().UTC().Format(time.RFC3339))
	case errors.Is(err, jwt.ErrInvalidIssuer):
		return fmt.Errorf("token issued by %q, want %q", truncate(std.Issuer), issuer)
	case errors.Is(err, jwt.ErrInvalidAudience):
		return fmt.Errorf("token audience %q, want one of %q", truncate(strings.Join(std.Audience, ",")), strings.Join(v.s.Audience, ","))
	case err != nil:
		return fmt.Errorf("token not valid now: %w", err)
	}
	if own {
		// aud is not checked: the claim of OIDC_AUDIENCE_CLAIM stands for it.
		return v.audienceOK(all)
	}
	return nil
}

// ownAudienceClaim reports whether OIDC_AUDIENCE_CLAIM names another claim
// than aud.
func (v *Verifier) ownAudienceClaim() bool {
	return v.s.AudienceClaim != "" && v.s.AudienceClaim != "aud"
}

// audienceOK checks the audience of a set of claims (the verified claims of
// a JWT, or an introspection response): the claim of OIDC_AUDIENCE_CLAIM, or
// aud, must be a string or an array of strings, and one of its values must
// equal one of OIDC_AUDIENCE, byte for byte. The value is never split.
func (v *Verifier) audienceOK(claims map[string]any) error {
	name := v.s.AudienceClaim
	if name == "" {
		name = "aud"
	}
	var got []string
	switch x := lookup(claims, name).(type) {
	case string:
		got = []string{x}
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok {
				got = append(got, s)
			}
		}
	default:
		return fmt.Errorf("token without the audience claim %s", name)
	}
	for _, g := range got {
		if slices.Contains(v.s.Audience, g) {
			return nil
		}
	}
	if name == "aud" {
		return fmt.Errorf("token audience %q, want one of %q", truncate(strings.Join(got, ",")), strings.Join(v.s.Audience, ","))
	}
	return fmt.Errorf("token %s %q, want one of %q", name, truncate(strings.Join(got, ",")), strings.Join(v.s.Audience, ","))
}

// principal builds the caller from accepted claims: the subject, qualified
// for a token of an extra issuer, and the scopes. ik holds the issuer of the
// token.
func (v *Verifier) principal(all map[string]any, ik *issuerKeys) (dovela.Principal, error) {
	sub, _ := lookup(all, v.s.SubjectClaim).(string)
	if sub == "" {
		return dovela.Principal{}, fmt.Errorf("token without %s", v.s.SubjectClaim)
	}
	if len(v.extra) > 0 {
		var err error
		if sub, err = v.qualify(ik, sub); err != nil {
			return dovela.Principal{}, err
		}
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
//
// An extra issuer without keys is the exception: its callers wait for the
// first attempt only. The replica is ready while that issuer is down (see
// Verifier.Ready), so once an attempt has failed, only the caller that
// starts the next attempt waits for it (one every minRefresh) and the other
// tokens that name the issuer are answered at once. Otherwise anyone could
// hold requests for OIDC_HTTP_TIMEOUT each by naming an issuer that does not
// answer. OIDC_ISSUER has no such state: without its keys the replica is not
// ready.
func (k *issuerKeys) keySet(ctx context.Context, refresh bool) ([]jose.JSONWebKey, error) {
	now := k.v.now()
	k.mu.Lock()
	keys, lastErr := k.keys, k.lastErr
	due := keys == nil || refresh || now.Sub(k.fetched) > keysTTL
	done := k.inflight
	if !due || (done == nil && now.Sub(k.tried) < minRefresh) {
		k.mu.Unlock()
		if keys == nil {
			return nil, unavailable(lastErr)
		}
		return keys, nil
	}
	started := done == nil
	if started {
		done = k.startFetch(ctx)
	}
	k.mu.Unlock()
	if keys == nil && lastErr != nil && !started && k != &k.v.issuerKeys {
		return nil, unavailable(lastErr)
	}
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
	k.mu.RLock()
	keys, lastErr = k.keys, k.lastErr
	k.mu.RUnlock()
	if keys == nil {
		return nil, unavailable(lastErr)
	}
	return keys, nil
}

// startFetch fetches the keys in the background and returns a channel closed
// when the fetch ends. k.mu must be held. The fetch outlives the request that
// started it: others may be waiting for it.
func (k *issuerKeys) startFetch(ctx context.Context) chan struct{} {
	v := k.v
	done := make(chan struct{})
	k.inflight, k.tried = done, v.now()
	go func() {
		defer close(done)
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), v.s.HTTPTimeout)
		defer cancel()
		nks, err := k.load(fctx)
		k.mu.Lock()
		if err == nil {
			k.keys, k.fetched, k.lastErr = nks, v.now(), nil
		} else {
			k.lastErr = err
		}
		k.inflight = nil
		k.mu.Unlock()
		if err != nil {
			v.log.Warn("oidcdovela: cannot fetch the provider's keys", "issuer", k.issuer, "error", err)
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
func (k *issuerKeys) load(ctx context.Context) ([]jose.JSONWebKey, error) {
	v := k.v
	k.mu.RLock()
	jwksURL, discovered := k.jwksURL, k.discovered
	k.mu.RUnlock()
	if k.fixedJWKS == "" && (jwksURL == "" || v.now().Sub(discovered) > keysTTL) {
		u, err := k.discover(ctx)
		switch {
		case err == nil:
			jwksURL = u
			k.mu.Lock()
			k.jwksURL, k.discovered = u, v.now()
			k.mu.Unlock()
		case jwksURL == "":
			return nil, err
		default:
			v.log.Warn("oidcdovela: cannot read the discovery document again; the key set URL it gave before stays in use", "issuer", k.issuer, "error", err)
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
		var jwk jose.JSONWebKey
		if err := jwk.UnmarshalJSON(raw); err != nil {
			v.log.Warn("oidcdovela: skipped a key of the provider that cannot be read; tokens signed with it are refused", "issuer", k.issuer, "error", err)
			continue
		}
		if jwk.Use != "" && jwk.Use != "sig" || !jwk.Valid() {
			continue
		}
		pub := jwk.Public() // a private key published by mistake is never used as such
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
func (k *issuerKeys) discover(ctx context.Context) (string, error) {
	var doc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := k.v.get(ctx, strings.TrimSuffix(k.issuer, "/")+"/.well-known/openid-configuration", &doc); err != nil {
		return "", fmt.Errorf("discovery: %w", err)
	}
	if doc.Issuer != k.issuer {
		return "", fmt.Errorf("discovery: the provider says its issuer is %q, not %q", truncate(doc.Issuer), k.issuer)
	}
	if !strings.HasPrefix(doc.JWKSURI, "https://") && !(strings.HasPrefix(doc.JWKSURI, "http://") && strings.HasPrefix(k.issuer, "http://")) {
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
