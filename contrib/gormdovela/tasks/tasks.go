// Package tasks keeps the state of the scheduled tasks of package
// dovela/schedule, and their last runs, in the database of a GORM
// application. It is contrib/sqldovela/tasks, reaching the database through
// gormdovela.Conn and gormdovela.WithinTx:
//
//	store, err := tasks.New(db)
//	if err != nil { ... }
//	if err := store.Migrate(ctx); err != nil { ... }
//	s := schedule.New(store, settings, schedule.WithLogger(svc.Logger))
//
// Its statements run on GORM's connection, outside its callbacks: they are not
// part of any trace. Their errors are still those of gormdovela
// (ErrUnavailable, ErrTransactionConflict).
package tasks

import (
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/conn"
	sqltasks "github.com/LautaroTiamat/dovela/contrib/sqldovela/tasks"
)

// New returns the store of db; the dialect comes from db's dialector
// (postgres, mysql, sqlserver or sqlite).
func New(db *gorm.DB, opts ...sqltasks.Option) (*sqltasks.Store, error) {
	if db == nil {
		return nil, errors.New("tasks: New needs a *gorm.DB")
	}
	var d sqltasks.Dialect
	switch name := db.Dialector.Name(); name {
	case "postgres":
		d = sqltasks.Postgres
	case "mysql":
		d = sqltasks.MySQL
	case "sqlserver":
		d = sqltasks.SQLServer
	case "sqlite":
		d = sqltasks.SQLite
	default:
		return nil, fmt.Errorf("tasks: the dialect %q is not supported", name)
	}
	handle, tx := conn.Open(db, errOutsideSimulation)
	return sqltasks.NewWith(handle, tx, d, opts...)
}

var errOutsideSimulation = errors.New("tasks: a simulation reached the scheduled tasks outside its transaction, so the change would not be rolled back: " +
	"add a simulator for their database (gormdovela.Setup does)")
