package dovela

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// Origin patterns (HTTP_CORS_ORIGIN_PATTERNS): "https://*.example.com" allows
// the origin of every direct subdomain of example.com. The "*" stands for
// exactly one label, as in a TLS certificate: https://app.example.com
// matches, and https://example.com, https://a.b.example.com, another scheme
// and another port do not. HTTP_ALLOWED_HOSTS is different: there
// "*.example.com" matches any depth.
//
// A pattern trusts every subdomain, also one that somebody else took over
// through a forgotten DNS record. So a pattern grants less than an origin
// listed by name in HTTP_CORS_ORIGINS: it never opens a WebSocket whose
// handshake carries cookies or a client certificate, and it never answers
// Private Network Access.

const (
	// maxOriginPatterns is how many entries HTTP_CORS_ORIGIN_PATTERNS takes.
	maxOriginPatterns = 64
	// maxOriginBytes is the longest Origin header that a pattern is compared
	// with. A longer one matches nothing.
	maxOriginBytes = 512
	// Bounds of HTTP_CORS_MAX_AGE, and its default as browsers read it.
	minCORSMaxAge     = time.Second
	maxCORSMaxAge     = 24 * time.Hour
	defaultCORSMaxAge = "600"
)

// originPattern is one entry of HTTP_CORS_ORIGIN_PATTERNS.
type originPattern struct {
	scheme string // "https://" or "http://"
	suffix string // ".example.com", lower case
	port   string // "" or the digits of the port
}

// errOriginPattern is the error of every refused pattern.
func errOriginPattern(entry, why string) error {
	return fmt.Errorf("dovela: CORS origin pattern %q: %s", entry, why)
}

// parseOriginPattern reads one entry of HTTP_CORS_ORIGIN_PATTERNS:
// scheme "://" "*." domain [ ":" port ]. The scheme is http or https, the
// domain has a dot and is not an IP address, and nothing follows the port.
func parseOriginPattern(entry string) (originPattern, error) {
	raw := strings.TrimSpace(entry)
	bad := func(why string) (originPattern, error) { return originPattern{}, errOriginPattern(raw, why) }
	var p originPattern
	rest := ""
	switch {
	case strings.HasPrefix(raw, "https://"):
		p.scheme, rest = "https://", raw[len("https://"):]
	case strings.HasPrefix(raw, "http://"):
		p.scheme, rest = "http://", raw[len("http://"):]
	default:
		return bad("it must start with https:// or http://, in lower case")
	}
	if strings.ContainsAny(rest, "/?#@\\ \t") {
		return bad("it must be scheme://*.domain with an optional port, without a path, a query or a user")
	}
	domain, found := strings.CutPrefix(rest, "*.")
	if !found {
		if !strings.Contains(rest, "*") {
			return bad("it has no wildcard: list a single origin in HTTP_CORS_ORIGINS")
		}
		return bad("the * must be the whole first label of the host (https://*.example.com)")
	}
	if strings.ContainsAny(domain, "[]") {
		return bad("a wildcard needs a domain, not an IP address")
	}
	if i := strings.IndexByte(domain, ':'); i >= 0 {
		domain, p.port = domain[:i], domain[i+1:]
		if !originPort(p.port) {
			return bad("the port must be a number from 1 to 65535")
		}
		// Browsers leave the default port of the scheme out of an origin:
		// written in a pattern, it is the pattern without a port.
		if (p.scheme == "https://" && p.port == "443") || (p.scheme == "http://" && p.port == "80") {
			p.port = ""
		}
	}
	if strings.Contains(domain, "*") {
		return bad("the * appears once, as the whole first label of the host")
	}
	if len(domain)+len("*.") > 253 {
		return bad("the host is longer than 253 characters")
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return bad("the domain needs a dot: a wildcard over a top-level domain or localhost is not accepted")
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 {
			return bad("every label of the domain has 1 to 63 characters")
		}
		for i := 0; i < len(l); i++ {
			if c := l[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return bad("the domain holds lower-case letters, digits, hyphens and dots only (write an international name in its xn-- form)")
			}
		}
	}
	// No public name ends in a number: browsers read such a host as an IPv4
	// address.
	if _, err := netip.ParseAddr(domain); err == nil || digitsOnly(labels[len(labels)-1]) {
		return bad("a wildcard needs a domain, not an IP address")
	}
	p.suffix = "." + domain
	return p, nil
}

