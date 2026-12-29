package dovela

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"hash"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/internal/textclean"
)

// Client certificates over HTTPS (HTTP_TLS_CLIENT_CA_FILE, withClientCA).
//
// The handshake asks every client for a certificate and verifies the one it
// presents; a client without one still completes the handshake. With
// HTTP_TLS_CLIENT_AUTH=required (the default) the middleware then refuses
// every request without a verified certificate, except the health checks:
// that is what lets an orchestrator probe the service. With "optional" the
// application decides with ClientCertificate.
//
// A client certificate is an ambient credential: a browser attaches it to
// the requests that another site starts, as it does with cookies. So on a
// connection that presented one:
//
//   - the certificate is part of the idempotency key of a caller that is
//     not authenticated (certKeyPart);
//   - a WebSocket opens only from the same host or from an origin listed by
//     name (socketOrigin);
//   - a request that changes something and that the browser says another
//     site sent is refused (crossSite).
//
// These rules act only with HTTP_TLS_CLIENT_CA_FILE: an application that
// serves Handler() behind its own TLS configuration keeps what it had.

// clientCert is the type of requestInfo.clientCert.
type clientCert = x509.Certificate

// errClientCert answers a request without a verified client certificate.
var errClientCert = fault.Forbidden("client_certificate_required", "A client certificate is required.")

// maxCertSubject is the longest subject written to the access log, in bytes.
const maxCertSubject = 256

// ClientCertificate returns the client certificate that the connection of
// the request of ctx presented and the server verified against
// HTTP_TLS_CLIENT_CA_FILE, or nil: without that setting, for a connection
// without a certificate (HTTP_TLS_CLIENT_AUTH=optional), and for calls made
// with Server.Invoke, simulations and requests sent from the docs. The
// messages of a WebSocket and an event stream have the certificate of their
// connection. The caller must not modify it.
//
// The certificate is not a Principal: an endpoint that trusts it checks it
// in its handler, and needs the defences of an endpoint that trusts a
// cookie, because a browser sends both by itself.
func ClientCertificate(ctx context.Context) *x509.Certificate {
	if ri := info(ctx); ri != nil {
		return ri.clientCert
	}
	return nil
}

// hasClientCert reports whether the connection of r presented a client
// certificate.
func hasClientCert(r *http.Request) bool {
	return r.TLS != nil && len(r.TLS.PeerCertificates) > 0
}

// ambientCert reports whether r carries a client certificate that the server
// asked for: the credential that a browser attaches by itself.
func (s *Server) ambientCert(r *http.Request) bool {
	return s.clientCAs != nil && hasClientCert(r)
}

// verifiedCert returns the leaf of the chain that the handshake verified.
func verifiedCert(state *tls.ConnectionState) *x509.Certificate {
	if state == nil || len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) == 0 {
		return nil
	}
	return state.VerifiedChains[0][0]
}

// clientCertGate applies the client certificates to a request, right after
// the host check: it records the verified certificate, refuses a request
// without one when one is required, and refuses the requests that another
// site made a browser send with the certificate. It reports whether it
// answered the request.
//
// Not checked: calls made with Server.Invoke (a transport has its own
// settings) and the requests that the docs run for a reader, whose own
// request was checked.
func (s *Server) clientCertGate(w http.ResponseWriter, r *http.Request, ri *requestInfo) bool {
	ctx := r.Context()
	if invocationOf(ctx) != nil || ctx.Value(hostCheckedKey{}) != nil {
		return false
	}
	ca := s.clientCAs
	leaf := verifiedCert(r.TLS)
	revoked := false
	if leaf != nil && !ca.trusts(r) {
		// Its authority is no longer in the file: the connection is as one
		// without a certificate, and it ends here.
		leaf, revoked = nil, true
	}
	ri.clientCert = leaf
	health := (r.Method == http.MethodGet || r.Method == http.MethodHead) && (r.URL.Path == "/healthz" || r.URL.Path == "/readyz")
	if leaf == nil && !health && (revoked || !ca.optional) {
		w.Header().Set("Connection", "close")
		s.writeError(w, r, errClientCert)
		return true
	}
	if hasClientCert(r) && s.crossSite(r) {
		s.writeError(w, r, errCORS)
		return true
	}
	return false
}

// crossSite reports whether a browser says that another site sent r, a
// request that changes something. A page of another site cannot read the
// answer to a request made with the certificate, since no response allows
// credentials, but a form or a request without a body needs no preflight and
// its effect happens anyway. An origin listed by name or by pattern may send
// it; "*" is not enough. Clients that are not browsers send neither header.
func (s *Server) crossSite(r *http.Request) bool {
	// The origin of the request itself is its host over https: a connection
	// with a certificate is always TLS, so a page that the same name served
	// over http, which anyone on the network can forge, is another site.
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site")
	}
	if len(origins) > 1 {
		return true // no browser sends two
	}
	origin := origins[0]
	if httpsOriginOf(origin, r.Host) {
		return false
	}
	return s.matchOrigin(origin) < originByPattern
}

