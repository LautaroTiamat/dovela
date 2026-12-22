// Package outbox keeps the outbox and the inbox of package dovela/messaging
// in the application's own database: PostgreSQL, MySQL, SQL Server or
// SQLite.
//
// Messages are written through sqldovela.Conn, so they belong to the unit of
// work of the context: published only if it commits, never by a simulation.
// The inbox runs a consumed message's operation in a transaction that also
// records the message, so the operation's changes and the record commit
// together and a message delivered twice runs once.
//
//	store, err := outbox.New(db, outbox.Postgres)
//	if err != nil { ... }
//	if err := store.Migrate(ctx); err != nil { ... } // or apply store.Schema() with your migrations
//	events := messaging.NewOutbox(store)             // the use cases' Publisher
//	relay := messaging.NewRelay(store, broker, settings, messaging.WithRelayLogger(log))
//	consumer, err := messaging.NewConsumer(broker, "billing", routes, messaging.WithInbox(store))
//
// For GORM applications, contrib/gormdovela/outbox builds the same store on
// a *gorm.DB.
//
// Times are stored as Unix milliseconds (BIGINT), the same in every database.
//
// Besides messaging.Store and messaging.Inbox, the store is a
// messaging.Failer (the relay sets aside the messages the broker refuses;
// Failed lists them and RetryFailed sends them again), a
// messaging.BacklogReader (for metrics) and a messaging.InboxPurger.
//
// The tables have a version, SchemaVersion. Migrate creates them or brings
// older ones up to it, and can run at every start. With a migration tool,
// apply Schema() once, and Upgrade(from) when a release raises the version.
package outbox

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/internal/dialect"
	"github.com/LautaroTiamat/dovela/messaging"
)

// maxID is the longest message ID the tables hold. Outbox IDs are UUIDs (36
// bytes); longer IDs received from other producers are hashed in the inbox.
const maxID = 100

// Dialect is the SQL dialect of the database.
type Dialect string

// The supported dialects.
const (
	Postgres  Dialect = "postgres"
	MySQL     Dialect = "mysql"
	SQLServer Dialect = "sqlserver"
	SQLite    Dialect = "sqlite"
)

// SchemaVersion is the version of the tables this package writes. It is the
// version Schema creates; a release that changes the tables raises it, says so
// in the changelog, and adds the statements that Migrate runs and Upgrade
// returns.
const SchemaVersion = 1

var (
	_ messaging.Store         = (*Store)(nil)
	_ messaging.Inbox         = (*Store)(nil)
	_ messaging.Failer        = (*Store)(nil)
	_ messaging.BacklogReader = (*Store)(nil)
	_ messaging.InboxPurger   = (*Store)(nil)
)

// Store is a messaging.Store and a messaging.Inbox on a SQL database.
type Store struct {
	conn   func(ctx context.Context) sqldovela.Querier
	tx     func(ctx context.Context, fn func(ctx context.Context) error) error
	d      Dialect
	outbox string
	inbox  string
	log    *slog.Logger
}

// Option configures a Store.
type Option func(*Store)

// WithTables names the tables ("dovela_outbox" and "dovela_inbox" by
// default); a schema prefix is allowed ("events.outbox").
func WithTables(outbox, inbox string) Option {
	return func(s *Store) { s.outbox, s.inbox = outbox, inbox }
}

// WithLogger sets the logger (slog.Default otherwise), which tells of the
// messages Claim sets aside.
func WithLogger(l *slog.Logger) Option {
	return func(s *Store) {
		if l != nil {
			s.log = l
		}
	}
}

// New returns a store on db, which reaches it through sqldovela.Conn and
// sqldovela.WithinTx.
func New(db *sql.DB, d Dialect, opts ...Option) (*Store, error) {
	if db == nil {
		return nil, errors.New("outbox: New needs a *sql.DB")
	}
	return NewWith(
		func(ctx context.Context) sqldovela.Querier { return sqldovela.Conn(ctx, db) },
		func(ctx context.Context, fn func(context.Context) error) error {
			return sqldovela.WithinTx(ctx, db, fn)
		},
		d, opts...)
}

