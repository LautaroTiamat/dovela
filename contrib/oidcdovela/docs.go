package oidcdovela

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// DocsSettings configure single sign-on to the docs UI with OpenID Connect:
// the authorization code flow with PKCE (S256), state and nonce. Each reader
// signs in with their own account at the provider; the roles of their ID
// token decide whether they may read the docs at all
// (DOCS_READ_ROLES of dovela.Settings, required) and what they may do there
// (DOCS_SEND_ROLES, DOCS_SIMULATE_ROLES). Everything is off
// while ClientID is empty.
//
// Register a client at the provider for the docs (a separate one from the
// API's audience is best) with the redirect URL
// https://<host>/<docs prefix>/login/callback.
type DocsSettings struct {
	// ClientID is the docs' client at the provider. Setting it turns single
	// sign-on on; ID tokens must name it in aud.
	ClientID string `env:"DOCS_OIDC_CLIENT_ID"`
	// ClientSecret authenticates a confidential client to the token
	// endpoint (client_secret_basic). Empty means a public client, which
	// PKCE alone protects. DOCS_OIDC_CLIENT_SECRET_FILE may name a file.
	ClientSecret string `env:"DOCS_OIDC_CLIENT_SECRET" secret:"true"`
	// RedirectURL is where the provider sends the browser back: the public
	// address of <docs prefix>/login/callback, such as
	// https://shop.example.com/_dovela/login/callback. https in production.
	RedirectURL string `env:"DOCS_OIDC_REDIRECT_URL"`
	// Issuer is the provider of the docs' sign-in; empty means OIDC_ISSUER.
	Issuer string `env:"DOCS_OIDC_ISSUER"`
	// Scopes requested, comma separated; openid is always added.
	Scopes []string `env:"DOCS_OIDC_SCOPES" default:"openid,profile,email"`
	// RolesClaim lists the ID token claims that hold the reader's roles,
	// comma separated, as an array or a space-separated string; a dot walks
	// into objects: roles (Entra ID app roles), realm_access.roles (Keycloak
	// realm roles), groups. The provider must put them in the ID token.
	RolesClaim []string `env:"DOCS_OIDC_ROLES_CLAIM" default:"roles"`
	// RequireVerifiedEmail refuses readers whose ID token does not carry
	// email_verified true.
	RequireVerifiedEmail bool `env:"DOCS_OIDC_REQUIRE_VERIFIED_EMAIL"`
}

// Enabled reports whether single sign-on to the docs is configured.
func (d DocsSettings) Enabled() bool { return d.ClientID != "" }

// check reports docs settings that cannot work; s holds them.
func (d DocsSettings) check(s Settings, production bool, msg func(en, sp string, args ...any) error) []error {
	var errs []error
	if !d.Enabled() {
		if d.ClientSecret != "" || d.RedirectURL != "" || d.Issuer != "" {
			errs = append(errs, msg("DOCS_OIDC_CLIENT_ID is required when DOCS_OIDC_CLIENT_SECRET, DOCS_OIDC_REDIRECT_URL or DOCS_OIDC_ISSUER is set", "DOCS_OIDC_CLIENT_ID es obligatoria cuando se define DOCS_OIDC_CLIENT_SECRET, DOCS_OIDC_REDIRECT_URL o DOCS_OIDC_ISSUER"))
		}
		return errs
	}
	if d.Issuer == "" && s.Issuer == "" {
		errs = append(errs, msg("DOCS_OIDC_ISSUER (or OIDC_ISSUER) is required with DOCS_OIDC_CLIENT_ID", "DOCS_OIDC_ISSUER (u OIDC_ISSUER) es obligatoria con DOCS_OIDC_CLIENT_ID"))
	}
	if err := checkURL("DOCS_OIDC_ISSUER", d.Issuer, production, msg); err != nil {
		errs = append(errs, err)
	}
	if d.RedirectURL == "" {
		errs = append(errs, msg("DOCS_OIDC_REDIRECT_URL is required with DOCS_OIDC_CLIENT_ID: the public URL of <docs prefix>/login/callback", "DOCS_OIDC_REDIRECT_URL es obligatoria con DOCS_OIDC_CLIENT_ID: la URL pública de <prefijo de la documentación>/login/callback"))
	} else if err := checkURL("DOCS_OIDC_REDIRECT_URL", d.RedirectURL, production, msg); err != nil {
		errs = append(errs, err)
	}
	if len(d.RolesClaim) == 0 {
		errs = append(errs, msg("DOCS_OIDC_ROLES_CLAIM cannot be empty", "DOCS_OIDC_ROLES_CLAIM no puede estar vacía"))
	}
	for _, c := range d.RolesClaim {
		if !claimPath(c) {
			errs = append(errs, msg("DOCS_OIDC_ROLES_CLAIM lists claim names, with dots between levels", "DOCS_OIDC_ROLES_CLAIM lista nombres de claims, con puntos entre niveles"))
			break
		}
	}
	for _, sc := range d.Scopes {
		if sc == "" || strings.ContainsAny(sc, " \t\"\\") {
			errs = append(errs, msg("DOCS_OIDC_SCOPES lists scope names, without spaces or quotes", "DOCS_OIDC_SCOPES lista nombres de scopes, sin espacios ni comillas"))
			break
		}
	}
	return errs
}

