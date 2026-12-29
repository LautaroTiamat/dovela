// Package oidcdovela verifies the bearer tokens of a Dovela service against
// any OpenID Connect provider: Keycloak, Red Hat build of Keycloak, Microsoft
// Entra ID, Auth0, Okta, Google, AWS Cognito, Zitadel, Authentik… It checks
// signed JWT access tokens locally, with the provider's published keys, and
// never calls the provider per request, unless token introspection is turned
// on for tokens that are not JWTs (OIDC_INTROSPECTION_URL, RFC 7662).
//
// It is off until OIDC_ISSUER is set:
//
//	OIDC_ISSUER=https://idp.example.com/realms/shop   the provider (iss)
//	OIDC_AUDIENCE=shop-api                            what tokens must be for (aud)
//
// Call Setup in the start function:
//
//	func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
//		if _, err := oidcdovela.Setup(svc, c.Auth); err != nil {
//			return nil, err
//		}
//		...
//
// and mark endpoints with //dovela:security bearer (or apikey bearer to
// accept either) and //dovela:scope for the permissions they need. Handlers
// read the caller with dovela.PrincipalFrom.
//
// A token is accepted when its signature verifies with a key of the
// provider (asymmetric algorithms only: RS*, PS*, ES*, EdDSA), its iss is
// the issuer, its aud (or the claim of OIDC_AUDIENCE_CLAIM) contains one of
// the audiences, and exp (required), nbf and iat hold within the clock skew.
// Keys are fetched from the discovery document (or OIDC_JWKS_URL), cached for
// an hour, and fetched again for an unknown key ID at most every ten seconds,
// so forged tokens cannot make the service hammer the provider. The discovery
// document is read again with the hourly fetch, so a provider that moves its
// keys is followed. Redirects that would leave https are refused.
//
// More providers can be accepted with OIDC_EXTRA_ISSUERS (other realms or
// tenants, a new provider during a migration): the issuer of a token is
// chosen from its iss before any key is used, each issuer has its own keys,
// and the subject of a token of an extra issuer is "<issuer>#<subject>".
// Only the tokens of OIDC_ISSUER keep their subject as it is, so the
// provider whose subjects the application has stored must stay OIDC_ISSUER.
// WithTokenCheck adds a check of your own that every accepted token must
// pass, such as a list of revoked tokens.
//
// For the calls the service itself makes, NewTokenSource obtains access
// tokens with the client credentials grant (ClientSettings, OIDC_CLIENT_*)
// and keeps the current one until shortly before it expires; its Credentials
// method has the type of messaging.Route.Credentials.
//
// The package also signs people in to the docs UI with the provider
// (single sign-on, the authorization code flow with PKCE), so each reader
// has an identity and roles (DOCS_READ_ROLES, DOCS_SEND_ROLES); see
// DocsSettings:
//
//	DOCS_OIDC_CLIENT_ID=shop-docs                                  the docs' client at the provider
//	DOCS_READ_ROLES=docs-read                                       required: who may read (or *)
//	DOCS_OIDC_CLIENT_SECRET=…                                       for a confidential client
//	DOCS_OIDC_REDIRECT_URL=https://shop.example.com/_dovela/login/callback
package oidcdovela

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// Settings configure token verification. They are read from the environment
// (see package dovela/env) with the rest of the configuration. Everything is
// off while Issuer is empty.
type Settings struct {
	// Issuer is the provider's issuer URL, exactly as tokens carry it in
	// iss. The discovery document is read from
	// Issuer/.well-known/openid-configuration.
	Issuer string `env:"OIDC_ISSUER"`
	// ExtraIssuers are more providers whose tokens are accepted, comma
	// separated: other realms or tenants, or a new provider during a
	// migration. Each follows the rules of Issuer and is discovered at its own
	// address. They share every other setting: each of them can issue a token
	// with any audience and any scope this API accepts, so list only providers
	// you trust as much as Issuer.
	//
	// The subject of their tokens is "<issuer>#<subject>"; only the tokens of
	// Issuer keep theirs. The provider whose subjects the application has
	// stored must therefore stay Issuer: moving it to this list, with another
	// provider as Issuer, changes the subject of the users of both. Two
	// spellings of one provider (a final "/", the case of the host, the
	// default port) are refused.
	ExtraIssuers []string `env:"OIDC_EXTRA_ISSUERS"`
	// Audience lists the accepted values of aud, comma separated; a token
	// must name at least one. Required: it keeps tokens issued for other
	// applications of the same provider out.
	Audience []string `env:"OIDC_AUDIENCE"`
	// AudienceClaim is the claim compared with Audience instead of aud, for
	// providers whose access tokens carry no aud: client_id for AWS Cognito.
	// Empty means aud. A dot walks into objects, as in ScopesClaim.
	AudienceClaim string `env:"OIDC_AUDIENCE_CLAIM"`
	// JWKSURL is where the signing keys are, instead of discovery. Useful
	// when the service reaches the provider at another address than the
	// issuer (a cluster-internal URL).
	JWKSURL string `env:"OIDC_JWKS_URL"`
	// Algorithms are the accepted signature algorithms, comma separated.
	// Only asymmetric ones are allowed.
	Algorithms []string `env:"OIDC_ALGORITHMS" default:"RS256,RS384,RS512,PS256,PS384,PS512,ES256,ES384,ES512,EdDSA"`
	// ScopesClaim lists the claims that hold the token's scopes or roles,
	// comma separated, as a space-separated string or an array. A dot walks
	// into objects: realm_access.roles (Keycloak realm roles), roles
	// (Entra ID app roles), permissions (Auth0 RBAC). The values of every
	// listed claim are merged.
	ScopesClaim []string `env:"OIDC_SCOPES_CLAIM" default:"scope,scp"`
	// SubjectClaim is the claim that identifies the caller (Principal.Subject).
	// Entra ID users are stable in oid.
	SubjectClaim string `env:"OIDC_SUBJECT_CLAIM" default:"sub"`
	// TokenType, when set, must match the typ header of the token, ignoring
	// case and an "application/" prefix. at+jwt (RFC 9068) tells access
	// tokens from ID tokens.
	TokenType string `env:"OIDC_TOKEN_TYPE"`
	// ClockSkew is the tolerance for exp, nbf and iat, at most 5m. Zero means
	// the default, 30s: a tolerance of none cannot be set, since the clocks
	// of the provider and the service never agree exactly.
	ClockSkew time.Duration `env:"OIDC_CLOCK_SKEW" default:"30s"`
	// HTTPTimeout bounds each request to the provider.
	HTTPTimeout time.Duration `env:"OIDC_HTTP_TIMEOUT" default:"10s"`
	// CAFile is a PEM file with the certificate authorities of the
	// provider, added to the system ones (a corporate or cluster CA).
	CAFile string `env:"OIDC_CA_FILE"`
	// IntrospectionURL is the token introspection endpoint of the provider
	// (RFC 7662). Setting it makes the verifier accept tokens that are not
	// JWTs by asking the provider; JWTs are still verified locally.
	IntrospectionURL string `env:"OIDC_INTROSPECTION_URL"`
	// IntrospectionClientID and IntrospectionClientSecret authenticate the
	// service to the endpoint (client_secret_basic). Both or neither. They
	// have no effect without IntrospectionURL.
	IntrospectionClientID     string `env:"OIDC_INTROSPECTION_CLIENT_ID"`
	IntrospectionClientSecret string `env:"OIDC_INTROSPECTION_CLIENT_SECRET" secret:"true"`
	// IntrospectionCache is how long an answer of the provider is reused,
	// and so how long a revoked token may keep working: 1s to 5m. Zero means
	// the default, 10s. Never past the token's exp.
	IntrospectionCache time.Duration `env:"OIDC_INTROSPECTION_CACHE" default:"10s"`
	// Docs configure single sign-on to the docs UI (DOCS_OIDC_*), off while
	// DOCS_OIDC_CLIENT_ID is unset. It shares the algorithms, clock skew,
	// timeout and CA file above, and works with or without bearer tokens.
	Docs DocsSettings
}

