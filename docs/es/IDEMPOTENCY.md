# Claves de idempotencia

[English](../IDEMPOTENCY.md) · **Español**

Supón que un cliente envía `POST /orders` y no recibe respuesta, por un tiempo agotado, una conexión cortada o una falla del lado del cliente. El cliente no puede saber si el pedido se creó. Si reintenta, puede crear el pedido dos veces. Si no reintenta, el pedido puede perderse. Una clave de idempotencia resuelve este problema. El cliente le asigna un nombre a la solicitud, y el servidor ejecuta la solicitud una sola vez por cada nombre.

Dovela admite el encabezado `Idempotency-Key` en los endpoints `POST` y `PATCH`. Esta función está desactivada por defecto.

```sh
HTTP_IDEMPOTENCY=true      # lo activa
HTTP_IDEMPOTENCY_TTL=24h   # cuánto tiempo se repite una respuesta (al menos 1s)
```

Los settings construidos en código la activan de la misma manera, con los campos `HTTP.Idempotency` y `HTTP.IdempotencyTTL`. Para usar otro almacén, pásalo en código con `dovela.WithIdempotency(store, ttl)`, como hace `contrib/redisdovela`. Un almacén nil guarda las claves en memoria. Un ttl de `0` significa 24 horas, y un ttl negativo es un error. `GET`, `HEAD`, `PUT` y `DELETE` son idempotentes por definición, así que ignoran el encabezado. Los endpoints `POST` que devuelven un stream de eventos también lo ignoran, igual que los endpoints marcados con [`//dovela:noidempotency`](#endpoints-sin-claves-de-idempotencia).

## El contrato del cliente

1. Genera una clave nueva, como un UUID v4, para cada operación que deba ejecutarse una sola vez: `Idempotency-Key: 6f1c1c64-1b4e-4a53-9f0b-8b5a2f9e5d10`. Una clave tiene de 1 a 255 caracteres ASCII imprimibles (del espacio a `~`) y se envía en un único encabezado `Idempotency-Key`. Cualquier otro valor recibe `400 invalid_idempotency_key`.
2. Envía la solicitud con la clave. Si no recibes respuesta, o recibes un `5xx` distinto de `501` o un `429`, envía otra vez **la misma solicitud con la misma clave**.
3. Usa una clave nueva para cada operación nueva, aunque el cuerpo sea el mismo. Por ejemplo, dos pedidos del mismo libro necesitan dos claves.

El servidor responde de la siguiente manera:

| Situación | Respuesta |
|---|---|
| Primera solicitud con la clave | La operación se ejecuta, y su respuesta se guarda. |
| Misma clave, misma solicitud, después de que terminó | La respuesta guardada, con el mismo estado, el mismo cuerpo y encabezados como `Location` y `ETag`. Incluye `Idempotent-Replayed: true`. La operación no se ejecuta de nuevo. |
| Misma clave, misma solicitud, después de que el servidor se negó a enviar una respuesta demasiado grande para guardarla | `409 idempotency_response_unavailable`, con `Idempotent-Replayed: true`. La operación no se ejecuta de nuevo. Consulta [Límites](#límites). |
| Misma clave mientras la primera solicitud sigue en curso | `409 idempotency_in_progress` con `Retry-After: 1`. Reintenta después de ese tiempo. |
| Misma clave, solicitud distinta (cuerpo, ruta o query) | `422 idempotency_key_reused`. |
| Sin encabezado | La solicitud se ejecuta normalmente, cada vez. |

Cada clave se aplica a un llamador y a una operación. Si dos claves de API o dos sujetos de token envían la misma clave, o si la misma clave se envía a dos endpoints, el servidor las trata como dos solicitudes distintas. En los endpoints con `//dovela:security none`, los llamadores anónimos se identifican por la dirección del cliente. El alcance usa la dirección IPv4 o el prefijo `/64` de IPv6. `HTTP_RATE_LIMIT_IPV6_PREFIX` no lo cambia. Por eso, un cliente nunca recibe la respuesta guardada de otro cliente. Un reintento desde otra dirección, como un teléfono que pasó del Wi-Fi a los datos móviles, cuenta como una solicitud nueva. Por lo tanto, los endpoints cuyos reintentos deben funcionar aunque cambie la dirección necesitan autenticación. En cualquier caso, usa claves que nadie pueda adivinar, como UUID, porque los clientes detrás de un mismo NAT comparten dirección.

Las siguientes reglas deciden qué respuestas se guardan:

- **Éxitos y errores del cliente** (`2xx`, `3xx` y `4xx` salvo `429`) se guardan y se repiten. Si una solicitud falló la validación, un reintento falla de la misma manera. Corrige la solicitud y envíala con una clave nueva.
- **`5xx` y `429`** no se guardan. La clave se libera, y un reintento ejecuta la operación otra vez. Lo mismo ocurre cuando el handler entró en pánico o cuando el cliente se desconectó antes de la respuesta. Esto incluye `501`. No reintentes un `501`, porque el despliegue no ofrece la operación.
- **Respuestas grandes.** Un cuerpo de respuesta de más de 1 MiB se envía, pero no se guarda, y la clave se libera. Para las respuestas que no son `2xx`, el límite es de 64 KiB. `HTTP_IDEMPOTENCY_MAX_BYTES` cambia el primer límite (consulta [Límites](#límites)). Los errores son fáciles de provocar, y es aceptable que una solicitud rechazada se ejecute de nuevo.

Una respuesta repetida incluye `Content-Type`, `Content-Language`, `Content-Encoding`, `Content-Location`, `Location`, `ETag`, `Last-Modified`, `Link`, `Preference-Applied` y los encabezados que el endpoint documenta con `//dovela:header`. Nunca incluye `Set-Cookie`. Su `X-Request-ID` es el del reintento. Dentro de un documento de problema repetido, el `request_id` es el de la solicitud original.

Ten en cuenta estos puntos:

- **La respuesta se guarda tal como es.** Durante `HTTP_IDEMPOTENCY_TTL`, el almacén conserva el cuerpo completo, con cualquier token o dato personal que contenga. Un almacén compartido (Redis) debe protegerse como la base de datos. Usa `//dovela:noidempotency` en los endpoints cuya respuesta lleva una credencial.
- **Una clave constante congela el endpoint.** Un cliente que siempre envía la misma clave, como `Idempotency-Key: refresh`, recibe la primera respuesta guardada durante todo el TTL. Los llamadores anónimos detrás de la misma dirección la comparten.
- **Cookies.** En los endpoints que leen cookies con `cookie:"name"`, los valores de esas cookies forman parte de la clave, así que dos llamadores con cookies distintas nunca comparten una respuesta guardada. En los endpoints que leen toda la cabecera `Cookie` con `header:"Cookie"` (con cualquier combinación de mayúsculas y minúsculas, consulta DOV116), la cabecera completa forma parte de la clave: todos los campos `Cookie` de la solicitud, en orden. Dos llamadores cuyas cabeceras `Cookie` difieren en algo tampoco comparten nunca una respuesta guardada. Un reintento cuya cabecera `Cookie` cambió en algo, aunque sea otra cookie o el orden de las cookies, se ejecuta de nuevo. Enlaza cada cookie con `cookie:"name"` para que la clave cubra solo las cookies que lee el endpoint. Una repetición nunca lleva `Set-Cookie`. Por eso, un endpoint que fija una cookie necesita `//dovela:noidempotency`, o el cliente conserva una cookie vieja después de una repetición. Cuando `http.idempotency` está activado en `dovela.json`, `dovela check` advierte sobre un endpoint así (DOV704).
- **Cabeceras de credenciales.** En los endpoints con `//dovela:security none`, un parámetro de cabecera puede llevar la credencial del llamador, como un token de renovación. Para los llamadores anónimos, los valores de esos parámetros de cabecera forman parte de la clave, igual que las cookies. Un parámetro de cabecera cuenta como credencial cuando es `Authorization`, `Proxy-Authorization` o la cabecera de la clave de API (`security.api_key_header`), o cuando su nombre parece un secreto para el analizador, como `X-Refresh-Token`, `X-Auth-Token` o `X-Client-Secret`, o cuando nombra una sesión, como `X-Session` o `X-Session-Id`. Los demás parámetros de cabecera, como `X-Request-Id`, `User-Agent` o `X-CSRF-Token`, no forman parte de la clave, así que un reintento que los cambia sigue recibiendo la respuesta guardada. La clave de un llamador autenticado nunca cubre los parámetros de cabecera, porque el llamador ya está identificado.
- **Certificados de cliente.** Con [certificados de cliente](CONFIGURATION.md#certificados-de-cliente) (`HTTP_TLS_CLIENT_CA_FILE`), el certificado de la conexión forma parte de la clave de un llamador sin clave de API ni token. Dos titulares de certificados detrás de una misma dirección que eligen la misma clave nunca comparten una respuesta guardada. El navegador adjunta el certificado por sí solo, como hace con una cookie, así que la regla es la misma. La clave de un llamador autenticado no cambia, y tampoco la clave de una solicitud sin certificado.

Con CORS (`HTTP_CORS_ORIGINS`), los navegadores pueden enviar `Idempotency-Key` y leer `Idempotent-Replayed`.

## Dónde se ejecuta

La comprobación se ejecuta justo antes del handler. Se ejecuta después de la autenticación, porque la clave depende del llamador. También se ejecuta después de los límites de solicitudes y del límite de tamaño del cuerpo, así que un reintento cuenta en todos los límites de solicitudes, incluido el [límite de su endpoint](RESILIENCE.md#límite-de-solicitudes). Cuando una solicitud lleva clave, primero se lee su cuerpo completo, hasta `HTTP_MAX_BODY_BYTES` o el [límite de su endpoint](RESILIENCE.md#tamaño-del-cuerpo), para calcular su huella. Las solicitudes hechas con `Server.Invoke` (gRPC, consumidores…) también pasan por esta comprobación. En esas solicitudes, pasa la clave en `Call.Header`. Un cliente gRPC envía la clave como el metadato `idempotency-key` y recibe `idempotent-replayed` en la respuesta. Las simulaciones desde la documentación nunca usan claves de idempotencia.

La huella de una solicitud es el hash SHA-256 de su ruta, su query y su cuerpo. En una [subida de archivo](CONVENTIONS.md#subidas-de-archivos), también cubre el tipo de contenido y el nombre del archivo. Los mismos bytes enviados con otro tipo u otro nombre son entonces una solicitud distinta. Las claves se guardan como `<scope>:<digest>`, que tiene 64 caracteres. El scope es el hash SHA-256 del llamador solo, recortado a 16 dígitos hexadecimales. El digest es el hash SHA-256 del llamador, el método, la operación y la clave del cliente, recortado a 47 dígitos hexadecimales. En los endpoints que leen cookies, el digest también cubre los valores de esas cookies. En los endpoints que leen toda la cabecera `Cookie`, también cubre esa cabecera, y una cabecera ausente da un digest distinto del de una cabecera vacía. Para los llamadores anónimos, también cubre de la misma forma los parámetros de cabecera de credenciales del endpoint, y el certificado de cliente de la conexión cuando el servidor pide uno. El scope nunca cubre cookies ni cabeceras, porque un cliente las elige libremente. En los endpoints que no leen ninguna cookie y no tienen parámetros de cabecera de credenciales, la clave es la misma que en las versiones anteriores, así que las réplicas de ambas versiones que comparten un almacén siguen encontrando las claves de las otras. El almacén no guarda credenciales ni las propias claves.

Una clave se reserva durante el tiempo límite de escritura (`HTTP_WRITE_TIMEOUT`, 35 segundos por defecto), o durante `HTTP_IDEMPOTENCY_TTL` si es más corto. En un endpoint cuyo `//dovela:timeout` fija o mueve el plazo de escritura, la reserva dura ese plazo, para que ninguna solicitud dure más que su reserva ([Límites de un endpoint](RESILIENCE.md#tiempo-máximo)). Una reserva nunca termina antes del tiempo que tiene el handler, que es `HTTP_REQUEST_TIMEOUT` o el `//dovela:timeout` del endpoint, aunque `HTTP_IDEMPOTENCY_TTL` sea más corto. De lo contrario, un reintento podría ejecutar el handler otra vez mientras la primera solicitud sigue en curso. Cuando la solicitud termina, la respuesta guardada reemplaza la reserva y se conserva durante `HTTP_IDEMPOTENCY_TTL`.

## Almacenes

**En memoria** es el almacén predeterminado, y es adecuado para una sola réplica. Su tamaño está acotado, así que una avalancha de claves no puede agotar la memoria. Guarda como máximo 10 000 claves y 64 MiB de respuestas guardadas. `dovela.NewMemoryIdempotencyStore(maxEntries, maxBytes)` cambia estos límites, y un valor de `0` conserva el predeterminado. El espacio se reparte de forma justa entre los llamadores. Cuando se alcanza un límite, el almacén elimina la respuesta terminada más antigua del llamador que más espacio ocupa. Por eso, un llamador (o un cliente anónimo) que inunda el almacén pierde sus propias respuestas, y se conservan las de los demás llamadores. Una solicitud en curso nunca se elimina, porque entonces un reintento la ejecutaría una segunda vez. Cada llamador puede tener como máximo una décima parte de `maxEntries` en curso. Cuando un llamador alcanza ese límite, o cuando las solicitudes en curso llenan el almacén, las solicitudes nuevas con clave reciben `503 dependency_unavailable` hasta que algunas terminen, y se registra una advertencia. Muchos llamadores que actúan al mismo tiempo, como un atacante con muchas direcciones, todavía pueden desplazar las respuestas de los demás llamadores, empezando por las más antiguas. Los límites de memoria no pueden impedirlo. Las claves se pierden cuando el proceso se reinicia.

**Redis o Valkey** (`contrib/redisdovela`) comparte las claves entre réplicas, así que un reintento que llega a otra réplica se sigue reconociendo. `redisdovela.Setup` usa este almacén cuando `HTTP_IDEMPOTENCY` está activada, con el mismo TTL. Las claves empiezan con `REDIS_IDEMPOTENCY_PREFIX` (por defecto `dovela:idempotency:`) y expiran automáticamente. Cada paso es un único viaje de ida y vuelta atómico, limitado por `REDIS_TIMEOUT`. Por ejemplo, una reserva es un `SET NX`. Solo la solicitud que tiene una reserva puede completarla o liberarla. Mientras Redis falla, una solicitud con clave recibe `503 dependency_unavailable`, para que nunca corra el riesgo de ejecutarse dos veces. Las solicitudes sin clave no necesitan Redis. El primer fallo se registra una vez. Después, los fallos se registran como máximo una vez por minuto, junto con la cantidad de fallos que no se registraron en ese intervalo. El fin de la caída se registra una vez. `redisdovela.NewIdempotencyStore(client, prefix, timeout)` construye el almacén para `dovela.WithIdempotency` sin `Setup`.

**Tu propio almacén** debe implementar `dovela.IdempotencyStore`:

```go
type IdempotencyStore interface {
	Begin(ctx context.Context, key string, claim IdempotencyEntry, lockTTL time.Duration) (existing IdempotencyEntry, claimed bool, err error)
	Complete(ctx context.Context, key string, entry IdempotencyEntry, ttl time.Duration) error
	Release(ctx context.Context, key, owner string) error
}
```

`Begin` debe reservar la clave de forma atómica, es decir, escribirla solo si no existe. Si la clave ya está tomada, `Begin` devuelve lo que contiene la clave. Puede ser una solicitud todavía en curso (`Response` nil) o una solicitud terminada. `Complete` y `Release` actúan solo mientras la reserva de `entry.Owner` (u `owner`) siga teniendo la clave. Una reserva expira después de `lockTTL`, así que una réplica que falla a mitad de una solicitud no bloquea la clave por mucho tiempo. El almacén debe ser seguro para uso concurrente. Si `Begin` devuelve un error, el servidor responde `503 dependency_unavailable` con `Retry-After: 1`. Si `Complete` o `Release` devuelven un error, el error se registra en el log y la respuesta se envía de todos modos.

## Endpoints sin claves de idempotencia

Marca un handler `POST` o `PATCH` con `//dovela:noidempotency` cuando una repetición sería incorrecta, por ejemplo una renovación que rota una cookie. En un endpoint así, el encabezado `Idempotency-Key` se ignora, como en `GET` y `PUT`, y cada solicitud se ejecuta. Tampoco se rechaza una clave inválida. La directiva acepta un motivo opcional después de su nombre. En otros métodos no tiene efecto, y `dovela check` informa una advertencia (DOV100). La UI de documentación muestra el endpoint como *Ignora Idempotency-Key*.

```go
// Refresh renueva la sesión.
//
//dovela:route POST /api/v1/auth/refresh
//dovela:noidempotency una repetición no llevaría la cookie nueva
func (h *AuthHandler) Refresh(ctx context.Context, in RefreshInput) (dovela.Response[Tokens], error)
```

## En la documentación y en OpenAPI

`HTTP_IDEMPOTENCY` se lee cuando el servicio arranca, pero la documentación y el documento OpenAPI se generan al compilar. Para describir el encabezado en ellos, define este campo en `dovela.json`:

```json
"http": { "idempotency": true }
```

Con este campo, cada endpoint `POST` y `PATCH` que acepta el encabezado documenta lo siguiente:

- Un parámetro de encabezado `Idempotency-Key` opcional, con 1 a 255 caracteres ASCII imprimibles.
- El encabezado de respuesta `Idempotent-Replayed`, en las respuestas que pueden repetirse. Son todas salvo `429` y `5xx`.
- Los errores `400 invalid_idempotency_key`, `409 idempotency_in_progress` (con `Retry-After`), `422 idempotency_key_reused` y `503 dependency_unavailable`. El último es la respuesta cuando el almacén falla o está lleno.

Los endpoints que responden con un archivo se incluyen, porque sus respuestas también se guardan. Los endpoints con `//dovela:noidempotency`, los streams de eventos y los WebSockets no se incluyen. La UI de documentación muestra estos endpoints como *Acepta Idempotency-Key*, y su consola tiene un campo para la clave. Las simulaciones ignoran ese campo.

El campo solo cambia la documentación. No activa la función. Mantenlo de acuerdo con `HTTP_IDEMPOTENCY` en el despliegue. Si no, la documentación describe un encabezado que el servicio ignora, u omite un encabezado que acepta. El servicio registra una advertencia al iniciar en ambos casos. La segunda advertencia requiere código generado con v1.2.0 o posterior. El campo está desactivado por defecto, así que los proyectos existentes obtienen la misma documentación y el mismo documento OpenAPI.

## Límites

- Una operación que tarda más que la reserva (el tiempo límite de escritura, 35 segundos por defecto) podría ejecutarse de nuevo si llega un reintento después de que la reserva expiró. Los handlers están limitados por el tiempo límite de la solicitud, que es menor. En un endpoint con `//dovela:timeout`, la reserva sigue el plazo de escritura del endpoint. Un `write=` menor que `HTTP_WRITE_TIMEOUT` hace que la reserva sea más corta que en otros endpoints. Un handler que sigue trabajando después de que su contexto terminó puede entonces ejecutarse de nuevo antes. Haz que todos los handlers se detengan cuando su contexto termina.
- La garantía cubre lo que el handler hace dentro de una solicitud. Algunos efectos secundarios empiezan en el handler y continúan después de que termina, como un mensaje publicado después de la respuesta. Debes hacer idempotentes esos efectos secundarios por tu cuenta, por ejemplo con el outbox de `messaging`.
- Un endpoint `POST` o `PATCH` que responde con un [archivo](CONVENTIONS.md#archivos) sigue las mismas reglas. Un archivo que supera el límite de las respuestas guardadas (1 MiB por defecto) se envía pero no se guarda, así que un reintento vuelve a ejecutar la operación. Un archivo guardado se reproduce con su `Content-Type`, su `Content-Disposition` y, para un tipo activo, su `Content-Security-Policy` con sandbox y su `X-Frame-Options`. El almacén guarda entonces una copia del archivo hasta que la clave expira. Para archivos con datos personales, considera `//dovela:noidempotency`.
- Un endpoint `POST` o `PATCH` que recibe una [subida de archivo](CONVENTIONS.md#subidas-de-archivos) sigue las mismas reglas. El archivo se lee completo, dentro de `HTTP_MAX_BODY_BYTES` o del `//dovela:maxbody` del endpoint, antes de reservar la clave. Solo se guarda su huella, nunca sus bytes. Una solicitud cuyo `Content-Type` no se acepta recibe `415 unsupported_upload_type` antes de la reserva. Un archivo vacío recibe `400 body_required`, y un archivo demasiado grande o demasiado lento recibe `413 body_too_large` o `400 body_timeout`, también antes de la reserva. En estos casos la clave queda libre para un reintento corregido. En un endpoint que recibe JSON, un cuerpo vacío se guarda como cualquier otro `4xx`.
- El cuerpo de una solicitud `POST` o `PATCH` con clave se lee completo, dentro de `HTTP_MAX_BODY_BYTES`, también en un endpoint que no recibe cuerpo. Forma parte de la huella. En un endpoint con [plazos más largos](RESILIENCE.md#lo-que-cuesta-un-tiempo-más-largo-o-un-cuerpo-más-grande), el presupuesto de cuerpos debe tener por eso espacio para dos cuerpos de ese tamaño, o el servidor no arranca.
- Detrás de un proxy, lístalo en `HTTP_TRUSTED_PROXIES`. Si no, cada llamador anónimo tiene la dirección del proxy y comparte un único scope de claves (consulta [Detrás de un proxy inverso](CONFIGURATION.md#detrás-de-un-proxy-inverso)).
- **El tamaño de las respuestas guardadas.** `HTTP_IDEMPOTENCY_MAX_BYTES` define la respuesta más grande que se guarda, de 1024 bytes a 16 MiB. El valor predeterminado es 1 MiB. Las respuestas que no son `2xx` conservan su límite de 64 KiB, o el valor cuando es menor.
  - Mientras una solicitud se ejecuta, el servidor conserva una copia de su respuesta para el almacén. Hasta 1 MiB, esta copia no se cuenta. Con una respuesta más grande, la solicitud conserva dos copias hasta que la respuesta se guarda: la copia que registra y la copia que recibe el almacén. Las dos ocupan espacio en `HTTP_BODY_MEMORY`, como máximo el doble de `HTTP_IDEMPOTENCY_MAX_BYTES` por solicitud. Si en ese momento no hay espacio, la respuesta se envía y no se guarda, como una respuesta que supera el límite.
  - Por este motivo, un valor mayor que 1 MiB necesita una cota de cuerpos de solicitud de al menos el doble del valor. La cota es `HTTP_BODY_MEMORY`, definida por ti o por la [protección de memoria](RESILIENCE.md#memoria). Sin ella, el servicio no inicia, y el error nombra el valor que hay que definir.
  - El almacén en memoria conserva sus propios límites. Un almacén compartido como `contrib/redisdovela` no tiene un tope propio, así que un llamador puede guardar hasta ese tamaño bajo cada clave durante todo el TTL. Dimensiona el almacén para la cantidad de claves de un TTL multiplicada por `HTTP_IDEMPOTENCY_MAX_BYTES`. El servicio registra una advertencia al iniciar cuando el valor supera 1 MiB con un almacén así.
- **Una respuesta que el servidor se niega a enviar.** Con `HTTP_MAX_RESPONSE_BYTES` o `HTTP_RESPONSE_BUDGET` (consulta [Resiliencia](RESILIENCE.md#memoria)), el servidor puede negarse a enviar la respuesta de una operación que ya se ejecutó. La solicitud recibe `500` o `503`. Un reintento con la misma clave no ejecuta la operación otra vez, con una excepción que aparece al final.
  - Una respuesta dentro de los límites de las respuestas guardadas se conserva como el resultado de la clave. El servidor conserva los bytes que ya tiene, sin copia, así que no necesita espacio en `HTTP_BODY_MEMORY` para ellos. El reintento recibe la respuesta guardada cuando el servidor puede enviarla. Después de un rechazo por memoria, este es el caso habitual. Después de un rechazo por `HTTP_MAX_RESPONSE_BYTES`, el reintento recibe `500` otra vez.
  - Una respuesta `2xx` que supera `HTTP_IDEMPOTENCY_MAX_BYTES` no se puede guardar. La clave conserva un registro pequeño en su lugar hasta que vence. Cada reintento recibe `409 idempotency_response_unavailable` con `Idempotent-Replayed: true`. El error dice que la solicitud se completó y que no se ejecutó de nuevo, así que el cliente debe leer el resultado de otra forma, por ejemplo con un `GET`. El servicio registra una advertencia con la ruta y el ID de la solicitud cada vez que guarda un registro así. La documentación y OpenAPI no listan este código, porque depende de ajustes del despliegue.
  - La excepción es una respuesta que nunca se guarda: `429`, `5xx`, u otra respuesta que no es `2xx` con un cuerpo de más de 64 KiB. Tampoco se conserva cuando se rechaza, y un reintento ejecuta la operación otra vez, igual que cuando esa respuesta se envía.
  - Una respuesta que supera `HTTP_IDEMPOTENCY_MAX_BYTES` y que el servidor envía no se guarda, así que un reintento ejecuta la operación otra vez. Con `HTTP_MAX_RESPONSE_BYTES` igual o menor que `HTTP_IDEMPOTENCY_MAX_BYTES`, toda respuesta que se envía también se guarda.
- **Compresión.** Una respuesta se guarda como la escribió el handler. Con `HTTP_COMPRESSION`, cada solicitud, la primera o un reintento, la recibe comprimida o no según su propio `Accept-Encoding` (consulta [Compresión](CONFIGURATION.md#compresión)).
