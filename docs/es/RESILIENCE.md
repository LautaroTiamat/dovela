# Resiliencia

[English](../RESILIENCE.md) · **Español**

Un servicio debe seguir siendo útil cuando fallan los sistemas que lo rodean. Los casos típicos son demasiados clientes a la vez, un cliente que envía demasiadas solicitudes, una solicitud que no termina nunca y una dependencia caída. Dovela ofrece una herramienta para cada caso. Cada herramienta responde con un problema documentado. Cuando esperar puede ayudar, la respuesta también incluye un encabezado `Retry-After` que indica a los clientes cuándo volver a intentarlo.

| Problema | Herramienta | Respuesta |
|---|---|---|
| Una ráfaga mayor de la que el servicio puede atender | Descarte de carga (load shedding): `HTTP_MAX_IN_FLIGHT` | `503 overloaded` |
| Una ráfaga que necesitaría más memoria de la que tiene el contenedor | La guarda de memoria: `MEMORY_GUARD`, activada por defecto | `503 overloaded` |
| Un cliente que envía demasiadas solicitudes | Límites de solicitudes (rate limits) por IP y por llamador, compartidos entre réplicas con `contrib/redisdovela` | `429 rate_limited` |
| Una solicitud que tarda demasiado | Timeouts: `HTTP_REQUEST_TIMEOUT` y los timeouts de la conexión | `503 timeout` |
| Un endpoint que necesita más tiempo o un cuerpo más grande que los demás | Límites de un endpoint: `//dovela:timeout`, `//dovela:maxbody` | `503 timeout`, `413 body_too_large` |
| Un endpoint que admite menos solicitudes que los demás, como un inicio de sesión | Límites de un endpoint: `//dovela:ratelimit` | `429 rate_limited` |
| Una base de datos o un servicio que falla una y otra vez | Circuit breakers alrededor de los puertos de salida: `resilience.breakers` en `dovela.json` | `503 dependency_unavailable` |
| Una parada o un despliegue nuevo | Apagado ordenado: `HTTP_SHUTDOWN_TIMEOUT` | Las solicitudes en curso terminan |

