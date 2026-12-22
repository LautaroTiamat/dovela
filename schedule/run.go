package schedule

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/internal/reason"
)

// The causes that end the context of a run.
var (
	errTimeout  = errors.New("schedule: the task took longer than its timeout")
	errShutdown = errors.New("schedule: the server is stopping")
	errLease    = errors.New("schedule: the run could not renew its lease in time, and another replica may repeat it")
	errEnded    = errors.New("schedule: the run ended")
)

const (
	// storeTimeout bounds each call to the store.
	storeTimeout = 10 * time.Second
	// maxPause bounds the wait between attempts to read the state while the
	// store fails.
	maxPause = time.Minute
	// conflictPause is the wait after another replica got ahead.
	conflictPause = 20 * time.Millisecond
	// deafAfter is when to tell that a task ignores its context.
	deafAfter = 30 * time.Second
)

// Name implements dovela.Transport.
func (s *Scheduler) Name() string { return "schedule" }

// Serve runs the tasks until Shutdown. It fails at once if Err does. While the
// store is down nothing starts, and Serve keeps trying.
func (s *Scheduler) Serve(ctx context.Context, srv *dovela.Server) error {
	if err := s.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.closed || s.started {
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return nil
		}
		return errors.New("schedule: the scheduler is already running")
	}
	s.started = true
	base := ctx
	if srv != nil {
		base = srv.Context(ctx) // the circuit breakers of the requests
	}
	var runs context.Context
	ctx, s.cancel = context.WithCancel(ctx)
	runs, s.abort = context.WithCancelCause(base)
	s.done = make(chan struct{})
	s.mu.Unlock()
	defer close(s.done)
	defer s.abort(errEnded)

	if s.s.Disabled {
		s.log.InfoContext(ctx, "schedule: this replica runs no tasks (SCHEDULE_DISABLED)")
		<-ctx.Done()
		return nil
	}
	fails := 0
	for {
		pause, err := s.pass(ctx, runs)
		if ctx.Err() != nil {
			break
		}
		wake := s.wake
		if err != nil {
			fails++
			pause = min(time.Second<<min(fails-1, 10), maxPause)
			wake = nil // what is down does not come back sooner for it
			s.log.WarnContext(ctx, "schedule: reading or saving the state of the tasks failed; retrying", "error", err, "retry_in", pause)
		} else {
			fails = 0
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
		case <-t.C:
		case <-wake:
		}
		t.Stop()
	}
	s.wg.Wait()
	return nil
}

// Shutdown stops starting tasks and waits for the ones running. Shortly before
// the deadline of ctx it ends their contexts: a run that returns then is
// recorded as interrupted, and another replica repeats it at once (unless the task has
// Retries(0)). If ctx ends before they return, so does Shutdown, with its
// error, and another replica repeats them after Settings.Lease.
func (s *Scheduler) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	cancel, abort, done := s.cancel, s.abort, s.done
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	var late <-chan time.Time
	if at, ok := ctx.Deadline(); ok {
		// Time for the tasks to return, and for the store to know.
		left := time.Until(at)
		t := time.NewTimer(left - min(left/3, 5*time.Second))
		defer t.Stop()
		late = t.C
	}
	for {
		select {
		case <-done:
			return nil
		case <-late:
			abort(errShutdown)
			late = nil
		case <-ctx.Done():
			abort(errShutdown)
			return ctx.Err()
		}
	}
}

// poke has the loop look at the tasks now.
func (s *Scheduler) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// observation is when this replica first saw the version of a state.
type observation struct {
	version int64
	at      time.Time
}

// abandoned reports whether the run in progress of st has no replica anymore:
// nobody has renewed it for a lease, measured with the clock of this process
// alone, so it does not matter whether the replicas' clocks agree.
func (s *Scheduler) abandoned(st State) bool {
	if st.RunID == "" {
		delete(s.observed, st.Task)
		return false
	}
	if st.Replica == s.replica {
		return true // and it is not running here: its end could not be saved
	}
	o, ok := s.observed[st.Task]
	if !ok || o.version != st.Version {
		s.observed[st.Task] = observation{st.Version, time.Now()}
		return false
	}
	return time.Since(o.at) >= s.s.Lease
}

