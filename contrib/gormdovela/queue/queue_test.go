package queue_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/queue"
	sqlqueue "github.com/LautaroTiamat/dovela/contrib/sqldovela/queue"
	"github.com/LautaroTiamat/dovela/internal/sim"
	"github.com/LautaroTiamat/dovela/messaging"
)

func quiet() *gorm.Config {
	return &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)}
}

var fast = sqlqueue.Settings{Interval: 50 * time.Millisecond, RetryDelay: 20 * time.Millisecond}

var silent = sqlqueue.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

type note struct {
	ID   int64
	Body string
}

func check(t *testing.T, db *gorm.DB) {
	t.Helper()
	ctx := t.Context()
	q, err := queue.New(db, fast, silent)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Exec("DROP TABLE IF EXISTS dovela_queue").Error
	_ = db.Exec("DROP TABLE IF EXISTS notes").Error
	if err := errors.Join(q.Migrate(ctx), db.AutoMigrate(&note{})); err != nil {
		t.Fatal(err)
	}
	pending := func() int64 {
		b, err := q.Backlog(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return b.Pending
	}
	stop := errors.New("stop")
	err = gormdovela.WithinTx(ctx, db, func(ctx context.Context) error {
		if err := q.Publish(ctx, messaging.Message{Topic: "a"}); err != nil {
			t.Error(err)
		}
		return stop
	})
	if !errors.Is(err, stop) || pending() != 0 {
		t.Fatalf("rolled back: %v, %d pending", err, pending())
	}

	// A simulation publishes nothing.
	sctx := sim.Mark(ctx)
	if err := q.Publish(sctx, messaging.Message{Topic: "a"}); err == nil {
		t.Error("a simulation published outside its transaction")
	}
	in, rollback, err := gormdovela.Simulator(db).BeginSimulation(sctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Publish(in, messaging.Message{Topic: "a"}); err != nil {
		t.Error(err)
	}
	if err := rollback(); err != nil || pending() != 0 {
		t.Fatalf("after the simulation: %v, %d pending", err, pending())
	}

	// What a job changes with GORM belongs to its transaction.
	if err := q.Publish(ctx, messaging.Message{ID: "job", Topic: "a"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- q.Subscribe(ctx, "shop", []string{"a"}, func(ctx context.Context, d messaging.Delivery) error {
			return q.Once(ctx, "", d.ID, func(ctx context.Context) error {
				if err := gormdovela.Conn(ctx, db).Create(&note{Body: d.ID}).Error; err != nil {
					return err
				}
				if d.Attempt == 1 {
					return errors.New("not yet")
				}
				return nil
			})
		})
	}()
	for start := time.Now(); pending() > 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatal("the job did not end")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
	var notes int64
	if err := db.Model(&note{}).Count(&notes).Error; err != nil || notes != 1 {
		t.Errorf("%d notes: %v", notes, err)
	}
}

// deadLetters: one that cannot run is kept, and runs when it is requeued.
func deadLetters(t *testing.T, db *gorm.DB) {
	t.Helper()
	q, err := queue.New(db, fast, silent)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ran := make(chan int, 1)
	var fixed atomic.Bool
	done := make(chan error, 1)
	go func() {
		done <- q.Subscribe(ctx, "shop", []string{"dead"}, func(_ context.Context, d messaging.Delivery) error {
			if !fixed.Load() {
				return messaging.Permanent(errors.New("no"))
			}
			ran <- d.Attempt
			return nil
		})
	}()
	if err := q.PublishAt(ctx, time.Now().Add(time.Hour), messaging.Message{ID: "later", Topic: "dead"}); err != nil {
		t.Fatal(err)
	}
	if n, err := q.Cancel(ctx, "later"); n != 1 || err != nil {
		t.Errorf("canceled %d: %v", n, err)
	}
	if err := q.Publish(ctx, messaging.Message{Topic: "dead", Payload: []byte("{}")}); err != nil {
		t.Fatal(err)
	}
	var ls []messaging.DeadLetter
	for start := time.Now(); len(ls) == 0 && time.Since(start) < 10*time.Second; time.Sleep(10 * time.Millisecond) {
		if ls, err = q.DeadLetters(ctx, "dead", "", 10); err != nil {
			t.Fatal(err)
		}
	}
	if len(ls) != 1 || ls[0].Error != "no" {
		t.Fatalf("%+v", ls)
	}
	fixed.Store(true)
	if n, err := q.Requeue(ctx, "dead", ls[0].ID); n != 1 || err != nil {
		t.Fatalf("requeued %d: %v", n, err)
	}
	if a := <-ran; a != 1 {
		t.Errorf("attempt %d", a)
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "t.db")+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"), quiet())
	if err != nil {
		t.Fatal(err)
	}
	if pool, err := db.DB(); err == nil {
		t.Cleanup(func() { _ = pool.Close() })
	}
	check(t, db)
	deadLetters(t, db)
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
	q, err := queue.New(db, fast)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Publish(t.Context(), messaging.Message{Topic: "a"}); !errors.Is(err, gormdovela.ErrUnavailable) {
		t.Errorf("publish: %v", err)
	}
	if _, err := q.Backlog(t.Context()); !errors.Is(err, gormdovela.ErrUnavailable) {
		t.Errorf("backlog: %v", err)
	}
	if _, err := queue.New(nil, fast); err == nil {
		t.Error("no database accepted")
	}
}
