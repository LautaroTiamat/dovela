package dovela

import (
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// withTLS serves HTTPS with the certificate chain and private key of two PEM
// files. TLS 1.2 is the minimum version; TLS 1.2 uses only forward-secret
// AEAD cipher suites (ECDHE with AES-GCM or ChaCha20-Poly1305), and TLS 1.3
// Go's own. HTTP/2 is offered.
//
// The files are read when the server is built, which fails if they cannot be
// loaded, and read again at most once a minute: a renewed certificate (by
// cert-manager or certbot) is picked up without a restart. If the new pair
// cannot be loaded, the server keeps the previous one and logs an error.
func withTLS(certFile, keyFile string) Option {
	return func(s *settings) {
		if certFile == "" || keyFile == "" {
			s.errs = append(s.errs, errors.New("dovela: HTTP_TLS_CERT_FILE and HTTP_TLS_KEY_FILE must be set together"))
			return
		}
		s.tlsCert, s.tlsKey = certFile, keyFile
	}
}

// tlsCipherSuites are the TLS 1.2 suites offered: forward secrecy and AEAD
// only, no CBC. TLS 1.3 suites are not configurable (all are safe).
var tlsCipherSuites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
}

// tlsConfig is the configuration of HTTPS (withTLS).
func (s *Server) tlsConfig() *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		CipherSuites:   tlsCipherSuites,
		GetCertificate: s.certs.certificate,
	}
}

// certReloadEvery is how often the certificate files are checked for changes.
const certReloadEvery = time.Minute

// certReloader serves the certificate of two files and reloads it when they
// change. The files are checked on a handshake at most once per interval, so
// an idle server does no work and a busy one reads them once a minute.
type certReloader struct {
	certFile, keyFile string
	log               *slog.Logger
	every             time.Duration

	cert atomic.Pointer[tls.Certificate]
	next atomic.Int64 // Unix nanoseconds of the next check

	mu                  sync.Mutex // guards the stamps, during a reload
	certStamp, keyStamp fileStamp
}

// fileStamp identifies a version of a file by its contents. Modification
// times are not enough: filesystems record them coarsely (a few milliseconds
// on Linux, seconds on some network volumes), so a file rewritten with the
// same size within one tick would look unchanged, and a renewed certificate
// or a revoked API key would be missed. The files are small and read at most
// once per interval.
type fileStamp struct{ sum [sha256.Size]byte }

func (a fileStamp) same(b fileStamp) bool { return a == b }

func stampOfBytes(b []byte) fileStamp { return fileStamp{sum: sha256.Sum256(b)} }

func newCertReloader(certFile, keyFile string, log *slog.Logger) (*certReloader, error) {
	c := &certReloader{certFile: certFile, keyFile: keyFile, log: log, every: certReloadEvery}
	if err := c.load(); err != nil {
		return nil, errors.New("dovela: loading the TLS certificate: " + err.Error())
	}
	c.next.Store(time.Now().Add(c.every).UnixNano())
	return c, nil
}

// load reads both files, then replaces the certificate.
func (c *certReloader) load() error {
	certPEM, keyPEM, err := c.read()
	if err != nil {
		return err
	}
	return c.use(certPEM, keyPEM)
}

// read returns the contents of both files.
func (c *certReloader) read() (certPEM, keyPEM []byte, err error) {
	if certPEM, err = os.ReadFile(c.certFile); err != nil {
		return nil, nil, err
	}
	if keyPEM, err = os.ReadFile(c.keyFile); err != nil {
		return nil, nil, err
	}
	return certPEM, keyPEM, nil
}

// use replaces the certificate with the pair of these contents.
func (c *certReloader) use(certPEM, keyPEM []byte) error {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return err
	}
	c.cert.Store(&pair)
	c.certStamp, c.keyStamp = stampOfBytes(certPEM), stampOfBytes(keyPEM)
	return nil
}

// certificate is tls.Config.GetCertificate.
func (c *certReloader) certificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	now := time.Now().UnixNano()
	if n := c.next.Load(); now >= n && c.next.CompareAndSwap(n, now+int64(c.every)) {
		c.reload()
	}
	return c.cert.Load(), nil
}

// reload loads the files again if either changed. A pair that fails to load
// (a key renewed before its certificate) leaves the current certificate in
// place, and is tried again at the next check.
func (c *certReloader) reload() {
	c.mu.Lock()
	defer c.mu.Unlock()
	certPEM, keyPEM, err := c.read()
	if err != nil {
		c.log.Error("dovela: checking the TLS certificate files; the current certificate stays in use", "error", err.Error())
		return
	}
	if stampOfBytes(certPEM).same(c.certStamp) && stampOfBytes(keyPEM).same(c.keyStamp) {
		return
	}
	if err := c.use(certPEM, keyPEM); err != nil {
		c.log.Error("dovela: reloading the TLS certificate failed; the current certificate stays in use", "error", err.Error())
		return
	}
	c.log.Info("dovela: TLS certificate reloaded", "cert_file", c.certFile)
	c.warnExpiry()
}

// warnExpiry logs a certificate that has expired or expires within two weeks.
func (c *certReloader) warnExpiry() {
	cert := c.cert.Load()
	if cert == nil || cert.Leaf == nil {
		return
	}
	left := time.Until(cert.Leaf.NotAfter)
	switch {
	case left <= 0:
		c.log.Error("dovela: the TLS certificate has expired", "cert_file", c.certFile, "not_after", cert.Leaf.NotAfter.UTC().Format(time.RFC3339))
	case left <= 14*24*time.Hour:
		c.log.Warn("dovela: the TLS certificate expires soon", "cert_file", c.certFile, "not_after", cert.Leaf.NotAfter.UTC().Format(time.RFC3339))
	}
}
