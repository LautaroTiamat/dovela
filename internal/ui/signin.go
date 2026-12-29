package ui

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// SignIn signs readers in with an identity provider. It mirrors
// dovela.DocsSignIn, which the dovela package adapts to it.
type SignIn interface {
	// Start begins a sign-in for the browser of r and returns the address to
	// send it to. It may set cookies on w. returnTo is a path under the docs
	// prefix; Finish gives it back.
	Start(w http.ResponseWriter, r *http.Request, returnTo string) (string, error)
	// Finish completes a sign-in on the provider's redirect back to
	// <prefix>/login/callback.
	Finish(w http.ResponseWriter, r *http.Request) (Reader, string, error)
}

// Reader is a person signed in with single sign-on.
type Reader struct {
	Subject string
	Name    string
	Email   string
	Roles   []string
}

// Kinds of Action.
const (
	ActionSignIn       = "signin"
	ActionSignInFailed = "signin_failed"
	ActionSignOut      = "signout"
	ActionSend         = "send"
	ActionSimulate     = "simulate"
	ActionDeadRequeue  = "dead_letters_requeue"
	ActionDeadDiscard  = "dead_letters_discard"
	ActionTaskRun      = "task_run"
	ActionTaskPause    = "task_pause"
	ActionTaskResume   = "task_resume"
)

// Methods of signing in, in Action.Method.
const (
	MethodKey = "key" // the shared access key
	MethodSSO = "sso" // single sign-on with Config.SignIn
)

// Action is something a reader did in the docs, reported to Config.OnAction.
type Action struct {
	// Kind is one of the Action* constants.
	Kind string
	// Method is how the reader signed in: MethodKey or MethodSSO.
	Method string
	// Subject identifies a reader signed in with single sign-on; empty for
	// the access key and for failed sign-ins, except a reader refused for
	// holding none of the read roles.
	Subject string
	// Operation is the endpoint ID of a send or a simulation.
	Operation string
	// Status is the HTTP status of the sent or simulated response when it
	// ran; otherwise the status the docs answered with (403 for a reader
	// without the role, 401 for a failed sign-in, 303 for a sign-in or a
	// sign-out).
	Status int
	// ClientIP is the client address the server trusts.
	ClientIP string
	// Reason tells why a sign-in failed, or that the docs refused the caller
	// chosen for a simulation: one of the Reason* constants.
	Reason string
	// Topic, IDs and Count are the topic of dead letters requeued or
	// discarded, the ones asked for, and how many were.
	Topic string
	IDs   []string
	Count int
	// Task is the name of a scheduled task run, paused or resumed. The status
	// of a run refused because the task was running is 409.
	Task string
	// SimulatedAs is the subject that the reader chose as the caller of a
	// simulation (Config.SimulateAsRoles). With an empty Reason the
	// simulation ran as that caller, and Status is the answer of the
	// endpoint, whatever it is (500 also when its handler did not return).
	// With the reason ReasonNoSimulateAsRole the docs refused the choice
	// with 403 and nothing ran. It is empty in every other case, also when
	// the docs answered without running the simulation. Subject is still
	// the reader.
	SimulatedAs string
}

// Reasons of a failed sign-in, in Action.Reason.
const (
	ReasonInvalidKey = "invalid_key"  // the access key did not match
	ReasonSSOFailed  = "sso_failed"   // the provider's answer was refused (Finish failed)
	ReasonNoReadRole = "no_read_role" // the reader holds none of Config.ReadRoles
)

// ReasonNoSimulateAsRole is the Action.Reason of a simulation that the docs
// refused with 403 because the reader may not choose its caller
// (Config.SimulateAsRoles). Nothing ran.
const ReasonNoSimulateAsRole = "no_simulate_as_role"

// record reports a to Config.OnAction.
func (d *docs) record(r *http.Request, a Action) {
	if d.cfg.OnAction == nil {
		return
	}
	a.ClientIP = d.cfg.ClientIP(r)
	d.cfg.OnAction(r.Context(), a)
}

// method is how the session was opened.
func (s *session) method() string {
	if s != nil && s.reader != nil {
		return MethodSSO
	}
	return MethodKey
}

// subject is the reader of a single sign-on session.
func (s *session) subject() string {
	if s != nil && s.reader != nil {
		return s.reader.Subject
	}
	return ""
}

// allowed reports whether the reader of s may do what roles guard: anyone
// when no role is listed; otherwise a reader signed in with single sign-on
// who holds one of them. A session opened with the shared access key names
// nobody, so it never holds a role.
func allowed(s *session, roles []string) bool {
	if len(roles) == 0 {
		return true
	}
	if s == nil || s.reader == nil {
		return false
	}
	for _, r := range s.reader.Roles {
		if slices.Contains(roles, r) {
			return true
		}
	}
	return false
}

// AnyReader in Config.ReadRoles lets every reader the provider signs in
// read the docs.
const AnyReader = "*"

// maySimulateAs reports whether the reader of s may choose the caller of a
// simulation: a reader signed in with single sign-on who holds one of roles,
// or any such reader when roles lists AnyReader. Unlike allowed, an empty
// list allows nobody, and a session opened with the shared access key never
// may, whatever roles holds: the audit record could not say who chose the
// caller. The reader must also be allowed to simulate at all.
func maySimulateAs(s *session, roles []string) bool {
	if len(roles) == 0 || s == nil || s.reader == nil {
		return false
	}
	if slices.Contains(roles, AnyReader) {
		return true
	}
	for _, r := range s.reader.Roles {
		if r != "" && slices.Contains(roles, r) {
			return true
		}
	}
	return false
}