// NewWith returns a store that reaches the database through conn (the
// handle of a context: its transaction or the pool) and runs transactions
// with tx, for data access layers other than sqldovela (GORM).
func NewWith(conn func(ctx context.Context) sqldovela.Querier, tx func(ctx context.Context, fn func(ctx context.Context) error) error, d Dialect, opts ...Option) (*Store, error) {
	if !dialect.Known(string(d)) {
		return nil, fmt.Errorf("outbox: unknown dialect %q", d)
	}
	s := &Store{conn: conn, tx: tx, d: d, outbox: "dovela_outbox", inbox: "dovela_inbox", log: slog.Default()}
	for _, o := range opts {
		o(s)
	}
	for _, t := range []string{s.outbox, s.inbox} {
		if !dialect.ValidTable(t) {
			return nil, fmt.Errorf("outbox: %q is not a valid table name", t)
		}
	}
	return s, nil
}

// Schema returns the statements that create the tables at SchemaVersion,
// for migration tools.
func (s *Store) Schema() string { return dialect.Script(s.ddl()) }

// Upgrade returns the statements that bring tables created at version from
// up to SchemaVersion, for migration tools; nothing when they are current.
// No release has changed the tables yet.
func (s *Store) Upgrade(from int) string {
	return ""
}

// Migrate creates the tables if they do not exist and upgrades older ones
// to SchemaVersion. It can run at every start, of several replicas at once:
// they take turns.
func (s *Store) Migrate(ctx context.Context) error {
	lock := dialect.MigrationLock(string(s.d), "dovela outbox "+s.outbox)
	if lock == "" {
		return s.migrate(ctx)
	}
	return s.tx(ctx, func(ctx context.Context) error {
		if _, err := s.conn(ctx).ExecContext(ctx, lock); err != nil {
			return fmt.Errorf("outbox: migrate: wait for another migration: %w", err)
		}
		return s.migrate(ctx)
	})
}

func (s *Store) migrate(ctx context.Context) error {
	db := s.conn(ctx)
	for _, st := range s.ddl() {
		if _, err := db.ExecContext(ctx, st); err != nil {
			return fmt.Errorf("outbox: migrate: %w", err)
		}
	}
	return nil
}

func (s *Store) ddl() []string {
	seq, blob, text, ifNot := "BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY", "BYTEA", "TEXT", "IF NOT EXISTS "
	// vc is the type of the short strings. SQL Server's VARCHAR holds only
	// the characters of the database's code page and turns the others into
	// ?, so IDs, topics and keys are NVARCHAR there. lastError holds 500
	// characters: an NVARCHAR counts UTF-16 units, two for some characters.
	vc, lastError := "VARCHAR", "VARCHAR(500)"
	switch s.d {
	case MySQL:
		seq, blob = "BIGINT AUTO_INCREMENT PRIMARY KEY", "LONGBLOB"
	case SQLServer:
		seq, blob, text, ifNot, vc = "BIGINT IDENTITY(1,1) PRIMARY KEY", "VARBINARY(MAX)", "NVARCHAR(MAX)", "", "NVARCHAR"
		lastError = "NVARCHAR(1000)"
	case SQLite:
		seq, blob = "INTEGER PRIMARY KEY AUTOINCREMENT", "BLOB"
	}
	outbox := `CREATE TABLE ` + ifNot + s.outbox + ` (
  seq ` + seq + `,
  id ` + vc + `(100) NOT NULL UNIQUE,
  topic ` + vc + `(255) NOT NULL,
  msg_key ` + vc + `(255) NOT NULL,
  payload ` + blob + ` NOT NULL,
  headers ` + text + ` NOT NULL,
  created_ms BIGINT NOT NULL,
  available_ms BIGINT NOT NULL,
  attempts INT NOT NULL,
  owner ` + vc + `(36) NULL,
  locked_ms BIGINT NULL,
  last_error ` + lastError + ` NULL,
  sent_ms BIGINT NULL,
  failed_ms BIGINT NULL
)`
	inbox := `CREATE TABLE ` + ifNot + s.inbox + ` (
  consumer ` + vc + `(200) NOT NULL,
  id ` + vc + `(100) NOT NULL,
  processed_ms BIGINT NOT NULL,
  PRIMARY KEY (consumer, id)
)`
	idx := strings.ReplaceAll(s.outbox, ".", "_") + "_due"
	index := `CREATE INDEX ` + ifNot + idx + ` ON ` + s.outbox + ` (sent_ms, available_ms, seq)`
	if s.d == SQLServer {
		// SQL Server has no IF NOT EXISTS for tables and indexes.
		outbox = `IF OBJECT_ID(N'` + s.outbox + `', N'U') IS NULL ` + outbox
		inbox = `IF OBJECT_ID(N'` + s.inbox + `', N'U') IS NULL ` + inbox
		index = `IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = N'` + idx + `' AND object_id = OBJECT_ID(N'` + s.outbox + `')) ` + index
	}
	if s.d == MySQL {
		// MySQL has no IF NOT EXISTS for indexes; the index goes in the table.
		outbox = strings.TrimSuffix(outbox, "\n)") + ",\n  INDEX " + idx + " (sent_ms, available_ms, seq)\n)"
		return []string{outbox, inbox}
	}
	return []string{outbox, inbox, index}
}

