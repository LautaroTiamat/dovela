// Package tasks keeps the state of the scheduled tasks of package
// dovela/schedule, and their last runs, in the application's own database:
// PostgreSQL, MySQL, SQL Server or SQLite.
//
//	store, err := tasks.New(db, tasks.Postgres)
//	if err != nil { ... }
//	if err := store.Migrate(ctx); err != nil { ... } // or apply store.Schema() with your migrations
//	s := schedule.New(store, settings, schedule.WithLogger(svc.Logger))
//
// For GORM applications, contrib/gormdovela/tasks builds the same store on a
// *gorm.DB.
//
// There is a row per task, changed only if nobody else changed it first, and
// a bounded number of rows per task with its last runs. Times are stored as
// Unix milliseconds (BIGINT), the same in every database; 0 is none.
package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/internal/dialect"
	"github.com/LautaroTiamat/dovela/schedule"
)

// Dialect is the SQL dialect of the database.
type Dialect string

// The supported dialects.
const (
	Postgres  Dialect = dialect.Postgres
	MySQL     Dialect = dialect.MySQL
	SQLServer Dialect = dialect.SQLServer
	SQLite    Dialect = dialect.SQLite
)

// SchemaVersion is the version of the tables this package writes. It is the
// first one.
const SchemaVersion = 1

var (
	_ schedule.Store   = (*Store)(nil)
	_ schedule.TxStore = (*Store)(nil)
)

// Store is a schedule.Store on a SQL database.
type Store struct {
	conn func(ctx context.Context) sqldovela.Querier
	tx   func(ctx context.Context, fn func(ctx context.Context) error) error
	d    Dialect
	// tasks and runs are the names of the tables.
	tasks, runs string
	// The statements, written once.
	states, insert, update, record, forget, last string
}

// Option configures a Store.
type Option func(*Store)

// WithTables names the tables ("dovela_tasks" and "dovela_task_runs" by
// default); a schema prefix is allowed ("ops.tasks"). Two applications that
// share a database need tables of their own.
func WithTables(tasks, runs string) Option {
	return func(s *Store) { s.tasks, s.runs = tasks, runs }
}

// New returns a store on db, which reaches it through sqldovela.Conn and
// sqldovela.WithinTx.
func New(db *sql.DB, d Dialect, opts ...Option) (*Store, error) {
	if db == nil {
		return nil, errors.New("tasks: New needs a *sql.DB")
	}
	return NewWith(
		func(ctx context.Context) sqldovela.Querier { return sqldovela.Conn(ctx, db) },
		func(ctx context.Context, fn func(context.Context) error) error {
			return sqldovela.WithinTx(ctx, db, fn)
		},
		d, opts...)
}

// NewWith returns a store that reaches the database through conn (the handle
// of a context: its transaction or the pool) and runs transactions with tx,
// for data access layers other than sqldovela (GORM).
func NewWith(conn func(ctx context.Context) sqldovela.Querier, tx func(ctx context.Context, fn func(ctx context.Context) error) error, d Dialect, opts ...Option) (*Store, error) {
	if !dialect.Known(string(d)) {
		return nil, fmt.Errorf("tasks: unknown dialect %q", d)
	}
	s := &Store{conn: conn, tx: tx, d: d, tasks: "dovela_tasks", runs: "dovela_task_runs"}
	for _, o := range opts {
		o(s)
	}
	for _, t := range []string{s.tasks, s.runs} {
		if !dialect.ValidTable(t) {
			return nil, fmt.Errorf("tasks: %q is not a valid table name", t)
		}
	}
	s.write()
	return s, nil
}

// stateColumns and runColumns are in the order of stateValues, runValues and
// of the scans. The key comes first.
var (
	stateColumns = []string{"task", "version", "schedule_text", "cursor_ms", "run_count", "paused", "requested_ms",
		"run_id", "replica", "run_trigger", "due_ms", "attempt", "started_ms", "retry_ms",
		"last_outcome", "last_error", "last_started_ms", "last_finished_ms", "last_success_ms"}
	runColumns = []string{"task", "run_number", "run_id", "run_trigger", "due_ms", "attempt", "replica",
		"started_ms", "finished_ms", "outcome", "error_text", "retry_ms"}
)

