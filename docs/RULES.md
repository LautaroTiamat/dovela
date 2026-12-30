# Rules

**English** · [Español](es/RULES.md)

The commands `dovela generate` and `dovela check` enforce these rules. The commands `dovela openapi`, `dovela asyncapi`, `dovela diagram` and `dovela build` also run them. DOV140 is reported only by the commands that generate code: `dovela generate`, `dovela check` and `dovela build`. An **error** makes the command fail. A **warning** is printed, but the command does not fail. Rule IDs are stable and are never reused. To print this list, run `go tool dovela rules`.

Diagnostics use the same format as compiler errors, so editors and CI tools can mark the correct line. Each diagnostic states its severity, its rule and the problem. Most diagnostics also include a hint:

```
internal/adapters/store/books.go:41:9: error DOV500: (*example.com/bookstore/internal/adapters/store.BookStore).FindByID queries the database without the request context's transaction
	hint: start every query with gormdovela.Conn(ctx, r.db) so it joins the request's unit of work
```

When there are errors, the command prints the number of errors and warnings and exits with status 1. Code is generated only when there are no errors.

| Rule | Title | Severity | Silenced by |
|---|---|---|---|
| DOV001 | Invalid project file | error | |
| DOV002 | Package does not compile | error | |
| DOV003 | Empty layer | error | |
| DOV004 | Package in several layers | error | |
| DOV005 | File excluded by build constraints | warning | |
| DOV010 | Forbidden import | error | |
| DOV100 | Malformed directive | error, or warning in some cases | |
| DOV101 | Invalid handler signature | error | |
| DOV102 | Handler method without route | error | `//dovela:ignore` |
| DOV103 | Duplicate route | error, or warning in some cases | |
| DOV104 | Duplicate endpoint ID | error | |
| DOV105 | Path parameter mismatch | error, or warning in some cases | |
| DOV106 | Invalid input field | error, or warning in some cases | |
| DOV107 | Invalid validation rule | error, or warning in some cases | |
| DOV108 | Missing documentation | error | `rules.allowUndocumented` (turns it into a warning) |
| DOV109 | Body not allowed | error | |
| DOV111 | Invalid output type | error | |
| DOV112 | Reserved path | error | |
| DOV113 | Invalid file response | error, or warning in some cases | |
| DOV114 | Output that JSON cannot carry | warning | |
| DOV115 | Header that Dovela sets | warning | |
| DOV116 | Cookie header as input | warning | |
| DOV117 | Invalid upload | error, or warning in some cases | |
| DOV118 | Invalid endpoint limit | error, or warning in some cases | |
| DOV119 | Invalid rate limit | error | |
| DOV140 | Type that generated code cannot use | error | |
| DOV141 | Response type also read from requests | warning | |
| DOV142 | Invalid API description directive | error, or warning on a type or outside a function | |
| DOV200 | Port without implementation | error | |
| DOV201 | Ambiguous implementation | error | |
| DOV202 | Unsupported port | error | |
| DOV300 | Missing constructor | error | |
| DOV301 | Ambiguous dependency | error | `//dovela:primary` on one constructor |
| DOV302 | Dependency cycle | error | |
| DOV303 | Invalid constructor | error | |
| DOV304 | Unsupported dependency | error | |
| DOV305 | Shared dependency value | warning | |
| DOV400 | Invalid error declaration | error, or warning in some cases | |
| DOV401 | Duplicate error code | error, or warning in some cases | |
| DOV402 | Error code not constant | warning | |
| DOV403 | Call not followed | warning | `//dovela:returns` |
| DOV404 | Unreached error | warning | `//dovela:unreached` |
| DOV405 | Invalid error extension | error | |
| DOV500 | Unit of work bypassed | error | `simulation.disabled` (turns the check off) |
| DOV501 | Database queried outside the outbound layer | warning | `simulation.disabled` (turns the check off) |
| DOV502 | Database handle that the unit of work does not cover | warning | `simulation.disabled` (turns the check off) |
| DOV600 | Undocumented exported symbol | warning | |
| DOV700 | Object-level authorization not checked | warning | `//dovela:shared` |
| DOV701 | SQL built from text | warning | `//dovela:trustedsql` |
| DOV702 | Secret in a response | warning | `//dovela:public` |
| DOV703 | Secret in a log | warning | `//dovela:logsafe` |
| DOV704 | Cookie set on an idempotent endpoint | warning | `//dovela:noidempotency` |
| DOV705 | Cookie endpoint open to cross-site requests | warning | `//dovela:csrfsafe` |
| DOV706 | Error text sent to the client | warning | `//dovela:public` |

## Project

