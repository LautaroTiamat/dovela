//lint:file-ignore SA1019 the tests drive the legacy driver interfaces the wrapper forwards

package sqldovela

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/LautaroTiamat/dovela/fault"
	"github.com/LautaroTiamat/dovela/trace"
)

// --- a configurable fake driver --------------------------------------------

// fake holds what the fake connections return and records what they saw.
type fake struct {
	connectErr error
	execErr    error // returned by every statement
	nextErr    error // returned by Next after the first row
	commitErr  error
	pingErr    error
	resetErr   error
	valid      bool
	prepared   int
	checked    []string // CheckNamedValue calls, by whom
	converter  bool     // statements implement driver.ColumnConverter
	stmtCheck  bool     // statements implement driver.NamedValueChecker
	data       [][]driver.Value
}

type fakeConnector struct {
	f  *fake
	mk func(*fake) driver.Conn
}

func (c fakeConnector) Connect(context.Context) (driver.Conn, error) {
	if c.f.connectErr != nil {
		return nil, c.f.connectErr
	}
	return c.mk(c.f), nil
}
func (c fakeConnector) Driver() driver.Driver { return fakeDriver{c} }

type fakeDriver struct{ c fakeConnector }

func (d fakeDriver) Open(string) (driver.Conn, error) { return d.c.Connect(context.Background()) }

// oldConn implements only driver.Conn, as the first drivers did.
type oldConn struct{ f *fake }

func (c *oldConn) Prepare(query string) (driver.Stmt, error) {
	c.f.prepared++
	if c.f.execErr != nil && strings.Contains(query, "prepare-fails") {
		return nil, c.f.execErr
	}
	s := &oldStmt{f: c.f}
	switch {
	case c.f.converter:
		return &convStmt{s}, nil
	case c.f.stmtCheck:
		return &checkStmt{s}, nil
	}
	return s, nil
}
func (c *oldConn) Close() error              { return nil }
func (c *oldConn) Begin() (driver.Tx, error) { return &fakeTx{f: c.f}, c.f.execErr }

type oldStmt struct{ f *fake }

func (s *oldStmt) Close() error  { return nil }
func (s *oldStmt) NumInput() int { return -1 }
func (s *oldStmt) Exec(args []driver.Value) (driver.Result, error) {
	if s.f.execErr != nil {
		return nil, s.f.execErr
	}
	return driver.RowsAffected(len(args)), nil
}
func (s *oldStmt) Query([]driver.Value) (driver.Rows, error) {
	if s.f.execErr != nil {
		return nil, s.f.execErr
	}
	return &oldRows{f: s.f}, nil
}

type convStmt struct{ *oldStmt }

func (s *convStmt) ColumnConverter(int) driver.ValueConverter { return upper{} }

type upper struct{}

func (upper) ConvertValue(v any) (driver.Value, error) {
	if s, ok := v.(string); ok {
		return strings.ToUpper(s), nil
	}
	return driver.DefaultParameterConverter.ConvertValue(v)
}

type checkStmt struct{ *oldStmt }

func (s *checkStmt) CheckNamedValue(nv *driver.NamedValue) error {
	s.f.checked = append(s.f.checked, "stmt")
	return driver.ErrSkip
}

type fakeTx struct{ f *fake }

func (t *fakeTx) Commit() error   { return t.f.commitErr }
func (t *fakeTx) Rollback() error { return nil }

type oldRows struct {
	f *fake
	i int
}

func (r *oldRows) Columns() []string { return []string{"name", "blob"} }
func (r *oldRows) Close() error      { return nil }
func (r *oldRows) Next(dest []driver.Value) error {
	if r.i >= len(r.f.data) {
		return io.EOF
	}
	if r.i > 0 && r.f.nextErr != nil {
		return r.f.nextErr
	}
	copy(dest, r.f.data[r.i])
	r.i++
	return nil
}

// newConn implements every optional interface.
type newConn struct{ oldConn }