func (s *Store) write() {
	q := func(query string) string { return dialect.Rebind(string(s.d), query) }
	s.states = "SELECT " + strings.Join(stateColumns, ", ") + " FROM " + s.tasks
	s.update = q("UPDATE " + s.tasks + " SET " + strings.Join(stateColumns[1:], " = ?, ") + " = ? WHERE task = ? AND version = ?")
	// Another replica may insert the task at the same time. MySQL counts 2
	// rows for the one that was there, because the update always changes it (a new
	// version costs its owner nothing but reading it again).
	s.insert = q(s.unlessThere(s.tasks, stateColumns, "version = version + 1"))
	s.record = q(s.unlessThere(s.runs, runColumns, "run_number = run_number"))
	s.forget = q("DELETE FROM " + s.runs + " WHERE task = ? AND run_number <= ?")
	top, limit := "", " LIMIT "
	if s.d == SQLServer {
		top, limit = "TOP (%d) ", ""
	}
	s.last = q("SELECT " + top + strings.Join(runColumns, ", ") + " FROM " + s.runs + " WHERE task = ? ORDER BY run_number DESC" + limit)
}

// unlessThere is the statement that inserts a row unless its key is there.
func (s *Store) unlessThere(table string, columns []string, mysql string) string {
	insert := "INSERT INTO " + table + " (" + strings.Join(columns, ", ") + ") VALUES (" + dialect.Marks(len(columns)) + ")"
	switch s.d {
	case MySQL:
		// Not INSERT IGNORE, which would hide other errors too.
		return insert + " ON DUPLICATE KEY UPDATE " + mysql
	case SQLServer:
		// XACT_ABORT off (for this batch only) keeps the transaction usable
		// after the duplicate key.
		return "SET XACT_ABORT OFF; BEGIN TRY " + insert + "; END TRY BEGIN CATCH IF ERROR_NUMBER() NOT IN (2601, 2627) THROW; END CATCH"
	}
	return insert + " ON CONFLICT DO NOTHING"
}

// Schema returns the statements that create the tables at SchemaVersion, for
// migration tools.
func (s *Store) Schema() string { return dialect.Script(s.ddl()) }

// Migrate creates the tables if they do not exist. It can run at every start,
// of several replicas at once: they take turns.
func (s *Store) Migrate(ctx context.Context) error {
	lock := dialect.MigrationLock(string(s.d), "dovela tasks "+s.tasks)
	if lock == "" {
		return s.migrate(ctx)
	}
	return s.tx(ctx, func(ctx context.Context) error {
		if _, err := s.conn(ctx).ExecContext(ctx, lock); err != nil {
			return fmt.Errorf("tasks: migrate: wait for another migration: %w", err)
		}
		return s.migrate(ctx)
	})
}

func (s *Store) migrate(ctx context.Context) error {
	for _, st := range s.ddl() {
		if _, err := s.conn(ctx).ExecContext(ctx, st); err != nil {
			return fmt.Errorf("tasks: migrate: %w", err)
		}
	}
	return nil
}

