package dovela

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

// tlsConfig is the configuration of HTTPS (withTLS), with the client
// certificates of withClientCA.
func (s *Server) tlsConfig() *tls.Config {
	cfg := &tls.Config{
		MinVersion:     tls.VersionTLS12,
		CipherSuites:   tlsCipherSuites,
		GetCertificate: s.certs.certificate,
	}
	if s.clientCAs != nil {
		s.clientCAs.apply(cfg)
	}
	return cfg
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

// ───────────────────────────── client certificates ─────────────────────────────

// Values of HTTP_TLS_CLIENT_AUTH.
const (
	clientAuthRequired = "required"
	clientAuthOptional = "optional"
)

// withClientCA asks the clients of HTTPS for a certificate signed by one of
// the authorities of a PEM file, and verifies the one they present. mode is
// "required" (also ""): every request but the health checks needs a verified
// certificate, which the middleware enforces (clientCertGate); or
// "optional": the application decides with ClientCertificate.
//
// The file is read when the server is built, which fails if it holds no
// certificate. With reload it is read again at most that often (at least
// one second), when a client connects or a request arrives on a connection
// with a certificate: authorities are added and removed without a restart.
// A version that cannot be read or parsed keeps the current one.
func withClientCA(file, mode string, reload time.Duration) Option {
	return func(s *settings) {
		switch {
		case file == "":
			s.errs = append(s.errs, errors.New("dovela: HTTP_TLS_CLIENT_CA_FILE must name a file"))
		case mode != "" && mode != clientAuthRequired && mode != clientAuthOptional:
			s.errs = append(s.errs, errors.New("dovela: HTTP_TLS_CLIENT_AUTH must be required or optional"))
		case reload != 0 && reload < minKeyRefresh:
			s.errs = append(s.errs, errors.New("dovela: HTTP_TLS_CLIENT_CA_RELOAD must be 0 (off) or at least 1s"))
		default:
			s.clientCA, s.clientAuthOptional, s.clientCAReload = file, mode == clientAuthOptional, reload
		}
	}
}

// loadClientCA reads the file of withClientCA, in New.
func (s *Server) loadClientCA() error {
	st := &s.settings
	if st.clientCA == "" {
		return nil
	}
	if s.certs == nil {
		return errors.New("dovela: HTTP_TLS_CLIENT_CA_FILE needs HTTP_TLS_CERT_FILE and HTTP_TLS_KEY_FILE: without TLS no client certificate can be checked")
	}
	ca, err := newCAReloader(st.clientCA, st.clientAuthOptional, st.clientCAReload, st.logger)
	if err != nil {
		return err
	}
	s.clientCAs = ca
	return nil
}

const (
	// maxCABytes is the largest file of client authorities that is read.
	maxCABytes = 1 << 20
	// caErrorEvery is how often a failed reload is logged again while the
	// file on disk is not the version in use.
	caErrorEvery = 10 * time.Minute
)

// caState is one accepted version of the client authorities.
type caState struct {
	pool    *x509.CertPool
	version uint64 // from 1; a connection remembers the one that verified it
}

// caReloader holds the authorities of client certificates and, with an
// interval, reloads them when their file changes. Like certReloader, it
// checks the file when it is needed, at most once per interval: an idle
// server does no work.
type caReloader struct {
	file     string
	every    time.Duration // 0: the file is read once
	optional bool          // HTTP_TLS_CLIENT_AUTH=optional
	log      *slog.Logger
	repeat   time.Duration // caErrorEvery; tests shorten it

	state   atomic.Pointer[caState]
	next    atomic.Int64 // Unix nanoseconds of the next check
	reading atomic.Bool  // a check reads the file

	mu         sync.Mutex // guards what follows, during a check
	stamp      fileStamp  // of the version in use
	refused    *fileStamp // of the version last refused, which is not parsed again
	refusedErr error      // why
	lastErr    time.Time  // when a failure was last logged
	lastText   string     // and its text
}

func newCAReloader(file string, optional bool, every time.Duration, log *slog.Logger) (*caReloader, error) {
	c := &caReloader{file: file, every: every, optional: optional, log: log, repeat: caErrorEvery}
	b, err := readCAFile(file)
	if err != nil {
		return nil, errors.New("dovela: loading the client CA (HTTP_TLS_CLIENT_CA_FILE): " + err.Error())
	}
	pool, _, err := parseCAs(b)
	if err != nil {
		return nil, fmt.Errorf("dovela: loading the client CA (HTTP_TLS_CLIENT_CA_FILE) %s: %w", file, err)
	}
	c.stamp = stampOfBytes(b)
	c.state.Store(&caState{pool: pool, version: 1})
	c.next.Store(time.Now().Add(every).UnixNano())
	return c, nil
}

// readCAFile reads at most maxCABytes of a file of authorities. A larger
// file is refused: nobody lists that many, and the file is read on the path
// of a handshake. So is what is not a regular file, once links are followed:
// opening a named pipe waits for a writer, which would hold New, or the
// handshake that reloads, for ever.
func readCAFile(file string) ([]byte, error) {
	info, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", file)
	}
	if info.Size() > maxCABytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", file, maxCABytes)
	}
	f, err := os.Open(file) // #nosec G304 -- the path is the operator's setting
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxCABytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxCABytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", file, maxCABytes)
	}
	return b, nil
}

