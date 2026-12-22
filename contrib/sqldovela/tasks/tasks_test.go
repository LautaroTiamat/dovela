package tasks_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela/tasks"
	"github.com/LautaroTiamat/dovela/schedule"
)

func sqlite(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "t.db"))+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestSQLite(t *testing.T) { suite(t, sqlite(t), tasks.SQLite) }

func TestNew(t *testing.T) {
	if _, err := tasks.New(nil, tasks.Postgres); err == nil {
		t.Error("no database accepted")
	}
	db := sqlite(t)
	if _, err := tasks.New(db, "oracle"); err == nil {
		t.Error("unknown dialect accepted")
	}
	for _, name := range []string{"", "a b", "x; DROP TABLE y", "a.b.c", "1a"} {
		if _, err := tasks.New(db, tasks.SQLite, tasks.WithTables(name, "runs")); err == nil {
			t.Errorf("table %q accepted", name)
		}
	}
	for _, d := range []tasks.Dialect{tasks.Postgres, tasks.MySQL, tasks.SQLServer, tasks.SQLite} {
		s, err := tasks.New(db, d, tasks.WithTables("ops.tasks", "ops.runs"))
		if err != nil {
			t.Fatal(err)
		}
		if sql := s.Schema(); strings.Count(sql, "CREATE TABLE") != 2 || !strings.Contains(sql, "ops.tasks") || !strings.Contains(sql, "ops.runs") {
			t.Errorf("%s: %s", d, sql)
		}
	}
}

// Without the tables, every operation says so.
func TestNoTables(t *testing.T) {
	s, err := tasks.New(sqlite(t), tasks.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for name, op := range map[string]func() error{
		"states": func() error { _, err := s.States(ctx); return err },
		"insert": func() error { _, err := s.Save(ctx, schedule.State{Task: "a"}); return err },
		"update": func() error { _, err := s.Save(ctx, schedule.State{Task: "a", Version: 1}); return err },
		"record": func() error { return s.Record(ctx, schedule.Run{Task: "a", Number: 1}, 1) },
		"runs":   func() error { _, err := s.Runs(ctx, "a", 1); return err },
	} {
		if err := op(); err == nil || !strings.HasPrefix(err.Error(), "tasks: ") {
			t.Errorf("%s: %v", name, err)
		}
	}
	dead, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Migrate(dead); !errors.Is(err, context.Canceled) {
		t.Errorf("migrate: %v", err)
	}
}