// mayRead reports whether a reader holding roles may read the docs:
// readRoles lists AnyReader, or one of the roles.
func mayRead(roles, readRoles []string) bool {
	if slices.Contains(readRoles, AnyReader) {
		return true
	}
	for _, r := range roles {
		if slices.Contains(readRoles, r) {
			return true
		}
	}
	return false
}

// returnPath keeps the destination after single sign-on inside the docs: a
// path under the prefix, cleaned by safeNext; anything else leads to the
// overview.
func (d *docs) returnPath(p string) string {
	rest, ok := strings.CutPrefix(p, d.cfg.Prefix)
	if !ok || !strings.HasPrefix(rest, "/") {
		return d.cfg.Prefix + "/"
	}
	return d.cfg.Prefix + safeNext(rest)
}

// ssoStart sends the browser to the identity provider. It is a plain link
// (GET), not a form: the Content-Security-Policy's form-action would refuse
// the redirect of a form post to the provider. Starting a sign-in changes
// nothing on the server; the provider's answer is bound to this browser by
// the state Start keeps.
func (d *docs) ssoStart(w http.ResponseWriter, r *http.Request) {
	if d.cfg.SignIn == nil {
		d.notFound(w, r)
		return
	}
	next := safeNext(r.URL.Query().Get("next"))
	w.Header().Set("Cache-Control", "no-store")
	s, err := d.current(r)
	if err != nil {
		d.unavailable(w, r, err, false)
		return
	}
	if s != nil {
		http.Redirect(w, r, d.cfg.Prefix+next, http.StatusSeeOther)
		return
	}
	// A sign-in in progress may be kept in the store until it expires, so
	// each client may start only so many.
	ok, err := d.mayStart(r, d.cfg.ClientIP(r))
	if err != nil {
		d.unavailable(w, r, err, false)
		return
	}
	if !ok {
		p := d.page(r, nil, "title.signin", "login")
		p.Next = next
		w.Header().Set("Retry-After", "900")
		p.Error = p.T("login.err.ssoLimited")
		d.render(w, r, http.StatusTooManyRequests, "login", p)
		return
	}
	target, err := d.cfg.SignIn.Start(w, r, d.cfg.Prefix+next)
	if err == nil {
		if u, perr := url.Parse(target); perr != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			err = errBadTarget
		}
	}
	if err != nil {
		d.logger.Warn("dovela: docs single sign-on cannot start", "error", err)
		p := d.page(r, nil, "title.signin", "login")
		p.Next = next
		p.Error = p.T("login.err.ssoUnavailable")
		d.render(w, r, http.StatusServiceUnavailable, "login", p)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

var (
	errBadTarget = errors.New("the sign-in returned an address that is not an absolute http(s) URL")
	errNoSubject = errors.New("the sign-in returned a reader without a subject")
)

// ssoCallback completes a sign-in when the provider sends the browser back.
//
// Callbacks count toward the same limits as access keys, and like them they
// are counted before they are checked and taken back when they succeed:
// counting after Finish would let concurrent callbacks of one client all be
// checked before any of them counted. So a callback is counted once it
// reaches the sign-in (the docs have one), whether or not it carries a
// sign-in in progress; one client never gets more than its own budget, and
// callbacks from many clients put the sign-in under pressure, where each
// client keeps one attempt, instead of locking anyone out.
//
// A reader the provider signed in who holds none of ReadRoles gets no
// session: the attempt stays counted, and is recorded as a failed sign-in
// with status 403 and the reader's subject.
func (d *docs) ssoCallback(w http.ResponseWriter, r *http.Request) {
	if d.cfg.SignIn == nil {
		d.notFound(w, r)
		return
	}
	ip := d.cfg.ClientIP(r)
	p := d.page(r, nil, "title.signin", "login")
	v, err := d.allow(r, ip)
	if err != nil {
		d.unavailable(w, r, err, false)
		return
	}
	if v != admitted {
		d.refuse(w, r, p, v)
		return
	}
	reader, returnTo, err := d.cfg.SignIn.Finish(w, r)
	if err == nil && reader.Subject == "" {
		err = errNoSubject
	}
	if err != nil {
		d.logger.Warn("dovela: docs single sign-on failed", "ip", ip, "error", err)
		d.record(r, Action{Kind: ActionSignInFailed, Method: MethodSSO, Status: http.StatusUnauthorized, Reason: ReasonSSOFailed})
		p.Error = p.T("login.err.sso")
		d.render(w, r, http.StatusUnauthorized, "login", p)
		return
	}
	if !mayRead(reader.Roles, d.cfg.ReadRoles) {
		d.logger.Warn("dovela: docs single sign-on refused: the reader holds none of the roles that may read the docs", "ip", ip, "subject", reader.Subject)
		d.record(r, Action{Kind: ActionSignInFailed, Method: MethodSSO, Subject: reader.Subject, Status: http.StatusForbidden, Reason: ReasonNoReadRole})
		p.Error = p.T("login.err.noRole")
		d.render(w, r, http.StatusForbidden, "login", p)
		return
	}
	d.forgive(r, ip)
	reader.Roles = slices.Clone(reader.Roles)
	t, err := d.openSession(r, &reader)
	if err != nil {
		d.unavailable(w, r, err, false)
		return
	}
	d.cookie(w, r, t, int(ssoLifetime/time.Second))
	d.logger.Info("dovela: docs sign-in", "ip", ip, "subject", reader.Subject)
	d.record(r, Action{Kind: ActionSignIn, Method: MethodSSO, Subject: reader.Subject, Status: http.StatusSeeOther})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, d.returnPath(returnTo), http.StatusSeeOther)
}

// withRoles is the text of the roles of a denied action.
func withRoles(roles []string) string { return strings.Join(roles, ", ") }