// pass starts what is due, and returns how long to wait until the next one.
func (s *Scheduler) pass(ctx, runs context.Context) (time.Duration, error) {
	asOf := time.Now()
	states, err := s.states(ctx)
	if err != nil {
		return 0, err
	}
	now := clock()
	pause := s.s.Interval
	soon := func(at time.Time) { pause = max(min(pause, at.Sub(now)), 0) }
	type start struct {
		t *task
		d decision
	}
	var starts []start
	var errs []error
	for _, t := range s.tasks { // nobody adds tasks after Serve
		if s.isRunning(t.name) {
			continue // its end wakes the loop
		}
		st := states[t.name]
		if !t.registered || st.Version == 0 { // new here, or somebody deleted its row
			ok, err := s.register(ctx, t, &st, now)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !ok {
				soon(now.Add(conflictPause))
				continue
			}
		}
		d := t.decide(st, now, s.abandoned(st), s.replica)
		switch {
		case d.run:
			starts = append(starts, start{t, d})
			continue
		case d.changed:
			ok, err := s.save(ctx, &d.state)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !ok {
				soon(now.Add(conflictPause))
				continue
			}
			s.record(ctx, t, d.records)
		}
		if !d.wake.IsZero() {
			soon(d.wake)
		}
	}
	// When there is no room for all, the ones that have waited longest.
	slices.SortStableFunc(starts, func(a, b start) int { return cmp.Compare(a.d.state.Due.UnixMilli(), b.d.state.Due.UnixMilli()) })
	for _, st := range starts {
		if ctx.Err() != nil || !s.reserve(st.t.name) {
			break // the end of a run wakes the loop
		}
		ok, err := s.save(ctx, &st.d.state)
		if err != nil || !ok {
			s.release(st.t.name)
			if err != nil {
				errs = append(errs, err)
			} else {
				soon(now.Add(conflictPause))
			}
			continue
		}
		s.record(ctx, st.t, st.d.records)
		s.wg.Go(func() { s.execute(runs, st.t, st.d.state, asOf) })
	}
	return pause, errors.Join(errs...)
}

// register stores a task this process runs for the first time: a new one, or
// one whose schedule changed, which starts afresh from now.
func (s *Scheduler) register(ctx context.Context, t *task, st *State, now time.Time) (bool, error) {
	if st.Version == 0 || st.Schedule != t.text {
		if st.Version == 0 {
			var err error
			if *st, err = s.first(ctx, t, now); err != nil {
				return false, err
			}
		} else {
			s.log.InfoContext(ctx, "schedule: the schedule of a task changed", "task", t.name, "from", st.Schedule, "to", t.text)
			st.Schedule = t.text
			if st.Cursor.Before(now) {
				st.Cursor = now
			}
		}
		if ok, err := s.save(ctx, st); err != nil || !ok {
			return false, err
		}
	}
	t.registered = true
	return true, nil
}

// first is the state of a task that has none. Its runs are still numbered
// after those of the history, if somebody deleted the state alone.
func (s *Scheduler) first(ctx context.Context, t *task, now time.Time) (State, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	st := State{Task: t.name, Schedule: t.text, Cursor: now}
	last, err := s.store.Runs(ctx, t.name, 1)
	if len(last) > 0 {
		st.Count = last[0].Number
	}
	return st, err
}

func (s *Scheduler) isRunning(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[name]
}

// reserve takes one of the places for running tasks.
func (s *Scheduler) reserve(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.running) >= s.s.MaxRunning {
		return false
	}
	s.running[name] = true
	return true
}

func (s *Scheduler) release(name string) {
	s.mu.Lock()
	delete(s.running, name)
	s.mu.Unlock()
}

func (s *Scheduler) states(ctx context.Context) (map[string]State, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	sts, err := s.store.States(ctx)
	if err != nil {
		return nil, err
	}
	m := make(map[string]State, len(sts))
	for _, st := range sts {
		m[st.Task] = st
	}
	return m, nil
}

// save stores st if nobody has changed it, and then updates its version.
func (s *Scheduler) save(ctx context.Context, st *State) (bool, error) {
	// Not cut short by Shutdown: a run that was saved but not started would
	// wait for a lease.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	ok, err := s.store.Save(ctx, *st)
	if ok {
		st.Version++
	}
	return ok, err
}

// record keeps and reports runs that did not run here: lost or skipped.
func (s *Scheduler) record(ctx context.Context, t *task, rs []Run) {
	for _, r := range rs {
		s.finished(ctx, t, r)
	}
}

