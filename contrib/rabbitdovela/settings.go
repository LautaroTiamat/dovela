package rabbitdovela

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// Settings configure the broker. They are read from the environment with the
// rest of the configuration (see dovela.Run). It is off while URL is empty.
type Settings struct {
	// URL is the server: amqps://user:password@host:5671/vhost, or amqp://
	// without TLS. Without a path the virtual host is "/". It is a secret:
	// it may carry the password, whose reserved characters are
	// percent-encoded. "heartbeat" (seconds) is the only query parameter.
	URL string `env:"RABBITMQ_URL" secret:"true"`
	// CAFile holds the certificate authorities of the server, in PEM, added
	// to the system ones.
	CAFile string `env:"RABBITMQ_CA_FILE"`
	// Plaintext allows amqp:// in production, for a server reached only
	// through a private network or a sidecar that encrypts the traffic.
	Plaintext bool `env:"RABBITMQ_PLAINTEXT"`
	// Prefix starts the name of everything the broker declares. Change it to
	// keep two applications, or two environments, apart in a virtual host.
	Prefix string `env:"RABBITMQ_PREFIX" default:"dovela."`
	// DropUnrouted lets RabbitMQ drop the messages of a topic for which no
	// consumer group has a queue. Off, publishing one fails: the outbox keeps
	// it and the relay tries again, so a consumer deployed after the
	// producer misses nothing. Turn it on for topics nobody may ever consume.
	DropUnrouted bool `env:"RABBITMQ_DROP_UNROUTED"`
	// Prefetch is how many messages of each topic a replica holds at most,
	// the ones being processed included.
	Prefetch int `env:"RABBITMQ_PREFETCH" default:"32" min:"1" max:"10000"`
	// Concurrency is the number of messages processed at the same time by
	// each consumer. Even 1 keeps no order: a failed message waits
	// RetryDelay while the next ones are processed.
	Concurrency int `env:"RABBITMQ_CONCURRENCY" default:"4" min:"1" max:"256"`
	// RetryDelay is how long a failed message waits before another attempt.
	// The messages of a replica that stopped are delivered again at once.
	// They leave in order: after lowering it, the messages that wait already
	// hold back the new ones until they leave.
	RetryDelay time.Duration `env:"RABBITMQ_RETRY_DELAY" default:"30s" min:"1ms" max:"24h"`
	// MaxAttempts bounds the deliveries of a message: a failure on the last
	// one moves it to the dead letters. Every delivery counts, also one that
	// ended without an outcome because the process died or stopped. After
	// three more of those the message goes to the dead letters without
	// running, so one that kills the process cannot do it forever.
	MaxAttempts int `env:"RABBITMQ_MAX_ATTEMPTS" default:"10" min:"1" max:"100000"`
	// DeadMaxLen bounds the dead letters of each topic: past it the oldest
	// are dropped, which is logged as an error and reported to
	// messaging.BrokerHooks (reason "dropped"), so an alert can tell.
	DeadMaxLen int64 `env:"RABBITMQ_DEAD_MAX_LEN" default:"100000" min:"1"`
	// DeadRetention deletes the dead letters older than it, checked by each
	// consumer every tenth of it (at most every minute); 0 keeps them until
	// they are requeued, discarded or dropped.
	DeadRetention time.Duration `env:"RABBITMQ_DEAD_RETENTION" min:"0"`
}

func (s Settings) withDefaults() Settings {
	if s.Prefix == "" {
		s.Prefix = "dovela."
	}
	if s.Concurrency <= 0 {
		s.Concurrency = 4
	}
	if s.Prefetch <= 0 {
		s.Prefetch = 32
	}
	s.Prefetch = max(s.Prefetch, s.Concurrency)
	if s.RetryDelay < time.Millisecond {
		s.RetryDelay = 30 * time.Second
	}
	if s.MaxAttempts <= 0 {
		s.MaxAttempts = 10
	}
	if s.DeadMaxLen <= 0 {
		s.DeadMaxLen = 100_000
	}
	if s.DeadRetention < 0 {
		s.DeadRetention = 0
	}
	return s
}

// Enabled reports whether a server is configured.
func (s Settings) Enabled() bool { return s.URL != "" }

// Check reports settings that cannot work. dovela.Run calls it. In
// production the URL must carry credentials other than RabbitMQ's default
// guest account and use TLS (amqps://), unless Plaintext allows amqp://.
func (s Settings) Check(st dovela.Settings) error {
	if !s.Enabled() {
		return nil
	}
	msg := func(en, es string) error {
		if st.Language == "es" {
			return errors.New(es)
		}
		return errors.New(en)
	}
	var errs []error
	if len(s.Prefix) > 100 {
		errs = append(errs, msg("RABBITMQ_PREFIX must have at most 100 bytes", "RABBITMQ_PREFIX debe tener como máximo 100 bytes"))
	}
	u, err := url.Parse(s.URL)
	if err != nil || (u.Scheme != "amqp" && u.Scheme != "amqps") || u.Hostname() == "" {
		// The URL is never repeated: it may hold a password.
		return errors.Join(append(errs, msg("RABBITMQ_URL must be amqp://host:port/vhost or amqps://host:port/vhost, with the reserved characters of the password percent-encoded",
			"RABBITMQ_URL debe ser amqp://host:puerto/vhost o amqps://host:puerto/vhost, con los caracteres reservados de la clave codificados con %"))...)
	}
	for k := range u.Query() {
		if k != "heartbeat" {
			errs = append(errs, msg("RABBITMQ_URL accepts no query parameter but heartbeat; use RABBITMQ_CA_FILE or rabbitdovela.WithTLSConfig for TLS",
				"RABBITMQ_URL no admite más parámetros que heartbeat; para TLS usa RABBITMQ_CA_FILE o rabbitdovela.WithTLSConfig"))
			break
		}
	}
	if st.Production() {
		pass, _ := u.User.Password()
		if u.User.Username() == "" || pass == "" || u.User.Username() == "guest" {
			errs = append(errs, msg("RABBITMQ_URL must carry the credentials of an account of its own in production (amqps://user:password@host), not guest",
				"en producción RABBITMQ_URL debe llevar las credenciales de una cuenta propia (amqps://usuario:clave@host), no guest"))
		}
		if u.Scheme == "amqp" && !s.Plaintext {
			errs = append(errs, msg("RABBITMQ_URL must use amqps:// (TLS) in production, or set RABBITMQ_PLAINTEXT=true for a server reached through a private network",
				"en producción RABBITMQ_URL debe usar amqps:// (TLS), o define RABBITMQ_PLAINTEXT=true para un servidor al que se llega por una red privada"))
		}
	}
	if _, err := s.tlsConfig(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// tlsConfig returns the TLS configuration for an amqps URL, nil for amqp.
func (s Settings) tlsConfig() (*tls.Config, error) {
	if !strings.HasPrefix(s.URL, "amqps:") {
		return nil, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if s.CAFile == "" {
		return cfg, nil
	}
	pem, err := os.ReadFile(s.CAFile)
	if err != nil {
		return nil, fmt.Errorf("rabbitdovela: reading RABBITMQ_CA_FILE: %w", err)
	}
	if cfg.RootCAs, err = x509.SystemCertPool(); err != nil {
		cfg.RootCAs = x509.NewCertPool()
	}
	if !cfg.RootCAs.AppendCertsFromPEM(pem) {
		return nil, errors.New("rabbitdovela: RABBITMQ_CA_FILE holds no PEM certificate")
	}
	return cfg, nil
}