// certKeyPart adds the client certificate of the request of ctx to the
// digest of an idempotency key (see idempotencyKey), for a caller that is
// not authenticated: two holders of certificates behind one address that
// choose the same Idempotency-Key never share a stored response. Without a
// certificate nothing is added, so the key is the one of earlier releases.
func certKeyPart(ctx context.Context, h hash.Hash) {
	ri := info(ctx)
	if ri == nil || ri.clientCert == nil {
		return
	}
	sum := sha256.Sum256(ri.clientCert.Raw)
	h.Write([]byte("cert\x00"))
	h.Write(sum[:])
}

// certSubject is the subject of a certificate as the access log writes it:
// without control characters and at most maxCertSubject bytes.
func certSubject(c *x509.Certificate) string {
	return textclean.Clean(c.Subject.String(), "", maxCertSubject)
}

// ───────────────────────────── after a reload ─────────────────────────────

// connTrust is what a connection remembers about its client certificate
// while the authorities are reloaded (HTTP_TLS_CLIENT_CA_RELOAD).
type connTrust struct {
	// version is the version of the authorities that last verified the
	// certificate; 0 until the handshake.
	version atomic.Uint64
	// denied: the certificate does not chain to a later version. It stays
	// refused, also when the authority comes back: the client connects again.
	denied atomic.Bool
}

type connTrustKey struct{}

// trackConnTrust makes each connection of hs remember which authorities
// verified its certificate. Only with a reload interval: without one the
// authorities never change.
func (s *Server) trackConnTrust(hs *http.Server) {
	if s.clientCAs == nil || s.clientCAs.every <= 0 {
		return
	}
	next := hs.ConnContext
	hs.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		if next != nil {
			ctx = next(ctx, c)
		}
		return context.WithValue(ctx, connTrustKey{}, new(connTrust))
	}
}

// trusts reports whether the certificate of the connection of r, which the
// handshake verified, still chains to the authorities in use. It checks the
// file when its interval has passed, and verifies the certificate again once
// per connection and version of the authorities.
//
// It applies to the connections whose TLS the server configures
// (ListenAndServe, Serve): behind Handler() the application owns the
// configuration and reloads it itself.
func (c *caReloader) trusts(r *http.Request) bool {
	if c.every <= 0 {
		return true
	}
	t, ok := r.Context().Value(connTrustKey{}).(*connTrust)
	if !ok {
		return true
	}
	c.due()
	if t.denied.Load() {
		return false
	}
	st := c.state.Load()
	if t.version.Load() == st.version {
		return true
	}
	if !verifyClient(r.TLS, st.pool) {
		t.denied.Store(true)
		return false
	}
	t.version.Store(st.version)
	return true
}

// verifyClient verifies the certificate chain that a client presented
// against the authorities of pool, as the handshake does.
func verifyClient(state *tls.ConnectionState, pool *x509.CertPool) bool {
	if state == nil || len(state.PeerCertificates) == 0 {
		return false
	}
	opts := x509.VerifyOptions{
		Roots:         pool,
		Intermediates: x509.NewCertPool(),
		CurrentTime:   time.Now(),
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	for _, cert := range state.PeerCertificates[1:] {
		opts.Intermediates.AddCert(cert)
	}
	_, err := state.PeerCertificates[0].Verify(opts)
	return err == nil
}

// certRechecked reports whether the stream or WebSocket of req has a client
// certificate to check again while it is open: its connection presented one
// and the authorities are reloaded.
func (s *Server) certRechecked(req *http.Request) bool {
	if s.clientCAs == nil || s.clientCAs.every <= 0 || !hasClientCert(req) {
		return false
	}
	_, ok := req.Context().Value(connTrustKey{}).(*connTrust)
	return ok
}

// certRevoked returns the error that ends the stream or WebSocket of req
// when the authority of its client certificate left the file.
func (s *Server) certRevoked(req *http.Request) error {
	if s.certRechecked(req) && !s.clientCAs.trusts(req) {
		return errClientCert
	}
	return nil
}

// httpsOriginOf reports whether origin is the https origin of host, the Host
// of a request: the same name and the same port, 443 when it is not written.
func httpsOriginOf(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return false
	}
	port := func(h string) string { return strings.TrimSuffix(h, ":443") }
	return strings.EqualFold(port(u.Host), port(host))
}
