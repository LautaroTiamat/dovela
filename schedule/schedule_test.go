package schedule

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LautaroTiamat/dovela"
)

var ctx = context.Background()

// flaky is a Store that can be taken down.
type flaky struct {
	Store
	down atomic.Bool
	// lie: the next Save is done, and fails.
	lie   atomic.Bool
	calls atomic.Int64
}

var errDown = errors.New("the database is down")

func (f *flaky) States(ctx context.Context) ([]State, error) {
	f.calls.Add(1)
	if f.down.Load() {
		return nil, errDown
	}
	return f.Store.States(ctx)
}

func (f *flaky) Save(ctx context.Context, s State) (bool, error) {
	f.calls.Add(1)
	if f.down.Load() {
		return false, errDown
	}
	ok, err := f.Store.Save(ctx, s)
	if f.lie.CompareAndSwap(true, false) {
		return false, errDown
	}
	return ok, err
}

func (f *flaky) Record(ctx context.Context, r Run, keep int) error {
	if f.down.Load() {
		return errDown
	}
	return f.Store.Record(ctx, r, keep)
}

// replica is a scheduler that a test starts and stops.
type replica struct {
	*Scheduler
	t    *testing.T
	done chan error
}

func quiet() Option { return WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))) }

// serve starts a scheduler with the tasks that add registers.
func serve(t *testing.T, store Store, s Settings, add func(*Scheduler), opts ...Option) *replica {
	t.Helper()
	if s.TimeZone == "" {
		s.TimeZone = "UTC"
	}
	r := &replica{Scheduler: New(store, s, append([]Option{quiet()}, opts...)...), t: t, done: make(chan error, 1)}
	add(r.Scheduler)
	go func() { r.done <- r.Serve(ctx, nil) }()
	return r
}

func (r *replica) stop() {
	r.t.Helper()
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := r.Shutdown(c); err != nil {
		r.t.Errorf("shutdown: %v", err)
	}
	if err := <-r.done; err != nil {
		r.t.Errorf("serve: %v", err)
	}
}

// kill leaves a replica without its store and its tasks: the process died.
func (r *replica) kill(f *flaky) {
	f.down.Store(true)
	r.abort(errors.New("killed"))
	r.cancel()
}

func state(t *testing.T, s Store, name string) State {
	t.Helper()
	sts, err := s.States(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range sts {
		if st.Task == name {
			return st
		}
	}
	return State{}
}

func outcomes(t *testing.T, s Store, name string) string {
	t.Helper()
	rs, err := s.Runs(ctx, name, 1000)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(rs)
	var b strings.Builder
	for i, r := range rs {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%s/%d", r.Outcome, r.Attempt)
	}
	return b.String()
}

func noop(context.Context) error { return nil }

// notes is a list that several goroutines write.
type notes[T any] struct {
	mu   sync.Mutex
	list []T
}

func (n *notes[T]) add(v T) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.list = append(n.list, v)
	return len(n.list)
}

func (n *notes[T]) all() []T {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.list)
}

// Synctest starts at 2000-01-01 00:00 UTC.

// Each occurrence runs once, on time, whatever the number of replicas.
func TestOneRunPerOccurrence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		var crons, everies notes[time.Time]
		at := func(list *notes[time.Time]) func(context.Context) error {
			return func(ctx context.Context) error {
				r, ok := FromContext(ctx)
				if !ok || r.ID == "" || r.Trigger != TriggerSchedule || r.Attempt != 1 || !r.Due.Equal(time.Now()) {
					t.Errorf("at %s: %+v", time.Now(), r)
				}
				list.add(time.Now())
				time.Sleep(3 * time.Second)
				return nil
			}
		}
		var rs []*replica
		for range 5 {
			rs = append(rs, serve(t, store, Settings{}, func(s *Scheduler) {
				s.Cron("nightly", "0 3 * * *", at(&crons))
				s.Every("often", 10*time.Minute, at(&everies))
			}))
			time.Sleep(1300 * time.Millisecond)
		}
		time.Sleep(3 * 24 * time.Hour)
		for _, r := range rs {
			r.stop()
		}
		cron, every := crons.all(), everies.all()
		if len(cron) != 3 || len(every) != 3*24*6 {
			t.Fatalf("%d and %d runs", len(cron), len(every))
		}
		for i, c := range cron {
			if want := time.Date(2000, 1, 1+i, 3, 0, 0, 0, time.UTC); !c.Equal(want) {
				t.Errorf("run %d at %s", i, c)
			}
		}
		for i := range every[1:] {
			if d := every[i+1].Sub(every[i]); d != 10*time.Minute {
				t.Errorf("%s between %d and %d", d, i, i+1)
			}
		}
		runs, _ := store.Runs(ctx, "often", 1000)
		if len(runs) != 100 || runs[0].Number != 432 || runs[0].Outcome != OutcomeSuccess || runs[0].Finished.Sub(runs[0].Started) != 3*time.Second {
			t.Errorf("history: %d, %+v", len(runs), runs[0])
		}
	})
}

