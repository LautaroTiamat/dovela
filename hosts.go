package dovela

import (
	"fmt"
	"net/netip"
	"strings"
)

// withAllowedHosts limits the Host header the server answers to: requests for
// any other host get 421 misdirected_request. Each entry is a host name
// ("api.example.com"), an IP address ("10.0.0.7", "[2001:db8::1]"), either
// with a port ("api.example.com:8443"), or "*." and a domain for its
// subdomains ("*.example.com" matches a.example.com and a.b.example.com, not
// example.com). Without a port, an entry matches the host on any port; with
// 80 or 443, also a Host without a port, as clients send it.
// Comparisons ignore case and a trailing dot.
//
// It protects against DNS rebinding, where a hostile web page makes a browser
// send requests to a service on the reader's network under the attacker's
// host name, and keeps requests meant for another virtual host out. The health
// checks (/healthz, /readyz) answer any host: probes use pod IPs. Calls made
// with Server.Invoke have no host and are not checked.
func withAllowedHosts(hosts ...string) Option {
	return func(s *settings) {
		for _, h := range hosts {
			r, err := parseHostRule(h)
			if err != nil {
				s.errs = append(s.errs, err)
				continue
			}
			s.allowedHosts = append(s.allowedHosts, r)
		}
	}
}

// hostRule is one entry of withAllowedHosts.
type hostRule struct {
	host string // lower case, without a trailing dot; for a wildcard, ".example.com"
	port string // empty: any port
	wild bool
}

func parseHostRule(entry string) (hostRule, error) {
	raw := strings.TrimSpace(entry)
	bad := func(why string) (hostRule, error) {
		return hostRule{}, fmt.Errorf("dovela: allowed host %q: %s", raw, why)
	}
	host, port, ok := splitHost(strings.ToLower(raw))
	if !ok {
		return bad("not a host name, an IP address or host:port")
	}
	if port != "" && !digits(port) {
		return bad("the port is not a number")
	}
	r := hostRule{port: port}
	if rest, found := strings.CutPrefix(host, "*."); found {
		r.wild, host = true, rest
	}
	host = strings.TrimSuffix(host, ".")
	if a, err := netip.ParseAddr(host); err == nil {
		if r.wild {
			return bad("a wildcard needs a domain, not an IP address")
		}
		r.host = a.String()
		return r, nil
	}
	if !hostName(host) {
		return bad("not a host name, an IP address or host:port")
	}
	if r.wild {
		if !strings.Contains(host, ".") {
			return bad("a wildcard needs a domain with a dot (*.example.com)")
		}
		host = "." + host
	}
	r.host = host
	return r, nil
}

// splitHost splits "host", "host:port", "[v6]" and "[v6]:port". A bare IPv6
// address ("::1") is a host without a port.
func splitHost(hp string) (host, port string, ok bool) {
	if strings.HasPrefix(hp, "[") {
		end := strings.IndexByte(hp, ']')
		if end < 0 {
			return "", "", false
		}
		host, rest := hp[1:end], hp[end+1:]
		if rest == "" {
			return host, "", host != ""
		}
		if rest[0] != ':' || len(rest) == 1 {
			return "", "", false
		}
		return host, rest[1:], host != ""
	}
	switch strings.Count(hp, ":") {
	case 0:
		return hp, "", hp != ""
	case 1:
		i := strings.IndexByte(hp, ':')
		return hp[:i], hp[i+1:], i > 0 && i < len(hp)-1
	}
	return hp, "", true // a bare IPv6 address, or nonsense that matches nothing
}

func digits(s string) bool {
	if s == "" || len(s) > 5 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// hostName reports whether h is a DNS name: labels of letters, digits, '-'
// and '_', separated by dots.
func hostName(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for label := range strings.SplitSeq(h, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}

// hostAllowed reports whether the Host of a request matches an entry of
// withAllowedHosts. It does not allocate for host names.
func (s *Server) hostAllowed(requestHost string) bool {
	host, port, ok := splitHost(requestHost)
	if !ok {
		return false
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return false
	}
	if strings.IndexByte(host, ':') >= 0 {
		// An IPv6 literal: compare it in canonical form.
		a, err := netip.ParseAddr(host)
		if err != nil {
			return false
		}
		host = a.String()
	}
	for _, r := range s.settings.allowedHosts {
		// Clients leave out the port of their scheme.
		if r.port != "" && r.port != port && !(port == "" && (r.port == "443" || r.port == "80")) {
			continue
		}
		if r.wild {
			if len(host) > len(r.host) && strings.EqualFold(host[len(host)-len(r.host):], r.host) {
				return true
			}
			continue
		}
		if strings.EqualFold(host, r.host) {
			return true
		}
	}
	return false
}
