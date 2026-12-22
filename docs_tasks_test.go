package dovela

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/internal/reason"
)

// fakeTasks is a TaskAdmin in memory.
type fakeTasks struct {
	mu   sync.Mutex
	err  error
	done []string
}

var taskTime = time.Date(2026, 12, 18, 3, 0, 0, 0, time.FixedZone("-03", -3*3600))

func (f *fakeTasks) ScheduledTasks(context.Context) ([]ScheduledTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []ScheduledTask{
		{Name: "purge", Description: "Deletes <old> rows", Schedule: "0 3 * * * (UTC)", Next: taskTime.Add(24 * time.Hour), LastOutcome: "failed", LastError: "no <space> left",
			LastStarted: taskTime, LastFinished: taskTime.Add(90 * time.Second), LastSuccess: taskTime.Add(-24 * time.Hour), RetryAt: taskTime.Add(2 * time.Minute)},
		{Name: "busy", Schedule: "every 10m", Next: taskTime, Running: &TaskRun{Started: taskTime, Replica: "api-1"}},
		{Name: "stopped", Schedule: "every 1h", Paused: true, Requested: taskTime},
		{Name: "over", Schedule: "custom"},
	}, f.err
}

func (f *fakeTasks) TaskRuns(_ context.Context, task string, count int) ([]TaskRun, error) {
	if task != "purge" {
		return nil, nil
	}
	return []TaskRun{
		{Number: 12, ID: "x", Trigger: "manual", Due: taskTime, Attempt: 2, Replica: "api-2", Started: taskTime, Finished: taskTime.Add(1234 * time.Millisecond), Outcome: "timeout", Error: "<b>late</b>"},
		{Number: 11, Trigger: "schedule", Due: taskTime, Attempt: 1, Started: taskTime, Finished: taskTime, Outcome: "success"},
		{Number: 10, Trigger: "schedule", Due: taskTime, Attempt: 1, Started: taskTime, Finished: taskTime, Outcome: "future<>"},
		{Number: 9, Trigger: "schedule", Due: taskTime, Attempt: 1, Started: taskTime, Finished: taskTime, Outcome: "lost", Error: reason.Lost},
	}, nil
}

func (f *fakeTasks) act(what string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasSuffix(what, "stopped") {
		return errors.New("the database is down")
	}
	f.done = append(f.done, what)
	return nil
}

func (f *fakeTasks) RunTask(_ context.Context, task string) error {
	if task == "busy" {
		return ErrTaskRunning
	}
	return f.act("run " + task)
}

func (f *fakeTasks) PauseTask(_ context.Context, task string, paused bool) error {
	if paused {
		return f.act("pause " + task)
	}
	return f.act("resume " + task)
}

