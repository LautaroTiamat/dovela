# Conventions

**English** · [Español](es/CONVENTIONS.md)

Dovela recognizes a small set of code patterns. When your code follows them, the framework generates routes, wiring, documentation and traces from it. When your code breaks one of them, the build fails. The diagnostic names the rule (`DOVxxx`), gives the position and offers a hint. [RULES.md](RULES.md) lists every rule. The [README](../README.md#commands) lists the commands of the `dovela` tool.

## dovela.json

The `dovela.json` file is located at the root of the module. This is an example:

```json
{
  "version": 1,
  "app": { "name": "Bookstore", "version": "1.0.0", "description": "Books with stock and sales." },
  "output": "internal/dovelagen",
  "layers": {
    "domain":      ["internal/domain"],
    "ports":       ["internal/ports"],
    "application": ["internal/app"],
    "inbound":     ["internal/adapters/rest"],
    "outbound":    ["internal/adapters/store"]
  },
  "security": { "default": "apikey", "apiKeyHeader": "X-API-Key" },
  "rules": { "allowUndocumented": false },
  "simulation": { "disabled": false },
  "database": { "outages": true, "conflicts": true },
  "resilience": { "breakers": true, "overload": true },
  "http": { "idempotency": true },
  "schemas": { "responseRequired": true, "responseNullable": true, "errorExamples": true }
}
```

| Field | Meaning |
|---|---|
| `version` | Format version of this file. It is required. The current value is `1`. |
| `app` | Name, version and description of the application. They are shown in the documentation and in OpenAPI. `app.name` is required. |
| `output` | Directory of the generated package. The default is `internal/dovelagen`. |
| `layers` | Package patterns for each layer, relative to the module root. A pattern of the form `dir/...` includes subpackages. Each layer needs at least one pattern. Each pattern must match a package (DOV003). Each package belongs to exactly one layer (DOV004). |
| `security.default` | Security of the endpoints that have no `//dovela:security` directive. The values are `apikey` (the default), `bearer`, `apikey bearer` (either one) and `none`. See [AUTHENTICATION.md](AUTHENTICATION.md). |
| `security.apiKeyHeader` | Header that carries API keys. The default is `X-API-Key`. |
| `rules.allowUndocumented` | Reports missing doc comments on endpoints, ports and port methods (DOV108) as warnings instead of errors. |
| `simulation.disabled` | Turns off simulations. It also turns off the unit-of-work checks that keep simulations safe (DOV500, DOV501 and DOV502). |
| `database.outages` | Documents `503 database_unavailable` on every endpoint that reaches the database. Enable it when you open the database with `Open` or `Setup` from `gormdovela` or `sqldovela`, because these functions return that response (see [CONFIGURATION.md](CONFIGURATION.md)). Off by default. |
| `database.conflicts` | Documents `503 transaction_conflict` on every endpoint that reaches the database. Enable it when you open the database with `gormdovela` or `sqldovela` and a dialect package. These packages return that response when the database server aborts a transaction because of a conflict with another transaction (see [DATABASES.md](DATABASES.md#conflicts)). Off by default. |
| `resilience.breakers` | Generates a circuit breaker around every call to an outbound port. It also documents `503 dependency_unavailable` on the endpoints that call an outbound port. See [RESILIENCE.md](RESILIENCE.md). Off by default. When it is off, the generated code does not change. |
| `resilience.overload` | Documents `503 overloaded` on every endpoint. Use it for services that set `HTTP_MAX_IN_FLIGHT` or run with a memory limit, because the memory guard also returns this response. It changes only the documentation. Off by default. |
| `http.idempotency` | Documents the `Idempotency-Key` header on every `POST` and `PATCH` endpoint that accepts it. It also documents the `Idempotent-Replayed` response header and the errors `400 invalid_idempotency_key`, `409 idempotency_in_progress`, `422 idempotency_key_reused` and `503 dependency_unavailable`. Enable it when the service runs with `HTTP_IDEMPOTENCY` on (see [IDEMPOTENCY.md](IDEMPOTENCY.md#in-the-docs-and-openapi)). It changes only the documentation. Off by default. |
| `schemas.responseRequired` | Lists as required, in the struct types that the service only sends, every property that is always written. See [Required and nullable fields of responses](#required-and-nullable-fields-of-responses). It changes only the documentation. Off by default. |
| `schemas.responseNullable` | Says, in the same types, exactly which properties can be `null`: a nil list or map is sent as `null`. It changes only the documentation. Off by default. |
| `schemas.errorExamples` | Adds to the OpenAPI document an example of each error code of each response, and lists in the error catalog the names of the [extensions](#error-extensions) of each error. It changes only the documentation. Off by default. |

Unknown fields are rejected. This prevents a typo from disabling a setting without notice. The file is checked before anything else, and its problems are reported as DOV001. The file must meet these rules:

- `version` cannot be newer than the version of Dovela that reads the file.
- `app.name` contains only letters, digits, spaces, `.`, `_` and `-`. It starts with a letter or a digit and has at most 64 characters.
- `output` and the layer patterns are clean paths inside the module. They are relative to the module root and use forward slashes.
- The last directory of `output` gives the name of the generated package. It is converted to lower case, and the characters that a package name cannot contain are removed. For example, `internal/dovela-gen` gives `dovelagen`. The result must not be a Go keyword.
- `security.apiKeyHeader` has 1 to 64 characters. Only letters, digits and `-` are allowed.

`go tool dovela init` writes a starter `dovela.json`. The application takes its name from the last element of the module path, without a `/vN` suffix, or from the `-name` flag. The layers are `internal/domain/...`, `internal/ports/...`, `internal/app/...`, `internal/adapters/http/...` and `internal/adapters/db/...`. Adjust the patterns to match your packages.

## Layers and imports

Dependencies point inward. The table shows which layers each layer may import.

| Layer | May import |
|---|---|
| domain | no other layer |
| ports | domain |
| application | ports, domain |
| inbound adapters | ports, domain |
| outbound adapters | ports, domain |

A package can always import other packages of its own layer. No layer may import the generated package. Only the composition root (`main`) imports it. The packages outside the layers, such as `cmd/` and shared utilities, are not checked. However, a layer that reaches a forbidden layer through one of these packages is still an error. All these violations are reported as DOV010.

## Errors

Declare every error that a client can see as a package-level variable. The usual place is the domain layer.

```go
var (
	// ErrBookNotFound is returned when no book has the requested ID.
	ErrBookNotFound = fault.NotFound("book_not_found", "The book does not exist.")
	// ErrOutOfStock is returned when a sale asks for more copies than available.
	ErrOutOfStock = fault.Conflict("out_of_stock", "There are not enough copies in stock.")
)
```

The code and the message must be constant strings (DOV400). Codes must be unique (DOV401). A code uses snake_case. It starts with a lower-case letter, contains only lower-case letters, digits and `_`, and has at most 64 characters. Codes are part of your API contract. Do not reuse the codes that the framework itself returns, such as `invalid_input`. Reusing one of them produces a DOV401 warning. The constructor determines the HTTP status.

| Constructor | Status |
|---|---|
| `fault.Invalid` | 400 |
| `fault.Unauthenticated` | 401 |
| `fault.Forbidden` | 403 |
| `fault.NotFound` | 404 |
| `fault.Conflict` | 409 |
| `fault.PreconditionFailed` | 412 |
| `fault.TooLarge` | 413 |
| `fault.Unprocessable` | 422 |
| `fault.PreconditionRequired` | 428 |
| `fault.RateLimited` | 429 |
| `fault.NotImplemented` | 501 |
| `fault.Unavailable` | 503 |
| `fault.Internal` | 500 |

`fault.New(kind, code, message)` does the same with a `fault.Kind` constant, such as `fault.KindNotFound`.

Use `fault.NotImplemented` when this deployment does not offer the operation at all, for every caller. Examples are a feature that is turned off and a feature whose tables the database lacks. Clients should not retry a `501`. Do not use it for an outage: a dependency that is down for now is `fault.Unavailable`. Mark a feature as not offered only from a definite answer, such as "the table does not exist". A check that fails, such as a timeout or a login error, must fail `/readyz` instead. Otherwise a short outage at startup turns the feature off for the life of the replica. A `501` is logged at `WARN` level, like a `4xx`, and is never stored by [idempotency](IDEMPOTENCY.md) or counted by [circuit breakers](RESILIENCE.md). A consumer of [messaging](TRANSPORTS.md#consuming) moves the message to the dead letters instead of retrying it.

Return the variable itself, or a copy with more context. These methods create such a copy:

- `ErrBookNotFound.WithDetail("book 42")` adds a detail that the client sees after the message.
- `.WithField("isbn", "is taken")` adds an error for one field. `.WithFieldErrors(...)` adds several.
- `.Wrap(err)` adds a cause. The cause is never sent to the client. It stays in the error chain and is logged when the response is a 5xx. For a `501`, it is logged only at `DEBUG` level.
- `.WithRetryAfter(5 * time.Second)` sends a `Retry-After` header, rounded up to whole seconds. It is intended for `fault.Unavailable` and `fault.RateLimited`. A duration of zero or less removes the header.
- `.WithExtension("legacy_code", "204")` adds a member to the `extensions` object of the problem document. See [error extensions](#error-extensions).

You can also build a variable from another one, as in `var ErrSoldOut = ErrOutOfStock.WithDetail("…")`. The new variable shares the code of the original one. A variable that is another error, as in `var ErrMissing = domain.ErrBookNotFound`, or that wraps it, as in `var ErrMissing = fmt.Errorf("catalog: %w", domain.ErrBookNotFound)`, stands for that error too. With several `%w` verbs, it stands for the error of the first one. A variable that code assigns again is not a copy: the endpoints that return it document every error stored in it. `errors.Is(err, ErrBookNotFound)` matches all of these copies, because it compares codes. For tests and logs, `fault.CodeOf(err)` returns the code of the first fault error in the chain, or `""` if there is none. `fault.KindOf(err)` returns its kind, or `fault.KindInternal` if there is none. `fault.As(err)` returns that fault error itself, and `false` if there is none.

The analyzer follows the calls from each handler into the use cases, the ports and the domain. It records which errors each endpoint can return. These errors appear in the responses of the endpoint, in OpenAPI (`x-dovela-errors`) and as exits in the flow diagram. A comparison, as in `errors.Is(err, ErrBookNotFound)` or `err == ErrBookNotFound`, does not count as returning the error, unless the branch returns the compared error. The analyzer also follows functions and errors stored in tables and in struct fields, and calls through interfaces and type parameters (see [DOV403](RULES.md) and [DOV404](RULES.md)). An error created inside a function, as in `return fault.NotFound("x", "…")`, is documented with its status when its code is a constant, and a DOV400 warning is reported. Any other error becomes a `500 internal_error`. The response shows only a generic message, and the error is logged with the request ID. The analysis does not depend on values. [Errors of shared code](#errors-of-shared-code) explains what this means for code that serves many resources.

### Error extensions

An extension carries a value that clients read by name, such as the code of a legacy system. `WithExtension(name, value)` returns a copy of the error with one more member in the `extensions` object of the problem document (RFC 9457). Setting a name again replaces its value. `Extensions()` returns a copy of the members.

```go
// ErrRuleFailed is returned when the legacy system refuses an operation.
var ErrRuleFailed = fault.Unprocessable("rule_failed", "A business rule of the legacy system failed.")

func legacyError(code int) error {
	return ErrRuleFailed.WithExtension("legacy_code", strconv.Itoa(code))
}
```

The client receives this document:

```json
{"type":"about:blank","title":"Unprocessable Entity","status":422,"detail":"A business rule of the legacy system failed.","instance":"/api/v1/orders","code":"rule_failed","request_id":"8f2c…","extensions":{"legacy_code":"204"}}
```

These rules apply:

- A name is in snake_case and has at most 60 bytes, as in `legacy_code`. A value is valid UTF-8 and has at most 256 bytes. Values are strings, so send a number as text, as in `"204"`.
- An error holds at most 16 extensions.
- A name or a value that breaks these rules is left out, and so is a 17th name. The error is still sent, and the runtime logs the names that it left out at `DEBUG` level. The analyzer reports constant names and values that break the rules (DOV405).
- An extension does not change the identity of the error. `errors.Is` still compares codes, and the endpoint documents the code of the variable.
- A document without extensions has no `extensions` member.

Extensions are shown to clients. They are a channel that the application controls, like the detail. Never put secrets, `err.Error()` or the text of a database driver in them. `dovela check` warns when the text of an error goes into an extension, a detail, a field message or the message of a fault error (DOV706). Event streams, WebSockets and idempotent replays send the same document. `dovela.Problem.Extensions` gives the members to transports, and `grpcdovela` adds them to `ErrorInfo` as `ext_<name>` ([transports](TRANSPORTS.md#calls)). The `DovelaProblem` schema of OpenAPI describes the `extensions` object.

With `schemas.errorExamples` in `dovela.json`, the error catalog of the documentation lists the names of the extensions of each error, and the example of the error in OpenAPI names them. The analyzer finds a name when it is a constant and `WithExtension` is called on an error variable or on a `fault` constructor, also after other methods such as `WithDetail`. It does not find a name that is set on a local variable or on the parameter of a helper function. The values are never recorded, also when they are constants. The manifest and the OpenAPI document reach every reader of the documentation, and a value can be an internal address or another detail that only the callers of the endpoint should see.

## Ports

Ports are exported interfaces in the ports layer.

```go
// Catalog manages the books for sale.
type Catalog interface {
	// AddBook adds a book to the catalog.
	AddBook(ctx context.Context, cmd CreateBook) (*domain.Book, error)
}

// BookRepository stores books.
type BookRepository interface {
	// Save inserts a new book and sets its ID.
	Save(ctx context.Context, b *domain.Book) error
}
```

- A port implemented by a type in the application layer is an **inbound** port. It represents a use case.
- A port implemented by an outbound adapter is an **outbound** port. A port returned by an outbound constructor is also outbound. This applies whether the returned type belongs to the outbound layer or to another package.
- Every port needs an implementation (DOV200). An inbound port can have at most one implementation in the application layer (DOV201). When several outbound adapters implement the same port, mark the constructor to use with `//dovela:primary` (DOV301). A port cannot be generic, and all of its methods must be exported (DOV202).
- Ports and their methods need doc comments (DOV108). These comments become the documentation.

Each port that a constructor receives is wrapped in a generated tracing decorator. Each method whose first parameter is a `context.Context` opens a span named `<Port>.<Method>`. The span records the layer and the implementation. The layer is application for inbound ports and outbound for outbound ports. Other methods are passed through without a span. As a result, simulations show each call with its layer, implementation, duration and error, and your application needs no tracing code.

## Unit of work

A port method that receives a `func(context.Context) error` is a unit of work.

```go
// UnitOfWork runs a function atomically.
type UnitOfWork interface {
	// WithinTx runs fn in a transaction.
	WithinTx(ctx context.Context, fn func(ctx context.Context) error) error
}
```

Use cases that call it are marked as *transactional*. The flow diagram draws the transaction frame around them. With GORM, the outbound adapter embeds `gormdovela.TxManager`.

```go
// UnitOfWork implements ports.UnitOfWork with database transactions.
type UnitOfWork struct{ *gormdovela.TxManager }

// NewUnitOfWork creates the unit of work.
func NewUnitOfWork(db *gorm.DB) *UnitOfWork { return &UnitOfWork{gormdovela.NewTxManager(db)} }
```

**Outbound adapters must access the database through the request context**, with `gormdovela.Conn(ctx, r.db)`. This way, every query joins the current transaction. This includes the transaction of a simulation, which is always rolled back. If an adapter uses `r.db` directly, the build fails with DOV500, because a simulation would write real data. The same access in code of another layer is a warning (DOV501), and so is a statement on a sqlx or pgx handle (DOV502). These warnings do not turn simulations off. The docs console names the places that a simulation does not roll back.

The same rule applies to `database/sql`, with `sqldovela.Conn(ctx, r.db)`. Use `sqldovela.WithinTx` or `sqldovela.TxManager` to implement the unit of work. See [Databases](DATABASES.md).

### Repository helpers

`gormdovela` converts the common GORM results into domain errors. This keeps repositories short.

```go
// Get loads a book, or returns domain.ErrBookNotFound.
func (r *BookStore) Get(ctx context.Context, id int64) (domain.Book, error) {
	row, err := gormdovela.Get[bookRow](gormdovela.Conn(ctx, r.db).Where("id = ?", id), domain.ErrBookNotFound)
	return row.toDomain(), err
}

// Update saves a book that is still at version from.
func (r *BookStore) Update(ctx context.Context, b domain.Book, from int64) error {
	res := gormdovela.Conn(ctx, r.db).Model(&bookRow{}).
		Where("id = ? AND version = ?", b.ID, from).
		Updates(map[string]any{"title": b.Title, "version": gorm.Expr("version + 1")})
	return gormdovela.Applied(res, domain.ErrBookChanged, domain.ErrDuplicateISBN)
}
```

- `Get[M](q, notFound)` runs `Take` and returns `notFound` when no row exists. It counts as a read of the table of `M`.
- `Applied(res, notFound, duplicate)` returns `notFound` when a write changed no row. It returns `duplicate` on a duplicate key, which GORM reports as `gorm.ErrDuplicatedKey`. This requires the `TranslateError` option, which `gormdovela.Open` sets. In any other case, it returns the error of the statement. Pass `nil` for a result that you do not expect.
- Both functions receive the domain errors as arguments. Because of this, the analyzer still sees these errors and documents them on every endpoint that reaches the repository.

## Constructors and wiring

Every handler, use case and adapter that takes part in a request needs an exported constructor named `NewXxx`. The constructor must be in the application, inbound or outbound layer. A constructor returns `T`, `*T` or a port, optionally followed by an `error`. It cannot be variadic. When the handler methods have a pointer receiver, the constructor must return the pointer (DOV300, DOV303). Generic functions are not treated as constructors. The constructor parameters are resolved as follows:

- A **port** parameter receives the implementation of the port, wrapped in the tracing decorator.
- A parameter whose type is returned by another constructor receives the result of that constructor.
- Any other parameter, such as `*gorm.DB` or a configuration struct, becomes a field of the generated `Deps` struct. The comment of the field says which constructor needs it. Fields that can be nil (pointers, interfaces and maps) are checked. A nil value makes `New` fail with `<package>: Deps.<Field> is required`.

Each `Deps` field takes its name from the type of the parameter. For example, `*gorm.DB` gives `DB`, and `Config` gives `Config`. When two types have the same name, the package name is added in front (`GormDB`). If that name is still taken, a number is added after it. A parameter of an unnamed type, such as `string` or `[]string`, gets a field named after the parameter. Parameters of the same named type share one field and receive the same value. For types with a basic underlying type, such as `time.Duration`, this is usually a mistake, and DOV305 warns about it.

If several constructors can satisfy a dependency, mark the one to use with `//dovela:primary` (DOV301). Dependency cycles are reported as DOV302. Parameters of type `context.Context`, `error`, func or chan are rejected (DOV304), because constructors run only once, at startup. If a constructor returns an error, `New` returns that error. The error is prefixed with the generated package and the constructor, as in `dovelagen: store.NewBookStore: …`.

## Handlers

A handler is a method of a type in the inbound layer. It has a doc comment and a route.

```go
// GetBook returns one book.
//
//dovela:route GET /api/v1/books/{id}
//dovela:security none
func (h *BookHandler) GetBook(ctx context.Context, in GetBookInput) (Book, error)
```

These are the allowed signatures (DOV101):

```go
func (h *H) M(ctx context.Context) error
func (h *H) M(ctx context.Context) (Out, error)
func (h *H) M(ctx context.Context, in In) error
func (h *H) M(ctx context.Context, in In) (Out, error)
func (h *H) M(ctx context.Context, in In) (dovela.Response[Out], error)
func (h *H) M(ctx context.Context, in In) (dovela.File, error)                  // a file, see Files
func (h *H) M(ctx context.Context, in In) (dovela.Response[dovela.File], error) // a file with its status and headers
func (h *H) M(ctx context.Context, in In) (live.Events[Out], error)             // an event stream, see REALTIME.md
func (h *H) M(ctx context.Context, in In) (live.Socket[Msg, Out], error)        // a WebSocket, see REALTIME.md
```

The input is a named struct type, passed by value. The handler type, the input type and the message type of a WebSocket must be exported. This allows the generated package to refer to them.

- The **method** is `GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD` or `OPTIONS`. Letter case does not matter.
- The **path** uses `net/http` patterns. These include `{id}`, `{path...}` (only as the last segment) and `{$}` (only at the end). A wildcard must be a whole segment, and its name must be a Go identifier. Spaces, `?` and `#` are not allowed.
- The **first sentence** of the doc comment becomes the summary, without the method name at the start. For example, `GetBook returns one book.` gives `Returns one book.` The rest of the comment becomes the description. Blank lines separate paragraphs.
- The **default status** is 204 when the handler has no output, 201 for `POST` methods named `Create…`, and 200 in all other cases. An event stream always responds with 200, and a WebSocket with 101. You can change the default with `//dovela:status 202`. With 204 or 205, the output is not sent. To set the status or the headers for each request, return a `dovela.Response[Out]`. For example, you can use it to send a `Location` header. A zero `Status` keeps the default. Each header that the handler sets replaces the header that the framework would send, such as `Cache-Control`. There are two exceptions. The values of `Vary` are added to the framework's own values, so the values that it needs are kept. `Content-Type` and `Content-Length` always describe the JSON body, so the values that the handler sets are replaced (DOV115). To send the JSON under a media type of your own, declare it with `//dovela:produces`, as in `//dovela:produces application/vnd.acme.book+json`. The type has the form `application/<subtype>+json`, in lower case and without parameters, and the success responses with a body then carry it instead of `application/json; charset=utf-8`. Errors keep `application/problem+json`. To send another media type, return a [file](#files). Statuses 204, 205 and 304 are sent without a body. A 3xx whose `Body` is the zero value is also sent without a body. Such a response is sent without the `Content-Length` that the handler sets, because no body follows it. A `304` keeps it, because there it may describe the representation. A `Status` under 200 or over 999 is not a final HTTP status: the client gets `500 internal_error`, and the log says why. Document what such a handler sets with two directives. `//dovela:response` declares another status, such as `304`. `//dovela:header` declares a response header, such as `ETag`. Both appear in the documentation and in OpenAPI. The declared headers are also exposed to browsers that make cross-origin requests.
- **IDs and tags.** The endpoint ID has the form `<resource>.<action>`. The resource comes from the type name without `Handler`, in plural snake case. The action comes from the method name without the resource. For example, `BookHandler.CreateBook` becomes `books.create`, and `BookHandler.ListBooks` becomes `books.list`. The ID is stable and appears in OpenAPI, traces and logs. To change it, use `//dovela:id books.add`. The tag is the group of the endpoint in the documentation. By default, it is the plural resource (`Books`). To change it, use `//dovela:tag Name`.
- An exported method of a handler type whose first parameter is a `context.Context` must have a route. Otherwise, the error DOV102 is reported. If the method is not an endpoint, mark it with `//dovela:ignore`.

### Directives

A directive is a comment line that starts with `//dovela:`, with no space after `//`. The directives of a handler or a constructor go in its doc comment.

| Directive | Effect |
|---|---|
| `//dovela:route METHOD /path` | Declares the endpoint. |
| `//dovela:security apikey\|bearer\|apikey bearer\|none` | Overrides `security.default`. `apikey bearer` accepts either an API key or a bearer token. |
| `//dovela:scope orders:write` | Lists the scopes that the request needs. A bearer token, or a named API key that has scopes, must grant all of them. Otherwise, the response is `403 insufficient_scope`. Repeat the directive, or list several scopes separated by spaces. A scope is printable ASCII without spaces, quotes or backslashes, with at most 128 characters. Requires `apikey`, `bearer` or `apikey bearer` security. |
| `//dovela:anyscope orders:read orders:admin` | Lists from 2 to 16 scopes of which the request needs at least one, in addition to every scope of `//dovela:scope`. It is written once for a handler. See [Scopes and roles](AUTHENTICATION.md#scopes-and-roles). |
| `//dovela:status 202` | Sets the default success status (2xx). |
| `//dovela:response 304 Description` | Declares another status that the handler returns. It is a 2xx or 3xx status, different from the default one. Statuses 2xx other than 204 and 205 carry the output. Statuses 204, 205 and 304 never have a body. Other 3xx statuses have a body only when the handler sets one. Repeat the directive for each status. Requires a handler that returns `dovela.Response[T]`. |
| `//dovela:header ETag Description` | Declares a header of the success responses. Repeat the directive for each header. Requires a handler that returns `dovela.Response[T]`. |
| `//dovela:file text/csv application/pdf` | Declares the media types of the file that the handler answers with. Required for `dovela.File`. See [Files](#files). |
| `//dovela:accepts text/csv application/pdf` | Declares the media types of the file that the handler takes as its body. Required for `dovela.Upload`. See [Uploads](#uploads). |
| `//dovela:id resource.action` | Overrides the endpoint ID. The ID has at least two words separated by dots. Each word starts with a lower-case letter and contains only lower-case letters, digits and `_`. |
| `//dovela:tag Name` | Overrides the group in the documentation. The name starts with a letter, followed by up to 40 letters, digits, spaces, `_` or `-`. |
| `//dovela:deprecated` | Marks the endpoint as deprecated in the documentation and in OpenAPI. |
| `//dovela:deprecation 2026-06-01` | Marks the endpoint as deprecated since that date, and sends the date in the `Deprecation` header of its responses. See [Deprecating an endpoint](#deprecating-an-endpoint). |
| `//dovela:sunset 2027-01-01` | Sends the date after which the endpoint may stop working in the `Sunset` header of its responses. |
| `//dovela:produces application/vnd.acme.book+json` | Sets the media type of the JSON responses of the endpoint, in place of `application/json`. |
| `//dovela:nosimulate` | Prevents any simulation of this endpoint. Use it when the endpoint has side effects outside the database, such as e-mails, payments or webhooks. |
| `//dovela:noidempotency [reason]` | Used on a `POST` or `PATCH` handler. The `Idempotency-Key` header is ignored, and every request runs. Use it when a replay would be wrong, such as a response that sets a cookie. See [IDEMPOTENCY.md](IDEMPOTENCY.md#endpoints-without-idempotency-keys). |
| `//dovela:timeout 2m [read=1m] [write=3m]` | Sets the time limit of this endpoint, in place of `HTTP_REQUEST_TIMEOUT`. `read=` and `write=` set the time to read the body and to write the response. See [Limits of one endpoint](RESILIENCE.md#timeout). |
| `//dovela:maxbody 10MiB` | Sets the largest request body of this endpoint, in place of `HTTP_MAX_BODY_BYTES`. The size is in bytes, or in `KiB`, `MiB` or `GiB`. See [Limits of one endpoint](RESILIENCE.md#body-size). |
| `//dovela:ratelimit 5/m` | Limits the requests to this endpoint, by client address or by caller, in addition to the limits of the server. Options: `burst=` and `by=ip` or `by=caller`. Can appear once for each `by`. See [Limits of one endpoint](RESILIENCE.md#rate-limit). |
| `//dovela:ignore` | Indicates that the method is not an endpoint. |
| `//dovela:primary` | Used on a constructor. Selects this constructor when several constructors fit. |
| `//dovela:step Text` | Used on a statement in a use case. Adds a labeled step to the flow diagram. Without this directive, the label is the first sentence of a plain comment directly above the statement. |
| `//dovela:shared` | Used on a handler. Declares that every authenticated caller may access every resource that the handler addresses. Silences DOV700. |
| `//dovela:csrfsafe [reason]` | Used on a handler. Declares that a request from a page of another site is acceptable on this endpoint, or that the application refuses it by other means. It changes neither CORS nor the handling of the request. Silences DOV705. |
| `//dovela:trustedsql reason` | Used on a statement, a function or a package-level variable. Declares that the SQL text is built only from trusted parts, such as a column from an allowlist. Silences DOV701. |
| `//dovela:public` | Used on a struct field. Declares that the client is meant to receive this value, even though it looks like a secret. Silences DOV702. Used on a statement or a function, with an optional reason. Declares that the error text in it is written for the client. Silences DOV706. |
| `//dovela:logsafe reason` | Used on a statement, a function or a struct field. Declares that the logged value is not a secret. On a field, declares that the field is not a secret when a value of its struct is logged. Silences DOV703. |
| `//dovela:returns code...` | Used on a statement or a function. Lists the errors that a call the analyzer cannot follow returns. The endpoints that reach the statement document them. Silences DOV403. |
| `//dovela:unreached reason` | Used on an error variable. Declares that no endpoint returns this error, on purpose. Silences DOV404. |
| `//dovela:schema string format=decimal` | Used on a type declaration. Declares the JSON type that a type with `MarshalJSON` or `MarshalText` writes. See [Types that encode themselves](#types-that-encode-themselves). |
| `//dovela:enum [value...]` | Used on a type declaration. Lists the values of the type in the documentation. Without values, the values are its exported constants. See [Enumerations](#enumerations). |
| `//dovela:noenum` | Used on a type declaration. Declares that the constants of the type are not a closed list of values. |

Unknown directives in the doc comment of a function are errors (DOV100). This way, a typo is detected at build time. On a statement, a field or a type, unknown directives are warnings. Release v1.1.0 added `//dovela:file`, `//dovela:noidempotency`, `//dovela:returns` and `//dovela:unreached`. Release v1.2.0 added `//dovela:accepts`. Release v1.3.0 added `//dovela:timeout`, `//dovela:maxbody`, `//dovela:ratelimit`, `//dovela:anyscope`, `//dovela:csrfsafe`, `//dovela:deprecation`, `//dovela:sunset`, `//dovela:produces`, `//dovela:schema`, `//dovela:enum` and `//dovela:noenum`. An older release reports them as unknown directives, which is an error in the doc comment of a function. On a type, an older release only warns and ignores `//dovela:schema`, `//dovela:enum` and `//dovela:noenum`.

### Input

The input is a struct. Each exported field has exactly one binding tag (DOV106).

```go
// ListBooksInput is the input of ListBooks.
type ListBooksInput struct {
	// Page is the 1-based page number.
	Page int `query:"page" default:"1" validate:"min=1"`
	// Size is the page size.
	Size int `query:"size" default:"20" validate:"min=1,max=100"`
	// Author filters by exact author name.
	Author string `query:"author" validate:"max=120"`
	// RequestedBy is the caller, for auditing.
	RequestedBy string `header:"X-Caller"`
}

// SellBookInput is the input of SellBook.
type SellBookInput struct {
	ID   int64       `path:"id" validate:"min=1"`
	Body SaleRequest `body:""`
}
```

| Tag | Source | Types |
|---|---|---|
| `path:"name"` | path segment `{name}` | strings, booleans, numbers, `time.Time`, types with `UnmarshalText` |
| `query:"name"` | query parameter | the same types, plus pointers (optional values) and slices (`?tag=a&tag=b`) |
| `header:"Name"` | request header | the same types as query; a slice reads a list header (`X-Tags: a, b`) |
| `cookie:"name"` | one cookie of the request | the same types as query, except slices |
| `body:""` | JSON body (one per input) | any type that can be decoded from JSON, or `dovela.Upload` for a file (see [Uploads](#uploads)) |

Numbers are the Go integer and floating-point types. `time.Time` values use the RFC 3339 format. Named types based on these types also work. Query and path names are identifiers made of letters, digits and `_`. Query names may also contain `-`. After the first character, they may also contain `.`, `[` and `]`, as in `filter[name]`, `ids[]` and `page.size`. Such a name is one parameter, matched exactly as it is written, and not a structure. Over gRPC, a parameter is a field named in snake_case (`filter[name]` becomes `filter_name`), and two parameters of an operation that become the same field stop the gRPC server at startup ([TRANSPORTS.md](TRANSPORTS.md#the-contract)). Header names are matched without regard to case. Each parameter is bound to one field. An embedded struct without a binding tag adds its fields to the input. Unexported fields without a tag are ignored. Cookie names are tokens (letters, digits and ``!#$%&'*+-.^_`|~``) and are case-sensitive. A cookie sent more than once with different values is rejected with the rule `duplicate`. A cookie with an empty value counts as missing. The docs console sends only the cookies that the reader types in the cookie fields of the endpoint ([SECURITY.md](SECURITY.md#docs-ui-_dovela)), and transports never carry them ([TRANSPORTS.md](TRANSPORTS.md)). Read cookies with this tag, not with `header:"Cookie"` (DOV116).

Other tags are available:

- `default:"v"` sets a value for a missing query parameter, header or cookie. An empty header counts as missing. The value must parse as the field type. Pointer fields and path fields cannot have a default value.
- `example:"v"` provides an example for the documentation and the try-it console.
- `doc:"…"` sets the documentation of the field. A comment on the field also works.
- `validate:"…"` adds validation rules. A list takes rules for itself and, after `each`, for its elements, as in `validate:"max=20,unique,each,uuid"`. See [VALIDATION.md](VALIDATION.md).

Each `{param}` in the path needs exactly one `path` field, and each `path` field needs a `{param}` in the path (DOV105). Path parameters are always required. `GET`, `HEAD` and `DELETE` endpoints cannot have a body (DOV109).

The JSON body must be sent with the media type `application/json` or another `+json` type. Any other type, or a missing `Content-Type`, receives `400 unsupported_media_type`. An empty body receives `400 body_required`. The same applies to `null` when the body is a pointer. A body larger than the size limit receives `413 body_too_large`. A body that does not arrive within `HTTP_READ_TIMEOUT` receives `400 body_timeout`. Unknown fields, duplicate names, invalid UTF-8, trailing data and malformed JSON are rejected with `400 invalid_json`. The response names the field when there is one. Names that differ only in case, such as `{"role":"user","Role":"admin"}`, count as duplicates. The reason is that `encoding/json` matches fields without regard to case. The option `dovela.WithJSONCaseSensitiveNames()` allows these names. Parameters that cannot be parsed and all validation problems are reported together, in a single `400 invalid_input` response.

#### Options

A `path`, `query` or `cookie` tag may carry options after the name, separated by commas.

| Option | Where | Effect |
|---|---|---|
| `comma` | `query`, on a slice | The elements may arrive in one value, separated by commas (`?ids=1,2,3`). |
| `date` | `path`, `query` and `cookie`, on a `time.Time` | The value is a date without a time (`2024-02-29`). |

```go
// ListVisitsInput is the input of ListVisits.
type ListVisitsInput struct {
	// IDs are the visits to return.
	IDs []int64 `query:"ids,comma" validate:"max=100"`
	// Day is the day of the visits.
	Day time.Time `query:"day,date"`
	// Tags are the labels that the client accepts.
	Tags []string `header:"X-Tags" validate:"max=10"`
	// From is the address of the visitor.
	From *netip.Addr `query:"from"`
}
```

- **`comma`.** `?ids=1,2&ids=3` and `?ids=1,,2, 3` are both the list 1, 2, 3. The parameter may still be repeated. Spaces and tabs around an element are removed, and empty elements are dropped. An element cannot contain a comma. Without the option, a query slice takes one element from each repeated parameter and does not split its values, as before.
- **`date`.** The value is a full date of RFC 3339: four digits for the year, two for the month and two for the day. The field holds midnight UTC of that day. A date with a time is refused, and so is a day that does not exist, such as `2024-02-30`. The `default` and the `example` of the field use the same form. In the OpenAPI document, the parameter has the format `date`. A slice of `time.Time` may combine both options (`query:"days,comma,date"`).
- **Header lists.** A slice in a `header` tag reads the header as an HTTP list (RFC 9110). `X-Tags: a, b` and two `X-Tags` lines are the same list. A comma inside a double-quoted string does not separate elements, and a quoted element keeps its quotes.
- **Header tags take no options.** The whole tag is the name of the header. `header:"X-Day,date"` therefore names a header that no HTTP request can carry, and the analyzer reports it with a warning (DOV106). For a date in a header, use a type that reads it:

```go
// Day is a day, written as 2006-01-02.
type Day struct{ time.Time }

// UnmarshalText reads a day.
func (d *Day) UnmarshalText(text []byte) error {
	t, err := time.Parse(time.DateOnly, string(text))
	d.Time = t
	return err
}

// ReportInput is the input of Report.
type ReportInput struct {
	// Since is the first day of the report.
	Since Day `header:"X-Since"`
}
```

A `comma` list, a header list and a slice of types with `UnmarshalText` must say how long they may be, with `validate:"max=n"` or `len=n` (DOV106). The client chooses how many elements it sends. The generated code counts them before it converts any of them. A list over its bound is reported with the rule `max` or `len`, and none of its elements is read. The `default` of a `comma` list or of a header list is written as a client sends it (`default:"1, 2"`), and its number of elements must pass the `min`, `max` and `len` of the list. A repeated query slice of the basic types needs no rule, as before, so nothing limits its length. It is recommended to declare `max` on every list.

A `comma` list and a header list do not take a slice of bytes, nor a slice of a type based on a number or a boolean that encodes itself (`MarshalText`, `MarshalJSON`), such as `slog.Level` (DOV106). The documents describe these types as strings, not as the list that the endpoint would read. Use a slice of a basic type, or of a type with `UnmarshalText`.

#### Types with `UnmarshalText`

A parameter may have a named type whose pointer has the method `UnmarshalText([]byte) error`, such as `netip.Addr`, a UUID or a decimal. The method receives the value as the client sent it, with its spaces. This applies to types that are not based on a basic type. A named type based on a string, a boolean or a number is read as that basic type even when it has the method, and `time.Time` keeps the RFC 3339 format, as before.

- A value longer than 1024 bytes is refused before the method runs.
- A value that the method refuses is reported with the rule `type`. The error of the method is neither sent to the client nor logged, because it may quote the value. If the method panics, the value is refused in the same way, and the first panic of each type is logged at `ERROR` with the name of the type.
- `required` is the only rule that applies to the value: it must be present, and it must not be the zero value of the type. A slice of these types takes the rules of a list (`required`, `min`, `max`, `len`).
- `default` is not available, because the analyzer cannot run the method. Use a pointer and set the value in the handler.
- In the OpenAPI document, the parameter is a `string`, and with a pointer it also allows `null`, as with the other types. Its format is `uuid` for the `UUID` of `github.com/google/uuid` and of `github.com/gofrs/uuid`, `date` for the `Date` of `cloud.google.com/go/civil`, `decimal` for the `Decimal` of `github.com/shopspring/decimal`, and `date-time` for a type that embeds `time.Time` and reads text as it does.

Inside a JSON body, these types are decoded by `encoding/json` and keep the schema they had.

Release v1.3.0 added the options and these types. An older release reports them with DOV106.

### Output

The output can be any type that can be encoded as JSON (DOV111). The following types are not allowed: channels, functions, complex numbers, `uintptr`, unsafe pointers, and maps whose keys are not strings, integers or types that marshal to text. Field comments and `example` tags become the response schema in the documentation and in OpenAPI. To answer with a file instead of JSON, see [Files](#files). An output that is a reader, such as `io.Reader` or `*os.File`, is reported by DOV114, because JSON writes it as `{}`.

Generic types work as outputs and as bodies. The schema takes its name from the type and its type arguments. For example, `Item[Book]` becomes `ItemOfBook`. Generic type aliases also work, as in `type Page[T any] = page.Result[T]`. The alias must declare the type parameters. Without them, as in `type Page = page.Result`, the code does not compile (DOV002). The schema keeps the name of the type that the alias stands for (`ResultOfBook`), not the name of the alias. `page.Result` has no JSON tags, so its fields appear as `Items`, `Total` and `Page`. For other names, declare a generic type of your own (see [Many similar endpoints](#many-similar-endpoints)).

#### Types that encode themselves

A type with a `MarshalJSON` or `MarshalText` method writes its own JSON, so its Go definition does not say what a client receives. Without more information, the documentation describes a struct of this kind that has no JSON fields as any JSON value, or as a string when it has `MarshalText` only. It describes any other type of this kind as a string. `//dovela:schema` in the doc comment of the type declares what the type writes:

```go
// Money is an amount with two decimals, sent as text: "12.50".
//
//dovela:schema string format=decimal
type Money struct{ cents int64 }

// MarshalJSON writes the amount as a string.
func (m Money) MarshalJSON() ([]byte, error) {
	return []byte(strconv.Quote(strconv.FormatInt(m.cents/100, 10) + "." + fmt.Sprintf("%02d", m.cents%100))), nil
}
```

The form is `//dovela:schema TYPE [format=NAME] [nullable]`. The type is `string`, `integer`, `number`, `boolean`, `object`, `array` or `any`. `format=` goes with `string`, `integer` and `number`, and `nullable` adds `null` to the type. These rules apply:

- The directive changes the documentation only. Encoding, decoding and validation follow the Go type. gRPC is the exception, as described below.
- `object` declares an object whose members are not described: it can have any names, with values of any type. `array` declares a list of values of any type, and `any` a value of any type.
- Declare the marshal method on the value, as in the example. When only the pointer has it, as in `func (m *Money) MarshalJSON`, `encoding/json` does not call it for a value that it cannot address. Examples are a field of a response that the handler returns by value, and a value of a map. There it writes the Go definition, not what the directive declares. DOV142 warns about such a type, and the directive still applies.
- The directive describes JSON. A path, query, header or cookie parameter is not JSON: the server reads it as its underlying Go type. A parameter of a type with the directive is therefore documented with that underlying type, and its `example`, `default` and `validate` tags are read in the same way. For example, a `query:"min"` parameter of `type Cents int64` is an integer, also when `Cents` is declared as a string.
- A struct stays a component with the name that it had, and any other type stays inline in the schemas that use it.
- On a field of such a type, the `example` and `default` tags are read as the declared type. A `validate` rule appears in the schema only when it is a rule of the declared type: `min=1` on a field whose type is declared as a string adds nothing, because it bounds the Go value. The rule is still enforced.
- The type of another module cannot carry the directive. Declare a type of your own that embeds it or converts to it, with its own marshal method, and put the directive on that type.
- With [grpcdovela](TRANSPORTS.md), the type of the field in the generated `.proto` follows the declared type. Adding the directive to a type therefore changes the gRPC contract of the operations that use it. An `object` becomes `map<string, google.protobuf.Value>`, and an `array` or `any` becomes `google.protobuf.Value`, so the whole value is carried in both directions. See [the contract](TRANSPORTS.md#the-contract).
- A directive that cannot be used is reported as a warning (DOV142) and ignored.

#### Enumerations

A named type whose underlying type is a string or an integer gets a list of values in the documentation (`enum` in OpenAPI) when its package declares exported constants of that type. The values are sorted as text. A single integer constant is not a list: it is usually a limit, such as `const MaxPrice Cents = 1000000`. A type that encodes itself gets no list, because its constants are not what JSON carries. Two directives in the doc comment of the type change this rule:

```go
// Status is the state of an order. JSON carries its name.
//
//dovela:enum pending paid shipped
type Status int

// MarshalText writes the name of the state.
func (s Status) MarshalText() ([]byte, error) {
	return []byte([...]string{"pending", "paid", "shipped"}[s]), nil
}

// Priority is a number from 1 to 5. Its constants name two of the values.
//
//dovela:noenum
type Priority int
```

- `//dovela:enum` with values lists exactly those values, in that order. Write them as they appear in JSON. Use it for a type that encodes itself, such as a number that `MarshalText` writes as a word. It needs a type that is a string or a number in JSON. In the example, `Status` is a string in JSON because it has `MarshalText`. Without that method it is an integer, and the directive is refused because `pending` is not an integer.
- `//dovela:enum` without values lists the exported constants, also when there is only one integer constant. It also lists the constants of a type whose underlying type is a floating-point number, which gets no list otherwise.
- The values describe JSON. A path, query, header or cookie parameter of a type that encodes itself does not get the values of `//dovela:enum`, because the server reads the parameter as its underlying Go type and not with the methods of the type.
- `//dovela:noenum` removes the list, for a type whose constants are only some of its values.

A `validate:"oneof=..."` rule on a field still replaces the list for that field. The directives change the documentation only. A directive that cannot be used is reported as a warning (DOV142) and ignored.

#### Required and nullable fields of responses

By default, a property of a schema is required only when its field has `validate:"required"`, and only a pointer is documented as nullable. This describes request bodies well. It says less than it could about responses: `encoding/json` always writes a field without `omitempty`, and it writes a nil list or map as `null`. Two settings of `dovela.json` make the schemas of responses exact:

```json
"schemas": { "responseRequired": true, "responseNullable": true }
```

Both apply to the struct types that the service only sends. A type that is also read from a request body or from the messages of a WebSocket keeps its schema, and DOV141 names it. So does a type that encodes itself. To document a response exactly, declare one type for the request and one for the response.

With `schemas.responseRequired`:

- A property is required when the `json` tag of its field has neither `omitempty` nor `omitzero`.
- The fields of a struct embedded by value follow the same rule. The fields of a struct embedded by pointer are never required, because a nil pointer leaves them all out.

With `schemas.responseNullable`:

- A field that is a pointer, a list or a map can be `null` when its tag has neither `omitempty` nor `omitzero`. With one of them it cannot: a nil value is left out, so a value that is present is not `null`.
- The elements of a list and the values of a map that are pointers, lists or maps can be `null`.
- An output that is a list or a map can be `null`: the handler may return nil.
- A pointer to a type that encodes itself stays nullable in both cases, because the type may write `null`.

In those types, each setting decides its own side alone, whatever `validate:"required"` says, because nothing validates what a service sends. With `schemas.responseRequired`, a field with `validate:"required"` and `omitempty` is not required: the service leaves it out when it is empty. With `schemas.responseNullable`, a list with `validate:"required"` and without `omitempty` can be `null`. While a setting is off, `validate:"required"` keeps its effect on that side: the property is required, or it is not nullable. The two settings change the manifest, the documentation and OpenAPI. They never change what the service sends. To send `[]` instead of `null`, return an empty list that is not nil.

### Files

A handler can answer with a file instead of JSON, such as a CSV export, a PDF or a spreadsheet. It returns a `dovela.File`, which holds the name, the media type and the bytes of the file. The handler builds the file in memory. The directive `//dovela:file` lists the media types that the handler sends (DOV113).

```go
// ExportBooks returns the catalog as a CSV file.
//
//dovela:route GET /api/v1/books/export
//dovela:file text/csv
func (h *BookHandler) ExportBooks(ctx context.Context, in ExportBooksInput) (dovela.File, error) {
	books, err := h.catalog.Books(ctx, in.Author)
	if err != nil {
		return dovela.File{}, err
	}
	var buf bytes.Buffer
	buf.WriteString("\ufeff") // a byte order mark, so that spreadsheets read the accents
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"id", "title", "author"})
	for _, b := range books {
		_ = w.Write([]string{strconv.FormatInt(b.ID, 10), cell(b.Title), cell(b.Author)})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return dovela.File{}, err
	}
	return dovela.File{Name: "books.csv", ContentType: "text/csv; charset=utf-8", Data: buf.Bytes()}, nil
}

// cell keeps a spreadsheet from reading text as a formula.
func cell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
```

A CSV file that holds text from users should not let a spreadsheet read that text as a formula. The `cell` function above puts a quote before every value that starts with `=`, `+`, `-`, `@`, a tab or a carriage return, as the bookstore example does.

To choose the status or to add headers, return a `dovela.Response[dovela.File]`. The next handler sends a large invoice from object storage with a `303` redirect. The `ETag` lets the client ask again with `If-None-Match` and get `304 Not Modified` (see [Conditional requests](#conditional-requests-etag)). `Cache-Control: private, no-cache` lets the browser keep the file, but makes it ask again before it uses the file.

```go
// GetInvoicePDF returns the PDF of an invoice.
//
//dovela:route GET /api/v1/invoices/{id}/pdf
//dovela:file application/pdf
//dovela:response 303 The invoice is in object storage: follow Location.
//dovela:header ETag Version of the invoice.
//dovela:header Location Where to download a large invoice.
func (h *InvoiceHandler) GetInvoicePDF(ctx context.Context, in GetInvoiceInput) (dovela.Response[dovela.File], error) {
	inv, err := h.invoices.Invoice(ctx, in.ID)
	if err != nil {
		return dovela.Response[dovela.File]{}, err
	}
	if inv.Large {
		url, err := h.storage.SignedURL(ctx, inv.FileKey, 5*time.Minute)
		if err != nil {
			return dovela.Response[dovela.File]{}, err
		}
		return dovela.Response[dovela.File]{Status: http.StatusSeeOther, Header: http.Header{"Location": {url}}}, nil
	}
	return dovela.Response[dovela.File]{
		Header: http.Header{"Etag": {etag.Version(inv.Version)}, "Cache-Control": {"private, no-cache"}},
		Body:   dovela.File{Name: "invoice-" + strconv.FormatInt(inv.ID, 10) + ".pdf", ContentType: "application/pdf", Data: inv.PDF},
	}, nil
}
```

- **Headers.** `Content-Type` is `File.ContentType`. Its media type must be one that `//dovela:file` declares, and parameters such as a charset may follow it. `Content-Length` is the size of `Data`. `Content-Disposition` is built from `File.Name`. As for every response, `X-Content-Type-Options: nosniff` stops the browser from guessing another type, and `Cache-Control: no-store` is sent unless the handler sets another value. Dovela writes `Content-Type`, `Content-Length` and `Content-Disposition` itself. A handler that sets one of them through `dovela.Response`, or that returns a type it did not declare, gets `500 internal_error`, and the log says why.
- **Name.** Dovela keeps only the part of the name after the last `/` or `\`. Control and format characters, and the characters `<>:"|?*`, become `_`. They are never dropped, so `report.pdf\x00.html` does not become `report.pdf.html`. Spaces and dots at the ends are removed, and a name longer than 255 bytes is cut, keeping its extension. A name with characters outside ASCII is sent twice: as an ASCII name with `_` in their place, and as `filename*` in UTF-8 (RFC 8187). An empty name sends no name, and the browser chooses one. Dovela does not check that the extension of the name matches the media type.
- **Shown or saved.** A file is an attachment, which the browser saves. With `Inline: true`, the browser shows it instead, but only for PDF, plain text, CSV, and PNG, JPEG, GIF, WebP and AVIF images. The browser still decides: Chrome and Firefox save a CSV file even when it is inline. Do not set `Inline` for a PDF that a user uploaded: the browser would show it under the address of the API.
- **Active types.** Every other type, such as HTML, SVG, XML or JavaScript, is always an attachment, even with `Inline`. It also gets `Content-Security-Policy: default-src 'none'; frame-ancestors 'none'; base-uri 'none'; sandbox` and `X-Frame-Options: DENY`. A browser that shows such a file anyway runs no script in it. A handler that sets either header on such a file gets `500 internal_error`. The handler of a PDF, text, CSV or image may set both headers, to show the file in a frame of its own front end. Keep the rest of the policy of the API and change only `frame-ancestors`: send `Content-Security-Policy: default-src 'none'; frame-ancestors 'self'; base-uri 'none'` with `X-Frame-Options: SAMEORIGIN`. For an inline PDF, keep `object-src 'self'` too: `default-src 'none'; object-src 'self'; frame-ancestors 'self'; base-uri 'none'`. Dovela sends the policy that the handler sets as it is, so a policy without `default-src 'none'` loses that protection. An inline PDF without its own policy gets `default-src 'none'; object-src 'self'; frame-ancestors 'none'; base-uri 'none'`, because some browsers show a PDF as an object of the page.
- **Size and time.** `HTTP_MAX_FILE_BYTES` (16 MiB by default) is the largest file that a handler can answer with. A larger file is not sent: the client gets `500 internal_error`, and the log names the file and its size. The handler builds the file within `HTTP_REQUEST_TIMEOUT`. When the memory guard bounds request bodies (`HTTP_BODY_MEMORY`), the size of the file is taken from that budget while the file is written. The room that the body of the same request holds counts toward the file, so a `POST` that answers with a file needs room only for the larger of the two. When the budget is full, the client gets `503 overloaded` with `Retry-After`. A client that disconnects while its file waits for room is logged with `499`, and a request whose `HTTP_REQUEST_TIMEOUT` passes while it waits gets `503 timeout`. Neither counts as a refusal for memory. The whole response must be written within `HTTP_WRITE_TIMEOUT` (35 seconds), which also counts the time of the handler. At 1 MB per second, 16 MiB take about 17 seconds. These times are the defaults of every endpoint, and `//dovela:timeout` gives one endpoint more time to build and to send its file ([Limits of one endpoint](RESILIENCE.md#timeout)). For larger files or slow clients, keep the file in object storage and answer with a `303` redirect, as above.
- **Requests.** A `HEAD` request gets the headers without the bytes. `Range` is ignored: the client always gets the whole file with `200`. `Accept` is ignored, as for JSON. To let the client choose a format, use an input field, such as ``Format string `query:"format" validate:"oneof=csv xlsx"` ``. When `Data` is already compressed, the handler may set `Content-Encoding`. `Content-Length` is then the size of the compressed bytes.
- **Documentation.** OpenAPI and the docs describe the success response by media type, as binary content, with its `Content-Disposition` header. The docs console and the simulations show the name, the type and the size of a file, not its bytes, whatever the status of the response. Errors are problem documents, and the console shows them as usual.
- **Transports.** gRPC carries files when `GRPC_FILES` is set (see [Files and uploads](TRANSPORTS.md#files-and-uploads)). A `Content-Encoding` that the handler sets reaches a gRPC client in the field `content_encoding` of the first message. Messaging does not carry them. See [TRANSPORTS.md](TRANSPORTS.md#the-core-operations-invoke-and-transport).

Dovela takes any media type: it sends the bytes, and the application builds them. Any library works for PDF, spreadsheets or barcodes. These are the usual types:

| Format | `ContentType` | Inline allowed |
|---|---|---|
| CSV | `text/csv; charset=utf-8` (a UTF-8 byte order mark helps spreadsheets) | yes |
| Plain text | `text/plain; charset=utf-8` | yes |
| PDF | `application/pdf` | yes |
| Excel (XLSX) | `application/vnd.openxmlformats-officedocument.spreadsheetml.sheet` | no |
| Word (DOCX) | `application/vnd.openxmlformats-officedocument.wordprocessingml.document` | no |
| OpenDocument spreadsheet | `application/vnd.oasis.opendocument.spreadsheet` | no |
| ZIP (a batch of files) | `application/zip` | no |
| PNG, JPEG, WebP | `image/png`, `image/jpeg`, `image/webp` | yes |
| JSON as a download | `application/json` | no |
| Label printer languages (ZPL) | the type that the printer software expects, such as `application/octet-stream` | no |
| HTML, SVG, XML, JavaScript | `text/html`, `image/svg+xml`, `application/xml`, `text/javascript` | never |

Avoid serving HTML or SVG for a browser to show, because they can run scripts. Avoid files of more than a few tens of megabytes in memory, and generators that need a browser inside the API process.

A browser that sends a bearer token cannot open the URL of the file directly. The front end fetches the file, reads the body as a `Blob` and takes the name from `Content-Disposition`. It reads `filename*` first, because the ASCII name has `_` in place of the other characters. It revokes the URL of the `Blob` later, because some browsers cancel a download whose URL is revoked at once. For a front end on another origin, Dovela exposes `Content-Disposition` through CORS when an endpoint answers with files.

```js
const res = await fetch("/api/v1/books/export", { headers: { Authorization: `Bearer ${token}` } });
if (!res.ok) throw new Error(`export failed: ${res.status}`);
const disposition = res.headers.get("Content-Disposition") ?? "";
const utf8 = /filename\*=UTF-8''([^;]+)/i.exec(disposition)?.[1];
const name = utf8 ? decodeURIComponent(utf8) : /filename="([^"]*)"/.exec(disposition)?.[1] ?? "export";
const link = Object.assign(document.createElement("a"), { href: URL.createObjectURL(await res.blob()), download: name });
link.click();
setTimeout(() => URL.revokeObjectURL(link.href), 60_000);
```

### Uploads

A handler can take a file as the body of the request, such as a CSV to import, a PDF or an image. Its input binds a field of type `dovela.Upload` with `body:""`. An upload holds the name, the media type and the bytes of the file. The directive `//dovela:accepts` lists the media types that the handler accepts (DOV117).

```go
// ImportBooksInput is the input of ImportBooks.
type ImportBooksInput struct {
	// File is the CSV file of the books.
	File dovela.Upload `body:""`
}

// ImportBooks adds the books of a CSV file to the catalog.
//
//dovela:route POST /api/v1/books/import
//dovela:accepts text/csv
func (h *BookHandler) ImportBooks(ctx context.Context, in ImportBooksInput) (ImportResult, error) {
	rows, err := csv.NewReader(bytes.NewReader(in.File.Data)).ReadAll()
	if err != nil {
		return ImportResult{}, ErrInvalidBookList
	}
	n, err := h.catalog.ImportBooks(ctx, rows)
	if err != nil {
		return ImportResult{}, err
	}
	return ImportResult{Imported: n}, nil
}
```

The client sends the bytes of the file as the body, with the media type of the file in `Content-Type`. The name of the file is optional. It goes in `Content-Disposition`.

```sh
curl -X POST https://api.example.com/api/v1/books/import \
  -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: text/csv' \
  -H 'Content-Disposition: attachment; filename="books.csv"' \
  --data-binary @books.csv
```

- **Type.** `Content-Type` must be one of the types that `//dovela:accepts` declares, sent once. The comparison ignores case, and parameters such as a charset may follow the type. `Upload.ContentType` holds the type with its parameters, in a normalized form. A missing, malformed or undeclared type gets `415 unsupported_upload_type` before the body is read. The response lists the accepted types in its `Accept` header and in the detail of the problem. A JSON body keeps `400 unsupported_media_type`.
- **Name.** `Upload.Name` is the `filename` parameter of `Content-Disposition`. A name in UTF-8 can be sent as `filename*` (RFC 8187). Dovela cleans the name as it cleans `File.Name`: it keeps only the part after the last `/` or `\`, and control characters and the characters `<>:"|?*` become `_`. It also removes leading and trailing spaces and dots, so a name such as `..` becomes empty. A name longer than 255 bytes is shortened, and an extension of up to 16 bytes is kept. The name is empty when the client sends none or when nothing is left. The name is only a label: never use it as a path, and never trust its extension.
- **Content.** Dovela checks the type that the client declares, not the bytes. Check the content before you trust it: parse the CSV, decode the image, or open the PDF with a library made for files from users. Do not serve an uploaded file back as it came, because it can hold HTML or a script. If the application must give the file back, answer with a `dovela.File` without `Inline`, or keep the file in object storage on another domain. See [Files](#files).
- **Size and time.** The file is read in memory, as a JSON body is. `HTTP_MAX_BODY_BYTES` (1 MiB by default) is the largest file, and a larger one gets `413 body_too_large`. This value is the default of every endpoint. `//dovela:maxbody` changes it for one endpoint, and `//dovela:timeout` with `read=` gives a large file more time to arrive ([Limits of one endpoint](RESILIENCE.md#limits-of-one-endpoint)). When the memory guard bounds request bodies (`HTTP_BODY_MEMORY`), the file takes room from that budget, and a request that finds no room in time gets `503 overloaded`. A file that does not arrive within `HTTP_READ_TIMEOUT` gets `400 body_timeout`. An empty body gets `400 body_required`. A body that ends before its `Content-Length` gets `400 invalid_input`, so the handler never gets part of a file.
- **Forms.** Dovela does not read forms (`multipart/form-data` or `application/x-www-form-urlencoded`), and `//dovela:accepts` cannot declare them. A page of another site can send a form without asking the browser first, with the cookies of the user. A raw body with its own type cannot be sent that way, except for `text/plain`. For this reason, DOV117 warns when an endpoint that reads a cookie accepts `text/plain`.
- **Idempotency.** With an `Idempotency-Key`, the fingerprint of an upload covers its type and its name, as well as its bytes. A request with a type that is not accepted, an empty body or a body that is too large or too slow is refused before the key is claimed, so the key stays free for a corrected retry. See [IDEMPOTENCY.md](IDEMPOTENCY.md).
- **Rules.** DOV117 reports an upload without `//dovela:accepts`, the directive without an upload, a `*dovela.Upload` field, `validate` rules on an upload, and media types that are not exact, such as `text/*` or `text/csv; charset=utf-8`. An upload next to another body field is a second body, which DOV106 reports. An upload on a `GET`, `HEAD` or `DELETE` endpoint is a body that is not allowed (DOV109). A `dovela.Upload` inside a JSON body, such as a struct field, is a warning of DOV117: it is decoded from JSON with its data in base64, and it gets no name or media type from the request. See [RULES.md](RULES.md#endpoints).
- **Documentation.** OpenAPI describes the request body by media type, as binary content, with the optional `Content-Disposition` header. The docs console has a file field and a list of the accepted types. It sends files of up to 700 KiB, and shows their name, type and size, never their bytes. The simulations do the same.
- **Transports.** gRPC carries uploads when `GRPC_FILES` is set (see [Files and uploads](TRANSPORTS.md#files-and-uploads)). Messaging does not carry them. See [TRANSPORTS.md](TRANSPORTS.md#the-core-operations-invoke-and-transport).

A front end sends the file object of an `<input type="file">` as the body of `fetch`. Set `Content-Type` to the type that the endpoint accepts: browsers guess the type from the extension, and Windows can report a CSV file as `application/vnd.ms-excel`. For a front end on another origin, Dovela allows the `Content-Disposition` request header through CORS when an endpoint takes uploads.

```js
const file = document.querySelector("#books").files[0];
const name = encodeURIComponent(file.name).replace(/['()*]/g, (c) => "%" + c.charCodeAt(0).toString(16).toUpperCase());
const res = await fetch("/api/v1/books/import", {
  method: "POST",
  headers: {
    Authorization: `Bearer ${token}`,
    "Content-Type": "text/csv",
    "Content-Disposition": `attachment; filename*=UTF-8''${name}`,
  },
  body: file,
});
if (!res.ok) throw new Error(`import failed: ${res.status}`);
```

### Documented responses

Each endpoint documents its success response and the errors of your code. It also documents the errors that the framework itself returns for that endpoint.

| Code | Status | When |
|---|---|---|
| `invalid_input` | 400 | The endpoint has parameters or a body, or it is a WebSocket that receives messages. |
| `invalid_json`, `body_required` | 400 | The endpoint has a body, or it is a WebSocket that receives messages. |
| `unsupported_media_type`, `body_timeout` | 400 | The endpoint has a body. |
| `unsupported_upload_type` | 415 | The endpoint takes an [upload](#uploads). |
| `body_too_large` | 413 | The endpoint has a body. |
| `invalid_api_key` | 401 | The endpoint accepts API keys. |
| `invalid_token` / `auth_unavailable` | 401 / 503 | The endpoint accepts bearer tokens. |
| `insufficient_scope` | 403 | The endpoint requires scopes. |
| `invalid_cursor` | 400 | The endpoint reads a pagination cursor (see [Cursor pagination](#cursor-pagination)). |
| `rate_limited`, `internal_error`, `timeout` | 429, 500, 503 | Always. |
| `database_unavailable`, `transaction_conflict` | 503 | With `database.outages` and `database.conflicts`, on endpoints that reach the database. |
| `dependency_unavailable` | 503 | With `resilience.breakers`, on endpoints that call an outbound port. |
| `overloaded` | 503 | With `resilience.overload`, and on every event stream, WebSocket and endpoint that answers with a file. |
| `too_many_streams` | 429 | Event streams and WebSockets. |
| `upgrade_required`, `cors_origin_not_allowed` | 426, 403 | WebSockets. |

With [client certificates](CONFIGURATION.md#client-certificates), every endpoint can also answer `403 client_certificate_required`, and a request that changes something can answer `403 cors_origin_not_allowed`. The docs and OpenAPI do not list them, because they depend on a setting of the deployment.

With idempotency keys and `HTTP_MAX_RESPONSE_BYTES` or `HTTP_RESPONSE_BUDGET`, a `POST` or `PATCH` endpoint can also answer `409 idempotency_response_unavailable` (see [Idempotency](IDEMPOTENCY.md#limits)). The docs and OpenAPI do not list it either.

An endpoint that answers with a [file](#files) documents the same errors. Its success response lists the media types that `//dovela:file` declares. An endpoint that takes an [upload](#uploads) documents `invalid_input`, `body_required`, `body_timeout`, `body_too_large` and `unsupported_upload_type`, but not `invalid_json` or `unsupported_media_type`.

With `schemas.errorExamples` in `dovela.json`, each error response in OpenAPI has one example for each of its codes. The example is the problem document that the service answers with: `type`, `title`, `status`, `detail` and `code`. It leaves out the members that change with each request. The examples are kept once, in `components.examples`, under the name `problem.<code>`.

#### Deprecating an endpoint

`//dovela:deprecated` marks an endpoint as deprecated in the documentation. Two more directives tell the clients at run time:

```go
// GetOrderV1 returns one order in the first format.
//
//dovela:route GET /api/v1/orders/{id}
//dovela:deprecation 2026-06-01
//dovela:sunset 2027-01-01
func (h *OrderHandler) GetOrderV1(ctx context.Context, in GetOrderInput) (OrderV1, error)
```

- `//dovela:deprecation DATE` marks the endpoint as deprecated, as `//dovela:deprecated` does, and sends `Deprecation: @1780272000` (RFC 9745): the date in Unix seconds.
- `//dovela:sunset DATE` sends `Sunset: Fri, 01 Jan 2027 00:00:00 GMT` (RFC 8594): the date after which the endpoint may stop working. It does not mark the endpoint as deprecated by itself.
- A date is a day, such as `2027-01-01`, which means midnight UTC, or an RFC 3339 time with its zone, such as `2027-01-01T09:00:00-03:00`. The sunset date cannot be before the deprecation date (DOV142).

Every response of the endpoint carries the headers: success responses, errors such as `401`, `400` and `429`, a `304`, the head of an event stream, the answer to a WebSocket handshake and idempotent replays. Responses that are sent before a request reaches the endpoint do not carry them: the server rate limits, CORS preflights, `404` and `405`. A handler that sets one of the two headers in `dovela.Response` replaces the value. With CORS, the two headers are exposed to browser clients. OpenAPI shows the dates as `x-dovela-deprecation` and `x-dovela-sunset`, and documents the headers on the success responses.

The dates are only announced. The endpoint keeps working after its sunset date until you remove it.

### Conditional requests (ETag)

The `etag` package implements optimistic concurrency for resources that have a numeric version, such as a row version or a counter.

```go
// GetBook returns a book. The ETag header carries its version.
//
//dovela:route GET /api/v1/books/{id}
//dovela:header ETag Version of the book: send it back in If-Match to change it.
func (h *BookHandler) GetBook(ctx context.Context, in GetBookInput) (dovela.Response[Book], error) {
	b, err := h.catalog.Book(ctx, in.ID)
	if err != nil {
		return dovela.Response[Book]{}, err
	}
	return dovela.Response[Book]{Header: http.Header{"Etag": {etag.Version(b.Version)}}, Body: toBook(b)}, nil
}

// UpdateBookInput is the input of UpdateBook.
type UpdateBookInput struct {
	ID      int64       `path:"id" validate:"min=1"`
	Body    BookRequest `body:""`
	IfMatch string      `header:"If-Match" validate:"max=1000"` // the ETag the client read
}

versions, conditional := etag.Versions[domain.Version](in.IfMatch)
```

- **Tags.** `etag.Version(v)` writes a strong tag of 16 hexadecimal digits in quotes, such as `"00000000000007d1"`. It accepts any type whose underlying type is `uint64`.
- **Reads.** The framework handles conditional requests for a `GET` endpoint that documents `//dovela:header ETag`. When `If-None-Match` names the ETag that the handler returns, the client receives `304 Not Modified` without a body. The `304` response is documented automatically. Endpoints that do not document an ETag are not affected.
- **Writes.** `etag.Versions` reads the `If-Match` header. An empty value or `*` sets no condition. A list of tags names the versions that the client accepts. Weak or malformed tags never match. When no tag is valid, the list is empty and the write must be refused. The outbound adapter applies the change only if the row still has one of those versions. It checks this in the same statement (`WHERE version = ?`). Otherwise, it returns a `fault.PreconditionFailed` error (412). To make the condition mandatory, return a `fault.PreconditionRequired` error (428) when `conditional` is false.
- **Compression.** With `HTTP_COMPRESSION`, a response with a strong tag, such as the tags of this package, is never compressed. The tag that the client reads is therefore the tag that `If-Match` accepts. See [Compression](CONFIGURATION.md#compression).

### Pagination

The `page` package describes pagination. It depends only on `fault`, so the domain and the use cases can use it. It supports two kinds of pagination.

| | Offset: `page.Request`, `page.Result[T]` | Cursor: `page.After`, `page.Window[T]` |
|---|---|---|
| The client asks for | a page number and a size | the items after a cursor, and a size |
| The answer has | the items, the total and the number of pages | the items and the cursor of the next page (`Next`, empty on the last page) |
| A deep page costs | more the deeper it is, because the database skips every row before it (`FindPageByKeys` reduces this cost on some databases) | the same as the first page, with an index on the sort keys |
| Rows added or removed meanwhile | shift the pages, so an item can appear twice or be missing | do not shift the pages |
| Use it for | short lists with page numbers | long lists, feeds, exports and infinite scroll |

Each example uses one kind. [bookstore](../examples/bookstore) pages by number with `gormdovela.FindPage`. [bookstore-sql](../examples/bookstore-sql) pages by cursor, with `page.EncodeCursor` and `page.DecodeCursor` in plain SQL.

#### Offset pagination

`page.Request` has a `Number`, starting at 1, and a `Size`. `Normalize(defaultSize, maxSize)` adjusts these values. It turns a number below 1 into 1, a size below 1 into `defaultSize`, and a size above `maxSize` into `maxSize`. `Offset()` returns the number of rows before the page. `page.Result[T]` has the `Items`, the requested `Page` and the `Total`. `Pages()` returns the number of pages. With GORM, `gormdovela.FindPage` counts the matching rows and loads one page.

```go
q := filter(gormdovela.Conn(ctx, r.db), f) // Model and Where
total, err := gormdovela.FindPage(q, f.Page, &rows, func(q *gorm.DB) *gorm.DB {
	return q.Joins("Author").Order("title").Order("id") // a unique column last: a stable order
})
```

The query passed to `FindPage` must start at `gormdovela.Conn`, like any other query (DOV500). Its tables appear in the documentation as read. The JSON of a page is the application's own DTO, so its field names are those of your API.

#### Cursor pagination

The client sends the cursor that it received with the previous page. For the first page, it sends no cursor. `page.After` has the `Cursor` and the `Size`. Its `Normalize(defaultSize, maxSize)` method limits the size in the same way as the one of `page.Request`.

```go
type ListBooksInput struct {
	// After is the cursor of the previous page: its next field.
	After string `query:"after" validate:"max=1024"`
	// Size is the number of books per page.
	Size int `query:"size" default:"20" validate:"min=1,max=100"`
}

a := page.After{Cursor: in.After, Size: in.Size}.Normalize(20, 100)
```

With GORM, `gormdovela.FindAfter` sorts by the keys, loads the page and returns the cursor of the next page.

```go
q := filter(gormdovela.Conn(ctx, r.db), f) // Model and Where
next, err := gormdovela.FindAfter(q, f.After, &rows, []gormdovela.Key{
	{Column: "price", Desc: true},
	{Column: "id"}, // a unique column last
})
return page.Window[Book]{Items: toBooks(rows), Next: next}, err
```

The keys must identify a single row. The last key must be unique, usually the primary key, and no key can be nullable. FindAfter sets the order and the limit itself, so its scopes can only add joins and preloads. An index on the keys, in the same order, makes every page as fast as the first one.

An endpoint can offer both kinds. `gormdovela.CursorAfter` returns the cursor that follows a row of a numbered page. This way, a client that starts with page numbers can continue with cursors. The numbered page must be sorted by the same keys.

```go
total, err := gormdovela.FindPage(q, p, &rows, sortedByKeys)
if err == nil && len(rows) > 0 && int64(p.Offset()+len(rows)) < total {
	next, err = gormdovela.CursorAfter(q, rows[len(rows)-1], keys)
}
```

Deep numbered pages are slow with `FindPage`. With `OFFSET`, the database reads every row before the page in full. `gormdovela.FindPageByKeys` loads the same page, sorted by keys, and reads only index keys for the skipped rows. Besides the count, it runs two queries. The first query reads only the key columns of the row before the page. An index on the keys that covers the conditions of `q` can answer this query without reading the table. The second query loads the page that follows that row, in the same way as `FindAfter`. The function also returns the total and the cursor of the next page.

```go
q := filter(gormdovela.Conn(ctx, r.db), f) // Model and Where
total, next, err := gormdovela.FindPageByKeys(q, f.Page, &rows, keys, withAuthor)
```

The keys follow the rules of `FindAfter`. The scopes can only add joins and preloads. The conditions of `q` must not depend on the scopes, because the count and the key query run on `q` alone. When a page has fewer rows after it than before it, the function reads from the end, in reverse order. As a result, the page in the middle is the most expensive one, and the last page costs about the same as the first. The function still skips rows, so the savings depend on the database. These measurements use 150,000 rows and skip 100,000 of them to reach a page:

- MySQL 8.0: 127 ms with `FindPage` and 9 ms with `FindPageByKeys`.
- PostgreSQL 16: 3 ms and 2 ms.
- SQL Server: 36 to 85 ms with either function, because SQL Server already skips rows over an index that covers the order.

Because the function reads from the end, no page skips more than half of the rows. Only a cursor (`FindAfter`) makes a deep page cost the same as the first one. Offer numbered pages for the first pages, and the cursor to go deeper.

With SQL written by hand (`sqldovela`), `page.EncodeCursor` and `page.DecodeCursor` do the same work. `EncodeCursor(order, values...)` writes the values of the sort keys of the last row. `DecodeCursor(cursor, order, &dst...)` reads them back into pointers of the same types, in the same order. The `order` argument names the sort order. A cursor created for a different order is refused. Keep both statements constant, so that the documentation shows their tables. Write the full condition, because SQL Server has no row-value comparison. Start the condition with the first key alone (`price <= $2`). This repeats part of the condition that follows. However, it allows the database to seek directly to the cursor instead of reading the index from its start.

```go
const (
	order     = "-price,id" // names the sort: a cursor of another sort is rejected
	firstPage = `SELECT id, title, price FROM books ORDER BY price DESC, id LIMIT $1`
	nextPage  = `SELECT id, title, price FROM books WHERE price <= $2 AND (price < $2 OR (price = $2 AND id > $3)) ORDER BY price DESC, id LIMIT $1`
)

var rows *sql.Rows
if a.Cursor == "" {
	rows, err = q.QueryContext(ctx, firstPage, a.Size+1)
} else {
	var price, id int64
	if err := page.DecodeCursor(a.Cursor, order, &price, &id); err != nil {
		return page.Window[Book]{}, err // page.ErrInvalidCursor: 400 invalid_cursor
	}
	rows, err = q.QueryContext(ctx, nextPage, a.Size+1, price, id)
}
// ... scan into books. One row more than the page holds means another page follows:
var next string
if len(books) > a.Size {
	books = books[:a.Size]
	last := books[len(books)-1]
	next, err = page.EncodeCursor(order, last.Price, last.ID)
}
```

**Soft deletes on SQL Server.** An index filtered by `deleted_at IS NULL` must also include the column, as in `CREATE INDEX … ON books (price) INCLUDE (deleted_at) WHERE deleted_at IS NULL`. Without the column, SQL Server checks the condition in the table for every row that it reads from the index, even though the filter already guarantees it. Skipping 50,000 rows took 28 ms without the column and 4 ms with it.

A cursor that cannot be read, is longer than 8 KiB, or was created for a different order receives `400 invalid_cursor`, in English or Spanish. `EncodeCursor` fails on a null key and when the cursor would be longer than 8 KiB. The analyzer documents `invalid_cursor` on every endpoint that calls `FindAfter` or `DecodeCursor`, or that returns `page.ErrInvalidCursor`. `FindPageByKeys` never reads a cursor, so it does not add this error. Like `FindPage` and `FindAfter`, its query must start at `gormdovela.Conn` (DOV500), and its tables appear as read.

A cursor is base64 text that holds the values of the sort keys of the last item. Clients can read it and forge it. A forged cursor only moves the start of the page, within the rows that the query already allows. However, anyone can read the values in a cursor. Sort only by columns that the client is allowed to see, and never by a secret value. If the sort needs a value that the client must not see, seal the cursor.

#### Sealed cursors

`page.Sealer` encrypts a cursor (AES-256-GCM), so that clients can neither read it nor change it. Create one at startup with `page.NewSealer(keys...)`, seal the cursor that you send, and open the one that you receive:

```go
cursor, err := h.cursors.Open("books.list", in.After) // before it is decoded
if err != nil {
	return BookPage{}, err // page.ErrInvalidCursor: 400 invalid_cursor
}
w, err := h.catalog.Books(ctx, page.After{Cursor: cursor, Size: in.Size}.Normalize(20, 100))
if err != nil {
	return BookPage{}, err
}
next, err := h.cursors.Seal("books.list", w.Next)
if err != nil {
	return BookPage{}, err
}
return BookPage{Items: toBooks(w.Items), Next: next}, nil
```

- **Keys.** Each key has at least 32 random bytes, for example from `openssl rand -base64 32`, decoded. Load it from a variable marked `secret:"true"`, and use the same keys in every replica. The first key seals, and every key opens, up to 8. To replace a key, add the new one after the current one in every replica, then put it first, and remove the old one when no client can hold its cursors.
- **Purpose.** The first argument names the list, such as the ID of the endpoint. A cursor sealed for one purpose is refused for any other, so give each list its own. Write it as a constant, and never take it from the request. To prevent one caller from using the cursor of another, add the subject of the caller to it.
- **It is not a permission, and it does not expire.** The query must still select only the rows that the caller may see.
- **Turning it on refuses the cursors that clients already hold.** A plain cursor gets `400 invalid_cursor`, and the client starts again from the first page. The same happens when a key is removed.
- A sealed cursor is about a third longer than the plain one, plus 44 characters. Check that the `max` rule of the parameter leaves room for it. An empty cursor stays empty.

## Many similar endpoints

Some services expose many resources with the same operations. An example is the master data of a business system, with list, get, create, change and delete operations for a hundred tables. This section explains how to write such a service with Dovela.

### Explicit handlers

Each endpoint is a handler method with its own route. This is a design decision. No directive declares several endpoints at once. As a result, each endpoint keeps a stable ID, its own security and scopes, its own input type and its own documentation. A change to one resource never changes the contract of another resource.

The handler type, the use case type and the port must be concrete types:

- A handler type cannot have type parameters, such as `CRUD[T]`, and neither can its constructor. The generated code names them without type arguments. The build fails with DOV300.
- A generic type in the application layer does not count as the implementation of a port. The build fails with DOV200.
- A generic interface cannot be a port (DOV202).

Generic code works in the other places, which the next section describes.

### Generic code

These generic parts work, and the documentation describes them:

- Generic types, such as `Item[T]` or `page.Result[T]`, as outputs and bodies. Generic type aliases also work (see [Output](#output)).
- Generic helper functions. The errors that they return are documented on every endpoint that calls them.
- Generic outbound adapters. A constructor of the outbound layer returns an instance, such as `&Repo[domain.Book]{}`, as the port.
- A concrete type that embeds an instance of a generic struct, such as a use case. The shared logic is in the methods of the struct.

The handler stays explicit, and a generic function does the shared work:

```go
// Page is a page of results, with the field names of this API.
type Page[T any] struct {
	// Items are the results of the page.
	Items []T `json:"items"`
	// Total is the number of results in all pages.
	Total int64 `json:"total"`
}

// pageOf converts a page of the use case into a page of the API.
func pageOf[T, D any](r page.Result[T], conv func(T) D) Page[D] {
	out := Page[D]{Items: make([]D, 0, len(r.Items)), Total: r.Total}
	for _, v := range r.Items {
		out.Items = append(out.Items, conv(v))
	}
	return out
}

// ListBooks returns a page of books.
//
//dovela:route GET /api/v1/books
//dovela:id books.list
func (h *BookHandler) ListBooks(ctx context.Context, in ListBooksInput) (Page[Book], error) {
	r, err := h.catalog.Books(ctx, page.Request{Number: in.Page, Size: in.Size})
	if err != nil {
		return Page[Book]{}, err
	}
	return pageOf(r, toBook), nil
}
```

A use case embeds the generic struct and calls the port in its own method:

```go
// lister holds the paging logic that the use cases of every resource share.
type lister[T any] struct{ defaultSize, maxSize int }

// request adjusts the page that the client asked for.
func (l lister[T]) request(p page.Request) page.Request {
	return p.Normalize(l.defaultSize, l.maxSize)
}

// result builds the page of results.
func (l lister[T]) result(p page.Request, rows []T, total int64) page.Result[T] {
	return page.Result[T]{Items: rows, Page: p, Total: total}
}

// BookService implements the book use cases.
type BookService struct {
	lister[domain.Book]
	store ports.BookStore
}

// Books returns one page of books.
func (s *BookService) Books(ctx context.Context, p page.Request) (page.Result[domain.Book], error) {
	p = s.request(p)
	rows, total, err := s.store.List(ctx, p) // the port is called in concrete code
	if err != nil {
		return page.Result[domain.Book]{}, err
	}
	return s.result(p, rows, total), nil
}
```

Two rules keep the documentation complete and exact:

- **Inside generic code, reach a port through a type parameter.** The analyzer follows a call through a type parameter at each instance. With `type getter[T any, S finder[T]] struct{ store S }`, where `finder` is a generic interface of the application layer, the instance `getter[domain.Book, ports.BookStore]` documents the errors of the book store. A field whose type is a generic interface with type parameters as arguments, as in `store finder[T]`, can hold any implementation. The analyzer does not follow a call through it, and DOV403 reports the call. A call to the port from concrete code, as above, is always followed.
- **Return the error variable instead of a field.** An error stored in a struct field, as in `&repo[domain.Book]{notFound: domain.ErrBookNotFound}`, counts for every read of the field, as in `return nil, r.notFound`. When the instances of one generic type keep different errors in the same field, every endpoint that reads the field documents all of them. Return the error variable, or pass it as an argument, as `gormdovela.Get` does, so that each endpoint documents only its own errors.

### A generator of your own

A tool of your own can write the handlers, their inputs and the use cases from a definition, such as a JSON file. Dovela reads the files that it writes like any other code. Follow these rules:

- **Write `//dovela:id` and `//dovela:tag` on every handler.** The default ID comes from English names. The resource is the name of the handler type without `Handler`, in snake case and with an English plural. For example, `ClienteHandler` gives `clientes`, `ClientesHandler` gives `clienteses` and `SucursalHandler` gives `sucursals`. The action drops the resource only when the method name contains it in that form. As a result, `SucursalHandler.ListarSucursales` gets the ID `sucursals.listar_sucursales`. An explicit ID also stays the same when the tool renames a type.
- **Write the doc comments** of the handlers, the inputs and their fields (DOV108, DOV600). They become the documentation.
- **Declare the security of each endpoint**, with `//dovela:security` and `//dovela:scope`. Endpoints that change master data keep their scopes. Write `//dovela:shared` only for the resources that every authenticated caller may read, and make it a setting of each resource in the definition. Never write it for every resource, because it silences DOV700 on every endpoint that the tool writes.
- **Keep the SQL constant.** Write one statement for each resource, with the values in placeholders (`?`, `$1` or `@p1`, depending on the driver). If shared code builds the SQL text from a table or column name, take the name only from the definition, which then works as an allowlist, and mark the statement with `//dovela:trustedsql`. The values still go in placeholders.
- **Run the tool before `dovela generate`.** `go generate` runs the directives of a file in the order in which they appear. Write both lines in the file of `main`, or call both commands from a script:

```go
//go:generate go run ./tools/crudgen -in resources.json
//go:generate go tool dovela generate

func main() { ... }
```

- **Check the output of the tool in CI.** `dovela check` checks only the package that Dovela generates. It does not check the files that your tool writes. Run the tool in CI, and fail when a file changes or a new file appears:

```sh
go generate ./...
test -z "$(git status --porcelain)" || { git status --short; exit 1; }
```

### Errors of shared code

The documentation of errors does not depend on values. The analyzer collects every error that a function can return, whatever its arguments are. This has four consequences for shared code:

- **A shared port documents the errors of every resource.** A port such as `Masters.Create(ctx, resource, values)` serves every resource. Every endpoint that calls it documents the errors of all resources. The documentation is complete, but an endpoint can list errors that its resource never returns.
- **A table of functions documents the errors of all its functions.** The analyzer follows the functions that the layers store in a package-level variable or in a struct field, such as a `map[string]func(context.Context) error` with one function for each resource. Every endpoint that reads the table documents the errors of every function in it. DOV403 reports a function value that the analyzer cannot follow, such as one that `main` sets. List the errors of such a call with `//dovela:returns`. A function value that returns no error, such as `conv` above, is never reported.
- **A table of errors documents all its errors.** An error that the layers store in a package-level variable or in a struct field whose type holds errors, as in `var byCode = map[int]error{1: ErrTooBig}`, counts for every read of the variable or the field. A comparison with the table does not count, and neither does a loop that only compares its values, as in `for _, e := range retryable { if errors.Is(err, e) { return true } }`.
- **For the exact errors of each resource, give each resource its own path through the code.** Write one port method, or one use case method, for each resource. A generator can write these methods.

A violation of a unique key or a foreign key that the outbound adapter does not translate becomes `500 internal_error`. Translate it into a domain error that is declared as a package-level variable. Every endpoint that reaches the adapter then documents it. With GORM, `gormdovela.Applied` translates duplicate keys (see [Repository helpers](#repository-helpers)), and `gorm.ErrForeignKeyViolated` reports a foreign key violation. With `database/sql`, read the error number of the driver. These numbers are 2601 and 2627 (duplicate key) and 547 (foreign key or check constraint) on SQL Server, 23505 and 23503 on PostgreSQL, and 1062, 1451 and 1452 on MySQL.

```go
var (
	// ErrDuplicate is returned when another record has the same key.
	ErrDuplicate = fault.Conflict("duplicate_record", "Another record has the same key.")
	// ErrConstraint is returned when a change breaks a reference or a check.
	ErrConstraint = fault.Conflict("constraint_violated", "The change breaks a reference to another record or a check of the data.")
)

// constraintError translates the constraint violations of SQL Server.
func constraintError(err error) error {
	var se interface{ SQLErrorNumber() int32 }
	if !errors.As(err, &se) {
		return err
	}
	switch se.SQLErrorNumber() {
	case 2601, 2627:
		return ErrDuplicate.Wrap(err)
	case 547:
		return ErrConstraint.Wrap(err)
	}
	return err
}
```

`Wrap` keeps the driver error as the cause. The client never receives it. SQL built at run time and marked with `//dovela:trustedsql` still works, and, with `database.outages`, its endpoints document the outages of the database. However, the page of the endpoint lists only the tables whose whole name is constant in the text (see [What the analyzer checks](DATABASES.md#what-the-analyzer-checks)).

## Generated package

`go tool dovela generate` writes the package named by `output`. Do not edit this package. Regenerate it after you change handlers, use cases, ports, adapters or `dovela.json`. In CI, run `go tool dovela check`. This command fails when the package is missing, is out of date or contains obsolete files. If you add a `//go:generate go tool dovela generate` line in `main`, `go generate ./...` regenerates the package.

| File | Contents |
|---|---|
| `zz_dovela_app.go` | `Deps`, `New(deps Deps, opts ...dovela.Option) (*dovela.Server, error)`, `OpenAPI()` and `Manifest()`. The last two return copies of the embedded documents. The file also contains the generation checks (see [COMPATIBILITY.md](COMPATIBILITY.md#generations-of-generated-code)). |
| `zz_dovela_routes.go` | One adapter per endpoint. Each adapter binds and validates the input, calls the handler and writes the response. The file is written when the application has endpoints. |
| `zz_dovela_trace.go` | The tracing decorators of the ports. With `resilience.breakers`, it also contains the circuit breakers. The file is written when a constructor receives a port. |
| `dovela.manifest.json`, `dovela.openapi.json` | The manifest that the documentation UI displays (under `/_dovela` by default), and the OpenAPI 3.1 document. Both files are embedded in the binary. |

`New` calls each constructor once, in dependency order, and returns the server. `main` passes `Deps` and the options to it. With `dovela.Run`, the options come from `svc.Options()` (see [CONFIGURATION.md](CONFIGURATION.md)). A type that the generated package needs and cannot refer to is reported as DOV140. This happens with an unexported handler, input, message or `Deps` type. It also happens with a type in an `internal` package that the generated package cannot import. To fix it, export the type or move it.

## Security defaults

- Endpoints require an API key unless `security.default` or the endpoint declares otherwise. Use `//dovela:security bearer` for access tokens (see [AUTHENTICATION.md](AUTHENTICATION.md)), or `//dovela:security none`.
- Among its other checks, `dovela.New` refuses to start in two cases. The first case is when an endpoint needs a key or a token and nothing is configured to check it. The second case is when the documentation is enabled with an access key shorter than 32 characters, or with neither an access key nor single sign-on.

See [SECURITY.md](SECURITY.md) for the complete security model.
