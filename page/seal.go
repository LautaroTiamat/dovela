package page

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// Sealer encrypts cursors, so that clients can neither read nor change them.
// It is safe for concurrent use.
//
//	sealed, err := sealer.Seal("products.list", page.Next)
//	…
//	cursor, err := sealer.Open("products.list", in.Cursor) // before it is decoded
//
// A sealed cursor hides and protects its values. It says nothing about who
// may use it, and never expires: check what the caller may see as always.
type Sealer struct {
	keys *[][]byte // a pointer, so that printing a Sealer does not show them
}

// The format of a sealed cursor, in base64url without padding:
//
//	version (1) | salt (16) | AES-256-GCM of the cursor | tag (16)
//
// The key and the nonce of each cursor come from the key of the Sealer and
// the salt (HKDF-SHA256), so no key encrypts two cursors. The version and the
// purpose are authenticated and not encrypted; the purpose is not sent.
const (
	sealVersion   = 1
	sealSalt      = 16
	sealTag       = 16
	sealInfo      = "dovela/page cursor v1"
	minSealKey    = 32
	maxSealKeys   = 8
	maxPurpose    = 1024
	sealedMinimum = 1 + sealSalt + sealTag
)

// maxSealed is the length of the longest sealed cursor.
var maxSealed = base64.RawURLEncoding.EncodedLen(sealedMinimum + maxCursor)

// sealEncoding refuses the texts that differ from the one that Seal wrote
// only in bits that no byte uses.
var sealEncoding = base64.RawURLEncoding.Strict()

// NewSealer returns a Sealer with 1 to 8 keys of at least 32 bytes each. The
// first key seals and every key opens, so that a key can be replaced without
// breaking the cursors that clients hold: put the new one first, and remove
// the old one later. Use random keys, the same in every replica, and load
// them as secrets.
func NewSealer(keys ...[]byte) (*Sealer, error) {
	if len(keys) == 0 || len(keys) > maxSealKeys {
		return nil, fmt.Errorf("page: NewSealer needs 1 to %d keys, got %d", maxSealKeys, len(keys))
	}
	own := make([][]byte, len(keys))
	for i, k := range keys {
		if len(k) < minSealKey {
			return nil, fmt.Errorf("page: key %d of NewSealer has %d bytes, and needs at least %d", i+1, len(k), minSealKey)
		}
		own[i] = append([]byte(nil), k...)
	}
	return &Sealer{keys: &own}, nil
}

// Seal encrypts a cursor for a purpose of 1 to 1024 bytes, such as the ID of
// the endpoint ("products.list"): only Open with the same purpose reads it, so
// a cursor of one list cannot be presented to another one. Add the caller to
// the purpose if a cursor must not pass from one to another. An empty cursor
// stays empty. It fails for a cursor longer than 8 KiB.
func (s *Sealer) Seal(purpose, cursor string) (string, error) {
	if err := s.check(purpose); err != nil {
		return "", err
	}
	if cursor == "" {
		return "", nil
	}
	if len(cursor) > maxCursor {
		return "", fmt.Errorf("page: the cursor has %d bytes, more than the %d that can be sealed", len(cursor), maxCursor)
	}
	salt := make([]byte, sealSalt)
	_, _ = rand.Read(salt) // it never fails
	return seal((*s.keys)[0], salt, purpose, cursor)
}

func seal(key, salt []byte, purpose, cursor string) (string, error) {
	aead, nonce, err := sealCipher(key, salt)
	if err != nil {
		return "", fmt.Errorf("page: sealing a cursor: %w", err)
	}
	b := make([]byte, 0, sealedMinimum+len(cursor))
	b = append(append(b, sealVersion), salt...)
	b = aead.Seal(b, nonce, []byte(cursor), sealedWith(purpose))
	return sealEncoding.EncodeToString(b), nil
}

// Open returns the cursor that Seal encrypted for the same purpose. It returns
// ErrInvalidCursor for any other text: a changed cursor, one that was not
// sealed, or one sealed for another purpose or with a key that the Sealer
// does not have. An empty text is an empty cursor, the first page.
func (s *Sealer) Open(purpose, sealed string) (string, error) {
	if err := s.check(purpose); err != nil {
		return "", err
	}
	if sealed == "" {
		return "", nil
	}
	// The decoder skips line breaks, which Seal never writes.
	if len(sealed) > maxSealed || strings.ContainsAny(sealed, "\r\n") {
		return "", ErrInvalidCursor
	}
	b, err := sealEncoding.DecodeString(sealed)
	if err != nil || len(b) <= sealedMinimum || b[0] != sealVersion {
		return "", ErrInvalidCursor
	}
	salt, text, with := b[1:1+sealSalt], b[1+sealSalt:], sealedWith(purpose)
	for _, key := range *s.keys {
		aead, nonce, err := sealCipher(key, salt)
		if err != nil {
			return "", fmt.Errorf("page: opening a cursor: %w", err)
		}
		if cursor, err := aead.Open(nil, nonce, text, with); err == nil {
			return string(cursor), nil
		}
	}
	return "", ErrInvalidCursor
}

// check refuses the mistakes of the program, which are not the client's.
func (s *Sealer) check(purpose string) error {
	if s == nil || s.keys == nil {
		return errors.New("page: a Sealer comes from NewSealer")
	}
	if purpose == "" || len(purpose) > maxPurpose {
		return fmt.Errorf("page: the purpose of a sealed cursor must have 1 to %d bytes, and has %d", maxPurpose, len(purpose))
	}
	return nil
}

// sealCipher returns the cipher and the nonce of the cursor with that salt.
func sealCipher(key, salt []byte) (cipher.AEAD, []byte, error) {
	secret, err := hkdf.Key(sha256.New, key, salt, sealInfo, 32+12)
	if err != nil {
		return nil, nil, err
	}
	block, err := aes.NewCipher(secret[:32])
	if err != nil {
		return nil, nil, err
	}
	aead, err := cipher.NewGCM(block)
	return aead, secret[32:], err
}

// sealedWith is what is authenticated next to the cursor.
func sealedWith(purpose string) []byte { return append([]byte{sealVersion}, purpose...) }