- [Descarte de carga](#descarte-de-carga)
- [Memoria](#memoria)
- [Límites de solicitudes](#límites-de-solicitudes)
- [Límites de un endpoint](#límites-de-un-endpoint)
- [Timeouts](#timeouts)
- [Circuit breakers](#circuit-breakers)
- [Apagado ordenado](#apagado-ordenado)

## Descarte de carga

```sh
HTTP_MAX_IN_FLIGHT=200    # solicitudes atendidas a la vez; 0 (el valor por defecto) lo desactiva
HTTP_QUEUE_TIMEOUT=100ms  # cuánto espera un lugar una solicitud que supera el tope
```

Sin un tope, un servidor acepta todas las solicitudes durante una ráfaga. Luego se vuelve lento para todos los clientes hasta que las solicitudes vencen. Con un tope, el servidor sigue atendiendo a toda velocidad las solicitudes que ya aceptó. Una solicitud que supera el tope espera brevemente un lugar libre. Si no se libera ningún lugar, la solicitud recibe `503 overloaded` con `Retry-After: 1`. Los balanceadores de carga y los clientes reintentan entonces la solicitud en otro servidor o más tarde.

- Los health checks (`/healthz`, `/readyz`) y la documentación nunca se retienen. Esto evita que el orquestador reinicie un servicio que está ocupado pero sano.
- Una solicitud espera como máximo `HTTP_QUEUE_TIMEOUT`, que debe ser menor que `HTTP_REQUEST_TIMEOUT`. La solicitud deja de esperar si el cliente se desconecta. Un valor de `0s` rechaza de inmediato las solicitudes que superan el tope.
- Las solicitudes descartadas se registran como advertencias en el log de acceso. No se registran como errores.
- Un [stream de eventos](REALTIME.md) libera su lugar cuando empieza. `HTTP_MAX_STREAMS` y `HTTP_MAX_STREAMS_PER_CLIENT` limitan la cantidad de streams. Lo mismo se aplica a un [WebSocket](REALTIME.md#websockets). Cada mensaje de un WebSocket ocupa un lugar mientras se atiende.
- Una conexión HTTP/2 lleva hasta 100 solicitudes al mismo tiempo (`HTTP_H2_MAX_CONCURRENT_STREAMS`, como máximo 250), así que el tope de conexiones no limita las solicitudes en curso. `HTTP_MAX_IN_FLIGHT` sí lo hace. En producción, el servicio registra una advertencia al iniciar cuando esa cantidad supera 100 y `HTTP_MAX_IN_FLIGHT` es `0`.

Elige el tope con una prueba de carga. Usa el nivel de concurrencia en el que la latencia empieza a subir.

Define `"resilience": {"overload": true}` en `dovela.json` para listar `503 overloaded` en cada endpoint de la documentación y de OpenAPI. Este ajuste solo cambia la documentación. Cuando `HTTP_MAX_IN_FLIGHT` está definida y ningún endpoint lista `503 overloaded`, el servicio registra una advertencia al iniciar, porque los clientes pueden recibir entonces una respuesta que la documentación no describe.

## Memoria

Un contenedor tiene un límite de memoria. Cuando un proceso supera ese límite, el kernel lo termina. Se pierden todas las solicitudes en curso, y el servicio no está disponible hasta que se reinicia. Los cuerpos de solicitud grandes son los que consumen la memoria más rápido. Parte de esa memoria no pertenece a Go. El sistema operativo guarda búferes para cada conexión, y esos búferes pueden crecer hasta varios MiB cada uno. Cuentan para el límite del contenedor, pero no para `GOMEMLIMIT`. En una prueba sin la guarda, 200 clientes enviaron cuerpos de 1 MB a un servidor con 256 MiB. El servidor superó su límite en pocos segundos, con o sin `GOMEMLIMIT` y `HTTP_MAX_IN_FLIGHT`.

La guarda de memoria mantiene al servicio dentro de su límite. Está activada por defecto (`MEMORY_GUARD`). Lee el límite de memoria del contenedor desde cgroup v1 o v2. Con cgroup v2, usa el límite más bajo entre su cgroup y los cgroups padre. Cuando no hay límite, la guarda no hace nada. `MEMORY_LIMIT` define un límite en bytes, con un mínimo de 16 MiB. Úsalo en una máquina sin contenedores, o para reemplazar el límite del contenedor. La guarda reparte el límite así:

| Parte | Porción | Ajuste |
|---|---|---|
| El runtime de Go. Recolecta basura con más intensidad a medida que se acerca a su porción. | 75 % | `GOMEMLIMIT` |
| Conexiones abiertas | Una por cada 2 MiB, con un mínimo de 32. Una conexión cuenta por más cuando se aumenta el tamaño de los encabezados o la cantidad de solicitudes HTTP/2 (consulta más abajo). Los streams de eventos y los WebSockets pueden usar como máximo tres cuartos de ellas. | `HTTP_MAX_CONNECTIONS`, `HTTP_MAX_STREAMS` |
| Los búferes que el sistema operativo guarda para cada conexión | 64 KiB en cada sentido | `HTTP_SOCKET_BUFFER` (mínimo 4096) |
| Los compresores de respuestas, solo con `HTTP_COMPRESSION` | 1,25 MiB por cada procesador, como máximo 16 compresores y como máximo un dieciseisavo del límite. Esta memoria se descuenta de la que comparten las conexiones. | `HTTP_COMPRESSION` |
| Los cuerpos de solicitud que se están leyendo | Un octavo, con un mínimo de `HTTP_MAX_BODY_BYTES` | `HTTP_BODY_MEMORY` |

Los valores que definas se respetan. Esto incluye `GOMEMLIMIT` y un límite fijado con `debug.SetMemoryLimit`. La guarda solo completa los valores que no están definidos. La porción de tres cuartos para streams se aplica solo cuando la guarda elige el tope de conexiones y `HTTP_MAX_STREAMS` es `0` o mayor que esa porción. Por ejemplo, con 256 MiB la guarda asigna 192 MiB a Go, 128 conexiones (96 para streams), búferes de 64 KiB y 32 MiB para cuerpos. Al arrancar, el servidor registra los valores que eligió (`memory guard on`, con `limit`, `from`, `go_limit`, `max_connections`, `max_streams`, `body_memory` y `socket_buffer`).

Después del arranque, la guarda vigila la memoria. Cada 100 ms lee la memoria en uso tal como la cuenta el contenedor. Esto incluye el proceso y sus conexiones, pero no la caché de archivos que el sistema puede liberar. Con `MEMORY_LIMIT` y ningún cgroup que leer, la guarda cuenta en su lugar la memoria que ocupa el runtime de Go. Esa medición no incluye los búferes de las conexiones. Cuando el uso de memoria supera el 90 % del límite, la guarda hace lo siguiente:

- Las solicitudes nuevas de la API reciben `503 overloaded` con `Retry-After: 1` y `Connection: close`, antes de que se lea alguna parte de ellas. Los health checks y la documentación se siguen respondiendo, para que el orquestador no reinicie un servicio que está ocupado pero sano.
- Los cuerpos que se están leyendo se detienen de la misma forma.
- La basura se recolecta de inmediato, y la memoria libre se devuelve al sistema. Esto se repite cada 2 segundos mientras dura la situación.

Cuando el uso de memoria baja del 85 %, el servicio vuelve a aceptar solicitudes. Ambos eventos se registran (`memory nearly exhausted` y `memory back under its limit`). El segundo mensaje también indica la cantidad de solicitudes rechazadas mientras tanto.

**Cuerpos.** Una solicitud ocupa espacio en `HTTP_BODY_MEMORY` a medida que llegan los bytes de su cuerpo, no según el tamaño que anuncia el cliente. Un cliente que anuncia un cuerpo grande y no envía nada no ocupa espacio. Una solicitud que anuncia en `Content-Length` un cuerpo mayor que el límite de su endpoint recibe `413 body_too_large` antes de que se lea alguna parte del cuerpo. No espera espacio, y no cuenta como un rechazo por memoria. La solicitud libera su espacio cuando se responde. Una solicitud que no encuentra espacio libre recibe `503 overloaded`, y su conexión se cierra. Con `HTTP_MAX_IN_FLIGHT` definida, la solicitud primero espera hasta `HTTP_QUEUE_TIMEOUT` a que haya espacio. Sin ella, la solicitud no espera. Una solicitud cuyo cliente se desconecta mientras espera queda en el log con `499`, y no cuenta como un rechazo por memoria, cuando el servidor puede saber que el cliente se fue. Con HTTP/2 siempre puede saberlo. Con HTTP/1.1 solo puede saberlo cuando llegó el cuerpo completo, así que un cliente que se va en medio de su cuerpo sigue contando como un rechazo. Decodificar JSON ocupa más memoria que el propio cuerpo. Para un cuerpo de cadenas largas leído de la red, la decodificación usa unas cinco veces el tamaño del cuerpo. Esto incluye los bytes, la copia del decodificador JSON, los valores decodificados y la basura que dejan los búferes al crecer. La porción de Go cubre esta memoria. Deja ese margen si fijas el presupuesto a mano. Algunos cuerpos ya están en memoria, como los de `Server.Invoke` (gRPC, mensajería, trabajos) y los de las solicitudes con `Idempotency-Key`. Estos cuerpos se decodifican donde están, sin copia, y usan unas tres veces su tamaño. Una [subida de archivo](CONVENTIONS.md#subidas-de-archivos) ocupa espacio de la misma forma. No se decodifica, así que usa poco más que su propio tamaño.

**Archivos.** Un handler que responde con un [archivo](CONVENTIONS.md#archivos) lo arma en memoria. `HTTP_MAX_FILE_BYTES` (16 MiB) acota cada archivo. Mientras un archivo se escribe, su tamaño se toma de `HTTP_BODY_MEMORY`, como un cuerpo que se está leyendo. El espacio que ya ocupa el cuerpo de la misma solicitud cuenta para el archivo. Un archivo que no encuentra espacio libre espera como un cuerpo: hasta `HTTP_QUEUE_TIMEOUT` cuando `HTTP_MAX_IN_FLIGHT` está definida, y nada sin ella. El cliente recibe entonces `503 overloaded`. Un cliente que se desconecta mientras su archivo espera queda en el log con `499`. Una solicitud cuyo `HTTP_REQUEST_TIMEOUT` vence mientras su archivo espera recibe `503 timeout`. Ninguno de los dos cuenta como un rechazo por memoria. Para entonces el handler ya armó el archivo, así que el límite protege el tiempo que el archivo pasa en una conexión lenta, no el tiempo que el handler tarda en armarlo. Cuando `HTTP_MAX_FILE_BYTES` supera un octavo del límite de memoria, se registra una advertencia al arrancar.

**Respuestas.** Un handler arma su respuesta JSON en memoria, y la respuesta queda ahí hasta que el cliente la leyó. Dos ajustes acotan esta memoria. Ambos están desactivados por defecto.

- `HTTP_MAX_RESPONSE_BYTES` define el cuerpo JSON más grande que se envía, de al menos 64 KiB. Un cuerpo mayor no se envía. El cliente recibe `500 internal_error`, y el log dice `response of N bytes is over HTTP_MAX_RESPONSE_BYTES`.
- `HTTP_RESPONSE_BUDGET=true` cuenta cada cuerpo JSON de más de 64 KiB en `HTTP_BODY_MEMORY` mientras se escribe. Una respuesta que no encuentra espacio espera hasta `HTTP_QUEUE_TIMEOUT`, con `HTTP_MAX_IN_FLIGHT` o sin ella. El cliente recibe entonces `503 overloaded`, que cuenta como un rechazo por memoria. Un cuerpo más grande que toda la cota espera a que esté libre por completo. Sin una cota de cuerpos de solicitud, el ajuste no hace nada, y el servicio registra una advertencia al arrancar.
  - Cuando el handler ya leyó hasta el final el cuerpo de su solicitud, el espacio de ese cuerpo pasa a la respuesta. La respuesta toma solo lo que necesita además de ese espacio, o devuelve lo que no necesita.
  - Si esa cantidad no está libre en el momento, primero se devuelve el espacio del cuerpo de la solicitud, y la respuesta espera por su tamaño completo. Por lo tanto, una solicitud nunca espera espacio mientras ocupa una parte, así que las solicitudes con cuerpos grandes y respuestas grandes no se bloquean entre sí.
  - El cuerpo de una solicitud que el handler no leyó hasta el final conserva su espacio, y ese espacio cuenta para la respuesta.

Cuando ocurre cualquiera de los dos rechazos, el handler ya se ejecutó. Un `POST` hizo su trabajo, y su cliente recibe `500` o `503`. El tope es una protección contra errores, no una manera de moldear las respuestas: un endpoint cuya respuesta puede superar el tope debe [paginar](CONVENTIONS.md#paginación) sus resultados. Con [claves de idempotencia](IDEMPOTENCY.md#límites), un reintento no ejecuta la operación otra vez. Una respuesta rechazada que se puede guardar se conserva como el resultado de su clave. Una respuesta `2xx` rechazada que supera `HTTP_IDEMPOTENCY_MAX_BYTES` no se puede guardar: la clave conserva un registro pequeño en su lugar, y un reintento recibe `409 idempotency_response_unavailable`. Hay una excepción. Una respuesta que nunca se guarda (`429`, `5xx`, u otra respuesta que no es `2xx` con un cuerpo de más de 64 KiB) tampoco se conserva cuando se rechaza, y un reintento ejecuta la operación otra vez, igual que cuando esa respuesta se envía.

Los dos ajustes cubren los cuerpos JSON que el servidor escribe para los clientes HTTP: los resultados de los handlers y las repeticiones de respuestas guardadas. No cubren los documentos de problema, así que un error siempre se puede enviar. No cubren los archivos (consulta más arriba), los streams de eventos, los WebSockets ni los bytes que un handler escribe por su cuenta. Tampoco cubren las llamadas que no envió un cliente HTTP: `Server.Invoke`, gRPC, los mensajes, y las solicitudes y simulaciones de la consola de la documentación. Una solicitud `HEAD` no tiene cuerpo y no se comprueba. El cuerpo existe antes de que se compruebe, así que los ajustes acotan lo que se envía y lo que espera a los clientes lentos, no lo que arma un handler. Un `GET` condicional pide espacio antes de que el servidor sepa que la respuesta es `304`, y lo devuelve de inmediato. Cuando no hay espacio, recibe `503` donde correspondía un `304`. Con `HTTP_COMPRESSION`, la copia comprimida de un cuerpo también se cuenta cuando su búfer supera 64 KiB, y estas copias juntas toman como máximo un cuarto de la cota (consulta [Compresión](CONFIGURATION.md#compresión)).

**Límites de un endpoint.** `//dovela:maxbody` y `//dovela:timeout` dan a un endpoint un cuerpo más grande o plazos más largos ([Límites de un endpoint](#límites-de-un-endpoint)). Las directivas nunca cambian el reparto anterior: el presupuesto sigue siendo el que definiste o el que eligió la guarda. Un endpoint que sube su límite de cuerpo por encima de `HTTP_MAX_BODY_BYTES` necesita un presupuesto de al menos el doble de ese límite, o el servidor no arranca. Los endpoints con un límite de cuerpo más alto o con plazos más largos toman su espacio de la mitad del presupuesto, así que los demás endpoints siempre conservan la otra mitad. Los mensajes que un WebSocket atiende a la vez comparten esa mitad con ellos. Un archivo mayor que esa mitad es la excepción. Ocupa toda la mitad, y el presupuesto cuenta su tamaño completo, como en cualquier otro endpoint. En esos endpoints, el presupuesto cuenta el búfer en el que se lee un cuerpo antes de crearlo, y no solo los bytes que llegaron. Dos cosas siguen sin contarse. Mientras un búfer crece, el búfer anterior y el nuevo existen durante el tiempo de una copia, así que la memoria en uso puede ser por un momento hasta el doble de lo que el presupuesto muestra para un cuerpo. El valor en el que se decodifica un cuerpo JSON tampoco se cuenta, y por eso un cuerpo JSON se detiene en 32 MiB.

**Streams de eventos y WebSockets.** Lo que la guarda cuenta por conexión cubre un stream con el valor por defecto de `HTTP_STREAM_PENDING_BYTES`. El servicio no arranca con un valor mayor cuando lo que todos los streams podrían retener por encima del valor por defecto es más de un octavo del límite de memoria ([la regla exacta](REALTIME.md#más-bytes-en-espera-para-cada-cliente)). Cuando un WebSocket atiende [varios mensajes a la vez](REALTIME.md#varios-mensajes-a-la-vez), cada mensaje después del primero ocupa espacio en `HTTP_BODY_MEMORY`, y solo de una de sus mitades. Es la mitad que usan los endpoints con límites más altos, o una solo para los WebSockets cuando no hay endpoints de ese tipo. Los demás endpoints siempre conservan la otra mitad. Las claves que recuerda un hub (`live.WithDedupWindow`) no se cuentan.

**Búferes.** Los búferes más pequeños limitan la memoria que usa cada conexión. También limitan la velocidad con la que una conexión puede transferir datos a larga distancia, a unos 64 KiB por ida y vuelta. Detrás de un proxy o un balanceador de carga en la misma red, como en Kubernetes, este límite no tiene un efecto visible. Para servir subidas o descargas grandes directamente a clientes lejanos, aumenta `HTTP_SOCKET_BUFFER`. Luego reduce `HTTP_MAX_CONNECTIONS` o aumenta el límite de memoria en la misma proporción.

**Encabezados y solicitudes HTTP/2.** El servidor lee los encabezados de una solicitud antes de poder aplicarle algún límite. Con HTTP/1.1, una conexión lleva una solicitud a la vez, así que cada conexión abierta puede hacer que el proceso retenga hasta `HTTP_MAX_HEADER_BYTES`. Los 2 MiB que la guarda cuenta por conexión cubren esta memoria. Con HTTP/2, una conexión puede retener esa cantidad por cada solicitud que lleva, hasta `HTTP_H2_MAX_CONCURRENT_STREAMS` solicitudes al mismo tiempo. Con los valores predeterminados, la guarda no cuenta toda esta memoria (consulta el párrafo siguiente). Un valor aumentado se cuenta completo, y el servicio no inicia cuando el tope de conexiones no lo cubre:

- En un servidor que solo habla HTTP/1.1, una conexión cuenta 2 MiB más el doble de los bytes de encabezados por encima de 32 KiB, y el tope automático de conexiones baja en la misma medida. Por ejemplo, con 256 MiB y `HTTP_MAX_HEADER_BYTES=262144`, una conexión cuenta unos 2,4 MiB, y el tope es de 105 conexiones en lugar de 128.
- En un servidor que habla HTTP/2, la guarda cuenta `HTTP_H2_MAX_CONCURRENT_STREAMS` multiplicado por `HTTP_MAX_HEADER_BYTES`, dos veces, por cada conexión. Esta memoria de todas las conexiones debe caber en una cuarta parte del límite de memoria, y el tope automático de conexiones baja hasta que cabe. Por ejemplo, con 256 MiB, `HTTP_MAX_HEADER_BYTES=65536` y `HTTP_H2_MAX_CONCURRENT_STREAMS=10`, el tope es de 51 conexiones.
- Si el tope automático quedara por debajo de 32 conexiones, o si el tope de `HTTP_MAX_CONNECTIONS` es demasiado alto, el servicio no inicia. El error indica los valores que funcionan: menos solicitudes HTTP/2 por conexión, menos conexiones o un límite de memoria más alto. Por ejemplo, con 256 MiB y `HTTP_MAX_HEADER_BYTES=262144`, `HTTP_H2_MAX_CONCURRENT_STREAMS` debe ser 4 o menos.
- Un servidor habla HTTP/2 con archivos TLS o con `HTTP_H2C`. Un valor de `HTTP_H2_MAX_CONCURRENT_STREAMS` mayor que 100 se cuenta de esta forma en cualquier servidor.

**HTTP/2 con los valores predeterminados.** Con los valores predeterminados (32 KiB y 100 solicitudes), una conexión HTTP/2 puede hacer que el proceso retenga unos 5 MiB: los encabezados de 100 solicitudes y lo que necesita cada solicitud en curso. La guarda cuenta 2 MiB por conexión, y no puede rechazar los encabezados de una solicitud antes de que `net/http` los haya leído. Por eso, un cliente que abre muchas conexiones HTTP/2, y mantiene en cada una 100 solicitudes en curso con encabezados grandes, puede hacer que el proceso use más memoria que su límite. En la prueba con 256 MiB y el límite de tasa desactivado, la aplicación siguió respondiendo con 40 conexiones de ese tipo y se terminó con 60. Su tope era de 128 conexiones. El límite de tasa lo dificulta para una dirección de cliente, porque una solicitud que supera el límite termina de inmediato, pero no lo impide. Los valores iguales o menores que los predeterminados nunca se rechazan, porque un servicio que iniciaba con una versión anterior debe seguir iniciando. Si clientes en los que no confías llegan al servicio por HTTP/2, usa una de estas opciones:

- Reduce `HTTP_H2_MAX_CONCURRENT_STREAMS`. Con `20`, la aplicación siguió respondiendo en la misma prueba con sus 128 conexiones.
- Define `HTTP_MAX_CONNECTIONS` con un valor más bajo.
- Termina HTTP/2 en un proxy que limite las solicitudes de cada cliente, y haz que el proxy hable HTTP/1.1 con el servicio.

Un valor mayor nunca funciona sin un tope de conexiones. El servicio se niega a iniciar en estos casos, y el error nombra el ajuste que hay que cambiar y un valor que funciona:

- No hay ningún tope. No se conoce un límite de memoria, o `MEMORY_GUARD` es `false`, y `HTTP_MAX_CONNECTIONS` es `0`.
- El tope es automático, y el límite cubre menos de 32 conexiones de ese tamaño. El tope automático nunca baja de 32.
- `HTTP_MAX_CONNECTIONS` está definida, se conoce un límite de memoria, y la memoria adicional de todas esas conexiones supera un cuarto del límite.

Con `HTTP_MAX_CONNECTIONS` definida y sin un límite de memoria conocido, no se rechaza nada, porque elegiste ambos números. Con los valores predeterminados, ninguna de estas comprobaciones se ejecuta.

**Respuestas guardadas.** Con `HTTP_IDEMPOTENCY_MAX_BYTES` por encima de 1 MiB, una solicitud conserva dos copias de una respuesta de más de 1 MiB hasta que la respuesta se guarda: la copia que registra y la copia que recibe el almacén. Las dos ocupan espacio en `HTTP_BODY_MEMORY`. Consulta [IDEMPOTENCY.md](IDEMPOTENCY.md#límites).

**Resultados medidos.** La prueba envió tres ráfagas seguidas de 10 segundos, con cuerpos de 1 MB, a la aplicación de ejemplo con 256 MiB. Con la guarda activada, la aplicación siguió respondiendo en las pruebas con 200 clientes y con 500 clientes, y su memoria llegó como máximo a 205 MiB. Con la guarda desactivada, el proceso se terminó en la primera ráfaga. Con `HTTP_MAX_HEADER_BYTES=262144` y 250 KB de encabezados en cada una de esas solicitudes, la aplicación también siguió respondiendo, y su memoria llegó como máximo a 208 MiB. Con HTTP/2 (`HTTP_H2C`), `HTTP_MAX_HEADER_BYTES=262144` y `HTTP_H2_MAX_CONCURRENT_STREAMS=4`, 32 conexiones mantuvieron 4 solicitudes en curso cada una, con 250 KB de encabezados. La aplicación siguió respondiendo, y su memoria llegó como máximo a 104 MiB. Cuando se alcanza el tope de conexiones, el servidor cierra la conexión que lleva más tiempo inactiva para hacer lugar ([Configuración](CONFIGURATION.md#https-hosts-y-conexiones)). Un cliente que envía una solicitud por esa conexión en ese momento ve la conexión cerrada. Los clientes HTTP reintentan esa solicitud solo si es idempotente. En la prueba, esto afectó a cerca del 7 % de las solicitudes de los 200 clientes, que eran 72 más que el tope. `HTTP_CONNECTIONS_DRAIN_AT` hace que las conexiones terminen antes de que se llegue al tope, al final de una respuesta, donde un cliente lo espera ([Configuración](CONFIGURATION.md#https-hosts-y-conexiones)).

**Estado.** `dovela.Memory()` devuelve el límite, la memoria en uso, si el servicio está bajo presión de memoria, la cantidad de solicitudes rechazadas por memoria y la memoria que ocupan los cuerpos que se están leyendo y los archivos que se están escribiendo. `oteldovela` exporta estos valores como las métricas `dovela.memory.*`.

`MEMORY_GUARD=false` desactiva la guarda. En ese caso, solo se aplican los valores que definas.

## Límites de solicitudes

El límite por IP de cliente está activado por defecto (`HTTP_RATE_LIMIT_RPS=20`, `HTTP_RATE_LIMIT_BURST=40`). Un valor de `0` lo desactiva. Cubre la API y la documentación, pero no los health checks. Un cliente IPv6 se cuenta por su bloque `/64`, que es el bloque que suele recibir un solo abonado. Por eso, rotar direcciones dentro de ese bloque no permite evitar el límite. Algunos proveedores dan a cada abonado un `/56` o un `/48`, que contiene 256 o 65.536 de esos bloques. `HTTP_RATE_LIMIT_IPV6_PREFIX` define el tamaño del bloque, de `48` a `64`. Un valor menor también cuenta juntos a los vecinos que comparten el bloque. La variable se aplica a todos los límites que cuentan clientes por dirección, incluidos los límites de un endpoint, `HTTP_MAX_IN_FLIGHT_PER_CLIENT` y `HTTP_MAX_STREAMS_PER_CLIENT`. Cambiarla reinicia una vez las cuentas de los clientes IPv6. Usa el mismo valor en todas las réplicas. Un segundo límite se aplica por llamador autenticado, sin importar la dirección IP desde la que llegan las solicitudes:

```sh
HTTP_CALLER_RATE_LIMIT_RPS=50     # 0 (el valor por defecto) lo desactiva
HTTP_CALLER_RATE_LIMIT_BURST=100  # 1 o más cuando se define la tasa
```

El llamador se identifica por la clave de API o por el sujeto del token. Para las claves de API, el llamador es `apikey:1` para la primera clave de `API_KEYS` y `apikey:<name>` para una clave con nombre. Solo cuentan para este límite las solicitudes que pasaron la autenticación. Los endpoints sin seguridad se limitan solo por IP. Las simulaciones de la documentación no se limitan por llamador. Los preflights de CORS cuentan como cualquier otra solicitud. Cuando un cliente supera un límite, recibe `429 rate_limited` con `Retry-After`. Las llamadas hechas con `Server.Invoke` sin una dirección de red, como los mensajes y los trabajos, no se limitan por IP. El límite por llamador sí se les aplica. Las llamadas gRPC llevan la dirección del cliente, así que se les aplican ambos límites.

`Retry-After` es el único encabezado sobre límites que envía Dovela. Los encabezados `RateLimit` del borrador del IETF no se envían, porque el borrador no es definitivo.

Para dar a cada llamador su propio límite, por ejemplo según su plan, pasa `dovela.WithCallerRateLimits` al servidor. La función elige el límite de cada llamador autenticado, en lugar de `HTTP_CALLER_RATE_LIMIT_RPS` y `HTTP_CALLER_RATE_LIMIT_BURST`:

```go
plans := dovela.WithCallerRateLimits(func(_ context.Context, p dovela.Principal) (dovela.RateLimit, bool) {
	if slices.Contains(p.Scopes, "plan:pro") {
		return dovela.RateLimit{PerSecond: 50, Burst: 100}, true
	}
	return dovela.RateLimit{}, false // the limit of the settings
})
```

La función se ejecuta en cada solicitud autenticada, así que debe responder desde la memoria. Cuando devuelve `false`, se aplica el límite de la configuración. `PerSecond` debe estar entre `1.0/86400` (una solicitud por día) y `1e6`, `Burst` entre 1 y 1.000.000, y la ráfaga debe volver a llenarse en 24 horas como máximo. Un límite fuera de estos valores no se usa. En su lugar se aplica el límite de la configuración, y se registra una advertencia como máximo una vez por minuto. Define también `HTTP_CALLER_RATE_LIMIT_RPS`. Sin esa variable, un llamador para el que la función devuelve `false` o un límite no válido no tiene límite por llamador. Ningún valor significa "sin límite". Para eximir a un llamador, devuelve un límite alto. Devuelve uno de un conjunto fijo de límites. La cuenta de un llamador pertenece al tiempo que tarda en volver a llenarse su límite, que es la ráfaga dividida por la tasa. Cuando el llamador pasa a un límite que se llena en un tiempo parecido, la cuenta continúa. Cuando el tiempo es distinto, el llamador empieza una cuenta nueva de inmediato, y al volver encuentra la anterior. Por eso, un llamador que puede alternar entre dos límites así, por ejemplo con dos tokens de alcances distintos, puede usar los dos. La función no cambia el límite por IP ni los límites de un endpoint.

El límite en memoria por IP registra como máximo 100.000 clientes. Un cliente que pasa 10 minutos inactivo se elimina, o más tarde si su cubeta tarda más en llenarse. Cuando la tabla está llena, un cliente nuevo reemplaza al cliente usado hace más tiempo entre unos pocos clientes elegidos al azar. Así, una avalancha de direcciones nuevas, como la de un atacante con muchos bloques `/64` IPv6, nunca hace esperar a los clientes nuevos. Un cliente que sigue enviando solicitudes conserva su cuenta.

Un tercer límite pone un tope a las solicitudes que un cliente tiene en curso al mismo tiempo:

```sh
HTTP_MAX_IN_FLIGHT_PER_CLIENT=20  # 0 (el valor por defecto) lo desactiva
```

Un cliente es el llamador autenticado, o la dirección del cliente cuando la solicitud no está autenticada. Una dirección IPv6 se cuenta por su bloque `/64`. Una solicitud que supera el tope recibe `429 rate_limited` con `Retry-After: 1` de inmediato. No espera en una cola, porque una cola por cliente dejaría que un cliente retuviera más del servidor, no menos. Una solicitud cuenta desde que se autentica hasta que se escribe su respuesta. Los streams de eventos y los WebSockets no se cuentan, porque los limita `HTTP_MAX_STREAMS_PER_CLIENT`. Las simulaciones de la documentación, la documentación y los health checks tampoco se cuentan. Una llamada hecha con `Server.Invoke` cuenta para su llamador, o para su dirección de red. Una llamada sin ninguno de los dos no se cuenta. Las rutas de un [consumidor de mensajería](TRANSPORTS.md#consumir) que envían la misma credencial son un solo cliente. Cuando el consumidor procesa al mismo tiempo más mensajes de los que permite el tope, el resto recibe `429 rate_limited`. El consumidor los reintenta, y cada reintento cuenta como un intento. Define el tope por encima de la cantidad de mensajes que el consumidor procesa al mismo tiempo.

Cada réplica lleva esta cuenta en su propia memoria. No se comparte mediante Redis. Los clientes que no están autenticados y comparten una dirección, como los usuarios de una oficina, comparten el tope. Un navegador abre hasta 6 conexiones por host con HTTP/1.1 y hasta 100 streams con HTTP/2. Usa un valor de 20 o más. Este tope es lo que impide que un solo cliente llene la porción de memoria que usan los endpoints con [plazos más largos o cuerpos más grandes](#lo-que-cuesta-un-tiempo-más-largo-o-un-cuerpo-más-grande). Para los streams de eventos, ese papel lo cumple `HTTP_MAX_STREAMS_PER_CLIENT`. El log de acceso de una solicitud que este tope rechaza tiene `limit=in_flight`. Cuando el servidor usa este tope, `WithCallerRateLimits` o [`//dovela:ratelimit`](#límite-de-solicitudes), el log de acceso de cada `429` de un límite de solicitudes nombra el límite que rechazó la solicitud: `ip`, `caller`, `endpoint_ip`, `endpoint_caller` o `in_flight`.

Detrás de un proxy en un socket Unix (`srv.Serve` sobre un listener Unix), las conexiones no traen la dirección del cliente. Agrega `unix` a `HTTP_TRUSTED_PROXIES` para que el encabezado `X-Forwarded-For` del proxy identifique a cada cliente. Sin eso, todos los clientes comparten un mismo límite y se registran como `@`. El servidor registra una advertencia sobre esto al arrancar.

### Límites compartidos: redisdovela

Cada réplica cuenta sus propias solicitudes. Con tres réplicas, un cliente puede enviar tres veces el límite. `contrib/redisdovela` guarda las cuentas en Redis o Valkey, para que todas las réplicas las compartan:

```sh
REDIS_URL=rediss://user:password@redis.example.com:6379/0  # REDIS_URL_FILE indica un archivo en su lugar
```

```go
func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	if _, err := redisdovela.Setup(svc, c.Redis); err != nil {
		return nil, err
	}
	...
```

| Variable | Valor por defecto | |
|---|---|---|
| `REDIS_URL` | | `redis://` o `rediss://` (TLS). Trátala como un secreto, porque puede contener la contraseña. En producción debe contener credenciales. También debe usar `rediss://`, salvo que se defina `REDIS_PLAINTEXT`. Si no está definida, la función queda desactivada. |
| `REDIS_KEY_PREFIX` | `dovela:ratelimit:` | Prefijo de cada clave. Permite compartir el servidor con otros datos. |
| `REDIS_IDEMPOTENCY_PREFIX` | `dovela:idempotency:` | Prefijo de las claves de los `Idempotency-Key`. Estas claves se guardan en Redis cuando `HTTP_IDEMPOTENCY` está activado (ver [IDEMPOTENCY.md](IDEMPOTENCY.md)). |
| `REDIS_TIMEOUT` | `100ms` | Tiempo máximo de cada comprobación, entre `1ms` y `1s`. |
| `REDIS_CA_FILE` | | Autoridades de certificación del servidor, para `rediss://` con una CA privada. Requiere `rediss://`. |
| `REDIS_PLAINTEXT` | `false` | Permite `redis://` (sin TLS) en producción. Úsalo para un servidor al que solo se accede por una red privada o por un sidecar que cifra el tráfico. Sin TLS, la contraseña y todas las claves viajan en texto plano. |
| `REDIS_DOCS_STATE` | `false` | Guarda el estado de la interfaz de documentación en Redis, compartido por todas las réplicas (ver [más abajo](#estado-de-la-documentación-compartido-por-las-réplicas)). Requiere `REDIS_URL`. |
| `REDIS_DOCS_PREFIX` | `dovela:docs:` | Prefijo de las claves del estado de la documentación. |
| `REDIS_APIKEY_REVOCATION` | `false` | Rechaza las claves de API con nombre listadas en el conjunto `<REDIS_APIKEY_PREFIX>revoked`, que comparten todas las réplicas (ver [más abajo](#claves-de-api-revocadas-compartidas-por-las-réplicas)). Requiere `REDIS_URL`. |
| `REDIS_APIKEY_PREFIX` | `dovela:apikeys:` | Prefijo de la clave del conjunto de claves de API revocadas. |
| `REDIS_APIKEY_REFRESH` | `10s` | Cada cuánto lee cada réplica las claves revocadas. Es el tiempo que tarda una revocación en aplicarse en todas las réplicas. El mínimo es `1s`. |

Con Redis configurado, cada límite del servicio se cuenta en Redis. Cada límite cuesta una ida y vuelta por solicitud. La ida y vuelta ejecuta un pequeño script que implementa el generic cell rate algorithm. También se cuentan allí los límites de un endpoint y los que elige `WithCallerRateLimits`. No necesitan otra configuración. El script usa el reloj del servidor de Redis, así que las diferencias entre los relojes de las réplicas no importan. Las claves vencen en cuanto su cubeta vuelve a estar llena, así que un cliente inactivo no deja datos guardados. Las claves de más de 128 bytes se reemplazan por su hash.

Para los límites de solicitudes, Redis nunca es un punto de falla. Cuando una comprobación falla o tarda más que `REDIS_TIMEOUT`, la réplica aplica su propio límite en memoria a esa solicitud. Luego deja de consultar Redis durante un segundo, para que una caída no le sume el timeout a cada solicitud. El fallo se registra como advertencia como máximo una vez por minuto. Si Redis está caído al arrancar, el servicio arranca de todos modos.

**Límites con ventanas largas.** Una clave vive hasta que su cubeta vuelve a estar llena. Ese tiempo está entre el intervalo de una solicitud y la ráfaga multiplicada por ese intervalo. Con el límite por IP por defecto, es de dos segundos como máximo. Con `//dovela:ratelimit 3/h`, está entre 20 minutos y una hora, y nunca supera las 24 horas. Un límite por dirección se comprueba antes de la autenticación, así que cada dirección nueva agrega una clave. Por eso, Dovela limita la cantidad de estas claves. Cada réplica deja entrar en Redis como máximo 75.000 claves por dirección y 75.000 claves por llamador de los límites de endpoint al mismo tiempo. Cuando esa tabla está llena, la réplica limita a los clientes nuevos en su propia memoria y registra una advertencia como máximo una vez por minuto. Cuando varios endpoints tienen un límite por dirección, los clientes de un endpoint ocupan como máximo la mitad de la tabla por dirección, para que una avalancha en un endpoint deje lugar a los demás. Sin lugar, un cliente puede hacer sus solicitudes en cada réplica, así que N réplicas le permiten N veces el límite. Un lugar vuelve a estar libre solo cuando la cubeta se llenó, y nunca antes de 10 minutos. Después de una avalancha en un endpoint con `1/h burst=24`, los clientes nuevos de ese endpoint pueden quedar limitados de esta manera hasta 24 horas. Una avalancha en dos o más endpoints puede llenar toda la tabla, y entonces los clientes nuevos de todos los endpoints con un límite por dirección quedan limitados de esta manera. Los clientes que ya se contaban en Redis conservan su cuenta.

Da a Redis memoria para esas 150.000 claves multiplicadas por la cantidad de réplicas. Si el mismo Redis guarda otros datos, `maxmemory-policy volatile-ttl` elimina primero las claves que vencen antes, que suelen ser las de los límites. Para separar una avalancha de direcciones de las sesiones y de otros datos, da a los límites un servidor Redis propio, con `redisdovela.NewClient` y `redisdovela.NewLimiter`. Un segundo número de base de datos en el mismo servidor no sirve, porque todas las bases comparten el límite de memoria. Bajar `HTTP_RATE_LIMIT_IPV6_PREFIX` también reduce la cantidad de claves que puede crear un cliente IPv6.

Cuando aumentas el límite de la configuración o el de un `//dovela:ratelimit`, un cliente que había gastado el límite anterior puede tener que esperar hasta que se llene la cubeta anterior, porque Redis guarda ese tiempo. Borra la clave del cliente para terminar la espera de inmediato. Con `WithCallerRateLimits`, un llamador que cambia de plan no tiene esta espera cuando el plan nuevo se llena en un tiempo muy distinto. Cuando los dos planes se llenan en un tiempo parecido, la espera es menor que la quinta parte de ese tiempo.

Si no usas `redisdovela.Setup`, arma las piezas tú mismo. `redisdovela.NewClient(settings)` abre un cliente configurado para fallar rápido. `NewLimiter`, `NewIdempotencyStore`, `NewDocsStore` y `NewAPIKeyRevocations` reciben ese cliente, un prefijo de claves y un timeout. Pasa los resultados a `dovela.WithRateLimiter(limiter.Allow)`, `dovela.WithIdempotency`, `dovela.WithDocsStore` y `dovela.WithAPIKeyRevocations`.

Cualquier otro almacén funciona de la misma forma. Implementa `dovela.RateLimiter` y pásalo a `dovela.WithRateLimiter`. Las claves tienen la forma `ip:<address>` y `caller:<scheme>:<subject>`. Los límites que elige `WithCallerRateLimits` tienen la clave `plan:<n>:<scheme>:<subject>`, donde `<n>` es un número que depende del tiempo que tarda el límite en volver a llenarse. Las claves de los límites de un endpoint tienen las dos primeras formas después de `route:<endpoint id>:`, como `route:sessions.login:ip:203.0.113.7`. El límite que acompaña a una clave puede cambiar de una solicitud a la siguiente. Devuelve un error para volver al límite en memoria.

### Estado de la documentación compartido por las réplicas

Por defecto, cada proceso guarda el estado de la interfaz de documentación (`/_dovela`) en su propia memoria. Esto tiene las siguientes consecuencias:

- La sesión de un lector solo funciona en la réplica que la abrió.
- Un inicio de sesión único debe volver a la réplica que lo empezó.
- Cada réplica cuenta sus propios inicios de sesión fallidos, así que N réplicas permiten N veces el límite.

Para evitar estos problemas, elige una de estas opciones. Envía todas las solicitudes de documentación de un lector a la misma réplica (sesiones persistentes). Sirve la documentación desde una sola réplica. O define `REDIS_DOCS_STATE=true`. Con ese ajuste, `redisdovela.Setup` guarda el estado en Redis (`dovela.WithDocsStore` con un `redisdovela.DocsStore`), y cualquier réplica puede atender a cualquier lector.

| Clave (después de `REDIS_DOCS_PREFIX`) | Contiene | Vence |
|---|---|---|
| `session:<hex SHA-256 of the session token>` | Cuándo empezó la sesión, cómo empezó (`key` o `sso`) y el lector del inicio de sesión único (sujeto, nombre, e-mail, roles), guardados como JSON | Al terminar la vida de la sesión: 12 horas, u 8 horas con inicio de sesión único |
| `seen:<same digest>` | El último uso de la sesión (milisegundos Unix), escrito como máximo una vez por minuto | 1 hora después de esa escritura. Es el timeout de inactividad. |
| `fail:<client>` | Intentos de inicio de sesión de un cliente (una dirección IPv4 o un `/56` IPv6) | 15 minutos después de su primer intento |
| `fail:*` | Intentos de inicio de sesión de todos los clientes | 15 minutos después de su primer intento |
| `start:<client>` | Inicios de sesión únicos que empezó un cliente (como máximo 20) | 15 minutos después de que empezó el primero |
| `oidc:<hex SHA-256 of the state>` | Un inicio de sesión único en curso (`contrib/oidcdovela`), con su nonce, su verificador PKCE y la página a la que volver | Después de 10 minutos, o cuando su callback lo toma |

El token de sesión en sí nunca se guarda. Su token CSRF tampoco se guarda, porque se deriva del token de sesión. Cerrar sesión en cualquier réplica borra la sesión para todas las réplicas. Cada paso es una ida y vuelta atómica que ejecuta un pequeño script. Contar un intento es un `INCRBY` que fija el vencimiento solo en el primer intento. Un callback toma su inicio de sesión con `GET` y `DEL` en un solo paso, así que el inicio de sesión se acepta una sola vez entre todas las réplicas. Los límites son los que se describen en [Autenticación](AUTHENTICATION.md#iniciar-sesión-en-la-documentación):

- 10 intentos por cliente cada 15 minutos, contados antes de comparar la clave.
- Después de 1.000 intentos de todos los clientes, un intento por cliente hasta que termina la ventana de `fail:*`.
- 20 inicios de sesión únicos empezados por cliente.

Con el almacén, la ventana empieza con el primer intento. No es una ventana deslizante.

La documentación se comporta de forma distinta a los límites de solicitudes. Cuando el estado de la documentación se guarda en Redis, la documentación necesita Redis y falla cerrada. Mientras Redis falla o tarda más que `REDIS_TIMEOUT`, nadie puede iniciar sesión, y los lectores con sesión iniciada reciben `503`. La página de inicio de sesión explica que la documentación no puede comprobar sesiones en este momento. El fallo se registra en `ERROR`. No se concede ningún acceso por falta de respuesta. La API no se ve afectada.

Quien puede escribir estas claves puede abrir una sesión de la documentación. Quien puede leerlas puede ver los nombres, e-mails y roles de los lectores. Dale al servicio una cuenta de Redis limitada a sus prefijos, y usa `rediss://`. Por ejemplo, usa `~dovela:ratelimit:* ~dovela:docs:* +eval +evalsha +time +get +set +del +exists +incrby +pttl +pexpire`. Agrega `~dovela:idempotency:*` cuando `HTTP_IDEMPOTENCY` está activado. Agrega `%R~dovela:apikeys:*` con `+scard +smembers` cuando `REDIS_APIKEY_REVOCATION` está activado. El tope de dos simulaciones a la vez sigue aplicándose por proceso.

Cualquier otro almacén también funciona. Implementa `dovela.DocsStore` (`Get`, `Set`, `Take`, `Delete`, `Increment`) y pásalo a `dovela.WithDocsStore`. `dovela.NewMemoryDocsStore` guarda el estado en memoria. Úsalo para pruebas y para varios servidores en un mismo proceso. Guarda como máximo 100.000 claves, con una cuota para cada tipo de clave: 20.000 para cada uno de `session:`, `seen:`, `fail:` y `oidc:`, 10.000 para `start:` y 10.000 para cualquier otra clave. Cuando un tipo está lleno, el almacén hace lugar solo entre las claves de ese tipo. Primero elimina las claves vencidas y nunca elimina `fail:*`. Así, una avalancha de inicios de sesión únicos en curso no puede desalojar sesiones ni contadores de inicio de sesión. En cambio, se rechaza la nueva clave `oidc:`, y la página de inicio de sesión responde `503` hasta que vencen algunos inicios de sesión, lo que tarda diez minutos como máximo. Un almacén propio debería limitar sus claves de la misma forma, o apoyarse en los límites por cliente descritos más arriba.

### Claves de API revocadas compartidas por las réplicas

Con `REDIS_APIKEY_REVOCATION=true`, `redisdovela.Setup` rechaza las claves de API con nombre cuyos nombres pertenecen al conjunto `dovela:apikeys:revoked`. La forma general del nombre del conjunto es `<REDIS_APIKEY_PREFIX>revoked`. Este ajuste usa `dovela.WithAPIKeyRevocations` con un `redisdovela.APIKeyRevocations`. Para revocar una clave, ejecuta `redis-cli SADD dovela:apikeys:revoked billing`, o llama a `APIKeyRevocations.Revoke` en Go. `SREM` o `Restore` deshacen la revocación. Una clave revocada recibe `401 invalid_api_key`, la misma respuesta que una clave desconocida. [Autenticación](AUTHENTICATION.md#rotar-y-revocar-claves) explica el comportamiento completo.

| Clave (después de `REDIS_APIKEY_PREFIX`) | Contiene | Vence |
|---|---|---|
| `revoked` | Un conjunto con los nombres de las claves con nombre revocadas. Nunca contiene una clave. | Nunca. Quita un nombre para restaurar su clave. |

Cada réplica lee el conjunto al arrancar, con una espera máxima de 2 segundos. Después vuelve a leer el conjunto cada `REDIS_APIKEY_REFRESH` en segundo plano, así que ninguna solicitud espera a Redis. Cada lectura es una ida y vuelta que ejecuta un pequeño script. El script rechaza un conjunto de más de 10.000 nombres. Cuando Redis falla, la réplica conserva la última lista que leyó y registra el fallo en `ERROR` como máximo una vez por minuto. Una réplica que nunca leyó la lista no revoca nada. Falla abierta para no dejar afuera a todos los llamadores. Por eso, quita también la clave de su archivo o variable.

Quien puede escribir el conjunto puede bloquear cualquier clave con nombre. Quien puede borrar elementos del conjunto puede restaurar una clave revocada. Dale al servicio acceso de solo lectura al conjunto con `%R~dovela:apikeys:*` y `+eval +evalsha +scard +smembers` (Redis 7 o Valkey). El prefijo `%R` impide que los permisos `+set` y `+del` otorgados para los otros prefijos modifiquen el conjunto. Dales a los operadores que revocan claves una cuenta aparte con `~dovela:apikeys:* +sadd +srem`, más `+eval +evalsha` para los helpers de Go.

## Límites de un endpoint

Los tiempos máximos y el tamaño del cuerpo de la configuración se aplican a todos los endpoints. Algunos endpoints necesitan otros valores: una exportación que tarda minutos, una subida de más de 1 MiB, o una búsqueda que debe responder rápido o no responder. Una directiva en el handler cambia el límite solo para ese endpoint. Los demás endpoints conservan los valores del servidor.

| Directiva | Reemplaza, para su endpoint |
|---|---|
| [`//dovela:timeout`](#tiempo-máximo) | `HTTP_REQUEST_TIMEOUT`. Con `read=` y `write=`, también `HTTP_READ_TIMEOUT` para el cuerpo y `HTTP_WRITE_TIMEOUT` para la respuesta. |
| [`//dovela:maxbody`](#tamaño-del-cuerpo) | `HTTP_MAX_BODY_BYTES`. |
| [`//dovela:ratelimit`](#límite-de-solicitudes) | Nada. Agrega un límite a `HTTP_RATE_LIMIT_*` y `HTTP_CALLER_RATE_LIMIT_*`. |

`go tool dovela check` valida las directivas (reglas [DOV118 y DOV119](RULES.md#endpoints)). Los límites viajan en el manifiesto. OpenAPI los incluye en la extensión `x-dovela-limits` de la operación, con las claves `timeout_ms`, `read_timeout_ms`, `write_timeout_ms`, `max_body_bytes` y `rate_limits`. La página del endpoint en la documentación también los muestra. Un servidor no arranca con un manifiesto cuyos límites no son válidos, así que un límite nunca se descarta sin aviso.

### Tiempo máximo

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

`D`, `R` y `W` son duraciones de Go, como `500ms`, `2s`, `1m30s` o `1h`. Cada una es un número entero de milisegundos entre `1ms` y `1h`. `D` va primero. `read=` y `write=` son opcionales y pueden ir en cualquier orden. Un endpoint lleva un solo `//dovela:timeout`.

- **`D`** reemplaza `HTTP_REQUEST_TIMEOUT` para el endpoint. El contexto del handler termina después de `D`, y la respuesta es el mismo `503 timeout`. `D` puede ser menor o mayor que el valor de la configuración.
- **`read=R`** reemplaza `HTTP_READ_TIMEOUT` para el cuerpo de la solicitud. El cuerpo debe llegar dentro de `R`, contado desde el momento en que el endpoint empieza a atender la solicitud, que es después de la autenticación. `R` no puede ser mayor que `D`, y el endpoint debe leer un cuerpo. Un cuerpo que no llega a tiempo recibe `400 body_timeout`, como siempre. Sin `read=`, el cuerpo conserva `HTTP_READ_TIMEOUT`.
- **`write=W`** reemplaza `HTTP_WRITE_TIMEOUT` para la respuesta. La respuesta debe escribirse dentro de `W`, contado desde el mismo momento. `W` debe ser mayor que `D`, porque la respuesta, o el `503` de un timeout, se escribe después del handler. Sin `write=`, un `D` mayor que `HTTP_REQUEST_TIMEOUT` mueve el plazo de escritura a `D` más el margen que conserva la configuración (`HTTP_WRITE_TIMEOUT` menos `HTTP_REQUEST_TIMEOUT`, 5 segundos por defecto). Un `D` que no es mayor deja el plazo de escritura del servidor como está.

La directiva se aplica así en las demás partes del servidor:

- **Archivos y subidas.** Un [archivo](CONVENTIONS.md#archivos) que necesita más de `HTTP_WRITE_TIMEOUT` para llegar a un cliente lento necesita un `D` que cubra la transferencia, o un `D` corto con un `write=` más largo. Una [subida](CONVENTIONS.md#subidas-de-archivos) de un cliente lento necesita `read=`.
- **Streams de eventos y WebSockets.** La directiva no se acepta en ellos. `HTTP_STREAM_MAX_DURATION` limita un stream, y cada mensaje de un WebSocket se atiende dentro de `HTTP_REQUEST_TIMEOUT`.
- **Otros transportes.** Con `Server.Invoke`, gRPC y mensajería solo se aplica `D`, como el tiempo del handler. Esos transportes tienen sus propios plazos de lectura y de escritura.
- **Consola de la documentación.** Una simulación, o una solicitud enviada desde la documentación, recibe `D`, y nunca más de 30 segundos.
- **Verificación de tokens.** Un verificador de tokens conserva `HTTP_REQUEST_TIMEOUT`. Se ejecuta antes de que empiece el endpoint.
- **Idempotencia.** La reserva de una `Idempotency-Key` dura lo que puede durar una solicitud del endpoint, que es su plazo de escritura. Por eso, un `write=` menor que `HTTP_WRITE_TIMEOUT` acorta la reserva. La reserva nunca termina antes de `D`. Consulta [IDEMPOTENCY.md](IDEMPOTENCY.md).
- **Apagado.** `HTTP_SHUTDOWN_TIMEOUT` sigue limitando el tiempo que tiene una solicitud en curso para terminar. Un endpoint largo se corta en el apagado como cualquier otro.

### Tamaño del cuerpo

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

`<size>` es un número entero de bytes, o un número entero seguido de `KiB`, `MiB` o `GiB`, sin espacio: `65536`, `512KiB`, `10MiB`, `1GiB`. Las unidades son potencias de 1024. `KB`, `MB` y los decimales se rechazan, para que un límite nunca signifique dos cosas. Un endpoint lleva un solo `//dovela:maxbody`, y debe leer un cuerpo: un cuerpo JSON, un `dovela.Upload`, o un stream de eventos que se abre con `POST` y un cuerpo.

El límite reemplaza `HTTP_MAX_BODY_BYTES` para el endpoint. Puede ser menor o mayor. Un cuerpo más grande recibe `413 body_too_large`. El valor máximo depende de lo que contiene el cuerpo: un cuerpo JSON admite hasta 32MiB y un dovela.Upload hasta 1GiB. Un cuerpo JSON se detiene en 32 MiB porque la guarda de memoria no cuenta el valor en el que se decodifica, y ese valor puede ocupar varias veces el tamaño del texto.

Un límite por encima de `HTTP_MAX_BODY_BYTES` es una decisión sobre la memoria. La directiva lo pide, y el operador lo concede. El servidor arranca solo cuando su presupuesto de cuerpos es al menos el doble del límite. El presupuesto es `HTTP_BODY_MEMORY`, o un octavo del límite de memoria cuando esa variable no está definida (consulta [Memoria](#memoria)). Si no, el servidor se detiene al arrancar con uno de estos errores. El primero es para un servidor sin presupuesto, y el segundo para un presupuesto demasiado pequeño:

```
dovela: endpoint imports.create takes bodies of up to 209715200 bytes (//dovela:maxbody), more than HTTP_MAX_BODY_BYTES (1048576): that needs a body budget; set HTTP_BODY_MEMORY to 419430400 or more, or MEMORY_LIMIT
dovela: endpoint imports.create holds bodies of up to 209715200 bytes: the body budget must be at least twice that (419430400) and is 67108864 (an eighth of the memory limit); raise HTTP_BODY_MEMORY or MEMORY_LIMIT, or lower the limits of the endpoint
```

Esto se aplica en todos los entornos, incluidos el desarrollo y las pruebas. Define `HTTP_BODY_MEMORY`, o ejecuta el servicio con un límite de memoria suficiente. En una prueba, define el presupuesto en la configuración:

```go
s := dovela.DefaultSettings()
s.HTTP.BodyMemory = 512 << 20 // at least twice the largest //dovela:maxbody
```

Un límite por debajo de `HTTP_MAX_BODY_BYTES` no necesita presupuesto. `GRPC_MAX_MESSAGE_BYTES` limita un mensaje gRPC antes de que se aplique el límite del endpoint, y la directiva no lo aumenta ([Transportes](TRANSPORTS.md#grpc-grpcdovela)).

### Límite de solicitudes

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

`<n>` es la cantidad de solicitudes, de 1 a 1.000.000. `<window>` es `s`, `m` o `h`: un segundo, un minuto o una hora. `burst=` es cuántas solicitudes pueden llegar a la vez, de 1 a 1.000.000. Sin esa opción, la ráfaga es `<n>`. Una ráfaga completa debe volver a llenarse en 24 horas como máximo.

El límite es un token bucket, como los límites del servidor. No es una ventana fija. `5/m` acepta 5 solicitudes a la vez y después una cada 12 segundos. `10/h burst=2` acepta 2 solicitudes a la vez y después una cada 6 minutos. Por eso, un cliente que gasta su ráfaga y después usa cada token nuevo puede hacer hasta `burst` más `<n>` solicitudes en la primera ventana.

`by=` indica a quién se cuenta:

- **`by=ip`** cuenta la dirección del cliente, de la misma manera que el límite por IP del servidor. Es el valor por defecto en un endpoint público. El límite se comprueba antes de la autenticación, así que las solicitudes con credenciales incorrectas cuentan.
- **`by=caller`** cuenta al llamador autenticado. Es el valor por defecto en un endpoint que exige autenticación. Es un error en un endpoint público, que no tiene llamador. Todos los clientes que envían la misma clave de API son un solo llamador. Si tus clientes comparten una clave, usa `by=ip`.

Un endpoint lleva como máximo un límite de cada tipo. Detrás de un proxy, `by=ip` necesita que el proxy esté en `HTTP_TRUSTED_PROXIES`. Si no, todos los clientes comparten la dirección del proxy, y uno de ellos puede gastar el límite de los demás ([Detrás de un proxy inverso](CONFIGURATION.md#detrás-de-un-proxy-inverso)).

Una solicitud debe pasar los límites del servidor y los límites de su endpoint. Se comprueban en este orden: el límite por IP del servidor, el límite del endpoint por dirección, la autenticación, el límite por llamador del servidor y el límite del endpoint por llamador. Una solicitud que un límite rechaza cuenta en los límites que se comprobaron antes, y no en los que siguen. La respuesta es `429 rate_limited` con `Retry-After` en segundos.

El límite se aplica así en las demás partes del servidor:

- **Streams de eventos y WebSockets.** El límite cuenta los intentos de abrir la conexión. Los mensajes de un WebSocket no se cuentan.
- **Otros transportes.** Las llamadas gRPC cuentan como las solicitudes HTTP. Un mensaje, un trabajo o una llamada de `Server.Invoke` sin dirección de red cuenta solo en `by=caller`. Todos los mensajes de una ruta envían la misma credencial, así que son un solo llamador. El consumidor reintenta un mensaje que supera el límite sin esperar lo que indica `Retry-After`, y lo mueve a los mensajes muertos después de su último intento, lo que tarda unos 5 minutos con la configuración por defecto. No pongas un límite con una ventana larga en una operación que llama un consumidor ([Consumir](TRANSPORTS.md#consumir)).
- **Idempotencia.** Un reintento con la misma `Idempotency-Key` cuenta como una solicitud. Un `429` nunca se guarda como respuesta de la clave.
- **CORS.** Una solicitud preflight no cuenta en el límite de un endpoint. Cuenta en el límite por IP del servidor.
- **Consola de la documentación.** Las simulaciones no cuentan.
- **Réplicas.** Sin un limitador compartido, cada réplica cuenta por su lado, así que N réplicas permiten N veces el límite. Usa [`redisdovela`](#límites-compartidos-redisdovela) para un límite que deba cumplirse entre todas las réplicas.

En memoria, los límites de endpoint por dirección comparten una tabla de 100.000 clientes como máximo, y los límites por llamador comparten otra del mismo tamaño. Por eso, una avalancha de direcciones nunca hace que el servidor olvide a un llamador. Cuando una tabla está llena, un cliente nuevo ocupa el lugar de un cliente cuya cubeta ya se llenó, o del que se llenará primero entre unos pocos elegidos al azar. Un atacante con más direcciones de las que admite la tabla puede entonces hacer que el servidor olvide a un cliente que había gastado su límite, y ese cliente recibe una ráfaga nueva. Cuando esto ocurre, el servidor registra una advertencia como máximo una vez por minuto. Esto también cruza endpoints, porque comparten la tabla: una avalancha en un endpoint puede reiniciar los límites de otro. Los clientes que se cuentan en Redis no tienen este problema. Los clientes para los que no hubo lugar en Redis se cuentan en una tabla de 25.000 en la memoria de cada réplica, y sí lo tienen.

Un límite por dirección frena a un cliente que adivina contraseñas. No detiene a un atacante que prueba una cuenta desde muchas direcciones. La aplicación también debe limitar los intentos fallidos de cada cuenta.

`HTTP_ENDPOINT_RATE_LIMITS=false` desactiva todos los `//dovela:ratelimit`. Úsalo en entornos de prueba, donde un conjunto de pruebas puede iniciar sesión muchas veces en un minuto. En producción, el servidor registra entonces una advertencia al arrancar.

### Lo que cuesta un tiempo más largo o un cuerpo más grande

Una solicitud conserva su espacio en el presupuesto de cuerpos hasta que recibe su respuesta. Un cliente que deja de enviar o de leer conserva ese espacio, junto con una conexión y un lugar de `HTTP_MAX_IN_FLIGHT`. Con la configuración del servidor, los conserva durante 15 o 35 segundos como máximo. Con una directiva, puede conservarlos hasta una hora. Un stream de eventos que se abre con un cuerpo conserva el espacio de ese cuerpo mientras está abierto, hasta `HTTP_STREAM_MAX_DURATION`, porque su handler todavía tiene la entrada. Esto no depende de la directiva, pero `//dovela:maxbody` aumenta lo que retiene un stream. La autenticación no elimina este riesgo, porque cualquier titular de una credencial válida puede hacerlo.

Aquí se llama extendido a un endpoint cuyo límite de cuerpo supera `HTTP_MAX_BODY_BYTES`, cuyo `read=` supera `HTTP_READ_TIMEOUT`, o cuyo plazo de escritura supera `HTTP_WRITE_TIMEOUT`. Dovela limita de dos maneras lo que pueden retener los endpoints extendidos:

- **La mitad del presupuesto de cuerpos.** Las solicitudes de todos los endpoints extendidos toman en conjunto como máximo la mitad del presupuesto, para sus cuerpos y para los archivos con los que responden. Una solicitud a cualquier otro endpoint siempre encuentra la otra mitad libre de ellas. Hay una excepción, que es un archivo mayor que esa mitad. Ocupa toda la mitad, y el presupuesto cuenta su tamaño completo, como en cualquier otro endpoint, así que el presupuesto nunca se supera. Mientras ese archivo se escribe, los demás endpoints tienen menos de la mitad. Dos tipos de copias cuentan en el presupuesto completo y no en esa mitad: las copias comprimidas de las respuestas, que juntas ocupan como máximo un cuarto del presupuesto, y la copia de un archivo para una invocación con `Idempotency-Key`. `HTTP_MAX_FILE_BYTES` limita el tamaño de un archivo. En producción, el servidor registra una advertencia al arrancar cuando un endpoint extendido responde con archivos y `HTTP_MAX_FILE_BYTES` supera la mitad del presupuesto. Por ejemplo, un contenedor de 512 MiB tiene un presupuesto de 64 MiB, así que los endpoints extendidos comparten 32 MiB. Con `//dovela:maxbody 10MiB` y `read=10m`, tres subidas que se detienen llenan esa mitad durante diez minutos cada una. Con `//dovela:timeout 5m` en un endpoint que responde con archivos de 16 MiB, dos clientes que no leen la llenan durante cinco minutos. Durante ese tiempo, los demás endpoints extendidos responden `503 overloaded`, y todos los otros endpoints conservan 32 MiB. El servidor necesita un presupuesto de cuerpos para esto. Sin presupuesto, nada limita los cuerpos de ningún endpoint, como se describe en [Memoria](#memoria). Con presupuesto, el servidor arranca solo cuando el presupuesto es al menos el doble del cuerpo más grande que lee un endpoint extendido. Ese cuerpo es el `//dovela:maxbody` del endpoint, o `HTTP_MAX_BODY_BYTES` si no tiene uno. Cuando la [idempotencia](IDEMPOTENCY.md) está activada, esto incluye un endpoint `POST` o `PATCH` que no recibe cuerpo, porque el cuerpo de una solicitud con `Idempotency-Key` se lee. El error de arranque lo indica. Un presupuesto mayor lo resuelve, y también `//dovela:noidempotency` en ese endpoint.
- **Solicitudes por cliente.** `HTTP_MAX_IN_FLIGHT_PER_CLIENT` limita cuántas solicitudes mantiene un cliente al mismo tiempo (consulta [Límites de solicitudes](#límites-de-solicitudes)). En producción, el servidor registra una advertencia al arrancar cuando un endpoint es extendido y este límite está desactivado. Este límite no cuenta los streams de eventos. Los limita `HTTP_MAX_STREAMS_PER_CLIENT`, que por defecto es 100. En producción, el servidor también registra una advertencia cuando un stream de eventos tiene un límite de cuerpo más alto y los streams que puede abrir un cliente pueden llenar la mitad.

Los plazos del endpoint empiezan después de la autenticación. Un cliente sin credenciales nunca recibe los tiempos más largos en un endpoint protegido. En un endpoint público, todos los clientes los reciben. Por eso `dovela check` advierte (DOV118) sobre un endpoint público que da más de un minuto o admite cuerpos de más de 1 MiB. Exige autenticación en un endpoint así cuando puedas. Si no puedes, agrega un [`//dovela:ratelimit`](#límite-de-solicitudes), que limita con qué frecuencia puede hacerlo cada dirección. `dovela check` deja entonces de advertir.

## Timeouts

Cada solicitud tiene un límite de tiempo, haga lo que haga el handler. [Configuración](CONFIGURATION.md#variables-estándar) lista los valores y sus valores por defecto.

| Variable | Valor por defecto | Acota |
|---|---|---|
| `HTTP_READ_HEADER_TIMEOUT` | `5s` | La lectura de los encabezados de la solicitud. Una conexión que no envía nada se cierra cuando termina este tiempo. |
| `HTTP_READ_TIMEOUT` | `15s` | La lectura de toda la solicitud, incluido el cuerpo. |
| `HTTP_REQUEST_TIMEOUT` | `30s` | El handler. Esto incluye su contexto y cada consulta y llamada hecha con ese contexto. |
| `HTTP_WRITE_TIMEOUT` | `35s` | La escritura de la respuesta. Debe ser mayor que `HTTP_REQUEST_TIMEOUT`. |
| `HTTP_IDLE_TIMEOUT` | `60s` | El tiempo que se mantiene abierta una conexión keep-alive inactiva. |

`HTTP_REQUEST_TIMEOUT` empieza a contar después de la autenticación. Un verificador de tokens recibe su propio plazo, de la misma duración ([Autenticación](AUTHENTICATION.md#tu-propio-verificador)). Cuando vence el timeout, se cancela el contexto del handler. Un error causado por la cancelación se responde con `503 timeout` y el mensaje "The request took too long to complete.", sin `Retry-After`. Ese error es `context.DeadlineExceeded`, o una llamada cancelada de una solicitud cuyo tiempo se acabó. El handler no se detiene desde afuera. El código que ignora su contexto sigue ejecutándose, y `HTTP_WRITE_TIMEOUT` corta su respuesta. Pasa el contexto a cada consulta a la base de datos y a cada llamada de salida, como hacen el código generado y las integraciones del framework. Si tu código devuelve un fault por un timeout propio, como una llamada limitada por un plazo más corto, ese fault conserva su propio código.

`//dovela:timeout` cambia estos valores para un endpoint: el tiempo del handler y, con `read=` y `write=`, el tiempo para leer su cuerpo y para escribir su respuesta. `HTTP_READ_TIMEOUT` y `HTTP_WRITE_TIMEOUT` son entonces los valores por defecto de los demás endpoints. Consulta [Límites de un endpoint](#tiempo-máximo).

`HTTP_REQUEST_TIMEOUT` limita los streams de eventos y los WebSockets solo hasta que empiezan. Después se aplica `HTTP_STREAM_MAX_DURATION`, y cada mensaje de un WebSocket debe atenderse dentro de `HTTP_REQUEST_TIMEOUT` ([Tiempo real](REALTIME.md#límites-y-configuración)).

## Circuit breakers

Cuando una dependencia está caída, cada solicitud espera su timeout y luego falla. Mientras tanto, las llamadas se acumulan sobre la dependencia y retrasan su recuperación. Un circuit breaker detecta que las llamadas siguen fallando. Durante un tiempo, hace que fallen de inmediato.

Activa los circuit breakers en `dovela.json` y regenera el código:

```json
"resilience": { "breakers": true }
```

Los decoradores generados de los puertos de salida, que también registran spans, pasan entonces cada llamada por el breaker de su puerto. Esto se aplica a cada llamada que recibe un `context.Context` y devuelve un `error`. Nada más cambia en tu código. Sin este ajuste, el código generado no tiene breakers.

Un breaker funciona así:

1. **Cerrado.** Las llamadas pasan. Sus resultados se cuentan sobre una ventana deslizante (`BREAKER_WINDOW`).
2. **Abierto.** El breaker se abre cuando se hicieron al menos `BREAKER_MIN_CALLS` llamadas y falló al menos la proporción `BREAKER_FAILURE_RATIO` de ellas. Durante `BREAKER_OPEN_FOR`, las llamadas al puerto fallan de inmediato con `503 dependency_unavailable`, sin llegar a la dependencia. El encabezado `Retry-After` indica el tiempo restante, con un mínimo de 1 segundo.
3. **Medio abierto.** Después pasan `BREAKER_HALF_OPEN_CALLS` llamadas de prueba. Las demás llamadas siguen fallando de inmediato, con `Retry-After: 1`. Si las pruebas tienen éxito, el breaker se cierra. Si una prueba falla, el breaker se abre de nuevo. Una prueba que nunca informa su resultado, por ejemplo porque se abandonó su goroutine, no deja el breaker medio abierto para siempre. Después de otro `BREAKER_OPEN_FOR`, el breaker se abre de nuevo y más tarde deja pasar pruebas nuevas.

El error que devuelve el puerto decide si una llamada cuenta como fallo:

| Error | Cuenta como |
|---|---|
| `nil` | Éxito |
| Un fault que es una respuesta válida: `NotFound`, `Conflict`, `Invalid`, `Unprocessable`, `Forbidden`, `NotImplemented`… | Éxito, porque la dependencia respondió |
| Un error que no es un fault, `fault.Internal`, `fault.Unavailable` (como `database_unavailable` de `gormdovela`) o un plazo vencido | Fallo |
| `transaction_conflict`: un deadlock o un fallo de serialización que informan `gormdovela` o `sqldovela` | No se cuenta, porque la base de datos respondió |
| Una solicitud que el cliente canceló | No se cuenta |

Por ejemplo, mil errores `book_not_found` nunca abren un breaker. Una base de datos que rechaza conexiones sí lo abre.

| Variable | Valor por defecto | |
|---|---|---|
| `BREAKER_ENABLED` | `true` | `false` deja pasar todas las llamadas sin regenerar el código. |
| `BREAKER_FAILURE_RATIO` | `0.5` | Entre `0.01` y `1`. |
| `BREAKER_MIN_CALLS` | `20` | Cantidad de llamadas en la ventana antes de que se aplique la proporción. Esto evita que unos pocos errores en un servicio con poco tráfico abran el breaker. El mínimo es `1`. |
| `BREAKER_WINDOW` | `10s` | El mínimo es `1s`. |
| `BREAKER_OPEN_FOR` | `15s` | El mínimo es `1s`. |
| `BREAKER_HALF_OPEN_CALLS` | `3` | El mínimo es `1`. |

En código, estos ajustes son los campos de `Settings.Breakers`.

### Valores para un puerto

`BREAKER_PORTS` da valores propios a algunos puertos. Cada entrada es el nombre de un puerto y lo que cambia para él. Las entradas se separan con comas:

```sh
BREAKER_PORTS="PaymentGateway failure_ratio=0.3 min_calls=5 open_for=10s, Mailer enabled=false"
```

- Las claves son `enabled`, `failure_ratio`, `min_calls`, `window`, `open_for` y `half_open_calls`. Tienen los mismos límites que las variables de arriba. Una clave que la entrada no indica tiene el valor de su variable.
- El nombre de un puerto es el nombre de su interfaz sin el paquete: `BookRepository`, y no `ports.BookRepository`, que es como lo muestran la documentación y el manifiesto. Cuando varios puertos de la aplicación tienen el mismo nombre, escribe antes la ruta del paquete, con puntos: `internal.orders.ports.Store`. Estos son también los nombres que aparecen en `dovela.port` y en el log de un breaker. Un nombre que no es uno de estos registra una advertencia al arrancar, con la lista de nombres válidos en `outbound_ports`.
- Con `enabled=false`, el puerto no tiene breaker. Con `BREAKER_ENABLED=false` y `enabled=true` en una entrada, solo ese puerto tiene uno.
- Una entrada que no se puede leer impide el arranque, y el error indica su posición. Puede haber como máximo 64 entradas.

Hay un breaker por puerto y por réplica. Si se abre el breaker de `BookRepository`, las llamadas a `PaymentGateway` no se ven afectadas. Los breakers se guardan en el contexto de la solicitud. El trabajo que se ejecuta fuera de las solicitudes, como los trabajos y los consumidores, los comparte partiendo de `server.Context(ctx)`.

Cada cambio de estado se registra una vez. La apertura de un breaker se registra como advertencia. Las llamadas rechazadas mientras el breaker está abierto aparecen en el log de acceso como advertencias, no como errores. Con `contrib/oteldovela`, el contador `dovela.circuit.transitions` cuenta los cambios de estado por puerto y estado (`dovela.port`, `dovela.circuit.from`, `dovela.circuit.state`). El span de la llamada que causó un cambio de estado recibe un evento `circuit_breaker.state_change`. Tu propio observador recibe los cambios de estado a través de `Observer.CircuitChange`.

Con los breakers activados, la documentación y OpenAPI listan `503 dependency_unavailable` en cada endpoint cuyo flujo llama a un puerto de salida. Los handlers pueden identificar este error con `errors.Is(err, dovela.ErrDependencyUnavailable)`.

## Apagado ordenado

`Server.ListenAndServe`, que llama `Run`, atiende solicitudes hasta que recibe `SIGINT` o `SIGTERM`, o hasta que se cancela su contexto. Entonces registra `dovela: shutting down` y realiza estos pasos:

1. Deja de aceptar conexiones y cierra las conexiones inactivas.
2. Termina de inmediato los [streams de eventos](REALTIME.md). Cierra los WebSockets con el código `1001` después de responder el mensaje en curso, para que sus clientes se conecten a otra réplica.
3. Espera a las solicitudes en curso, durante `HTTP_SHUTDOWN_TIMEOUT` (`20s`) como máximo.
4. Detiene los demás transportes (gRPC, consumidores de mensajes) al mismo tiempo y dentro del mismo plazo.

Una segunda señal termina el proceso de inmediato. Cuando se alcanza el plazo, las conexiones que siguen ocupadas se cierran, lo que cancela sus solicitudes. Sus handlers tienen 3 segundos más para volver, y el servidor devuelve un error (`dovela: shutdown: …`). Si un transporte falla mientras atiende, todos los transportes se detienen de la misma forma, y el log muestra `dovela: shutting down after a failure`.

Después, `Run` llama a las funciones `OnStop`, como cerrar la base de datos o vaciar las trazas. Las llama en orden inverso al de registro, así nunca cierran algo que una solicitud todavía usa. Sus errores se registran como advertencias. El proceso termina con estado 1 cuando el servidor se detuvo con un error, y con estado 0 en caso contrario. Las claves de API revocadas se siguen actualizando hasta que el servidor se detiene, así que también se comprueban las solicitudes hechas durante el apagado.

El orquestador debe esperar más de lo que tarda el apagado. En Kubernetes, define `terminationGracePeriodSeconds` (30 por defecto) con un valor mayor que `HTTP_SHUTDOWN_TIMEOUT` más unos segundos. Un balanceador de carga puede seguir enviando conexiones nuevas durante un momento después de la señal. Una breve espera en `preStop` le da tiempo para quitar el pod primero.
