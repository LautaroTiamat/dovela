# Validation

**English** · [Español](es/VALIDATION.md)

You can add a `validate` tag to input fields and to the fields of body types at any depth. This includes the elements of lists and arrays, the values of maps, recursive types such as a tree whose nodes hold their children, and anonymous structs. For example:

```go
type NewBookRequest struct {
	Title string   `json:"title" validate:"required,max=200"`
	ISBN  string   `json:"isbn"  validate:"required,pattern=^[0-9]{13}$"`
	Price int64    `json:"price_cents" validate:"min=1,max=10000000"`
	Tags  []string `json:"tags"  validate:"max=10"`
	Kind  string   `json:"kind"  validate:"oneof=paperback hardcover ebook"`
}
```

Dovela generates plain Go code for these checks. These checks use no reflection while a request is served. The only exception is checking whether a `required` struct or array that cannot be compared with `==` is zero. At build time, the analyzer checks every rule against the type of its field. If a rule cannot apply, `dovela generate` fails with DOV107. This includes numbers that do not fit the field, such as `max=300` on an `int8`, `min=1.5` on an `int`, or `Inf` on a float.

The same checks run for every way in which a handler receives input. This covers HTTP requests, calls made with `Server.Invoke` (gRPC, messaging, jobs) and the messages of a [WebSocket](REALTIME.md#websockets).

- [Rules](#rules)
- [Semantics](#semantics)
- [Strict JSON](#strict-json)
- [Error responses](#error-responses)
- [Validation and the OpenAPI document](#validation-and-the-openapi-document)
- [Business rules belong in the domain](#business-rules-belong-in-the-domain)

## Rules

| Rule | Applies to | Meaning |
|---|---|---|
| `required` | any type | The value must be present and not zero. This means a non-empty string, list or map, a non-nil pointer or `any`, a non-zero number, `true` for a boolean, a non-zero `time.Time`, or an array or struct in which at least one field or element is not zero. |
| `min=n` | numbers | The value is ≥ n. |
|  | strings | At least n characters (Unicode code points, not bytes). |
|  | lists, maps | At least n items. |
| `max=n` | numbers | The value is ≤ n. |
|  | strings | At most n characters. |
|  | lists, maps | At most n items. |
| `len=n` | strings, lists, maps | Exactly n characters or items. |
| `oneof=a b c` | strings, numbers | One of the values in the space-separated list. |
| `email` | strings | A plain e-mail address, such as `ana@example.com`, without a display name. |
| `url` | strings | An absolute `http` or `https` URL with a host. |
| `pattern=re` | strings | The value matches the RE2 regular expression. This must be the **last** rule, because everything after `pattern=` is read as the expression, including commas. Anchor the expression (`^…$`) to match the whole value. |

Separate rules with commas. `required`, `email` and `url` take no argument. The other rules need one. On strings, lists and maps, `min`, `max` and `len` take a non-negative integer. On numbers, the argument must fit the type of the field. Analysis fails for an unknown rule, for an empty rule (`required,,max=5`) and for a pattern that does not compile.

A rule on a list or a map applies to the collection itself, not to its elements. For example, `max=10` on a `[]string` allows at most 10 items. The elements are checked by the tags of their own type. For a list of structs, put the rules on the fields of the struct.

Some rules cannot apply to the type of the body field itself, as in ``Body Book `body:"" validate:"email"` ``. Such a rule is never checked. Analysis reports it as a warning and does not fail.

## Semantics

- **Optional values.** Rules other than `required` are skipped when a string, list or map is empty. For example, `validate:"email"` accepts a missing value and checks the value when it is present. Add `required` to make the field mandatory. Numbers are always checked, so `min=1` without `required` rejects `0`.
- **Pointers.** A nil pointer is accepted unless the field is `required`. When the pointer is set, the rules apply to the value it points to, even if that value is empty. For example, a `*string` that points to `""` fails `min=3`. Use pointers for optional numbers when `0` is a meaningful value.
- **Required numbers.** With `required`, the value `0` is rejected and reported once, as `required`. The other rules apply to every other value.
- **Parameters.** Path, query, header and cookie values are first converted to the type of the field. Integers must be decimal and fit the type. Floats must be finite. Booleans are read the way Go's `strconv.ParseBool` reads them (`true`, `false`, `1`, `0`…). Times use RFC 3339, or the form `2006-01-02` when the tag has the option `date`. Spaces around a number, boolean, time or date are ignored. A type with `UnmarshalText` reads the value as it was sent, and a value longer than 1024 bytes is refused. If a value cannot be converted, it is reported with the rule `type` (`must be an integer`), and the other rules of the field are not checked. An empty query, header or cookie value counts as missing, so its `default` applies. A cookie sent more than once with different values is reported with the rule `duplicate`. A query slice takes each repeated parameter (`?tag=a&tag=b`) and does not split values on commas, unless its tag has the option `comma`. A header slice reads a list header. The problems of an element are reported with an index, such as `tag[1]`. A `comma` list, a header list and a slice of types with `UnmarshalText` declare `max` or `len`. When a request sends more elements, the list is reported with that rule and no element is converted. [CONVENTIONS.md](CONVENTIONS.md#input) lists the binding tags, their options and their types.
- **One problem per field.** Each field reports only its first problem. This avoids a series of follow-up errors for the same field.
- **Lengths and database columns.** `min`, `max` and `len` count characters (code points). JSON Schema's `maxLength`, PostgreSQL's `varchar(n)` and MySQL's `utf8mb4` columns count in the same way. SQL Server's `NVARCHAR(n)` counts UTF-16 code units instead. A character outside the Basic Multilingual Plane, such as an emoji, takes two units. As a result, `max=200` accepts 200 emoji, which take 400 units. The insert into an `NVARCHAR(200)` column then fails with error 2628, and the client receives `500 internal_error`. On SQL Server, check the length again in the domain by adding up `utf16.RuneLen` for each character, and return a validation error. The project that `dovela new` creates does this for its titles.
- **All fields at once.** All the problems of the request, from the parameters and the body together, are returned in one `400 invalid_input` response. This lets a client fix everything in one round trip. A response lists the first 100 problems. A request with more problems is rejected in the same way. For example:

```json
{
  "type": "about:blank",
  "title": "Bad Request",
  "status": 400,
  "detail": "The request input is not valid.",
  "instance": "/api/v1/orders",
  "code": "invalid_input",
  "request_id": "8f2c4b1e9a7d3c60e5f1a2b4",
  "errors": [
    { "field": "title", "rule": "required", "message": "is required" },
    { "field": "items[2].quantity", "rule": "min", "message": "must be greater than or equal to 1" }
  ]
}
```

Messages are in English by default. With `APP_LANGUAGE=es`, they are written in Spanish. The values of `rule` and `field` never change.

Field paths use the JSON names of body fields, for example `items[2].quantity`, or `tags[blue].name` for a map value. For path, query and header values, they use the parameter name.

- **A body of `null`.** If a pointer body (`Body *NewBook` with `body:""`) receives the JSON literal `null`, the request is rejected with `body_required`, as with an empty body. The handler never receives a nil body.
- **Embedded structs.** The fields of an embedded struct are checked where `encoding/json` places them, which is in the outer object. This also works for unexported embedded structs. If the same field is promoted from two embedded structs at the same depth, the field is ambiguous and analysis fails. A body cannot embed a pointer to an unexported struct, because `encoding/json` cannot decode into it.

## Strict JSON

Before any rule runs, the body must be JSON that every parser reads in the same way. Dovela already rejects syntax errors, unknown fields, values of the wrong type, trailing data and an empty body. In addition, it rejects the following cases with `400 invalid_json`:

- **A name repeated in an object**, at any depth, such as `{"role":"user","role":"admin"}`. `encoding/json` keeps the last value, but other parsers keep the first. A gateway, a signature check or an audit log in front of the service could therefore see a different request from the one the handler sees. Names are compared after escapes are resolved (`"r\u006fle"` is `"role"`) and **ignoring case**. This is how `encoding/json` matches names to struct fields. For example, `{"role":"user","Role":"admin"}` would set `Role` to `"admin"`.
- **Invalid UTF-8** in a string, and **unpaired surrogate escapes** such as `"\ud800"`. `encoding/json` would replace them with `U+FFFD` without reporting it. [I-JSON, RFC 7493](https://www.rfc-editor.org/rfc/rfc7493) requires rejecting them.

The `detail` member describes what was found and where. For example:

```json
{ "status": 400, "code": "invalid_json", "detail": "The request body is not valid JSON for this operation. (duplicate name in an object at byte 15)" }
```

The other details are `syntax error at byte N`, `unexpected data after the JSON value` and `invalid UTF-8 or unpaired surrogate in a string at byte N`. Unknown fields and values of the wrong type are reported in `errors` instead, without a `rule`. An example is `{"field": "price_cents", "message": "must be of type integer"}`. For an unknown field, the message is `is not a known field`. A field name taken from the body is cut to 64 bytes.

The framework also rejects a body that contains a map whose keys differ only in case, such as `{"tags":{"a":1,"A":2}}`. The reason is that the runtime cannot tell a map from a struct. If your API needs such keys, use `dovela.WithJSONCaseSensitiveNames()` to compare names exactly. Exact duplicates are still rejected.

The check reads the body once, before decoding. It does not allocate memory for objects with up to 16 names. It adds about one microsecond for a 1 KiB body.

## Error responses

Every input problem receives a problem document (`application/problem+json`) with a stable `code`. If the body cannot be decoded, the response reports only that problem, even if a parameter is also wrong. Problems with parameters and rules are reported once the body can be decoded.

| Status | Code | When |
|---|---|---|
| 400 | `invalid_input` | Parameters that cannot be converted and rules that fail. They are listed in `errors`. |
| 400 | `invalid_json` | The body is not valid JSON for the operation (see [Strict JSON](#strict-json)). |
| 400 | `body_required` | The body is empty, or it is `null` for a pointer body. |
| 400 | `unsupported_media_type` | The body is sent without `Content-Type`, or with a type other than `application/json` or another `+json` type. |
| 400 | `body_timeout` | The body did not arrive within `HTTP_READ_TIMEOUT` because the client sent it too slowly. |
| 413 | `body_too_large` | The body is larger than `HTTP_MAX_BODY_BYTES`. |
| 415 | `unsupported_content_encoding` | The body has a `Content-Encoding` other than `identity`. |
| 415 | `unsupported_upload_type` | The body of an [upload](CONVENTIONS.md#uploads) is sent without `Content-Type`, or with a type that `//dovela:accepts` does not declare. The `Accept` header lists the accepted types. |
| 503 | `overloaded` | The bodies being read already fill `HTTP_BODY_MEMORY` (see [Resilience](RESILIENCE.md#memory)). |

[CONVENTIONS.md](CONVENTIONS.md#errors) explains how your own errors become problem documents.

## Validation and the OpenAPI document

The rules also appear in `dovela.openapi.json` as JSON Schema keywords. Examples are `minLength`, `maxItems`, `minProperties` for maps, `enum`, `pattern`, `format: email` and `format: uri`. JSON Schema cannot express every detail of the behavior described above. In three places, the document is slightly more permissive or slightly stricter than the service:

- **Optional values.** Rules other than `required` are skipped for an empty string, list or map, but the schema still declares `minLength` or `minItems`. A client that follows the schema sends either a valid value or no value at all, and both are accepted.
- **Required means present and not zero.** In JSON Schema, `required` only means that the property is present. Dovela also rejects `""`, `[]`, `{}`, `null`, `false` and, for numbers, `0`.
- **Wildcard paths.** OpenAPI has no notation for `{$}` or `{name...}`. `GET /files/{$}` is documented as `/files/`, and `GET /files/{path...}` is documented as `/files/{path}`. If two routes with the same method would have the same documented path, analysis fails (DOV103).

## Business rules belong in the domain

`validate` tags check the shape of the input. Rules that depend on state, such as "the ISBN is unique" or "there is enough stock", belong in the domain or in the use case. That code returns a declared `fault` error. Dovela also documents those errors by following the calls from the handler.