func TestDocsTasks(t *testing.T) {
	var logs bytes.Buffer
	tasks, f := &fakeTasks{}, &fakeSignIn{}
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()},
		WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))), withAPIKeys(testKey), WithTasks(tasks), withAudit(), withRateLimit(0, 0),
		withDocs(docsConfig{AccessKey: docsKey, SignIn: f, ReadRoles: anyReader, TaskRoles: []string{"ops"}}))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Without the role: no link, no page, no action.
	key := &client{h: h}
	key.login(t)
	if strings.Contains(key.do("GET", "/_dovela/", nil, nil).Body.String(), "/_dovela/tasks") || strings.Contains(key.do("GET", "/_dovela/search.json", nil, nil).Body.String(), "/_dovela/tasks") {
		t.Error("link shown without the role")
	}
	if w := key.do("GET", "/_dovela/tasks", nil, nil); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "ops") || strings.Contains(w.Body.String(), "purge") {
		t.Errorf("page without the role: %d", w.Code)
	}
	if w := key.do("POST", "/_dovela/tasks", url.Values{"csrf": {key.csrf(t)}, "action": {"run"}, "task": {"purge"}}, sameSite); w.Code != http.StatusForbidden {
		t.Errorf("action without the role: %d", w.Code)
	}

	f.as(DocsReader{Subject: "op-1", Roles: []string{"ops"}})
	op := &client{h: h}
	op.sso(t, "/")
	if !strings.Contains(op.do("GET", "/_dovela/", nil, nil).Body.String(), `href="/_dovela/tasks"`) || !strings.Contains(op.do("GET", "/_dovela/search.json", nil, nil).Body.String(), "/_dovela/tasks") {
		t.Error("no link for a reader with the role")
	}
	get := func(path string) string {
		t.Helper()
		w := op.do("GET", path, nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, w.Code)
		}
		checkNoInlineCode(t, path, w.Body.String())
		return w.Body.String()
	}
	page := get("/_dovela/tasks")
	for _, want := range []string{"purge", "Deletes &lt;old&gt; rows", "2026-12-19 03:00:00 -03", "no &lt;space&gt; left", "took 1m30s", "Last success: 2026-12-17 03:00:00 -03", "Retries at 2026-12-18 03:02:00 -03",
		"since 2026-12-18 03:00:00 -03, in api-1", `value="resume"`, "Requested", "custom", "Not yet"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(page, `id="runs"`) || strings.Count(page, `value="run" disabled`) != 1 {
		t.Error("runs without a task, or a running task can be run")
	}
	page = get("/_dovela/tasks?task=purge")
	for _, want := range []string{`id="runs"`, "Timed out", "&lt;b&gt;late&lt;/b&gt;", "By hand", "attempt 2", "1.2s", "Done", "future&lt;&gt;"} {
		if !strings.Contains(page, want) {
			t.Errorf("the runs lack %q", want)
		}
	}
	// The task is shown alone, with its summary, its actions and a way back.
	if strings.Contains(page, "tk-tasks") || strings.Contains(page, `name="task" value="busy"`) {
		t.Error("an open task still lists the other tasks")
	}
	for _, want := range []string{`class="dl-back"><a class="btn btn-sm btn-ghost" href="/_dovela/tasks">`, "All tasks", "Deletes &lt;old&gt; rows", `name="task" value="purge"`, `href="/_dovela/tasks?task=purge"`} {
		if !strings.Contains(page, want) {
			t.Errorf("an open task lacks %q", want)
		}
	}
	// In Spanish, also the texts that package schedule writes.
	op.do("GET", "/_dovela/tasks?lang=es", nil, nil)
	page = get("/_dovela/tasks") + get("/_dovela/tasks?task=purge")
	for _, want := range []string{"cada 10m", "cada 1h", "personalizada", "su réplica se detuvo, o perdió la base de datos", "no &lt;space&gt; left", "Todas las tareas"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page in Spanish lacks %q", want)
		}
	}
	op.do("GET", "/_dovela/tasks?lang=en", nil, nil)
	if !strings.Contains(get("/_dovela/tasks?task=busy"), "No run of this task has ended yet") {
		t.Error("a task without runs")
	}
	if w := op.do("GET", "/_dovela/tasks?task=nope", nil, nil); w.Code != http.StatusNotFound {
		t.Errorf("unknown task: %d", w.Code)
	}

	tok := op.csrf(t)
	act := func(action, task string, csrf ...string) *http.Response {
		form := url.Values{"action": {action}, "task": {task}, "csrf": {tok}}
		if len(csrf) > 0 {
			form.Set("csrf", csrf[0])
		}
		return op.do("POST", "/_dovela/tasks", form, sameSite).Result()
	}
	if r := act("run", "purge", "x"); r.StatusCode != http.StatusForbidden {
		t.Errorf("without CSRF: %d", r.StatusCode)
	}
	for _, c := range []struct {
		action, task string
		status       int
		says         string
	}{
		{"run", "purge", 303, "Run requested"}, {"pause", "purge", 303, "Task paused"}, {"resume", "purge", 303, "Task resumed"},
		{"run", "busy", 303, "already running"}, {"run", "stopped", 303, "The action failed"},
		{"run", "nope", 404, ""}, {"delete", "purge", 400, ""}, {"run", "", 400, ""}, {"run", strings.Repeat("a", 101), 400, ""},
	} {
		r := act(c.action, c.task)
		if r.StatusCode != c.status {
			t.Errorf("%s %s: %d, want %d", c.action, c.task, r.StatusCode, c.status)
		}
		if c.says == "" {
			continue
		}
		to := r.Header.Get("Location")
		if !strings.Contains(get(to), c.says) {
			t.Errorf("%s %s: does not say %q", c.action, c.task, c.says)
		}
		// A made-up outcome is not shown.
		if forged := strings.Replace(to, "task="+c.task, "task=over", 1); strings.Contains(get(forged), c.says) {
			t.Errorf("%s %s: a forged link says it", c.action, c.task)
		}
	}
	if want := []string{"run purge", "pause purge", "resume purge"}; !slices.Equal(tasks.done, want) {
		t.Errorf("done %v", tasks.done)
	}

	// Every attempt is audited.
	var audited []string
	for line := range strings.Lines(logs.String()) {
		var e struct {
			Audit struct {
				Action, Actor, Task string
				Status              int
			}
		}
		if json.Unmarshal([]byte(line), &e) == nil && strings.HasPrefix(e.Audit.Action, "docs.task_") {
			audited = append(audited, e.Audit.Action[10:]+" "+e.Audit.Task+" "+e.Audit.Actor+" "+http.StatusText(e.Audit.Status))
		}
	}
	want := []string{"run purge docs-key Forbidden", "run purge op-1 See Other", "pause purge op-1 See Other", "resume purge op-1 See Other", "run busy op-1 Conflict", "run stopped op-1 Service Unavailable",
		"run nope op-1 Not Found", "run  op-1 Bad Request", "run " + strings.Repeat("a", 100) + "… op-1 Bad Request"}
	if !slices.Equal(audited, want) {
		t.Errorf("audited %q", audited)
	}

	// In Spanish, and with the store down.
	if page := get("/_dovela/tasks"); strings.Contains(page, "tk.") {
		t.Error("a text without translation")
	}
	op.do("GET", "/_dovela/tasks?lang=es", nil, nil)
	tasks.err = errors.New("down")
	if w := op.do("GET", "/_dovela/tasks", nil, nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("store down: %d", w.Code)
	}
}