// Enabled reports whether token verification is configured.
func (s Settings) Enabled() bool { return s.Issuer != "" }

// maxClaimName bounds OIDC_AUDIENCE_CLAIM.
const maxClaimName = 128

// asymmetric are the signature algorithms a provider's public keys verify.
var asymmetric = []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512", "EdDSA"}

// Check reports settings that cannot work. dovela.Run calls it.
//
// With single sign-on to the docs (DOCS_OIDC_CLIENT_ID) and the docs on,
// DOCS_READ_ROLES of st is required: the roles that may read the docs, or *
// for every account the provider signs in.
func (s Settings) Check(st dovela.Settings) error { return s.check(st, true) }

// check is Check; service tells whether st holds the settings of the
// service, whose DOCS_READ_ROLES single sign-on needs (NewDocsSignIn has
// none: dovela.New checks DOCS_READ_ROLES instead).
func (s Settings) check(st dovela.Settings, service bool) error {
	es := st.Language == "es"
	msg := func(en, sp string, args ...any) error {
		if es {
			return fmt.Errorf(sp, args...)
		}
		return fmt.Errorf(en, args...)
	}
	var errs []error
	if !s.Enabled() && (len(s.Audience) > 0 || s.JWKSURL != "") {
		errs = append(errs, msg("OIDC_ISSUER is required when OIDC_AUDIENCE or OIDC_JWKS_URL is set", "OIDC_ISSUER es obligatoria cuando se define OIDC_AUDIENCE u OIDC_JWKS_URL"))
	}
	errs = append(errs, s.Docs.check(s, st.Production(), msg)...)
	if service && s.Docs.Enabled() && st.DocsEnabled() && len(st.Docs.ReadRoles) == 0 {
		errs = append(errs, msg("DOCS_READ_ROLES is required with DOCS_OIDC_CLIENT_ID: the roles that may read the docs, comma separated, or * to let every account of the provider read them", "DOCS_READ_ROLES es obligatoria con DOCS_OIDC_CLIENT_ID: los roles que pueden leer la documentación, separados por comas, o * para permitir cualquier cuenta del proveedor"))
	}
	if !s.Enabled() && !s.Docs.Enabled() {
		return errors.Join(errs...)
	}
	production := st.Production()
	if s.Enabled() {
		for _, u := range []struct{ name, value string }{{"OIDC_ISSUER", s.Issuer}, {"OIDC_JWKS_URL", s.JWKSURL}} {
			if err := checkURL(u.name, u.value, production, msg); err != nil {
				errs = append(errs, err)
			}
		}
		if len(s.Audience) == 0 {
			errs = append(errs, msg("OIDC_AUDIENCE is required with OIDC_ISSUER: the value of aud in this API's tokens", "OIDC_AUDIENCE es obligatoria con OIDC_ISSUER: el valor de aud en los tokens de esta API"))
		}
		// The settings added after v1.2.0 are checked only here, while bearer
		// tokens are on: a variable of a feature that is off never stops the
		// service (Setup logs a warning instead).
		if s.AudienceClaim != "" && (!claimPath(s.AudienceClaim) || len(s.AudienceClaim) > maxClaimName) {
			errs = append(errs, msg("OIDC_AUDIENCE_CLAIM is a claim name, with dots between levels, of at most 128 bytes", "OIDC_AUDIENCE_CLAIM es un nombre de claim, con puntos entre niveles, de 128 bytes como máximo"))
		}
		errs = append(errs, s.checkExtraIssuers(production, msg)...)
		errs = append(errs, s.checkIntrospection(production, msg)...)
	}
	if len(s.Algorithms) == 0 {
		errs = append(errs, msg("OIDC_ALGORITHMS cannot be empty", "OIDC_ALGORITHMS no puede estar vacía"))
	}
	for _, a := range s.Algorithms {
		if !slices.Contains(asymmetric, a) {
			errs = append(errs, msg("OIDC_ALGORITHMS: %q is not allowed (only %s)", "OIDC_ALGORITHMS: %q no está permitido (solo %s)", a, strings.Join(asymmetric, ", ")))
		}
	}
	if len(s.ScopesClaim) == 0 {
		errs = append(errs, msg("OIDC_SCOPES_CLAIM cannot be empty", "OIDC_SCOPES_CLAIM no puede estar vacía"))
	}
	for _, c := range append(slices.Clone(s.ScopesClaim), s.SubjectClaim) {
		if !claimPath(c) {
			errs = append(errs, msg("OIDC_SCOPES_CLAIM and OIDC_SUBJECT_CLAIM are claim names, with dots between levels", "OIDC_SCOPES_CLAIM y OIDC_SUBJECT_CLAIM son nombres de claims, con puntos entre niveles"))
			break
		}
	}
	if s.ClockSkew < 0 || s.ClockSkew > 5*time.Minute {
		errs = append(errs, msg("OIDC_CLOCK_SKEW must be between 0s (meaning the default, 30s) and 5m", "OIDC_CLOCK_SKEW debe estar entre 0s (que significa el valor por defecto, 30s) y 5m"))
	}
	if s.HTTPTimeout <= 0 || s.HTTPTimeout > time.Minute {
		errs = append(errs, msg("OIDC_HTTP_TIMEOUT must be between 1ms and 1m", "OIDC_HTTP_TIMEOUT debe estar entre 1ms y 1m"))
	}
	return errors.Join(errs...)
}

