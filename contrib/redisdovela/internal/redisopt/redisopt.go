// Package redisopt builds the options of a client of the server of REDIS_URL,
// shared by package redisdovela and package redisdovela/streams.
package redisopt

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"

	"github.com/redis/go-redis/v9"
)

// Options are the options of a client of url (REDIS_URL) and its TLS: the
// certificate authorities of caFile (REDIS_CA_FILE), when set, are added to
// the system ones. Every operation honors the deadline of its context.
func Options(url, caFile string) (*redis.Options, error) {
	o, err := redis.ParseURL(url)
	if err != nil {
		return nil, errors.New("redisdovela: REDIS_URL is not a valid redis:// or rediss:// URL")
	}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("redisdovela: reading REDIS_CA_FILE: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("redisdovela: REDIS_CA_FILE holds no PEM certificate")
		}
		if o.TLSConfig == nil {
			o.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		o.TLSConfig.RootCAs = pool
	}
	o.ContextTimeoutEnabled = true
	return o, nil
}