// originPort reports whether s is a port as browsers write it in an origin:
// 1 to 65535, without leading zeros.
func originPort(s string) bool {
	if s == "" || len(s) > 5 || s[0] == '0' || !digitsOnly(s) {
		return false
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

func digitsOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// match reports whether the Origin header of a request is the origin of a
// direct subdomain of the pattern. The header is read strictly: the scheme
// of the pattern, a host of letters, digits, hyphens and dots, the port of
// the pattern or none, and nothing else. It does not allocate.
func (p originPattern) match(origin string) bool {
	if len(origin) > maxOriginBytes || !strings.HasPrefix(origin, p.scheme) {
		return false
	}
	host := origin[len(p.scheme):]
	port := ""
	if i := strings.IndexByte(host, ':'); i >= 0 {
		host, port = host[:i], host[i+1:]
		if port == "" {
			return false // "https://app.example.com:" is not what a browser sends
		}
	}
	if port != p.port {
		return false
	}
	n := len(host) - len(p.suffix)
	if n < 1 || n > 63 {
		return false
	}
	// The label that stands for "*": one label, so no dot.
	for i := 0; i < n; i++ {
		if c := host[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	// The rest is the domain, compared byte by byte without the case of
	// ASCII letters. Unicode case folding has no place in a host name.
	for i := 0; i < len(p.suffix); i++ {
		c := host[n+i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != p.suffix[i] {
			return false
		}
	}
	return true
}

// matchOriginPatterns reports whether a pattern allows origin.
func matchOriginPatterns(ps []originPattern, origin string) bool {
	for _, p := range ps {
		if p.match(origin) {
			return true
		}
	}
	return false
}

// originMatch is how the settings allow an origin, the weakest first.
type originMatch int

const (
	originNone      originMatch = iota // not allowed
	originAny                          // only "*" allows it
	originByPattern                    // a pattern of HTTP_CORS_ORIGIN_PATTERNS allows it
	originNamed                        // HTTP_CORS_ORIGINS lists it by name
)

// matchOrigin reports how the settings allow origin. The strongest answer
// wins, whatever the order of the lists: by name, then by pattern, then "*".
func (s *Server) matchOrigin(origin string) originMatch {
	if origin == "" {
		return originNone
	}
	any := false
	for _, o := range s.settings.corsOrigins {
		if o == "*" {
			any = true
			continue
		}
		if strings.EqualFold(o, origin) {
			return originNamed
		}
	}
	switch {
	case matchOriginPatterns(s.settings.corsPatterns, origin):
		return originByPattern
	case any:
		return originAny
	}
	return originNone
}

// withCORSPatterns allows browser calls from the origins that match the
// patterns (see parseOriginPattern).
func withCORSPatterns(patterns ...string) Option {
	return func(s *settings) {
		if len(patterns) > maxOriginPatterns {
			s.errs = append(s.errs, fmt.Errorf("dovela: HTTP_CORS_ORIGIN_PATTERNS must hold at most %d patterns", maxOriginPatterns))
			return
		}
		for _, entry := range patterns {
			p, err := parseOriginPattern(entry)
			if err != nil {
				s.errs = append(s.errs, err)
				continue
			}
			s.corsPatterns = append(s.corsPatterns, p)
		}
	}
}

// withCORSMaxAge sets how long browsers may reuse the answer to a preflight.
// 0 is the default, 10 minutes.
func withCORSMaxAge(d time.Duration) Option {
	return func(s *settings) {
		switch {
		case d == 0:
			s.corsMaxAge = defaultCORSMaxAge
		case d < minCORSMaxAge || d > maxCORSMaxAge:
			s.errs = append(s.errs, errors.New("dovela: HTTP_CORS_MAX_AGE must be from 1s to 24h"))
		default:
			s.corsMaxAge = strconv.FormatInt(int64(d/time.Second), 10)
		}
	}
}

// withCORSPrivateNetwork answers the preflights of Private Network Access
// for the origins that HTTP_CORS_ORIGINS lists by name.
func withCORSPrivateNetwork() Option {
	return func(s *settings) { s.corsPrivateNetwork = true }
}

// privateNetwork adds the answer to a Private Network Access preflight from
// origin, which handleCORS already allowed. The header lets a public page
// reach a service on a private network, so only an origin listed by name
// gets it: neither "*" nor a pattern is enough.
func (s *Server) privateNetwork(h http.Header, requested, origin string) {
	if !s.settings.corsPrivateNetwork {
		return
	}
	h.Add("Vary", "Access-Control-Request-Private-Network")
	if requested == "true" && s.matchOrigin(origin) == originNamed {
		h.Set("Access-Control-Allow-Private-Network", "true")
	}
}

// corsWarnings tells about entries of HTTP_CORS_ORIGINS that hold a "*" and
// are not "*" alone. They were accepted before patterns existed and match no
// origin, so they stay accepted.
func (s *Server) corsWarnings() {
	for _, o := range s.settings.corsOrigins {
		if o != "*" && strings.Contains(o, "*") {
			s.settings.logger.Warn("dovela: an entry of HTTP_CORS_ORIGINS holds a * and never matches an origin; use HTTP_CORS_ORIGIN_PATTERNS for the subdomains of a domain", "origin", o)
		}
	}
}
