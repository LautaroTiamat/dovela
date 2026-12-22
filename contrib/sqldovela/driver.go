//lint:file-ignore SA1019 the wrapper forwards the legacy driver interfaces, which the wrapped driver may still implement

package sqldovela

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/trace"
)

// sampleRows is how many returned rows are kept for a simulation's trace;
// trace applies its own, equal or lower, limits.
const sampleRows = 500

// instrumentation is what the wrapped driver needs to know about a database.
type instrumentation struct {
	system    string
	down      func(error) bool
	conflict  func(error) bool
	errorText func(error) string
	log       *slog.Logger
	slow      time.Duration

	// simulations counts the simulations in progress on the database, and
	// warned is when the last statement outside them was reported (Unix
	// nanoseconds).
	simulations atomic.Int32
	warned      atomic.Int64
}

// warnInterval is the shortest time between two warnings about statements
// outside a simulation.
const warnInterval = time.Minute

// outsideSimulation reports, at most once per warnInterval, a statement that
// runs without a simulation while one is in progress on the database. It is
// not refused: other requests and background work may use the database at
// the same time. But a statement of the simulated request that lost the
// request's context (a query without ctx, a goroutine with a context of its
// own) is committed, not rolled back, and only this warning shows it.
func (in *instrumentation) outsideSimulation(ctx context.Context) {
	if in.simulations.Load() == 0 {
		return
	}
	now := time.Now().UnixNano()
	last := in.warned.Load()
	if last != 0 && now-last < int64(warnInterval) || !in.warned.CompareAndSwap(last, now) {
		return
	}
	in.log.WarnContext(ctx, "sqldovela: a statement ran without the simulation's context while a simulation was in progress; "+
		"if it belongs to the simulated request, it was committed and not rolled back: pass the request's context to every query "+
		"(sqldovela.Conn(ctx, db) with ExecContext or QueryContext). Other requests or background work at the same time also cause this warning",
		"db.system", in.system)
}

// translate turns an error that means "the database cannot be reached" into
// ErrUnavailable, a conflict with another transaction into
// ErrTransactionConflict, and leaves any other error as it is. It serves
// connections, BEGIN, reads and statements in a transaction; COMMIT and writes
// outside a transaction use translateWrite. The sentinel errors database/sql
// compares with == are never wrapped.
func (in *instrumentation) translate(err error) error {
	if in.untouched(err) {
		return err
	}
	if in.conflicted(err) {
		return ErrTransactionConflict.WithRetryAfter(conflictRetry).Wrap(err)
	}
	if !unreachable(err, in.down) {
		return err
	}
	return ErrUnavailable.WithRetryAfter(unavailableRetry).Wrap(err)
}

// untouched reports the errors that are returned as they are: none, the
// sentinels database/sql compares with ==, and errors already translated.
func (in *instrumentation) untouched(err error) bool {
	return err == nil || err == driver.ErrSkip || err == driver.ErrRemoveArgument || err == io.EOF ||
		errors.Is(err, ErrUnavailable) || errors.Is(err, ErrTransactionConflict)
}

// conflicted reports whether the server aborted the transaction for a
// conflict with another one and rolled it back.
func (in *instrumentation) conflicted(err error) bool {
	return in.conflict != nil && in.conflict(err)
}

// translateWrite is translate for a failure whose outcome is unknown: a
// COMMIT, or a statement that may write outside a transaction. When the
// connection breaks after the statement was sent, the server may have applied
// it, and a 503 would invite the client to repeat a request that perhaps
// succeeded. So the error becomes ErrUnavailable only when the statement
// certainly never reached the server (see notSent); otherwise it is returned
// as it is and the request fails with 500. A conflict is never in doubt: the
// server rolled the transaction back, so it becomes ErrTransactionConflict.
func (in *instrumentation) translateWrite(err error) error {
	if in.untouched(err) {
		return err
	}
	if in.conflicted(err) {
		return ErrTransactionConflict.WithRetryAfter(conflictRetry).Wrap(err)
	}
	if !notSent(err) {
		return err
	}
	return ErrUnavailable.WithRetryAfter(unavailableRetry).Wrap(err)
}

// text is the error message to log and trace.
func (in *instrumentation) text(err error) string {
	if in.errorText != nil {
		if s := in.errorText(err); s != "" {
			return s
		}
	}
	return err.Error()
}

