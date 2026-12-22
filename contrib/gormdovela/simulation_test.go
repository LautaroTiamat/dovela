package gormdovela_test

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

// TestUnitsOfWorkOfTwoDatabases: a unit of work of one database never
// captures the queries of another.
func TestUnitsOfWorkOfTwoDatabases(t *testing.T) {
	db1, db2 := open(t), open(t)
	err := gormdovela.WithinTx(context.Background(), db1, func(ctx context.Context) error {
		if gormdovela.InTx(ctx, db2) {
			t.Error("a unit of work of db1 counts for db2")
		}
		if !gormdovela.InTx(ctx, db1.Debug()) || !gormdovela.InTx(ctx, db1.WithContext(ctx)) {
			t.Error("a session of db1 does not see db1's unit of work")
		}
		if err := gormdovela.Conn(ctx, db1).Create(&item{Name: "one"}).Error; err != nil {
			return err
		}
		return gormdovela.Conn(ctx, db2).Create(&item{Name: "two"}).Error
	})
	if err != nil {
		t.Fatal(err)
	}
	if n1, n2 := count(t, db1), count(t, db2); n1 != 1 || n2 != 1 {
		t.Fatalf("rows %d and %d, want 1 and 1", n1, n2)
	}
}

func outside(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "outside its transaction") {
		t.Errorf("%s during a simulation: err = %v, want it refused", what, err)
	}
}

// TestSimulationCoversEveryDatabase: during a simulation, nothing may reach a
// database outside the simulation's transaction, where the rollback would not
// undo it. Here only db1 has a simulator.
func TestSimulationCoversEveryDatabase(t *testing.T) {
	db1, db2 := open(t), open(t)
	if err := gormdovela.Instrument(db2); err != nil { // as Open does
		t.Fatal(err)
	}
	ctx, rollback, err := gormdovela.Simulator(db1).BeginSimulation(sim.Mark(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	if err := gormdovela.Conn(ctx, db1).Create(&item{Name: "simulated"}).Error; err != nil {
		t.Fatalf("in the simulation's transaction: %v", err)
	}
	// A nested transaction is a savepoint of the simulation's.
	if err := gormdovela.Conn(ctx, db1).Transaction(func(tx *gorm.DB) error { return tx.Create(&item{Name: "nested"}).Error }); err != nil {
		t.Fatalf("a savepoint in the simulation's transaction: %v", err)
	}
	outside(t, "a statement on a database without a simulator", gormdovela.Conn(ctx, db2).Create(&item{Name: "escaped"}).Error)
	outside(t, "a unit of work on a database without a simulator", gormdovela.WithinTx(ctx, db2, func(ctx context.Context) error {
		return gormdovela.Conn(ctx, db2).Create(&item{Name: "escaped"}).Error
	}))
	outside(t, "a statement on the raw handle", db1.WithContext(ctx).Create(&item{Name: "escaped"}).Error)
	outside(t, "a transaction of its own", db1.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return tx.Create(&item{Name: "escaped"}).Error
	}))
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	if n1, n2 := count(t, db1), count(t, db2); n1 != 0 || n2 != 0 {
		t.Fatalf("the simulation left %d and %d rows", n1, n2)
	}
	if err := gormdovela.Conn(context.Background(), db2).Create(&item{Name: "real"}).Error; err != nil || count(t, db2) != 1 {
		t.Fatalf("outside a simulation: %v", err)
	}
}

// TestWithinTxKeepsTheApplicationsErrors: only a transaction that cannot
// begin or commit means the database is unavailable; an error of the
// function, even one that wraps an I/O error, is returned as it is.
func TestWithinTxKeepsTheApplicationsErrors(t *testing.T) {
	db, err := gormdovela.Open(context.Background(), sqlite.Open(filepath.Join(t.TempDir(), "t.db")), gormdovela.Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstream := fmt.Errorf("payment service: %w", io.ErrUnexpectedEOF)
	err = gormdovela.WithinTx(context.Background(), db, func(context.Context) error { return upstream })
	if err != upstream {
		t.Fatalf("WithinTx returned %v, want the function's error", err)
	}
}

// A reader who closes the page ends the request, which rolls the simulation
// back: that is no failure to report.
func TestSimulationOfAReaderWhoLeft(t *testing.T) {
	db := open(t)
	ctx, cancel := context.WithCancel(context.Background())
	_, rollback, err := gormdovela.Simulator(db).BeginSimulation(sim.Mark(ctx))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	time.Sleep(50 * time.Millisecond) // database/sql rolls back in the background
	if err := rollback(); err != nil {
		t.Errorf("rollback after the request ended: %v", err)
	}
}