// parseCAs reads the certificates of a PEM bundle, strictly: every
// CERTIFICATE block must parse, there must be at least one, and no block may
// be cut short at the end, which is what a file that is still being written
// looks like. Blocks of other types are ignored. It never returns an empty
// pool without an error. The errors hold no contents of the file.
func parseCAs(b []byte) (pool *x509.CertPool, n int, err error) {
	pool = x509.NewCertPool()
	rest := b
	for {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, 0, fmt.Errorf("certificate %d of the file is not valid: %w", n+1, err)
		}
		pool.AddCert(cert)
		n++
	}
	if bytes.Contains(rest, []byte("-----BEGIN")) {
		return nil, 0, errors.New("the file ends inside a PEM block: it may still be being written")
	}
	if n == 0 {
		return nil, 0, errors.New("the file holds no PEM certificate")
	}
	return pool, n, nil
}

// apply adds the client certificates to the configuration of HTTPS. Without
// a reload interval that is two fields. With one, each handshake gets the
// configuration of the authorities of that moment (GetConfigForClient): a
// clone of cfg, so the protocol versions, the cipher suites and the server
// certificate are always those of cfg. Sessions are then not resumed, so
// every handshake verifies the certificate against the authorities in use.
func (c *caReloader) apply(cfg *tls.Config) {
	cfg.ClientCAs, cfg.ClientAuth = c.state.Load().pool, tls.VerifyClientCertIfGiven
	if c.every <= 0 {
		return
	}
	cfg.SessionTicketsDisabled = true
	base := cfg.Clone()
	type versioned struct {
		version uint64
		cfg     *tls.Config
	}
	var cached atomic.Pointer[versioned] // built once per accepted version
	cfg.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		c.due()
		st := c.state.Load()
		v := cached.Load()
		if v == nil || v.version != st.version {
			inner := base.Clone()
			inner.ClientCAs, inner.ClientAuth = st.pool, tls.VerifyClientCertIfGiven
			// net/http adds these to its own copy of the outer configuration only.
			inner.NextProtos = []string{"h2", "http/1.1"}
			inner.SessionTicketsDisabled = true
			inner.GetConfigForClient = nil
			v = &versioned{version: st.version, cfg: inner}
			cached.Store(v)
		}
		if ctx := hello.Context(); ctx != nil {
			if t, ok := ctx.Value(connTrustKey{}).(*connTrust); ok {
				t.version.Store(v.version)
			}
		}
		return v.cfg, nil
	}
}

// due checks the file when the interval has passed since the last check.
func (c *caReloader) due() {
	if c.every <= 0 {
		return
	}
	now := time.Now().UnixNano()
	if n := c.next.Load(); now >= n && c.next.CompareAndSwap(n, now+int64(c.every)) {
		c.reload()
	}
}

// reload reads the file and, when it changed, replaces the authorities. A
// file that cannot be read, or a version that parseCAs refuses, leaves the
// current ones in use: the authorities never become empty through a reload.
// A refused version is not parsed again.
//
// The file is read outside the lock, by one check at a time: while a read
// does not return (a mount that hangs), the checks after it go on with the
// current authorities instead of waiting behind it, each with its connection.
func (c *caReloader) reload() {
	if !c.reading.CompareAndSwap(false, true) {
		return
	}
	defer c.reading.Store(false)
	b, err := readCAFile(c.file)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.failed(err, false)
		return
	}
	stamp := stampOfBytes(b)
	switch {
	case stamp.same(c.stamp):
		c.refused, c.refusedErr, c.lastErr, c.lastText = nil, nil, time.Time{}, ""
		return
	case c.refused != nil && stamp.same(*c.refused):
		c.failed(c.refusedErr, false)
		return
	}
	pool, n, err := parseCAs(b)
	if err != nil {
		c.refused, c.refusedErr = &stamp, err
		c.failed(err, true)
		return
	}
	c.stamp, c.refused, c.refusedErr, c.lastErr, c.lastText = stamp, nil, nil, time.Time{}, ""
	c.state.Store(&caState{pool: pool, version: c.state.Load().version + 1})
	c.log.Info("dovela: client CA reloaded", "file", c.file, "certificates", n)
}

// failed logs a reload that did not happen: at once for a version not seen
// before or for another reason than the last time, and otherwise at most
// once per c.repeat, for as long as the file on disk is not the version in
// use. An authority that had to go and did not must stay visible. c.mu is
// held.
func (c *caReloader) failed(err error, fresh bool) {
	text := err.Error()
	if !fresh && text == c.lastText && !c.lastErr.IsZero() && time.Since(c.lastErr) < c.repeat {
		return
	}
	c.lastErr, c.lastText = time.Now(), text
	c.log.Error("dovela: reloading the client CA failed; the current one stays in use", "file", c.file, "error", text)
}
