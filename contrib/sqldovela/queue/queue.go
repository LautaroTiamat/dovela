// Package queue runs the background jobs of an application from a table of its
// own database (PostgreSQL, MySQL, SQL Server or SQLite), without another
// server. It is a broker of package dovela/messaging, so its consumer,
// retries, dead letters, pages and metrics are the ones of any other:
//
//	jobs, err := queue.New(db, queue.Postgres, c.Queue, queue.WithLogger(svc.Logger))
//	if err != nil { ... }
//	if err := jobs.Migrate(ctx); err != nil { ... } // or apply jobs.Schema() with your migrations
//	worker, err := messaging.NewConsumer(jobs, "shop", []messaging.Route{
//		{Topic: "invoice.send", Handle: messaging.HandleJSON(invoices.Send)},
//	}, messaging.WithInbox(jobs), messaging.WithConsumerLogger(svc.Logger))
//	// dovela.WithTransport(worker)
//
// For GORM applications, contrib/gormdovela/queue builds the same queue on a
// *gorm.DB.
//
// A use case publishes a job like an event, in the transaction that changes
// the data: the job exists only if it commits, and needs no outbox.
//
//	m, err := messaging.NewMessage("invoice.send", Invoice{ID: id})
//	...
//	err = s.jobs.Publish(ctx, m)
//
// With the queue as the inbox of its own consumer (messaging.WithInbox), a job
// runs in a transaction that also takes it off the queue: what it changes in
// the database happens once, even if its process dies at any moment. What it
// does elsewhere (an email, a payment) may be repeated when the process dies
// after doing it: pass the message's ID on as the idempotency key. Without
// the inbox a job runs outside any transaction and everything it does may be
// repeated.
//
// Each topic has one group of consumers: to have two react to the same event,
// publish a job for each, or use a broker. Times are stored as Unix
// milliseconds of the replicas' clocks, which must agree within a fraction of
// QUEUE_LEASE.
package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/internal/dialect"
	"github.com/LautaroTiamat/dovela/messaging"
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

// SchemaVersion is the version of the table this package writes. It is the
// first one.
const SchemaVersion = 1

var (
	_ messaging.Publisher       = (*Queue)(nil)
	_ messaging.Subscriber      = (*Queue)(nil)
	_ messaging.Inbox           = (*Queue)(nil)
	_ messaging.DeadLetterQueue = (*Queue)(nil)
	_ messaging.HookedBroker    = (*Queue)(nil)
	_ messaging.BacklogReader   = (*Queue)(nil)
)

// Settings configure a Queue. They are read from the environment (see package
// dovela/env) with the rest of the configuration.
type Settings struct {
	// Interval is the pause between looks at the queue while it is empty,
	// and so the most a job waits for an idle replica. A job published by
	// the same replica does not wait for it.
	Interval time.Duration `env:"QUEUE_INTERVAL" default:"1s" min:"10ms"`
	// Concurrency is the number of jobs each consumer runs at the same time.
	// Topics share it: give slow jobs a consumer of their own, on another
	// Queue of the same table, so they do not hold back the others.
	Concurrency int `env:"QUEUE_CONCURRENCY" default:"10" min:"1" max:"256"`
	// Lease is how long a replica holds a job without renewing it, which it
	// does while the job runs, however long: the jobs of a replica that
	// dies are run by another after it.
	Lease time.Duration `env:"QUEUE_LEASE" default:"1m" min:"1s"`
	// Timeout cancels the context of a job that takes longer.
	Timeout time.Duration `env:"QUEUE_TIMEOUT" default:"15m" min:"1s"`
	// RetryDelay is the wait after the first failure of a job. It doubles
	// after each one, up to MaxRetryDelay.
	RetryDelay time.Duration `env:"QUEUE_RETRY_DELAY" default:"10s" min:"10ms"`
	// MaxRetryDelay bounds the wait before another attempt.
	MaxRetryDelay time.Duration `env:"QUEUE_MAX_RETRY_DELAY" default:"1h" min:"10ms"`
	// MaxAttempts bounds the attempts of a job: a failure on the last one
	// moves it to the dead letters. Every attempt counts, also one that
	// ended without an outcome because the process died. After three more of
	// those the job goes to the dead letters without running, so one that
	// kills the process cannot do it forever.
	MaxAttempts int `env:"QUEUE_MAX_ATTEMPTS" default:"10" min:"1"`
	// DeadRetention deletes the dead letters older than it; 0 keeps them
	// until they are requeued or discarded.
	DeadRetention time.Duration `env:"QUEUE_DEAD_RETENTION" min:"0"`
}

