package messaging

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// SigningHeader is the message header that carries the signature of a
// signed message:
//
//	v1;kid=<key ID>;t=<Unix milliseconds>;sig=<HMAC-SHA256, unpadded base64url>
//
// The HMAC covers, length-prefixed so no two messages encode alike, the key
// ID, the time of signing, the message ID, topic, key and payload, and every
// other header (the ones a consumer turns into parameters and tracing
// headers). Message.Time is not covered: the signing time is.
const SigningHeader = "Dovela-Signature"

// DefaultSignatureMaxAge is how old a signature a Consumer accepts unless
// WithSignatureMaxAge or SigningSettings say otherwise.
const DefaultSignatureMaxAge = 7 * 24 * time.Hour

// MinSigningSecret is the shortest secret a SigningKey may have, in bytes.
const MinSigningSecret = 32

const (
	// maxSignatureHeader bounds the work spent on the signature header of a
	// message, which anyone who can write to the broker controls.
	maxSignatureHeader = 256
	// clockSkew is how far in the future a signature may be, for producers
	// whose clock runs ahead.
	clockSkew = 5 * time.Minute
	// signingDomain separates these MACs from any other use of the keys.
	signingDomain = "dovela-message-signature-v1"
)

var (
	// ErrUnsigned is the error of Signer.Verify for a message without a
	// signature.
	ErrUnsigned = errors.New("messaging: the message is not signed")
	// ErrInvalidSignature is the error (wrapped) of Signer.Verify for a
	// message whose signature is malformed, made with an unknown key, does
	// not match the message, or is too old.
	ErrInvalidSignature = errors.New("messaging: the message signature is not valid")
)

// SigningKey is a secret shared by the producers and the consumers of
// messages, to sign and verify them.
type SigningKey struct {
	// ID names the key in each signature, so consumers know which key to
	// verify with: 1 to 64 letters, digits, '.', '_' or '-' ("2026-12").
	ID string
	// Secret is the key itself: at least MinSigningSecret random bytes.
	Secret []byte
}

// Signer signs messages with HMAC-SHA256 and verifies them. It holds one or
// more keys: the first signs, and every one verifies, so keys rotate without
// downtime. Use it through NewSignedOutbox and the consumer options
// WithSigningKeys or WithSigning, or directly with messages published
// without an outbox. It is safe for concurrent use.
type Signer struct {
	signID     string
	signSecret []byte
	byID       map[string][]byte
	now        func() time.Time
}

// NewSigner returns a signer with keys; keys[0] signs.
func NewSigner(keys ...SigningKey) (*Signer, error) {
	if len(keys) == 0 {
		return nil, errors.New("messaging: a signer needs at least one key")
	}
	s := &Signer{byID: make(map[string][]byte, len(keys)), now: time.Now}
	for i, k := range keys {
		if !validKeyID(k.ID) {
			return nil, fmt.Errorf("messaging: signing key %d: the ID must have 1 to 64 letters, digits, '.', '_' or '-'", i+1)
		}
		if len(k.Secret) < MinSigningSecret {
			return nil, fmt.Errorf("messaging: signing key %s: the secret must have at least %d bytes", k.ID, MinSigningSecret)
		}
		if _, dup := s.byID[k.ID]; dup {
			return nil, fmt.Errorf("messaging: signing key %s appears twice", k.ID)
		}
		s.byID[k.ID] = bytes.Clone(k.Secret)
	}
	s.signID, s.signSecret = keys[0].ID, s.byID[keys[0].ID]
	return s, nil
}

// Sign returns m signed with the first key, in the SigningHeader header
// (replacing any signature it had). It sets the ID and Time of a message
// that lacks them, as they must not change after signing. It never changes
// the caller's header map. Header names and values must be valid UTF-8:
// brokers and stores keep headers as JSON, which would alter them.
func (s *Signer) Sign(m Message) (Message, error) {
	if m.ID == "" {
		m.ID = NewID()
	}
	if m.Time.IsZero() {
		m.Time = s.now().UTC()
	}
	h := make(map[string]string, len(m.Headers)+1)
	for k, v := range m.Headers {
		if strings.EqualFold(k, SigningHeader) {
			continue
		}
		if !utf8.ValidString(k) || !utf8.ValidString(v) {
			return Message{}, fmt.Errorf("messaging: sign %s: header %q is not valid UTF-8", m.Topic, k)
		}
		h[k] = v
	}
	t := s.now().UnixMilli()
	sum := digest(s.signSecret, s.signID, t, m, h, "")
	h[SigningHeader] = "v1;kid=" + s.signID + ";t=" + strconv.FormatInt(t, 10) + ";sig=" + base64.RawURLEncoding.EncodeToString(sum)
	m.Headers = h
	return m, nil
}

