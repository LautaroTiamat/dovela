// Package gormdovela integrates GORM with Dovela.
//
// It provides the three pieces a Dovela application needs from its database
// layer:
//
//   - Conn binds a *gorm.DB to the request context, so every query joins the
//     unit of work (transaction) carried by that context. Dovela's analyzer
//     requires outbound adapters to start every query with Conn (rule DOV500);
//     that is what makes simulations provably safe.
//   - WithinTx implements a unit-of-work port: it runs a function inside a
//     transaction, or joins the one already in the context.
//   - Simulator lets the docs UI run endpoints inside a transaction that is
//     always rolled back, and Instrument records every SQL statement in the
//     request trace.
//
// A typical outbound adapter:
//
//	func (r *BookRepository) Save(ctx context.Context, b *domain.Book) error {
//		return gormdovela.Conn(ctx, r.db).Create(&bookModel{...}).Error
//	}
package gormdovela

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/trace"
)

// txKey identifies the unit of work of one database in a context, so a unit
// of work of one database never captures the queries of another. Every
// session of a *gorm.DB (WithContext, Session, Debug…) copies its
// configuration but shares its connection pool, so the pool names the
// database.
type txKey struct{ pool gorm.ConnPool }

func txOf(ctx context.Context, db *gorm.DB) *gorm.DB {
	if db == nil || db.Config == nil || ctx == nil {
		return nil
	}
	tx, _ := ctx.Value(txKey{db.ConnPool}).(*gorm.DB)
	return tx
}

// Conn returns the handle to use for a query made on behalf of ctx: the
// transaction of the unit of work in ctx if it belongs to db, db otherwise.
// Either way the handle carries ctx, so cancellation and deadlines apply.
func Conn(ctx context.Context, db *gorm.DB) *gorm.DB {
	if tx := txOf(ctx, db); tx != nil {
		return tx.WithContext(ctx)
	}
	return db.WithContext(ctx)
}

// InTx reports whether ctx carries a unit of work of db.
func InTx(ctx context.Context, db *gorm.DB) bool { return txOf(ctx, db) != nil }

// errOutsideSimulation refuses a statement or transaction that a simulation's
// rollback would not undo.
var errOutsideSimulation = errors.New("gormdovela: a simulation reached this database outside its transaction, " +
	"so the change would not be rolled back: query through gormdovela.Conn(ctx, db), " +
	"and add a simulator for every database (Setup does)")

// simulationGuard refuses, during a simulation, a statement that does not run
// in that simulation's transaction of its database (savepoints included).
func simulationGuard(db *gorm.DB) {
	st := db.Statement
	if st == nil || st.Context == nil || rendered(db) {
		return
	}
	if !dovela.Simulating(st.Context) {
		outsideSimulation(db)
		return
	}
	if tx := txOf(st.Context, db); tx == nil || st.ConnPool != tx.Statement.ConnPool {
		_ = db.AddError(errOutsideSimulation)
	}
}

// simulationState counts the simulations in progress on a database. It is
// kept as a plugin of the database, which its sessions and transactions
// share; guard adds it.
type simulationState struct {
	active atomic.Int32
	// warned is when the last statement outside a simulation was reported
	// (Unix nanoseconds).
	warned atomic.Int64
}

const simulationPlugin = "dovela:simulations"

func (*simulationState) Name() string              { return simulationPlugin }
func (*simulationState) Initialize(*gorm.DB) error { return nil }

// simulationsOf returns the simulationState of db, or nil before guard.
func simulationsOf(db *gorm.DB) *simulationState {
	s, _ := db.Config.Plugins[simulationPlugin].(*simulationState)
	return s
}

// warnInterval is the shortest time between two warnings about statements
// outside a simulation.
const warnInterval = time.Minute

// outsideSimulation reports, at most once per warnInterval, a statement that
// runs without a simulation while one is in progress on its database. It is
// not refused: other requests and background work may use the database at
// the same time. But a statement of the simulated request that lost the
// request's context (a query without WithContext, a goroutine with a context
// of its own) is committed, not rolled back, and only this warning shows it.
func outsideSimulation(db *gorm.DB) {
	s := simulationsOf(db)
	if s == nil || s.active.Load() == 0 || db.Logger == nil {
		return
	}
	now := time.Now().UnixNano()
	last := s.warned.Load()
	if last != 0 && now-last < int64(warnInterval) || !s.warned.CompareAndSwap(last, now) {
		return
	}
	db.Logger.Warn(db.Statement.Context, "gormdovela: a statement ran without the simulation's context while a simulation was in progress; "+
		"if it belongs to the simulated request, it was committed and not rolled back: pass the request's context to every query "+
		"(gormdovela.Conn(ctx, db)). Other requests or background work at the same time also cause this warning")
}