const (
	// flowTTL bounds a sign-in, from Start to the provider's answer.
	flowTTL = 10 * time.Minute
	// maxUsed bounds the states remembered to refuse a second use.
	maxUsed = 10_000
	// maxCode bounds the authorization code accepted from the browser.
	maxCode = 4096
	// storeTimeout bounds each call to the docs store.
	storeTimeout = 2 * time.Second
)

// DocsSignIn signs readers in to the docs UI with OpenID Connect; it is a
// dovela.DocsSignIn. It is safe for concurrent use.
//
// Start keeps the state, nonce, PKCE verifier and return path of a sign-in
// in a cookie sealed with AES-GCM under a key that lives in memory only
// (__Host-dovela_docs_oidc over https; HttpOnly, SameSite=Lax, ten minutes),
// so starting a sign-in stores nothing on the server. Finish accepts each
// state once, exchanges the code at the token endpoint and verifies the ID
// token with the provider's keys: signature (asymmetric algorithms only),
// issuer, audience (the client ID, and azp when there are several), expiry,
// and the nonce. Like the docs sessions, a sign-in must then come back to
// the instance that started it.
//
// When the docs have a dovela.DocsStore (dovela.WithDocsStore, or
// contrib/redisdovela with REDIS_DOCS_STATE), dovela.New hands it to
// UseDocsStore: Start keeps the sign-in in the store instead, and the
// cookie carries only its state, so the sign-in may come back to any
// replica; Finish takes it from the store, which accepts each state once
// across all of them.
type DocsSignIn struct {
	s      DocsSettings
	issuer string
	v      *Verifier
	aead   cipher.AEAD
	cookie string
	secure bool

	mu         sync.Mutex
	authURL    string
	tokenURL   string
	discovered time.Time
	used       map[[32]byte]time.Time // consumed states, until their sign-in would have expired
	store      dovela.DocsStore       // UseDocsStore; nil seals the sign-in in the cookie
}

var _ dovela.DocsSignIn = (*DocsSignIn)(nil)

// NewDocsSignIn returns the docs sign-in of s.Docs, which must be enabled;
// the issuer, algorithms, clock skew, timeout and CA file come from s. It
// does not contact the provider: discovery happens on the first sign-in.
// Setup calls it; use it directly to build the server without Setup:
//
//	si, err := oidcdovela.NewDocsSignIn(settings)
//	...
//	dovela.WithDocsSignIn(si) // with DOCS_READ_ROLES set in dovela.Settings
func NewDocsSignIn(s Settings, opts ...Option) (*DocsSignIn, error) {
	s = s.withDefaults()
	if !s.Docs.Enabled() {
		return nil, errors.New("oidcdovela: DOCS_OIDC_CLIENT_ID is not set")
	}
	if err := s.check(dovela.Settings{}, false); err != nil {
		return nil, err
	}
	issuer := s.Docs.Issuer
	if issuer == "" {
		issuer = s.Issuer
	}
	// Only these: the extra issuers, the audience claim and the introspection
	// of the API's tokens never apply to the docs sign-in.
	vs := Settings{
		Issuer: issuer, Audience: []string{s.Docs.ClientID}, Algorithms: s.Algorithms,
		ScopesClaim: s.Docs.RolesClaim, SubjectClaim: "sub",
		ClockSkew: s.ClockSkew, HTTPTimeout: s.HTTPTimeout, CAFile: s.CAFile,
	}
	if issuer == s.Issuer {
		vs.JWKSURL = s.JWKSURL
	}
	v, err := New(vs, opts...)
	if err != nil {
		return nil, err
	}
	// The checks of WithTokenCheck are for the tokens of the API, never for
	// the ID tokens of the docs sign-in.
	v.checks = nil
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	d := &DocsSignIn{s: s.Docs, issuer: issuer, v: v, aead: aead, cookie: "dovela_docs_oidc", used: map[[32]byte]time.Time{}}
	if strings.HasPrefix(s.Docs.RedirectURL, "https://") {
		d.cookie, d.secure = "__Host-dovela_docs_oidc", true
	}
	if !slices.Contains(d.s.Scopes, "openid") {
		d.s.Scopes = append([]string{"openid"}, d.s.Scopes...)
	}
	return d, nil
}

