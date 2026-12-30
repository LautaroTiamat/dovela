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
| `HTTP_READY_TIMEOUT`, `HTTP_READY_CACHE` | `3s`, `1s` | The first variable sets how long the health checks of one `/readyz` run may take, from `100ms` to `5m`. It must be shorter than `HTTP_WRITE_TIMEOUT`. The second sets how long `/readyz` reuses a result, from `100ms` to `1m`. See [Observability](OBSERVABILITY.md#health-and-readiness). |
| `HTTP_MAX_BODY_BYTES` | `1048576` (1 MiB) | The largest request body allowed. At least `1`. A larger body gets `413 body_too_large`. It also bounds the files that endpoints take as [uploads](CONVENTIONS.md#uploads). It is the default of every endpoint. See [Limits of one endpoint](RESILIENCE.md#limits-of-one-endpoint). |
| `HTTP_MAX_FILE_BYTES` | `16777216` (16 MiB) | The largest file that a handler can answer with (`dovela.File`, see [Files](CONVENTIONS.md#files)). At least `1`. A larger file is not sent: the client gets `500 internal_error`, and the log names the file and its size. |
| `HTTP_MAX_RESPONSE_BYTES` | `0` (no cap) | The largest JSON body that the server sends as a response, in bytes. The value is `0` or at least `65536`. A larger body is not sent: the client gets `500 internal_error`, and the log gives its size. The handler has already run by then. See [Resilience](RESILIENCE.md#memory). |
| `HTTP_RESPONSE_BUDGET` | `false` | Counts each JSON response over 64 KiB in `HTTP_BODY_MEMORY` while it is written. A response that finds no room waits up to `HTTP_QUEUE_TIMEOUT`, and then gets `503 overloaded`. It needs a bound on request bodies. See [Resilience](RESILIENCE.md#memory). |
| `HTTP_COMPRESSION`, `HTTP_COMPRESSION_MIN_BYTES` | `false`, `1024` | The first variable compresses JSON responses with gzip for the clients that accept it. The second sets the smallest body that is compressed, from `256` to `1048576`. Some requests are never answered compressed, and some responses are always sent as they are. See [Compression](#compression). |
| `HTTP_TRUSTED_PROXIES` | | Addresses or CIDR ranges of trusted proxies, separated by commas. The `X-Forwarded-For` and `X-Forwarded-Proto` headers are used only when they come from these proxies. The value `unix` trusts the peers of a unix socket. See [Behind a reverse proxy](#behind-a-reverse-proxy). |
| `HTTP_CLIENT_IP_HEADER` | `X-Forwarded-For` | The header in which the trusted proxies name the client: `X-Forwarded-For`, `X-Real-IP` or `Forwarded`. Only this header is read, and only from the proxies in `HTTP_TRUSTED_PROXIES`. The other two are ignored. With `Forwarded`, the scheme also comes from that header, and `X-Forwarded-Proto` is ignored. See [Behind a reverse proxy](#behind-a-reverse-proxy). |
| `HTTP_CORS_ORIGINS` | | Browser origins separated by commas (`https://app.example.com`). The value `*` is allowed only outside production. |
| `HTTP_CORS_ORIGIN_PATTERNS` | | Origins of the direct subdomains of a domain, separated by commas (`https://*.example.com`). The `*` stands for exactly one label. At most 64 patterns. See [Origin patterns](#origin-patterns). |
| `HTTP_CORS_MAX_AGE` | `10m` | How long a browser may reuse the answer to a preflight request (`Access-Control-Max-Age`), from `1s` to `24h`. Browsers apply their own maximum: 2 hours in Chromium and 24 hours in Firefox. An origin that you remove stays allowed in a browser for up to this time. |
| `HTTP_CORS_PRIVATE_NETWORK` | `false` | Answers the Private Network Access preflights of the origins that `HTTP_CORS_ORIGINS` lists by name. See [Origin patterns](#origin-patterns). |
| `HTTP_RATE_LIMIT_RPS`, `HTTP_RATE_LIMIT_BURST` | `20`, `40` | The limit for each client IP. An RPS of `0` turns the limit off. When the limit is on, the burst must be at least 1. |
| `HTTP_CALLER_RATE_LIMIT_RPS`, `HTTP_CALLER_RATE_LIMIT_BURST` | `0`, `0` | The limit for each authenticated caller (API key or token subject), regardless of its IP. `0` turns the limit off. When the limit is on, the burst must be at least 1. `dovela.WithCallerRateLimits` chooses the limit of each caller in code. See [Rate limits](RESILIENCE.md#rate-limits). |
| `HTTP_RATE_LIMIT_IPV6_PREFIX` | `64` | The size in bits of the IPv6 block that the limits by address count as one client, from `48` to `64`. Use `56` or `48` when providers give each subscriber a block of that size. IPv4 addresses are always counted one by one. See [Rate limits](RESILIENCE.md#rate-limits). |
| `HTTP_ENDPOINT_RATE_LIMITS` | on | `false` turns off the limits that endpoints declare with `//dovela:ratelimit`. It is meant for test environments. In production, the server logs a warning at startup when it is off. See [Limits of one endpoint](RESILIENCE.md#rate-limit). |
| `HTTP_MAX_IN_FLIGHT` | `0` | The number of API requests handled at the same time. A request above this number waits up to `HTTP_QUEUE_TIMEOUT` for a free slot, and then gets `503 overloaded`. `0` turns the limit off. |
| `HTTP_QUEUE_TIMEOUT` | `100ms` | How long a request waits for a free slot when `HTTP_MAX_IN_FLIGHT` is reached. With `HTTP_MAX_IN_FLIGHT` set, it is also how long a request body or a file waits for room when `HTTP_BODY_MEMORY` is reached. Without it, they do not wait. A response counted by `HTTP_RESPONSE_BUDGET` waits this long in both cases. When `HTTP_MAX_IN_FLIGHT` is set, this value must be shorter than `HTTP_REQUEST_TIMEOUT`. |
| `HTTP_MAX_IN_FLIGHT_PER_CLIENT` | `0` | The number of API requests of one client handled at the same time, on each replica. A client is the authenticated caller, or the client address when the request is not authenticated. A request above this number gets `429 rate_limited` immediately. `0` turns the limit off. See [Rate limits](RESILIENCE.md#rate-limits). |
| `HTTP_MAX_STREAMS`, `HTTP_MAX_STREAMS_PER_CLIENT` | `1000`, `100` | The number of event streams and WebSockets open at the same time, in total and for each authenticated caller (or each client IP when there is no caller). Above these limits, a client gets `503 overloaded` or `429 too_many_streams`. `0` turns a limit off. When the memory guard sets the connection cap, streams can use at most three quarters of it, also when `HTTP_MAX_STREAMS` is `0`. See [Real time](REALTIME.md#limits-and-settings). |
| `HTTP_STREAM_MAX_DURATION`, `HTTP_STREAM_HEARTBEAT` | `1h`, `15s` | The first variable sets how long an event stream lasts before the client must reconnect. `0` means no limit. The second sets how often the server sends data on a stream with no activity. It must be at least `1s`. Keep it shorter than the idle timeout of any proxy. |
| `HTTP_STREAM_RECHECK` | `30s` | How often the credentials of an open event stream or WebSocket are checked again, from `1s` to `5m`. A revoked key or token keeps its open streams for up to this time and a tenth, plus one second, plus `OIDC_INTROSPECTION_CACHE` or `REDIS_APIKEY_REFRESH` when they apply ([details](REALTIME.md#security)). With [token introspection](AUTHENTICATION.md#opaque-tokens-introspection), a check of a token that is not in the cache is a call to the provider. |
| `HTTP_STREAM_WRITE_TIMEOUT` | `15s` | How long the client of an event stream or a WebSocket may take to read what was sent, or to answer a ping, from `1s` to `2m`. After that, it is disconnected. Keep it shorter than `HTTP_SHUTDOWN_TIMEOUT`. |
| `HTTP_STREAM_PENDING_BYTES` | `65536` (64 KiB) | How many bytes of events may wait for one client, from `4096` to `1048576` (1 MiB). A value over the default needs a cap on streams (`HTTP_MAX_STREAMS`) and a memory limit that covers it. Otherwise, the service does not start. See [Real time](REALTIME.md#more-bytes-waiting-for-each-client). |
| `HTTP_IDEMPOTENCY`, `HTTP_IDEMPOTENCY_TTL` | `false`, `24h` | Turns on `Idempotency-Key` support for `POST` and `PATCH`, and sets how long responses are replayed (at least `1s`). See [IDEMPOTENCY.md](IDEMPOTENCY.md). To list the header in the docs and in OpenAPI, also set `http.idempotency` in `dovela.json` (see [IDEMPOTENCY.md](IDEMPOTENCY.md#in-the-docs-and-openapi)). |
| `HTTP_IDEMPOTENCY_MAX_BYTES` | `1048576` (1 MiB) | The largest response that is stored to be replayed, from `1024` to `16777216` (16 MiB). A larger response is sent and not stored. A value over 1 MiB needs a bound on request bodies (`HTTP_BODY_MEMORY`) of at least twice the value. See [IDEMPOTENCY.md](IDEMPOTENCY.md#limits). |
| `HTTP_ALLOWED_HOSTS` | any host | The `Host` values that the server answers, separated by commas. Other hosts get `421`. See [below](#https-hosts-and-connections). |
| `HTTP_TLS_CERT_FILE`, `HTTP_TLS_KEY_FILE` | | The PEM certificate chain and key. Set both to serve HTTPS. The files are reloaded when they change. |
| `HTTP_TLS_CLIENT_CA_FILE` | | A PEM file with the certificate authorities that sign the certificates of clients. When it is set, the server asks every client for a certificate (mutual TLS). It needs `HTTP_TLS_CERT_FILE` and `HTTP_TLS_KEY_FILE`. The path must be a regular file or a link to one. See [Client certificates](#client-certificates). |
| `HTTP_TLS_CLIENT_AUTH` | `required` | `required` or `optional`. With `required`, a request without a verified client certificate gets `403 client_certificate_required`. With `optional`, the application decides. It is read only when `HTTP_TLS_CLIENT_CA_FILE` is set. |
| `HTTP_TLS_CLIENT_CA_RELOAD` | `0` (off) | How often, at most, the server checks the file of `HTTP_TLS_CLIENT_CA_FILE` for changes. The value is `0` or at least `1s`. With `0`, the file is read once, at startup. If the new content is invalid, the error is logged and the current authorities remain in use. |
| `HTTP_MAX_CONNECTIONS` | `0` | The number of connections open at the same time. With `0`, if the memory guard is on and a memory limit is set, the cap is one connection per 2 MiB of the limit (at least 32). Otherwise there is no cap. A raised `HTTP_MAX_HEADER_BYTES` or `HTTP_H2_MAX_CONCURRENT_STREAMS` makes each connection count for more than 2 MiB. |
| `HTTP_CONNECTIONS_DRAIN_AT` | `0` (off) | A percentage of the cap on connections: `0`, or from `50` to `99`. From that share on, the server closes the connections that nobody uses and, if that is not enough, ends HTTP/1.1 connections after their responses, before the cap is reached. Connections that carry event streams or WebSockets are not counted. See [below](#https-hosts-and-connections). |
| `HTTP_MAX_HEADER_BYTES` | `32768` (32 KiB) | The largest size of the headers of one request, from `4096` to `262144` (256 KiB). A value over the default needs a cap on connections, and the service does not start without one. On a server that speaks HTTP/2, the cap must cover the headers of every request of a connection, so a raised value usually needs a lower `HTTP_H2_MAX_CONCURRENT_STREAMS`. See [Resilience](RESILIENCE.md#memory). Bearer tokens stay limited to 8 KiB. |
| `HTTP_H2_MAX_CONCURRENT_STREAMS` | `100` | The number of requests that one HTTP/2 connection carries at the same time, from `1` to `250`. A value over the default needs a cap on connections that covers the headers of all those requests, and the service does not start without one. See [Resilience](RESILIENCE.md#memory). This variable is not `HTTP_MAX_STREAMS`, which limits event streams. |
| `HTTP_H2C` | `false` | Serves HTTP/2 without TLS (h2c) next to HTTP/1.1, for a proxy that speaks HTTP/2 to the service. It has no effect when `HTTP_TLS_CERT_FILE` is set. See [Behind a reverse proxy](#behind-a-reverse-proxy). |
| `HTTP_BODY_MEMORY` | `0` | The number of bytes of request bodies read at the same time. A request above this amount gets `503 overloaded`. With `HTTP_MAX_IN_FLIGHT` set, it first waits up to `HTTP_QUEUE_TIMEOUT` for room. With `0`, if the memory guard is on and a memory limit is set, the bound is an eighth of the limit (at least `HTTP_MAX_BODY_BYTES`). Otherwise there is no bound. A value set by hand must be at least `HTTP_MAX_BODY_BYTES`. Files that handlers answer with take room from the same bound while they are written. It must be at least twice the largest body limit that an endpoint raises with `//dovela:maxbody`. |
| `HTTP_SOCKET_BUFFER` | `0` | The size in bytes of the receive and send buffers that the operating system keeps for each connection. At least `4096`. With `0`, if the memory guard is on and a memory limit is set, the size is 64 KiB. Otherwise the system values apply, and these buffers can grow to several MiB. |
| `MEMORY_GUARD` | `true` | Keeps the service within its memory limit. Go's memory limit, the connections, their buffers and the request bodies each get a share of it. While the memory is nearly exhausted, new requests get `503 overloaded`. Without a memory limit, this setting has no effect. See [Resilience](RESILIENCE.md#memory). |
| `MEMORY_LIMIT` | `0` | The memory that the service may use, in bytes. At least `16777216` (16 MiB). With `0`, the limit of the container applies, if there is one. |
| `BREAKER_ENABLED`, `BREAKER_FAILURE_RATIO`, `BREAKER_MIN_CALLS`, `BREAKER_WINDOW`, `BREAKER_OPEN_FOR`, `BREAKER_HALF_OPEN_CALLS` | `true`, `0.5`, `20`, `10s`, `15s`, `3` | Settings of the circuit breakers on outbound ports, when `dovela.json` turns them on. The ratio goes from `0.01` to `1`. The time windows must be at least `1s`, and the counts at least `1`. See [Resilience](RESILIENCE.md#circuit-breakers). |
| `BREAKER_PORTS` | none | Values of their own for some ports, as in `PaymentGateway failure_ratio=0.3 open_for=10s, Mailer enabled=false`. At most 64 ports. See [Resilience](RESILIENCE.md#values-for-one-port). |
| `DOCS_ENABLED` | on, except in production | |
| `DOCS_PREFIX` | `/_dovela` | The path under which the docs are served. Application routes under this path are rejected. |
| `DOCS_ACCESS_KEY` | | The key used to sign in to the docs. At least 32 characters. It must be different from every API key, including named keys. It is optional when single sign-on is configured (`DOCS_OIDC_*`, see [Authentication](AUTHENTICATION.md#signing-in-to-the-docs)). The docs need one of the two. |
| `DOCS_SIMULATION` | on, except in production | Applies only while the docs are on. It needs a simulator. `gormdovela.Setup` and `sqldovela.Setup` add one. |
| `DOCS_INSECURE_COOKIE` | `false` | Removes the `Secure` flag from the session cookie. Use it only for plain HTTP during local development. |
| `DOCS_LANGUAGE` | the service language | `en` or `es`. The language in which the docs open. |
| `DOCS_READ_ROLES` | | **Required with single sign-on** (`DOCS_OIDC_CLIENT_ID`) in every environment. It lists the roles that may read the docs, separated by commas. Use `*` to let every account of the provider read them. A reader without any of these roles does not get a session. Sessions opened with the access key are not affected. See [Authentication](AUTHENTICATION.md#signing-in-to-the-docs). |
| `DOCS_SEND_ROLES`, `DOCS_SIMULATE_ROLES` | | The roles that may send live requests and run simulations from the docs, separated by commas. When unset, every signed-in reader may do so. When set, only single sign-on readers with one of the roles may do so. Sessions opened with the access key have no roles. See [Authentication](AUTHENTICATION.md#signing-in-to-the-docs). |
| `DOCS_SIMULATE_AS_ROLES` | | The roles that may choose the caller that a simulation runs as (its subject, scopes and claims), separated by commas. When unset, nobody may. `*` allows every single sign-on reader who may simulate. Sessions opened with the access key never may. See [Security](SECURITY.md#simulations). |
| `DOCS_DEAD_LETTER_ROLES` | | The roles that may view, requeue and discard dead letters in the docs (with `WithDeadLetters`), separated by commas. When unset, every docs reader may do so. When set, only single sign-on readers with one of the roles may do so. See [Transports](TRANSPORTS.md#the-dead-letters-page). |
| `DOCS_TASK_ROLES` | | The same for scheduled tasks (with `WithTasks`). It lists the roles that may view, run and pause them. See [Scheduled tasks](SCHEDULING.md#the-page-of-the-docs). |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. |
| `LOG_FORMAT` | `json` | `json` or `text`. |
| `AUDIT_LOG` | `false` | Writes one `audit` record for each request that changes state and for each `401`/`403` response. See [Observability](OBSERVABILITY.md#audit-log). |
| `AUDIT_USER_AGENT` | `false` | Adds the client's `User-Agent` to the audit records. It needs `AUDIT_LOG` or `WithAuditSink`; without them, a warning is logged at startup. See [Observability](OBSERVABILITY.md#your-own-audit-records). |

### Origin patterns

`HTTP_CORS_ORIGINS` lists whole origins. `HTTP_CORS_ORIGIN_PATTERNS` allows the direct subdomains of a domain with one entry. Use it when each tenant or environment has its own subdomain.

- An entry has the form `https://*.example.com` or `https://*.example.com:8443`. The scheme is `https` or `http`. The `*` is the whole first label of the host. The domain is written in lower case, has at least one dot and is not an IP address. Write an international name in its `xn--` form. The default port of the scheme (`:443` with `https`, `:80` with `http`) counts as no port, because browsers do not send it. Any other entry prevents the service from starting.
- The `*` stands for exactly one label, as in a TLS certificate. `https://*.example.com` allows `https://app.example.com`. It does not allow `https://example.com`, `https://a.b.example.com`, `http://app.example.com` or `https://app.example.com:8443`. This differs from `HTTP_ALLOWED_HOSTS`, where `*.example.com` matches a subdomain of any depth.
- An origin that a pattern allows gets the same CORS headers as an origin listed by name.
- A pattern trusts every subdomain. This includes a forgotten subdomain that someone else controls, for example through a DNS record that still points to a service you no longer use. Never write a pattern over a public suffix such as `*.co.uk` or `*.github.io`. Dovela cannot detect it.
- For this reason, a pattern does not grant what needs an origin listed by name. A WebSocket whose handshake carries a cookie or a client certificate opens only from the same host or from an origin in `HTTP_CORS_ORIGINS` (see [Real time](REALTIME.md#security)). The same applies to `HTTP_CORS_PRIVATE_NETWORK`.
- An entry of `HTTP_CORS_ORIGINS` that contains a `*` and is not `*` alone, such as `https://*.example.com`, matches no origin. The service logs a warning at startup.

With `HTTP_CORS_PRIVATE_NETWORK=true`, a preflight request that carries `Access-Control-Request-Private-Network: true` gets `Access-Control-Allow-Private-Network: true`, but only when `HTTP_CORS_ORIGINS` lists its origin by name. The header lets a public page reach a service on a private network, so `*` and patterns are not enough. Browsers are replacing this mechanism with a permission prompt (Local Network Access), so the setting may have no effect in current browsers.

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
- `DOCS_SIMULATE_AS_ROLES` without single sign-on, where it has no effect, or set to `*`, which lets every reader who may simulate choose the caller.
- The dead-letters page (`WithDeadLetters`) without `DOCS_DEAD_LETTER_ROLES`, or the scheduled tasks page (`WithTasks`) without `DOCS_TASK_ROLES`, in production or with single sign-on.
- Event-stream endpoints while `HTTP_MAX_CONNECTIONS` is set and `HTTP_MAX_STREAMS` is `0` or is not below it. In this case, streams could take every connection. When the memory guard sets the cap, the stream limit is lowered on its own, so no warning is needed.
- `AUDIT_USER_AGENT` while the audit log is off (`AUDIT_LOG` or `WithAuditSink`).
- `HTTP_MAX_FILE_BYTES` over an eighth of the memory limit, when an endpoint answers with a file. A few large files at once could use up the memory.
- An entry of `HTTP_CORS_ORIGINS` that contains a `*` and is not `*` alone. It matches no origin. Use `HTTP_CORS_ORIGIN_PATTERNS`.
- `HTTP_H2C` together with `HTTP_TLS_CERT_FILE`, where it has no effect, or without `HTTP_TRUSTED_PROXIES`. HTTP/2 without TLS is meant for a proxy in front of the service.
- In production, `HTTP_H2_MAX_CONCURRENT_STREAMS` over 100 while `HTTP_MAX_IN_FLIGHT` is `0`. One connection may then run that many requests at once, and nothing limits the requests in progress.
- `HTTP_TLS_CLIENT_CA_RELOAD` without `HTTP_TLS_CLIENT_CA_FILE`.
- `HTTP_RESPONSE_BUDGET` without a bound on request bodies (`HTTP_BODY_MEMORY`, or the memory guard with a memory limit). The setting has no effect.
- `HTTP_CONNECTIONS_DRAIN_AT` without a cap on connections (`HTTP_MAX_CONNECTIONS`, or the memory guard with a memory limit). The setting has no effect.
- `HTTP_IDEMPOTENCY_MAX_BYTES` over 1 MiB with a shared idempotency store, which has no cap of its own (see [IDEMPOTENCY.md](IDEMPOTENCY.md#limits)).
- A difference between `dovela.json` and the settings. The docs show `Idempotency-Key` while `HTTP_IDEMPOTENCY` is off. `HTTP_IDEMPOTENCY` is on while the docs do not show the header. `HTTP_MAX_IN_FLIGHT` is set while no endpoint lists `503 overloaded` (`resilience.overload`).

## HTTPS, hosts and connections

**HTTPS.** When `HTTP_TLS_CERT_FILE` and `HTTP_TLS_KEY_FILE` are set, the server serves HTTPS and HTTP/2 on `HTTP_PORT`. Set both variables or neither. The minimum version is TLS 1.2. With TLS 1.2, the server offers only AEAD cipher suites with forward secrecy (ECDHE with AES-GCM or ChaCha20-Poly1305, without CBC). With TLS 1.3, it uses the suites chosen by Go. The files are read at startup, and a missing or invalid pair prevents the service from starting. After that, the server checks the files again at most once a minute. As a result, a certificate renewed by cert-manager or certbot is served without a restart. If the new pair cannot be loaded, for example because the key was written before its certificate, the server keeps using the previous pair and logs an error. The server sends `Strict-Transport-Security` on HTTPS responses. On plain HTTP responses, it sends this header only when a trusted proxy reports `X-Forwarded-Proto: https` (or `proto=https` in `Forwarded`, when `HTTP_CLIENT_IP_HEADER` is `Forwarded`). The `healthcheck` command uses HTTPS when `HTTP_TLS_CERT_FILE` is set. If you do not set these variables, terminate TLS in a proxy or ingress and list that proxy in `HTTP_TRUSTED_PROXIES`.

**Allowed hosts.** `HTTP_ALLOWED_HOSTS` lists the `Host` values that the server answers. Each entry can be a name (`api.example.com`) or an IP address (`10.0.0.7`, `[2001:db8::1]`). Either kind can include a port (`api.example.com:8443`). Without a port, any port matches. An entry with port `443` or `80` also matches a `Host` without a port, because clients leave out the default port of their scheme. `*.example.com` matches every subdomain, but it does not match `example.com` itself. Comparisons ignore case and a trailing dot. Requests for other hosts get `421 misdirected_request`. This setting protects against DNS rebinding. In this attack, a hostile page makes a browser on the reader's network call the service using the attacker's host name. The protection matters most for the docs UI. `/healthz` and `/readyz` answer any host, because probes use pod IPs. Calls made with `Server.Invoke` have no host and are not checked.

**Connections.** `HTTP_MAX_CONNECTIONS` limits the number of open connections. With the [memory guard](RESILIENCE.md#memory) and a memory limit, a cap applies even when the variable is unset. When the cap is reached and a new client connects, the server closes the keep-alive connection that has been idle the longest and gives its place to the new client. This prevents clients that hold idle connections from keeping other clients out. If no connection is idle, the server closes the connection that has waited the longest for its request, once it has waited more than one second. Such a connection is still receiving its headers. This prevents clients that send headers slowly from holding the cap. When no connection can be closed, the server stops accepting connections until one closes, becomes idle or exceeds that wait. Meanwhile, new clients wait in the operating system's queue, so the service does not run out of file descriptors. Behind a proxy or a load balancer, which sends complete requests, neither case occurs. A request in progress is never interrupted, because the request timeouts already limit it. However, a request that arrives on an idle connection at the moment the server closes it fails. The same happens when `HTTP_IDLE_TIMEOUT` closes a connection. HTTP clients retry such requests when they are idempotent. Below the cap, a connection that has not sent a request yet is closed after `HTTP_READ_HEADER_TIMEOUT`. `HTTP_MAX_IN_FLIGHT` sets the cap on requests.

**Draining.** At the cap, the server closes whatever connection is idle at that moment, including one that became idle an instant ago and whose client is about to use it. `HTTP_CONNECTIONS_DRAIN_AT` makes connections end earlier and in order. Its value is a percentage of the cap, from `50` to `99`. Start with `90`. When the open connections reach that share, the server does two things each time a response starts:

1. It closes connections that nobody is waiting on. First it closes those that have been idle for more than one second, the longest idle first. Then it closes those that have been open for more than one second without sending a request. It closes only as many as it needs to get under the threshold, and it looks through the connections at most every 100 ms. A connection that has been idle for less than one second is left alone, because its client is likely to use it again. So is a connection that received bytes during the last second, because a request is arriving on it.
2. If the count is still at the threshold, responses over HTTP/1.1 carry `Connection: close`. The connection ends after its response, and the client opens a new one for its next request, so no request is lost. Responses over HTTP/2 are not marked. An HTTP/2 connection carries many requests at once, and ending it would drop the requests that the client has just sent on it. A client cannot always send those again. An HTTP/2 connection therefore ends only in step 1, when it carries no request.

The handshake of a WebSocket and a response that already has a `Connection` header are left as they are. While step 2 applies, each HTTP/1.1 request pays for a new connection, so keep the threshold high. Connections that requests keep busy count until their own timeouts end them (`HTTP_READ_HEADER_TIMEOUT`, `HTTP_READ_TIMEOUT`, `HTTP_REQUEST_TIMEOUT`). A connection that carries an [event stream or a WebSocket](REALTIME.md) stays open for as long as its client wants, and the server cannot end it here. Such a connection is not counted: it is taken out of the cap and out of the count, and the percentage applies to the rest. With a cap of 1000 and 400 connections with streams, a value of `90` drains from 940 connections. The server never drains with fewer than two connections of the other kind. A request whose first bytes arrive at the very moment when step 1 closes its connection still fails, as with `HTTP_IDLE_TIMEOUT`. The setting needs a cap on connections and a listener that the server wraps (`ListenAndServe` or `Serve`). Without a cap it does nothing, and the service logs a warning at startup. It is off by default.

**Protocol limits** (always on). Request headers are limited to 32 KiB (`HTTP_MAX_HEADER_BYTES`). An HTTP/2 connection carries at most 100 requests at the same time (`HTTP_H2_MAX_CONCURRENT_STREAMS`). The server reads the headers before it checks anything about a request, so every open connection can make it hold that much memory. For this reason, a value over either default needs a cap on connections, and the [memory guard](RESILIENCE.md#memory) counts it. Over HTTP/2, the guard does not count the default values in full (see the same section). Raising the header size does not raise the limit of bearer tokens, which stays at 8 KiB. `OPTIONS *` goes through the middleware (security headers, logs, rate limits), and the server answers it with `204` and an `Allow` header. A request body with a `Content-Encoding` other than `identity` is rejected with `415 unsupported_content_encoding`. Go never decompresses request bodies, so without this rule a compressed body would reach the JSON decoder. `Server.Invoke` rejects such bodies in the same way.

**Your own listener.** `srv.Serve(ctx, listener)` works like `ListenAndServe`, but it uses a listener that you opened. Examples are systemd socket activation, a unix socket or port `0` in tests. It applies the same TLS, limits and graceful shutdown. Connections on a unix socket carry no client address. If a proxy connects through a unix socket, add `unix` to `HTTP_TRUSTED_PROXIES` so that its `X-Forwarded-For` and `X-Forwarded-Proto` headers are used. Otherwise, all clients share one rate limit and are logged as `@`, and the server logs a warning at startup.

### Client certificates

With `HTTP_TLS_CLIENT_CA_FILE`, the server asks every client for a certificate during the TLS handshake (mutual TLS). The file holds, in PEM format, the certificate authorities that sign the certificates of your clients. The setting needs `HTTP_TLS_CERT_FILE` and `HTTP_TLS_KEY_FILE`. A file without a valid certificate prevents the service from starting.

- A certificate that does not chain to the file, has expired or is not meant for client authentication fails the handshake. A client without a certificate completes the handshake.
- With `HTTP_TLS_CLIENT_AUTH=required`, the default, every request without a verified certificate gets `403 client_certificate_required`, and the server closes the connection. The only exceptions are `GET` and `HEAD` on `/healthz` and `/readyz`, so that probes and the `healthcheck` command work without a certificate. The check runs before CORS, rate limits and authentication, and it covers the docs.
- This differs from servers that refuse such a client in the handshake. Here, a client without a certificate reaches the server and can read the two health endpoints, and nothing else. If you need the refusal in the handshake, terminate TLS in a proxy.
- With `HTTP_TLS_CLIENT_AUTH=optional`, no request is refused for lack of a certificate. The application decides with `dovela.ClientCertificate(ctx)`, which returns the verified certificate or nil. See [Authentication](AUTHENTICATION.md#security-notes).
- A TLS client that only holds a certificate of an authority that the file does not list usually sends none. It is then treated as a client without a certificate.
- Browsers send no certificate with CORS preflight requests. Use `optional` for an API that pages on other origins call.
- Calls made with `Server.Invoke`, and the transports built on it, are not checked. gRPC has its own setting. The requests that the docs console runs for a reader are not checked again, because the reader's own request was.
- The certificate is not part of the caller's identity (`Principal`), and OpenAPI and the docs do not describe the requirement. The access log shows the subject of the certificate as `client_cert`.
- A browser attaches a client certificate by itself, as it does with a cookie. See the rules that follow from this in [Security](SECURITY.md#api).
- Revocation lists (CRL, OCSP) are not checked. Use certificates with a short life, or replace the authority.

**Changing the authorities without a restart.** With `HTTP_TLS_CLIENT_CA_RELOAD`, the server checks the file for changes, at most once per interval, when a client connects or a request arrives on a connection that presented a certificate.

- A new version is accepted only when the whole file is valid: at most 1 MiB, at least one certificate, every certificate readable and no block cut short. Otherwise the current authorities remain in use. The error is logged at once and then at most every 10 minutes while the file stays invalid. The log never holds contents of the file. An accepted version is logged at `INFO` as `dovela: client CA reloaded`.
- A connection opened before the change is checked again at its next request. If its certificate no longer chains to the file, the request gets `403 client_certificate_required` and the connection is closed, in both modes. An open event stream or WebSocket is checked with its credentials, every `HTTP_STREAM_RECHECK` (30 seconds).
- A removed authority therefore stays usable for at most the interval, plus about `HTTP_STREAM_RECHECK` for open streams.
- This applies to the connections whose TLS the server configures (`ListenAndServe` and `Serve`). An application that serves `Handler()` with its own TLS configuration reloads it itself.
- Whoever can write the file decides who is trusted, and with a reload the change applies within the interval instead of at the next restart. Mount the file read-only, and replace it atomically (write a new file and rename it), as Kubernetes does with secrets.

## Compression

`HTTP_COMPRESSION=true` makes the server compress JSON responses with gzip. It is off by default. A proxy in front of the service can compress instead, and it is the place to compress anything that is not JSON.

A response is compressed when all of these conditions hold:

- Its body is JSON that the server wrote: the result of a handler, a problem document, or the replay of a stored response. Files, event streams, WebSockets and the bytes that a handler writes by itself are never compressed.
- The body has at least `HTTP_COMPRESSION_MIN_BYTES` bytes (1024 by default).
- The request accepts gzip in `Accept-Encoding`, with a weight over 0.
- The response has no `Content-Encoding` and no `Content-Range`, and its status is not `206`.
- The response has no strong `ETag`, no digest of its body (`Content-Digest`, `Repr-Digest`, `Digest` or `Content-MD5`) and no `Cache-Control: no-transform`.
- The request has no `Range` header and is not a `HEAD`. The answer to a `HEAD` has the length of the uncompressed body.
- The request carries no credential that a browser attaches by itself (see below).
- The request comes from an HTTP client. Calls through `Server.Invoke`, gRPC and messaging, and the requests of the docs console, are never compressed.

A compressed response has `Content-Encoding: gzip`, the `Content-Length` of the compressed bytes and `Vary: Accept-Encoding`. A response that another client would have received compressed has the `Vary` header too. So does the `304` that answers a conditional request for such a response. If compression does not make the body smaller, the body is sent as it is. The access log counts the bytes that were sent.

**ETag and digests.** A response with a strong `ETag` is never compressed. A strong tag names the exact bytes of the body, and clients send it back in `If-Match`. A compressed body would need another tag, which `If-Match` would not accept. The tags of the `etag` package are strong, so the responses of [conditional requests](CONVENTIONS.md#conditional-requests-etag) are sent as they are, and `If-Match` and `If-None-Match` work as they do without compression. A response with a weak tag (`W/"abc"`) is compressed, and its tag is not changed. A response with a digest of its body is not compressed either, because the digest would no longer match the bytes that are sent. A response with `Cache-Control: no-transform` is sent as it is, so a handler can use that header to keep one response uncompressed. The server adds no `Vary: Accept-Encoding` to these responses, because they are the same for every client.

**Credentials.** When a response holds a secret next to text that an attacker chose, its compressed size reveals the secret little by little (the BREACH attack). The attacker needs the browser of the victim to send requests with a credential that the browser attaches by itself. For this reason, the server never compresses the answer to a request on an endpoint that reads a cookie, on a connection that presented a client certificate, or with an `Authorization` header whose scheme is not `Bearer`. A browser never attaches an API key or a bearer token by itself, so those answers are compressed. [Security](SECURITY.md#api) lists what these rules do not cover.

**Cost.** Compression takes processor time for each response, and about 1.25 MiB of memory for each response that is being compressed. The server compresses at most one response per processor at the same time, and never more than 16. With a memory limit, the compressors take at most a sixteenth of it, the [memory guard](RESILIENCE.md#memory) takes them out of the share of the connections, and the service does not start when the limit cannot hold one compressor (a limit under 20 MiB). When every compressor is busy, or while memory is nearly exhausted, responses are sent as they are. A compressed copy whose buffer is over 64 KiB takes the size of that buffer from `HTTP_BODY_MEMORY` while it is written. All these copies together take at most a quarter of `HTTP_BODY_MEMORY`, so clients that read compressed responses slowly cannot use up the room of request bodies. When there is no room, the body is sent as it is. The docs pages have their own compression, which this setting does not change.

## Behind a reverse proxy

Without `HTTP_TRUSTED_PROXIES`, the service sees the proxy's address as the client of every request. All clients then share one rate limit, logs and audit records show only the proxy, and anonymous callers share one scope of [idempotency keys](IDEMPOTENCY.md). List the proxy's address or subnet in `HTTP_TRUSTED_PROXIES`, but only if that proxy overwrites or appends `X-Forwarded-For`. The server uses `X-Forwarded-For` and `X-Forwarded-Proto` only from those addresses. When a peer with a private, loopback, link-local or shared (`100.64.0.0/10`) address sends `X-Forwarded-For` and is not listed, the server logs a warning, at most once an hour. The warning names the peer and never the header.

The server reads `X-Forwarded-For` from the right and stops at the first address that is not trusted. A value that the client itself sent in front of the proxy's entry therefore cannot change the result.

**Other headers.** By default, `X-Real-IP` and `Forwarded` are not read. If your proxy names the client in one of them, set `HTTP_CLIENT_IP_HEADER`. The server then reads that header only, and ignores the other two completely. A proxy that sets one header and passes the others on as the client sent them therefore cannot be fooled.

| The proxy | Sets | `HTTP_CLIENT_IP_HEADER` |
|---|---|---|
| nginx with `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for`, HAProxy with `option forwardfor`, Traefik, Caddy, Envoy and most cloud load balancers | `X-Forwarded-For`, appended to what the client sent | `X-Forwarded-For` (the default) |
| nginx with `proxy_set_header X-Real-IP $remote_addr` | `X-Real-IP`, overwritten | `X-Real-IP` |
| HAProxy with `option forwarded`, or a proxy that follows RFC 7239 | `Forwarded`, appended | `Forwarded` |

- `X-Real-IP` must appear once and hold one address. It describes one hop only. Use it only when the trusted proxy overwrites it. If the proxy passes the client's own header on, the client chooses its address. An address with a zone (`fe80::1%eth0`) is not accepted in `X-Real-IP` or in `Forwarded`.
- `Forwarded` is read from the right, like `X-Forwarded-For`. The server reads the `for` parameter of each element and stops at the first address that is not trusted. An element without an address (`for=unknown`, `for=_hidden`, or text that is not an element) ends the reading. At most the last 64 elements are examined. The scheme is the `proto` of the last element.
- Calls made with `Server.Invoke` follow the same setting: they keep the configured header and drop the other two.
- The warning about a peer that is not listed also covers the configured header.

**HTTP/2 from the proxy.** With `HTTP_H2C=true`, the server also accepts HTTP/2 without TLS on `HTTP_PORT`, next to HTTP/1.1. The proxy can then send many requests over one connection. The client must start with HTTP/2 directly (prior knowledge). The `Upgrade: h2c` handshake is not offered. In Traefik, this is a server URL with the scheme `h2c://`. In Envoy, it is a cluster with HTTP/2 protocol options.

- Turn it on only behind a proxy on a private network. Whoever can reach the port can use HTTP/2 without TLS, and the service logs a warning when `HTTP_TRUSTED_PROXIES` is empty.
- One connection of the proxy carries the requests of many clients. The limits per client depend on the client address that the proxy sends, as with HTTP/1.1. The connection cap counts the connection once, and `HTTP_H2_MAX_CONCURRENT_STREAMS` limits its requests.
- A WebSocket handshake needs HTTP/1.1. Over HTTP/2 it gets `426`, so let the proxy use HTTP/1.1 for those routes. Event streams work over HTTP/2.
- When a client leaves, the proxy cancels its request on the shared connection. The service sees it as a client that disconnected: the context of the request is canceled, and the access log shows `499`.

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
