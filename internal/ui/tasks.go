package ui

import (
	"context"
	"crypto/hmac"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/LautaroTiamat/dovela/internal/reason"
)

// Tasks manages the scheduled tasks, for their page. The server adapts
// dovela.TaskAdmin to it.
type Tasks interface {
	List(ctx context.Context) ([]Task, error)
	Runs(ctx context.Context, task string, count int) ([]TaskRun, error)
	// Run reports false if the task is running already.
	Run(ctx context.Context, task string) (bool, error)
	Pause(ctx context.Context, task string, paused bool) error
}

// Task is a scheduled task: see dovela.ScheduledTask.
type Task struct {
	Name         string
	Description  string
	Schedule     string
	Next         time.Time
	Paused       bool
	Requested    time.Time
	RetryAt      time.Time
	Running      *TaskRun
	LastOutcome  string
	LastError    string
	LastStarted  time.Time
	LastFinished time.Time
	LastSuccess  time.Time
}

// TaskRun is one run of a task: see dovela.TaskRun.
type TaskRun struct {
	Number   int64
	ID       string
	Trigger  string
	Due      time.Time
	Attempt  int
	Replica  string
	Started  time.Time
	Finished time.Time
	Outcome  string
	Error    string
	RetryAt  time.Time
}

const (
	// taskRunsShown is how many runs of a task the page lists.
	taskRunsShown = 50
	// taskTimeout bounds each request to the store.
	taskTimeout = 5 * time.Second
	// maxTaskForm bounds the form of an action.
	maxTaskForm = 4 << 10
	// maxTaskName bounds a task name taken from a form.
	maxTaskName = 100
)

// Zone is the time zone that ends the schedule of a cron expression ("0 3 * *
// * (Europe/Madrid)"), and When the rest.
func (t Task) Zone() string { _, zone := t.cut(); return zone }

// When is the schedule without its time zone.
func (t Task) When() string { when, _ := t.cut(); return when }

func (t Task) cut() (when, zone string) {
	if s, ok := strings.CutSuffix(t.Schedule, ")"); ok {
		if i := strings.LastIndex(s, " ("); i > 0 {
			return s[:i], s[i+2:]
		}
	}
	return t.Schedule, ""
}

// Took is how long the last run took.
func (t Task) Took() string { return took(t.LastStarted, t.LastFinished) }

// Took is how long the run took.
func (r TaskRun) Took() string { return took(r.Started, r.Finished) }

func took(from, to time.Time) string {
	d := max(to.Sub(from), 0)
	switch {
	case d >= time.Minute:
		d = d.Round(time.Second)
	case d >= time.Second:
		d = d.Round(100 * time.Millisecond)
	case d < time.Millisecond: // the stores keep milliseconds
		return "<1ms"
	}
	return d.String()
}

// When is a moment as the page shows it, in the zone it comes in: the one of
// the schedule of the task.
func (p *page) When(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02 15:04:05 MST")
}

// Outcome names how a run ended, in the reader's language.
func (p *page) Outcome(outcome string) string {
	if s := tr(p.Lang, "tk.outcome."+outcome); s != "tk.outcome."+outcome {
		return s
	}
	return outcome
}

// Schedule names when a task runs, in the reader's language. A cron expression
// stays as it is.
func (p *page) Schedule(when string) string {
	if when == "custom" { // a schedule without a text of its own
		return p.T("tk.custom")
	}
	if d, ok := strings.CutPrefix(when, "every "); ok {
		if _, err := time.ParseDuration(d); err == nil {
			return p.T("tk.every", d)
		}
	}
	return when
}

// Reason says why a run did not succeed, in the reader's language. What the
// task itself returned stays as it is.
func (p *page) Reason(outcome, text string) string {
	if outcome == "failed" {
		if text == reason.Exited {
			return p.T("tk.reason.exited")
		}
		return text
	}
	why, cause := reason.Split(text)
	if d, ok := reason.IsTimeout(why); ok {
		why = p.T("tk.reason.timeout", d)
	} else if key := reasonKeys[why]; key != "" {
		why = p.T(key)
	} else {
		return text
	}
	if cause == "" {
		return why
	}
	return why + ": " + cause
}

var reasonKeys = map[string]string{
	reason.Lost:       "tk.reason.lost",
	reason.Replaced:   "tk.reason.replaced",
	reason.Stopped:    "tk.reason.stopped",
	reason.Unanswered: "tk.reason.unanswered",
}

// OutcomePill is the class of the badge of an outcome.
func (p *page) OutcomePill(outcome string) string {
	switch outcome {
	case "success":
		return "pill-ok"
	case "interrupted", "skipped":
		return "pill-warn"
	}
	return "pill-err"
}

