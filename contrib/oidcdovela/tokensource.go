package oidcdovela

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// ClientSettings configure the service's own client at the provider, for
// the tokens of the calls the service itself makes (the OAuth 2.0 client
// credentials grant): see NewTokenSource. They are not part of Settings:
// add a field of this type to your configuration to use them. Everything
// is off while ClientID is empty.
type ClientSettings struct {
	// ClientID and ClientSecret authenticate the service to the token
	// endpoint (client_secret_basic). OIDC_CLIENT_SECRET_FILE may name a file.
	ClientID     string `env:"OIDC_CLIENT_ID"`
	ClientSecret string `env:"OIDC_CLIENT_SECRET" secret:"true"`
	// TokenURL is the token endpoint; empty reads it from the discovery
	// document of OIDC_ISSUER.
	TokenURL string `env:"OIDC_TOKEN_URL"`
	// Scopes are the scopes to ask for, separated by commas or spaces.
	Scopes []string `env:"OIDC_CLIENT_SCOPES"`
	// Audience, when set, is sent as the audience parameter (Auth0 and
	// others need it to issue a token for an API).
	Audience string `env:"OIDC_CLIENT_AUDIENCE"`
}

// Enabled reports whether the client is configured.
func (c ClientSettings) Enabled() bool { return c.ClientID != "" }

const (
	// maxClientScopes bounds the scope names of OIDC_CLIENT_SCOPES, and
	// maxClientValue each of them and OIDC_CLIENT_AUDIENCE.
	maxClientScopes = 32
	maxClientValue  = 255
	// maxAccessToken bounds the token the endpoint issues: Dovela refuses
	// longer bearer tokens.
	maxAccessToken = 8 << 10
	// tokenMargin is how long before its end a token stops being handed
	// out, or a fifth of its lifetime if that is shorter; tokenReuse is the
	// longest a token is reused whatever its lifetime.
	tokenMargin = 30 * time.Second
	tokenReuse  = time.Hour
	// tokenGrace is how close to its end the previous token is still handed
	// out when the provider cannot issue a new one.
	tokenGrace = 5 * time.Second
	// tokenDefaultLife is the lifetime of a token whose answer names none.
	tokenDefaultLife = time.Minute
	// tokenMaxLife bounds the lifetime read from an answer, and tokenMinLife
	// is the shortest one accepted: a token that ends sooner would be asked
	// for again with every call.
	tokenMaxLife = 365 * 24 * time.Hour
	tokenMinLife = time.Second
	// maxErrorCode bounds the error code of the endpoint that an error
	// message shows, and echoWindow is the shortest piece of the client's
	// credentials that keeps a code out of it.
	maxErrorCode = 64
	echoWindow   = 8
	// tokenRetry is how long the endpoint is left alone after a failure.
	tokenRetry = time.Second
	// tokenLogEvery is the least time between two warnings about failures.
	tokenLogEvery = time.Minute
)

// messages returns the function that writes a configuration error in the
// language of the service.
func messages(language string) func(en, sp string, args ...any) error {
	return func(en, sp string, args ...any) error {
		if language == "es" {
			return fmt.Errorf(sp, args...)
		}
		return fmt.Errorf(en, args...)
	}
}

