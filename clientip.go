package dovela

import (
	"errors"
	"net/http"
	"net/netip"
	"strings"
)

// The client address behind a trusted proxy (HTTP_TRUSTED_PROXIES) comes from
// one header, which HTTP_CLIENT_IP_HEADER chooses: X-Forwarded-For (the
// default, see forwardedClient), X-Real-IP or Forwarded (RFC 7239). The other
// two are ignored completely, so a proxy that sets one of them and passes the
// others on from the client cannot be fooled.

// The values of settings.clientIPHeader, in canonical form.
const (
	headerForwardedFor = "X-Forwarded-For"
	headerRealIP       = "X-Real-Ip"
	headerForwarded    = "Forwarded"
)

// maxForwardedElements is how many elements of Forwarded are examined, from
// the right. What a client wrote to the left of them is never read.
const maxForwardedElements = 64

// withClientIPHeader chooses the header of the trusted proxies that names the
// client: X-Forwarded-For (also ""), X-Real-IP or Forwarded, in any case.
func withClientIPHeader(name string) Option {
	return func(s *settings) {
		h, ok := clientIPHeaderName(name)
		if !ok {
			s.errs = append(s.errs, errors.New("dovela: HTTP_CLIENT_IP_HEADER must be X-Forwarded-For, X-Real-IP or Forwarded"))
			return
		}
		s.clientIPHeader = h
	}
}

// clientIPHeaderName returns the canonical form of a value of
// HTTP_CLIENT_IP_HEADER.
func clientIPHeaderName(name string) (string, bool) {
	switch name = strings.TrimSpace(name); {
	case name == "", strings.EqualFold(name, headerForwardedFor):
		return headerForwardedFor, true
	case strings.EqualFold(name, headerRealIP):
		return headerRealIP, true
	case strings.EqualFold(name, headerForwarded):
		return headerForwarded, true
	}
	return "", false
}

// proxyClient returns the client that the trusted proxy in front of r names
// in the configured header. ok is false when the header holds no address:
// the client is then the peer.
func (s *Server) proxyClient(r *http.Request) (client netip.Addr, ok bool) {
	switch s.settings.clientIPHeader {
	case headerRealIP:
		return realIPClient(r)
	case headerForwarded:
		return s.rfc7239Client(r)
	}
	return s.forwardedClient(r)
}

// realIPClient reads X-Real-IP: one header with one address, with or without
// a port. Anything else is no address: a proxy that sets the header sets it
// once.
func realIPClient(r *http.Request) (netip.Addr, bool) {
	vals := r.Header[headerRealIP]
	if len(vals) != 1 {
		return netip.Addr{}, false
	}
	a, ok := forwardedAddr(vals[0])
	if !ok || a.Zone() != "" {
		// A zone ("fe80::1%eth0") names an interface of the machine that
		// wrote it, and is free text: it says nothing here.
		return netip.Addr{}, false
	}
	return a, true
}

// rfc7239Client walks the elements of Forwarded from the right, as
// forwardedClient walks X-Forwarded-For: the first address that is not
// trusted is the client or, when all are trusted, the left-most. An element
// without an address (no "for", "unknown", an obfuscated name, or text that
// is not an element) ends the walk.
func (s *Server) rfc7239Client(r *http.Request) (client netip.Addr, ok bool) {
	elems := parseForwarded(r.Header[headerForwarded])
	for i := len(elems) - 1; i >= 0; i-- {
		a, valid := forwardedNode(elems[i].node)
		if !valid {
			break
		}
		if !s.trusted(a) {
			return a, true
		}
		client, ok = a, true
	}
	return client, ok
}

// forwardedElem is one element of a Forwarded header: its "for" and "proto"
// parameters, without their quotes. Both are empty for text that is not an
// element.
type forwardedElem struct {
	node  string
	proto string
}

// parseForwarded returns the last elements of the Forwarded header lines, at
// most maxForwardedElements of them, in the order they were written.
func parseForwarded(values []string) []forwardedElem {
	return lastForwarded(values, maxForwardedElements)
}