func (c *newConn) PrepareContext(_ context.Context, query string) (driver.Stmt, error) {
	return c.Prepare(query)
}
func (c *newConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &fakeTx{f: c.f}, c.f.execErr
}
func (c *newConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "skip") {
		return nil, driver.ErrSkip
	}
	if c.f.execErr != nil {
		return nil, c.f.execErr
	}
	return driver.RowsAffected(len(args)), nil
}
func (c *newConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "skip") {
		return nil, driver.ErrSkip
	}
	if c.f.execErr != nil {
		return nil, c.f.execErr
	}
	return &fullRows{oldRows{f: c.f}}, nil
}
func (c *newConn) Ping(context.Context) error         { return c.f.pingErr }
func (c *newConn) ResetSession(context.Context) error { return c.f.resetErr }
func (c *newConn) IsValid() bool                      { return c.f.valid }
func (c *newConn) CheckNamedValue(*driver.NamedValue) error {
	c.f.checked = append(c.f.checked, "conn")
	return driver.ErrSkip
}

// legacyConn implements the deprecated Execer and Queryer.
type legacyConn struct{ oldConn }

func (c *legacyConn) Exec(query string, args []driver.Value) (driver.Result, error) {
	if c.f.execErr != nil {
		return nil, c.f.execErr
	}
	return driver.RowsAffected(len(args) + 100), nil
}
func (c *legacyConn) Query(string, []driver.Value) (driver.Rows, error) {
	if c.f.execErr != nil {
		return nil, c.f.execErr
	}
	return &oldRows{f: c.f}, nil
}

type fullRows struct{ oldRows }

func (r *fullRows) HasNextResultSet() bool                            { return true }
func (r *fullRows) NextResultSet() error                              { return r.f.nextErr }
func (r *fullRows) ColumnTypeScanType(int) reflect.Type               { return reflect.TypeFor[string]() }
func (r *fullRows) ColumnTypeDatabaseTypeName(int) string             { return "TEXT" }
func (r *fullRows) ColumnTypeLength(int) (int64, bool)                { return 10, true }
func (r *fullRows) ColumnTypeNullable(int) (bool, bool)               { return true, true }
func (r *fullRows) ColumnTypePrecisionScale(int) (int64, int64, bool) { return 1, 2, true }

func openFake(t *testing.T, f *fake, mk func(*fake) driver.Conn, src Source) (*sql.DB, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	src.Connector = fakeConnector{f: f, mk: mk}
	src.System = "fake"
	db, err := Open(context.Background(), src, Settings{MaxOpenConns: 1}, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, &logs
}

func newOld(f *fake) driver.Conn    { return &oldConn{f: f} }
func newModern(f *fake) driver.Conn { return &newConn{oldConn{f: f}} }
func newLegacy(f *fake) driver.Conn { return &legacyConn{oldConn{f: f}} }

// --- tests -------------------------------------------------------------------

func TestFallbacksOfOldDrivers(t *testing.T) {
	f := &fake{data: [][]driver.Value{{"a", []byte("x")}, {"b", nil}}}
	db, _ := openFake(t, f, newOld, Source{})
	rec := trace.NewRecorder()
	ctx := trace.WithRecorder(context.Background(), rec)

	res, err := db.ExecContext(ctx, "UPDATE t SET a = ?", 1)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Errorf("rows affected %d", n)
	}
	rows, err := db.QueryContext(ctx, "SELECT name, blob FROM t")
	if err != nil {
		t.Fatal(err)
	}
	cts, _ := rows.ColumnTypes()
	if cts[0].ScanType() != reflect.TypeFor[any]() || cts[0].DatabaseTypeName() != "" {
		t.Errorf("default column types: %v %q", cts[0].ScanType(), cts[0].DatabaseTypeName())
	}
	if _, ok := cts[0].Length(); ok {
		t.Error("Length must not be known")
	}
	if _, ok := cts[0].Nullable(); ok {
		t.Error("Nullable must not be known")
	}
	if _, _, ok := cts[0].DecimalSize(); ok {
		t.Error("DecimalSize must not be known")
	}
	var names []string
	for rows.Next() {
		var name string
		var blob []byte
		if err := rows.Scan(&name, &blob); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if rows.NextResultSet() {
		t.Error("no second result set")
	}
	_ = rows.Close()
	if fmt.Sprint(names) != "[a b]" {
		t.Errorf("names %v", names)
	}
	qs := rec.Queries()
	if len(qs) != 2 || qs[0].Rows != 1 || qs[1].Rows != 2 || qs[1].Result == nil || *qs[1].Result.Rows[0][1] != "x" {
		t.Fatalf("queries %+v", qs)
	}

	// Transactions through Begin.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable}); err == nil {
		t.Error("an old driver cannot set the isolation level")
	}
	if _, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}); err == nil {
		t.Error("an old driver cannot begin read-only transactions")
	}

	// Named parameters cannot reach an old driver.
	if _, err := db.ExecContext(ctx, "UPDATE t SET a = @a", sql.Named("a", 1)); err == nil {
		t.Error("named parameters must be an error")
	}
	if _, err := db.QueryContext(ctx, "SELECT 1", sql.Named("a", 1)); err == nil {
		t.Error("named parameters must be an error")
	}
	if err := db.PingContext(ctx); err != nil {
		t.Errorf("a driver without Pinger pings fine: %v", err)
	}
}