// q rewrites the ? placeholders of query for the dialect.
func (s *Store) q(query string) string { return dialect.Rebind(string(s.d), query) }

func marks(n int) string { return dialect.Marks(n) }

func ms(t time.Time) int64 { return t.UnixMilli() }

// addBatch is how many messages one INSERT stores: SQL Server takes 2,100
// parameters per statement.
const addBatch = 200

// Add implements messaging.Store. Many messages take several statements, in
// one transaction: all are stored or none.
func (s *Store) Add(ctx context.Context, msgs ...messaging.Message) error {
	if len(msgs) <= addBatch {
		return s.add(ctx, msgs)
	}
	return s.tx(ctx, func(ctx context.Context) error {
		for batch := range slices.Chunk(msgs, addBatch) {
			if err := s.add(ctx, batch); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) add(ctx context.Context, msgs []messaging.Message) error {
	if len(msgs) == 0 {
		return nil
	}
	const cols = 9
	now := time.Now()
	var args []any
	var rows []string
	for _, m := range msgs {
		if m.ID == "" || len(m.ID) > maxID {
			return fmt.Errorf("outbox: add: a message ID has 1 to %d bytes, not %d", maxID, len(m.ID))
		}
		h := m.Headers
		if h == nil {
			h = map[string]string{}
		}
		hb, err := json.Marshal(h)
		if err != nil {
			return err
		}
		payload := m.Payload
		if payload == nil {
			payload = []byte{}
		}
		at := m.Time
		if at.IsZero() {
			at = now
		}
		// Due at once, even with a time ahead of this clock.
		due := at
		if due.After(now) {
			due = now
		}
		rows = append(rows, "("+marks(cols)+")")
		args = append(args, m.ID, m.Topic, m.Key, payload, string(hb), ms(at), ms(due), 0, nil)
	}
	_, err := s.conn(ctx).ExecContext(ctx, s.q(`INSERT INTO `+s.outbox+` (id, topic, msg_key, payload, headers, created_ms, available_ms, attempts, sent_ms) VALUES `+strings.Join(rows, ", ")), args...)
	if err != nil {
		return fmt.Errorf("outbox: add: %w", err)
	}
	return nil
}

// Claim implements messaging.Store: it leases the due messages with one
// conditional update, so replicas never claim the same message, then reads
// them back. The messages waiting longest come first, and a claim costs the
// same however many are waiting. A message whose headers cannot be read (a row changed
// by hand) is set aside, as Fail does, and logged, so it does not hold back
// the others.
func (s *Store) Claim(ctx context.Context, owner string, limit int, lease time.Duration) ([]messaging.Pending, error) {
	now := time.Now()
	db := s.conn(ctx)
	due := `sent_ms IS NULL AND failed_ms IS NULL AND available_ms <= ? AND (locked_ms IS NULL OR locked_ms < ?)`
	var seqs []any
	// The order is the one of the index, so the database stops at the limit
	// instead of sorting the backlog. PostgreSQL only sees it with sent_ms,
	// although it is always NULL here.
	order := `available_ms, seq`
	if s.d == Postgres {
		order = `sent_ms, ` + order
	}
	sel := `SELECT seq FROM ` + s.outbox + ` WHERE ` + due + ` ORDER BY ` + order + ` LIMIT ` + strconv.Itoa(limit)
	if s.d == SQLServer {
		// READPAST: without row versioning (READ_COMMITTED_SNAPSHOT) the claim
		// would wait for every open transaction that has published. The lock
		// hint is what SQL Server asks for to allow it with row versioning.
		sel = `SELECT TOP (` + strconv.Itoa(limit) + `) seq FROM ` + s.outbox + skipLocked + ` WHERE ` + due + ` ORDER BY ` + order
	}
	rows, err := db.QueryContext(ctx, s.q(sel), ms(now), ms(now))
	if err != nil {
		return nil, fmt.Errorf("outbox: claim: %w", err)
	}
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			rows.Close()
			return nil, err
		}
		seqs = append(seqs, seq)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("outbox: claim: %w", err)
	}
	if len(seqs) == 0 {
		return nil, nil
	}
	// Only the messages still due are taken: another replica may have
	// claimed some since the select.
	if _, err := s.update(ctx, `owner = ?, locked_ms = ?, attempts = attempts + 1`, []any{owner, ms(now.Add(lease))},
		due, []any{ms(now), ms(now)}, "seq", seqs); err != nil {
		return nil, fmt.Errorf("outbox: claim: %w", err)
	}
	rows, err = db.QueryContext(ctx, s.q(`SELECT id, topic, msg_key, payload, headers, created_ms, attempts FROM `+s.byKey()+` WHERE owner = ? AND sent_ms IS NULL AND seq IN (`+marks(len(seqs))+`) ORDER BY seq`), append([]any{owner}, seqs...)...)
	if err != nil {
		return nil, fmt.Errorf("outbox: claim: %w", err)
	}
	defer rows.Close()
	var out []messaging.Pending
	type unreadable struct {
		id  string
		err error
	}
	var bad []unreadable
	for rows.Next() {
		var p messaging.Pending
		var headers string
		var created int64
		if err := rows.Scan(&p.ID, &p.Topic, &p.Key, &p.Payload, &headers, &created, &p.Attempts); err != nil {
			return nil, fmt.Errorf("outbox: claim: %w", err)
		}
		if err := json.Unmarshal([]byte(headers), &p.Headers); err != nil {
			bad = append(bad, unreadable{p.ID, err})
			continue
		}
		if len(p.Headers) == 0 {
			p.Headers = nil
		}
		p.Time = time.UnixMilli(created).UTC()
		out = append(out, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("outbox: claim: %w", err)
	}
	for _, b := range bad {
		if err := s.Fail(ctx, owner, b.id, "outbox: invalid headers: "+b.err.Error()); err != nil {
			return nil, err
		}
		s.log.ErrorContext(ctx, "outbox: a message has invalid headers; it was set aside and needs to be fixed by hand", "message_id", b.id, "table", s.outbox, "error", b.err)
	}
	return out, nil
}

// The relay changes rows while other transactions hold the messages they have
// just published. MySQL and SQL Server lock the rows a statement reads, not
// only those it changes, and for a short list of keys in a small table, or with
// old statistics, they prefer to read the whole table: the relay would wait for
// the longest of those transactions, its leases would run out meanwhile, and
// the messages would be published twice. So the statements by key say to look
// the rows up.

// byKey is the outbox table in a query that names rows by seq or, in SQL
// Server, by id.
func (s *Store) byKey() string {
	switch s.d {
	case MySQL:
		return s.outbox + " FORCE INDEX (PRIMARY)"
	case SQLServer:
		return s.outbox + " WITH (FORCESEEK)"
	}
	return s.outbox
}

// update changes the messages whose column col is in keys and that meet where.
func (s *Store) update(ctx context.Context, set string, setArgs []any, where string, whereArgs []any, col string, keys []any) (sql.Result, error) {
	where += ` AND ` + col + ` IN (` + marks(len(keys)) + `)`
	if s.d == SQLServer {
		// FORCESEEK is refused on the table of an UPDATE, but not inside it.
		return s.conn(ctx).ExecContext(ctx, s.q(`WITH found AS (SELECT * FROM `+s.byKey()+` WHERE `+where+`) UPDATE found SET `+set),
			slices.Concat(whereArgs, keys, setArgs)...)
	}
	return s.conn(ctx).ExecContext(ctx, s.q(`UPDATE `+s.byKey()+` SET `+set+` WHERE `+where), slices.Concat(setArgs, whereArgs, keys)...)
}

// keys is the column, and its values, with which update names the messages with
// ids. MySQL needs their seq (the name of the index on id depends
// on who created the table), which it reads without locks.
func (s *Store) keys(ctx context.Context, ids []string) (col string, keys []any, err error) {
	keys = make([]any, len(ids))
	for i, id := range ids {
		keys[i] = id
	}
	if s.d != MySQL || len(ids) == 0 {
		return "id", keys, nil
	}
	rows, err := s.conn(ctx).QueryContext(ctx, `SELECT seq FROM `+s.outbox+` WHERE id IN (`+marks(len(ids))+`)`, keys...)
	if err != nil {
		return "", nil, err
	}
	keys = keys[:0:0]
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			_ = rows.Close()
			return "", nil, err
		}
		keys = append(keys, seq)
	}
	return "seq", keys, errors.Join(rows.Err(), rows.Close())
}

