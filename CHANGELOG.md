# Changelog

All notable changes are listed here, newest first. Dovela follows [semantic versioning](https://semver.org): within a major version an upgrade never breaks a working application ([compatibility](docs/COMPATIBILITY.md)). Every module of the repository is released together, under the same version ([releasing](docs/RELEASING.md)).

## Unreleased

No changes yet.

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
