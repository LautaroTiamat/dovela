// Package queue runs the background jobs of a GORM application from a table of
// its own database. It is contrib/sqldovela/queue, reaching the database
// through gormdovela.Conn and gormdovela.WithinTx:
//
//	jobs, err := queue.New(db, c.Queue, sqlqueue.WithLogger(svc.Logger))
//	if err != nil { ... }
//	if err := jobs.Migrate(ctx); err != nil { ... }
//	worker, err := messaging.NewConsumer(jobs, "shop", routes, messaging.WithInbox(jobs))
//
// Its statements run on GORM's connection, outside its callbacks: they are not
// part of any trace. Their errors are still those of gormdovela
// (ErrUnavailable, ErrTransactionConflict), and a simulation cannot publish
// outside its transaction.
package queue

import (
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/conn"
	sqlqueue "github.com/LautaroTiamat/dovela/contrib/sqldovela/queue"
)

// New returns the queue of db; the dialect comes from db's dialector
// (postgres, mysql, sqlserver or sqlite).
func New(db *gorm.DB, s sqlqueue.Settings, opts ...sqlqueue.Option) (*sqlqueue.Queue, error) {
	if db == nil {
		return nil, errors.New("queue: New needs a *gorm.DB")
	}
	var d sqlqueue.Dialect
	switch name := db.Dialector.Name(); name {
	case "postgres":
		d = sqlqueue.Postgres
	case "mysql":
		d = sqlqueue.MySQL
	case "sqlserver":
		d = sqlqueue.SQLServer
	case "sqlite":
		d = sqlqueue.SQLite
	default:
		return nil, fmt.Errorf("queue: the dialect %q is not supported", name)
	}
	handle, tx := conn.Open(db, errOutsideSimulation)
	return sqlqueue.NewWith(handle, tx, d, s, opts...)
}

var errOutsideSimulation = errors.New("queue: a simulation reached the queue outside its transaction, so the job would not be rolled back: " +
	"add a simulator for its database (gormdovela.Setup does)")
