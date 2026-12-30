# Observability: logs, health, traces and metrics

**English** · [Español](es/OBSERVABILITY.md)

Every Dovela service writes structured logs and answers health probes without extra setup. The framework also records the structure of each request. This includes the endpoint, the handler, each port call with its layer, and each SQL statement. The `contrib/oteldovela` package exports this information with [OpenTelemetry](https://opentelemetry.io), so that traces and metrics reach the backend you use. Traces and metrics are optional and are turned off by default.

- [Logs](#logs)
- [Health and readiness](#health-and-readiness)
- [Turning on traces and metrics](#turning-on-traces-and-metrics)
- [What is exported](#what-is-exported)
- [What is never exported](#what-is-never-exported)
- [Variables](#variables)
- [Recipes](#recipes)
- [Your own exporter](#your-own-exporter)
- [Audit log](#audit-log)

## Logs

Dovela writes logs with `log/slog`. `dovela.Run` builds the logger from the settings below. It writes to standard output, makes the logger the `slog` default and passes it to the start function as `svc.Logger`. If you do not use `Run`, build the logger with `settings.Logger(w)` and pass it with `dovela.WithLogger(l)`. A server without `WithLogger` uses `slog.Default()`.

| Variable | Field of `dovela.Settings` | Default | |
|---|---|---|---|
| `LOG_LEVEL` | `Log.Level` | `info` | The lowest level that is written: `debug`, `info`, `warn` or `error`. `debug` is not allowed in production. |
| `LOG_FORMAT` | `Log.Format` | `json` | `json` (one JSON object per line) or `text` (`key=value` pairs). |
| `AUDIT_LOG` | `Log.Audit` | `false` | Turns on the [audit log](#audit-log). |
| `AUDIT_USER_AGENT` | `Log.AuditUserAgent` | `false` | Adds the client's `User-Agent` to the audit records (`user_agent`). |

Every record includes `service` (`APP_NAME`, when it is set), `version` (`APP_VERSION`, `dev` by default) and `env` (`APP_ENV`). While [traces](#turning-on-traces-and-metrics) are on, the records written during a request also include `trace_id` and `span_id`.

The framework never writes request or response bodies, headers, query strings, API keys or tokens to the log. The one exception is the `User-Agent` in audit records, and only with `AUDIT_USER_AGENT=true`.

### The access log

One record is written for each request when its response ends. The record has the message `request`:

```json
{"time":"2026-12-15T10:04:05.123Z","level":"INFO","msg":"request","service":"shop","version":"1.4.2","env":"production",
 "method":"GET","path":"/api/v1/books/42","route":"books.get","status":200,"bytes":312,"duration_ms":3.214,
 "ip":"203.0.113.7","request_id":"8f2c…","auth":"apikey","subject":"apikey:billing"}
```

| Field | |
|---|---|
| `method`, `path` | The HTTP method and the path, without the query string. |
| `route` | The endpoint ID (`books.get`). It is empty when no route matched. |
| `status` | The status of the response. It is `499` when the client disconnected before it received a response. |
| `bytes` | The size of the response body. |
| `duration_ms` | The time the request took, in milliseconds. |
| `ip` | The client address. It takes `HTTP_TRUSTED_PROXIES` into account. |
| `request_id` | The `X-Request-ID` of the request, if it has up to 64 characters and they are letters, digits, `-`, `_` or `.`. Otherwise, a new ID of 24 hexadecimal digits. The response returns it in `X-Request-ID`, and problem documents include it in `request_id`. |
| `auth`, `subject` | How the caller authenticated (`apikey`, `bearer`) and who the caller is. They are absent for anonymous requests. |
| `auth_error` | The reason the credentials were rejected (`expired API key apikey:billing`, `missing scope orders:write`…). It never contains the credential itself. |
| `client_cert` | The subject of the client certificate that the connection presented and the server verified, such as `CN=billing,O=Example`. It appears only with [client certificates](CONFIGURATION.md#client-certificates). It is an identity, like `subject`, and it is cut to 256 bytes. |
| `limit` | The limit that refused the request with `429`, when the server uses `HTTP_MAX_IN_FLIGHT_PER_CLIENT`, `//dovela:ratelimit` or `dovela.WithCallerRateLimits`: `ip` and `caller` for the limits of the server, `endpoint_ip` and `endpoint_caller` for those of the endpoint, and `in_flight` for `HTTP_MAX_IN_FLIGHT_PER_CLIENT`. |
| `transport` | `grpc`, `messaging` or `websocket` for calls that did not arrive as an HTTP request ([Transports](TRANSPORTS.md), [WebSockets](REALTIME.md#websockets)). It is absent for HTTP. |
| `events`, `stream_end`, `messages` | For [event streams and WebSockets](REALTIME.md#logs-metrics-and-tools): the events sent, the reason the stream ended and the messages received. |

The level of the record shows how the request ended:

- `INFO`: successful requests, redirects and `499`. A `499` means that the client disconnected, which is not a problem with the request.
- `WARN`: `4xx` responses, and the `501` responses of a `fault.NotImplemented` error (an operation that the deployment does not offer). It also covers three kinds of `503` response. These are requests shed under load (`overloaded`), requests rejected by an open circuit breaker (`dependency_unavailable`) and tokens that cannot be verified while the identity provider is unavailable (`auth_unavailable`). These responses are expected while the condition lasts.
- `ERROR`: any other `5xx`, including a `501` that a handler writes itself.

With `LOG_LEVEL=warn`, successful requests are not logged. Health checks (`/healthz`, `/readyz`) and simulations from the docs are never logged.

**Your own fields.** `dovela.LogAttrs` adds fields to the record of the current request. They come after the fields of the table:

```go
// ListOrders lists the orders of a tenant.
func (h *OrderHandler) ListOrders(ctx context.Context, in ListOrdersInput) ([]Order, error) {
	orders, err := h.orders.List(ctx, in.Tenant)
	if err != nil {
		return nil, err
	}
	dovela.LogAttrs(ctx, slog.String("tenant", in.Tenant), slog.Int("orders", len(orders)))
	return orders, nil
}
```

The record of that request ends with `"tenant":"acme","orders":42`. These rules apply:

- A request keeps at most 16 fields, in the order in which their keys were first added. The same key again, in any letter case, replaces its value.
- A key has 1 to 64 characters, which are letters, digits, `_`, `.` or `-`. It cannot be a field that Dovela, `log/slog` or `Settings.Logger` write: the fields of the table, `time`, `level`, `msg`, `source`, `error`, `code`, `limit`, `trace_id`, `span_id`, `service`, `version` and `env`. It cannot be `timestamp`, `severity` or `message` either, which are the names that log collectors give to the time, the level and the message. These names are refused in every spelling that log stores treat as the same field: in any letter case, and with or without `_`, `-` and `.` (`requestId`, `Request-ID`, `request.id`). A key that starts with one of these names and a dot (`status.code`) is refused too. A handler therefore cannot change what the record says about the status, the caller or the address.
- A value is a string, a number, a boolean, a duration or a time. A string is cut to 256 bytes. A `slog.LogValuer` is resolved first. Groups and other values are left out.
- A field that breaks a rule is left out. The first time this happens in a process, a `DEBUG` record names the key and the reason, never the value.

The function does nothing outside a request, and it is safe to call from several goroutines of a request. Each message of a WebSocket is a request of its own, with its own fields. The fields reach the access log only. Observers, traces, metrics and the audit log do not receive them. Do not add credentials, or personal data that your logs may not keep.

### Other records

| Message | Level | |
|---|---|---|
| `dovela: request failed` | `ERROR` | A `5xx` response, with `route`, `status`, `error` and `request_id`. The `error` field holds the internal cause, which the client never sees. The errors `overloaded`, `dependency_unavailable` and `auth_unavailable` are logged instead as `dovela: request refused`, at `DEBUG` level. |
| `dovela: operation not offered` | `DEBUG` | A `fault.NotImplemented` error (`501`), with `route`, `code`, `error` (the cause, if the fault wraps one) and `request_id`. |
| `dovela: error extensions left out` | `DEBUG` | An error whose [extensions](CONVENTIONS.md#error-extensions) broke the rules, with `code`, `names` and `request_id`. |
| `dovela: panic` | `ERROR` | A handler panicked. The record includes `panic`, `request_id`, `route` and `stack`. The client receives `500 internal_error`. |
| `dovela: client canceled the request` | `DEBUG` | The client disconnected before an error response could be sent. |
| `dovela: readiness check failed` | `WARN` | A [readiness check](#health-and-readiness) failed. The record includes `check` and `error`. |
| `dovela: listening`, `dovela: shutting down` | `INFO` | The server started (`addr`, `tls`, `app`, `endpoints`) or is stopping. |
| `dovela: memory guard on` | `INFO` | The [memory guard](RESILIENCE.md#memory) at startup, with the limit and the caps it chose. |
| `docs action` | `INFO` | An action in the docs UI (sign-in, send, simulation…) while the audit log is off. When the audit log is on, the action is written as an [audit record](#audit-log) instead. |

At startup, the framework also warns about settings that are allowed but risky, such as production without TLS or a trusted proxy. Integrations begin their messages with their name (`oteldovela:`, `live:`).

## Health and readiness

Every server answers two probes. They are handled before the application's routes, and rule [DOV112](RULES.md) rejects routes on these paths:

| Request | Answer |
|---|---|
| `GET /healthz` | Liveness. It returns `200` with `{"status":"ok"}` while the process serves requests. It checks nothing else. |
| `GET /readyz` | Readiness. It runs the checks and returns `200` with `{"status":"ok","checks":[{"name":"database","status":"ok"}]}`. If a check fails, it returns `503` with `"status":"unavailable"`, and each failed check shows `"failed"`. Without checks, it returns `{"status":"ok"}`. |

- The probes need no credentials and answer any `Host`, even when `HTTP_ALLOWED_HOSTS` is set. They are not rate limited, and neither `HTTP_MAX_IN_FLIGHT` nor the memory guard holds them back. This prevents the orchestrator from restarting a service that is busy but healthy. The probes are not logged, traced or audited.
- `/readyz` reports the names of the checks that failed, but never their errors. The errors are written to the log.
- The checks run at the same time, and each one has up to 3 seconds (`HTTP_READY_TIMEOUT`). This time must be shorter than `HTTP_WRITE_TIMEOUT`, because the answer of `/readyz` cannot be written after it. A check fails if it panics or if it has not returned within that time. This can happen, for example, with a driver that waits for a server that stopped responding. The server does not wait for that check and does not start it again until it returns. The results are reused for 1 second (`HTTP_READY_CACHE`). Requests that arrive while the checks run wait for that run. As a result, frequent probes cannot overload a database. The probes need no credentials, so this time cannot be set under 100 ms.
- With [client certificates](CONFIGURATION.md#client-certificates), `GET` and `HEAD` on both probes are answered without a certificate.
- `Server.Ready(ctx)` runs the same checks for a transport that has its own health protocol, such as the [gRPC health service](TRANSPORTS.md). It shares a run that is in progress, but it never reuses an older result.

Add a check with `dovela.WithHealthCheck(name, fn)`. `gormdovela.Setup` and `sqldovela.Setup` add a `database` check. `oidcdovela` adds an `oidc` check, which fails until the provider's keys are loaded. The following example adds a check of your own:

```go
svc.Use(dovela.WithHealthCheck("pricing", func(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://pricing:8080/healthz", nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("pricing answered %d", res.StatusCode)
	}
	return nil
}))
```

A failing check takes the replica out of service for every endpoint. Check only what the service cannot work without. For a dependency that only some endpoints use, a [circuit breaker](RESILIENCE.md) is a better choice.

In Kubernetes:

```yaml
livenessProbe:
  httpGet: { path: /healthz, port: 8080 }
readinessProbe:
  httpGet: { path: /readyz, port: 8080 }
  periodSeconds: 5
```

Some containers have no shell or curl for a health check. In that case, the binary built with `dovela.Run` can probe itself. The command `/app/api healthcheck` exits with 0 when `/healthz` returns `200` within 3 seconds. It uses the port set in `HTTP_PORT`, and it uses HTTPS when `HTTP_TLS_CERT_FILE` is set. See [What Run does](CONFIGURATION.md#what-run-does).

## Turning on traces and metrics

```sh
go get github.com/LautaroTiamat/dovela/contrib/oteldovela
```

Add the settings to your configuration. Then call `Setup` first in the start function, so that the logs written afterwards include the trace ID:

```go
type Config struct {
	dovela.Settings
	DB        sqlserver.Settings
	Pool      gormdovela.Settings
	Telemetry oteldovela.Settings // OTEL_TRACES_EXPORTER, OTEL_METRICS_EXPORTER…
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	tel, err := oteldovela.Setup(svc, c.Telemetry)
	if err != nil {
		return nil, err
	}
	db, err := gormdovela.Setup(svc, c.DB.Dialector(c.Name), c.Pool)
	if err != nil {
		return nil, err
	}
	if sqlDB, err := db.DB(); err == nil {
		_ = tel.ObservePool("main", sqlDB) // pool metrics; does nothing while metrics are off
	}
	return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
}
```

Then choose the exporters with environment variables. You do not need to regenerate any code. The generated code already opens a span around every handler and every port call.

```sh
OTEL_TRACES_EXPORTER=otlp                              # traces over OTLP
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector:4318 # where to
OTEL_METRICS_EXPORTER=prometheus                       # metrics at :9464/metrics
```

When both exporters are set to `none` (the default), `Setup` does nothing. It returns a `*Telemetry` whose methods do nothing, and a request costs the same as before. Otherwise, `Setup` does the following:

- It starts the exporters, with the service name, version and environment as resource attributes, and logs `oteldovela: telemetry on`.
- It registers an observer for every request (`dovela.WithObserver`).
- It adds `trace_id` and `span_id` to `svc.Logger` while traces are on.
- It sets the global OpenTelemetry providers and propagator. Libraries that use them, such as an instrumented HTTP client, then join the traces. The propagator writes the formats of `OTEL_PROPAGATORS` (see [other trace formats](#other-trace-formats)).
- It flushes pending data when the service stops, within 5 seconds.

To measure messaging, scheduled tasks and connection pools, pass them to the `*Telemetry` that `Setup` returns. Use `tel.RelayHooks()`, `tel.ConsumerHooks()`, `tel.ObserveOutbox`, `tel.ObserveQueue`, `tel.ObserveDeadLetters`, `tel.ScheduleHooks()`, `tel.ObserveTasks` and `tel.ObservePool`. The pages on [Transports](TRANSPORTS.md#metrics), [background jobs](JOBS.md#metrics) and [scheduled tasks](SCHEDULING.md#logs-traces-and-metrics) show where each one is used.

## What is exported

Names follow the OpenTelemetry semantic conventions. Dashboards built for those conventions therefore work without changes.

### Traces

Each request produces one trace:

```
GET /api/v1/books/{id}            server   http.route, http.response.status_code, dovela.endpoint, dovela.request_id
└─ BookHandler.Get                internal dovela.layer=inbound
   └─ Catalog.Get                 internal dovela.layer=application
      └─ BookRepository.Get       internal dovela.layer=outbound
         └─ SELECT books          client   db.system.name, db.operation.name, db.collection.name, db.query.text
```

| Span | Kind | Name | Attributes |
|---|---|---|---|
| Request | server | The method and the route (`GET /api/v1/books/{id}`). Only the method when no route matched. | `http.request.method` (`_OTHER` for unknown methods), `url.path` (unless `OTEL_DOVELA_OMIT_URL_PATH=true`), `url.scheme`, `http.route`, `http.response.status_code`, `dovela.endpoint`, `dovela.request_id`, `dovela.error.code`, `error.type` (with `5xx`), `dovela.transport`. Streams also have `dovela.stream.end`, `dovela.stream.events` and `dovela.stream.messages`. |
| Handler or port call | internal | The component (`BookRepository.Get`) | `dovela.layer`, `code.function.name`, `dovela.error.code`, `error.type`, and the attributes set with `Span.Set` |
| SQL statement | client | The operation and the tables (`SELECT books`) | `db.system.name` (`microsoft.sql_server`, `postgresql`, `mysql`, `sqlite`, `other_sql`), `db.operation.name`, `db.collection.name` (the first table), `db.query.text`, `db.response.returned_rows` (for `SELECT`), `error.type=database_error` |
| Consumed message, with `ConsumerHooks` | consumer | `process <topic>` | `messaging.destination.name`, `messaging.operation.type=process`, `messaging.message.id`, `dovela.messaging.attempt`, `outcome` |
| Run of a scheduled task, with `ScheduleHooks` | internal | `schedule <task>`, in a separate trace | `dovela.task`, `dovela.task.trigger`, `dovela.task.run_id`, `dovela.task.attempt`, `outcome` |

- The server span continues the caller's trace when the request has a trace header in a format listed in `OTEL_PROPAGATORS` (by default, the W3C `traceparent` header). A consumed message continues the trace given in its `traceparent` header.
- A domain error (`book_not_found`) is an expected outcome. The span receives `dovela.error.code` but is not marked as failed. Unexpected errors, timeouts and `5xx` faults are marked as failed, with `error.type`. A `501` marks the request span as failed, as the HTTP conventions require, but not the handler and port spans. If a feature is off on purpose, leave `http.response.status_code=501` out of the alerts on failed requests. A consumed message is marked as failed unless it was acknowledged. A task run is marked as failed unless it succeeded.
- When a circuit breaker changes state, it adds the event `circuit_breaker.state_change` to the span of the call that caused the change.
- To create your own spans, call `ctx, span := trace.Start(ctx, trace.LayerDomain, "Pricing.Quote")` from the package `github.com/LautaroTiamat/dovela/trace`. Then call `span.Set(key, value)` to add an attribute, and `span.End(err)` to end the span. Attribute values are formatted with `fmt` and cut to 512 bytes. When nothing records the spans, each one costs a single context lookup.
- Health checks, the docs and simulations are not traced.
- Calls from another transport, such as gRPC or messaging, are traced and measured like HTTP requests (see [Transports](TRANSPORTS.md)). The same applies to the messages of a [WebSocket](REALTIME.md#websockets). They carry the attribute `dovela.transport` (`grpc`, `messaging`, `websocket`). HTTP requests do not have this attribute, so their series do not change.

### Other trace formats

`OTEL_PROPAGATORS` lists the formats in which the server span reads the trace of the caller. The default, `tracecontext`, is the W3C `traceparent` header. Two more values read the B3 headers of Zipkin, which some proxies and service meshes send:

| Value | Reads | Writes |
|---|---|---|
| `b3` | The `b3` header and the `X-B3-*` headers | The `b3` header |
| `b3multi` | The same headers | `X-B3-TraceId`, `X-B3-SpanId` and `X-B3-Sampled` |

The server span reads the headers of the listed formats on every request. The global propagator that `Setup` sets writes them: an instrumented client uses it for the calls that your code makes.

- **Several formats.** When a request has valid headers of more than one listed format, the last format in the list wins. With `tracecontext,b3` the B3 headers decide, and with `b3,tracecontext` the `traceparent` header decides. Headers that are missing or not valid leave the earlier format in place. Every listed format is written, and all of them carry the same trace ID, span ID and sampling decision. `tracestate` belongs to the W3C context, so it is not kept when the B3 context wins.
- **What is read from B3.** Only the trace ID, the span ID and whether the trace is sampled. A trace ID of 64 bits is filled with zeros to 128 bits. Headers that do not hold a valid trace ID and span ID are ignored, and the request starts a new trace.
- **Sampling.** B3 gives a caller the same say over sampling as `traceparent`, and no more. The debug flag (`b3: …-d`, `X-B3-Flags: 1`) is read as sampled, and it is not sent on as debug. A context without a sampling decision is read as not sampled. With traces on, what goes to the next service is always the decision of the sampler of this service. A caller therefore cannot make the services behind this one record a trace that this one dropped. With only metrics on, this service has no sampler: the IDs and the sampling decision of the caller pass through, as they do with `traceparent`. Without a trace, no B3 header is written.
- **Other transports.** B3 headers that arrive as gRPC metadata are read in the same way. The trace of a message is always read from its W3C `traceparent` header, whatever `OTEL_PROPAGATORS` says. With traces on, a function route (`Route.Handle`) of a consumer with `ConsumerHooks` therefore continues the trace of its message, whatever the list holds. A route to an operation continues it only when `tracecontext` is in the list, because the operation reads the header as any request does. With `OTEL_PROPAGATORS=b3` alone, such an operation starts a new trace.
- **Browsers.** A page on another origin cannot send `traceparent` or the B3 headers, because Dovela does not list them among the headers that CORS allows.

For any other format, such as AWS X-Ray, Jaeger or OpenTracing, add a propagator in code. `Settings.ExtraPropagators` takes any `propagation.TextMapPropagator` of OpenTelemetry: one of another module, or one that you wrote. No environment variable fills this field.

```go
// own is the propagator of the other format.
c.Telemetry.ExtraPropagators = append(c.Telemetry.ExtraPropagators, own)
tel, err := oteldovela.Setup(svc, c.Telemetry)
```

The extra propagators come after those of `OTEL_PROPAGATORS`. They therefore win over them, and they also apply with `OTEL_PROPAGATORS=none`. Nil entries and nil pointers are ignored. A panic in an extra propagator does not stop the request. The call continues without that format, and an error in the log names the type of the propagator, at most once a minute. The error never includes header values. Dovela does not check what an extra propagator reads or writes. Treat it with the same care as `baggage`: a propagator that forwards data of the caller (`uberctx-*`, `ot-baggage-*`) sends that data to every service that your code calls.

### Metrics

| Metric | Type | Unit | Attributes | Recorded |
|---|---|---|---|---|
| `http.server.request.duration` | histogram | `s` | `http.request.method`, `http.route`, `http.response.status_code`, `dovela.error.code`, `error.type`, `dovela.transport` | For every request. Not for [event streams](REALTIME.md) or WebSocket connections, because their duration is the time the client stayed connected. |
| `http.server.active_requests` | up-down counter | `{request}` | `http.request.method` | Requests in progress, including open streams. |
| `dovela.operation.duration` | histogram | `s` | `dovela.layer`, `dovela.component`, `dovela.error.code`, `error.type` | For every handler and port call. |
| `db.client.operation.duration` | histogram | `s` | `db.system.name`, `db.operation.name`, `db.collection.name`, `error.type` | For every SQL statement. |
| `dovela.circuit.transitions` | counter | `{transition}` | `dovela.port`, `dovela.circuit.from`, `dovela.circuit.state` | When a [circuit breaker](RESILIENCE.md) changes state. |
| `dovela.stream.open` | up-down counter | `{stream}` | `http.route` | Open event streams and WebSockets. |
| `dovela.stream.ended` | counter | `{stream}` | `http.route`, `dovela.stream.end` (the [reason](REALTIME.md#how-a-stream-ends)) | When a stream ends. |
| `dovela.stream.events` | counter | `{event}` | `http.route` | The events sent by a stream, counted when the stream ends. |
| `dovela.stream.messages` | counter | `{message}` | `http.route` | The messages received by a WebSocket, counted when it ends. |
| `dovela.memory.limit` | gauge | `By` | | The memory the process may use. This is the limit of its container, or `MEMORY_LIMIT`. |
| `dovela.memory.used` | gauge | `By` | | The memory in use at the last check, as the container measures it. |
| `dovela.memory.pressure` | gauge | | | `1` while the memory in use is above 90 % of the limit and new requests receive `503 overloaded`. `0` otherwise. |
| `dovela.memory.bodies` | gauge | `By` | | The memory used by the request bodies that are being read. |
| `dovela.memory.refused` | counter | `{request}` | | Requests refused because of memory since the process started. A request whose client left, or whose time was up, while it waited for room is not counted, when the server can tell (see [memory](RESILIENCE.md#memory)). |
| `db.client.connection.count` | up-down counter | `{connection}` | `db.client.connection.pool.name`, `db.client.connection.state` (`used`, `idle`) | With `ObservePool(name, db)`. |
| `db.client.connection.max` | up-down counter | `{connection}` | `db.client.connection.pool.name` | The maximum number of connections in the pool (`0` means no limit). |
| `db.client.connection.waits` | counter | `{wait}` | `db.client.connection.pool.name` | The number of times a query waited for a free connection. |
| `db.client.connection.wait_duration` | counter | `s` | `db.client.connection.pool.name` | The total time spent waiting for a connection. |
| `dovela.messaging.relayed` | counter | `{message}` | `messaging.destination.name`, `outcome` (`published`, `retry`, `set_aside`) | With `RelayHooks`. |
| `dovela.messaging.handled` | counter | `{message}` | `messaging.destination.name`, `outcome` (`acknowledged`, `duplicate`, `retry`, `rejected`) | With `ConsumerHooks`. |
| `dovela.messaging.handle.duration` | histogram | `s` | `messaging.destination.name`, `outcome` | With `ConsumerHooks`. |
| `dovela.messaging.outbox.pending` | up-down counter | `{message}` | | With `ObserveOutbox`: the messages waiting to be published. |
| `dovela.messaging.outbox.failed` | up-down counter | `{message}` | | The messages set aside, waiting for an operator. |
| `dovela.messaging.outbox.oldest_age` | gauge | `s` | | The age of the oldest waiting message (`0` when there are none). |
| `dovela.messaging.queue.pending` | up-down counter | `{message}` | | With `ObserveQueue`: the jobs of the [queue](JOBS.md#metrics) that are waiting or running, including delayed jobs. |
| `dovela.messaging.queue.failed` | up-down counter | `{message}` | | The dead letters of the queue. |
| `dovela.messaging.queue.oldest_age` | gauge | `s` | | How late the job that has waited the longest is (`0` when there are none). |
| `dovela.messaging.dead_letters` | up-down counter | `{message}` | `messaging.destination.name` | With `ObserveDeadLetters(q, topics...)`: the dead letters of each topic. |
| `dovela.messaging.dead_letters.oldest_age` | gauge | `s` | `messaging.destination.name` | The age of the oldest dead letter (`0` when there are none). |
| `dovela.messaging.dead_letters.limit` | up-down counter | `{message}` | `messaging.destination.name` | The number of dead letters the broker keeps per topic before it drops the oldest (`0` means no limit). |
| `dovela.messaging.dead_letters.added` | counter | `{message}` | `messaging.destination.name`, `messaging.consumer.group.name` | Messages moved to the dead letters, with a broker that reports them (`messaging.HookedBroker`). |
| `dovela.messaging.dead_letters.removed` | counter | `{message}` | `messaging.destination.name`, `reason` (`requeued`, `discarded`, `expired`, `dropped`) | Dead letters that were removed without being processed, with the same brokers. |
| `dovela.schedule.runs` | counter | `{run}` | `dovela.task`, `outcome` (`success`, `failed`, `timeout`, `interrupted`, `lost`, `skipped`), `dovela.task.retry` | With `ScheduleHooks`. |
| `dovela.schedule.run.duration` | histogram | `s` | `dovela.task`, `outcome` | With `ScheduleHooks`. Not recorded for skipped runs. |
| `dovela.schedule.last_success_age` | gauge | `s` | `dovela.task` | With `ObserveTasks`: the time since the task last succeeded. It is absent until the task succeeds for the first time. |
| `dovela.schedule.delay` | gauge | `s` | `dovela.task` | How late the task is to start (`0` when it is not due or is running). |
| `dovela.schedule.paused` | gauge | | `dovela.task` | `1` while the task is paused, `0` otherwise. |
| `go.memory.used`, `go.memory.limit`, `go.memory.allocated`, `go.memory.allocations`, `go.memory.gc.goal`, `go.goroutine.count`, `go.processor.limit`, `go.config.gogc` | Go runtime | | | With `Setup`. |

- The request metrics, `dovela.operation.duration`, `db.client.operation.duration`, `dovela.circuit.transitions` and `dovela.stream.*` come from the observer. You get them with `Setup` or with `NewObserver`. The `dovela.memory.*` metrics and the Go runtime metrics come only with `Setup`. Of these, `dovela.memory.limit`, `.used` and `.pressure` are present only while the [memory guard](RESILIENCE.md#memory) knows a limit.
- The gauges of the outbox, the queue, the dead letters and the tasks are read at each collection, within 1 second. When a read fails, the series are absent for that collection. An alert on `absent()` can tell this case apart from an empty outbox. A warning is logged at most once every 5 minutes. Every replica reads the same tasks, so aggregate their gauges with `max`. Do not use `sum`.
- Every attribute has a bounded set of values, because routes, components and error codes come from your code. As a result, the number of series stays bounded. [Transports](TRANSPORTS.md#metrics) explains the messaging metrics and what to alert on.

**In Prometheus**, the dots become underscores and the unit becomes a suffix (`_seconds`, `_bytes`). A unit in braces is left out. Counters end in `_total`. Some examples are `http_server_request_duration_seconds` (with `_bucket`, `_sum` and `_count`), `dovela_memory_used_bytes`, `dovela_memory_refused_total` and `dovela_stream_open`. Attributes become labels in the same way, for example `http_route` and `messaging_destination_name`.

### Trace IDs in the logs

While traces are on, every log record written with a context that carries a span receives `trace_id` and `span_id`. This includes Dovela's access and error logs, and your own calls such as `logger.InfoContext(ctx, …)`. With these fields, you can go from a log line to its trace. `oteldovela.LogHandler(h)` does the same for a `slog.Handler` of your own.

The resource includes `service.name` (`APP_NAME`), `service.version` (`APP_VERSION`) and `deployment.environment.name` (`APP_ENV`). `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES` override these values.

## What is never exported

- The values of SQL arguments and the rows that a statement returned. Statements keep their placeholders (`@p1`, `$1`, `?`). Set `OTEL_DOVELA_SQL_TEXT=false` to remove the statement text as well.
- Request and response bodies, headers, API keys and client addresses. The span of a request does include its path (`url.path`, cut to 512 bytes), together with any identifiers in it. Set `OTEL_DOVELA_OMIT_URL_PATH=true` to leave it out. Metrics include only the route pattern.
- Error messages. A failed span includes the error code (`dovela.error.code`, `error.type`). Its status description is also a code. It is the error code, `internal` for an error without a code, or `database_error` for a SQL statement. The reason is that messages can repeat data, such as the key of a duplicate. The logs include the message, with the same `trace_id`.

The core guarantees the first point. The hooks that an exporter receives (`trace.Hooks`) never get arguments or rows, regardless of what the exporter does. They do receive errors. `gormdovela` and `sqldovela` pass a statement's error with the same text they use in their logs. That text leaves out the values that SQL Server, PostgreSQL and MySQL repeat in their messages. However, the errors of spans come from the application itself. For this reason, an exporter of your own should treat error messages as data, as `oteldovela` does.

**The path of a request.** `url.path` is the only place where `oteldovela` exports the path that the client sent. It is an attribute of the request span, for HTTP requests and for the calls of other transports, whose path holds the path parameters. With `OTEL_DOVELA_OMIT_URL_PATH=true`, the attribute is not set, and a sampler of your own does not receive it either. Everything else stays. The name of the span and `http.route` hold the route pattern (`/api/v1/books/{id}`), never the values. The method, the scheme, the status, the endpoint and the request ID do not change. A request that matched no route then has no path in its span, only its method and its status. The names of the other spans, the events, the status descriptions and the metrics never held the path, with the option or without it. The option does not change the attributes that your code adds with `Span.Set`, nor the access log, which records the path next to the `trace_id`. It also does not change the spans of libraries that use the global tracer provider, such as an instrumented HTTP client. Those spans can hold the URL of the calls they make.

## Variables

`oteldovela.Settings` is read together with the rest of the configuration:

| Variable | Field | Default | |
|---|---|---|---|
| `OTEL_TRACES_EXPORTER` | `Traces` | `none` | `none`, `otlp` or `console` (standard output, for debugging). |
| `OTEL_METRICS_EXPORTER` | `Metrics` | `none` | `none`, `otlp`, `prometheus` or `console`. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `Protocol` | `http/protobuf` | `http/protobuf` (port 4318) or `grpc` (port 4317). |
| `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL`, `OTEL_EXPORTER_OTLP_METRICS_PROTOCOL` | `TracesProtocol`, `MetricsProtocol` | empty | They override `OTEL_EXPORTER_OTLP_PROTOCOL` for a single signal. |
| `OTEL_PROPAGATORS` | `Propagators` | `tracecontext` | A comma-separated list of `tracecontext`, `baggage`, `b3` and `b3multi`, or `none` to start a new trace on every request. When a request carries several formats, the last one listed wins (see [other trace formats](#other-trace-formats)). Accept `baggage` only from callers you trust. Any other value, or `none` combined with other values, stops the startup. |
| `OTEL_EXPORTER_PROMETHEUS_HOST` | `PrometheusHost` | every interface | The address of `/metrics` when the exporter is `prometheus`. |
| `OTEL_EXPORTER_PROMETHEUS_PORT` | `PrometheusPort` | `9464` | From 1 to 65535. It must differ from `HTTP_PORT`, or the startup stops. Only the scraper should be able to reach it. |
| `OTEL_DOVELA_SQL_TEXT` | `SQLText` | `true` | Adds the statement text (with placeholders) to SQL spans. |
| `OTEL_DOVELA_OMIT_URL_PATH` | `OmitURLPath` | `false` | Leaves the path of the request (`url.path`) out of its span. The route pattern (`http.route`) stays. See [what is never exported](#what-is-never-exported). |

Settings built in code receive these defaults in their empty fields. The exception is `SQLText`, which stays off unless you set it. `OmitURLPath` is also off unless you set it. `ExtraPropagators` has no variable: set it in code before you call `Setup`.

The OpenTelemetry SDK reads the rest of its standard variables itself:
- The OTLP endpoint, headers, timeout, compression and certificates: `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_HEADERS`…
- Sampling: `OTEL_TRACES_SAMPLER=parentbased_traceidratio`, `OTEL_TRACES_SAMPLER_ARG=0.1`.
- The metric export interval: `OTEL_METRIC_EXPORT_INTERVAL`.

Export failures, such as a collector that does not respond, never cause requests to fail. They are logged as warnings at most once a minute. With `prometheus`, a separate server answers `GET /metrics`, and other methods receive `405`. This server handles at most 4 scrapes at once, each within 10 seconds. It logs `oteldovela: serving metrics` with its address. If the port is already in use, the startup fails.

## Recipes

| Backend | Variables |
|---|---|
| OpenTelemetry Collector | `OTEL_TRACES_EXPORTER=otlp`, `OTEL_METRICS_EXPORTER=otlp`, `OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318` |
| Jaeger | `OTEL_TRACES_EXPORTER=otlp`, `OTEL_EXPORTER_OTLP_ENDPOINT=http://jaeger:4318` |
| Grafana Tempo + Prometheus | `OTEL_TRACES_EXPORTER=otlp` pointing to Tempo, and `OTEL_METRICS_EXPORTER=prometheus` scraped at `:9464/metrics` |
| A SaaS (Honeycomb, Datadog, Grafana Cloud…) | `OTEL_TRACES_EXPORTER=otlp`, the provider's endpoint, and its key in `OTEL_EXPORTER_OTLP_HEADERS` (a secret) |
| Kubernetes / OpenShift | A collector as a sidecar or a DaemonSet, reached at `http://localhost:4318` or at the node address. |

## Your own exporter

`oteldovela` is built on two small extension points of the core. Any integration can use them:

- `dovela.WithObserver(dovela.Observer{…})` sees every API request. It has these optional fields:
  - `RequestStart(r)` is called when a request arrives, before routing and authentication. It returns the request's context, so it can start a span from the request headers.
  - `RequestEnd(ctx, e)` receives a `dovela.RequestEvent` after the response is written. The event holds the method, route, endpoint, status, error code, size, start, duration, request ID, transport, and whether the request was a stream. If the client disconnected before an error response could be sent, the request reports status `499` and code `client_closed_request`, as nginx does. The access log records it at Info level and not as a server error. If a handler closes its connection on purpose by panicking with `http.ErrAbortHandler`, the request reports the code `response_aborted`.
  - `StreamStart` and `StreamEnd` receive a `dovela.StreamEvent` when an event stream or a WebSocket begins and ends.
  - `CircuitChange` receives a `dovela.CircuitEvent` when a circuit breaker changes state.
  - `Spans` is a `*trace.Hooks`.
- `trace.Hooks` sees every span (`SpanStart`, `SpanAttribute`, `SpanEnd`) and every SQL statement (`Query`), without values.

Both are structs of optional functions, like `net/http/httptrace.ClientTrace`. New fields can therefore be added without breaking your code. You can pass `WithObserver` more than once. The observers are called in the order in which they were added, and in reverse order at the end. Health checks, the docs and simulations are not observed.

An application that already configures OpenTelemetry can use `oteldovela.NewObserver(oteldovela.Config{TracerProvider: tp, MeterProvider: mp, Propagator: p})` instead of calling `Setup`. Register it with `svc.Use(dovela.WithObserver(obs))`. A nil provider turns that signal off. This observer provides the spans and the metrics of requests, operations, statements, circuit breakers and streams. `dovela.memory.*`, the Go runtime metrics and the `*Telemetry` methods are available only with `Setup`. `Config.Propagator` takes any propagator, such as `oteldovela.Propagator("tracecontext", "b3")` or the one your application already uses. This propagator must not panic: it reads each request before the server can recover a panic, and only the extra propagators of `Setup` are guarded. `Config.OmitURLPath` leaves `url.path` out of the request spans. `NewObserver` does not set the global propagator.

## Audit log

The access log records every request. The audit log records who changed something or was refused. It uses a stable format intended for retention and for a SIEM. The audit log is off by default. `AUDIT_LOG=true` writes it to the service logger. `dovela.WithAuditSink(func(ctx context.Context, e dovela.AuditEvent))` sends it to your own code, such as a queue or an audit table, instead of the logger or in addition to it. You can pass `WithAuditSink` more than once.

Dovela writes one record for each security-relevant request. This includes every request with a method other than `GET`, `HEAD`, `OPTIONS` or `TRACE`, such as `POST`, `PUT`, `PATCH` and `DELETE`, whatever the outcome. It also includes every `401` or `403` response for any method, and every message of a [WebSocket](REALTIME.md#websockets). Successful reads, health checks, CORS preflight requests and simulations are not recorded. Requests made with `Server.Invoke` (gRPC, messaging) are recorded like HTTP requests, together with their transport. Every action in the docs UI is also recorded.

In the logger, the audit record is an Info record with the message `audit`. Its time is the time the request arrived, and its fields are in an `audit` group:

```json
{"time":"2026-12-15T10:04:05.123Z","level":"INFO","msg":"audit","service":"shop","version":"1.4.2","env":"production","audit":{
  "action":"request","actor":"apikey:billing","scheme":"apikey","method":"POST","operation":"orders.create",
  "route":"/api/v1/orders","status":201,"request_id":"8f2c…","ip":"203.0.113.7","duration_ms":12.4}}
```

| Field (`AuditEvent`) | |
|---|---|
| `action` (`Action`) | `request` for a request. For actions in the docs UI, one of `docs.send` (a real request sent from the docs), `docs.simulate`, `docs.signin`, `docs.signin_failed`, `docs.signout`, `docs.dead_letters_requeue`, `docs.dead_letters_discard`, `docs.task_run`, `docs.task_pause` or `docs.task_resume`. Docs actions leave `method`, `route` and `duration_ms` empty. |
| `actor` (`Actor`) | The caller's subject (`apikey:billing`, `apikey:2`, the token's `sub`), or `anonymous`. For a `403`, it names the caller that lacked a scope. For docs actions, it is the reader's subject with single sign-on, `docs-key` with the shared access key, or `anonymous` for a sign-in that failed because of a wrong key. |
| `scheme` (`Scheme`) | `apikey`, `bearer`, `docs-key`, `docs-sso`, or empty. |
| `method`, `operation`, `route` | The HTTP method, the endpoint ID and the route pattern (`/api/v1/orders/{id}`). The route is never the path with its values. `operation` and `route` are empty when no route matched. |
| `status` (`Status`) | The response status. It is `499` when the client disconnected. |
| `request_id`, `ip` (`RequestID`, `ClientIP`) | The same as in the access log. The IP takes `HTTP_TRUSTED_PROXIES` into account. |
| `duration_ms` (`Duration`) | The time the request took. |
| `transport` (`Transport`) | The transport of a `Server.Invoke` call (`grpc`, `messaging`), or `websocket`. It is absent for HTTP. |
| `reason` (`Reason`) | The reason a docs sign-in failed: `invalid_key`, `sso_failed` or `no_read_role`. In a `docs.simulate` record, `no_simulate_as_role` means that the docs refused the caller that the reader chose (see `simulated_as`). It is absent otherwise. |
| `topic`, `ids`, `count` (`Topic`, `IDs`, `Count`) | For dead letters requeued or discarded from the docs: the topic, the requested IDs (at most 50) and the number of dead letters requeued or discarded. They are absent otherwise. Refused or failed attempts are also recorded, with their `status` (`400`, `403`, `404`, `503`) and the count reached, which is usually `0`. |
| `task` (`Task`) | For a scheduled task that was run, paused or resumed from the docs (status `303`): the task name. It is absent otherwise. Refused or failed attempts are also recorded, with their `status`, such as `409` for a task that was already running. |
| `user_agent` (`UserAgent`) | The client's `User-Agent`, as [`dovela.UserAgent`](#your-own-audit-records) returns it. It is present only with `AUDIT_USER_AGENT=true`, and empty otherwise. For docs actions, it is the reader's browser. |
| `simulated_as` (`SimulatedAs`) | The subject that a docs reader chose as the caller of a simulation (`DOCS_SIMULATE_AS_ROLES`), in `docs.simulate` records. `actor` is still the reader. Without a `reason`, the simulation ran as that caller and `status` is the answer of the endpoint. A `403` is then the answer of the application, and `500` is also the status of a handler that panicked or did not return. With the reason `no_simulate_as_role`, the docs refused the choice with `403` and nothing ran. It is absent otherwise, also when the docs answered without running the simulation for another cause. The scopes and the claims that the reader chose are never recorded. |
| (`Time`) | The time the request arrived. It is the record's `time`. |

The audit log never contains request or response bodies, headers, the query string, tokens or API keys. The one exception is the `User-Agent`, and only with `AUDIT_USER_AGENT=true`. The audit log records the route pattern instead of the path, so identifiers in URLs are also kept out of it.

A sink runs on the request's goroutine after the response is written. Keep it fast, and hand slow work to a queue of your own. The sink must also be safe for concurrent use.

### Your own audit records

An application can write audit rows of its own, such as one row for each change to a sale. These functions of the `dovela` package read the request of `ctx`:

```go
func (s *AuditStore) Record(ctx context.Context, action string) error {
	p, _ := dovela.PrincipalFrom(ctx)
	_, err := sqldovela.Conn(ctx, s.db).ExecContext(ctx,
		"INSERT INTO audit (action, actor, request_id, ip, user_agent) VALUES (@p1, @p2, @p3, @p4, @p5)",
		action, p.Subject, dovela.RequestID(ctx), dovela.ClientIP(ctx), dovela.UserAgent(ctx))
	return err
}
```

`dovela.UserAgent(ctx)` returns the `User-Agent` of the request, or `""` when there is none:

- Only the first `User-Agent` header counts. Control characters, format characters (such as bidirectional and zero-width characters), line and paragraph separators and invalid UTF-8 are removed. Spaces at both ends are trimmed. The value is cut to at most 512 bytes, never inside a character. A column of `VARCHAR(512)` in UTF-8, or `NVARCHAR(512)` in SQL Server, always holds it.
- The messages of a [WebSocket](REALTIME.md#websockets) have the `User-Agent` of the request that opened it.
- A request sent or simulated from the docs has the `User-Agent` of the reader's browser, never one that the reader typed. An input declared with `header:"User-Agent"` still receives the typed value.
- A call made with `Server.Invoke` has the `User-Agent` of `Call.Header`, also when it is made with the context of a request sent from the docs. A gRPC call has one only when the operation declares a `header:"User-Agent"` parameter. Its value is then a field of the request message, which the client chose. `grpcdovela` never passes the `user-agent` metadata of the client. A `messaging` call has one only when the route sets it in `Route.Header` or `Route.Credentials`, or when the operation declares a `header:"User-Agent"` parameter. In the last case, the value is the `User-Agent` header of the message, which its publisher chose. Scheduled tasks and queue jobs have none.

A sink of `WithAuditSink` receives the context of the request, so it can call these functions too, whatever `AUDIT_USER_AGENT` says.

Clients choose the `User-Agent` freely. Record it, but never trust it or base a decision on it. A `User-Agent` can help identify a person's device, so privacy laws such as the GDPR or Argentina's Law 25,326 may cover it. Record it only when you need it, say so in your privacy notice, and keep it no longer than the rest of the audit data. The same applies to `AUDIT_USER_AGENT`.
