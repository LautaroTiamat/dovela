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
// The file that the server starts with is read with the same care (see
// loadCAs): a file that starts the server is one that a reload accepts.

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
	// clientCACheckWait is how long the handshakes that arrive while the file
	// is being read wait for that read. It is well under the 10 seconds that
	// a connection has for its handshake.
	clientCACheckWait = 2 * time.Second
)

// clientCAs gives each handshake the TLS configuration with the authorities
// of the file as it is now. The file is checked when a client connects, at
// most once per interval, so an idle server does no work.
type clientCAs struct {
	file  string
	every time.Duration
	log   *slog.Logger
	base  *tls.Config // the configuration of the server; never changed

	// mu guards the four fields below. It is never held while the file is
	// read: a read that does not return (a mount that hangs) must not stop
	// the handshakes of the server.
	mu       sync.Mutex
	checked  time.Time     // when the last check began
	checking chan struct{} // closed when the check in progress ends; nil without one
	slow     time.Time     // when a check that does not end was last logged
	current  *tls.Config

	// What follows belongs to the one handshake that checks (checking).
	sum [sha256.Size]byte // of the version in use; times are too coarse to tell two versions apart
	// failing identifies what is on disk while it is not the version in use:
	// the hash of a refused version, or why the file cannot be read. Empty
	// while the file is the version in use.
	failing string
	failure string    // why, as it is logged
	logged  time.Time // when failure was last logged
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
//
// The handshake that finds the interval over reads the file, and is verified
// against what it reads. One handshake reads at a time, and it does so
// without the lock. The handshakes that arrive meanwhile wait for that read,
// so that they too are verified against the file as it is; but only for
// clientCACheckWait, counted from the start of the read. After that they use
// the authorities in use, and say so in the log: a read that does not return
// delays a few handshakes and stops none.
func (c *clientCAs) config(*tls.ClientHelloInfo) (*tls.Config, error) {
	now := time.Now()
	c.mu.Lock()
	if c.checking == nil && now.Sub(c.checked) < c.every {
		defer c.mu.Unlock()
		return c.current, nil
	}
	if done := c.checking; done != nil {
		began := c.checked
		c.mu.Unlock()
		if wait := clientCACheckWait - now.Sub(began); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-done:
			case <-timer.C:
			}
			timer.Stop()
		}
		return c.waited(done), nil
	}
	done := make(chan struct{})
	c.checking, c.checked = done, now
	c.mu.Unlock()

	next := c.check(now)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.checking, c.slow = nil, time.Time{}
	close(done)
	if next != nil {
		c.current = next
	}
	return c.current, nil
}

// waited returns the configuration for a handshake that waited for the check
// done. When that check is still the one in progress, the read of the file
// has not returned: the operator is told, as for a version that is refused,
// that changes of the file are not being applied.
func (c *clientCAs) waited(done chan struct{}) *tls.Config {
	now := time.Now()
	c.mu.Lock()
	cfg := c.current
	var late time.Duration
	if c.checking == done && now.Sub(c.slow) >= clientCALogEvery {
		c.slow, late = now, now.Sub(c.checked)
	}
	c.mu.Unlock()
	if late > 0 {
		c.log.Error("grpcdovela: reading the client CA file has not ended; the current one stays in use", "file", c.file, "since", late.Round(time.Second).String())
	}
	return cfg
}

// check reads the file and returns the configuration of a new version that
// can be read whole, or nil when the authorities in use stay. Called by the
// handshake that set checking, without mu.
func (c *clientCAs) check(now time.Time) *tls.Config {
	data, err := readClientCAs(c.file)
	state := "unreadable"
	if errors.Is(err, errCAsTooLarge) {
		state = "large"
	}
	if err == nil {
		sum := sha256.Sum256(data)
		if sum == c.sum {
			// The version in use is on disk (again).
			c.failing, c.failure, c.logged = "", "", time.Time{}
			return nil
		}
		state = fmt.Sprintf("%x", sum)
		if state == c.failing {
			// A version that was refused is not parsed again.
			err = errors.New(c.failure)
		} else {
			var pool *x509.CertPool
			var n int
			if pool, n, err = parseCAs(data); err == nil {
				c.sum = sum
				c.failing, c.failure, c.logged = "", "", time.Time{}
				c.log.Info("grpcdovela: client CA reloaded", "file", c.file, "certificates", n)
				return c.with(pool)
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
	return nil
}

var (
	errCAsTooLarge = errors.New("the file is over 1 MiB")
	errCAsNotAFile = errors.New("it is not a regular file")
)

// readClientCAs is readCAs, which tests replace with a read that does not
// return.
var readClientCAs = readCAs

// readCAs reads the file, up to maxClientCABytes. Only a regular file is
// read: opening a FIFO waits for a writer, and a device or a FIFO can be read
// for ever, on a handshake. The path is checked before it is opened, and the
// open file again, in case the path changed in between; where the system has
// it, the file is opened without blocking, so that a FIFO put there in that
// moment does not hold the open either.
func readCAs(name string) ([]byte, error) {
	if info, err := os.Stat(name); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errCAsNotAFile
	}
	f, err := os.OpenFile(name, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errCAsNotAFile
	}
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

// loadCAs reads the CA file at the startup of a server that reloads it, with
// the reader and the parser of every reload. A file that a reload would
// refuse (a certificate that does not parse, the text of a PEM marker in a
// comment, more than 1 MiB, something that is not a regular file) would start
// a server that then refuses every later version of it, so that an authority
// taken out of the file stays trusted: it stops the startup instead, when the
// operator is looking.
func loadCAs(name string) ([]byte, *x509.CertPool, error) {
	data, err := readCAs(name)
	switch {
	case errors.Is(err, errCAsTooLarge):
		return nil, nil, fmt.Errorf("grpcdovela: %s is over 1 MiB, which GRPC_CLIENT_CA_RELOAD does not read", name)
	case errors.Is(err, errCAsNotAFile):
		return nil, nil, fmt.Errorf("grpcdovela: %s is not a regular file, which GRPC_CLIENT_CA_RELOAD does not read", name)
	case err != nil:
		return nil, nil, fmt.Errorf("grpcdovela: %w", err)
	}
	pool, _, err := parseCAs(data)
	if err != nil {
		return nil, nil, fmt.Errorf("grpcdovela: %s is not a file that GRPC_CLIENT_CA_RELOAD accepts: %w", name, err)
	}
	return data, pool, nil
}

// parseCAs reads a version of the CA file of a server that reloads it: the
// pool and the number of its certificates. Unlike the read of a server that
// does not (x509.CertPool.AppendCertsFromPEM, which skips what it cannot
// read), it refuses the whole version when a certificate does not parse,
// when a block is not complete (the file is being written) or when there is
// no certificate: a reload must not narrow or empty the trust by accident.
// Blocks of other types are skipped, and so are certificates with PEM
// headers, as AppendCertsFromPEM does. The errors never hold the contents.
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
		return nil, 0, errors.New("the file holds a PEM block that is not complete, or the text -----BEGIN outside a block (in a comment)")
	}
	if certs == 0 {
		return nil, 0, errors.New("the file holds no PEM certificate")
	}
	return pool, certs, nil
}
