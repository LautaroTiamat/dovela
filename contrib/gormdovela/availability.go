package gormdovela

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/trace"
)

// ErrUnavailable is the error of a statement or transaction that failed
// because the database cannot be reached: it is down, restarting, or the
// network failed. The request is answered 503 Service Unavailable with
// Retry-After, so clients retry instead of treating it as a final error. The
// original error is kept for the logs.
//
// A COMMIT, or a statement that may write outside a transaction (Create,
// Update, Delete, Exec, or a Raw query such as INSERT … RETURNING), is an
// exception: if the connection breaks after it was sent, the server may have
// applied it, and a retry could apply it twice. Its error becomes
// ErrUnavailable only when the statement certainly never reached the server
// (the connection could not be opened, or the driver reported
// driver.ErrBadConn); otherwise it is returned as it is and the request is
// answered 500. Reads, BEGIN, and writes inside a transaction (which the
// server rolls back when the connection breaks) keep the rule above.
//
// Databases opened with Open or Setup return it; Instrument alone does not.
var ErrUnavailable = fault.Unavailable("database_unavailable", "The database is not available right now. Retry in a few seconds.")

// unavailableRetry is the Retry-After suggested to clients.
const unavailableRetry = 5 * time.Second

// ErrTransactionConflict is the error of a statement or transaction that the
// server aborted because it conflicted with another one running at the same
// time: it was chosen as the victim of a deadlock, or it could not be
// serialized. The server rolled the whole transaction back, so nothing of it
// was applied, even when the statement was a COMMIT or a write outside a
// transaction: the request is answered 503 Service Unavailable with
// Retry-After: 1, and running it again usually succeeds. The original error is
// kept for the logs. A conflict is not a failure of the port for the circuit
// breakers: it says nothing about the health of the database.
//
// The dialect packages (gormdovela/sqlserver, gormdovela/postgres and
// gormdovela/mysql) recognize the errors: SQL Server's 1205 and 3960,
// PostgreSQL's 40001 and 40P01, and MySQL's 1213. Databases opened with Open
// or Setup return it; Instrument alone does not.
//
// It has the code of sqldovela.ErrTransactionConflict, so either matches the
// other.
var ErrTransactionConflict = fault.Unavailable("transaction_conflict", "The request conflicted with another one running at the same time. Retry it in a moment.")

// conflictRetry is the Retry-After suggested after a conflict.
const conflictRetry = time.Second

const availabilityCallback = "gormdovela:availability"

// watchAvailability makes every statement that fails because the database
// cannot be reached return ErrUnavailable; a write whose outcome is unknown
// keeps its error (see ErrUnavailable).
func watchAvailability(db *gorm.DB) error {
	cb := db.Callback()
	if cb.Query().Get(availabilityCallback) != nil {
		return nil
	}
	dialect := db.Dialector.Name()
	read := func(tx *gorm.DB) { tx.Error = unavailable(contextOf(tx), dialect, tx.Error) }
	write := func(tx *gorm.DB) {
		if tx.Error != nil && inDoubt(tx) {
			tx.Error = unavailableWrite(contextOf(tx), dialect, tx.Error)
			return
		}
		tx.Error = unavailable(contextOf(tx), dialect, tx.Error)
	}
	// Query runs Raw(…).Find and Take, and Row runs Raw(…).Row, Rows and Scan:
	// either may be INSERT … RETURNING.
	row := func(tx *gorm.DB) {
		if tx.Error != nil && tx.Statement != nil {
			// Without SQL yet, nothing was sent.
			sql := tx.Statement.SQL.String()
			if op, _ := trace.DescribeSQL(sql); sql != "" && op != "select" && op != "show" && op != "values" {
				write(tx)
				return
			}
		}
		read(tx)
	}
	for _, r := range []struct {
		register func(string, func(*gorm.DB)) error
		fn       func(*gorm.DB)
	}{
		{cb.Create().After("*").Register, write},
		{cb.Query().After("*").Register, row},
		{cb.Update().After("*").Register, write},
		{cb.Delete().After("*").Register, write},
		{cb.Row().After("*").Register, row},
		{cb.Raw().After("*").Register, write},
	} {
		if err := r.register(availabilityCallback, r.fn); err != nil {
			return err
		}
	}
	return nil
}

// inDoubt reports whether a failed write may have been applied without its
// outcome being known: it did not run in a transaction (which the server
// rolls back when the connection breaks), or it ran in the implicit
// transaction GORM opens around a single write when SkipDefaultTransaction is
// off, whose COMMIT may be what failed.
func inDoubt(tx *gorm.DB) bool {
	if _, ok := tx.InstanceGet("gorm:started_transaction"); ok {
		return true
	}
	if tx.Statement == nil {
		return true
	}
	committer, ok := tx.Statement.ConnPool.(gorm.TxCommitter)
	return !ok || committer == nil
}

// watched reports whether db translates outages (it was opened by Open).
func watched(db *gorm.DB) bool {
	return db.Callback().Query().Get(availabilityCallback) != nil
}

// contextOf is the context a statement ran with.
func contextOf(tx *gorm.DB) context.Context {
	if tx.Statement == nil || tx.Statement.Context == nil {
		return context.Background()
	}
	return tx.Statement.Context
}

// unavailable turns an outage error into ErrUnavailable, a conflict with
// another transaction into ErrTransactionConflict, and leaves any other error
// as it is. ctx is the context of the statement.
func unavailable(ctx context.Context, dialect string, err error) error {
	if c, ok := conflicted(dialect, err); ok {
		return c
	}
	if err == nil || errors.Is(err, ErrUnavailable) || !outage.Down(ctx, dialect, err) {
		return err
	}
	return ErrUnavailable.WithRetryAfter(unavailableRetry).Wrap(err)
}

// conflicted returns ErrTransactionConflict for an error of a transaction
// the server aborted for a conflict with another one, and reports whether err
// is such an error.
func conflicted(dialect string, err error) (error, bool) {
	switch {
	case err == nil:
		return nil, false
	case errors.Is(err, ErrTransactionConflict):
		return err, true
	case outage.Conflict(dialect, err):
		return ErrTransactionConflict.WithRetryAfter(conflictRetry).Wrap(err), true
	}
	return nil, false
}

// unavailableWrite is unavailable for a COMMIT or a write outside a
// transaction: the error becomes ErrUnavailable only when the statement
// certainly never reached the server, since otherwise the server may have
// applied it and a retry could apply it twice. A conflict is never in doubt:
// the server rolled the transaction back.
func unavailableWrite(ctx context.Context, dialect string, err error) error {
	if c, ok := conflicted(dialect, err); ok {
		return c
	}
	if err == nil || errors.Is(err, ErrUnavailable) || !outage.NotSent(ctx, dialect, err) {
		return err
	}
	return ErrUnavailable.WithRetryAfter(unavailableRetry).Wrap(err)
}
