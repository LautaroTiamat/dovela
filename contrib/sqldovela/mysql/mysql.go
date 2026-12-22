// Package mysql connects a Dovela service to MySQL or MariaDB through
// database/sql and go-sql-driver/mysql. Its Settings read the connection from
// the environment and build the sqldovela.Source, with verified TLS by default
// and required in production:
//
//	type Config struct {
//		dovela.Settings
//		DB   mysql.Settings
//		Pool sqldovela.Settings
//	}
//
//	src, err := cfg.DB.Source(cfg.Name)
//	if err != nil {
//		return err
//	}
//	db, err := sqldovela.Setup(svc, src, cfg.Pool)
//
// Times are read as time.Time in UTC. Queries use ? placeholders.
package mysql

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	sqldriver "database/sql/driver"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"time"

	driver "github.com/go-sql-driver/mysql"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/internal/elide"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/internal/login"
)

// System is the name of MySQL in traces and metrics.
const System = "mysql"

// Settings are the connection to MySQL or MariaDB.
type Settings struct {
	// Host and Port are the address of the server.
	Host string `env:"DB_HOST" required:"true"`
	Port int    `env:"DB_PORT" default:"3306" min:"1" max:"65535"`
	// Name is the database, and User the login that opens it.
	Name string `env:"DB_NAME" required:"true"`
	User string `env:"DB_USER" required:"true"`
	// Password may come from a file named by DB_PASSWORD_FILE.
	Password string `env:"DB_PASSWORD" secret:"true" required:"true"`
	// TLS is the TLS mode: true (encrypt and validate the certificate and
	// the host name, the default), skip-verify, preferred or false.
	// Production requires true.
	TLS string `env:"DB_TLS" default:"true" oneof:"true|skip-verify|preferred|false"`
	// CACertFile is the CA that validates the server certificate; without it
	// the system's CAs are used.
	CACertFile string `env:"DB_CA_CERT_FILE"`
	// ConnectTimeout bounds dialing and logging in.
	ConnectTimeout time.Duration `env:"DB_CONNECT_TIMEOUT" default:"10s" min:"1s"`
}

// Check refuses connections without a validated certificate in production.
// dovela.Run calls it.
func (s Settings) Check(st dovela.Settings) error {
	if !st.Production() || s.TLS == "true" || s.TLS == "" {
		return nil
	}
	if st.Language == "es" {
		return errors.New("en producción DB_TLS debe ser true")
	}
	return errors.New("DB_TLS must be true in production")
}

// Config returns the configuration of go-sql-driver/mysql. It contains the
// password: never log it. appName is sent as the program_name connection
// attribute, which helps the DBA find the service. It fails when CACertFile
// cannot be read or holds no certificate.
func (s Settings) Config(appName string) (*driver.Config, error) {
	timeout := s.ConnectTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	port := s.Port
	if port == 0 {
		port = 3306
	}
	cfg := driver.NewConfig()
	cfg.User = s.User
	cfg.Passwd = s.Password
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(s.Host, strconv.Itoa(port))
	cfg.DBName = s.Name
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.Timeout = timeout
	// RowsAffected counts the rows an UPDATE matched, as in the other
	// databases. MySQL's own count leaves out the rows that already had the
	// values, and "no rows affected" would read as "not found" when a client
	// repeats a request.
	cfg.ClientFoundRows = true
	if appName != "" {
		cfg.ConnectionAttributes = "program_name:" + appName
	}
	switch mode := s.TLS; {
	case s.CACertFile != "" && (mode == "true" || mode == ""):
		pem, err := os.ReadFile(s.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("mysql: read DB_CA_CERT_FILE: %w", err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("mysql: DB_CA_CERT_FILE holds no PEM certificate")
		}
		cfg.TLS = &tls.Config{RootCAs: roots, ServerName: s.Host, MinVersion: tls.VersionTLS12}
	case mode == "" || mode == "true":
		cfg.TLS = &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
	case mode != "false":
		cfg.TLSConfig = mode // skip-verify, preferred
	}
	return cfg, nil
}

// Source returns the database for sqldovela.Open or sqldovela.Setup.
func (s Settings) Source(appName string) (sqldovela.Source, error) {
	cfg, err := s.Config(appName)
	if err != nil {
		return sqldovela.Source{}, err
	}
	c, err := NewConnector(cfg)
	if err != nil {
		return sqldovela.Source{}, fmt.Errorf("mysql: %w", err)
	}
	return sqldovela.Source{Connector: c, System: System, Unavailable: Unavailable, Conflict: Conflict, ErrorText: ErrorText}, nil
}

// NewConnector returns the connector of go-sql-driver/mysql for cfg, whose
// Timeout bounds the login too: the driver's own bounds only the dialing, and a
// server that accepts connections and does not answer would hold each request
// for as long as its context lasts.
//
// Settings.Source and gormdovela/mysql's Dialector use it.
func NewConnector(cfg *driver.Config) (sqldriver.Connector, error) {
	c, err := driver.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	return &connector{Connector: c, limit: cfg.Timeout}, nil
}

type connector struct {
	sqldriver.Connector
	limit time.Duration
}

func (c *connector) Connect(ctx context.Context) (sqldriver.Conn, error) {
	return login.Connect(ctx, c.limit, c.Connector.Connect)
}

// unavailable are the server error numbers that mean the database is not
// available for a while, as opposed to an error of the statement.
var unavailable = map[uint16]bool{
	1040: true, // too many connections
	1053: true, // server shutdown in progress
	1077: true, // normal shutdown
	1079: true, // shutdown complete
	1152: true, // aborted connection
	1927: true, // connection was killed
	3032: true, // the server is in offline mode
	4031: true, // disconnected by the server because of inactivity
}

// Unavailable reports whether err is a MySQL error that means the database is
// not available for now: the server is shutting down or offline, it has no
// free connections, or it dropped the connection. Wrong credentials are not.
func Unavailable(err error) bool {
	if errors.Is(err, driver.ErrInvalidConn) {
		return true
	}
	var me *driver.MySQLError
	return errors.As(err, &me) && unavailable[me.Number]
}

// Conflict reports whether err means that MySQL aborted the transaction for a
// deadlock (1213), which InnoDB rolled back entirely, so it may run again. A
// lock wait timeout (1205) is not: by default it rolls back only the statement.
func Conflict(err error) bool {
	var me *driver.MySQLError
	return errors.As(err, &me) && me.Number == 1213
}

// value matches the start of a value MySQL repeats in its messages, up to its
// opening quote: Duplicate entry 'x' for key 'k', Incorrect integer value:
// 'x' for column 'c' at row 1, Truncated incorrect DOUBLE value: 'x'…
var value = regexp.MustCompile(`(?i)(?:entry|value:?) '`)

// valueEnds are the texts that follow a value in those messages. MySQL does
// not escape the quotes inside a value, so the value runs to the last of
// them, or to the end of the message.
var valueEnds = []string{"' for key ", "' for column ", "' for function "}

// ErrorText is the text of err for logs and traces, without the values that
// MySQL repeats in some messages, such as the key of a duplicate entry.
func ErrorText(err error) string {
	msg := err.Error()
	loc := value.FindStringIndex(msg)
	if loc == nil {
		return msg
	}
	before, after, ok := elide.Split(msg, loc[1]-1, valueEnds...)
	if !ok {
		return before + "'…'"
	}
	return before + "'…" + after
}