func TestCanceledContextWithOldDrivers(t *testing.T) {
	f := &fake{}
	db, _ := openFake(t, f, newOld, Source{})
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	err = c.Raw(func(dc any) error {
		cn := dc.(*conn)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := cn.PrepareContext(ctx, "SELECT 1"); !errors.Is(err, context.Canceled) {
			t.Errorf("prepare: %v", err)
		}
		if _, err := cn.BeginTx(ctx, driver.TxOptions{}); !errors.Is(err, context.Canceled) {
			t.Errorf("begin: %v", err)
		}
		s, err := cn.Prepare("SELECT 1")
		if err != nil {
			return err
		}
		if _, err := s.(driver.StmtExecContext).ExecContext(ctx, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("stmt exec: %v", err)
		}
		if _, err := s.(driver.StmtQueryContext).QueryContext(ctx, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("stmt query: %v", err)
		}
		if _, err := s.Exec(nil); err != nil { //nolint:staticcheck // the deprecated method still works
			t.Errorf("stmt Exec: %v", err)
		}
		if _, err := s.Query(nil); err != nil { //nolint:staticcheck // the deprecated method still works
			t.Errorf("stmt Query: %v", err)
		}
		if _, err := cn.Begin(); err != nil { //nolint:staticcheck // the deprecated method still works
			t.Errorf("Begin: %v", err)
		}
		if _, err := cn.ExecContext(ctx, "x", nil); err != driver.ErrSkip {
			t.Errorf("exec without Execer must skip: %v", err)
		}
		if _, err := cn.QueryContext(ctx, "x", nil); err != driver.ErrSkip {
			t.Errorf("query without Queryer must skip: %v", err)
		}
		if DriverConn(dc) != cn.base || DriverConn(42) != 42 {
			t.Error("DriverConn must return the driver's connection")
		}
		if err := cn.ResetSession(ctx); err != nil || !cn.IsValid() {
			t.Error("defaults of ResetSession and IsValid")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLegacyExecerAndQueryer(t *testing.T) {
	f := &fake{data: [][]driver.Value{{"a", nil}}}
	db, _ := openFake(t, f, newLegacy, Source{})
	res, err := db.Exec("DELETE FROM t WHERE a = ?", 1)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 101 {
		t.Errorf("the legacy Execer must be used: %d", n)
	}
	var name string
	if err := db.QueryRow("SELECT name, blob FROM t").Scan(&name, new(any)); err != nil || name != "a" {
		t.Errorf("legacy Queryer: %q %v", name, err)
	}
	if f.prepared != 0 {
		t.Errorf("nothing must be prepared, %d were", f.prepared)
	}
	if _, err := db.Exec("DELETE FROM t WHERE a = @a", sql.Named("a", 1)); err == nil {
		t.Error("named parameters must be an error")
	}
	if _, err := db.Query("SELECT 1", sql.Named("a", 1)); err == nil {
		t.Error("named parameters must be an error")
	}
	c, _ := db.Conn(context.Background())
	defer c.Close()
	_ = c.Raw(func(dc any) error {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := dc.(*conn).ExecContext(ctx, "x", nil); !errors.Is(err, context.Canceled) {
			t.Errorf("exec: %v", err)
		}
		if _, err := dc.(*conn).QueryContext(ctx, "x", nil); !errors.Is(err, context.Canceled) {
			t.Errorf("query: %v", err)
		}
		return nil
	})
}

func TestModernDriver(t *testing.T) {
	f := &fake{valid: true, data: [][]driver.Value{{"a", nil}}}
	db, _ := openFake(t, f, newModern, Source{})
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "UPDATE t SET a = ?", 1); err != nil || f.prepared != 0 {
		t.Fatalf("the driver's ExecContext must be used: %v, %d prepared", err, f.prepared)
	}
	if len(f.checked) != 1 || f.checked[0] != "conn" {
		t.Errorf("the connection's checker must be used: %v", f.checked)
	}
	// ErrSkip makes database/sql prepare the statement.
	if _, err := db.ExecContext(ctx, "skip", 1); err != nil || f.prepared != 1 {
		t.Fatalf("after ErrSkip: %v, %d prepared", err, f.prepared)
	}
	rows, err := db.QueryContext(ctx, "skip")
	if err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()

	rows, err = db.QueryContext(ctx, "SELECT name, blob FROM t")
	if err != nil {
		t.Fatal(err)
	}
	cts, _ := rows.ColumnTypes()
	n, nok := cts[0].Nullable()
	l, lok := cts[0].Length()
	p, s, pok := cts[0].DecimalSize()
	if cts[0].ScanType() != reflect.TypeFor[string]() || cts[0].DatabaseTypeName() != "TEXT" || !n || !nok || l != 10 || !lok || p != 1 || s != 2 || !pok {
		t.Error("column types must come from the driver")
	}
	for rows.Next() {
	}
	if !rows.NextResultSet() {
		t.Error("the driver has a next result set")
	}
	_ = rows.Close()

	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback()
	if err := db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestStatementCheckersAndConverters(t *testing.T) {
	// A statement with its own checker uses it, not the connection's.
	f := &fake{stmtCheck: true, valid: true}
	db, _ := openFake(t, f, newModern, Source{})
	st, err := db.Prepare("UPDATE t SET a = ?")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(1); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(f.checked) != "[stmt]" {
		t.Errorf("checked by %v", f.checked)
	}
	_ = st.Close()

	// A statement without one uses the connection's.
	f = &fake{valid: true}
	db, _ = openFake(t, f, newModern, Source{})
	st, _ = db.Prepare("UPDATE t SET a = ?")
	if _, err := st.Exec(1); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(f.checked) != "[conn]" {
		t.Errorf("checked by %v", f.checked)
	}

	// A ColumnConverter still converts after the checkers skip.
	f = &fake{converter: true}
	db, _ = openFake(t, f, newOld, Source{})
	st, _ = db.Prepare("UPDATE t SET a = ?")
	c, _ := db.Conn(context.Background())
	_ = c.Raw(func(dc any) error {
		s, err := dc.(*conn).Prepare("x")
		if err != nil {
			return err
		}
		if _, ok := s.(driver.ColumnConverter); !ok {
			t.Error("the wrapper must keep the ColumnConverter")
		}
		nv := &driver.NamedValue{Ordinal: 1, Value: "abc"}
		if err := s.(driver.NamedValueChecker).CheckNamedValue(nv); err != driver.ErrSkip {
			t.Errorf("an old driver has no checker: %v", err)
		}
		v, _ := s.(driver.ColumnConverter).ColumnConverter(0).ConvertValue("abc")
		if v != "ABC" {
			t.Errorf("converted %v", v)
		}
		return nil
	})
	_ = c.Close() // the pool has one connection
	if _, err := st.Exec("abc"); err != nil {
		t.Fatal(err)
	}
}

func TestOutagesBecomeUnavailable(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	server := errors.New("server is starting")
	cases := []struct {
		name string
		err  error
		down bool
	}{
		{"refused", refused, true},
		{"bad conn", driver.ErrBadConn, true},
		{"conn done", sql.ErrConnDone, true},
		{"eof", fmt.Errorf("read: %w", io.ErrUnexpectedEOF), true},
		{"dialect", server, true},
		{"statement", errors.New("syntax error"), false},
		{"canceled", fmt.Errorf("x: %w", context.Canceled), false},
		{"deadline", context.DeadlineExceeded, false},
	}
	in := &instrumentation{down: func(err error) bool { return errors.Is(err, server) }}
	for _, c := range cases {
		got := in.translate(c.err)
		if errors.Is(got, ErrUnavailable) != c.down {
			t.Errorf("%s: %v", c.name, got)
		}
		if !errors.Is(got, c.err) {
			t.Errorf("%s: the cause must be kept", c.name)
		}
	}
	if in.translate(nil) != nil || in.translate(driver.ErrSkip) != driver.ErrSkip || in.translate(io.EOF) != io.EOF {
		t.Error("nil and sentinels must pass as they are")
	}
	once := in.translate(refused)
	if in.translate(once) != once {
		t.Error("ErrUnavailable must not be wrapped twice")
	}
	var fe *fault.Error
	if !errors.As(once, &fe) || fe.RetryAfter() <= 0 {
		t.Error("ErrUnavailable must suggest a Retry-After")
	}
}

// queriesThatWrite are statements that trace.DescribeSQL reads as a SELECT
// although they may write, and readsOnly are reads that look like them.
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

// A query that may write is not an outage when it fails outside a
// transaction after it was sent: a retry could apply it twice.
func TestQueriesThatWriteAreInDoubt(t *testing.T) {
	ctx := context.Background()
	starting := errors.New("57P03 the database system is starting up")
	f := &fake{valid: true}
	db, _ := openFake(t, f, newModern, Source{Unavailable: func(err error) bool { return errors.Is(err, starting) }})
	for _, query := range queriesThatWrite {
		f.execErr = starting
		if _, err := db.QueryContext(ctx, query); errors.Is(err, ErrUnavailable) || !errors.Is(err, starting) {
			t.Errorf("%q may have been applied, so it is not an outage: %v", query, err)
		}
		// Never sent: an outage.
		f.execErr = driver.ErrBadConn
		if _, err := db.QueryContext(ctx, query); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%q was never sent: %v", query, err)
		}
		// In a transaction the server rolls it back: an outage.
		f.execErr = nil
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.execErr = starting
		if _, err := tx.QueryContext(ctx, query); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%q in a transaction is rolled back, so it is an outage: %v", query, err)
		}
		f.execErr = nil
		_ = tx.Rollback()
	}
	f.execErr = starting
	for _, query := range readsOnly {
		if _, err := db.QueryContext(ctx, query); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%q is a read, so its failure is an outage: %v", query, err)
		}
	}
}

func TestOutagesThroughTheDriver(t *testing.T) {
	ctx := context.Background()
	f := &fake{valid: true, connectErr: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}}
	db, logs := openFake(t, f, newModern, Source{})
	if !strings.Contains(logs.String(), "does not answer yet") {
		t.Errorf("Open must warn: %s", logs)
	}
	if _, err := db.ExecContext(ctx, "UPDATE t SET a = 1"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("connect: %v", err)
	}
	f.connectErr = nil

	f.pingErr = driver.ErrBadConn
	if err := HealthCheck(db)(ctx); !errors.Is(err, ErrUnavailable) {
		t.Errorf("ping: %v", err)
	}
	f.pingErr = nil

	starting := errors.New("57P03 the database system is starting up")
	db, _ = openFake(t, f, newModern, Source{Unavailable: func(err error) bool { return errors.Is(err, starting) }})
	f.execErr = starting
	if _, err := db.ExecContext(ctx, "UPDATE t SET a = 1"); errors.Is(err, ErrUnavailable) || !errors.Is(err, starting) {
		t.Errorf("a write outside a transaction may have been applied, so it is not an outage: %v", err)
	}
	if _, err := db.QueryContext(ctx, "INSERT INTO t (a) VALUES (1) RETURNING id"); errors.Is(err, ErrUnavailable) || !errors.Is(err, starting) {
		t.Errorf("a query that writes outside a transaction is not an outage: %v", err)
	}
	if _, err := db.QueryContext(ctx, "SELECT 1"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("query: %v", err)
	}
	if _, err := db.PrepareContext(ctx, "prepare-fails"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("prepare: %v", err)
	}
	if _, err := db.BeginTx(ctx, nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("begin: %v", err)
	}
	f.execErr = nil
	f.commitErr = starting
	tx, _ := db.BeginTx(ctx, nil)
	f.execErr = starting
	if _, err := tx.ExecContext(ctx, "UPDATE t SET a = 1"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("a write in a transaction is rolled back, so it is an outage: %v", err)
	}
	f.execErr = nil
	if err := tx.Commit(); errors.Is(err, ErrUnavailable) || !errors.Is(err, starting) {
		t.Errorf("a commit that failed may have been applied, so it is not an outage: %v", err)
	}
	f.commitErr = driver.ErrBadConn
	tx, _ = db.BeginTx(ctx, nil)
	if err := tx.Commit(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("a commit that was never sent is an outage: %v", err)
	}
	f.commitErr = nil
	f.execErr = driver.ErrBadConn
	if _, err := db.ExecContext(ctx, "UPDATE t SET a = 1"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("a write that was never sent is an outage: %v", err)
	}
	f.execErr = nil

	f.data = [][]driver.Value{{"a", nil}, {"b", nil}}
	f.nextErr = starting
	rows, err := db.QueryContext(ctx, "SELECT name, blob FROM t")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	if !errors.Is(rows.Err(), ErrUnavailable) {
		t.Errorf("next: %v", rows.Err())
	}
	_ = rows.Close()

	rows, err = db.QueryContext(ctx, "DELETE FROM t RETURNING name, blob")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	if err := rows.Err(); errors.Is(err, ErrUnavailable) || !errors.Is(err, starting) {
		t.Errorf("the rows of a write are not an outage: %v", err)
	}
	_ = rows.Close()
}

