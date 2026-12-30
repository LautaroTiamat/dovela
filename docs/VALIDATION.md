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
- [Rules for the elements of lists and maps](#rules-for-the-elements-of-lists-and-maps)
- [What the format rules accept](#what-the-format-rules-accept)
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
| `gt=n` | numbers | The value is > n. |
| `lt=n` | numbers | The value is < n. |
| `maxutf16=n` | strings | At most n UTF-16 code units. This is what an `NVARCHAR(n)` column of SQL Server counts (see [Semantics](#semantics)). |
| `oneof=a b c` | strings, numbers | One of the values in the space-separated list. |
| `email` | strings | A plain e-mail address, such as `ana@example.com`, without a display name. |
| `url` | strings | An absolute `http` or `https` URL with a host. |
| `uuid` | strings | A UUID in its text form, such as `123e4567-e89b-12d3-a456-426614174000`. |
| `date` | strings | A date in the form `2006-01-02` that exists in the calendar. |
| `ip` | strings | An IPv4 or an IPv6 address. |
| `ipv4` | strings | An IPv4 address, such as `192.0.2.1`. |
| `ipv6` | strings | An IPv6 address, such as `2001:db8::1`. |
| `hostname` | strings | A host name, such as `api.example.com`. |
| `alpha` | strings | One or more ASCII letters (`A` to `Z`, `a` to `z`). |
| `alnum` | strings | One or more ASCII letters and digits. |
| `unique` | lists of strings, numbers or booleans | No two elements are equal. The list must also have `max` or `len`. |
| `each` | lists, maps | The rules after it apply to each element of the list, or to each value of the map. |
| `pattern=re` | strings | The value matches the RE2 regular expression. This must be the **last** rule, because everything after `pattern=` is read as the expression, including commas. Anchor the expression (`^…$`) to match the whole value. |

Separate rules with commas. `min`, `max`, `len`, `gt`, `lt`, `maxutf16`, `oneof` and `pattern` need an argument. The other rules take none. On strings, lists and maps, `min`, `max` and `len` take a non-negative integer, and so does `maxutf16`. On numbers, the argument must fit the type of the field. Analysis fails for an unknown rule, for an empty rule (`required,,max=5`) and for a pattern that does not compile.

Release v1.3.0 added the rules `gt`, `lt`, `maxutf16`, `uuid`, `date`, `ip`, `ipv4`, `ipv6`, `hostname`, `alpha`, `alnum`, `unique` and `each`. An older release reports them as unknown rules. A tag that uses one of them is checked in full: every rule of the tag must fit its field, and a rule that does not is an error (DOV107).

Some rules of the older releases cannot apply to the type of the body field itself, as in ``Body Book `body:"" validate:"email"` ``. Such a rule is never checked. Analysis reports it as a warning and does not fail, as long as the tag uses none of the rules of v1.3.0.

**Where the rules count.** Rules are checked on what a request carries: the parameters, the body and the messages of a WebSocket. A type that is only sent, such as the output of a handler or the data of an event, is never checked. Its `validate` tags of the older releases still appear in its schema. A tag there that uses a rule of v1.3.0 is ignored as a whole, as the older releases ignored it. So an application whose output types carry the tags of another validation library keeps its documents as they were. When the same type is also read by a request, its rules are checked and documented.

## Rules for the elements of lists and maps

A rule on a list or a map applies to the collection itself. For example, `max=10` on a `[]string` allows at most 10 items. The rule `each` starts the rules of the elements. The rules after `each` apply to each element of the list, or to each value of the map, that the rules before it apply to:

```go
type NewArticle struct {
	// At most 10 tags, all different, each of 1 to 20 lower-case letters or hyphens.
	Tags []string `json:"tags" validate:"max=10,unique,each,max=20,pattern=^[a-z-]+$"`
	// At most 50 prices, each greater than zero.
	Prices map[string]int64 `json:"prices" validate:"max=50,each,gt=0"`
	// Nine rows of nine digits.
	Grid [][]int `json:"grid" validate:"len=9,each,len=9,each,min=1,max=9"`
}
```

- A tag can use `each` once for each level of lists and maps. The rules before the first `each` may be empty (`each,uuid`). The rules after the last one may not.
- `pattern` is the last rule of the tag, so it belongs to the last level.
- **Every element is checked, empty or not.** An element that is present is not a missing value. `each,uuid` and `each,min=3` reject `""`, and `each,len=9` rejects an empty inner list. Only a `null` element is skipped, in a list of pointers, unless the level has `required`. With `required`, an empty element is reported once, as `required`.
- An element that is a struct is checked by the tags of its own fields, as always. Only `required` applies to the struct itself.
- A problem is reported at its element: `tags[2]`, `prices[eur]`, `grid[0][3]`. The key of a map is cut to 64 bytes there.
- **A list or a map over its bound is not checked further.** When it has more elements than the `max` or the `len` of its level allows, that problem is reported, and the rules after `each` are not checked for its elements. The bound that you declare also limits the work, so declare `max` on every list. A tag without `each` behaves as in earlier releases: the structs of a list are checked by their own tags whatever the length of the list.
- `each` works in body types at any depth, on the body field itself, on list parameters and in the messages of a WebSocket. It does not apply to `[]byte`, which is one base64 string in JSON.
- There are no rules for the keys of a map.

The loop over the elements of a level of `each` stops once 100 problems are recorded. Problems are counted by their path, and a key is cut to 64 bytes there, so the values of a map whose keys start with the same 64 bytes count as one problem. The loop also stops once 100 elements had a problem that was not recorded because their path already had one. A valid element that is not a struct costs only its rules: no text is built for it. For an element that is a struct, its path is built before its fields are checked. A list of structs in a tag without `each` is checked to its end, as in earlier releases.

**`unique` needs a bound.** The comparison holds the elements in memory, so a list with `unique` must declare `max` or `len` in the same level. A list that is longer than its bound is reported with that rule and is not compared. An array needs no bound. Two strings are equal when their bytes are equal, so `"a"` and `"A"` are different.

A named type that writes its own JSON (`MarshalJSON` or `MarshalText`) and is not based on a string takes only `required` in a tag that uses a rule of v1.3.0, and so does `json.Number`. The documents describe such a type as it is written, and any other rule would be checked on the Go value. Analysis reports it (DOV107).

## What the format rules accept

The rules `uuid`, `date`, `ip`, `ipv4`, `ipv6` and `hostname` accept exactly the following. Nothing may come before or after the value, not even a space. The value is not changed: the handler receives what the client sent.

- **`uuid`.** The text form of [RFC 9562](https://www.rfc-editor.org/rfc/rfc9562): 36 characters, in groups of 8, 4, 4, 4 and 12 hexadecimal digits with a hyphen between them. Upper and lower case are accepted. Every version and variant is accepted, and so are the nil UUID and the max UUID. Braces, a `urn:uuid:` prefix and the form without hyphens are not.
- **`date`.** The full date of [RFC 3339](https://www.rfc-editor.org/rfc/rfc3339): four digits of year, two of month and two of day (`2006-01-02`). The day must exist in the Gregorian calendar, so `2023-02-29` is rejected. The years `0000` to `9999` are accepted. A time or a zone is not.
- **`ipv4`.** Four decimal numbers from 0 to 255 with a dot between them, without leading zeros (`192.0.2.1`). Shorter forms (`127.1`), octal and hexadecimal numbers are rejected.
- **`ipv6`.** A text form of [RFC 4291](https://www.rfc-editor.org/rfc/rfc4291): groups of hexadecimal digits in either case, with or without `::`. The last 32 bits may be written as an IPv4 address, which includes the IPv4-mapped addresses (`::ffff:192.0.2.1`). A zone (`fe80::1%eth0`) and square brackets are rejected.
- **`ip`.** What `ipv4` or `ipv6` accepts. A prefix length (`192.0.2.0/24`) and a port are rejected.
- **`hostname`.** A host name of [RFC 1123](https://www.rfc-editor.org/rfc/rfc1123): at most 253 characters, in labels of 1 to 63 ASCII letters, digits and hyphens with a dot between them. A label does not start or end with a hyphen. Upper and lower case are accepted. A trailing dot, an underscore and characters outside ASCII are rejected. Write an internationalized name in its ASCII form (`xn--…`); the rule does not check that such a label decodes. A name whose last label is a number is rejected too, in decimal (`127.0.0.1`, `2130706433`) or as `0x` with hexadecimal digits (`0x7f.1`). HTTP clients and resolvers read such a name as an IPv4 address. So no value passes both `hostname` and `ip`.

**These rules check the form only.** `ip`, `ipv4` and `ipv6` accept loopback, private, link-local and unspecified addresses, also in the IPv4-mapped form (`::ffff:127.0.0.1`, `::ffff:169.254.169.254`). `hostname` accepts `localhost` and any name that resolves to such an address. A value that passes can name the loopback interface, a private network or the metadata address of a cloud. Code that connects to a host or an address that a client sent must check the resolved address when it dials, and not only the text.

## Semantics

- **Optional values.** Rules other than `required` are skipped when a string, list or map is empty. For example, `validate:"email"` accepts a missing value and checks the value when it is present. Add `required` to make the field mandatory. Numbers are always checked, so `min=1` without `required` rejects `0`.
- **Pointers.** A nil pointer is accepted unless the field is `required`. When the pointer is set, the rules apply to the value it points to, even if that value is empty. For example, a `*string` that points to `""` fails `min=3`. Use pointers for optional numbers when `0` is a meaningful value.
- **Required numbers.** With `required`, the value `0` is rejected and reported once, as `required`. The other rules apply to every other value.
- **Parameters.** Path, query, header and cookie values are first converted to the type of the field. Integers must be decimal and fit the type. Floats must be finite. Booleans are read the way Go's `strconv.ParseBool` reads them (`true`, `false`, `1`, `0`…). Times use RFC 3339, or the form `2006-01-02` when the tag has the option `date`. Spaces around a number, boolean, time or date are ignored. A type with `UnmarshalText` reads the value as it was sent, and a value longer than 1024 bytes is refused. If a value cannot be converted, it is reported with the rule `type` (`must be an integer`), and the other rules of the field are not checked. An empty query, header or cookie value counts as missing, so its `default` applies. A cookie sent more than once with different values is reported with the rule `duplicate`. A query slice takes each repeated parameter (`?tag=a&tag=b`) and does not split values on commas, unless its tag has the option `comma`. A header slice reads a list header. The problems of an element are reported with an index, such as `tag[1]`. A list parameter takes `unique` and the rules of its elements after `each`. When an element cannot be converted, the elements that follow have other indexes than the ones the client sent, so `unique` and the rules of the elements are not checked for that list. An element with `UnmarshalText` takes only `each,required`. A `comma` list, a header list and a slice of types with `UnmarshalText` declare `max` or `len`. When a request sends more elements, the list is reported with that rule and no element is converted. [CONVENTIONS.md](CONVENTIONS.md#input) lists the binding tags, their options and their types.
- **One problem per field.** Each field reports only its first problem. This avoids a series of follow-up errors for the same field.
- **Lengths and database columns.** `min`, `max` and `len` count characters (code points). JSON Schema's `maxLength`, PostgreSQL's `varchar(n)` and MySQL's `utf8mb4` columns count in the same way. SQL Server's `NVARCHAR(n)` counts UTF-16 code units instead. A character outside the Basic Multilingual Plane, such as an emoji, takes two units. As a result, `max=200` accepts 200 emoji, which take 400 units. The insert into an `NVARCHAR(200)` column then fails with error 2628, and the client receives `500 internal_error`. For a column of SQL Server, use `maxutf16=200`, which counts the same units as the column. A byte that is not valid UTF-8 counts as one unit, the replacement character that it becomes in UTF-16. A JSON body never has such a byte (see [Strict JSON](#strict-json)).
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

A `field` has a bounded length. The key of a map is cut to 64 bytes and ends with `…`. A path that reaches 1024 bytes is not extended: it ends with `…` and stands for everything under it. Only a value that is nested very deeply, in a type that contains itself, gets such a path.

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

The rules also appear in `dovela.openapi.json` as JSON Schema keywords. Examples are `minLength`, `maxItems`, `minProperties` for maps, `enum`, `pattern`, `format: email` and `format: uri`. The rules of v1.3.0 are written as follows:

| Rule | Keyword |
|---|---|
| `gt=n`, `lt=n` | `exclusiveMinimum: n`, `exclusiveMaximum: n` |
| `uuid`, `date`, `ipv4`, `ipv6`, `hostname` | `format` with the name of the rule |
| `ip` | None. JSON Schema has a format for each family and none for both. |
| `alpha`, `alnum` | `pattern: ^[A-Za-z]+$`, `pattern: ^[A-Za-z0-9]+$`. A `pattern` rule in the same level replaces it in the document, and both rules are checked. |
| `maxutf16=n` | `maxLength: n`, unless `max` or `len` gave a smaller one |
| `unique` | `uniqueItems: true` |
| `each` | The rules after it are written one level down: in `items` for a list and in `additionalProperties` for a map. `required` there removes `null` from the type of the element. |

JSON Schema cannot express every detail of the behavior described above. In these places, the document is slightly more permissive or slightly stricter than the service:

- **Optional values.** Rules other than `required` are skipped for an empty string, list or map, but the schema still declares `minLength` or `minItems`. A client that follows the schema sends either a valid value or no value at all, and both are accepted.
- **Required means present and not zero.** In JSON Schema, `required` only means that the property is present. Dovela also rejects `""`, `[]`, `{}`, `null`, `false` and, for numbers, `0`. In a type that the service only sends, `required` may also come from `schemas.responseRequired` of `dovela.json`, where it means that the property is always written ([Required and nullable fields of responses](CONVENTIONS.md#required-and-nullable-fields-of-responses)).
- **`maxutf16`.** `maxLength` counts characters. A string of n UTF-16 code units has at most n characters, so the schema accepts every value that the service accepts. It also accepts a string of n characters that takes more units, such as n emoji, which the service rejects.
- **`hostname`.** The format does not exclude a name whose last label is a number, such as `127.0.0.1`, which the service rejects.
- **`ip`.** The schema says only that the value is a string.
- **Wildcard paths.** OpenAPI has no notation for `{$}` or `{name...}`. `GET /files/{$}` is documented as `/files/`, and `GET /files/{path...}` is documented as `/files/{path}`. If two routes with the same method would have the same documented path, analysis fails (DOV103).

## Business rules belong in the domain

`validate` tags check the shape of the input. Rules that depend on state, such as "the ISBN is unique" or "there is enough stock", belong in the domain or in the use case. That code returns a declared `fault` error. Dovela also documents those errors by following the calls from the handler.
