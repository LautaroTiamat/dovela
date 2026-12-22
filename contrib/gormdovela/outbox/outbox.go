// Package outbox keeps the outbox and the inbox of package dovela/messaging
// in the database of a GORM application. It is contrib/sqldovela/outbox,
// reaching the database through gormdovela.Conn and gormdovela.WithinTx, so
// messages belong to the unit of work of the context like every other
// change:
//
//	store, err := outbox.New(db)
//	if err != nil { ... }
//	if err := store.Migrate(ctx); err != nil { ... }
//	events := messaging.NewOutbox(store)
//
// The outbox statements run on GORM's connection, outside its callbacks:
// they are not part of the request trace. Their errors are still those of
// gormdovela (ErrUnavailable, ErrTransactionConflict), and a simulation
// cannot publish outside its transaction.
package outbox

import (
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/conn"
	sqloutbox "github.com/LautaroTiamat/dovela/contrib/sqldovela/outbox"
)

// New returns the store of db; the dialect comes from db's dialector
// (postgres, mysql, sqlserver or sqlite).
func New(db *gorm.DB, opts ...sqloutbox.Option) (*sqloutbox.Store, error) {
	if db == nil {
		return nil, fmt.Errorf("outbox: New needs a *gorm.DB")
	}
	var d sqloutbox.Dialect
	switch name := db.Dialector.Name(); name {
	case "postgres":
		d = sqloutbox.Postgres
	case "mysql":
		d = sqloutbox.MySQL
	case "sqlserver":
		d = sqloutbox.SQLServer
	case "sqlite":
		d = sqloutbox.SQLite
	default:
		return nil, fmt.Errorf("outbox: the dialect %q is not supported", name)
	}
	handle, tx := conn.Open(db, errOutsideSimulation)
	return sqloutbox.NewWith(handle, tx, d, opts...)
}

var errOutsideSimulation = errors.New("outbox: a simulation reached the outbox outside its transaction, so the message would not be rolled back: " +
	"add a simulator for its database (gormdovela.Setup does)")
