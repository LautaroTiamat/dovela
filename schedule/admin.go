package schedule

import (
	"context"
	"errors"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// ScheduledTasks implements dovela.TaskAdmin.
func (s *Scheduler) ScheduledTasks(ctx context.Context) ([]dovela.ScheduledTask, error) {
	states, err := s.states(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	tasks := s.tasks[:len(s.tasks):len(s.tasks)]
	s.mu.Unlock()
	now := clock()
	out := make([]dovela.ScheduledTask, len(tasks))
	for i, t := range tasks {
		st, ok := states[t.name]
		if !ok {
			st.Cursor = now // no replica has run it yet
		}
		e := dovela.ScheduledTask{
			Name: t.name, Description: t.description, Schedule: t.text, Paused: st.Paused, Requested: st.Requested, RetryAt: st.RetryAt,
			LastOutcome: st.LastOutcome, LastError: st.LastError, LastStarted: st.LastStarted, LastFinished: st.LastFinished, LastSuccess: st.LastSuccess,
			Next: t.next(st),
		}
		if st.RunID != "" {
			r := st.current()
			t.local(&r)
			e.Running = &r
			if st.Trigger == TriggerSchedule && st.Cursor.Before(now) {
				st.Cursor = now // what comes during the run is skipped
				e.Next = t.next(st)
			}
		}
		t.in(&e.Next, &e.Requested, &e.RetryAt, &e.LastStarted, &e.LastFinished, &e.LastSuccess)
		out[i] = e
	}
	return out, nil
}

// in puts times in the time zone of the task, the one people think of it in.
func (t *task) in(times ...*time.Time) {
	for _, at := range times {
		if !at.IsZero() {
			*at = at.In(t.loc)
		}
	}
}

func (t *task) local(r *Run) { t.in(&r.Due, &r.Started, &r.Finished, &r.RetryAt) }

// TaskRuns implements dovela.TaskAdmin.
func (s *Scheduler) TaskRuns(ctx context.Context, name string, count int) ([]dovela.TaskRun, error) {
	t := s.lookup(name)
	if t == nil {
		return nil, dovela.ErrTaskUnknown
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	rs, err := s.store.Runs(ctx, name, count)
	for i := range rs {
		t.local(&rs[i])
	}
	return rs, err
}

// RunTask implements dovela.TaskAdmin: the task runs as soon as a replica takes
// it: this one at once if it can, or any within Settings.Interval. Called in a
// unit of work, the request belongs to it. Asking again before it starts
// changes nothing.
func (s *Scheduler) RunTask(ctx context.Context, name string) error {
	return s.update(ctx, name, func(st *State, now time.Time) (bool, error) {
		if st.RunID != "" {
			return false, dovela.ErrTaskRunning
		}
		asked := !st.Requested.IsZero()
		if !asked {
			st.Requested = now
		}
		return !asked, nil
	})
}

// PauseTask implements dovela.TaskAdmin. The task stays paused through
// restarts and deploys, until somebody resumes it.
func (s *Scheduler) PauseTask(ctx context.Context, name string, paused bool) error {
	return s.update(ctx, name, func(st *State, now time.Time) (bool, error) {
		if st.Paused == paused {
			return false, nil
		}
		st.Paused = paused
		if paused && st.Trigger == TriggerSchedule {
			st.RetryAt = time.Time{}
		}
		if !paused && st.Cursor.Before(now) {
			st.Cursor = now
		}
		return true, nil
	})
}

func (s *Scheduler) lookup(name string) *task {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.find(name)
}

// update changes the state of a task, again if somebody else did meanwhile.
func (s *Scheduler) update(ctx context.Context, name string, change func(st *State, now time.Time) (bool, error)) error {
	t := s.lookup(name)
	if t == nil {
		return dovela.ErrTaskUnknown
	}
	if ctx.Value(inTxKey{}) == name {
		// Its end, saved in the same transaction, would find another state.
		return errors.New("schedule: a task with InTransaction cannot change its own state with the context of its run")
	}
	for range 10 {
		states, err := s.states(ctx)
		if err != nil {
			return err
		}
		now := clock()
		st, ok := states[name]
		if !ok {
			if st, err = s.first(ctx, t, now); err != nil {
				return err
			}
		}
		changed, err := change(&st, now)
		if err != nil || !changed {
			return err
		}
		if ok, err = s.save(ctx, &st); err != nil {
			return err
		}
		if ok {
			s.poke()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(conflictPause):
		}
	}
	return errors.New("schedule: the state of the task keeps changing; try again")
}