// lastForwarded returns the last n elements of the Forwarded header lines.
//
// The lines are read from the right, and each line from its end: what the
// trusted proxy appended is found without reading what the client sent
// before it, so no text of the client (an open quote, a very long list) can
// change or hide the elements of the proxies. A quote is honoured inside a
// line only.
func lastForwarded(values []string, n int) []forwardedElem {
	var out []forwardedElem
	for i := len(values) - 1; i >= 0 && len(out) < n; i-- {
		line := values[i]
		end := len(line)
		quoted := false
		for j := len(line) - 1; j >= -1 && len(out) < n; j-- {
			if j >= 0 {
				switch c := line[j]; {
				case c == '"' && !quoted:
					quoted = true
					continue
				case c == '"' && !escapedQuote(line, j):
					quoted = false
					continue
				case c != ',' || quoted:
					continue
				}
			}
			text := strings.Trim(line[j+1:end], " \t")
			end = j
			if text == "" {
				continue // an empty element of the list says nothing
			}
			if j < 0 && quoted {
				// A quote that never opens: not an element.
				out = append(out, forwardedElem{})
				continue
			}
			out = append(out, forwardedElement(text))
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// escapedQuote reports whether the quote at line[j], met while reading a
// quoted string backwards, is an escaped one: an odd number of backslashes
// precedes it.
func escapedQuote(line string, j int) bool {
	n := 0
	for k := j - 1; k >= 0 && line[k] == '\\'; k-- {
		n++
	}
	return n%2 == 1
}

// forwardedElement reads the parameters of one element: pairs name=value
// separated by ";", where a value is a token or a quoted string. Names are
// compared without case. An element that breaks the syntax, or names a
// parameter twice, is returned empty.
func forwardedElement(text string) forwardedElem {
	var e forwardedElem
	var seenFor, seenProto bool
	for text != "" {
		eq := strings.IndexByte(text, '=')
		if eq <= 0 {
			return forwardedElem{}
		}
		name := strings.TrimLeft(text[:eq], " \t")
		if !forwardedToken(name) {
			return forwardedElem{}
		}
		rest := text[eq+1:]
		var value string
		if strings.HasPrefix(rest, `"`) {
			end := -1
			for k := 1; k < len(rest); k++ {
				if rest[k] == '\\' {
					k++
					continue
				}
				if rest[k] == '"' {
					end = k
					break
				}
			}
			if end < 0 {
				return forwardedElem{}
			}
			value, rest = rest[1:end], rest[end+1:]
			if strings.IndexByte(value, '\\') >= 0 {
				// No address and no scheme needs an escape.
				value = ""
			}
		} else {
			end := strings.IndexByte(rest, ';')
			if end < 0 {
				end = len(rest)
			}
			value, rest = rest[:end], rest[end:]
			value = strings.TrimRight(value, " \t")
			if value != "" && !forwardedToken(value) {
				// Not a token: accept only the unquoted form of an address
				// with a port or in brackets, which some proxies write.
				if _, ok := forwardedNode(value); !ok {
					return forwardedElem{}
				}
			}
		}
		rest = strings.TrimLeft(rest, " \t")
		if rest != "" {
			if rest[0] != ';' {
				return forwardedElem{}
			}
			rest = rest[1:]
		}
		switch {
		case strings.EqualFold(name, "for"):
			if seenFor {
				return forwardedElem{}
			}
			seenFor, e.node = true, value
		case strings.EqualFold(name, "proto"):
			if seenProto {
				return forwardedElem{}
			}
			seenProto, e.proto = true, value
		}
		text = rest
	}
	return e
}

// forwardedToken reports whether s is a token of RFC 9110.
func forwardedToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		if strings.IndexByte("!#$%&'*+-.^_`|~", c) < 0 {
			return false
		}
	}
	return true
}

// forwardedNode parses the node of a "for" parameter: an IPv4 address, or an
// IPv6 address in brackets, either with a port (a number, or an obfuscated
// one such as "_p1"). An IPv6 address without brackets, which the RFC does
// not allow and some proxies write, is read when it has no port. "unknown"
// and obfuscated names ("_hidden") are no address.
func forwardedNode(node string) (netip.Addr, bool) {
	host, port := node, ""
	if strings.HasPrefix(node, "[") {
		end := strings.IndexByte(node, ']')
		if end < 0 {
			return netip.Addr{}, false
		}
		host, port = node[1:end], node[end+1:]
		if port != "" {
			if port[0] != ':' {
				return netip.Addr{}, false
			}
			port = port[1:]
			if port == "" {
				return netip.Addr{}, false
			}
		}
		if strings.IndexByte(host, ':') < 0 {
			return netip.Addr{}, false // brackets are for IPv6
		}
	} else if i := strings.IndexByte(node, ':'); i >= 0 {
		if strings.Count(node, ":") == 1 {
			host, port = node[:i], node[i+1:]
			if port == "" {
				return netip.Addr{}, false
			}
		}
	}
	if port != "" && !forwardedPort(port) {
		return netip.Addr{}, false
	}
	a, err := netip.ParseAddr(host)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, false
	}
	return a, true
}

