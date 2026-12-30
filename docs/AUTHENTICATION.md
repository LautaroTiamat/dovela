# Authentication

**English** · [Español](es/AUTHENTICATION.md)

Each endpoint declares how its callers authenticate. Dovela checks the credentials before the handler runs. It also documents the scheme in OpenAPI and in the docs UI. When authentication fails, the framework answers with a standard problem document and a `WWW-Authenticate` challenge.

- [Schemes](#schemes)
- [Named API keys](#named-api-keys)
- [Rotating and revoking keys](#rotating-and-revoking-keys)
- [Bearer tokens with OpenID Connect](#bearer-tokens-with-openid-connect)
- [Scopes and roles](#scopes-and-roles)
- [The caller in your code](#the-caller-in-your-code)
- [Object-level authorization](#object-level-authorization)
- [Responses](#responses)
- [Providers](#providers)
- [Tokens for the service's own calls](#tokens-for-the-services-own-calls)
- [Your own verifier](#your-own-verifier)
- [Session renewal with a cookie](#session-renewal-with-a-cookie)
- [Signing in to the docs](#signing-in-to-the-docs)
- [Security notes](#security-notes)

## Schemes

| Directive | Callers send | Configured with |
|---|---|---|
| `//dovela:security apikey` | `X-API-Key: <key>` (the header name is set by `security.apiKeyHeader`) | `API_KEYS`, `API_KEYS_NAMED` |
| `//dovela:security bearer` | `Authorization: Bearer <access token>` | `OIDC_ISSUER`, `OIDC_AUDIENCE` (`contrib/oidcdovela`, or `dovela.WithBearer`) |
| `//dovela:security apikey bearer` | either one | one or both |
| `//dovela:security none` | nothing | — |

Endpoints without the directive use `security.default` from `dovela.json`. Its value is `apikey` unless you change it. The service does not start if an endpoint needs a scheme that is not configured. An `apikey bearer` endpoint accepts the schemes that are configured. This lets the same code run with API keys in one environment and with an identity provider in another.

When a request sends both a key and a token, the token takes precedence. An invalid token is rejected even if the key is valid. On an `apikey bearer` endpoint of a service without a token verifier, the `Authorization` header is ignored and only the key is checked.

`API_KEYS` holds the simplest form of keys. The keys are separated by commas, and each key must have at least 24 characters. The same key cannot appear twice in the list. To read them from a file instead, such as a Docker or Kubernetes secret, use `API_KEYS_FILE`. Configuring several keys lets you rotate them without downtime.

## Named API keys

The keys in `API_KEYS` are anonymous. Their callers are `apikey:1`, `apikey:2`… in the order of the list, and every key may do everything. `API_KEYS_NAMED` adds keys that have a name, scopes and an expiry date. You can use both lists together.

```sh
API_KEYS_NAMED='billing|orders:read orders:write|2026-06-30|<key>,reporting|orders:read||<key>,ops|||<key>'
```

Each entry has the form `name|scopes|expiry|key`:

- **name**: from 1 to 64 characters, using lower-case letters, digits, `.`, `_` or `-`. The name must be unique and cannot consist only of digits. The caller is `Principal{Scheme: "apikey", Subject: "apikey:<name>"}`. Logs, the audit log and per-caller rate limits use this subject. Renaming a key changes its subject.
- **scopes**: a space-separated list of what the key may do. It may be empty. Each scope is printable ASCII without spaces, double quotes or backslashes, with at most 128 characters, as in OAuth. A key with scopes must grant every scope that an endpoint requires with `//dovela:scope`, and one of the scopes of `//dovela:anyscope` when the endpoint has that directive. Otherwise the request receives `403 insufficient_scope`, as with a token. The handler sees the scopes in `Principal.Scopes`. A key without scopes behaves like a key from `API_KEYS` and is not checked against scopes.
- **expiry**: a date in the form `YYYY-MM-DD`. It may be empty. The key works until the end of that day (UTC). After that, the key receives `401 invalid_api_key`, like an unknown key, and the access log shows `auth_error` "expired API key apikey:<name>". At startup, the service logs a warning for each key that has expired or that expires within 14 days.
- **key**: the key itself. It comes last, so it may contain `|`, but it may not contain `,`. It must have at least 24 characters and must not be easy to guess. Keys with fewer than 8 distinct characters, or made of a short repeated pattern, are rejected. Generate keys with `openssl rand -base64 32`. A named key cannot repeat another named key or a key of `API_KEYS`. It also cannot be equal to `DOCS_ACCESS_KEY`.

To read the entries from a file instead, such as a Docker or Kubernetes secret, use `API_KEYS_NAMED_FILE`, with one entry per line. Configuration errors identify the entry by its position and its name, as in `API_KEYS_NAMED entry #2 (billing): …`. They never print a key.

In code, put the same entries in `Settings.APIKeysNamed`:

```go
s.APIKeysNamed = []string{
	"billing|orders:read orders:write|2026-07-01|" + billingKey,
	"ops|||" + opsKey,
}
```

On each request, every configured key is compared in constant time. The time the check takes does not reveal which key matched, whether any key matched, or whether the key had expired. Only the SHA-256 digests of the keys are kept in memory.

**Scopes on endpoints.** `//dovela:scope` and `//dovela:anyscope` work on `apikey`, `bearer` and `apikey bearer` endpoints. They do not work on public endpoints. A named key with scopes must grant every scope that `//dovela:scope` lists, and one of the scopes that `//dovela:anyscope` lists. The keys in `API_KEYS` and the named keys without scopes are treated as trusted service credentials. They are never checked against scopes. For this reason, give scopes to every key that must be limited. If named keys have scopes but no endpoint declares `//dovela:scope` or `//dovela:anyscope`, the scopes have no effect, and the server logs a warning at startup.

**Rotation.** Add the new key under a new name, such as `billing-2026`. Move the client to the new key, and then remove the old entry. Expiry dates make forgotten keys stop working automatically. With `API_KEYS_RELOAD`, none of these steps needs a restart (see [Rotating and revoking keys](#rotating-and-revoking-keys)).

The keys in `API_KEYS` are checked for length, but they are not rejected for being easy to guess. Such a key only causes a warning at startup and after each reload. The warning gives the position of the key, such as `apikey:2`.

## Rotating and revoking keys

Keys are read at startup. Two optional features can change them while the service runs. The first one reloads the key files. The second one is a list of revoked keys that all replicas share. Both features are off by default.

**Reloading the key files.** Set `API_KEYS_RELOAD` to an interval, such as `30s`. The minimum is `1s`. Keep the keys in files (`API_KEYS_FILE`, `API_KEYS_NAMED_FILE`), such as a Kubernetes secret volume. The service then applies changes to the files without a restart. You can add a key, move the client and remove the old key, each time by rewriting the file. In code, the settings are `Settings.APIKeysReload`, `APIKeysFile` and `APIKeysNamedFile`.

- The files are checked when a request presents a key, at most once per interval. The service compares the contents of the files with a SHA-256 hash and follows symbolic links. As a result, it detects a rewrite of the same size within the same second. It also detects the swap of a Kubernetes secret volume (`..data`) and a file renamed into place. An idle service does no work. The first request after the interval already uses the new keys. Write the files atomically, by writing a temporary file and renaming it over the old one, as Kubernetes does. A file rewritten in place may be read while it is half written. A truncated key that still has 24 characters would then be accepted as a new key.
- A changed file is read and checked with the same rules as at startup. These rules cover lengths, easy-to-guess named keys, names, scopes, dates, a key that repeats another key, and a key equal to `DOCS_ACCESS_KEY`. The new table of keys replaces the old one in a single step. A request sees either the old keys or the new ones, never a mix of both.
- If a changed version breaks a rule or contains no key, the service keeps its current keys. It logs an `ERROR` (`reloading the API keys failed; the current keys stay in use`) that identifies the entries, such as `#2 (billing)`, but never shows a key. The service does not try that version of the files again, but it does try the next change. If the files cannot be read at all, for example because one file is missing while it is being replaced, the current keys also stay in use. In that case the error is logged at most once a minute, and the files are read again at the next interval.
- A successful reload is logged at `INFO` as `API keys reloaded`. The entry includes the counts (`keys`, `named_keys`) and the names that were `added`, `removed` and `changed` (same name, new key), with at most 20 names of each kind. The warnings about expiry and easy-to-guess keys are logged again.
- Keys set directly in the variables (`API_KEYS`, `API_KEYS_NAMED`) cannot change while the process runs. If `API_KEYS_RELOAD` is set and no file is used, the service logs a warning at startup. When only one list comes from a file, the list set in a variable stays as it is.
- A reload cannot enable API keys on endpoints that started without any. This applies to `apikey bearer` endpoints of a service that had only a token verifier.

**Revoking a key on every replica.** A leaked key must stop working on all replicas at once, without waiting for a deployment. `dovela.WithAPIKeyRevocations(source, refresh)` rejects the named keys that `source.Revoked(ctx)` lists. `refresh` sets how often the list is read again. A value of `0` means `10s`. Any other value must be at least `1s`. `contrib/redisdovela` provides a source backed by Redis. Enable it with `REDIS_APIKEY_REVOCATION=true` (see [Resilience](RESILIENCE.md#revoked-api-keys-shared-by-replicas)). For example:

```sh
redis-cli SADD dovela:apikeys:revoked billing   # revoke apikey:billing
redis-cli SREM dovela:apikeys:revoked billing   # restore it
```

```go
rev := redisdovela.NewAPIKeyRevocations(client, "dovela:apikeys:", time.Second)
err := rev.Revoke(ctx, "billing") // rev.Restore(ctx, "billing") undoes it
```

The set is named `<REDIS_APIKEY_PREFIX>revoked`. By default, this is `dovela:apikeys:revoked`.

- A revoked key receives exactly the same answer as an unknown key. The response is `401 invalid_api_key`, with the same body and headers, after the same constant-time comparison with every key. The access log shows `auth_error` "revoked API key apikey:billing".
- Each replica keeps the last list it fetched. While it serves requests, it reads the list again in the background every `refresh` interval (`REDIS_APIKEY_REFRESH`, default `10s`). A revocation therefore takes effect within that interval, and no request waits for the store. Each fetch may take at most 5 seconds. A server that is used only through `Server.Invoke` fetches the list in the background when a request presents a key and the list is due for a refresh.
- The list is fetched for the first time when the server is built (`dovela.New`), with a limit of 2 seconds. This way, a restarted service does not accept keys that were revoked while it was down.
- A change is logged at `INFO` as `revoked API keys updated`. The entry includes the number of revoked keys and the names that were `newly_revoked` and `restored`.
- **Fail open.** If a fetch fails, the last list stays in use, and the failure is logged at `ERROR` at most once a minute. Until the first fetch succeeds, for example when the store is down at startup, no key is revoked. This prevents an outage of the store from locking out every caller. Revocation is a quick way to stop a key, but it should not be the only one. Also remove the key from its file or variable, or let its expiry date pass.
- Only named keys can be revoked, and they are revoked by name. Names that do not belong to any key are ignored, so one list can serve several services. The keys in `API_KEYS` (`apikey:1`, `apikey:2`…) cannot be revoked. Remove them from the list instead, or from the file when you use `API_KEYS_RELOAD`. If revocations are enabled and there is no named key, the service logs a warning at startup.
- The Redis source rejects a set that has more than 10,000 names. In that case the fetch fails, and the last list stays in use.

An event stream or a WebSocket that is already open checks its key again every `HTTP_STREAM_RECHECK` (30 seconds by default), and up to a tenth later. A removed or revoked key can therefore keep it for that long, plus one second. For a key that is revoked through Redis, add `REDIS_APIKEY_REFRESH`. To end it at once, call [`Server.EndStreams`](REALTIME.md#ending-the-streams-of-a-caller) with the subject of the key, such as `apikey:billing`, after the key stops working.

You can use any store. Implement `dovela.APIKeyRevocations` (`Revoked(ctx) ([]string, error)`), return before the deadline of `ctx`, and keep the list bounded in size. A panic in `Revoked` is treated as a failed fetch.

## Bearer tokens with OpenID Connect

`contrib/oidcdovela` verifies JWT access tokens from any OpenID Connect provider. It checks the tokens locally with the provider's public keys. It does not call the provider on each request, unless you turn on [introspection](#opaque-tokens-introspection) for opaque tokens.

```sh
go get github.com/LautaroTiamat/dovela/contrib/oidcdovela
```

```go
type Config struct {
	dovela.Settings
	Auth oidcdovela.Settings // OIDC_ISSUER, OIDC_AUDIENCE…
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	if _, err := oidcdovela.Setup(svc, c.Auth); err != nil {
		return nil, err
	}
	return dovelagen.New(dovelagen.Deps{}, svc.Options()...)
}
```

```sh
OIDC_ISSUER=https://idp.example.com/realms/shop   # exactly the iss of the tokens
OIDC_AUDIENCE=shop-api                            # the aud this API accepts
```

If `OIDC_ISSUER` is not set, `Setup` does nothing, unless the docs sign-in described below is configured. If it is set, `Setup` registers the verifier (`dovela.WithBearer`) and a readiness check named `oidc`. It also tries to load the provider's keys immediately. If the provider cannot be reached yet, the service still starts and logs a warning. A token is accepted when all of the following conditions are true:

1. It is a signed JWT that uses an asymmetric algorithm from `OIDC_ALGORITHMS` (RS256 to EdDSA). `none` and HMAC are never accepted.
2. Its signature verifies with one of the provider's keys, selected by `kid`.
3. `iss` is the issuer, `aud` (or the claim of `OIDC_AUDIENCE_CLAIM`) contains one of the audiences, `exp` is present and in the future, and `nbf` and `iat` are not in the future. All these times are checked with the tolerance of `OIDC_CLOCK_SKEW`.
4. It has a subject (`OIDC_SUBJECT_CLAIM`). When `OIDC_TOKEN_TYPE` is set, `typ` must match it.

| Variable | Default | |
|---|---|---|
| `OIDC_ISSUER` | — | Enables token verification. It must be an absolute `http(s)` URL without credentials, query or fragment. In production, it must use `https`. |
| `OIDC_EXTRA_ISSUERS` | — | More providers whose tokens are accepted, separated by commas. See [Several issuers](#several-issuers). |
| `OIDC_AUDIENCE` | — | Required when the issuer is set. A comma-separated list. One of the values must be in `aud`. |
| `OIDC_AUDIENCE_CLAIM` | `aud` | The claim that is compared with `OIDC_AUDIENCE`, for providers whose access tokens have no `aud`. A dot in the name reads a field inside an object. At most 128 bytes. See below. |
| `OIDC_JWKS_URL` | from discovery | The URL of the key set. Set it to skip discovery, for example to use an address of the provider inside the cluster. In production, it must use `https`. |
| `OIDC_SCOPES_CLAIM` | `scope,scp` | The claims that hold the scopes or roles. See below. |
| `OIDC_SUBJECT_CLAIM` | `sub` | The claim used as `Principal.Subject`. In Microsoft Entra ID, the stable user identifier is in `oid`. |
| `OIDC_TOKEN_TYPE` | any | Compared with the `typ` header, ignoring case and an `application/` prefix. `at+jwt` rejects ID tokens and other JWTs (RFC 9068). |
| `OIDC_ALGORITHMS` | all asymmetric | `RS256`, `RS384`, `RS512`, `PS256`, `PS384`, `PS512`, `ES256`, `ES384`, `ES512`, `EdDSA`. Limit it to the algorithms that your provider uses, for example `RS256`. |
| `OIDC_CLOCK_SKEW` | `30s` | The tolerance for the times in the token. The maximum is `5m`. `0s` means the default. |
| `OIDC_HTTP_TIMEOUT` | `10s` | The time limit for each request to the provider, between `1ms` and `1m`. |
| `OIDC_CA_FILE` | system CAs | A PEM file with the provider's CA, such as a corporate or cluster CA. It is added to the system CAs. |
| `OIDC_INTROSPECTION_URL` | — | The provider's token introspection endpoint. Setting it makes the verifier accept tokens that are not JWTs. See [Opaque tokens: introspection](#opaque-tokens-introspection), which also describes `OIDC_INTROSPECTION_CLIENT_ID`, `OIDC_INTROSPECTION_CLIENT_SECRET` and `OIDC_INTROSPECTION_CACHE`. |

`OIDC_AUDIENCE` and `OIDC_JWKS_URL` require `OIDC_ISSUER`. Setting either of them without the issuer is a configuration error. `OIDC_AUDIENCE_CLAIM`, `OIDC_EXTRA_ISSUERS` and `OIDC_INTROSPECTION_URL` have no effect without the issuer. They are not an error, and `Setup` logs a warning that names the ones that are set.

`Setup` and `oidcdovela.New` accept options. `oidcdovela.WithHTTPClient(c)` fetches the provider's documents with your own `*http.Client`, for example to use a proxy or client certificates. In that case `OIDC_CA_FILE` is not used, but `OIDC_HTTP_TIMEOUT` still limits each request. The verifier works on a copy of the client, so your client is never changed. Its `CheckRedirect` function still applies, after the redirect rule described below. `oidcdovela.WithLogger(log)` sets where the verifier writes its warnings. `Setup` uses the service's logger. `oidcdovela.WithTokenCheck(check)` adds a check of your own to every accepted token (see [Revoking tokens and checks of your own](#revoking-tokens-and-checks-of-your-own)).

**The audience claim.** Some providers do not write `aud` in their access tokens. AWS Cognito writes `client_id`, which is the app client that obtained the token. With `OIDC_AUDIENCE_CLAIM=client_id`, the verifier compares that claim with `OIDC_AUDIENCE`, and `aud` is not checked. `OIDC_AUDIENCE` then lists the app clients whose tokens the API accepts. The claim must hold a string or an array of strings. One of its values must be equal to one of the audiences, and the value is not split at spaces. A token without the claim is rejected, so the audience check cannot be turned off. Use only a claim that the provider sets and that the client cannot choose. A claim such as `scope` is not a limit on who the token is for.

**Keys.** The keys are read from the discovery document (`OIDC_ISSUER/.well-known/openid-configuration`). The `issuer` in that document must match, and its `jwks_uri` must use `https`, unless the issuer itself uses `http`. The keys are cached for one hour. They are fetched again when a token names an unknown key, or when its signature does not verify with any of the keys, at most once every ten seconds. Because of this limit, a forged token causes no extra load on the provider. Keys with a `use` other than `sig` are ignored. A key that cannot be read is skipped with a warning. A private key published by mistake is used only as a public key. If the provider is down, the cached keys stay in use. If no key was ever loaded, tokens receive `503 auth_unavailable`, and `/readyz` reports the `oidc` check as failing until the keys load. Requests never wait for the hourly refresh. The expired keys keep verifying tokens while a single fetch runs in the background. Only the requests that need the fetch wait for it. These are requests made before any key was loaded, and requests whose key ID is not in the cache or whose signature does not verify with the cached keys. Each of them waits no longer than its own deadline.

Without `OIDC_JWKS_URL`, the discovery document is read again at the first fetch of the keys after the address it gave is one hour old. The other fetches, such as those caused by unknown keys, do not read it again. This way, if a provider moves its `jwks_uri`, the service follows the change without extra requests. If the discovery document cannot be read at that moment, the key set URL it gave before stays in use, and a warning is logged. Redirects are followed for both documents. The only exception is a redirect from `https` to another scheme, which is rejected. The keys decide which tokens are accepted, so they are never read over plain `http` once `https` was requested.

### Several issuers

`OIDC_EXTRA_ISSUERS` lists more providers whose tokens the API accepts. Typical cases are several realms or tenants, and a new provider during a migration. The list is empty by default.

```sh
OIDC_ISSUER=https://idp.example.com/realms/shop
OIDC_EXTRA_ISSUERS=https://idp.example.com/realms/partners,https://new-idp.example.com
```

- **Which keys verify a token.** The verifier reads `iss` from the token before it uses any key. The value must be exactly `OIDC_ISSUER` or one entry of the list. The signature is then verified only with the keys of that issuer. A token that names any other issuer is rejected, and nothing is fetched for it. Each issuer has its own discovery document, key set and cache. The limit of one fetch every ten seconds applies to each issuer.
- **The subject.** Only the tokens of `OIDC_ISSUER` keep their subject as it is. The subject of a token of an extra issuer is `<issuer>#<subject>`, for example `https://idp.example.com/realms/partners#7f3a2c`. Two providers therefore never produce the same `Principal.Subject`, even when they issue the same `sub`. Per-caller rate limits, the audit log and idempotency keys use this subject, so callers of different issuers never share them. A token of `OIDC_ISSUER` whose subject starts with an extra issuer and `#` is rejected. After you remove that issuer from the list, such a subject is accepted again. `Principal.Claims` holds the claims as the provider signed them, with `iss` and the plain subject.
- **Which provider is `OIDC_ISSUER`.** The provider whose subjects your application has stored must stay `OIDC_ISSUER`. When you add a provider, add it to the list. The stored subjects then stay valid, and the users of the new provider receive subjects that carry its issuer. Do not move a provider from `OIDC_ISSUER` to the list. That change gives another subject to every user of that provider, and it gives the plain subjects to the users of the provider that takes its place. If both providers issue the same identifier to different people, a user of one provider then owns the records of a user of the other. To make a new provider `OIDC_ISSUER`, first change the stored subjects to the form that they will have.
- **What the issuers share.** Every issuer uses the same `OIDC_AUDIENCE`, `OIDC_AUDIENCE_CLAIM`, `OIDC_ALGORITHMS`, `OIDC_SCOPES_CLAIM`, `OIDC_SUBJECT_CLAIM`, `OIDC_TOKEN_TYPE`, `OIDC_CLOCK_SKEW`, `OIDC_HTTP_TIMEOUT` and `OIDC_CA_FILE`. `OIDC_JWKS_URL` applies to `OIDC_ISSUER` only. The extra issuers always use discovery.
- **Trust.** Every listed issuer can grant every scope; list only providers that you trust as much as the first one. A provider decides what it writes in its tokens. The administrator of any listed issuer can therefore issue a token with any audience and any scope that this API accepts. The subject described above protects the records that you check by owner. It does not protect an operation that only a scope guards.
- **Readiness.** The `oidc` readiness check reports the keys of `OIDC_ISSUER` only. While the keys of an extra issuer cannot be loaded, its tokens receive `503 auth_unavailable`, and a warning is logged with that issuer. The replica stays in rotation. An outage of the provider of one tenant therefore does not stop the other tenants. The service tries to load those keys again at most once every ten seconds. After the first attempt has failed, the tokens of that issuer receive the `503` at once and do not wait for the provider. The only exception is the request that starts the next attempt, which waits for it for at most `OIDC_HTTP_TIMEOUT`. Nobody can therefore hold many requests open by naming an issuer that does not answer.
- **Startup.** `Setup` loads the keys of all the issuers at the same time, within one `OIDC_HTTP_TIMEOUT`. The log line `oidcdovela: bearer tokens on` names the extra issuers in `extra_issuers`.

The list holds at most 16 issuers. Each one follows the rules of `OIDC_ISSUER`, has at most 255 bytes, does not contain `#`, and appears only once. Write each issuer exactly as its tokens carry it in `iss`. An entry that names `OIDC_ISSUER` or another entry in a different way is a configuration error, because only one of the two forms could ever load keys. The differences that count are capital letters in the scheme or the host, the default port, and a `/` at the end. A pattern that stands for many issuers, such as one issuer for each tenant of a provider, is not supported, because it would trust issuers that nobody listed. Settings for each issuer, such as its own audience or key set URL, need [your own verifier](#your-own-verifier). The docs sign-in does not use the list.

### Opaque tokens: introspection

Some providers issue access tokens that are not JWTs. Only the provider can tell whether such a token is valid. With `OIDC_INTROSPECTION_URL`, the verifier asks the provider's token introspection endpoint (RFC 7662) about these tokens. Introspection is off by default.

```sh
OIDC_INTROSPECTION_URL=https://idp.example.com/realms/shop/protocol/openid-connect/token/introspect
OIDC_INTROSPECTION_CLIENT_ID=shop-api
OIDC_INTROSPECTION_CLIENT_SECRET_FILE=/run/secrets/oidc_introspection_secret
```

| Variable | Default | |
|---|---|---|
| `OIDC_INTROSPECTION_URL` | — | Enables introspection. It follows the rules of `OIDC_ISSUER`. In production, it must use `https`. |
| `OIDC_INTROSPECTION_CLIENT_ID` | — | The client that the service uses at the endpoint, sent with `client_secret_basic`. At most 255 bytes. It must be set together with the secret. |
| `OIDC_INTROSPECTION_CLIENT_SECRET` | — | The secret of that client. To read it from a file instead, use `OIDC_INTROSPECTION_CLIENT_SECRET_FILE`. |
| `OIDC_INTROSPECTION_CACHE` | `10s` | How long an answer of the provider is reused, between `1s` and `5m`. `0s` means the default. A revoked token may keep working for this long. |

The client ID, the secret and the cache have no effect without `OIDC_INTROSPECTION_URL`. For the client ID and the secret, `Setup` logs a warning.

**Which tokens.** A token that has the form of a JWT is verified locally, as described above. It is never sent to the endpoint, whatever the result. A JWT has three segments separated by dots, and its first segment is a JSON header in base64url. Every other token is introspected. A caller therefore cannot choose how a token is verified. `OIDC_TOKEN_TYPE` applies to JWTs only. An introspected token belongs to `OIDC_ISSUER`, and the extra issuers are never asked.

**The request.** The service sends a `POST` with `token=<token>&token_type_hint=access_token`. It adds HTTP Basic credentials when the client ID is set. Without a client ID, `Setup` logs a warning, because most providers refuse a request without credentials. The request uses the same HTTP client as the keys (`OIDC_CA_FILE`, `WithHTTPClient`) and the limit of `OIDC_HTTP_TIMEOUT`. Redirects are not followed, so the token goes only to the address that you configured.

**What is checked.** A token is accepted when the answer is a JSON object and all of the following conditions are true:

1. `active` is the boolean `true`.
2. `iss`, when present, is `OIDC_ISSUER`. `token_type`, when present, is `bearer`.
3. `exp`, `nbf` and `iat`, when present, are numbers and pass the checks of a JWT with the tolerance of `OIDC_CLOCK_SKEW`. `exp` is optional here, because `active` is the provider's statement about expiry.
4. `aud`, or the member named in `OIDC_AUDIENCE_CLAIM`, contains one of the audiences. This check is mandatory, because many providers answer `active: true` for any token of the realm. If the answers of your provider have no `aud`, you can set `OIDC_AUDIENCE_CLAIM=client_id`, which is a standard member of the answer. Note what this choice gives up. `client_id` names the client that asked for the token, not the API that the token is for. The check then limits which clients' tokens are accepted, and it also accepts a token that one of those clients obtained for another API of the same provider. Use `aud` when your provider reports it.
5. It has a subject (`OIDC_SUBJECT_CLAIM`).

The scopes come from `OIDC_SCOPES_CLAIM`, as with a JWT. `Principal.Claims` holds the members of the answer.

**Cache.** An accepted answer is reused for `OIDC_INTROSPECTION_CACHE`, and never past the `exp` of the token. The times are checked again on every request. A rejected token is remembered for the same period, so sending it again costs no request. This also applies when the reason was temporary, such as an `nbf` slightly ahead of the clock, or a replica of the provider that had not seen the token yet. Such a token is accepted only after the period ends, which is up to five minutes with the largest `OIDC_INTROSPECTION_CACHE`. Requests that carry the same token at the same time share one request to the provider. The cache holds SHA-256 digests of the tokens, never the tokens. Each request receives its own copy of the claims.

**Known and unknown tokens.** A token that the provider accepted in the last ten minutes is known. Any other token that is not in the cache is unknown. Each kind has its own limit of requests in progress and its own count of failures. A flood of invalid tokens therefore cannot take the requests reserved for the tokens that are in use. It can still use up the requests that the provider allows the service, as described below.

| Limit | Value |
|---|---|
| Answer of the endpoint | at most 64 KiB |
| Accepted answers in the cache | at most 10,000, and 16 MiB in total |
| Rejected tokens in the cache | at most 2,000 |
| Known tokens | at most 10,000 |
| Requests in progress for known tokens | at most 24 |
| Requests in progress for unknown tokens | at most 8, and one for each client address (an IPv4 address or an IPv6 `/64`) |
| Wait of an unknown token for its turn | at most 1 second, and at most 256 tokens wait at the same time |
| Pause after failures | after 5 failed requests in a row for one kind of token, no request for 1 second, then one request at a time until 3 in a row are answered |
| Pause of unknown tokens after a `429` | the `Retry-After` of the answer, between 1 second and 1 minute, or 5 seconds without it. It doubles, up to 1 minute, each time a `429` returns within a minute of the last pause |

These limits are fixed. Requests that do not have a client address, such as the calls of a messaging route, count as one address.

**When the provider fails.** The token cannot be verified when the endpoint is down, answers with an error, takes longer than `OIDC_HTTP_TIMEOUT`, or sends something that is not an answer. The request then receives `503 auth_unavailable` with `Retry-After: 5`. Nothing is cached, and a token is never accepted because the provider cannot be reached. A token whose answer is still in the cache keeps working until that answer expires. The failure is logged at `WARN` at most once a minute, without the token. The `oidc` readiness check does not cover the endpoint, because it cannot ask without a token.

**Which failures pause the requests.** Only the failures that show a problem of the endpoint count towards the pause of the table. These are a request that cannot be sent, a timeout, a `5xx` answer, a `429`, and a `401` or `403`, which mean that the provider refused the credentials of the service. Any other answer may depend on the token that was sent. Examples are a `400` for a string that the provider does not read, and an answer over 64 KiB. Such an answer gives `503` to the request that carried the token, and it does not count. A caller therefore cannot pause the tokens of the others by sending such tokens. After a pause, the requests return one at a time, and three answers in a row end the pause. An endpoint that has just recovered therefore does not receive all the waiting requests at once.

**When the provider limits the requests.** A `429` means that the service has used the requests that the provider allows it. The requests for unknown tokens then stop for the time given in the table, and the unknown tokens that wait for a turn receive `503` at once. The requests for known tokens continue, so the tokens in use get the capacity that is left.

With introspection, the capacity of the provider is part of the availability of the API. These risks remain:

- Every unknown token costs the provider one request, and anyone can send one. The limits bound how many of these requests run at the same time. They do not bound how many the provider receives in a minute. If the provider allows the service a number of requests per period, a flood of invalid tokens from many addresses can use them up. The tokens in use then receive `503` when their cached answer expires, until the provider accepts requests again. The pause after a `429` keeps the flood from using every period, but not from using one. A longer `OIDC_INTROSPECTION_CACHE` and a higher limit at the provider reduce the effect.
- During such a flood, a token that is used for the first time competes with the flood for the eight requests, and it is not asked about while the unknown tokens are paused. It may receive `503`, and its client retries.
- If something in front of the provider, such as a web application firewall, answers `401`, `403`, `429` or `5xx` depending on the token, one address can pause the unknown tokens by sending such a token repeatedly. Where you can, make it answer those tokens with `400`.
- Known tokens have no limit for each address or each caller. A caller that holds many valid tokens can occupy the 24 requests of the known tokens. This caller is identified: the access log shows its subject and its address.
- A gateway that presents the tokens of many users from one address has its new tokens verified one at a time. If the gateway forwards the address of the client, list it in `HTTP_TRUSTED_PROXIES`.

**Refresh tokens.** Some providers report refresh tokens as active. The checks of `token_type` and of the audience reject the usual cases. With `OIDC_AUDIENCE_CLAIM=client_id`, the audience check does not help: a refresh token of an accepted client carries that `client_id`, and it is accepted when the provider reports it as active without a `token_type`. Test that your provider's refresh tokens are rejected. If they are not, add a check of your own, as the next section describes.

**Open streams.** Event streams and WebSockets check their credentials again while they are open (see [Real time](REALTIME.md)). With introspection, each of these checks may be one request to the provider. While the endpoint cannot be reached, an open stream continues.

In OpenAPI, the `bearer` scheme keeps `bearerFormat: JWT`. It is a hint for readers and does not limit the tokens that the API accepts.

### Revoking tokens and checks of your own

A JWT is valid until its `exp`, even after the user signs out or the account is disabled. There are two ways to shorten that time. The first one is a short token lifetime at the provider. The second one is a check of your own, which rejects tokens that the verifier accepted. `oidcdovela.WithTokenCheck` adds such a check. Typical uses are a list of revoked tokens (the `jti` claim), a disabled account and a claim that every token must have.

```go
// Revoked is your own list of revoked tokens, for example a Redis set.
type Revoked interface {
	Has(ctx context.Context, jti string) (bool, error)
}

func notRevoked(list Revoked) oidcdovela.Option {
	return oidcdovela.WithTokenCheck(func(ctx context.Context, p dovela.Principal) error {
		jti, _ := p.Claims["jti"].(string)
		if jti == "" {
			return errors.New("token without jti")
		}
		revoked, err := list.Has(ctx, jti)
		switch {
		case err != nil:
			// The list cannot be read: 503, and the client retries.
			return dovela.ErrAuthUnavailable.Wrap(err)
		case revoked:
			return errors.New("token revoked")
		}
		return nil
	})
}

// in the start function
_, err := oidcdovela.Setup(svc, c.Auth, notRevoked(list))
```

- The check runs on every request, after the verifier accepted the token. This includes the requests whose introspection answer came from the cache. It never runs for a token that the verifier rejected, so it cannot accept a token.
- The check receives a copy of the caller, and `Scheme` is not set yet. Changes to the copy are discarded. A check can reject a token, but it cannot change the caller. It never receives the token itself.
- An error rejects the token with `401 invalid_token`. Its text goes to the access log as `auth_error`, so it must not contain a secret. To choose another response, return `dovela.ErrAuthUnavailable` or another `*fault.Error` that is not `unauthenticated`, as [your own verifier](#your-own-verifier) does.
- Decide what happens when your store fails. `ErrAuthUnavailable` rejects every token during the outage. A `nil` error accepts revoked tokens during it.
- The check runs within the deadline of the request, on every request. Keep it fast, for example with a copy of the list in memory.
- Several checks run in the order given, and the first error decides. The docs sign-in and the [token source](#tokens-for-the-services-own-calls) never run them.

Dovela has no built-in list of revoked tokens. Such a list needs a shared store and a rule for outages, and both depend on the application. With introspection, the provider itself reports a revoked token, after at most `OIDC_INTROSPECTION_CACHE`.

## Scopes and roles

```go
// CreateOrder places an order.
//
//dovela:route POST /api/v1/orders
//dovela:security bearer
//dovela:scope orders:write
func (h *OrderHandler) CreateOrder(ctx context.Context, in CreateOrderInput) (Order, error)
```

The token must grant every listed scope. Otherwise the request receives `403 insufficient_scope`. To require several scopes, repeat the directive or list several scopes on one line. Scopes appear in OpenAPI and in the docs. In OpenAPI, they are the roles of the `bearer` requirement. On endpoints that accept only API keys, they are the roles of the `apiKey` requirement, as OpenAPI 3.1 allows. On an `apikey` endpoint, the same directive limits the named keys that have scopes (see [Named API keys](#named-api-keys)). If an endpoint with `//dovela:security none` has a scope, the service does not start.

To accept one of several scopes, list them with `//dovela:anyscope`:

```go
// GetOrder returns one order.
//
//dovela:route GET /api/v1/orders/{id}
//dovela:security bearer
//dovela:scope orders
//dovela:anyscope orders:read orders:admin
func (h *OrderHandler) GetOrder(ctx context.Context, in GetOrderInput) (Order, error)
```

The caller needs `orders` and at least one of `orders:read` and `orders:admin`. The directive lists from 2 to 16 scopes on one line, and it is written once for a handler. It only adds a requirement: every scope of `//dovela:scope` is still needed. A caller that holds none of the alternatives receives `403 insufficient_scope`. The `WWW-Authenticate` header of that response names the scopes of `//dovela:scope` and the first alternative, which together are a set that the client can request. In OpenAPI, each alternative is one security requirement of the operation. List the alternatives from the least to the most privileged: the challenge names the first one, and a simulation runs with the first one. The handler tells which alternative the caller holds with `caller.HasScope`.

Providers place permissions in different claims. `OIDC_SCOPES_CLAIM` lists the claims to read, and their values are merged. Each claim holds either a space-separated string or an array. A dot in the name reads a field inside an object.

| Provider | `OIDC_SCOPES_CLAIM` |
|---|---|
| OAuth scopes (most providers) | `scope` (the default, together with `scp`) |
| Microsoft Entra ID | `scp` for delegated permissions and `roles` for app roles, so `scp,roles` |
| Keycloak / Red Hat build of Keycloak realm roles | `scope,realm_access.roles` |
| Auth0 RBAC | `scope,permissions` |
| A namespaced custom claim | `https://example.com/roles` (exact names take precedence over dotted paths) |

The keys in `API_KEYS` and the named keys without scopes are trusted service credentials, so they are not checked against scopes. Give scopes to named keys (see [Named API keys](#named-api-keys)), or use only `bearer` on endpoints that must always check scopes.

## The caller in your code

```go
func (h *OrderHandler) CreateOrder(ctx context.Context, in CreateOrderInput) (Order, error) {
	caller, _ := dovela.PrincipalFrom(ctx)
	return h.orders.Create(ctx, caller.Subject, in.toDomain())
}
```

`caller.HasScope("orders:approve")` reports whether the caller holds a scope. Use it for decisions that depend on the data rather than on the endpoint. `//dovela:scope` already covers the endpoint itself.

`Principal` describes the caller. `Scheme` is `apikey`, `bearer` or `simulation`. `Subject` is the subject of the token, `apikey:N` for the Nth key in `API_KEYS`, or `apikey:<name>` for a named key. None of these subjects reveals the key. For a token of an issuer listed in `OIDC_EXTRA_ISSUERS`, the subject is `<issuer>#<subject>` (see [Several issuers](#several-issuers)). `Scopes` holds the scopes. `Claims` holds the verified claims for your own checks, such as a tenant, and is nil for API keys. Pass the data that the use case needs as plain values. Services should not depend on how callers authenticate. `PrincipalFrom` returns `false` on endpoints with `//dovela:security none`. In handler tests, build the context with `dovela.ContextWithPrincipal`.

`apikey:N` follows the order of `API_KEYS`. Logs and per-caller rate limits use it. To rotate a key without changing the subjects of the other keys, replace the key in its current position. You can also add the new key at the end and remove the old one later.

Docs simulations skip authentication. They run as `Principal{Scheme: "simulation", Subject: "simulation"}` with the scopes of the endpoint: every scope of `//dovela:scope` and the first alternative of `//dovela:anyscope`, never the other alternatives. A docs reader who holds one of the roles in `DOCS_SIMULATE_AS_ROLES` can choose the subject, the scopes and the claims of that caller. `Scheme` is still `simulation`. Code that must tell a simulated caller from an authenticated one checks `Scheme` or calls `dovela.Simulating`. This matters for anything that your code keeps by subject outside the database, such as a cache: a simulation as a chosen subject would write under the key of a real caller. See [Simulations](SECURITY.md#simulations).

## Object-level authorization

A valid token identifies the caller, and scopes define what kind of actions the caller may perform. Neither one proves that order 42 belongs to the caller. Consider an endpoint such as `GET /orders/{id}` that loads the order by its ID only. It returns any order to anyone who has a token and tries other IDs. This problem is called broken object-level authorization, or IDOR. It is the first risk in the OWASP API Security Top 10. Check ownership where the data is loaded. Look up the resource by its ID *and* its owner. When the resource does not belong to the caller, answer 404 rather than 403. This prevents callers from finding out which IDs exist.

```go
// rest: pass the caller to the use case as a plain value.
func (h *OrderHandler) GetOrder(ctx context.Context, in GetOrderInput) (Order, error) {
	caller, _ := dovela.PrincipalFrom(ctx)
	o, err := h.orders.Get(ctx, caller.Subject, in.ID)
	if err != nil {
		return Order{}, err
	}
	return toOrder(o), nil
}

// store: the owner is part of the query, so another caller's order is "not found".
func (s *OrderStore) Find(ctx context.Context, owner string, id int64) (*domain.Order, error) {
	row := sqldovela.Conn(ctx, s.db).QueryRowContext(ctx,
		"SELECT id, total FROM orders WHERE id = $1 AND owner = $2", id, owner)
	// ... domain.ErrOrderNotFound on sql.ErrNoRows
}
```

`dovela check` warns about endpoints that accept bearer tokens and have path parameters when none of the code they reach reads the caller (DOV700, see [RULES.md](RULES.md#security)). If every authenticated caller may access every resource, as in a shared catalog, mark the handler with `//dovela:shared`.

Since release v1.3.0, the rule also covers endpoints without path parameters that take a query parameter or a top-level body field named like an identifier, such as `customer_id` in `GET /orders?customer_id=7`. A check whose results are thrown away, as in `_ = s.authz.Check(ctx, id)`, does not count as reading the caller.

## Responses

| Status | Code | When | `WWW-Authenticate` |
|---|---|---|---|
| 401 | `invalid_api_key` | The API key is missing, wrong, expired or revoked. | `ApiKey header="X-API-Key"`, plus `Bearer` on endpoints that also accept tokens |
| 401 | `invalid_token` | There is no token, or the token fails verification. Also when the request sends no credentials at all to an `apikey bearer` endpoint of a service with a token verifier. | `Bearer`, or `Bearer error="invalid_token"` when a token was sent, plus `ApiKey header="X-API-Key"` on endpoints that also accept keys |
| 403 | `insufficient_scope` | A valid token, or a named API key with scopes, lacks a required scope. | `Bearer error="insufficient_scope", scope="…"` on endpoints that accept tokens. No header on `apikey` endpoints. |
| 503 | `auth_unavailable` | The provider's keys cannot be loaded, the introspection endpoint cannot verify the token, or the verifier did not answer in time. | — (with `Retry-After: 5`) |

The header named in `ApiKey header="…"` is `security.apiKeyHeader`. The client never receives the reason why a token or key was rejected, such as an expired token, a wrong audience, an unknown key or a missing scope. The reason goes to the access log as `auth_error`. For accepted callers, and for callers rejected because of a missing scope, the access log also records `auth` (the scheme) and `subject`. Tokens and keys are never logged. When the [audit log](OBSERVABILITY.md#audit-log) is enabled, every `401` and `403` also produces an `audit` record.

## Providers

Any provider works if it publishes an OpenID Connect discovery document and signs access tokens as JWTs. The following table shows typical settings.

| Provider | `OIDC_ISSUER` | `OIDC_AUDIENCE` |
|---|---|---|
| Keycloak / Red Hat build of Keycloak | `https://<host>/realms/<realm>` | The client ID, added to `aud` with an audience mapper. |
| Microsoft Entra ID (v2 tokens) | `https://login.microsoftonline.com/<tenant>/v2.0` | The application (client) ID. |
| Auth0 | `https://<tenant>.auth0.com/` (with the trailing slash) | The API identifier. |
| Okta | `https://<org>.okta.com/oauth2/<server>` | The audience of the authorization server. |
| Google | `https://accounts.google.com` | Your client ID. Google access tokens are opaque, so this setup verifies ID tokens. |
| AWS Cognito | `https://cognito-idp.<region>.amazonaws.com/<pool>` | Access tokens carry `client_id` instead of `aud`. Set `OIDC_AUDIENCE_CLAIM=client_id`, and list the app client IDs in `OIDC_AUDIENCE`. |

Opaque access tokens, which are not JWTs, require token introspection. Set `OIDC_INTROSPECTION_URL` when the provider has an introspection endpoint (see [Opaque tokens: introspection](#opaque-tokens-introspection)).

Machine-to-machine callers obtain tokens from the same provider with the OAuth 2.0 client credentials grant. As a result, `bearer` alone covers both services and users. A Dovela service obtains such a token with `oidcdovela.NewTokenSource`, as the next section describes.

## Tokens for the service's own calls

A service that calls a `bearer` operation needs a token of its own. A typical case is a consumer that turns messages into calls (see [Transports](TRANSPORTS.md#consuming)). `oidcdovela.NewTokenSource` obtains the token from the provider with the OAuth 2.0 client credentials grant. It keeps the token and asks for a new one shortly before the token expires.

```go
type Config struct {
	dovela.Settings
	Auth   oidcdovela.Settings
	Client oidcdovela.ClientSettings // OIDC_CLIENT_*: the service's own client
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	tokens, err := oidcdovela.NewTokenSource(c.Auth, c.Client, oidcdovela.WithLogger(svc.Logger))
	if err != nil {
		return nil, err
	}
	consumer, err := messaging.NewConsumer(broker, "billing", []messaging.Route{
		{Topic: "orders.paid", Operation: "invoices.create", Credentials: tokens.Credentials},
	})
	if err != nil {
		return nil, err
	}
	svc.Use(dovela.WithTransport(consumer))
	return dovelagen.New(dovelagen.Deps{}, svc.Options()...)
}
```

```sh
OIDC_CLIENT_ID=billing-service
OIDC_CLIENT_SECRET_FILE=/run/secrets/oidc_client_secret
OIDC_CLIENT_SCOPES=invoices:write
```

`ClientSettings` is not part of `oidcdovela.Settings`. Add the field to read `OIDC_CLIENT_*`; without it these variables are not read. Many applications already use the names `OIDC_CLIENT_ID` and `OIDC_CLIENT_SECRET` for their own code, and those applications are not affected.

| Variable | Default | |
|---|---|---|
| `OIDC_CLIENT_ID` | — | The client of the service at the provider. Setting it enables the token source. At most 255 bytes. |
| `OIDC_CLIENT_SECRET` | — | **Required** with the client ID. It is sent with `client_secret_basic`. To read it from a file instead, use `OIDC_CLIENT_SECRET_FILE`. |
| `OIDC_TOKEN_URL` | from discovery | The token endpoint. When it is empty, the endpoint comes from the discovery document of `OIDC_ISSUER`. In production, it must use `https`. |
| `OIDC_CLIENT_SCOPES` | — | The scopes to ask for, separated by commas or spaces. At most 32 names. |
| `OIDC_CLIENT_AUDIENCE` | — | Sent as the `audience` parameter. Auth0 and other providers need it to issue a token for an API. At most 255 bytes. |

`NewTokenSource(settings, client, options...)` takes the issuer, `OIDC_HTTP_TIMEOUT` and `OIDC_CA_FILE` from `oidcdovela.Settings`. The settings may be empty when `OIDC_TOKEN_URL` is set. A service that only calls others therefore needs neither `OIDC_ISSUER` nor `OIDC_AUDIENCE`. The options are `WithHTTPClient` and `WithLogger`. `NewTokenSource` does not contact the provider. It returns an error when the client is not configured or its settings are wrong, so that the service does not start. `oidcdovela.Setup` does not create a token source.

`tokens.Token(ctx)` returns the token. `tokens.Credentials(ctx)` returns the header `Authorization: Bearer <token>`, and it has the type of `messaging.Route.Credentials`. For other calls, such as your own HTTP requests, use `Token`.

- **Reuse.** The token is reused until 30 seconds before it expires, or until the last fifth of its lifetime if that is shorter. It is never reused for more than one hour. The lifetime is the `expires_in` of the answer. Without it, the lifetime comes from the `exp` of the token when the token is a JWT, and is 60 seconds otherwise.
- **One request at a time.** Calls that need a new token at the same time share one request to the provider. Each call waits until its own context ends.
- **When the provider fails.** If the previous token still has more than five seconds left, it is returned. Otherwise the call returns an error such as `oidcdovela: token endpoint: 400 Bad Request invalid_client`. The endpoint is then not asked again for one second. In a route, this error leaves the message for another attempt, and the message is not moved to the dead letters. Failures are logged at `WARN` at most once a minute.
- **The answer.** The token must be a bearer token (`token_type`) of at most 8 KiB, and it must follow the syntax of an `Authorization` header. Its lifetime must be at least one second. Any other answer is an error.
- **The secret.** The secret is sent only to the token endpoint, and redirects are not followed. An endpoint read from discovery must use `https`, unless the issuer itself uses `http`. Errors and logs never contain the secret or a token. Of a refusal of the endpoint, an error shows only the HTTP status and the `error` code. The code is left out when it does not have the form of a code (letters, digits, `_`, `.` and `-`, at most 64 bytes) or when it repeats a part of the secret. `error_description` and the value of `token_type` are never shown. An endpoint that repeats what it received therefore cannot put the secret in your logs. The secret file is read once, at startup.

Client authentication with a private key JWT or with mutual TLS is not supported. The `resource` parameter of RFC 8707 is not supported either. For these cases, obtain the token in your own code and pass your function to `Route.Credentials`.

## Your own verifier

`oidcdovela` is one implementation of `dovela.TokenVerifier`:

```go
type TokenVerifier func(ctx context.Context, token string) (dovela.Principal, error)
```

You can register any other implementation with `dovela.WithBearer(v)`. Examples are a static key, an internal session service or a verifier with different settings for each issuer. To choose the response, return `dovela.ErrAuthUnavailable` or another `*fault.Error` that is not `unauthenticated`. Any other error becomes `401 invalid_token`, and its text is written to the access log. For this reason, the error text must not contain the token. Dovela sets `Scheme` to `bearer` and checks the scopes. The verifier only reports them.

Before the verifier runs, the token must be at most 8 KiB and follow the syntax of an RFC 9110 `token68`. An empty or malformed token is rejected without calling the verifier.

The verifier's context has a deadline. This deadline is the handler timeout (`HTTP_REQUEST_TIMEOUT`), which in other cases starts only after authentication. If the verifier fails after that deadline has passed, the request receives `503 auth_unavailable`, with `auth_error` "the token verifier did not answer in time". During a provider outage, every request fails in the same way. For this reason, these requests are not logged as errors. The access log records each one at `WARN`, and `ErrAuthUnavailable` is logged as `dovela: request refused` at Debug level only. Log the cause once in the verifier, as `oidcdovela` does.

## Session renewal with a cookie

Some browser applications keep a short-lived access token in memory and a long-lived refresh token in an HttpOnly cookie. Dovela never authenticates with cookies, but an endpoint can read one with the `cookie` tag and check it in the use case. Prefer a backend for frontend (BFF) when you can (see [SECURITY.md](SECURITY.md)). Every other endpoint of the API keeps using `Authorization: Bearer`.

The recipe assumes that the page and the API share one origin, for example behind one proxy, so that browsers send `Sec-Fetch-Site: same-origin`. The renewal endpoint is public (`//dovela:security none`), because the cookie is the credential:

```go
// RefreshInput is the input of Refresh.
type RefreshInput struct {
	// Session is the refresh token.
	Session string `cookie:"__Host-refresh" validate:"required,max=256"`
	// RequestedWith proves that the request comes from the application:
	// a page on another origin cannot send it.
	RequestedWith string `header:"X-Requested-With" validate:"required,oneof=app"`
	// FetchSite is set by browsers.
	FetchSite string `header:"Sec-Fetch-Site" validate:"oneof=same-origin"`
}

// Tokens is a new access token.
type Tokens struct {
	// AccessToken is the new access token.
	AccessToken string `json:"access_token"` //dovela:public
	// ExpiresIn is its lifetime, in seconds.
	ExpiresIn int `json:"expires_in"`
}

// Refresh exchanges the refresh cookie for a new access token and rotates the cookie.
//
//dovela:route POST /api/v1/auth/refresh
//dovela:security none
//dovela:header Set-Cookie The new refresh token.
//dovela:noidempotency a replay would not carry the new cookie
//dovela:nosimulate the rotation revokes tokens
func (h *AuthHandler) Refresh(ctx context.Context, in RefreshInput) (dovela.Response[Tokens], error) {
	s, err := h.sessions.Refresh(ctx, in.Session)
	if err != nil {
		return dovela.Response[Tokens]{}, err
	}
	c := &http.Cookie{
		Name: "__Host-refresh", Value: s.Refresh, Path: "/",
		MaxAge: int(s.RefreshTTL / time.Second), HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	}
	return dovela.Response[Tokens]{
		Header: http.Header{"Set-Cookie": {c.String()}},
		Body:   Tokens{AccessToken: s.Access, ExpiresIn: int(s.AccessTTL / time.Second)},
	}, nil
}
```

Notes:

- **The cookie tag** reads one cookie. A request that carries it twice with different values receives `400 invalid_input` (rule `duplicate`).
- **The `__Host-` prefix.** The browser accepts a `__Host-` cookie only with `Secure`, `Path=/` and no `Domain`. In current browsers, no other host, not even a sibling subdomain, can then set a cookie with that name. The cookie is sent with every request to the origin, and the other endpoints ignore it. A `__Secure-` cookie with a narrower path is a weaker choice: a sibling subdomain can still set it with `Domain` set to the parent domain. Duplicate rejection then protects the user only while the browser holds the real cookie.
- **`X-Requested-With`** is required. It forces a preflight on other origins, and Dovela refuses the preflight unless the origin is in `HTTP_CORS_ORIGINS`. Never list `*` there for such an API. This required header is what protects the endpoint from a page of another site. Without it, `dovela check` warns about a public `POST` endpoint that reads a cookie and takes no body (DOV705).
- **`Sec-Fetch-Site`** is optional, because clients that are not browsers do not send it. When it is sent, only `same-origin` passes. Browsers never let a page set it. An optional field is an extra check. Alone, `Sec-Fetch-Site` protects the endpoint only when it is required and limited to `same-origin` and `none`.
- **`Set-Cookie`** comes from `dovela.Response`, documented with `//dovela:header Set-Cookie`. Every response already has `Cache-Control: no-store`.
- **`//dovela:noidempotency`.** A replayed response never carries `Set-Cookie`. The client would keep a refresh token that the server has already rotated, and the next renewal would look like a reuse. Every endpoint that sets a cookie in a `POST` or `PATCH` response has this risk, so mark them all. When `http.idempotency` is set in `dovela.json`, `dovela check` warns about the ones that are not marked (DOV704).
- **`//dovela:nosimulate`.** A simulation would rotate and revoke real tokens if the store is not the simulated database.
- **Rate limit.** Renewal is anonymous, so give the endpoint its own limit by address, such as `//dovela:ratelimit 30/m` ([Rate limit](RESILIENCE.md#rate-limit)). Do the same on the sign-in endpoint, with a lower value such as `5/m`. A limit in the proxy, by address and by path, is still useful.
- **Storage.** Keep only a digest (SHA-256) of each refresh token. Rotate it on every use. When a token that was already rotated comes back, revoke the whole family. Allow a short grace window in which the previous token returns the same successor, so that two tabs that renew at the same moment do not end the session. A thief who holds the previous token within that window also obtains the successor, so keep the window to a few seconds.
- **Sign-out** clears the cookie with the same `Name`, `Path` and `Domain` and `MaxAge: -1`. The deletion must also carry the attributes that the name's prefix requires. Otherwise the browser ignores it, keeps the cookie and reports nothing. For `__Host-refresh`, that means `Secure: true`, `Path: "/"` and no `Domain`. Keep `HttpOnly` and `SameSite` as in the cookie that the renewal sets. Make its cookie input optional, so that a client without the cookie can still sign out.
- **Clearing a duplicate.** A failed binding stops the request before the handler, so an endpoint that declares the cookie cannot clear it. When a renewal fails with rule `duplicate`, the client calls an endpoint without cookie inputs that clears the cookie. A deletion removes a cookie only when its name, domain and path match. That endpoint therefore sends one deletion for each path prefix of the endpoints that read the cookie (`/`, `/api`, `/api/v1`, `/api/v1/auth`), once without `Domain` and once with `Domain` set to each parent domain up to the registrable domain. This set is finite, because a browser sends a cookie only when its path is a prefix of the request path. For a `__Secure-` name, every deletion in the set needs `Secure`, or the browser ignores it. With `__Host-refresh`, the set shrinks to the one deletion of the sign-out, because current browsers accept no cookie with that name that has another path or a `Domain`.
- **Other transports.** gRPC, messaging and `Server.Invoke` never carry cookies, so these endpoints work only over HTTP.

## Signing in to the docs

The docs UI (`/_dovela/`) is protected by `DOCS_ACCESS_KEY`. This is a single key shared by everyone who reads the docs. It must have at least 32 characters. To read it from a file instead, use `DOCS_ACCESS_KEY_FILE`. For a team, you can instead let readers sign in with their own accounts at your identity provider (single sign-on). Each reader is then a known person. The reader has a name in the top bar, a subject in the audit log and roles that decide what the reader may do.

`contrib/oidcdovela` implements this with OpenID Connect. It uses the authorization code flow with PKCE (S256), `state` and `nonce`. Register a client for the docs at the provider, with the redirect URL `https://<host>/_dovela/login/callback`. If you changed `DOCS_PREFIX`, use that prefix instead. Then set the following variables.

| Variable | Default | |
|---|---|---|
| `DOCS_OIDC_CLIENT_ID` | | The client for the docs. Setting it enables single sign-on. ID tokens must name this client in `aud`. |
| `DOCS_OIDC_CLIENT_SECRET` | | Used for a confidential client and sent with `client_secret_basic`. Leave it empty for a public client, which is protected by PKCE alone. To read it from a file instead, use `DOCS_OIDC_CLIENT_SECRET_FILE`. |
| `DOCS_OIDC_REDIRECT_URL` | | **Required.** The public URL of `<prefix>/login/callback`. In production, it must use `https`. |
| `DOCS_OIDC_ISSUER` | `OIDC_ISSUER` | The provider, when it is not the one that issues the API's tokens. In production, it must use `https`. |
| `DOCS_OIDC_SCOPES` | `openid,profile,email` | A comma-separated list without spaces or quotes. `openid` is always added. |
| `DOCS_OIDC_ROLES_CLAIM` | `roles` | The ID token claims that hold the reader's roles, read in the same way as `OIDC_SCOPES_CLAIM`. For example, `realm_access.roles` for Keycloak realm roles, `roles` for Entra ID app roles, or `groups`… |
| `DOCS_OIDC_REQUIRE_VERIFIED_EMAIL` | `false` | Rejects ID tokens that do not have `email_verified: true`. |
| `DOCS_READ_ROLES` | | **Required.** A comma-separated list of the roles that may read the docs at all. `*` lets every account of the provider read them. |
| `DOCS_SEND_ROLES` | | A comma-separated list of the roles that may send live requests from the console. |
| `DOCS_SIMULATE_ROLES` | | A comma-separated list of the roles that may run simulations. |
| `DOCS_SIMULATE_AS_ROLES` | | A comma-separated list of the roles that may choose the caller of a simulation. When unset, nobody may. |

The docs sign-in shares `OIDC_ALGORITHMS`, `OIDC_CLOCK_SKEW`, `OIDC_HTTP_TIMEOUT` and `OIDC_CA_FILE` with the verification of bearer tokens. It also shares `OIDC_JWKS_URL` when both use the same issuer. `DOCS_OIDC_CLIENT_SECRET`, `DOCS_OIDC_REDIRECT_URL` and `DOCS_OIDC_ISSUER` require `DOCS_OIDC_CLIENT_ID`. Single sign-on requires an issuer (`DOCS_OIDC_ISSUER` or `OIDC_ISSUER`). The provider's discovery document must give `https` authorization and token endpoints, unless the issuer itself uses `http`. If the document lists the PKCE methods that the provider supports, the list must include `S256`. The displayed name is the `name` claim of the ID token, or `preferred_username` if `name` is missing. The e-mail address is taken from `email`.

`oidcdovela.Setup` enables the docs sign-in from these variables, with or without bearer tokens. `OIDC_ISSUER` may be unset when `DOCS_OIDC_ISSUER` is set. `DOCS_ACCESS_KEY` becomes optional. If both are configured, the login page shows **Sign in with SSO** first and the key form below it. This way, operators can still sign in when the provider is down. If neither is configured, the service does not start. In code, `dovela.WithDocsSignIn` accepts any `dovela.DocsSignIn`, and `oidcdovela.NewDocsSignIn` builds one.

**Who may read.** While the docs are enabled and single sign-on is used, `DOCS_READ_ROLES` is required in every environment. Without it, the service does not start. The reason is that the docs client at the provider usually lets every account of the realm or tenant sign in, including the customers of the same issuer. Without this setting, each of those accounts could read the docs. Without the roles described below, they could also send requests and run simulations, and a simulation skips the API key. A reader who has none of the listed roles does not get a session. The login page says that the account may not read the docs (`403`). The attempt is recorded as `signin_failed` with `reason` `no_read_role` and the reader's subject, and it counts toward the sign-in limit. Set `DOCS_READ_ROLES=*` only when every account that the provider signs in for the docs client may read the docs, for example with a provider dedicated to staff. Sessions opened with the access key are not affected.

The provider must include the roles in the **ID token**. In Keycloak, turn on *Add to ID token* in the realm roles mapper of the client scope. Entra ID adds app roles to ID tokens automatically.

**Roles.** When `DOCS_SEND_ROLES` or `DOCS_SIMULATE_ROLES` is set, only readers who hold one of the listed roles may send or simulate. Other readers can read the docs. They see the buttons disabled, together with the roles they need. The server answers their requests with `403 {"code": "forbidden"}`, regardless of what the page shows. A session opened with the access key does not identify a person, so it holds no role. When roles are set, such a session can read the docs but cannot send or simulate. When no roles are set, every signed-in reader may do everything. If roles are set without single sign-on, the service logs a warning at startup, because only single sign-on readers hold roles. `DOCS_DEAD_LETTER_ROLES` works in the same way for the dead-letters page ([Transports](TRANSPORTS.md#the-dead-letters-page)). That page shows the payloads of messages and can delete them. If the page is enabled without this setting, in production or with single sign-on, the service logs a warning at startup. `DOCS_TASK_ROLES` works in the same way for the page of [scheduled tasks](SCHEDULING.md#the-page-of-the-docs), which runs and pauses tasks. The same warning applies.

**Simulating as a caller.** `DOCS_SIMULATE_AS_ROLES` works differently from the other role settings. When it is unset, no reader may choose the caller of a simulation. When it is set, only single sign-on readers who hold one of its roles and may simulate see the **Simulate as** fields in the console. `*` allows every single sign-on reader who may simulate. A session opened with the access key is always refused. The rules and the limits are in [Simulations](SECURITY.md#simulations).

**Sessions.** Over HTTPS, the session cookie is `__Host-dovela_docs`. This applies to direct HTTPS connections and to connections through a proxy listed in `HTTP_TRUSTED_PROXIES` that sends `X-Forwarded-Proto: https`. The cookie is `Secure` and `HttpOnly`, has `Path=/` and has no `Domain`. As a result, another subdomain can neither read the cookie nor set it. Over plain HTTP, the cookie keeps the name `dovela_docs` and is limited to the docs prefix. It is `Secure` unless `DOCS_INSECURE_COOKIE=true` is set. That setting is for local development only and is rejected in production. With single sign-on, the cookie is `SameSite=Lax`. In all other cases it is `Strict`. Lax is needed because the provider sends the browser back with a cross-site navigation, and a `Strict` cookie would be lost during that navigation. Lax cookies are sent only on top-level `GET` requests from other sites, and those requests change nothing. Every `POST` request (send, simulate, sign out) still requires the session's CSRF token and a same-origin request. A session ends after one hour of inactivity. It also ends eight hours after a single sign-on, or twelve hours after a sign-in with the key. Roles are read again at the next sign-in. Signing out of the docs does not sign the reader out of the provider. Without a docs store, each process keeps at most 1,000 sessions. When that limit is reached, the least recently used session ends.

**Replicas.** By default, sessions, the count of failed sign-ins and the sign-ins in progress are kept in the memory of each process. With several replicas, route each reader to the same replica (sticky sessions). With `contrib/redisdovela` and `REDIS_DOCS_STATE=true`, or with any `dovela.DocsStore` passed to `dovela.WithDocsStore`, this state is kept in Redis instead. Any replica can then serve any reader. A session opened on one replica works on the others. Signing out on one replica ends the session on all of them. Failed sign-ins are counted together. In this mode, the docs fail closed. While the store is failing, nobody can sign in, and pages that require a session answer `503`. A custom `dovela.DocsSignIn` receives the store if it has a method `UseDocsStore(dovela.DocsStore)`. See [Resilience](RESILIENCE.md#docs-state-shared-by-replicas) for the keys and the Redis account that this mode needs.

**The sign-in itself.** Without a docs store, starting a sign-in stores nothing on the server. The `state`, the `nonce`, the PKCE verifier and the page to return to are kept in a cookie. The cookie is `__Host-dovela_docs_oidc` when `DOCS_OIDC_REDIRECT_URL` uses `https`, and `dovela_docs_oidc` otherwise. It is `HttpOnly` and `SameSite=Lax`, and it lasts ten minutes. It is sealed with AES-GCM under a key held in memory. The callback must return to the instance that started the sign-in, as docs sessions also must in this mode. With a docs store, the sign-in is kept in the store for ten minutes under a digest of its `state`. The same cookie then carries only the `state`, which binds the sign-in to the browser. The callback may reach any replica. It must carry the `state` from the cookie, which is compared in constant time. The callback takes the sign-in from the store, reading and deleting it in one step. In both cases, the callback accepts each `state` only once. It exchanges the code at the token endpoint without following redirects. It then verifies the ID token with the provider's keys. The checks cover the asymmetric signature, the issuer, `aud` (and `azp` when there are several audiences), the expiry and the `nonce`. The page to return to must be a path under the docs prefix. Callbacks count toward the same limits as wrong access keys. Each callback is counted before the provider's answer is checked, and the count is removed when the sign-in succeeds. Concurrent callbacks therefore cannot get past the limit. The reason for a failed callback goes to the log and is never shown on the page. Each client (an IPv4 address or an IPv6 `/56`) may start at most 20 sign-ins per 15 minutes, because each sign-in may keep state in the docs store until it expires. The next sign-in receives `429`.

**Limits.** Each client (an IPv4 address or an IPv6 `/56`) may make 10 sign-in attempts per 15 minutes, counting both keys and callbacks. When all clients together have made 1,000 attempts in 15 minutes, the sign-in is considered under pressure. Nobody is locked out, but each client may make only one attempt per 15 minutes until the pressure ends. In this way, an operator with the right key still gets in on the first try, while a botnet gets only one guess per address. A rejected attempt receives `429` with `Retry-After: 900` and is not counted.

**Audit.** Dovela records every sign-in, failed sign-in and sign-out, every send and simulation, every requeue or discard of dead letters, and every run, pause or resume of a scheduled task. When the audit log is enabled (`AUDIT_LOG`, `WithAuditSink`), each action is an `audit` record whose `action` is `docs.<kind>` ([OBSERVABILITY.md](OBSERVABILITY.md#audit-log)). Otherwise, the action is logged at `INFO` as `docs action`. The entry contains `kind` (`signin`, `signin_failed`, `signout`, `send`, `simulate`, `dead_letters_requeue`, `dead_letters_discard`, `task_run`, `task_pause`, `task_resume`), `method` (`key` or `sso`), `subject` and `operation` (the endpoint ID). It also contains `status`, which is the status of the sent or simulated response, or the docs' own answer, such as `403`, and `ip`. A failed sign-in adds `reason` (`invalid_key`, `sso_failed`, `no_read_role`). Dead-letter actions add `topic`, `ids` and `count`, and scheduled-task actions add `task`. A simulation that ran as a chosen caller adds `simulated_as`, the chosen subject. An attempt that the docs refused because the reader may not choose a caller adds `simulated_as` and the `reason` `no_simulate_as_role`. The scopes and the claims are not recorded. Rejected and failed attempts on dead letters and scheduled tasks are also recorded. No key, token or request body is logged.

## Security notes

- The size (8 KiB) and the syntax of tokens are checked before the verifier receives them.
- The audience is always checked: `aud`, or the claim that you set in `OIDC_AUDIENCE_CLAIM`. A token issued for another application of the same provider is rejected. This also applies to introspected tokens.
- With `OIDC_EXTRA_ISSUERS`, every listed issuer can grant every scope; list only providers that you trust as much as the first one. A token is verified only with the keys of the issuer that it names. An issuer that is not listed is never contacted.
- With introspection, a token is sent only to `OIDC_INTROSPECTION_URL`, never after a redirect. A token that has the form of a JWT is never sent. A revoked token may keep working for `OIDC_INTROSPECTION_CACHE`, and the capacity of the provider becomes part of the availability of the API. Invalid tokens cannot take the requests reserved for the tokens in use, but they can use up the requests that the provider allows the service (see [Opaque tokens: introspection](#opaque-tokens-introspection)).
- The client secret of the token source is sent only to the token endpoint, never after a redirect. Its errors and logs never contain the secret or a token. Of the endpoint's answer they show only the status and an error code that repeats no part of the secret.
- HMAC algorithms are rejected, so a public key cannot be used as a shared secret ("algorithm confusion"). Keys published as private keys are used only as public keys.
- Responses from the provider are limited to 1 MiB, and introspection answers to 64 KiB.
- Browsers on other origins may send `Authorization` when an endpoint accepts bearer tokens and `HTTP_CORS_ORIGINS` allows the origin.
- Dovela never authenticates with cookies. An endpoint that reads one is public as far as Dovela knows (see [Session renewal with a cookie](#session-renewal-with-a-cookie)).
- A client certificate (`HTTP_TLS_CLIENT_CA_FILE`, see [Client certificates](CONFIGURATION.md#client-certificates)) is not a scheme and not a `Principal`. An endpoint that trusts it checks it in its handler, as shown below.

**Client certificates in a handler.** `PrincipalFrom` never returns a client certificate, `//dovela:security` cannot require one, and the limit for each caller does not use it. The server verifies that the certificate chains to your authorities. Which holder may do what is your own check:

```go
var errClientNotAllowed = fault.Forbidden("client_not_allowed", "This client may not read reports.")

// GetReport answers only the client whose certificate names the billing service.
func (h *ReportHandler) GetReport(ctx context.Context, in GetReportInput) (Report, error) {
	cert := dovela.ClientCertificate(ctx)
	if cert == nil || cert.Subject.CommonName != "billing" {
		return Report{}, errClientNotAllowed
	}
	return h.reports.Get(ctx, in.ID)
}
```

`ClientCertificate` returns nil for a client without a certificate (`HTTP_TLS_CLIENT_AUTH=optional`), and for calls that did not arrive on such a connection: `Server.Invoke`, gRPC, messages, simulations and requests sent from the docs. A browser attaches the certificate by itself, as it does with a cookie, so an endpoint that trusts it needs the same defenses (see [Security](SECURITY.md#api)).
