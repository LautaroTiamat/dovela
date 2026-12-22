package tasks_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/tasks"
	"github.com/LautaroTiamat/dovela/schedule"
)

func open(t *testing.T, db *sql.DB, d tasks.Dialect, name string) *tasks.Store {
	t.Helper()
	store, err := tasks.New(db, d, tasks.WithTables(name, name+"_runs"))
	if err != nil {
		t.Fatal(err)
	}
	drop := func() {
		_, _ = db.Exec("DROP TABLE " + name)
		_, _ = db.Exec("DROP TABLE " + name + "_runs")
	}
	drop()
	t.Cleanup(drop)
	// Several replicas that start at once, and again later.
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if err := store.Migrate(t.Context()); err != nil {
				t.Errorf("migrate: %v", err)
			}
		})
	}
	wg.Wait()
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return store
}

// suite checks a store on db: that it keeps everything, and that replicas on
// it take turns.
func suite(t *testing.T, db *sql.DB, d tasks.Dialect) {
	t.Run("keeps", func(t *testing.T) { keeps(t, db, open(t, db, d, "it_tasks")) })
	t.Run("one saves", func(t *testing.T) { oneSaves(t, open(t, db, d, "it_saves")) })
	t.Run("replicas", func(t *testing.T) { replicas(t, open(t, db, d, "it_replicas")) })
	t.Run("a replica dies", func(t *testing.T) { dies(t, open(t, db, d, "it_dies")) })
	t.Run("in a transaction", func(t *testing.T) { inTransaction(t, db, open(t, db, d, "it_tx"), d) })
}

