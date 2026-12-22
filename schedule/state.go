package schedule

import (
	"crypto/rand"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LautaroTiamat/dovela/internal/reason"
)

// This file decides: given the state of a task and the time, what comes next.
// Nothing in it waits, or reaches the store.

// clock is the time, to the precision that every store keeps.
func clock() time.Time { return time.UnixMilli(time.Now().UnixMilli()).UTC() }

// decision is what to do with a task now.
type decision struct {
	// state is the new state, to be saved if changed.
	state   State
	changed bool
	// run: the new state starts a run.
	run bool
	// records are the runs that ended without running here: lost, skipped.
	records []Run
	// wake is when something is due next; zero if nothing is.
	wake time.Time
}

// decide says what to do with a task. lost tells that the run in progress,
// if there is one, has no replica anymore.
func (t *task) decide(st State, now time.Time, lost bool, replica string) decision {
	d := decision{state: st}
	n := &d.state
	if n.RunID != "" {
		if !lost {
			return d // whoever runs it decides when it ends
		}
		d.records = append(d.records, n.end(t, now, OutcomeLost, reason.Lost))
		d.changed = true
	}
	next := t.next(*n)
	switch {
	case !n.Requested.IsZero():
		n.begin(TriggerManual, n.Requested, 1, now, replica)
		d.run = true
	case !next.IsZero() && !next.After(now):
		// Whatever is left to retry gives way to the new occurrence.
		n.Cursor, n.RetryAt = latest(t.sched, next, now), time.Time{}
		if t.late(n.Cursor, now) {
			n.Count++
			d.records = append(d.records, Run{Task: t.name, Number: n.Count, ID: rand.Text(), Trigger: TriggerSchedule, Due: n.Cursor,
				Replica: replica, Started: now, Finished: now, Outcome: OutcomeSkipped, Error: "it could not start in time"})
			d.changed = true
			break
		}
		n.begin(TriggerSchedule, n.Cursor, 1, now, replica)
		d.run = true
	case !n.RetryAt.IsZero() && !n.RetryAt.After(now):
		if n.Trigger == TriggerSchedule && t.late(n.Due, now) {
			n.RetryAt, d.changed = time.Time{}, true
			break
		}
		n.begin(n.Trigger, n.Due, n.Attempt+1, now, replica)
		d.run = true
	}
	if d.run {
		d.changed = true
		return d
	}
	d.wake = t.next(*n)
	if !n.RetryAt.IsZero() && (d.wake.IsZero() || n.RetryAt.Before(d.wake)) {
		d.wake = n.RetryAt
	}
	return d
}

// next is the next occurrence of the task; zero while it is paused, or when
// there is none.
func (t *task) next(st State) time.Time {
	if st.Paused {
		return time.Time{}
	}
	return following(t.sched, st.Cursor)
}

// late reports whether an occurrence is too old to start now.
func (t *task) late(due, now time.Time) bool {
	return t.startWithin > 0 && now.Sub(due) > t.startWithin
}

// begin starts a run.
func (n *State) begin(trigger string, due time.Time, attempt int, now time.Time, replica string) {
	n.Count++
	n.RunID, n.Replica, n.Trigger, n.Due, n.Attempt, n.Started = rand.Text(), replica, trigger, due, attempt, now
	n.Requested, n.RetryAt = time.Time{}, time.Time{}
}

// current is the run in progress.
func (n *State) current() Run {
	return Run{Task: n.Task, Number: n.Count, ID: n.RunID, Trigger: n.Trigger, Due: n.Due, Attempt: n.Attempt, Replica: n.Replica, Started: n.Started}
}

// end ends the run in progress, says whether it is repeated, and returns it.
func (n *State) end(t *task, now time.Time, outcome, why string) Run {
	r := n.current()
	r.Finished, r.Outcome, r.Error = now, outcome, why
	cut := outcome == OutcomeInterrupted || outcome == OutcomeLost
	scheduled := n.Trigger == TriggerSchedule
	if outcome != OutcomeSuccess && n.Attempt <= t.retries && !(scheduled && n.Paused) {
		at := now
		if !cut {
			at = now.Add(t.wait(n.Attempt))
		}
		if !scheduled || !t.late(n.Due, at) {
			r.RetryAt = at
		}
	}
	if next := t.next(*n); scheduled && !cut && !next.IsZero() && !next.After(now) {
		n.Cursor = latest(t.sched, next, now) // skipped: they came during the run
	}
	n.RunID, n.RetryAt = "", r.RetryAt
	n.LastOutcome, n.LastError, n.LastStarted, n.LastFinished = outcome, why, n.Started, now
	if outcome == OutcomeSuccess {
		n.LastSuccess = now
	}
	return r
}

// maxWait bounds the wait between retries, unless Backoff is longer.
const maxWait = 15 * time.Minute

// wait is the pause after the attempt that failed.
func (t *task) wait(attempt int) time.Duration {
	d := t.backoff
	for range attempt - 1 {
		if d >= maxWait {
			break
		}
		d = min(2*d, maxWait)
	}
	return d
}

// maxReason bounds the error recorded with a run.
const maxReason = 500

// clip is s in text that every database stores (PostgreSQL refuses invalid
// UTF-8 and the NUL byte), of n bytes at most.
func clip(s string, n int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