// Check reports settings that cannot work. dovela.Run calls it.
func (c ClientSettings) Check(st dovela.Settings) error {
	msg := messages(st.Language)
	if !c.Enabled() {
		if c.ClientSecret != "" || c.TokenURL != "" || len(c.Scopes) > 0 || c.Audience != "" {
			return msg("OIDC_CLIENT_ID is required when OIDC_CLIENT_SECRET, OIDC_TOKEN_URL, OIDC_CLIENT_SCOPES or OIDC_CLIENT_AUDIENCE is set", "OIDC_CLIENT_ID es obligatoria cuando se define OIDC_CLIENT_SECRET, OIDC_TOKEN_URL, OIDC_CLIENT_SCOPES u OIDC_CLIENT_AUDIENCE")
		}
		return nil
	}
	var errs []error
	if c.ClientSecret == "" {
		errs = append(errs, msg("OIDC_CLIENT_SECRET is required with OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET es obligatoria con OIDC_CLIENT_ID"))
	}
	if len(c.ClientID) > maxClientID {
		errs = append(errs, msg("OIDC_CLIENT_ID has at most 255 bytes", "OIDC_CLIENT_ID tiene 255 bytes como máximo"))
	}
	if err := checkURL("OIDC_TOKEN_URL", c.TokenURL, st.Production(), msg); err != nil {
		errs = append(errs, err)
	}
	if _, ok := c.scopeNames(); !ok {
		errs = append(errs, msg("OIDC_CLIENT_SCOPES lists at most 32 scope names, without quotes", "OIDC_CLIENT_SCOPES lista 32 nombres de scopes como máximo, sin comillas"))
	}
	if len(c.Audience) > maxClientValue || !printable(c.Audience, true) {
		errs = append(errs, msg("OIDC_CLIENT_AUDIENCE is printable ASCII of at most 255 bytes", "OIDC_CLIENT_AUDIENCE es ASCII imprimible de 255 bytes como máximo"))
	}
	return errors.Join(errs...)
}

