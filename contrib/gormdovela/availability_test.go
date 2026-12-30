package gormdovela

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	"github.com/LautaroTiamat/dovela/fault"
)

func TestUnavailable(t *testing.T) {
	down := []error{
		driver.ErrBadConn,
		io.EOF,
		fmt.Errorf("read: %w", io.ErrUnexpectedEOF),
		&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
		&net.DNSError{Err: "no such host", Name: "db"},
	}
	for _, err := range down {
		got := unavailable(context.Background(), "any", err)
		f, ok := fault.As(got)
		if !errors.Is(got, ErrUnavailable) || !ok || f.RetryAfter() != 5*time.Second || !errors.Is(got, err) {
			t.Errorf("%v should become database_unavailable with Retry-After and keep its cause: %v", err, got)
		}
		if again := unavailable(context.Background(), "any", got); again != got {
			t.Errorf("translating twice changes the error: %v", again)
		}
	}
	late, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	for _, err := range []error{nil, errors.New("syntax error"), context.Canceled, fmt.Errorf("q: %w", context.DeadlineExceeded), gorm.ErrRecordNotFound} {
		if got := unavailable(late, "any", err); got != err {
			t.Errorf("%v is not an outage: %v", err, got)
		}
	}
}

// The time limit of the driver to connect is an outage, unlike the end of the
// request's own time, although both errors are context.DeadlineExceeded.
func TestDriverTimeout(t *testing.T) {
	err := fmt.Errorf("failed to connect: %w", context.DeadlineExceeded)
	if got := unavailable(context.Background(), "any", err); !errors.Is(got, ErrUnavailable) {
		t.Errorf("a connection that took too long: %v", got)
	}
}

// connectErr is an error of opening a connection, as sqldovela's connectors
// return it.
type connectErr struct{ error }

func (connectErr) ConnectFailed() bool { return true }
func (e connectErr) Unwrap() error     { return e.error }

// A write whose connection the server turned away was never sent.
func TestWriteRefusedByTheServer(t *testing.T) {
	full, password := errors.New("too many connections"), errors.New("wrong password")
	outage.Register("refusing", func(err error) bool { return errors.Is(err, full) })
	ctx := context.Background()
	if got := unavailableWrite(ctx, "refusing", connectErr{full}); !errors.Is(got, ErrUnavailable) {
		t.Errorf("no free connections: %v", got)
	}
	if got := unavailableWrite(ctx, "refusing", full); errors.Is(got, ErrUnavailable) {
		t.Errorf("the same error during the statement leaves it in doubt: %v", got)
	}
	if got := unavailableWrite(ctx, "refusing", connectErr{password}); errors.Is(got, ErrUnavailable) {
		t.Errorf("a wrong password is no outage: %v", got)
	}
}

// An INSERT … RETURNING is a write too when it runs with Raw and Take.
func TestRawInsertInDoubt(t *testing.T) {
	db, err := Open(context.Background(), sqlite.Open(filepath.Join(t.TempDir(), "r.db")), Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Close(db) })
	if err := db.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	reset := &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}
	if err := db.Callback().Query().After("gorm:query").Register("test:reset", func(tx *gorm.DB) { _ = tx.AddError(reset) }); err != nil {
		t.Fatal(err)
	}
	var row struct{ ID int }
	if err := db.Raw("INSERT INTO t (name) VALUES ('c') RETURNING id").Take(&row).Error; errors.Is(err, ErrUnavailable) || !errors.Is(err, reset) {
		t.Errorf("the insert may have been applied: %v", err)
	}
	if err := db.Raw("SELECT id FROM t").Take(&row).Error; !errors.Is(err, ErrUnavailable) {
		t.Errorf("a read is an outage: %v", err)
	}
}

