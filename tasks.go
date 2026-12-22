package dovela

import (
	"context"
	"errors"
	"time"

	"github.com/LautaroTiamat/dovela/internal/ui"
)

// Errors of TaskAdmin.
var (
	// ErrTaskUnknown: no scheduled task has that name.
	ErrTaskUnknown = errors.New("dovela: no scheduled task has that name")
	// ErrTaskRunning: the task cannot start because it is running.
	ErrTaskRunning = errors.New("dovela: the task is already running")
)

// TaskAdmin lets the docs UI show the scheduled tasks, run one now and pause
// or resume them: the page Scheduled tasks, at DOCS_PREFIX/tasks, guarded by
// DOCS_TASK_ROLES. Give it to the server with WithTasks;
// schedule.Scheduler implements it.
//
// It never gets a new method: new capabilities come as separate interfaces.
type TaskAdmin interface {
	// ScheduledTasks returns the tasks, in the order the page shows them.
	ScheduledTasks(ctx context.Context) ([]ScheduledTask, error)
	// TaskRuns returns up to count of the last runs of a task that ended,
	// newest first, or ErrTaskUnknown.
	TaskRuns(ctx context.Context, task string, count int) ([]TaskRun, error)
	// RunTask has a task run as soon as a replica takes it, besides its
	// schedule and also if it is paused. It returns ErrTaskUnknown, or
	// ErrTaskRunning if it is running now.
	RunTask(ctx context.Context, task string) error
	// PauseTask stops the schedule of a task, or starts it again. What was
	// due while it was paused does not run. A run in progress goes on. It
	// returns ErrTaskUnknown.
	PauseTask(ctx context.Context, task string, paused bool) error
}

// ScheduledTask describes a task and where it stands.
type ScheduledTask struct {
	Name        string
	Description string
	// Schedule is when it runs, as text ("0 3 * * * (UTC)", "every 10m").
	Schedule string
	// Next is the next occurrence; zero while paused, or when there is none.
	Next   time.Time
	Paused bool
	// Requested is when somebody asked for a run that has not started.
	Requested time.Time
	// RetryAt is when the last run, which failed, is tried again.
	RetryAt time.Time
	// Running is the run in progress, without Finished nor Outcome.
	Running *TaskRun
	// LastOutcome, LastError, LastStarted and LastFinished describe the
	// last run that ended; LastSuccess is when one last succeeded.
	LastOutcome  string
	LastError    string
	LastStarted  time.Time
	LastFinished time.Time
	LastSuccess  time.Time
}

// TaskRun is one run of a scheduled task.
type TaskRun struct {
	Task string
	// Number counts the runs of the task, from 1. ID is unique.
	Number int64
	ID     string
	// Trigger is why it ran: "schedule" or "manual".
	Trigger string
	// Due is the occurrence it is for, or when it was asked for. The retries
	// of a run have the same one.
	Due time.Time
	// Attempt is 1, or more for a retry.
	Attempt int
	// Replica is the process that ran it.
	Replica  string
	Started  time.Time
	Finished time.Time
	// Outcome is "success", "failed", "timeout", "interrupted" (the server
	// stopped), "lost" (its replica died or lost the database) or "skipped"
	// (it was too late to start it).
	Outcome string
	Error   string
	// RetryAt is when it is tried again; zero if it is not.
	RetryAt time.Time
}

// Key identifies the occurrence the run is for. It is the same in all its
// attempts, so a system that takes an idempotency key, or the ID of a message
// published by the task, can tell a repetition.
func (r TaskRun) Key() string {
	return r.Task + "@" + r.Due.UTC().Format("20060102T150405.000Z")
}

// WithTasks adds the Scheduled tasks page to the docs UI, backed by a.
// Readers see it only with one of DOCS_TASK_ROLES (unset: every signed-in
// reader, which is logged as a warning in production and with single
// sign-on), as for sending requests: it runs tasks and shows their errors.
// What is done there, also what is refused, is audited as "docs.task_run",
// "docs.task_pause" and "docs.task_resume". Without the docs it does nothing.
//
// It only adds the page: what runs the tasks is the transport.
//
//	svc.Use(dovela.WithTransport(tasks), dovela.WithTasks(tasks))
func WithTasks(a TaskAdmin) Option {
	return func(s *settings) { s.tasks = a }
}

// taskUI adapts TaskAdmin to the docs UI.
type taskUI struct{ a TaskAdmin }

func (u taskUI) List(ctx context.Context) ([]ui.Task, error) {
	ts, err := u.a.ScheduledTasks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ui.Task, len(ts))
	for i, t := range ts {
		out[i] = ui.Task{Name: t.Name, Description: t.Description, Schedule: t.Schedule, Next: t.Next, Paused: t.Paused,
			Requested: t.Requested, RetryAt: t.RetryAt, LastOutcome: t.LastOutcome, LastError: t.LastError,
			LastStarted: t.LastStarted, LastFinished: t.LastFinished, LastSuccess: t.LastSuccess}
		if t.Running != nil {
			r := uiRun(*t.Running)
			out[i].Running = &r
		}
	}
	return out, nil
}

func uiRun(r TaskRun) ui.TaskRun {
	return ui.TaskRun{Number: r.Number, ID: r.ID, Trigger: r.Trigger, Due: r.Due, Attempt: r.Attempt, Replica: r.Replica,
		Started: r.Started, Finished: r.Finished, Outcome: r.Outcome, Error: r.Error, RetryAt: r.RetryAt}
}

func (u taskUI) Runs(ctx context.Context, task string, count int) ([]ui.TaskRun, error) {
	rs, err := u.a.TaskRuns(ctx, task, count)
	if err != nil {
		return nil, err
	}
	out := make([]ui.TaskRun, len(rs))
	for i, r := range rs {
		out[i] = uiRun(r)
	}
	return out, nil
}

func (u taskUI) Run(ctx context.Context, task string) (started bool, err error) {
	err = u.a.RunTask(ctx, task)
	if errors.Is(err, ErrTaskRunning) {
		return false, nil
	}
	return err == nil, err
}

func (u taskUI) Pause(ctx context.Context, task string, paused bool) error {
	return u.a.PauseTask(ctx, task, paused)
}
