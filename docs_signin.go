package dovela

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/LautaroTiamat/dovela/internal/lang"
	"github.com/LautaroTiamat/dovela/internal/ui"
)

// DocsSignIn signs readers in to the docs UI with an identity provider
// (single sign-on), so that each reader is a person with roles instead of
// a holder of the shared access key. contrib/oidcdovela implements it with
// OpenID Connect; WithDocsSignIn turns it on.
//
// The provider must send the browser back to <docs prefix>/login/callback
// (by default /_dovela/login/callback), where the docs call Finish.
//
// When the docs have a DocsStore and the sign-in has a method
// UseDocsStore(DocsStore), New calls it with the store before serving, so
// the sign-in can keep what Start saves there and a sign-in started on one
// replica can finish on another (contrib/oidcdovela's does).
type DocsSignIn interface {
	// Start begins a sign-in for the browser of r and returns the address
	// of the identity provider to send it to. It keeps what Finish needs
	// to check the answer (state, nonce, PKCE verifier), for example in a
	// short-lived cookie it sets on w. returnTo is the docs path to come
	// back to (always under the docs prefix); Finish returns it.
	Start(w http.ResponseWriter, r *http.Request, returnTo string) (string, error)
	// Finish completes the sign-in on the provider's redirect back to the
	// docs. It checks the request against what Start kept (once: a second
	// use must fail), and returns the reader and the returnTo given to
	// Start. Its error is logged, never shown to the reader.
	Finish(w http.ResponseWriter, r *http.Request) (DocsReader, string, error)
}

// DocsReader is a person signed in to the docs with DocsSignIn.
type DocsReader struct {
	// Subject identifies the reader at the provider (the sub claim).
	// Required.
	Subject string
	// Name and Email are shown in the docs; both are optional.
	Name  string
	Email string
	// Roles are matched against DOCS_READ_ROLES, DOCS_SEND_ROLES and
	// DOCS_SIMULATE_ROLES.
	Roles []string
}

// WithDocsSignIn sets the single sign-on of the docs, which Settings turn
// on (DOCS_ENABLED); integrations like contrib/oidcdovela add it with
// Service.Use. With it DOCS_ACCESS_KEY is optional, and DOCS_READ_ROLES is
// required. Without the docs it does nothing.
func WithDocsSignIn(si DocsSignIn) Option {
	return func(s *settings) { s.docsSignIn = si }
}

// docsStoreUser is a DocsSignIn that keeps its state in the DocsStore.
type docsStoreUser interface{ UseDocsStore(DocsStore) }

// docsAccess completes the docs configuration in New: the sign-in of
// WithDocsSignIn, the store of WithDocsStore (handed to a sign-in that uses
// one), and the rule that a key or a sign-in protects the docs.
func (s *Server) docsAccess() error {
	d := s.settings.docs
	if d.SignIn == nil {
		d.SignIn = s.settings.docsSignIn
	}
	if d.Store == nil {
		d.Store = s.settings.docsStore
	}
	if u, ok := d.SignIn.(docsStoreUser); ok && d.Store != nil {
		u.UseDocsStore(d.Store)
	}
	if d.AccessKey == "" && d.SignIn == nil {
		return fmt.Errorf("dovela: the docs access key must have at least %d characters (DOCS_ACCESS_KEY), or a single sign-on (WithDocsSignIn)", minDocsAccessKeyLength)
	}
	if d.SignIn != nil && len(d.ReadRoles) == 0 {
		if s.settings.language == lang.Spanish {
			return errors.New("dovela: con inicio de sesión único en la documentación, DOCS_READ_ROLES es obligatoria: los roles que pueden leerla, separados por comas, o * para permitir cualquier cuenta del proveedor")
		}
		return errors.New("dovela: with single sign-on to the docs, DOCS_READ_ROLES is required: the roles that may read them, comma separated, or * to let every account of the provider read them")
	}
	if d.SignIn == nil && (len(d.SendRoles) > 0 || len(d.SimulateRoles) > 0 || len(d.ReadRoles) > 0 || len(d.DeadLetterRoles) > 0 || len(d.TaskRoles) > 0) {
		s.settings.logger.Warn("dovela: docs roles are set without single sign-on: only readers signed in with it hold roles, so readers with the access key may not send, simulate, manage dead letters or manage scheduled tasks when DOCS_SEND_ROLES, DOCS_SIMULATE_ROLES, DOCS_DEAD_LETTER_ROLES or DOCS_TASK_ROLES is set, and DOCS_READ_ROLES does nothing")
	}
	s.simulateAsWarnings(d)
	if s.settings.tasks != nil && len(d.TaskRoles) == 0 && (d.SignIn != nil || s.settings.production) {
		s.settings.logger.Warn("dovela: every reader of the docs can run and pause the scheduled tasks, and read their errors: list the roles allowed to in DOCS_TASK_ROLES (only readers of single sign-on hold roles)")
	}
	if s.settings.deadLetters != nil && len(d.DeadLetterRoles) == 0 && (d.SignIn != nil || s.settings.production) {
		s.settings.logger.Warn("dovela: every reader of the docs can read the payloads of the dead letters, requeue them and delete them for good: list the roles allowed to in DOCS_DEAD_LETTER_ROLES (only readers of single sign-on hold roles)")
	}
	return nil
}

// docsSignIn adapts DocsSignIn to the docs UI; nil stays nil.
func docsSignIn(si DocsSignIn) ui.SignIn {
	if si == nil {
		return nil
	}
	return signInAdapter{si}
}

type signInAdapter struct{ si DocsSignIn }

func (a signInAdapter) Start(w http.ResponseWriter, r *http.Request, returnTo string) (string, error) {
	return a.si.Start(w, r, returnTo)
}

func (a signInAdapter) Finish(w http.ResponseWriter, r *http.Request) (ui.Reader, string, error) {
	rd, returnTo, err := a.si.Finish(w, r)
	return ui.Reader{Subject: rd.Subject, Name: rd.Name, Email: rd.Email, Roles: rd.Roles}, returnTo, err
}

// overHTTPS reports whether r reached the server over HTTPS: directly, or
// through a trusted proxy that says so in X-Forwarded-Proto (or in Forwarded,
// when HTTP_CLIENT_IP_HEADER chooses it). It decides HSTS and the __Host-
// prefix of the docs session cookie.
func (s *Server) overHTTPS(r *http.Request) bool {
	return r.TLS != nil || (s.fromTrustedProxy(r) && s.forwardedHTTPS(r))
}
