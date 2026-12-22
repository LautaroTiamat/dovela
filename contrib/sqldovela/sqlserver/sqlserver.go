// Package sqlserver connects a Dovela service to Microsoft SQL Server through
// database/sql and go-mssqldb. Its Settings read the connection from the
// environment and build the sqldovela.Source, with TLS on by default and
// stricter rules in production. They are those of gormdovela/sqlserver, so
// the same environment serves both:
//
//	type Config struct {
//		dovela.Settings
//		DB   sqlserver.Settings
//		Pool sqldovela.Settings
//	}
//
//	src, err := cfg.DB.Source(cfg.Name)
//	if err != nil {
//		return err
//	}
//	db, err := sqldovela.Setup(svc, src, cfg.Pool)
//
// Queries use @p1, @p2… placeholders, or named ones with sql.Named.
package sqlserver

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/internal/elide"
)

// System is the name of SQL Server in traces and metrics.
const System = "sqlserver"

// Settings are the connection to SQL Server.
type Settings struct {
	// Host and Port are the address of the server.
	Host string `env:"DB_HOST" required:"true"`
	Port int    `env:"DB_PORT" default:"1433" min:"1" max:"65535"`
	// Name is the database, and User the login that opens it.
	Name string `env:"DB_NAME" required:"true"`
	User string `env:"DB_USER" required:"true"`
	// Password may come from a file named by DB_PASSWORD_FILE.
	Password string `env:"DB_PASSWORD" secret:"true" required:"true"`
	// Encrypt is the TLS mode: strict, true, false or disable. Production
	// requires true or strict.
	Encrypt string `env:"DB_ENCRYPT" default:"true" oneof:"strict|true|false|disable"`
	// TrustServerCertificate skips the validation of the server certificate:
	// local development only, refused in production (use CACertFile).
	TrustServerCertificate bool `env:"DB_TRUST_SERVER_CERTIFICATE"`
	// CACertFile is the CA that validates the server certificate: a .pem or
	// .der file (the driver picks the format by the extension).
	CACertFile string `env:"DB_CA_CERT_FILE"`
	// HostNameInCertificate is the name expected in the certificate, when it
	// differs from Host.
	HostNameInCertificate string `env:"DB_HOSTNAME_IN_CERTIFICATE"`
	// ConnectTimeout bounds dialing and logging in.
	ConnectTimeout time.Duration `env:"DB_CONNECT_TIMEOUT" default:"10s" min:"1s"`
}

// Check refuses a CA file the driver cannot read, in every environment, and
// connections without a validated TLS certificate in production. dovela.Run
// calls it.
func (s Settings) Check(st dovela.Settings) error {
	es := st.Language == "es"
	var errs []error
	// go-mssqldb reads the CA by its extension and refuses any other one, such
	// as .crt, but only when it first connects: say so at startup instead.
	if ext := strings.ToLower(filepath.Ext(s.CACertFile)); s.CACertFile != "" && ext != ".pem" && ext != ".der" {
		if es {
			errs = append(errs, errors.New("DB_CA_CERT_FILE debe terminar en .pem (texto) o .der (binario): el driver de SQL Server elige el formato por la extensión"))
		} else {
			errs = append(errs, errors.New("DB_CA_CERT_FILE must end in .pem (text) or .der (binary): the SQL Server driver picks the format by the extension"))
		}
	}
	if !st.Production() {
		return errors.Join(errs...)
	}
	if s.Encrypt != "true" && s.Encrypt != "strict" {
		if es {
			errs = append(errs, errors.New("en producción DB_ENCRYPT debe ser true o strict"))
		} else {
			errs = append(errs, errors.New("DB_ENCRYPT must be true or strict in production"))
		}
	}
	if s.TrustServerCertificate {
		if es {
			errs = append(errs, errors.New("en producción DB_TRUST_SERVER_CERTIFICATE debe ser false (usar DB_CA_CERT_FILE)"))
		} else {
			errs = append(errs, errors.New("DB_TRUST_SERVER_CERTIFICATE must be false in production (use DB_CA_CERT_FILE)"))
		}
	}
	return errors.Join(errs...)
}

// DSN returns the connection string of go-mssqldb. It contains the password:
// never log it. The user and the password are escaped, so characters such as
// @, : or / cannot break the string or add parameters. appName names the
// session in sys.dm_exec_sessions, which helps the DBA find the service.
func (s Settings) DSN(appName string) string {
	timeout := s.ConnectTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	port := s.Port
	if port == 0 {
		port = 1433
	}
	encrypt := s.Encrypt
	if encrypt == "" {
		encrypt = "true"
	}
	q := url.Values{}
	q.Set("database", s.Name)
	q.Set("encrypt", encrypt)
	q.Set("TrustServerCertificate", strconv.FormatBool(s.TrustServerCertificate))
	if s.CACertFile != "" {
		q.Set("certificate", s.CACertFile)
	}
	if s.HostNameInCertificate != "" {
		q.Set("hostNameInCertificate", s.HostNameInCertificate)
	}
	if appName != "" {
		q.Set("app name", appName)
	}
	// NewConnector bounds the login with it too. Not "connection timeout": the
	// driver applies that one to every read of the connection, so it would cut
	// the statements that take longer.
	q.Set("dial timeout", strconv.Itoa(max(1, int(timeout.Seconds()))))
	u := url.URL{
		Scheme:   "sqlserver",
		User:     url.UserPassword(s.User, s.Password),
		Host:     net.JoinHostPort(s.Host, strconv.Itoa(port)),
		RawQuery: q.Encode(),
	}
	return u.String()
}