// A task never overlaps itself, and what comes during a run is skipped.
func TestNoOverlap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		var running, runs atomic.Int32
		add := func(s *Scheduler) {
			s.Cron("slow", "* * * * *", func(context.Context) error {
				if running.Add(1) > 1 {
					t.Error("two at once")
				}
				runs.Add(1)
				time.Sleep(150 * time.Second)
				running.Add(-1)
				return nil
			})
		}
		a, b := serve(t, store, Settings{}, add), serve(t, store, Settings{}, add)
		time.Sleep(time.Hour + time.Second)
		// At 1, 4, 7...: each takes two and a half minutes.
		if n := runs.Load(); n != 20 {
			t.Errorf("%d runs", n)
		}
		a.stop()
		b.stop()
	})
}

func TestRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		var at notes[time.Duration]
		start := time.Date(2000, 1, 1, 3, 0, 0, 0, time.UTC)
		var due notes[time.Time]
		fail := errors.New("bad \x00 \xff day")
		r := serve(t, store, Settings{}, func(s *Scheduler) {
			s.Cron("flaky", "0 3 * * *", func(ctx context.Context) error {
				run, _ := FromContext(ctx)
				due.add(run.Due)
				if at.add(time.Since(start)) == 3 {
					return nil
				}
				return fail
			}, Retries(5), Backoff(time.Minute))
			s.Cron("hopeless", "0 3 * * *", func(context.Context) error { panic("broken") }, Retries(1))
			s.Cron("once", "0 3 * * *", func(context.Context) error { return fail }, Retries(0))
			s.Cron("exits", "0 3 * * *", func(context.Context) error { runtime.Goexit(); return nil }, Retries(0))
			s.Cron("often", "*/2 * * * *", func(context.Context) error { return fail }, Retries(5), Backoff(5*time.Minute))
		})
		time.Sleep(4 * time.Hour)
		if want := []time.Duration{0, time.Minute, 3 * time.Minute}; !slices.Equal(at.all(), want) {
			t.Errorf("attempts at %v", at.all())
		}
		if due := due.all(); !due[0].Equal(start) || !due[2].Equal(start) {
			t.Errorf("due %v", due)
		}
		for name, want := range map[string]string{"flaky": "failed/1 failed/2 success/3", "hopeless": "failed/1 failed/2", "once": "failed/1", "exits": "failed/1"} {
			if got := outcomes(t, store, name); got != want {
				t.Errorf("%s: %s", name, got)
			}
		}
		// The next occurrence comes before the retry, and takes its place.
		if got := outcomes(t, store, "often"); strings.Contains(got, "failed/2") || strings.Count(got, "failed/1") != 100 {
			t.Errorf("often: %s", got)
		}
		if st := state(t, store, "hopeless"); st.LastError != "panic: broken" || st.LastOutcome != OutcomeFailed || !st.LastSuccess.IsZero() || !st.RetryAt.IsZero() {
			t.Errorf("hopeless: %+v", st)
		}
		if st := state(t, store, "once"); st.LastError != "bad  \uFFFD day" {
			t.Errorf("error %q", st.LastError)
		}
		if st := state(t, store, "flaky"); !st.LastSuccess.Equal(start.Add(3*time.Minute)) || st.LastError != "" {
			t.Errorf("flaky: %+v", st)
		}
		r.stop()
	})
}

func TestTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		var deaf atomic.Bool
		r := serve(t, store, Settings{Timeout: time.Minute}, func(s *Scheduler) {
			s.Cron("hangs", "0 1 * * *", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, Retries(0))
			s.Cron("finishes", "0 1 * * *", func(ctx context.Context) error { <-ctx.Done(); return nil }, Timeout(time.Second))
			// It ignores its context: nothing else may start meanwhile.
			s.Cron("deaf", "0 * * * *", func(context.Context) error {
				if !deaf.CompareAndSwap(false, true) {
					t.Error("two at once")
				}
				time.Sleep(90 * time.Minute)
				deaf.Store(false)
				return errors.New("too late")
			}, Retries(0))
		})
		time.Sleep(3*time.Hour + time.Minute)
		if got := outcomes(t, store, "hangs"); got != "timeout/1" {
			t.Errorf("hangs: %s", got)
		}
		if st := state(t, store, "hangs"); st.LastError != "it took longer than 1m0s: context deadline exceeded" || st.LastFinished.Sub(st.LastStarted) != time.Minute {
			t.Errorf("hangs: %+v", st)
		}
		if got := outcomes(t, store, "finishes"); got != "success/1" {
			t.Errorf("finishes: %s", got)
		}
		if got := outcomes(t, store, "deaf"); got != "timeout/1" {
			t.Errorf("deaf: %s", got)
		}
		r.stopAfter(2 * time.Hour)
	})
}

func (r *replica) stopAfter(d time.Duration) {
	c, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	if err := r.Shutdown(c); err != nil {
		r.t.Errorf("shutdown: %v", err)
	}
}

// A replica dies in the middle of a run: another repeats it after the lease,
// and never before.
func TestReplicaDies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		db := &flaky{Store: store}
		started := map[string]*notes[time.Duration]{"report": {}, "once": {}}
		three := time.Date(2000, 1, 1, 3, 0, 0, 0, time.UTC)
		add := func(who string) func(*Scheduler) {
			return func(s *Scheduler) {
				run := func(ctx context.Context) error {
					r, _ := FromContext(ctx)
					started[r.Task].add(time.Since(three))
					if who == "a" {
						<-ctx.Done()
						return ctx.Err()
					}
					return nil
				}
				s.Cron("report", "0 3 * * *", run)
				s.Cron("once", "0 3 * * *", run, Retries(0))
			}
		}
		a := serve(t, db, Settings{}, add("a"))
		time.Sleep(3*time.Hour + 10*time.Minute) // a runs both, and renews them
		b := serve(t, store, Settings{}, add("b"))
		time.Sleep(20 * time.Minute)
		if len(started["report"].all()) != 1 {
			t.Fatal("repeated while it was alive")
		}
		a.kill(db)
		time.Sleep(3 * time.Minute)
		got := started["report"].all()
		if len(got) != 2 || len(started["once"].all()) != 1 {
			t.Fatalf("started %v", got)
		}
		// From the last renewal, up to 12 seconds before, a lease and an
		// interval.
		if d := got[1] - 30*time.Minute; d < 45*time.Second || d > 71*time.Second {
			t.Errorf("repeated after %s", d)
		}
		if got := outcomes(t, store, "report"); got != "lost/1 success/2" {
			t.Errorf("report: %s", got)
		}
		if got := outcomes(t, store, "once"); got != "lost/1" {
			t.Errorf("once: %s", got)
		}
		b.stop()
	})
}