func (s Settings) withDefaults() Settings {
	or := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	or(&s.Interval, time.Second)
	or(&s.Lease, time.Minute)
	or(&s.Timeout, 15*time.Minute)
	or(&s.RetryDelay, 10*time.Second)
	or(&s.MaxRetryDelay, time.Hour)
	s.MaxRetryDelay = max(s.MaxRetryDelay, s.RetryDelay)
	if s.Concurrency <= 0 {
		s.Concurrency = 10
	}
	s.Concurrency = min(s.Concurrency, maxKeys)
	if s.MaxAttempts <= 0 {
		s.MaxAttempts = 10
	}
	return s
}

// Queue is a messaging.Publisher and messaging.Subscriber on a table of a SQL
// database, and the Inbox of its own deliveries.
type Queue struct {
	conn  func(ctx context.Context) sqldovela.Querier
	tx    func(ctx context.Context, fn func(ctx context.Context) error) error
	d     Dialect
	s     Settings
	table string
	log   *slog.Logger

	mu      sync.Mutex
	hooks   []messaging.BrokerHooks
	workers []*worker
}

// Option configures a Queue.
type Option func(*Queue)

// WithTable names the table ("dovela_queue" by default); a schema prefix is
// allowed ("ops.queue"). Two applications that share a database need tables of
// their own.
func WithTable(name string) Option { return func(q *Queue) { q.table = name } }

// WithLogger sets the logger (slog.Default otherwise).
func WithLogger(l *slog.Logger) Option {
	return func(q *Queue) {
		if l != nil {
			q.log = l
		}
	}
}

// New returns a queue on db, which it reaches through sqldovela.Conn and
// sqldovela.WithinTx.
func New(db *sql.DB, d Dialect, s Settings, opts ...Option) (*Queue, error) {
	if db == nil {
		return nil, errors.New("queue: New needs a *sql.DB")
	}
	return NewWith(
		func(ctx context.Context) sqldovela.Querier { return sqldovela.Conn(ctx, db) },
		func(ctx context.Context, fn func(context.Context) error) error {
			return sqldovela.WithinTx(ctx, db, fn)
		},
		d, s, opts...)
}

// NewWith returns a queue that reaches the database through conn (the handle
// of a context: its transaction or the pool) and runs transactions with tx,
// for data access layers other than sqldovela (GORM).
func NewWith(conn func(ctx context.Context) sqldovela.Querier, tx func(ctx context.Context, fn func(ctx context.Context) error) error, d Dialect, s Settings, opts ...Option) (*Queue, error) {
	if !dialect.Known(string(d)) {
		return nil, fmt.Errorf("queue: unknown dialect %q", d)
	}
	q := &Queue{conn: conn, tx: tx, d: d, s: s.withDefaults(), table: "dovela_queue", log: slog.Default()}
	for _, o := range opts {
		o(q)
	}
	if !dialect.ValidTable(q.table) {
		return nil, fmt.Errorf("queue: %q is not a valid table name", q.table)
	}
	return q, nil
}

// Schema returns the statements that create the table at SchemaVersion, for
// migration tools.
func (q *Queue) Schema() string { return dialect.Script(q.ddl()) }

