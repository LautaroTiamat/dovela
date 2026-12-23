# Compatibilidad

[English](../COMPATIBILITY.md) · **Español**

**Actualizar Dovela dentro de una versión mayor nunca rompe una aplicación que funciona.** Esta es la regla más importante del proyecto. Se aplica a cada parte del framework que usa tu aplicación.

La promesa se aplica dentro de una versión mayor. Una versión v1 nunca rompe una aplicación escrita para v1. La promesa tiene algunos límites, que se describen más abajo ([lo que la promesa no cubre](#lo-que-la-promesa-no-cubre) y [correcciones de seguridad](#correcciones-de-seguridad)). Fuera de esos límites, cualquier cambio que rompa la compatibilidad es un bug. Infórmalo y se corregirá en una versión de parche.

## Qué está cubierto

| Superficie | Promesa | Cómo se garantiza |
|---|---|---|
| API de Go de `dovela` y sus paquetes públicos (`env`, `etag`, `fault`, `live`, `page`, `rt`, `schedule`, `trace`), de `messaging` y de cada módulo `contrib` con sus paquetes (`sqldovela/outbox`, `gormdovela/outbox`, `redisdovela/streams`…) | Las declaraciones exportadas solo se agregan. Nunca se eliminan ni se renombran, y su firma y su significado nunca cambian. Las interfaces que implementan las aplicaciones nunca reciben un método nuevo. | Cada módulo registra cada declaración exportada de sus paquetes en un archivo `api/v1.txt` (`api/v1.txt` en la raíz, `messaging/api/v1.txt` y `contrib/<name>/api/v1.txt`). Cada declaración ocupa una línea. La línea incluye los tipos de los parámetros, sin sus nombres, y el valor de las constantes enteras. Los valores de `Generation` y `SchemaVersion` no se registran, porque las versiones los suben a propósito. La prueba `TestAPICompatibility` del módulo falla en tres casos. El primer caso es una línea registrada que desaparece o cambia. El segundo caso es una interfaz registrada que recibe un método nuevo, un tipo incrustado nuevo o un método no exportado que impediría las implementaciones externas. Este caso no se aplica cuando la interfaz ya tenía un método no exportado, porque otros paquetes no pueden implementar una interfaz así. El tercer caso es una declaración nueva que todavía no está registrada. |
| Código generado | El código generado por una versión v1 anterior sigue compilando y se comporta igual con un runtime más nuevo. El código generado por una versión más nueva que el runtime de `go.mod` no compila. La compilación se detiene en una línea que te indica que actualices Dovela, de modo que el código no falla más tarde por un helper que falta. | El código generado usa solo la API pública indicada arriba, sobre todo el paquete `rt`. Nada de lo que llama puede eliminarse. Cada paquete generado declara la generación de su código en dos constantes. El compilador compara esas constantes con `rt.Generation` y `rt.MinGeneration` (consulta [generaciones](#generaciones-del-código-generado)). `TestGeneratedAPIRecorded` registra qué generación usó primero cada nombre. |
| Versiones de los módulos | Todos los módulos del repositorio (el módulo raíz, `messaging` y cada módulo `contrib`) se publican con la misma versión. Cada módulo requiere los demás módulos del repositorio en esa versión. La selección de versión mínima de Go puede combinar un módulo con una versión v1 más nueva de otro módulo. Las promesas de esta página hacen que esa combinación sea segura. | `TestModulesReleaseTogether` comprueba los requisitos y la directiva `go` de cada módulo. |
| Manifiesto | Los campos solo se agregan, y siempre con `omitempty`. El runtime decodifica todas las versiones de esquema que haya producido alguna vez. | `model.Decode` elige el decodificador según el campo `schema`. Un número de esquema nuevo tendría un decodificador nuevo junto a los existentes. Nunca los reemplazaría. |
| `dovela.json` | Los campos solo se agregan. Los archivos con `version: 1` siguen siendo válidos de forma permanente. | `config.Parse` y la comprobación de versión. |
| Códigos de error | Los códigos de error que devuelve el propio framework mantienen su significado y su estado. Estos códigos son `invalid_input`, `invalid_json`, `body_required`, `body_too_large`, `body_timeout`, `unsupported_media_type`, `unsupported_content_encoding`, `invalid_api_key`, `invalid_token`, `insufficient_scope`, `auth_unavailable`, `rate_limited`, `too_many_streams`, `overloaded`, `dependency_unavailable`, `database_unavailable`, `transaction_conflict`, `route_not_found`, `method_not_allowed`, `misdirected_request`, `cors_origin_not_allowed`, `upgrade_required`, `invalid_idempotency_key`, `idempotency_in_progress`, `idempotency_key_reused`, `simulation_mismatch`, `invalid_cursor`, `timeout` e `internal_error`. El código `client_closed_request` también está cubierto, en los logs y las métricas. | Los errores guardados en variables públicas (`rt.ErrInvalidInput`, `dovela.ErrOverloaded`, `gormdovela.ErrUnavailable`…) están registrados en las instantáneas de la API. Las pruebas comprueban los demás códigos. |
| Documentos de problema | Los miembros `type`, `title`, `status`, `detail`, `instance`, `code`, `request_id`, `errors` y `extensions` conservan su nombre y su significado. Los miembros solo se agregan, y solo como miembros opcionales. Los clientes ignoran los miembros que no reconocen. | Las pruebas del runtime fijan los bytes de los documentos de problema. |
| ID de reglas | Los ID `DOVxxx` nunca se reutilizan. | `TestEveryRuleIsTested` y `TestRulesAreDocumented`. |
| CLI | Los comandos y las flags solo se agregan. | Pruebas del comando `dovela`. |
| Contrato gRPC (`contrib/grpcdovela`) | Los nombres de paquete, servicio, método y campo de las operaciones existentes no cambian. Los números de campo tampoco cambian. Cada número de campo se obtiene de un hash del nombre del campo, y no de la posición del campo. Si dos nombres de campo del mismo mensaje tienen el mismo hash, el servidor se detiene al iniciar. Por eso, un campo nuevo nunca toma el número de un campo existente. La correspondencia con gRPC tampoco cambia. Esto incluye los nombres de método (`books.get` se convierte en `BooksGet`), el tipo en que se convierte cada esquema JSON, el código gRPC de cada estado HTTP y los metadatos que entran y salen. Las claves de los metadatos de `ErrorInfo` solo se agregan, y las [extensiones](CONVENTIONS.md#extensiones-de-error) de un problema usan el prefijo `ext_`. Un cliente generado a partir de un archivo `.proto` anterior sigue funcionando. | `TestFieldNumbersAreFrozen` fija los números de campo. Otra prueba comprueba que los números no cambian cuando se reordenan los campos, y que una colisión de hash se informa como error. `TestCodes` fija los códigos gRPC. |
| Formato en el broker y almacenamiento de la mensajería | Los siguientes elementos no cambian: los campos del mensaje en el broker, el formato de la firma (`Dovela-Signature: v1;…`), los campos de los mensajes muertos, los nombres y argumentos del exchange y las colas de RabbitMQ, los nombres, encabezados y ajustes de los topics de Kafka, las tablas del outbox y del inbox (`dovela_outbox`, `dovela_inbox`) y la tabla de la cola (`dovela_queue`). Una tabla cambia solo mediante `Migrate`. Para las tablas del outbox y del inbox, `Upgrade` también devuelve esos mismos cambios como sentencias SQL para las herramientas de migración. Estas funciones actualizan las tablas de una versión de esquema anterior. La clave del inbox (`group:operation`) no cambia, así que un mensaje procesado antes de una actualización no se procesa de nuevo. | Pruebas de `messaging`, `redisdovela/streams`, `rabbitdovela`, `kafkadovela`, `sqldovela/queue` y `sqldovela/outbox`. Todas las tablas siguen en la versión de esquema 1. Las pruebas de `sqldovela/outbox` comprueban que `Upgrade` no tiene nada que cambiar en las tablas actuales. |
| Tareas programadas | Las tablas `dovela_tasks` y `dovela_task_runs` no cambian, salvo mediante `Migrate`. Los momentos en que se ejecuta una expresión cron o un intervalo tampoco cambian. Durante un despliegue, las réplicas de dos versiones comparten las tareas. | Pruebas de `schedule` y `sqldovela/tasks`. |
| WebSockets | El formato de los [mensajes](REALTIME.md#mensajes) (`dovela.v1`) no cambia. El significado de los códigos de cierre y los subprotocolos que llevan credenciales tampoco cambian. Pueden aparecer campos nuevos, como las `extensions` de un problema, y eventos `dovela.` nuevos. Los clientes ignoran todo lo que no reconocen. | Pruebas del runtime y de `wsdovela`. |
| Streams de eventos | El formato en la conexión no cambia. Está formado por líneas `id`, `event` y `data`, con los datos como JSON en una sola línea. Los nombres de evento `dovela.reset` y `dovela.problem` tampoco cambian, y el prefijo `dovela.` queda reservado para nombres nuevos. Los datos de `dovela.problem` son un documento de problema, que puede ganar miembros, como `extensions`. El significado de un ID de evento no forma parte de la promesa. Los clientes solo devuelven ese ID. Los campos del stream de `redisdovela/broadcast` no cambian, así que las réplicas de dos versiones comparten eventos durante un despliegue. | Pruebas del runtime, de `live` y de `redisdovela/broadcast`. |
| ID de endpoints | El ID por defecto de un handler existente no cambia. | Los ID por defecto se calculan con una regla fija, cubierta por pruebas. |
| Funciones de opción | Los valores `dovela.Option` se pueden combinar, y cada opción nueva es una función nueva. Un valor por defecto cambia solo para ser más seguro, y solo cuando el comportamiento anterior era una vulnerabilidad. El changelog registra cada uno de esos cambios. | Las opciones son funciones, así que agregar una opción nueva no rompe el código existente. |

## Qué puede cambiar en una versión menor

- **Reglas nuevas.** Una regla nueva que haría fallar código existente y antes válido se publica primero como **advertencia**. Solo se convierte en error en la siguiente versión mayor.
- **La salida de la documentación.** Esto incluye la interfaz de documentación, la disposición de los diagramas y la redacción de las descripciones de OpenAPI. El documento OpenAPI generado conserva sus ID de operación, rutas, parámetros y esquemas. Los esquemas propios de Dovela, como `DovelaProblem`, pueden ganar propiedades opcionales.
- **La versión mínima de Go.** Dovela admite las dos versiones más recientes de Go, de acuerdo con la política de soporte del propio Go. Cuando Go deja de dar soporte a una versión, una versión menor puede exigir la siguiente versión de Go. El changelog indica este cambio.
- **Correcciones de bugs** que hacen que el framework rechace algo que nunca debió aceptar, en los casos en que aceptarlo era inseguro. Un ejemplo es una consulta que se salta la unidad de trabajo. Estas correcciones son poco frecuentes, y el changelog siempre las señala.

## Lo que la promesa no cubre

- **Versiones preliminares.** Lo que agrega una versión preliminar (`v1.3.0-rc.1`, `-beta.1`) todavía puede cambiar antes de la versión final. Queda fijo cuando se etiqueta la versión final. Todo lo que ya formaba parte de una versión final anterior sigue cubierto también en la versión preliminar.
- **Partes experimentales.** Un módulo etiquetado `v0.x` puede cambiar en cualquier versión. Lo mismo se aplica a un paquete cuya documentación contiene un párrafo que empieza con `Experimental:`. El changelog registra cada uno de esos cambios. Esta documentación y la documentación de cada paquete señalan las partes experimentales como tales. Las partes experimentales pasan a estar cubiertas cuando llegan a v1. Actualmente no hay ninguna parte experimental.
- **Todo lo anterior a v1.0.0.** v1.0.0 es la primera versión publicada, y la promesa empieza con ella.
- **Todo lo que no está exportado o no está documentado.** Esto incluye los paquetes `internal/`, los nombres no exportados y el comportamiento que la documentación deja abierto, como la redacción de los logs, el orden de iteración de los mapas y los tiempos.

## Correcciones de seguridad

A veces una vulnerabilidad solo se puede cerrar con un cambio que una aplicación podría notar. En ese caso, la corrección de seguridad tiene prioridad. El cambio es el más pequeño que cierra la vulnerabilidad, y se publica en una versión de parche. El changelog y el aviso de seguridad explican qué cambió y cómo adaptarse. Cuando es posible, la corrección hace que el comportamiento seguro sea el predeterminado y mantiene una opción explícita para el comportamiento anterior. Consulta [SECURITY.md](SECURITY.md).

Si la corrección exige un cambio en el código generado, sube `rt.MinGeneration`. Entonces el código generado antes de la corrección deja de compilar. La compilación se detiene en una línea que te indica que ejecutes `go tool dovela generate`, de modo que el código anterior no se ejecuta de forma insegura.

## Generaciones del código generado

Cuando ejecutas `go tool dovela generate`, el código generado y el runtime vienen de la misma versión. Más adelante, pueden dejar de coincidir. Por ejemplo, una dependencia puede subir la versión de Dovela en `go.mod`, o el código puede generarse con otra versión del comando. El archivo `zz_dovela_app.go` guarda la generación de su código, `g`, en dos constantes. En este ejemplo, `g` es 1:

```go
const (
	_ = rt.EnforceGeneration(1 - rt.MinGeneration) // demasiado antiguo para este runtime: regenéralo
	_ = rt.EnforceGeneration(rt.Generation - 1)    // más nuevo que este runtime: actualiza Dovela
)
```

`rt.EnforceGeneration` no tiene signo, así que un valor negativo no compila. Cuando `g` queda fuera del rango `[rt.MinGeneration, rt.Generation]`, la compilación se detiene en una de estas líneas. El comentario de esa línea te indica qué hacer.

- `rt.Generation` aumenta cuando el generador empieza a usar API del runtime que una versión anterior no tiene.
- `rt.MinGeneration` aumenta solo por una [corrección de seguridad](#correcciones-de-seguridad) dentro de una versión mayor. Ninguno de los dos valores disminuye nunca.

En v1.0.0, ambos valores son 1.

## Obsolescencia, no eliminación

Nada de lo que cubre la promesa se elimina dentro de una versión mayor. Cuando algo se reemplaza, ocurre lo siguiente:

- Se agrega la forma nueva. La declaración antigua recibe un comentario `// Deprecated: use X.` que nombra su reemplazo.
- La forma antigua sigue funcionando, con el mismo comportamiento, durante el resto de la versión mayor.
- El changelog registra la obsolescencia, y `staticcheck` (SA1019) la informa a los usuarios.

Las declaraciones obsoletas se eliminan solo en la siguiente versión mayor.

## Una nueva versión mayor

Una nueva versión mayor es el último recurso. Solo se usa para un cambio que no puede hacerse de ninguna otra manera. Como exige Go, se publica con una ruta de módulo nueva (`github.com/LautaroTiamat/dovela/v2`). Por eso, las aplicaciones escritas para v1 siguen compilando con v1 y pueden pasar a la nueva versión cuando lo decidan. Cada nueva versión mayor incluye una guía de migración.

Después de que se publica la siguiente versión mayor, la versión mayor anterior sigue recibiendo correcciones de seguridad durante **12 meses** desde esa fecha de publicación. Por ejemplo, v1 recibe correcciones durante 12 meses después de v2.0.0, y v2 las recibe durante 12 meses después de v3.0.0. Las correcciones se publican como versiones de parche de su versión menor más reciente. La fecha de fin de soporte se anuncia junto con la nueva versión mayor y figura en [SECURITY.md](../../.github/SECURITY.md#versiones-con-soporte).

## Para quienes contribuyen

- **Nunca agregues un método a una interfaz que implementan las aplicaciones.** Algunos ejemplos de estas interfaces son `IdempotencyStore`, `DocsStore`, `DocsSignIn`, `Transport`, `Simulator`, `Checker`, `APIKeyRevocations`, `DeadLetterAdmin`, `TaskAdmin`, `env.Validator`, `live.Broadcaster`, `schedule.Store` y `schedule.TxStore`. Un método nuevo haría que dejara de compilar toda implementación fuera del repositorio. `TestAPICompatibility` falla cuando una interfaz registrada crece. En su lugar, agrega la nueva capacidad como una interfaz separada y compruébala con una aserción de tipo. `io.Copy` usa este enfoque con `io.WriterTo`. Las implementaciones que no tienen la interfaz nueva conservan el comportamiento anterior. Una interfaz pensada solo para los tipos propios de Dovela recibe un método no exportado, y entonces puede crecer. `messaging.AnyFeed` es un ejemplo. El paquete `messaging` muestra el patrón. `Store`, `Inbox`, `Publisher` y `Subscriber` nunca crecen. `Failer`, `BacklogReader`, `InboxPurger`, `DeadLetterQueue` y `HookedBroker` son las interfaces opcionales que las acompañan.
- Después de una adición intencional a la API pública, ejecuta `go test -run TestAPICompatibility -update` en el módulo que cambiaste (el módulo raíz, `messaging` o `contrib/<name>`). Incluye su archivo `api/v1.txt` en el mismo commit que el cambio. `-update` no escribe nada mientras falte una línea registrada o una interfaz haya crecido.
- Nunca edites ni borres líneas existentes de `api/v1.txt`. Si la prueba informa una línea eliminada, el cambio rompe la compatibilidad y debes buscar otro enfoque. Por ejemplo, agrega una función nueva y marca la antigua como obsoleta en su comentario de documentación (`// Deprecated: use X.`).
- Cuando el generador empieza a emitir API del runtime que la última versión publicada no tiene, sube `rt.Generation` en `rt/generation.go`. Después ejecuta `go test ./internal/codegen -run TestGeneratedAPIRecorded -record` e incluye `internal/codegen/testdata/generated_api.txt` en el commit. La prueba falla mientras el archivo y el generador no coincidan. Cada nombre exportado de `rt` cuenta como usado por el código generado. Por eso, debes revisar este punto con cada helper nuevo de `rt`.
- Los campos nuevos del manifiesto necesitan `omitempty` y deben ser opcionales para el runtime.
- Los campos nuevos de `dovela.json` deben ser opcionales, con valores por defecto que conserven el comportamiento anterior.
- Las pruebas de cada versión publicada de `contrib` llaman a `internal/apicheck`, y esas pruebas pueden ejecutarse contra un módulo raíz más nuevo. Mantén sin cambios sus funciones (`Snapshot`, `Check`, `Compare`) y el formato de sus líneas. Las pruebas de `internal/apicheck` fijan ambos.