// A run that cannot renew its lease ends before another replica repeats it.
func TestLeaseLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		db := &flaky{Store: store}
		var running atomic.Int32
		var runs atomic.Int32
		run := func(ctx context.Context) error {
			if running.Add(1) > 1 {
				t.Error("two at once")
			}
			defer running.Add(-1)
			runs.Add(1)
			select {
			case <-ctx.Done():
				time.Sleep(5 * time.Second) // it takes a while to stop
				return ctx.Err()
			case <-time.After(10 * time.Minute):
				return nil
			}
		}
		add := func(s *Scheduler) { s.Cron("long", "0 3 * * *", run) }
		a := serve(t, db, Settings{}, add)
		time.Sleep(3*time.Hour + time.Minute)
		b := serve(t, store, Settings{}, add)
		time.Sleep(time.Minute)
		db.down.Store(true)
		time.Sleep(3 * time.Minute)
		if runs.Load() != 2 || running.Load() != 1 {
			t.Fatalf("%d runs, %d running", runs.Load(), running.Load())
		}
		db.down.Store(false)
		time.Sleep(20 * time.Minute)
		if got := outcomes(t, store, "long"); got != "lost/1 success/2" || runs.Load() != 2 {
			t.Errorf("%s in %d runs", got, runs.Load())
		}
		// Short outages are nothing.
		time.Sleep(24*time.Hour - 25*time.Minute)
		for range 10 {
			db.down.Store(!db.down.Load())
			time.Sleep(20 * time.Second)
		}
		db.down.Store(false)
		time.Sleep(20 * time.Minute)
		if got := outcomes(t, store, "long"); got != "lost/1 success/2 success/1" {
			t.Errorf("after short outages: %s", got)
		}
		a.stop()
		b.stop()
	})
}

// The answer of a Save is lost: the run is neither repeated nor forgotten.
func TestLostAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		db := &flaky{Store: store}
		var runs atomic.Int32
		r := serve(t, db, Settings{}, func(s *Scheduler) {
			s.Cron("job", "0 * * * *", func(context.Context) error {
				if runs.Add(1) == 1 {
					db.lie.Store(true) // the end of the first run
				}
				time.Sleep(time.Second)
				return nil
			})
		})
		time.Sleep(90 * time.Minute)
		if got := outcomes(t, store, "job"); got != "success/1" || runs.Load() != 1 {
			t.Errorf("%s in %d runs", got, runs.Load())
		}
		db.lie.Store(true) // and the start of the second
		time.Sleep(time.Hour)
		if got := outcomes(t, store, "job"); got != "success/1 lost/1 success/2" || runs.Load() != 2 {
			t.Errorf("%s in %d runs", got, runs.Load())
		}
		r.stop()
	})
}

// What was due while nothing ran, once; or nothing, with StartWithin.
func TestMissed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		var dues notes[string]
		add := func(s *Scheduler) {
			note := func(ctx context.Context) error {
				r, _ := FromContext(ctx)
				dues.add(r.Task + " " + r.Due.Format("02 15:04"))
				return nil
			}
			s.Cron("late", "0 3 * * *", note)
			s.Cron("punctual", "0 3 * * *", note, StartWithin(time.Hour))
		}
		a := serve(t, store, Settings{}, add)
		time.Sleep(time.Hour)
		a.stop()
		time.Sleep(4*24*time.Hour + 9*time.Hour) // day 5, 10:00
		b := serve(t, store, Settings{}, add)
		time.Sleep(time.Minute)
		if want := []string{"late 05 03:00"}; !slices.Equal(dues.all(), want) {
			t.Errorf("ran %v", dues.all())
		}
		if got := outcomes(t, store, "punctual"); got != "skipped/0" {
			t.Errorf("punctual: %s", got)
		}
		b.stop()
		time.Sleep(17*time.Hour + 30*time.Minute) // day 6, 03:31
		c := serve(t, store, Settings{}, add)
		time.Sleep(time.Minute)
		due := dues.all()
		slices.Sort(due)
		if want := []string{"late 05 03:00", "late 06 03:00", "punctual 06 03:00"}; !slices.Equal(due, want) {
			t.Errorf("ran %v", due)
		}
		c.stop()
	})
}

// StartWithin bounds the retries too.
func TestStartWithinRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		r := serve(t, store, Settings{}, func(s *Scheduler) {
			s.Cron("job", "0 3 * * *", func(context.Context) error { return errors.New("no") }, StartWithin(5*time.Minute), Retries(10), Backoff(time.Minute))
		})
		time.Sleep(5 * time.Hour)
		if got := outcomes(t, store, "job"); got != "failed/1 failed/2 failed/3" { // at 0, 1 and 3; not at 7
			t.Errorf("%s", got)
		}
		r.stop()
	})
}