// A COMMIT or a write outside a transaction is an outage only when it
// certainly never reached the server.
func TestTranslateWrite(t *testing.T) {
	in := &instrumentation{down: func(error) bool { return true }}
	for _, err := range []error{
		driver.ErrBadConn,
		fmt.Errorf("x: %w", sql.ErrConnDone),
		&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
		&net.DNSError{Err: "no such host", Name: "db"},
	} {
		if got := in.translateWrite(err); !errors.Is(got, ErrUnavailable) || !errors.Is(got, err) {
			t.Errorf("%v was never sent: %v", err, got)
		}
	}
	for _, err := range []error{
		&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET},
		fmt.Errorf("read: %w", io.ErrUnexpectedEOF),
		errors.New("server is shutting down"),
		context.Canceled,
	} {
		if got := in.translateWrite(err); got != err {
			t.Errorf("%v may have been applied: %v", err, got)
		}
	}
	if in.translateWrite(nil) != nil || in.translateWrite(io.EOF) != io.EOF {
		t.Error("nil and sentinels must pass as they are")
	}
	once := in.translateWrite(driver.ErrBadConn)
	if in.translateWrite(once) != once {
		t.Error("ErrUnavailable must not be wrapped twice")
	}
}

func TestOldDriverOutages(t *testing.T) {
	ctx := context.Background()
	f := &fake{execErr: driver.ErrBadConn}
	db, _ := openFake(t, f, newOld, Source{})
	if _, err := db.ExecContext(ctx, "UPDATE t SET a = 1"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("exec: %v", err)
	}
	if _, err := db.QueryContext(ctx, "SELECT 1"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("query: %v", err)
	}
	if _, err := db.BeginTx(ctx, nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("begin: %v", err)
	}
}