// queriesThatWrite are statements that trace.DescribeSQL reads as a SELECT
// although they may write, and readsOnly are reads that look like them. They
// are the statements of the same test of sqldovela.
var queriesThatWrite = []string{
	// Queries that write although they start as a read.
	"WITH n AS (INSERT INTO t (a) VALUES (1) RETURNING id) SELECT id FROM n",
	"WITH n AS (UPDATE t SET a = 1 RETURNING id) SELECT id FROM n",
	"with n as (delete from t returning id) select id from n",
	"WITH n AS (MERGE INTO t USING s ON t.id = s.id WHEN MATCHED THEN UPDATE SET a = 1 RETURNING t.id) SELECT id FROM n",
	"WITH a AS (SELECT 1), n AS (\n\tDELETE FROM t RETURNING id\n) SELECT id FROM n",
	"SELECT id, a INTO backup FROM t",
	"SELECT id FROM t; DELETE FROM t",
	"SELECT id FROM t -- all\n; UPDATE t SET a = 1",
	"SELECT 1; EXEC purge",
	"(SELECT id INTO backup FROM t)",
	// A batch of SQL Server needs no semicolon between its statements.
	"SELECT 1 TRUNCATE TABLE t",
	"SELECT 1 DROP TABLE t",
	"SELECT 1 ALTER TABLE t ADD b int",
	"SELECT 1\u00a0DELETE FROM t",
	"SELECT 1.DELETE FROM t",
	"SELECT 1 sp:DELETE FROM t",
	// Text that the databases do not read in the same way may write: an
	// apostrophe in what only some of them take as a comment or as a name
	// would hide the statement that follows.
	"WITH n AS ( --don't log\n INSERT INTO t VALUES (9) RETURNING a) --don't\nSELECT a FROM n",
	"SELECT 1 --it's fine\n; DELETE FROM t --it's done",
	"SELECT 1 --/*\n; DELETE FROM t --*/",
	"SELECT 1 /* /* */ ' */; DELETE FROM t --'",
	"SELECT 1 -- x\r; DELETE FROM t",
	"SELECT 1 # it's\n; DELETE FROM t # it's",
	"SELECT 1 /*M! ; DELETE FROM t */",
	"SELECT [Owner's name] INTO bak FROM t WHERE [Owner's name] = 1",
	"SELECT [a -- b] FROM t DELETE FROM t",
	"SELECT [a /* b] FROM t DELETE FROM t",
	"SELECT [Owner's name] FROM t; DELETE FROM t WHERE [Owner's name] = 1",
	"SELECT 'it\\'s'; DELETE FROM t; SELECT 'x'",
	"SELECT $$a'b$$; DELETE FROM t",
	"SELECT 'open; DELETE FROM t",
	"SELECT 1 /* open; DELETE FROM t",
}

var readsOnly = []string{
	"SELECT id FROM t WHERE name = 'insert into' OR name = 'delete'",
	"SELECT id FROM t WHERE name = 'it''s; DELETE FROM t'",
	"SELECT \"update\", [delete], `into` FROM t",
	"SELECT id FROM t -- delete the old ones\n WHERE a = 1",
	"SELECT id /* insert into */ FROM t",
	"SELECT id FROM t FOR UPDATE",
	"SELECT id FROM t FOR NO KEY UPDATE SKIP LOCKED",
	"SELECT updated_at, deleted, inserts FROM t;",
	"WITH n AS (SELECT id FROM t) SELECT id FROM n",
	"SELECT 1; SELECT 2",
	"VALUES (1)",
	"SHOW TABLES",
	// Without a word that writes, a text is a read however the database
	// reads its backslashes, quotes and comments, as it was in v1.2.0.
	"SELECT a FROM t WHERE a LIKE ? ESCAPE '\\'",
	"SELECT a FROM t WHERE a ~ '^\\d+$'",
	"SELECT a FROM t WHERE path = 'C:\\tmp\\'",
	"SELECT a FROM t --don't sort\n WHERE a = 1",
	"SELECT a FROM t # don't sort\n WHERE a = 1",
	"SELECT [Owner's name] FROM t",
	"SELECT $tag$ x $tag$",
	"SELECT a FROM t INNER MERGE JOIN u ON u.id = t.id OPTION (MERGE JOIN)",
	"SELECT REPLACE(a, 'x', 'y') FROM t",
}

