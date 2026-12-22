package sqlserver

import (
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	sqlserver "github.com/LautaroTiamat/dovela/contrib/sqldovela/sqlserver"
)

// With this package imported, databases opened by gormdovela.Open or
// gormdovela.Setup also recognize SQL Server's own "not available for now"
// errors and return gormdovela.ErrUnavailable (503) for them. The error
// numbers are those of sqldovela/sqlserver. Deadlocks and snapshot update
// conflicts return gormdovela.ErrTransactionConflict.
func init() {
	outage.Register("sqlserver", down)
	outage.RegisterConflict("sqlserver", sqlserver.Conflict)
	outage.RegisterText("sqlserver", sqlserver.ErrorText)
}

func down(err error) bool { return sqlserver.Unavailable(err) }
