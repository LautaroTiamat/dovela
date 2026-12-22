// Package postgres connects a Dovela service to PostgreSQL through GORM. Its
// Settings are those of sqldovela/postgres: they read the connection from the
// environment, with verified TLS by default and required in production, and
// build the GORM dialector:
//
//	type Config struct {
//		dovela.Settings
//		DB   postgres.Settings
//		Pool gormdovela.Settings
//	}
//
//	db, err := gormdovela.Setup(svc, cfg.DB.Dialector(cfg.Name), cfg.Pool)
//
// With this package imported, databases opened by gormdovela.Open or
// gormdovela.Setup also recognize PostgreSQL's own "not available for now"
// errors (starting, shutting down, too many connections) and return
// gormdovela.ErrUnavailable (503) for them.
package postgres

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	gormpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	sqlpostgres "github.com/LautaroTiamat/dovela/contrib/sqldovela/postgres"
)

func init() {
	outage.Register("postgres", sqlpostgres.Unavailable)
	outage.RegisterConflict("postgres", sqlpostgres.Conflict)
	outage.RegisterText("postgres", sqlpostgres.ErrorText)
	outage.RegisterConnect("postgres", func(err error) bool {
		var ce *pgconn.ConnectError
		return errors.As(err, &ce)
	})
}

// Settings are the connection to PostgreSQL; see sqldovela/postgres.
type Settings struct {
	sqlpostgres.Settings
}

// Dialector returns the GORM dialector for these settings, for
// gormdovela.Open or gormdovela.Setup. appName names the session in
// pg_stat_activity.
func (s Settings) Dialector(appName string) gorm.Dialector {
	return gormpostgres.Open(s.DSN(appName))
}
