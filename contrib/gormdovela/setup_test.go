package gormdovela_test

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
)

type setupItem struct {
	ID     int64
	Secret string
}

func TestOpen(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	db, err := gormdovela.Open(context.Background(), sqlite.Open(filepath.Join(t.TempDir(), "o.db")),
		gormdovela.Settings{MaxOpenConns: 3, MaxIdleConns: 9, SlowQuery: time.Hour}, log)
	if err != nil {
		t.Fatal(err)
	}
	defer gormdovela.Close(db)
	sqlDB, _ := db.DB()
	if got := sqlDB.Stats().MaxOpenConnections; got != 3 {
		t.Errorf("max open conns %d", got)
	}
	if err := gormdovela.Instrument(db); err != nil {
		t.Errorf("Open instruments the database; a second Instrument does nothing: %v", err)
	}
	if err := db.AutoMigrate(&setupItem{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&setupItem{Secret: "hunter2"}).Error; err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if !strings.Contains(out, "database connected") || !strings.Contains(out, `"component":"gorm"`) || !strings.Contains(out, "INSERT INTO") {
		t.Errorf("logs:\n%s", out)
	}
	if strings.Contains(out, "hunter2") {
		t.Error("argument values must never be logged")
	}
	var got setupItem
	if err := db.First(&got).Error; err != nil || got.Secret != "hunter2" {
		t.Errorf("read back: %+v %v", got, err)
	}
	if err := gormdovela.HealthCheck(db)(context.Background()); err != nil {
		t.Errorf("health check: %v", err)
	}
}

func TestSetup(t *testing.T) {
	for _, sim := range []bool{true, false} {
		st := dovela.Settings{Env: "development", Docs: dovela.DocsSettings{Simulation: &sim}}
		svc := dovela.NewService(context.Background(), st, slog.New(slog.DiscardHandler))
		before := len(svc.Options())
		db, err := gormdovela.Setup(svc, sqlite.Open(filepath.Join(t.TempDir(), "s.db")), gormdovela.Settings{})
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
		if err := gormdovela.HealthCheck(db)(context.Background()); err == nil {
			t.Error("Stop must close the pool")
		}
	}
}

func TestSettingsCheck(t *testing.T) {
	s := gormdovela.Settings{MaxOpenConns: 2, MaxIdleConns: 5}
	if err := s.Check(dovela.Settings{Language: "es"}); err == nil || !strings.Contains(err.Error(), "no puede ser mayor") {
		t.Errorf("idle > open: %v", err)
	}
	if err := (gormdovela.Settings{MaxOpenConns: 5, MaxIdleConns: 5}).Check(dovela.Settings{}); err != nil {
		t.Error(err)
	}
}

// DefaultSettings are those of the variables' defaults, not zero values.
func TestDefaultSettings(t *testing.T) {
	s := gormdovela.DefaultSettings()
	if s.MaxOpenConns != 20 || s.MaxIdleConns != 10 || s.ConnMaxLifetime != 30*time.Minute || s.ConnMaxIdleTime != 5*time.Minute ||
		s.ConnectTimeout != 10*time.Second || s.SlowQuery != 500*time.Millisecond {
		t.Errorf("DefaultSettings() = %+v", s)
	}
}