// statement is one execution of a SQL statement, from its start to the moment
// its result is known (for a query, when its rows are closed).
type statement struct {
	in    *instrumentation
	ctx   context.Context
	sql   string
	args  []driver.NamedValue
	start time.Time
	// write is set for a statement run with Exec, which may write.
	write bool
	// inTx is set when the statement runs in a transaction, whose writes
	// are rolled back if the connection breaks before COMMIT.
	inTx bool
}

func (c *conn) begin(ctx context.Context, query string, args []driver.NamedValue, write bool) statement {
	return statement{in: c.in, ctx: ctx, sql: query, args: args, start: time.Now(), write: write, inTx: c.inTx.Load()}
}

// translate turns the error of the statement into ErrUnavailable when it
// means an outage. A statement that may have written outside a transaction
// (inDoubt) follows the stricter rule of translateWrite.
func (s statement) translate(err error) error {
	if err != nil && s.inDoubt() {
		return s.in.translateWrite(err)
	}
	return s.in.translate(err)
}

// inDoubt reports whether a failure of the statement can leave its outcome
// unknown: it runs outside a transaction (autocommit) and may write, which is
// any Exec and any query other than a read, such as INSERT … RETURNING. It is
// called only on failures, so the SQL is read only then.
func (s statement) inDoubt() bool {
	if s.inTx {
		return false
	}
	if s.write {
		return true
	}
	op, _ := trace.DescribeSQL(s.sql)
	return op != "select" && op != "show" && op != "values"
}

// sample reports whether the rows a statement returns are kept: only for the
// trace of a simulation, never for exporters.
func (s statement) sample() bool { return trace.FromContext(s.ctx) != nil }

// end logs the statement and records it in the trace of its request.
func (s statement) end(rows int64, err error, columns []string, values [][]any, more bool) {
	elapsed := time.Since(s.start)
	in, ctx := s.in, s.ctx
	switch {
	case err != nil && !errors.Is(err, context.Canceled):
		in.log.ErrorContext(ctx, "sqldovela: SQL statement failed", "sql", s.sql, "rows", rows,
			"duration_ms", elapsed.Milliseconds(), "error", in.text(err), "request_id", dovela.RequestID(ctx))
	case in.slow > 0 && elapsed > in.slow:
		in.log.WarnContext(ctx, "sqldovela: slow SQL statement", "sql", s.sql, "rows", rows,
			"duration_ms", elapsed.Milliseconds(), "threshold_ms", in.slow.Milliseconds(), "request_id", dovela.RequestID(ctx))
	case in.log.Enabled(ctx, slog.LevelDebug):
		in.log.DebugContext(ctx, "sqldovela: SQL statement", "sql", s.sql, "rows", rows,
			"duration_ms", elapsed.Milliseconds(), "request_id", dovela.RequestID(ctx))
	}
	if !trace.Traced(ctx) {
		return
	}
	q := trace.Query{SQL: s.sql, Rows: rows, Started: s.start, Duration: elapsed, System: in.system,
		Columns: columns, Values: values, MoreRows: more}
	q.Operation, q.Tables = trace.DescribeSQL(s.sql)
	if err != nil {
		q.Err = errors.New(in.text(err))
	}
	if len(s.args) > 0 {
		q.Args = make([]any, len(s.args))
		for i, a := range s.args {
			q.Args[i] = a.Value
		}
	}
	trace.RecordQuery(ctx, q)
}

// exec ends a statement that returns no rows.
func (s statement) exec(res driver.Result, err error) {
	var n int64
	if err == nil && res != nil {
		if ra, raErr := res.RowsAffected(); raErr == nil {
			n = ra
		}
	}
	s.end(n, err, nil, nil, false)
}

// --- connector and driver -------------------------------------------------

type connector struct {
	base driver.Connector
	in   *instrumentation
}

func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	base, err := c.base.Connect(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil && !c.in.untouched(err) {
			// Not the request's time: the driver's own limit to connect.
			return nil, ErrUnavailable.WithRetryAfter(unavailableRetry).Wrap(err)
		}
		return nil, c.in.translate(err)
	}
	return &conn{base: base, in: c.in}, nil
}

func (c *connector) Driver() driver.Driver { return wrappedDriver{base: c.base.Driver(), in: c.in} }

// Close closes the base connector if it has resources to release;
// sql.DB.Close calls it.
func (c *connector) Close() error {
	if cl, ok := c.base.(io.Closer); ok {
		return cl.Close()
	}
	return nil
}

type wrappedDriver struct {
	base driver.Driver
	in   *instrumentation
}

