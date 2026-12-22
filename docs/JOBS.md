# Background jobs

**English** · [Español](es/JOBS.md)

`contrib/sqldovela/queue` keeps a queue of jobs in the application's own database. `contrib/gormdovela/queue` provides the same queue for GORM. Examples of jobs are sending an email, building a report or calling a slow partner service. A request adds the job to the queue and returns its response. A replica runs the job shortly afterwards and retries it if it fails. You do not need to deploy a broker.

The queue is a [messaging](TRANSPORTS.md#messaging-outbox-relay-and-consumer) broker that stores its messages in a table. For this reason, the consumer, the retries, the dead letters, their page in the documentation and the metrics are the same as with Kafka. The queue is optional. An application that does not use it gets no additional table or dependency.

| You want | Use |
|---|---|
| Work that this application does after the request, or later | This queue |
| To notify other applications, or several consumers, about what happened | The [outbox](TRANSPORTS.md#messaging-outbox-relay-and-consumer), with a broker |
| Work done at set times | [Scheduled tasks](SCHEDULING.md), which can publish jobs to this queue |

## Getting started

```go
import (
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/queue" // or contrib/sqldovela/queue
	sqlqueue "github.com/LautaroTiamat/dovela/contrib/sqldovela/queue"
	"github.com/LautaroTiamat/dovela/messaging"
)

type Config struct {
	dovela.Settings
	DB    postgres.Settings
	Pool  gormdovela.Settings
	Queue sqlqueue.Settings // QUEUE_*
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	db, err := gormdovela.Setup(svc, c.DB.Dialector(c.Name), c.Pool)
	if err != nil {
		return nil, err
	}

	// With database/sql: queue.New(db, queue.Postgres, c.Queue, queue.WithLogger(svc.Logger))
	jobs, err := queue.New(db, c.Queue, sqlqueue.WithLogger(svc.Logger))
	if err != nil {
		return nil, err
	}
	if err := jobs.Migrate(svc.Context()); err != nil { // or apply jobs.Schema() with your migrations
		return nil, err
	}

	invoices := app.NewInvoiceService(repo.NewInvoiceRepository(db), mail, jobs)
	worker, err := messaging.NewConsumer(jobs, "shop", []messaging.Route{
		{Topic: "invoice.send", Handle: messaging.HandleJSON(invoices.Send)},
	}, messaging.WithInbox(jobs), messaging.WithConsumerLogger(svc.Logger))
	if err != nil {
		return nil, err
	}

	svc.Use(
		dovela.WithTransport(worker), // the jobs start and stop with the server
		dovela.WithDeadLetters(messaging.DeadLetterConsole(jobs, "invoice.send")), // the page of the docs, optional
	)
	return dovelagen.New(dovelagen.Deps{Invoices: invoices}, svc.Options()...)
}
```

`sqlqueue.New` takes a `*sql.DB` and the dialect: `sqlqueue.Postgres`, `sqlqueue.MySQL`, `sqlqueue.SQLServer` or `sqlqueue.SQLite`. The GORM version of `queue.New` takes a `*gorm.DB` and reads the dialect from its dialector. Its options (`WithLogger`, `WithTable`) and its settings are those of `contrib/sqldovela/queue`. Both functions return the same `*sqlqueue.Queue`.

The use case depends on a port that the queue implements. It publishes the job **within the transaction of its changes**:

```go
type Jobs interface {
	Publish(ctx context.Context, msgs ...messaging.Message) error
}

func (s *InvoiceService) Create(ctx context.Context, in NewInvoice) error {
	return s.tx.WithinTx(ctx, func(ctx context.Context) error {
		id, err := s.invoices.Create(ctx, in)
		if err != nil {
			return err
		}
		m, err := messaging.NewMessage("invoice.send", SendInvoice{ID: id})
		if err != nil {
			return err
		}
		return s.jobs.Publish(ctx, m)
	})
}

// Send is the job.
func (s *InvoiceService) Send(ctx context.Context, in SendInvoice) error { ... }
```

The job exists only if the transaction commits, and a commit always creates the job. A [simulation](DATABASES.md#simulations) publishes nothing.

As with any broker, a route can also name an API `Operation` instead of a function.

## What it guarantees

- **No job is lost.** The job is stored in the database from the moment the change commits until its work is done. If the replica that runs it stops, another replica takes the job when its lease expires (`QUEUE_LEASE`, one minute).
- **Changes that a job makes in the database happen once.** With `messaging.WithInbox(jobs)`, the job runs in a transaction that also removes it from the queue. Either both commit or neither does. A failure, a panic or a stopped process leaves nothing half done and nothing done twice.
- **Only one replica runs a job at a time.** While the job runs, the lease is renewed each time a fifth of it has passed, however long the job takes. A replica that loses contact with the database cancels its jobs when three quarters of the lease have passed. This happens before other replicas can take those jobs. If a job continues anyway, its transaction cannot commit.

**Actions outside the database happen at least once.** No queue can change this. For example, if the process stops after the mail server accepted the email but before the transaction commits, the job runs again. When the other system accepts an idempotency key, as payment providers do, pass the message ID as that key. The ID is the same in every attempt. To get the ID, use a `Handle` that receives the `messaging.Message`.

Two notes about `WithInbox(jobs)`:

- The transaction stays open while the job runs. For a job that takes minutes, or that spends most of its time on a network call, do not use the inbox. The job then runs outside any transaction and may be repeated in full. Make such a job idempotent, or have it open its own short transactions.
- The inbox requires the default isolation level of the database. With `REPEATABLE READ` in PostgreSQL or `SNAPSHOT` in SQL Server, a job that takes longer than a fifth of the lease could not commit. SQLite allows only one writer at a time, so a running job blocks every other write. Keep jobs short on SQLite.

The queue can act as the inbox only for its own consumer. If you give it to another consumer, `Once` returns an error.

Jobs have no order. Several jobs run at the same time, and a job that fails waits while the others continue.

## Publishing

- `jobs.Publish(ctx, msgs...)` runs the jobs as soon as possible. A replica that publishes jobs starts them within milliseconds of the commit. An idle replica checks the queue every `QUEUE_INTERVAL`.
- `jobs.PublishAt(ctx, at, msgs...)` runs the jobs at a given time, for example a reminder in 24 hours. A time in the past means as soon as possible.
- `jobs.Cancel(ctx, ids...)` removes from the queue the jobs that are still waiting, either for their time or for another attempt. It returns the number of jobs removed. A typical use is the reminder of an invoice that was paid. It does not remove jobs that are running or dead letters.

All three methods use the unit of work of `ctx`, if there is one. As the outbox does, `Publish` and `PublishAt` set the `ID` and `Time` of the messages that do not have them. They also add the request ID of `ctx` as the `X-Request-Id` header, so the logs of the job can be traced back to the request. Every message needs a topic. When a call contains more than 200 messages and `ctx` has no transaction, the messages are stored in a transaction of their own.

**Unique jobs.** If a job has the same ID as a job that is already in the queue (waiting, running or dead), it is skipped without an error. If you use your own ID, such as `"reminder-" + invoiceID`, publishing the job twice runs it only once. The ID becomes available again when the job ends. An ID can have at most 100 bytes.

**From a scheduled task.** A task that publishes many jobs should use [`schedule.InTransaction()`](SCHEDULING.md#once-in-the-database). Each occurrence of the task then publishes the jobs exactly once:

```go
s.Cron("remind", "0 9 * * *", func(ctx context.Context) error {
	return reminders.PublishAll(ctx) // one job for each customer
}, schedule.InTransaction())
```

## Failures

| What the job returns | What happens |
|---|---|
| `nil` | The job is removed from the queue. |
| An error | The job waits `QUEUE_RETRY_DELAY` before the next attempt. The wait doubles after each failure, up to `QUEUE_MAX_RETRY_DELAY`. A random extra of up to a quarter is added, so that jobs that failed together do not retry together. |
| A `fault` error with `WithRetryAfter(d)` | The same as an error, but the job waits at least `d`. |
| `messaging.Permanent(err)`, or a `fault` error without `RetryAfter` whose kind blames the job. This covers every kind except internal, rate limited and unavailable, for example invalid, not found or conflict. | The job goes to the dead letters immediately. With `messaging.HandleJSON`, the same happens to a payload that is not valid JSON for its type. |
| An error on attempt `QUEUE_MAX_ATTEMPTS` | The job goes to the dead letters. |
| A panic, or more than `QUEUE_TIMEOUT` | The same as an error. The process keeps running. |
| The process stops | Another replica runs the job when its lease expires. After `QUEUE_MAX_ATTEMPTS` attempts plus three more, the job goes to the dead letters without running. This prevents a job that crashes the process from doing so indefinitely. |

Dead letters stay in the table until someone requeues or discards them, or until `QUEUE_DEAD_RETENTION` has passed. You can requeue or discard them from [the documentation page](TRANSPORTS.md#the-dead-letters-page) or in code (`Requeue`, `Discard`). A requeued job runs as soon as possible, with its full number of attempts again. The last error (its first 500 characters) is stored and shown on that page. Do not include secrets or personal data in error messages.

During shutdown, no new job starts. Jobs in progress have the shutdown timeout of the server to finish. The shutdown does not cancel their context. If a job does not finish in time, another replica repeats it when its lease expires.

While the database is unreachable, a consumer logs `queue: taking jobs failed; retrying` and tries again. The wait doubles each time, up to 30 seconds. The consumer also keeps trying if the database is unavailable at startup.

## Settings

| Variable | Default | |
|---|---|---|
| `QUEUE_INTERVAL` | `1s` | How often an idle replica checks the queue. Each check is one small query per topic (at least 10ms). |
| `QUEUE_CONCURRENCY` | `10` | The number of jobs that each consumer runs at the same time (1 to 256). |
| `QUEUE_LEASE` | `1m` | How long a replica can go without responding before another replica repeats its jobs (at least 1s). |
| `QUEUE_TIMEOUT` | `15m` | The context of a job ends after this time (at least 1s). |
| `QUEUE_RETRY_DELAY` | `10s` | The wait after the first failure. It doubles after each failure (at least 10ms). |
| `QUEUE_MAX_RETRY_DELAY` | `1h` | The longest wait between attempts (at least 10ms, and never less than `QUEUE_RETRY_DELAY`). |
| `QUEUE_MAX_ATTEMPTS` | `10` | The number of attempts before a job goes to the dead letters (at least 1). With the default values, this takes about an hour and a half. |
| `QUEUE_DEAD_RETENTION` | `0` | Dead letters older than this value are deleted. 0 keeps them. The consumer of each topic checks every minute, or every tenth of this value if that is shorter. |

**Connections.** Jobs share the connection pool with requests. With the inbox, each job holds a connection while it runs. Keep `DB_MAX_OPEN_CONNS` above `QUEUE_CONCURRENCY` plus the connections that requests need. Keep `DB_MAX_IDLE_CONNS` at least equal to `QUEUE_CONCURRENCY`. Otherwise, connections are opened and closed constantly.

**Slow jobs.** The topics of a consumer share its slots and take turns. A topic with a long backlog therefore does not stop the other topics. However, slow jobs can fill every slot. Give slow jobs a consumer of their own, with a second `queue.New` that has its own `Concurrency` and uses the same table.

**Replicas dedicated to jobs.** Deploy the same image twice. Register the consumer only where one of your own settings enables it. Replicas without the consumer can still publish jobs.

## The table

The `dovela_queue` table holds one row per job. The row is deleted when the job ends. The table has an index named after it (`dovela_queue_due`). `Migrate` creates the table and the index, and does nothing if they already exist. Several replicas can call it at the same time. To create them with your own migrations, apply the statements of `Schema()`. PostgreSQL, MySQL, SQL Server and SQLite are supported. If two applications share a database, each one needs its own table, for example `queue.WithTable("billing.queue")`.

Each topic has a single consumer group. The same `Queue` rejects a second group for the same topic. If you need two different actions, publish two jobs. The group only identifies the consumer in the logs and in the dead letters.

Leases and delays use the clocks of the replicas. Keep the clocks synchronized with NTP, within a few seconds of each other.

With GORM, the statements of the queue run on the GORM connection but outside its callbacks. For this reason, they do not appear in traces. Their errors are still those of `gormdovela` (`ErrUnavailable`, `ErrTransactionConflict`).

Do not pass `messaging.WithSigning` to the consumer of the queue. The jobs in the queue are not signed, because anyone who can write to that table can also write to the rest of your data.

**Capacity.** In the tests of this repository, two processes with 16 slots each processed several thousand empty jobs per second on PostgreSQL and MySQL, and about two thousand on SQL Server, all on one machine. The database is the limit, and it is the same database that your application uses. For tens of thousands of jobs per second, or for many consumers of the same events, use a broker. The code of the consumers stays the same.

## Metrics

With [`contrib/oteldovela`](OBSERVABILITY.md):

```go
worker, err := messaging.NewConsumer(jobs, "shop", routes, messaging.WithInbox(jobs), messaging.WithConsumerHooks(tel.ConsumerHooks()))
err = tel.ObserveQueue(jobs)
err = tel.ObserveDeadLetters(jobs, "invoice.send")
```

Each job has its own trace, named `process <topic>`. The trace includes the statements and the calls that the job makes.

| Metric (Prometheus name) | |
|---|---|
| `dovela_messaging_queue_oldest_age_seconds` | The delay of the job that has waited the longest. The value is 0 when there are no jobs. Set an alert on this metric. It keeps growing when the consumers cannot keep up or are down. |
| `dovela_messaging_queue_pending`, `dovela_messaging_queue_failed` | Jobs that are waiting or running, including delayed jobs, and dead letters. |
| `dovela_messaging_handled_total`, `dovela_messaging_handle_duration_seconds`, `dovela_messaging_dead_letters…` | The same as [with any broker](TRANSPORTS.md#metrics). |

Every replica reports the same queue. For this reason, aggregate the gauges with `max` instead of `sum`.