// A server that stops waits for the runs that end in time, and interrupts the
// others, which another replica repeats at once.
func TestShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		took := atomic.Int64{}
		took.Store(int64(time.Hour))
		var runs atomic.Int32
		add := func(s *Scheduler) {
			s.Cron("short", "0 3 * * *", func(ctx context.Context) error { time.Sleep(10 * time.Second); return ctx.Err() })
			s.Cron("long", "0 3 * * *", func(ctx context.Context) error {
				runs.Add(1)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(took.Load())):
					return nil
				}
			}, Timeout(2*time.Hour))
			s.Cron("at-most-once", "0 3 * * *", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, Retries(0), Timeout(2*time.Hour))
		}
		a, b := serve(t, store, Settings{}, add), serve(t, store, Settings{Disabled: true}, add)
		time.Sleep(3*time.Hour + time.Second)
		took.Store(int64(time.Minute))
		c := serve(t, store, Settings{}, add)
		stopped := time.Now()
		a.stop()
		if d := time.Since(stopped); d != 25*time.Second {
			t.Errorf("stopped in %s", d)
		}
		time.Sleep(5 * time.Minute)
		for name, want := range map[string]string{"short": "success/1", "long": "interrupted/1 success/2", "at-most-once": "interrupted/1"} {
			if got := outcomes(t, store, name); got != want {
				t.Errorf("%s: %s", name, got)
			}
		}
		if st := state(t, store, "long"); st.LastStarted.Sub(stopped) > 36*time.Second || runs.Load() != 2 {
			t.Errorf("repeated %s later, %d runs", st.LastStarted.Sub(stopped), runs.Load())
		}
		b.stop()
		c.stop()
		// After Shutdown, Serve has nothing to do; nor Shutdown before Serve.
		if err := a.Serve(ctx, nil); err != nil {
			t.Error(err)
		}
		if err := New(store, Settings{TimeZone: "UTC"}).Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
}

// A task that does not stop holds the shutdown only as long as its context.
func TestShutdownGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		r := serve(t, store, Settings{}, func(s *Scheduler) {
			s.Cron("deaf", "0 3 * * *", func(context.Context) error { time.Sleep(time.Hour); return nil })
		})
		time.Sleep(3*time.Hour + time.Second)
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := r.Shutdown(c); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%v", err)
		}
		if err := <-r.done; err != nil {
			t.Error(err)
		}
	})
}

func TestRunNowAndPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		var runs atomic.Int32
		add := func(s *Scheduler) {
			s.Cron("job", "0 3 * * *", func(ctx context.Context) error {
				runs.Add(1)
				time.Sleep(time.Minute)
				return nil
			}, Description("does it"))
		}
		a := serve(t, store, Settings{}, add)
		admin := serve(t, store, Settings{Disabled: true}, add) // another replica
		time.Sleep(time.Second)
		list := func() dovela.ScheduledTask {
			t.Helper()
			ts, err := admin.ScheduledTasks(ctx)
			if err != nil || len(ts) != 1 {
				t.Fatalf("%v %v", ts, err)
			}
			return ts[0]
		}
		if e := list(); e.Name != "job" || e.Description != "does it" || e.Schedule != "0 3 * * * (UTC)" || !e.Next.Equal(time.Date(2000, 1, 1, 3, 0, 0, 0, time.UTC)) || e.Running != nil || e.LastOutcome != "" {
			t.Errorf("%+v", e)
		}
		for range 2 { // the second changes nothing
			if err := admin.RunTask(ctx, "job"); err != nil {
				t.Fatal(err)
			}
		}
		if e := list(); e.Requested.IsZero() {
			t.Errorf("%+v", e)
		}
		time.Sleep(11 * time.Second)
		if e := list(); e.Running == nil || e.Running.Trigger != TriggerManual || !e.Requested.IsZero() || e.Next.IsZero() {
			t.Errorf("%+v", e)
		}
		if err := admin.RunTask(ctx, "job"); !errors.Is(err, dovela.ErrTaskRunning) {
			t.Errorf("while it runs: %v", err)
		}
		time.Sleep(time.Minute)
		if rs, err := admin.TaskRuns(ctx, "job", 5); err != nil || len(rs) != 1 || rs[0].Trigger != TriggerManual || rs[0].Outcome != OutcomeSuccess {
			t.Errorf("%+v %v", rs, err)
		}
		// In the same replica, at once.
		if err := a.RunTask(ctx, "job"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if runs.Load() != 2 {
			t.Errorf("%d runs", runs.Load())
		}
		time.Sleep(2 * time.Minute)

		for range 2 {
			if err := admin.PauseTask(ctx, "job", true); err != nil {
				t.Fatal(err)
			}
		}
		if e := list(); !e.Paused || !e.Next.IsZero() {
			t.Errorf("%+v", e)
		}
		time.Sleep(50 * time.Hour)
		if runs.Load() != 2 {
			t.Errorf("%d runs while paused", runs.Load())
		}
		if err := a.RunTask(ctx, "job"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Minute)
		if runs.Load() != 3 {
			t.Errorf("by hand, while paused: %d runs", runs.Load())
		}
		if err := admin.PauseTask(ctx, "job", false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if e := list(); e.Paused || e.Next.IsZero() || runs.Load() != 3 {
			t.Errorf("resumed: %+v, %d runs", e, runs.Load())
		}
		time.Sleep(24 * time.Hour)
		if runs.Load() != 4 {
			t.Errorf("%d runs after resuming", runs.Load())
		}
		for _, err := range []error{admin.RunTask(ctx, "x"), admin.PauseTask(ctx, "x", true), func() error { _, err := admin.TaskRuns(ctx, "x", 1); return err }()} {
			if !errors.Is(err, dovela.ErrTaskUnknown) {
				t.Errorf("unknown task: %v", err)
			}
		}
		a.stop()
		admin.stop()
	})
}

// A run by hand does not take the place of an occurrence that comes
// meanwhile; pausing during a failed run leaves no retry.
func TestManualRunKeepsOccurrence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		var triggers notes[string]
		r := serve(t, store, Settings{}, func(s *Scheduler) {
			s.Cron("job", "0 3 * * *", func(ctx context.Context) error {
				r, _ := FromContext(ctx)
				triggers.add(r.Trigger + " " + r.Started.Format("15:04"))
				time.Sleep(10 * time.Minute)
				if r.Trigger == TriggerSchedule {
					return errors.New("no")
				}
				return nil
			})
		})
		time.Sleep(2*time.Hour + 55*time.Minute)
		if err := r.RunTask(ctx, "job"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(12 * time.Minute)
		if err := r.PauseTask(ctx, "job", true); err != nil {
			t.Fatal(err)
		}
		time.Sleep(24 * time.Hour)
		if want := []string{"manual 02:55", "schedule 03:05"}; !slices.Equal(triggers.all(), want) {
			t.Errorf("%v", triggers.all())
		}
		if st := state(t, store, "job"); !st.RetryAt.IsZero() || !st.Paused {
			t.Errorf("%+v", st)
		}
		r.stop()
	})
}

func TestMaxRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		var running, most, total atomic.Int32
		r := serve(t, store, Settings{MaxRunning: 3}, func(s *Scheduler) {
			for i := range 10 {
				s.Cron(fmt.Sprint("job-", i), "0 3 * * *", func(context.Context) error {
					if n := running.Add(1); n > most.Load() {
						most.Store(n)
					}
					total.Add(1)
					time.Sleep(time.Minute)
					running.Add(-1)
					return nil
				})
			}
		})
		time.Sleep(3*time.Hour + 4*time.Minute + time.Second)
		if most.Load() != 3 || total.Load() != 10 {
			t.Errorf("%d at once, %d in all", most.Load(), total.Load())
		}
		r.stop()
	})
}

