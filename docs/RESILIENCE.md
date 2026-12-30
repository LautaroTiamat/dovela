# Resilience

**English** · [Español](es/RESILIENCE.md)

A service should remain useful when the systems around it fail. Typical cases are too many clients at once, one client that sends too many requests, a request that never ends, and a dependency that is down. Dovela provides one tool for each case. Each tool answers with a documented problem. When waiting can help, the answer also includes a `Retry-After` header that tells clients when to try again.

| Problem | Tool | Answer |
|---|---|---|
| A burst larger than the service can handle | Load shedding: `HTTP_MAX_IN_FLIGHT` | `503 overloaded` |
| A burst that would need more memory than the container has | The memory guard: `MEMORY_GUARD`, enabled by default | `503 overloaded` |
| One client that sends too many requests | Rate limits per IP and per caller, shared among replicas with `contrib/redisdovela` | `429 rate_limited` |
| A request that takes too long | Timeouts: `HTTP_REQUEST_TIMEOUT` and the connection timeouts | `503 timeout` |
| One endpoint that needs more time or a larger body than the others | Limits of one endpoint: `//dovela:timeout`, `//dovela:maxbody` | `503 timeout`, `413 body_too_large` |
| One endpoint that takes fewer requests than the others, such as a sign-in | Limits of one endpoint: `//dovela:ratelimit` | `429 rate_limited` |
| A database or service that keeps failing | Circuit breakers around outbound ports: `resilience.breakers` in `dovela.json` | `503 dependency_unavailable` |
| A stop or a new deployment | Graceful shutdown: `HTTP_SHUTDOWN_TIMEOUT` | Requests in progress finish |