// Migrate creates the table if it does not exist. It can run at every start,
// of several replicas at once: they take turns.
func (q *Queue) Migrate(ctx context.Context) error {
	lock := dialect.MigrationLock(string(q.d), "dovela queue "+q.table)
	if lock == "" {
		return q.migrate(ctx)
	}
	return q.tx(ctx, func(ctx context.Context) error {
		if _, err := q.conn(ctx).ExecContext(ctx, lock); err != nil {
			return fmt.Errorf("queue: migrate: wait for another migration: %w", err)
		}
		return q.migrate(ctx)
	})
}

func (q *Queue) migrate(ctx context.Context) error {
	for _, st := range q.ddl() {
		if _, err := q.conn(ctx).ExecContext(ctx, st); err != nil {
			return fmt.Errorf("queue: migrate: %w", err)
		}
	}
	return nil
}

func (q *Queue) ddl() []string {
	seq, blob, text, ifNot := "BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY", "BYTEA", "TEXT", "IF NOT EXISTS "
	// SQL Server's VARCHAR holds only the characters of the code page of the
	// database, and its NVARCHAR counts some characters as two.
	vc, lastError, unique := "VARCHAR", "VARCHAR(500)", "UNIQUE"
	switch q.d {
	case MySQL:
		seq, blob = "BIGINT AUTO_INCREMENT PRIMARY KEY", "LONGBLOB"
	case SQLServer:
		seq, blob, text, ifNot = "BIGINT IDENTITY(1,1) PRIMARY KEY", "VARBINARY(MAX)", "NVARCHAR(MAX)", ""
		// A job with the ID of one that is there is left out, without an
		// error, as the INSERT says in the other databases.
		vc, lastError, unique = "NVARCHAR", "NVARCHAR(1000)", "UNIQUE WITH (IGNORE_DUP_KEY = ON)"
	case SQLite:
		seq, blob = "INTEGER PRIMARY KEY AUTOINCREMENT", "BLOB"
	}
	table := `CREATE TABLE ` + ifNot + q.table + ` (
  seq ` + seq + `,
  id ` + vc + `(100) NOT NULL ` + unique + `,
  topic ` + vc + `(255) NOT NULL,
  msg_key ` + vc + `(255) NOT NULL,
  payload ` + blob + ` NOT NULL,
  headers ` + text + ` NOT NULL,
  created_ms BIGINT NOT NULL,
  available_ms BIGINT NOT NULL,
  attempts INT NOT NULL,
  owner ` + vc + `(36) NULL,
  last_error ` + lastError + ` NULL,
  failed_ms BIGINT NULL,
  failed_by ` + vc + `(200) NULL
)`
	idx := strings.ReplaceAll(q.table, ".", "_") + "_due"
	index := `CREATE INDEX ` + ifNot + idx + ` ON ` + q.table + ` (topic, available_ms, seq)`
	switch q.d {
	case MySQL:
		// No IF NOT EXISTS for indexes: it goes in the table.
		return []string{strings.TrimSuffix(table, "\n)") + ",\n  INDEX " + idx + " (topic, available_ms, seq)\n)"}
	case SQLServer:
		table = `IF OBJECT_ID(N'` + q.table + `', N'U') IS NULL ` + table
		index = `IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = N'` + idx + `' AND object_id = OBJECT_ID(N'` + q.table + `')) ` + index
	}
	return []string{table, index}
}

// The state of a row is in available_ms, when it may be taken: for a job that
// is running, when its lease ends, so one whose replica died comes back by
// itself; for a dead letter, never. The rows being handled are therefore out
// of the range a claim reads, and the statements about them, which go by seq,
// do not meet it.
const never = math.MaxInt64

// maxID is the size of the column of the message ID.
const maxID = 100

// addBatch is how many jobs one INSERT stores, and maxKeys how many rows a
// statement names: SQL Server takes 2,100 parameters.
const (
	addBatch = 200
	maxKeys  = 256
)

func (q *Queue) q(query string) string { return dialect.Rebind(string(q.d), query) }