func TestErrorText(t *testing.T) {
	f := &fake{valid: true, execErr: errors.New("duplicate key value (alice@example.com)")}
	redact := func(err error) string { return "duplicate key value" }
	db, logs := openFake(t, f, newModern, Source{ErrorText: redact})
	rec := trace.NewRecorder()
	if _, err := db.ExecContext(trace.WithRecorder(context.Background(), rec), "INSERT INTO users VALUES (?)", 1); err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(logs.String(), "alice") || !strings.Contains(logs.String(), "duplicate key value") {
		t.Errorf("logs: %s", logs)
	}
	if q := rec.Queries()[0]; q.Error != "duplicate key value" {
		t.Errorf("trace error %q", q.Error)
	}
	in := &instrumentation{errorText: func(error) string { return "" }}
	if in.text(errors.New("x")) != "x" {
		t.Error("an empty ErrorText falls back to the error's text")
	}
}

func TestResultSetsAfterTheFirstAreNotSampled(t *testing.T) {
	f := &fake{valid: true, data: [][]driver.Value{{"a", nil}}}
	db, _ := openFake(t, f, newModern, Source{})
	rec := trace.NewRecorder()
	rows, err := db.QueryContext(trace.WithRecorder(context.Background(), rec), "SELECT name, blob FROM t")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	f.nextErr = errors.New("next set failed")
	if rows.NextResultSet() {
		t.Error("NextResultSet must fail")
	}
	_ = rows.Close()
	q := rec.Queries()[0]
	if q.Error == "" || q.Result == nil || len(q.Result.Rows) != 1 {
		t.Errorf("query %+v", q)
	}
}