// UseDocsStore keeps the sign-ins in progress in st, shared by replicas,
// instead of in a sealed cookie. dovela.New calls it when the docs have a
// dovela.DocsStore; call it before the first sign-in. With st, a sign-in is
// the key "oidc:" + hex(SHA-256(state)) for ten minutes, holding its nonce,
// PKCE verifier, return path and expiry, and taken (read and deleted) by the
// callback.
func (d *DocsSignIn) UseDocsStore(st dovela.DocsStore) {
	d.mu.Lock()
	d.store = st
	d.mu.Unlock()
}

func (d *DocsSignIn) docsStore() dovela.DocsStore {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.store
}

// flowKey is the store key of the sign-in with state.
func flowKey(state string) string {
	sum := sha256.Sum256([]byte(state))
	return "oidc:" + hex.EncodeToString(sum[:])
}

// flow is what a sign-in keeps between Start and Finish.
type flow struct {
	State    string `json:"s,omitempty"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	ReturnTo string `json:"r"`
	Expires  int64  `json:"e"`
}

// Start returns the provider's authorization address for a new sign-in and
// sets the cookie that keeps it. returnTo must be a path on this site.
func (d *DocsSignIn) Start(w http.ResponseWriter, r *http.Request, returnTo string) (string, error) {
	if !localPath(returnTo) {
		return "", fmt.Errorf("oidcdovela: the return path %q is not a path on this site", truncate(returnTo))
	}
	authURL, _, err := d.endpoints(r.Context())
	if err != nil {
		return "", err
	}
	f := flow{State: random(), Nonce: random(), Verifier: random(), ReturnTo: returnTo, Expires: d.v.now().Add(flowTTL).Unix()}
	var sealed string
	if st := d.docsStore(); st != nil {
		// The store keys the sign-in by its state; the cookie binds the
		// state to this browser.
		kept := f
		kept.State = ""
		raw, err := json.Marshal(kept)
		if err != nil {
			return "", err
		}
		ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
		defer cancel()
		if err := st.Set(ctx, flowKey(f.State), raw, flowTTL); err != nil {
			return "", fmt.Errorf("docs store: %w", err)
		}
		sealed = f.State
	} else if sealed, err = d.seal(f); err != nil {
		return "", err
	}
	u, err := url.Parse(authURL)
	if err != nil {
		return "", err
	}
	challenge := sha256.Sum256([]byte(f.Verifier))
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", d.s.ClientID)
	q.Set("redirect_uri", d.s.RedirectURL)
	q.Set("scope", strings.Join(d.s.Scopes, " "))
	q.Set("state", f.State)
	q.Set("nonce", f.Nonce)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(challenge[:]))
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	d.setCookie(w, sealed, int(flowTTL/time.Second))
	return u.String(), nil
}

// Finish completes the sign-in the provider answered on r: it checks the
// state against the cookie Start set (once), exchanges the code and
// verifies the ID token, and returns the reader and Start's return path.
func (d *DocsSignIn) Finish(w http.ResponseWriter, r *http.Request) (dovela.DocsReader, string, error) {
	d.setCookie(w, "", -1) // a sign-in is tried once, whatever happens
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		return dovela.DocsReader{}, "", fmt.Errorf("the provider refused the sign-in: %s", truncate(e))
	}
	c, err := r.Cookie(d.cookie)
	if err != nil {
		return dovela.DocsReader{}, "", errors.New("no sign-in in progress in this browser (its cookie is missing or expired)")
	}
	now := d.v.now()
	var f flow
	if st := d.docsStore(); st != nil {
		if f, err = d.take(r.Context(), st, c.Value, q.Get("state")); err != nil {
			return dovela.DocsReader{}, "", err
		}
		if now.Unix() > f.Expires {
			return dovela.DocsReader{}, "", errors.New("the sign-in took longer than ten minutes")
		}
	} else {
		if f, err = d.open(c.Value); err != nil {
			return dovela.DocsReader{}, "", err
		}
		if now.Unix() > f.Expires {
			return dovela.DocsReader{}, "", errors.New("the sign-in took longer than ten minutes")
		}
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 {
			return dovela.DocsReader{}, "", errors.New("the state does not match the sign-in of this browser")
		}
		if !d.consume(f.State, time.Unix(f.Expires, 0), now) {
			return dovela.DocsReader{}, "", errors.New("the state was already used")
		}
	}
	code := q.Get("code")
	if code == "" || len(code) > maxCode {
		return dovela.DocsReader{}, "", errors.New("the provider sent no authorization code")
	}
	idToken, err := d.exchange(r.Context(), code, f.Verifier)
	if err != nil {
		return dovela.DocsReader{}, "", err
	}
	p, err := d.v.Verify(r.Context(), idToken)
	if err != nil {
		return dovela.DocsReader{}, "", fmt.Errorf("ID token: %w", err)
	}
	if n, _ := p.Claims["nonce"].(string); subtle.ConstantTimeCompare([]byte(n), []byte(f.Nonce)) != 1 {
		return dovela.DocsReader{}, "", errors.New("ID token: the nonce does not match the sign-in")
	}
	azp, hasAzp := p.Claims["azp"].(string)
	if aud, _ := p.Claims["aud"].([]any); (hasAzp && azp != d.s.ClientID) || (len(aud) > 1 && !hasAzp) {
		return dovela.DocsReader{}, "", fmt.Errorf("ID token: authorized party %q, want %q", truncate(azp), d.s.ClientID)
	}
	if d.s.RequireVerifiedEmail && !verified(p.Claims["email_verified"]) {
		return dovela.DocsReader{}, "", errors.New("ID token: the email is not verified")
	}
	name := claimString(p.Claims, "name")
	if name == "" {
		name = claimString(p.Claims, "preferred_username")
	}
	return dovela.DocsReader{Subject: p.Subject, Name: name, Email: claimString(p.Claims, "email"), Roles: p.Scopes}, f.ReturnTo, nil
}

// endpoints returns the authorization and token endpoints from the
// discovery document, read again once it is older than keysTTL (the old
// ones stay in use if that fails).
func (d *DocsSignIn) endpoints(ctx context.Context) (string, string, error) {
	d.mu.Lock()
	authURL, tokenURL, at := d.authURL, d.tokenURL, d.discovered
	d.mu.Unlock()
	if authURL != "" && d.v.now().Sub(at) <= keysTTL {
		return authURL, tokenURL, nil
	}
	var doc struct {
		Issuer     string   `json:"issuer"`
		Authorize  string   `json:"authorization_endpoint"`
		Token      string   `json:"token_endpoint"`
		Challenges []string `json:"code_challenge_methods_supported"`
	}
	err := d.v.get(ctx, strings.TrimSuffix(d.issuer, "/")+"/.well-known/openid-configuration", &doc)
	switch {
	case err != nil:
		err = fmt.Errorf("discovery: %w", err)
	case doc.Issuer != d.issuer:
		err = fmt.Errorf("discovery: the provider says its issuer is %q, not %q", truncate(doc.Issuer), d.issuer)
	case !d.endpointURL(doc.Authorize) || !d.endpointURL(doc.Token):
		err = fmt.Errorf("discovery: the authorization endpoint %q and token endpoint %q must be https URLs", truncate(doc.Authorize), truncate(doc.Token))
	case len(doc.Challenges) > 0 && !slices.Contains(doc.Challenges, "S256"):
		err = errors.New("discovery: the provider does not support PKCE with S256")
	}
	if err != nil {
		if authURL != "" {
			d.v.log.Warn("oidcdovela: cannot read the discovery document again; the endpoints it gave before stay in use", "issuer", d.issuer, "error", err)
			return authURL, tokenURL, nil
		}
		return "", "", dovela.ErrAuthUnavailable.Wrap(err)
	}
	d.mu.Lock()
	d.authURL, d.tokenURL, d.discovered = doc.Authorize, doc.Token, d.v.now()
	d.mu.Unlock()
	return doc.Authorize, doc.Token, nil
}

// endpointURL accepts an absolute https URL, or http when the issuer is
// http (local development).
func (d *DocsSignIn) endpointURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && strings.HasPrefix(d.issuer, "http://"))
}

// exchange trades the authorization code for the ID token at the token
// endpoint. A redirect is refused: the code and the client secret go to the
// endpoint the provider published and nowhere else.
func (d *DocsSignIn) exchange(ctx context.Context, code, verifier string) (string, error) {
	_, tokenURL, err := d.endpoints(ctx)
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {d.s.RedirectURL},
		"code_verifier": {verifier},
	}
	if d.s.ClientSecret == "" {
		form.Set("client_id", d.s.ClientID)
	}
	ctx, cancel := context.WithTimeout(ctx, d.v.s.HTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if d.s.ClientSecret != "" {
		// RFC 6749 §2.3.1: both are form-encoded before Basic encoding.
		req.SetBasicAuth(url.QueryEscape(d.s.ClientID), url.QueryEscape(d.s.ClientSecret))
	}
	client := *d.v.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("token endpoint: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return "", fmt.Errorf("token endpoint: %w", err)
	}
	if len(body) > maxResponse {
		return "", errors.New("token endpoint: response larger than 1 MiB")
	}
	var out struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(body, &out)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token endpoint: %s %s", resp.Status, truncate(out.Error))
	}
	if out.IDToken == "" {
		return "", errors.New("token endpoint: the response has no id_token")
	}
	return out.IDToken, nil
}

// consume marks a state used and reports whether it was new. The states
// are forgotten when their sign-in would have expired anyway.
func (d *DocsSignIn) consume(state string, expires, now time.Time) bool {
	key := sha256.Sum256([]byte(state))
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.used[key]; ok {
		return false
	}
	if len(d.used) >= maxUsed {
		for k, exp := range d.used {
			if now.After(exp) {
				delete(d.used, k)
			}
		}
		for k := range d.used {
			if len(d.used) < maxUsed {
				break
			}
			delete(d.used, k)
		}
	}
	d.used[key] = expires
	return true
}

// take checks that the state of the callback is the one in this browser's
// cookie and takes its sign-in from the store: once, whichever replica
// asks.
func (d *DocsSignIn) take(ctx context.Context, st dovela.DocsStore, cookie, state string) (flow, error) {
	var f flow
	if state == "" || len(state) > 128 || subtle.ConstantTimeCompare([]byte(state), []byte(cookie)) != 1 {
		return f, errors.New("the state does not match the sign-in of this browser")
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	raw, ok, err := st.Take(ctx, flowKey(state))
	if err != nil {
		return f, fmt.Errorf("docs store: %w", err)
	}
	if !ok {
		return f, errors.New("no sign-in with this state: it expired, was already used, or never started")
	}
	if json.Unmarshal(raw, &f) != nil || f.Nonce == "" || f.Verifier == "" {
		return f, errors.New("the stored sign-in is not valid")
	}
	f.State = state
	if !localPath(f.ReturnTo) {
		f.ReturnTo = "/"
	}
	return f, nil
}

func (d *DocsSignIn) setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: d.cookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: d.secure,
		// The provider sends the browser back with a cross-site navigation,
		// which carries Lax cookies but not Strict ones.
		SameSite: http.SameSiteLaxMode,
	})
}

// seal encrypts and authenticates f for the cookie.
func (d *DocsSignIn) seal(f flow) (string, error) {
	plain, err := json.Marshal(f)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, d.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(d.aead.Seal(nonce, nonce, plain, []byte(d.cookie))), nil
}

// open reverses seal.
func (d *DocsSignIn) open(value string) (flow, error) {
	var f flow
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) < d.aead.NonceSize() || len(raw) > 4096 {
		return f, errors.New("the sign-in cookie is not valid")
	}
	n := d.aead.NonceSize()
	plain, err := d.aead.Open(nil, raw[:n], raw[n:], []byte(d.cookie))
	if err != nil || json.Unmarshal(plain, &f) != nil || f.State == "" || f.Nonce == "" || f.Verifier == "" {
		return f, errors.New("the sign-in cookie is not valid (another instance, a restart, or tampering)")
	}
	if !localPath(f.ReturnTo) {
		f.ReturnTo = "/"
	}
	return f, nil
}

// localPath reports whether p is a path on this site: it starts with one
// slash, and has no backslash or control character that a browser could
// read as another host.
func localPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsRune(p, '\\') {
		return false
	}
	for _, c := range p {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// random returns 256 random bits, base64url: state, nonce and PKCE
// verifier (43 characters, as RFC 7636 asks).
func random() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("oidcdovela: crypto/rand failed: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// verified reads email_verified: true, or "true" from providers that send
// it as a string.
func verified(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true"
	}
	return false
}

func claimString(claims map[string]any, name string) string {
	s, _ := claims[name].(string)
	return truncate(s)
}