// finished keeps a run that ended in the history, logs it and calls the
// hooks.
func (s *Scheduler) finished(ctx context.Context, t *task, r Run) {
	s.keep(ctx, r)
	attrs := []any{"task", r.Task, "run", r.Number, "run_id", r.ID, "trigger", r.Trigger, "due", r.Due, "attempt", r.Attempt, "outcome", r.Outcome, "duration", r.Finished.Sub(r.Started)}
	if r.Error != "" {
		attrs = append(attrs, "error", r.Error)
	}
	if !r.RetryAt.IsZero() {
		attrs = append(attrs, "retry_at", r.RetryAt)
	}
	level, msg := slog.LevelInfo, "schedule: a task ended"
	switch {
	case r.Outcome == OutcomeSuccess:
	case r.Outcome == OutcomeSkipped:
		level, msg = slog.LevelWarn, "schedule: a task was skipped"
	case r.Outcome == OutcomeInterrupted && !r.RetryAt.IsZero():
		msg = "schedule: a task was interrupted; it will be repeated"
	case !r.RetryAt.IsZero():
		level, msg = slog.LevelWarn, "schedule: a task failed; it will be retried"
	default:
		level, msg = slog.LevelError, "schedule: a task failed; it waits for its next occurrence"
	}
	s.log.Log(ctx, level, msg, attrs...)
	for _, h := range slices.Backward(s.hooks) {
		if h.Finished != nil {
			h.Finished(ctx, r)
		}
	}
}

// keep adds a run to the history. Losing one is not worth repeating the task.
func (s *Scheduler) keep(ctx context.Context, r Run) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := s.store.Record(ctx, r, s.s.History); err != nil {
		s.log.WarnContext(ctx, "schedule: recording a run in the history failed", "task", r.Task, "run", r.Number, "error", err)
	}
}

// execute runs a task whose run was saved in st, with a lease that holds
// since held.
func (s *Scheduler) execute(ctx context.Context, t *task, st State, held time.Time) {
	defer s.poke()
	defer s.release(t.name)
	r := st.current()
	ctx = context.WithValue(ctx, runKey{}, r)
	for _, h := range s.hooks {
		if h.Started != nil {
			ctx = h.Started(ctx, r)
		}
	}
	tctx, end := context.WithCancelCause(ctx)
	defer end(errEnded)
	tctx, stop := context.WithTimeoutCause(tctx, t.timeout, errTimeout)
	defer stop()

	// The task has to be over when another replica may think it was lost: a
	// lease after the last time it was renewed. It is told some time before.
	lease := s.s.Lease
	expire := time.AfterFunc(time.Until(held.Add(lease*3/4)), func() { end(errLease) })
	defer expire.Stop()
	// Not a divisor of the rest, or a renewal would race with the end.
	renew := time.NewTicker(lease / 5)
	defer renew.Stop()

	result := make(chan error, 1)
	var tx *txRun // of a task with InTransaction
	var asks <-chan struct{}
	if t.inTx {
		tx = &txRun{s: s, t: t, ask: make(chan struct{}), answer: make(chan answer)}
		asks = tx.ask
	}
	go s.call(tctx, t, tx, result)
	ours, over, asked := true, tctx.Done(), false
	var deaf <-chan time.Time
	var err error
	for running := true; running; {
		select {
		case err = <-result:
			running = false
		case <-asks:
			// The task did its work, and saves its end in the transaction: the
			// state has to stay as it is. The lease is enough for it.
			var a answer
			if asked { // somebody changed the state meanwhile
				if ours, a.err = s.reload(ctx, &st); a.err != nil {
					ours = true // nobody knows
				} else if !ours {
					a.err = errLease
				}
			}
			asked, a.state = true, st
			renew.Stop()
			select {
			case tx.answer <- a:
			case <-tctx.Done():
			}
		case <-over:
			over, deaf = nil, time.After(deafAfter)
		case <-deaf:
			s.log.ErrorContext(ctx, "schedule: a task goes on although its context ended; it holds its place until it returns", "task", t.name, "run", r.Number, "cause", context.Cause(tctx))
		case <-renew.C:
			if !ours {
				continue
			}
			at := time.Now()
			var rerr error
			if ours, rerr = s.renew(ctx, &st, lease/5); rerr != nil {
				s.log.WarnContext(ctx, "schedule: renewing the lease of a task failed", "task", t.name, "run", r.Number, "error", rerr)
			} else if ours {
				expire.Reset(time.Until(at.Add(lease * 3 / 4)))
			} else {
				end(errLease)
			}
		}
	}

	outcome, why := OutcomeSuccess, ""
	if err != nil {
		outcome, why = OutcomeFailed, clip(err.Error(), maxReason)
		switch context.Cause(tctx) {
		case errTimeout:
			outcome, why = OutcomeTimeout, clip(reason.Because(reason.Timeout(t.timeout), err), maxReason)
		case errShutdown:
			outcome, why = OutcomeInterrupted, clip(reason.Because(reason.Stopped, err), maxReason)
		case errLease:
			outcome, why = OutcomeInterrupted, clip(reason.Because(reason.Unanswered, err), maxReason)
		}
	}
	ended := clock()
	var serr error
	switch {
	case tx != nil && err == nil:
		r = tx.run // saved
	case ours:
		if tx != nil && !tx.run.Finished.IsZero() {
			ended = tx.run.Finished // the commit failed: nobody knows whether it was done
		}
		r, ours, serr = s.settle(ctx, t, st, ended, outcome, why)
	}
	if !ours {
		r.Finished, r.Outcome, r.Error = ended, OutcomeLost, reason.Replaced
		if serr != nil {
			s.log.ErrorContext(ctx, "schedule: the end of a task could not be saved; it may be repeated", "task", t.name, "run", r.Number, "outcome", outcome, "error", serr)
			r.Error = "its end could not be saved"
		}
	}
	s.finished(ctx, t, r)
}

