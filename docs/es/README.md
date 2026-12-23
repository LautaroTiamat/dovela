# Documentación

[English](../README.md) · **Español**

Lee primero el [README](../../README.es.md). Describe qué es Dovela, enumera sus requisitos e incluye un inicio rápido. Los documentos siguientes explican cada tema en detalle. También se publican en el [sitio web](https://lautarotiamat.github.io/dovela/es/) y en la [wiki](https://github.com/LautaroTiamat/dovela/wiki), ambos generados a partir de esta carpeta.

## Escribir una aplicación

- [Convenciones](CONVENTIONS.md): las capas, handlers, casos de uso, puertos y adaptadores que Dovela reconoce, las directivas `//dovela:`, `dovela.json`, el código generado y una receta para muchos endpoints parecidos.
- [Reglas](RULES.md): cada regla que aplica `dovela check`, con su ID, su propósito y la forma de corregir una infracción.
- [Validación](VALIDATION.md): la etiqueta `validate`, los tipos anidados y las respuestas de error.
- [Autenticación](AUTHENTICATION.md): claves de API, alcances (scopes), tokens de OpenID Connect, el inicio de sesión de la documentación y el log de auditoría.
- [Bases de datos](DATABASES.md): GORM y `database/sql`, la unidad de trabajo, la paginación, la concurrencia optimista y las simulaciones.

## Ejecutar un servicio

- [Ejecutar un servicio](CONFIGURATION.md): `dovela.Run`, `Settings` y todas las variables de entorno.
- [Resiliencia](RESILIENCE.md): límites de solicitudes, descarte de carga, tiempos máximos, circuit breakers, la protección de memoria y el apagado.
- [Claves de idempotencia](IDEMPOTENCY.md): reintentos seguros de solicitudes `POST` y `PATCH`.
- [Observabilidad](OBSERVABILITY.md): los logs, los logs de acceso y de auditoría, las comprobaciones de salud y disponibilidad, y las trazas y métricas de OpenTelemetry.
- [Seguridad](SECURITY.md): los controles que aplica el framework y la lista de verificación para operadores.
- [Modelo de amenazas](THREAT_MODEL.md): qué protege el framework, frente a quién y dónde termina su protección.

## Más allá de HTTP

- [Transportes: gRPC y mensajería](TRANSPORTS.md): las mismas operaciones por gRPC y desde Kafka, RabbitMQ o Valkey/Redis Streams, el outbox transaccional y los mensajes muertos.
- [Tiempo real](REALTIME.md): server-sent events y WebSockets.
- [Trabajos en segundo plano](JOBS.md): una cola de trabajos en la propia base de datos de la aplicación.
- [Tareas programadas](SCHEDULING.md): tareas que se ejecutan en momentos fijos, una sola vez entre todas las réplicas.

## El proyecto

- [Cómo funciona Dovela](ARCHITECTURE.md): las partes del framework que actúan al compilar y al ejecutar, y los paquetes de este repositorio.
- [Compatibilidad](COMPATIBILITY.md): lo que no cambia dentro de una versión mayor.
- [Publicación de versiones](RELEASING.md): versiones, tags, el workflow de publicación y la configuración del repositorio.
- [Cómo contribuir](CONTRIBUTING.md): cómo trabajar en el framework.
- [Changelog](../../CHANGELOG.md) (en inglés)
- [Política de seguridad](../../.github/SECURITY.md#español): cómo informar una vulnerabilidad y qué versiones tienen soporte.
