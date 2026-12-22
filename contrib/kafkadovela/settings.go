package kafkadovela

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"

	"github.com/LautaroTiamat/dovela"
)

// Settings configure the broker. They are read from the environment with the
// rest of the configuration (see dovela.Run). It is off while Brokers is
// empty.
type Settings struct {
	// Brokers are the servers to connect to first, each host:port, separated
	// by commas. The cluster names the others.
	Brokers []string `env:"KAFKA_BROKERS"`
	// User and Password authenticate with SASL. Without a user the
	// connection has no credentials, unless an option gives others.
	User     string `env:"KAFKA_USER"`
	Password string `env:"KAFKA_PASSWORD" secret:"true"`
	// Mechanism is how User and Password are sent: SCRAM-SHA-512,
	// SCRAM-SHA-256 or PLAIN.
	Mechanism string `env:"KAFKA_SASL_MECHANISM" default:"SCRAM-SHA-512" oneof:"SCRAM-SHA-512|SCRAM-SHA-256|PLAIN"`
	// TLS encrypts the connections.
	TLS bool `env:"KAFKA_TLS"`
	// CAFile holds the certificate authorities of the servers, in PEM, added
	// to the system ones.
	CAFile string `env:"KAFKA_CA_FILE"`
	// Plaintext allows connections without TLS in production, for servers
	// reached only through a private network or a sidecar that encrypts.
	Plaintext bool `env:"KAFKA_PLAINTEXT"`
	// Prefix starts the name of every Kafka topic, group and transactional
	// ID. Without one, the messages of the topic "books.sold" are in the
	// Kafka topic books.sold. Producers and consumers must share it.
	Prefix string `env:"KAFKA_PREFIX"`
	// ManualTopics leaves creating the Kafka topics to the operator: a
	// missing one is an error instead.
	ManualTopics bool `env:"KAFKA_MANUAL_TOPICS"`
	// Partitions and ReplicationFactor are those of the topics this package
	// creates; 0 leaves them to the cluster (num.partitions,
	// default.replication.factor).
	Partitions        int `env:"KAFKA_PARTITIONS" min:"0" max:"10000"`
	ReplicationFactor int `env:"KAFKA_REPLICATION_FACTOR" min:"0" max:"100"`
	// Prefetch is how many messages a replica holds at most, the ones being
	// processed included and the ones waiting for another attempt aside.
	Prefetch int `env:"KAFKA_PREFETCH" default:"128" min:"1" max:"100000"`
	// Concurrency is the number of messages processed at the same time by
	// each consumer, also of one partition. Even 1 keeps no order: a failed
	// message waits RetryDelay while the next ones are processed.
	Concurrency int `env:"KAFKA_CONCURRENCY" default:"4" min:"1" max:"256"`
	// RetryDelay is how long a failed message waits before another attempt.
	// They leave in order.
	RetryDelay time.Duration `env:"KAFKA_RETRY_DELAY" default:"30s" min:"1ms" max:"24h"`
	// MaxAttempts bounds the deliveries of a message: a failure on the last
	// one moves it to the dead letters. Every delivery counts, also one that
	// ended without an outcome because the process died. After three more of
	// those the message goes to the dead letters without running, so one
	// that kills the process cannot do it forever.
	MaxAttempts int `env:"KAFKA_MAX_ATTEMPTS" default:"10" min:"1" max:"100000"`
	// DeadMaxLen bounds the dead letters of each topic: past it the oldest
	// are dropped, which is logged as an error and reported to
	// messaging.BrokerHooks (reason "dropped"), so an alert can tell.
	DeadMaxLen int64 `env:"KAFKA_DEAD_MAX_LEN" default:"100000" min:"1"`
	// DeadRetention deletes the dead letters older than it, checked by each
	// consumer every tenth of it (at most every minute); 0 keeps them until
	// they are requeued, discarded or dropped.
	DeadRetention time.Duration `env:"KAFKA_DEAD_RETENTION" min:"0"`
}