// checkURL checks the URL of the variable name: absolute http(s), without
// credentials, query (except for the key set) or fragment, and https in
// production. An empty value is fine.
func checkURL(name, value string, production bool, msg func(en, sp string, args ...any) error) error {
	if value == "" {
		return nil
	}
	p, err := url.Parse(value)
	switch {
	case err != nil || p.Host == "" || (p.Scheme != "https" && p.Scheme != "http") || p.User != nil || p.Fragment != "" || p.RawQuery != "" && name != "OIDC_JWKS_URL":
		return msg("%s must be an absolute http(s) URL without credentials, query or fragment", "%s debe ser una URL http(s) absoluta, sin credenciales, query ni fragmento", name)
	case p.Scheme == "http" && production:
		return msg("%s must use https in production", "%s debe usar https en producción", name)
	}
	return nil
}

// claimPath reports whether c names a claim: names with dots between levels.
func claimPath(c string) bool {
	return c != "" && !strings.HasPrefix(c, ".") && !strings.HasSuffix(c, ".") && !strings.Contains(c, "..")
}

// withDefaults fills the zero fields of s with the defaults of the env tags,
// for settings built in code.
func (s Settings) withDefaults() Settings {
	if len(s.Algorithms) == 0 {
		s.Algorithms = slices.Clone(asymmetric)
	}
	if len(s.ScopesClaim) == 0 {
		s.ScopesClaim = []string{"scope", "scp"}
	}
	if s.SubjectClaim == "" {
		s.SubjectClaim = "sub"
	}
	if s.ClockSkew == 0 {
		s.ClockSkew = 30 * time.Second
	}
	if s.HTTPTimeout == 0 {
		s.HTTPTimeout = 10 * time.Second
	}
	if s.IntrospectionCache == 0 {
		s.IntrospectionCache = defaultIntrospectionCache
	}
	if len(s.Docs.Scopes) == 0 {
		s.Docs.Scopes = []string{"openid", "profile", "email"}
	}
	if len(s.Docs.RolesClaim) == 0 {
		s.Docs.RolesClaim = []string{"roles"}
	}
	return s
}