// limited is a SELECT of at most n rows; query goes after the SELECT.
func (q *Queue) limited(query string, n int) string {
	if q.d == SQLServer {
		return `SELECT TOP (` + strconv.Itoa(n) + `) ` + query
	}
	return `SELECT ` + query + ` LIMIT ` + strconv.Itoa(n)
}

// Publish implements messaging.Publisher: it stores the jobs in the unit of
// work of ctx, if any, to run as soon as it commits. Like messaging.Outbox, it
// sets the ID and Time of the ones that lack them, and adds the request ID of
// ctx as the X-Request-Id header.
//
// A job with the ID of one that is still in the queue, waiting, running or
// dead, is left out: with an ID of your own ("invoice-7") publishing twice
// runs it once, as long as the first has not finished.
func (q *Queue) Publish(ctx context.Context, msgs ...messaging.Message) error {
	return q.PublishAt(ctx, time.Time{}, msgs...)
}

// PublishAt is Publish for jobs that are to run at at, or as soon as possible
// if it has passed.
func (q *Queue) PublishAt(ctx context.Context, at time.Time, msgs ...messaging.Message) error {
	// The outbox completes the messages; the table stores them.
	if err := messaging.NewOutbox(adder{q: q, at: at}).Publish(ctx, msgs...); err != nil {
		return err
	}
	if !at.After(time.Now()) {
		q.wake(msgs)
	}
	return nil
}

// adder has the only method of a messaging.Store that Outbox.Publish calls.
type adder struct {
	messaging.Store
	q  *Queue
	at time.Time
}

func (a adder) Add(ctx context.Context, msgs ...messaging.Message) error {
	if len(msgs) <= addBatch {
		return a.q.add(ctx, a.at, msgs)
	}
	return a.q.tx(ctx, func(ctx context.Context) error {
		for batch := range slices.Chunk(msgs, addBatch) {
			if err := a.q.add(ctx, a.at, batch); err != nil {
				return err
			}
		}
		return nil
	})
}

func (q *Queue) add(ctx context.Context, at time.Time, msgs []messaging.Message) error {
	const cols = 7
	if now := time.Now(); at.Before(now) {
		at = now
	}
	args := make([]any, 0, cols*len(msgs))
	for _, m := range msgs {
		if len(m.ID) > maxID {
			return fmt.Errorf("queue: publish: a message ID has at most %d bytes, not %d", maxID, len(m.ID))
		}
		h := []byte("{}")
		if len(m.Headers) > 0 {
			var err error
			if h, err = json.Marshal(m.Headers); err != nil {
				return fmt.Errorf("queue: publish: %w", err)
			}
		}
		payload := m.Payload
		if payload == nil {
			payload = []byte{}
		}
		args = append(args, m.ID, m.Topic, m.Key, payload, string(h), m.Time.UnixMilli(), at.UnixMilli())
	}
	values := strings.TrimSuffix(strings.Repeat("("+dialect.Marks(cols)+", 0), ", len(msgs)), ", ")
	insert := `INSERT INTO ` + q.table + ` (id, topic, msg_key, payload, headers, created_ms, available_ms, attempts) VALUES ` + values
	switch q.d {
	case MySQL:
		insert += ` ON DUPLICATE KEY UPDATE id = id` // not INSERT IGNORE, which hides other errors
	case Postgres, SQLite:
		insert += ` ON CONFLICT (id) DO NOTHING`
	}
	if _, err := q.conn(ctx).ExecContext(ctx, q.q(insert), args...); err != nil {
		return fmt.Errorf("queue: publish: %w", err)
	}
	return nil
}

// Cancel takes off the queue the jobs with these message IDs that are waiting
// (for their time, or for another attempt) and returns how many there were,
// in the unit of work of ctx, if any. It leaves the ones that are running and
// the dead letters.
func (q *Queue) Cancel(ctx context.Context, ids ...string) (int, error) {
	total := 0
	for batch := range slices.Chunk(ids, maxKeys) {
		seqs, err := q.seqs(ctx, q.q(`SELECT seq FROM `+q.table+` WHERE id IN (`+dialect.Marks(len(batch))+`)`), anys(batch)...)
		if err != nil {
			return total, fmt.Errorf("queue: cancel: %w", err)
		}
		n, err := q.remove(ctx, seqs, `failed_ms IS NULL AND (owner IS NULL OR available_ms <= ?)`, time.Now().UnixMilli())
		total += n
		if err != nil {
			return total, fmt.Errorf("queue: cancel: %w", err)
		}
	}
	return total, nil
}