// A deploy changes a schedule: it starts afresh, and the replicas of both
// releases live together meanwhile.
func TestScheduleChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		var at notes[string]
		add := func(expr string) func(*Scheduler) {
			return func(s *Scheduler) {
				s.Cron("job", expr, func(context.Context) error {
					at.add(time.Now().UTC().Format("02 15:04"))
					return nil
				})
			}
		}
		old := serve(t, store, Settings{}, add("0 3 * * *"))
		time.Sleep(10 * time.Hour)
		next := serve(t, store, Settings{}, add("0 5 * * *")) // 05:00 is past: not today
		time.Sleep(time.Hour)
		old.stop()
		time.Sleep(48 * time.Hour)
		next.stop()
		if want := []string{"01 03:00", "02 05:00", "03 05:00"}; !slices.Equal(at.all(), want) {
			t.Errorf("ran at %v", at.all())
		}
		if st := state(t, store, "job"); st.Schedule != "0 5 * * * (UTC)" {
			t.Errorf("%+v", st)
		}
	})
}

// While the store is down nothing starts, the questions space out, and
// everything goes on afterwards.
func TestStoreDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		db := &flaky{Store: store}
		db.down.Store(true)
		var runs atomic.Int32
		r := serve(t, db, Settings{}, func(s *Scheduler) {
			s.Cron("job", "*/10 * * * *", func(context.Context) error { runs.Add(1); return nil })
		})
		time.Sleep(time.Hour)
		if n := db.calls.Load(); n > 70 || n < 50 {
			t.Errorf("%d calls in an hour", n)
		}
		if err := r.RunTask(ctx, "job"); !errors.Is(err, errDown) {
			t.Error(err)
		}
		if _, err := r.ScheduledTasks(ctx); !errors.Is(err, errDown) {
			t.Error(err)
		}
		db.down.Store(false)
		time.Sleep(time.Hour)
		if n := runs.Load(); n < 5 || n > 6 {
			t.Errorf("%d runs", n)
		}
		r.stop()
	})
}

// With nothing to do, one question per interval.
func TestIdleCost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &flaky{Store: NewMemoryStore()}
		r := serve(t, db, Settings{}, func(s *Scheduler) {
			s.Cron("a", "0 3 * * *", noop)
			s.Cron("b", "0 3 29 2 *", noop)
		})
		time.Sleep(time.Minute)
		before := db.calls.Load()
		time.Sleep(time.Hour)
		if n := db.calls.Load() - before; n > 361 {
			t.Errorf("%d calls in an hour", n)
		}
		r.stop()
	})
}

func TestHooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type key struct{}
		var got notes[string]
		hook := func(name string) Option {
			return WithHooks(Hooks{
				Started: func(ctx context.Context, r Run) context.Context {
					got.add("start " + name)
					return context.WithValue(ctx, key{}, name)
				},
				Finished: func(ctx context.Context, r Run) {
					got.add(fmt.Sprintf("end %s %v %s", name, ctx.Value(key{}), r.Outcome))
				},
			})
		}
		r := serve(t, NewMemoryStore(), Settings{}, func(s *Scheduler) {
			s.Cron("job", "0 3 * * *", func(ctx context.Context) error {
				got.add(fmt.Sprint("run ", ctx.Value(key{})))
				return nil
			})
		}, hook("a"), hook("b"), WithHooks(Hooks{}))
		time.Sleep(4 * time.Hour)
		r.stop()
		if want := []string{"start a", "start b", "run b", "end b b success", "end a b success"}; !slices.Equal(got.all(), want) {
			t.Errorf("%q", got.all())
		}
	})
}

func TestMistakes(t *testing.T) {
	s := New(nil, Settings{TimeZone: "Mars/Olympus"})
	s.Cron("bad-cron", "0 3 * *", noop)
	s.Cron("Upper", "0 3 * * *", noop)
	s.Cron("", "0 3 * * *", noop)
	s.Cron(strings.Repeat("a", 101), "0 3 * * *", noop)
	s.Cron("nil", "0 3 * * *", nil)
	s.Every("fast", time.Millisecond, noop)
	s.Add("none", nil, noop)
	s.Every("twice", time.Minute, noop)
	s.Every("twice", time.Minute, noop)
	s.Every("options", time.Minute, noop, Timeout(0), Retries(-1), Backoff(-1), StartWithin(0), TimeZone("Local"))
	err := s.Err()
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"needs a store", "Mars/Olympus", "SCHEDULE_TIME_ZONE", `"bad-cron"`, `"Upper"`, `task ""`, `"nil"`, `"fast"`, `"none"`, "another task with that name",
		"timeout must be", "retries cannot", "backoff cannot", "start within", "depends on the machine"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q is missing in:\n%v", want, err)
		}
	}
	if serr := s.Serve(ctx, nil); serr == nil || serr.Error() != err.Error() {
		t.Errorf("serve: %v", serr)
	}
}

func TestAddWhileRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := serve(t, NewMemoryStore(), Settings{}, func(*Scheduler) {})
		synctest.Wait()
		r.Every("late", time.Minute, noop)
		if err := r.Err(); err == nil || !strings.Contains(err.Error(), "running") {
			t.Error(err)
		}
		if err := r.Serve(ctx, nil); err == nil {
			t.Error("served twice")
		}
		r.stop()
	})
}

// A task's own time zone, and its times in it.
func TestTimeZones(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		var at notes[string]
		r := serve(t, store, Settings{TimeZone: "America/Argentina/Buenos_Aires"}, func(s *Scheduler) {
			s.Cron("home", "0 3 * * *", func(context.Context) error { at.add("home" + time.Now().UTC().Format(" 15:04")); return nil })
			s.Cron("away", "0 3 * * *", func(context.Context) error { at.add("away" + time.Now().UTC().Format(" 15:04")); return nil }, TimeZone("Asia/Tokyo"))
		})
		time.Sleep(20 * time.Hour)
		if want := []string{"home 06:00", "away 18:00"}; !slices.Equal(at.all(), want) {
			t.Errorf("%v", at.all())
		}
		ts, err := r.ScheduledTasks(ctx)
		if err != nil || ts[0].Next.Format("15:04 MST") != "03:00 -03" || ts[1].LastStarted.Format("15:04 MST") != "03:00 JST" {
			t.Errorf("%+v %v", ts, err)
		}
		r.stop()
	})
}

// The state deleted by hand: the task starts afresh, and runs nothing at once.
func TestStateDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		r := serve(t, store, Settings{}, func(s *Scheduler) { s.Cron("job", "0 3 * * *", noop) })
		time.Sleep(30 * time.Hour)
		store.mu.Lock()
		delete(store.states, "job")
		store.mu.Unlock()
		time.Sleep(time.Hour)
		rs, _ := store.Runs(ctx, "job", 10)
		if len(rs) != 2 {
			t.Errorf("%+v", rs)
		}
		time.Sleep(24 * time.Hour)
		if rs, _ = store.Runs(ctx, "job", 10); len(rs) != 3 || rs[0].Number != 3 {
			t.Errorf("%+v", rs)
		}
		r.stop()
	})
}

func TestMemoryStore(t *testing.T) {
	m := NewMemoryStore()
	for n := range int64(10) {
		for range 2 {
			if err := m.Record(ctx, Run{Task: "a", Number: n + 1}, 3); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = m.Record(ctx, Run{Task: "a", Number: 9, Error: "again"}, 3)
	rs, _ := m.Runs(ctx, "a", 2)
	if all, _ := m.Runs(ctx, "a", 99); len(all) != 3 || len(rs) != 2 || rs[0].Number != 10 || rs[1].Number != 9 || rs[1].Error != "" {
		t.Errorf("%+v", rs)
	}
	if rs, _ := m.Runs(ctx, "a", -1); len(rs) != 0 {
		t.Errorf("%+v", rs)
	}
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if ok, _ := m.Save(ctx, State{Task: "a"}); ok {
				won.Add(1)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 || state(t, m, "a").Version != 1 {
		t.Errorf("%d saved", won.Load())
	}
}

func TestWait(t *testing.T) {
	for _, c := range []struct {
		first time.Duration
		want  []time.Duration
	}{
		{30 * time.Second, []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}},
		{time.Hour, []time.Duration{time.Hour, time.Hour}},
		{0, []time.Duration{0, 0}},
	} {
		for i, want := range c.want {
			if got := (&task{backoff: c.first}).wait(i + 1); got != want {
				t.Errorf("%s, attempt %d: %s, want %s", c.first, i+1, got, want)
			}
		}
	}
}