func TestDocsTasksRolesWarning(t *testing.T) {
	for _, c := range []struct {
		cfg  docsConfig
		opts []Option
		want bool
	}{
		{docsConfig{AccessKey: docsKey}, []Option{WithTasks(&fakeTasks{})}, false},
		{docsConfig{AccessKey: docsKey, SignIn: &fakeSignIn{}, ReadRoles: anyReader}, []Option{WithTasks(&fakeTasks{})}, true},
		{docsConfig{AccessKey: docsKey, SignIn: &fakeSignIn{}, ReadRoles: anyReader, TaskRoles: []string{"ops"}}, []Option{WithTasks(&fakeTasks{})}, false},
		{docsConfig{AccessKey: docsKey, SignIn: &fakeSignIn{}, ReadRoles: anyReader}, nil, false},
	} {
		var logs bytes.Buffer
		if _, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()},
			append(c.opts, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))), withAPIKeys(testKey), withDocs(c.cfg))...); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(logs.String(), "DOCS_TASK_ROLES"); got != c.want {
			t.Errorf("%+v: warned %v\n%s", c.cfg, got, logs.String())
		}
	}
}

func TestDocsWithoutTasks(t *testing.T) {
	srv, err := New(App{Manifest: []byte(testManifest), OpenAPI: []byte(`{}`), Routes: testRoutes()}, withAPIKeys(testKey), withDocs(docsConfig{AccessKey: docsKey}))
	if err != nil {
		t.Fatal(err)
	}
	c := &client{h: srv.Handler()}
	c.login(t)
	if strings.Contains(c.do("GET", "/_dovela/", nil, nil).Body.String(), "/_dovela/tasks") {
		t.Error("link to a page that does not exist")
	}
	if w := c.do("GET", "/_dovela/tasks", nil, nil); w.Code != http.StatusNotFound {
		t.Errorf("%d", w.Code)
	}
	if w := c.do("POST", "/_dovela/tasks", url.Values{"csrf": {c.csrf(t)}, "action": {"run"}, "task": {"a"}}, sameSite); w.Code != http.StatusNotFound {
		t.Errorf("%d", w.Code)
	}
}
