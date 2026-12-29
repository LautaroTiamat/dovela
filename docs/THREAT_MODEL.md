# Threat model

**English** · [Español](es/THREAT_MODEL.md)

This document describes what Dovela protects, which attackers it protects against, and where its protection ends. It is intended for people who deploy services built with it, review their security or change the framework. [SECURITY.md](SECURITY.md) describes the controls themselves. This document explains why the controls exist and which responsibilities remain with the application.

The document covers the framework, its integrations in `contrib/`, the code that it generates and the way it is released. It is reviewed with every minor release. It is also reviewed whenever a change adds an entry point, a credential or a trust boundary.

## System overview

A Dovela service is a single Go binary. Requests can reach it through up to four entry points. Every entry point leads to the same chain of checks, which runs before any operation:

```
                       ┌───────────────────────────── Dovela service ─────────────────────────────┐
 API clients ── HTTP ──┤                                                                          │
 gRPC clients ─ gRPC ──┤  transport → limits → authentication → validation → handler → database   │
 Broker ── messages ───┤                                                                          │
 Docs readers ─ HTTPS ─┤  /_dovela: sign-in → session → CSRF → Send (same chain) / Simulate       │
                       └──────────────────────────────────────────────────────────────────────────┘
                              │                      │                         │
                       identity provider        Redis / Valkey            database
                       (OIDC, optional)        (shared limits,         (outbox, data)
                                                streams, optional)
```

### Assets

| Asset | Why it matters |
|---|---|
| Application data in the database | This is the main target. Its confidentiality and the integrity of users' records must be protected. |
| API keys, docs access key, OIDC client secret, message signing keys, database and Redis credentials | Each of these grants access to part of the assets above. |
| Bearer tokens of end users | A token can act as its user until it expires. |
| The API contract (routes, schemas, internals shown by the docs) | It helps an attacker find weak endpoints. |
| Availability of the service | Every abuse limit exists to protect it. |
| Integrity of Dovela itself (modules, the `dovela` command, generated code) | A compromised release compromises every service built with it. |
| Logs, audit records, traces and metrics | They contain request metadata. They must not contain secrets. |

### Actors

| Actor | Assumed capability |
|---|---|
| Anonymous Internet client | Can send any bytes to any exposed port, from many addresses and at a high rate. |
| Authenticated caller | Holds a valid API key or bearer token. Tries to reach data or operations beyond what that credential allows. |
| Docs reader | Has signed in to `/_dovela` with the access key or with SSO. May be curious, careless or compromised. |
| Cross-site attacker | Controls a web page that a docs reader or an API user visits. |
| Network attacker | Can observe or change traffic between the client, the service, the proxy and its back ends, unless TLS prevents it. |
| Compromised dependency or broker | Can write arbitrary data in places that the service reads, such as a stream, a Redis key or a module. |
| Malicious contributor | Proposes changes to Dovela or tampers with its build. |

Some attackers are out of scope. These include an attacker who can run code on the host, who has the service's own credentials, or who has administrative access to the database, the identity provider or the cloud account. The framework cannot defend a process against its own operating system.

## Trust boundaries and threats

Threats are grouped by trust boundary. Each threat is classified with STRIDE: **S**poofing, **T**ampering, **R**epudiation, **I**nformation disclosure, **D**enial of service and **E**levation of privilege. Each entry lists the controls that Dovela provides and the residual risk that remains with the operator or the application.

### 1. Network → HTTP server