- [Load shedding](#load-shedding)
- [Memory](#memory)
- [Rate limits](#rate-limits)
- [Limits of one endpoint](#limits-of-one-endpoint)
- [Timeouts](#timeouts)
- [Circuit breakers](#circuit-breakers)
- [Graceful shutdown](#graceful-shutdown)

## Load shedding

```sh
HTTP_MAX_IN_FLIGHT=200    # requests handled at once; 0 (the default) turns it off
HTTP_QUEUE_TIMEOUT=100ms  # how long a request over the cap waits for a slot
```

Without a cap, a server accepts every request during a burst. It then slows down for every client until requests time out. With a cap, the server keeps serving the requests it has accepted at full speed. A request over the cap waits briefly for a free slot. If no slot becomes free, the request gets `503 overloaded` with `Retry-After: 1`. Load balancers and clients then retry the request on another server or later.

- Health checks (`/healthz`, `/readyz`) and the docs are never held back. This prevents the orchestrator from restarting a service that is busy but healthy.
- A request waits at most `HTTP_QUEUE_TIMEOUT`, which must be shorter than `HTTP_REQUEST_TIMEOUT`. The request stops waiting if the client disconnects. A value of `0s` refuses requests over the cap immediately.
- Shed requests are logged as warnings in the access log. They are not logged as errors.
- An [event stream](REALTIME.md) releases its slot when it starts. `HTTP_MAX_STREAMS` and `HTTP_MAX_STREAMS_PER_CLIENT` limit the number of streams. The same applies to a [WebSocket](REALTIME.md#websockets). Each WebSocket message takes a slot while it is being handled.
- One HTTP/2 connection carries up to 100 requests at the same time (`HTTP_H2_MAX_CONCURRENT_STREAMS`, at most 250), so the cap on connections does not limit the requests in progress. `HTTP_MAX_IN_FLIGHT` does. In production, the service logs a warning at startup when that number is over 100 and `HTTP_MAX_IN_FLIGHT` is `0`.

Choose the cap with a load test. Use the concurrency level at which latency starts to increase.

Set `"resilience": {"overload": true}` in `dovela.json` to list `503 overloaded` on every endpoint in the docs and in OpenAPI. This setting changes only the documentation. When `HTTP_MAX_IN_FLIGHT` is set and no endpoint lists `503 overloaded`, the service logs a warning at startup, because clients can then receive an answer that the docs do not describe.

## Memory

A container has a memory limit. When a process goes over that limit, the kernel kills it. Every request in progress is lost, and the service is unavailable until it restarts. Large request bodies use up memory the fastest. Part of that memory does not belong to Go. The operating system keeps buffers for every connection, and these buffers can grow to several MiB each. They count against the container's limit but not against `GOMEMLIMIT`. In a test without the guard, 200 clients sent bodies of 1 MB to a server with 256 MiB. The server went over its limit within seconds, with or without `GOMEMLIMIT` and `HTTP_MAX_IN_FLIGHT`.

The memory guard keeps the service within its limit. It is enabled by default (`MEMORY_GUARD`). It reads the container's memory limit from cgroup v1 or v2. With cgroup v2, it uses the lowest limit among its cgroup and the parent cgroups. When there is no limit, the guard does nothing. `MEMORY_LIMIT` sets a limit in bytes, with a minimum of 16 MiB. Use it on a machine without containers, or to replace the container's limit. The guard divides the limit as follows:

| Part | Share | Setting |
|---|---|---|
| The Go runtime. It collects garbage more aggressively as it approaches its share. | 75 % | `GOMEMLIMIT` |
| Open connections | One per 2 MiB, with a minimum of 32. A connection counts for more when the header size or the HTTP/2 requests are raised (see below). Event streams and WebSockets can use at most three quarters of them. | `HTTP_MAX_CONNECTIONS`, `HTTP_MAX_STREAMS` |
| The compressors of responses, only with `HTTP_COMPRESSION` | 1.25 MiB for each processor, at most 16 of them and at most a sixteenth of the limit. This memory is taken out of what the connections share. | `HTTP_COMPRESSION` |
| The buffers that the operating system keeps for each connection | 64 KiB in each direction | `HTTP_SOCKET_BUFFER` (minimum 4096) |
| Request bodies being read | One eighth, with a minimum of `HTTP_MAX_BODY_BYTES` | `HTTP_BODY_MEMORY` |

Values that you set are kept. This includes `GOMEMLIMIT` and a limit set with `debug.SetMemoryLimit`. The guard fills in only the values that are not set. The three-quarter share for streams applies only when the guard chooses the connection cap and `HTTP_MAX_STREAMS` is `0` or larger than that share. For example, with 256 MiB the guard assigns 192 MiB to Go, 128 connections (96 for streams), buffers of 64 KiB and 32 MiB for bodies. At startup, the server logs the values it chose (`memory guard on`, with `limit`, `from`, `go_limit`, `max_connections`, `max_streams`, `body_memory` and `socket_buffer`).

After startup, the guard monitors memory. Every 100 ms, it reads the memory in use as the container counts it. This includes the process and its connections, but not the file cache that the system can release. With `MEMORY_LIMIT` and no cgroup to read, the guard counts the memory held by the Go runtime instead. That measurement does not include the connection buffers. When memory use goes over 90 % of the limit, the guard does the following:

- New API requests get `503 overloaded` with `Retry-After: 1` and `Connection: close`, before any part of them is read. Health checks and the docs are still answered, so that the orchestrator does not restart a service that is busy but healthy.
- Bodies that are being read are stopped in the same way.
- Garbage is collected immediately, and free memory is returned to the system. This repeats every 2 seconds while the condition lasts.

When memory use drops below 85 %, the service accepts requests again. Both events are logged (`memory nearly exhausted` and `memory back under its limit`). The second message also gives the number of requests refused in the meantime.

**Bodies.** A request takes space in `HTTP_BODY_MEMORY` as the bytes of its body arrive, not according to the size that the client announces. A client that announces a large body and sends nothing uses no space. A request that announces a body over the limit of its endpoint in `Content-Length` gets `413 body_too_large` before any of the body is read. It does not wait for space, and it does not count as a refusal for memory. The request releases its space when it is answered. A request that finds no free space gets `503 overloaded`, and its connection is closed. With `HTTP_MAX_IN_FLIGHT` set, the request first waits up to `HTTP_QUEUE_TIMEOUT` for space. Without it, the request does not wait. A request whose client disconnects while it waits is logged with `499` instead, and it does not count as a refusal for memory, when the server can tell that the client left. Over HTTP/2 it can always tell. Over HTTP/1.1 it can tell only once the whole body has arrived, so a client that leaves in the middle of its body still counts as a refusal. Decoding JSON uses more memory than the body itself. For a body of long strings read from the network, decoding uses about five times the body size. This includes the bytes, the JSON decoder's copy, the decoded values and the garbage left by growing buffers. The Go share covers this memory. Leave room for it if you set the budget by hand. Some bodies are already in memory, such as those of `Server.Invoke` (gRPC, messaging, jobs) and those of requests with an `Idempotency-Key`. These bodies are decoded in place, without a copy, and use about three times their size. An [upload](CONVENTIONS.md#uploads) takes space in the same way. It is not decoded, so it uses little more than its own size.

**Files.** A handler that answers with a [file](CONVENTIONS.md#files) builds it in memory. `HTTP_MAX_FILE_BYTES` (16 MiB) bounds each file. While a file is written, its size is taken from `HTTP_BODY_MEMORY`, like a body being read. The room that the body of the same request already holds counts toward the file. A file that finds no free space waits as a body does: up to `HTTP_QUEUE_TIMEOUT` when `HTTP_MAX_IN_FLIGHT` is set, and not at all without it. The client then gets `503 overloaded`. A client that disconnects while its file waits is logged with `499`. A request whose `HTTP_REQUEST_TIMEOUT` passes while its file waits gets `503 timeout`. Neither counts as a refusal for memory. The handler has already built the file by then, so the bound protects the time that the file spends on a slow connection, not the time that the handler spends building it. When `HTTP_MAX_FILE_BYTES` is over an eighth of the memory limit, a warning is logged at startup.

**Responses.** A handler builds its JSON response in memory, and the response stays there until the client has read it. Two settings bound this memory. Both are off by default.

- `HTTP_MAX_RESPONSE_BYTES` sets the largest JSON body that is sent, at least 64 KiB. A larger body is not sent. The client gets `500 internal_error`, and the log says `response of N bytes is over HTTP_MAX_RESPONSE_BYTES`.
- `HTTP_RESPONSE_BUDGET=true` counts each JSON body over 64 KiB in `HTTP_BODY_MEMORY` while it is written. A response that finds no room waits up to `HTTP_QUEUE_TIMEOUT`, with or without `HTTP_MAX_IN_FLIGHT`. The client then gets `503 overloaded`, which counts as a refusal for memory. A body larger than the whole bound waits for all of it. Without a bound on request bodies, the setting does nothing, and the service logs a warning at startup.
  - Once the handler has read the body of its request to the end, the room of that body passes to the response. The response takes only what it needs beyond that room, or gives back what it does not need.
  - If that much is not free at once, the room of the request body is given back first, and the response waits for its whole size. A request therefore never waits for room while it holds some, so requests with large bodies and large responses do not block each other.
  - A request body that the handler has not read to the end keeps its room, and that room counts toward the response.

The handler has already run when either refusal happens. A `POST` did its work, and its client is told `500` or `503`. The cap is a guard against mistakes, not a way to shape answers: an endpoint whose answer can be larger than the cap must [paginate](CONVENTIONS.md#pagination) its results. With [idempotency keys](IDEMPOTENCY.md#limits), a retry does not run the operation again. A refused response that can be stored is kept as the result of its key. A refused `2xx` response over `HTTP_IDEMPOTENCY_MAX_BYTES` cannot be stored: the key keeps a small record in its place, and a retry gets `409 idempotency_response_unavailable`. There is one exception. A response that is never stored (`429`, `5xx`, or another response that is not `2xx` with a body over 64 KiB) is not kept when it is refused either, and a retry runs the operation again, as it does when such a response is sent.

Both settings cover the JSON bodies that the server writes for HTTP clients: the results of handlers and the replays of stored responses. They do not cover problem documents, so an error can always be sent. They do not cover files (see above), event streams, WebSockets or the bytes that a handler writes by itself. They do not cover calls that no HTTP client sent either: `Server.Invoke`, gRPC, messages, and the requests and simulations of the docs console. A `HEAD` request has no body and is not checked. The body exists before it is checked, so the settings bound what is sent and what waits for slow clients, not what a handler builds. A conditional `GET` asks for room before the server knows that the answer is `304`, and gives it back at once. When there is no room, it gets `503` where a `304` was due. With `HTTP_COMPRESSION`, the compressed copy of a body is counted too when its buffer is over 64 KiB, and these copies take at most a quarter of the bound together (see [Compression](CONFIGURATION.md#compression)).

**Limits of one endpoint.** `//dovela:maxbody` and `//dovela:timeout` give one endpoint a larger body or longer deadlines ([Limits of one endpoint](#limits-of-one-endpoint)). The directives never change the division above: the budget stays the one that you set or that the guard chose. An endpoint that raises its body limit above `HTTP_MAX_BODY_BYTES` needs a budget of at least twice that limit, or the server does not start. The endpoints with a raised body limit or with longer deadlines take their room from half of the budget, so every other endpoint always keeps the other half. The messages that a WebSocket handles at once share that half with them. A file larger than that half is the exception. It takes the whole half, and the budget counts its full size, as on any other endpoint. On those endpoints, the budget counts the buffer that a body is read into before the buffer is made, and not only the bytes that arrived. Two things are still not counted. While a buffer grows, the old buffer and the new one exist for the time of one copy, so the memory in use can briefly be up to twice what the budget shows for one body. The value that a JSON body is decoded into is not counted either, which is why a JSON body stops at 32 MiB.

**Event streams and WebSockets.** What the guard counts for a connection covers a stream with the default `HTTP_STREAM_PENDING_BYTES`. The service does not start with a larger value when what all the streams could hold above the default is more than an eighth of the memory limit ([the exact rule](REALTIME.md#more-bytes-waiting-for-each-client)). When a WebSocket handles [several messages at once](REALTIME.md#several-messages-at-once), each message after the first one takes room in `HTTP_BODY_MEMORY`, and only from one half of it. That is the half that the endpoints with raised limits use, or one for the WebSockets alone when there are no such endpoints. Every other endpoint always keeps the other half. The keys that a hub remembers (`live.WithDedupWindow`) are not counted.

**Buffers.** Smaller buffers limit the memory that each connection uses. They also limit how fast one connection can transfer data over a long distance, to about 64 KiB per round trip. Behind a proxy or a load balancer in the same network, as in Kubernetes, this limit has no visible effect. To serve large uploads or downloads directly to distant clients, raise `HTTP_SOCKET_BUFFER`. Then lower `HTTP_MAX_CONNECTIONS` or raise the memory limit to match.

**Headers and HTTP/2 requests.** The server reads the headers of a request before it can apply any limit to that request. Over HTTP/1.1, a connection carries one request at a time, so each open connection can make the process hold up to `HTTP_MAX_HEADER_BYTES`. The 2 MiB that the guard counts for a connection cover this memory. Over HTTP/2, a connection can hold that much for each request that it carries, up to `HTTP_H2_MAX_CONCURRENT_STREAMS` requests at the same time. With the default values, the guard does not count this memory in full (see the next paragraph). A raised value is counted in full, and the service does not start when the cap on connections does not cover it:

- On a server that speaks only HTTP/1.1, a connection counts for 2 MiB plus twice the header bytes above 32 KiB, and the automatic connection cap goes down to match. For example, with 256 MiB and `HTTP_MAX_HEADER_BYTES=262144`, a connection counts for about 2.4 MiB, and the cap is 105 connections instead of 128.
- On a server that speaks HTTP/2, the guard counts `HTTP_H2_MAX_CONCURRENT_STREAMS` multiplied by `HTTP_MAX_HEADER_BYTES`, twice, for each connection. This memory of all the connections must fit in a quarter of the memory limit, and the automatic connection cap goes down until it does. For example, with 256 MiB, `HTTP_MAX_HEADER_BYTES=65536` and `HTTP_H2_MAX_CONCURRENT_STREAMS=10`, the cap is 51 connections.
- If the automatic cap would go under 32 connections, or if the cap of `HTTP_MAX_CONNECTIONS` is too high, the service does not start. The error names the values that work: fewer HTTP/2 requests for each connection, fewer connections or a higher memory limit. For example, with 256 MiB and `HTTP_MAX_HEADER_BYTES=262144`, `HTTP_H2_MAX_CONCURRENT_STREAMS` must be 4 or less.
- A server speaks HTTP/2 with TLS files or with `HTTP_H2C`. A value of `HTTP_H2_MAX_CONCURRENT_STREAMS` over 100 is counted in this way on every server.

**HTTP/2 with the default values.** With the defaults (32 KiB and 100 requests), one HTTP/2 connection can make the process hold about 5 MiB: the headers of 100 requests, and what each request in progress needs. The guard counts 2 MiB for a connection, and it cannot refuse the headers of a request before `net/http` has read them. A client that opens many HTTP/2 connections, and keeps 100 requests with large headers in progress on each one, can therefore make the process use more memory than its limit. In the test with 256 MiB and the rate limit off, the application kept answering with 40 such connections and was killed with 60. Its cap was 128 connections. The rate limit makes this harder for one client address, because a request over the limit ends at once, but it does not prevent it. Values at or under the defaults are never refused, because a service that started with an earlier release must still start. If clients that you do not trust reach the service over HTTP/2, use one of these settings:

- Lower `HTTP_H2_MAX_CONCURRENT_STREAMS`. With `20`, the application kept answering in the same test on all its 128 connections.
- Set `HTTP_MAX_CONNECTIONS` to a lower value.
- End HTTP/2 at a proxy that limits the requests of each client, and let the proxy speak HTTP/1.1 to the service.

A raised value never runs without a cap on connections. The service refuses to start in these cases, and the error names the setting to change and a value that works:

- There is no cap at all. No memory limit is known, or `MEMORY_GUARD` is `false`, and `HTTP_MAX_CONNECTIONS` is `0`.
- The cap is automatic, and the limit covers fewer than 32 connections of that size. The automatic cap never goes under 32.
- `HTTP_MAX_CONNECTIONS` is set, a memory limit is known, and the extra memory of all those connections is over a quarter of the limit.

With `HTTP_MAX_CONNECTIONS` set and no known memory limit, nothing is refused, because you chose both numbers. With the default values, none of these checks runs.

**Stored responses.** With `HTTP_IDEMPOTENCY_MAX_BYTES` over 1 MiB, a request holds two copies of a response over 1 MiB until the response is stored: the copy that it records, and the copy that the store receives. Both take room in `HTTP_BODY_MEMORY`. See [IDEMPOTENCY.md](IDEMPOTENCY.md#limits).

**Measured results.** The test sent three consecutive 10-second bursts of 1 MB bodies to the example application with 256 MiB. With the guard enabled, the application kept answering in the runs with 200 clients and with 500 clients, and its memory peaked at 205 MiB. With the guard disabled, the process was killed during the first burst. With `HTTP_MAX_HEADER_BYTES=262144` and 250 KB of headers in each of those requests, the application also kept answering, and its memory peaked at 208 MiB. Over HTTP/2 (`HTTP_H2C`), with `HTTP_MAX_HEADER_BYTES=262144` and `HTTP_H2_MAX_CONCURRENT_STREAMS=4`, 32 connections kept 4 requests each in progress with 250 KB of headers. The application kept answering, and its memory peaked at 104 MiB. When the connection cap is reached, the server closes the connection that has been idle the longest to make room ([Configuration](CONFIGURATION.md#https-hosts-and-connections)). A client that sends a request on that connection at that moment sees the connection closed. HTTP clients retry such a request only if it is idempotent. In the test, this affected about 7 % of the requests of the 200 clients, which were 72 more than the cap. `HTTP_CONNECTIONS_DRAIN_AT` makes connections end before the cap is reached, at the end of a response, where a client expects it ([Configuration](CONFIGURATION.md#https-hosts-and-connections)).

**State.** `dovela.Memory()` returns the limit, the memory in use, whether the service is under memory pressure, the number of requests refused for memory, and the memory used by bodies being read and files being written. `oteldovela` exports these values as the `dovela.memory.*` metrics.

`MEMORY_GUARD=false` turns the guard off. In that case, only the values that you set apply.

## Rate limits

The limit per client IP is enabled by default (`HTTP_RATE_LIMIT_RPS=20`, `HTTP_RATE_LIMIT_BURST=40`). A value of `0` turns it off. It covers the API and the docs, but not the health checks. An IPv6 client is counted by its `/64` block, which is the block that a single subscriber usually receives. Rotating addresses inside that block therefore does not bypass the limit. Some providers give each subscriber a `/56` or a `/48`, which holds 256 or 65,536 of those blocks. `HTTP_RATE_LIMIT_IPV6_PREFIX` sets the size of the block, from `48` to `64`. A lower value also counts together the neighbors that share the block. The setting applies to every limit that counts clients by address, including the limits of one endpoint, `HTTP_MAX_IN_FLIGHT_PER_CLIENT` and `HTTP_MAX_STREAMS_PER_CLIENT`. Changing it restarts the counts of IPv6 clients once. Use the same value on every replica. A second limit applies per authenticated caller, regardless of the IP address the requests come from:

```sh
HTTP_CALLER_RATE_LIMIT_RPS=50     # 0 (the default) turns it off
HTTP_CALLER_RATE_LIMIT_BURST=100  # 1 or more when the rate is set
```

The caller is identified by the API key or by the subject of the token. For API keys, the caller is `apikey:1` for the first key of `API_KEYS` and `apikey:<name>` for a named key. Only requests that passed authentication count toward this limit. Endpoints without security are limited by IP only. Docs simulations are not limited per caller. CORS preflight requests count like any other request. When a client goes over a limit, it gets `429 rate_limited` with `Retry-After`. Calls made with `Server.Invoke` without a network address, such as messages and jobs, are not limited per IP. The limit per caller still applies to them. gRPC calls carry the client's address, so both limits apply to them.

`Retry-After` is the only header about limits that Dovela sends. The `RateLimit` headers of the IETF draft are not sent, because the draft is not final.

To give each caller its own limit, for example by plan, pass `dovela.WithCallerRateLimits` to the server. The function chooses the limit of each authenticated caller, in place of `HTTP_CALLER_RATE_LIMIT_RPS` and `HTTP_CALLER_RATE_LIMIT_BURST`:

```go
plans := dovela.WithCallerRateLimits(func(_ context.Context, p dovela.Principal) (dovela.RateLimit, bool) {
	if slices.Contains(p.Scopes, "plan:pro") {
		return dovela.RateLimit{PerSecond: 50, Burst: 100}, true
	}
	return dovela.RateLimit{}, false // the limit of the settings
})
```

The function runs on every authenticated request, so it must answer from memory. When it returns `false`, the limit of the settings applies. `PerSecond` must be between `1.0/86400` (one request a day) and `1e6`, `Burst` between 1 and 1,000,000, and the burst must refill within 24 hours. A limit outside these bounds is not used. The limit of the settings applies in its place, and a warning is logged at most once a minute. Set `HTTP_CALLER_RATE_LIMIT_RPS` as well. Without it, a caller for which the function returns `false` or an invalid limit has no limit per caller. No value means "unlimited". To exempt a caller, return a high limit. Return one of a fixed set of limits. The count of a caller belongs to the time that its limit takes to refill, which is the burst divided by the rate. When the caller moves to a limit that refills in about the same time, the count continues. When the time is different, the caller starts a new count at once, and going back finds the old one. A caller that can switch between two such limits, for example with two tokens of different scopes, can therefore use both. The function changes neither the limit per IP nor the limits of one endpoint.

The in-memory limit per IP tracks at most 100,000 clients. A client that is idle for 10 minutes is removed, or later if its bucket takes longer to refill. When the table is full, a new client replaces the least recently used client among a few clients sampled at random. As a result, a flood of new addresses, such as an attacker with many IPv6 `/64` blocks, never makes new clients wait. A client that keeps sending requests keeps its count.

A third limit caps the requests that one client has in progress at the same time:

```sh
HTTP_MAX_IN_FLIGHT_PER_CLIENT=20  # 0 (the default) turns it off
```

A client is the authenticated caller, or the client address when the request is not authenticated. An IPv6 address is counted by its `/64` block. A request over the cap gets `429 rate_limited` with `Retry-After: 1` immediately. It does not wait in a queue, because a queue for each client would let one client hold more of the server, not less. A request counts from the moment it is authenticated until its response is written. Event streams and WebSockets are not counted, because `HTTP_MAX_STREAMS_PER_CLIENT` limits them. Docs simulations, the docs and the health checks are not counted either. A call made with `Server.Invoke` counts for its caller, or for its network address. A call with neither is not counted. The routes of a [messaging consumer](TRANSPORTS.md#consuming) that send the same credential are one client. When the consumer handles more messages at the same time than the cap allows, the rest get `429 rate_limited`. The consumer retries them, and each retry counts as an attempt. Set the cap above the number of messages that the consumer handles at the same time.

Each replica keeps this count in its own memory. It is not shared through Redis. Clients that are not authenticated and share an address, such as the users of one office, share the cap. A browser opens up to 6 connections for each host with HTTP/1.1 and up to 100 streams with HTTP/2. Use a value of 20 or more. This cap is what stops one client from filling the share of memory that endpoints with [longer deadlines or larger bodies](#what-a-longer-time-or-a-larger-body-costs) use. For event streams, `HTTP_MAX_STREAMS_PER_CLIENT` has that role. The access log of a request that this cap refuses has `limit=in_flight`. When the server uses this cap, `WithCallerRateLimits` or [`//dovela:ratelimit`](#rate-limit), the access log of every `429` of a rate limit names the limit that refused the request: `ip`, `caller`, `endpoint_ip`, `endpoint_caller` or `in_flight`.

Behind a proxy on a Unix socket (`srv.Serve` on a Unix listener), connections carry no client address. Add `unix` to `HTTP_TRUSTED_PROXIES` so that the proxy's `X-Forwarded-For` header identifies each client. Without it, all clients share one limit and are logged as `@`. The server logs a warning about this at startup.

### Shared limits: redisdovela

Each replica counts its own requests. With three replicas, a client can send three times the limit. `contrib/redisdovela` stores the counts in Redis or Valkey instead, so that all replicas share them:

```sh
REDIS_URL=rediss://user:password@redis.example.com:6379/0  # REDIS_URL_FILE names a file instead
```

```go
func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	if _, err := redisdovela.Setup(svc, c.Redis); err != nil {
		return nil, err
	}
	...
```

| Variable | Default | |
|---|---|---|
| `REDIS_URL` | | `redis://` or `rediss://` (TLS). Treat it as a secret, because it may contain the password. In production, it must contain credentials. It must also use `rediss://`, unless `REDIS_PLAINTEXT` is set. When it is not set, the feature is off. |
| `REDIS_KEY_PREFIX` | `dovela:ratelimit:` | Prefix of every key. It lets the service share the server with other data. |
| `REDIS_IDEMPOTENCY_PREFIX` | `dovela:idempotency:` | Prefix of the keys for `Idempotency-Key`s. These keys are stored in Redis when `HTTP_IDEMPOTENCY` is on (see [IDEMPOTENCY.md](IDEMPOTENCY.md)). |
| `REDIS_TIMEOUT` | `100ms` | Maximum time for each check, between `1ms` and `1s`. |
| `REDIS_CA_FILE` | | Certificate authorities of the server, for `rediss://` with a private CA. Requires `rediss://`. |
| `REDIS_PLAINTEXT` | `false` | Allows `redis://` (no TLS) in production. Use it for a server that is reached only through a private network or through a sidecar that encrypts the traffic. Without TLS, the password and every key travel in clear text. |
| `REDIS_DOCS_STATE` | `false` | Stores the state of the docs UI in Redis, shared by every replica (see [below](#docs-state-shared-by-replicas)). Requires `REDIS_URL`. |
| `REDIS_DOCS_PREFIX` | `dovela:docs:` | Prefix of the keys of the docs state. |
| `REDIS_APIKEY_REVOCATION` | `false` | Refuses the named API keys listed in the set `<REDIS_APIKEY_PREFIX>revoked`, which every replica shares (see [below](#revoked-api-keys-shared-by-replicas)). Requires `REDIS_URL`. |
| `REDIS_APIKEY_PREFIX` | `dovela:apikeys:` | Prefix of the key of the set of revoked API keys. |
| `REDIS_APIKEY_REFRESH` | `10s` | How often each replica reads the revoked keys. This is how long a revocation takes to apply on all replicas. The minimum is `1s`. |

With Redis configured, every limit of the service is counted in Redis. Each limit costs one round trip per request. The round trip runs a small script that implements the generic cell rate algorithm. The limits of one endpoint and the limits that `WithCallerRateLimits` chooses are counted there too. They need no other setting. The script uses the Redis server's clock, so differences between the replicas' clocks do not matter. Keys expire as soon as their bucket is full again, so an idle client leaves no data behind. Keys longer than 128 bytes are replaced by their hash.

For rate limits, Redis is never a point of failure. When a check fails or takes longer than `REDIS_TIMEOUT`, the replica applies its own in-memory limit to that request. It then skips Redis for one second, so that an outage does not add the timeout to every request. The failure is logged as a warning at most once a minute. If Redis is down at startup, the service starts anyway.

**Limits with long windows.** A key lives until its bucket is full again. That time is between the interval of one request and the burst multiplied by that interval. With the default limit per IP, it is at most two seconds. With `//dovela:ratelimit 3/h`, it is between 20 minutes and one hour, and it never exceeds 24 hours. A limit by address is checked before authentication, so each new address adds a key. Dovela therefore bounds these keys. Each replica lets at most 75,000 keys by address and 75,000 keys by caller of the endpoint limits into Redis at the same time. When that table is full, a replica limits the new clients in its own memory and logs a warning at most once a minute. When several endpoints have a limit by address, the clients of one endpoint take at most half of the table by address, so that a flood on one endpoint leaves room for the others. Without room, a client can make its requests on each replica, so N replicas allow it N times the limit. A place is free again only when the bucket has refilled, and never before 10 minutes. After a flood on an endpoint with `1/h burst=24`, new clients of that endpoint can be limited in this way for up to 24 hours. A flood on two or more endpoints can fill the whole table, and then new clients of every endpoint with a limit by address are limited in this way. Clients that were already counted in Redis keep their count.

Give Redis memory for those 150,000 keys multiplied by the number of replicas. If the same Redis holds other data, `maxmemory-policy volatile-ttl` removes first the keys that expire soonest, which are usually those of the limits. To keep a flood of addresses apart from sessions and other data, give the limits a Redis server of their own, with `redisdovela.NewClient` and `redisdovela.NewLimiter`. A second database number on the same server does not help, because all databases share the memory limit. Lowering `HTTP_RATE_LIMIT_IPV6_PREFIX` also reduces the number of keys that one IPv6 client can create.

When you raise the limit of the settings or of a `//dovela:ratelimit`, a client that had spent the old limit can wait until the old bucket refills, because Redis stores that time. Delete the key of the client to lift the wait at once. With `WithCallerRateLimits`, a caller that changes plan does not have this wait when the new plan refills in a very different time. When both plans refill in about the same time, the wait is less than a fifth of that time.

If you do not use `redisdovela.Setup`, build the pieces yourself. `redisdovela.NewClient(settings)` opens a client that is configured to fail fast. `NewLimiter`, `NewIdempotencyStore`, `NewDocsStore` and `NewAPIKeyRevocations` take that client, a key prefix and a timeout. Pass the results to `dovela.WithRateLimiter(limiter.Allow)`, `dovela.WithIdempotency`, `dovela.WithDocsStore` and `dovela.WithAPIKeyRevocations`.

Any other store works in the same way. Implement `dovela.RateLimiter` and pass it to `dovela.WithRateLimiter`. Keys have the form `ip:<address>` and `caller:<scheme>:<subject>`. The limits that `WithCallerRateLimits` chooses have the key `plan:<n>:<scheme>:<subject>`, where `<n>` is a number that depends on the time that the limit takes to refill. The keys of the limits of one endpoint have the first two forms after `route:<endpoint id>:`, such as `route:sessions.login:ip:203.0.113.7`. The limit that goes with a key can change from one request to the next. Return an error to fall back to the in-memory limit.

### Docs state shared by replicas

By default, each process keeps the state of the docs UI (`/_dovela`) in its own memory. This has the following consequences:

- A reader's session works only on the replica that opened it.
- A single sign-on must return to the replica that started it.
- Each replica counts its own failed sign-ins, so N replicas allow N times the limit.

To avoid these problems, do one of the following. Route all docs requests of a reader to the same replica (sticky sessions). Serve the docs from a single replica. Or set `REDIS_DOCS_STATE=true`. With that setting, `redisdovela.Setup` stores the state in Redis (`dovela.WithDocsStore` with a `redisdovela.DocsStore`), and any replica can serve any reader.

| Key (after `REDIS_DOCS_PREFIX`) | Holds | Expires |
|---|---|---|
| `session:<hex SHA-256 of the session token>` | When the session started, how it started (`key` or `sso`) and the single sign-on reader (subject, name, e-mail, roles), stored as JSON | At the end of the session's lifetime: 12 hours, or 8 hours with single sign-on |
| `seen:<same digest>` | The last use of the session (Unix milliseconds), written at most once a minute | 1 hour after that write. This is the idle timeout. |
| `fail:<client>` | Sign-in attempts of one client (an IPv4 address or an IPv6 `/56`) | 15 minutes after its first attempt |
| `fail:*` | Sign-in attempts of all clients | 15 minutes after its first attempt |
| `start:<client>` | Single sign-ons started by one client (at most 20) | 15 minutes after the first one started |
| `oidc:<hex SHA-256 of the state>` | A single sign-on in progress (`contrib/oidcdovela`), with its nonce, its PKCE verifier and the page to return to | After 10 minutes, or when its callback takes it |

The session token itself is never stored. Its CSRF token is not stored either, because it is derived from the session token. Signing out on any replica deletes the session for all replicas. Each step is one atomic round trip that runs a small script. Counting an attempt is an `INCRBY` that sets the expiry only on the first attempt. A callback takes its sign-in with `GET` and `DEL` in a single step, so the sign-in is accepted only once across all replicas. The limits are those described in [Authentication](AUTHENTICATION.md#signing-in-to-the-docs):

- 10 attempts per client every 15 minutes, counted before the key is compared.
- After 1,000 attempts from all clients, one attempt per client until the `fail:*` window ends.
- 20 single sign-ons started per client.

With the store, the window starts with the first attempt. It does not slide.

The docs behave differently from the rate limits. When the docs state is stored in Redis, the docs require Redis and fail closed. While Redis fails or takes longer than `REDIS_TIMEOUT`, nobody can sign in, and signed-in readers get `503`. The sign-in page explains that the docs cannot check sessions at the moment. The failure is logged at `ERROR`. No access is granted because of a missing answer. The API is not affected.

Anyone who can write these keys can open a docs session. Anyone who can read them can see the readers' names, e-mails and roles. Give the service a Redis account limited to its prefixes, and use `rediss://`. For example, use `~dovela:ratelimit:* ~dovela:docs:* +eval +evalsha +time +get +set +del +exists +incrby +pttl +pexpire`. Add `~dovela:idempotency:*` when `HTTP_IDEMPOTENCY` is on. Add `%R~dovela:apikeys:*` with `+scard +smembers` when `REDIS_APIKEY_REVOCATION` is on. The limit of two simulations at a time still applies per process.

Any other store also works. Implement `dovela.DocsStore` (`Get`, `Set`, `Take`, `Delete`, `Increment`) and pass it to `dovela.WithDocsStore`. `dovela.NewMemoryDocsStore` keeps the state in memory. Use it for tests and for several servers in one process. It holds at most 100,000 keys, with a quota for each kind of key: 20,000 each for `session:`, `seen:`, `fail:` and `oidc:`, 10,000 for `start:`, and 10,000 for any other key. When a kind is full, the store makes room only among the keys of that kind. It removes expired keys first and never removes `fail:*`. As a result, a flood of single sign-ons in progress cannot evict sessions or sign-in counters. Instead, a new `oidc:` key is refused, and the sign-in page answers `503` until some sign-ins expire, which takes ten minutes at most. A store of your own should limit its keys in the same way, or rely on the per-client limits described above.

### Revoked API keys shared by replicas

With `REDIS_APIKEY_REVOCATION=true`, `redisdovela.Setup` refuses the named API keys whose names are members of the set `dovela:apikeys:revoked`. The general form of the set name is `<REDIS_APIKEY_PREFIX>revoked`. This setting uses `dovela.WithAPIKeyRevocations` with a `redisdovela.APIKeyRevocations`. To revoke a key, run `redis-cli SADD dovela:apikeys:revoked billing`, or call `APIKeyRevocations.Revoke` in Go. `SREM` or `Restore` undoes the revocation. A revoked key gets `401 invalid_api_key`, the same answer as an unknown key. [Authentication](AUTHENTICATION.md#rotating-and-revoking-keys) explains the full behavior.

| Key (after `REDIS_APIKEY_PREFIX`) | Holds | Expires |
|---|---|---|
| `revoked` | A set with the names of the revoked named keys. It never holds a key itself. | Never. Remove a name to restore its key. |

Each replica reads the set when it starts, waiting at most 2 seconds. It then reads the set again every `REDIS_APIKEY_REFRESH` in the background, so no request waits for Redis. Each read is one round trip that runs a small script. The script refuses a set with more than 10,000 names. When Redis fails, the replica keeps the last list it read and logs the failure at `ERROR` at most once a minute. A replica that has never read the list revokes nothing. It fails open so that it does not lock out every caller. For this reason, also remove the key from its file or variable.

Anyone who can write the set can lock out any named key. Anyone who can delete from it can restore a revoked key. Give the service read-only access to the set with `%R~dovela:apikeys:*` and `+eval +evalsha +scard +smembers` (Redis 7 or Valkey). The `%R` prefix prevents the `+set` and `+del` permissions granted for the other prefixes from changing the set. Give the operators who revoke keys a separate account with `~dovela:apikeys:* +sadd +srem`, plus `+eval +evalsha` for the Go helpers.

## Limits of one endpoint

The timeouts and the body size of the settings apply to every endpoint. Some endpoints need other values: an export that takes minutes, an upload larger than 1 MiB, or a search that must answer fast or not at all. A directive on the handler changes the limit for that endpoint only. Every other endpoint keeps the values of the server.

| Directive | Replaces, for its endpoint |
|---|---|
| [`//dovela:timeout`](#timeout) | `HTTP_REQUEST_TIMEOUT`. With `read=` and `write=`, also `HTTP_READ_TIMEOUT` for the body and `HTTP_WRITE_TIMEOUT` for the response. |
| [`//dovela:maxbody`](#body-size) | `HTTP_MAX_BODY_BYTES`. |
| [`//dovela:ratelimit`](#rate-limit) | Nothing. It adds a limit to `HTTP_RATE_LIMIT_*` and `HTTP_CALLER_RATE_LIMIT_*`. |

`go tool dovela check` validates the directives (rules [DOV118 and DOV119](RULES.md#endpoints)). The limits travel in the manifest. OpenAPI lists them in the `x-dovela-limits` extension of the operation, with the keys `timeout_ms`, `read_timeout_ms`, `write_timeout_ms`, `max_body_bytes` and `rate_limits`. The page of the endpoint in the docs shows them too. A server does not start with a manifest whose limits are not valid, so a limit is never dropped without notice.

### Timeout

```
//dovela:timeout <D> [read=<R>] [write=<W>]
```

```go
// Export writes the yearly report.
//
//dovela:route GET /reports/{year}
//dovela:file text/csv
//dovela:timeout 5m
func (h *ReportHandler) Export(ctx context.Context, in ExportInput) (dovela.File, error) {
	return h.reports.Export(ctx, in.Year)
}

// Import takes a large file from a slow client.
//
//dovela:route POST /imports
//dovela:accepts text/csv
//dovela:maxbody 200MiB
//dovela:timeout 10m read=10m
func (h *ReportHandler) Import(ctx context.Context, in ImportInput) (ImportResult, error) {
	return h.reports.Import(ctx, in.File.Data)
}

// Search must answer fast or not at all.
//
//dovela:route GET /search
//dovela:timeout 2s
func (h *ReportHandler) Search(ctx context.Context, in SearchInput) (SearchResult, error) {
	return h.reports.Search(ctx, in.Query)
}
```

`D`, `R` and `W` are Go durations, such as `500ms`, `2s`, `1m30s` or `1h`. Each one is a whole number of milliseconds from `1ms` to `1h`. `D` comes first. `read=` and `write=` are optional and can come in any order. An endpoint takes one `//dovela:timeout`.

- **`D`** replaces `HTTP_REQUEST_TIMEOUT` for the endpoint. The context of the handler ends after `D`, and the answer is the same `503 timeout`. `D` can be lower or higher than the setting.
- **`read=R`** replaces `HTTP_READ_TIMEOUT` for the body of the request. The body must arrive within `R`, counted from the moment the endpoint starts to handle the request, which is after authentication. `R` cannot be longer than `D`, and the endpoint must read a body. A body that does not arrive in time gets `400 body_timeout`, as always. Without `read=`, the body keeps `HTTP_READ_TIMEOUT`.
- **`write=W`** replaces `HTTP_WRITE_TIMEOUT` for the response. The response must be written within `W`, counted from the same moment. `W` must be longer than `D`, because the response, or the `503` of a timeout, is written after the handler. Without `write=`, a `D` longer than `HTTP_REQUEST_TIMEOUT` moves the write deadline to `D` plus the margin that the settings keep (`HTTP_WRITE_TIMEOUT` less `HTTP_REQUEST_TIMEOUT`, 5 seconds by default). A `D` that is not longer leaves the write deadline of the server as it is.

The directive applies as follows in the other parts of the server:

- **Files and uploads.** A [file](CONVENTIONS.md#files) that needs more than `HTTP_WRITE_TIMEOUT` to reach a slow client needs a `D` that covers the transfer, or a short `D` with a longer `write=`. An [upload](CONVENTIONS.md#uploads) from a slow client needs `read=`.
- **Event streams and WebSockets.** The directive is not accepted on them. `HTTP_STREAM_MAX_DURATION` bounds a stream, and each WebSocket message is handled within `HTTP_REQUEST_TIMEOUT`.
- **Other transports.** Through `Server.Invoke`, gRPC and messaging, only `D` applies, as the time of the handler. Those transports have their own deadlines for reading and writing.
- **Docs console.** A simulation, or a request sent from the docs, gets `D`, and never more than 30 seconds.
- **Token verification.** A token verifier keeps `HTTP_REQUEST_TIMEOUT`. It runs before the endpoint starts.
- **Idempotency.** The claim of an `Idempotency-Key` lasts as long as a request of the endpoint can last, which is its write deadline. A `write=` below `HTTP_WRITE_TIMEOUT` therefore shortens the claim. The claim never ends before `D`. See [IDEMPOTENCY.md](IDEMPOTENCY.md).
- **Shutdown.** `HTTP_SHUTDOWN_TIMEOUT` still bounds how long a request in progress has to finish. A long endpoint is cut at shutdown like any other.

### Body size

```
//dovela:maxbody <size>
```

```go
// Avatar stores the picture of the caller.
//
//dovela:route PUT /me/avatar
//dovela:accepts image/png image/jpeg
//dovela:maxbody 5MiB
func (h *ProfileHandler) Avatar(ctx context.Context, in AvatarInput) error {
	return h.profiles.SetAvatar(ctx, in.File.ContentType, in.File.Data)
}

// Create takes a short text. The limit is lower than the one of the server.
//
//dovela:route POST /notes
//dovela:maxbody 4KiB
func (h *ProfileHandler) Create(ctx context.Context, in CreateNoteInput) (Note, error) {
	return h.profiles.AddNote(ctx, in.Body.Text)
}
```

`<size>` is a whole number of bytes, or a whole number followed by `KiB`, `MiB` or `GiB`, without a space: `65536`, `512KiB`, `10MiB`, `1GiB`. The units are powers of 1024. `KB`, `MB` and decimals are refused, so that a limit never means two things. An endpoint takes one `//dovela:maxbody`, and it must read a body: a JSON body, a `dovela.Upload`, or an event stream that is opened with `POST` and a body.

The limit replaces `HTTP_MAX_BODY_BYTES` for the endpoint. It can be lower or higher. A larger body gets `413 body_too_large`. The largest value depends on what holds the body: a JSON body takes up to 32MiB and a dovela.Upload up to 1GiB. A JSON body stops at 32 MiB because the value that it is decoded into is not counted by the memory guard, and that value can take several times the size of the text.

A limit above `HTTP_MAX_BODY_BYTES` is a decision about memory. The directive asks for it, and the operator grants it. The server starts only when its body budget is at least twice the limit. The budget is `HTTP_BODY_MEMORY`, or an eighth of the memory limit when that variable is not set (see [Memory](#memory)). Otherwise the server stops at startup with one of these errors. The first one is for a server without a budget, and the second one for a budget that is too small:

```
dovela: endpoint imports.create takes bodies of up to 209715200 bytes (//dovela:maxbody), more than HTTP_MAX_BODY_BYTES (1048576): that needs a body budget; set HTTP_BODY_MEMORY to 419430400 or more, or MEMORY_LIMIT
dovela: endpoint imports.create holds bodies of up to 209715200 bytes: the body budget must be at least twice that (419430400) and is 67108864 (an eighth of the memory limit); raise HTTP_BODY_MEMORY or MEMORY_LIMIT, or lower the limits of the endpoint
```

This applies in every environment, including development and tests. Set `HTTP_BODY_MEMORY`, or run with a memory limit that is large enough. In a test, set the budget in the settings:

```go
s := dovela.DefaultSettings()
s.HTTP.BodyMemory = 512 << 20 // at least twice the largest //dovela:maxbody
```

A limit below `HTTP_MAX_BODY_BYTES` needs no budget. `GRPC_MAX_MESSAGE_BYTES` bounds a gRPC message before the limit of the endpoint applies, and the directive does not raise it ([Transports](TRANSPORTS.md#grpc-grpcdovela)).

### Rate limit

```
//dovela:ratelimit <n>/<window> [burst=<b>] [by=ip|caller]
```

```go
// Login exchanges credentials for a session. Five attempts a minute per address.
//
//dovela:route POST /sessions
//dovela:security none
//dovela:ratelimit 5/m
func (h *SessionHandler) Login(ctx context.Context, in LoginInput) (Session, error) {
	return h.sessions.Open(ctx, in.Body.Email, in.Body.Password)
}

// Export is expensive: each caller may ask for 10 an hour, 2 at once.
//
//dovela:route POST /exports
//dovela:ratelimit 10/h burst=2
func (h *SessionHandler) Export(ctx context.Context, in ExportSessionsInput) (Export, error) {
	return h.sessions.Export(ctx, in.Body.From)
}

// Reset is protected, but attempts with wrong credentials must count as well.
//
//dovela:route POST /password-resets
//dovela:ratelimit 3/h by=ip
//dovela:ratelimit 20/h by=caller
func (h *SessionHandler) Reset(ctx context.Context, in ResetInput) error {
	return h.sessions.Reset(ctx, in.Body.Email)
}
```

`<n>` is the number of requests, from 1 to 1,000,000. `<window>` is `s`, `m` or `h`: one second, one minute or one hour. `burst=` is how many requests can arrive at once, from 1 to 1,000,000. Without it, the burst is `<n>`. A full burst must refill within 24 hours.

The limit is a token bucket, like the limits of the server. It is not a fixed window. `5/m` accepts 5 requests at once and then one every 12 seconds. `10/h burst=2` accepts 2 requests at once and then one every 6 minutes. A client that spends its burst and then uses every new token can therefore make up to `burst` plus `<n>` requests in the first window.

`by=` says who is counted:

- **`by=ip`** counts the client address, in the same way as the limit per IP of the server. It is the default on a public endpoint. The limit is checked before authentication, so requests with wrong credentials count.
- **`by=caller`** counts the authenticated caller. It is the default on an endpoint that requires authentication. It is an error on a public endpoint, which has no caller. All the clients that send the same API key are one caller. If your clients share a key, use `by=ip`.

An endpoint takes at most one limit of each kind. Behind a proxy, `by=ip` needs the proxy in `HTTP_TRUSTED_PROXIES`. Otherwise all clients share the address of the proxy, and one of them can spend the limit of the others ([Behind a reverse proxy](CONFIGURATION.md#behind-a-reverse-proxy)).

A request must pass the limits of the server and the limits of its endpoint. They are checked in this order: the limit per IP of the server, the limit of the endpoint by address, authentication, the limit per caller of the server, and the limit of the endpoint by caller. A request that one limit refuses counts in the limits that were checked before it, and not in the ones after it. The answer is `429 rate_limited` with `Retry-After` in seconds.

The limit applies as follows in the other parts of the server:

- **Event streams and WebSockets.** The limit counts the attempts to open the connection. The messages of a WebSocket are not counted.
- **Other transports.** gRPC calls count like HTTP requests. A message, a job or a call of `Server.Invoke` without a network address counts only in `by=caller`. All the messages of a route send the same credential, so they are one caller. The consumer retries a message over the limit without waiting for `Retry-After`, and moves it to the dead letters after its last attempt, which is about 5 minutes with the default settings. Do not put a limit with a long window on an operation that a consumer calls ([Consuming](TRANSPORTS.md#consuming)).
- **Idempotency.** A retry with the same `Idempotency-Key` counts as a request. A `429` is never stored as the answer of the key.
- **CORS.** A preflight request does not count in the limit of an endpoint. It counts in the limit per IP of the server.
- **Docs console.** Simulations do not count.
- **Replicas.** Without a shared limiter, each replica counts alone, so N replicas allow N times the limit. Use [`redisdovela`](#shared-limits-redisdovela) for a limit that must hold across replicas.

In memory, the endpoint limits by address share one table of at most 100,000 clients, and the limits by caller share another one of the same size. A flood of addresses therefore never makes the server forget a caller. When a table is full, a new client takes the place of a client whose bucket has refilled, or of the one that will refill first among a few chosen at random. An attacker with more addresses than the table holds can then make the server forget a client that had spent its limit, and that client gets a new burst. The server logs a warning at most once a minute when this happens. This also crosses endpoints, because they share the table: a flood on one endpoint can reset the limits of another. Clients that are counted in Redis do not have this problem. Clients that Redis had no room for are counted in a table of 25,000 in the memory of each replica, and they do.

A limit by address slows down one client that guesses passwords. It does not stop an attacker who tries one account from many addresses. The application must also limit the failed attempts of each account.

`HTTP_ENDPOINT_RATE_LIMITS=false` turns off every `//dovela:ratelimit`. Use it in test environments, where a suite may sign in many times in a minute. In production, the server then logs a warning at startup.

### What a longer time or a larger body costs

A request holds its room in the body budget until it is answered. A client that stops sending or reading holds that room, together with a connection and a slot of `HTTP_MAX_IN_FLIGHT`. With the settings of the server, it holds them for 15 or 35 seconds at most. With a directive, it can hold them for up to one hour. An event stream that is opened with a body holds the room of that body for as long as it is open, up to `HTTP_STREAM_MAX_DURATION`, because its handler still has the input. This does not depend on the directive, but `//dovela:maxbody` raises what one stream holds. Authentication does not remove this risk, because any holder of a valid credential can do it.

An endpoint is called extended here when its body limit is above `HTTP_MAX_BODY_BYTES`, its `read=` is above `HTTP_READ_TIMEOUT`, or its write deadline is above `HTTP_WRITE_TIMEOUT`. Dovela bounds what extended endpoints can hold in two ways:

- **Half of the body budget.** The requests of all extended endpoints together take at most half of the budget, for their bodies and for the files that they answer with. A request on any other endpoint always finds the other half free of them. There is one exception, which is a file larger than that half. It takes the whole half, and the budget counts its full size, as on any other endpoint, so the budget is never exceeded. While that file is written, the other endpoints have less than half. Two kinds of copies count in the whole budget and not in that half: compressed copies of responses, which take at most a quarter of the budget together, and the copy of a file for an invocation with an `Idempotency-Key`. `HTTP_MAX_FILE_BYTES` bounds the size of a file. In production, the server logs a warning at startup when an extended endpoint answers with files and `HTTP_MAX_FILE_BYTES` is above half of the budget. For example, a container of 512 MiB has a budget of 64 MiB, so extended endpoints share 32 MiB. With `//dovela:maxbody 10MiB` and `read=10m`, three uploads that stop fill that half for ten minutes each. With `//dovela:timeout 5m` on an endpoint that answers with files of 16 MiB, two clients that do not read fill it for five minutes. During that time the other extended endpoints answer `503 overloaded`, and every other endpoint keeps 32 MiB. The server needs a body budget for this. Without a budget, nothing bounds the bodies of any endpoint, as described in [Memory](#memory). With a budget, the server starts only when the budget is at least twice the largest body that an extended endpoint reads. That body is the `//dovela:maxbody` of the endpoint, or `HTTP_MAX_BODY_BYTES` without one. When [idempotency](IDEMPOTENCY.md) is on, this includes a `POST` or `PATCH` endpoint that binds no body, because the body of a request with an `Idempotency-Key` is read. The startup error says so. A larger budget solves it, and so does `//dovela:noidempotency` on that endpoint.
- **Requests per client.** `HTTP_MAX_IN_FLIGHT_PER_CLIENT` caps how many requests one client holds at the same time (see [Rate limits](#rate-limits)). In production, the server logs a warning at startup when an endpoint is extended and this cap is off. Event streams are not counted by this cap. `HTTP_MAX_STREAMS_PER_CLIENT` limits them, and its default is 100. In production, the server also logs a warning when an event stream has a raised body limit and the streams that one client may open can fill the half.

The deadlines of the endpoint start after authentication. A client without credentials never gets the longer times on a protected endpoint. On a public endpoint, every client gets them. `dovela check` therefore warns (DOV118) about a public endpoint that gives more than one minute or takes bodies over 1 MiB. Require authentication on such an endpoint when you can. If you cannot, add a [`//dovela:ratelimit`](#rate-limit), which bounds how often each address can do it. `dovela check` then no longer warns.

## Timeouts

Every request has a time limit, whatever the handler does. [Configuration](CONFIGURATION.md#standard-variables) lists the values and their defaults.

| Variable | Default | Bounds |
|---|---|---|
| `HTTP_READ_HEADER_TIMEOUT` | `5s` | Reading the request headers. A connection that sends nothing is closed when this time ends. |
| `HTTP_READ_TIMEOUT` | `15s` | Reading the whole request, including the body. |
| `HTTP_REQUEST_TIMEOUT` | `30s` | The handler. This includes its context and every query and call made with that context. |
| `HTTP_WRITE_TIMEOUT` | `35s` | Writing the response. It must be longer than `HTTP_REQUEST_TIMEOUT`. |
| `HTTP_IDLE_TIMEOUT` | `60s` | Keeping an idle keep-alive connection open. |

`HTTP_REQUEST_TIMEOUT` starts after authentication. A token verifier gets its own deadline of the same length ([Authentication](AUTHENTICATION.md#your-own-verifier)). When the timeout passes, the handler's context is canceled. An error caused by the cancellation is answered with `503 timeout` and the message "The request took too long to complete.", without `Retry-After`. Such an error is `context.DeadlineExceeded`, or a canceled call of a request whose time ran out. The handler is not stopped from outside. Code that ignores its context keeps running, and `HTTP_WRITE_TIMEOUT` cuts off its response. Pass the context to every database query and every outbound call, as the generated code and the framework's integrations do. If your code returns a fault for a timeout of its own, such as a call limited by a shorter deadline, that fault keeps its own code.

`//dovela:timeout` changes these values for one endpoint: the time of the handler and, with `read=` and `write=`, the time to read its body and to write its response. `HTTP_READ_TIMEOUT` and `HTTP_WRITE_TIMEOUT` are then the defaults of every other endpoint. See [Limits of one endpoint](#timeout).

`HTTP_REQUEST_TIMEOUT` limits event streams and WebSockets only until they start. After that, `HTTP_STREAM_MAX_DURATION` applies, and each WebSocket message must be handled within `HTTP_REQUEST_TIMEOUT` ([Realtime](REALTIME.md#limits-and-settings)).

## Circuit breakers

When a dependency is down, every request waits for its timeout and then fails. Meanwhile, the calls pile up on the dependency and delay its recovery. A circuit breaker detects that calls keep failing. For a period of time, it then makes them fail immediately.

Enable circuit breakers in `dovela.json` and regenerate the code:

```json
"resilience": { "breakers": true }
```

The generated decorators of outbound ports, which also record spans, then route each call through the breaker of its port. This applies to every call that takes a `context.Context` and returns an `error`. Nothing else changes in your code. Without this setting, the generated code has no breakers.

A breaker works as follows:

1. **Closed.** Calls go through. Their outcomes are counted over a sliding window (`BREAKER_WINDOW`).
2. **Open.** The breaker opens when at least `BREAKER_MIN_CALLS` calls were made and at least the share `BREAKER_FAILURE_RATIO` of them failed. For `BREAKER_OPEN_FOR`, calls to the port fail immediately with `503 dependency_unavailable`, without reaching the dependency. The `Retry-After` header gives the remaining time, with a minimum of 1 second.
3. **Half open.** Next, `BREAKER_HALF_OPEN_CALLS` probe calls go through. Other calls keep failing immediately, with `Retry-After: 1`. If the probes succeed, the breaker closes. If one probe fails, the breaker opens again. A probe that never reports back, for example because its goroutine was abandoned, does not keep the breaker half open forever. After another `BREAKER_OPEN_FOR`, the breaker opens again and later lets new probes through.

The error that the port returns decides whether a call counts as a failure:

| Error | Counts as |
|---|---|
| `nil` | Success |
| A fault that is a valid answer: `NotFound`, `Conflict`, `Invalid`, `Unprocessable`, `Forbidden`, `NotImplemented`… | Success, because the dependency answered |
| An error that is not a fault, `fault.Internal`, `fault.Unavailable` (such as `gormdovela`'s `database_unavailable`), or a deadline | Failure |
| `transaction_conflict`: a deadlock or serialization failure reported by `gormdovela` or `sqldovela` | Not counted, because the database answered |
| A request that the client canceled | Not counted |

For example, a thousand `book_not_found` errors never open a breaker. A database that refuses connections does open it.

| Variable | Default | |
|---|---|---|
| `BREAKER_ENABLED` | `true` | `false` lets every call through without regenerating the code. |
| `BREAKER_FAILURE_RATIO` | `0.5` | Between `0.01` and `1`. |
| `BREAKER_MIN_CALLS` | `20` | Number of calls in the window before the ratio is applied. This prevents a few errors on a quiet service from opening the breaker. The minimum is `1`. |
| `BREAKER_WINDOW` | `10s` | The minimum is `1s`. |
| `BREAKER_OPEN_FOR` | `15s` | The minimum is `1s`. |
| `BREAKER_HALF_OPEN_CALLS` | `3` | The minimum is `1`. |

In code, these settings are the fields of `Settings.Breakers`.

### Values for one port

`BREAKER_PORTS` gives some ports values of their own. Each entry is the name of a port and what changes for it. Entries are separated by commas:

```sh
BREAKER_PORTS="PaymentGateway failure_ratio=0.3 min_calls=5 open_for=10s, Mailer enabled=false"
```

- The keys are `enabled`, `failure_ratio`, `min_calls`, `window`, `open_for` and `half_open_calls`. They have the same limits as the variables above. A key that an entry does not give has the value of its variable.
- The name of a port is the name of its interface without the package: `BookRepository`, and not `ports.BookRepository`, which is how the docs and the manifest show it. When several ports of the application have the same name, write the path of the package before it, with dots: `internal.orders.ports.Store`. These are also the names in `dovela.port` and in the log of a breaker. A name that is not one of these logs a warning at startup, with the list of valid names in `outbound_ports`.
- With `enabled=false`, the port has no breaker. With `BREAKER_ENABLED=false` and `enabled=true` in one entry, only that port has one.
- An entry that cannot be read stops the startup, and the error gives its position. There can be at most 64 entries.

There is one breaker per port and per replica. If the `BookRepository` breaker opens, calls to `PaymentGateway` are not affected. Breakers are stored in the request context. Work that runs outside requests, such as jobs and consumers, shares them by starting from `server.Context(ctx)`.

Each state transition is logged once. The opening of a breaker is logged as a warning. Calls refused while the breaker is open appear in the access log as warnings, not as errors. With `contrib/oteldovela`, the `dovela.circuit.transitions` counter counts transitions by port and state (`dovela.port`, `dovela.circuit.from`, `dovela.circuit.state`). The span of the call that caused a transition gets a `circuit_breaker.state_change` event. Your own observer receives the transitions through `Observer.CircuitChange`.

With breakers enabled, the docs and OpenAPI list `503 dependency_unavailable` on every endpoint whose flow calls an outbound port. Handlers can identify this error with `errors.Is(err, dovela.ErrDependencyUnavailable)`.

## Graceful shutdown

`Server.ListenAndServe`, which `Run` calls, serves requests until it receives `SIGINT` or `SIGTERM`, or until its context is canceled. It then logs `dovela: shutting down` and performs these steps:

1. It stops accepting connections and closes the idle connections.
2. It ends the [event streams](REALTIME.md) immediately. It closes WebSockets with code `1001` after the message in progress is answered, so that their clients connect to another replica.
3. It waits for the requests in progress, for at most `HTTP_SHUTDOWN_TIMEOUT` (`20s`).
4. It stops the other transports (gRPC, message consumers) at the same time and within the same time limit.

A second signal ends the process immediately. When the time limit is reached, the connections that are still busy are closed, which cancels their requests. Their handlers get 3 more seconds to return, and the server returns an error (`dovela: shutdown: …`). If a transport fails while serving, all transports stop in the same way, and the log shows `dovela: shutting down after a failure`.

`Run` then calls the `OnStop` functions, such as closing the database or flushing traces. It calls them in reverse order of registration, so they never close something that a request still uses. Their errors are logged as warnings. The process exits with status 1 when the server stopped with an error, and with status 0 otherwise. Revoked API keys keep being refreshed until the server has stopped, so requests made during the shutdown are also checked.

The orchestrator must wait longer than the shutdown takes. In Kubernetes, set `terminationGracePeriodSeconds` (30 by default) higher than `HTTP_SHUTDOWN_TIMEOUT` plus a few seconds. A load balancer may still send new connections for a short time after the signal. A short `preStop` sleep gives it time to remove the pod first.
