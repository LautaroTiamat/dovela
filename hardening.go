package dovela

import (
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/lang"
)

// Errors of the protocol checks of the middleware.
var (
	// errMisdirected answers a Host that withAllowedHosts does not list.
	errMisdirected = &statusError{status: http.StatusMisdirectedRequest, code: "misdirected_request", message: "This server does not answer requests for this host."}
	// errContentEncoding answers a compressed request body: net/http never
	// decompresses request bodies, so the JSON decoder would read gzip bytes.
	errContentEncoding = &statusError{status: http.StatusUnsupportedMediaType, code: "unsupported_content_encoding", message: "Compressed request bodies are not accepted: send the body without Content-Encoding."}
)

// hostCheckedKey marks the context of a request made inside the server (the
// docs UI's send), whose outer request already passed the host check.
type hostCheckedKey struct{}

// encodedBody reports whether a request declares a Content-Encoding other
// than identity, in any of its Content-Encoding headers.
func encodedBody(h http.Header) bool {
	for _, v := range h["Content-Encoding"] {
		for c := range strings.SplitSeq(v, ",") {
			if c = strings.TrimSpace(c); c != "" && !strings.EqualFold(c, "identity") {
				return true
			}
		}
	}
	return false
}

// generalOptions answers "OPTIONS *", a question about the server rather than
// a resource (RFC 9110 §9.3.7), which http.Server passes to the handler so
// that it gets the security headers, logs and rate limits of other requests.
// Any other method with the target "*" is not a route.
func (s *Server) generalOptions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodOptions {
		s.writeError(w, r, errNotFound)
		return
	}
	w.Header().Set("Allow", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
	w.WriteHeader(http.StatusNoContent)
}

// Narrowest trusted proxy ranges accepted in production: wider ones trust
// X-Forwarded-For from (almost) anyone, so any client can choose its IP and
// escape the rate limit per IP.
const (
	minProxyBits4 = 8
	minProxyBits6 = 16
)

// wideProxy reports whether a trusted proxy range covers too much of the
// Internet to be a list of proxies.
func wideProxy(p netip.Prefix) bool {
	if p.Addr().Is4() {
		return p.Bits() < minProxyBits4
	}
	return p.Bits() < minProxyBits6
}

// parseProxy reads one entry of HTTP_TRUSTED_PROXIES as withTrustedProxies
// does: a CIDR, or an address. Peers are compared without zone and, an IPv4
// address written as IPv6 (::ffff:10.0.0.1), as IPv4: so is the entry.
func parseProxy(c string) (netip.Prefix, error) {
	c = strings.TrimSpace(c)
	var p netip.Prefix
	if !strings.Contains(c, "/") {
		a, err := netip.ParseAddr(c)
		if err != nil {
			return netip.Prefix{}, err
		}
		p = netip.PrefixFrom(a.WithZone(""), a.BitLen())
	} else {
		var err error
		if p, err = netip.ParsePrefix(c); err != nil {
			return netip.Prefix{}, err
		}
	}
	if a := p.Addr(); a.Is4In6() && p.Bits() >= 96 {
		p = netip.PrefixFrom(a.Unmap(), p.Bits()-96)
	}
	return p.Masked(), nil
}