func TestDriverOpenAndConnectorClose(t *testing.T) {
	f := &fake{valid: true}
	in := &instrumentation{log: slog.New(slog.DiscardHandler)}
	c := &connector{base: fakeConnector{f: f, mk: newModern}, in: in}
	if _, err := c.Driver().Open("x"); err != nil {
		t.Fatal(err)
	}
	f.connectErr = driver.ErrBadConn
	if _, err := c.Driver().Open("x"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("open: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Error(err)
	}
	closing := &closingConnector{fakeConnector: fakeConnector{f: f, mk: newModern}}
	if err := (&connector{base: closing, in: in}).Close(); err != nil || !closing.closed {
		t.Error("Close must close the base connector")
	}
	dc := dsnConnector{dsn: "x", drv: fakeDriver{fakeConnector{f: &fake{}, mk: newModern}}}
	if _, err := dc.Connect(context.Background()); err != nil || dc.Driver() == nil {
		t.Error(err)
	}
}

type closingConnector struct {
	fakeConnector
	closed bool
}

func (c *closingConnector) Close() error { c.closed = true; return nil }

// registerFake registers the driver of TestDSNConnector once: database/sql
// refuses a second registration, which -count would make.
var registerFake sync.Once

func TestDSNConnector(t *testing.T) {
	registerFake.Do(func() {
		sql.Register("sqldovela-fake", fakeDriver{fakeConnector{f: &fake{valid: true}, mk: newModern}})
	})
	db, err := Open(context.Background(), Source{Driver: "sqldovela-fake", DSN: "x"}, Settings{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		t.Fatal(err)
	}
}
