# Changelog

All notable changes are listed here, newest first. Dovela follows [semantic versioning](https://semver.org): within a major version an upgrade never breaks a working application ([compatibility](docs/COMPATIBILITY.md)). Every module of the repository is released together, under the same version ([releasing](docs/RELEASING.md)).

## Unreleased

### Added

- **`dovela.UserAgent(ctx)`** returns the `User-Agent` of the request, for the audit records of an application ([observability](docs/OBSERVABILITY.md#your-own-audit-records)). Control and format characters and invalid UTF-8 are removed, and the value is cut to 512 bytes. WebSocket messages have the one of their handshake, and requests sent or simulated from the docs have the one of the reader's browser. Calls through `Server.Invoke` have the one of `Call.Header`, and gRPC calls have none. A messaging call has one only when its route sets it, or when the operation declares a `User-Agent` header parameter, which takes the header of the message.
- **`AUDIT_USER_AGENT`** (`LogSettings.AuditUserAgent`) adds `user_agent` to the audit records (`AuditEvent.UserAgent`). It is off by default, so audit records still hold no headers unless you choose otherwise ([observability](docs/OBSERVABILITY.md#audit-log)).
- **`fault.NotImplemented` and `fault.KindNotImplemented`** answer `501`, for an operation that the deployment does not offer, such as a feature whose tables the database lacks ([conventions](docs/CONVENTIONS.md#errors)). Such a `501` is logged at `WARN` level with its cause at `DEBUG` level. It is never stored by idempotency or counted by circuit breakers, it maps to gRPC `UNIMPLEMENTED`, and a consumer sends its message to the dead letters instead of retrying it. Other `501` responses, such as one that a handler writes itself, are still logged at `ERROR` level.
- **Error extensions.** `(*fault.Error).WithExtension(name, value)` adds a member to the `extensions` object of the problem document, such as `"extensions":{"legacy_code":"204"}` ([conventions](docs/CONVENTIONS.md#error-extensions)). `Extensions()` reads them, and `dovela.Problem.Extensions` carries them for transports. Event streams, WebSockets and idempotent replays include them, the OpenAPI schema `DovelaProblem` describes them, and `grpcdovela` adds them to `ErrorInfo` as `ext_<name>`. Invalid extensions are left out and their names logged at `DEBUG` level.
- **DOV405** reports a constant extension name or value that `WithExtension` would leave out ([rules](docs/RULES.md#errors)).
- **Three new analyzer warnings.** DOV402 reports a `fault` error created with a code or a kind that is not a constant. DOV403 reports a call through a function value that the analyzer cannot follow, so its errors would go undocumented. DOV404 reports a declared error that code of the layers returns, but that no endpoint or use case reaches ([rules](docs/RULES.md#errors)).
- **`//dovela:returns code...`** lists the errors of a call that the analyzer cannot follow, and silences DOV403. **`//dovela:unreached reason`** on an error variable silences DOV404 ([conventions](docs/CONVENTIONS.md#directives)).
- **Cookie inputs.** A field tagged `cookie:"name"` binds one cookie, with the same types, defaults and validation as a header. A cookie sent twice with different values is rejected with `400 invalid_input` (rule `duplicate`), so a cookie set by a sibling subdomain cannot replace the real one while the browser holds it. OpenAPI documents it as `in: cookie`, and the docs UI lists it. The console does not send cookies, and transports never carry them ([conventions](docs/CONVENTIONS.md#input)).
- **`//dovela:noidempotency`.** A `POST` or `PATCH` endpoint with this directive ignores `Idempotency-Key`, so every request runs ([idempotency](docs/IDEMPOTENCY.md#endpoints-without-idempotency-keys)).
- **DOV116** (warning) reports an input field that reads the whole `Cookie` header. Use the `cookie` tag instead ([rules](docs/RULES.md)).
- **A warning for a proxy that is not trusted.** When a peer with a private address sends `X-Forwarded-For` and is not in `HTTP_TRUSTED_PROXIES`, the server logs a warning, at most once an hour ([configuration](docs/CONFIGURATION.md#behind-a-reverse-proxy)).
- **File responses.** A handler can return `dovela.File`, a file built in memory (name, media type and bytes), or `dovela.Response[dovela.File]` to choose the status and the headers. `//dovela:file text/csv application/pdf` declares the media types that it sends. Dovela sends the bytes with their `Content-Type`, `Content-Length` and a `Content-Disposition` made from a cleaned name. A file is an attachment unless the handler asks to show a PDF, text, CSV or raster image. Files of every other type, such as HTML or SVG, always get a sandboxed `Content-Security-Policy` and `X-Frame-Options: DENY`, which the handler cannot change. Any format works, because the application builds the bytes. While a file is written, its size is taken from the memory guard's budget for bodies, and a full budget answers `503 overloaded`. OpenAPI and the docs describe the response by media type ([conventions](docs/CONVENTIONS.md#files)). The bookstore example exports its catalog as CSV.
- **`HTTP_MAX_FILE_BYTES`** (`HTTPSettings.MaxFileBytes`, 16 MiB) is the largest file that a handler can answer with ([configuration](docs/CONFIGURATION.md)).
- **`Operation.FileTypes`** lists the media types of an operation that answers with a file. `Server.Invoke` refuses such an operation with `ErrFileOperation`, before anything runs. `grpcdovela` leaves file operations out of its contract, and `messaging` refuses a route to one at startup ([transports](docs/TRANSPORTS.md#the-core-operations-invoke-and-transport)).
- **DOV113** reports a file response that is declared wrongly: no `//dovela:file`, an invalid type, a status without a body, or `Content-Type` among its declared headers. A `dovela.File` inside a JSON output is a warning. **DOV114** (warning) reports an output that is or contains a reader, writer or closer, such as `io.Reader` or `*os.File`, which JSON writes as `{}`. **DOV115** (warning) reports `//dovela:header Content-Type` or `Content-Length` on an endpoint that answers JSON, whose values Dovela replaces ([rules](docs/RULES.md#endpoints)).
- A guide to session renewal with a cookie ([authentication](docs/AUTHENTICATION.md#session-renewal-with-a-cookie)), and documentation of CORS, CSRF and reverse proxies ([security](docs/SECURITY.md)).

### Changed

- `messaging`: an operation that answers `501` sends the message to the dead letters at once.
- **Upgrade every module together with the root module.** With `messaging` v1.0.x, a `501` is retried like any `5xx` until the attempts run out, and a route to an operation that answers with a file is accepted, so its messages go to the dead letters. With `grpcdovela` v1.0.x, an operation that answers with a file is listed in the contract, and every call to it fails with `InvalidArgument`. In both cases, the operation never runs.
- The Spanish title of `501` problems is "No implementado", and OpenAPI describes a `501` response without a description of its own as "Not implemented.".
- **More accurate error documentation.** The analyzer now follows functions stored in package-level variables and struct fields, generic code through its instances, embedded generic use cases, error helpers that receive the code as a parameter (a package-level variable set by such a helper declares its error), and generic interfaces instantiated with concrete types. A comparison with `errors.Is`, `errors.As`, `==` or a `switch` no longer counts as returning the error. OpenAPI responses and `x-dovela-errors` may list more, or fewer, codes after regenerating.
- **Errors created inside a function are documented** with their status, in OpenAPI responses, the docs and the diagrams, when their code and kind are constants. The errors page of the docs UI shows where each one is created. The DOV400 warning about them has a new text. DOV401 also warns when one code is created with two kinds.
- **`database_unavailable` and `transaction_conflict`** (with `database.outages` and `database.conflicts`) are documented on every endpoint that runs statements, including SQL text built at run time ([databases](docs/DATABASES.md#outages-in-the-docs)).
- **DOV701 follows SQL helpers** of the layers that return the SQL text. An argument that a helper adds to the text must be safe at the call, as it would be inline. DOV702 and DOV703 treat names ending in `cookie` or `set cookie` as secrets.
- **Simulation traces hide more columns.** Values of columns whose names contain `cookie` or `session` are shown as `••••••`, like those of `password` or `token`.
- **`rt.Generation` is 2.** The generated code calls the new `rt.Cookie` and `dovela.ServeFile`, so code generated by v1.1.0 needs a v1.1.0 runtime. Code generated by v1.0.x still runs.
- CORS responses no longer list headers that browsers never let a page send (`Cookie`, `Origin`, `Sec-*`, `Proxy-*` and the rest of the Fetch standard's list) in `Access-Control-Allow-Headers`, nor `Set-Cookie` in `Access-Control-Expose-Headers`. Browsers ignored these names, so no client is affected.
- DOV703 also reports logged cookie inputs, whatever their names.
- A `304 Not Modified` no longer carries `Content-Disposition`.
- `dovela.Memory().Bodies` also counts the files being written, and `Refused` the files refused for memory.
- On endpoints with cookie inputs, the idempotency key includes the values of those cookies. Keys of other endpoints are unchanged.
- A WebSocket whose handshake input reads a cookie ignores `*` in `HTTP_CORS_ORIGINS`. Only the same host and the origins listed by name can open it ([real time](docs/REALTIME.md)).
- **DOV002 is clearer.** A compiler error is no longer printed twice, a failed import gives its cause, and generic aliases get a hint. DOV200 and DOV300 explain that use cases, handlers and constructors cannot be generic.

### Fixed

- **`//dovela:trustedsql` and `//dovela:logsafe` on the line above an `if`, `switch` or `for`** now cover the calls in its header, as in `if _, err := q.ExecContext(ctx, sql); err != nil`.
- **`dovela.Response`: a `Content-Length` that the handler sets on a JSON response is ignored.** A wrong value used to break the response.
- The documentation said that every header that a handler sets replaces Dovela's own. `Content-Type` and `Content-Length` of a JSON response are always Dovela's.
- **Flow and sequence diagrams no longer write "if if"** for a check inside a conditional branch, also for manifests generated by v1.0.x.

## v1.0.1

### Added

- **A container image of the `dovela` command**, `ghcr.io/lautarotiamat/dovela`, for linux/amd64 and linux/arm64. Each release publishes it with signed build provenance, so projects that do not install Go tools can run, for example, `docker run --rm -v "$PWD:/src" ghcr.io/lautarotiamat/dovela:1.0.1 check` ([releasing](docs/RELEASING.md)).

### Fixed

- **kafkadovela: deliveries that end without an outcome are counted.** When a consumer gave a partition up (a stop, a rebalance or a deleted topic) while a failed message was moving to its retry topic, or while a message was still running, Kafka delivered the message again with the same `Attempt`. Every such message, not only the first of its partition, now reports the next attempt, so `MaxAttempts` holds. The counts travel in the metadata of the commit; a v1.0.0 replica reads them as no count, only during a rolling upgrade.

### Changed

- The base images of `cmd/dovela/Dockerfile` are pinned by digest, and the image builds the command for the platform it targets (`docker buildx build --platform`).

## v1.0.0

This is the first release. Dovela turns a Go application written in a hexagonal style into a documented and secured service. You write the business code. The build then generates the routes, input binding and validation, dependency wiring, tracing, an OpenAPI 3.1 document and a protected documentation UI. Everything beyond the core is optional and is provided in separate modules.

### Build time

- **Code generation** that uses no reflection at request time. The generator produces the following:
  - route adapters that bind path, query, header and JSON body values and validate them ([validation](docs/VALIDATION.md));
  - dependency wiring from `NewXxx` constructors, checked at build time;
  - tracing decorators for every port;
  - an embedded manifest and an OpenAPI 3.1 document.

  Generated code declares its generation. If the installed runtime cannot run the generated code, the code fails to compile instead of behaving incorrectly.
- **Architecture rules** that are checked on every build. They cover imports between layers, handler signatures, inputs, validation rules, ports, wiring, error declarations, the unit of work and documentation. They also include security warnings, such as secrets in responses or logs. Each rule has a stable ID, a compiler-style message and a hint ([rules](docs/RULES.md), [conventions](docs/CONVENTIONS.md)).
- **The `dovela` command**, with the subcommands `new`, `init`, `generate`, `check`, `build`, `openapi`, `diagram`, `rules` and `version`. `new` creates a working project with a Dockerfile, Docker Compose, migrations and secrets. You can run the command with `go tool dovela`, or in a container built from `cmd/dovela/Dockerfile`.

### Run time

- **A hardened HTTP server** ([running a service](docs/CONFIGURATION.md)). `dovela.Run` starts a service from environment variables. It checks the settings and applies stricter rules in production. The server includes the following features ([authentication](docs/AUTHENTICATION.md), [security](docs/SECURITY.md)):
  - API keys that are named, scoped and expiring, can be reloaded from files, and can be revoked across replicas;
  - security headers;
  - RFC 9457 problem responses in English or Spanish;
  - request IDs, trusted proxies, allowed hosts, CORS and TLS;
  - health and readiness checks;
  - graceful shutdown.
- **Resilience** features ([resilience](docs/RESILIENCE.md)):
  - rate limits per client and per caller, shared across replicas through Valkey or Redis;
  - a limit on in-flight requests, with a queue and load shedding;
  - timeouts;
  - circuit breakers;
  - a connection cap;
  - a memory guard, on by default. It reads the memory limit of the container and answers `503 overloaded` before the process could be stopped for lack of memory.
- **Idempotency keys** for safe retries of `POST` and `PATCH` requests. The keys are kept in memory or in Valkey/Redis ([idempotency](docs/IDEMPOTENCY.md)).
- **Optimistic concurrency and conditional requests**, with ETags, `If-Match` and `412`/`428` responses. Cursor and keyset pagination for deep pages ([databases](docs/DATABASES.md)).
- **The documentation UI** at `/_dovela`. It is protected by an access key or by single sign-on with roles. It contains the following:
  - endpoint pages with schemas and examples;
  - flow and sequence diagrams that support zoom and pan;
  - the data model, with a search for tables and columns;
  - an architecture map;
  - an error catalog;
  - a console to send requests;
  - **simulations**, which run an endpoint against the real code and database and are always rolled back.

  The UI also manages dead letters and scheduled tasks. It is responsive, has light and dark themes, and is available in English and Spanish.

### Integrations (optional modules)

- **Databases** ([databases](docs/DATABASES.md)). `contrib/gormdovela` supports GORM, and `contrib/sqldovela` supports `database/sql` with any driver. Both include connection settings for SQL Server, PostgreSQL and MySQL. They provide a unit of work, simulations and SQL instrumentation. They require encrypted connections in production and handle transaction conflicts.
- **Identity** ([authentication](docs/AUTHENTICATION.md)). `contrib/oidcdovela` provides bearer tokens with OpenID Connect, and single sign-on for the documentation UI.
- **Observability** ([observability](docs/OBSERVABILITY.md)). `contrib/oteldovela` provides OpenTelemetry traces and metrics, including metrics for messaging, jobs, scheduled tasks and memory.
- **Valkey and Redis.** `contrib/redisdovela` provides shared rate limits, idempotency keys, documentation sessions, key revocation, a broadcast for event streams, and Streams as a message broker.
- **Transports** ([transports](docs/TRANSPORTS.md)). `contrib/grpcdovela` serves the same operations over gRPC. `messaging` consumes operations from messages and publishes through a transactional outbox. It provides signed messages, an inbox that prevents duplicates, and dead letters that can be requeued. It includes brokers for Valkey/Redis Streams, RabbitMQ (`contrib/rabbitdovela`) and Kafka (`contrib/kafkadovela`).
- **Real time** ([real time](docs/REALTIME.md)). Handlers that return `live.Events` stream server-sent events. Clients can resume these streams after a disconnection, on any replica. Handlers that return `live.Socket` serve validated WebSockets (`contrib/wsdovela`). `messaging.Feed` publishes events through the outbox.
- **Background jobs** ([jobs](docs/JOBS.md)). A job queue is stored in the application's own database (`contrib/sqldovela/queue`, `contrib/gormdovela/queue`). A job exists only if the change that created it was committed. The queue supports retries and delays, and provides a page for failed jobs.
- **Scheduled tasks** ([scheduled tasks](docs/SCHEDULING.md)). The `schedule` package runs tasks at set times, once across all replicas. It keeps a run history. From the documentation UI, you can pause a task or run it immediately.

### Project

- Supports Go 1.26 and 1.27. CI runs the tests of the framework, `messaging`, the `contrib` modules and the examples with the race detector. It also runs staticcheck, govulncheck, gosec, CodeQL, OpenSSF Scorecard, fuzzing (ClusterFuzzLite), tests against real databases and brokers, and a memory burst test.
- The public API of every released module is recorded in `api/v1.txt` and checked on every change. This prevents breaking changes within v1 ([compatibility](docs/COMPATIBILITY.md)).
- Each release builds the `dovela` command reproducibly for six platforms. It includes checksums, a CycloneDX SBOM and signed SLSA build provenance ([releasing](docs/RELEASING.md)).
- The documentation is available in English and Spanish ([docs](docs/README.md), [docs/es](docs/es/README.md)). It is also published as a [website](https://lautarotiamat.github.io/dovela/) on GitHub Pages, built from the same files and with search, and as the GitHub wiki.
