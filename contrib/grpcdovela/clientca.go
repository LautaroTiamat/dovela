package grpcdovela

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"
)

// The authorities of client certificates are trust material: a changed file
// changes who can connect. They are read again only when ClientCAReload says
// so, and then with more care than the certificate files: a version of the
// file is used only when all of it can be read, and while a version is
// refused the operator keeps being told that the old one is still trusted.

// maxClientCABytes bounds what is read of the CA file at each check.
const maxClientCABytes = 1 << 20

var (
	// clientCALogEvery is how often the failure to reload is logged again
	// while the file is not the version in use.
	clientCALogEvery = 10 * time.Minute
	// clientCAConnAge and clientCAConnGrace close the connections of a server
	// that reloads its client CA: a connection is verified only when it is
	// opened, so one that never closed would outlive its authority.
	clientCAConnAge   = time.Hour
	clientCAConnGrace = 30 * time.Second
)

// clientCAs gives each handshake the TLS configuration with the authorities
// of the file as it is now. The file is checked when a client connects, at
// most once per interval, so an idle server does no work.
type clientCAs struct {
	file  string
	every time.Duration
	log   *slog.Logger
	base  *tls.Config // the configuration of the server; never changed

	mu      sync.Mutex
	checked time.Time
	sum     [sha256.Size]byte // of the version in use; times are too coarse to tell two versions apart
	// failing identifies what is on disk while it is not the version in use:
	// the hash of a refused version, or why the file cannot be read. Empty
	// while the file is the version in use.
	failing string
	failure string    // why, as it is logged
	logged  time.Time // when failure was last logged
	current *tls.Config
}

// newClientCAs starts from the version of the file that the server loaded at
// startup: its contents and its pool.
func newClientCAs(file string, every time.Duration, log *slog.Logger, base *tls.Config, loaded []byte, pool *x509.CertPool) *clientCAs {
	c := &clientCAs{file: file, every: every, log: log, base: base, checked: time.Now(), sum: sha256.Sum256(loaded)}
	c.current = c.with(pool)
	return c
}

// with returns the configuration of a handshake with pool: the server's own,
// so that nothing of it is lost (the certificate, the minimum version, what
// a later release adds), with three changes. Sessions are not resumed: every
// handshake verifies the client certificate against the pool of that moment.
func (c *clientCAs) with(pool *x509.CertPool) *tls.Config {
	cfg := c.base.Clone()
	cfg.ClientCAs = pool
	cfg.GetConfigForClient = nil
	cfg.SessionTicketsDisabled = true
	return cfg
}

// config is tls.Config.GetConfigForClient. It never fails and never returns
// nil: a file that cannot be used keeps the authorities in use.
func (c *clientCAs) config(*tls.ClientHelloInfo) (*tls.Config, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now(); now.Sub(c.checked) >= c.every {
		c.checked = now
		c.check(now)
	}
	return c.current, nil
}

// check reads the file and uses it when it is a new version that can be read
// whole. Called with mu held.
func (c *clientCAs) check(now time.Time) {
	data, err := readCAs(c.file)
	state := "unreadable"
	if errors.Is(err, errCAsTooLarge) {
		state = "large"
	}
	if err == nil {
		sum := sha256.Sum256(data)
		if sum == c.sum {
			// The version in use is on disk (again).
			c.failing, c.failure, c.logged = "", "", time.Time{}
			return
		}
		state = fmt.Sprintf("%x", sum)
		if state == c.failing {
			// A version that was refused is not parsed again.
			err = errors.New(c.failure)
		} else {
			var pool *x509.CertPool
			var n int
			if pool, n, err = parseCAs(data); err == nil {
				c.current, c.sum = c.with(pool), sum
				c.failing, c.failure, c.logged = "", "", time.Time{}
				c.log.Info("grpcdovela: client CA reloaded", "file", c.file, "certificates", n)
				return
			}
		}
	}
	// The old authorities stay trusted. An operator who replaced the file to
	// remove one must keep seeing it: each failure is logged at once, and
	// again every clientCALogEvery for as long as it lasts. The error never
	// holds the contents of the file.
	if state != c.failing || now.Sub(c.logged) >= clientCALogEvery {
		c.failing, c.failure, c.logged = state, err.Error(), now
		c.log.Error("grpcdovela: reloading the client CA failed; the current one stays in use", "file", c.file, "error", c.failure)
	}
}

var errCAsTooLarge = errors.New("the file is over 1 MiB")

// readCAs reads the file, up to maxClientCABytes.
func readCAs(name string) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxClientCABytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxClientCABytes {
		return nil, errCAsTooLarge
	}
	return b, nil
}

var pemBegin = []byte("-----BEGIN")

// parseCAs reads a version of the CA file for a reload: the pool and the
// number of its certificates. Unlike the read at startup
// (x509.CertPool.AppendCertsFromPEM, which skips what it cannot read), it
// refuses the whole version when a certificate does not parse, when a block
// is not complete (the file is being written) or when there is no
// certificate: a reload must not narrow or empty the trust by accident.
// Blocks of other types are skipped, and so are certificates with PEM
// headers, as at startup. The errors never hold the contents.
func parseCAs(data []byte) (*x509.CertPool, int, error) {
	pool := x509.NewCertPool()
	certs, blocks := 0, 0
	for rest := data; ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		blocks++
		if block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, 0, fmt.Errorf("certificate %d of the file cannot be read: %w", certs+1, err)
		}
		pool.AddCert(cert)
		certs++
	}
	if bytes.Count(data, pemBegin) != blocks {
		return nil, 0, errors.New("the file holds a PEM block that is not complete")
	}
	if certs == 0 {
		return nil, 0, errors.New("the file holds no PEM certificate")
	}
	return pool, certs, nil
}
