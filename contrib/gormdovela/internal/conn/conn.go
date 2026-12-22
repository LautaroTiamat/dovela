// Package conn runs the statements of the stores of sqldovela (outbox, queue, tasks)
// on the connection of GORM.
package conn

import (
	"context"
	"database/sql"
	"time"

	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
)

// querier runs the statements of a store on GORM's connection with what
// gormdovela's callbacks, which they do not go through, add to the others:
// the guard of simulations and the errors of an outage or a conflict.
type querier struct {
	db      *gorm.DB
	pool    gorm.ConnPool
	outside error
}

// Open returns what a store needs to reach db: the handle of a context (its
// transaction or the pool), and how to run a transaction. outside is the
// error of a simulation that reaches the store outside its transaction.
func Open(db *gorm.DB, outside error) (func(ctx context.Context) sqldovela.Querier, func(ctx context.Context, fn func(context.Context) error) error) {
	return func(ctx context.Context) sqldovela.Querier {
			return querier{db: db, pool: gormdovela.Conn(ctx, db).Statement.ConnPool, outside: outside}
		}, func(ctx context.Context, fn func(context.Context) error) error {
			return gormdovela.WithinTx(ctx, db, fn)
		}
}

func (q querier) guard(ctx context.Context) error {
	if dovela.Simulating(ctx) && !gormdovela.InTx(ctx, q.db) {
		return q.outside
	}
	return nil
}

// translate returns the error gormdovela would return for a statement that
// failed with err. A write outside a transaction that may have reached the
// server keeps its error: its outcome is unknown.
func (q querier) translate(ctx context.Context, err error, write bool) error {
	if err == nil {
		return nil
	}
	d := q.db.Dialector.Name()
	if outage.Conflict(d, err) {
		return gormdovela.ErrTransactionConflict.WithRetryAfter(time.Second).Wrap(err)
	}
	down := outage.Down(ctx, d, err)
	if _, inTx := q.pool.(gorm.TxCommitter); write && !inTx {
		down = outage.NotSent(ctx, d, err)
	}
	if down {
		return gormdovela.ErrUnavailable.WithRetryAfter(5 * time.Second).Wrap(err)
	}
	return err
}

func (q querier) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := q.guard(ctx); err != nil {
		return nil, err
	}
	res, err := q.pool.ExecContext(ctx, query, args...)
	return res, q.translate(ctx, err, true)
}

func (q querier) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	if err := q.guard(ctx); err != nil {
		return nil, err
	}
	st, err := q.pool.PrepareContext(ctx, query)
	return st, q.translate(ctx, err, false)
}

func (q querier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := q.guard(ctx); err != nil {
		return nil, err
	}
	rows, err := q.pool.QueryContext(ctx, query, args...) //nolint:rowserrcheck,sqlclosecheck // the caller's
	return rows, q.translate(ctx, err, false)
}

func (q querier) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if q.guard(ctx) != nil {
		// A *sql.Row cannot carry another package's error: one that never runs.
		dead, cancel := context.WithCancel(ctx)
		cancel()
		ctx = dead
	}
	return q.pool.QueryRowContext(ctx, query, args...)
}