// skipLocked makes a read of SQL Server pass over the rows that other
// transactions hold, instead of waiting for them.
const skipLocked = " WITH (READCOMMITTEDLOCK, READPAST)"

// Sent implements messaging.Store.
func (s *Store) Sent(ctx context.Context, owner string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	col, keys, err := s.keys(ctx, ids)
	if err != nil {
		return fmt.Errorf("outbox: sent: %w", err)
	}
	if len(keys) == 0 {
		return nil
	}
	if _, err := s.update(ctx, `sent_ms = ?, owner = NULL, locked_ms = NULL, last_error = NULL`, []any{ms(time.Now())},
		`owner = ?`, []any{owner}, col, keys); err != nil {
		return fmt.Errorf("outbox: sent: %w", err)
	}
	return nil
}

// Retry implements messaging.Store.
func (s *Store) Retry(ctx context.Context, owner, id string, at time.Time, reason string) error {
	_, err := s.conn(ctx).ExecContext(ctx, s.q(`UPDATE `+s.outbox+` SET available_ms = ?, owner = NULL, locked_ms = NULL, last_error = ? WHERE owner = ? AND id = ?`),
		ms(at), dialect.Truncate(reason, 500), owner, id)
	if err != nil {
		return fmt.Errorf("outbox: retry: %w", err)
	}
	return nil
}

