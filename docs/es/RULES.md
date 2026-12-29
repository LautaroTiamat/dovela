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
| DOV600 | Símbolo exportado sin documentar | advertencia | |
| DOV700 | Autorización a nivel de objeto sin comprobar | advertencia | `//dovela:shared` |
| DOV701 | SQL construido a partir de texto | advertencia | `//dovela:trustedsql` |
| DOV702 | Secreto en una respuesta | advertencia | `//dovela:public` |
| DOV703 | Secreto en un log | advertencia | `//dovela:logsafe` |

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

Estas cuatro directivas van en el comentario de documentación de un método handler, junto con `//dovela:route`. En cualquier otra función es un error. En cualquier otro lugar es una advertencia: la directiva no hace nada allí, y ningún endpoint recibe lo que declara. Algunos ejemplos son el tipo del handler, un campo, una sentencia y un comentario que una línea en blanco separa del método. El tipo de un handler no pasa estas directivas a sus métodos.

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

La parte de la regla sobre GORM se aplica a los módulos que usan GORM, es decir, cuando una capa importa `gorm.io/gorm` o la capa de salida tiene modelos de GORM. La parte sobre `database/sql` se aplica a los módulos que importan `contrib/sqldovela`. Las simulaciones siguen desactivadas mientras algún adaptador tenga este problema. Con `simulation.disabled`, la regla no se comprueba en absoluto. Actívalo solo si no quieres simulaciones.

## Documentación

**DOV600 — Símbolo exportado sin documentar** (advertencia). Un tipo exportado de una capa no tiene comentario de documentación.

## Seguridad

Estas reglas buscan errores de seguridad comunes. Son heurísticas, por lo que producen advertencias. Cada regla tiene una directiva que registra tu decisión de que un caso informado es aceptable. Escribe el motivo junto a la directiva.