| Threat | STRIDE | Controls | Residual risk |
|---|---|---|---|
| Eavesdropping on traffic or changing it | T, I | Native TLS (`HTTP_TLS_CERT_FILE`, `HTTP_TLS_KEY_FILE`) with TLS 1.2+ and modern cipher suites. Certificates are reloaded when the files change. HSTS is sent on TLS connections and behind a proxy that reports HTTPS. In production, a warning is logged when neither TLS nor a trusted proxy is configured. | When TLS ends at a proxy, the operator is responsible for the connection from the proxy to the service. |
| Slowloris, oversized headers or bodies, connection floods | D | Timeouts for every phase of a request. Limits on header and body size. `HTTP_MAX_CONNECTIONS` limits open connections. At that limit, an idle connection, or a connection still sending its headers after one second, gives way to a new client. Conservative HTTP/2 limits on concurrent streams. Rate limits per IP address and per caller. The IP limit applies per `/64` on IPv6 and includes CORS preflights. Its table holds at most 100,000 clients, and a new client replaces the least recently used of a few clients chosen at random. Load shedding with `HTTP_MAX_IN_FLIGHT`. | Volumetric attacks require protection at the network level, such as a CDN or a load balancer. |
| Many large bodies at once, or connections that fill their buffers, until the kernel kills the process for lack of memory | D | The memory guard, which is on by default when there is a container limit or `MEMORY_LIMIT`. The Go runtime, the connections, their buffers in the operating system and the bodies being read at the same time each get a share of the limit. Bodies take memory as they arrive. When there is no room, they wait or receive `503`. While memory is nearly exhausted, new requests receive `503` before any of their content is read, and their connections are closed. | Without a memory limit, only the values set by hand apply. Memory that a handler uses on its own, such as large responses or its own caches, is limited only by refusing new requests. |
| A holder of a valid credential who stops sending or reading on endpoints with longer deadlines or larger bodies (`//dovela:timeout`, `//dovela:maxbody`), to hold memory and connections | D | A raised body limit needs a body budget of at least twice its size, or the server does not start. Those endpoints together take at most half of the body budget, so every other endpoint keeps the other half. `HTTP_MAX_IN_FLIGHT_PER_CLIENT` limits the requests that one client holds at the same time, and a warning is logged at startup in production when it is off. The deadlines of an endpoint start after authentication. `dovela check` warns about public endpoints with long deadlines or large bodies (DOV118). | One client can fill the half that those endpoints share for as long as their deadlines allow, when `HTTP_MAX_IN_FLIGHT_PER_CLIENT` is off or when the client has many credentials or addresses. Those endpoints then answer `503 overloaded`. The limit for each client applies per replica. Without a memory limit, there is no budget to share. |
| Event streams kept open to exhaust memory or connections, or read slowly | D | `HTTP_MAX_STREAMS` and `HTTP_MAX_STREAMS_PER_CLIENT`. A maximum duration for each stream. A client that does not read for 15 s is disconnected. Data waiting for a client is limited to 64 KiB. The events of a hub are stored once for all clients. | The limit for each client applies per replica. Users behind the same address share it. |
| A page on another site opens a WebSocket on behalf of a user (cross-site WebSocket hijacking), because CORS does not apply to WebSockets | S, E | Dovela does not authenticate with cookies, so a page on another site would need the credential itself. The `Origin` must be the same host or one of `HTTP_CORS_ORIGINS`. This check runs before authentication. On a socket whose handshake reads the application's own cookie (`cookie:"name"`) or the whole `Cookie` header (`header:"Cookie"`, in any letter case), `*` in `HTTP_CORS_ORIGINS` is ignored, so only the same host and the origins listed by name pass. | Clients that are not browsers can send any `Origin`, or none. Every origin listed in `HTTP_CORS_ORIGINS` can open a socket that reads a cookie, with the user's cookie, and read its messages. `SameSite` does not stop a listed sibling subdomain, because it belongs to the same site. Pages on a sibling subdomain are on the same host only if the proxy forwards a different `Host`. |
| A WebSocket client that floods the server, sends very large messages, stops in the middle of a message or never answers | D | The stream limits apply. `WS_MAX_MESSAGE_BYTES` limits message size. The server handles one message at a time, at the rate of `WS_MESSAGE_RPS`, and does not read more meanwhile. Each message takes a slot of `HTTP_MAX_IN_FLIGHT`. Pings disconnect clients that stop answering. Closing a connection also has a time limit. | The limits apply per connection, and a client can open up to `HTTP_MAX_STREAMS_PER_CLIENT` connections. |
| An event stream that stays open after the caller loses access | E, I | Credentials are checked again every 30 s. `HTTP_STREAM_MAX_DURATION` forces a new request, which runs the handler's checks again. | Access that is withdrawn in the application's own data continues until that new request. The application decides which topics a caller may follow. |
| Faking the client address to avoid the limits | S | `X-Forwarded-For` is used only when it comes from `HTTP_TRUSTED_PROXIES`. In production, ranges wider than `/8` (IPv4) or `/16` (IPv6) are rejected. | A trusted proxy that forwards headers set by the client without changing them. |
| Host header attacks, DNS rebinding | S, T | `HTTP_ALLOWED_HOSTS` answers `421` to unknown hosts. | This setting is off by default. Services that build URLs from `Host` should enable it. |
| Request smuggling and parser confusion | T | Go's HTTP parser rejects ambiguous message framing. A request `Content-Encoding` other than identity is rejected (`415`). JSON bodies are parsed strictly (see below). | |