// txRun is a run of a task with InTransaction.
type txRun struct {
	s      *Scheduler
	t      *task
	ask    chan struct{} // for the state, to save the end
	answer chan answer
	// run is how it ended, once it tries to save it.
	run Run
}

// inTxKey holds the name of the task with InTransaction that a context runs.
type inTxKey struct{}

type answer struct {
	state State
	err   error
}

// do runs the task and saves its end, in one transaction. The save fails if
// another replica took the run over, and everything is rolled back with it.
func (x *txRun) do(ctx context.Context) error {
	return x.s.store.(TxStore).WithinTx(context.WithValue(ctx, inTxKey{}, x.t.name), func(ctx context.Context) error {
		if err := x.t.run(ctx); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return context.Cause(ctx) // and the transaction with it
		}
		now := clock()
		for try := 1; ; try++ {
			var a answer
			select {
			case x.ask <- struct{}{}:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
			select {
			case a = <-x.answer:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
			if a.err != nil {
				return a.err
			}
			n := a.state
			x.run = n.end(x.t, now, OutcomeSuccess, "")
			if ok, err := x.s.store.Save(ctx, n); ok || err != nil {
				return err
			}
			x.run = Run{}
			if try == 10 {
				return errors.New("schedule: the state of the task keeps changing")
			}
			time.Sleep(conflictPause)
		}
	})
}

// call runs a task and sends how it ended. A panic is an error like any other.
func (s *Scheduler) call(ctx context.Context, t *task, tx *txRun, result chan<- error) {
	err := errors.New(reason.Exited) // unless it returns or panics
	defer func() {
		if v := recover(); v != nil {
			s.log.ErrorContext(ctx, "schedule: a task panicked", "task", t.name, "panic", v, "stack", string(debug.Stack()))
			err = fmt.Errorf("panic: %v", v)
		}
		result <- err
	}()
	if tx != nil {
		err = tx.do(ctx)
		return
	}
	err = t.run(ctx)
}

// renew extends the lease of the run of st, and reports whether it is still
// ours. With an error nobody knows.
func (s *Scheduler) renew(ctx context.Context, st *State, limit time.Duration) (bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	for {
		ok, err := s.save(ctx, st)
		if err != nil {
			return true, err
		}
		if ok {
			return true, nil
		}
		if ours, err := s.reload(ctx, st); err != nil || !ours {
			return err != nil, err
		}
	}
}

// reload reads st again after somebody else changed it (to pause the task, or
// to repeat its run), and reports whether the run is still the same.
func (s *Scheduler) reload(ctx context.Context, st *State) (bool, error) {
	states, err := s.states(ctx)
	if err != nil {
		return false, err
	}
	run := st.RunID
	*st = states[st.Task]
	return st.RunID == run, nil
}

// settle saves the end of a run. It insists while the lease lasts: a run
// whose end is not saved is repeated.
func (s *Scheduler) settle(ctx context.Context, t *task, st State, now time.Time, outcome, why string) (Run, bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.s.Lease/2)
	defer cancel()
	for pause := 50 * time.Millisecond; ; pause = min(2*pause, 2*time.Second) {
		n := st
		r := n.end(t, now, outcome, why)
		ok, err := s.save(ctx, &n)
		if ok {
			return r, true, nil
		}
		if err == nil {
			var ours bool
			if ours, err = s.reload(ctx, &st); err == nil {
				if ours {
					continue
				}
				// The save may have been done, and its answer lost: this one, or
				// the commit of a task with InTransaction.
				done := st.RunID == "" && st.Count == r.Number && st.LastFinished.Equal(now)
				if done {
					r.Outcome, r.Error, r.RetryAt = st.LastOutcome, st.LastError, st.RetryAt
				}
				return r, done, nil
			}
		}
		select {
		case <-ctx.Done():
			return st.current(), false, err
		case <-time.After(pause):
		}
	}
}
