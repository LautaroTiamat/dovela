# Dovela

**English** · [Español](README.es.md)

[![CI](https://github.com/LautaroTiamat/dovela/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/LautaroTiamat/dovela/actions/workflows/ci.yml) [![Go Reference](https://pkg.go.dev/badge/github.com/LautaroTiamat/dovela.svg)](https://pkg.go.dev/github.com/LautaroTiamat/dovela) [![Release](https://img.shields.io/github/v/release/LautaroTiamat/dovela)](https://github.com/LautaroTiamat/dovela/releases/latest) [![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/LautaroTiamat/dovela/badge)](https://scorecard.dev/viewer/?uri=github.com/LautaroTiamat/dovela) [![OpenSSF Best Practices](https://www.bestpractices.dev/projects/18578/badge)](https://www.bestpractices.dev/projects/18578) [![Coverage](https://codecov.io/gh/LautaroTiamat/dovela/graph/badge.svg)](https://codecov.io/gh/LautaroTiamat/dovela) [![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](https://github.com/LautaroTiamat/dovela/blob/main/LICENSE)

*A dovela (voussoir) is one of the wedge-shaped stones of an arch. Each stone supports the others, and the keystone holds them in place.*

Dovela is a framework for Go applications written in a hexagonal style, with a domain, ports, use cases and adapters. It turns such an application into a documented and secure HTTP service. You write the business code, and the framework generates the rest when you build the application:

- **Routes, input binding and validation.** Handlers are ordinary methods. For each handler, an adapter is generated that reads the values from the path, the query string, the headers, the cookies and the JSON body. The adapter validates the values and writes the response. A handler can also answer with a file that it builds in memory, such as a CSV, PDF or XLSX download, and it can take a file as the request body, such as a CSV to import. No reflection is used while serving requests.
- **Dependency wiring.** The object graph is built from your `NewXxx` constructors and checked at build time.
- **Architecture rules.** The generator checks the imports between layers, the handler signatures, the error declarations, the documentation and the use of the unit of work. An error stops the build with a message in the style of the Go compiler and a suggested fix. Some rules, such as the security checks, only report warnings.
- **Documentation.** The framework generates an OpenAPI 3.1 document and serves a documentation interface protected by a key. For each endpoint, the interface shows its inputs, responses and error codes, with a flow diagram and a sequence diagram of the calls it makes. It also shows the data model, an architecture map and a catalog of errors.
- **Simulations.** An operator can run an endpoint from the documentation interface against the real code and database. The interface draws the path that the request followed through the handler, the use case, the adapters and the SQL statements. Each step shows its duration, its error, its attributes and its formatted SQL. The transaction is **always rolled back**. The **Send** button shows the same flow for a real request, which runs with full authentication and keeps its changes.
- **Other transports (optional).** The same operations can be served over gRPC and started by messages from Kafka, RabbitMQ, or Valkey or Redis Streams. Each contract is built from the operations, and every call goes through the same authentication, limits and validation. Messages are published through a transactional outbox. As a result, no message is lost, and no message is sent for a change that was rolled back.
- **Real time.** A handler that returns `live.Events` serves a stream of server-sent events. Clients receive changes as they happen, continue from where they stopped after a disconnection, and can connect to any replica. A handler that returns `live.Socket` serves a WebSocket, whose messages are validated, traced and answered in the same way as requests. WebSocket support is optional and is provided by a separate module.
- **Background jobs (optional).** Jobs are stored in a queue in the application's own database. A job exists only if the change that created it was committed. Its changes to the database happen once, even if the process stops while the job runs. The queue supports retries with backoff and delayed jobs, and the documentation includes a page for failed jobs.
- **Scheduled tasks (optional).** The `schedule` package runs tasks at set times, using a cron expression or an interval. When several replicas run, each occurrence runs in only one of them, and another replica takes over if that one stops. This requires no infrastructure beyond the application's own database. The documentation shows when each task ran and its result, and it can run a task immediately or pause it.
- **A hardened runtime.** The runtime provides API keys, rate limiting, limits on the size of bodies and headers, timeouts and security headers. It also provides RFC 9457 problem responses that never expose internal details, panic recovery, request IDs, health checks and graceful shutdown.

```go
// CreateBook adds a book to the catalog.
//
//dovela:route POST /api/v1/books
func (h *BookHandler) CreateBook(ctx context.Context, in CreateBookInput) (Book, error) {
	b, err := h.catalog.AddBook(ctx, ports.CreateBook{Title: in.Body.Title, ISBN: in.Body.ISBN})
	if err != nil {
		return Book{}, err
	}
	return toBook(b), nil
}
```

This method is the complete endpoint. The framework generates the rest:

- Authentication.
- Decoding and validation of `CreateBookInput`.
- The `201 Created` response.
- The `409 duplicate_isbn` problem response. This error is found by following the call into the domain.
- The OpenAPI operation, the diagrams and the trace spans.

## Requirements

- Go 1.26 or later. The framework supports the two most recent Go releases, and CI tests both of them.
- For a project created with `dovela new`, Docker with Compose. Go, SQL Server and the tools run in containers.
- For simulations, GORM with `contrib/gormdovela`, or `database/sql` with `contrib/sqldovela` (hand-written SQL, sqlc or sqlx). SQL Server, PostgreSQL and MySQL have predefined settings. Other databases work through their `database/sql` driver or their GORM dialector.

## Quick start

The fastest way to start is to create a new project. The `dovela new` command creates a complete service that follows all the conventions. The service is a task list API on SQL Server, with migrations, tests and Docker:

```sh
go run github.com/LautaroTiamat/dovela/cmd/dovela@latest new -module example.com/tasks tasks
cd tasks && cp .env.example .env   # fill in the secrets
docker compose run --rm generate   # dependencies + generated code
docker compose up -d --build       # SQL Server, migrations and the API on :8080
```

If Go is not installed on your machine, run the first command in a container:

```sh
docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -v "$PWD:/w" -w /w golang:1.27-alpine \
  go run github.com/LautaroTiamat/dovela/cmd/dovela@latest new -module example.com/tasks tasks
```

The `.env.example` file explains how to generate each secret. The secrets are the SQL Server administrator password, the password of the application's database account, the API keys (`API_KEYS`, at least 24 characters each) and the documentation access key (`DOCS_ACCESS_KEY`, at least 32 characters). The containers receive the secrets as files, never as environment variables. When the service is running:

- The API responds at `http://localhost:8080/api/v1/tasks`. Send one of the `API_KEYS` in the `X-API-Key` header.
- The documentation is available at `http://localhost:8080/_dovela`. Open it with `DOCS_ACCESS_KEY`.
- `docker compose run --rm test` runs `dovela check`, `go vet` and the tests.

The `README.md` file of the new project describes its structure and explains how to add a resource.

To add Dovela to an existing module:

```sh
go get -tool github.com/LautaroTiamat/dovela/cmd/dovela
go get github.com/LautaroTiamat/dovela
go get github.com/LautaroTiamat/dovela/contrib/gormdovela   # if you use GORM
go get github.com/LautaroTiamat/dovela/contrib/sqldovela    # if you use database/sql
go tool dovela init          # writes dovela.json; adjust the layer paths
```

Organize the module in layers. These are the paths that `init` proposes. You can change them in `dovela.json`:

```
internal/domain/...         entities, business rules, errors   (imports no other layer)
internal/ports/...          interfaces: inbound (use cases) and outbound (repositories)
internal/app/...            use cases implementing the inbound ports
internal/adapters/http/...  handlers: methods with //dovela:route
internal/adapters/db/...    outbound adapters implementing the outbound ports
```

Generate the code, then start the service from `main`. `dovela.Run` reads the configuration from environment variables, validates it, sets up logging, serves requests and shuts down gracefully:

```go
//go:generate go tool dovela generate

type Config struct {
	dovela.Settings                // APP_*, HTTP_*, API_KEYS, DOCS_*, LOG_*
	DB   sqlserver.Settings        // DB_HOST, DB_NAME, DB_USER, DB_PASSWORD…
	Pool gormdovela.Settings       // pool sizes, slow query threshold…
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	db, err := gormdovela.Setup(svc, c.DB.Dialector(c.Name), c.Pool) // pool, readiness, simulator, close
	if err != nil {
		return nil, err
	}
	return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
}

func main() {
	cfg := Config{Settings: dovela.Settings{Name: "bookstore"}}
	dovela.Run(&cfg, cfg.Start)
}
```

[Running a service](docs/CONFIGURATION.md) lists every variable. You can also start the service without `dovela.Run`. In that case, create the settings in code with `s := dovela.DefaultSettings()`, change the values you need, and pass them to `dovelagen.New(deps, s.Options()...)`. Then call `srv.ListenAndServe(ctx, ":8080")`. Values such as keys, limits, timeouts and the documentation settings are always set through `Settings`. Options (`dovela.With…`) add what only code can provide, such as a logger, a token verifier or health checks.

```sh
go generate ./... && go build ./...   # or: go tool dovela build ./...
go tool dovela check                  # in CI: rules pass and generated code is current
```

The documentation interface is served at `/_dovela/`. The `DOCS_PREFIX` variable changes this path. Sign in with the documentation access key. The interface adapts to any screen size, follows the light or dark theme of the system, and is available in English and Spanish. Each reader can change the theme and the language from the top bar, and the browser remembers the choice. Pages load without a full reload and remain usable without JavaScript.

The framework writes its own messages to API clients in English. These include problem titles, built-in errors and validation messages. With `APP_LANGUAGE=es`, these messages are written in Spanish. Error codes and the messages of your application do not change.

The documentation interface opens in the language set by `APP_LANGUAGE`, unless `DOCS_LANGUAGE` sets a different one:

```sh
APP_LANGUAGE=en    # API messages in English
DOCS_LANGUAGE=es   # docs open in Spanish
```

Diagrams, including the SVG and Mermaid downloads, use the language of the reader. Text that comes from your code, such as summaries, descriptions and error messages, is shown as written.

[`examples/bookstore`](examples/bookstore) is a complete application with eight endpoints, including an event stream, a WebSocket and a CSV export. It uses transactions, SQLite and simulations. [`examples/bookstore-sql`](examples/bookstore-sql) builds the same catalog on `database/sql` with hand-written SQL. It has five endpoints, without the event stream, the WebSocket and the CSV export.

## Commands

| Command | What it does |
|---|---|
| `dovela new [-module path] <dir>` | Creates a new project with a service that has one resource, SQL Server and Docker. By default, the module path is the name of the directory. |
| `dovela init [-name name]` | Creates `dovela.json` for the module. By default, the name is the last element of the module path. |
| `dovela generate [-q]` | Checks the rules and writes the generated package. It fails if a rule reports an error. With `-q`, it prints nothing when it succeeds. |
| `dovela check` | Checks the rules and verifies that the generated code is up to date, without writing any files. Use it in CI. |
| `dovela build [go build flags]` | Generates the code, then runs `go build` with the given arguments, or with `./...` if there are none. |
| `dovela openapi [-o file]` | Prints the OpenAPI 3.1 document. |
| `dovela asyncapi [-o file]` | Prints the AsyncAPI 3.0 document of the event streams and the WebSockets. |
| `dovela diagram [-format svg\|mermaid] [-o file] flow\|sequence <endpoint-id>` | Prints a diagram of an endpoint. |
| `dovela diagram [-format svg\|mermaid] [-o file] er\|architecture` | Prints the data model or the architecture map. |
| `dovela rules` | Lists every rule with its ID. |
| `dovela version` | Prints the version of Dovela. |

The `init`, `generate`, `check`, `openapi`, `asyncapi` and `diagram` commands accept `-C <dir>` to run in another directory of the module. The `build` command accepts it as its first argument. Diagrams are produced in SVG unless `-format mermaid` is given.

Each release also publishes the command as a container image, `ghcr.io/lautarotiamat/dovela`, for projects that do not install Go tools. Run it in the directory of the module, for example `docker run --rm -v "$PWD:/src" ghcr.io/lautarotiamat/dovela:1.3.2 check`.

## Modules

All modules are released together, under the same version number. The framework module contains the core. Each integration is a separate module, so an application downloads only the dependencies of the integrations it uses.

| Module or package | What it is |
|---|---|
| `github.com/LautaroTiamat/dovela` | The framework. It includes `Settings`, `Run`, the server, authentication, limits, the documentation interface and simulations. |
| `…/dovela/cmd/dovela` | The command-line tool, with the `new`, `init`, `generate`, `check`, `build`, `openapi`, `asyncapi`, `diagram`, `rules` and `version` commands. |
| `…/dovela/fault` | Application errors with a kind and a stable code. The framework converts them into problem responses. |
| `…/dovela/page` | Pagination by page number or by cursor. The domain and the use cases can use it. |
| `…/dovela/etag` | Entity tags for optimistic concurrency (`ETag`, `If-Match`). |
| `…/dovela/live` | Event streams (`live.Events`), WebSockets (`live.Socket`) and hubs that send each event to the clients subscribed to it. |
| `…/dovela/schedule` | Scheduled tasks, by cron expression or interval, shared among the replicas. |
| `…/dovela/env` | Fills configuration structs from environment variables, and reads secrets from `_FILE` files. `dovela.Run` uses it. |
| `…/dovela/trace` | Records what happened inside a request (components, errors and SQL) for the documentation and the exporters. |
| `…/dovela/rt` | The runtime of generated code. Applications do not call it. |
| `…/dovela/messaging` | Transactional outbox, relay, consumers, inbox, dead letters and message signing. It works with any broker. |
| `…/dovela/contrib/gormdovela` | Support for GORM. It provides the unit of work, simulations and pagination, settings for `sqlserver`, `postgres` and `mysql`, and the `outbox`, `queue` and `tasks` stores. |
| `…/dovela/contrib/sqldovela` | Support for `database/sql` (hand-written SQL, sqlc or sqlx). It offers the same features and subpackages as `gormdovela`. |
| `…/dovela/contrib/oidcdovela` | Bearer tokens from any OpenID Connect provider, and single sign-on for the documentation. |
| `…/dovela/contrib/redisdovela` | Support for Redis or Valkey. It shares rate limits, idempotency keys, documentation sessions and revoked API keys among the replicas. It also includes `streams`, a broker, and `broadcast`, which delivers the events of a hub to every replica. |
| `…/dovela/contrib/rabbitdovela` | A `messaging` broker on RabbitMQ 3.13 or newer. |
| `…/dovela/contrib/kafkadovela` | A `messaging` broker on Apache Kafka 3.9 or newer. |
| `…/dovela/contrib/oteldovela` | OpenTelemetry traces and metrics, exported through OTLP or to Prometheus. |
| `…/dovela/contrib/grpcdovela` | Serves the operations over gRPC, without a `.proto` file to maintain. |
| `…/dovela/contrib/wsdovela` | The WebSocket protocol for handlers that return `live.Socket`. |

## Documentation

[docs/README.md](docs/README.md) is the index of the documentation. Every document is also available in [Spanish](docs/es/README.md). The complete documentation can also be read and searched on the [website](https://lautarotiamat.github.io/dovela/).

- [Conventions](docs/CONVENTIONS.md): the patterns that Dovela recognizes. Read this document first.
- [Running a service](docs/CONFIGURATION.md): `dovela.Run`, environment variables and database setup.
- [Databases](docs/DATABASES.md): GORM (`contrib/gormdovela`) or `database/sql` (`contrib/sqldovela`), SQL Server, PostgreSQL and MySQL, units of work, simulations and outages.
- [Validation](docs/VALIDATION.md): the `validate` tag.
- [Authentication](docs/AUTHENTICATION.md): API keys and OpenID Connect bearer tokens (`contrib/oidcdovela`), scopes, and the caller in handlers.
- [Resilience](docs/RESILIENCE.md): load shedding, a memory guard that keeps the service within the memory limit of its container, rate limits per IP address and per caller shared among replicas (`contrib/redisdovela`), and circuit breakers around outbound ports.
- [Idempotency](docs/IDEMPOTENCY.md): safe retries of POST and PATCH with `Idempotency-Key`, stored in memory or in Redis.
- [Traces and metrics](docs/OBSERVABILITY.md): optional OpenTelemetry and Prometheus support with `contrib/oteldovela`, logs and the audit log.
- [Transports](docs/TRANSPORTS.md): gRPC (`contrib/grpcdovela`) and messaging with a transactional outbox, a relay and consumers (`dovela/messaging`, with Kafka, RabbitMQ, or Valkey or Redis Streams).
- [Real time](docs/REALTIME.md): event streams (server-sent events) and WebSockets to browsers and other clients, shared among replicas through Valkey or Redis.
- [Background jobs](docs/JOBS.md): a queue in the application's database (`contrib/sqldovela/queue`, `contrib/gormdovela/queue`), with the consumers of `messaging`.
- [Scheduled tasks](docs/SCHEDULING.md): cron expressions and intervals (`schedule`), shared by the replicas through the application's database, with a page in the docs.
- [Rules](docs/RULES.md): every check, with examples of how to fix each violation.
- [Architecture](docs/ARCHITECTURE.md): how the framework works internally.
- [Compatibility](docs/COMPATIBILITY.md): what the compatibility promise covers and how it is enforced.
- [Security](docs/SECURITY.md): the security model and the operator checklist.
- [Threat model](docs/THREAT_MODEL.md): what the framework protects, against whom, and what remains the responsibility of the application.
- [Releasing](docs/RELEASING.md): how the modules are versioned, tagged and published.

## Contributing and security

Ask questions and share ideas in [GitHub Discussions](https://github.com/LautaroTiamat/dovela/discussions), in English or Spanish. Report bugs as [issues](https://github.com/LautaroTiamat/dovela/issues).

[CONTRIBUTING.md](.github/CONTRIBUTING.md) explains how to build and test the repository and what a change requires. Report vulnerabilities privately, as described in the [security policy](.github/SECURITY.md). Do not report them in a public issue.

## Status

Dovela follows [semantic versioning](https://semver.org). Within v1, an upgrade never breaks a working application. See [COMPATIBILITY.md](docs/COMPATIBILITY.md) for details.

The framework, `messaging` and the `contrib` modules are released together, under the same version number. Each `contrib` module requires the framework of the same version, so `go get` keeps them compatible. Every release supports the two most recent Go releases.

## License

[MIT](LICENSE)
