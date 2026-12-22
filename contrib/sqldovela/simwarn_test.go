package sqldovela

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/sim"
)

// The warning about statements outside a simulation needs one in progress,
// and comes at most once per warnInterval.
func TestOutsideSimulationWarning(t *testing.T) {
	var logs bytes.Buffer
	in := &instrumentation{system: "sqlite", log: slog.New(slog.NewTextHandler(&logs, nil))}
	warnings := func() int { return strings.Count(logs.String(), "while a simulation was in progress") }
	in.outsideSimulation(context.Background())
	if warnings() != 0 {
		t.Fatal("warned without a simulation")
	}
	in.simulations.Add(1)
	in.outsideSimulation(context.Background())
	in.outsideSimulation(context.Background())
	if warnings() != 1 {
		t.Fatalf("%d warnings, want 1", warnings())
	}
	in.warned.Store(time.Now().Add(-warnInterval - time.Second).UnixNano())
	in.outsideSimulation(context.Background())
	if warnings() != 2 || !strings.Contains(logs.String(), "db.system=sqlite") {
		t.Fatalf("%d warnings, want 2: %s", warnings(), logs.String())
	}
}

// A simulation counts as in progress from its start to its rollback.
func TestSimulationsInProgress(t *testing.T) {
	src := Source{Driver: "sqlite", DSN: "file:" + filepath.Join(t.TempDir(), "p.db")}
	db, err := Open(context.Background(), src, Settings{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	in := db.Driver().(wrappedDriver).in
	_, rollback, err := Simulator(db).BeginSimulation(sim.Mark(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	if n := in.simulations.Load(); n != 1 {
		t.Fatalf("%d simulations in progress, want 1", n)
	}
	_ = rollback()
	_ = rollback()
	if n := in.simulations.Load(); n != 0 {
		t.Fatalf("%d simulations in progress after the rollback, want 0", n)
	}
}
