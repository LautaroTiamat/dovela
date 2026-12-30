package sim

import (
	"slices"
	"sort"
	"strings"

	"github.com/LautaroTiamat/dovela/internal/model"
	"github.com/LautaroTiamat/dovela/trace"
)

// Limits of the cookie fields of a request.
const (
	MaxCookies      = 32      // entries of Request.Cookies
	MaxCookieValue  = 4096    // bytes of one value
	MaxCookieHeader = 8 << 10 // bytes of the Cookie header they make
	// minMaskedCookie is the shortest cookie value that is hidden wherever a
	// response header repeats it. Hiding a shorter one everywhere would
	// damage text that only happens to contain it, so a shorter value is
	// hidden only in a Set-Cookie of its own cookie (maskSetCookies).
	minMaskedCookie = 8
)

// cookieHeader returns the Cookie header of a request with the cookie fields
// cookies: "name=value" pairs in name order, joined with "; ". It is empty
// when no field has a value (an empty value means that the cookie is not
// sent).
//
// The header is built only from names that ep declares as cookie parameters
// and from values that are cookie-octets (RFC 6265 section 4.1.1), so a field
// can add neither another cookie nor another header. Anything else is refused
// with an *InputError; nothing is cut or encoded again.
func cookieHeader(ep *model.Endpoint, cookies map[string]string) (string, error) {
	if len(cookies) == 0 {
		return "", nil
	}
	if len(cookies) > MaxCookies {
		return "", &InputError{Reason: ReasonCookieSize}
	}
	names := make([]string, 0, len(cookies))
	for name, value := range cookies {
		if !declaredCookie(ep, name) || !cookieToken(name) {
			return "", &InputError{Reason: ReasonCookieName}
		}
		if len(value) > MaxCookieValue {
			return "", &InputError{Reason: ReasonCookieSize}
		}
		if !cookieOctets(value) {
			return "", &InputError{Reason: ReasonCookieValue}
		}
		if value != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var b strings.Builder
	for i, name := range names {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(name)
		b.WriteByte('=')
		b.WriteString(cookies[name])
	}
	if b.Len() > MaxCookieHeader {
		return "", &InputError{Reason: ReasonCookieSize}
	}
	return b.String(), nil
}

// declaredCookie reports whether ep has a cookie parameter called name.
// Cookie names are case-sensitive.
func declaredCookie(ep *model.Endpoint, name string) bool {
	for _, p := range ep.Params {
		if p.In == "cookie" && p.Name == name {
			return true
		}
	}
	return false
}

// cookieToken reports whether name is a token (RFC 9110 section 5.6.2), as
// a cookie name must be: it holds no "=", ";", space or control character.
func cookieToken(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0) {
			return false
		}
	}
	return true
}

// cookieOctets reports whether value holds only cookie-octets: printable
// ASCII without space, double quote, comma, semicolon or backslash.
func cookieOctets(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c < 0x21 || c > 0x7e || c == '"' || c == ',' || c == ';' || c == '\\' {
			return false
		}
	}
	return true
}

// maskSetCookies hides the value of each Set-Cookie line that sets a cookie
// of the request to the value that the request carried, whatever its length:
// "sid=1234; Path=/" becomes "sid=••••••; Path=/". The other lines are
// returned as they are.
func maskSetCookies(lines []string, cookies map[string]string) []string {
	var out []string
	for i, line := range lines {
		pair, rest, _ := strings.Cut(line, ";")
		name, value, ok := strings.Cut(pair, "=")
		sent := cookies[strings.TrimSpace(name)]
		value = strings.TrimSpace(value)
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		if !ok || sent == "" || value != sent {
			continue
		}
		if out == nil {
			out = slices.Clone(lines)
		}
		out[i] = strings.TrimSpace(name) + "=" + trace.Redacted
		if len(pair) < len(line) {
			out[i] += ";" + rest
		}
	}
	if out == nil {
		return lines
	}
	return out
}

// maskCookies hides, in the headers of a result, the cookie values of 8
// bytes or more that the request carried and the response repeats (a
// Set-Cookie that renews the same session, for example): like a key, a
// cookie value is not shown back.
func maskCookies(headers map[string]string, cookies map[string]string) {
	values := make([]string, 0, len(cookies))
	for _, value := range cookies {
		if len(value) >= minMaskedCookie {
			values = append(values, value)
		}
	}
	// The longest first: a value may hold another one.
	sort.Slice(values, func(i, j int) bool {
		return len(values[i]) > len(values[j]) || len(values[i]) == len(values[j]) && values[i] < values[j]
	})
	for _, value := range values {
		for k, v := range headers {
			if strings.Contains(v, value) {
				headers[k] = strings.ReplaceAll(v, value, trace.Redacted)
			}
		}
	}
}