// guard registers simulationGuard before every kind of statement of db.
func guard(db *gorm.DB) error {
	if simulationsOf(db) == nil {
		if err := db.Use(new(simulationState)); err != nil {
			return fmt.Errorf("gormdovela: registering the simulations: %w", err)
		}
	}
	cb := db.Callback()
	if cb.Query().Get("dovela:simulation") != nil {
		return nil
	}
	err := errors.Join(
		cb.Create().Before("gorm:create").Register("dovela:simulation", simulationGuard),
		cb.Query().Before("gorm:query").Register("dovela:simulation", simulationGuard),
		cb.Update().Before("gorm:update").Register("dovela:simulation", simulationGuard),
		cb.Delete().Before("gorm:delete").Register("dovela:simulation", simulationGuard),
		cb.Row().Before("gorm:row").Register("dovela:simulation", simulationGuard),
		cb.Raw().Before("gorm:raw").Register("dovela:simulation", simulationGuard),
	)
	if err != nil {
		return fmt.Errorf("gormdovela: registering callbacks: %w", err)
	}
	return nil
}

// WithinTx runs fn inside a transaction of db and commits it if fn returns
// nil, rolling it back otherwise (also if fn panics). If ctx already carries a
// unit of work of db, fn joins it and the outer unit decides the outcome. With
// a database opened by Open or Setup, a transaction that cannot begin because
// the database cannot be reached returns ErrUnavailable; so does a COMMIT
// that certainly never reached the server. A COMMIT that failed after it was
// sent (the connection broke) is returned as it is, since the transaction may
// have been committed (see ErrUnavailable). The errors fn returns are returned
// as they are, except the server's own report of a conflict, which becomes
// ErrTransactionConflict.
//
// Use it to implement a unit-of-work port:
//
//	func (u *UnitOfWork) WithinTx(ctx context.Context, fn func(context.Context) error) error {
//		return gormdovela.WithinTx(ctx, u.db, fn)
//	}
func WithinTx(ctx context.Context, db *gorm.DB, fn func(ctx context.Context) error) error {
	if db == nil {
		return errors.New("gormdovela: WithinTx called with a nil *gorm.DB")
	}
	if InTx(ctx, db) {
		return fn(ctx)
	}
	if dovela.Simulating(ctx) {
		// No simulator covers db: a transaction of its own would commit.
		return errOutsideSimulation
	}
	var (
		fnErr error
		ran   bool
	)
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ran = true
		fnErr = fn(context.WithValue(ctx, txKey{db.ConnPool}, tx))
		return fnErr
	})
	if err == nil || !watched(db) {
		return err
	}
	dialect := db.Dialector.Name()
	if fnErr != nil {
		// Statements inside are translated already, but for a conflict the
		// server reports among the rows of Raw(…).Scan, after the callbacks. An
		// error fn chose for it stands.
		var chosen *fault.Error
		if !errors.As(err, &chosen) {
			if c, ok := conflicted(dialect, err); ok {
				return c
			}
		}
		return err
	}
	if ran {
		return unavailableWrite(ctx, dialect, err) // the COMMIT: its outcome may be unknown
	}
	return unavailable(ctx, dialect, err) // the BEGIN
}

// TxManager is a ready-made unit of work. Adapters can embed it or return it
// from a constructor of the outbound layer.
type TxManager struct {
	db *gorm.DB
}

// NewTxManager returns a unit of work backed by db.
func NewTxManager(db *gorm.DB) *TxManager { return &TxManager{db: db} }

// WithinTx runs fn inside a transaction; see the package-level WithinTx.
func (m *TxManager) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return WithinTx(ctx, m.db, fn)
}

type simulator struct {
	db    *gorm.DB
	err   error
	state *simulationState
}

// Simulator returns a dovela.Simulator that runs simulations inside a
// transaction of db which is always rolled back. During a simulation, a
// statement on db that is not in that transaction fails instead of being
// committed. Call it at startup, before db serves requests (Setup does):
//
//	srv, err := dovelagen.New(deps, dovela.WithSimulator(gormdovela.Simulator(db)), ...)
func Simulator(db *gorm.DB) dovela.Simulator {
	if db == nil {
		return simulator{}
	}
	err := guard(db)
	return simulator{db: db, err: err, state: simulationsOf(db)}
}

func (s simulator) BeginSimulation(ctx context.Context) (context.Context, func() error, error) {
	if s.db == nil {
		return nil, nil, errors.New("gormdovela: Simulator has a nil *gorm.DB")
	}
	if s.err != nil {
		return nil, nil, s.err
	}
	tx := s.db.WithContext(ctx).Begin()
	if tx.Error != nil {
		return nil, nil, fmt.Errorf("gormdovela: begin simulation: %w", tx.Error)
	}
	s.state.active.Add(1)
	rollback := sync.OnceValue(func() error {
		defer s.state.active.Add(-1)
		// The end of ctx (the reader closed the page) already rolled it back.
		if err := tx.Rollback().Error; err != nil && !(errors.Is(err, sql.ErrTxDone) && ctx.Err() != nil) {
			return fmt.Errorf("gormdovela: rollback simulation: %w", err)
		}
		return nil
	})
	return context.WithValue(ctx, txKey{s.db.ConnPool}, tx), rollback, nil
}

const startKey = "dovela:start"