**DOV700 — Autorización a nivel de objeto sin comprobar** (advertencia). Un endpoint acepta tokens bearer (`bearer` o `apikey bearer`) y tiene parámetros de path, como en `GET /orders/{id}`. Sin embargo, nada de lo que alcanza el endpoint lee el llamador. Ninguna función de su flujo usa `dovela.PrincipalFrom` o un `dovela.Principal`. El flujo incluye el handler, los casos de uso y los adaptadores que llama, y cada implementación a la que se llega a través de los puertos. Como resultado, cualquiera que tenga un token válido puede leer o cambiar cualquier pedido adivinando IDs. Este problema se llama autorización a nivel de objeto rota, o IDOR. Carga el recurso por su ID *y* su dueño, y responde 404 cuando el recurso no pertenece al llamador. Consulta [Autorización a nivel de objeto](AUTHENTICATION.md#autorización-a-nivel-de-objeto). Si cualquier llamador autenticado puede acceder a cualquier recurso, como en un catálogo compartido, marca el handler con `//dovela:shared`. La regla no informa los endpoints que solo aceptan claves de API, porque una clave de API identifica a un servicio de confianza y no a un usuario. Tampoco informa los endpoints públicos. Una llamada a un paquete del módulo fuera de las capas cuenta como lectura del llamador cuando ese paquete importa el paquete `dovela`, porque el analizador no lee el código de ese paquete.

**DOV701 — SQL construido a partir de texto** (advertencia). La regla informa el texto SQL que se construye a partir de valores que no son constantes. El texto puede construirse por concatenación, con formato (`fmt.Sprintf`), con una unión (`strings.Join`), o escribiéndolo en un `strings.Builder` o un `bytes.Buffer`. La regla comprueba el texto SQL que se pasa a estas API:

- `database/sql`: `Query`, `QueryRow`, `Exec`, `Prepare` y sus formas `Context`, en `*sql.DB`, `*sql.Tx`, `*sql.Conn` y en interfaces de consulta como `sqldovela.Querier` o el `DBTX` de sqlc.
- sqlx y pgx.
- GORM: `Raw`, `Exec`, `Where`, `Or`, `Not`, `Order`, `Group`, `Having`, `Select`, `Joins`, `InnerJoins`, `Distinct`, `Table` y `Pluck`, cuando el argumento es una cadena.

El SQL construido de esta forma permite la inyección de SQL. Mantén el SQL constante y pasa los valores como argumentos, con marcadores `?` o `$1`. La regla sigue las variables locales de la función, por lo que no informa los patrones habituales. Algunos ejemplos son `q += " AND author = ?"` para un filtro opcional, los marcadores construidos con `strconv.Itoa` o `strings.Repeat`, y los números formateados con `%d`. La regla tampoco informa el texto que la función recibe como parámetro, porque el origen de ese texto no se ve dentro de la función. Lo que la función añade a ese parámetro se comprueba como cualquier otra parte, de modo que `q += " AND " + col` se informa cuando `col` no es una constante. Una asignación que añade texto después del parámetro, como `q = q + " LIMIT 10"` o `q = fmt.Sprintf("%s LIMIT %d", q, n)`, se lee igual que `q += " LIMIT 10"`. A veces solo entran en el texto identificadores de una lista fija permitida, como una columna de orden. En ese caso, marca la sentencia o la función entera con `//dovela:trustedsql` y escribe el motivo. Coloca la directiva en la línea anterior a la sentencia o al final de su línea:

```go
// La columna es una de sortColumns, comprobada más arriba.
//dovela:trustedsql
rows, err := q.QueryContext(ctx, "SELECT id, title FROM books ORDER BY "+column)
```

La línea anterior a un `if`, un `switch` o un `for` cubre cada llamada de su encabezado, aunque el encabezado ocupe varias líneas. No cubre el cuerpo. La regla también sigue las funciones auxiliares de las capas que devuelven el texto SQL, y las comprueba como si su código estuviera escrito en la llamada. Un argumento que la función auxiliar agrega al texto, por concatenación, con formato o con una unión, debe ser seguro en la llamada, igual que si estuviera escrito en línea. Por ejemplo, `where(column)` con `func where(c string) string { return "WHERE " + c }` se informa, mientras que `where("id = 1")` no. Una función auxiliar con un resultado con nombre y un `return` sin valores se comprueba de la misma forma. Marca la función auxiliar con `//dovela:trustedsql` cuando sus partes son de confianza, o marca la sentencia que la llama.

**DOV702 — Secreto en una respuesta** (advertencia). Un campo de un tipo que devuelve un handler tiene un nombre que parece de un secreto, por lo que cada respuesta envía ese campo al cliente. La búsqueda sigue structs anidadas, punteros, slices, maps y structs incrustadas. Comprueba tanto el nombre en Go como el nombre en JSON. La regla omite los campos con la etiqueta `json:"-"`, los campos que no contienen texto, bytes ni un entero, como los campos booleanos (`HasPassword`), los campos cuyo tipo se codifica a sí mismo (`MarshalJSON`, `MarshalText`) y los campos de tipos declarados fuera de las capas. Quita el campo del tipo de la respuesta, o agrégale la etiqueta `json:"-"`. A veces el cliente debe recibir el campo, como el token que emite un endpoint de inicio de sesión. En ese caso, marca el campo con `//dovela:public`, en su comentario de documentación o al final de su línea.

**DOV703 — Secreto en un log** (advertencia). Una llamada de registro escribe un valor cuyo nombre parece de un secreto. La regla comprueba las llamadas a `log/slog` (`slog.Info`, `Logger.ErrorContext`, `slog.String`, `slog.Any`... y `With`, `Group`), y las llamadas a las funciones `Print`, `Fatal` y `Panic` de `log`. El valor puede ser una variable o un campo (`password`, `req.Token`). También puede ser un valor registrado bajo una clave con ese tipo de nombre (`slog.Info("login", "api_key", k)`). La regla no informa las constantes (un marcador `"***"`), los booleanos ni los valores que implementan `slog.LogValuer`, porque esos valores eligen cómo se registran. Registra una forma ocultada del valor, o deja el valor fuera. Si el valor no es un secreto, marca la sentencia o la función con `//dovela:logsafe`. Igual que en DOV701, la línea anterior a un `if`, un `switch` o un `for` cubre las llamadas de su encabezado. La regla también informa un campo de entrada enlazado con `cookie:"name"` que se registra, sea cual sea su nombre, porque las cookies suelen llevar credenciales. Lo mismo vale para un campo enlazado con `header:"Cookie"`, que contiene todas las cookies del host.

### Nombres que parecen secretos

DOV702 y DOV703 dividen un nombre en palabras. Por ejemplo, `APIKey`, `api_key`, `x-api-key` y `user.apiKey` terminan todos en las palabras `api key`. Luego, las reglas comparan las últimas palabras del nombre con esta lista: `password`, `passwd`, `passphrase`, `pwd`, `password hash`, `pwd hash`, `secret`, `api key`, `private key`, `secret key`, `signing key`, `salt`, `otp`, `pin`, `ssn`, `card number`, `cvv`, `cvc`, `token`, `cookie` y `set cookie`. La palabra `token` no cuenta cuando sigue a `page`, `next`, `prev`, `previous`, `continuation`, `cursor`, `sync`, `resume` o `csrf`. Por eso, `PasswordHash`, `client_secret` y `AccessToken` se tratan como secretos, mientras que `PasswordChangedAt`, `TokenType` y `next_page_token` no.

## Restricciones de build

Dovela carga los paquetes de las capas de la misma forma que `go build` en la máquina que lo ejecuta, sin etiquetas de build adicionales. Carga los archivos del build por defecto para ese sistema operativo y esa arquitectura. No analiza los archivos que quedan excluidos por una línea `//go:build` o por un nombre como `store_linux.go`. Las reglas y el código generado no ven las rutas, los puertos, los constructores ni los errores de esos archivos. Estos archivos tampoco forman parte del digest que compara `dovela check`, por lo que editarlos no marca el código generado como desactualizado. Un paquete con `x_linux.go` y `x_windows.go` podría incluso producir código generado distinto en cada plataforma.

No uses etiquetas de build ni nombres de archivo propios de un sistema operativo en el código de las capas. Mueve el código específico de una plataforma a un paquete fuera de las capas, y llama a ese paquete desde un adaptador de salida. Ejecuta `dovela generate` y `dovela check` en la misma plataforma que la CI. DOV005 informa una advertencia por cada archivo excluido de un paquete de una capa.