// startupWarnings logs the settings that work but deserve attention. They
// are warnings, not errors, so that configurations that worked before keep
// starting.
func (s *Server) startupWarnings() {
	st := &s.settings
	s.keyWarnings()
	s.rotationWarnings()
	s.streamWarnings()
	s.fileWarnings()
	s.corsWarnings()
	s.runtimeWarnings()
	s.flagWarnings()
	s.responseWarnings()
	s.limitWarnings()
	s.rateWarnings()
	s.breakerWarnings()
	if st.auditUserAgent && !s.auditing() {
		st.logger.Warn("dovela: AUDIT_USER_AGENT is set, but the audit log is off: turn it on with AUDIT_LOG or WithAuditSink")
	}
	if !s.scopedRoutes && slices.ContainsFunc(s.keyring.Load().keys, func(k keyEntry) bool { return len(k.scopes) > 0 }) {
		st.logger.Warn("dovela: scopes on named API keys restrict nothing: no endpoint declares //dovela:scope or //dovela:anyscope, so every key may call every endpoint that accepts API keys")
	}
	for _, p := range st.trustedProxies {
		if wideProxy(p) {
			st.logger.Warn("dovela: a trusted proxy range covers a large part of the Internet: any client inside it can choose its own IP with X-Forwarded-For; list your proxies", "proxy", p.String())
		}
	}
	if st.production && st.tlsCert == "" && len(st.trustedProxies) == 0 && !st.trustUnix {
		st.logger.Warn("dovela: production without TLS (HTTP_TLS_CERT_FILE) or a trusted proxy (HTTP_TRUSTED_PROXIES): unless something in front terminates TLS, traffic and credentials travel in plain text")
	}
	if s.certs != nil {
		s.certs.warnExpiry()
	}
}

// checkHardening applies the rules of the hardening settings: named keys,
// allowed hosts, TLS files, and trusted proxies in production.
func (s Settings) checkHardening() []error {
	m := hardeningMessages[lang.English]
	if t, ok := hardeningMessages[s.Language]; ok {
		m = t
	}
	var errs []error
	add := func(key string, a ...any) { errs = append(errs, fmt.Errorf(m[key], a...)) }
	keys, problems := parseNamedKeys(s.APIKeysNamed)
	if len(problems) == 0 {
		problems = checkNamedKeys(keys, s.APIKeys...)
	}
	for _, p := range problems {
		add("namedKey", p.text(s.Language))
	}
	if s.DocsEnabled() && s.Docs.AccessKey != "" && slices.ContainsFunc(keys, func(k apiKeyEntry) bool { return k.Key == s.Docs.AccessKey }) {
		add("sameNamedKey")
	}
	for _, h := range s.HTTP.AllowedHosts {
		if _, err := parseHostRule(h); err != nil {
			add("host", h)
		}
	}
	if (s.HTTP.TLSCertFile == "") != (s.HTTP.TLSKeyFile == "") {
		add("tlsPair")
	}
	if s.Production() {
		for _, c := range s.HTTP.TrustedProxies {
			if p, err := parseProxy(c); err == nil && wideProxy(p) {
				add("prodProxy", p.String(), minProxyBits4, minProxyBits6)
			}
		}
	}
	return errs
}

var hardeningMessages = map[string]map[string]string{
	lang.English: {
		"namedKey":     "API_KEYS_NAMED entry %s",
		"sameNamedKey": "DOCS_ACCESS_KEY must differ from every key in API_KEYS_NAMED",
		"host":         "HTTP_ALLOWED_HOSTS: %q is not a host name, an IP address, host:port or *.domain",
		"tlsPair":      "HTTP_TLS_CERT_FILE and HTTP_TLS_KEY_FILE must be set together",
		"prodProxy":    "HTTP_TRUSTED_PROXIES cannot contain %s in production: it trusts X-Forwarded-For from almost any address, so clients choose their own IP; list your proxies (IPv4 ranges of /%d or narrower, IPv6 /%d or narrower)",
	},
	lang.Spanish: {
		"namedKey":     "API_KEYS_NAMED, entrada %s",
		"sameNamedKey": "DOCS_ACCESS_KEY no puede ser igual a una de las claves de API_KEYS_NAMED",
		"host":         "HTTP_ALLOWED_HOSTS: %q no es un nombre de host, una dirección IP, host:puerto ni *.dominio",
		"tlsPair":      "HTTP_TLS_CERT_FILE y HTTP_TLS_KEY_FILE deben definirse juntas",
		"prodProxy":    "en producción HTTP_TRUSTED_PROXIES no admite %s: confiaría en X-Forwarded-For de casi cualquier dirección y los clientes elegirían su propia IP; listar los proxies (rangos IPv4 de /%d o más estrechos, IPv6 de /%d o más estrechos)",
	},
}
