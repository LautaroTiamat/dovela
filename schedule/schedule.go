// Package schedule runs tasks of the application at set times: every night,
// every ten minutes. With several replicas, each occurrence runs in one of
// them.
//
//	store, err := tasks.New(db, tasks.Postgres)      // contrib/sqldovela/tasks, or contrib/gormdovela/tasks
//	if err != nil { ... }
//	if err := store.Migrate(ctx); err != nil { ... } // or apply store.Schema() with your migrations
//
//	s := schedule.New(store, schedule.Settings{TimeZone: "Europe/Madrid"}, schedule.WithLogger(svc.Logger))
//	s.Cron("purge-history", "0 3 * * *", history.Purge)
//	s.Every("sync-stock", 10*time.Minute, stock.Sync, schedule.Timeout(2*time.Minute))
//	svc.Use(dovela.WithTransport(s)) // starts and stops with the server
//	svc.Use(dovela.WithTasks(s))     // the page of the docs, optional
//
// A task is a func(ctx context.Context) error. It returns soon after its
// context ends.
//
// # What it guarantees
//
// The replicas share the state of the tasks in a Store, the application's own
// database. Each change is conditional on nobody else having made one, so one
// replica takes each occurrence, and a task never starts while its previous
// run goes on. The replica that runs a task renews its lease meanwhile. If it
// dies, another one notices after Settings.Lease and runs the task again.
//
// So a task runs at least once, and twice when its replica dies right before
// the end. For a task that changes the application's database, InTransaction
// makes that harmless: its changes and its end commit together, so each
// occurrence takes effect once, or not at all. The others have to be able to
// run twice; Run.Key, from FromContext, identifies the occurrence for a
// system that can tell a repetition. With Retries(0) a task runs at most once
// instead: nothing is repeated, also what was left halfway.
//
// What was due while no replica was running runs once when one starts,
// however many occurrences went by, unless StartWithin says it is too late by
// then. The occurrences that go by during a run are skipped.
package schedule

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LautaroTiamat/dovela"
)

// Settings configure the scheduler. They are read from the environment (see
// package dovela/env) with the rest of the configuration.
type Settings struct {
	// TimeZone is the zone of the cron expressions, by its IANA name
	// ("America/Argentina/Buenos_Aires"). The names work also in container
	// images that lack the time zone database.
	TimeZone string `env:"SCHEDULE_TIME_ZONE" default:"UTC"`
	// Interval is how often each replica reads the state of the tasks, with
	// one small query. Tasks start on time whatever it is: it is how long a
	// run requested at another replica may take to be noticed.
	Interval time.Duration `env:"SCHEDULE_INTERVAL" default:"10s" min:"1s" max:"1m"`
	// Lease is how long a replica may go without answering before another one
	// repeats what it was running.
	Lease time.Duration `env:"SCHEDULE_LEASE" default:"1m" min:"10s"`
	// Timeout bounds each run of the tasks without a Timeout of their own.
	Timeout time.Duration `env:"SCHEDULE_TIMEOUT" default:"1h" min:"1s"`
	// MaxRunning is how many tasks a replica runs at once. The others wait,
	// or another replica takes them.
	MaxRunning int `env:"SCHEDULE_MAX_RUNNING" default:"10" min:"1"`
	// History is how many runs of each task are kept.
	History int `env:"SCHEDULE_HISTORY" default:"100" min:"1" max:"10000"`
	// Disabled keeps this replica from running tasks. It still shows them in
	// the docs, and a run requested there goes to the other replicas.
	Disabled bool `env:"SCHEDULE_DISABLED"`
}

func (s Settings) withDefaults() Settings {
	if s.Interval <= 0 {
		s.Interval = 10 * time.Second
	}
	if s.Lease <= 0 {
		s.Lease = time.Minute
	}
	if s.Timeout <= 0 {
		s.Timeout = time.Hour
	}
	if s.MaxRunning <= 0 {
		s.MaxRunning = 10
	}
	if s.History <= 0 {
		s.History = 100
	}
	return s
}

// Hooks are called as tasks run, for metrics and traces (see
// contrib/oteldovela). They run on the goroutine of the run, several at once:
// keep them fast. A nil field is skipped; fields may be added.
type Hooks struct {
	// Started is called before a run and returns its context, to which it may
	// add something.
	Started func(ctx context.Context, r Run) context.Context
	// Finished is called after a run, with the context of Started. It is also
	// called, without a Started in this process, for the runs of another
	// replica that were lost and for those skipped.
	Finished func(ctx context.Context, r Run)
}

// Option configures a Scheduler.
type Option func(*Scheduler)

// WithLogger sets the logger (slog.Default otherwise).
func WithLogger(l *slog.Logger) Option {
	return func(s *Scheduler) {
		if l != nil {
			s.log = l
		}
	}
}

