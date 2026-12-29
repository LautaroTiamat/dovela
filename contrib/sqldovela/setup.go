package sqldovela

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/env"
	"github.com/LautaroTiamat/dovela/fault"
)

// ErrUnavailable is the error of a statement or transaction that failed
// because the database cannot be reached: it is down, restarting, or the
// network failed. The request is answered 503 Service Unavailable with
// Retry-After, so clients retry instead of treating it as a final error. The
// original error is kept for the logs and errors.Is still finds it.
//
// A COMMIT, or a statement that may write outside a transaction (any Exec,
// or a query such as INSERT … RETURNING or WITH n AS (INSERT …) SELECT …), is
// an exception: if the connection breaks after it was sent, the server may
// have applied it, and a retry could apply it twice. Its error becomes
// ErrUnavailable only when the statement certainly never reached the server
// (the connection could not be opened, or the driver reported
// driver.ErrBadConn); otherwise it is returned as it is and the request is
// answered 500. Reads, BEGIN, and writes inside a transaction (which the
// server rolls back when the connection breaks) keep the rule above.
//
// It has the code of gormdovela.ErrUnavailable, so either matches the other.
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
// The errors are those that Source.Conflict reports; the dialect packages
// report SQL Server's 1205 and 3960, PostgreSQL's 40001 and 40P01, and
// MySQL's 1213.
//
// It has the code of gormdovela.ErrTransactionConflict, so either matches the
// other.
var ErrTransactionConflict = fault.Unavailable("transaction_conflict", "The request conflicted with another one running at the same time. Retry it in a moment.")

// conflictRetry is the Retry-After suggested after a conflict.
const conflictRetry = time.Second

// Settings configure the connection pool and the SQL logs. They are read from
// the environment (see package dovela/env) together with the rest of the
// configuration; every variable is optional. The names are those of
// contrib/gormdovela.
type Settings struct {
	// MaxOpenConns bounds the connections to the database server.
	MaxOpenConns int `env:"DB_MAX_OPEN_CONNS" default:"20" min:"1"`
	// MaxIdleConns are kept open for reuse; at most MaxOpenConns.
	MaxIdleConns int `env:"DB_MAX_IDLE_CONNS" default:"10" min:"0"`
	// ConnMaxLifetime recycles old connections (failover, DNS changes).
	ConnMaxLifetime time.Duration `env:"DB_CONN_MAX_LIFETIME" default:"30m" min:"0s"`
	// ConnMaxIdleTime closes connections idle for longer.
	ConnMaxIdleTime time.Duration `env:"DB_CONN_MAX_IDLE_TIME" default:"5m" min:"0s"`
	// ConnectTimeout bounds the ping at start, at least a second: the dialect
	// packages read the same variable for the connection, in whole seconds.
	ConnectTimeout time.Duration `env:"DB_CONNECT_TIMEOUT" default:"10s" min:"1s"`
	// SlowQuery logs statements slower than this as warnings (0 turns it off).
	SlowQuery time.Duration `env:"DB_SLOW_QUERY_THRESHOLD" default:"500ms" min:"0s"`
}

// Check reports settings that cannot work together. dovela.Run calls it.
func (s Settings) Check(st dovela.Settings) error {
	if s.MaxIdleConns > s.MaxOpenConns {
		if st.Language == "es" {
			return fmt.Errorf("DB_MAX_IDLE_CONNS (%d) no puede ser mayor que DB_MAX_OPEN_CONNS (%d)", s.MaxIdleConns, s.MaxOpenConns)
		}
		return fmt.Errorf("DB_MAX_IDLE_CONNS (%d) cannot exceed DB_MAX_OPEN_CONNS (%d)", s.MaxIdleConns, s.MaxOpenConns)
	}
	return nil
}

// DefaultSettings returns the settings with no variable set: the pool and
// log defaults listed on each field. Settings built in code should start
// from them: in a Settings{} literal, zero values mean what they mean in the
// variables (no idle connections, no recycling, no slow-query log).
func DefaultSettings() Settings {
	var s Settings
	none := func(string) (string, bool) { return "", false }
	if err := env.Load(&s, env.WithLookup(none)); err != nil {
		panic("the defaults of Settings are invalid: " + err.Error()) // a bug in this package
	}
	return s
}

// withDefaults fills the zero fields of s that cannot work at zero (no
// connection at all, a ping that times out at once) with their defaults.
func (s Settings) withDefaults() Settings {
	if s.MaxOpenConns == 0 {
		s.MaxOpenConns = 20
	}
	if s.ConnectTimeout == 0 {
		s.ConnectTimeout = 10 * time.Second
	}
	return s
}

// Source says how to reach a database. The dialect packages
// (sqldovela/postgres, sqldovela/mysql, sqldovela/sqlserver) build it from
// their settings; any other database/sql driver works with Driver and DSN.
type Source struct {
	// Driver is the name the driver registered with database/sql ("pgx",
	// "mysql", "sqlserver", "sqlite"…). The application imports the driver.
	Driver string
	// DSN is the data source name for Driver. It usually holds a password:
	// it is never logged.
	DSN string
	// Connector, when set, is used instead of Driver and DSN.
	Connector driver.Connector

	// System names the database system in traces and metrics ("postgres",
	// "mysql", "sqlserver", "sqlite"…). It defaults to Driver.
	System string
	// Unavailable reports the server errors that mean the database is not
	// available for now (it is starting, recovering or overloaded), on top of
	// the failures every driver shares: refused or broken connections and
	// network errors. Optional.
	Unavailable func(error) bool
	// Conflict reports the server errors that mean the transaction was
	// aborted for a conflict with another one (a deadlock or a serialization
	// failure) and rolled back, so it may run again: they become
	// ErrTransactionConflict. Optional.
	Conflict func(error) bool
	// ErrorText returns the message to log and trace for an error, for
	// servers whose messages repeat the values of a statement (a duplicate
	// key, for example). Optional: by default it is err.Error().
	ErrorText func(error) string
}