func find(t *testing.T, s schedule.Store, task string) schedule.State {
	t.Helper()
	sts, err := s.States(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range sts {
		if st.Task == task {
			return st
		}
	}
	return schedule.State{}
}

func keeps(t *testing.T, db *sql.DB, store *tasks.Store) {
	ctx := t.Context()
	at := time.UnixMilli(1797588000123).UTC()
	long := strings.Repeat("ñ😀", 83)
	full := schedule.State{
		Task: "nightly-report.v2", Schedule: "0 3 * * * (America/Argentina/Buenos_Aires)", Cursor: at, Count: 1 << 40, Paused: true, Requested: at.Add(1 * time.Second),
		RunID: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", Replica: "host-ab12cd34", Trigger: schedule.TriggerManual, Due: at.Add(2 * time.Second), Attempt: 3, Started: at.Add(3 * time.Second), RetryAt: at.Add(4 * time.Second),
		LastOutcome: schedule.OutcomeInterrupted, LastError: long, LastStarted: at.Add(5 * time.Second), LastFinished: at.Add(6 * time.Second), LastSuccess: at.Add(7 * time.Second),
	}
	empty := schedule.State{Task: "empty"}
	for _, st := range []schedule.State{full, empty} {
		if ok, err := store.Save(ctx, st); !ok || err != nil {
			t.Fatalf("save %s: %v %v", st.Task, ok, err)
		}
		st.Version = 1
		if got := find(t, store, st.Task); !reflect.DeepEqual(got, st) {
			t.Errorf("got  %+v\nwant %+v", got, st)
		}
		// Again as new: it is there.
		again := st
		again.Version = 0
		if ok, err := store.Save(ctx, again); ok || err != nil {
			t.Errorf("saved twice as new: %v %v", ok, err)
		}
	}
	// A change, and one that comes late.
	st := find(t, store, full.Task)
	old := st
	st.Paused, st.RunID, st.Requested = false, "", time.Time{}
	if ok, err := store.Save(ctx, st); !ok || err != nil {
		t.Fatalf("change: %v %v", ok, err)
	}
	if ok, err := store.Save(ctx, old); ok || err != nil {
		t.Errorf("a late change: %v %v", ok, err)
	}
	if got := find(t, store, full.Task); got.Version != old.Version+1 || got.Paused || got.RunID != "" || !got.Requested.IsZero() || got.LastError != long {
		t.Errorf("after the change: %+v", got)
	}
	// Saving the same values is a change too.
	st = find(t, store, full.Task)
	if ok, err := store.Save(ctx, st); !ok || err != nil {
		t.Errorf("same values: %v %v", ok, err)
	}

	// It belongs to the unit of work.
	stop := errors.New("stop")
	err := sqldovela.WithinTx(ctx, db, func(ctx context.Context) error {
		st := schedule.State{Task: "rolled-back"}
		for range 2 { // the second finds it there, and the transaction goes on
			if _, err := store.Save(ctx, st); err != nil {
				return err
			}
		}
		if err := store.Record(ctx, schedule.Run{Task: "rolled-back", Number: 1}, 5); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) || find(t, store, "rolled-back").Task != "" {
		t.Errorf("rolled back: %v", err)
	}

	// The history.
	run := schedule.Run{Task: "a", ID: "id", Trigger: schedule.TriggerSchedule, Due: at, Attempt: 2, Replica: "r", Started: at.Add(time.Second), Finished: at.Add(2 * time.Second), Outcome: schedule.OutcomeFailed, Error: long, RetryAt: at.Add(3 * time.Second)}
	for n := range int64(12) {
		run.Number = n + 1
		if err := store.Record(ctx, run, 5); err != nil {
			t.Fatal(err)
		}
	}
	other := schedule.Run{Task: "b", Number: 1, Outcome: schedule.OutcomeSkipped}
	if err := store.Record(ctx, other, 5); err != nil {
		t.Fatal(err)
	}
	twice := run
	twice.Error = "another one"
	if err := store.Record(ctx, twice, 5); err != nil {
		t.Errorf("twice: %v", err)
	}
	rs, err := store.Runs(ctx, "a", 100)
	if err != nil || len(rs) != 5 || !reflect.DeepEqual(rs[0], run) || rs[4].Number != 8 {
		t.Errorf("runs: %d %+v %v", len(rs), rs, err)
	}
	if rs, err = store.Runs(ctx, "a", 2); err != nil || len(rs) != 2 || rs[1].Number != 11 {
		t.Errorf("two runs: %+v %v", rs, err)
	}
	if rs, err = store.Runs(ctx, "b", 2); err != nil || len(rs) != 1 || !reflect.DeepEqual(rs[0], other) {
		t.Errorf("runs of b: %+v %v", rs, err)
	}
	for _, limit := range []int{0, -1} {
		if rs, err = store.Runs(ctx, "a", limit); err != nil || len(rs) != 0 {
			t.Errorf("%d runs: %+v %v", limit, rs, err)
		}
	}
}

// oneSaves: of many at once, one creates the task, and one makes each change.
func oneSaves(t *testing.T, store *tasks.Store) {
	for version := range int64(8) {
		st := find(t, store, "a")
		st.Task = "a"
		if st.Version < version {
			t.Fatalf("version %d, want %d", st.Version, version)
		}
		var won atomic.Int32
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				mine := st
				mine.Replica = fmt.Sprint(i)
				ok, err := store.Save(t.Context(), mine)
				if err != nil {
					t.Errorf("save: %v", err)
				}
				if ok {
					won.Add(1)
				}
			})
		}
		wg.Wait()
		if won.Load() != 1 {
			t.Errorf("version %d: %d saved", version, won.Load())
		}
	}
}

var quiet = schedule.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))

// ledger counts the runs of each occurrence.
type ledger struct {
	mu      sync.Mutex
	runs    map[string]int
	running map[string]bool
}

func (l *ledger) task(t *testing.T, took time.Duration) func(context.Context) error {
	return func(ctx context.Context) error {
		r, _ := schedule.FromContext(ctx)
		l.mu.Lock()
		l.runs[r.Task+" "+r.Due.String()]++
		if l.running[r.Task] {
			t.Errorf("%s runs twice at once", r.Task)
		}
		l.running[r.Task] = true
		l.mu.Unlock()
		defer func() {
			l.mu.Lock()
			l.running[r.Task] = false
			l.mu.Unlock()
		}()
		select {
		case <-time.After(took):
		case <-ctx.Done():
		}
		return ctx.Err()
	}
}

