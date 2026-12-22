// Package postgres connects a Dovela service to PostgreSQL through
// database/sql and the pgx driver. Its Settings read the connection from the
// environment and build the sqldovela.Source, with verified TLS by default
// and required in production:
//
//	type Config struct {
//		dovela.Settings
//		DB   postgres.Settings
//		Pool sqldovela.Settings
//	}
//
//	src, err := cfg.DB.Source(cfg.Name)
//	if err != nil {
//		return err
//	}
//	db, err := sqldovela.Setup(svc, src, cfg.Pool)
//
// Queries use PostgreSQL's numbered placeholders: $1, $2…
package postgres

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/internal/elide"
)

// System is the name of PostgreSQL in traces and metrics.
const System = "postgres"

// Settings are the connection to PostgreSQL.
type Settings struct {
	// Host and Port are the address of the server.
	Host string `env:"DB_HOST" required:"true"`
	Port int    `env:"DB_PORT" default:"5432" min:"1" max:"65535"`
	// Name is the database, and User the login that opens it.
	Name string `env:"DB_NAME" required:"true"`
	User string `env:"DB_USER" required:"true"`
	// Password may come from a file named by DB_PASSWORD_FILE.
	Password string `env:"DB_PASSWORD" secret:"true" required:"true"`
	// SSLMode is libpq's sslmode. verify-full, the default, encrypts and
	// validates the certificate and the host name; production requires
	// verify-full or verify-ca.
	SSLMode string `env:"DB_SSLMODE" default:"verify-full" oneof:"disable|allow|prefer|require|verify-ca|verify-full"`
	// SSLRootCert is the CA that validates the server certificate; without
	// it the system's CAs are used.
	SSLRootCert string `env:"DB_SSL_ROOT_CERT"`
	// ConnectTimeout bounds dialing and logging in.
	ConnectTimeout time.Duration `env:"DB_CONNECT_TIMEOUT" default:"10s" min:"1s"`
}

// Check refuses connections without a validated certificate in production.
// dovela.Run calls it.
func (s Settings) Check(st dovela.Settings) error {
	if !st.Production() || s.SSLMode == "verify-full" || s.SSLMode == "verify-ca" {
		return nil
	}
	if st.Language == "es" {
		return errors.New("en producción DB_SSLMODE debe ser verify-full o verify-ca")
	}
	return errors.New("DB_SSLMODE must be verify-full or verify-ca in production")
}

// DSN returns the connection URL. It contains the password: never log it.
// Every part is escaped, so characters such as @, : or / cannot break the
// URL or add parameters. appName names the session in pg_stat_activity, which
// helps the DBA find the service.
func (s Settings) DSN(appName string) string {
	timeout := s.ConnectTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	port := s.Port
	if port == 0 {
		port = 5432
	}
	mode := s.SSLMode
	if mode == "" {
		mode = "verify-full"
	}
	q := url.Values{}
	q.Set("sslmode", mode)
	if s.SSLRootCert != "" {
		q.Set("sslrootcert", s.SSLRootCert)
	}
	if appName != "" {
		q.Set("application_name", appName)
	}
	q.Set("connect_timeout", strconv.Itoa(max(1, int(timeout.Seconds()))))
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(s.User, s.Password),
		Host:     net.JoinHostPort(s.Host, strconv.Itoa(port)),
		Path:     "/" + s.Name,
		RawQuery: q.Encode(),
	}
	return u.String()
}

// Source returns the database for sqldovela.Open or sqldovela.Setup. It
// fails if the settings cannot form a connection, for example when
// SSLRootCert cannot be read; the error never contains the password.
func (s Settings) Source(appName string) (sqldovela.Source, error) {
	cfg, err := pgx.ParseConfig(s.DSN(appName))
	if err != nil {
		return sqldovela.Source{}, errors.New("postgres: " + redact(err.Error(), s.Password))
	}
	return sqldovela.Source{
		Connector:   stdlib.GetConnector(*cfg),
		System:      System,
		Unavailable: Unavailable,
		Conflict:    Conflict,
		ErrorText:   ErrorText,
	}, nil
}

// redact removes the password from a message, in case a driver echoes it.
func redact(msg, password string) string {
	if password == "" {
		return msg
	}
	msg = strings.ReplaceAll(msg, url.QueryEscape(password), "xxxxx")
	msg = strings.ReplaceAll(msg, url.PathEscape(password), "xxxxx")
	return strings.ReplaceAll(msg, password, "xxxxx")
}

// unavailable are the SQLSTATE codes that mean the server is not available
// for a while, as opposed to an error of the statement. Class 08 (connection
// exception) is matched as a whole.
var unavailable = map[string]bool{
	"57P01": true, // admin_shutdown
	"57P02": true, // crash_shutdown
	"57P03": true, // cannot_connect_now (starting up, recovering)
	"53300": true, // too_many_connections
	"58030": true, // io_error
}

// Unavailable reports whether err is a PostgreSQL error that means the
// database is not available for now: it is shutting down, starting or
// recovering, it has no free connections, or the connection failed. A wrong
// password or a missing database is not.
func Unavailable(err error) bool {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return strings.HasPrefix(pe.Code, "08") || unavailable[pe.Code]
	}
	var ce *pgconn.ConnectError
	return errors.As(err, &ce)
}

// Conflict reports whether err means that PostgreSQL aborted the transaction
// for a conflict with another one and rolled it back, so it may run again: a
// serialization failure (40001) or a deadlock (40P01).
func Conflict(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "40001" || pe.Code == "40P01")
}

// encodeArg and encodeValue match pgx's own message for an argument it could
// not send, which quotes the argument: "failed to encode args[0]: unable to
// encode 4111111111111111 into binary format for int4 (OID 23): …". The
// message is cut where the value starts.
var (
	encodeArg   = regexp.MustCompile(`(?s)(failed to encode args\[\d+\]):.*`)
	encodeValue = regexp.MustCompile(`(?s)(unable to encode) .*`)
)

// elideQuoted cuts the value a data exception repeats, such as invalid input
// syntax for type integer: "4111 1111". PostgreSQL quotes the value without
// escaping the quotes inside it, so everything from the first double quote of
// the message to the last one goes (a quoted name of the template between
// them goes too), and everything after a single one.
func elideQuoted(msg string) string {
	from := strings.IndexByte(msg, '"')
	if from < 0 {
		return msg
	}
	before, after, ok := elide.Split(msg, from, `"`)
	if !ok {
		return before + `"…"`
	}
	return before + `"…` + after
}

// ErrorText is the text of err for logs and traces. Data exceptions (class 22,
// such as invalid input syntax) repeat the value that failed; it is left out.
// So is the argument in pgx's message for an argument it could not encode
// (for example a number too large for an int4 column), an error raised before
// anything reaches the server. Details, which hold the values of a duplicate
// key, are never part of it.
func ErrorText(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		if strings.HasPrefix(pe.Code, "22") {
			return strings.Replace(err.Error(), pe.Message, elideQuoted(pe.Message), 1)
		}
		return err.Error()
	}
	msg := encodeArg.ReplaceAllString(err.Error(), "$1: (…)")
	return encodeValue.ReplaceAllString(msg, "$1 (…)")
}
