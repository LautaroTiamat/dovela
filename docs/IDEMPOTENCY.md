# Idempotency keys

**English** · [Español](es/IDEMPOTENCY.md)

Suppose a client sends `POST /orders` and gets no answer, because of a timeout, a dropped connection or a crash on the client side. The client cannot tell whether the order was created. If it retries, it may create the order twice. If it does not retry, the order may be lost. An idempotency key solves this problem. The client gives the request a name, and the server runs the request only once for each name.

Dovela supports the `Idempotency-Key` header on `POST` and `PATCH` endpoints. This feature is off by default.

```sh
HTTP_IDEMPOTENCY=true      # turns it on
HTTP_IDEMPOTENCY_TTL=24h   # how long a response is replayed (at least 1s)
```

Settings built in code turn it on in the same way, with the fields `HTTP.Idempotency` and `HTTP.IdempotencyTTL`. To use a different store, pass it in code with `dovela.WithIdempotency(store, ttl)`, as `contrib/redisdovela` does. A nil store keeps the keys in memory. A ttl of `0` means 24 hours, and a negative ttl is an error. `GET`, `HEAD`, `PUT` and `DELETE` are idempotent by definition, so they ignore the header. `POST` endpoints that return an event stream also ignore it, and so do the endpoints marked with [`//dovela:noidempotency`](#endpoints-without-idempotency-keys).

## The client contract

1. Generate a new key, such as a UUID v4, for each operation that must run only once: `Idempotency-Key: 6f1c1c64-1b4e-4a53-9f0b-8b5a2f9e5d10`. A key has 1 to 255 printable ASCII characters (from space to `~`) and is sent in a single `Idempotency-Key` header. Any other value gets `400 invalid_idempotency_key`.
2. Send the request with the key. If you get no answer, a `5xx` other than `501`, or a `429`, send **the same request with the same key** again.
3. Use a new key for each new operation, even if the body is the same. For example, two orders for the same book need two keys.

The server answers as follows:

| Situation | Answer |
|---|---|
| First request with the key | The operation runs, and its response is stored. |
| Same key, same request, after it completed | The stored response, with the same status, body and headers such as `Location` and `ETag`. It includes `Idempotent-Replayed: true`. The operation does not run again. |
| Same key, same request, after the server refused to send a response that is too large to store | `409 idempotency_response_unavailable`, with `Idempotent-Replayed: true`. The operation does not run again. See [Limits](#limits). |
| Same key while the first request still runs | `409 idempotency_in_progress` with `Retry-After: 1`. Retry after that time. |
| Same key, different request (body, path or query) | `422 idempotency_key_reused`. |
| No header | The request runs normally, every time. |

Each key is scoped to a caller and an operation. If two API keys or two token subjects send the same key, or if the same key is sent to two endpoints, the server treats them as two different requests. On endpoints with `//dovela:security none`, anonymous callers are identified by their client address. The scope uses the IPv4 address or the IPv6 `/64` prefix. `HTTP_RATE_LIMIT_IPV6_PREFIX` does not change it. As a result, a client never receives the stored response of another client. A retry from a different address, such as a phone that moved from Wi-Fi to mobile data, counts as a new request. Endpoints whose retries must work across such address changes therefore need authentication. In any case, use keys that nobody can guess, such as UUIDs, because clients behind the same NAT share an address.

The following rules decide which responses are stored:

- **Success and client errors** (`2xx`, `3xx`, and `4xx` except `429`) are stored and replayed. If a request failed validation, a retry fails in the same way. Fix the request and send it with a new key.
- **`5xx` and `429`** are not stored. The key is released, and a retry runs the operation again. The same happens when the handler panicked or when the client disconnected before the response. This includes `501`. Do not retry a `501`, because the deployment does not offer the operation.
- **Large responses.** A response body larger than 1 MiB is sent but not stored, and the key is released. For responses other than `2xx`, the limit is 64 KiB. `HTTP_IDEMPOTENCY_MAX_BYTES` changes the first limit (see [Limits](#limits)). Errors are cheap to trigger, and it is acceptable for a rejected request to run again.

A replayed response includes `Content-Type`, `Content-Language`, `Content-Encoding`, `Content-Location`, `Location`, `ETag`, `Last-Modified`, `Link`, `Preference-Applied` and the headers that the endpoint documents with `//dovela:header`. It never includes `Set-Cookie`. Its `X-Request-ID` belongs to the retry. Inside a replayed problem document, the `request_id` is the one from the original request.

Keep these points in mind:

- **The response is stored as it is.** For `HTTP_IDEMPOTENCY_TTL`, the store keeps the whole body, including any token or personal data that it holds. A shared store (Redis) must be protected like the database. Use `//dovela:noidempotency` on endpoints whose response carries a credential.
- **A constant key freezes the endpoint.** A client that always sends the same key, such as `Idempotency-Key: refresh`, receives the first stored response for the whole TTL. Anonymous callers behind the same address share it.
- **Cookies.** On endpoints that read cookies with `cookie:"name"`, the values of those cookies are part of the key, so two callers with different cookies never share a stored response. On endpoints that read the whole `Cookie` header with `header:"Cookie"` (in any letter case, see DOV116), the whole header is part of the key: every `Cookie` field of the request, in order. Two callers whose `Cookie` headers differ in any way never share a stored response either. A retry whose `Cookie` header changed in any way, even in another cookie or in the order of cookies, runs again. Bind each cookie with `cookie:"name"` to key only on the cookies the endpoint reads. A replay never carries `Set-Cookie`. An endpoint that sets a cookie therefore needs `//dovela:noidempotency`, or the client keeps an old cookie after a replay. When `http.idempotency` is set in `dovela.json`, `dovela check` warns about such an endpoint (DOV704).
- **Credential headers.** On endpoints with `//dovela:security none`, a header parameter can carry the caller's credential, such as a refresh token. For anonymous callers, the values of these header parameters are part of the key, as cookies are. A header parameter counts as a credential when it is `Authorization`, `Proxy-Authorization` or the API key header (`security.api_key_header`), or when its name looks like a secret to the analyzer, such as `X-Refresh-Token`, `X-Auth-Token` or `X-Client-Secret`, or when it names a session, such as `X-Session` or `X-Session-Id`. Other header parameters, such as `X-Request-Id`, `User-Agent` or `X-CSRF-Token`, are not part of the key, so a retry that changes them still receives the stored response. The key of an authenticated caller never covers header parameters, because the caller is already identified.
- **Client certificates.** With [client certificates](CONFIGURATION.md#client-certificates) (`HTTP_TLS_CLIENT_CA_FILE`), the certificate of the connection is part of the key of a caller without an API key or a token. Two holders of certificates behind one address that choose the same key never share a stored response. A browser attaches the certificate by itself, as it does with a cookie, so the rule is the same. The key of an authenticated caller does not change, and neither does the key of a request without a certificate.

With CORS (`HTTP_CORS_ORIGINS`), browsers can send `Idempotency-Key` and read `Idempotent-Replayed`.

## Where it runs

The check runs right before the handler. It runs after authentication, because the key depends on the caller. It also runs after the rate limits and the body size limit, so a retry counts in every rate limit, including the [limit of its endpoint](RESILIENCE.md#rate-limit). When a request carries a key, its whole body is read first, up to `HTTP_MAX_BODY_BYTES` or the [limit of its endpoint](RESILIENCE.md#body-size), to compute its fingerprint. Requests made with `Server.Invoke` (gRPC, consumers…) also go through this check. For these requests, pass the key in `Call.Header`. A gRPC client sends the key as the `idempotency-key` metadata and receives `idempotent-replayed` in the response. Simulations from the docs never use idempotency keys.

The fingerprint of a request is the SHA-256 hash of its path, query and body. For an [upload](CONVENTIONS.md#uploads), it also covers the media type and the name of the file. The same bytes sent with another type or another name are then a different request. Keys are stored as `<scope>:<digest>`, which is 64 characters long. The scope is the SHA-256 hash of the caller alone, cut to 16 hex digits. The digest is the SHA-256 hash of the caller, the method, the operation and the client's key, cut to 47 hex digits. On endpoints that read cookies, the digest also covers the values of those cookies. On endpoints that read the whole `Cookie` header, it also covers that header, and an absent header gives a different digest from an empty one. For anonymous callers, it also covers the credential header parameters of the endpoint, in the same way, and the client certificate of the connection when the server asks for one. The scope never covers cookies or headers, because a client chooses them freely. On endpoints that read no cookie and have no credential header parameter, the key is the same as in earlier releases, so replicas of both versions that share a store still find each other's keys. The store holds neither credentials nor the keys themselves.

A key is claimed for the duration of the write timeout (`HTTP_WRITE_TIMEOUT`, 35 seconds by default), or for `HTTP_IDEMPOTENCY_TTL` if that is shorter. On an endpoint whose `//dovela:timeout` sets or moves the write deadline, the claim lasts for that deadline instead, so that no request outlives its claim ([Limits of one endpoint](RESILIENCE.md#timeout)). A claim never ends before the time that the handler has, which is `HTTP_REQUEST_TIMEOUT` or the `//dovela:timeout` of the endpoint, even when `HTTP_IDEMPOTENCY_TTL` is shorter. Otherwise a retry could run the handler again while the first request is still running. When the request completes, the stored response replaces the claim and is kept for `HTTP_IDEMPOTENCY_TTL`.

## Stores

**In memory** is the default store, and it is suitable for a single replica. Its size is bounded, so a flood of keys cannot exhaust memory. It holds at most 10,000 keys and 64 MiB of stored responses. `dovela.NewMemoryIdempotencyStore(maxEntries, maxBytes)` changes these bounds, and a value of `0` keeps the default. The space is shared fairly among callers. When a bound is reached, the store removes the oldest completed response of the caller that uses the most space. A caller (or an anonymous client) that floods the store therefore loses its own responses, and the responses of other callers are kept. A request in progress is never removed, because a retry would then run it a second time. Each caller may have at most a tenth of `maxEntries` in progress. When a caller reaches this limit, or when requests in progress fill the store, new requests with a key get `503 dependency_unavailable` until some of them finish, and a warning is logged. Many callers acting at once, such as an attacker with many addresses, can still push out the responses of other callers, oldest first. Bounds on memory cannot prevent this. Keys are lost when the process restarts.

**Redis or Valkey** (`contrib/redisdovela`) shares keys among replicas, so a retry that reaches a different replica is still recognized. `redisdovela.Setup` uses this store when `HTTP_IDEMPOTENCY` is on, with the same TTL. Keys start with `REDIS_IDEMPOTENCY_PREFIX` (default `dovela:idempotency:`) and expire automatically. Each step is a single atomic round trip, limited by `REDIS_TIMEOUT`. For example, a claim is a `SET NX`. Only the request that holds a claim can complete or release it. While Redis fails, a request with a key gets `503 dependency_unavailable`, so that it never risks running twice. Requests without a key do not need Redis. The first failure is logged once. After that, failures are logged at most once a minute, together with the number of failures that were not logged in between. The end of the outage is logged once. `redisdovela.NewIdempotencyStore(client, prefix, timeout)` builds the store for `dovela.WithIdempotency` without `Setup`.

**Your own store** must implement `dovela.IdempotencyStore`:

```go
type IdempotencyStore interface {
	Begin(ctx context.Context, key string, claim IdempotencyEntry, lockTTL time.Duration) (existing IdempotencyEntry, claimed bool, err error)
	Complete(ctx context.Context, key string, entry IdempotencyEntry, ttl time.Duration) error
	Release(ctx context.Context, key, owner string) error
}
```

`Begin` must claim the key atomically, setting it only if it does not exist. If the key is already taken, `Begin` returns what the key holds. This is either a request still in progress (`Response` nil) or a completed request. `Complete` and `Release` act only while the claim of `entry.Owner` (or `owner`) still holds the key. A claim expires after `lockTTL`, so a replica that fails in the middle of a request does not block the key for long. The store must be safe for concurrent use. If `Begin` returns an error, the server answers `503 dependency_unavailable` with `Retry-After: 1`. If `Complete` or `Release` returns an error, the error is logged and the response is still sent.

## Endpoints without idempotency keys

Mark a `POST` or `PATCH` handler with `//dovela:noidempotency` when a replay would be wrong, for example a renewal that rotates a cookie. On such an endpoint, the `Idempotency-Key` header is ignored, as on `GET` and `PUT`, and every request runs. An invalid key is not rejected either. The directive accepts an optional reason after its name. On other methods, it has no effect, and `dovela check` reports a warning (DOV100). The docs UI shows the endpoint as *Ignores Idempotency-Key*.

```go
// Refresh renews the session.
//
//dovela:route POST /api/v1/auth/refresh
//dovela:noidempotency a replay would not carry the new cookie
func (h *AuthHandler) Refresh(ctx context.Context, in RefreshInput) (dovela.Response[Tokens], error)
```

## In the docs and OpenAPI

`HTTP_IDEMPOTENCY` is read when the service starts, but the docs and the OpenAPI document are generated at build time. To describe the header in them, set this field in `dovela.json`:

```json
"http": { "idempotency": true }
```

With this field, each `POST` and `PATCH` endpoint that accepts the header documents the following:

- An optional `Idempotency-Key` header parameter, with 1 to 255 printable ASCII characters.
- The `Idempotent-Replayed` response header, on the responses that can be replayed. These are all of them except `429` and `5xx`.
- The errors `400 invalid_idempotency_key`, `409 idempotency_in_progress` (with `Retry-After`), `422 idempotency_key_reused` and `503 dependency_unavailable`. The last one is the answer when the store fails or is full.

Endpoints that answer with a file are included, because their responses are stored too. Endpoints with `//dovela:noidempotency`, event streams and WebSockets are not. The docs UI shows the endpoints as *Accepts Idempotency-Key*, and its console has a field for the key. Simulations ignore that field.

The field changes only the documentation. It does not turn the feature on. Keep it in line with `HTTP_IDEMPOTENCY` in the deployment. Otherwise the docs describe a header that the service ignores, or they leave out a header that it accepts. The service logs a warning at startup in both cases. The second warning needs code generated with v1.2.0 or later. The field is off by default, so existing projects get the same docs and the same OpenAPI document.

## Limits

- An operation that takes longer than the claim (the write timeout, 35 seconds by default) could run again if a retry arrives after the claim has expired. Handlers are limited by the request timeout, which is shorter. On an endpoint with `//dovela:timeout`, the claim follows the write deadline of the endpoint. A `write=` below `HTTP_WRITE_TIMEOUT` makes the claim shorter than on other endpoints. A handler that keeps working after its context has ended can then run again sooner. Make every handler stop when its context ends.
- The guarantee covers what the handler does within one request. Some side effects start in the handler and continue after it ends, such as a message published after the response. You must make those side effects idempotent yourself, for example with the outbox of `messaging`.
- A `POST` or `PATCH` endpoint that answers with a [file](CONVENTIONS.md#files) follows the same rules. A file over the limit of stored responses (1 MiB by default) is sent but not stored, so a retry runs the operation again. A stored file is replayed with its `Content-Type`, its `Content-Disposition` and, for an active type, its sandboxed `Content-Security-Policy` and `X-Frame-Options`. The store then holds a copy of the file until the key expires. For files with personal data, consider `//dovela:noidempotency`.
- A `POST` or `PATCH` endpoint that takes an [upload](CONVENTIONS.md#uploads) follows the same rules. The file is read in full, within `HTTP_MAX_BODY_BYTES` or the `//dovela:maxbody` of the endpoint, before the key is claimed. Only its fingerprint is stored, never its bytes. A request whose `Content-Type` is not accepted gets `415 unsupported_upload_type` before the claim. An empty file gets `400 body_required`, and a file that is too large or too slow gets `413 body_too_large` or `400 body_timeout`, also before the claim. In these cases the key stays free for a corrected retry. On an endpoint that takes JSON, an empty body is stored as any other `4xx`.
- The body of a `POST` or `PATCH` request with a key is read in full, within `HTTP_MAX_BODY_BYTES`, also on an endpoint that takes no body. It is part of the fingerprint. On an endpoint with [longer deadlines](RESILIENCE.md#what-a-longer-time-or-a-larger-body-costs), the body budget must therefore hold two bodies of that size, or the server does not start.
- Behind a proxy, list it in `HTTP_TRUSTED_PROXIES`. Otherwise, every anonymous caller has the proxy's address and shares one scope of keys (see [Behind a reverse proxy](CONFIGURATION.md#behind-a-reverse-proxy)).
- **The size of stored responses.** `HTTP_IDEMPOTENCY_MAX_BYTES` sets the largest response that is stored, from 1024 bytes to 16 MiB. The default is 1 MiB. Responses other than `2xx` keep their limit of 64 KiB, or the value when it is lower.
  - While a request runs, the server keeps a copy of its response for the store. Up to 1 MiB, this copy is not counted. For a larger response, the request holds two copies until the response is stored: the copy that it records, and the copy that the store receives. Both take room in `HTTP_BODY_MEMORY`, at most twice `HTTP_IDEMPOTENCY_MAX_BYTES` for one request. If there is no room at that moment, the response is sent and not stored, like a response over the limit.
  - For this reason, a value over 1 MiB needs a bound on request bodies of at least twice the value. The bound is `HTTP_BODY_MEMORY`, set by you or by the [memory guard](RESILIENCE.md#memory). Without it, the service does not start, and the error names the value to set.
  - The memory store keeps its own bounds. A shared store such as `contrib/redisdovela` has no cap of its own, so one caller can store up to that size under each key for the whole TTL. Size the store for the number of keys of one TTL multiplied by `HTTP_IDEMPOTENCY_MAX_BYTES`. The service logs a warning at startup when the value is over 1 MiB with such a store.
- **A response that the server refuses to send.** With `HTTP_MAX_RESPONSE_BYTES` or `HTTP_RESPONSE_BUDGET` (see [Resilience](RESILIENCE.md#memory)), the server can refuse to send the response of an operation that already ran. The request gets `500` or `503`. A retry with the same key does not run the operation again, with one exception that is listed last.
  - A response within the limits of stored responses is kept as the result of the key. The server keeps the bytes that it already has, without a copy, so it needs no room in `HTTP_BODY_MEMORY` for them. The retry gets the stored response when the server can send it. After a refusal for memory this is the usual case. After a refusal by `HTTP_MAX_RESPONSE_BYTES`, the retry gets `500` again.
  - A `2xx` response over `HTTP_IDEMPOTENCY_MAX_BYTES` cannot be stored. The key keeps a small record in its place until it expires. Every retry gets `409 idempotency_response_unavailable` with `Idempotent-Replayed: true`. The error says that the request was completed and was not run again, so the client must read the result in another way, for example with a `GET`. The service logs a warning with the route and the request ID each time it stores such a record. The docs and OpenAPI do not list this code, because it depends on settings of the deployment.
  - The exception is a response that is never stored: `429`, `5xx`, or another response that is not `2xx` with a body over 64 KiB. It is not kept when it is refused either, and a retry runs the operation again, as it does when such a response is sent.
  - A response over `HTTP_IDEMPOTENCY_MAX_BYTES` that the server sends is not stored, so a retry runs the operation again. With `HTTP_MAX_RESPONSE_BYTES` at or under `HTTP_IDEMPOTENCY_MAX_BYTES`, every response that is sent is also stored.
- **Compression.** A response is stored as the handler wrote it. With `HTTP_COMPRESSION`, each request, the first one or a retry, gets it compressed or not according to its own `Accept-Encoding` (see [Compression](CONFIGURATION.md#compression)).