func replicas(t *testing.T, store *tasks.Store) {
	l := &ledger{runs: map[string]int{}, running: map[string]bool{}}
	var all []*schedule.Scheduler
	var wg sync.WaitGroup
	for range 6 {
		s := schedule.New(store, schedule.Settings{TimeZone: "UTC", Interval: 300 * time.Millisecond, History: 3}, quiet)
		for i := range 5 {
			s.Every(fmt.Sprint("job-", i), time.Second, l.task(t, 100*time.Millisecond))
		}
		all = append(all, s)
		wg.Go(func() {
			if err := s.Serve(t.Context(), nil); err != nil {
				t.Errorf("serve: %v", err)
			}
		})
	}
	const seconds = 6
	time.Sleep(seconds * time.Second)
	for _, s := range all {
		if err := s.Shutdown(t.Context()); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	}
	wg.Wait()
	for occurrence, n := range l.runs {
		if n != 1 {
			t.Errorf("%s: %d runs", occurrence, n)
		}
	}
	if n := len(l.runs); n < 5*(seconds-1) || n > 5*(seconds+1) {
		t.Errorf("%d occurrences in %d seconds", n, seconds)
	}
	for i := range 5 {
		rs, err := store.Runs(t.Context(), fmt.Sprint("job-", i), 100)
		if err != nil || len(rs) != 3 {
			t.Errorf("%d runs kept: %v", len(rs), err)
		}
		for _, r := range rs {
			if r.Outcome != schedule.OutcomeSuccess {
				t.Errorf("%+v", r)
			}
		}
	}
}

// unplugged is a store whose replica lost the database.
type unplugged struct {
	schedule.Store
	out atomic.Bool
}

func (u *unplugged) States(ctx context.Context) ([]schedule.State, error) {
	if u.out.Load() {
		return nil, errors.New("unplugged")
	}
	return u.Store.States(ctx)
}

func (u *unplugged) Save(ctx context.Context, st schedule.State) (bool, error) {
	if u.out.Load() {
		return false, errors.New("unplugged")
	}
	return u.Store.Save(ctx, st)
}

func (u *unplugged) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if u.out.Load() {
		return errors.New("unplugged")
	}
	return u.Store.(schedule.TxStore).WithinTx(ctx, fn)
}

func (u *unplugged) Record(ctx context.Context, r schedule.Run, keep int) error {
	if u.out.Load() {
		return errors.New("unplugged")
	}
	return u.Store.Record(ctx, r, keep)
}