**DOV001 — Invalid project file.** The file `dovela.json` is missing or malformed, or it has unknown fields or invalid values. The message names the field. [CONVENTIONS.md](CONVENTIONS.md#dovelajson) lists the accepted values.

**DOV002 — Package does not compile.** A package of a layer could not be loaded or did not pass type checking. Fix the compiler error first. The analyzer reads only code that compiles. Some messages come with a hint. A generic type used without its type arguments, as in `type Page = page.Result`, needs a generic alias: `type Page[T any] = page.Result[T]`. When a package cannot be imported, the message gives the reason, such as a missing module requirement.

**DOV003 — Empty layer.** A pattern in `layers` does not match any package. Correct the path or create the package.

**DOV004 — Package in several layers.** A package matches the patterns of two layers. Each package must belong to exactly one layer.

**DOV005 — File excluded by build constraints** (warning). A Go file in a layer package is excluded from the build, so the analyzer does not read it. The file is excluded by a `//go:build` line or by a name that targets a specific operating system or architecture, such as `store_windows.go`. See [Build constraints](#build-constraints). Test files and programs marked with `//go:build ignore` are not reported.

## Architecture

**DOV010 — Forbidden import.** A package imports a layer that it must not depend on. The rule also applies when a package imports the generated package, which only the composition root (`main`) may import. [CONVENTIONS.md](CONVENTIONS.md#layers-and-imports) lists the allowed directions. To fix the error, move the code to the correct layer, or depend on a port instead of a concrete adapter. The rule also follows imports through module packages that do not belong to any layer. For example, if `internal/rest` imports `internal/shared`, and `internal/shared` imports the outbound adapter `internal/store`, the rule reports the import of `internal/shared`.

## Endpoints

**DOV100 — Malformed directive.** A `//dovela:` comment has an unknown name or invalid arguments. Examples are `//dovela:status 302`, `//dovela:rout`, and `//dovela:response 404`, which is invalid because errors are documented from `fault` values. Another example is `//dovela:header` on a handler that does not return `dovela.Response`. The arguments of the directives listed under DOV142 are reported with that rule. The arguments are invalid in these cases:

- A route does not have the form `METHOD /path`, where the method is one of `GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD` or `OPTIONS`.
- The path of a route contains spaces, `?` or `#`, a wildcard that does not fill a whole segment, a `{name...}` wildcard that is not the last segment, or a wildcard name that is not an identifier.
- `net/http` rejects the route. This happens when a wildcard appears twice (`/a/{id}/b/{id}`), or when a segment is empty, `.` or `..`.
- The security value is not `apikey`, `bearer`, `apikey bearer` or `none`.
- A scope is empty, or it is not printable ASCII, or it contains spaces, quotes or backslashes. A scope is also invalid if it is longer than 128 characters or if it is on an endpoint with `none` security.
- The status of `//dovela:status` is not 2xx. The status of `//dovela:response` is not 2xx or 3xx, is the default status, or is declared twice.
- A header name is not a valid HTTP header name, or it is declared twice.
- An ID is not made of lower-case words separated by dots, such as `books.create`.
- A tag is not a short name. A short name is a letter followed by up to 40 letters, digits, spaces, `_` or `-`.

An unknown name on a statement, a field or a type produces a warning. A `//dovela:returns` that names a code that no error of the application has also produces a warning. A second `//dovela:route` on the same method also produces a warning. In that case, only the last route counts. `//dovela:noidempotency` on an endpoint other than `POST` or `PATCH` also produces a warning, because it has no effect there.

**DOV101 — Invalid handler signature.** The handler does not have the form `func(ctx context.Context[, in In]) ([Out, ]error)`, or its input is not a named struct type passed by value. A handler that returns `live.Events[T]` has two more requirements. It must have a `GET` or `POST` route, and it must not have a `//dovela:status` other than 200, because an [event stream](REALTIME.md) always answers `200`. A handler that returns `live.Socket[In, Out]` is a [WebSocket](REALTIME.md#websockets). It needs a `GET` route, no `//dovela:status`, and an exported struct type as `In`.

**DOV102 — Handler method without route.** An exported method of a type that has routes looks like a handler, because its first parameter is `context.Context`. However, it has no `//dovela:route`. Add the route, or mark the method with `//dovela:ignore`.

**DOV103 — Duplicate route.** Two endpoints have the same method and path. The rule also applies when two patterns match the same requests and neither one is more specific. Examples are `GET /items/{id}` and `GET /items/{name}`, or `GET /a/{x}/b` and `GET /a/c/{y}`. `net/http` refuses to register such pairs. The pair `GET /items/{id}` and `GET /items/search` is valid, because the more specific pattern takes precedence. Two routes that differ only in `{$}`, or only in the `...` of a wildcard with the same name, are also an error, because OpenAPI cannot tell them apart. An example is `GET /files/{path}` and `GET /files/{path...}`. Two routes that differ only in the name or the kind of a wildcard, such as `GET /files/{id}` and `GET /files/{path...}`, work correctly. However, OpenAPI treats them as one path, so the rule reports a warning.

**DOV104 — Duplicate endpoint ID.** Two endpoints have the same ID. This usually happens because of `//dovela:id`.

**DOV105 — Path parameter mismatch.** A `{param}` in the route has no input field tagged `path:"param"`, or such a field names a parameter that is not in the route. The rule also reports a handler that has no input when its route has parameters. If that route ends in `{$}`, the report is a warning. A `path` field that names a parameter of the route and that DOV106 or DOV107 rejects is reported by that rule only: its parameter does not also count as missing.

**DOV106 — Invalid input field.** An input field has one of these problems:

- It has a binding tag but is unexported, or it is shadowed or promoted from more than one embedded struct.
- It has no binding tag, or it has more than one.
- Its parameter name is empty or invalid. A cookie name must be a token: letters, digits and ``!#$%&'*+-.^_`|~``. A query name may contain `.`, `[` and `]` after its first character.
- Its tag has an option that is unknown or repeated, or that does not fit the field. `comma` applies to query slices, and `date` applies to `time.Time` in `path`, `query` and `cookie` tags.
- Its source does not support its type (see [Input](CONVENTIONS.md#input)), or its element type is unexported. For a type with `UnmarshalText`, this includes its type arguments.
- It is a `comma` list, a header list or a slice of types with `UnmarshalText`, and it has neither `max` nor `len`.
- It is a `comma` list or a header list of bytes, or of a type based on a number or a boolean that encodes itself (`MarshalText`, `MarshalJSON`), such as `slog.Level`. The documents describe these types as strings, not as the list that the endpoint would read.
- It binds a parameter that another field already binds.
- It sets a default value on a pointer, on a path field or on a type with `UnmarshalText`. Or it sets a default value that cannot be parsed as the field type. On a `comma` list and on a header list, the default must also hold a number of elements that the `min`, `max` and `len` of the list accept. The example of a `date` field must be a date too.
- Its default does not pass its own rules, in a `validate` tag that uses a rule of v1.3.0, such as `default:"0" validate:"gt=0"`. This is a warning: every request without the parameter is refused. An older tag is not checked for this.
- It is a body that cannot be decoded from JSON, or it is a second body field.

This rule also reports the message type of a WebSocket when that type cannot be decoded from JSON.

A `cookie` tag on a field that also has another binding tag, on an unexported field, on an embedded struct, or on a field that is shadowed produces a warning, and the tag is ignored. Before v1.1.0, the tag bound nothing, so such code keeps its meaning.

A `header` tag whose name is not a valid header name, such as `header:"X-Day,date"`, also produces a warning. Header tags take no options, so the whole tag is the name, and no HTTP request can carry such a header. The field keeps binding that name, as it did before v1.3.0.

**DOV107 — Invalid validation rule.** A `validate` tag uses an unknown rule, or a rule that does not fit the field type, such as `email` on an `int`. Some rules are accepted but never checked, and these produce a warning. This happens in two cases. The first case is a rule that does not fit, placed on the body field itself or inside a named list (`type Items []Item`). The second case is a rule on a field of an embedded unexported struct, when the outer type has another field or method with the same Go name. A parameter of a type with `UnmarshalText` takes only `required`, and any other rule on it is an error. A tag that uses a rule of v1.3.0 (`each`, `gt`, `lt`, `uuid`, `date`, `ip`, `ipv4`, `ipv6`, `hostname`, `alpha`, `alnum`, `unique`, `maxutf16`) is checked in full, and every problem in it is an error, never a warning. This includes `each` without a rule after it, `each` on a value that is not a list or a map, a rule that does not fit the field or the element, `unique` on a list without `max` or `len`, and a rule other than `required` on a type that writes its own JSON and is not based on a string. A type that is only sent is not checked: such a tag has no effect there. See [VALIDATION.md](VALIDATION.md).

**DOV108 — Missing documentation.** An endpoint, a port or a port method has no doc comment. These comments become the documentation of your API. To turn this error into a warning, set `rules.allowUndocumented`. When a port gets a method by embedding another interface, the method takes its doc comment from that interface. A missing comment is reported there, only once. Methods of interfaces from other packages, such as `io.Reader`, are not checked, because their documentation belongs to those packages.

**DOV109 — Body not allowed.** `GET`, `HEAD` and `DELETE` endpoints cannot read a body. Use query parameters or a different method.

**DOV111 — Invalid output type.** The handler output cannot be encoded as JSON. This includes channels, functions, complex numbers, `uintptr`, unsafe pointers, and maps whose keys are not strings, integers or types that can be marshaled as text.

**DOV112 — Reserved path.** A route uses `/healthz`, `/readyz` or a path under `/_dovela`. The runtime serves these paths itself, before the application's routes, so the handler would never run. If the documentation is mounted at another prefix (`DOCS_PREFIX`), `dovela.New` also rejects routes under that prefix.

**DOV113 — Invalid file response.** A handler that returns `dovela.File` or `dovela.Response[dovela.File]` answers with a [file](CONVENTIONS.md#files). It needs `//dovela:file` with the exact media types that it sends, such as `//dovela:file text/csv application/pdf`. A type has no wildcard and no parameters; a charset goes in `File.ContentType`. Each type is declared once. `text/event-stream`, `multipart/*` and the problem document types cannot be file types. The handler returns the file by value, not `*dovela.File`. Its status has a body, so `//dovela:status 204` and `205` are errors. It does not declare `Content-Type`, `Content-Length` or `Content-Disposition` with `//dovela:header`, because Dovela writes them from the file. `//dovela:file` on a handler that does not return a file is also an error. A `dovela.File` inside a JSON output, such as a struct field or a slice, is a warning: it is sent as JSON with its data in base64. To send a file, return `dovela.File` itself.

**DOV114 — Output that JSON cannot carry** (warning). The handler output is, or contains, a reader, writer or closer, such as `io.Reader`, `io.ReadCloser`, `*os.File` or `*bytes.Buffer`. `encoding/json` writes it as `{}` or `null`, so the client never gets its content. To send bytes, return `dovela.File` with `//dovela:file`. Otherwise return the values themselves.

**DOV115 — Header that Dovela sets** (warning). `//dovela:header` declares `Content-Type` or `Content-Length` on an endpoint that answers JSON. Dovela sets both headers for the JSON body, so the values that the handler sets are replaced. The header stays in the documentation. To send JSON under a media type of your own, declare it with `//dovela:produces`. To send another media type, return a [file](CONVENTIONS.md#files).

**DOV116 — Cookie header as input** (warning). An input field reads the whole `Cookie` header (`header:"Cookie"`). The handler then parses the header itself, and usually takes the first cookie with the right name. A cookie with the same name that a sibling subdomain set can come first. The header also holds every other cookie of the host. When the docs are on and served over HTTPS, this includes their session cookie `__Host-dovela_docs`, which is an administrator credential. Bind each cookie with `cookie:"name"` instead. The tag reads one cookie, rejects a cookie sent twice with different values, and documents it as a cookie parameter in OpenAPI and in the docs UI. A WebSocket whose handshake input reads the whole header is treated like one that reads a cookie: `*` in `HTTP_CORS_ORIGINS` does not apply to it (see [WebSockets](REALTIME.md#websockets)). In the same way, the whole header is part of the idempotency key of the endpoint (see [Idempotency keys](IDEMPOTENCY.md)), and the docs console has no field for it.

**DOV117 — Invalid upload.** An input field of type `dovela.Upload`, bound with `body:""`, takes the whole request body as a [file](CONVENTIONS.md#uploads). The handler needs `//dovela:accepts` with the exact media types that it takes, such as `//dovela:accepts text/csv application/pdf`. A type has no wildcard and no parameters, and each type is declared once. Forms (`multipart/form-data` and `application/x-www-form-urlencoded`) cannot be accepted, because Dovela does not read them. The field is a `dovela.Upload` by value, not a pointer, and it has no `validate` tag: check the size or the content in the handler. `//dovela:accepts` on a handler whose input has no such field is also an error. Two warnings complete the rule. A `dovela.Upload` inside a JSON body, such as a struct field, is decoded from JSON with its data in base64, and gets no name or media type from the request. And `text/plain` accepted by an endpoint that reads a cookie can be sent by a page of any site with the user's cookies, without a preflight. Accept a type such as `text/csv` instead, or do not read cookies on that endpoint.

**DOV118 — Invalid endpoint limit.** `//dovela:timeout` and `//dovela:maxbody` change the timeouts and the body size of one endpoint ([Limits of one endpoint](RESILIENCE.md#limits-of-one-endpoint)). `//dovela:timeout` takes a duration from `1ms` to `1h`, in whole milliseconds, and then `read=` and `write=` if needed, such as `//dovela:timeout 2m read=1m write=3m`. `read=` cannot be longer than the timeout, and it needs an endpoint that reads a body. `write=` must be longer than the timeout. Event streams and WebSockets take no timeout. `//dovela:maxbody` takes a size in whole bytes, or in `KiB`, `MiB` or `GiB`, on an endpoint that reads a body: a JSON body takes up to 32MiB and a dovela.Upload up to 1GiB. Each directive is written once for an endpoint. Two warnings complete the rule. A public endpoint whose timeout, `read=` or `write=` is over one minute lets any client hold a connection for that long. A public endpoint with a body limit over 1 MiB lets any client make the server hold that much memory for each request. Require authentication on such an endpoint. If it must be public, add a `//dovela:ratelimit`, which also ends these two warnings.

**DOV119 — Invalid rate limit.** `//dovela:ratelimit` limits how often one client can call an endpoint ([Limits of one endpoint](RESILIENCE.md#rate-limit)). It takes the requests and the window, and then `burst=` and `by=` if needed, such as `//dovela:ratelimit 5/m burst=10 by=ip`. The window is `s`, `m` or `h`. The requests and the burst go from 1 to 1000000, and a full burst must refill within 24 hours. `by=ip` counts the client address, and `by=caller` counts the authenticated caller. A public endpoint has no caller, so it takes only `by=ip`. An endpoint takes at most one limit of each kind.

**DOV140 — Type that generated code cannot use.** The generated package is Go code in a package of its own, and it must name some types of the application: the type of each handler and of its input, the type of the messages that a WebSocket receives, the types of the fields of `Deps`, and each body type that has validation rules. Such a type must be exported, with its type arguments, and its package must not be an `internal` package that the generated package cannot import. The diagnostic points to the declaration of the type, or to the import. To fix it, export the type, move it out of the `internal` package, or move the output directory inside that package. Only the commands that generate code report this rule: the analysis of the layers passes, and writing the generated package finds the type.

**DOV141 — Response type also read from requests** (warning). `schemas.responseRequired` and `schemas.responseNullable` of `dovela.json` describe exactly the struct types that the service only sends ([Required and nullable fields of responses](CONVENTIONS.md#required-and-nullable-fields-of-responses)). A type that is sent in a response and also read from a request body or from the messages of a WebSocket keeps the schema that it had, because what a client may send is not what the service sends. The rule names each such type once, at its declaration, and only when the two settings would have changed its schema. To document the response exactly, declare one type for the request and one for the response. Without the two settings the rule reports nothing.

**DOV142 — Invalid API description directive.** The directives that describe an endpoint or a type beyond its route have invalid arguments, are repeated, or do not fit the place where they are written. On a handler it is an error:

- `//dovela:anyscope` needs from 2 to 16 valid scopes on one line, such as `//dovela:anyscope orders:read orders:admin`. It is written once, on an endpoint that accepts bearer tokens or API keys. A scope cannot be listed twice, and it cannot be one that `//dovela:scope` already requires.
- `//dovela:deprecation` and `//dovela:sunset` take one date: a day, such as `2027-01-01` (midnight UTC), or an RFC 3339 time with its zone and whole seconds, such as `2027-01-01T09:00:00-03:00`. The date is from 1970 to 9999. Each directive is written once, and the sunset date cannot be before the deprecation date.
- `//dovela:produces` takes one media type of the form `application/<subtype>+json`, in lower case and without parameters, such as `//dovela:produces application/vnd.acme.book+json`. `application/problem+json` is the type of errors and cannot be declared. The handler must answer with a JSON body: not a file, an event stream, a WebSocket or an empty response.

These four directives, and also `//dovela:timeout`, `//dovela:maxbody`, `//dovela:ratelimit` and `//dovela:csrfsafe`, belong in the doc comment of a handler method, together with `//dovela:route`. On any other function it is an error. Anywhere else it is a warning: the directive does nothing there, and no endpoint gets what it declares. Examples are the handler type, a field, a statement, and a comment that a blank line separates from the method. A handler type does not pass these directives on to its methods.

On a type declaration it is a warning, and the directive is ignored, so the schema of the type is the one that its Go definition gives:

- `//dovela:schema` has the form `//dovela:schema TYPE [format=NAME] [nullable]`, where the type is one of `string`, `integer`, `number`, `boolean`, `object`, `array` or `any`. The format is a name of at most 32 lower-case letters, digits and hyphens that starts with a letter, and goes with `string`, `integer` and `number` only. `any` cannot be `nullable`. The type must have a `MarshalJSON` or `MarshalText` method, and the directive is written once. When only the pointer has the method, the rule warns and the directive still applies: `encoding/json` does not call the method for a value that it cannot address, and writes the Go definition there. See [Types that encode themselves](CONVENTIONS.md#types-that-encode-themselves).
- `//dovela:enum` lists from 1 to 100 distinct values of at most 100 bytes each, written as they appear in JSON, on a type that is a string or a number in JSON: `//dovela:enum 1 2 3` on an integer, `//dovela:enum pending paid` on a string. Without values, the type needs exported constants and must not encode itself.
- `//dovela:noenum` takes no arguments. A type cannot have both `//dovela:enum` and `//dovela:noenum`, or one of them twice.

The three directives of types are also reported when they are written in another place, such as a field, an alias or a declaration of several types: as a warning, or as an error in the doc comment of a function. See [Types that encode themselves](CONVENTIONS.md#types-that-encode-themselves) and [Enumerations](CONVENTIONS.md#enumerations).

## Ports and wiring

**DOV200 — Port without implementation.** Nothing implements the port. An inbound port needs an application type that implements it. An outbound port needs an outbound adapter that implements it. The adapter can be declared outside the layers if a constructor in the outbound layer returns it, either as its own type or as the port: `func NewStore() ports.NoteStore { return shared.NewStore() }`. The generated code wires such an adapter like any other. However, the analyzer does not read the code of packages outside the layers, so the errors and tables of those packages are not documented. A generic type cannot implement an inbound port. Declare a type without type parameters that embeds an instance, as in `type BookService struct{ *service[domain.Book] }`. An outbound constructor may return an instance of a generic type.

**DOV201 — Ambiguous implementation.** More than one application type implements the same inbound port. Keep one use case implementation per port. If both an application type and an outbound adapter implement a port, the port counts as inbound when an inbound adapter depends on it. Otherwise, it counts as outbound.

**DOV202 — Unsupported port.** The port is generic or has unexported methods.

**DOV300 — Missing constructor.** A handler or a port implementation has no exported `NewXxx` constructor, so the generated code cannot build it. Handler types and constructors cannot have type parameters, because the generated code names them without type arguments.

**DOV301 — Ambiguous dependency.** More than one constructor can satisfy the same dependency. Mark the constructor to use with `//dovela:primary`.

**DOV302 — Dependency cycle.** Constructors depend on each other in a cycle. Use a port to break the cycle. Some constructors wrap a port, such as `NewCache(next ports.NoteStore) ports.NoteStore`. Such a constructor needs another constructor that provides the value it wraps. Mark the outer constructor with `//dovela:primary`.

**DOV303 — Invalid constructor.** A constructor does not return `T` or `(T, error)`, or it is variadic, or it returns a value where the handler methods need a pointer receiver.

**DOV304 — Unsupported dependency.** A constructor parameter is a `context.Context`, an `error`, or a value of a function or channel type, even a named one. Constructors run only once, at startup. Pass request data to methods instead. Wrap callbacks in a struct type or a port.

**DOV305 — Shared dependency value** (warning). When no constructor provides a dependency, the dependency becomes a field of the generated `Deps`. There is one field per named type. Parameters with different names can have the same named type, with a basic underlying type. In that case, the parameters share the field and receive the same value. For example, with `NewCache(ttl time.Duration)` and `NewClient(timeout time.Duration)`, `Deps.Duration` sets both the TTL and the timeout. Give each setting its own type, such as `type CacheTTL time.Duration`, so that each setting gets its own field. The rule does not report parameters with the same name. It also does not report types whose underlying type is not basic, such as a `*sql.DB` or a `Config` struct. These values are meant to be shared.

## Errors

**DOV400 — Invalid error declaration.** A `fault` error declared as a package-level variable has one of these problems:

- Its code or its message is not a constant string.
- Its code is not in snake_case. A valid code starts with a lower-case letter, continues with lower-case letters, digits and `_`, and has at most 64 characters in total.

Error codes must be known at build time so that they can be documented. The variable can add information to the error, as in `fault.Unavailable("code", "Message.").WithRetryAfter(d)`. It can also build on another error, as in `ErrX.WithDetail("…")`. If a declaration adds information to the error and the analyzer cannot read it, the rule reports a warning. An error created inside a function, or in the initializer of another variable such as a table, instead of in a package-level variable of its own, works. Its code, kind and message are documented when they are constants, and the rule reports a warning. Declare the error as a variable so that it is defined in one place and other code can compare it with `errors.Is`.

**DOV401 — Duplicate error code.** Two errors have the same code. Codes are part of the API contract, and each code must identify a single error. A declaration that adds information to an error, as in `fault.Conflict("note_locked", "Locked.").WithDetail("A job holds it.")`, may repeat the code of a plain declaration. It is then an alias of the plain declaration, whatever the order of the two, and the endpoints that return it document the plain one. A package-level variable set by an error helper with a code that another variable declares is an alias in the same way, and the rule reports a warning. If the code is one that the framework itself returns, such as `invalid_input`, the rule reports a warning. With `http.idempotency`, the codes of the `Idempotency-Key` header, such as `idempotency_in_progress`, count as the framework's own too. This also holds for an error created inside a function or through a helper. Endpoints and use cases list such a code only when the error catalog has it, as `too_many_streams` in an application with event streams. The rule also reports a warning when one code is created with two kinds, inside functions or against its declaration, including in an alias.

**DOV402 — Error code not constant** (warning). A `fault` error created inside a function has a code that is not a constant, as in `fault.Invalid("field_"+name+"_empty", "…")`, or a kind that is not a constant. A constant of type `fault.Kind` whose value is one of the kinds counts as a constant kind, such as `fault.KindConflict` or a constant of the module declared from it. A constant whose value is none of the kinds, as in `fault.Kind(200)`, is reported. Clients cannot rely on such a code, and no endpoint documents it. Declare one error per problem and name the field with `WithField`:

```go
var ErrFieldEmpty = fault.Invalid("field_empty", "A required field is empty.")

func check(name, value string) error {
	if value == "" {
		return ErrFieldEmpty.WithField(name, "is required")
	}
	return nil
}
```

A helper may receive the code as a parameter, as in `func invalid(code, msg string) error`. The rule then checks the calls of the helper. Each call must pass a constant code, and each code passed is documented on the endpoints that make the call. A package-level variable whose value is a call of such a helper, as in `var ErrLocked = conflict("note_locked", "Locked.")`, declares the error, as a direct call of `fault.Conflict` would. If the helper can create the error in more than one way, with two kinds or two messages, the variable declares no error. The rule then reports the error with DOV400, as one created in the initializer of the variable. The endpoints that return the variable still document its code. A helper may create the error with a constant kind in one place and with a kind parameter in another, as in `if kind == 0 { return fault.Conflict(code, "C.") }`. A call that passes a kind that is not a constant then documents its code with the constant kind, and the warning about that kind says so. The code parameter may have a string type of the application, as in `type Code string`, when the helper converts it with `string(code)`. A call through a method of an interface or of a type parameter counts as a call of each implementation in the layers.

A helper may also pass its code on to another helper, as in `func locked(code string) error { return conflict(code, "Locked.") }`. It is then a helper too, and the rule checks its calls instead. A package-level variable whose value is a call of it declares the error, as with the helper that it calls. When the helper also creates the error itself, the variable declares that error. Otherwise, as with a direct helper, the variable declares no error when the helper reaches it in more than one way, with two kinds or two messages. This works through any number of helpers, and for helpers that call each other. The kind and the message can be constants at any call of the chain, or parameters passed on in the same way. In helpers that call each other, a kind or a message that a call inside the cycle sets is also followed back to the helpers of the cycle before that call. A call of those helpers then reports each additional kind with DOV401. When a call inside a function gives no constant kind, its code is documented with the kind that the cycle sets, and the warning about that kind says so. A message that is not a constant at such a call takes the constant message that the cycle sets with the same kind. These kinds and messages do not change what a package-level variable declares. A kind is reported against its declaration. When the variable declares no error, a kind is added only to a code for which the rule already finds an error at the variable. The same holds for a call inside a larger initializer, as in `var errs = []error{locked("note_x")}`. This also holds when the code of the variable is invalid or already declared, or when its kind is not a constant. A call of a helper to itself is not followed in this way, even when it moves the code to another parameter, since such a call usually fills in a default. The rule does not read conditions, so a call in another function of the cycle that only fills in a default is followed too. To fill in a default, let the helper call itself, as in `func ofKind(kind fault.Kind, code string) error`, whose body starts with `if kind == 0 { return ofKind(fault.KindConflict, code) }`. A call that passes an empty code to a helper that only passes its code on, and does not create the error itself, documents no code, since such a helper often replaces an empty code with a default. When the analyzer follows no call of a helper, the rule reports one warning for each of its code parameters. This happens when no function of the layers calls the helper, or when every call goes through a function value. In a chain, it reports only the outermost helper. When the helpers only call each other, it reports each helper of the cycle that creates the error itself. A function that assigns its code parameter anywhere in its body does not pass its code on: the code that it passes is not a constant. A code passed on to a helper that assigns its code parameter is not followed either. When a helper already creates the error with a kind and a constant message, a call that only adds another message for that kind is not followed, since the endpoints keep the first message of a code.

**DOV403 — Call not followed** (warning). A function that an endpoint reaches calls a function value, and the analyzer cannot tell which functions the value holds. The errors of that call are not documented. The analyzer follows these values:

- functions passed as arguments, at the call that passes them;
- functions stored in a package-level variable, as in a table of validators, or in a struct field, when the layers store them as named functions or function literals. Every function stored there counts for every call that reads the variable or the field, also through a local variable, as in `h, ok := checks[name]`;
- the receiver of a method of a function type, as in `func (f CheckFunc) Check(id int64) error { return f(id) }`, at the code that converts or names the function;
- calls through a type parameter, at the code that instantiates the generic function or type.

The rule reports a value set outside the layers, for example by `main`, a function registered by a parameter of a function that only `main` calls, and a method of a generic interface called inside generic code. It does not report values whose type returns no error. If the call returns declared errors anyway, list their codes on the statement. An empty `//dovela:returns` states that the call returns no documented error:

```go
//dovela:returns cuit_invalid customer_duplicated
if err := s.OnSave(ctx, c); err != nil {
	return err
}
```

**DOV404 — Unreached error** (warning). Code of the layers returns a declared error, but no endpoint and no use case reaches that code, so no endpoint documents the error. Often the error is lost on the way, behind a call that DOV403 reports. The rule does not report errors that no code of the layers returns. A package-level variable that is another error, as in `var ErrMissing = domain.ErrNotFound` or `var ErrMissing = fmt.Errorf("notes: %w", domain.ErrNotFound)`, stands for that error. When the format has several `%w` verbs, the variable stands for the error of the first one. When code assigns the variable again, as in `ErrMissing = domain.ErrGone` in `init`, the variable keeps errors as described next. An error kept in a package-level variable or in a struct field whose type holds errors, as in `var byCode = map[int]error{1: ErrTooBig}`, `s.err = ErrTooBig` or `&Store{err: ErrTooBig}`, also in the initializer of a package-level variable, counts for every read of the variable or the field, as the functions of a table do (DOV403). A comparison, as in `errors.Is(err, s.err)`, and a loop that only compares the values of a table are not reads. The target of `errors.As`, as in `errors.As(err, &s.fe)`, is not a read either. The analyzer does not follow errors kept in other places, such as a local map, a field of type `any` or the key of a map. When code only stores the error, the warning says so: no code returns it from the variable or the field, or the analyzer does not follow the place where it is kept. Return the error variable itself, or list its code with `//dovela:returns` on the statement that returns the stored error. If only a scheduled task, a job or a consumer function returns the error, mark its declaration with `//dovela:unreached` and write the reason:

```go
// ErrBatchLocked is returned by the nightly import only.
//dovela:unreached the import task runs it; no endpoint does
var ErrBatchLocked = fault.Conflict("batch_locked", "Another import is running.")
```

**DOV405 — Invalid error extension.** A constant name or value given to `WithExtension` breaks its rules, so the runtime leaves the extension out of the problem document. It has one of these problems:

- The name is not in snake_case, or it has more than 60 bytes. A valid name starts with a lower-case letter and continues with lower-case letters, digits and `_`, as in `legacy_code`.
- The value is not valid UTF-8, or it has more than 256 bytes.

The rule reports an error, because the extension can never reach the client. Names and values that are not constants are not checked: the runtime leaves out those that break the rules and logs their names at `DEBUG` level ([error extensions](CONVENTIONS.md#error-extensions)).

## Data

**DOV500 — Unit of work bypassed.** An outbound adapter queries a `*gorm.DB` without `gormdovela.Conn(ctx, db)`. The query would ignore the request's transaction, and a simulation would write real data.

Helper functions can take the handle as a parameter and build on it. In `filter(gormdovela.Conn(ctx, r.db), f).Count(&n)`, the result of `filter` is safe when every `*gorm.DB` that it returns is built from its parameters. The same applies to helpers that return more than one value, as in `q, err := conditional(gormdovela.Conn(ctx, r.db), v)`, and to methods that start the query, as in `r.conn(ctx)`.

With `database/sql`, in modules that import `contrib/sqldovela`, the rule also rejects two things. The first is a call to a statement method of `*sql.DB`: `ExecContext`, `QueryContext`, `QueryRowContext`, `PrepareContext`, their short forms, `Begin`, `BeginTx` or `Conn`. The second is passing a `*sql.DB` to an interface with query methods, as in sqlc's `queries.New(r.db)`. Start with `sqldovela.Conn(ctx, r.db)` instead.

The context passed to `Conn`, `WithinTx` or `TxManager.WithinTx` must be the request's context, or a context derived from it, such as `context.WithTimeout(ctx, d)` or `context.WithoutCancel(ctx)`. The context selects the transaction. For this reason, a call with `context.Background()`, `context.TODO()`, or a context stored in a field or a global variable runs outside the transaction.

The rule also follows the handle into calls. It reports passing the raw `r.db` to a helper, to a function literal or to `gorm.G[T]`. A variable stays safe only while it holds a safe handle. For example, the rule reports `q = r.db` after `q := gormdovela.Conn(ctx, r.db)`. This must hold on every path that leads to the query. If only one branch of an `if` assigns the safe handle, the rule reports the code that follows. Methods that a struct gets by embedding `*gorm.DB` or `*sql.DB` count as methods of the handle. A helper that takes a `*sql.DB` cannot get the request's transaction. From an adapter, pass `sqldovela.Conn(ctx, r.db)` to a helper that takes `sqldovela.Querier` instead.

GORM calls a hook of a model with the handle of the statement that runs the hook. The hooks are the methods `BeforeSave`, `AfterSave`, `BeforeCreate`, `AfterCreate`, `BeforeUpdate`, `AfterUpdate`, `BeforeDelete`, `AfterDelete` and `AfterFind` of the form `func(*gorm.DB) error`. The statement is checked where it starts, so the rule does not report a hook that queries its parameter. Releases before v1.3.0 reported it. The rule still reports a hook that queries another handle, a hook that assigns a raw handle to its parameter, and code that calls a hook with a raw handle. A method that a hook passes its handle to is checked like any other method of the adapter, so keep the queries in the hook itself.

The GORM part of the rule applies to modules that use GORM, which means that a layer imports `gorm.io/gorm` or the outbound layer has GORM models. The `database/sql` part applies to modules that import `contrib/sqldovela`. Simulations stay disabled while any adapter has this problem. With `simulation.disabled`, the rule is not checked at all. Set it only if you do not want simulations.

**DOV501 — Database queried outside the outbound layer** (warning). Code of the domain, ports, application or inbound layer does what DOV500 reports in an outbound adapter. It queries a `*gorm.DB` or a `*sql.DB` without `Conn(ctx, db)`, or it calls `Conn`, `WithinTx` or `TxManager.WithinTx` with a context that is not the request's. An example is a use case that holds the handle and calls `s.db.Create(&order)`. The detection is the same as in DOV500, and so are its conditions: the GORM part applies to modules that use GORM, and the `database/sql` part applies to modules that import `contrib/sqldovela`. Release v1.3.0 added this rule.

A handle that starts at `gormdovela.Conn(ctx, db)` or `sqldovela.Conn(ctx, db)` with the request's context joins the unit of work, so the rule does not report it in any layer. The rule does not report a handle that a function or a method takes as a parameter, because the caller answers for that handle. Examples are a scope such as `func (f NoteFilter) Scope(db *gorm.DB) *gorm.DB`, a `GormValue` method, and a GORM hook of a model such as `BeforeCreate(tx *gorm.DB)`. The caller is reported where it passes a handle that does not start at `Conn`. DOV500 is stricter on this point: in an outbound adapter, only a function that is not a method and a GORM hook may trust their parameter.

The rule does not report a call of `DB()` on a `*gorm.DB` either, because that call runs nothing. A health check can take the `*sql.DB` this way and ping it. In a module that imports `contrib/sqldovela`, a statement on that `*sql.DB` is reported like any other. In a module without it, the rule reports the call of `DB()` when the same function runs a statement on its result, and it does not follow the `*sql.DB` any further.

The rule is a warning, and it does not turn simulations off. It cannot prove that the reported code writes data, or that an endpoint reaches it. A simulation does not roll back what such code writes, so the docs console shows a notice. The overview page lists every place that DOV501 and DOV502 report. The page of an endpoint lists the places that the endpoint reaches through the calls that the analyzer follows, at most ten of them. The result of a simulation of such an endpoint carries a warning when the request reached the handler. These places are also in the manifest, in `simulation.warnings` and in `simulation_warnings` of each endpoint.

No directive silences the rule. Move the query to an outbound adapter behind a port and start it with `Conn(ctx, db)`. The adapter also documents the tables of the query, which code of another layer does not. To keep a simulation away from one endpoint, mark its handler with `//dovela:nosimulate`. With `simulation.disabled`, the rule is not checked.

**DOV502 — Database handle that the unit of work does not cover** (warning). Code of the layers runs a statement on a `*sqlx.DB`, a `*pgxpool.Pool` or a `*pgx.Conn`. The unit of work of a request is a transaction of a `*gorm.DB` or of a `*sql.DB`. A statement on one of these other handles takes a connection of its own, so it never joins that transaction. A use case does not roll it back, and neither does a simulation. The run-time guard of simulations does not see a pgx pool either. The rule applies to the modules that have a unit of work, which are the modules that use GORM or import `contrib/sqldovela`. It checks every layer. Release v1.3.0 added this rule.

The rule reports a call of these methods:

- `*sqlx.DB`: `Get`, `Select`, `Queryx`, `QueryRowx`, `MustExec`, `NamedExec`, `NamedQuery`, `Preparex`, `PrepareNamed` and their `Context` forms, `Beginx`, `BeginTxx`, `MustBegin`, `MustBeginTx` and `Connx`. The methods that sqlx gets from the `*sql.DB` inside it, such as `ExecContext` and `BeginTx`, are left to DOV500 and DOV501.
- `*pgxpool.Pool`: `Exec`, `Query`, `QueryRow`, `SendBatch`, `Begin`, `BeginTx`, `CopyFrom`, `Acquire`, `AcquireFunc` and `AcquireAllIdle`.
- `*pgx.Conn`: `Exec`, `Query`, `QueryRow`, `SendBatch`, `Begin`, `BeginTx`, `CopyFrom` and `Prepare`.

It also reports such a handle that is passed to a function of the layers, when that function is not a method and runs a statement on the handle that it receives. Inside that function nothing is reported, because the caller answers for the handle. The same holds for the parameter of a function literal, such as the `AfterConnect` callback of a pgx pool, and for a local variable that only holds such a parameter. A method that receives a handle is reported at its own statement instead. Methods that run nothing, such as `Ping`, `Stat`, `Close` and `Config`, are not reported.

The rule also reports a handle that is passed as an argument to a parameter of an interface type with one of the methods above. The code behind the interface runs its statements on that handle. Examples are `queries.New(r.pool)` with the `DBTX` interface of sqlc, and the package functions of sqlx, such as `sqlx.GetContext(ctx, r.db, ...)`. For a `*sqlx.DB`, an interface with a statement method of `*sql.DB` counts too.

The rule has limits. It does not report a constructor that only stores the handle. It does not report a constructor that receives the handle as a parameter and passes it to generated queries either, as in `func NewStore(pool *pgxpool.Pool) *Store { return &Store{q: queries.New(pool)} }`. The pool comes from the code that starts the application, which is usually outside the layers, so the rule does not see the statements that such a type runs. The rule does not report a handle that becomes an interface value in an assignment, a struct literal or a `return` statement.

Like DOV501, the rule does not turn simulations off, and the docs console shows the same notice. No directive silences it. To join the unit of work, a statement must run on the `*sql.DB` or the `*gorm.DB` of the application, through `sqldovela.Conn(ctx, db)` or `gormdovela.Conn(ctx, db)`. Neither function accepts a sqlx or pgx handle. With sqlx, pass the `*sql.DB` inside the handle, as in `sqldovela.Conn(ctx, db.DB)`. A pgx pool has no such way, so mark an endpoint that is meant to use the pool with `//dovela:nosimulate`. With `simulation.disabled`, the rule is not checked. That setting also turns off DOV500 and DOV501, so set it only if you do not want simulations.

## Documentation

**DOV600 — Undocumented exported symbol** (warning). An exported type of a layer has no doc comment.

## Security

These rules look for common security mistakes. They are heuristics, so they produce warnings. Each rule has a directive that records your decision that a reported case is acceptable. Write the reason next to the directive.

**DOV700 — Object-level authorization not checked** (warning). An endpoint accepts bearer tokens (`bearer` or `apikey bearer`) and has path parameters, as in `GET /orders/{id}`. However, nothing that the endpoint reaches reads the caller. No function along its flow uses `dovela.PrincipalFrom` or a `dovela.Principal`. The flow includes the handler, the use cases and adapters that it calls, and every implementation reached through ports. As a result, anyone with a valid token can read or change any order by guessing IDs. This problem is called broken object-level authorization, or IDOR. Load the resource by its ID *and* its owner, and answer 404 when the resource does not belong to the caller. See [Object-level authorization](AUTHENTICATION.md#object-level-authorization). If every authenticated caller may access every resource, as in a shared catalog, mark the handler with `//dovela:shared`. The rule does not report endpoints that accept only API keys, because an API key identifies a trusted service rather than a user. It does not report public endpoints either. A call into a module package outside the layers counts as reading the caller when that package imports the `dovela` package, because the analyzer does not read the code of that package.

An endpoint without path parameters can address a resource too, as in `GET /orders?customer_id=7`, or in a `POST /transfers` whose body has an `account_id`. Since release v1.3.0, the rule also checks such an endpoint. It reads the query parameters and the top-level fields of the JSON body. These include the fields of embedded structs that `encoding/json` reads, so a field that a field of an outer struct hides is not one of them. A field of the body counts by its JSON name or by its Go name. A name counts when its last word is `id`, `ids`, `uuid` or `uuids`, as in `customer_id`, `accountID` or `order-uuid`. It does not count when the word before is `after`, `before`, `since`, `until`, `last`, `first`, `max`, `min`, `start`, `end`, `cursor`, `page`, `request`, `trace`, `span` or `correlation`, because such a name is a position in a list or a tracing value. In the body, a name does not count either when the word before is `tax`, `vat`, `fiscal`, `national`, `passport`, `external`, `legacy` or `idempotency`, as in `tax_id` and `external_id`. Such a field holds the identifier that another system or an authority gave, which is data of the resource and not the address of one. In the query the same names count, because `GET /customers?external_id=` looks a resource up. A boolean and a decimal number are never identifiers, so a boolean `include_ids` does not count. The rule does not read the fields of nested structs, uploads, or a body that is not a struct. The warning names the inputs, as in `GET /orders addresses a resource by the query parameter customer_id but never checks who the caller is`. An endpoint with path parameters is reported as before, by its path parameters only.

Since the same release, a check whose results are all thrown away does not count as reading the caller. Examples are `_ = s.authz.Check(ctx, id)`, the statement `s.authz.Check(ctx, id)` alone when `Check` returns an error, and the same call after `go` or `defer`. Nothing decides on the result of such a call, so the rule does not follow it. A call that keeps a result still counts, as in `u, _ := s.current(ctx)`, because the value that is kept can carry the caller. A call of a function without results also counts, because such a function can stop the request with a panic. Two more calls count although their results are dropped, because their work is kept: a call of a method that returns its receiver, as a query builder does in `q.Mine(ctx)`, and a call that gets the address of a value to fill, as in `_ = load(ctx, &sub)`. A direct use of `dovela.PrincipalFrom` or of a `dovela.Principal` in the function itself always counts. To fix the warning, use the result of the check.

**DOV701 — SQL built from text** (warning). The rule reports SQL text that is built from values that are not constants. The text can be built by concatenation, by formatting (`fmt.Sprintf`), by joining (`strings.Join`), or by writing into a `strings.Builder` or `bytes.Buffer`. The rule checks the SQL text passed to these APIs:

- `database/sql`: `Query`, `QueryRow`, `Exec`, `Prepare` and their `Context` forms, on `*sql.DB`, `*sql.Tx`, `*sql.Conn` and on query interfaces such as `sqldovela.Querier` or sqlc's `DBTX`.
- sqlx and pgx: the methods that run or prepare a statement, and `Queue` of a pgx `Batch`. For sqlx, also the package functions `sqlx.Get`, `sqlx.Select`, `sqlx.NamedExec`, `sqlx.NamedQuery`, `sqlx.MustExec` and their `Context` forms, `sqlx.In`, `sqlx.Named`, `sqlx.Rebind`, `sqlx.BindNamed`, `sqlx.Preparex` and `sqlx.PreparexContext`, and the methods `Rebind` and `BindNamed`. For `Prepare` of pgx, the rule checks the SQL and not the name of the statement.
- GORM: `Raw`, `Exec`, `Where`, `Or`, `Not`, `Order`, `Group`, `Having`, `Select`, `Joins`, `InnerJoins`, `Distinct`, `Table` and `Pluck`, when the argument is a string. Also `gorm.Expr`, `Exec` of the generics API (`gorm.G`), where the text is the argument after the context, and the inline conditions described below.
- squirrel (`github.com/Masterminds/squirrel`): every argument of `Select`, `Columns`, `OrderBy`, `GroupBy`, `Options`, `ConcatExpr`, `Case` and `When`, the first argument of `Expr`, `Insert`, `Replace`, `Update`, `Delete`, `From`, `Into`, `Table`, `Join`, `LeftJoin`, `RightJoin`, `InnerJoin`, `CrossJoin`, `JoinClause`, `Where`, `Having`, `Column`, `OrderByClause`, `Prefix`, `Suffix`, `Set` and `Else`, and the second argument of `Alias` and `FromSelect`.
- goqu (`github.com/doug-martin/goqu`): `goqu.L` and `goqu.Literal`.

The rule checks only the arguments of a string type. A condition given as a map or a struct, such as `Where(map[string]any{...})` or `sq.Eq{...}`, is never reported. A method of these APIs that is called as a method expression, as in `(*sql.DB).ExecContext(db, ctx, text)`, is checked in the same way. The rule does not know other query builders. It does not follow a list that is passed with `...`, as in `OrderBy(parts...)`, or SQL text that is written in a struct literal, such as the `clause.Expr` of GORM. Release v1.3.0 added squirrel, goqu, the package functions of sqlx, `Queue`, `gorm.Expr`, the generics API of GORM, the inline conditions and the check of the callers described below.

SQL built this way allows SQL injection. Keep the SQL constant and pass the values as arguments, with `?` or `$1` placeholders. The rule follows the local variables of the function, so it does not report common patterns. Examples are `q += " AND author = ?"` for an optional filter, placeholders built with `strconv.Itoa` or `strings.Repeat`, and numbers formatted with `%d`. A package-level variable counts as a constant when it is not exported, its declaration gives it constants (a text, a list or a map of them) and its package never changes it, as in `var noteColumns = "id, title"`. Inside a function, the rule does not report text that the function receives as a parameter, because the origin of that text is not visible there. The rule checks that text where the function is called, as described below. What the function adds to such a parameter is checked like any other part, so `q += " AND " + col` is reported when `col` is not a constant. An assignment that adds text after the parameter, as in `q = q + " LIMIT 10"` or `q = fmt.Sprintf("%s LIMIT %d", q, n)`, is read in the same way as `q += " LIMIT 10"`. Sometimes only identifiers from a fixed allowlist go into the text, such as a sort column. In that case, mark the statement or the whole function with `//dovela:trustedsql` and write the reason. Place the directive on the line above the statement or at the end of its line:

```go
// The column is one of sortColumns, checked above.
//dovela:trustedsql
rows, err := q.QueryContext(ctx, "SELECT id, title FROM books ORDER BY "+column)
```

The line above an `if`, `switch` or `for` covers every call in its header, even when the header spans several lines. It does not cover the body. The rule also follows the helper functions of the layers that return the SQL text, and checks them as if their code were written at the call. An argument that the helper adds to the text, by concatenation, formatting or joining, must be safe at the call, as it would be inline. For example, `where(column)` with `func where(c string) string { return "WHERE " + c }` is reported, while `where("id = 1")` is not. A helper with a named result and a bare `return` is checked the same way. Mark the helper with `//dovela:trustedsql` when its parts are trusted, or mark the statement that calls it.

The rule also checks the calls of the functions that run the text they receive. A function of the layers may pass one of its string parameters, or text made from it, to one of the APIs above. The rule then checks that parameter at each call of the function, and reports a call that builds the text. For example, `s.exec(ctx, "DELETE FROM notes WHERE owner = '"+owner+"'")` is reported when the method `exec` only calls `ExecContext` with the text. The rule follows a function that calls another such function, also when the functions call each other. A function may copy the text with another call before it runs it, as in `q = strings.TrimSpace(q)` or `text := db.Rebind(q)`. The rule takes the result of such a call as text made from its arguments. It also follows a call through an interface: for a method of a port, every implementation in the layers counts. A caller that passes on text that it received is not reported, and its own parameter is checked at its callers. The rule does not follow calls of function values, or text that is stored in a struct field and run later. It does not follow the text in a parameter of another type either: `[]string`, `...string`, `[]byte`, `*string`, a struct, or `any`, except for the inline conditions described below.

A function may also build a statement around the text that it receives, as in `sqlBase + rest` or `"SELECT CASE WHEN EXISTS (" + q + ") THEN 1 ELSE 0 END"`, by concatenation, formatting, joining or a builder. When string parameters are the only parts that are not constant, the rule does not report the function. It checks the text of those parameters at each call, and there it is stricter than for text that is only passed on: the argument must be made of constants and numbers. A field such as `in.Sort` or the result of an unknown call is reported at the call, even when the caller concatenates nothing. A caller that passes on its own parameter is checked at its own callers.

```go
const sqlBase = "SELECT id, title FROM books"

type BookRepo struct{ db *sql.DB }

// list is not reported: its callers answer for rest.
func (r *BookRepo) list(ctx context.Context, rest string, args ...any) (*sql.Rows, error) {
	return r.db.QueryContext(ctx, sqlBase+rest, args...)
}

func (r *BookRepo) ByID(ctx context.Context, id int64) (*sql.Rows, error) {
	return r.list(ctx, " WHERE id = ?", id) // not reported
}

func (r *BookRepo) Sorted(ctx context.Context, order string) (*sql.Rows, error) {
	return r.list(ctx, " ORDER BY "+order) // checked at the calls of Sorted
}

type BookFilter struct{ Where string }

func (r *BookRepo) Search(ctx context.Context, f BookFilter) (*sql.Rows, error) {
	return r.list(ctx, f.Where) // reported
}
```

The function itself is still reported when its calls cannot answer for the text: when no other function of the layers calls it, when it is used as a function value, or when a call gives it the results of another call, as in `f(g())`. It is also reported when another part is not constant, such as a field of the receiver. The value of a package-level variable counts as a caller. Before v1.3.1, the rule reported the function in every case, except when it added constant text after the parameter with an assignment. That form, `q = q + " LIMIT 10"`, keeps its check: the callers are reported only when they build the text.

The rule checks the value of a package-level variable like the body of a function. This covers the function literals in a table of resources, as in `var customers = &resource{Validate: func(...) error { ... }}`. Mark a statement inside the literal, or the whole variable in its doc comment, with `//dovela:trustedsql`. Before v1.3.2, the rule did not read these values, so it did not report text that they built.

A function marked with `//dovela:trustedsql` answers for the text that it runs. The rule checks neither the body of the function nor the text that its callers pass to it. Mark a function only when every caller passes trusted text. The same holds for the statement that runs the text inside the function: when that statement is marked, the callers are not checked.

GORM takes inline conditions after the first argument of `First`, `Take`, `Last`, `Find`, `Delete`, `FirstOrInit` and `FirstOrCreate`, and after the name of the association in `Preload`. GORM runs a value of type `string` in that place as SQL text, unless the text is a number. So `db.First(&user, id)` with a string `id` runs the value of `id` as a condition. In that place, the rule reports every string that is not made of constants and numbers, even when nothing is concatenated: a parameter, a field such as `in.ID`, or the result of a call. Pass the key with a placeholder, as in `db.First(&user, "id = ?", id)`. GORM binds integers, values of a named string type and lists as keys, so the rule does not report them. If the text is trusted, mark the statement with `//dovela:trustedsql`.

When other arguments follow the string, as in `db.Find(&notes, where, value)`, the string is the text of a condition with its values. The rule checks it like any other SQL text, so only a text that the function builds is reported. A value of type `any` can also hold a string. The rule reports a string that the function converts or assigns to such a value, as in `db.First(&user, any(id))`. It also follows a parameter of type `any` that reaches this place, as in a repository with `func (r *Repo) Get(id any)` that calls `r.db.First(&user, id)`, and reports the calls that pass a string to it. The rule cannot know what another value of type `any` holds, such as a field or the result of a call.

**DOV702 — Secret in a response** (warning). A field of a type that a handler returns has a name that looks like a secret, so every response sends that field to the client. The search follows nested structs, pointers, slices, maps and embedded structs. It checks both the Go name and the JSON name. The rule skips fields tagged `json:"-"`, fields that do not hold text, bytes or an integer, such as boolean fields (`HasPassword`), fields whose type encodes itself (`MarshalJSON`, `MarshalText`), and fields of types declared outside the layers. Remove the field from the response type, or tag it with `json:"-"`. Sometimes the client must receive the field, such as the token that a login endpoint issues. In that case, mark the field with `//dovela:public`, either in its doc comment or at the end of its line.

**DOV703 — Secret in a log** (warning). A logging call writes a value whose name looks like a secret. The rule checks calls to `log/slog` (`slog.Info`, `Logger.ErrorContext`, `slog.String`, `slog.Any`... and `With`, `Group`), and calls to the `Print`, `Fatal` and `Panic` functions of `log`. It also checks every function and method of zap (`go.uber.org/zap`), zerolog (`github.com/rs/zerolog` and its `log` package) and logrus (`github.com/sirupsen/logrus`). Finally, it checks `fmt.Print`, `fmt.Printf` and `fmt.Println`, and `fmt.Fprint`, `fmt.Fprintf` and `fmt.Fprintln` when the writer is `os.Stdout` or `os.Stderr`, because the standard output of a server is a log. It does not check `fmt.Sprintf` or a write to another writer. The value can be a variable or a field (`password`, `req.Token`). It can also be a value logged under a key with such a name (`slog.Info("login", "api_key", k)`, `zap.String("password", p)`), or under such a key of a map literal (`logrus.Fields{"token": t}`). A value with such a name inside a map literal is reported under any key. The rule does not report constants (a `"***"` placeholder) or booleans. It does not report a value whose type chooses how the logger writes it either: for `log/slog` and `log`, a type that implements `slog.LogValuer`, and for the other loggers, a type with one of the methods of the table below. Log a redacted form of the value, or leave the value out. If the value is not a secret, mark the statement or the function with `//dovela:logsafe`. As with DOV701, the line above an `if`, `switch` or `for` covers the calls in its header. The rule also reports a logged input field bound with `cookie:"name"`, whatever its name, because cookies usually carry credentials. The same holds for a field bound with `header:"Cookie"`, which holds every cookie of the host.

The rule also looks into the type of each logged value. It reports a value whose type has a field with a Go name or a JSON name that looks like a secret, as in `slog.Info("login", "user", user)` when the type of `user` has a `Password` field. The search follows pointers, slices, arrays, map values, and nested and embedded structs. It checks the fields that hold text, bytes or an integer, and only the fields of types declared in the layers. It also searches the values of a map literal, as in `logrus.Fields{"user": user}`. The rule reports one warning for each logged value, and the warning names the fields. A field that is bound to a cookie counts like a field with such a name, so logging the whole input of a handler is reported. The search stops at an interface value, such as an `error` or an `any`, because its type is not known. An argument that the logger takes as an interface with methods, as in `zap.Error(err)`, `zap.Stringer("user", u)` or `zap.Object("user", u)`, is never reported.

The search also stops at a type that chooses how it is written, but only when the logger at hand calls the method. The analyzer does not know the handler or the formatter of a logger. For this reason, a method counts only when every way that the logger can write the value uses it:

| Logging call | Methods that stop the search |
|---|---|
| `log/slog` | `LogValue`, `MarshalText` or `Error` on the logged value itself. At any depth, a type that has both `MarshalJSON` or `MarshalText`, and `String`, `Error` or `Format`. |
| `log`, `fmt.Print*`, `fmt.Fprint*`, and the functions of zap, zerolog and logrus that format their arguments like `Print` or `Printf` (`Infof`, `Msgf`, `Print`...) | `String`, `Error` or `Format`. With the verb `%#v`, only `Format` or `GoString`. With a verb other than `%v`, `%s`, `%x`, `%X` and `%q`, only `Format`. Below an unexported field, no method: package `fmt` prints such a field as it is. |
| zap: `zap.Any` and the other field functions, and the key-value arguments of the `SugaredLogger` (`Infow`, `With`) | `MarshalLogObject`, `MarshalLogArray`, `Error` or `String` on the logged value itself. At any depth, `MarshalJSON` or `MarshalText`. |
| `zap.Reflect` | `MarshalJSON` or `MarshalText`. |
| zerolog: `Interface` and the other functions | `MarshalZerologObject` on the logged value itself. At any depth, `MarshalJSON` or `MarshalText`. |
| logrus: `WithField` and the values of `WithFields` | `Error` on the logged value itself. At any depth, a type that has both `MarshalJSON` or `MarshalText`, and `String`, `Error` or `Format`. |

For example, a `String` method hides a struct from `fmt.Println`, but not from `slog`, because the JSON handler of `slog` writes the fields. A `LogValue` method hides a struct from `slog`, but not from `zap.Any` or `fmt.Println`. A method with a pointer receiver does not count for a value that is logged without its address. A `MarshalJSON` method on the type of a field hides the field from `zap.Any`, but not from `fmt.Println` or `slog`: package `fmt` does not call it, and the text handler of `slog` writes a field with package `fmt`. The rule reads the verbs of a format when the format is a constant, and takes `%v` for any other format. It does not report a value that is only printed with `%T`. Package `fmt` prints the address of a pointer that it finds inside a value, so for the calls that only format, the search does not go through such a pointer. It follows the pointer that is itself the logged value, as in `fmt.Println(&user)`. `encoding/json` follows every pointer. The field functions of zap and zerolog write a value with `encoding/json`, which leaves out unexported fields and fields tagged `json:"-"`, so the rule does not report those fields for them. For the other calls of the table, every field counts. When one method is enough for the logger and the type of the value can have methods, the hint of the warning names it. The rule cannot know a custom `slog.Handler`, a custom zap encoder or a logrus hook, which may write a value in another way.

The rule sees only the direct calls of these loggers. It does not follow a function or an interface of the application that wraps a logger, as in a logger behind a port. It does not see a secret that is formatted into the message, as in `slog.Info(fmt.Sprintf("login %+v", user))` or `slog.Info("failed with " + password)`. It does not follow a map that is held in a variable, a list of arguments passed with `...`, `os.Stdout` held in a variable, or the builtin `println`.

Sometimes a field has such a name and is not a secret. Mark the field with `//dovela:logsafe`, in its doc comment or at the end of its line. The search then leaves the field out in every logging call. Release v1.3.0 added this use of the directive, and an older release ignores it on a field.

```go
type Part struct {
	Name string
	// PIN is the part identification number, which is printed on the label.
	PIN string //dovela:logsafe
}
```

**DOV704 — Cookie set on an idempotent endpoint** (warning). An endpoint that accepts an `Idempotency-Key` sets a cookie. A replayed response never carries `Set-Cookie` (see [IDEMPOTENCY.md](IDEMPOTENCY.md#the-client-contract)). A client that repeats the request with the same key therefore gets the stored response without the cookie. When the cookie holds a refresh token that the server has rotated, the client keeps the old token, and the next renewal fails or looks like a reuse. Release v1.3.0 added this rule.

The rule applies when `http.idempotency` is set in `dovela.json`, because that field is how a project states that it uses idempotency keys. It checks the endpoints that accept the key: `POST` and `PATCH` endpoints without `//dovela:noidempotency` that are neither an event stream nor a WebSocket. It reports an endpoint that declares the header with `//dovela:header Set-Cookie`. It also reports a handler that returns a `dovela.Response` when the handler, or a function of the inbound layer that it calls, writes the header. The rule finds the name `Set-Cookie` in three places: as a key of an `http.Header` or `map[string][]string` literal, as the first argument of `Set` or `Add` of an `http.Header`, and as the index of an assignment to an `http.Header`. The name must be a constant, in any letter case. The rule does not see a header that is written in another layer or under a name that is not a constant.

Mark the handler with `//dovela:noidempotency` and write the reason. The directive is also the fix: the endpoint then ignores the key, every request runs, and every response carries its cookie.

**DOV705 — Cookie endpoint open to cross-site requests** (warning). A public `POST` endpoint reads a cookie, takes no body and requires no header that proves where the request comes from. A page of another site can send such a request with a plain form, without a preflight, and the browser adds the user's cookies to it. This is cross-site request forgery. Release v1.3.0 added this rule.

The rule reports an endpoint when all of these conditions hold:

1. The method is `POST`. A page of another site cannot send `PUT`, `PATCH` or `DELETE` without a preflight. Dovela refuses the preflight for origins that the CORS settings do not allow, and it never allows credentials. `GET` and `HEAD` are not reported, because they should not change state.
2. The security is `none`. Every other scheme needs `Authorization` or the API key header, and both force a preflight.
3. The input reads a cookie, with `cookie:"name"` or `header:"Cookie"`.
4. The input has no body. A JSON body needs `Content-Type: application/json`, which forces a preflight. An [upload](CONVENTIONS.md#uploads) needs one of its declared types, and every such type forces a preflight except `text/plain`, which DOV117 reports.
5. No header input proves where the request comes from.
6. The handler has no `//dovela:csrfsafe`.

For condition 5, exactly two things prove where a request comes from:

- **A required custom header.** The field has the rule `required` and no `default`. A required header counts only when a browser never sends it by itself, a page cannot set it without a preflight, and no proxy in front of the application adds it. `X-Requested-With` and `X-CSRF-Token` are such headers. The table below lists the names that the analyzer knows and refuses. The table cannot be complete. A header that your own proxy adds to every request proves nothing either, so do not use one.
- **A required `Sec-Fetch-Site`.** The field is named `Sec-Fetch-Site`, and it has the rule `required`, no `default`, and a `oneof` rule whose values are all `same-origin` or `none`.

Any other `Sec-Fetch-Site` field proves nothing by itself. An optional field lets through every browser that does not send the header, because only the rule `required` is checked for an absent parameter. The value `same-site` admits sibling subdomains. A `default` makes the rule pass for a request without the header.

| Names that prove nothing (in any letter case) | Reason |
|---|---|
| `Accept`, `Accept-Language`, `Content-Language`, `Content-Type`, `Range` | A page may set them without a preflight. |
| `Accept-Charset`, `Accept-Encoding`, `Connection`, `Content-Length`, `Cookie`, `Cookie2`, `Date`, `DNT`, `Expect`, `Host`, `Keep-Alive`, `Origin`, `Referer`, `Set-Cookie`, `TE`, `Trailer`, `Transfer-Encoding`, `Upgrade`, `Via`, and every name that starts with `Sec-`, `Proxy-` or `Access-Control-` | The browser sets them, and a page cannot. |
| `User-Agent`, `Upgrade-Insecure-Requests`, `Cache-Control`, `Pragma`, `Priority`, `Save-Data`, `DPR`, `Width`, `Viewport-Width`, `Device-Memory`, `Downlink`, `ECT`, `RTT`, `If-Modified-Since`, `If-None-Match`, `If-Match`, `If-Unmodified-Since`, `If-Range`, `Authorization`, `Last-Event-ID`, `Ping-From`, `Ping-To` | A browser adds them by itself to a form post, a navigation or a ping. |
| `Forwarded`, `X-Real-IP`, `X-Request-ID`, `X-Correlation-ID`, `True-Client-IP`, `CDN-Loop`, `Traceparent`, `Tracestate`, `Baggage`, `B3`, `X-Cloud-Trace-Context`, and every name that starts with `X-Forwarded-`, `X-B3-`, `X-Amz` or `CF-` | Proxies add them. |

To fix the warning, require a custom header, as the recipe [Session renewal with a cookie](AUTHENTICATION.md#session-renewal-with-a-cookie) does:

```go
type SignOutInput struct {
	Session string `cookie:"__Host-refresh"`
	// Requested forces a preflight on a page of another origin.
	Requested string `header:"X-Requested-With" validate:"required"`
}
```

The directive `//dovela:csrfsafe` silences the rule. Write it in the doc comment of the handler, with the reason. It states that a request from a page of another site is acceptable on this endpoint, or that the application refuses such a request by other means. It accepts this: any site that the user visits can call the endpoint with the user's cookies. A forced sign-out can be acceptable. An endpoint that renews a session, or that changes data, is not. The `SameSite` attribute of the cookie is not enough to add the directive, because it does not stop a page on a sibling subdomain. The directive changes neither CORS nor the handling of the request.

```go
// SignOut clears the session cookie.
//
//dovela:route POST /api/v1/auth/sign-out
//dovela:security none
//dovela:csrfsafe a forced sign-out is harmless
```

The rule checks the declared input only. It does not see a header that the handler reads and checks in its own code, in a middleware or in the proxy. In that case, add the directive and name that check as the reason.

**DOV706 — Error text sent to the client** (warning). The text of an error goes into a part of a fault error that the client reads. The text of an error of a driver, of the standard library or of the client of another service is written for a log. It can name tables, hosts, files and queries. Release v1.3.0 added this rule.

The rule checks these places, in every function of the layers:

- the argument of `WithDetail`;
- the second argument of `WithField` and of `WithExtension`;
- the `Message` of a `fault.FieldError` literal;
- the message of `fault.New` and of the kind constructors, such as `fault.Invalid` and `fault.NotFound`.

In those places, it reports the following values:

- `err.Error()`, when the type of `err` is the interface `error`, another interface, or a type that is declared outside the module;
- `fmt.Sprint`, `fmt.Sprintf` or `fmt.Sprintln` with such a text or such an error among its arguments, unless the verb does not print the text, as with `%T` or `%d`;
- a concatenation with `+` and a function of package `strings` with such a text;
- a local variable that gets such a value with `=` or `+=`, followed through at most four variables.

```go
// Reported: the text of the driver goes to the client.
return domain.ErrPaymentFailed.WithDetail(err.Error())

// Not reported: the cause is logged and never sent.
return domain.ErrPaymentFailed.Wrap(err)
```

Send a fixed text, and keep the cause with `Wrap(err)`. The rule does not report the `Error()` of an error type that the module declares, because the application writes that text. For the same reason, it does not report an error that the module declares with a constant text, as in `var ErrISBN = errors.New("the ISBN is not valid")`. This holds for a package-level variable of a package of the layers that the code names directly, as in `domain.ErrISBN.Error()`, and `fmt.Errorf` with a constant as its only argument counts in the same way. The rule still reports the `Error()` of a value of type `error` that comes from anywhere else, such as the result of a function of the domain, because the analyzer does not know which error that value holds. If that text is written for the client, use `//dovela:public` as described below. The rule does not report the `Error()` of a `*fault.Error` either. Take care with that last case: the text of a `*fault.Error` holds its code, its message and its detail, and also the text of a cause set with `Wrap`. To copy the text of a fault error into another one, use its methods `Message()` and `Detail()` and not `Error()`.

This rule is a partial check. It follows the text inside one function. It does not follow a text that comes from a struct field, from the result of another function of the application, or from a parameter. It does not check the fields of a response body.

Sometimes the text is written for the client, as with a validation library whose messages are meant to be shown. Mark the statement or the whole function with `//dovela:public` and write the reason. The directive goes in the doc comment of the function, on the line above the statement or at the end of its line, as `//dovela:trustedsql` does. Release v1.3.0 added this use of the directive, and an older release ignores it there.

```go
// The messages of the validator are written for the user.
//dovela:public
return domain.ErrInvalidOrder.WithDetail(err.Error())
```

### Names that look like secrets

DOV702 and DOV703 split a name into words. For example, `APIKey`, `api_key`, `x-api-key` and `user.apiKey` all end in the words `api key`. The rules then compare the last words of the name with this list: `password`, `passwd`, `passphrase`, `pwd`, `password hash`, `pwd hash`, `secret`, `api key`, `private key`, `secret key`, `signing key`, `salt`, `otp`, `pin`, `ssn`, `card number`, `cvv`, `cvc`, `token`, `cookie` and `set cookie`. The word `token` does not count when it follows `page`, `next`, `prev`, `previous`, `continuation`, `cursor`, `sync`, `resume` or `csrf`. For this reason, `PasswordHash`, `client_secret` and `AccessToken` are treated as secrets, while `PasswordChangedAt`, `TokenType` and `next_page_token` are not.

## Build constraints

Dovela loads the layer packages in the same way as `go build` on the machine that runs it, without extra build tags. It loads the files of the default build for that operating system and architecture. It does not analyze files that are excluded by a `//go:build` line or by a name such as `store_linux.go`. The rules and the generated code cannot see the routes, ports, constructors and errors in those files. These files are also not part of the digest that `dovela check` compares, so editing them does not mark the generated code as out of date. A package with `x_linux.go` and `x_windows.go` could even produce different generated code on each platform.

Do not use build tags or operating-system-specific file names in the code of the layers. Move platform-specific code to a package outside the layers, and call that package from an outbound adapter. Run `dovela generate` and `dovela check` on the same platform as CI. DOV005 reports a warning for every excluded file in a layer package.
