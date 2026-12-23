package conn

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	"github.com/LautaroTiamat/dovela/internal/sim"
)

var errOutside = errors.New("outside its transaction")

func open(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "conn.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

// TestSimulationOutsideItsTransaction: during a simulation, a statement that
// does not run in the simulation's transaction never reaches the database.
func TestSimulationOutsideItsTransaction(t *testing.T) {
	db := open(t)
	handle, _ := Open(db, errOutside)
	ctx := sim.Mark(context.Background())
	q := handle(ctx)

	if _, err := q.ExecContext(ctx, "CREATE TABLE t (n INTEGER)"); !errors.Is(err, errOutside) {
		t.Errorf("exec: %v", err)
	}
	if _, err := q.PrepareContext(ctx, "SELECT 1"); !errors.Is(err, errOutside) {
		t.Errorf("prepare: %v", err)
	}
	if _, err := q.QueryContext(ctx, "SELECT 1"); !errors.Is(err, errOutside) { //nolint:rowserrcheck // never runs
		t.Errorf("query: %v", err)
	}
	var n int
	if err := q.QueryRowContext(ctx, "SELECT 1").Scan(&n); !errors.Is(err, context.Canceled) {
		t.Errorf("query row: %v, want a statement that never runs", err)
	}
	if err := db.Exec("CREATE TABLE t (n INTEGER)").Error; err != nil {
		t.Errorf("the refused statement reached the database: %v", err)
	}
}

// TestStatementsOutsideASimulation run as they would on the pool.
func TestStatementsOutsideASimulation(t *testing.T) {
	db := open(t)
	handle, tx := Open(db, errOutside)
	ctx := context.Background()
	q := handle(ctx)

	st, err := q.PrepareContext(ctx, "SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.QueryRowContext(ctx).Scan(&n); err != nil || n != 1 {
		t.Errorf("prepared: %d %v", n, err)
	}
	_ = st.Close()

	// An error that is neither an outage nor a conflict is returned as it is.
	_, err = q.QueryContext(ctx, "SELECT * FROM missing") //nolint:rowserrcheck // fails
	if err == nil || errors.Is(err, gormdovela.ErrUnavailable) || errors.Is(err, gormdovela.ErrTransactionConflict) {
		t.Errorf("query of a missing table: %v", err)
	}

	err = tx(ctx, func(ctx context.Context) error {
		_, err := handle(ctx).ExecContext(ctx, "CREATE TABLE t (n INTEGER)")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// dialector names a dialect that only this test registers.
type dialector struct{ gorm.Dialector }

func (dialector) Name() string { return "conntest" }

// TestTranslate: the errors of a conflict and of an outage become those of
// gormdovela, with their wait before a retry.
func TestTranslate(t *testing.T) {
	errConflict, errDown := errors.New("conflict"), errors.New("down")
	outage.RegisterConflict("conntest", func(err error) bool { return errors.Is(err, errConflict) })
	outage.Register("conntest", func(err error) bool { return errors.Is(err, errDown) })
	q := querier{db: &gorm.DB{Config: &gorm.Config{Dialector: dialector{}}}}
	ctx := context.Background()

	if err := q.translate(ctx, nil, true); err != nil {
		t.Errorf("no error: %v", err)
	}
	if err := q.translate(ctx, errConflict, false); !errors.Is(err, gormdovela.ErrTransactionConflict) || !errors.Is(err, errConflict) {
		t.Errorf("conflict: %v", err)
	}
	if err := q.translate(ctx, errDown, false); !errors.Is(err, gormdovela.ErrUnavailable) || !errors.Is(err, errDown) {
		t.Errorf("outage of a read: %v", err)
	}
	// A write outside a transaction may have reached the server: its outcome
	// is unknown, so it keeps its error.
	if err := q.translate(ctx, errDown, true); errors.Is(err, gormdovela.ErrUnavailable) || !errors.Is(err, errDown) {
		t.Errorf("outage of a write: %v", err)
	}
}
