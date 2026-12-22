package schedule

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// Why a run started (Run.Trigger).
const (
	// TriggerSchedule: its schedule.
	TriggerSchedule = "schedule"
	// TriggerManual: somebody asked for it (Scheduler.RunTask).
	TriggerManual = "manual"
)

// How a run ended (Run.Outcome).
const (
	OutcomeSuccess = "success"
	// OutcomeFailed: the task returned an error, or panicked.
	OutcomeFailed = "failed"
	// OutcomeTimeout: it took longer than its Timeout.
	OutcomeTimeout = "timeout"
	// OutcomeInterrupted: the server stopped before it ended.
	OutcomeInterrupted = "interrupted"
	// OutcomeLost: its replica died, or lost the database for longer than
	// Settings.Lease, so nobody knows how far it got.
	OutcomeLost = "lost"
	// OutcomeSkipped: it did not start within StartWithin.
	OutcomeSkipped = "skipped"
)

// Run is one run of a task.
type Run = dovela.TaskRun

// State is what the replicas share about a task. The scheduler decides
// everything; a store only keeps it. Zero times mean none.
type State struct {
	Task string
	// Version changes with every Save: see Store.Save.
	Version int64
	// Schedule is the text of the schedule that Cursor belongs to.
	Schedule string
	// Cursor is the last occurrence taken care of: the next one follows it.
	Cursor time.Time
	// Count is how many runs the task has had, the Number of the last one.
	Count int64
	// Paused: its schedule is stopped.
	Paused bool
	// Requested is when somebody asked for a run that has not started.
	Requested time.Time

	// RunID is the run in progress, empty when there is none. The fields
	// below it describe that run, or the last one.
	RunID   string
	Replica string
	Trigger string
	Due     time.Time
	Attempt int
	Started time.Time
	// RetryAt is when the last run, which failed, is tried again.
	RetryAt time.Time

	// The last run that ended.
	LastOutcome  string
	LastError    string
	LastStarted  time.Time
	LastFinished time.Time
	LastSuccess  time.Time
}

// Store keeps the state of the tasks and their last runs, shared by the
// replicas. contrib/sqldovela/tasks and contrib/gormdovela/tasks keep them in
// the application's database. It keeps times to the millisecond at least.
//
// It never gets a new method: new capabilities come as separate interfaces.
type Store interface {
	// States returns the state of every task stored.
	States(ctx context.Context) ([]State, error)
	// Save stores s with the version s.Version+1, if the version stored is
	// s.Version (0: the task is not stored), and reports whether it did. It
	// does that in one step, so of several replicas saving at once only one
	// succeeds.
	Save(ctx context.Context, s State) (bool, error)
	// Record stores a run that ended, unless its task has one with that
	// number, and deletes all but the last keep numbers of the task.
	Record(ctx context.Context, r Run, keep int) error
	// Runs returns up to limit of the last runs of a task, newest first.
	Runs(ctx context.Context, task string, limit int) ([]Run, error)
}

// TxStore is a Store in the application's own database, for the tasks with
// InTransaction. contrib/sqldovela/tasks and contrib/gormdovela/tasks
// implement it.
//
// It never gets a new method: new capabilities come as separate interfaces.
type TxStore interface {
	// WithinTx runs fn in a transaction, which commits if fn returns nil and
	// is rolled back otherwise. Save joins it when it gets the context of fn,
	// as the repositories of the application do.
	WithinTx(ctx context.Context, fn func(ctx context.Context) error) error
}

// MemoryStore keeps the state in this process: for a service with a single
// replica, and for tests. After a restart nothing is remembered: what was due
// meanwhile does not run, and a run that was interrupted is not repeated.
type MemoryStore struct {
	mu     sync.Mutex
	states map[string]State
	runs   map[string][]Run // oldest first
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{states: map[string]State{}, runs: map[string][]Run{}}
}

// States implements Store.
func (m *MemoryStore) States(context.Context) ([]State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Collect(maps.Values(m.states)), nil
}

// Save implements Store.
func (m *MemoryStore) Save(_ context.Context, s State) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.states[s.Task].Version != s.Version {
		return false, nil
	}
	s.Version++
	m.states[s.Task] = s
	return true, nil
}

// WithinTx implements TxStore for tests of tasks with InTransaction. There is
// nothing to roll back in memory: it only runs fn.
func (m *MemoryStore) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

// Record implements Store.
func (m *MemoryStore) Record(_ context.Context, r Run, keep int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	rs := m.runs[r.Task]
	i, found := slices.BinarySearchFunc(rs, r.Number, func(r Run, n int64) int { return cmp.Compare(r.Number, n) })
	if !found {
		rs = slices.Insert(rs, i, r)
	}
	m.runs[r.Task] = slices.DeleteFunc(rs, func(old Run) bool { return old.Number <= r.Number-int64(keep) })
	return nil
}

// Runs implements Store.
func (m *MemoryStore) Runs(_ context.Context, task string, limit int) ([]Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rs := m.runs[task]
	out := slices.Clone(rs[max(0, len(rs)-max(limit, 0)):])
	slices.Reverse(out)
	return out, nil
}