// A Raw query that may write is not an outage when it fails outside a
// transaction after it was sent: a retry could apply it twice.
func TestRawQueriesThatWriteAreInDoubt(t *testing.T) {
	broken := errors.New("connection broke")
	outage.Register("sqlite", func(err error) bool { return errors.Is(err, broken) })
	t.Cleanup(func() { outage.Register("sqlite", nil) })
	db, err := Open(context.Background(), sqlite.Open(filepath.Join(t.TempDir(), "q.db")), Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Close(db) })
	// fail makes the statements fail with the error in their context, before
	// they reach the database.
	type failKey struct{}
	fail := func(tx *gorm.DB) {
		if err, ok := tx.Statement.Context.Value(failKey{}).(error); ok {
			_ = tx.AddError(err)
		}
	}
	cb := db.Callback()
	if err := errors.Join(
		cb.Query().Before("gorm:query").Register("test:fail", fail),
		cb.Row().Before("gorm:row").Register("test:fail", fail),
	); err != nil {
		t.Fatal(err)
	}
	failing := context.WithValue(context.Background(), failKey{}, broken)
	never := context.WithValue(context.Background(), failKey{}, driver.ErrBadConn)
	type row struct{ ID int }
	for _, query := range queriesThatWrite {
		var id int
		if err := db.WithContext(failing).Raw(query).Scan(&id).Error; errors.Is(err, ErrUnavailable) || !errors.Is(err, broken) {
			t.Errorf("Scan of %q may have been applied, so it is not an outage: %v", query, err)
		}
		var rows []row
		if err := db.WithContext(failing).Raw(query).Find(&rows).Error; errors.Is(err, ErrUnavailable) || !errors.Is(err, broken) {
			t.Errorf("Find of %q may have been applied, so it is not an outage: %v", query, err)
		}
		if err := db.WithContext(never).Raw(query).Scan(&id).Error; !errors.Is(err, ErrUnavailable) {
			t.Errorf("%q was never sent: %v", query, err)
		}
		err := WithinTx(context.Background(), db, func(ctx context.Context) error {
			return Conn(context.WithValue(ctx, failKey{}, broken), db).Raw(query).Scan(&id).Error
		})
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("%q in a transaction is rolled back, so it is an outage: %v", query, err)
		}
	}
	for _, query := range readsOnly {
		var id int
		if err := db.WithContext(failing).Raw(query).Scan(&id).Error; !errors.Is(err, ErrUnavailable) {
			t.Errorf("%q is a read, so its failure is an outage: %v", query, err)
		}
	}
}

// listError is an error that == cannot compare, such as go-mssqldb's.
type listError []string

func (l listError) Error() string { return fmt.Sprint([]string(l)) }

// WithinTx returns any error of fn, and turns the conflict the server reports
// among the rows of a query into ErrTransactionConflict.
func TestWithinTxErrors(t *testing.T) {
	outage.RegisterConflict("sqlite", func(err error) bool { return errors.Is(err, errDeadlock) })
	t.Cleanup(func() { outage.RegisterConflict("sqlite", nil) })
	db, err := Open(context.Background(), sqlite.Open(filepath.Join(t.TempDir(), "e.db")), Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Close(db) })
	run := func(e error) error {
		return WithinTx(context.Background(), db, func(context.Context) error { return e })
	}
	if err := run(listError{"title is required"}); err == nil || err.Error() != "[title is required]" {
		t.Errorf("uncomparable error: %v", err)
	}
	if err := run(fmt.Errorf("lock: %w", errDeadlock)); !errors.Is(err, ErrTransactionConflict) || !errors.Is(err, errDeadlock) {
		t.Errorf("deadlock: %v", err)
	}
	own := fault.Conflict("busy", "Busy.")
	if err := run(own.Wrap(errDeadlock)); !errors.Is(err, own) || errors.Is(err, ErrTransactionConflict) {
		t.Errorf("the error the application chose: %v", err)
	}
}

// A database opened by Open turns outages into ErrUnavailable, in statements
// and in transactions; a database only instrumented keeps its errors.
func TestOpenWatchesAvailability(t *testing.T) {
	outage.Register("sqlite", func(err error) bool { return err.Error() == "sql: database is closed" })
	t.Cleanup(func() { outage.Register("sqlite", nil) })

	db, err := Open(context.Background(), sqlite.Open(filepath.Join(t.TempDir(), "a.db")), Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !watched(db) || watchAvailability(db) != nil {
		t.Fatal("Open watches availability, once")
	}
	plain, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "b.db")), &gorm.Config{})
	if err != nil || Instrument(plain) != nil {
		t.Fatal(err)
	}
	for _, d := range []*gorm.DB{db, plain} {
		sqlDB, _ := d.DB()
		_ = sqlDB.Close()
	}

	var n int64
	if err := db.Table("sqlite_master").Count(&n).Error; !errors.Is(err, ErrUnavailable) {
		t.Errorf("statement: %v", err)
	}
	ran := false
	err = WithinTx(context.Background(), db, func(context.Context) error { ran = true; return nil })
	if !errors.Is(err, ErrUnavailable) || ran {
		t.Errorf("a transaction that cannot begin: %v (ran %v)", err, ran)
	}
	if err := WithinTx(context.Background(), plain, func(context.Context) error { return nil }); err == nil || errors.Is(err, ErrUnavailable) {
		t.Errorf("an instrumented database keeps its error: %v", err)
	}
	if err := plain.Table("sqlite_master").Count(&n).Error; err == nil || errors.Is(err, ErrUnavailable) {
		t.Errorf("an instrumented database keeps its statement error: %v", err)
	}
}

