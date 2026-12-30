# Reglas

[English](../RULES.md) · **Español**

Los comandos `dovela generate` y `dovela check` aplican estas reglas. Los comandos `dovela openapi`, `dovela asyncapi`, `dovela diagram` y `dovela build` también las ejecutan. DOV140 solo la informan los comandos que generan código: `dovela generate`, `dovela check` y `dovela build`. Un **error** hace fallar el comando. Una **advertencia** se muestra, pero el comando no falla. Los IDs de las reglas son estables y nunca se reutilizan. Para mostrar esta lista, ejecuta `go tool dovela rules`.

Los diagnósticos usan el mismo formato que los errores del compilador, por lo que los editores y las herramientas de CI pueden marcar la línea correcta. Cada diagnóstico indica su gravedad, su regla y el problema. La mayoría también incluye una pista:

```
internal/adapters/store/books.go:41:9: error DOV500: (*example.com/bookstore/internal/adapters/store.BookStore).FindByID queries the database without the request context's transaction
	hint: start every query with gormdovela.Conn(ctx, r.db) so it joins the request's unit of work
```

Cuando hay errores, el comando muestra la cantidad de errores y advertencias y termina con el estado 1. El código solo se genera cuando no hay errores.

| Regla | Título | Gravedad | Se silencia con |
|---|---|---|---|
| DOV001 | Archivo de proyecto inválido | error | |
| DOV002 | El paquete no compila | error | |
| DOV003 | Capa vacía | error | |
| DOV004 | Paquete en varias capas | error | |
| DOV005 | Archivo excluido por restricciones de build | advertencia | |
| DOV010 | Importación prohibida | error | |
| DOV100 | Directiva mal formada | error, o advertencia en algunos casos | |
| DOV101 | Firma de handler inválida | error | |
| DOV102 | Método de handler sin ruta | error | `//dovela:ignore` |
| DOV103 | Ruta duplicada | error, o advertencia en algunos casos | |
| DOV104 | ID de endpoint duplicado | error | |
| DOV105 | Parámetros de path que no coinciden | error, o advertencia en algunos casos | |
| DOV106 | Campo de entrada inválido | error, o advertencia en algunos casos | |
| DOV107 | Regla de validación inválida | error, o advertencia en algunos casos | |
| DOV108 | Falta documentación | error | `rules.allowUndocumented` (la convierte en advertencia) |
| DOV109 | Cuerpo no permitido | error | |
| DOV111 | Tipo de salida inválido | error | |
| DOV112 | Ruta reservada | error | |
| DOV113 | Respuesta de archivo no válida | error, o advertencia en algunos casos | |
| DOV114 | Salida que JSON no puede llevar | advertencia | |
| DOV115 | Cabecera que fija Dovela | advertencia | |
| DOV116 | Cabecera Cookie como entrada | advertencia | |
| DOV117 | Subida no válida | error, o advertencia en algunos casos | |
| DOV118 | Límite de endpoint no válido | error, o advertencia en algunos casos | |
| DOV119 | Límite de solicitudes no válido | error | |
| DOV140 | Tipo que el código generado no puede usar | error | |
| DOV141 | Tipo de respuesta que también se lee de las solicitudes | advertencia | |
| DOV142 | Directiva de descripción de la API no válida | error, o advertencia en un tipo o fuera de una función | |
| DOV200 | Puerto sin implementación | error | |
| DOV201 | Implementación ambigua | error | |
| DOV202 | Puerto no admitido | error | |
| DOV300 | Falta el constructor | error | |
| DOV301 | Dependencia ambigua | error | `//dovela:primary` en un constructor |
| DOV302 | Ciclo de dependencias | error | |
| DOV303 | Constructor inválido | error | |
| DOV304 | Dependencia no admitida | error | |
| DOV305 | Valor de dependencia compartido | advertencia | |
| DOV400 | Declaración de error inválida | error, o advertencia en algunos casos | |
| DOV401 | Código de error duplicado | error, o advertencia en algunos casos | |
| DOV402 | Código de error no constante | advertencia | |
| DOV403 | Llamada no seguida | advertencia | `//dovela:returns` |
| DOV404 | Error no alcanzado | advertencia | `//dovela:unreached` |
| DOV405 | Extensión de error inválida | error | |
| DOV500 | Unidad de trabajo eludida | error | `simulation.disabled` (desactiva la comprobación) |
| DOV501 | Base de datos consultada fuera de la capa de salida | advertencia | `simulation.disabled` (desactiva la comprobación) |
| DOV502 | Handle de base de datos que la unidad de trabajo no cubre | advertencia | `simulation.disabled` (desactiva la comprobación) |
| DOV600 | Símbolo exportado sin documentar | advertencia | |
| DOV700 | Autorización a nivel de objeto sin comprobar | advertencia | `//dovela:shared` |
| DOV701 | SQL construido a partir de texto | advertencia | `//dovela:trustedsql` |
| DOV702 | Secreto en una respuesta | advertencia | `//dovela:public` |
| DOV703 | Secreto en un log | advertencia | `//dovela:logsafe` |
| DOV704 | Cookie fijada en un endpoint idempotente | advertencia | `//dovela:noidempotency` |
| DOV705 | Endpoint con cookie abierto a solicitudes de otros sitios | advertencia | `//dovela:csrfsafe` |
| DOV706 | Texto de un error enviado al cliente | advertencia | `//dovela:public` |

## Proyecto

