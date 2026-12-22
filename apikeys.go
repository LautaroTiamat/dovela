package dovela

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/internal/lang"
)

// apiKeyEntry is a named API key (withNamedAPIKeys). Callers that present it are
// Principal{Scheme: "apikey", Subject: "apikey:" + Name}, which never
// reveals the key.
type apiKeyEntry struct {
	// Name identifies the key in logs, the audit log and per-caller rate
	// limits: lower-case letters, digits, '.', '_' and '-', at most 64
	// characters, unique.
	Name string
	// Key is the secret the caller sends, at least 24
	// characters. Keys with fewer than 8 distinct characters, or made of a
	// short pattern repeated, are refused.
	Key string
	// Scopes are what the key may do. A key with scopes must grant every
	// scope a route requires (//dovela:scope), as a bearer token must; the
	// handler sees them in Principal.Scopes. A key without scopes is a
	// trusted service credential, as the keys of withAPIKeys are: it is not
	// checked against scopes.
	Scopes []string
	// Expires is when the key stops working; the zero time means never. An
	// expired key is answered 401 like an unknown key.
	Expires time.Time
}

// withNamedAPIKeys sets named API keys, accepted by endpoints with apikey
// security next to the keys of withAPIKeys. Each has a name, optional scopes
// and an optional expiry. Keys are kept only as SHA-256 digests and compared
// in constant time; a key may not be repeated in either list.
func withNamedAPIKeys(keys ...apiKeyEntry) Option {
	return func(s *settings) {
		s.namedKeys = nil
		for _, p := range checkNamedKeys(keys) {
			s.errs = append(s.errs, fmt.Errorf("dovela: named API key %s", p.text(lang.English)))
		}
		for _, k := range keys {
			s.namedKeys = append(s.namedKeys, namedKey{
				name: k.Name, digest: sha256.Sum256([]byte(k.Key)), scopes: cloneScopes(k.Scopes), expires: k.Expires,
			})
		}
	}
}

// namedKey is an apiKeyEntry without its secret.
type namedKey struct {
	name    string
	digest  [sha256.Size]byte
	scopes  []string
	expires time.Time
}

func cloneScopes(scopes []string) []string {
	if len(scopes) == 0 {
		return nil
	}
	return append([]string(nil), scopes...)
}

// keyEntry is one accepted API key, from either list, as the server matches it.
type keyEntry struct {
	digest  [sha256.Size]byte
	subject string   // "apikey:N" or "apikey:<name>"
	name    string   // the name of a named key; empty for the keys of withAPIKeys
	scopes  []string // nil: not checked against scopes
	expires int64    // Unix seconds; 0: never
}

// keyring is a table of the keys the server accepts. A table is never
// changed once built: a reload (withAPIKeyFiles) builds another one and swaps
// it in, so a request sees either the old keys or the new ones, never a mix.
type keyring struct {
	keys     []keyEntry
	expiring bool // some key expires
}

// keyTable builds the keys the server accepts: those of withAPIKeys first,
// then the named ones.
func keyTable(apiKeys [][sha256.Size]byte, named []namedKey) *keyring {
	r := &keyring{}
	for i, d := range apiKeys {
		r.keys = append(r.keys, keyEntry{digest: d, subject: "apikey:" + strconv.Itoa(i+1)})
	}
	for _, k := range named {
		e := keyEntry{digest: k.digest, subject: "apikey:" + k.name, name: k.name, scopes: slices.Clip(k.scopes)}
		if !k.expires.IsZero() {
			e.expires, r.expiring = k.expires.Unix(), true
			if e.expires == 0 {
				e.expires = 1 // the zero value means never
			}
		}
		r.keys = append(r.keys, e)
	}
	return r
}

// matchKey returns the configured key equal to provided, or nil. Every key is
// compared, in constant time, whichever matches: the time taken does not tell
// which key matched, or whether one did. expired is the key provided matched
// when it has expired, for the logs only.
func (s *Server) matchKey(provided string) (match, expired *keyEntry) {
	if provided == "" {
		return nil, nil
	}
	if s.keyFiles != nil {
		s.keyFiles.poll(s)
	}
	ring := s.keyring.Load()
	d := sha256.Sum256([]byte(provided))
	var now int64
	if ring.expiring {
		now = time.Now().Unix()
	}
	idx, old := 0, 0
	for i := range ring.keys {
		k := &ring.keys[i]
		eq := subtle.ConstantTimeCompare(d[:], k.digest[:])
		live := 1
		if k.expires != 0 && now >= k.expires {
			live = 0 // expiry times are not secret: this branch depends on no key
		}
		idx = subtle.ConstantTimeSelect(eq&live, i+1, idx)
		old = subtle.ConstantTimeSelect(eq&(live^1), i+1, old)
	}
	if idx > 0 {
		return &ring.keys[idx-1], nil
	}
	if old > 0 {
		return nil, &ring.keys[old-1]
	}
	return nil, nil
}