// Open opens the database described by src through an instrumented driver,
// with settings that suit a Dovela service:
//
//   - a bounded connection pool;
//   - every statement recorded in the trace of its request, and in
//     simulations a sample of the rows it returned;
//   - SQL logged through log: failed statements as errors, slow ones as
//     warnings, and every statement at debug level, always with placeholders
//     and never with the values of the arguments, which may be personal data;
//   - statements and transactions that fail because the database cannot be
//     reached return ErrUnavailable (503 with Retry-After);
//   - statements and transactions that the server aborts for a conflict with
//     another one (Source.Conflict) return ErrTransactionConflict (503 with
//     Retry-After: 1).
//
// A database that does not answer at start is not an error: Open logs a
// warning and the readiness check reports it until it answers. Setup does
// this and also wires the database into the service.
func Open(ctx context.Context, src Source, s Settings, log *slog.Logger) (*sql.DB, error) {
	s = s.withDefaults()
	if log == nil {
		log = slog.Default()
	}
	base, err := baseConnector(src)
	if err != nil {
		return nil, err
	}
	system := src.System
	if system == "" {
		system = src.Driver
	}
	in := &instrumentation{system: system, down: src.Unavailable, conflict: src.Conflict, errorText: src.ErrorText,
		log: log.With("component", "sqldovela"), slow: s.SlowQuery}
	db := sql.OpenDB(&connector{base: base, in: in})
	db.SetMaxOpenConns(s.MaxOpenConns)
	db.SetMaxIdleConns(min(s.MaxIdleConns, s.MaxOpenConns))
	db.SetConnMaxLifetime(s.ConnMaxLifetime)
	db.SetConnMaxIdleTime(s.ConnMaxIdleTime)
	pctx, cancel := context.WithTimeout(ctx, s.ConnectTimeout)
	defer cancel()
	if err := db.PingContext(pctx); err != nil {
		log.Warn("sqldovela: the database does not answer yet; the readiness check will retry", "system", system, "error", in.text(err))
	} else {
		log.Info("sqldovela: database connected", "system", system, "max_open_conns", s.MaxOpenConns)
	}
	return db, nil
}

// baseConnector returns the connector of the driver itself.
func baseConnector(src Source) (driver.Connector, error) {
	if src.Connector != nil {
		return src.Connector, nil
	}
	if src.Driver == "" {
		return nil, errors.New("sqldovela: the Source names no Driver and has no Connector")
	}
	// database/sql gives access to a registered driver only through a
	// handle; opening one connects to nothing.
	probe, err := sql.Open(src.Driver, src.DSN)
	if err != nil {
		return nil, fmt.Errorf("sqldovela: %w", err)
	}
	drv := probe.Driver()
	_ = probe.Close()
	if dc, ok := drv.(driver.DriverContext); ok {
		c, err := dc.OpenConnector(src.DSN)
		if err != nil {
			return nil, fmt.Errorf("sqldovela: the DSN of driver %q is not valid: %w", src.Driver, err)
		}
		return c, nil
	}
	return dsnConnector{dsn: src.DSN, drv: drv}, nil
}

// Setup opens the database for a service started by dovela.Run: it calls
// Open, closes the pool when the service stops, and adds to the service a
// readiness check named "database" and, when the docs offer simulations,
// the Simulator.
//
//	src, err := cfg.DB.Source(cfg.Name)
//	if err != nil {
//		return nil, err
//	}
//	db, err := sqldovela.Setup(svc, src, cfg.Pool)
func Setup(svc *dovela.Service, src Source, s Settings) (*sql.DB, error) {
	db, err := Open(svc.Context(), src, s, svc.Logger)
	if err != nil {
		return nil, err
	}
	svc.OnStop(db.Close)
	svc.Use(dovela.WithHealthCheck("database", HealthCheck(db)))
	if svc.Settings.SimulationEnabled() {
		svc.Use(dovela.WithSimulator(Simulator(db)))
	}
	return db, nil
}

// HealthCheck returns a readiness check that pings the database with a
// timeout of two seconds. A failed ping is tried again, once for each idle
// connection the pool held, while time is left: when the server closed its
// sessions (it restarted, failed over or killed them) every idle connection
// fails once before it leaves the pool, and the database must not be reported
// down while it answers on a new one.
func HealthCheck(db *sql.DB) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return ping(ctx, db)
	}
}

// maxPingTries bounds the pings of one health check.
const maxPingTries = 32

// ping pings db; after a failure it tries again, at most once more than the
// idle connections the pool held, until ctx ends.
func ping(ctx context.Context, db *sql.DB) error {
	tries := min(db.Stats().Idle+1, maxPingTries)
	var err error
	for range tries {
		if err = db.PingContext(ctx); err == nil || ctx.Err() != nil {
			return err
		}
	}
	return err
}

// unreachable reports whether err means that the database could not be
// reached: the connection failed or broke, or down says the server is not
// available for now. A canceled request or one that ran out of time is not
// an outage.
func unreachable(err error, down func(error) bool) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true // name resolution, connection refused or reset, network timeout
	}
	return down != nil && down(err)
}

// notSent reports whether err certainly means that a statement never reached
// the server: the connection was found broken before anything was sent
// (drivers report it with driver.ErrBadConn, and database/sql retries such a
// statement on another connection), the pool had no connection to use
// (sql.ErrConnDone), or a new connection could not be opened (dialing or name
// resolution failed). A connection that broke while the statement ran is not
// in this list: the server may have applied it.
func notSent(err error) bool {
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) {
		return true
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}