// Purge implements messaging.Store; it also forgets the inbox records older
// than before. Messages set aside are kept. On MySQL and SQL Server, where
// one large DELETE would block the messages being published or consumed, it
// deletes in batches.
func (s *Store) Purge(ctx context.Context, before time.Time) (int64, error) {
	n, err := s.purgeOutbox(ctx, before)
	if err != nil {
		return n, fmt.Errorf("outbox: purge: %w", err)
	}
	if _, err := s.PurgeInbox(ctx, before); err != nil {
		return n, err
	}
	return n, nil
}

// purgeBatch is how many rows one statement of a purge deletes: below the
// 5,000 locks at which SQL Server locks the whole table, and within the 2,100
// parameters it takes.
const purgeBatch = 1000

func (s *Store) purgeOutbox(ctx context.Context, before time.Time) (int64, error) {
	del := `DELETE FROM ` + s.outbox + ` WHERE sent_ms IS NOT NULL AND sent_ms < ?`
	batched := true
	switch s.d {
	case MySQL:
		del += ` ORDER BY sent_ms LIMIT ` + strconv.Itoa(purgeBatch)
	case SQLServer:
		del = `DELETE TOP (` + strconv.Itoa(purgeBatch) + `) FROM ` + s.outbox + skipLocked + ` WHERE sent_ms IS NOT NULL AND sent_ms < ?`
	default:
		batched = false
	}
	var total int64
	for {
		n, err := affected(s.conn(ctx).ExecContext(ctx, s.q(del), ms(before)))
		total += n
		if err != nil || !batched || n < purgeBatch {
			return total, err
		}
	}
}