**DOV001 — Archivo de proyecto inválido.** El archivo `dovela.json` no existe o está mal formado, o tiene campos desconocidos o valores inválidos. El mensaje indica el campo. [CONVENTIONS.md](CONVENTIONS.md#dovelajson) enumera los valores aceptados.

**DOV002 — El paquete no compila.** Un paquete de una capa no se pudo cargar o no pasó la comprobación de tipos. Corrige primero el error del compilador. El analizador solo lee código que compila. Algunos mensajes traen una sugerencia. Un tipo genérico usado sin sus argumentos de tipo, como en `type Page = page.Result`, necesita un alias genérico: `type Page[T any] = page.Result[T]`. Cuando un paquete no se puede importar, el mensaje da el motivo, por ejemplo un requisito de módulo que falta.

**DOV003 — Capa vacía.** Un patrón de `layers` no coincide con ningún paquete. Corrige la ruta o crea el paquete.

**DOV004 — Paquete en varias capas.** Un paquete coincide con los patrones de dos capas. Cada paquete debe pertenecer a una sola capa.

**DOV005 — Archivo excluido por restricciones de build** (advertencia). Un archivo Go de un paquete de una capa queda fuera del build, por lo que el analizador no lo lee. El archivo queda excluido por una línea `//go:build` o por un nombre propio de un sistema operativo o de una arquitectura, como `store_windows.go`. Consulta [Restricciones de build](#restricciones-de-build). Los archivos de prueba y los programas marcados con `//go:build ignore` no se informan.

## Arquitectura

**DOV010 — Importación prohibida.** Un paquete importa una capa de la que no debe depender. La regla también se aplica cuando un paquete importa el paquete generado, que solo puede importar la raíz de composición (`main`). [CONVENTIONS.md](CONVENTIONS.md#capas-e-importaciones) enumera las direcciones permitidas. Para corregir el error, mueve el código a la capa correcta o depende de un puerto en lugar de un adaptador concreto. La regla también sigue las importaciones a través de paquetes del módulo que no pertenecen a ninguna capa. Por ejemplo, si `internal/rest` importa `internal/shared`, e `internal/shared` importa el adaptador de salida `internal/store`, la regla informa la importación de `internal/shared`.

## Endpoints

**DOV100 — Directiva mal formada.** Un comentario `//dovela:` tiene un nombre desconocido o argumentos inválidos. Algunos ejemplos son `//dovela:status 302`, `//dovela:rout` y `//dovela:response 404`, que es inválido porque los errores se documentan a partir de los valores de `fault`. Otro ejemplo es `//dovela:header` en un handler que no devuelve `dovela.Response`. Los argumentos de las directivas que se enumeran en DOV142 se informan con esa regla. Los argumentos son inválidos en estos casos:

- Una ruta no tiene la forma `METHOD /path`, donde el método es uno de `GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD` u `OPTIONS`.
- El path de una ruta contiene espacios, `?` o `#`, un comodín que no ocupa un segmento entero, un comodín `{name...}` que no es el último segmento, o un nombre de comodín que no es un identificador.
- `net/http` rechaza la ruta. Esto ocurre cuando un comodín aparece dos veces (`/a/{id}/b/{id}`), o cuando un segmento está vacío o es `.` o `..`.
- El valor de seguridad no es `apikey`, `bearer`, `apikey bearer` ni `none`.
- Un alcance está vacío, no es ASCII imprimible, o contiene espacios, comillas o barras invertidas. Un alcance también es inválido si tiene más de 128 caracteres o si está en un endpoint con seguridad `none`.
- El estado de `//dovela:status` no es 2xx. El estado de `//dovela:response` no es 2xx ni 3xx, es el estado por defecto o está declarado dos veces.
- Un nombre de cabecera no es un nombre de cabecera HTTP válido, o está declarado dos veces.
- Un ID no está formado por palabras en minúsculas separadas por puntos, como `books.create`.
- Una etiqueta no es un nombre corto. Un nombre corto es una letra seguida de hasta 40 letras, dígitos, espacios, `_` o `-`.

Un nombre desconocido en una sentencia, un campo o un tipo produce una advertencia. Un `//dovela:returns` que nombra un código que no tiene ningún error de la aplicación también produce una advertencia. Un segundo `//dovela:route` en el mismo método también produce una advertencia. En ese caso, solo cuenta la última ruta. `//dovela:noidempotency` en un endpoint que no es `POST` ni `PATCH` también produce una advertencia, porque allí no tiene efecto.

**DOV101 — Firma de handler inválida.** El handler no tiene la forma `func(ctx context.Context[, in In]) ([Out, ]error)`, o su entrada no es un tipo struct con nombre pasado por valor. Un handler que devuelve `live.Events[T]` tiene dos requisitos más. Debe tener una ruta `GET` o `POST`, y no debe tener un `//dovela:status` distinto de 200, porque un [stream de eventos](REALTIME.md) siempre responde `200`. Un handler que devuelve `live.Socket[In, Out]` es un [WebSocket](REALTIME.md#websockets). Necesita una ruta `GET`, ningún `//dovela:status` y un tipo struct exportado como `In`.

**DOV102 — Método de handler sin ruta.** Un método exportado de un tipo que tiene rutas parece un handler, porque su primer parámetro es `context.Context`. Sin embargo, no tiene `//dovela:route`. Agrega la ruta o marca el método con `//dovela:ignore`.

**DOV103 — Ruta duplicada.** Dos endpoints tienen el mismo método y el mismo path. La regla también se aplica cuando dos patrones coinciden con las mismas solicitudes y ninguno es más específico. Algunos ejemplos son `GET /items/{id}` y `GET /items/{name}`, o `GET /a/{x}/b` y `GET /a/c/{y}`. `net/http` se niega a registrar esos pares. El par `GET /items/{id}` y `GET /items/search` es válido, porque tiene prioridad el patrón más específico. Dos rutas que solo difieren en `{$}`, o solo en los `...` de un comodín con el mismo nombre, también son un error, porque OpenAPI no puede distinguirlas. Un ejemplo es `GET /files/{path}` y `GET /files/{path...}`. Dos rutas que solo difieren en el nombre o el tipo de un comodín, como `GET /files/{id}` y `GET /files/{path...}`, funcionan correctamente. Sin embargo, OpenAPI las trata como un solo path, por lo que la regla informa una advertencia.

**DOV104 — ID de endpoint duplicado.** Dos endpoints tienen el mismo ID. Esto suele ocurrir a causa de `//dovela:id`.

**DOV105 — Parámetros de path que no coinciden.** Un `{param}` de la ruta no tiene un campo de entrada con la etiqueta `path:"param"`, o un campo así nombra un parámetro que no está en la ruta. La regla también informa un handler sin entrada cuando su ruta tiene parámetros. Si esa ruta termina en `{$}`, el informe es una advertencia. Un campo `path` que nombra un parámetro de la ruta y que DOV106 o DOV107 rechaza se informa solo con esa regla: su parámetro no cuenta además como faltante.

**DOV106 — Campo de entrada inválido.** Un campo de entrada tiene uno de estos problemas:

- Tiene una etiqueta de enlace pero no es exportado, o está oculto o promovido desde más de una struct incrustada.
- No tiene etiqueta de enlace, o tiene más de una.
- Su nombre de parámetro está vacío o es inválido. El nombre de una cookie debe ser un token: letras, dígitos y ``!#$%&'*+-.^_`|~``. Un nombre de query puede contener `.`, `[` y `]` después de su primer carácter.
- Su etiqueta tiene una opción desconocida o repetida, o que no corresponde al campo. `comma` se aplica a los slices de query, y `date` se aplica a `time.Time` en las etiquetas `path`, `query` y `cookie`.
- Su origen no admite su tipo (consulta [Entrada](CONVENTIONS.md#entrada)), o su tipo de elemento no es exportado. En un tipo con `UnmarshalText`, esto incluye sus argumentos de tipo.
- Es una lista con `comma`, una lista de cabecera o un slice de tipos con `UnmarshalText`, y no tiene `max` ni `len`.
- Es una lista con `comma` o una lista de cabecera de bytes, o de un tipo basado en un número o en un booleano que se codifica a sí mismo (`MarshalText`, `MarshalJSON`), como `slog.Level`. Los documentos describen estos tipos como cadenas, no como la lista que leería el endpoint.
- Enlaza un parámetro que otro campo ya enlaza.
- Fija un valor por defecto en un puntero, en un campo de path o en un tipo con `UnmarshalText`. O fija un valor por defecto que no se puede interpretar como el tipo del campo. En una lista con `comma` y en una lista de cabecera, el valor por defecto también debe tener una cantidad de elementos que el `min`, el `max` y el `len` de la lista acepten. El ejemplo de un campo con `date` también debe ser una fecha.
- Su valor por defecto no cumple sus propias reglas, en una etiqueta `validate` que usa una regla de la v1.3.0, como `default:"0" validate:"gt=0"`. Es una advertencia: toda solicitud sin el parámetro se rechaza. Una etiqueta anterior no se comprueba en esto.
- Es un cuerpo que no se puede decodificar desde JSON, o es un segundo campo de cuerpo.

Esta regla también informa el tipo de los mensajes de un WebSocket cuando ese tipo no se puede decodificar desde JSON.

Una etiqueta `cookie` en un campo que también tiene otra etiqueta de enlace, en un campo no exportado, en una struct incrustada o en un campo oculto produce una advertencia, y la etiqueta se ignora. Antes de v1.1.0, la etiqueta no enlazaba nada, así que ese código conserva su significado.

Una etiqueta `header` cuyo nombre no es un nombre de cabecera válido, como `header:"X-Day,date"`, también produce una advertencia. Las etiquetas `header` no llevan opciones, así que toda la etiqueta es el nombre, y ninguna solicitud HTTP puede llevar una cabecera así. El campo sigue enlazando ese nombre, como antes de v1.3.0.

**DOV107 — Regla de validación inválida.** Una etiqueta `validate` usa una regla desconocida, o una regla que no corresponde al tipo del campo, como `email` en un `int`. Algunas reglas se aceptan pero nunca se comprueban, y estas producen una advertencia. Esto ocurre en dos casos. El primer caso es una regla que no corresponde, ubicada en el propio campo del cuerpo o dentro de una lista con nombre (`type Items []Item`). El segundo caso es una regla en un campo de una struct no exportada incrustada, cuando el tipo exterior tiene otro campo o método con el mismo nombre en Go. Un parámetro de un tipo con `UnmarshalText` solo admite `required`, y cualquier otra regla en él es un error. Una etiqueta que usa una regla de la v1.3.0 (`each`, `gt`, `lt`, `uuid`, `date`, `ip`, `ipv4`, `ipv6`, `hostname`, `alpha`, `alnum`, `unique`, `maxutf16`) se comprueba completa, y cada problema en ella es un error, nunca una advertencia. Esto incluye `each` sin una regla después, `each` en un valor que no es una lista ni un mapa, una regla que no corresponde al campo o al elemento, `unique` en una lista sin `max` ni `len`, y una regla distinta de `required` en un tipo que escribe su propio JSON y no se basa en una cadena. Un tipo que solo se envía no se comprueba: allí una etiqueta así no tiene efecto. Consulta [VALIDATION.md](VALIDATION.md).

**DOV108 — Falta documentación.** Un endpoint, un puerto o un método de puerto no tiene comentario de documentación. Estos comentarios se convierten en la documentación de tu API. Para convertir este error en una advertencia, activa `rules.allowUndocumented`. Cuando un puerto obtiene un método al incrustar otra interfaz, el método toma su comentario de documentación de esa interfaz. La falta del comentario se informa allí, una sola vez. Los métodos de interfaces de otros paquetes, como `io.Reader`, no se comprueban, porque su documentación pertenece a esos paquetes.

**DOV109 — Cuerpo no permitido.** Los endpoints `GET`, `HEAD` y `DELETE` no pueden leer un cuerpo. Usa parámetros de consulta u otro método.

**DOV111 — Tipo de salida inválido.** La salida del handler no se puede codificar como JSON. Esto incluye canales, funciones, números complejos, `uintptr`, punteros unsafe y maps cuyas claves no son cadenas, enteros ni tipos que se codifican como texto.

**DOV112 — Ruta reservada.** Una ruta usa `/healthz`, `/readyz` o un path bajo `/_dovela`. El runtime sirve estos paths por sí mismo, antes que las rutas de la aplicación, por lo que el handler nunca se ejecutaría. Si la documentación se monta en otro prefijo (`DOCS_PREFIX`), `dovela.New` también rechaza las rutas bajo ese prefijo.

**DOV113 — Respuesta de archivo no válida.** Un handler que devuelve `dovela.File` o `dovela.Response[dovela.File]` responde con un [archivo](CONVENTIONS.md#archivos). Necesita `//dovela:file` con los tipos de contenido exactos que envía, como `//dovela:file text/csv application/pdf`. Un tipo no lleva comodines ni parámetros; el charset va en `File.ContentType`. Cada tipo se declara una vez. `text/event-stream`, `multipart/*` y los tipos de los documentos de problema no pueden ser tipos de archivo. El handler devuelve el archivo por valor, no `*dovela.File`. Su estado lleva cuerpo, así que `//dovela:status 204` y `205` son errores. No declara `Content-Type`, `Content-Length` ni `Content-Disposition` con `//dovela:header`, porque Dovela las escribe a partir del archivo. `//dovela:file` en un handler que no devuelve un archivo también es un error. Un `dovela.File` dentro de una salida JSON, como un campo de un struct o un slice, es una advertencia: se envía como JSON con sus datos en base64. Para enviar un archivo, devuelve el propio `dovela.File`.

**DOV114 — Salida que JSON no puede llevar** (advertencia). La salida del handler es, o contiene, un lector, escritor o cerrador, como `io.Reader`, `io.ReadCloser`, `*os.File` o `*bytes.Buffer`. `encoding/json` lo escribe como `{}` o `null`, así que el cliente nunca recibe su contenido. Para enviar bytes, devuelve `dovela.File` con `//dovela:file`. Si no, devuelve los propios valores.

**DOV115 — Cabecera que fija Dovela** (advertencia). `//dovela:header` declara `Content-Type` o `Content-Length` en un endpoint que responde JSON. Dovela fija las dos cabeceras para el cuerpo JSON, así que los valores que fija el handler se reemplazan. La cabecera se mantiene en la documentación. Para enviar JSON con un tipo de contenido propio, decláralo con `//dovela:produces`. Para enviar otro tipo de contenido, devuelve un [archivo](CONVENTIONS.md#archivos).

**DOV116 — Cabecera Cookie como entrada** (advertencia). Un campo de entrada lee toda la cabecera `Cookie` (`header:"Cookie"`). El handler interpreta entonces la cabecera por su cuenta, y suele tomar la primera cookie con el nombre buscado. Una cookie con el mismo nombre que fijó un subdominio hermano puede llegar primero. La cabecera también contiene todas las demás cookies del host. Cuando la documentación está activa y se sirve por HTTPS, eso incluye su cookie de sesión `__Host-dovela_docs`, que es una credencial de administrador. Enlaza cada cookie con `cookie:"name"`. La etiqueta lee una sola cookie, rechaza una cookie enviada dos veces con valores distintos y la documenta como parámetro de cookie en OpenAPI y en la UI de documentación. Un WebSocket cuya entrada del handshake lee toda la cabecera se trata como uno que lee una cookie: el `*` de `HTTP_CORS_ORIGINS` no se aplica a él (consulta [WebSockets](REALTIME.md#websockets)). Del mismo modo, la cabecera completa forma parte de la clave de idempotencia del endpoint (consulta [Claves de idempotencia](IDEMPOTENCY.md)), y la consola de la documentación no tiene un campo para ella.

**DOV117 — Subida no válida.** Un campo de entrada de tipo `dovela.Upload`, enlazado con `body:""`, toma todo el cuerpo de la solicitud como un [archivo](CONVENTIONS.md#subidas-de-archivos). El handler necesita `//dovela:accepts` con los tipos de medio exactos que acepta, como `//dovela:accepts text/csv application/pdf`. Un tipo no lleva comodines ni parámetros, y cada tipo se declara una sola vez. No se pueden aceptar formularios (`multipart/form-data` y `application/x-www-form-urlencoded`), porque Dovela no los lee. El campo es un `dovela.Upload` por valor, no un puntero, y no tiene etiqueta `validate`: comprueba el tamaño o el contenido en el handler. `//dovela:accepts` en un handler cuya entrada no tiene ese campo también es un error. Dos advertencias completan la regla. Un `dovela.Upload` dentro de un cuerpo JSON, como un campo de un struct, se decodifica desde JSON con sus datos en base64, y no recibe nombre ni tipo de medio de la solicitud. Y `text/plain` aceptado por un endpoint que lee una cookie puede enviarlo una página de cualquier sitio con las cookies del usuario, sin preflight. Acepta en su lugar un tipo como `text/csv`, o no leas cookies en ese endpoint.

**DOV118 — Límite de endpoint no válido.** `//dovela:timeout` y `//dovela:maxbody` cambian los tiempos máximos y el tamaño del cuerpo de un endpoint ([Límites de un endpoint](RESILIENCE.md#límites-de-un-endpoint)). `//dovela:timeout` lleva una duración de `1ms` a `1h`, en milisegundos enteros, y después `read=` y `write=` si hacen falta, como `//dovela:timeout 2m read=1m write=3m`. `read=` no puede ser mayor que el tiempo máximo, y necesita un endpoint que lea un cuerpo. `write=` debe ser mayor que el tiempo máximo. Los streams de eventos y los WebSockets no llevan tiempo máximo. `//dovela:maxbody` lleva un tamaño en bytes enteros, o en `KiB`, `MiB` o `GiB`, en un endpoint que lee un cuerpo: un cuerpo JSON admite hasta 32MiB y un dovela.Upload hasta 1GiB. Cada directiva se escribe una sola vez por endpoint. Dos advertencias completan la regla. Un endpoint público cuyo tiempo máximo, `read=` o `write=` supera un minuto deja que cualquier cliente retenga una conexión durante ese tiempo. Un endpoint público con un límite de cuerpo de más de 1 MiB deja que cualquier cliente haga que el servidor retenga esa memoria en cada solicitud. Exige autenticación en un endpoint así. Si debe ser público, agrega un `//dovela:ratelimit`, que también elimina estas dos advertencias.

**DOV119 — Límite de solicitudes no válido.** `//dovela:ratelimit` limita con qué frecuencia puede llamar un cliente a un endpoint ([Límites de un endpoint](RESILIENCE.md#límite-de-solicitudes)). Lleva las solicitudes y la ventana, y después `burst=` y `by=` si hacen falta, como `//dovela:ratelimit 5/m burst=10 by=ip`. La ventana es `s`, `m` o `h`. Las solicitudes y la ráfaga van de 1 a 1000000, y una ráfaga completa debe volver a llenarse en 24 horas como máximo. `by=ip` cuenta la dirección del cliente, y `by=caller` cuenta al llamador autenticado. Un endpoint público no tiene llamador, así que solo admite `by=ip`. Un endpoint lleva como máximo un límite de cada tipo.

**DOV140 — Tipo que el código generado no puede usar.** El paquete generado es código Go en un paquete propio, y debe nombrar algunos tipos de la aplicación: el tipo de cada handler y el de su entrada, el tipo de los mensajes que recibe un WebSocket, los tipos de los campos de `Deps` y cada tipo de cuerpo que tiene reglas de validación. Un tipo así debe estar exportado, con sus argumentos de tipo, y su paquete no debe ser un paquete `internal` que el paquete generado no pueda importar. El diagnóstico señala la declaración del tipo, o la importación. Para resolverlo, exporta el tipo, sácalo del paquete `internal` o mueve el directorio de salida dentro de ese paquete. Solo los comandos que generan código informan esta regla: el análisis de las capas pasa, y es la escritura del paquete generado la que encuentra el tipo.

**DOV141 — Tipo de respuesta que también se lee de las solicitudes** (advertencia). `schemas.responseRequired` y `schemas.responseNullable` de `dovela.json` describen con exactitud los tipos struct que el servicio solo envía ([Campos obligatorios y anulables de las respuestas](CONVENTIONS.md#campos-obligatorios-y-anulables-de-las-respuestas)). Un tipo que se envía en una respuesta y que también se lee del cuerpo de una solicitud o de los mensajes de un WebSocket conserva el esquema que tenía, porque lo que un cliente puede enviar no es lo que envía el servicio. La regla nombra cada tipo así una sola vez, en su declaración, y solo cuando las dos opciones habrían cambiado su esquema. Para documentar la respuesta con exactitud, declara un tipo para la solicitud y otro para la respuesta. Sin las dos opciones, la regla no informa nada.

**DOV142 — Directiva de descripción de la API no válida.** Las directivas que describen un endpoint o un tipo más allá de su ruta tienen argumentos inválidos, están repetidas o no encajan en el lugar donde se escriben. En un handler es un error:

- `//dovela:anyscope` necesita de 2 a 16 alcances válidos en una línea, como `//dovela:anyscope orders:read orders:admin`. Se escribe una sola vez, en un endpoint que acepta tokens bearer o claves de API. Un alcance no puede aparecer dos veces, y no puede ser uno que `//dovela:scope` ya exige.
- `//dovela:deprecation` y `//dovela:sunset` llevan una fecha: un día, como `2027-01-01` (medianoche UTC), o una hora RFC 3339 con su zona y segundos enteros, como `2027-01-01T09:00:00-03:00`. La fecha va de 1970 a 9999. Cada directiva se escribe una sola vez, y la fecha de retiro no puede ser anterior a la fecha de obsolescencia.
- `//dovela:produces` lleva un tipo de contenido de la forma `application/<subtipo>+json`, en minúsculas y sin parámetros, como `//dovela:produces application/vnd.acme.book+json`. `application/problem+json` es el tipo de los errores y no se puede declarar. El handler debe responder con un cuerpo JSON: no con un archivo, un stream de eventos, un WebSocket o una respuesta vacía.

Estas cuatro directivas, y también `//dovela:timeout`, `//dovela:maxbody`, `//dovela:ratelimit` y `//dovela:csrfsafe`, van en el comentario de documentación de un método handler, junto con `//dovela:route`. En cualquier otra función es un error. En cualquier otro lugar es una advertencia: la directiva no hace nada allí, y ningún endpoint recibe lo que declara. Algunos ejemplos son el tipo del handler, un campo, una sentencia y un comentario que una línea en blanco separa del método. El tipo de un handler no pasa estas directivas a sus métodos.

En la declaración de un tipo es una advertencia, y la directiva se ignora, así que el esquema del tipo es el que da su definición en Go:

- `//dovela:schema` tiene la forma `//dovela:schema TYPE [format=NAME] [nullable]`, donde el tipo es `string`, `integer`, `number`, `boolean`, `object`, `array` o `any`. El formato es un nombre de hasta 32 letras minúsculas, dígitos y guiones que empieza con una letra, y solo va con `string`, `integer` y `number`. `any` no puede ser `nullable`. El tipo debe tener un método `MarshalJSON` o `MarshalText`, y la directiva se escribe una sola vez. Cuando solo el puntero tiene el método, la regla advierte y la directiva se aplica igual: `encoding/json` no llama al método para un valor cuya dirección no puede tomar, y allí escribe la definición de Go. Consulta [Tipos que se codifican a sí mismos](CONVENTIONS.md#tipos-que-se-codifican-a-sí-mismos).
- `//dovela:enum` enumera de 1 a 100 valores distintos de hasta 100 bytes cada uno, escritos como aparecen en el JSON, en un tipo que es una cadena o un número en JSON: `//dovela:enum 1 2 3` en un entero, `//dovela:enum pending paid` en una cadena. Sin valores, el tipo necesita constantes exportadas y no debe codificarse a sí mismo.
- `//dovela:noenum` no lleva argumentos. Un tipo no puede tener `//dovela:enum` y `//dovela:noenum` a la vez, ni una de ellas dos veces.

Las tres directivas de tipos también se informan cuando se escriben en otro lugar, como un campo, un alias o una declaración de varios tipos: como advertencia, o como error en el comentario de documentación de una función. Consulta [Tipos que se codifican a sí mismos](CONVENTIONS.md#tipos-que-se-codifican-a-sí-mismos) y [Enumeraciones](CONVENTIONS.md#enumeraciones).

## Puertos y cableado

**DOV200 — Puerto sin implementación.** Nada implementa el puerto. Un puerto de entrada necesita un tipo de la aplicación que lo implemente. Un puerto de salida necesita un adaptador de salida que lo implemente. El adaptador puede declararse fuera de las capas si un constructor de la capa de salida lo devuelve, ya sea con su propio tipo o como el puerto: `func NewStore() ports.NoteStore { return shared.NewStore() }`. El código generado cablea ese adaptador como cualquier otro. Sin embargo, el analizador no lee el código de los paquetes fuera de las capas, por lo que los errores y las tablas de esos paquetes no se documentan. Un tipo genérico no puede implementar un puerto de entrada. Declara un tipo sin parámetros de tipo que incruste una instancia, como en `type BookService struct{ *service[domain.Book] }`. Un constructor de salida puede devolver una instancia de un tipo genérico.

**DOV201 — Implementación ambigua.** Más de un tipo de la aplicación implementa el mismo puerto de entrada. Mantén una sola implementación de caso de uso por puerto. Si un tipo de la aplicación y un adaptador de salida implementan el mismo puerto, el puerto cuenta como puerto de entrada cuando un adaptador de entrada depende de él. En otro caso, cuenta como puerto de salida.

**DOV202 — Puerto no admitido.** El puerto es genérico o tiene métodos no exportados.

**DOV300 — Falta el constructor.** Un handler o la implementación de un puerto no tiene un constructor exportado `NewXxx`, por lo que el código generado no puede construirlo. Los tipos de los handlers y los constructores no pueden tener parámetros de tipo, porque el código generado los nombra sin argumentos de tipo.

**DOV301 — Dependencia ambigua.** Más de un constructor puede satisfacer la misma dependencia. Marca el constructor que se debe usar con `//dovela:primary`.

**DOV302 — Ciclo de dependencias.** Los constructores dependen unos de otros en un ciclo. Usa un puerto para romper el ciclo. Algunos constructores envuelven un puerto, como `NewCache(next ports.NoteStore) ports.NoteStore`. Un constructor así necesita otro constructor que provea el valor que envuelve. Marca el constructor exterior con `//dovela:primary`.

**DOV303 — Constructor inválido.** Un constructor no devuelve `T` ni `(T, error)`, es variádico, o devuelve un valor donde los métodos del handler necesitan un receptor puntero.

**DOV304 — Dependencia no admitida.** Un parámetro de un constructor es un `context.Context`, un `error`, o un valor de un tipo función o canal, aunque ese tipo tenga nombre. Los constructores se ejecutan una sola vez, al arrancar. Pasa los datos de la solicitud a los métodos. Envuelve las funciones de callback en un tipo struct o en un puerto.

**DOV305 — Valor de dependencia compartido** (advertencia). Cuando ningún constructor provee una dependencia, la dependencia se convierte en un campo del `Deps` generado. Hay un campo por cada tipo con nombre. Parámetros con nombres distintos pueden tener el mismo tipo con nombre, con un tipo subyacente básico. En ese caso, los parámetros comparten el campo y reciben el mismo valor. Por ejemplo, con `NewCache(ttl time.Duration)` y `NewClient(timeout time.Duration)`, `Deps.Duration` fija a la vez el TTL y el timeout. Dale a cada configuración su propio tipo, como `type CacheTTL time.Duration`, para que cada una tenga su propio campo. La regla no informa los parámetros con el mismo nombre. Tampoco informa los tipos cuyo tipo subyacente no es básico, como un `*sql.DB` o una struct `Config`. Estos valores están pensados para compartirse.

## Errores

**DOV400 — Declaración de error inválida.** Un error de `fault` declarado como variable de nivel de paquete tiene uno de estos problemas:

- Su código o su mensaje no es una cadena constante.
- Su código no está en snake_case. Un código válido empieza con una letra minúscula, sigue con letras minúsculas, dígitos y `_`, y tiene como máximo 64 caracteres en total.

Los códigos de error deben conocerse en el build para que se puedan documentar. La variable puede agregar información al error, como en `fault.Unavailable("code", "Message.").WithRetryAfter(d)`. También puede construirse a partir de otro error, como en `ErrX.WithDetail("…")`. Si una declaración agrega información al error y el analizador no puede leerla, la regla informa una advertencia. Un error creado dentro de una función, o en el inicializador de otra variable como una tabla, en lugar de en una variable de nivel de paquete propia, funciona. Su código, su tipo y su mensaje se documentan cuando son constantes, y la regla informa una advertencia. Declara el error como variable para que quede definido en un solo lugar y otro código pueda compararlo con `errors.Is`.

**DOV401 — Código de error duplicado.** Dos errores tienen el mismo código. Los códigos son parte del contrato de la API, y cada código debe identificar un solo error. Una declaración que agrega información a un error, como en `fault.Conflict("note_locked", "Locked.").WithDetail("A job holds it.")`, puede repetir el código de una declaración simple. En ese caso es un alias de la declaración simple, sea cual sea el orden de las dos, y los endpoints que la devuelven documentan la simple. Una variable de nivel de paquete que una función auxiliar de errores fija con un código que otra variable declara es un alias de la misma forma, y la regla informa una advertencia. Si el código es uno que responde el propio framework, como `invalid_input`, la regla informa una advertencia. Con `http.idempotency`, los códigos del header `Idempotency-Key`, como `idempotency_in_progress`, también cuentan como propios del framework. Esto también vale para un error creado dentro de una función o mediante una función auxiliar. Los endpoints y los casos de uso indican un código así solo cuando el catálogo de errores lo tiene, como `too_many_streams` en una aplicación con streams de eventos. La regla también informa una advertencia cuando un mismo código se crea con dos tipos, dentro de funciones o frente a su declaración, también en un alias.

**DOV402 — Código de error no constante** (advertencia). Un error de `fault` creado dentro de una función tiene un código que no es constante, como en `fault.Invalid("field_"+name+"_empty", "…")`, o un tipo que no es constante. Una constante de tipo `fault.Kind` cuyo valor es uno de los tipos cuenta como tipo constante, como `fault.KindConflict` o una constante del módulo declarada a partir de ella. Una constante cuyo valor no es ninguno de los tipos, como `fault.Kind(200)`, se informa. Los clientes no pueden depender de ese código, y ningún endpoint lo documenta. Declara un error por problema e indica el campo con `WithField`:

```go
var ErrFieldEmpty = fault.Invalid("field_empty", "A required field is empty.")

func check(name, value string) error {
	if value == "" {
		return ErrFieldEmpty.WithField(name, "is required")
	}
	return nil
}
```

Una función auxiliar puede recibir el código como parámetro, como en `func invalid(code, msg string) error`. En ese caso la regla comprueba las llamadas a la función. Cada llamada debe pasar un código constante, y cada código que se pasa se documenta en los endpoints que hacen la llamada. Una variable de nivel de paquete cuyo valor es una llamada a esa función, como en `var ErrLocked = conflict("note_locked", "Locked.")`, declara el error, igual que una llamada directa a `fault.Conflict`. Si la función puede crear el error de más de una forma, con dos tipos o dos mensajes, la variable no declara ningún error. En ese caso la regla informa el error con DOV400, como uno creado en el inicializador de la variable. Los endpoints que devuelven la variable igual documentan su código. Una función auxiliar puede crear el error con un tipo constante en un lugar y con un parámetro de tipo en otro, como en `if kind == 0 { return fault.Conflict(code, "C.") }`. Una llamada que pasa un tipo que no es constante documenta entonces su código con el tipo constante, y la advertencia sobre ese tipo lo indica. El parámetro de código puede tener un tipo de cadena de la aplicación, como `type Code string`, cuando la función lo convierte con `string(code)`. Una llamada mediante un método de una interfaz o de un parámetro de tipo cuenta como una llamada a cada implementación de las capas.

Una función auxiliar también puede pasar su código a otra función auxiliar, como en `func locked(code string) error { return conflict(code, "Locked.") }`. En ese caso también es una función auxiliar, y la regla comprueba sus llamadas en su lugar. Una variable de nivel de paquete cuyo valor es una llamada a ella declara el error, igual que con la función auxiliar a la que llama. Cuando la función auxiliar también crea el error por sí misma, la variable declara ese error. En otro caso, igual que con una función auxiliar directa, la variable no declara ningún error cuando la función auxiliar llega a él de más de una forma, con dos tipos o dos mensajes. Esto funciona con cualquier cantidad de funciones auxiliares, y con funciones auxiliares que se llaman entre sí. El tipo y el mensaje pueden ser constantes en cualquier llamada de la cadena, o parámetros que se pasan de la misma forma. En funciones auxiliares que se llaman entre sí, también se sigue hacia atrás un tipo o un mensaje que fija una llamada dentro del ciclo, hasta las funciones auxiliares del ciclo anteriores a esa llamada. Una llamada a esas funciones auxiliares informa entonces cada tipo adicional con DOV401. Cuando una llamada dentro de una función no da un tipo constante, su código se documenta con el tipo que fija el ciclo, y la advertencia sobre ese tipo lo indica. Un mensaje que no es constante en esa llamada toma el mensaje constante que fija el ciclo con el mismo tipo. Estos tipos y mensajes no cambian lo que declara una variable de nivel de paquete. Un tipo se informa contra su declaración. Cuando la variable no declara ningún error, un tipo solo se agrega a un código para el que la regla ya encuentra un error en la variable. Lo mismo vale para una llamada dentro de un inicializador más grande, como `var errs = []error{locked("note_x")}`. Esto también vale cuando el código de la variable no es válido o ya está declarado, o cuando su tipo no es constante. No se sigue de esta forma una llamada de una función auxiliar a sí misma, aunque pase el código a otro parámetro, porque esa llamada suele completar un valor por defecto. La regla no lee las condiciones, así que también se sigue una llamada de otra función del ciclo que solo completa un valor por defecto. Para completar un valor por defecto, haz que la función auxiliar se llame a sí misma, como `func ofKind(kind fault.Kind, code string) error`, cuyo cuerpo empieza con `if kind == 0 { return ofKind(fault.KindConflict, code) }`. Una llamada que pasa un código vacío a una función auxiliar que solo pasa su código, y no crea el error por sí misma, no documenta ningún código, porque esa función suele reemplazar un código vacío por uno por defecto. Cuando el analizador no sigue ninguna llamada a una función auxiliar, la regla informa una advertencia por cada uno de sus parámetros de código. Esto pasa cuando ninguna función de las capas llama a la función auxiliar, o cuando todas las llamadas pasan por un valor de función. En una cadena, solo informa la función auxiliar más externa. Cuando las funciones auxiliares solo se llaman entre sí, informa cada función auxiliar del ciclo que crea el error por sí misma. Una función que asigna su parámetro de código en cualquier parte de su cuerpo no pasa su código: el código que pasa no es constante. Tampoco se sigue un código que se pasa a una función auxiliar que asigna su parámetro de código. Cuando una función auxiliar ya crea el error con un tipo y un mensaje constante, no se sigue una llamada que solo agrega otro mensaje para ese tipo, porque los endpoints conservan el primer mensaje de un código.

**DOV403 — Llamada no seguida** (advertencia). Una función que alcanza un endpoint llama a un valor de función, y el analizador no puede saber qué funciones contiene ese valor. Los errores de esa llamada no se documentan. El analizador sigue estos valores:

- las funciones que se pasan como argumentos, en la llamada que las pasa;
- las funciones guardadas en una variable de nivel de paquete, como una tabla de validadores, o en un campo de un struct, cuando las capas guardan funciones con nombre o literales de función. Cada función guardada cuenta para cada llamada que lee la variable o el campo, también a través de una variable local, como en `h, ok := checks[name]`;
- el receptor de un método de un tipo función, como en `func (f CheckFunc) Check(id int64) error { return f(id) }`, en el código que convierte o nombra la función;
- las llamadas a través de un parámetro de tipo, en el código que instancia la función o el tipo genérico.

La regla informa un valor que se asigna fuera de las capas, por ejemplo en `main`, una función registrada a través de un parámetro de una función que solo llama `main`, y un método de una interfaz genérica llamado dentro de código genérico. No informa los valores cuyo tipo no devuelve un error. Si la llamada devuelve errores declarados, indica sus códigos en la sentencia. Un `//dovela:returns` vacío indica que la llamada no devuelve ningún error documentado:

```go
//dovela:returns cuit_invalid customer_duplicated
if err := s.OnSave(ctx, c); err != nil {
	return err
}
```

**DOV404 — Error no alcanzado** (advertencia). Código de las capas devuelve un error declarado, pero ningún endpoint ni caso de uso alcanza ese código, así que ningún endpoint documenta el error. Muchas veces el error se pierde en el camino, detrás de una llamada que informa DOV403. La regla no informa los errores que ningún código de las capas devuelve. Una variable de nivel de paquete que es otro error, como en `var ErrMissing = domain.ErrNotFound` o `var ErrMissing = fmt.Errorf("notes: %w", domain.ErrNotFound)`, representa ese error. Cuando el formato tiene varios verbos `%w`, la variable representa el error del primero. Cuando el código asigna la variable otra vez, como en `ErrMissing = domain.ErrGone` en `init`, la variable guarda errores como se describe a continuación. Un error guardado en una variable de nivel de paquete o en un campo de un struct cuyo tipo contiene errores, como en `var byCode = map[int]error{1: ErrTooBig}`, `s.err = ErrTooBig` o `&Store{err: ErrTooBig}`, también en el inicializador de una variable de nivel de paquete, cuenta para cada lectura de la variable o del campo, igual que las funciones de una tabla (DOV403). Una comparación, como en `errors.Is(err, s.err)`, y un bucle que solo compara los valores de una tabla no son lecturas. Tampoco es una lectura el destino de `errors.As`, como en `errors.As(err, &s.fe)`. El analizador no sigue los errores guardados en otros lugares, como un map local, un campo de tipo `any` o la clave de un map. Cuando el código solo guarda el error, la advertencia lo indica: ningún código lo devuelve desde la variable o el campo, o el analizador no sigue el lugar donde se guarda. Devuelve la variable del error directamente, o indica su código con `//dovela:returns` en la sentencia que devuelve el error guardado. Si solo una tarea programada, un trabajo o una función de un consumidor devuelve el error, marca su declaración con `//dovela:unreached` y escribe el motivo:

```go
// ErrBatchLocked solo lo devuelve la importación nocturna.
//dovela:unreached la tarea de importación lo ejecuta; ningún endpoint lo hace
var ErrBatchLocked = fault.Conflict("batch_locked", "Another import is running.")
```

**DOV405 — Extensión de error inválida.** Un nombre o un valor constante que se pasa a `WithExtension` no cumple sus reglas, así que el runtime deja la extensión fuera del documento de problema. Tiene uno de estos problemas:

- El nombre no está en snake_case, o tiene más de 60 bytes. Un nombre válido empieza con una letra minúscula y sigue con letras minúsculas, dígitos y `_`, como en `legacy_code`.
- El valor no es UTF-8 válido, o tiene más de 256 bytes.

La regla informa un error, porque la extensión nunca puede llegar al cliente. Los nombres y valores que no son constantes no se comprueban: el runtime deja fuera los que no cumplen las reglas y registra sus nombres en el nivel `DEBUG` ([extensiones de error](CONVENTIONS.md#extensiones-de-error)).

## Datos

**DOV500 — Unidad de trabajo eludida.** Un adaptador de salida consulta un `*gorm.DB` sin `gormdovela.Conn(ctx, db)`. La consulta ignoraría la transacción de la solicitud, y una simulación escribiría datos reales.

Las funciones auxiliares pueden recibir el handle como parámetro y construir sobre él. En `filter(gormdovela.Conn(ctx, r.db), f).Count(&n)`, el resultado de `filter` es seguro cuando cada `*gorm.DB` que devuelve se construye a partir de sus parámetros. Lo mismo vale para las funciones auxiliares que devuelven más de un valor, como en `q, err := conditional(gormdovela.Conn(ctx, r.db), v)`, y para los métodos que inician la consulta, como en `r.conn(ctx)`.

Con `database/sql`, en los módulos que importan `contrib/sqldovela`, la regla también rechaza dos cosas. La primera es una llamada a un método de sentencias de `*sql.DB`: `ExecContext`, `QueryContext`, `QueryRowContext`, `PrepareContext`, sus formas cortas, `Begin`, `BeginTx` o `Conn`. La segunda es pasar un `*sql.DB` a una interfaz con métodos de consulta, como en `queries.New(r.db)` de sqlc. Empieza con `sqldovela.Conn(ctx, r.db)` en su lugar.

El contexto que se pasa a `Conn`, `WithinTx` o `TxManager.WithinTx` debe ser el contexto de la solicitud, o un contexto derivado de él, como `context.WithTimeout(ctx, d)` o `context.WithoutCancel(ctx)`. El contexto determina la transacción. Por eso, una llamada con `context.Background()`, `context.TODO()`, o un contexto guardado en un campo o en una variable global, se ejecuta fuera de la transacción.

La regla también sigue el handle dentro de las llamadas. Informa cuando se pasa el `r.db` directo a una función auxiliar, a una función literal o a `gorm.G[T]`. Una variable solo sigue siendo segura mientras contiene un handle seguro. Por ejemplo, la regla informa `q = r.db` después de `q := gormdovela.Conn(ctx, r.db)`. Esto debe cumplirse en cada camino que lleva a la consulta. Si solo una rama de un `if` asigna el handle seguro, la regla informa el código que sigue. Los métodos que una struct obtiene al incrustar `*gorm.DB` o `*sql.DB` cuentan como métodos del handle. Una función auxiliar que recibe un `*sql.DB` no puede obtener la transacción de la solicitud. Desde un adaptador, pasa `sqldovela.Conn(ctx, r.db)` a una función auxiliar que reciba un `sqldovela.Querier`.

GORM llama a un hook de un modelo con el handle de la sentencia que ejecuta el hook. Los hooks son los métodos `BeforeSave`, `AfterSave`, `BeforeCreate`, `AfterCreate`, `BeforeUpdate`, `AfterUpdate`, `BeforeDelete`, `AfterDelete` y `AfterFind` con la forma `func(*gorm.DB) error`. La sentencia se comprueba donde empieza, así que la regla no informa un hook que consulta su parámetro. Las versiones anteriores a v1.3.0 lo informaban. La regla sigue informando un hook que consulta otro handle, un hook que asigna un handle directo a su parámetro, y el código que llama a un hook con un handle directo. Un método al que un hook le pasa su handle se comprueba como cualquier otro método del adaptador, así que conviene dejar las consultas en el propio hook.

La parte de la regla sobre GORM se aplica a los módulos que usan GORM, es decir, cuando una capa importa `gorm.io/gorm` o la capa de salida tiene modelos de GORM. La parte sobre `database/sql` se aplica a los módulos que importan `contrib/sqldovela`. Las simulaciones siguen desactivadas mientras algún adaptador tenga este problema. Con `simulation.disabled`, la regla no se comprueba en absoluto. Actívalo solo si no quieres simulaciones.

**DOV501 — Base de datos consultada fuera de la capa de salida** (advertencia). Un código de la capa de dominio, de puertos, de aplicación o de entrada hace lo que DOV500 informa en un adaptador de salida. Consulta un `*gorm.DB` o un `*sql.DB` sin `Conn(ctx, db)`, o llama a `Conn`, `WithinTx` o `TxManager.WithinTx` con un contexto que no es el de la solicitud. Un ejemplo es un caso de uso que guarda el handle y llama a `s.db.Create(&order)`. La detección es la misma que en DOV500, y sus condiciones también: la parte sobre GORM se aplica a los módulos que usan GORM, y la parte sobre `database/sql` se aplica a los módulos que importan `contrib/sqldovela`. La versión v1.3.0 agregó esta regla.

Un handle que empieza en `gormdovela.Conn(ctx, db)` o `sqldovela.Conn(ctx, db)` con el contexto de la solicitud se une a la unidad de trabajo, así que la regla no lo informa en ninguna capa. La regla no informa un handle que una función o un método recibe como parámetro, porque el llamador responde por ese handle. Algunos ejemplos son un scope como `func (f NoteFilter) Scope(db *gorm.DB) *gorm.DB`, un método `GormValue`, y un hook de GORM de un modelo como `BeforeCreate(tx *gorm.DB)`. El llamador se informa donde pasa un handle que no empieza en `Conn`. DOV500 es más estricta en este punto: en un adaptador de salida, solo una función que no es un método y un hook de GORM pueden confiar en su parámetro.

La regla tampoco informa una llamada a `DB()` en un `*gorm.DB`, porque esa llamada no ejecuta nada. Una comprobación de salud puede obtener así el `*sql.DB` y hacerle ping. En un módulo que importa `contrib/sqldovela`, una sentencia en ese `*sql.DB` se informa como cualquier otra. En un módulo que no lo importa, la regla informa la llamada a `DB()` cuando la misma función ejecuta una sentencia en su resultado, y no sigue el `*sql.DB` más allá.

La regla es una advertencia, y no desactiva las simulaciones. No puede probar que el código informado escribe datos, ni que un endpoint llega a él. Una simulación no revierte lo que escribe ese código, así que la consola de la documentación muestra un aviso. La página de inicio lista todos los lugares que informan DOV501 y DOV502. La página de un endpoint lista los lugares a los que llega el endpoint a través de las llamadas que sigue el analizador, diez como máximo. El resultado de una simulación de ese endpoint lleva una advertencia cuando la solicitud llegó al handler. Estos lugares también están en el manifiesto, en `simulation.warnings` y en `simulation_warnings` de cada endpoint.

Ninguna directiva silencia la regla. Mueve la consulta a un adaptador de salida detrás de un puerto e iníciala con `Conn(ctx, db)`. El adaptador también documenta las tablas de la consulta, cosa que el código de otra capa no hace. Para que un endpoint no se pueda simular, marca su handler con `//dovela:nosimulate`. Con `simulation.disabled`, la regla no se comprueba.

**DOV502 — Handle de base de datos que la unidad de trabajo no cubre** (advertencia). Un código de las capas ejecuta una sentencia en un `*sqlx.DB`, un `*pgxpool.Pool` o un `*pgx.Conn`. La unidad de trabajo de una solicitud es una transacción de un `*gorm.DB` o de un `*sql.DB`. Una sentencia en uno de estos otros handles toma una conexión propia, así que nunca se une a esa transacción. Un caso de uso no la revierte, y una simulación tampoco. La protección en tiempo de ejecución de las simulaciones tampoco ve un pool de pgx. La regla se aplica a los módulos que tienen una unidad de trabajo, es decir, los que usan GORM o importan `contrib/sqldovela`. Comprueba todas las capas. La versión v1.3.0 agregó esta regla.

La regla informa una llamada a estos métodos:

- `*sqlx.DB`: `Get`, `Select`, `Queryx`, `QueryRowx`, `MustExec`, `NamedExec`, `NamedQuery`, `Preparex`, `PrepareNamed` y sus formas `Context`, `Beginx`, `BeginTxx`, `MustBegin`, `MustBeginTx` y `Connx`. Los métodos que sqlx obtiene del `*sql.DB` que contiene, como `ExecContext` y `BeginTx`, quedan para DOV500 y DOV501.
- `*pgxpool.Pool`: `Exec`, `Query`, `QueryRow`, `SendBatch`, `Begin`, `BeginTx`, `CopyFrom`, `Acquire`, `AcquireFunc` y `AcquireAllIdle`.
- `*pgx.Conn`: `Exec`, `Query`, `QueryRow`, `SendBatch`, `Begin`, `BeginTx`, `CopyFrom` y `Prepare`.

También informa un handle de estos tipos que se pasa a una función de las capas, cuando esa función no es un método y ejecuta una sentencia en el handle que recibe. Dentro de esa función no se informa nada, porque el llamador responde por el handle. Lo mismo vale para el parámetro de una función literal, como el callback `AfterConnect` de un pool de pgx, y para una variable local que solo contiene un parámetro de ese tipo. En cambio, un método que recibe un handle se informa en su propia sentencia. Los métodos que no ejecutan nada, como `Ping`, `Stat`, `Close` y `Config`, no se informan.

La regla también informa un handle que se pasa como argumento a un parámetro de un tipo de interfaz con alguno de los métodos anteriores. El código que está detrás de la interfaz ejecuta sus sentencias en ese handle. Algunos ejemplos son `queries.New(r.pool)` con la interfaz `DBTX` de sqlc, y las funciones de paquete de sqlx, como `sqlx.GetContext(ctx, r.db, ...)`. Para un `*sqlx.DB`, también cuenta una interfaz con un método de sentencias de `*sql.DB`.

La regla tiene límites. No informa un constructor que solo guarda el handle. Tampoco informa un constructor que recibe el handle como parámetro y lo pasa a consultas generadas, como en `func NewStore(pool *pgxpool.Pool) *Store { return &Store{q: queries.New(pool)} }`. El pool viene del código que arranca la aplicación, que suele estar fuera de las capas, así que la regla no ve las sentencias que ejecuta ese tipo. La regla no informa un handle que se convierte en un valor de interfaz en una asignación, en un literal de struct o en una sentencia `return`.

Como DOV501, la regla no desactiva las simulaciones, y la consola de la documentación muestra el mismo aviso. Ninguna directiva la silencia. Para unirse a la unidad de trabajo, una sentencia debe ejecutarse en el `*sql.DB` o en el `*gorm.DB` de la aplicación, a través de `sqldovela.Conn(ctx, db)` o `gormdovela.Conn(ctx, db)`. Ninguna de las dos funciones acepta un handle de sqlx o de pgx. Con sqlx, pasa el `*sql.DB` que contiene el handle, como en `sqldovela.Conn(ctx, db.DB)`. Un pool de pgx no tiene una forma equivalente, así que marca con `//dovela:nosimulate` el endpoint que deba usar el pool. Con `simulation.disabled`, la regla no se comprueba. Ese ajuste también desactiva DOV500 y DOV501, así que actívalo solo si no quieres simulaciones.

## Documentación

**DOV600 — Símbolo exportado sin documentar** (advertencia). Un tipo exportado de una capa no tiene comentario de documentación.

## Seguridad

Estas reglas buscan errores de seguridad comunes. Son heurísticas, por lo que producen advertencias. Cada regla tiene una directiva que registra tu decisión de que un caso informado es aceptable. Escribe el motivo junto a la directiva.

**DOV700 — Autorización a nivel de objeto sin comprobar** (advertencia). Un endpoint acepta tokens bearer (`bearer` o `apikey bearer`) y tiene parámetros de path, como en `GET /orders/{id}`. Sin embargo, nada de lo que alcanza el endpoint lee el llamador. Ninguna función de su flujo usa `dovela.PrincipalFrom` o un `dovela.Principal`. El flujo incluye el handler, los casos de uso y los adaptadores que llama, y cada implementación a la que se llega a través de los puertos. Como resultado, cualquiera que tenga un token válido puede leer o cambiar cualquier pedido adivinando IDs. Este problema se llama autorización a nivel de objeto rota, o IDOR. Carga el recurso por su ID *y* su dueño, y responde 404 cuando el recurso no pertenece al llamador. Consulta [Autorización a nivel de objeto](AUTHENTICATION.md#autorización-a-nivel-de-objeto). Si cualquier llamador autenticado puede acceder a cualquier recurso, como en un catálogo compartido, marca el handler con `//dovela:shared`. La regla no informa los endpoints que solo aceptan claves de API, porque una clave de API identifica a un servicio de confianza y no a un usuario. Tampoco informa los endpoints públicos. Una llamada a un paquete del módulo fuera de las capas cuenta como lectura del llamador cuando ese paquete importa el paquete `dovela`, porque el analizador no lee el código de ese paquete.

Un endpoint sin parámetros de path también puede identificar un recurso, como en `GET /orders?customer_id=7`, o en un `POST /transfers` cuyo cuerpo tiene un `account_id`. Desde la versión v1.3.0, la regla también comprueba esos endpoints. Lee los parámetros de query y los campos de primer nivel del cuerpo JSON. Entre ellos están los campos de las structs incrustadas que lee `encoding/json`, así que un campo oculto por un campo de una struct exterior no es uno de ellos. Un campo del cuerpo cuenta por su nombre JSON o por su nombre de Go. Un nombre cuenta cuando su última palabra es `id`, `ids`, `uuid` o `uuids`, como en `customer_id`, `accountID` u `order-uuid`. No cuenta cuando la palabra anterior es `after`, `before`, `since`, `until`, `last`, `first`, `max`, `min`, `start`, `end`, `cursor`, `page`, `request`, `trace`, `span` o `correlation`, porque ese nombre es una posición en una lista o un valor de trazas. En el cuerpo, un nombre tampoco cuenta cuando la palabra anterior es `tax`, `vat`, `fiscal`, `national`, `passport`, `external`, `legacy` o `idempotency`, como en `tax_id` y `external_id`. Ese campo contiene el identificador que asignó otro sistema o una autoridad, que es un dato del recurso y no la dirección de uno. En la query los mismos nombres sí cuentan, porque `GET /customers?external_id=` busca un recurso. Un booleano y un número decimal nunca son identificadores, así que un `include_ids` booleano no cuenta. La regla no lee los campos de las structs anidadas, las subidas, ni un cuerpo que no es una struct. La advertencia nombra las entradas, como en `GET /orders addresses a resource by the query parameter customer_id but never checks who the caller is`. Un endpoint con parámetros de path se informa como antes, solo por sus parámetros de path.

Desde la misma versión, una comprobación cuyos resultados se descartan todos no cuenta como lectura del llamador. Algunos ejemplos son `_ = s.authz.Check(ctx, id)`, la sentencia `s.authz.Check(ctx, id)` sola cuando `Check` devuelve un error, y la misma llamada después de `go` o `defer`. Nada decide según el resultado de esa llamada, así que la regla no la sigue. Una llamada que conserva un resultado sigue contando, como en `u, _ := s.current(ctx)`, porque el valor que se conserva puede contener al llamador. Una llamada a una función sin resultados también cuenta, porque esa función puede detener la solicitud con un panic. Otras dos llamadas cuentan aunque sus resultados se descarten, porque su trabajo se conserva: una llamada a un método que devuelve su receptor, como hace un constructor de consultas en `q.Mine(ctx)`, y una llamada que recibe la dirección de un valor para llenarlo, como en `_ = load(ctx, &sub)`. Un uso directo de `dovela.PrincipalFrom` o de un `dovela.Principal` en la propia función siempre cuenta. Para corregir la advertencia, usa el resultado de la comprobación.

**DOV701 — SQL construido a partir de texto** (advertencia). La regla informa el texto SQL que se construye a partir de valores que no son constantes. El texto puede construirse por concatenación, con formato (`fmt.Sprintf`), con una unión (`strings.Join`), o escribiéndolo en un `strings.Builder` o un `bytes.Buffer`. La regla comprueba el texto SQL que se pasa a estas API:

- `database/sql`: `Query`, `QueryRow`, `Exec`, `Prepare` y sus formas `Context`, en `*sql.DB`, `*sql.Tx`, `*sql.Conn` y en interfaces de consulta como `sqldovela.Querier` o el `DBTX` de sqlc.
- sqlx y pgx: los métodos que ejecutan o preparan una sentencia, y `Queue` de un `Batch` de pgx. Para sqlx, también las funciones de paquete `sqlx.Get`, `sqlx.Select`, `sqlx.NamedExec`, `sqlx.NamedQuery`, `sqlx.MustExec` y sus formas `Context`, `sqlx.In`, `sqlx.Named`, `sqlx.Rebind`, `sqlx.BindNamed`, `sqlx.Preparex` y `sqlx.PreparexContext`, y los métodos `Rebind` y `BindNamed`. En `Prepare` de pgx, la regla comprueba el SQL y no el nombre de la sentencia.
- GORM: `Raw`, `Exec`, `Where`, `Or`, `Not`, `Order`, `Group`, `Having`, `Select`, `Joins`, `InnerJoins`, `Distinct`, `Table` y `Pluck`, cuando el argumento es una cadena. También `gorm.Expr`, `Exec` de la API de genéricos (`gorm.G`), donde el texto es el argumento que sigue al contexto, y las condiciones en línea que se describen más abajo.
- squirrel (`github.com/Masterminds/squirrel`): todos los argumentos de `Select`, `Columns`, `OrderBy`, `GroupBy`, `Options`, `ConcatExpr`, `Case` y `When`, el primer argumento de `Expr`, `Insert`, `Replace`, `Update`, `Delete`, `From`, `Into`, `Table`, `Join`, `LeftJoin`, `RightJoin`, `InnerJoin`, `CrossJoin`, `JoinClause`, `Where`, `Having`, `Column`, `OrderByClause`, `Prefix`, `Suffix`, `Set` y `Else`, y el segundo argumento de `Alias` y `FromSelect`.
- goqu (`github.com/doug-martin/goqu`): `goqu.L` y `goqu.Literal`.

La regla solo comprueba los argumentos de un tipo de cadena. Una condición dada como un map o una struct, como `Where(map[string]any{...})` o `sq.Eq{...}`, nunca se informa. Un método de estas API que se llama como una expresión de método, como en `(*sql.DB).ExecContext(db, ctx, text)`, se comprueba de la misma forma. La regla no conoce otros constructores de consultas. No sigue una lista que se pasa con `...`, como en `OrderBy(parts...)`, ni el texto SQL escrito en un literal de struct, como el `clause.Expr` de GORM. La versión v1.3.0 agregó squirrel, goqu, las funciones de paquete de sqlx, `Queue`, `gorm.Expr`, la API de genéricos de GORM, las condiciones en línea y la comprobación de los llamadores que se describe más abajo.

El SQL construido de esta forma permite la inyección de SQL. Mantén el SQL constante y pasa los valores como argumentos, con marcadores `?` o `$1`. La regla sigue las variables locales de la función, por lo que no informa los patrones habituales. Algunos ejemplos son `q += " AND author = ?"` para un filtro opcional, los marcadores construidos con `strconv.Itoa` o `strings.Repeat`, y los números formateados con `%d`. Una variable de paquete cuenta como una constante cuando no está exportada, su declaración le da constantes (un texto, una lista o un map de ellas) y su paquete nunca la cambia, como en `var noteColumns = "id, title"`. Dentro de una función, la regla no informa el texto que la función recibe como parámetro, porque el origen de ese texto no se ve allí. La regla comprueba ese texto donde se llama a la función, como se describe más abajo. Lo que la función añade a ese parámetro se comprueba como cualquier otra parte, de modo que `q += " AND " + col` se informa cuando `col` no es una constante. Una asignación que añade texto después del parámetro, como `q = q + " LIMIT 10"` o `q = fmt.Sprintf("%s LIMIT %d", q, n)`, se lee igual que `q += " LIMIT 10"`. A veces solo entran en el texto identificadores de una lista fija permitida, como una columna de orden. En ese caso, marca la sentencia o la función entera con `//dovela:trustedsql` y escribe el motivo. Coloca la directiva en la línea anterior a la sentencia o al final de su línea:

```go
// La columna es una de sortColumns, comprobada más arriba.
//dovela:trustedsql
rows, err := q.QueryContext(ctx, "SELECT id, title FROM books ORDER BY "+column)
```

La línea anterior a un `if`, un `switch` o un `for` cubre cada llamada de su encabezado, aunque el encabezado ocupe varias líneas. No cubre el cuerpo. La regla también sigue las funciones auxiliares de las capas que devuelven el texto SQL, y las comprueba como si su código estuviera escrito en la llamada. Un argumento que la función auxiliar agrega al texto, por concatenación, con formato o con una unión, debe ser seguro en la llamada, igual que si estuviera escrito en línea. Por ejemplo, `where(column)` con `func where(c string) string { return "WHERE " + c }` se informa, mientras que `where("id = 1")` no. Una función auxiliar con un resultado con nombre y un `return` sin valores se comprueba de la misma forma. Marca la función auxiliar con `//dovela:trustedsql` cuando sus partes son de confianza, o marca la sentencia que la llama.

La regla también comprueba las llamadas a las funciones que ejecutan el texto que reciben. Una función de las capas puede pasar uno de sus parámetros de cadena, o un texto hecho a partir de él, a una de las API anteriores. En ese caso, la regla comprueba ese parámetro en cada llamada a la función, e informa la llamada que construye el texto. Por ejemplo, `s.exec(ctx, "DELETE FROM notes WHERE owner = '"+owner+"'")` se informa cuando el método `exec` solo llama a `ExecContext` con el texto. La regla sigue una función que llama a otra función de este tipo, también cuando las funciones se llaman entre sí. Una función puede copiar el texto con otra llamada antes de ejecutarlo, como en `q = strings.TrimSpace(q)` o `text := db.Rebind(q)`. La regla toma el resultado de esa llamada como un texto hecho a partir de sus argumentos. También sigue una llamada a través de una interfaz: para un método de un puerto, cuenta cada implementación de las capas. Un llamador que pasa un texto que recibió no se informa, y su propio parámetro se comprueba en sus llamadores. La regla no sigue las llamadas a valores de función, ni el texto que se guarda en un campo de una struct y se ejecuta después. Tampoco sigue el texto en un parámetro de otro tipo: `[]string`, `...string`, `[]byte`, `*string`, una struct o `any`, salvo en las condiciones en línea que se describen más abajo.

Una función también puede construir una sentencia alrededor del texto que recibe, como en `sqlBase + rest` o `"SELECT CASE WHEN EXISTS (" + q + ") THEN 1 ELSE 0 END"`, por concatenación, con formato, con una unión o con un builder. Cuando los parámetros de cadena son las únicas partes que no son constantes, la regla no informa la función. Comprueba el texto de esos parámetros en cada llamada, y allí es más estricta que con un texto que solo se pasa: el argumento debe estar hecho de constantes y números. Un campo como `in.Sort` o el resultado de una llamada desconocida se informa en la llamada, aunque el llamador no concatene nada. Un llamador que pasa su propio parámetro se comprueba en sus propios llamadores.

```go
const sqlBase = "SELECT id, title FROM books"

type BookRepo struct{ db *sql.DB }

// list is not reported: its callers answer for rest.
func (r *BookRepo) list(ctx context.Context, rest string, args ...any) (*sql.Rows, error) {
	return r.db.QueryContext(ctx, sqlBase+rest, args...)
}

func (r *BookRepo) ByID(ctx context.Context, id int64) (*sql.Rows, error) {
	return r.list(ctx, " WHERE id = ?", id) // not reported
}

func (r *BookRepo) Sorted(ctx context.Context, order string) (*sql.Rows, error) {
	return r.list(ctx, " ORDER BY "+order) // checked at the calls of Sorted
}

type BookFilter struct{ Where string }

func (r *BookRepo) Search(ctx context.Context, f BookFilter) (*sql.Rows, error) {
	return r.list(ctx, f.Where) // reported
}
```

La función sí se informa cuando sus llamadas no pueden responder por el texto: cuando ninguna otra función de las capas la llama, cuando se usa como valor de función, o cuando una llamada le da los resultados de otra llamada, como en `f(g())`. También se informa cuando otra parte no es constante, como un campo del receptor. El valor de una variable de paquete cuenta como llamador. Antes de v1.3.1, la regla informaba la función en todos los casos, salvo cuando agregaba texto constante después del parámetro con una asignación. Esa forma, `q = q + " LIMIT 10"`, conserva su comprobación: los llamadores se informan solo cuando construyen el texto.

La regla comprueba el valor de una variable de paquete como el cuerpo de una función. Esto incluye las funciones literales de una tabla de recursos, como en `var customers = &resource{Validate: func(...) error { ... }}`. Marca con `//dovela:trustedsql` una sentencia dentro de la función literal, o la variable completa en su comentario de documentación. Antes de v1.3.2, la regla no leía estos valores, así que no informaba el texto que construían.

Una función marcada con `//dovela:trustedsql` responde por el texto que ejecuta. La regla no comprueba el cuerpo de la función ni el texto que le pasan sus llamadores. Marca una función solo cuando todos sus llamadores pasan texto de confianza. Lo mismo vale para la sentencia que ejecuta el texto dentro de la función: cuando esa sentencia está marcada, los llamadores no se comprueban.

GORM acepta condiciones en línea después del primer argumento de `First`, `Take`, `Last`, `Find`, `Delete`, `FirstOrInit` y `FirstOrCreate`, y después del nombre de la asociación en `Preload`. GORM ejecuta un valor de tipo `string` en ese lugar como texto SQL, salvo que el texto sea un número. Por eso, `db.First(&user, id)` con un `id` de tipo cadena ejecuta el valor de `id` como una condición. En ese lugar, la regla informa toda cadena que no esté hecha de constantes y números, aunque no se concatene nada: un parámetro, un campo como `in.ID` o el resultado de una llamada. Pasa la clave con un marcador, como en `db.First(&user, "id = ?", id)`. GORM enlaza como claves los enteros, los valores de un tipo de cadena con nombre y las listas, así que la regla no los informa. Si el texto es de confianza, marca la sentencia con `//dovela:trustedsql`.

Cuando otros argumentos siguen a la cadena, como en `db.Find(&notes, where, value)`, la cadena es el texto de una condición con sus valores. La regla la comprueba como cualquier otro texto SQL, así que solo se informa un texto que la función construye. Un valor de tipo `any` también puede contener una cadena. La regla informa una cadena que la función convierte o asigna a un valor así, como en `db.First(&user, any(id))`. También sigue un parámetro de tipo `any` que llega a ese lugar, como en un repositorio con `func (r *Repo) Get(id any)` que llama a `r.db.First(&user, id)`, e informa las llamadas que le pasan una cadena. La regla no puede saber qué contiene otro valor de tipo `any`, como un campo o el resultado de una llamada.

**DOV702 — Secreto en una respuesta** (advertencia). Un campo de un tipo que devuelve un handler tiene un nombre que parece de un secreto, por lo que cada respuesta envía ese campo al cliente. La búsqueda sigue structs anidadas, punteros, slices, maps y structs incrustadas. Comprueba tanto el nombre en Go como el nombre en JSON. La regla omite los campos con la etiqueta `json:"-"`, los campos que no contienen texto, bytes ni un entero, como los campos booleanos (`HasPassword`), los campos cuyo tipo se codifica a sí mismo (`MarshalJSON`, `MarshalText`) y los campos de tipos declarados fuera de las capas. Quita el campo del tipo de la respuesta, o agrégale la etiqueta `json:"-"`. A veces el cliente debe recibir el campo, como el token que emite un endpoint de inicio de sesión. En ese caso, marca el campo con `//dovela:public`, en su comentario de documentación o al final de su línea.

**DOV703 — Secreto en un log** (advertencia). Una llamada de registro escribe un valor cuyo nombre parece de un secreto. La regla comprueba las llamadas a `log/slog` (`slog.Info`, `Logger.ErrorContext`, `slog.String`, `slog.Any`... y `With`, `Group`), y las llamadas a las funciones `Print`, `Fatal` y `Panic` de `log`. También comprueba todas las funciones y métodos de zap (`go.uber.org/zap`), zerolog (`github.com/rs/zerolog` y su paquete `log`) y logrus (`github.com/sirupsen/logrus`). Por último, comprueba `fmt.Print`, `fmt.Printf` y `fmt.Println`, y `fmt.Fprint`, `fmt.Fprintf` y `fmt.Fprintln` cuando el destino es `os.Stdout` u `os.Stderr`, porque la salida estándar de un servidor es un log. No comprueba `fmt.Sprintf` ni una escritura en otro destino. El valor puede ser una variable o un campo (`password`, `req.Token`). También puede ser un valor registrado bajo una clave con ese tipo de nombre (`slog.Info("login", "api_key", k)`, `zap.String("password", p)`), o bajo una clave así de un literal de map (`logrus.Fields{"token": t}`). Un valor con un nombre así dentro de un literal de map se informa bajo cualquier clave. La regla no informa las constantes (un marcador `"***"`) ni los booleanos. Tampoco informa un valor cuyo tipo elige cómo lo escribe el logger: para `log/slog` y `log`, un tipo que implementa `slog.LogValuer`, y para los demás loggers, un tipo con uno de los métodos de la tabla de más abajo. Registra una forma ocultada del valor, o deja el valor fuera. Si el valor no es un secreto, marca la sentencia o la función con `//dovela:logsafe`. Igual que en DOV701, la línea anterior a un `if`, un `switch` o un `for` cubre las llamadas de su encabezado. La regla también informa un campo de entrada enlazado con `cookie:"name"` que se registra, sea cual sea su nombre, porque las cookies suelen llevar credenciales. Lo mismo vale para un campo enlazado con `header:"Cookie"`, que contiene todas las cookies del host.

La regla también mira dentro del tipo de cada valor registrado. Informa un valor cuyo tipo tiene un campo con un nombre en Go o un nombre en JSON que parece de un secreto, como en `slog.Info("login", "user", user)` cuando el tipo de `user` tiene un campo `Password`. La búsqueda sigue punteros, slices, arrays, valores de maps, y structs anidadas e incrustadas. Comprueba los campos que contienen texto, bytes o un entero, y solo los campos de tipos declarados en las capas. También busca en los valores de un literal de map, como en `logrus.Fields{"user": user}`. La regla informa una advertencia por cada valor registrado, y la advertencia nombra los campos. Un campo enlazado con una cookie cuenta como un campo con un nombre así, de modo que registrar toda la entrada de un handler se informa. La búsqueda se detiene en un valor de interfaz, como un `error` o un `any`, porque no se conoce su tipo. Un argumento que el logger recibe como una interfaz con métodos, como en `zap.Error(err)`, `zap.Stringer("user", u)` o `zap.Object("user", u)`, nunca se informa.

La búsqueda también se detiene en un tipo que elige cómo se escribe, pero solo cuando el logger en cuestión llama al método. El analizador no conoce el handler ni el formateador de un logger. Por eso, un método cuenta solo cuando todas las formas en que el logger puede escribir el valor lo usan:

| Llamada de registro | Métodos que detienen la búsqueda |
|---|---|
| `log/slog` | `LogValue`, `MarshalText` o `Error` en el propio valor registrado. A cualquier profundidad, un tipo que tiene a la vez `MarshalJSON` o `MarshalText`, y `String`, `Error` o `Format`. |
| `log`, `fmt.Print*`, `fmt.Fprint*`, y las funciones de zap, zerolog y logrus que dan formato a sus argumentos como `Print` o `Printf` (`Infof`, `Msgf`, `Print`...) | `String`, `Error` o `Format`. Con el verbo `%#v`, solo `Format` o `GoString`. Con un verbo distinto de `%v`, `%s`, `%x`, `%X` y `%q`, solo `Format`. Debajo de un campo no exportado, ningún método: el paquete `fmt` imprime ese campo tal como es. |
| zap: `zap.Any` y las demás funciones de campos, y los argumentos clave-valor del `SugaredLogger` (`Infow`, `With`) | `MarshalLogObject`, `MarshalLogArray`, `Error` o `String` en el propio valor registrado. A cualquier profundidad, `MarshalJSON` o `MarshalText`. |
| `zap.Reflect` | `MarshalJSON` o `MarshalText`. |
| zerolog: `Interface` y las demás funciones | `MarshalZerologObject` en el propio valor registrado. A cualquier profundidad, `MarshalJSON` o `MarshalText`. |
| logrus: `WithField` y los valores de `WithFields` | `Error` en el propio valor registrado. A cualquier profundidad, un tipo que tiene a la vez `MarshalJSON` o `MarshalText`, y `String`, `Error` o `Format`. |

Por ejemplo, un método `String` oculta una struct ante `fmt.Println`, pero no ante `slog`, porque el handler JSON de `slog` escribe los campos. Un método `LogValue` oculta una struct ante `slog`, pero no ante `zap.Any` ni `fmt.Println`. Un método con receptor de puntero no cuenta para un valor que se registra sin su dirección. Un método `MarshalJSON` en el tipo de un campo oculta el campo ante `zap.Any`, pero no ante `fmt.Println` ni `slog`: el paquete `fmt` no lo llama, y el handler de texto de `slog` escribe un campo con el paquete `fmt`. La regla lee los verbos de un formato cuando el formato es una constante, y toma `%v` para cualquier otro formato. No informa un valor que solo se imprime con `%T`. El paquete `fmt` imprime la dirección de un puntero que encuentra dentro de un valor, así que para las llamadas que solo dan formato, la búsqueda no atraviesa ese puntero. Sí sigue el puntero que es el propio valor registrado, como en `fmt.Println(&user)`. `encoding/json` sigue todos los punteros. Las funciones de campos de zap y zerolog escriben un valor con `encoding/json`, que deja fuera los campos no exportados y los campos con la etiqueta `json:"-"`, así que la regla no informa esos campos para ellas. Para las demás llamadas de la tabla, todos los campos cuentan. Cuando un solo método basta para el logger y el tipo del valor puede tener métodos, la pista de la advertencia lo nombra. La regla no puede conocer un `slog.Handler` propio, un codificador propio de zap ni un hook de logrus, que pueden escribir un valor de otra forma.

La regla solo ve las llamadas directas a estos loggers. No sigue una función ni una interfaz de la aplicación que envuelve un logger, como un logger detrás de un puerto. No ve un secreto al que se da formato dentro del mensaje, como en `slog.Info(fmt.Sprintf("login %+v", user))` o `slog.Info("failed with " + password)`. No sigue un map guardado en una variable, una lista de argumentos pasada con `...`, `os.Stdout` guardado en una variable, ni la función predefinida `println`.

A veces un campo tiene un nombre así y no es un secreto. Marca el campo con `//dovela:logsafe`, en su comentario de documentación o al final de su línea. La búsqueda deja entonces el campo fuera en todas las llamadas de registro. La versión v1.3.0 agregó este uso de la directiva, y una versión anterior la ignora en un campo.

```go
type Part struct {
	Name string
	// PIN es el número de identificación de la pieza, que se imprime en la etiqueta.
	PIN string //dovela:logsafe
}
```

**DOV704 — Cookie fijada en un endpoint idempotente** (advertencia). Un endpoint que acepta un `Idempotency-Key` fija una cookie. Una respuesta repetida nunca lleva `Set-Cookie` (consulta [IDEMPOTENCY.md](IDEMPOTENCY.md#el-contrato-del-cliente)). Por eso, un cliente que repite la solicitud con la misma clave recibe la respuesta guardada sin la cookie. Cuando la cookie contiene un token de renovación que el servidor ya rotó, el cliente conserva el token anterior, y la siguiente renovación falla o parece una reutilización. La versión v1.3.0 agregó esta regla.

La regla se aplica cuando `http.idempotency` está activado en `dovela.json`, porque con ese campo un proyecto declara que usa claves de idempotencia. Comprueba los endpoints que aceptan la clave: los endpoints `POST` y `PATCH` sin `//dovela:noidempotency` que no son un stream de eventos ni un WebSocket. Informa un endpoint que declara la cabecera con `//dovela:header Set-Cookie`. También informa un handler que devuelve un `dovela.Response` cuando el handler, o una función de la capa de entrada que el handler llama, escribe la cabecera. La regla busca el nombre `Set-Cookie` en tres lugares: como clave de un literal de `http.Header` o de `map[string][]string`, como primer argumento de `Set` o `Add` de un `http.Header`, y como índice de una asignación a un `http.Header`. El nombre debe ser una constante, con cualquier combinación de mayúsculas y minúsculas. La regla no ve una cabecera que se escribe en otra capa o con un nombre que no es una constante.

Marca el handler con `//dovela:noidempotency` y escribe el motivo. La directiva también es la corrección: el endpoint ignora entonces la clave, cada solicitud se ejecuta, y cada respuesta lleva su cookie.

**DOV705 — Endpoint con cookie abierto a solicitudes de otros sitios** (advertencia). Un endpoint `POST` público lee una cookie, no recibe cuerpo y no exige ninguna cabecera que pruebe de dónde viene la solicitud. Una página de otro sitio puede enviar esa solicitud con un formulario simple, sin preflight, y el navegador le agrega las cookies del usuario. Esto es una falsificación de solicitudes entre sitios (CSRF). La versión v1.3.0 agregó esta regla.

La regla informa un endpoint cuando se cumplen todas estas condiciones:

1. El método es `POST`. Una página de otro sitio no puede enviar `PUT`, `PATCH` ni `DELETE` sin un preflight. Dovela rechaza el preflight para los orígenes que la configuración de CORS no permite, y nunca permite credenciales. `GET` y `HEAD` no se informan, porque no deberían cambiar el estado.
2. La seguridad es `none`. Cualquier otro esquema necesita `Authorization` o la cabecera de la clave de API, y las dos obligan a hacer un preflight.
3. La entrada lee una cookie, con `cookie:"name"` o `header:"Cookie"`.
4. La entrada no tiene cuerpo. Un cuerpo JSON necesita `Content-Type: application/json`, que obliga a hacer un preflight. Una [subida](CONVENTIONS.md#subidas-de-archivos) necesita uno de sus tipos declarados, y todos ellos obligan a hacer un preflight salvo `text/plain`, que informa DOV117.
5. Ninguna cabecera de la entrada prueba de dónde viene la solicitud.
6. El handler no tiene `//dovela:csrfsafe`.

Para la condición 5, exactamente dos cosas prueban de dónde viene una solicitud:

- **Una cabecera propia obligatoria.** El campo tiene la regla `required` y no tiene `default`. Una cabecera obligatoria solo cuenta cuando un navegador nunca la envía por sí mismo, una página no puede fijarla sin un preflight, y ningún proxy delante de la aplicación la agrega. `X-Requested-With` y `X-CSRF-Token` son cabeceras de ese tipo. La tabla siguiente lista los nombres que el analizador conoce y rechaza. La tabla no puede ser completa. Una cabecera que tu propio proxy agrega a cada solicitud tampoco prueba nada, así que no uses una.
- **Un `Sec-Fetch-Site` obligatorio.** El campo se llama `Sec-Fetch-Site`, y tiene la regla `required`, ningún `default`, y una regla `oneof` cuyos valores son todos `same-origin` o `none`.

Cualquier otro campo `Sec-Fetch-Site` no prueba nada por sí solo. Un campo opcional deja pasar a todo navegador que no envía la cabecera, porque para un parámetro ausente solo se comprueba la regla `required`. El valor `same-site` admite a los subdominios hermanos. Un `default` hace que la regla se cumpla para una solicitud sin la cabecera.

| Nombres que no prueban nada (con cualquier combinación de mayúsculas y minúsculas) | Motivo |
|---|---|
| `Accept`, `Accept-Language`, `Content-Language`, `Content-Type`, `Range` | Una página puede fijarlas sin un preflight. |
| `Accept-Charset`, `Accept-Encoding`, `Connection`, `Content-Length`, `Cookie`, `Cookie2`, `Date`, `DNT`, `Expect`, `Host`, `Keep-Alive`, `Origin`, `Referer`, `Set-Cookie`, `TE`, `Trailer`, `Transfer-Encoding`, `Upgrade`, `Via`, y todo nombre que empieza con `Sec-`, `Proxy-` o `Access-Control-` | El navegador las fija, y una página no puede. |
| `User-Agent`, `Upgrade-Insecure-Requests`, `Cache-Control`, `Pragma`, `Priority`, `Save-Data`, `DPR`, `Width`, `Viewport-Width`, `Device-Memory`, `Downlink`, `ECT`, `RTT`, `If-Modified-Since`, `If-None-Match`, `If-Match`, `If-Unmodified-Since`, `If-Range`, `Authorization`, `Last-Event-ID`, `Ping-From`, `Ping-To` | Un navegador las agrega por sí mismo al envío de un formulario, a una navegación o a un ping. |
| `Forwarded`, `X-Real-IP`, `X-Request-ID`, `X-Correlation-ID`, `True-Client-IP`, `CDN-Loop`, `Traceparent`, `Tracestate`, `Baggage`, `B3`, `X-Cloud-Trace-Context`, y todo nombre que empieza con `X-Forwarded-`, `X-B3-`, `X-Amz` o `CF-` | Los proxies las agregan. |

Para corregir la advertencia, exige una cabecera propia, como hace la receta [Renovar la sesión con una cookie](AUTHENTICATION.md#renovar-la-sesión-con-una-cookie):

```go
type SignOutInput struct {
	Session string `cookie:"__Host-refresh"`
	// Requested obliga a hacer un preflight a una página de otro origen.
	Requested string `header:"X-Requested-With" validate:"required"`
}
```

La directiva `//dovela:csrfsafe` silencia la regla. Escríbela en el comentario de documentación del handler, con el motivo. Declara que una solicitud desde una página de otro sitio es aceptable en este endpoint, o que la aplicación rechaza esa solicitud por otros medios. Con ella aceptas esto: cualquier sitio que el usuario visite puede llamar al endpoint con las cookies del usuario. Un cierre de sesión forzado puede ser aceptable. Un endpoint que renueva una sesión, o que cambia datos, no lo es. El atributo `SameSite` de la cookie no basta para agregar la directiva, porque no detiene a una página de un subdominio hermano. La directiva no cambia CORS ni el tratamiento de la solicitud.

```go
// SignOut borra la cookie de sesión.
//
//dovela:route POST /api/v1/auth/sign-out
//dovela:security none
//dovela:csrfsafe a forced sign-out is harmless
```

La regla solo comprueba la entrada declarada. No ve una cabecera que el handler lee y comprueba en su propio código, en un middleware o en el proxy. En ese caso, agrega la directiva y nombra esa comprobación como motivo.

**DOV706 — Texto de un error enviado al cliente** (advertencia). El texto de un error entra en una parte de un error fault que el cliente lee. El texto de un error de un driver, de la biblioteca estándar o del cliente de otro servicio está escrito para un log. Puede nombrar tablas, hosts, archivos y consultas. La versión v1.3.0 agregó esta regla.

La regla comprueba estos lugares, en cada función de las capas:

- el argumento de `WithDetail`;
- el segundo argumento de `WithField` y de `WithExtension`;
- el `Message` de un literal de `fault.FieldError`;
- el mensaje de `fault.New` y de los constructores por tipo, como `fault.Invalid` y `fault.NotFound`.

En esos lugares, informa los valores siguientes:

- `err.Error()`, cuando el tipo de `err` es la interfaz `error`, otra interfaz, o un tipo declarado fuera del módulo;
- `fmt.Sprint`, `fmt.Sprintf` o `fmt.Sprintln` con ese texto o ese error entre sus argumentos, salvo que el verbo no imprima el texto, como `%T` o `%d`;
- una concatenación con `+` y una función del paquete `strings` con ese texto;
- una variable local que recibe uno de esos valores con `=` o `+=`, seguida a través de cuatro variables como máximo.

```go
// Se informa: el texto del driver llega al cliente.
return domain.ErrPaymentFailed.WithDetail(err.Error())

// No se informa: la causa se registra y nunca se envía.
return domain.ErrPaymentFailed.Wrap(err)
```

Envía un texto fijo, y conserva la causa con `Wrap(err)`. La regla no informa el `Error()` de un tipo de error que declara el módulo, porque la aplicación escribe ese texto. Por el mismo motivo, no informa un error que el módulo declara con un texto constante, como en `var ErrISBN = errors.New("the ISBN is not valid")`. Esto vale para una variable de nivel de paquete de un paquete de las capas que el código nombra directamente, como en `domain.ErrISBN.Error()`, y `fmt.Errorf` con una constante como único argumento cuenta de la misma forma. La regla sigue informando el `Error()` de un valor de tipo `error` que viene de cualquier otro lugar, como el resultado de una función del dominio, porque el analizador no sabe qué error contiene ese valor. Si ese texto está escrito para el cliente, usa `//dovela:public` como se describe más abajo. Tampoco informa el `Error()` de un `*fault.Error`. Ten cuidado con este último caso: el texto de un `*fault.Error` contiene su código, su mensaje y su detalle, y también el texto de una causa fijada con `Wrap`. Para copiar el texto de un error fault en otro, usa sus métodos `Message()` y `Detail()` y no `Error()`.

Esta regla es una comprobación parcial. Sigue el texto dentro de una sola función. No sigue un texto que viene de un campo de una struct, del resultado de otra función de la aplicación o de un parámetro. No comprueba los campos del cuerpo de una respuesta.

A veces el texto está escrito para el cliente, como en una biblioteca de validación cuyos mensajes están pensados para mostrarse. Marca la sentencia o toda la función con `//dovela:public` y escribe el motivo. La directiva va en el comentario de documentación de la función, en la línea anterior a la sentencia o al final de su línea, igual que `//dovela:trustedsql`. La versión v1.3.0 agregó este uso de la directiva, y una versión anterior la ignora en esos lugares.

```go
// Los mensajes del validador están escritos para el usuario.
//dovela:public
return domain.ErrInvalidOrder.WithDetail(err.Error())
```

### Nombres que parecen secretos

DOV702 y DOV703 dividen un nombre en palabras. Por ejemplo, `APIKey`, `api_key`, `x-api-key` y `user.apiKey` terminan todos en las palabras `api key`. Luego, las reglas comparan las últimas palabras del nombre con esta lista: `password`, `passwd`, `passphrase`, `pwd`, `password hash`, `pwd hash`, `secret`, `api key`, `private key`, `secret key`, `signing key`, `salt`, `otp`, `pin`, `ssn`, `card number`, `cvv`, `cvc`, `token`, `cookie` y `set cookie`. La palabra `token` no cuenta cuando sigue a `page`, `next`, `prev`, `previous`, `continuation`, `cursor`, `sync`, `resume` o `csrf`. Por eso, `PasswordHash`, `client_secret` y `AccessToken` se tratan como secretos, mientras que `PasswordChangedAt`, `TokenType` y `next_page_token` no.

## Restricciones de build

Dovela carga los paquetes de las capas de la misma forma que `go build` en la máquina que lo ejecuta, sin etiquetas de build adicionales. Carga los archivos del build por defecto para ese sistema operativo y esa arquitectura. No analiza los archivos que quedan excluidos por una línea `//go:build` o por un nombre como `store_linux.go`. Las reglas y el código generado no ven las rutas, los puertos, los constructores ni los errores de esos archivos. Estos archivos tampoco forman parte del digest que compara `dovela check`, por lo que editarlos no marca el código generado como desactualizado. Un paquete con `x_linux.go` y `x_windows.go` podría incluso producir código generado distinto en cada plataforma.

No uses etiquetas de build ni nombres de archivo propios de un sistema operativo en el código de las capas. Mueve el código específico de una plataforma a un paquete fuera de las capas, y llama a ese paquete desde un adaptador de salida. Ejecuta `dovela generate` y `dovela check` en la misma plataforma que la CI. DOV005 informa una advertencia por cada archivo excluido de un paquete de una capa.
