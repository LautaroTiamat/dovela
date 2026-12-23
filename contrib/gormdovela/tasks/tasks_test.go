package tasks_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/tasks"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/schedule"
)

func quiet() *gorm.Config {
	return &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)}
}

func check(t *testing.T, db *gorm.DB) {
	t.Helper()
	ctx := t.Context()
	store, err := tasks.New(db)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Exec("DROP TABLE IF EXISTS dovela_tasks").Error
	_ = db.Exec("DROP TABLE IF EXISTS dovela_task_runs").Error
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop")
	err = gormdovela.WithinTx(ctx, db, func(ctx context.Context) error {
		if ok, err := store.Save(ctx, schedule.State{Task: "a"}); !ok || err != nil {
			t.Errorf("save: %v %v", ok, err)
		}
		return stop
	})
	if sts, serr := store.States(ctx); !errors.Is(err, stop) || serr != nil || len(sts) != 0 {
		t.Fatalf("rolled back: %v %v %v", err, serr, sts)
	}
	for i, want := range []bool{true, false} {
		if ok, err := store.Save(ctx, schedule.State{Task: "a", Paused: true}); ok != want || err != nil {
			t.Errorf("save %d: %v %v", i, ok, err)
		}
	}
	sts, err := store.States(ctx)
	if err != nil || len(sts) != 1 || !sts[0].Paused || sts[0].Version < 1 {
		t.Fatalf("%+v %v", sts, err)
	}
	if ok, err := store.Save(ctx, sts[0]); !ok || err != nil {
		t.Errorf("update: %v %v", ok, err)
	}
	if err := store.Record(ctx, schedule.Run{Task: "a", Number: 1, Outcome: schedule.OutcomeSuccess}, 5); err != nil {
		t.Error(err)
	}
	if rs, err := store.Runs(ctx, "a", 5); err != nil || len(rs) != 1 {
		t.Errorf("%+v %v", rs, err)
	}

	// A simulation changes nothing.
	ctx = sim.Mark(ctx)
	if _, err := store.Save(ctx, schedule.State{Task: "b"}); err == nil {
		t.Error("a simulation saved outside its transaction")
	}
	in, rollback, err := gormdovela.Simulator(db).BeginSimulation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(in, schedule.State{Task: "b"}); err != nil {
		t.Error(err)
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	if sts, err := store.States(t.Context()); err != nil || len(sts) != 1 {
		t.Errorf("after the simulation: %+v %v", sts, err)
	}
}

func TestSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "t.db")), quiet())
	if err != nil {
		t.Fatal(err)
	}
	check(t, db)
}

func TestPostgres(t *testing.T) {
	host := os.Getenv("SQLDOVELA_PG_HOST")
	if host == "" {
		t.Skip("SQLDOVELA_PG_HOST is not set")
	}
	db, err := gorm.Open(postgres.Open("host="+host+" user=postgres dbname=dovela_test sslmode=disable password="+os.Getenv("SQLDOVELA_PG_PASSWORD")), quiet())
	if err != nil {
		t.Fatal(err)
	}
	check(t, db)
}

// downDriver is a database that cannot be reached.
type downDriver struct{}

func (downDriver) Connect(context.Context) (driver.Conn, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
}
func (d downDriver) Driver() driver.Driver          { return d }
func (downDriver) Open(string) (driver.Conn, error) { return nil, errors.New("not used") }

func TestDatabaseDown(t *testing.T) {
	pool := sql.OpenDB(downDriver{})
	defer pool.Close()
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{Logger: quiet().Logger, DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	store, err := tasks.New(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.States(t.Context()); !errors.Is(err, gormdovela.ErrUnavailable) {
		t.Errorf("states: %v", err)
	}
	if _, err := store.Save(t.Context(), schedule.State{Task: "a", Version: 1}); !errors.Is(err, gormdovela.ErrUnavailable) {
		t.Errorf("save: %v", err)
	}
	if _, err := tasks.New(nil); err == nil {
		t.Error("no database accepted")
	}
}

// named is a dialector known only by its name: New reads nothing else.
type named struct {
	gorm.Dialector
	name string
}

func (n named) Name() string { return n.name }

// TestDialects: New takes the dialect of the database from its dialector and
// refuses one that sqldovela/tasks does not support.
func TestDialects(t *testing.T) {
	for _, name := range []string{"postgres", "mysql", "sqlserver", "sqlite"} {
		db := &gorm.DB{Config: &gorm.Config{Dialector: named{name: name}}}
		if _, err := tasks.New(db); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	db := &gorm.DB{Config: &gorm.Config{Dialector: named{name: "oracle"}}}
	if _, err := tasks.New(db); err == nil {
		t.Error("an unsupported dialect is accepted")
	}
}