func (d wrappedDriver) Open(name string) (driver.Conn, error) {
	base, err := d.base.Open(name)
	if err != nil {
		return nil, d.in.translate(err)
	}
	return &conn{base: base, in: d.in}, nil
}

// dsnConnector is the connector of a driver that does not offer one.
type dsnConnector struct {
	dsn string
	drv driver.Driver
}

func (c dsnConnector) Connect(context.Context) (driver.Conn, error) { return c.drv.Open(c.dsn) }
func (c dsnConnector) Driver() driver.Driver                        { return c.drv }

// --- connection -----------------------------------------------------------

// conn wraps a driver connection. It implements every optional interface
// database/sql looks for, and behaves as database/sql does when the base
// connection lacks one.
type conn struct {
	base driver.Conn
	in   *instrumentation
	// inTx is set while a transaction is open on the connection.
	inTx atomic.Bool
}

// errOutsideSimulation refuses a statement or transaction that a simulation's
// rollback would not undo.
var errOutsideSimulation = errors.New("sqldovela: a simulation reached this database outside its transaction, " +
	"so the change would not be rolled back: query through sqldovela.Conn(ctx, db), " +
	"and add a simulator for every database (Setup does)")

// simulationBegin marks the context of the transaction a Simulator begins.
type simulationBegin struct{}

// guard refuses, during a simulation, a statement that is not in a
// transaction of this connection.
func (c *conn) guard(ctx context.Context) error {
	if !dovela.Simulating(ctx) {
		c.in.outsideSimulation(ctx)
		return nil
	}
	if !c.inTx.Load() {
		return errOutsideSimulation
	}
	return nil
}

// DriverConn returns the connection of the database driver itself, for code
// that uses driver-specific features through sql.Conn.Raw:
//
//	err := c.Raw(func(dc any) error {
//		pc := sqldovela.DriverConn(dc).(*stdlib.Conn)
//		…
//	})
//
// Statements run that way are not traced. Any other value is returned as it is.
func DriverConn(driverConn any) any {
	if c, ok := driverConn.(*conn); ok {
		return c.base
	}
	return driverConn
}

func (c *conn) Close() error { return c.base.Close() }

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var (
		si  driver.Stmt
		err error
	)
	if p, ok := c.base.(driver.ConnPrepareContext); ok {
		si, err = p.PrepareContext(ctx, query)
	} else {
		si, err = c.base.Prepare(query)
		if err == nil {
			select {
			default:
			case <-ctx.Done():
				_ = si.Close()
				return nil, ctx.Err()
			}
		}
	}
	if err != nil {
		return nil, c.in.translate(err)
	}
	s := &stmt{base: si, conn: c, query: query}
	if _, ok := si.(driver.ColumnConverter); ok {
		return &convertingStmt{s}, nil
	}
	return s, nil
}

