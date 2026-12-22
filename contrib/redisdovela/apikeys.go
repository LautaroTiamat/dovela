package redisdovela

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/LautaroTiamat/dovela"
)

// maxRevokedAPIKeys bounds the names in the set of revoked API keys: past
// it, Revoked fails and the service keeps the last list it fetched.
const maxRevokedAPIKeys = 10000

// APIKeyRevocations is a dovela.APIKeyRevocations backed by Redis or Valkey:
// the names of the revoked named API keys (API_KEYS_NAMED) are the
// members of the set <prefix>revoked, which every replica reads. Setup uses
// it when REDIS_APIKEY_REVOCATION is true. Revoke a key from any machine
// that reaches the server:
//
//	redis-cli SADD dovela:apikeys:revoked billing
//
// or with Revoke, and undo it with SREM or Restore. Each replica applies the
// change within REDIS_APIKEY_REFRESH. Only named keys can be revoked.
type APIKeyRevocations struct {
	c       redis.Scripter
	key     string
	timeout time.Duration
}

var _ dovela.APIKeyRevocations = (*APIKeyRevocations)(nil)

// NewAPIKeyRevocations returns the revocations kept in c under prefix (the
// set is <prefix>revoked), giving each operation at most timeout (0: no
// bound beyond the context's).
func NewAPIKeyRevocations(c redis.Scripter, prefix string, timeout time.Duration) *APIKeyRevocations {
	return &APIKeyRevocations{c: c, key: prefix + "revoked", timeout: timeout}
}

var (
	// revokedList returns the members of KEYS[1], or an error when it holds
	// more than ARGV[1]: the size is checked first, so a huge set is never
	// sent.
	revokedList = redis.NewScript(`
if redis.call('SCARD', KEYS[1]) > tonumber(ARGV[1]) then
  return redis.error_reply('too many revoked API keys')
end
return redis.call('SMEMBERS', KEYS[1])
`)
	revokedAdd    = redis.NewScript(`return redis.call('SADD', KEYS[1], ARGV[1])`)
	revokedRemove = redis.NewScript(`return redis.call('SREM', KEYS[1], ARGV[1])`)
)

func (r *APIKeyRevocations) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if r.timeout > 0 {
		return context.WithTimeout(ctx, r.timeout)
	}
	return ctx, func() {}
}

// Revoked implements dovela.APIKeyRevocations. It fails when the set holds
// more than 10,000 names.
func (r *APIKeyRevocations) Revoked(ctx context.Context) ([]string, error) {
	ctx, cancel := r.bound(ctx)
	defer cancel()
	names, err := revokedList.Run(ctx, r.c, []string{r.key}, maxRevokedAPIKeys).StringSlice()
	if err != nil {
		return nil, fmt.Errorf("redisdovela: reading the revoked API keys: %w", err)
	}
	return names, nil
}

// Revoke adds the named API key name to the revoked keys. Every replica
// refuses it within its refresh interval.
func (r *APIKeyRevocations) Revoke(ctx context.Context, name string) error {
	return r.change(ctx, revokedAdd, name)
}

// Restore removes name from the revoked keys: the key works again within
// the refresh interval of each replica, unless it expired.
func (r *APIKeyRevocations) Restore(ctx context.Context, name string) error {
	return r.change(ctx, revokedRemove, name)
}

func (r *APIKeyRevocations) change(ctx context.Context, script *redis.Script, name string) error {
	if !validKeyName(name) {
		return errors.New("redisdovela: an API key name has 1 to 64 lower-case letters, digits, '.', '_' or '-'")
	}
	ctx, cancel := r.bound(ctx)
	defer cancel()
	return script.Run(ctx, r.c, []string{r.key}, name).Err()
}

// validKeyName reports whether name may name an API key, as dovela checks
// the names of API_KEYS_NAMED.
func validKeyName(name string) bool {
	if name == "" || len(name) > 64 {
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
