# Idempotency keys

**English** · [Español](es/IDEMPOTENCY.md)

Suppose a client sends `POST /orders` and gets no answer, because of a timeout, a dropped connection or a crash on the client side. The client cannot tell whether the order was created. If it retries, it may create the order twice. If it does not retry, the order may be lost. An idempotency key solves this problem. The client gives the request a name, and the server runs the request only once for each name.

Dovela supports the `Idempotency-Key` header on `POST` and `PATCH` endpoints. This feature is off by default.

```sh
HTTP_IDEMPOTENCY=true      # turns it on
HTTP_IDEMPOTENCY_TTL=24h   # how long a response is replayed (at least 1s)
```

Settings built in code turn it on in the same way, with the fields `HTTP.Idempotency` and `HTTP.IdempotencyTTL`. To use a different store, pass it in code with `dovela.WithIdempotency(store, ttl)`, as `contrib/redisdovela` does. A nil store keeps the keys in memory. A ttl of `0` means 24 hours, and a negative ttl is an error. `GET`, `HEAD`, `PUT` and `DELETE` are idempotent by definition, so they ignore the header. `POST` endpoints that return an event stream also ignore it.

## The client contract

1. Generate a new key, such as a UUID v4, for each operation that must run only once: `Idempotency-Key: 6f1c1c64-1b4e-4a53-9f0b-8b5a2f9e5d10`. A key has 1 to 255 printable ASCII characters (from space to `~`) and is sent in a single `Idempotency-Key` header. Any other value gets `400 invalid_idempotency_key`.
2. Send the request with the key. If you get no answer, a `5xx` other than `501`, or a `429`, send **the same request with the same key** again.
3. Use a new key for each new operation, even if the body is the same. For example, two orders for the same book need two keys.

The server answers as follows:

| Situation | Answer |
|---|---|
| First request with the key | The operation runs, and its response is stored. |
| Same key, same request, after it completed | The stored response, with the same status, body and headers such as `Location` and `ETag`. It includes `Idempotent-Replayed: true`. The operation does not run again. |
| Same key while the first request still runs | `409 idempotency_in_progress` with `Retry-After: 1`. Retry after that time. |
| Same key, different request (body, path or query) | `422 idempotency_key_reused`. |
| No header | The request runs normally, every time. |

Each key is scoped to a caller and an operation. If two API keys or two token subjects send the same key, or if the same key is sent to two endpoints, the server treats them as two different requests. On endpoints with `//dovela:security none`, anonymous callers are identified by their client address. The address is counted in the same way as for the rate limit, which uses the IPv4 address or the IPv6 `/64` prefix. As a result, a client never receives the stored response of another client. A retry from a different address, such as a phone that moved from Wi-Fi to mobile data, counts as a new request. Endpoints whose retries must work across such address changes therefore need authentication. In any case, use keys that nobody can guess, such as UUIDs, because clients behind the same NAT share an address.

The following rules decide which responses are stored:

- **Success and client errors** (`2xx`, `3xx`, and `4xx` except `429`) are stored and replayed. If a request failed validation, a retry fails in the same way. Fix the request and send it with a new key.
- **`5xx` and `429`** are not stored. The key is released, and a retry runs the operation again. The same happens when the handler panicked or when the client disconnected before the response. This includes `501`. Do not retry a `501`, because the deployment does not offer the operation.
- **Large responses.** A response body larger than 1 MiB is sent but not stored, and the key is released. For responses other than `2xx`, the limit is 64 KiB. Errors are cheap to trigger, and it is acceptable for a rejected request to run again.

A replayed response includes `Content-Type`, `Content-Language`, `Content-Encoding`, `Content-Location`, `Location`, `ETag`, `Last-Modified`, `Link`, `Preference-Applied` and the headers that the endpoint documents with `//dovela:header`. It never includes `Set-Cookie`. Its `X-Request-ID` belongs to the retry. Inside a replayed problem document, the `request_id` is the one from the original request.

With CORS (`HTTP_CORS_ORIGINS`), browsers can send `Idempotency-Key` and read `Idempotent-Replayed`.

## Where it runs

The check runs right before the handler. It runs after authentication, because the key depends on the caller. It also runs after the rate limits and the body size limit. When a request carries a key, its whole body is read first, up to `HTTP_MAX_BODY_BYTES`, to compute its fingerprint. Requests made with `Server.Invoke` (gRPC, consumers…) also go through this check. For these requests, pass the key in `Call.Header`. A gRPC client sends the key as the `idempotency-key` metadata and receives `idempotent-replayed` in the response. Simulations from the docs never use idempotency keys.

The fingerprint of a request is the SHA-256 hash of its path, query and body. Keys are stored as `<scope>:<digest>`, which is 64 characters long. The scope is the SHA-256 hash of the caller alone, cut to 16 hex digits. The digest is the SHA-256 hash of the caller, the method, the operation and the client's key, cut to 47 hex digits. The store holds neither credentials nor the keys themselves.

A key is claimed for the duration of the write timeout (`HTTP_WRITE_TIMEOUT`, 35 seconds by default), or for `HTTP_IDEMPOTENCY_TTL` if that is shorter. When the request completes, the stored response replaces the claim and is kept for `HTTP_IDEMPOTENCY_TTL`.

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

## Limits

- An operation that takes longer than the claim (the write timeout, 35 seconds by default) could run again if a retry arrives after the claim has expired. Handlers are limited by the request timeout, which is shorter.
- The guarantee covers what the handler does within one request. Some side effects start in the handler and continue after it ends, such as a message published after the response. You must make those side effects idempotent yourself, for example with the outbox of `messaging`.
- The OpenAPI document is generated at build time and does not list the header. Clients learn about this contract from this page.