// WithHooks adds hooks. It may be given more than once.
func WithHooks(h Hooks) Option {
	return func(s *Scheduler) { s.hooks = append(s.hooks, h) }
}

// TaskOption configures a task.
type TaskOption func(*task)

// Timeout bounds each run of the task (Settings.Timeout otherwise): its
// context ends, and the run counts as failed if it then returns an error. A
// task that ignores its context goes on, and holds its place until it returns.
func Timeout(d time.Duration) TaskOption {
	return func(t *task) {
		if d <= 0 {
			t.fail("the timeout must be positive")
		}
		t.timeout = d
	}
}

// Retries sets how many times a run that did not succeed is repeated before
// its next occurrence: 2 unless set. With 0 nothing is repeated, not even a run that
// was cut short because its replica stopped: the task runs at most once per
// occurrence.
func Retries(n int) TaskOption {
	return func(t *task) {
		if n < 0 {
			t.fail("the retries cannot be negative")
		}
		t.retries = n
	}
}

// Backoff sets the wait before the first retry of a run that failed (30
// seconds unless set). Each one after it waits twice as long, up to 15 minutes or
// first, whichever is longer. A run cut short because its replica stopped is
// repeated at once.
func Backoff(first time.Duration) TaskOption {
	return func(t *task) {
		if first < 0 {
			t.fail("the backoff cannot be negative")
		}
		t.backoff = first
	}
}

// StartWithin skips the occurrences that could not start within d of their
// time, because no replica was running or all were busy, and the retries that
// would start later than that. Without it, what was missed runs once, as soon
// as a replica can.
func StartWithin(d time.Duration) TaskOption {
	return func(t *task) {
		if d <= 0 {
			t.fail("the time to start within must be positive")
		}
		t.startWithin = d
	}
}

// TimeZone sets the time zone of the cron expression of this task
// (Settings.TimeZone otherwise).
func TimeZone(name string) TaskOption {
	return func(t *task) {
		loc, err := zone(name)
		if err != nil {
			t.fail(err.Error())
		}
		t.loc = loc
	}
}

// Description says what the task does, for the page of the docs.
func Description(text string) TaskOption {
	return func(t *task) { t.description = text }
}

// InTransaction runs the task in a transaction of the application's database
// that also records its end. Whatever happens to the replica, the changes of
// each occurrence are made once, or not at all: a run that does not reach the
// end leaves nothing behind, and one that another replica took over cannot
// commit. Messages published through the outbox, or jobs through the queue,
// are part of it.
//
// The repositories take part as in any unit of work, through the context.
// What the task does elsewhere (a call to another service) does not: have it
// publish a message or a job for that. It holds a connection and its
// locks until it ends: keep it short, or have it do the work in batches, as
// one job each. The store has to be a TxStore, as those of contrib are.
func InTransaction() TaskOption {
	return func(t *task) { t.inTx = true }
}

func zone(name string) (*time.Location, error) {
	if name == "Local" {
		return nil, errors.New(`the time zone "Local" depends on the machine: name one`)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("unknown time zone %q: use an IANA name, such as Europe/Madrid", name)
	}
	return loc, nil
}

// task is a registered task.
type task struct {
	name        string
	description string
	sched       Schedule
	text        string // of sched
	run         func(ctx context.Context) error
	loc         *time.Location
	timeout     time.Duration
	retries     int
	backoff     time.Duration
	startWithin time.Duration
	inTx        bool
	errs        []error

	// registered: this process has stored the task's schedule. Only the loop
	// uses it.
	registered bool
}

func (t *task) fail(msg string) { t.errs = append(t.errs, errors.New(msg)) }

// Scheduler runs tasks. It is a dovela.Transport, so it starts and stops
// with the server, and a dovela.TaskAdmin. Every replica runs one, with the
// same tasks.
type Scheduler struct {
	store   Store
	s       Settings
	loc     *time.Location
	log     *slog.Logger
	hooks   []Hooks
	replica string

	mu       sync.Mutex
	tasks    []*task // those with errs are not here
	errs     []error
	started  bool
	closed   bool
	cancel   context.CancelFunc      // ends the loop
	abort    context.CancelCauseFunc // ends the runs
	done     chan struct{}
	running  map[string]bool // the tasks running in this process
	wg       sync.WaitGroup  // their runs
	wake     chan struct{}
	observed map[string]observation // only the loop uses it
}