// scopeNames returns the scope names of c.Scopes, whose entries may hold
// several separated by spaces, and whether they are valid: at most
// maxClientScopes names of printable ASCII without spaces, double quotes or
// backslashes (the scope-token of RFC 6749), of at most maxClientValue bytes.
func (c ClientSettings) scopeNames() ([]string, bool) {
	var names []string
	for _, entry := range c.Scopes {
		for _, name := range strings.Fields(entry) {
			if len(name) > maxClientValue || !printable(name, false) || strings.ContainsAny(name, `"\`) {
				return nil, false
			}
			if names = append(names, name); len(names) > maxClientScopes {
				return nil, false
			}
		}
	}
	return names, true
}

// printable reports whether s is printable ASCII, with or without spaces.
func printable(s string, spaces bool) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c > 0x7e || c < 0x20 || c == ' ' && !spaces {
			return false
		}
	}
	return true
}

// TokenSource obtains access tokens for the service itself and keeps the
// current one until shortly before it expires. Safe for concurrent use.
type TokenSource struct {
	v      *Verifier    // the clock, the logger, the timeout and the client of discovery
	client *http.Client // v.client, never following a redirect
	c      ClientSettings
	issuer string // whose discovery document names the endpoint; "" with OIDC_TOKEN_URL
	scope  string // the scope parameter
	// sent holds what the request carries of the secret, in lower case: the
	// secret, its form-encoded value and the value of the Basic scheme. No
	// text of the endpoint that repeats one of them is shown.
	sent []string

	mu         sync.Mutex
	inflight   *tokenFlight // the request in progress; nil if none
	token      string       // the current token
	fresh      time.Time    // until when it is handed out without asking
	end        time.Time    // when it expires
	failed     time.Time    // the last failed request
	lastErr    error        // of the last request; nil after a success
	logged     time.Time    // the last warning about a failure
	tokenURL   string       // from discovery
	discovered time.Time    // when tokenURL was read
}

// tokenFlight is one request to the token endpoint. token and err are set
// before done is closed.
type tokenFlight struct {
	done  chan struct{}
	token string
	err   error
}

// NewTokenSource returns the token source of c, which must be enabled and
// valid (Check). The issuer (for discovery, when c.TokenURL is empty), the
// timeout and the CA file come from s, which may be the zero value when
// c.TokenURL is set. It does not contact the provider. Options:
// WithHTTPClient, WithLogger.
//
// The token is asked for with the client credentials grant and reused until
// 30 seconds before it expires (a fifth of its lifetime, if that is less),
// for an hour at most. Private key JWTs, mutual TLS client authentication
// and the resource parameter of RFC 8707 are not supported.
func NewTokenSource(s Settings, c ClientSettings, opts ...Option) (*TokenSource, error) {
	if !c.Enabled() {
		return nil, errors.New("oidcdovela: OIDC_CLIENT_ID is not set")
	}
	if err := c.Check(dovela.Settings{}); err != nil {
		return nil, err
	}
	// Not Settings.Check as a whole: a service that only calls others has no
	// audience of its own.
	s = s.withDefaults()
	msg := messages("")
	issuer := ""
	if c.TokenURL == "" {
		if issuer = s.Issuer; issuer == "" {
			return nil, errors.New("oidcdovela: OIDC_TOKEN_URL (or OIDC_ISSUER) is required with OIDC_CLIENT_ID")
		}
		if err := checkURL("OIDC_ISSUER", issuer, false, msg); err != nil {
			return nil, err
		}
	}
	if s.HTTPTimeout <= 0 || s.HTTPTimeout > time.Minute {
		return nil, msg("OIDC_HTTP_TIMEOUT must be between 1ms and 1m", "OIDC_HTTP_TIMEOUT debe estar entre 1ms y 1m")
	}
	v, err := newBase(s, opts)
	if err != nil {
		return nil, err
	}
	v.checks = nil // WithTokenCheck is for the tokens the service receives
	client := *v.client
	// The secret goes to the token endpoint and nowhere else.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	names, _ := c.scopeNames()
	// RFC 6749 §2.3.1: both are form-encoded before Basic encoding.
	id, secret := url.QueryEscape(c.ClientID), url.QueryEscape(c.ClientSecret)
	sent := []string{c.ClientSecret, secret, base64.StdEncoding.EncodeToString([]byte(id + ":" + secret))}
	for i, s := range sent {
		sent[i] = strings.ToLower(s)
	}
	return &TokenSource{v: v, client: &client, c: c, issuer: issuer, scope: strings.Join(names, " "), sent: sent}, nil
}

// Credentials returns the header "Authorization: Bearer <token>". It has
// the type of messaging.Route.Credentials.
func (t *TokenSource) Credentials(ctx context.Context) (http.Header, error) {
	tok, err := t.Token(ctx)
	if err != nil {
		return nil, err
	}
	return http.Header{"Authorization": {"Bearer " + tok}}, nil
}

// Token returns a valid access token, asking the provider when there is
// none or the current one is about to expire.
//
// One request runs at a time and the calls that need it wait for it, each
// until its own context ends. When the provider cannot issue a token, the
// previous one is returned while it has more than five seconds left;
// otherwise Token returns an error, which holds no secret, and the endpoint
// is not asked again for one second.
func (t *TokenSource) Token(ctx context.Context) (string, error) {
	now := t.v.now()
	t.mu.Lock()
	if t.token != "" && now.Before(t.fresh) {
		tok := t.token
		t.mu.Unlock()
		return tok, nil
	}
	fl := t.inflight
	if fl == nil {
		if since := now.Sub(t.failed); t.lastErr != nil && since >= 0 && since < tokenRetry {
			tok, err := t.previous(now, t.lastErr)
			t.mu.Unlock()
			return tok, err
		}
		fl = &tokenFlight{done: make(chan struct{})}
		t.inflight = fl
		// The request outlives the call that started it: others wait for it.
		go t.refresh(context.WithoutCancel(ctx), fl)
	}
	t.mu.Unlock()
	var err error
	select {
	case <-fl.done:
		if fl.err == nil {
			return fl.token, nil
		}
		err = fl.err
	case <-ctx.Done():
		err = fmt.Errorf("oidcdovela: token endpoint: %w", ctx.Err())
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.previous(t.v.now(), err)
}

// previous returns the current token if it has not reached its end minus
// tokenGrace, and err otherwise. mu must be held.
func (t *TokenSource) previous(now time.Time, err error) (string, error) {
	if t.token != "" && now.Before(t.end.Add(-tokenGrace)) {
		return t.token, nil
	}
	return "", err
}

// refresh asks for a new token and records the outcome.
func (t *TokenSource) refresh(ctx context.Context, fl *tokenFlight) {
	v := t.v
	ctx, cancel := context.WithTimeout(ctx, v.s.HTTPTimeout)
	defer cancel()
	// The lifetime counts from before the request: the token was issued
	// while it ran.
	start := v.now()
	tok, life, err := t.fetch(ctx, start)
	now := v.now()
	var warn bool
	t.mu.Lock()
	if err == nil {
		t.token, t.end, t.lastErr = tok, start.Add(life), nil
		t.fresh = start.Add(min(life-min(tokenMargin, life/5), tokenReuse))
	} else {
		t.failed, t.lastErr = now, err
		if warn = t.logged.IsZero() || now.Sub(t.logged) >= tokenLogEvery; warn {
			t.logged = now
		}
	}
	t.inflight = nil
	t.mu.Unlock()
	if warn {
		v.log.Warn("oidcdovela: cannot obtain an access token for the service; the calls that need one fail until the provider issues it", "client_id", t.c.ClientID, "error", err)
	}
	fl.token, fl.err = tok, err
	close(fl.done)
}

// tokenFailure is an error of the token source. Its text never holds the
// secret or a token.
func tokenFailure(format string, args ...any) (string, time.Duration, error) {
	return "", 0, fmt.Errorf("oidcdovela: token endpoint: "+format, args...)
}

// fetch asks the token endpoint for a token with the client credentials
// grant and returns it with its lifetime.
func (t *TokenSource) fetch(ctx context.Context, start time.Time) (string, time.Duration, error) {
	fail := tokenFailure
	endpoint, err := t.endpoint(ctx)
	if err != nil {
		return fail("%w", err)
	}
	form := url.Values{"grant_type": {"client_credentials"}}
	if t.scope != "" {
		form.Set("scope", t.scope)
	}
	if t.c.Audience != "" {
		form.Set("audience", t.c.Audience)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return fail("the request cannot be built")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	// RFC 6749 §2.3.1: both are form-encoded before Basic encoding.
	req.SetBasicAuth(url.QueryEscape(t.c.ClientID), url.QueryEscape(t.c.ClientSecret))
	resp, err := t.client.Do(req)
	if err != nil {
		return fail("%w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return fail("%w", err)
	}
	if len(body) > maxResponse {
		return fail("response larger than 1 MiB")
	}
	return t.read(resp.StatusCode, body, start)
}

// read returns the token of an answer of the token endpoint, and its
// lifetime, for a request sent at start.
//
// Nothing that the endpoint wrote goes into an error as it came: an endpoint,
// or a proxy in front of it, that repeats what it received would put the
// secret in the logs of the service. Of a refusal only the status and the
// error code are shown (errorCode); error_description, error_uri and the
// value of token_type never are.
func (t *TokenSource) read(status int, body []byte, start time.Time) (string, time.Duration, error) {
	fail := tokenFailure
	var out map[string]any
	if json.Unmarshal(body, &out) != nil {
		out = nil
	}
	if status != http.StatusOK {
		code, _ := out["error"].(string)
		return fail("%s", strings.TrimSpace(fmt.Sprintf("%d %s %s", status, http.StatusText(status), t.errorCode(code))))
	}
	if out == nil {
		return fail("the response is not a JSON object")
	}
	if tt, ok := out["token_type"]; ok {
		if s, _ := tt.(string); !strings.EqualFold(s, "bearer") {
			return fail("the token type is not bearer")
		}
	}
	tok, _ := out["access_token"].(string)
	switch {
	case tok == "":
		return fail("the response has no access_token")
	case len(tok) > maxAccessToken:
		return fail("the access token is larger than 8 KiB")
	case !token68(tok):
		// It is written into a header: nothing but the token68 characters.
		return fail("the access token is not a bearer token (RFC 6750)")
	}
	life := tokenDefaultLife
	if raw, ok := out["expires_in"]; ok {
		secs, ok := seconds(raw)
		if !ok {
			return fail("expires_in is not a positive number")
		}
		life = lifetime(secs)
	} else if exp, ok := jwtExpiry(tok); ok {
		// Read without verifying, and used only to know when to ask again.
		if life = lifetime(exp - float64(start.UnixNano())/float64(time.Second)); life <= 0 {
			return fail("the access token is already expired")
		}
	}
	if life < tokenMinLife {
		return fail("the access token lasts less than a second")
	}
	return tok, life, nil
}

// endpoint returns the token endpoint: OIDC_TOKEN_URL, or token_endpoint of
// the discovery document, read again once it is older than keysTTL (the old
// one stays in use if that fails).
func (t *TokenSource) endpoint(ctx context.Context) (string, error) {
	if t.c.TokenURL != "" {
		return t.c.TokenURL, nil
	}
	v := t.v
	t.mu.Lock()
	known, at := t.tokenURL, t.discovered
	t.mu.Unlock()
	if known != "" && v.now().Sub(at) <= keysTTL {
		return known, nil
	}
	var doc struct {
		Issuer string `json:"issuer"`
		Token  string `json:"token_endpoint"`
	}
	err := v.get(ctx, strings.TrimSuffix(t.issuer, "/")+"/.well-known/openid-configuration", &doc)
	switch {
	case err != nil:
		err = fmt.Errorf("discovery: %w", err)
	case doc.Issuer != t.issuer:
		err = fmt.Errorf("discovery: the provider says its issuer is %q, not %q", truncate(doc.Issuer), t.issuer)
	case !httpsEndpoint(doc.Token, t.issuer):
		err = fmt.Errorf("discovery: the token endpoint %q must be an https URL", truncate(doc.Token))
	}
	if err != nil {
		if known != "" {
			v.log.Warn("oidcdovela: cannot read the discovery document again; the token endpoint it gave before stays in use", "issuer", t.issuer, "error", err)
			return known, nil
		}
		return "", err
	}
	t.mu.Lock()
	t.tokenURL, t.discovered = doc.Token, v.now()
	t.mu.Unlock()
	return doc.Token, nil
}

// httpsEndpoint accepts an absolute https URL, or http when the issuer is
// http (local development).
func httpsEndpoint(s, issuer string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && strings.HasPrefix(issuer, "http://"))
}

// seconds reads expires_in: a positive JSON number, or a string of digits
// (some providers send one).
func seconds(raw any) (float64, bool) {
	switch x := raw.(type) {
	case float64:
		return x, x > 0
	case string:
		if x == "" || len(x) > 18 || strings.Trim(x, "0123456789") != "" {
			return 0, false
		}
		n, err := strconv.ParseInt(x, 10, 64)
		return float64(n), err == nil && n > 0
	}
	return 0, false
}

// lifetime turns seconds into a duration of at most tokenMaxLife.
func lifetime(secs float64) time.Duration {
	if secs > tokenMaxLife.Seconds() {
		return tokenMaxLife
	}
	return time.Duration(secs * float64(time.Second))
}

// jwtExpiry reads exp from the payload of a token that is a JWT, without
// verifying anything: the token is the service's own, fresh from the
// provider.
func jwtExpiry(token string) (float64, bool) {
	if !looksLikeJWT(token) {
		return 0, false
	}
	_, rest, _ := strings.Cut(token, ".")
	payload, _, _ := strings.Cut(rest, ".")
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return 0, false
	}
	var claims struct {
		Exp *float64 `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Exp == nil {
		return 0, false
	}
	return *claims.Exp, true
}

// errorCode returns the error member of a refusal (RFC 6749 §5.2) for an
// error message, or "" when it does not have the form of an error code:
// letters, digits, '_', '.' and '-', at most maxErrorCode bytes. The codes of
// the RFC and the ones providers add have that form; a sentence does not.
//
// A value of that form that repeats the credentials of the client is left
// out as well, whatever the case of its letters: one that contains
// echoWindow bytes in a row of the secret, of its form-encoded value or of
// the value of the Basic scheme (or all of one that is shorter), and one
// that is itself a piece of them.
func (t *TokenSource) errorCode(code string) string {
	if code == "" || len(code) > maxErrorCode {
		return ""
	}
	for i := 0; i < len(code); i++ {
		if c := code[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return ""
		}
	}
	lower := strings.ToLower(code)
	for _, s := range t.sent {
		if strings.Contains(s, lower) {
			return ""
		}
		for i := 0; i+min(echoWindow, len(s)) <= len(s); i++ {
			if strings.Contains(lower, s[i:i+min(echoWindow, len(s))]) {
				return ""
			}
		}
	}
	return code
}

// token68 reports whether t has the token68 syntax of RFC 9110, the one of
// a bearer token in the Authorization header.
func token68(t string) bool {
	i := 0
	for i < len(t) {
		c := t[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' || c == '+' || c == '/') {
			break
		}
		i++
	}
	if i == 0 {
		return false
	}
	for i < len(t) && t[i] == '=' {
		i++
	}
	return i == len(t)
}