// A COMMIT or a write outside a transaction is an outage only when it
// certainly never reached the server.
func TestUnavailableWrite(t *testing.T) {
	for _, err := range []error{
		driver.ErrBadConn,
		fmt.Errorf("x: %w", sql.ErrConnDone),
		&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
		&net.DNSError{Err: "no such host", Name: "db"},
	} {
		if got := unavailableWrite(context.Background(), "any", err); !errors.Is(got, ErrUnavailable) || !errors.Is(got, err) {
			t.Errorf("%v was never sent: %v", err, got)
		}
	}
	for _, err := range []error{
		nil,
		io.EOF,
		&net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")},
		fmt.Errorf("read: %w", io.ErrUnexpectedEOF),
		context.Canceled,
	} {
		if got := unavailableWrite(context.Background(), "any", err); got != err {
			t.Errorf("%v may have been applied: %v", err, got)
		}
	}
}

// Through a database opened by Open, a write outside a transaction whose
// outcome is unknown keeps its error, while the same failure in a read or
// inside a transaction is an outage, and so is a write that was never sent.
func TestWritesInDoubt(t *testing.T) {
	broken := errors.New("connection broke")
	outage.Register("sqlite", func(err error) bool { return errors.Is(err, broken) })
	t.Cleanup(func() { outage.Register("sqlite", nil) })
	db, err := Open(context.Background(), sqlite.Open(filepath.Join(t.TempDir(), "w.db")), Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Close(db) })
	if err := db.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	// fail makes the statements fail with the error in their context.
	type failKey struct{}
	fail := func(tx *gorm.DB) {
		if err, ok := tx.Statement.Context.Value(failKey{}).(error); ok {
			_ = tx.AddError(err)
		}
	}
	cb := db.Callback()
	if err := errors.Join(
		cb.Create().Before("gorm:create").Register("test:fail", fail),
		cb.Query().Before("gorm:query").Register("test:fail", fail),
		cb.Row().Before("gorm:row").Register("test:fail", fail),
		cb.Raw().Before("gorm:raw").Register("test:fail", fail),
	); err != nil {
		t.Fatal(err)
	}
	type row struct {
		ID   int
		Name string
	}
	failing := context.WithValue(context.Background(), failKey{}, broken)

	if err := db.WithContext(failing).Table("t").Create(&row{Name: "a"}).Error; errors.Is(err, ErrUnavailable) || !errors.Is(err, broken) {
		t.Errorf("create outside a transaction: %v", err)
	}
	if err := db.WithContext(failing).Exec("UPDATE t SET name = 'b'").Error; errors.Is(err, ErrUnavailable) || !errors.Is(err, broken) {
		t.Errorf("exec outside a transaction: %v", err)
	}
	var id int
	if err := db.WithContext(failing).Raw("INSERT INTO t (name) VALUES ('c') RETURNING id").Scan(&id).Error; errors.Is(err, ErrUnavailable) || !errors.Is(err, broken) {
		t.Errorf("insert returning outside a transaction: %v", err)
	}
	var rows []row
	if err := db.WithContext(failing).Table("t").Find(&rows).Error; !errors.Is(err, ErrUnavailable) {
		t.Errorf("read: %v", err)
	}
	if err := db.WithContext(failing).Raw("SELECT id FROM t").Scan(&id).Error; !errors.Is(err, ErrUnavailable) {
		t.Errorf("raw read: %v", err)
	}
	err = WithinTx(context.Background(), db, func(ctx context.Context) error {
		return Conn(context.WithValue(ctx, failKey{}, broken), db).Table("t").Create(&row{Name: "d"}).Error
	})
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("create in a transaction: %v", err)
	}
	never := context.WithValue(context.Background(), failKey{}, driver.ErrBadConn)
	if err := db.WithContext(never).Table("t").Create(&row{Name: "e"}).Error; !errors.Is(err, ErrUnavailable) {
		t.Errorf("a write never sent: %v", err)
	}

	// A COMMIT that fails is returned as it is: here fn ends the transaction
	// itself, so GORM's COMMIT fails after reaching the server.
	outage.Register("sqlite", func(error) bool { return true })
	err = WithinTx(context.Background(), db, func(ctx context.Context) error {
		return Conn(ctx, db).Exec("COMMIT").Error
	})
	if err == nil || errors.Is(err, ErrUnavailable) {
		t.Errorf("commit: %v", err)
	}
}
