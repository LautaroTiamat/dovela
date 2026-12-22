package outbox_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/outbox"
	"github.com/LautaroTiamat/dovela/messaging"
)

type note struct {
	ID   int64
	Body string
}

func check(t *testing.T, db *gorm.DB) {
	t.Helper()
	ctx := t.Context()
	if err := db.AutoMigrate(&note{}); err != nil {
		t.Fatal(err)
	}
	store, err := outbox.New(db)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Exec("DROP TABLE IF EXISTS dovela_outbox").Error
	_ = db.Exec("DROP TABLE IF EXISTS dovela_inbox").Error
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	events := messaging.NewOutbox(store)
	var count int64
	stop := errors.New("stop")
	// A message published in a unit of work that rolls back is lost with it.
	err = gormdovela.WithinTx(ctx, db, func(ctx context.Context) error {
		if err := gormdovela.Conn(ctx, db).Create(&note{Body: "x"}).Error; err != nil {
			return err
		}
		if err := events.Publish(ctx, messaging.Message{Topic: "lost"}); err != nil {
			return err
		}
		return stop
	})
	db.Table("dovela_outbox").Count(&count)
	if !errors.Is(err, stop) || count != 0 {
		t.Fatalf("rolled back message stored: %v %d", err, count)
	}
	err = gormdovela.WithinTx(ctx, db, func(ctx context.Context) error {
		return events.Publish(ctx, messaging.Message{Topic: "kept", Payload: []byte(`{}`)})
	})
	db.Table("dovela_outbox").Count(&count)
	if err != nil || count != 1 {
		t.Fatalf("committed message: %v %d", err, count)
	}
	batch, err := store.Claim(ctx, "o", 10, time.Minute)
	if err != nil || len(batch) != 1 || batch[0].Topic != "kept" {
		t.Fatalf("claim: %v %v", batch, err)
	}
	// The inbox shares the operation's transaction.
	run := func(ctx context.Context) error {
		if err := gormdovela.Conn(ctx, db).Create(&note{Body: "inbox"}).Error; err != nil {
			return err
		}
		return stop
	}
	if err := store.Once(ctx, "c", "m1", run); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	db.Model(&note{}).Where("body = ?", "inbox").Count(&count)
	if count != 0 {
		t.Fatal("the operation's change outlived its failure")
	}
	if err := store.Once(ctx, "c", "m1", func(ctx context.Context) error { return gormdovela.Conn(ctx, db).Create(&note{Body: "inbox"}).Error }); err != nil {
		t.Fatal(err)
	}
	if err := store.Once(ctx, "c", "m1", run); err != nil {
		t.Fatal("a processed message ran again")
	}
	db.Model(&note{}).Where("body = ?", "inbox").Count(&count)
	if count != 1 {
		t.Fatalf("notes %d", count)
	}
}

func quietConfig() *gorm.Config { return &gorm.Config{Logger: logger.Discard} }

func TestSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "g.db")), quietConfig())
	if err != nil {
		t.Fatal(err)
	}
	check(t, db)
}

// TestPostgres runs with GORMDOVELA_PG_DSN set.
func TestPostgres(t *testing.T) {
	dsn := os.Getenv("GORMDOVELA_PG_DSN")
	if dsn == "" {
		t.Skip("GORMDOVELA_PG_DSN is not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), quietConfig())
	if err != nil {
		t.Fatal(err)
	}
	check(t, db)
	_ = db.Exec("DROP TABLE notes").Error
}

func TestNew(t *testing.T) {
	if _, err := outbox.New(nil); err == nil {
		t.Fatal("nil db accepted")
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "g.db")), quietConfig())
	if err != nil {
		t.Fatal(err)
	}
	base := db.Dialector
	for _, name := range []string{"postgres", "mysql", "sqlserver"} {
		db.Dialector = named{base, name}
		if _, err := outbox.New(db); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	db.Dialector = named{base, "oracle"}
	if _, err := outbox.New(db); err == nil {
		t.Fatal("unknown dialect accepted")
	}
}

type named struct {
	gorm.Dialector
	name string
}

func (n named) Name() string { return n.name }