// forwardedPort reports whether s is a node port: 1 to 5 digits, or an
// obfuscated port ("_" and letters, digits, ".", "_" or "-").
func forwardedPort(s string) bool {
	if s[0] != '_' {
		return digits(s)
	}
	if len(s) < 2 {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// forwardedHTTPS reports whether the trusted proxy in front of r says that
// the client used HTTPS: in X-Forwarded-Proto or, when the client address
// comes from Forwarded, in the "proto" of its last element. A call made with
// Server.Invoke has no scheme, whatever its headers say.
func (s *Server) forwardedHTTPS(r *http.Request) bool {
	if s.settings.clientIPHeader != headerForwarded {
		return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	}
	if invocationOf(r.Context()) != nil {
		return false
	}
	last := lastForwarded(r.Header[headerForwarded], 1)
	return len(last) == 1 && strings.EqualFold(last[0].proto, "https")
}

// forwardingSent names the forwarding header that a peer sent: the
// configured one or X-Forwarded-For, which a proxy in front most likely
// sends. It returns "" without either.
func (s *Server) forwardingSent(h http.Header) string {
	if c := s.settings.clientIPHeader; c != headerForwardedFor {
		if _, ok := h[c]; ok {
			return clientIPHeaderLabel(c)
		}
	}
	if _, ok := h[headerForwardedFor]; ok {
		return headerForwardedFor
	}
	return ""
}

// clientIPHeaderLabel is the name of a client address header as the docs
// write it.
func clientIPHeaderLabel(canonical string) string {
	if canonical == headerRealIP {
		return "X-Real-IP"
	}
	return canonical
}

// forwardingRule ends the warning of noteUntrustedForwarding: what the proxy
// must do with the configured header before it is trusted.
func (s *Server) forwardingRule() string {
	switch s.settings.clientIPHeader {
	case headerRealIP:
		return "overwrites X-Real-IP (HTTP_CLIENT_IP_HEADER)"
	case headerForwarded:
		return "overwrites or appends Forwarded (HTTP_CLIENT_IP_HEADER)"
	}
	return "overwrites or appends X-Forwarded-For"
}

// invocableHeader reports whether Server.Invoke passes the header k of a
// call on to the operation. Of the three headers that can name the client,
// only the configured one passes; as over HTTP, it counts only when the call
// comes from a trusted proxy. The others follow the rules of the function of
// the same name.
func (s *Server) invocableHeader(k string) bool {
	switch c := http.CanonicalHeaderKey(k); c {
	case headerForwardedFor, headerRealIP, headerForwarded:
		return c == s.settings.clientIPHeader
	}
	return invocableHeader(k)
}