// Backlog implements messaging.BacklogReader: Pending counts the jobs not
// done, the delayed and the running ones too; Oldest is since when the one
// that has waited longest could have run; Failed counts the dead letters.
func (q *Queue) Backlog(ctx context.Context) (messaging.Backlog, error) {
	var b messaging.Backlog
	var oldest sql.NullInt64
	rows, err := q.conn(ctx).QueryContext(ctx, q.q(`SELECT COUNT(*), COUNT(failed_ms), MIN(CASE WHEN available_ms <= ? THEN available_ms END) FROM `+q.table), time.Now().UnixMilli())
	if err != nil {
		return b, fmt.Errorf("queue: backlog: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&b.Pending, &b.Failed, &oldest); err != nil {
			return b, fmt.Errorf("queue: backlog: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return b, fmt.Errorf("queue: backlog: %w", err)
	}
	b.Pending -= b.Failed
	if oldest.Valid {
		b.Oldest = time.UnixMilli(oldest.Int64).UTC()
	}
	return b, nil
}

// Statements about known rows name them by seq, and say so to the databases
// that would otherwise read, and lock, the whole of a small table (see
// contrib/sqldovela/outbox).

// update changes the rows seqs that meet where and returns how many.
func (q *Queue) update(ctx context.Context, seqs []any, set string, setArgs []any, where string, whereArgs ...any) (int, error) {
	if len(seqs) == 0 {
		return 0, nil
	}
	where = `seq IN (` + dialect.Marks(len(seqs)) + `) AND ` + where
	hint := ""
	switch q.d {
	case SQLServer:
		return affected(q.conn(ctx).ExecContext(ctx, q.q(`WITH found AS (SELECT * FROM `+q.table+` WITH (FORCESEEK) WHERE `+where+`) UPDATE found SET `+set),
			slices.Concat(seqs, whereArgs, setArgs)...))
	case MySQL:
		hint = ` FORCE INDEX (PRIMARY)`
	}
	return affected(q.conn(ctx).ExecContext(ctx, q.q(`UPDATE `+q.table+hint+` SET `+set+` WHERE `+where), slices.Concat(setArgs, seqs, whereArgs)...))
}

// remove deletes the rows seqs that meet where and returns how many.
func (q *Queue) remove(ctx context.Context, seqs []any, where string, args ...any) (int, error) {
	if len(seqs) == 0 {
		return 0, nil
	}
	where = `seq IN (` + dialect.Marks(len(seqs)) + `) AND ` + where
	del := `DELETE FROM ` + q.table + ` WHERE ` + where
	switch q.d {
	case SQLServer:
		del = `WITH found AS (SELECT * FROM ` + q.table + ` WITH (FORCESEEK) WHERE ` + where + `) DELETE FROM found`
	case MySQL:
		del = `DELETE found FROM ` + q.table + ` AS found FORCE INDEX (PRIMARY) WHERE ` + where
	}
	return affected(q.conn(ctx).ExecContext(ctx, q.q(del), slices.Concat(seqs, args)...))
}

func affected(res sql.Result, err error) (int, error) {
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// seqs runs a query that returns a column of seqs.
func (q *Queue) seqs(ctx context.Context, query string, args ...any) ([]any, error) {
	rows, err := q.conn(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []any
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			return nil, err
		}
		out = append(out, seq)
	}
	return out, rows.Err()
}

func anys[T any](vs []T) []any {
	out := make([]any, len(vs))
	for i, v := range vs {
		out[i] = v
	}
	return out
}
