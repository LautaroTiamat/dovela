package schedule

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// bank is a TxStore with a table of its own: the number of times each
// occurrence took effect. A transaction sees nothing until it commits.
type bank struct {
	*flaky
	mu      sync.Mutex
	effects map[string]int
	// lost: the next commit is done, and fails.
	lost atomic.Bool
	// before runs before each commit.
	before func()
}

type bankTx struct{}

type change struct {
	states  []State
	effects []string
}

func newBank(s Store) *bank { return &bank{flaky: &flaky{Store: s}, effects: map[string]int{}} }

func (b *bank) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	c := &change{}
	if err := fn(context.WithValue(ctx, bankTx{}, c)); err != nil {
		return err
	}
	if b.before != nil {
		b.before()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, st := range c.states {
		if ok, err := b.flaky.Save(ctx, st); !ok || err != nil {
			return errors.Join(err, errors.New("the commit failed"))
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range c.effects {
		b.effects[e]++
	}
	if b.lost.CompareAndSwap(true, false) {
		return errors.New("the answer of the commit was lost")
	}
	return nil
}

// Save within a transaction compares the version at once and changes it at
// the commit, as a database that locks the row.
func (b *bank) Save(ctx context.Context, s State) (bool, error) {
	c, ok := ctx.Value(bankTx{}).(*change)
	if !ok {
		return b.flaky.Save(ctx, s)
	}
	states, err := b.States(ctx)
	if err != nil {
		return false, err
	}
	for _, st := range states {
		if st.Task == s.Task && st.Version == s.Version {
			c.states = append(c.states, s)
			return true, nil
		}
	}
	return false, nil
}

// pay is a task whose only effect belongs to the transaction.
func (b *bank) pay(ctx context.Context) error {
	r, _ := FromContext(ctx)
	c := ctx.Value(bankTx{}).(*change)
	c.effects = append(c.effects, r.Key())
	return nil
}

func (b *bank) once(t *testing.T, occurrences int) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.effects) != occurrences {
		t.Errorf("%d occurrences took effect, want %d: %v", len(b.effects), occurrences, b.effects)
	}
	for k, n := range b.effects {
		if n != 1 {
			t.Errorf("%s took effect %d times", k, n)
		}
	}
}

// Whatever happens, each occurrence takes effect once.
func TestInTransaction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		b := newBank(store)
		type stepFunc func(ctx context.Context, attempt int) error
		var step atomic.Pointer[stepFunc]
		next := func(f stepFunc) { step.Store(&f) }
		r := serve(t, b, Settings{}, func(s *Scheduler) {
			s.Cron("pay", "0 * * * *", func(ctx context.Context) error {
				if err := b.pay(ctx); err != nil {
					return err
				}
				run, _ := FromContext(ctx)
				if f := step.Load(); f != nil {
					return (*f)(ctx, run.Attempt)
				}
				return nil
			}, InTransaction(), Timeout(10*time.Minute))
		})
		hour := func(want string) {
			t.Helper()
			time.Sleep(time.Hour)
			if got := outcomes(t, store, "pay"); got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
		}
		time.Sleep(30 * time.Minute)
		hour("success/1")

		next(func(_ context.Context, attempt int) error {
			if attempt == 1 {
				return errors.New("no")
			}
			return nil
		})
		hour("success/1 failed/1 success/2")

		// It takes longer than the lease, which is renewed meanwhile, and
		// somebody pauses it in the last moment.
		next(func(tctx context.Context, _ int) error {
			time.Sleep(5 * time.Minute)
			if r.PauseTask(tctx, "pay", true) == nil || r.RunTask(tctx, "pay") == nil {
				t.Error("a task in a transaction changed its own state")
			}
			return r.PauseTask(ctx, "pay", true)
		})
		hour("success/1 failed/1 success/2 success/1")
		if err := r.PauseTask(ctx, "pay", false); err != nil {
			t.Fatal(err)
		}
		if st := state(t, store, "pay"); st.Paused || st.RunID != "" {
			t.Errorf("%+v", st)
		}

		// The commit is done, and its answer lost: nothing is repeated.
		next(func(context.Context, int) error { b.lost.Store(true); return nil })
		hour("success/1 failed/1 success/2 success/1 success/1")
		b.once(t, 4)

		// It returns nil after its time, and its transaction is over.
		next(func(ctx context.Context, attempt int) error {
			if attempt == 1 {
				<-ctx.Done()
			}
			return nil
		})
		hour("success/1 failed/1 success/2 success/1 success/1 timeout/1 success/2")

		// A panic.
		next(func(_ context.Context, attempt int) error {
			if attempt == 1 {
				panic("no")
			}
			return nil
		})
		hour("success/1 failed/1 success/2 success/1 success/1 timeout/1 success/2 failed/1 success/2")
		b.once(t, 6)
		r.stop()
	})
}

// A replica that was given up for dead, and whose task goes on, cannot commit
// what another one did again.
func TestInTransactionTakenOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		ba := newBank(store)
		bb := &bank{flaky: &flaky{Store: store}, effects: ba.effects}
		ba.before = func() {
			ba.down.Store(false) // just in time to try
		}
		a := serve(t, ba, Settings{}, func(s *Scheduler) {
			s.Cron("pay", "0 3 * * *", func(ctx context.Context) error {
				time.Sleep(5 * time.Minute) // deaf
				return ba.pay(ctx)
			}, InTransaction())
		})
		time.Sleep(3*time.Hour + time.Minute)
		b := serve(t, bb, Settings{}, func(s *Scheduler) { s.Cron("pay", "0 3 * * *", bb.pay, InTransaction()) })
		time.Sleep(10 * time.Second)
		ba.down.Store(true)
		time.Sleep(20 * time.Minute)
		ba.down.Store(false)
		if got := outcomes(t, store, "pay"); got != "lost/1 success/2" {
			t.Errorf("got %s", got)
		}
		ba.once(t, 1)
		time.Sleep(time.Hour)
		a.stop()
		b.stop()
	})
}

// The state changes hands while the task saves its end.
func TestInTransactionLosesTheRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewMemoryStore()
		b := newBank(store)
		r := serve(t, b, Settings{}, func(s *Scheduler) {
			s.Cron("pay", "0 3 * * *", func(ctx context.Context) error {
				st := state(t, store, "pay")
				st.RunID, st.Replica = "another", "another"
				if ok, err := store.Save(ctx, st); !ok || err != nil {
					t.Errorf("%v %v", ok, err)
				}
				return b.pay(ctx)
			}, InTransaction())
		})
		time.Sleep(3*time.Hour + 30*time.Second)
		b.once(t, 0)
		if st := state(t, store, "pay"); st.RunID != "another" {
			t.Errorf("%+v", st)
		}
		r.stop()
	})
}

func TestInTransactionNeedsATxStore(t *testing.T) {
	s := New(&flaky{Store: NewMemoryStore()}, Settings{}, quiet())
	s.Every("a", time.Minute, noop, InTransaction())
	if s.Err() == nil {
		t.Error("accepted")
	}
	s = New(NewMemoryStore(), Settings{}, quiet())
	s.Every("a", time.Minute, noop, InTransaction())
	if err := s.Err(); err != nil {
		t.Error(err)
	}
}
