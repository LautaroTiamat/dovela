# Security policy

**English** · [Español](#español)

## Reporting a vulnerability

Please do not open a public issue. Use GitHub's **private vulnerability reporting** on this repository: [Security → Report a vulnerability](https://github.com/LautaroTiamat/dovela/security/advisories/new). Include a description, the affected version and, if possible, a reproduction. You will get an answer within a few days. Fixes are released as patch versions and announced in the changelog.

## Supported versions

Security fixes are released for the newest minor version of each supported major version, as a patch version of every module. The current major version is always supported. When a new major version is released, the previous one stays supported for **12 months** from that release date, and then its support ends ([new major versions](../docs/COMPATIBILITY.md#a-new-major-version)).

| Major version | Supported until |
|---|---|
| v1 | Current version. Its end date will be set 12 months after v2.0.0, if there is one. |

Upgrading within a major version never breaks a working application (see [docs/COMPATIBILITY.md](../docs/COMPATIBILITY.md)), so moving to the newest minor version is always possible. If closing a vulnerability needs a change that an application could notice, the fix wins, and the advisory says what changed and how to adapt ([security fixes](../docs/COMPATIBILITY.md#security-fixes)).

How Dovela protects an application, and what an operator must do, is in [docs/SECURITY.md](../docs/SECURITY.md).

## Español

### Cómo informar una vulnerabilidad

No abras un issue público. Usa el **informe privado de vulnerabilidades** de GitHub en este repositorio: [Security → Report a vulnerability](https://github.com/LautaroTiamat/dovela/security/advisories/new). Incluye una descripción, la versión afectada y, si es posible, una forma de reproducirla. Recibirás una respuesta en pocos días. Las correcciones se publican como versiones de parche y se anuncian en el changelog.

### Versiones con soporte

Las correcciones de seguridad se publican para la versión menor más reciente de cada versión mayor con soporte, como versión de parche de todos los módulos. La versión mayor actual siempre tiene soporte. Cuando se publica una nueva versión mayor, la anterior conserva el soporte durante **12 meses** desde esa fecha de publicación, y después su soporte termina ([nuevas versiones mayores](../docs/es/COMPATIBILITY.md#una-nueva-versión-mayor)).

| Versión mayor | Soporte hasta |
|---|---|
| v1 | Versión actual. Su fecha de fin se fijará 12 meses después de v2.0.0, si llega a existir. |

Actualizar dentro de una misma versión mayor nunca rompe una aplicación que funciona (consulta [docs/es/COMPATIBILITY.md](../docs/es/COMPATIBILITY.md)), así que siempre es posible pasar a la versión menor más reciente. Si cerrar una vulnerabilidad requiere un cambio que una aplicación podría notar, la corrección tiene prioridad, y el aviso de seguridad explica qué cambió y cómo adaptarse ([correcciones de seguridad](../docs/es/COMPATIBILITY.md#correcciones-de-seguridad)).

Cómo protege Dovela a una aplicación, y qué debe hacer un operador, se explica en [docs/es/SECURITY.md](../docs/es/SECURITY.md).