func (s Settings) withDefaults() Settings {
	if s.Mechanism == "" {
		s.Mechanism = "SCRAM-SHA-512"
	}
	if s.Concurrency <= 0 {
		s.Concurrency = 4
	}
	if s.Prefetch <= 0 {
		s.Prefetch = 128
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

// Enabled reports whether a cluster is configured.
func (s Settings) Enabled() bool { return len(s.Brokers) > 0 }

// Check reports settings that cannot work. dovela.Run calls it. In
// production the connections must use TLS, unless Plaintext allows them
// without it.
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
	for _, b := range s.Brokers {
		host, port, err := net.SplitHostPort(b)
		n, perr := strconv.Atoi(port)
		if err != nil || perr != nil || host == "" || n < 1 || n > 65535 || strings.ContainsAny(host, "/@ ") {
			// Not repeated: someone may have pasted a URL with a password.
			errs = append(errs, msg("KAFKA_BROKERS must be host:port pairs separated by commas, without a scheme or credentials",
				"KAFKA_BROKERS debe tener pares host:puerto separados por comas, sin esquema ni credenciales"))
			break
		}
	}
	if len(s.Prefix) > 100 || !validName(s.Prefix) {
		errs = append(errs, msg("KAFKA_PREFIX takes at most 100 letters, digits, '.', '_' or '-'", "KAFKA_PREFIX admite como máximo 100 letras, dígitos, '.', '_' o '-'"))
	}
	if (s.User == "") != (s.Password == "") {
		errs = append(errs, msg("KAFKA_USER and KAFKA_PASSWORD go together", "KAFKA_USER y KAFKA_PASSWORD van juntas"))
	}
	if _, err := s.mechanism(); err != nil {
		errs = append(errs, msg("KAFKA_SASL_MECHANISM must be SCRAM-SHA-512, SCRAM-SHA-256 or PLAIN", "KAFKA_SASL_MECHANISM debe ser SCRAM-SHA-512, SCRAM-SHA-256 o PLAIN"))
	}
	if st.Production() && !s.TLS && !s.Plaintext {
		errs = append(errs, msg("KAFKA_TLS must be true in production, or set KAFKA_PLAINTEXT=true for servers reached through a private network",
			"en producción KAFKA_TLS debe ser true, o define KAFKA_PLAINTEXT=true para servidores a los que se llega por una red privada"))
	}
	if s.CAFile != "" && !s.TLS {
		errs = append(errs, msg("KAFKA_CA_FILE needs KAFKA_TLS=true", "KAFKA_CA_FILE necesita KAFKA_TLS=true"))
	}
	if _, err := s.tlsConfig(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// mechanism returns how to authenticate; nil without a user.
func (s Settings) mechanism() (sasl.Mechanism, error) {
	var m sasl.Mechanism
	switch s.withDefaults().Mechanism {
	case "SCRAM-SHA-512":
		m = scram.Auth{User: s.User, Pass: s.Password}.AsSha512Mechanism()
	case "SCRAM-SHA-256":
		m = scram.Auth{User: s.User, Pass: s.Password}.AsSha256Mechanism()
	case "PLAIN":
		m = plain.Auth{User: s.User, Pass: s.Password}.AsMechanism()
	default:
		return nil, errors.New("kafkadovela: unknown SASL mechanism (KAFKA_SASL_MECHANISM)")
	}
	if s.User == "" {
		return nil, nil
	}
	return m, nil
}

// tlsConfig returns the TLS configuration, nil without TLS.
func (s Settings) tlsConfig() (*tls.Config, error) {
	if !s.TLS {
		return nil, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if s.CAFile == "" {
		return cfg, nil
	}
	pem, err := os.ReadFile(s.CAFile)
	if err != nil {
		return nil, fmt.Errorf("kafkadovela: reading KAFKA_CA_FILE: %w", err)
	}
	if cfg.RootCAs, err = x509.SystemCertPool(); err != nil {
		cfg.RootCAs = x509.NewCertPool()
	}
	if !cfg.RootCAs.AppendCertsFromPEM(pem) {
		return nil, errors.New("kafkadovela: KAFKA_CA_FILE holds no PEM certificate")
	}
	return cfg, nil
}
