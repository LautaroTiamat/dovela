package oidcdovela

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	// maxExtraIssuers bounds OIDC_EXTRA_ISSUERS: each issuer is a key set of
	// up to maxResponse bytes kept in memory, and a provider that is trusted.
	maxExtraIssuers = 16
	// maxIssuerBytes bounds one issuer of OIDC_EXTRA_ISSUERS: it becomes part
	// of the subject of its tokens.
	maxIssuerBytes = 255
	// subjectSeparator stands between an extra issuer and the subject of its
	// token in Principal.Subject. No extra issuer contains it (Check), so a
	// qualified subject splits at its first separator.
	subjectSeparator = "#"
)

// issuerKeys are the signing keys of one issuer: where they are, the ones
// fetched last and the fetch in progress. Each issuer has its own, so a key
// of one issuer never verifies a token of another, also when two discovery
// documents name the same key set.
//
// keySet, startFetch, load and discover (verifier.go) read the clock, the
// logger, the client and the timeout of v when they run, not when the
// issuerKeys is built.
type issuerKeys struct {
	v *Verifier
	// issuer is the issuer exactly as tokens carry it in iss.
	issuer string
	// fixedJWKS is OIDC_JWKS_URL, which replaces discovery; only OIDC_ISSUER
	// has one.
	fixedJWKS string

	mu         sync.RWMutex
	inflight   chan struct{}     // closed when the fetch in progress ends; nil if none
	jwksURL    string            // from the settings or discovery
	discovered time.Time         // when jwksURL was read from the discovery document
	keys       []jose.JSONWebKey // usable public signing keys
	fetched    time.Time         // when keys were fetched
	tried      time.Time         // last fetch attempt
	lastErr    error             // of the last attempt
}

// selectIssuer returns the keys of the issuer that tok names, read from the
// payload before the signature is verified. Only the configured issuers are
// ever selected: an unknown iss is refused here, before anything is fetched,
// so a token cannot make the service call an address of its sender's choice.
// The verified claims are checked against the selected issuer again
// (validate).
func (v *Verifier) selectIssuer(tok *jwt.JSONWebToken) (*issuerKeys, error) {
	var peek struct {
		Iss any `json:"iss"`
	}
	if err := tok.UnsafeClaimsWithoutVerification(&peek); err != nil {
		return nil, errors.New("token whose claims cannot be read")
	}
	iss, ok := peek.Iss.(string)
	if !ok {
		return nil, errors.New("token without a text iss")
	}
	if iss == v.s.Issuer {
		return &v.issuerKeys, nil
	}
	if ik := v.extra[iss]; ik != nil {
		return ik, nil
	}
	return nil, fmt.Errorf("token issued by %q, not an accepted issuer", truncate(iss))
}

// qualify returns the Principal.Subject of a token of ik whose subject claim
// is sub. Tokens of OIDC_ISSUER keep their subject, so stored subjects
// survive the day a second issuer is added; tokens of an extra issuer get
// "<issuer>#<subject>". A subject of OIDC_ISSUER that starts like the
// subjects of an extra issuer is refused: with it, the mapping from (issuer,
// subject) to Principal.Subject would not be one to one.
func (v *Verifier) qualify(ik *issuerKeys, sub string) (string, error) {
	if ik != &v.issuerKeys {
		return ik.issuer + subjectSeparator + sub, nil
	}
	for iss := range v.extra {
		if strings.HasPrefix(sub, iss+subjectSeparator) {
			return "", errors.New("token subject has the form of another issuer's")
		}
	}
	return sub, nil
}

// loadFailure is an issuer whose keys could not be loaded.
type loadFailure struct {
	issuer string
	err    error
}

// loadAll loads the keys of every issuer at the same time, each until ctx
// ends, and returns the failures in the order of the settings.
func (v *Verifier) loadAll(ctx context.Context) []loadFailure {
	all := []*issuerKeys{&v.issuerKeys}
	for _, iss := range v.s.ExtraIssuers {
		all = append(all, v.extra[iss])
	}
	errs := make([]error, len(all))
	var wg sync.WaitGroup
	for i, ik := range all {
		wg.Go(func() { _, errs[i] = ik.keySet(ctx, false) })
	}
	wg.Wait()
	var failed []loadFailure
	for i, err := range errs {
		if err != nil {
			failed = append(failed, loadFailure{issuer: all[i].issuer, err: err})
		}
	}
	return failed
}

// checkExtraIssuers reports what is wrong in OIDC_EXTRA_ISSUERS, each kind of
// problem once.
func (s Settings) checkExtraIssuers(production bool, msg func(en, sp string, args ...any) error) []error {
	var errs []error
	if len(s.ExtraIssuers) > maxExtraIssuers {
		errs = append(errs, msg("OIDC_EXTRA_ISSUERS lists at most 16 issuers", "OIDC_EXTRA_ISSUERS admite 16 emisores como máximo"))
	}
	seen := map[string]bool{}
	var form bool
	for i, iss := range s.ExtraIssuers {
		if err := checkURL("OIDC_EXTRA_ISSUERS", iss, production, msg); err != nil && !seen[err.Error()] {
			seen[err.Error()] = true
			errs = append(errs, err)
		}
		if iss == "" || len(iss) > maxIssuerBytes || strings.Contains(iss, subjectSeparator) || iss == s.Issuer || slices.Contains(s.ExtraIssuers[:i], iss) {
			form = true
		}
	}
	if form {
		errs = append(errs, msg("OIDC_EXTRA_ISSUERS: each issuer is a URL of at most 255 bytes without '#', listed once and different from OIDC_ISSUER", "OIDC_EXTRA_ISSUERS: cada emisor es una URL de 255 bytes como máximo, sin '#', que aparece una sola vez y es distinta de OIDC_ISSUER"))
	}
	return errs
}