// Verify checks the signature of m with the key it names. It returns
// ErrUnsigned for a message without a signature and an error wrapping
// ErrInvalidSignature for a malformed, unknown-key, mismatching or expired
// one. With maxAge > 0 a signature older than maxAge, or more than five
// minutes in the future, is expired; maxAge <= 0 skips the age check.
// Errors never contain the payload or a secret.
func (s *Signer) Verify(m Message, maxAge time.Duration) error {
	name, raw, n := "", "", 0
	for k, v := range m.Headers {
		if strings.EqualFold(k, SigningHeader) {
			name, raw = k, v
			n++
		}
	}
	switch {
	case n == 0:
		return ErrUnsigned
	case n > 1:
		return fmt.Errorf("%w: more than one signature header", ErrInvalidSignature)
	}
	sig, err := parseSignature(raw)
	if err != nil {
		return err
	}
	secret, ok := s.byID[sig.kid]
	if !ok {
		return fmt.Errorf("%w: unknown key ID", ErrInvalidSignature)
	}
	if !hmac.Equal(digest(secret, sig.kid, sig.t, m, m.Headers, name), sig.mac) {
		return fmt.Errorf("%w: the signature does not match the message", ErrInvalidSignature)
	}
	if maxAge > 0 {
		age := s.now().Sub(time.UnixMilli(sig.t))
		if age > maxAge {
			return fmt.Errorf("%w: signed %s ago, more than the %s allowed", ErrInvalidSignature, age.Round(time.Second), maxAge)
		}
		if age < -clockSkew {
			return fmt.Errorf("%w: signed %s in the future", ErrInvalidSignature, (-age).Round(time.Second))
		}
	}
	return nil
}

// signature is a parsed SigningHeader.
type signature struct {
	kid string
	t   int64
	mac []byte
}

// parseSignature parses a SigningHeader value strictly: one spelling per
// signature, nothing ignored.
func parseSignature(v string) (signature, error) {
	bad := func(what string) error { return fmt.Errorf("%w: malformed %s", ErrInvalidSignature, what) }
	if len(v) > maxSignatureHeader {
		return signature{}, bad("header")
	}
	parts := strings.Split(v, ";")
	if len(parts) != 4 || parts[0] != "v1" {
		return signature{}, bad("header")
	}
	kid, ok := strings.CutPrefix(parts[1], "kid=")
	if !ok || !validKeyID(kid) {
		return signature{}, bad("key ID")
	}
	ts, ok := strings.CutPrefix(parts[2], "t=")
	if !ok || ts == "" || len(ts) > 15 || (ts[0] == '0' && len(ts) > 1) || strings.Trim(ts, "0123456789") != "" {
		return signature{}, bad("timestamp")
	}
	t, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return signature{}, bad("timestamp")
	}
	enc, ok := strings.CutPrefix(parts[3], "sig=")
	if !ok {
		return signature{}, bad("signature")
	}
	mac, err := base64.RawURLEncoding.Strict().DecodeString(enc)
	if err != nil || len(mac) != sha256.Size {
		return signature{}, bad("signature")
	}
	return signature{kid: kid, t: t, mac: mac}, nil
}

// digest is the HMAC of a message: every field length-prefixed, the headers
// sorted by name, skipping the header named skip (the signature itself).
func digest(secret []byte, kid string, t int64, m Message, headers map[string]string, skip string) []byte {
	mac := hmac.New(sha256.New, secret)
	field(mac, []byte(signingDomain))
	field(mac, []byte(kid))
	number(mac, uint64(t))
	field(mac, []byte(m.ID))
	field(mac, []byte(m.Topic))
	field(mac, []byte(m.Key))
	field(mac, m.Payload)
	names := make([]string, 0, len(headers))
	for k := range headers {
		if k != skip || skip == "" {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	number(mac, uint64(len(names)))
	for _, k := range names {
		field(mac, []byte(k))
		field(mac, []byte(headers[k]))
	}
	return mac.Sum(nil)
}

func number(h hash.Hash, n uint64) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], n)
	h.Write(b[:])
}

func field(h hash.Hash, b []byte) {
	number(h, uint64(len(b)))
	h.Write(b)
}

func validKeyID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// ParseSigningKey parses a key written "id:secret", with the secret in
// base64 (standard or URL alphabet, padded or not), as in
// MESSAGING_SIGNING_KEYS. Errors never repeat the secret.
func ParseSigningKey(spec string) (SigningKey, error) {
	id, enc, ok := strings.Cut(strings.TrimSpace(spec), ":")
	if !ok || !validKeyID(id) {
		return SigningKey{}, errors.New("messaging: a signing key is written id:base64-secret, with an ID of 1 to 64 letters, digits, '.', '_' or '-'")
	}
	secret, err := decodeSecret(enc)
	if err != nil {
		return SigningKey{}, fmt.Errorf("messaging: signing key %s: the secret is not base64", id)
	}
	if len(secret) < MinSigningSecret {
		return SigningKey{}, fmt.Errorf("messaging: signing key %s: the secret must have at least %d bytes", id, MinSigningSecret)
	}
	return SigningKey{ID: id, Secret: secret}, nil
}

func decodeSecret(s string) ([]byte, error) {
	var err error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		var b []byte
		if b, err = enc.Strict().DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, err
}