// Source returns the database for sqldovela.Open or sqldovela.Setup. It
// fails if the settings cannot form a connection string; the error never
// contains the password.
func (s Settings) Source(appName string) (sqldovela.Source, error) {
	c, err := NewConnector(s.DSN(appName))
	if err != nil {
		return sqldovela.Source{}, fmt.Errorf("sqlserver: the connection settings are not valid: %s", redact(err.Error(), s.Password))
	}
	return sqldovela.Source{Connector: c, System: System, Unavailable: Unavailable, Conflict: Conflict, ErrorText: ErrorText}, nil
}

func redact(msg, password string) string {
	if password == "" {
		return msg
	}
	msg = strings.ReplaceAll(msg, url.QueryEscape(password), "xxxxx")
	return strings.ReplaceAll(msg, password, "xxxxx")
}

// transient are the SQL Server error numbers that mean the database is not
// available for a while, as opposed to an error of the statement.
var transient = map[int32]bool{
	233:   true, // no process is on the other end of the connection
	942:   true, // the database is offline
	952:   true, // the database is in transition
	4060:  true, // cannot open the database (for example while it recovers)
	4063:  true, // cannot open the database requested by the login (server starting)
	10053: true, // connection aborted (transport)
	10054: true, // connection reset by the server
	10060: true, // connection timed out
	40197: true, // Azure SQL: error processing the request, retry
	40501: true, // Azure SQL: the service is busy
	40613: true, // Azure SQL: the database is not available
}

// Unavailable reports whether err is a SQL Server error that means the
// database is not available for now (offline, recovering, starting, busy),
// or that its connection broke in the middle of an answer (an invalid TDS
// stream, such as a cancellation the server never confirmed because it
// stopped answering). Wrong credentials are not, unless the same credentials
// logged in before (see NewConnector).
func Unavailable(err error) bool {
	var it *inTransitionError
	if errors.As(err, &it) {
		return true
	}
	var broken mssql.StreamError
	if errors.As(err, &broken) {
		return true
	}
	// A failed login carries several errors (for example 4060 then 18456) and
	// the driver reports the last one, so every one is checked. 18456 alone
	// (wrong credentials) is not transient.
	var me mssql.Error
	if errors.As(err, &me) {
		if transient[me.Number] {
			return true
		}
		for _, e := range me.All {
			if transient[e.Number] {
				return true
			}
		}
		return false
	}
	var se interface{ SQLErrorNumber() int32 }
	return errors.As(err, &se) && transient[se.SQLErrorNumber()]
}

// conflicts are the SQL Server error numbers of a transaction aborted for a
// conflict with another one, which SQL Server rolled back.
var conflicts = map[int32]bool{
	1205: true, // chosen as the victim of a deadlock
	3960: true, // snapshot isolation: update conflict with another transaction
}

// Conflict reports whether err means that SQL Server aborted the transaction
// for a conflict with another one (a deadlock, or an update conflict under
// snapshot isolation) and rolled it back, so it may run again.
func Conflict(err error) bool {
	var me mssql.Error
	if errors.As(err, &me) {
		return conflicts[me.Number]
	}
	var se interface{ SQLErrorNumber() int32 }
	return errors.As(err, &se) && conflicts[se.SQLErrorNumber()]
}

// valueTemplate is a message of SQL Server that repeats a value: the text
// before the value, up to its opening quote or parenthesis, and the texts that
// follow it, closing quote or parenthesis first. SQL Server does not escape
// the quotes inside a value, so the value runs to the last of those texts, or
// to the end of the message.
type valueTemplate struct {
	start *regexp.Regexp
	ends  []string
}

var valueTemplates = []valueTemplate{
	// 2601, 2627: … The duplicate key value is (alice@example.com).
	{regexp.MustCompile(`The duplicate key value is \(`), []string{")."}},
	// 2628: … column 'name'. Truncated value: 'O'Brien'.
	{regexp.MustCompile(`Truncated value: '`), []string{"'."}},
	// 245: Conversion failed when converting the varchar value '…' to data
	// type int. 248: The conversion of the varchar value '…' overflowed an int
	// column. That value may come from any row the statement read, not only
	// from its arguments.
	{regexp.MustCompile(`(?i)\bvalue '`), []string{"' to data type ", "' overflowed "}},
}

// ErrorText is the text of err for logs and traces, without the values that
// SQL Server repeats in some messages, such as the key of a duplicate or the
// value of a failed conversion.
func ErrorText(err error) string {
	msg := err.Error()
	// The template that starts first: the start of another one may be part
	// of the value.
	var first []int
	var ends []string
	for _, t := range valueTemplates {
		if loc := t.start.FindStringIndex(msg); loc != nil && (first == nil || loc[0] < first[0]) {
			first, ends = loc, t.ends
		}
	}
	if first == nil {
		return msg
	}
	before, after, ok := elide.Split(msg, first[1]-1, ends...)
	if !ok {
		// Without the text that follows the value, the rest may be the value.
		return before + "(…)"
	}
	return before + "(…)" + after[1:]
}