// minKeyDistinct is the fewest distinct characters a named key may have.
const minKeyDistinct = 8

// weakKey reports whether a key is guessable whatever its length: fewer than
// minKeyDistinct distinct characters ("aaaa…", "passwordpassword…"), or a
// pattern of at most half its length repeated ("abc123abc123…").
func weakKey(k string) bool {
	var seen [256]bool
	distinct := 0
	for i := 0; i < len(k); i++ {
		if !seen[k[i]] {
			seen[k[i]] = true
			distinct++
		}
	}
	if distinct < minKeyDistinct {
		return true
	}
	for p := 1; p <= len(k)/2; p++ {
		periodic := true
		for i := p; i < len(k); i++ {
			if k[i] != k[i-p] {
				periodic = false
				break
			}
		}
		if periodic {
			return true
		}
	}
	return false
}

// validKeyName reports whether name may name an API key. A number may not: the
// keys of withAPIKeys are called by their position.
func validKeyName(name string) bool {
	if len(name) > 64 || strings.Trim(name, "0123456789") == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// validScope reports whether a scope can be granted: printable ASCII without
// spaces, quotes or backslashes, as in OAuth (RFC 6749 §3.3).
func validScope(sc string) bool {
	if sc == "" || len(sc) > 128 {
		return false
	}
	for i := 0; i < len(sc); i++ {
		c := sc[i]
		if c <= ' ' || c >= 0x7f || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// keyProblem is a problem with one named API key. It never holds the key.
type keyProblem struct {
	entry  int    // position of the key, from 1
	name   string // the name, when it is valid
	reason string // a key of keyMessages
	arg    string
}

func (p keyProblem) text(language string) string {
	m := keyMessages[lang.English]
	if t, ok := keyMessages[language]; ok {
		m = t
	}
	who := "#" + strconv.Itoa(p.entry)
	if p.name != "" {
		who += " (" + p.name + ")"
	}
	msg := m[p.reason]
	if strings.Contains(msg, "%") {
		msg = fmt.Sprintf(msg, p.arg)
	}
	return who + ": " + msg
}

var keyMessages = map[string]map[string]string{
	lang.English: {
		"format":  "must be name|scopes|expiry|key (scopes and expiry may be empty)",
		"name":    "the name must have 1 to 64 lower-case letters, digits, '.', '_' or '-', and not only digits",
		"dupName": "the name is used by another key",
		"short":   "the key is shorter than " + strconv.Itoa(minAPIKeyLength) + " characters",
		"weak":    "the key is too easy to guess (fewer than 8 distinct characters, or a repeated pattern)",
		"dupKey":  "the key is the same as another key",
		"scope":   "invalid scope %q",
		"date":    "the expiry %q is not a date (YYYY-MM-DD)",
	},
	lang.Spanish: {
		"format":  "debe ser nombre|scopes|vencimiento|clave (scopes y vencimiento pueden quedar vacíos)",
		"name":    "el nombre debe tener de 1 a 64 letras minúsculas, dígitos, '.', '_' o '-', y no solo dígitos",
		"dupName": "el nombre ya lo usa otra clave",
		"short":   "la clave tiene menos de " + strconv.Itoa(minAPIKeyLength) + " caracteres",
		"weak":    "la clave es demasiado fácil de adivinar (menos de 8 caracteres distintos, o un patrón repetido)",
		"dupKey":  "la clave es igual a otra clave",
		"scope":   "scope inválido %q",
		"date":    "el vencimiento %q no es una fecha (AAAA-MM-DD)",
	},
}

// checkNamedKeys applies the rules of named keys to keys. others are more
// keys (API_KEYS) that a named key may not repeat.
func checkNamedKeys(keys []apiKeyEntry, others ...string) []keyProblem {
	var out []keyProblem
	names := map[string]bool{}
	secrets := map[string]bool{}
	for _, o := range others {
		secrets[o] = true
	}
	for i, k := range keys {
		add := func(reason, arg string) {
			p := keyProblem{entry: i + 1, reason: reason, arg: arg}
			if validKeyName(k.Name) {
				p.name = k.Name
			}
			out = append(out, p)
		}
		switch {
		case !validKeyName(k.Name):
			add("name", "")
		case names[k.Name]:
			add("dupName", "")
		}
		names[k.Name] = true
		switch {
		case len(k.Key) < minAPIKeyLength:
			add("short", "")
		case weakKey(k.Key):
			add("weak", "")
		case secrets[k.Key]:
			add("dupKey", "")
		}
		secrets[k.Key] = true
		for _, sc := range k.Scopes {
			if !validScope(sc) {
				add("scope", truncateReason(sc))
			}
		}
	}
	return out
}

// parseNamedKeys reads API_KEYS_NAMED: entries name|scope1 scope2|YYYY-MM-DD|key,
// separated by commas or new lines (in API_KEYS_NAMED_FILE). The key comes
// last, so it may contain '|'. The expiry date ends at midnight UTC: the key
// works through that whole day.
func parseNamedKeys(entries []string) ([]apiKeyEntry, []keyProblem) {
	var keys []apiKeyEntry
	var problems []keyProblem
	for _, e := range entries {
		for line := range strings.SplitSeq(e, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			n := len(keys) + 1
			parts := strings.SplitN(line, "|", 4)
			if len(parts) != 4 {
				problems = append(problems, keyProblem{entry: n, reason: "format"})
				keys = append(keys, apiKeyEntry{}) // keeps the positions of the next entries
				continue
			}
			k := apiKeyEntry{Name: strings.TrimSpace(parts[0]), Scopes: cloneScopes(strings.Fields(parts[1])), Key: strings.TrimSpace(parts[3])}
			if d := strings.TrimSpace(parts[2]); d != "" {
				t, err := time.Parse(time.DateOnly, d)
				if err != nil {
					p := keyProblem{entry: n, reason: "date", arg: truncateReason(d)}
					if validKeyName(k.Name) {
						p.name = k.Name
					}
					problems = append(problems, p)
				} else {
					k.Expires = t.AddDate(0, 0, 1)
				}
			}
			keys = append(keys, k)
		}
	}
	return keys, problems
}

// withNamedKeySpecs is withNamedAPIKeys for the entries of API_KEYS_NAMED.
func withNamedKeySpecs(entries []string) Option {
	keys, problems := parseNamedKeys(entries)
	if len(problems) > 0 {
		return func(s *settings) {
			for _, p := range problems {
				s.errs = append(s.errs, fmt.Errorf("dovela: API_KEYS_NAMED entry %s", p.text(lang.English)))
			}
		}
	}
	return withNamedAPIKeys(keys...)
}

// keyWarnings logs, at startup, the named keys that expired or expire within
// two weeks, and the keys of withAPIKeys that are easy to guess (named keys
// refuse them; these only warn, to keep existing configurations working).
func (s *Server) keyWarnings() {
	keyWarnings(s.settings.logger, s.settings.weakKeys, s.settings.namedKeys)
}

// keyWarnings logs the warnings of a set of keys, at startup and after each
// reload (withAPIKeyFiles). It never logs a key. weakKeys are positions of
// keys of withAPIKeys, from 1.
func keyWarnings(log *slog.Logger, weakKeys []int, namedKeys []namedKey) {
	for _, n := range weakKeys {
		log.Warn("dovela: an API key is easy to guess (fewer than 8 distinct characters, or a repeated pattern); replace it with a random one", "key", "apikey:"+strconv.Itoa(n))
	}
	now := time.Now()
	for _, k := range namedKeys {
		switch {
		case k.expires.IsZero():
		case !now.Before(k.expires):
			log.Warn("dovela: an API key has expired and is refused; remove it", "key", "apikey:"+k.name, "expired", k.expires.UTC().Format(time.RFC3339))
		case k.expires.Sub(now) <= 14*24*time.Hour:
			log.Warn("dovela: an API key expires soon; rotate it", "key", "apikey:"+k.name, "expires", k.expires.UTC().Format(time.RFC3339))
		}
	}
}

// checkKeyLists refuses a named key equal to a key of withAPIKeys: the same
// secret would stand for two callers.
func checkKeyLists(st *settings) error {
	for _, k := range st.namedKeys {
		for _, d := range st.apiKeys {
			if d == k.digest {
				return fmt.Errorf("dovela: named API key %q is also in API_KEYS", k.name)
			}
		}
	}
	return nil
}
