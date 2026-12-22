// Package mysql connects a Dovela service to MySQL or MariaDB through GORM.
// Its Settings are those of sqldovela/mysql: they read the connection from the
// environment, with verified TLS by default and required in production, and
// build the GORM dialector:
//
//	type Config struct {
//		dovela.Settings
//		DB   mysql.Settings
//		Pool gormdovela.Settings
//	}
//
//	dialector, err := cfg.DB.Dialector(cfg.Name)
//	if err != nil {
//		return err
//	}
//	db, err := gormdovela.Setup(svc, dialector, cfg.Pool)
//
// With this package imported, databases opened by gormdovela.Open or
// gormdovela.Setup also recognize MySQL's own "not available for now" errors
// (shutting down, offline, too many connections) and return
// gormdovela.ErrUnavailable (503) for them. MySQL 8.0 or later and MariaDB
// 10.5 or later are supported.
package mysql

import (
	"database/sql"
	"fmt"

	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	sqlmysql "github.com/LautaroTiamat/dovela/contrib/sqldovela/mysql"
)

func init() {
	outage.Register("mysql", sqlmysql.Unavailable)
	outage.RegisterConflict("mysql", sqlmysql.Conflict)
	outage.RegisterText("mysql", sqlmysql.ErrorText)
}

// Settings are the connection to MySQL or MariaDB; see sqldovela/mysql.
type Settings struct {
	sqlmysql.Settings
}

// Dialector returns the GORM dialector for these settings, for
// gormdovela.Open or gormdovela.Setup. appName is sent as the program_name
// connection attribute. It fails when the CA file cannot be read. The
// dialector does not connect: a database that is down at start is reported
// by the readiness check.
func (s Settings) Dialector(appName string) (gorm.Dialector, error) {
	cfg, err := s.Config(appName)
	if err != nil {
		return nil, err
	}
	c, err := sqlmysql.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("mysql: %w", err)
	}
	return gormmysql.New(gormmysql.Config{
		Conn:      sql.OpenDB(c),
		DSNConfig: cfg,
		// Asking the server its version at start would make a database
		// that is down a start failure.
		SkipInitializeWithVersion: true,
	}), nil
}
