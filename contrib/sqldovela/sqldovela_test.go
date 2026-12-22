package sqldovela_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/trace"
)

// open returns a SQLite database opened by sqldovela, with a books table.
func open(t *testing.T, log *slog.Logger) *sql.DB {
	t.Helper()
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	src := sqldovela.Source{Driver: "sqlite", DSN: "file:" + filepath.Join(t.TempDir(), "t.db") + "?_pragma=busy_timeout(5000)"}
	db, err := sqldovela.Open(context.Background(), src, sqldovela.Settings{MaxOpenConns: 1}, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE books (id INTEGER PRIMARY KEY, title TEXT NOT NULL, password TEXT)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func count(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM books`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func insert(ctx context.Context, db *sql.DB, title string) error {
	_, err := sqldovela.Conn(ctx, db).ExecContext(ctx, `INSERT INTO books (title) VALUES (?)`, title)
	return err
}

func TestWithinTx(t *testing.T) {
	db := open(t, nil)
	ctx := context.Background()

	err := sqldovela.WithinTx(ctx, db, func(ctx context.Context) error {
		if !sqldovela.InTx(ctx, db) {
			t.Error("InTx must be true inside WithinTx")
		}
		if _, ok := sqldovela.Conn(ctx, db).(*sql.Tx); !ok {
			t.Error("Conn must return the transaction inside WithinTx")
		}
		if err := insert(ctx, db, "a"); err != nil {
			return err
		}
		// A nested unit of work joins the outer one.
		return sqldovela.WithinTx(ctx, db, func(ctx context.Context) error { return insert(ctx, db, "b") })
	})
	if err != nil || count(t, db) != 2 {
		t.Fatalf("commit: err %v, %d rows", err, count(t, db))
	}
	if sqldovela.InTx(ctx, db) {
		t.Error("InTx outside a unit of work")
	}
	if _, ok := sqldovela.Conn(ctx, db).(*sql.DB); !ok {
		t.Error("Conn must return the pool outside a unit of work")
	}

	boom := errors.New("boom")
	err = sqldovela.NewTxManager(db).WithinTx(ctx, func(ctx context.Context) error {
		if err := insert(ctx, db, "c"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) || count(t, db) != 2 {
		t.Fatalf("rollback: err %v, %d rows", err, count(t, db))
	}

	func() {
		defer func() {
			if recover() == nil {
				t.Error("WithinTx must re-panic")
			}
		}()
		_ = sqldovela.WithinTx(ctx, db, func(ctx context.Context) error {
			_ = insert(ctx, db, "d")
			panic("kaboom")
		})
	}()
	if count(t, db) != 2 {
		t.Error("a panic must roll back")
	}

	if err := sqldovela.WithinTx(ctx, nil, func(context.Context) error { return nil }); err == nil {
		t.Error("a nil db must be an error")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := sqldovela.WithinTx(canceled, db, func(context.Context) error { return nil }); err == nil {
		t.Error("a transaction cannot begin with a canceled context")
	}
}

// A unit of work of one database never captures the statements of another.
// A function that ends its goroutine (t.FailNow) leaves no transaction open:
// the pool has one connection, so a leaked one would block the next query.
func TestWithinTxGoexit(t *testing.T) {
	db := open(t, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = sqldovela.WithinTx(context.Background(), db, func(ctx context.Context) error {
			_ = insert(ctx, db, "lost")
			runtime.Goexit()
			return nil
		})
	}()
	<-done
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM books`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d rows, %v", n, err)
	}
}

func TestUnitOfWorkIsPerDatabase(t *testing.T) {
	a, b := open(t, nil), open(t, nil)
	err := sqldovela.WithinTx(context.Background(), a, func(ctx context.Context) error {
		if sqldovela.InTx(ctx, b) {
			t.Error("the unit of work of a is not one of b")
		}
		if err := insert(ctx, b, "kept"); err != nil {
			return err
		}
		return errors.New("roll back a")
	})
	if err == nil || count(t, b) != 1 {
		t.Fatalf("err %v, b has %d rows", err, count(t, b))
	}
}

func TestSimulatorAlwaysRollsBack(t *testing.T) {
	db := open(t, nil)
	ctx, rollback, err := sqldovela.Simulator(db).BeginSimulation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The endpoint's own unit of work joins the simulation's transaction.
	if err := sqldovela.WithinTx(ctx, db, func(ctx context.Context) error { return insert(ctx, db, "x") }); err != nil {
		t.Fatal(err)
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	rollback() // idempotent
	if n := count(t, db); n != 0 {
		t.Fatalf("simulation left %d rows", n)
	}
	if _, _, err := sqldovela.Simulator(nil).BeginSimulation(context.Background()); err == nil {
		t.Error("a nil db must be an error")
	}
	_ = db.Close()
	if _, _, err := sqldovela.Simulator(db).BeginSimulation(context.Background()); err == nil {
		t.Error("a closed db must be an error")
	}
}

func TestTraceRecordsStatements(t *testing.T) {
	db := open(t, nil)
	rec := trace.NewRecorder()
	ctx := trace.WithRecorder(context.Background(), rec)
	for _, title := range []string{"Dune", "Emma"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO books (title, password) VALUES (?, ?)`, title, "hunter2"); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT b.id, b.title, b.password FROM books b ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for rows.Next() {
		var id int
		var title, pw string
		if err := rows.Scan(&id, &title, &pw); err != nil {
			t.Fatal(err)
		}
		titles = append(titles, title)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	stmt, err := db.PrepareContext(ctx, `UPDATE books SET title = upper(title) WHERE id = ?`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stmt.ExecContext(ctx, 1); err != nil {
		t.Fatal(err)
	}
	_ = stmt.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO missing VALUES (1)`); err == nil {
		t.Fatal("expected an error")
	}

	qs := rec.Queries()
	if len(qs) != 5 {
		t.Fatalf("recorded %d statements: %+v", len(qs), qs)
	}
	ins, sel, upd, bad := qs[0], qs[2], qs[3], qs[4]
	if ins.Operation != "insert" || !slices.Equal(ins.Tables, []string{"books"}) || ins.Rows != 1 ||
		!slices.Equal(ins.Args, []string{"Dune", "hunter2"}) {
		t.Errorf("insert: %+v", ins)
	}
	if sel.Operation != "select" || sel.Rows != 2 || sel.Result == nil || len(sel.Result.Rows) != 2 {
		t.Fatalf("select: %+v", sel)
	}
	if got := sel.Result.Columns; !slices.Equal(got, []string{"id", "title", "password"}) {
		t.Errorf("columns %q", got)
	}
	if got := *sel.Result.Rows[1][1]; got != "Emma" {
		t.Errorf("row 2 title %q", got)
	}
	if got := *sel.Result.Rows[0][2]; got != trace.Redacted {
		t.Errorf("a password column must be redacted, got %q", got)
	}
	if upd.Operation != "update" || upd.Rows != 1 || upd.Duration <= 0 {
		t.Errorf("prepared update: %+v", upd)
	}
	if bad.Error == "" || !slices.Equal(bad.Tables, []string{"missing"}) {
		t.Errorf("failed insert: %+v", bad)
	}
	if !slices.Equal(titles, []string{"Dune", "Emma"}) {
		t.Errorf("titles %q", titles)
	}
}

// Exporters see statements, never their values; rows are kept only for the
// recorder of a simulation.
func TestHooksNeverSeeValues(t *testing.T) {
	db := open(t, nil)
	var got []trace.Query
	ctx := trace.WithHooks(context.Background(), &trace.Hooks{Query: func(_ context.Context, q trace.Query) { got = append(got, q) }})
	if _, err := db.ExecContext(ctx, `INSERT INTO books (title) VALUES (?)`, "secret title"); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := db.QueryRowContext(ctx, `SELECT title FROM books WHERE id = ?`, 1).Scan(&title); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("hooks saw %d statements", len(got))
	}
	for _, q := range got {
		if q.Args != nil || q.Values != nil || q.Columns != nil {
			t.Errorf("hooks must not see values: %+v", q)
		}
		if q.System != "sqlite" {
			t.Errorf("system %q, want the driver name", q.System)
		}
	}
	if got[1].Operation != "select" || got[1].Rows != 1 {
		t.Errorf("select: %+v", got[1])
	}
}

func TestTraceSampleIsBounded(t *testing.T) {
	db := open(t, nil)
	if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 600)
		INSERT INTO books (title) SELECT 'book ' || i FROM n`); err != nil {
		t.Fatal(err)
	}
	rec := trace.NewRecorder()
	rows, err := db.QueryContext(trace.WithRecorder(context.Background(), rec), `SELECT title FROM books`)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		n++
	}
	_ = rows.Close()
	q := rec.Queries()[0]
	if n != 600 || q.Rows != 600 || q.Result == nil || !q.Result.Truncated || len(q.Result.Rows) > 500 {
		t.Fatalf("n %d, rows %d, result %d truncated %v", n, q.Rows, len(q.Result.Rows), q.Result.Truncated)
	}
}

func TestOpenLogs(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	db := open(t, log)
	if got := db.Stats().MaxOpenConnections; got != 1 {
		t.Errorf("max open conns %d", got)
	}
	if _, err := db.Exec(`INSERT INTO books (title) VALUES (?)`, "hunter2"); err != nil {
		t.Fatal(err)
	}
	_, _ = db.Exec(`INSERT INTO nope (title) VALUES (?)`, "hunter2")
	out := logs.String()
	for _, want := range []string{"database connected", `"component":"sqldovela"`, "INSERT INTO books", "SQL statement failed", "no such table"} {
		if !strings.Contains(out, want) {
			t.Errorf("logs lack %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "hunter2") {
		t.Error("argument values must never be logged")
	}
	if err := sqldovela.HealthCheck(db)(context.Background()); err != nil {
		t.Errorf("health check: %v", err)
	}
}

func TestSlowStatements(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	src := sqldovela.Source{Driver: "sqlite", DSN: "file:" + filepath.Join(t.TempDir(), "s.db")}
	db, err := sqldovela.Open(context.Background(), src, sqldovela.Settings{SlowQuery: time.Nanosecond}, log)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "slow SQL statement") {
		t.Errorf("logs:\n%s", logs.String())
	}
}

func TestOpenErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := sqldovela.Open(ctx, sqldovela.Source{}, sqldovela.Settings{}, nil); err == nil {
		t.Error("a Source without a driver must be an error")
	}
	if _, err := sqldovela.Open(ctx, sqldovela.Source{Driver: "nope"}, sqldovela.Settings{}, nil); err == nil {
		t.Error("an unknown driver must be an error")
	}
}

func TestSetup(t *testing.T) {
	for _, sim := range []bool{true, false} {
		st := dovela.Settings{Env: "development", Docs: dovela.DocsSettings{Simulation: &sim}}
		svc := dovela.NewService(context.Background(), st, slog.New(slog.DiscardHandler))
		before := len(svc.Options())
		db, err := sqldovela.Setup(svc, sqldovela.Source{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "s.db")}, sqldovela.Settings{})
		if err != nil {
			t.Fatal(err)
		}
		added := len(svc.Options()) - before
		if want := map[bool]int{true: 2, false: 1}[sim]; added != want {
			t.Errorf("simulation=%v: Setup added %d options, want %d (health check, simulator)", sim, added, want)
		}
		if err := svc.Stop(); err != nil {
			t.Fatal(err)
		}
		if err := sqldovela.HealthCheck(db)(context.Background()); err == nil {
			t.Error("Stop must close the pool")
		}
	}
	st := dovela.Settings{Env: "development"}
	svc := dovela.NewService(context.Background(), st, slog.New(slog.DiscardHandler))
	if _, err := sqldovela.Setup(svc, sqldovela.Source{}, sqldovela.Settings{}); err == nil {
		t.Error("Setup must return the error of Open")
	}
}

func TestSettingsCheck(t *testing.T) {
	ok := sqldovela.Settings{MaxOpenConns: 5, MaxIdleConns: 5}
	if err := ok.Check(dovela.Settings{}); err != nil {
		t.Error(err)
	}
	bad := sqldovela.Settings{MaxOpenConns: 2, MaxIdleConns: 3}
	for lang, want := range map[string]string{"en": "cannot exceed", "es": "no puede ser mayor"} {
		err := bad.Check(dovela.Settings{Language: lang})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", lang, err)
		}
	}
}

func Example() {
	db, err := sqldovela.Open(context.Background(), sqldovela.Source{Driver: "sqlite", DSN: ":memory:"},
		sqldovela.Settings{MaxOpenConns: 1, MaxIdleConns: 1}, slog.New(slog.DiscardHandler))
	if err != nil {
		panic(err)
	}
	defer db.Close()
	ctx := context.Background()
	_, _ = db.ExecContext(ctx, `CREATE TABLE books (id INTEGER PRIMARY KEY, title TEXT)`)
	err = sqldovela.WithinTx(ctx, db, func(ctx context.Context) error {
		_, err := sqldovela.Conn(ctx, db).ExecContext(ctx, `INSERT INTO books (title) VALUES (?)`, "Dune")
		return err
	})
	var title string
	_ = db.QueryRowContext(ctx, `SELECT title FROM books`).Scan(&title)
	fmt.Println(title, err)
	// Output: Dune <nil>
}