func (s *Store) ddl() []string {
	// SQL Server's VARCHAR holds only the characters of the code page of the
	// database.
	vc := "VARCHAR"
	create := func(table, columns string) string {
		return "CREATE TABLE IF NOT EXISTS " + table + columns
	}
	if s.d == SQLServer {
		vc = "NVARCHAR"
		create = func(table, columns string) string {
			return "IF OBJECT_ID(N'" + table + "', N'U') IS NULL CREATE TABLE " + table + columns
		}
	}
	return []string{
		create(s.tasks, ` (
  task `+vc+`(100) NOT NULL PRIMARY KEY,
  version BIGINT NOT NULL,
  schedule_text `+vc+`(200) NOT NULL,
  cursor_ms BIGINT NOT NULL,
  run_count BIGINT NOT NULL,
  paused SMALLINT NOT NULL,
  requested_ms BIGINT NOT NULL,
  run_id `+vc+`(40) NOT NULL,
  replica `+vc+`(100) NOT NULL,
  run_trigger `+vc+`(20) NOT NULL,
  due_ms BIGINT NOT NULL,
  attempt INT NOT NULL,
  started_ms BIGINT NOT NULL,
  retry_ms BIGINT NOT NULL,
  last_outcome `+vc+`(20) NOT NULL,
  last_error `+vc+`(500) NOT NULL,
  last_started_ms BIGINT NOT NULL,
  last_finished_ms BIGINT NOT NULL,
  last_success_ms BIGINT NOT NULL
)`),
		create(s.runs, ` (
  task `+vc+`(100) NOT NULL,
  run_number BIGINT NOT NULL,
  run_id `+vc+`(40) NOT NULL,
  run_trigger `+vc+`(20) NOT NULL,
  due_ms BIGINT NOT NULL,
  attempt INT NOT NULL,
  replica `+vc+`(100) NOT NULL,
  started_ms BIGINT NOT NULL,
  finished_ms BIGINT NOT NULL,
  outcome `+vc+`(20) NOT NULL,
  error_text `+vc+`(500) NOT NULL,
  retry_ms BIGINT NOT NULL,
  PRIMARY KEY (task, run_number)
)`),
	}
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// at reads a time from its milliseconds.
type at struct{ t *time.Time }

// Scan implements sql.Scanner.
func (a at) Scan(v any) error {
	var n sql.NullInt64
	if err := n.Scan(v); err != nil {
		return err
	}
	*a.t = time.Time{}
	if n.Int64 != 0 {
		*a.t = time.UnixMilli(n.Int64).UTC()
	}
	return nil
}

func stateValues(st schedule.State) []any {
	paused := 0
	if st.Paused {
		paused = 1
	}
	return []any{st.Task, st.Version, st.Schedule, ms(st.Cursor), st.Count, paused, ms(st.Requested),
		st.RunID, st.Replica, st.Trigger, ms(st.Due), st.Attempt, ms(st.Started), ms(st.RetryAt),
		st.LastOutcome, st.LastError, ms(st.LastStarted), ms(st.LastFinished), ms(st.LastSuccess)}
}

// States implements schedule.Store.
func (s *Store) States(ctx context.Context) ([]schedule.State, error) {
	rows, err := s.conn(ctx).QueryContext(ctx, s.states)
	if err != nil {
		return nil, fmt.Errorf("tasks: read: %w", err)
	}
	defer rows.Close()
	var out []schedule.State
	for rows.Next() {
		var st schedule.State
		var paused int
		if err := rows.Scan(&st.Task, &st.Version, &st.Schedule, at{&st.Cursor}, &st.Count, &paused, at{&st.Requested},
			&st.RunID, &st.Replica, &st.Trigger, at{&st.Due}, &st.Attempt, at{&st.Started}, at{&st.RetryAt},
			&st.LastOutcome, &st.LastError, at{&st.LastStarted}, at{&st.LastFinished}, at{&st.LastSuccess}); err != nil {
			return nil, fmt.Errorf("tasks: read: %w", err)
		}
		st.Paused = paused != 0
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tasks: read: %w", err)
	}
	return out, nil
}

// Save implements schedule.Store.
func (s *Store) Save(ctx context.Context, st schedule.State) (bool, error) {
	was := st.Version
	st.Version++
	values := stateValues(st)
	query := s.insert
	if was > 0 {
		query, values = s.update, append(values[1:], st.Task, was)
	}
	res, err := s.conn(ctx).ExecContext(ctx, query, values...)
	if err != nil {
		return false, fmt.Errorf("tasks: save: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("tasks: save: %w", err)
	}
	return n == 1, nil
}

// WithinTx implements schedule.TxStore: the transaction is the unit of work of
// the application's repositories.
func (s *Store) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.tx(ctx, fn)
}

// Record implements schedule.Store.
func (s *Store) Record(ctx context.Context, r schedule.Run, keep int) error {
	if _, err := s.conn(ctx).ExecContext(ctx, s.record, r.Task, r.Number, r.ID, r.Trigger, ms(r.Due), r.Attempt, r.Replica,
		ms(r.Started), ms(r.Finished), r.Outcome, r.Error, ms(r.RetryAt)); err != nil {
		return fmt.Errorf("tasks: record: %w", err)
	}
	if old := r.Number - int64(keep); old > 0 {
		if _, err := s.conn(ctx).ExecContext(ctx, s.forget, r.Task, old); err != nil {
			return fmt.Errorf("tasks: delete old runs: %w", err)
		}
	}
	return nil
}

// Runs implements schedule.Store.
func (s *Store) Runs(ctx context.Context, task string, limit int) ([]schedule.Run, error) {
	if limit <= 0 {
		return nil, nil
	}
	query := s.last + strconv.Itoa(limit)
	if s.d == SQLServer {
		query = fmt.Sprintf(s.last, limit)
	}
	rows, err := s.conn(ctx).QueryContext(ctx, query, task)
	if err != nil {
		return nil, fmt.Errorf("tasks: runs: %w", err)
	}
	defer rows.Close()
	var out []schedule.Run
	for rows.Next() {
		var r schedule.Run
		if err := rows.Scan(&r.Task, &r.Number, &r.ID, &r.Trigger, at{&r.Due}, &r.Attempt, &r.Replica,
			at{&r.Started}, at{&r.Finished}, &r.Outcome, &r.Error, at{&r.RetryAt}); err != nil {
			return nil, fmt.Errorf("tasks: runs: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tasks: runs: %w", err)
	}
	return out, nil
}