// Setup turns on bearer tokens for svc when s is enabled: it registers the
// verifier (dovela.WithBearer) and a readiness check that passes once the
// provider's keys are loaded. It tries to load them now; if the provider is
// not reachable yet the service still starts, answers 503 auth_unavailable
// to tokens and reports not ready until it is. With s off, Setup does
// nothing and returns nil. Options are those of New; the verifier logs
// through the service's logger unless one of them sets another.
//
// With s.Docs enabled (DOCS_OIDC_CLIENT_ID), Setup also turns on single
// sign-on to the docs UI (NewDocsSignIn, dovela.WithDocsSignIn), with or
// without bearer tokens; it returns a nil Verifier when only the docs are on.
//
// With OIDC_EXTRA_ISSUERS, the keys of every issuer are loaded at start, at
// the same time; the readiness check reports those of OIDC_ISSUER only. A
// variable of bearer tokens that is set while they are off (no OIDC_ISSUER),
// or of introspection while it is off (no OIDC_INTROSPECTION_URL), has no
// effect and is reported with a warning.
func Setup(svc *dovela.Service, s Settings, opts ...Option) (*Verifier, error) {
	s.warnIgnored(svc.Logger)
	if !s.Enabled() && !s.Docs.Enabled() {
		return nil, nil
	}
	if err := s.withDefaults().Check(svc.Settings); err != nil {
		return nil, err
	}
	opts = append([]Option{WithLogger(svc.Logger)}, opts...)
	if s.Docs.Enabled() {
		d, err := NewDocsSignIn(s, opts...)
		if err != nil {
			return nil, err
		}
		svc.Use(dovela.WithDocsSignIn(d))
		svc.Logger.Info("oidcdovela: single sign-on to the docs on", "issuer", d.issuer, "client_id", s.Docs.ClientID)
	}
	if !s.Enabled() {
		return nil, nil
	}
	v, err := New(s, opts...)
	if err != nil {
		return nil, err
	}
	svc.Use(dovela.WithBearer(v.Verify), dovela.WithHealthCheck("oidc", v.Ready))
	ctx, cancel := context.WithTimeout(svc.Context(), v.s.HTTPTimeout)
	defer cancel()
	if len(v.extra) == 0 {
		if _, err := v.keySet(ctx, false); err != nil {
			svc.Logger.Warn("oidcdovela: the provider's keys could not be loaded yet; tokens get 503 until they are", "issuer", s.Issuer, "error", err)
		}
		svc.Logger.Info("oidcdovela: bearer tokens on", "issuer", s.Issuer, "audience", strings.Join(s.Audience, ","))
	} else {
		for _, f := range v.loadAll(ctx) {
			svc.Logger.Warn("oidcdovela: the provider's keys could not be loaded yet; tokens get 503 until they are", "issuer", f.issuer, "error", f.err)
		}
		// The issuers by name: they hold no credentials (checkURL), and the
		// list of trusted providers belongs in the log of every deploy.
		svc.Logger.Info("oidcdovela: bearer tokens on", "issuer", s.Issuer, "audience", strings.Join(s.Audience, ","), "extra_issuers", strings.Join(s.ExtraIssuers, ","))
	}
	if v.intro != nil {
		svc.Logger.Info("oidcdovela: token introspection on", "url", v.s.IntrospectionURL)
		if v.s.IntrospectionClientID == "" {
			svc.Logger.Warn("oidcdovela: token introspection without OIDC_INTROSPECTION_CLIENT_ID: the requests carry no credentials of their own")
		}
	}
	return v, nil
}

