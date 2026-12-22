// Command bookstore-sql runs the Dovela example application on database/sql.
//
// dovela.Run reads the configuration from the environment: the variables of
// dovela.Settings (HTTP_PORT, API_KEYS, DOCS_ACCESS_KEY, DOCS_SIMULATION…;
// see docs/CONFIGURATION.md), the pool of sqldovela.Settings
// (DB_MAX_OPEN_CONNS…), the relay of messaging.RelaySettings (OUTBOX_*), and:
//
//	BOOKSTORE_DB  SQLite database file (default "bookstore.db")
//	REDIS_URL     redis:// URL of a Redis or Valkey server: the relay publishes
//	              the outbox (books.sold) to its streams (STREAMS_*); without
//	              it messages wait in the outbox
package main

//go:generate go tool dovela generate

import (
	_ "modernc.org/sqlite"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/redisdovela"
	"github.com/LautaroTiamat/dovela/contrib/redisdovela/streams"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/outbox"
	"github.com/LautaroTiamat/dovela/examples/bookstoresql/internal/adapters/store"
	"github.com/LautaroTiamat/dovela/examples/bookstoresql/internal/dovelagen"
	"github.com/LautaroTiamat/dovela/messaging"
)

type config struct {
	dovela.Settings
	Pool sqldovela.Settings
	// DB is the SQLite database file.
	DB      string `env:"BOOKSTORE_DB" default:"bookstore.db"`
	Redis   redisdovela.Settings
	Streams streams.Settings
	Outbox  messaging.RelaySettings
}

func main() {
	cfg := config{
		Settings: dovela.Settings{Name: "bookstore"},
		// SQLite allows one writer: one connection avoids "database is locked".
		Pool: sqldovela.Settings{MaxOpenConns: 1, MaxIdleConns: 1},
	}
	dovela.Run(&cfg, cfg.start)
}

// start opens the database (with a readiness check, and the simulator while
// the docs offer simulations: never in production), relays the outbox when
// REDIS_URL is set, and builds the server.
func (c *config) start(svc *dovela.Service) (*dovela.Server, error) {
	ctx := svc.Context()
	src := sqldovela.Source{Driver: "sqlite", DSN: "file:" + c.DB + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"}
	db, err := sqldovela.Setup(svc, src, c.Pool)
	if err != nil {
		return nil, err
	}
	if err := store.Migrate(ctx, db); err != nil {
		return nil, err
	}
	events, err := outbox.New(db, outbox.SQLite)
	if err != nil {
		return nil, err
	}
	if err := events.Migrate(ctx); err != nil {
		return nil, err
	}
	// The Redis settings the service reads (shared rate limits, docs state, key
	// revocation) apply; without REDIS_URL, Setup does nothing.
	if _, err := redisdovela.Setup(svc, c.Redis); err != nil {
		return nil, err
	}
	if c.Redis.Enabled() {
		broker, err := streams.Setup(svc, c.Redis, c.Streams)
		if err != nil {
			return nil, err
		}
		svc.Use(dovela.WithTransport(messaging.NewRelay(events, broker, c.Outbox, messaging.WithRelayLogger(svc.Logger))))
	}
	return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
}