// inTransaction: tasks that fail, panic, and whose replicas lose the database
// halfway, change it once for each occurrence that succeeded, and nothing for
// the others.
func inTransaction(t *testing.T, db *sql.DB, store *tasks.Store, d tasks.Dialect) {
	if d == tasks.SQLite {
		t.Skip("one writer: the renewals of a task wait for the transactions of the others")
	}
	drop := func() { _, _ = db.Exec("DROP TABLE it_effects") }
	drop()
	t.Cleanup(drop)
	if _, err := db.Exec("CREATE TABLE it_effects (occurrence VARCHAR(100) NOT NULL, part INT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	insert := "INSERT INTO it_effects (occurrence, part) VALUES ("
	switch d {
	case tasks.Postgres:
		insert += "$1, $2)"
	case tasks.SQLServer:
		insert += "@p1, @p2)"
	default:
		insert += "?, ?)"
	}
	var all []*schedule.Scheduler
	var wg sync.WaitGroup
	var plugs []*unplugged
	for range 4 {
		plug := &unplugged{Store: store}
		s := schedule.New(plug, schedule.Settings{TimeZone: "UTC", Interval: 200 * time.Millisecond, Lease: 1500 * time.Millisecond, History: 1000}, quiet)
		for i := range 4 {
			s.Every(fmt.Sprint("pay-", i), time.Second, func(ctx context.Context) error {
				r, _ := schedule.FromContext(ctx)
				for part := range 2 {
					if _, err := sqldovela.Conn(ctx, db).ExecContext(ctx, insert, r.Key(), part); err != nil {
						return err
					}
					if part == 0 {
						switch rand.N(6) {
						case 0:
							return errors.New("no")
						case 1:
							panic("no")
						case 2:
							time.Sleep(700 * time.Millisecond) // it is renewed
						}
					}
				}
				return nil
			}, schedule.InTransaction(), schedule.Backoff(50*time.Millisecond), schedule.Retries(1))
		}
		plugs, all = append(plugs, plug), append(all, s)
		wg.Go(func() { _ = s.Serve(t.Context(), nil) })
	}
	for i := range 6 {
		time.Sleep(500 * time.Millisecond)
		plugs[i%4].out.Store(true)
		time.Sleep(1800 * time.Millisecond)
		plugs[i%4].out.Store(false)
	}
	time.Sleep(3 * time.Second)
	for _, s := range all {
		if err := s.Shutdown(t.Context()); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	}
	wg.Wait()

	// The history is kept after the end: a run may lack there, not be wrong.
	outcome := map[string]string{}
	ended := map[string]int{}
	for i := range 4 {
		rs, err := store.Runs(t.Context(), fmt.Sprint("pay-", i), 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			ended[r.Outcome]++
			if outcome[r.Key()] != schedule.OutcomeSuccess {
				outcome[r.Key()] = r.Outcome
			}
		}
	}
	rows, err := db.Query("SELECT occurrence, part, COUNT(*) FROM it_effects GROUP BY occurrence, part")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	parts := map[string]int{}
	for rows.Next() {
		var key string
		var part, n int
		if err := rows.Scan(&key, &part, &n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("%s part %d took effect %d times", key, part, n)
		}
		parts[key]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for key, n := range parts {
		if n != 2 {
			t.Errorf("%s took effect halfway", key)
		}
		if o := outcome[key]; o != schedule.OutcomeSuccess && o != "" {
			t.Errorf("%s took effect and is %s", key, o)
		}
	}
	for key, o := range outcome {
		if o == schedule.OutcomeSuccess && parts[key] == 0 {
			t.Errorf("%s succeeded without its effects", key)
		}
	}
	if len(parts) < 20 || ended[schedule.OutcomeFailed] < 5 {
		t.Errorf("too little happened: %d occurrences, %v", len(parts), ended)
	}
	t.Logf("%d occurrences took effect; runs %v", len(parts), ended)
}

func dies(t *testing.T, store *tasks.Store) {
	set := schedule.Settings{TimeZone: "UTC", Interval: 100 * time.Millisecond, Lease: time.Second}
	l := &ledger{runs: map[string]int{}, running: map[string]bool{}}
	plug := &unplugged{Store: store}
	var wg sync.WaitGroup
	start := func(st schedule.Store, took time.Duration) *schedule.Scheduler {
		s := schedule.New(st, set, quiet)
		s.Every("job", 24*time.Hour, l.task(t, took))
		wg.Go(func() { _ = s.Serve(t.Context(), nil) })
		return s
	}
	a := start(plug, time.Minute)
	if err := a.RunTask(t.Context(), "job"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond) // longer than the lease: it is renewed
	b := start(store, 10*time.Millisecond)
	time.Sleep(1500 * time.Millisecond)
	if st := find(t, store, "job"); st.RunID == "" || st.Attempt != 1 {
		t.Fatalf("taken from a replica that was alive: %+v", st)
	}
	plug.out.Store(true)
	time.Sleep(2500 * time.Millisecond)
	plug.out.Store(false)
	time.Sleep(500 * time.Millisecond)
	rs, err := store.Runs(t.Context(), "job", 10)
	if err != nil || len(rs) != 2 || rs[0].Outcome != schedule.OutcomeSuccess || rs[0].Attempt != 2 || rs[1].Outcome != schedule.OutcomeLost {
		t.Errorf("%+v %v", rs, err)
	}
	for _, s := range []*schedule.Scheduler{a, b} {
		if err := s.Shutdown(t.Context()); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	}
	wg.Wait()
}
