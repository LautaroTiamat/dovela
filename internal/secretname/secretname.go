// Package secretname tells, from its name alone, whether a value is a
// secret: a field, a variable, a log key or a header such as "Password",
// "client_secret", "X-API-Key" or "X-Refresh-Token".
//
// It is the heuristic of the analyzer (rules DOV700 to DOV703), shared with
// the server, which uses it to find the header parameters that carry a
// caller's credential (see WithIdempotency).
package secretname

import (
	"strings"
	"unicode"
)

// secretWords are the names, as their words joined in lower case, that mark a
// value as a secret: "Password", "password_hash", "APIKey", "x-api-key",
// "client_secret". They are matched against the last words of a name, so
// "PasswordChangedAt" and "TokenType" are not secrets.
var secretWords = map[string]bool{
	"password": true, "passwd": true, "passphrase": true, "pwd": true,
	"passwordhash": true, "pwdhash": true,
	"secret": true, "apikey": true, "privatekey": true, "secretkey": true, "signingkey": true,
	"salt": true, "otp": true, "pin": true, "ssn": true, "cookie": true, "setcookie": true,
	"cardnumber": true, "cvv": true, "cvc": true,
}

// notSecretTokens are the words that, before "token", name a value that is
// not a credential: pagination cursors and anti-CSRF tokens.
var notSecretTokens = map[string]bool{
	"page": true, "next": true, "prev": true, "previous": true, "continuation": true,
	"cursor": true, "sync": true, "resume": true, "csrf": true,
}

// Is reports whether a Go identifier, JSON name, log key or header name
// names a secret.
func Is(name string) bool {
	words := Words(name)
	n := len(words)
	if n == 0 {
		return false
	}
	if words[n-1] == "token" {
		return n == 1 || !notSecretTokens[words[n-2]]
	}
	for k := 1; k <= 3 && k <= n; k++ {
		if secretWords[strings.Join(words[n-k:], "")] {
			return true
		}
	}
	return false
}

// Words splits an identifier or key into lower-case words: camelCase,
// acronyms (APIKey → api, key), snake_case, kebab-case and dotted names.
func Words(s string) []string {
	var words []string
	rs := []rune(s)
	start := -1
	flush := func(end int) {
		if start >= 0 && end > start {
			words = append(words, strings.ToLower(string(rs[start:end])))
		}
		start = -1
	}
	for i, r := range rs {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush(i)
			continue
		}
		if start < 0 {
			start = i
			continue
		}
		prev := rs[i-1]
		switch {
		case unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)):
			flush(i) // fooBar
			start = i
		case unicode.IsUpper(prev) && unicode.IsUpper(r) && i+1 < len(rs) && unicode.IsLower(rs[i+1]):
			flush(i) // APIKey: the K starts a word
			start = i
		}
	}
	flush(len(rs))
	return words
}
