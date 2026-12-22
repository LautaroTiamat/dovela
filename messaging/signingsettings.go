package messaging

import (
	"errors"
	"fmt"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// SigningSettings configure the signing of messages. They are read from the
// environment (see package dovela/env) with the rest of the configuration;
// signing is off while MESSAGING_SIGNING_KEYS is empty. Give producers and
// consumers the same keys, and roll signing out in three steps:
//
//  1. consumers get the keys and MESSAGING_ALLOW_UNSIGNED=true: they verify
//     signed messages and still accept unsigned ones;
//  2. producers get the keys (NewSignedOutbox) and sign what they store;
//  3. once the unsigned messages are consumed, consumers drop
//     MESSAGING_ALLOW_UNSIGNED, and reject every unsigned message.
//
// To rotate a key, add the new one at the end of every service's list,
// then move it first (it signs from then on), then remove the old one once
// its messages are older than MaxAge.
type SigningSettings struct {
	// Keys are the signing keys, each "id:secret" with the secret in base64
	// (at least 32 bytes once decoded), separated by commas. The first signs;
	// all verify.
	Keys []string `env:"MESSAGING_SIGNING_KEYS" secret:"true"`
	// MaxAge is how old a signature a consumer accepts, from when the
	// message was stored in the outbox; 0 means DefaultSignatureMaxAge. Keep
	// it above the longest the broker may be down plus how far consumers may
	// fall behind: older messages go to the dead letters. Within it, the
	// inbox absorbs a replayed message (its signed ID was processed).
	MaxAge time.Duration `env:"MESSAGING_SIGNATURE_MAX_AGE" default:"168h" min:"1m"`
	// AllowUnsigned lets consumers accept unsigned messages while signing is
	// rolled out. Messages with an invalid signature are rejected anyway.
	AllowUnsigned bool `env:"MESSAGING_ALLOW_UNSIGNED"`
}

// Enabled reports whether signing is configured.
func (s SigningSettings) Enabled() bool { return len(s.Keys) > 0 }

// SigningKeys parses Keys.
func (s SigningSettings) SigningKeys() ([]SigningKey, error) {
	keys := make([]SigningKey, 0, len(s.Keys))
	for _, spec := range s.Keys {
		k, err := ParseSigningKey(spec)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// Signer returns the signer of Keys, or nil when signing is off.
func (s SigningSettings) Signer() (*Signer, error) {
	if !s.Enabled() {
		return nil, nil
	}
	keys, err := s.SigningKeys()
	if err != nil {
		return nil, err
	}
	return NewSigner(keys...)
}

// Check reports settings that cannot work. dovela.Run calls it. Messages
// name the position of a bad key, never its secret.
func (s SigningSettings) Check(st dovela.Settings) error {
	es := st.Language == "es"
	msg := func(en, sp string, args ...any) error {
		if es {
			return fmt.Errorf(sp, args...)
		}
		return fmt.Errorf(en, args...)
	}
	var errs []error
	seen := map[string]bool{}
	for i, spec := range s.Keys {
		k, err := ParseSigningKey(spec)
		switch {
		case err != nil:
			errs = append(errs, msg("MESSAGING_SIGNING_KEYS: key %d must be id:base64-secret, with an ID of 1 to 64 letters, digits, '.', '_' or '-' and a secret of at least %d bytes",
				"MESSAGING_SIGNING_KEYS: la clave %d debe ser id:secreto-en-base64, con un ID de 1 a 64 letras, dígitos, '.', '_' o '-' y un secreto de al menos %d bytes", i+1, MinSigningSecret))
		case seen[k.ID]:
			errs = append(errs, msg("MESSAGING_SIGNING_KEYS: the key ID %s appears twice", "MESSAGING_SIGNING_KEYS: el ID de clave %s aparece dos veces", k.ID))
		default:
			seen[k.ID] = true
		}
	}
	if s.MaxAge < 0 {
		errs = append(errs, msg("MESSAGING_SIGNATURE_MAX_AGE may not be negative", "MESSAGING_SIGNATURE_MAX_AGE no puede ser negativo"))
	}
	return errors.Join(errs...)
}

// maxAge is the age limit of the settings.
func (s SigningSettings) maxAge() time.Duration {
	if s.MaxAge <= 0 {
		return DefaultSignatureMaxAge
	}
	return s.MaxAge
}