### 2. Request → operation (authentication, authorization, input)

| Threat | STRIDE | Controls | Residual risk |
|---|---|---|---|
| Calling an endpoint without credentials | S, E | Every endpoint requires an API key unless it is marked otherwise. `dovela.New` refuses to start when a required verifier is missing. | An endpoint that is deliberately marked `//dovela:security none`. |
| Cross-site request forgery on endpoints that read a cookie | S, T | Dovela never authenticates with cookies and never sends `Access-Control-Allow-Credentials`. JSON bodies require `application/json`. [Uploads](CONVENTIONS.md#uploads) accept only the types that `//dovela:accepts` declares, and never forms. DOV117 warns when an endpoint that reads a cookie accepts `text/plain`, which a page of another site can send. A cookie sent twice with different values is rejected. The [documented pattern](AUTHENTICATION.md#session-renewal-with-a-cookie) requires the `__Host-` prefix, `SameSite`, a custom header and a `Sec-Fetch-Site` check. | An endpoint that reads a cookie and has no body can be triggered by a cross-site form or a simple request, unless the application requires a custom header. `SameSite` does not stop sibling subdomains. When the browser holds no such cookie, a sibling subdomain can set one, unless its name starts with `__Host-`. |
| Guessing or stealing API keys | S | Keys have 24+ characters. They are stored as SHA-256 digests, compared in constant time and never logged. Named keys (`API_KEYS_NAMED`) have a name, and can have scopes and an expiry date. As a result, a leaked key has limited rights and can be traced to its owner. Named keys that are easy to guess are rejected. In `API_KEYS`, such keys only produce a warning. A leaked key can be removed without a restart (`API_KEYS_RELOAD` with key files). It can also be revoked by name on every replica within `REDIS_APIKEY_REFRESH` (`REDIS_APIKEY_REVOCATION`). A revoked key receives the same answer as an unknown key. | Keys stored outside a secret manager. A revoked key keeps working for up to one refresh interval. It also keeps working on a replica that has not read the revocation list since it started, because the store was down (fail open). Keys in `API_KEYS` cannot be revoked by name. Anyone who can write the revocation set can lock out named keys. |
| Forged or replayed bearer tokens | S | `oidcdovela` accepts only asymmetric signatures and always checks `iss`, `aud` and `exp`. It limits how often keys are fetched. The verifier has a deadline. | Long token lifetimes set at the provider. |
| Using a valid credential beyond its rights | E | Scopes per operation (`//dovela:scope`, and `//dovela:anyscope` for one of several). They are enforced for tokens and for named API keys that list scopes. | Scopes that are too broad. |
| Reading or changing another user's record (BOLA/IDOR) | E, I | The analyzer reports warning DOV700 for endpoints that accept bearer tokens and have path parameters when no code reachable from the handler reads the caller's identity. The documented pattern is to load the record by id **and** owner, and to answer `404` if it is not found. Endpoints that every caller may use are marked `//dovela:shared`. | The framework cannot know the ownership rules. The application must perform this check. |
| Mass assignment, type confusion, oversized input | T, E | The generated binding converts every parameter to its declared type and validates it. Unknown JSON fields and trailing data are rejected. | |
| Malicious uploaded files (a false type, a path in the name, a large file) | T, E, D | An [upload](CONVENTIONS.md#uploads) is refused with `415` before its body is read when its `Content-Type` is not declared. It is read within `HTTP_MAX_BODY_BYTES` and the body budget of the memory guard. Its name loses its directories, control characters and the characters that file systems refuse. Dovela never uses the name as a path, never logs the bytes, and never stores them for idempotency. | Dovela checks the type that the client declares, not the bytes. The application must parse the content before it trusts it, never use the name as a path, and scan files that other users will open. |
| Differences between JSON parsers (`{"role":"user","Role":"admin"}`) | T, E | Duplicate keys and invalid UTF-8 are rejected before decoding. By default, keys that differ only in case also count as duplicates. | Other services that parse the same body again with different rules. |
| SQL injection | T, I, E | Database integrations use placeholders. The analyzer reports a warning (DOV701) when SQL text is built with formatting or concatenation. | Raw SQL marked `//dovela:trustedsql` must really be built from an allowlist. |
| Duplicate side effects from retries | T | Support for `Idempotency-Key` (`HTTP_IDEMPOTENCY`). Each key runs once per caller, and anonymous callers are identified by client address. On endpoints that read cookies (`cookie:"name"`) or the whole `Cookie` header (`header:"Cookie"`), the key also covers them, so anonymous callers behind one address with different cookies never share a stored response. For anonymous callers, the key also covers header parameters that carry a credential (`Authorization`, `Proxy-Authorization`, the API key header, and headers named like a secret, such as `X-Refresh-Token`). Repeated requests receive the stored response. Reusing a key for a different request is rejected with `422 idempotency_key_reused`. The memory store never forgets a request in progress. It first forgets the responses of the caller that holds the most. It stores no error response larger than 64 KiB. As a result, one caller cannot push out the responses of other callers. | This feature is off by default. Side effects outside the database still need their own idempotency. The memory store has a size limit, so callers from many addresses at the same time can still push out old responses. In that case, use `contrib/redisdovela` sized for the traffic. Behind a proxy that is not in `HTTP_TRUSTED_PROXIES`, every anonymous caller shares the proxy's address and its key scope (the server logs a warning). Constant or guessable keys let callers that share an address receive each other's stored responses. |

### 3. Operation → response, logs and telemetry

| Threat | STRIDE | Controls | Residual risk |
|---|---|---|---|
| Revealing internal details in errors | I | Problem documents with stable codes. Unexpected errors and panics become a generic `500`. The text of database errors is redacted. The cause of a fault (`Wrap`) is logged and never sent. | Error [extensions](CONVENTIONS.md#error-extensions) and details are a channel that the application controls, and they reach the client as they are. Never put `err.Error()` or the text of a driver in them. |
| Returning secrets in responses | I | The analyzer reports warning DOV702 for response fields with names that suggest credentials (`password`, `token`, `secret`, `api_key`…). | Secrets stored under names that do not suggest a secret. |
| Secrets in logs | I | Dovela never logs keys or tokens. The analyzer reports a warning (DOV703) when values with names that suggest credentials are logged. Traces never export SQL arguments or rows. | Application logs that write whole objects. |
| Denying an action, or not detecting abuse | R | The audit log (`AUDIT_LOG`) writes one record for every write and every `401`/`403`. Each record holds the caller, operation, status, request ID and client address, and never bodies or credentials. Actions in the docs are also recorded. A pluggable sink can send records to a tamper-evident store. | Anyone who controls the host can erase records kept on that host. Send the records to another location. With `AUDIT_USER_AGENT`, records hold a value that the client chooses. It is cleaned and cut to 512 bytes, but it is never proof of anything. |
| Caching of private responses | I | Every API response includes `Cache-Control: no-store` and other security headers. | |
| Injecting headers through a file name or type | T | Dovela writes `Content-Type`, `Content-Length` and `Content-Disposition` of a [file](CONVENTIONS.md#files) itself, and a handler cannot set them. The name loses its directories. Control and format characters become `_` and are never dropped. The ASCII name replaces quotes, backslashes, `;` and `%`, and the UTF-8 name is percent-encoded (RFC 8187). The media type must be one that `//dovela:file` declares, and its parameters are quoted again. | The extension of the name is not compared with the media type. |
| Running active content from the API origin | T, E | The API origin never runs script. JSON and problem documents cannot run, and files of active types are attachments with a sandboxed CSP that handlers cannot change. The docs share this origin. Only PDF, plain text, CSV and raster images can be shown inline, and `nosniff` stops the browser from guessing another type. | A PDF that a user uploaded and that the application shows inline is displayed under the API's address. Serve such files as attachments. |
| Serving an uploaded file back | T, E | An [upload](CONVENTIONS.md#uploads) is only given to the handler. Dovela never serves it. A `dovela.File` of an active type, such as HTML or SVG, is always an attachment with a sandboxed CSP, even when its bytes came from a user. | An application that returns uploaded bytes inline, or under a declared type that differs from the real content, can show a user's file under the API's address. Never serve uploaded active content inline. Serve uploaded files as attachments, or from object storage on another domain. |
| Exhausting memory with files | D | A file is limited by `HTTP_MAX_FILE_BYTES` (16 MiB). While it is written, its size is taken from the budget for bodies of the memory guard, and a full budget answers `503 overloaded`. A warning at startup reports a limit over an eighth of the memory limit. | The handler builds the file in memory before the limit is checked. A slow reader holds the bytes until `HTTP_WRITE_TIMEOUT`, which the budget reservation bounds but does not prevent. |

### 4. Docs UI (`/_dovela`)

| Threat | STRIDE | Controls | Residual risk |
|---|---|---|---|
| Brute-force attacks on the access key | S | The key has 32+ characters and its digest is compared in constant time. Attempts are limited per client to 10 every 15 minutes. A client is one IPv4 address or one IPv6 `/56`. After 1,000 attempts from all clients, each client is limited to one attempt every 15 minutes. This is a pressure state, not a lockout, so the correct key still gets in. With a shared docs store (`REDIS_DOCS_STATE`), all replicas count attempts together. | Without a shared docs store, each replica counts its own failures, so N replicas allow N times the limit. Under pressure, an attacker with many addresses still gets one guess per address. |
| Locking readers out, flooding the docs store | D | Under pressure, sign-in limits each client separately instead of blocking everyone. Each client can start at most 20 single sign-ons every 15 minutes. `NewMemoryDocsStore` keeps a quota for each kind of key, so sign-ins in progress never evict sessions or counters. | When the quota for sign-ins in progress is full, new single sign-ons receive `503` for up to 10 minutes. The number of Redis keys depends on how many clients an attacker controls. Size Redis accordingly and monitor it. |
| A shared key with no accountability | R, E | Each reader signs in with SSO through OpenID Connect (`oidcdovela`), using the Authorization Code flow with PKCE, state and nonce. Roles decide who may use **Send** or **Simulate**, and the server enforces them. Every action in the docs goes to the audit log. | When only the shared key is used, readers cannot be told apart. |
| Any account of the identity provider becoming a docs reader | S, E | `DOCS_READ_ROLES` is required with SSO. Only readers who hold one of the roles get a session. Other readers are rejected and recorded (`no_read_role`). `*` admits every account, and only when it is set on purpose. | With `DOCS_READ_ROLES=*`, every account of the provider can read the docs. Without `DOCS_SEND_ROLES` and `DOCS_SIMULATE_ROLES`, those accounts can also send and simulate. |
| CSRF, clickjacking, XSS | S, T, E | Every change of state requires a CSRF token and passes same-origin checks. A strict CSP forbids inline code. `frame-ancestors 'none'` is set. Data is written with `textContent`. | |
| Session theft | S | Sessions use random 256-bit tokens stored as digests, either in memory or in the shared docs store. The shared store keeps no session token or CSRF token. Cookies are `HttpOnly` and `Secure`, and use the `__Host-` prefix on HTTPS. Sessions have an idle expiry and an absolute expiry. Signing out ends the session on every replica. | With a shared docs store, anyone who can write its keys can open a session. Limit the Redis account to its prefixes. |
| Open redirects after sign-in | S | Return targets are restricted to paths inside the docs. | |
| Docs readers seeing message payloads, or deleting dead letters | I, T, R | The page exists only with `WithDeadLetters`. `DOCS_DEAD_LETTER_ROLES` limits it to single sign-on readers who hold a role, and the server enforces this. The page shows only the configured topics and lists 25 dead letters at a time. Each action handles at most 50 of them. Every attempt is recorded in the audit log with the topic and the IDs. | Without `DOCS_DEAD_LETTER_ROLES`, every docs reader can use the page. A warning reports this at startup in production and with single sign-on. A discard cannot be undone. |
| Messages crafted to exhaust or mislead the dead letters page | D, S | Every part of a message is limited before it is shown: 8 KiB of payload, 1 KiB per field, 50 headers, and indentation up to 32 levels only. Every part is also escaped. Forms are limited to 8 KiB. The result shown after an action is signed for the session. | A page reads up to 26 whole messages from the broker. Limit the size of messages at the producers. |
| Docs readers starting or stopping scheduled tasks | D, T, I, R | The page exists only with `WithTasks`. `DOCS_TASK_ROLES` limits it to single sign-on readers who hold a role, and the server enforces this. The page offers only the tasks defined in the code and accepts no input from the reader. A task never overlaps with itself, no matter how often it is requested. Every attempt is recorded in the audit log with the task. | Without `DOCS_TASK_ROLES`, every docs reader can use the page. A warning reports this at startup in production and with single sign-on. The page shows the errors that tasks return (up to 500 characters), so keep secrets and personal data out of them. A paused task stays paused until it is resumed. Set an alert on `dovela.schedule.last_success_age`. |
| Simulations changing real data | T | Simulations are offered only when all database access runs in the request's transaction, which is always rolled back. They are rejected in production. A run-time guard on database handles checks statements that carry the request's context. | Side effects outside the database, such as e-mail and payments. Statements run without the request's context, such as goroutines, `context.Background()` and GORM calls without `WithContext`, which the guard cannot see. Mark such endpoints `//dovela:nosimulate`. |
| Real values in the traces of sent requests | I | **Send** traces show statements without arguments or rows. They show errors by kind, code or Go type, and never show their text. | Simulation traces show values and errors in full. This is by design. |
| Docs exposing the contract | I | The docs are off in production unless `DOCS_ENABLED=true` is set. They are on by default in other environments. An access key or single sign-on is required. Production rejects insecure cookies. | When the docs are enabled, they reveal the API to every reader. |

### 5. Messaging and gRPC

| Threat | STRIDE | Controls | Residual risk |
|---|---|---|---|
| Forged or altered messages in the broker or the outbox table | S, T | Optional HMAC-SHA256 signatures (`MESSAGING_SIGNING_KEYS`). The signature is made when the outbox stores the message. It covers the message ID, topic, key, headers, payload and the time of signing, and includes a key ID for rotation. Consumers send unsigned, altered, unknown-key and stale messages directly to the dead letters. Messages never carry credentials: a consumer never copies the `Authorization`, `Proxy-Authorization`, `Cookie` or API key header of a message, even to an operation that declares it as a parameter. Each consumer route adds the credentials that it is configured with. | Without signing keys, anyone who can write to a stream or to the outbox table can start the operations routed from it. A message replayed within the age window is absorbed only when the consumer has an inbox configured. |
| Poison messages | D | Invalid messages go to the dead letters immediately. Other messages go there after a limited number of attempts. This also applies when they make the handler panic or crash the process. A topic full of failures does not delay the retries of other topics. | Dead letters keep the payloads. Protect them in the same way as the streams. |
| Exhausting gRPC resources before authentication | D | Limits on message size and number of elements before decoding. Concurrent decoding is limited by a memory budget (`GRPC_DECODE_MEMORY_BYTES`). Decoder panics are recovered. | |
| gRPC without TLS, listing the contract | I | TLS is required in production unless a proxy terminates it. Reflection is off outside development. It is limited to the contract and to the public `.proto` files (well-known types, health, reflection), including extensions. | |

### 6. Back ends (database, Redis, identity provider)

| Threat | STRIDE | Controls | Residual risk |
|---|---|---|---|
| Unencrypted or unverified database connections | I, T | In production, unencrypted or unverified connections to SQL Server, PostgreSQL and MySQL are rejected. | |
| Unencrypted connections to Redis or brokers | I, T | Production requires `rediss://` with credentials for Redis, `amqps://` with an account other than `guest` for RabbitMQ, and `KAFKA_TLS` for Kafka. The exception is when `REDIS_PLAINTEXT`, `RABBITMQ_PLAINTEXT` or `KAFKA_PLAINTEXT` states that the server is reached only through a private network. | A private network that is less private than assumed. |
| Service accounts with too many privileges | E | Generated projects use a separate account for migrations. Redis ACLs are documented. | The operator sets the rights of each account. |
| The identity provider redirects to plain HTTP | S | `oidcdovela` rejects a redirect from HTTPS to another scheme. It reads the keys and the discovery document again every hour. | A compromised provider is out of scope. |

### 7. Supply chain

| Threat | STRIDE | Controls | Residual risk |
|---|---|---|---|
| Tampered module versions | T | Go's checksum database pins every published version. Tags are protected and are never moved. | |
| Tampered release binaries | T | Builds are reproducible. SLSA build provenance and SBOM attestations are signed with Sigstore. Downloads can be verified with `gh attestation verify`. | Users who do not verify their downloads. |
| Forged release tags | S | Tags are signed. A tag ruleset blocks updates and deletions. | |
| Vulnerable or malicious dependencies | T, E | Dependencies are kept to a minimum. CI runs `govulncheck` and CodeQL. Dependabot updates actions and modules. Actions are pinned to a commit. Workflow tokens have the least privilege they need. OpenSSF Scorecard runs on the repository. | A dependency that is compromised before anyone notices. |
| Memory-safety and parser bugs | D, E | The framework is written in pure Go, and the generated code does not use `unsafe`. Every parser has fuzz tests, which run on every pull request and every week with ClusterFuzzLite. | |

## Assumptions

- The operator keeps credentials in a secret manager or in mounted files, and sets `APP_ENV=production` in production.
- Proxies listed in `HTTP_TRUSTED_PROXIES` overwrite the forwarding headers that they receive from clients instead of appending to them. If they do not, the list includes only the proxies in front of the service.
- Clocks are roughly synchronized. This matters for token expiry, message age and key expiry.
- The application implements its own business authorization, such as the ownership of records. Dovela authenticates the caller, enforces scopes and warns about endpoints that never read the caller's identity. It cannot decide who owns each record.

## Reporting

Report vulnerabilities privately, as described in the [security policy](../.github/SECURITY.md). Reports are in scope if they show that one of the controls above fails, or if they describe a threat that this document does not cover.
