# Documentation

**English** · [Español](es/README.md)

Read the [README](../README.md) first. It describes what Dovela is, lists its requirements and includes a quick start. The documents below explain each topic in detail. They are also published on the [website](https://lautarotiamat.github.io/dovela/) and in the [wiki](https://github.com/LautaroTiamat/dovela/wiki), both generated from this folder.

## Writing an application

- [Conventions](CONVENTIONS.md): the layers, handlers, use cases, ports and adapters that Dovela recognizes, the `//dovela:` directives, `dovela.json`, the generated code, and a recipe for many similar endpoints.
- [Rules](RULES.md): every rule that `dovela check` enforces, with its ID, its purpose and how to fix a violation.
- [Validation](VALIDATION.md): the `validate` tag, nested types and error responses.
- [Authentication](AUTHENTICATION.md): API keys, scopes, OpenID Connect tokens, the documentation sign-in and the audit log.
- [Databases](DATABASES.md): GORM and `database/sql`, the unit of work, pagination, optimistic concurrency and simulations.

## Running a service

- [Running a service](CONFIGURATION.md): `dovela.Run`, `Settings` and all the environment variables.
- [Resilience](RESILIENCE.md): rate limits, load shedding, timeouts, circuit breakers, the memory guard and shutdown.
- [Idempotency keys](IDEMPOTENCY.md): safe retries of `POST` and `PATCH` requests.
- [Observability](OBSERVABILITY.md): logs, the access and audit logs, health and readiness checks, and OpenTelemetry traces and metrics.
- [Security](SECURITY.md): the controls that the framework applies and the checklist for operators.
- [Threat model](THREAT_MODEL.md): what the framework protects, against whom, and where its protection ends.

## Beyond HTTP

- [Transports: gRPC and messaging](TRANSPORTS.md): the same operations over gRPC and from Kafka, RabbitMQ or Valkey/Redis Streams, the transactional outbox and dead letters.
- [Real time](REALTIME.md): server-sent events and WebSockets.
- [Background jobs](JOBS.md): a job queue in the application's own database.
- [Scheduled tasks](SCHEDULING.md): tasks that run at set times, once across all replicas.

## The project

- [How Dovela works](ARCHITECTURE.md): the build-time and run-time parts of the framework and the packages of this repository.
- [Compatibility](COMPATIBILITY.md): what does not change within a major version.
- [Releasing](RELEASING.md): versions, tags, the release workflow and the repository settings.
- [Contributing](../.github/CONTRIBUTING.md): how to work on the framework.
- [Changelog](../CHANGELOG.md)
- [Security policy](../.github/SECURITY.md): how to report a vulnerability and which versions are supported.
