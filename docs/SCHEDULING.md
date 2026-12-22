# Scheduled tasks

**English** · [Español](es/SCHEDULING.md)

The `schedule` package runs application tasks at set times, such as a purge every night or a synchronization every ten minutes. When there are several replicas, each occurrence runs in only one of them. If that replica dies, another replica takes over. You do not need to deploy anything else. The replicas coordinate through a table in the application's own database.

The package is optional. An application that does not use it gets no extra table, page or dependency from it.

| You want | Use |
|---|---|
| Something done at set times | `schedule` (this page) |
| Something done after a request, or one job for each customer | [Background jobs](JOBS.md), which a task can publish |
| To tell other applications what happened | [Messaging](TRANSPORTS.md#messaging-outbox-relay-and-consumer), with its outbox |
| Something that runs once when a release is deployed | Your migrations, or a platform job |

## Getting started

```go
import (
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/tasks" // or contrib/sqldovela/tasks
	"github.com/LautaroTiamat/dovela/schedule"
)

type Config struct {
	dovela.Settings
	DB       postgres.Settings
	Pool     gormdovela.Settings
	Schedule schedule.Settings // SCHEDULE_*
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	db, err := gormdovela.Setup(svc, c.DB.Dialector(c.Name), c.Pool)
	if err != nil {
		return nil, err
	}

	store, err := tasks.New(db) // with database/sql: tasks.New(db, tasks.Postgres)
	if err != nil {
		return nil, err
	}
	if err := store.Migrate(svc.Context()); err != nil { // or apply store.Schema() with your migrations
		return nil, err
	}

	history := app.NewHistoryService(repo.NewHistoryRepository(db))
	s := schedule.New(store, c.Schedule, schedule.WithLogger(svc.Logger))
	s.Cron("purge-history", "0 3 * * *", history.Purge,
		schedule.Description("Deletes the prices older than two years."))
	s.Every("sync-stock", 10*time.Minute, history.SyncStock, schedule.Timeout(2*time.Minute))

	svc.Use(
		dovela.WithTransport(s), // the tasks start and stop with the server
		dovela.WithTasks(s),     // the page of the docs, optional
	)
	return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
}
```

`contrib/sqldovela/tasks` builds the store on a `*sql.DB` and takes the dialect as an argument: `tasks.Postgres`, `tasks.MySQL`, `tasks.SQLServer` or `tasks.SQLite`. `contrib/gormdovela/tasks` builds the same store on a `*gorm.DB` and reads the dialect from its dialector.

A task is a `func(ctx context.Context) error`, usually the method of a use case. It must return soon after its context ends. The context ends at the task's timeout, at shutdown, and when the replica can no longer prove that it holds the task.

The name of a task identifies it for every replica and release. If you rename a task, it becomes a different task. A name has up to 100 characters, which can be lower-case letters, digits, dots, hyphens and underscores. It starts with a letter or a digit. Add the tasks before the server starts.

If a task has a mistake, the service stops at startup. Mistakes include a wrong expression, an invalid or repeated name, an unknown time zone and an option out of range. A single message lists every mistake. `s.Err()` returns the same result, which is useful in a test.

`schedule.NewMemoryStore()` keeps the state in the process instead of the database. It is meant for tests, and for a service with a single replica that may forget pending work when it restarts. After a restart, this store remembers nothing. Occurrences that were due in the meantime do not run, and an interrupted run is not repeated.

## What it guarantees

- **One replica per occurrence.** A replica takes an occurrence by updating the task's row, and only if no other replica updated it first. This does not depend on comparing the clocks of the replicas.
- **A task never overlaps with itself.** While a run is in progress, the task does not start again, either in the same replica or in another one. This also applies to runs started by hand. Occurrences that pass during a scheduled run are skipped. If they pass during a run started by hand, the task runs once when that run ends.
- **A dead replica does not lose the run.** The replica that runs a task renews its lease (`SCHEDULE_LEASE`, one minute) every fifth of the lease. If it stops renewing the lease, another replica records the run as `lost` and runs the task again. A replica that loses its connection to the database ends the context of its own runs at three quarters of the lease. This happens before the other replicas are allowed to take those runs.
- **Missed occurrences run once.** If no replica was running at 3:00, the task runs when a replica starts. It runs only once, however many occurrences were missed.

A task that is registered for the first time, or whose schedule changed, does not catch up. Its first occurrence is the next one after that moment.

As a result, a task runs **at least once**. If its replica dies just before the task finishes, the task runs again. There are two ways to make a repeated run harmless.

### Once, in the database

`schedule.InTransaction()` runs the task inside a transaction of the application's database. The same transaction also records the end of the run:

```go
s.Cron("close-month", "0 6 1 * *", billing.CloseMonth, schedule.InTransaction())
```

Whatever happens to the replica, the changes of each occurrence are applied **once, or not at all**. A run that fails or dies leaves no changes behind. A run that another replica took over cannot commit. Repositories take part through the context, as in any unit of work. The same applies to the messages the task publishes through the [outbox](TRANSPORTS.md#messaging-outbox-relay-and-consumer) and the [jobs](JOBS.md) it adds to the queue.

- **Other systems are not part of the transaction.** To send an email or to call another service, have the task publish a job for each one.
- **Keep the task short.** The transaction holds a connection and its locks until the task ends. For a large amount of work, have the task publish one job for each part.
- This option requires a store in the application's database (a `schedule.TxStore`), such as one of the `contrib` stores shown above. `NewMemoryStore` accepts the option for tests, but it has nothing to roll back. SQLite allows only one writer at a time, so with SQLite the task must take less time than the lease.
- The task cannot run or pause itself (`s.RunTask`, `s.PauseTask`) with the context of its own run. That call returns an error.

### Safe to repeat

A task that cannot run in a transaction must be able to run twice without harm. For example, delete the rows older than a date instead of the first thousand rows, or send requests with an idempotency key. `schedule.FromContext(ctx)` returns the current run. Its `Key()` identifies the occurrence as `<task>@<due time in UTC>`, for example `close-month@20270101T060000.000Z`. The key is the same in every attempt, so it works well as an idempotency key. The run also has `Number`, `Attempt`, `Trigger` (`schedule` or `manual`) and `Due`.

A task that must not run twice should use `schedule.Retries(0)`. With this option, nothing is repeated, not even a run that a dead replica left unfinished. The task then runs at most once.

Only one case allows two replicas to run the same task for a short time. It happens when a run ignores its context. Its replica lost the database and told the run to stop, but the run continued. With `InTransaction`, such a run cannot commit.

## When tasks run

`s.Cron(name, expression, fn)` takes the classic five cron fields: minute (0-59), hour (0-23), day of the month (1-31), month (1-12) and day of the week (0-7, where 0 and 7 are Sunday). Each field is `*`, a value, a range (`1-5`), a step (`*/15`, `10-50/5`) or a list of these (`1,15,30-40`). Months and days also accept their English names (`jan`, `mon`). The shortcuts `@hourly`, `@daily` (or `@midnight`), `@weekly`, `@monthly` and `@yearly` (or `@annually`) also work. As in every cron, when both the day of the month and the day of the week are restricted, a day that matches either of them counts. An expression that can never match, such as February 30, is rejected.

`s.Every(name, d, fn)` runs the task every `d`, with a minimum of one second. The exact moment within the interval depends on the task name, in whole seconds. This way, tasks with the same interval do not all start at the same time. The first run happens within `d`. Neither a deploy nor the duration of a run changes the pace. For a specific time of day, use `Cron`.

`s.Add(name, schedule, fn)` takes any `schedule.Schedule`. This is a type with a `Next(after time.Time) time.Time` method, which returns the zero time when there are no more occurrences. If the type also has a `String` method, a change in that text makes the task start afresh, in the same way as a change in a cron expression.

**Time zones.** Expressions use `SCHEDULE_TIME_ZONE` (UTC by default). A task can use its own zone with `schedule.TimeZone("Europe/Madrid")`, given by its IANA name. `Local` is rejected because it depends on the machine. Zone names work in container images that have no time zone database.

**Daylight saving time.** An occurrence in the hour that does not exist runs at the moment of the change. An occurrence in the hour that repeats runs once, the first time. Expressions that match every hour (`*/10 * * * *`) keep their real pace through both changes.

Changing the schedule of a task (its expression, interval or zone) makes the task start afresh. The same happens when you deploy a release that changes it. The next occurrence is then the first one of the new schedule. During a rolling deploy, replicas of both releases run at the same time.

## Options of a task

| Option | Default | |
|---|---|---|
| `Timeout(d)` | `SCHEDULE_TIMEOUT`, 1 hour | The context of the run ends when this time expires. If the task then returns an error, the run counts as `timeout`. A task that ignores its context keeps its place until it returns. After 30 more seconds, an error about it is logged. |
| `Retries(n)` | 2 | How many times a run that did not succeed is repeated, whether it was scheduled or run by hand. Retries stop if the next occurrence comes first. With 0, the task runs at most once. |
| `Backoff(d)` | 30 seconds | The wait before the first retry. Each following retry waits twice as long, up to 15 minutes (or up to `d`, if it is longer). A run that was interrupted by a shutdown, or that was lost, is repeated at once. |
| `InTransaction()` | | The task and the record of its end are committed together. Each occurrence changes the database [once or not at all](#once-in-the-database). |
| `StartWithin(d)` | | Skips the occurrences that could not start within `d` of their scheduled time, because no replica was running or all were busy. These occurrences are recorded as `skipped` instead of running late. It also drops the retries of a scheduled run that would start later than that. A dropped retry is not recorded as a run. |
| `TimeZone(name)` | `SCHEDULE_TIME_ZONE` | The zone of the task's cron expression. |
| `Description(text)` | | A description of what the task does, shown on the docs page. |

A scheduled run is not retried if it fails while its task is paused. It is also not retried if its task is paused while the run waits for a retry. When several tasks are due at once and there is no room for all of them, the tasks that have waited the longest start first.

## Settings

Read `schedule.Settings` together with the rest of the configuration.

| Variable | Default | |
|---|---|---|
| `SCHEDULE_TIME_ZONE` | `UTC` | The zone of the cron expressions, by its IANA name. |
| `SCHEDULE_INTERVAL` | `10s` | How often each replica reads the state, with one small query. Tasks start on time whatever this value is. It sets how long a run requested at another replica may take to start (1s to 1m). |
| `SCHEDULE_LEASE` | `1m` | How long a replica may go without answering before another replica repeats what it was running (at least 10s). |
| `SCHEDULE_TIMEOUT` | `1h` | The timeout of the tasks that do not set their own (at least 1s). |
| `SCHEDULE_MAX_RUNNING` | `10` | The number of tasks a replica runs at once (at least 1). The other tasks wait, or another replica takes them. |
| `SCHEDULE_HISTORY` | `100` | The number of runs kept for each task (1 to 10000). |
| `SCHEDULE_DISABLED` | `false` | This replica runs no tasks. It still shows them in the docs, and a run requested there goes to the other replicas. To run the tasks separately from the API, deploy the same image twice and turn this variable on in the API replicas. |

At shutdown, no new run starts. Runs in progress have the server's shutdown timeout to finish. Shortly before that timeout expires, their context ends. A run that returns at that point is recorded as `interrupted`, and another replica repeats it at once, unless the task has `Retries(0)`. If a run does not return in time, another replica repeats it when its lease ends.

While the database cannot be reached, no task starts. Each replica logs `schedule: reading or saving the state of the tasks failed; retrying` and tries again, waiting between one second and one minute.

Tasks share the pool of database connections with the requests. Take them into account when you size the pool (`DB_MAX_OPEN_CONNS`).

## The tables

The store keeps one row per task in `dovela_tasks`, and the latest runs of each task in `dovela_task_runs`. Times are stored as Unix milliseconds (`BIGINT`). `Migrate` creates the tables and does nothing if they already exist. Several replicas can call it at the same time. To create the tables with your own migrations, apply the statements returned by `Schema()`. Then give the service a database account without permission to change the schema. PostgreSQL, MySQL, SQL Server and SQLite are supported.

Two applications that share a database need separate tables: `tasks.New(db, tasks.Postgres, tasks.WithTables("billing.tasks", "billing.task_runs"))`. With GORM, the option comes from `contrib/sqldovela/tasks`: `tasks.New(db, sqltasks.WithTables(…))`, with that package imported as `sqltasks`. When you remove a task from the code, its row stays in the table. The row is harmless, and you can delete it. If you delete the row of a task that still exists, the task starts afresh. Its runs keep their numbers.

With GORM, the store's statements run on GORM's connection but outside its callbacks. For this reason, they do not appear in traces.

Keep the clocks of the replicas synchronized (NTP). Each replica uses its own clock to decide that a task is due.

## The page of the docs

With `dovela.WithTasks(s)`, the docs show a **Scheduled tasks** page at `DOCS_PREFIX/tasks`. The page shows the schedule of each task, its next and last runs, how long they took and their errors. It also shows which replica runs each task, identified by the host name followed by a random suffix. For the selected task, the page lists its last 50 runs. From this page, a reader can **run a task now**, in addition to its schedule, and **pause** it. A paused task keeps its schedule stopped until it is resumed, even across restarts and deploys. It can still be run by hand. Occurrences that were due while the task was paused do not run, and a run in progress continues. A request to run a task that is already running has no effect. Every action, including a refused one, is [audited](OBSERVABILITY.md#audit-log) as `docs.task_run`, `docs.task_pause` or `docs.task_resume`.

`DOCS_TASK_ROLES` limits the page to single sign-on readers who have one of the listed roles. Other readers receive `403`. If the variable is not set, every docs reader can use the page. In that case, the service logs a warning at startup when it runs in production or uses single sign-on.

Task errors are stored (their first 500 bytes) and shown on this page exactly as they were returned. Do not include secrets or personal data in them.

The same features are available in code through `dovela.TaskAdmin`: `s.ScheduledTasks(ctx)`, `s.TaskRuns(ctx, name, limit)`, `s.RunTask(ctx, name)` and `s.PauseTask(ctx, name, paused)`. They return `dovela.ErrTaskUnknown` for a name that does not belong to any task. `RunTask` returns `dovela.ErrTaskRunning` while the task is running. When `RunTask` and `PauseTask` are called inside a unit of work, they are part of it.

## Logs, traces and metrics

Each run is logged when it ends, with `task`, `run`, `run_id`, `trigger`, `due`, `attempt`, `outcome` and `duration`. The fields `error` and `retry_at` are added when they apply:

| Message | Level |
|---|---|
| `schedule: a task ended` | info: the run succeeded |
| `schedule: a task was interrupted; it will be repeated` | info |
| `schedule: a task failed; it will be retried` | warning |
| `schedule: a task failed; it waits for its next occurrence` | error |
| `schedule: a task was skipped` | warning (`StartWithin`) |

With [`contrib/oteldovela`](OBSERVABILITY.md):

```go
s := schedule.New(store, c.Schedule, schedule.WithLogger(svc.Logger), schedule.WithHooks(tel.ScheduleHooks()))
...
if err := tel.ObserveTasks(s); err != nil {
	return nil, err
}
```

Each run is a separate trace named `schedule <task>`. The trace contains the statements and calls that the run makes. It has the attributes `dovela.task`, `dovela.task.trigger`, `dovela.task.run_id`, `dovela.task.attempt` and `outcome`. A run that did not succeed marks its span as failed. With `schedule.Hooks` (`Started`, `Finished`), other code can observe the runs in the same way.

| Metric (Prometheus name) | |
|---|---|
| `dovela.schedule.runs` (`dovela_schedule_runs_total`) | Runs, by `dovela.task`, `outcome` (`success`, `failed`, `timeout`, `interrupted`, `lost`, `skipped`) and `dovela.task.retry` (whether the run will be repeated). |
| `dovela.schedule.run.duration` (`dovela_schedule_run_duration_seconds`) | How long the runs took, by `dovela.task` and `outcome`. |
| `dovela.schedule.last_success_age` (`dovela_schedule_last_success_age_seconds`) | Seconds since the task last succeeded. Absent until the task succeeds for the first time. |
| `dovela.schedule.delay` (`dovela_schedule_delay_seconds`) | Seconds the task is late to start. 0 when the task is not due or is running. |
| `dovela.schedule.paused` (`dovela_schedule_paused`) | 1 while the task is paused. |

Set an alert on `dovela.schedule.last_success_age`, with a threshold for each task. For a daily task, use 26 hours. The value grows whatever the cause. The task may fail, be paused, or have no replica running it. Every replica reads the last three metrics from the database, so aggregate them with `max`. Do not use `sum`.

## Testing

Test the function of a task like any other use case. To check the registration (names, expressions and zones) without a database, use this code:

```go
s := schedule.New(schedule.NewMemoryStore(), schedule.Settings{})
registerTasks(s, history)
if err := s.Err(); err != nil {
	t.Fatal(err)
}
```

`schedule.ParseCron(expression, location)` returns a schedule. Its `Next` method tells when the schedule would run.