// TaskURL is the link to the page of a task: its summary and its runs.
func (p *page) TaskURL(name string) string {
	return p.Prefix + "/tasks?" + url.Values{"task": {name}}.Encode()
}

// tasksAllowed reports whether the reader of s may use the page.
func (d *docs) tasksAllowed(s *session) bool {
	return d.cfg.Tasks != nil && allowed(s, d.cfg.TaskRoles)
}

// tasksPage lists the tasks and, for the one asked for, its last runs.
func (d *docs) tasksPage(w http.ResponseWriter, r *http.Request, s *session) {
	if d.cfg.Tasks == nil {
		d.notFound(w, r)
		return
	}
	p := d.page(r, s, "nav.tasks", "tasks")
	if !d.tasksAllowed(s) {
		p.Error = p.T("tk.denied", withRoles(d.cfg.TaskRoles))
		d.render(w, r, http.StatusForbidden, "tasks", p)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), taskTimeout)
	defer cancel()
	unavailable := func(err error) {
		d.logger.WarnContext(r.Context(), "dovela: docs: reading the scheduled tasks failed", "error", err)
		p.Error = p.T("tk.unavailable")
		d.render(w, r, http.StatusServiceUnavailable, "tasks", p)
	}
	tasks, err := d.cfg.Tasks.List(ctx)
	if err != nil {
		unavailable(err)
		return
	}
	p.Tasks = tasks
	q := r.URL.Query()
	name := q.Get("task")
	if done := q.Get("done"); done != "" && hmac.Equal([]byte(q.Get("s")), []byte(s.seal("tasks", name, done))) {
		p.TaskDone = done
	}
	if name != "" {
		i := slices.IndexFunc(tasks, func(t Task) bool { return t.Name == name })
		if i < 0 {
			d.notFound(w, r)
			return
		}
		p.Task = tasks[i].Name
		if p.TaskRuns, err = d.cfg.Tasks.Runs(ctx, p.Task, taskRunsShown); err != nil {
			unavailable(err)
			return
		}
	}
	d.render(w, r, http.StatusOK, "tasks", p)
}

// tasksAct runs, pauses or resumes a task, then goes back to the page (post,
// redirect, get).
func (d *docs) tasksAct(w http.ResponseWriter, r *http.Request, s *session) {
	if d.cfg.Tasks == nil {
		d.notFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxTaskForm)
	if err := r.ParseForm(); err != nil {
		d.jsonError(w, r, http.StatusBadRequest, "invalid_input", "api.taskInvalid")
		return
	}
	action, name := r.PostFormValue("action"), r.PostFormValue("task")
	kind := map[string]string{"run": ActionTaskRun, "pause": ActionTaskPause, "resume": ActionTaskResume}[action]
	// Every attempt is recorded, whatever became of it.
	finish := func(status int) {
		if kind != "" {
			d.record(r, Action{Kind: kind, Method: s.method(), Subject: s.subject(), Task: clip(name, maxTaskName), Status: status})
		}
	}
	if !d.tasksAllowed(s) {
		finish(http.StatusForbidden)
		d.jsonError(w, r, http.StatusForbidden, "forbidden", "api.taskForbidden")
		return
	}
	if kind == "" || name == "" || len(name) > maxTaskName {
		finish(http.StatusBadRequest)
		d.jsonError(w, r, http.StatusBadRequest, "invalid_input", "api.taskInvalid")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), taskTimeout)
	defer cancel()
	tasks, err := d.cfg.Tasks.List(ctx)
	if err == nil && !slices.ContainsFunc(tasks, func(t Task) bool { return t.Name == name }) {
		finish(http.StatusNotFound)
		d.notFound(w, r)
		return
	}
	done, status := action, http.StatusSeeOther
	if err == nil {
		if action == "run" {
			var accepted bool
			if accepted, err = d.cfg.Tasks.Run(ctx, name); err == nil && !accepted {
				done, status = "running", http.StatusConflict
			}
		} else {
			err = d.cfg.Tasks.Pause(ctx, name, action == "pause")
		}
	}
	if err != nil {
		d.logger.WarnContext(r.Context(), "dovela: docs: managing a scheduled task failed", "task", name, "action", kind, "error", err)
		done, status = "error", http.StatusServiceUnavailable
	}
	finish(status)
	back := url.Values{"task": {name}, "done": {done}, "s": {s.seal("tasks", name, done)}}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, d.cfg.Prefix+"/tasks?"+back.Encode(), http.StatusSeeOther)
}