// New returns a scheduler that keeps its state in store. Add the tasks before
// the server starts.
func New(store Store, s Settings, opts ...Option) *Scheduler {
	sc := &Scheduler{store: store, s: s.withDefaults(), log: slog.Default(), replica: replicaName(),
		running: map[string]bool{}, wake: make(chan struct{}, 1), observed: map[string]observation{}}
	if store == nil {
		sc.errs = append(sc.errs, errors.New("schedule: New needs a store"))
	}
	loc, err := zone(s.TimeZone)
	if err != nil {
		sc.errs = append(sc.errs, fmt.Errorf("schedule: %w (SCHEDULE_TIME_ZONE)", err))
	}
	sc.loc = loc
	for _, o := range opts {
		o(sc)
	}
	return sc
}

// replicaName tells this process from every other, the next one of the same
// host included.
func replicaName() string {
	host, _ := os.Hostname()
	if len(host) > 80 {
		host = host[:80]
	}
	if host == "" {
		host = "replica"
	}
	return host + "-" + strings.ToLower(rand.Text()[:8])
}

// Cron adds a task that runs at the times of a cron expression (see
// ParseCron). A mistake in it, or in the name, stops the server when it
// starts; see Err.
//
// The name identifies the task for every replica and release: with another
// one, it is another task. It has up to 100 lower-case letters, digits, dots,
// hyphens and underscores.
func (s *Scheduler) Cron(name, expr string, run func(ctx context.Context) error, opts ...TaskOption) {
	s.add(name, run, opts, func(t *task) (Schedule, error) {
		c, err := ParseCron(expr, t.loc)
		if err != nil {
			return nil, err
		}
		return c, nil
	})
}

// Every adds a task that runs each d, a second or longer, at a pace that
// neither a deploy nor the time a run takes move. The first run comes within d:
// the moment depends on the name of the task, so that many tasks do not start
// at once. For a time of the day, use Cron. The names are those of Cron.
func (s *Scheduler) Every(name string, d time.Duration, run func(ctx context.Context) error, opts ...TaskOption) {
	s.add(name, run, opts, func(*task) (Schedule, error) {
		e, err := newEvery(name, d)
		if err != nil {
			return nil, err
		}
		return e, nil
	})
}

// Add adds a task with a schedule of the application. If it has a String
// method, a change of its text makes the task start afresh, as a change of a
// cron expression does. The names are those of Cron.
func (s *Scheduler) Add(name string, sched Schedule, run func(ctx context.Context) error, opts ...TaskOption) {
	s.add(name, run, opts, func(*task) (Schedule, error) {
		if sched == nil {
			return nil, errors.New("it has no schedule")
		}
		return sched, nil
	})
}

// maxText bounds the text of a schedule, for the stores.
const maxText = 200

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)

func (s *Scheduler) add(name string, run func(ctx context.Context) error, opts []TaskOption, schedule func(*task) (Schedule, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := &task{name: name, run: run, loc: s.loc, timeout: s.s.Timeout, retries: 2, backoff: 30 * time.Second}
	if s.started {
		t.fail("the scheduler is running: add the tasks before the server starts")
	}
	if !nameRE.MatchString(name) {
		t.fail("a name has up to 100 lower-case letters, digits, dots, hyphens and underscores, and starts with a letter or a digit")
	}
	if s.find(name) != nil {
		t.fail("there is another task with that name")
	}
	if run == nil {
		t.fail("it has nothing to run")
	}
	for _, o := range opts {
		o(t)
	}
	if _, ok := s.store.(TxStore); t.inTx && !ok {
		t.fail("InTransaction needs a store in the application's database (a TxStore, as contrib/sqldovela/tasks)")
	}
	sched, err := schedule(t)
	if err != nil {
		t.errs = append(t.errs, err)
	}
	if len(t.errs) > 0 {
		s.errs = append(s.errs, fmt.Errorf("schedule: task %q: %w", name, errors.Join(t.errs...)))
		return
	}
	t.sched, t.text = sched, "custom"
	if str, ok := sched.(fmt.Stringer); ok {
		t.text = clip(str.String(), maxText)
	}
	s.tasks = append(s.tasks, t)
}

// find returns the task called name, or nil.
func (s *Scheduler) find(name string) *task {
	if i := slices.IndexFunc(s.tasks, func(t *task) bool { return t.name == name }); i >= 0 {
		return s.tasks[i]
	}
	return nil
}

// Err returns what is wrong with the settings and the tasks, or nil. Serve
// returns it too, so that the server does not start without one of its tasks;
// a test can check it sooner.
func (s *Scheduler) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return errors.Join(s.errs...)
}

var (
	_ dovela.Transport = (*Scheduler)(nil)
	_ dovela.TaskAdmin = (*Scheduler)(nil)
)

type runKey struct{}

// FromContext returns the run that ctx belongs to: for a task to know the
// occurrence it is for (Run.Due), the same in its retries, or whether this is
// one (Run.Attempt). Finished, Outcome and Error are not set yet.
func FromContext(ctx context.Context) (Run, bool) {
	r, ok := ctx.Value(runKey{}).(Run)
	return r, ok
}
