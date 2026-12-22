package sqldovela_test

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

// openPool is open with a pool of several connections, so that statements
// outside a transaction get a connection of their own.
func openPool(t *testing.T) *sql.DB {
	t.Helper()
	src := sqldovela.Source{Driver: "sqlite", DSN: "file:" + filepath.Join(t.TempDir(), "t.db") + "?_pragma=busy_timeout(5000)"}
	db, err := sqldovela.Open(context.Background(), src, sqldovela.Settings{MaxOpenConns: 4}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE books (id INTEGER PRIMARY KEY, title TEXT NOT NULL, password TEXT)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func outside(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "outside its transaction") {
		t.Errorf("%s during a simulation: err = %v, want it refused", what, err)
	}
}

// TestSimulationCoversEveryDatabase: during a simulation, nothing may reach a
// database outside the simulation's transaction, where the rollback would not
// undo it. Here only db1 has a simulator, as when one of two databases was
// left out.
func TestSimulationCoversEveryDatabase(t *testing.T) {
	db1, db2 := openPool(t), openPool(t)
	ctx, rollback, err := sqldovela.Simulator(db1).BeginSimulation(sim.Mark(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	if err := insert(ctx, db1, "simulated"); err != nil {
		t.Fatalf("in the simulation's transaction: %v", err)
	}
	outside(t, "a statement on a database without a simulator", insert(ctx, db2, "escaped"))
	outside(t, "a unit of work on a database without a simulator", sqldovela.WithinTx(ctx, db2, func(ctx context.Context) error {
		return insert(ctx, db2, "escaped")
	}))
	_, err = db1.ExecContext(ctx, `INSERT INTO books (title) VALUES ('escaped')`)
	outside(t, "a statement on the raw handle", err)
	_, err = db1.BeginTx(ctx, nil)
	outside(t, "a transaction of its own", err)
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	if n1, n2 := count(t, db1), count(t, db2); n1 != 0 || n2 != 0 {
		t.Fatalf("the simulation left %d and %d rows", n1, n2)
	}
	// Outside a simulation all of it works.
	if err := insert(context.Background(), db2, "real"); err != nil || count(t, db2) != 1 {
		t.Fatalf("outside a simulation: %v", err)
	}
}

// TestSimulationOfTwoDatabases: with a simulator for each database, the
// writes to both are rolled back.
func TestSimulationOfTwoDatabases(t *testing.T) {
	db1, db2 := openPool(t), openPool(t)
	ctx := sim.Mark(context.Background())
	ctx, rb1, err := sqldovela.Simulator(db1).BeginSimulation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ctx, rb2, err := sqldovela.Simulator(db2).BeginSimulation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []*sql.DB{db1, db2} {
		if err := sqldovela.WithinTx(ctx, db, func(ctx context.Context) error { return insert(ctx, db, "simulated") }); err != nil {
			t.Fatal(err)
		}
	}
	rb2()
	rb1()
	if n1, n2 := count(t, db1), count(t, db2); n1 != 0 || n2 != 0 {
		t.Fatalf("the simulation left %d and %d rows", n1, n2)
	}
}

// TestSimulationWarnsAboutStatementsWithoutIt: during a simulation, a
// statement without the simulation's context (a query without ctx, a
// goroutine with a context of its own) is not refused, since other requests
// and background work may use the database at the same time; it is committed,
// so a warning, at most once a minute, shows it.
func TestSimulationWarnsAboutStatementsWithoutIt(t *testing.T) {
	var logs syncBuffer
	src := sqldovela.Source{Driver: "sqlite", DSN: "file:" + filepath.Join(t.TempDir(), "w.db") + "?_pragma=busy_timeout(5000)"}
	db, err := sqldovela.Open(context.Background(), src, sqldovela.Settings{MaxOpenConns: 4}, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const warning = "without the simulation's context"
	read := func(ctx context.Context, q sqldovela.Querier) {
		t.Helper()
		var n int
		if err := q.QueryRowContext(ctx, `SELECT 1`).Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	read(context.Background(), db)
	ctx, rollback, err := sqldovela.Simulator(db).BeginSimulation(sim.Mark(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	read(ctx, sqldovela.Conn(ctx, db))
	if strings.Contains(logs.String(), warning) {
		t.Fatalf("warned before any statement outside the simulation: %s", logs.String())
	}
	read(context.Background(), db)
	read(context.Background(), db)
	if n := strings.Count(logs.String(), warning); n != 1 {
		t.Fatalf("%d warnings, want 1: %s", n, logs.String())
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	// Another database, or the same one after the simulation, is quiet.
	other := openPool(t)
	read(context.Background(), other)
	if n := strings.Count(logs.String(), warning); n != 1 {
		t.Fatalf("%d warnings after the simulation, want 1", n)
	}
}

// syncBuffer is a bytes.Buffer for logs written from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A reader who closes the page ends the request, which rolls the simulation
// back: that is no failure to report.
func TestSimulationOfAReaderWhoLeft(t *testing.T) {
	db := openPool(t)
	ctx, cancel := context.WithCancel(context.Background())
	_, rollback, err := sqldovela.Simulator(db).BeginSimulation(sim.Mark(ctx))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	time.Sleep(50 * time.Millisecond) // database/sql rolls back in the background
	if err := rollback(); err != nil {
		t.Errorf("rollback after the request ended: %v", err)
	}
}