// affected is the number of rows res changed.
func affected(res sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PurgeInbox implements messaging.InboxPurger. Like Purge, it deletes in
// batches on MySQL and SQL Server.
func (s *Store) PurgeInbox(ctx context.Context, before time.Time) (int64, error) {
	var n int64
	var err error
	if s.d == MySQL || s.d == SQLServer {
		n, err = s.walkInbox(ctx, before)
	} else {
		n, err = affected(s.conn(ctx).ExecContext(ctx, s.q(`DELETE FROM `+s.inbox+` WHERE processed_ms < ?`), ms(before)))
	}
	if err != nil {
		return n, fmt.Errorf("outbox: purge inbox: %w", err)
	}
	return n, nil
}

// walkInbox deletes the old records of the inbox. Nothing indexes their time,
// and a DELETE that scans the table locks the records it passes over, in
// MySQL until it ends: every consumer would wait. Instead it goes through the
// table once, in the order of its key, reading the old records without locks
// and deleting them by key.
func (s *Store) walkInbox(ctx context.Context, before time.Time) (int64, error) {
	where := ` WHERE processed_ms < ? AND consumer >= ? AND (consumer > ? OR id > ?) ORDER BY consumer, id`
	sel := `SELECT consumer, id FROM ` + s.inbox + where + ` LIMIT ` + strconv.Itoa(purgeBatch)
	if s.d == SQLServer {
		sel = `SELECT TOP (` + strconv.Itoa(purgeBatch) + `) consumer, id FROM ` + s.inbox + skipLocked + where
	}
	var total int64
	var consumer, id string // the last record read
	for {
		rows, err := s.conn(ctx).QueryContext(ctx, s.q(sel), ms(before), consumer, consumer, id)
		if err != nil {
			return total, err
		}
		read := 0
		old := map[string][]any{} // the IDs by consumer
		for rows.Next() {
			if err := rows.Scan(&consumer, &id); err != nil {
				_ = rows.Close()
				return total, err
			}
			old[consumer] = append(old[consumer], id)
			read++
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return total, err
		}
		for c, ids := range old {
			n, err := affected(s.conn(ctx).ExecContext(ctx, s.q(`DELETE FROM `+s.inbox+` WHERE consumer = ? AND id IN (`+marks(len(ids))+`)`), append([]any{c}, ids...)...))
			total += n
			if err != nil {
				return total, err
			}
		}
		if read < purgeBatch {
			return total, nil
		}
	}
}

// Fail implements messaging.Failer: the message is kept, with the reason,
// and never claimed until RetryFailed.
func (s *Store) Fail(ctx context.Context, owner, id, reason string) error {
	_, err := s.conn(ctx).ExecContext(ctx, s.q(`UPDATE `+s.outbox+` SET failed_ms = ?, available_ms = ?, owner = NULL, locked_ms = NULL, last_error = ? WHERE owner = ? AND id = ?`),
		ms(time.Now()), int64(math.MaxInt64), dialect.Truncate(reason, 500), owner, id)
	if err != nil {
		return fmt.Errorf("outbox: fail: %w", err)
	}
	return nil
}

// Failed is a message set aside by the relay.
type Failed struct {
	ID    string
	Topic string
	// Error is why the broker refused it, the last time.
	Error    string
	Attempts int
	// Created is when it was stored; FailedAt, when it was set aside.
	Created  time.Time
	FailedAt time.Time
}

// Failed returns up to limit (1 to 1000) messages set aside, oldest first.
func (s *Store) Failed(ctx context.Context, limit int) ([]Failed, error) {
	limit = min(max(limit, 1), 1000)
	sel := `SELECT id, topic, COALESCE(last_error, ''), attempts, created_ms, failed_ms FROM ` + s.outbox + ` WHERE sent_ms IS NULL AND failed_ms IS NOT NULL ORDER BY seq LIMIT ` + strconv.Itoa(limit)
	if s.d == SQLServer {
		sel = `SELECT TOP (` + strconv.Itoa(limit) + `) id, topic, COALESCE(last_error, N''), attempts, created_ms, failed_ms FROM ` + s.outbox + skipLocked + ` WHERE sent_ms IS NULL AND failed_ms IS NOT NULL ORDER BY seq`
	}
	rows, err := s.conn(ctx).QueryContext(ctx, sel)
	if err != nil {
		return nil, fmt.Errorf("outbox: failed: %w", err)
	}
	defer rows.Close()
	var out []Failed
	for rows.Next() {
		var f Failed
		var created, failed int64
		if err := rows.Scan(&f.ID, &f.Topic, &f.Error, &f.Attempts, &created, &failed); err != nil {
			return nil, fmt.Errorf("outbox: failed: %w", err)
		}
		f.Created, f.FailedAt = time.UnixMilli(created).UTC(), time.UnixMilli(failed).UTC()
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("outbox: failed: %w", err)
	}
	return out, nil
}

// RetryFailed makes the messages set aside with ids due again, with their
// attempts reset, and returns how many it found. IDs of other messages are
// ignored.
func (s *Store) RetryFailed(ctx context.Context, ids ...string) (int64, error) {
	var total int64
	for len(ids) > 0 {
		n := min(len(ids), 500)
		col, keys, err := s.keys(ctx, ids[:n])
		if err != nil {
			return total, fmt.Errorf("outbox: retry failed: %w", err)
		}
		ids = ids[n:]
		if len(keys) == 0 {
			continue
		}
		res, err := s.update(ctx, `failed_ms = NULL, available_ms = ?, attempts = 0`, []any{ms(time.Now())},
			`sent_ms IS NULL AND failed_ms IS NOT NULL`, nil, col, keys)
		if err != nil {
			return total, fmt.Errorf("outbox: retry failed: %w", err)
		}
		c, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("outbox: retry failed: %w", err)
		}
		total += c
	}
	return total, nil
}