// Instrument registers GORM callbacks that record every statement (SQL,
// arguments, rows, duration, error) in the trace of the request that ran it.
// Statements run outside a traced request cost one context lookup. Exporters
// attached with trace hooks (such as contrib/oteldovela) receive the
// statement and its duration, never its arguments or rows.
//
// Query arguments are recorded as values and shown in simulation results,
// which only authenticated docs users can see. For a SELECT the first rows it
// returned are recorded too (read from the destination it scanned into), so
// the docs show them as a table; values of columns whose names look like
// credentials (password, secret, token…) are replaced by trace.Redacted.
//
// Calling it again on the same database does nothing; Open already calls it.
func Instrument(db *gorm.DB) error {
	if db == nil {
		return errors.New("gormdovela: Instrument called with a nil *gorm.DB")
	}
	if err := guard(db); err != nil {
		return err
	}
	cb := db.Callback()
	if cb.Query().Get("dovela:before_select") != nil {
		return nil // already instrumented (Open does it)
	}
	err := errors.Join(
		cb.Create().Before("gorm:create").Register("dovela:before_insert", markStart),
		cb.Create().After("gorm:create").Register("dovela:after_insert", record("insert")),
		cb.Query().Before("gorm:query").Register("dovela:before_select", markStart),
		cb.Query().After("gorm:query").Register("dovela:after_select", recordRows),
		cb.Update().Before("gorm:update").Register("dovela:before_update", markStart),
		cb.Update().After("gorm:update").Register("dovela:after_update", record("update")),
		cb.Delete().Before("gorm:delete").Register("dovela:before_delete", markStart),
		cb.Delete().After("gorm:delete").Register("dovela:after_delete", record("delete")),
		cb.Row().Before("gorm:row").Register("dovela:before_row", markStart),
		cb.Row().After("gorm:row").Register("dovela:after_row", record("select")),
		cb.Raw().Before("gorm:raw").Register("dovela:before_raw", markStart),
		cb.Raw().After("gorm:raw").Register("dovela:after_raw", record("raw")),
	)
	if err != nil {
		return fmt.Errorf("gormdovela: registering callbacks: %w", err)
	}
	return nil
}

func markStart(db *gorm.DB) {
	if db.Statement == nil || db.Statement.Context == nil || !trace.Traced(db.Statement.Context) {
		return
	}
	db.InstanceSet(startKey, time.Now())
}

// recordRows records a SELECT run by Find, First, Take, Last, Count, Pluck…
// together with a sample of the rows it returned.
func recordRows(db *gorm.DB) { recordQuery(db, "select", true) }

func record(op string) func(*gorm.DB) {
	return func(db *gorm.DB) { recordQuery(db, op, false) }
}

func recordQuery(db *gorm.DB, op string, rows bool) {
	st := db.Statement
	if st == nil || st.Context == nil || !trace.Traced(st.Context) || rendered(db) {
		return
	}
	q := trace.Query{
		SQL:       st.SQL.String(),
		Args:      st.Vars,
		Rows:      db.RowsAffected,
		Err:       db.Error,
		Operation: op,
	}
	if v, ok := db.InstanceGet(startKey); ok {
		if t, ok := v.(time.Time); ok {
			q.Started, q.Duration = t, time.Since(t)
		}
	}
	if st.Table != "" {
		q.Tables = []string{st.Table}
	}
	if errors.Is(q.Err, gorm.ErrRecordNotFound) {
		q.Err = nil // a normal outcome, not a database failure
	}
	if db.Dialector != nil {
		q.System = db.Dialector.Name()
	}
	if q.Err != nil {
		q.Err = textError{text: outage.Text(q.System, q.Err), err: q.Err}
	}
	// Rows are shown only in simulations: exporters never receive them.
	if rows && q.Err == nil && trace.FromContext(st.Context) != nil {
		capture(db, &q)
	}
	trace.RecordQuery(st.Context, q)
}

// renderers are the GORM functions that run the query callbacks of a dry-run
// session only to build SQL text they never send: a subquery written into
// another statement, and ToSQL.
var renderers = map[string]bool{
	"gorm.io/gorm.(*Statement).AddVar": true,
	"gorm.io/gorm.(*DB).ToSQL":         true,
}

// rendered reports whether db is a statement GORM builds only for its text
// (see renderers): it never reaches the database, so it is not recorded and
// the simulation guard ignores it. A dry run the application asked for (a
// test that checks the SQL of an adapter) is still recorded. Statements that
// run pay nothing: only dry runs look at the call stack.
func rendered(db *gorm.DB) bool {
	if !db.DryRun {
		return false
	}
	var pcs [64]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs[:])])
	for {
		f, more := frames.Next()
		if renderers[f.Function] {
			return true
		}
		if !more {
			return false
		}
	}
}

// textError is a statement's error as traces and hooks show it: with the
// dialect's text, which leaves out the values a server repeats in some
// messages. errors.Is and errors.As still see the original.
type textError struct {
	text string
	err  error
}

func (e textError) Error() string { return e.text }
func (e textError) Unwrap() error { return e.err }
