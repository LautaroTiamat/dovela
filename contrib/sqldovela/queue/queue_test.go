package queue_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela/queue"
	"github.com/LautaroTiamat/dovela/messaging"
)

func sqlite(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "t.db"))+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestSQLite(t *testing.T) { suite(t, sqlite(t), queue.SQLite) }

func TestNew(t *testing.T) {
	if _, err := queue.New(nil, queue.Postgres, queue.Settings{}); err == nil {
		t.Error("no database accepted")
	}
	db := sqlite(t)
	if _, err := queue.New(db, "oracle", queue.Settings{}); err == nil {
		t.Error("unknown dialect accepted")
	}
	for _, name := range []string{"", "a b", "x; DROP TABLE y", "a.b.c", "1a"} {
		if _, err := queue.New(db, queue.SQLite, queue.Settings{}, queue.WithTable(name)); err == nil {
			t.Errorf("table %q accepted", name)
		}
	}
	for _, d := range []queue.Dialect{queue.Postgres, queue.MySQL, queue.SQLServer, queue.SQLite} {
		q, err := queue.New(db, d, queue.Settings{}, queue.WithTable("ops.jobs"))
		if err != nil {
			t.Fatal(err)
		}
		if sql := q.Schema(); strings.Count(sql, "CREATE TABLE") != 1 || !strings.Contains(sql, "ops.jobs") || !strings.Contains(sql, "ops_jobs_due") {
			t.Errorf("%s: %s", d, sql)
		}
	}
}

func TestSubscribe(t *testing.T) {
	b := bench{sqlite(t), queue.SQLite}
	q := b.open(t, "jobs", fast)
	h := func(context.Context, messaging.Delivery) error { return nil }
	if err := q.Subscribe(t.Context(), "", []string{"a"}, h); err == nil {
		t.Error("no group accepted")
	}
	if err := q.Subscribe(t.Context(), "g", nil, h); err == nil {
		t.Error("no topics accepted")
	}
	// Two groups would each take some of the jobs.
	ran := make(chan string, 10)
	defer consume(t, q, func(_ context.Context, d messaging.Delivery) error { ran <- d.Topic; return nil }, "a", "b")()
	if err := q.Publish(t.Context(), messaging.Message{Topic: "a"}); err != nil {
		t.Fatal(err)
	}
	<-ran
	if err := q.Subscribe(t.Context(), "other", []string{"c", "b"}, h); err == nil || !strings.Contains(err.Error(), "shop and other consume b") {
		t.Errorf("two groups: %v", err)
	}
}

// A job published by the same process does not wait for the interval, and
// neither does one whose transaction ends a moment later.
func TestWoken(t *testing.T) {
	b := bench{sqlite(t), queue.SQLite}
	s := fast
	s.Interval = time.Hour
	q := b.open(t, "jobs", s)
	ran := make(chan string, 10)
	defer consume(t, q, func(_ context.Context, d messaging.Delivery) error { ran <- d.ID; return nil }, "a")()
	time.Sleep(200 * time.Millisecond)
	for _, id := range []string{"1", "2"} {
		if err := q.Publish(t.Context(), messaging.Message{ID: id, Topic: "a"}); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-ran:
			if got != id {
				t.Fatalf("%s ran", got)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("it waits for the interval")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Without the table, every operation says so, and a consumer waits for it.
func TestNoTable(t *testing.T) {
	q, err := queue.New(sqlite(t), queue.SQLite, fast, quiet)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ran := make(chan struct{}, 1)
	defer consume(t, q, func(context.Context, messaging.Delivery) error { ran <- struct{}{}; return nil }, "x")()
	for name, op := range map[string]func() error{
		"publish":      func() error { return q.Publish(ctx, messaging.Message{Topic: "x"}) },
		"cancel":       func() error { _, err := q.Cancel(ctx, "x"); return err },
		"backlog":      func() error { _, err := q.Backlog(ctx); return err },
		"dead letters": func() error { _, err := q.DeadLetters(ctx, "x", "", 1); return err },
		"stats":        func() error { _, err := q.DeadLetterStats(ctx, "x"); return err },
		"requeue":      func() error { _, err := q.Requeue(ctx, "x", "1"); return err },
		"discard":      func() error { _, err := q.Discard(ctx, "x", "1"); return err },
	} {
		if err := op(); err == nil || !strings.HasPrefix(err.Error(), "queue: ") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := q.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := q.Publish(ctx, messaging.Message{Topic: "x"}); err != nil {
		t.Fatal(err)
	}
	<-ran
}