// Backlog implements messaging.BacklogReader.
func (s *Store) Backlog(ctx context.Context) (messaging.Backlog, error) {
	var b messaging.Backlog
	var pending, failed int64
	var oldest sql.NullInt64
	// Not QueryRowContext: GORM's returns a row that panics when its statement
	// cache is on and the database is down.
	from := s.outbox
	if s.d == SQLServer {
		from += skipLocked // not published yet: not waiting either
	}
	rows, err := s.conn(ctx).QueryContext(ctx, `SELECT COALESCE(SUM(CASE WHEN failed_ms IS NULL THEN 1 ELSE 0 END), 0), MIN(CASE WHEN failed_ms IS NULL THEN created_ms END), COALESCE(SUM(CASE WHEN failed_ms IS NULL THEN 0 ELSE 1 END), 0) FROM `+from+` WHERE sent_ms IS NULL`)
	if err != nil {
		return b, fmt.Errorf("outbox: backlog: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		err = rows.Scan(&pending, &oldest, &failed)
	}
	if err := errors.Join(err, rows.Err()); err != nil {
		return b, fmt.Errorf("outbox: backlog: %w", err)
	}
	b.Pending, b.Failed = pending, failed
	if oldest.Valid {
		b.Oldest = time.UnixMilli(oldest.Int64).UTC()
	}
	return b, nil
}

// Once implements messaging.Inbox: in one transaction it records the
// message, unless it is already recorded, and runs fn. The same message
// delivered twice at once runs once: the second delivery waits for the first
// and does nothing if that one commits. Different messages never wait for
// each other.
func (s *Store) Once(ctx context.Context, consumer, id string, fn func(ctx context.Context) error) error {
	return s.tx(ctx, func(ctx context.Context) error {
		var query string
		if len(id) > maxID {
			// Longer IDs from other producers: their hash fits and is as unique.
			sum := sha256.Sum256([]byte(id))
			id = "sha256:" + hex.EncodeToString(sum[:])
		}
		args := []any{consumer, id, ms(time.Now())}
		switch s.d {
		case Postgres, SQLite:
			query = `INSERT INTO ` + s.inbox + ` (consumer, id, processed_ms) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`
		case MySQL:
			// Not INSERT IGNORE, which would hide other errors too, nor a NOT
			// EXISTS, whose gap locks make deliveries of different messages
			// deadlock. A new record counts as 1 row and a duplicate as 2, with
			// the connection's CLIENT_FOUND_ROWS flag or without it, because
			// the update always changes the row.
			query = `INSERT INTO ` + s.inbox + ` (consumer, id, processed_ms) VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE processed_ms = processed_ms + 1`
		case SQLServer:
			// Not a NOT EXISTS, whose range locks put every delivery in line.
			// XACT_ABORT off (for this batch only) keeps the transaction
			// usable after the duplicate key.
			query = `SET XACT_ABORT OFF; BEGIN TRY INSERT INTO ` + s.inbox + ` (consumer, id, processed_ms) VALUES (?, ?, ?); END TRY BEGIN CATCH IF ERROR_NUMBER() NOT IN (2601, 2627) THROW; END CATCH`
		}
		n, err := affected(s.conn(ctx).ExecContext(ctx, s.q(query), args...))
		if err != nil {
			return fmt.Errorf("outbox: inbox: %w", err)
		}
		if n != 1 {
			return nil // processed before
		}
		return fn(ctx)
	})
}