func (c *conn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if dovela.Simulating(ctx) && ctx.Value(simulationBegin{}) == nil {
		// A transaction of its own would commit what the simulation should
		// roll back.
		return nil, errOutsideSimulation
	}
	var (
		t   driver.Tx
		err error
	)
	if b, ok := c.base.(driver.ConnBeginTx); ok {
		t, err = b.BeginTx(ctx, opts)
	} else {
		if opts.Isolation != driver.IsolationLevel(sql.LevelDefault) {
			return nil, errors.New("sql: driver does not support non-default isolation level")
		}
		if opts.ReadOnly {
			return nil, errors.New("sql: driver does not support read-only transactions")
		}
		t, err = c.base.Begin() //nolint:staticcheck // the base driver offers nothing else
		if err == nil {
			select {
			default:
			case <-ctx.Done():
				_ = t.Rollback()
				return nil, ctx.Err()
			}
		}
	}
	if err != nil {
		return nil, c.in.translate(err)
	}
	c.inTx.Store(true)
	return &tx{base: t, conn: c}, nil
}

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	var (
		res driver.Result
		err error
	)
	if err := c.guard(ctx); err != nil {
		return nil, err
	}
	st := c.begin(ctx, query, args, true)
	switch e := c.base.(type) {
	case driver.ExecerContext:
		res, err = e.ExecContext(ctx, query, args)
	case driver.Execer: //nolint:staticcheck // drivers that predate ExecerContext
		var dargs []driver.Value
		if dargs, err = values(args); err != nil {
			return nil, err
		}
		select {
		default:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		res, err = e.Exec(query, dargs)
	default:
		return nil, driver.ErrSkip
	}
	if err == driver.ErrSkip {
		return nil, err // database/sql prepares the statement instead
	}
	st.exec(res, err)
	return res, st.translate(err)
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	var (
		r   driver.Rows
		err error
	)
	if err := c.guard(ctx); err != nil {
		return nil, err
	}
	st := c.begin(ctx, query, args, false)
	switch q := c.base.(type) {
	case driver.QueryerContext:
		r, err = q.QueryContext(ctx, query, args)
	case driver.Queryer: //nolint:staticcheck // drivers that predate QueryerContext
		var dargs []driver.Value
		if dargs, err = values(args); err != nil {
			return nil, err
		}
		select {
		default:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		r, err = q.Query(query, dargs)
	default:
		return nil, driver.ErrSkip
	}
	if err == driver.ErrSkip {
		return nil, err
	}
	if err != nil {
		st.end(0, err, nil, nil, false)
		return nil, st.translate(err)
	}
	return newRows(r, st), nil
}

func (c *conn) Ping(ctx context.Context) error {
	if p, ok := c.base.(driver.Pinger); ok {
		return c.in.translate(p.Ping(ctx))
	}
	return nil
}

func (c *conn) ResetSession(ctx context.Context) error {
	if r, ok := c.base.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *conn) IsValid() bool {
	if v, ok := c.base.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *conn) CheckNamedValue(nv *driver.NamedValue) error {
	if ch, ok := c.base.(driver.NamedValueChecker); ok {
		return ch.CheckNamedValue(nv)
	}
	return driver.ErrSkip // database/sql applies its default conversion
}

// values converts arguments for the deprecated Execer, Queryer and Stmt
// methods, as database/sql does.
func values(named []driver.NamedValue) ([]driver.Value, error) {
	out := make([]driver.Value, len(named))
	for i, nv := range named {
		if nv.Name != "" {
			return nil, errors.New("sql: driver does not support the use of Named Parameters")
		}
		out[i] = nv.Value
	}
	return out, nil
}

// --- transaction ----------------------------------------------------------

type tx struct {
	base driver.Tx
	conn *conn
}

// Commit follows the rule of translateWrite: when the connection breaks during
// COMMIT, the transaction may or may not have been committed.
func (t *tx) Commit() error {
	defer t.conn.inTx.Store(false)
	return t.conn.in.translateWrite(t.base.Commit())
}

func (t *tx) Rollback() error {
	defer t.conn.inTx.Store(false)
	return t.conn.in.translate(t.base.Rollback())
}

// --- prepared statement ---------------------------------------------------

type stmt struct {
	base  driver.Stmt
	conn  *conn
	query string
}

func (s *stmt) Close() error  { return s.base.Close() }
func (s *stmt) NumInput() int { return s.base.NumInput() }

// Exec and Query are never called by database/sql, which uses ExecContext
// and QueryContext; they serve callers of the driver interface directly.
func (s *stmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.base.Exec(args) //nolint:staticcheck // part of driver.Stmt
}

func (s *stmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.base.Query(args) //nolint:staticcheck // part of driver.Stmt
}

func (s *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	var (
		res driver.Result
		err error
	)
	if err := s.conn.guard(ctx); err != nil {
		return nil, err
	}
	st := s.conn.begin(ctx, s.query, args, true)
	if e, ok := s.base.(driver.StmtExecContext); ok {
		res, err = e.ExecContext(ctx, args)
	} else {
		var dargs []driver.Value
		if dargs, err = values(args); err != nil {
			return nil, err
		}
		select {
		default:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		res, err = s.base.Exec(dargs) //nolint:staticcheck // the base statement offers nothing else
	}
	st.exec(res, err)
	return res, st.translate(err)
}

func (s *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	var (
		r   driver.Rows
		err error
	)
	if err := s.conn.guard(ctx); err != nil {
		return nil, err
	}
	st := s.conn.begin(ctx, s.query, args, false)
	if q, ok := s.base.(driver.StmtQueryContext); ok {
		r, err = q.QueryContext(ctx, args)
	} else {
		var dargs []driver.Value
		if dargs, err = values(args); err != nil {
			return nil, err
		}
		select {
		default:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		r, err = s.base.Query(dargs) //nolint:staticcheck // the base statement offers nothing else
	}
	if err != nil {
		st.end(0, err, nil, nil, false)
		return nil, st.translate(err)
	}
	return newRows(r, st), nil
}

// CheckNamedValue uses the checker database/sql would use with the base
// statement: the statement's, else the connection's, else its default.
func (s *stmt) CheckNamedValue(nv *driver.NamedValue) error {
	if ch, ok := s.base.(driver.NamedValueChecker); ok {
		return ch.CheckNamedValue(nv)
	}
	return s.conn.CheckNamedValue(nv)
}

// convertingStmt is a stmt whose base statement converts its arguments.
type convertingStmt struct{ *stmt }

func (s *convertingStmt) ColumnConverter(idx int) driver.ValueConverter {
	return s.base.(driver.ColumnConverter).ColumnConverter(idx) //nolint:staticcheck // the base statement offers it
}

// --- rows -----------------------------------------------------------------

type rows struct {
	base driver.Rows
	st   statement
	n    int64
	err  error

	keep    bool // keep a sample of the rows (simulations)
	columns []string
	values  [][]any
	more    bool
	done    bool
}

// wrapScanner wraps rows whose driver scans columns itself (Go 1.27's
// driver.RowsColumnScanner); it is set when that interface exists.
var wrapScanner func(*rows) driver.Rows

func newRows(base driver.Rows, st statement) driver.Rows {
	r := &rows{base: base, st: st, keep: st.sample()}
	if r.keep {
		r.columns = base.Columns()
	}
	if wrapScanner != nil {
		if w := wrapScanner(r); w != nil {
			return w
		}
	}
	return r
}

func (r *rows) Columns() []string { return r.base.Columns() }

func (r *rows) Next(dest []driver.Value) error {
	err := r.base.Next(dest)
	if err == nil {
		r.n++
		if r.keep {
			r.store(copyValues(dest))
		}
		return nil
	}
	if err == io.EOF {
		return err
	}
	r.err = err
	return r.st.translate(err)
}

// store keeps a row of the sample, or notes that the sample is full.
func (r *rows) store(row []any) {
	if len(r.values) < sampleRows {
		r.values = append(r.values, row)
	} else {
		r.more = true
	}
}

func (r *rows) Close() error {
	err := r.base.Close()
	if !r.done {
		r.done = true
		r.st.end(r.n, r.err, r.columns, r.values, r.more)
	}
	return r.st.translate(err)
}

func (r *rows) HasNextResultSet() bool {
	if m, ok := r.base.(driver.RowsNextResultSet); ok {
		return m.HasNextResultSet()
	}
	return false
}

func (r *rows) NextResultSet() error {
	m, ok := r.base.(driver.RowsNextResultSet)
	if !ok {
		return io.EOF
	}
	r.keep = false // the sample shows the first result set only
	err := m.NextResultSet()
	if err != nil && err != io.EOF {
		r.err = err
		return r.st.translate(err)
	}
	return err
}

func (r *rows) ColumnTypeScanType(i int) reflect.Type {
	if m, ok := r.base.(driver.RowsColumnTypeScanType); ok {
		return m.ColumnTypeScanType(i)
	}
	return reflect.TypeFor[any]()
}

func (r *rows) ColumnTypeDatabaseTypeName(i int) string {
	if m, ok := r.base.(driver.RowsColumnTypeDatabaseTypeName); ok {
		return m.ColumnTypeDatabaseTypeName(i)
	}
	return ""
}

func (r *rows) ColumnTypeLength(i int) (int64, bool) {
	if m, ok := r.base.(driver.RowsColumnTypeLength); ok {
		return m.ColumnTypeLength(i)
	}
	return 0, false
}

func (r *rows) ColumnTypeNullable(i int) (nullable, ok bool) {
	if m, ok := r.base.(driver.RowsColumnTypeNullable); ok {
		return m.ColumnTypeNullable(i)
	}
	return false, false
}

func (r *rows) ColumnTypePrecisionScale(i int) (precision, scale int64, ok bool) {
	if m, ok := r.base.(driver.RowsColumnTypePrecisionScale); ok {
		return m.ColumnTypePrecisionScale(i)
	}
	return 0, 0, false
}

// copyValues copies a row; drivers may reuse the memory of []byte values.
func copyValues(dest []driver.Value) []any {
	row := make([]any, len(dest))
	for i, v := range dest {
		row[i] = copyValue(v)
	}
	return row
}

func copyValue(v any) any {
	switch x := v.(type) {
	case []byte:
		return append([]byte(nil), x...)
	case sql.RawBytes:
		return append([]byte(nil), x...)
	}
	return v
}
