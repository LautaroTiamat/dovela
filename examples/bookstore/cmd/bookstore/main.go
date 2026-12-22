// Command bookstore runs the Dovela example application.
//
// dovela.Run reads the configuration from the environment: the variables of
// dovela.Settings (HTTP_PORT, API_KEYS, DOCS_ACCESS_KEY, DOCS_SIMULATION…;
// see docs/CONFIGURATION.md), the pool of gormdovela.Settings
// (DB_MAX_OPEN_CONNS…), the messages of wsdovela.Settings
// (WS_MAX_MESSAGE_BYTES…), and:
//
//	BOOKSTORE_DB  SQLite database file (default "bookstore.db")
package main

//go:generate go tool dovela generate

import (
	"github.com/glebarez/sqlite"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/wsdovela"
	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/adapters/store"
	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/domain"
	"github.com/LautaroTiamat/dovela/examples/bookstore/internal/dovelagen"
	"github.com/LautaroTiamat/dovela/live"
)

type config struct {
	dovela.Settings
	Pool      gormdovela.Settings
	WebSocket wsdovela.Settings
	// DB is the SQLite database file.
	DB string `env:"BOOKSTORE_DB" default:"bookstore.db"`
}

func main() {
	cfg := config{
		Settings: dovela.Settings{Name: "bookstore"},
		// SQLite allows one writer: one connection avoids "database is locked".
		Pool: gormdovela.Settings{MaxOpenConns: 1, MaxIdleConns: 1},
	}
	dovela.Run(&cfg, cfg.start)
}

// start opens the database (with a readiness check, and the simulator while
// the docs offer simulations: never in production) and builds the server.
func (c *config) start(svc *dovela.Service) (*dovela.Server, error) {
	db, err := gormdovela.Setup(svc, sqlite.Open(c.DB), c.Pool)
	if err != nil {
		return nil, err
	}
	if err := db.AutoMigrate(store.Models()...); err != nil {
		return nil, err
	}
	if err := wsdovela.Setup(svc, c.WebSocket); err != nil {
		return nil, err
	}
	hub := live.NewHub[domain.StockChange](live.WithLogger(svc.Logger))
	svc.OnStop(hub.Close)
	return dovelagen.New(dovelagen.Deps{DB: db, Hub: hub}, svc.Options()...)
}
