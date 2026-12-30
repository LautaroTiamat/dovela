# How Dovela works

**English** · [Español](es/ARCHITECTURE.md)

Dovela has two parts. One part works at build time, and the other works at run time. A manifest connects the two parts.

```
           build time                                    run time
┌───────────────────────────────┐            ┌─────────────────────────────────┐
│ your packages + dovela.json   │            │ dovelagen.New(Deps, options)    │
│        │                      │            │   builds the dependency graph   │
│        ▼                      │            │   wraps ports in tracing        │
│ analyzer (go/packages, types) │            │   dovela.New(App{...})          │
│   rules  → diagnostics        │            │        │                        │
│   model  → manifest           │  generated │        ▼                        │
│        │                      │  package   │ middleware → routes → handlers  │
│        ▼                      │ ─────────► │ docs UI (/_dovela) ← manifest   │
│ codegen → routes, wiring,     │            │ simulations: tx + trace,        │
│   tracing, OpenAPI, manifest  │            │   always rolled back            │
└───────────────────────────────┘            └─────────────────────────────────┘
```

## Build time

The command `go tool dovela generate` (`cmd/dovela`) runs these steps:

1. **Configuration** (`internal/config`). The command reads and validates `dovela.json` (DOV001).
2. **Loading** (`internal/analyzer`). The analyzer loads the layer packages with full type information, using `golang.org/x/tools/go/packages`. Then it assigns each package to its layer (DOV002 to DOV004). Like `go build`, it sees only the files of the default build for the platform where it runs. It does not analyze files that are excluded by build constraints (DOV005, see [RULES.md](RULES.md#build-constraints)).
3. **Analysis.** Every step works on `go/types` objects. Only DOV702 and DOV703 judge a value by its name. The steps run in this order:
   - Imports between layers, either direct or through packages outside the layers (DOV010).
   - Stray directives on statements, fields and types (DOV100).
   - `fault` error declarations (DOV4xx).
   - Ports, their implementations and their direction (DOV2xx).
   - GORM models, which become the tables of the data model, and the unit-of-work checks for GORM and `database/sql` (DOV500 in the outbound adapters, DOV501 in the other layers), and for sqlx and pgx handles (DOV502).
   - Handlers, inputs, validation rules, outputs and the doc comments of endpoints (DOV1xx).
   - Use cases.
   - **Flows**. The analyzer goes through each handler and each use case. It records the port calls, the guards (`if cond { return ErrX }`), the domain calls, the transactions and the tables that each adapter uses. It also follows calls transitively to find every error that an endpoint can return.
   - The **dependency graph**, built from the `NewXxx` constructors (DOV3xx).
   - The doc comments of ports and of the other exported types (DOV108, DOV600).
   - Security checks (DOV7xx).
4. **Manifest** (`internal/model`). The results of the analysis become a versioned JSON description of the application. This description contains the endpoints with their flows and responses, the use cases, the ports, the tables, the errors and the architecture map. The manifest also holds a digest of the analyzed sources, of `dovela.json` and of the version of the tool. For this reason, any change to these inputs, or a new release of the tool, changes the generated code.
5. **Code generation** (`internal/codegen`, with `internal/openapi`). The generator writes the following files and formats the Go files with `gofmt`:
   - `zz_dovela_routes.go`, when there are endpoints. It contains one adapter per endpoint. Each adapter binds the parameters and the body, runs validation, calls the handler and writes the response. Binding and validation are plain generated code that calls the helpers of package `rt`. No reflection is used to decide what to bind or check.
   - `zz_dovela_app.go`. It contains `Deps`, `New` and the constructor calls in dependency order, `OpenAPI` and `Manifest`, and the generation checks of the code (see [COMPATIBILITY.md](COMPATIBILITY.md#generations-of-generated-code)).
   - `zz_dovela_trace.go`, when a constructor receives a port. It contains a decorator for each of those ports. The decorator opens a span for each call to a method whose first parameter is a `context.Context`. When `resilience.breakers` is on, it also contains the circuit breakers of the outbound ports.
   - `dovela.manifest.json` and `dovela.openapi.json`, embedded with `go:embed`.

   Generation runs only when there are no errors. Every run produces the same output. The generator rewrites only the files that changed and removes generated files that are no longer needed. It never changes files in the output directory that it does not own. The command `dovela check` runs the same steps in memory and compares the bytes, ignoring line endings. [CONVENTIONS.md](CONVENTIONS.md#generated-package) describes the generated package from the point of view of the application.

The commands `dovela openapi`, `dovela asyncapi` and `dovela diagram` run the same analysis. Instead of writing the package, they print the OpenAPI document, the AsyncAPI document or a diagram. The command `dovela new` creates a project from the template in `internal/scaffold`.

## Run time

The function `dovela.New` (package `dovela`) performs these tasks:

- It applies the options and rejects invalid settings.
- It decodes the manifest.
- It registers the generated routes on a `net/http` mux. Requests that do not match any route receive problem documents. The response is `404 route_not_found`, or `405 method_not_allowed` with an `Allow` header.
- It serves `GET /healthz`, `GET /readyz` and the docs UI under `DOCS_PREFIX` (`/_dovela` by default). These paths are served before the application's routes.
- It rejects unsafe configurations. Examples are endpoints that need a key or a token when nothing is configured to check it, and routes under the docs prefix. Another example is a docs UI that has neither an access key of 32 characters or more nor single sign-on.
- It wraps everything in the middleware chain.

Every request goes through the middleware chain in this order:

1. Request ID and client IP.
2. Observers.
3. Security headers.
4. Allowed hosts (`421`).
5. CORS. A preflight request is answered after the rate limit, so it counts against the limit.
6. Rate limit per client address (`429`).
7. Memory guard and load shedding (`HTTP_MAX_IN_FLIGHT`, `503 overloaded`).
8. Checks of `Content-Encoding` and of the body size.

After that, the route runs. The rate limit of the endpoint by address, authentication, the rate limits per caller, the handler timeout, conditional `GET` requests and idempotency keys run around the generated adapter. Panic recovery, the access log and the audit log wrap the whole request. Health checks have no rate limit and are not logged. Observers do not see health checks or the docs, and load shedding does not count them.

Errors become RFC 9457 problem documents (`application/problem+json`). A problem document contains `type`, `title`, `status`, `detail`, `instance`, a stable `code` and the `request_id`. For invalid input, it also contains `errors`, with one entry per field. An error with [extensions](CONVENTIONS.md#error-extensions) also contains `extensions`, an object of string values that the application sets. The framework writes its own titles and messages in the language set by `APP_LANGUAGE`. A handler that runs out of time answers `503 timeout`. Errors that are not `fault` errors become `500 internal_error` and are logged. No internal details reach the client.

### Docs UI

The docs UI (`internal/ui`) renders the manifest with `html/template`, in English or Spanish. It includes its own embedded styles, scripts and icons. Readers sign in with the docs access key or with single sign-on (see [AUTHENTICATION.md](AUTHENTICATION.md#signing-in-to-the-docs)). These are the main paths that the UI serves under the prefix:

| Path | Contents |
|---|---|
| `/` | Overview of the application: its layers, its counts and how to authenticate. The side menu lists the endpoints by tag. |
| `/endpoints/{id}` | One endpoint: its parameters, body, responses, errors, flow and sequence diagrams, and the console to try it. |
| `/model` | The data model: the tables and their relations. A search box finds a table or a column in the diagram. |
| `/architecture` | The architecture map: layers, ports and adapters. |
| `/errors` | The error catalog. |
| `/openapi.json`, `/manifest.json` | The OpenAPI document and the manifest. |
| `/asyncapi.json` | The AsyncAPI document of the event streams and the WebSockets, when the application has any (see [REALTIME.md](REALTIME.md#logs-metrics-and-tools)). |
| `/diagrams/{name}` | A diagram in SVG or Mermaid format, for download. |
| `/dead-letters`, `/tasks` | Dead letters and scheduled tasks, when the server has them (`WithDeadLetters`, `WithTasks`). |

Diagrams (`internal/diagram`) are SVG images generated on the server. They are styled with classes, so they follow the light and dark themes. They can also be exported to Mermaid. In the UI, a diagram opens scaled to fit its box. Readers can zoom with the buttons, with Ctrl and the mouse wheel, with a pinch gesture, or with the + − 0 keys. They can move around the diagram by dragging or scrolling, and they can show it in full screen. A large data model is laid out in more columns, so that its width stays close to its height.

### Simulations and traced sends

From the page of an endpoint, a reader can run a **simulation** or **send** a real request.

A simulation (`internal/sim`) works in these steps:

1. Every configured `Simulator` begins a transaction and puts it in the request context. There is one `Simulator` per database. If one of them fails, the transactions that already began are rolled back.
2. A trace recorder is attached to the request.
3. The real handler chain runs with an in-memory request and a reduced middleware chain. The reduced chain has no access log, no CORS and no rate limit.
4. The simulation collects the spans from the tracing decorators. It also collects the SQL from `gormdovela.Instrument` or from the instrumented driver of `sqldovela`.
5. The transactions are always rolled back, including after panics and errors.

The docs UI offers simulations only when all of these conditions are met:

- The analyzer found no database access outside the transaction of the request context in an outbound adapter (DOV500). Such access in another layer, or on a sqlx or pgx handle, leaves simulations on (DOV501 and DOV502), and the page of the endpoint names the places.
- The server has a `Simulator`.
- `DOCS_SIMULATION` allows simulations. They are off in production.
- The endpoint is not marked with `//dovela:nosimulate`.

At run time, the instrumented databases reject the statements of a simulation that do not run in its transaction. At most two simulations run at the same time.

A send is a real request. It goes through the complete middleware chain, as if it came from the reader's address, and its changes are committed. A trace recorder shows what happened inside the request. At most four sends run at the same time.

## Repository layout

| Path | Contents |
|---|---|
| `dovela.go`, `options.go`, `middleware.go`, `hardening.go` | Runtime: the server, the options, the middleware and the protocol checks |
| `ratelimit.go`, `endpointrates.go`, `resilience.go`, `memory.go` | Rate limits, load shedding and circuit breakers, and the memory guard |
| `hosts.go`, `listener.go`, `tls.go` | Allowed hosts, the connection limit, and HTTPS with certificates reloaded from files |
| `auth.go`, `apikeys.go`, `apikeys_rotation.go` | Authentication: API keys (named, loaded from files, revoked), bearer tokens, the caller and its scopes |
| `idempotency.go` | Idempotency keys |
| `audit.go` | The audit log |
| `docs_signin.go`, `docs_store.go`, `docs_audit.go` | The docs UI: single sign-on, state shared among replicas, and the record of reader actions |
| `deadletters.go`, `tasks.go` | The docs pages for dead letters and scheduled tasks |
| `events.go`, `live/` | Event streams: how they are sent, and the hub that delivers published events to subscribers (public) |
| `sockets.go` | WebSockets: the handshake, the messages and their answers. The protocol is in `contrib/wsdovela` |
| `transport.go` | Operations, `Invoke` and `Transport`: running operations from other transports |
| `settings.go`, `run.go` | `Settings`, `Run` and `Service`: starting a service from environment variables |
| `schedule/` | Scheduled tasks: the scheduler (public) |
| `env/` | Loading structs from environment variables (public) |
| `etag/`, `page/` | Entity tags for optimistic concurrency, and offset and cursor pagination (public) |
| `fault/` | Typed errors with stable codes (public) |
| `rt/` | Helpers that the generated code calls: parsing, validation, JSON, the generation checks and the calls to the circuit breakers (public) |
| `trace/` | Spans and SQL records (public) |
| `messaging/` | Transactional outbox, relay, consumer and inbox, for any broker (separate module) |
| `cmd/dovela/` | The CLI |
| `build/` | The `Dockerfile` of the container image of the CLI, outside the package directories that `go mod vendor` copies |
| `internal/config/` | `dovela.json` |
| `internal/analyzer/` | Rules and model extraction |
| `internal/codegen/` | Code generation |
| `internal/model/` | Manifest types (versioned) |
| `internal/openapi/` | OpenAPI 3.1 generation |
| `internal/diagram/` | SVG and Mermaid diagrams |
| `internal/ui/` | Docs UI: templates, assets, sessions and translations |
| `internal/sim/` | Simulations and traced sends |
| `internal/scaffold/` | The project template of `dovela new` |
| `internal/kinds/` | The HTTP status of each `fault` kind, shared by the analyzer and the runtime |
| `internal/lang/` | The messages that the framework writes to clients, in English and Spanish |
| `internal/resil/` | The circuit breakers |
| `internal/respond/`, `internal/membody/`, `internal/jsonopt/` | Writing JSON responses, reading request bodies, and the JSON decoding options |
| `internal/clientkey/`, `internal/reason/`, `internal/tracehook/` | Small helpers: how rate limits group client addresses, the reasons for failed task runs, and the hooks of package `trace` |
| `internal/apicheck/`, `internal/testmod/` | Tests: the public API check, and the test applications of the analyzer and the generator |
| `contrib/gormdovela/` | GORM integration (separate module). The folders `sqlserver/`, `postgres/` and `mysql/` hold the dialect settings |
| `contrib/sqldovela/` | `database/sql` integration (separate module): unit of work, simulator and an instrumented driver. The folders `postgres/`, `mysql/` and `sqlserver/` hold the dialect settings |
| `contrib/sqldovela/outbox/`, `contrib/gormdovela/outbox/` | The outbox and inbox of `messaging`, stored in the application's database |
| `contrib/sqldovela/queue/`, `contrib/gormdovela/queue/` | A queue of background jobs in the application's database. It is a message broker for `messaging` that uses a table |
| `contrib/sqldovela/tasks/`, `contrib/gormdovela/tasks/` | The state of the scheduled tasks, stored in the application's database |
| `contrib/grpcdovela/` | gRPC transport (separate module): a contract built at startup from the operations, plus reflection and health |
| `contrib/oidcdovela/` | OpenID Connect (separate module): bearer tokens through a `dovela.TokenVerifier`, and single sign-on to the docs through a `dovela.DocsSignIn` |
| `contrib/rabbitdovela/` | RabbitMQ (separate module): a message broker for `messaging` that uses quorum queues |
| `contrib/kafkadovela/` | Apache Kafka (separate module): a message broker for `messaging` that uses consumer groups |
| `contrib/redisdovela/` | Redis or Valkey (separate module): rate limits shared among replicas (a `dovela.RateLimiter`), Idempotency-Keys, the docs state and API key revocations. The folder `streams/` is a message broker for `messaging` that uses Streams, and `broadcast/` shares a `live.Hub` among replicas |
| `contrib/wsdovela/` | WebSockets (separate module): the protocol for the handlers that return a `live.Socket` |
| `contrib/oteldovela/` | OpenTelemetry traces and metrics (separate module), built on `dovela.Observer` and `trace.Hooks` |
| `examples/bookstore/` | Complete example that uses GORM (separate module) |
| `examples/bookstore-sql/` | The same example with `database/sql` and `sqldovela` (separate module) |
| `api/`, `messaging/api/`, `contrib/*/api/` | Snapshots of the public API of each module (see [COMPATIBILITY.md](COMPATIBILITY.md)) |
| `scripts/` | CI and repository tools. `docs/` compiles the Go examples of the docs. `wiki/` checks the links and translations of the docs and builds the wiki. `load/` runs the memory test. `security/` runs the security scanners. `scaffold-check.sh` checks the project created by `dovela new`. `github/setup.sh` applies the settings of the GitHub repository |
| `site/` | The website (separate module). It is a static site generator that builds the pages published on GitHub Pages, in English and Spanish. It uses the READMEs, `docs/`, the changelog and the diagrams of `examples/bookstore`. The files of `site/static/`, such as the verification files of search engines, are published as they are |
| `testdata/`, `.clusterfuzzlite/` | The fuzzing corpus, and the setup for continuous fuzzing |
| `docs/`, `docs/es/` | The documentation, in English and Spanish. It is also published as the website and the wiki |
| `.github/` | Workflows, the contributing guide, the security policy, the code of conduct, and the issue and pull request templates |
