# Running a service

**English** · [Español](es/CONFIGURATION.md)

`dovela.Run` starts a service from environment variables. It reads and checks the configuration, builds the logger and calls your start function. It then serves requests and shuts down gracefully. With `Run`, the body of `main` takes two lines:

```go
//go:generate go tool dovela generate

type Config struct {
	dovela.Settings                      // APP_*, API_KEYS*, HTTP_*, MEMORY_*, BREAKER_*, DOCS_*, LOG_*, AUDIT_LOG, AUDIT_USER_AGENT
	DB   sqlserver.Settings              // DB_HOST, DB_NAME, DB_USER, DB_PASSWORD…
	Pool gormdovela.Settings             // DB_MAX_OPEN_CONNS, DB_SLOW_QUERY_THRESHOLD…
	RequireIfMatch bool `env:"HTTP_REQUIRE_IF_MATCH"` // your own variables
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	db, err := gormdovela.Setup(svc, c.DB.Dialector(c.Name), c.Pool)
	if err != nil {
		return nil, err
	}
	return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
}

func main() {
	cfg := Config{Settings: dovela.Settings{Name: "shop"}}
	dovela.Run(&cfg, cfg.Start)
}
```

Using `Run` is optional. You can also write your own `main` with `dovelagen.New` and `ListenAndServe`. See [Settings and options](#settings-and-options).

## What Run does

1. If you pass the argument `healthcheck`, `Run` calls `/healthz` on `127.0.0.1`. It uses the port in `HTTP_PORT`, or the port set in code, or `8080`. It exits with status 0 if the endpoint answers `200` within 3 seconds, and with status 1 otherwise. When `HTTP_TLS_CERT_FILE` is set, the probe uses HTTPS and does not verify the certificate. The command reads only these two variables, so a configuration problem does not make the probe fail. A container image therefore needs neither a shell nor curl: `HEALTHCHECK CMD ["/app/api", "healthcheck"]`.
2. It loads the configuration with `env.Load`. It then applies the rules of `Settings` and calls `Check(dovela.Settings)` on every nested struct that implements `dovela.Checker`.
3. If the configuration has errors, it prints **all** of them together under "configuration is invalid:" and exits with status 1. A configuration without `Settings` is a programming error, and the process exits with status 2. `Run(nil, start)` loads only `Settings`.
4. It builds the logger (`Settings.Logger`), sets it as the default `slog` logger and calls your start function with a `*dovela.Service`. If the start function returns an error, `Run` logs it and exits with status 1.
5. It serves requests until it receives SIGINT or SIGTERM. It then shuts down and runs the `OnStop` functions in reverse order. If the server stops with an error, the process exits with status 1.

Messages use the language set in `APP_LANGUAGE`, or the `Language` set in code.

## Loading variables: package env

`env.Load(&cfg)` fills any struct from the environment. Run calls it for you. You can also call it directly, for example in tests together with `env.WithLookup`.

| Tag | Meaning |
|---|---|
| `env:"NAME"` | The variable that sets the field. Nested structs without this tag are also filled. |
| `default:"30s"` | The value used when the variable is unset and the field is still zero. If code sets a non-zero value before loading, that value becomes the default instead. A zero set in code cannot act as a default, because Go cannot tell it apart from a field that was never set. For example, `RateLimitRPS: 0` becomes `20`. To turn off such a setting, set the variable (`HTTP_RATE_LIMIT_RPS=0`). You can also change the field after loading, in the start function before `svc.Options()`. |
| `required:"true"` | The field must have a non-zero value after loading. The value can come from its variable or from code. |
| `secret:"true"` | `NAME_FILE` can name a file that holds the value. The file takes precedence over `NAME`. The value never appears in a message. See [Secrets in files](#secrets-in-files). |
| `oneof:"a\|b"` | The allowed values. A leading `\|` also allows an empty value. |
| `min:"1"`, `max:"10"` | Bounds for numbers and durations. |

Leading and trailing spaces are removed from values, and an empty variable counts as unset. Durations use the Go format (`500ms`, `10s`, `1h30m`). Booleans accept `true`, `false`, `1` and `0`, and the other forms of Go's `strconv.ParseBool`, such as `TRUE` and `t`. Floating-point values must be finite. `NaN`, `Inf` and `-Inf` are rejected, because no comparison with a bound would work on them.

The supported types are strings, booleans, integers, floats, `time.Duration`, slices of strings (comma-separated values) and pointers to these types. A pointer without a default stays nil when its variable is unset. This lets you tell "unset" apart from "false".

If a struct has a `Validate() error` method, it is validated after loading. The same applies to every struct inside it. Load collects all problems before it returns, so a single run reports all of them.

### Secrets in files

A variable marked `secret:"true"` can be read from a file. This is how Docker and Kubernetes provide secrets. With `NAME_FILE=/run/secrets/name`, the file is read, leading and trailing spaces and newlines are removed, and the content is used instead of `NAME`. If the file cannot be read, that is a configuration error (`NAME_FILE: cannot read the file`). Messages never include a secret value.

| Variable | File variant | Package |
|---|---|---|
| `API_KEYS` | `API_KEYS_FILE` (keys separated by commas) | `dovela` |
| `API_KEYS_NAMED` | `API_KEYS_NAMED_FILE` (one entry per line) | `dovela` |
| `DOCS_ACCESS_KEY` | `DOCS_ACCESS_KEY_FILE` | `dovela` |
| `DB_PASSWORD` | `DB_PASSWORD_FILE` | the dialect packages of `gormdovela` and `sqldovela` |
| `DOCS_OIDC_CLIENT_SECRET` | `DOCS_OIDC_CLIENT_SECRET_FILE` | `oidcdovela` |
| `OIDC_INTROSPECTION_CLIENT_SECRET` | `OIDC_INTROSPECTION_CLIENT_SECRET_FILE` | `oidcdovela` |
| `OIDC_CLIENT_SECRET` | `OIDC_CLIENT_SECRET_FILE` | `oidcdovela` (`ClientSettings`) |
| `REDIS_URL` | `REDIS_URL_FILE` | `redisdovela` |
| `RABBITMQ_URL` | `RABBITMQ_URL_FILE` | `rabbitdovela` |
| `KAFKA_PASSWORD` | `KAFKA_PASSWORD_FILE` | `kafkadovela` |
| `MESSAGING_SIGNING_KEYS` | `MESSAGING_SIGNING_KEYS_FILE` | `messaging` |

Your own fields get the same behavior when you add `secret:"true"`. When `API_KEYS_RELOAD` is set, the files of `API_KEYS_FILE` and `API_KEYS_NAMED_FILE` are read again while the service runs. All other files are read once, at startup.

## Standard variables

All of these variables are optional. The framework sets the default values.

| Variable | Default | |
|---|---|---|
| `APP_NAME` | | The service name. It appears as the `service` attribute in logs and as the title of the docs. Pass it to the dialect packages (`Dialector(c.Name)`, `Source(c.Name)`) to name the database connection. |
| `APP_VERSION` | `dev` | The `version` attribute in logs. |
| `APP_ENV` | `development` | `development`, `test` or `production`. In production, the docs and simulations are off by default, and the [production rules](#production-rules) apply. |
| `APP_LANGUAGE` | `en` | `en` or `es`. It sets the language of the framework's messages to clients and of its configuration errors. |
| `API_KEYS` | | API keys separated by commas. Each key must have at least 24 characters, and the same key cannot appear twice. Having several keys allows you to rotate them. |
| `API_KEYS_NAMED` | | Named API keys with scopes and an expiry date, in the format `name\|scope1 scope2\|YYYY-MM-DD\|key`, separated by commas. The scopes and the date may be empty. A key remains valid until the end of that date (UTC). See [Authentication](AUTHENTICATION.md#named-api-keys). |
| `API_KEYS_FILE`, `API_KEYS_NAMED_FILE` | | Files that hold the keys instead of the variables. In the first file, keys are separated by commas. In the second file, each line holds one entry. See [Secrets in files](#secrets-in-files). |
| `API_KEYS_RELOAD` | `0` (off) | How often, at most, the service checks the files of `API_KEYS_FILE` and `API_KEYS_NAMED_FILE` for changes. The check happens when a request presents a key, and changes apply without a restart. The value is `0` or at least `1s`. If the new content is invalid, the error is logged and the current keys remain in use. Keys given directly in the variables cannot change. See [Authentication](AUTHENTICATION.md#rotating-and-revoking-keys). |
| `HTTP_PORT` | `8080` | From `1` to `65535`. |
| `HTTP_READ_HEADER_TIMEOUT`, `HTTP_READ_TIMEOUT`, `HTTP_WRITE_TIMEOUT`, `HTTP_IDLE_TIMEOUT` | `5s`, `15s`, `35s`, `60s` | Time limits for reading the headers, reading the whole request, writing the response and keeping an idle connection open. Each must be at least `1ms`. `HTTP_READ_TIMEOUT` and `HTTP_WRITE_TIMEOUT` are the defaults of every endpoint. See [Limits of one endpoint](RESILIENCE.md#limits-of-one-endpoint). |
| `HTTP_REQUEST_TIMEOUT` | `30s` | The time limit for each request, including its database queries. It must be shorter than `HTTP_WRITE_TIMEOUT`, so that the timeout response can still be written. It is the default of every endpoint. See [Limits of one endpoint](RESILIENCE.md#limits-of-one-endpoint). |
| `HTTP_SHUTDOWN_TIMEOUT` | `20s` | How long requests in progress have to finish after a stop signal. At least `1ms`. Connections that are still busy after that time are closed. A second signal stops the service immediately. |
| `HTTP_MAX_BODY_BYTES` | `1048576` (1 MiB) | The largest request body allowed. At least `1`. A larger body gets `413 body_too_large`. It also bounds the files that endpoints take as [uploads](CONVENTIONS.md#uploads). It is the default of every endpoint. See [Limits of one endpoint](RESILIENCE.md#limits-of-one-endpoint). |
| `HTTP_MAX_FILE_BYTES` | `16777216` (16 MiB) | The largest file that a handler can answer with (`dovela.File`, see [Files](CONVENTIONS.md#files)). At least `1`. A larger file is not sent: the client gets `500 internal_error`, and the log names the file and its size. |
| `HTTP_TRUSTED_PROXIES` | | Addresses or CIDR ranges of trusted proxies, separated by commas. The `X-Forwarded-For` and `X-Forwarded-Proto` headers are used only when they come from these proxies. The value `unix` trusts the peers of a unix socket. See [Behind a reverse proxy](#behind-a-reverse-proxy). |
| `HTTP_CORS_ORIGINS` | | Browser origins separated by commas (`https://app.example.com`). The value `*` is allowed only outside production. |
| `HTTP_RATE_LIMIT_RPS`, `HTTP_RATE_LIMIT_BURST` | `20`, `40` | The limit for each client IP. An RPS of `0` turns the limit off. When the limit is on, the burst must be at least 1. |
| `HTTP_CALLER_RATE_LIMIT_RPS`, `HTTP_CALLER_RATE_LIMIT_BURST` | `0`, `0` | The limit for each authenticated caller (API key or token subject), regardless of its IP. `0` turns the limit off. When the limit is on, the burst must be at least 1. `dovela.WithCallerRateLimits` chooses the limit of each caller in code. See [Rate limits](RESILIENCE.md#rate-limits). |
| `HTTP_RATE_LIMIT_IPV6_PREFIX` | `64` | The size in bits of the IPv6 block that the limits by address count as one client, from `48` to `64`. Use `56` or `48` when providers give each subscriber a block of that size. IPv4 addresses are always counted one by one. See [Rate limits](RESILIENCE.md#rate-limits). |
| `HTTP_ENDPOINT_RATE_LIMITS` | on | `false` turns off the limits that endpoints declare with `//dovela:ratelimit`. It is meant for test environments. In production, the server logs a warning at startup when it is off. See [Limits of one endpoint](RESILIENCE.md#rate-limit). |
| `HTTP_MAX_IN_FLIGHT` | `0` | The number of API requests handled at the same time. A request above this number waits up to `HTTP_QUEUE_TIMEOUT` for a free slot, and then gets `503 overloaded`. `0` turns the limit off. |
| `HTTP_QUEUE_TIMEOUT` | `100ms` | How long a request waits for a free slot when `HTTP_MAX_IN_FLIGHT` is reached. It is also how long a request waits for room for its body when `HTTP_BODY_MEMORY` is reached. When `HTTP_MAX_IN_FLIGHT` is set, this value must be shorter than `HTTP_REQUEST_TIMEOUT`. |
| `HTTP_MAX_IN_FLIGHT_PER_CLIENT` | `0` | The number of API requests of one client handled at the same time, on each replica. A client is the authenticated caller, or the client address when the request is not authenticated. A request above this number gets `429 rate_limited` immediately. `0` turns the limit off. See [Rate limits](RESILIENCE.md#rate-limits). |
| `HTTP_MAX_STREAMS`, `HTTP_MAX_STREAMS_PER_CLIENT` | `1000`, `100` | The number of event streams and WebSockets open at the same time, in total and for each authenticated caller (or each client IP when there is no caller). Above these limits, a client gets `503 overloaded` or `429 too_many_streams`. `0` turns a limit off. When the memory guard sets the connection cap, streams can use at most three quarters of it, also when `HTTP_MAX_STREAMS` is `0`. See [Real time](REALTIME.md#limits-and-settings). |
| `HTTP_STREAM_MAX_DURATION`, `HTTP_STREAM_HEARTBEAT` | `1h`, `15s` | The first variable sets how long an event stream lasts before the client must reconnect. `0` means no limit. The second sets how often the server sends data on a stream with no activity. It must be at least `1s`. Keep it shorter than the idle timeout of any proxy. |
| `HTTP_IDEMPOTENCY`, `HTTP_IDEMPOTENCY_TTL` | `false`, `24h` | Turns on `Idempotency-Key` support for `POST` and `PATCH`, and sets how long responses are replayed (at least `1s`). See [IDEMPOTENCY.md](IDEMPOTENCY.md). To list the header in the docs and in OpenAPI, also set `http.idempotency` in `dovela.json` (see [IDEMPOTENCY.md](IDEMPOTENCY.md#in-the-docs-and-openapi)). |
| `HTTP_ALLOWED_HOSTS` | any host | The `Host` values that the server answers, separated by commas. Other hosts get `421`. See [below](#https-hosts-and-connections). |
| `HTTP_TLS_CERT_FILE`, `HTTP_TLS_KEY_FILE` | | The PEM certificate chain and key. Set both to serve HTTPS. The files are reloaded when they change. |
| `HTTP_MAX_CONNECTIONS` | `0` | The number of connections open at the same time. With `0`, if the memory guard is on and a memory limit is set, the cap is one connection per 2 MiB of the limit (at least 32). Otherwise there is no cap. |
| `HTTP_BODY_MEMORY` | `0` | The number of bytes of request bodies read at the same time. A request above this amount waits up to `HTTP_QUEUE_TIMEOUT` for room, and then gets `503 overloaded`. With `0`, if the memory guard is on and a memory limit is set, the bound is an eighth of the limit (at least `HTTP_MAX_BODY_BYTES`). Otherwise there is no bound. A value set by hand must be at least `HTTP_MAX_BODY_BYTES`. Files that handlers answer with take room from the same bound while they are written. It must be at least twice the largest body limit that an endpoint raises with `//dovela:maxbody`. |
| `HTTP_SOCKET_BUFFER` | `0` | The size in bytes of the receive and send buffers that the operating system keeps for each connection. At least `4096`. With `0`, if the memory guard is on and a memory limit is set, the size is 64 KiB. Otherwise the system values apply, and these buffers can grow to several MiB. |
| `MEMORY_GUARD` | `true` | Keeps the service within its memory limit. Go's memory limit, the connections, their buffers and the request bodies each get a share of it. While the memory is nearly exhausted, new requests get `503 overloaded`. Without a memory limit, this setting has no effect. See [Resilience](RESILIENCE.md#memory). |
| `MEMORY_LIMIT` | `0` | The memory that the service may use, in bytes. At least `16777216` (16 MiB). With `0`, the limit of the container applies, if there is one. |
| `BREAKER_ENABLED`, `BREAKER_FAILURE_RATIO`, `BREAKER_MIN_CALLS`, `BREAKER_WINDOW`, `BREAKER_OPEN_FOR`, `BREAKER_HALF_OPEN_CALLS` | `true`, `0.5`, `20`, `10s`, `15s`, `3` | Settings of the circuit breakers on outbound ports, when `dovela.json` turns them on. The ratio goes from `0.01` to `1`. The time windows must be at least `1s`, and the counts at least `1`. See [Resilience](RESILIENCE.md#circuit-breakers). |
| `DOCS_ENABLED` | on, except in production | |
| `DOCS_PREFIX` | `/_dovela` | The path under which the docs are served. Application routes under this path are rejected. |
| `DOCS_ACCESS_KEY` | | The key used to sign in to the docs. At least 32 characters. It must be different from every API key, including named keys. It is optional when single sign-on is configured (`DOCS_OIDC_*`, see [Authentication](AUTHENTICATION.md#signing-in-to-the-docs)). The docs need one of the two. |
| `DOCS_SIMULATION` | on, except in production | Applies only while the docs are on. It needs a simulator. `gormdovela.Setup` and `sqldovela.Setup` add one. |
| `DOCS_INSECURE_COOKIE` | `false` | Removes the `Secure` flag from the session cookie. Use it only for plain HTTP during local development. |
| `DOCS_LANGUAGE` | the service language | `en` or `es`. The language in which the docs open. |
| `DOCS_READ_ROLES` | | **Required with single sign-on** (`DOCS_OIDC_CLIENT_ID`) in every environment. It lists the roles that may read the docs, separated by commas. Use `*` to let every account of the provider read them. A reader without any of these roles does not get a session. Sessions opened with the access key are not affected. See [Authentication](AUTHENTICATION.md#signing-in-to-the-docs). |
| `DOCS_SEND_ROLES`, `DOCS_SIMULATE_ROLES` | | The roles that may send live requests and run simulations from the docs, separated by commas. When unset, every signed-in reader may do so. When set, only single sign-on readers with one of the roles may do so. Sessions opened with the access key have no roles. See [Authentication](AUTHENTICATION.md#signing-in-to-the-docs). |
| `DOCS_DEAD_LETTER_ROLES` | | The roles that may view, requeue and discard dead letters in the docs (with `WithDeadLetters`), separated by commas. When unset, every docs reader may do so. When set, only single sign-on readers with one of the roles may do so. See [Transports](TRANSPORTS.md#the-dead-letters-page). |
| `DOCS_TASK_ROLES` | | The same for scheduled tasks (with `WithTasks`). It lists the roles that may view, run and pause them. See [Scheduled tasks](SCHEDULING.md#the-page-of-the-docs). |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. |
| `LOG_FORMAT` | `json` | `json` or `text`. |
| `AUDIT_LOG` | `false` | Writes one `audit` record for each request that changes state and for each `401`/`403` response. See [Observability](OBSERVABILITY.md#audit-log). |
| `AUDIT_USER_AGENT` | `false` | Adds the client's `User-Agent` to the audit records. It needs `AUDIT_LOG` or `WithAuditSink`; without them, a warning is logged at startup. See [Observability](OBSERVABILITY.md#your-own-audit-records). |

`contrib/redisdovela` adds two more variables. `REDIS_DOCS_STATE` shares the docs sessions among replicas. `REDIS_APIKEY_REVOCATION` revokes named API keys on every replica. See [below](#shared-rate-limits-redisdovela).

### Production rules

In production (`APP_ENV=production`), the service refuses to start in any of these cases:
- Simulations are on. This means `DOCS_SIMULATION=true` while the docs are on, or a simulator added in code with `WithSimulator`.
- `DOCS_INSECURE_COOKIE` is true while the docs are on.
- `LOG_LEVEL` is `debug`.
- `HTTP_CORS_ORIGINS` is `*`.
- `HTTP_TRUSTED_PROXIES` contains a range wider than `/8` (IPv4) or `/16` (IPv6), such as `0.0.0.0/0` or `::/0`. Such a range would trust `X-Forwarded-For` from almost any source. Any client could then choose its own IP and avoid the rate limit per IP.

The integrations add their own rules. `Run` checks them together with the rest:

| Package | Required in production |
|---|---|
| `gormdovela/sqlserver`, `sqldovela/sqlserver` | `DB_ENCRYPT` is `true` or `strict`, and `DB_TRUST_SERVER_CERTIFICATE` is false. |
| `gormdovela/postgres`, `sqldovela/postgres` | `DB_SSLMODE` is `verify-full` or `verify-ca`. |
| `gormdovela/mysql`, `sqldovela/mysql` | `DB_TLS` is `true`. |
| `oidcdovela` | `OIDC_ISSUER`, `OIDC_EXTRA_ISSUERS`, `OIDC_JWKS_URL`, `OIDC_INTROSPECTION_URL`, `OIDC_TOKEN_URL`, `DOCS_OIDC_ISSUER` and `DOCS_OIDC_REDIRECT_URL` use `https`. |
| `redisdovela` | `REDIS_URL` includes credentials. It also uses `rediss://`, unless `REDIS_PLAINTEXT=true`. |
| `grpcdovela` | `GRPC_TLS_CERT_FILE` and `GRPC_TLS_KEY_FILE` are set, or `grpcdovela.WithTLSConfig` provides a TLS configuration, unless `GRPC_PLAINTEXT=true`. `grpcdovela.Setup` performs this check, because only this function sees the options. |
| `rabbitdovela` | `RABBITMQ_URL` includes an account other than `guest`, with a password. It also uses `amqps://`, unless `RABBITMQ_PLAINTEXT=true`. |
| `kafkadovela` | `KAFKA_TLS=true`, unless `KAFKA_PLAINTEXT=true`. A connection without credentials is logged as a warning. |

### Startup warnings

Some settings work but need attention. The service logs them as warnings at startup instead of refusing to start:
- Production without TLS (`HTTP_TLS_CERT_FILE`) and without a trusted proxy (`HTTP_TRUSTED_PROXIES`). In this case, traffic may travel as plain text.
- A wide trusted proxy range outside production.
- A key in `API_KEYS` that is easy to guess. This means fewer than 8 distinct characters, or a short pattern that repeats.
- A named API key that has expired, or that expires within 14 days. An expired key is refused. The keys are checked again after each reload.
- Named API keys with scopes while no endpoint declares `//dovela:scope` or `//dovela:anyscope`. In this case, the scopes restrict nothing.
- A unix socket listener without `unix` in `HTTP_TRUSTED_PROXIES`.
- `HTTP_ENDPOINT_RATE_LIMITS=false` in production, when an endpoint declares `//dovela:ratelimit`.
- A TLS certificate that expires within 14 days. An expired certificate is logged as an error.
- `API_KEYS_RELOAD` without key files.
- API key revocations without named keys.
- Docs roles (`DOCS_READ_ROLES`, `DOCS_SEND_ROLES`, `DOCS_SIMULATE_ROLES`, `DOCS_DEAD_LETTER_ROLES`, `DOCS_TASK_ROLES`) without single sign-on.
- The dead-letters page (`WithDeadLetters`) without `DOCS_DEAD_LETTER_ROLES`, or the scheduled tasks page (`WithTasks`) without `DOCS_TASK_ROLES`, in production or with single sign-on.
- Event-stream endpoints while `HTTP_MAX_CONNECTIONS` is set and `HTTP_MAX_STREAMS` is `0` or is not below it. In this case, streams could take every connection. When the memory guard sets the cap, the stream limit is lowered on its own, so no warning is needed.
- `AUDIT_USER_AGENT` while the audit log is off (`AUDIT_LOG` or `WithAuditSink`).
- `HTTP_MAX_FILE_BYTES` over an eighth of the memory limit, when an endpoint answers with a file. A few large files at once could use up the memory.

## HTTPS, hosts and connections

**HTTPS.** When `HTTP_TLS_CERT_FILE` and `HTTP_TLS_KEY_FILE` are set, the server serves HTTPS and HTTP/2 on `HTTP_PORT`. Set both variables or neither. The minimum version is TLS 1.2. With TLS 1.2, the server offers only AEAD cipher suites with forward secrecy (ECDHE with AES-GCM or ChaCha20-Poly1305, without CBC). With TLS 1.3, it uses the suites chosen by Go. The files are read at startup, and a missing or invalid pair prevents the service from starting. After that, the server checks the files again at most once a minute. As a result, a certificate renewed by cert-manager or certbot is served without a restart. If the new pair cannot be loaded, for example because the key was written before its certificate, the server keeps using the previous pair and logs an error. The server sends `Strict-Transport-Security` on HTTPS responses. On plain HTTP responses, it sends this header only when a trusted proxy reports `X-Forwarded-Proto: https`. The `healthcheck` command uses HTTPS when `HTTP_TLS_CERT_FILE` is set. If you do not set these variables, terminate TLS in a proxy or ingress and list that proxy in `HTTP_TRUSTED_PROXIES`.

**Allowed hosts.** `HTTP_ALLOWED_HOSTS` lists the `Host` values that the server answers. Each entry can be a name (`api.example.com`) or an IP address (`10.0.0.7`, `[2001:db8::1]`). Either kind can include a port (`api.example.com:8443`). Without a port, any port matches. An entry with port `443` or `80` also matches a `Host` without a port, because clients leave out the default port of their scheme. `*.example.com` matches every subdomain, but it does not match `example.com` itself. Comparisons ignore case and a trailing dot. Requests for other hosts get `421 misdirected_request`. This setting protects against DNS rebinding. In this attack, a hostile page makes a browser on the reader's network call the service using the attacker's host name. The protection matters most for the docs UI. `/healthz` and `/readyz` answer any host, because probes use pod IPs. Calls made with `Server.Invoke` have no host and are not checked.

**Connections.** `HTTP_MAX_CONNECTIONS` limits the number of open connections. With the [memory guard](RESILIENCE.md#memory) and a memory limit, a cap applies even when the variable is unset. When the cap is reached and a new client connects, the server closes the keep-alive connection that has been idle the longest and gives its place to the new client. This prevents clients that hold idle connections from keeping other clients out. If no connection is idle, the server closes the connection that has waited the longest for its request, once it has waited more than one second. Such a connection is still receiving its headers. This prevents clients that send headers slowly from holding the cap. When no connection can be closed, the server stops accepting connections until one closes, becomes idle or exceeds that wait. Meanwhile, new clients wait in the operating system's queue, so the service does not run out of file descriptors. Behind a proxy or a load balancer, which sends complete requests, neither case occurs. A request in progress is never interrupted, because the request timeouts already limit it. However, a request that arrives on an idle connection at the moment the server closes it fails. The same happens when `HTTP_IDLE_TIMEOUT` closes a connection. HTTP clients retry such requests when they are idempotent. Below the cap, a connection that has not sent a request yet is closed after `HTTP_READ_HEADER_TIMEOUT`. `HTTP_MAX_IN_FLIGHT` sets the cap on requests.

**Protocol limits** (always on). Request headers are limited to 32 KiB. An HTTP/2 connection carries at most 100 requests at the same time. `OPTIONS *` goes through the middleware (security headers, logs, rate limits), and the server answers it with `204` and an `Allow` header. A request body with a `Content-Encoding` other than `identity` is rejected with `415 unsupported_content_encoding`. Go never decompresses request bodies, so without this rule a compressed body would reach the JSON decoder. `Server.Invoke` rejects such bodies in the same way.

**Your own listener.** `srv.Serve(ctx, listener)` works like `ListenAndServe`, but it uses a listener that you opened. Examples are systemd socket activation, a unix socket or port `0` in tests. It applies the same TLS, limits and graceful shutdown. Connections on a unix socket carry no client address. If a proxy connects through a unix socket, add `unix` to `HTTP_TRUSTED_PROXIES` so that its `X-Forwarded-For` and `X-Forwarded-Proto` headers are used. Otherwise, all clients share one rate limit and are logged as `@`, and the server logs a warning at startup.

## Behind a reverse proxy

Without `HTTP_TRUSTED_PROXIES`, the service sees the proxy's address as the client of every request. All clients then share one rate limit, logs and audit records show only the proxy, and anonymous callers share one scope of [idempotency keys](IDEMPOTENCY.md). List the proxy's address or subnet in `HTTP_TRUSTED_PROXIES`, but only if that proxy overwrites or appends `X-Forwarded-For`. The server uses `X-Forwarded-For` and `X-Forwarded-Proto` only from those addresses. When a peer with a private, loopback, link-local or shared (`100.64.0.0/10`) address sends `X-Forwarded-For` and is not listed, the server logs a warning, at most once an hour. The warning names the peer and never the header.

The server reads `X-Forwarded-For` from the right and stops at the first address that is not trusted. A value that the client itself sent in front of the proxy's entry therefore cannot change the result. `X-Real-IP` and `Forwarded` are not read.

In Docker Compose, give the network a fixed subnet and list it. Keep only the proxy and the service on that network, because every member of the subnet is trusted.

```nginx
location /api/ {
    proxy_pass         http://api:8080;
    proxy_set_header   Host              $host;
    proxy_set_header   X-Forwarded-For   $proxy_add_x_forwarded_for;
    proxy_set_header   X-Forwarded-Proto $scheme;
}
```

```yaml
services:
  api:
    environment:
      HTTP_TRUSTED_PROXIES: 172.30.0.0/24
    networks: [edge]
networks:
  edge:
    ipam:
      config:
        - subnet: 172.30.0.0/24
```

When the proxy serves the pages and the API on the same origin, browsers make no cross-origin calls. Leave `HTTP_CORS_ORIGINS` empty.

## Databases: gormdovela

`gormdovela.Settings` configure the connection pool:

| Variable | Default |
|---|---|
| `DB_MAX_OPEN_CONNS` | `20`. At least `1` |
| `DB_MAX_IDLE_CONNS` | `10`. At most `DB_MAX_OPEN_CONNS` |
| `DB_CONN_MAX_LIFETIME` | `30m`. With `0`, connections are kept regardless of their age |
| `DB_CONN_MAX_IDLE_TIME` | `5m`. With `0`, idle connections are kept regardless of how long they wait |
| `DB_CONNECT_TIMEOUT` | `10s`. At least `1s`. It limits the first ping. The dialect packages also read it, in whole seconds, to limit connecting and logging in. It does not limit statements |
| `DB_SLOW_QUERY_THRESHOLD` | `500ms`. Slower statements are logged as warnings. `0` turns this off |

`gormdovela.Setup(svc, dialector, settings)` does the following:
- opens the database and sets the pool size;
- instruments the database for traces and simulations;
- logs SQL errors and slow statements without their argument values;
- adds the `database` readiness check, and adds the simulator when simulations are on;
- closes the pool when the service stops.

If the database is down at startup, the service still starts. It reports that it is not ready until the database can be reached.

While the database cannot be reached, every statement and transaction on a database opened with `Open` or `Setup` fails with `gormdovela.ErrUnavailable`. There is one exception. A COMMIT, or a write outside a transaction, that may have reached the server keeps its own error (`500`). This prevents a retry from applying it twice. See [Writes in doubt](DATABASES.md#writes-in-doubt). This behavior covers a database that is down or restarting, a failed connection and a broken network. Clients get `503 database_unavailable` with `Retry-After: 5` instead of `500 internal_error`, so they know that they should retry. The original error remains in the log. A request that was canceled or ran out of time keeps its own response. When you import a dialect package (`gormdovela/sqlserver`, `gormdovela/postgres` or `gormdovela/mysql`), the server's own "temporarily unavailable" errors are also recognized. Examples are SQL Server error 4060 and PostgreSQL error `57P03`. To document the 503 response on every endpoint that uses the database, set `"database": {"outages": true}` in `dovela.json`. A transaction that the server aborts because of a conflict with another transaction, such as a deadlock, gets a different response. It gets `503 transaction_conflict` with `Retry-After: 1`, because the server has already rolled it back. `"conflicts": true` documents this response. See [Conflicts](DATABASES.md#conflicts).

`gormdovela.Open` does the same without a `Service`. It is meant for tools and tests. Build its settings with `gormdovela.DefaultSettings()` and change what you need. A `gormdovela.Settings{}` value written in code has zero values. With a zero `MaxIdleConns`, the pool keeps no idle connections, so every statement opens a new one. `sqldovela.DefaultSettings()` does the same for `sqldovela`.

### SQL Server: gormdovela/sqlserver

| Variable | Default | |
|---|---|---|
| `DB_HOST`, `DB_NAME`, `DB_USER`, `DB_PASSWORD` | required | `DB_PASSWORD_FILE` can name a file that holds the password instead. |
| `DB_PORT` | `1433` | From `1` to `65535`. |
| `DB_ENCRYPT` | `true` | `strict`, `true`, `false` or `disable`. |
| `DB_TRUST_SERVER_CERTIFICATE` | `false` | Skips certificate validation. Use it only for local development. |
| `DB_CA_CERT_FILE` | | The CA certificate used to validate the server, as a `.pem` (text) or `.der` (binary) file. The driver chooses the format from the file extension and rejects any other extension, such as `.crt`. For this reason, the service rejects such a file at startup. |
| `DB_HOSTNAME_IN_CERTIFICATE` | | The name expected in the server certificate, when it differs from `DB_HOST`. |
| `DB_CONNECT_TIMEOUT` | `10s` | The time allowed to connect and log in, in whole seconds. At least `1s`. It does not limit statements. |

In production, `DB_ENCRYPT` must be `true` or `strict`, and `DB_TRUST_SERVER_CERTIFICATE` must be false. `Settings.DSN(appName)` escapes every value, so passwords can contain any character. `sqldovela/sqlserver` reads the same variables, so one environment works for both packages.

### PostgreSQL and MySQL: gormdovela/postgres, gormdovela/mysql

Their `Settings` are the ones from `sqldovela/postgres` (`DB_SSLMODE`, `DB_SSL_ROOT_CERT`…) and `sqldovela/mysql` (`DB_TLS`, `DB_CA_CERT_FILE`…). TLS is verified by default and is required in production. [Databases](DATABASES.md#dialects) lists their variables.

## Databases: sqldovela

`sqldovela` provides the same features for `database/sql`. You can use it with hand-written SQL, sqlc, sqlx or any driver. `sqldovela.Settings` read the pool variables described above. The dialect packages `sqldovela/postgres`, `sqldovela/mysql` and `sqldovela/sqlserver` read the connection settings. `sqldovela.Setup(svc, source, settings)` does the same as `gormdovela.Setup`. [Databases](DATABASES.md) explains it in detail.

## Bearer tokens: oidcdovela

`oidcdovela.Settings` verify the access tokens sent to endpoints marked with `//dovela:security bearer`. They work with any OpenID Connect provider (`OIDC_ISSUER`, `OIDC_AUDIENCE`, `OIDC_SCOPES_CLAIM`…). The feature is off while `OIDC_ISSUER` is unset. Call `oidcdovela.Setup(svc, settings)` in the start function. The same settings also let readers sign in to the docs UI with their own accounts (`DOCS_OIDC_CLIENT_ID`, `DOCS_OIDC_CLIENT_SECRET`, `DOCS_OIDC_REDIRECT_URL`…), whether or not you use bearer tokens. [Authentication](AUTHENTICATION.md#bearer-tokens-with-openid-connect) lists every variable and the settings for common providers.

Three optional settings extend the verification. `OIDC_EXTRA_ISSUERS` accepts the tokens of more providers. `OIDC_AUDIENCE_CLAIM` reads the audience from a claim other than `aud`. `OIDC_INTROSPECTION_URL` verifies opaque tokens by asking the provider, with `OIDC_INTROSPECTION_CLIENT_ID`, `OIDC_INTROSPECTION_CLIENT_SECRET` and `OIDC_INTROSPECTION_CACHE`. All of them are off by default, and they have no effect while `OIDC_ISSUER` is unset.

## Tokens of the service: oidcdovela.ClientSettings

`oidcdovela.ClientSettings` configure the client that the service itself uses at the provider (`OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_TOKEN_URL`, `OIDC_CLIENT_SCOPES`, `OIDC_CLIENT_AUDIENCE`). They are a struct of their own, which `oidcdovela.Settings` does not contain. Add a field of this type to your configuration to read these variables. Without the field, they are not read. `oidcdovela.NewTokenSource(settings, client)` then obtains access tokens for the calls that the service makes, for example in a messaging route. The feature is off while `OIDC_CLIENT_ID` is unset. See [Authentication](AUTHENTICATION.md#tokens-for-the-services-own-calls).

## Shared rate limits: redisdovela

`redisdovela.Settings` store the rate limits of all replicas in Redis or Valkey (`REDIS_URL`, `REDIS_TIMEOUT`…). A client therefore gets the same limit regardless of how many replicas run. The feature is off while `REDIS_URL` is unset. Call `redisdovela.Setup(svc, settings)` in the start function. If Redis fails, each replica falls back to its own limits. When `HTTP_IDEMPOTENCY` is on, `Setup` also stores the `Idempotency-Key`s in Redis (see [IDEMPOTENCY.md](IDEMPOTENCY.md)). [Resilience](RESILIENCE.md#shared-limits-redisdovela) lists every variable. `Setup` also sends to the service log the messages that the go-redis library writes on its own, such as a failed dial. Each kind of message is logged at most once a minute. The library has one logger per process.

The docs UI keeps its sessions, the count of failed sign-ins and the single sign-ons in progress in the memory of each process. With several replicas, a reader must therefore stay on one replica (sticky sessions). `REDIS_DOCS_STATE=true` stores this state in Redis instead, under `REDIS_DOCS_PREFIX` (default `dovela:docs:`). Any replica can then serve any reader. This setting is off by default and needs `REDIS_URL`. If `REDIS_URL` is missing, the service refuses to start. With this setting, the docs depend on Redis. While Redis fails, nobody can sign in, and pages that require a session answer `503`. The limit of two simulations at a time still applies per process. See [Resilience](RESILIENCE.md#docs-state-shared-by-replicas).

`REDIS_APIKEY_REVOCATION=true` rejects, on every replica, the named API keys listed in the set `dovela:apikeys:revoked` (`REDIS_APIKEY_PREFIX` + `revoked`). This setting is off by default and needs `REDIS_URL`. A revocation takes effect within `REDIS_APIKEY_REFRESH` (default `10s`, at least `1s`). For example, `redis-cli SADD dovela:apikeys:revoked billing` revokes `apikey:billing` without a restart. If Redis fails, the service keeps using the last list it fetched. See [Authentication](AUTHENTICATION.md#rotating-and-revoking-keys) and [Resilience](RESILIENCE.md#revoked-api-keys-shared-by-replicas).

## gRPC and messaging

`grpcdovela.Settings` also serve the operations over gRPC (`GRPC_PORT`, `GRPC_TLS_CERT_FILE`…). The feature is off while `GRPC_PORT` is `0`, which is the default. Call `grpcdovela.Setup(svc, settings)` in the start function. [Transports](TRANSPORTS.md#grpc-grpcdovela) lists its variables.

For messaging, load the following settings with the rest of the configuration. Then register the transports with `svc.Use(dovela.WithTransport(…))`.
- `messaging.RelaySettings` (`OUTBOX_INTERVAL`, `OUTBOX_BATCH`, `OUTBOX_MAX_ATTEMPTS`…) configure the relay that publishes the outbox. See [Relaying](TRANSPORTS.md#relaying).
- `messaging.SigningSettings` (`MESSAGING_SIGNING_KEYS`, `MESSAGING_SIGNATURE_MAX_AGE`, `MESSAGING_ALLOW_UNSIGNED`) sign and verify messages. Signing is off while `MESSAGING_SIGNING_KEYS` is unset. See [Signing messages](TRANSPORTS.md#signing-messages).
- `streams.Settings` (package `contrib/redisdovela/streams`, with `STREAMS_PREFIX`, `STREAMS_RETRY_DELAY`, `STREAMS_DEAD_MAX_LEN`, `STREAMS_DEAD_RETENTION`…) configure the broker on Valkey or Redis Streams. See [Valkey and Redis Streams](TRANSPORTS.md#valkey-and-redis-streams).
- `rabbitdovela.Settings` (package `contrib/rabbitdovela`, with `RABBITMQ_URL`, `RABBITMQ_CA_FILE`, `RABBITMQ_RETRY_DELAY`, `RABBITMQ_MAX_ATTEMPTS`…) configure the broker on RabbitMQ instead. See [RabbitMQ](TRANSPORTS.md#rabbitmq).
- `kafkadovela.Settings` (package `contrib/kafkadovela`, with `KAFKA_BROKERS`, `KAFKA_USER`, `KAFKA_TLS`, `KAFKA_RETRY_DELAY`, `KAFKA_MAX_ATTEMPTS`…) configure the broker on Kafka. See [Kafka](TRANSPORTS.md#kafka).
- `wsdovela.Settings` (package `contrib/wsdovela`, with `WS_MAX_MESSAGE_BYTES`, `WS_MESSAGE_RPS`, `WS_MESSAGE_BURST`, `WS_COMPRESSION`) limit the messages sent over [WebSockets](REALTIME.md#limits-and-settings).

## Background jobs

`queue.Settings` (package `contrib/sqldovela/queue`, with `QUEUE_CONCURRENCY`, `QUEUE_TIMEOUT`, `QUEUE_RETRY_DELAY`, `QUEUE_MAX_ATTEMPTS`…) configure the job queue stored in the application's database. [Background jobs](JOBS.md#settings) lists these variables.

## Scheduled tasks

`schedule.Settings` (`SCHEDULE_TIME_ZONE`, `SCHEDULE_TIMEOUT`, `SCHEDULE_LEASE`, `SCHEDULE_DISABLED`…) configure the tasks that the service runs at set times. [Scheduled tasks](SCHEDULING.md#settings) lists these variables.

## Traces and metrics: oteldovela

`oteldovela.Settings` choose where traces and metrics are sent. They use the standard OpenTelemetry variables (`OTEL_TRACES_EXPORTER`, `OTEL_METRICS_EXPORTER`, `OTEL_EXPORTER_OTLP_ENDPOINT`…). Everything is off by default. Call `oteldovela.Setup(svc, settings)` as the first call in the start function. [Traces and metrics](OBSERVABILITY.md#variables) lists every variable and describes what is exported.

`OTEL_PROPAGATORS` also accepts the B3 formats (`b3`, `b3multi`), described in [other trace formats](OBSERVABILITY.md#other-trace-formats). `OTEL_DOVELA_OMIT_URL_PATH=true` leaves the path of each request out of its span.

## Where each variable is documented

| Variables | Settings | Documented in |
|---|---|---|
| `APP_*`, `API_KEYS*`, `HTTP_*`, `MEMORY_*`, `BREAKER_*`, `DOCS_*` (except `DOCS_OIDC_*`), `LOG_*`, `AUDIT_LOG`, `AUDIT_USER_AGENT` | `dovela.Settings` | [Standard variables](#standard-variables) |
| `DB_MAX_OPEN_CONNS`, `DB_MAX_IDLE_CONNS`, `DB_CONN_MAX_LIFETIME`, `DB_CONN_MAX_IDLE_TIME`, `DB_CONNECT_TIMEOUT`, `DB_SLOW_QUERY_THRESHOLD` | `gormdovela.Settings`, `sqldovela.Settings` | [Databases: gormdovela](#databases-gormdovela) |
| `DB_*` of SQL Server | `gormdovela/sqlserver.Settings`, `sqldovela/sqlserver.Settings` | [SQL Server](#sql-server-gormdovelasqlserver) |
| `DB_*` of PostgreSQL and MySQL | `sqldovela/postgres.Settings`, `sqldovela/mysql.Settings` and their `gormdovela` counterparts | [Databases](DATABASES.md#dialects) |
| `OIDC_*` (except those of the next row), `DOCS_OIDC_*` | `oidcdovela.Settings` | [Authentication](AUTHENTICATION.md#bearer-tokens-with-openid-connect) |
| `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_TOKEN_URL`, `OIDC_CLIENT_SCOPES`, `OIDC_CLIENT_AUDIENCE` | `oidcdovela.ClientSettings` | [Authentication](AUTHENTICATION.md#tokens-for-the-services-own-calls) |
| `REDIS_*` | `redisdovela.Settings` | [Resilience](RESILIENCE.md#shared-limits-redisdovela) |
| `GRPC_*` | `grpcdovela.Settings` | [Transports](TRANSPORTS.md#grpc-grpcdovela) |
| `OUTBOX_*` | `messaging.RelaySettings` | [Transports](TRANSPORTS.md#relaying) |
| `MESSAGING_*` | `messaging.SigningSettings` | [Transports](TRANSPORTS.md#signing-messages) |
| `STREAMS_*` | `streams.Settings` | [Transports](TRANSPORTS.md#valkey-and-redis-streams) |
| `RABBITMQ_*` | `rabbitdovela.Settings` | [Transports](TRANSPORTS.md#rabbitmq) |
| `KAFKA_*` | `kafkadovela.Settings` | [Transports](TRANSPORTS.md#kafka) |
| `WS_*` | `wsdovela.Settings` | [Real time](REALTIME.md#limits-and-settings) |
| `QUEUE_*` | `queue.Settings` | [Background jobs](JOBS.md#settings) |
| `SCHEDULE_*` | `schedule.Settings` | [Scheduled tasks](SCHEDULING.md#settings) |
| `OTEL_*` | `oteldovela.Settings` | [Traces and metrics](OBSERVABILITY.md#variables) |

## Your own variables and rules

Add fields with `env` tags next to `Settings`. For rules that involve several fields, use one of these two methods:
- `Validate() error`, for rules that involve only your configuration.
- `Check(dovela.Settings) error`, for rules that depend on the environment. For example, a setting may be allowed only outside production.

```go
func (c Config) Validate() error {
	if c.RequireIfMatch && c.Env == "development" {
		return errors.New("HTTP_REQUIRE_IF_MATCH is meant for shared environments")
	}
	return nil
}
```

## The Service

Your start function receives a `*dovela.Service`. It provides the following:

- `Settings` and `Logger`.
- `Context()`, the context with which the service starts. This context is not canceled when the service stops. Use `OnStop` to stop background work.
- `Use(opts...)` adds server options, such as health checks. `/readyz` runs the checks at most once a second. Concurrent requests share one run, and requests that arrive within the same second get its result. As a result, a burst of probes cannot overload the database. `(*Server).Ready` shares a run in progress, but it never reuses an older result.
- `Options(extra...)` returns all the options for `dovelagen.New`, in this order: the logger, the options from `Settings`, the options added with `Use`, and `extra`. An option that sets a single value, such as the idempotency store, replaces the value set by an earlier option. This is how `redisdovela.Setup` replaces the in-memory store of `HTTP_IDEMPOTENCY`.
- `OnStop(fn)` runs `fn` when the service stops, after the server has finished its requests. These functions run in reverse order of registration.

In tests, `dovela.NewService(ctx, settings, logger)` builds a service, and `Stop` runs its `OnStop` functions. Build those settings with `dovela.DefaultSettings()` and change only what the test needs. A `dovela.Settings{}` value written in code has zero values. These zero values turn off features that the variables turn on by default. For example, a zero rate limit disables rate limiting.

## Settings and options

Every value of a server is set through `dovela.Settings`, either from the environment or in code. This includes the keys, limits, timeouts, proxies, CORS, TLS, the docs and the language. Options (`dovela.With…`) add only what must come from code. These are the logger, observers, a token verifier, a sign-in method or a store for the docs, simulators, health checks, transports, a rate limiter, an idempotency store, an audit sink, key revocations, the dead letters and scheduled tasks of the docs, WebSockets, and `WithJSONCaseSensitiveNames`. The last option changes the contract of request bodies.

If you do not use `dovela.Run`, for example in a tool, a test or your own `main`, build the settings in code and pass their options to `New`. `New` applies the same rules as `Run`, including the production rules:

```go
s := dovela.DefaultSettings()
s.APIKeys = []string{key}
s.Docs.AccessKey = docsKey
srv, err := dovelagen.New(deps, append(s.Options(), dovela.WithLogger(log))...)
```