// warnIgnored logs the variables added after v1.2.0 that are set while their
// feature is off: they have no effect, and never stop the service. Names
// only, never values.
func (s Settings) warnIgnored(log *slog.Logger) {
	if log == nil {
		return
	}
	var set []string
	if !s.Enabled() {
		if s.AudienceClaim != "" {
			set = append(set, "OIDC_AUDIENCE_CLAIM")
		}
		if len(s.ExtraIssuers) > 0 {
			set = append(set, "OIDC_EXTRA_ISSUERS")
		}
		if s.IntrospectionURL != "" {
			set = append(set, "OIDC_INTROSPECTION_URL")
		}
		if len(set) > 0 {
			log.Warn("oidcdovela: "+set[0]+" is set without OIDC_ISSUER and has no effect; bearer tokens are off", "variables", strings.Join(set, ","))
		}
	}
	if s.IntrospectionURL == "" {
		set = nil
		if s.IntrospectionClientID != "" {
			set = append(set, "OIDC_INTROSPECTION_CLIENT_ID")
		}
		if s.IntrospectionClientSecret != "" {
			set = append(set, "OIDC_INTROSPECTION_CLIENT_SECRET")
		}
		if len(set) > 0 {
			log.Warn("oidcdovela: "+set[0]+" is set without OIDC_INTROSPECTION_URL and has no effect; introspection is off", "variables", strings.Join(set, ","))
		}
	}
}
