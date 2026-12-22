// Package sqlserver connects a Dovela service to Microsoft SQL Server through
// GORM. Its Settings read the connection from the environment and build the
// GORM dialector, with TLS on by default and stricter rules in production:
//
//	type Config struct {
//		dovela.Settings
//		DB   sqlserver.Settings
//		Pool gormdovela.Settings
//	}
//
//	db, err := gormdovela.Setup(svc, cfg.DB.Dialector(cfg.Name), cfg.Pool)
package sqlserver

import (
	"database/sql"
	"errors"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gormsqlserver "gorm.io/driver/sqlserver"
	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela"
	sqlsrv "github.com/LautaroTiamat/dovela/contrib/sqldovela/sqlserver"
)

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
	// The connector bounds the login with it too. Not "connection timeout": the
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

// Dialector returns the GORM dialector for these settings, for
// gormdovela.Open or gormdovela.Setup. Its connections wait out the seconds
// in which SQL Server turns logins away while the database changes state
// (see sqldovela/sqlserver.NewConnector).
func (s Settings) Dialector(appName string) gorm.Dialector {
	dsn := s.DSN(appName)
	c, err := sqlsrv.NewConnector(dsn)
	if err != nil {
		return gormsqlserver.Open(dsn) // gorm.Open reports the error
	}
	return gormsqlserver.New(gormsqlserver.Config{DSN: dsn, Conn: sql.OpenDB(c)})
}
