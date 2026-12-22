package gormdovela

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/LautaroTiamat/dovela/internal/sim"
)

// warnLogger records the warnings of GORM's logger.
type warnLogger struct {
	logger.Interface
	mu    sync.Mutex
	warns []string
}

func (l *warnLogger) Warn(_ context.Context, msg string, _ ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.warns = append(l.warns, msg)
}

func (l *warnLogger) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.warns)
}

type note struct {
	ID   int64
	Body string
}

// During a simulation, a statement without the simulation's context is not
// refused (other requests and background work may use the database), and it
// is committed: a warning, at most once per warnInterval, shows it.
func TestSimulationWarnsAboutStatementsWithoutIt(t *testing.T) {
	log := &warnLogger{Interface: logger.Discard}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "w.db")), &gorm.Config{Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&note{}); err != nil {
		t.Fatal(err)
	}
	s := Simulator(db).(simulator)
	if s.err != nil || s.state == nil || simulationsOf(db.Session(&gorm.Session{})) != s.state {
		t.Fatalf("simulator: %v, state %p", s.err, s.state)
	}
	if err := db.Create(&note{Body: "before"}).Error; err != nil || log.count() != 0 {
		t.Fatalf("before the simulation: %v, %d warnings", err, log.count())
	}
	ctx, rollback, err := s.BeginSimulation(sim.Mark(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	if s.state.active.Load() != 1 {
		t.Fatalf("%d simulations in progress, want 1", s.state.active.Load())
	}
	var one int
	if err := Conn(ctx, db).Raw("SELECT 1").Scan(&one).Error; err != nil || log.count() != 0 {
		t.Fatalf("in the simulation: %v, %d warnings", err, log.count())
	}
	for range 2 {
		if err := db.Create(&note{Body: "escaped"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if log.count() != 1 || !strings.Contains(log.warns[0], "without the simulation's context") {
		t.Fatalf("warnings: %q", log.warns)
	}
	s.state.warned.Store(time.Now().Add(-warnInterval - time.Second).UnixNano())
	if err := db.WithContext(context.Background()).Create(&note{Body: "escaped"}).Error; err != nil || log.count() != 2 {
		t.Fatalf("after the interval: %v, %d warnings", err, log.count())
	}
	_ = rollback()
	_ = rollback()
	if s.state.active.Load() != 0 {
		t.Fatalf("%d simulations in progress after the rollback, want 0", s.state.active.Load())
	}
	s.state.warned.Store(0)
	if err := db.Create(&note{Body: "after"}).Error; err != nil || log.count() != 2 {
		t.Fatalf("after the simulation: %v, %d warnings", err, log.count())
	}
	var n int64
	if err := db.Model(&note{}).Count(&n).Error; err != nil || n != 5 {
		t.Fatalf("%d rows, want 5 (the statements outside the simulation were committed): %v", n, err)
	}
}
