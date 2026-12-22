package outbox_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/outbox"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/messaging"
)

// downDriver is a database that cannot be reached.
type downDriver struct{}

func (downDriver) Connect(context.Context) (driver.Conn, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
}
func (d downDriver) Driver() driver.Driver          { return d }
func (downDriver) Open(string) (driver.Conn, error) { return nil, errors.New("not used") }

// With the database down, every operation of the store returns
// ErrUnavailable; none panics, also with GORM's statement cache on.
func TestDatabaseDown(t *testing.T) {
	for _, cached := range []bool{false, true} {
		pool := sql.OpenDB(downDriver{})
		db, err := gorm.Open(postgres.New(postgres.Config{Conn: pool}), &gorm.Config{Logger: quietConfig().Logger, DisableAutomaticPing: true, PrepareStmt: cached})
		if err != nil {
			t.Fatal(err)
		}
		store, err := outbox.New(db)
		if err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		for name, op := range map[string]func() error{
			"backlog": func() error { _, err := store.Backlog(ctx); return err },
			"add":     func() error { return store.Add(ctx, messaging.Message{ID: "a", Topic: "t"}) },
			"claim":   func() error { _, err := store.Claim(ctx, "o", 1, time.Second); return err },
		} {
			if err := op(); !errors.Is(err, gormdovela.ErrUnavailable) {
				t.Errorf("cached=%v %s: %v", cached, name, err)
			}
		}
		_ = pool.Close()
	}
}

// A simulation without a simulator for the outbox's database cannot publish:
// nothing would roll the message back.
func TestSimulationGuard(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "g.db")), quietConfig())
	if err != nil {
		t.Fatal(err)
	}
	store, err := outbox.New(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx := sim.Mark(t.Context())
	if err := store.Add(ctx, messaging.Message{ID: "a", Topic: "t"}); err == nil {
		t.Error("a simulation stored a message outside its transaction")
	}
	in, rollback, err := gormdovela.Simulator(db).BeginSimulation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(in, messaging.Message{ID: "b", Topic: "t"}); err != nil {
		t.Error(err)
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := db.Table("dovela_outbox").Count(&n).Error; err != nil || n != 0 {
		t.Errorf("%d messages after the simulation, %v", n, err)
	}
}
