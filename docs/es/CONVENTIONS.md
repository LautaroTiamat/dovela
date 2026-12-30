# Convenciones

[English](../CONVENTIONS.md) · **Español**

Dovela reconoce un conjunto pequeño de patrones de código. Cuando tu código los sigue, el framework genera a partir de él rutas, cableado, documentación y trazas. Cuando tu código no cumple alguno, el build falla. El diagnóstico nombra la regla (`DOVxxx`), indica la posición y ofrece una pista. [RULES.md](RULES.md) enumera todas las reglas. El [README](../../README.es.md#comandos) enumera los comandos de la herramienta `dovela`.

## dovela.json

El archivo `dovela.json` se ubica en la raíz del módulo. Este es un ejemplo:

```json
{
  "version": 1,
  "app": { "name": "Bookstore", "version": "1.0.0", "description": "Books with stock and sales." },
  "output": "internal/dovelagen",
  "layers": {
    "domain":      ["internal/domain"],
    "ports":       ["internal/ports"],
    "application": ["internal/app"],
    "inbound":     ["internal/adapters/rest"],
    "outbound":    ["internal/adapters/store"]
  },
  "security": { "default": "apikey", "apiKeyHeader": "X-API-Key" },
  "rules": { "allowUndocumented": false },
  "simulation": { "disabled": false },
  "database": { "outages": true, "conflicts": true },
  "resilience": { "breakers": true, "overload": true },
  "http": { "idempotency": true },
  "schemas": { "responseRequired": true, "responseNullable": true, "errorExamples": true }
}
```

| Campo | Significado |
|---|---|
| `version` | Versión del formato de este archivo. Es obligatorio. El valor actual es `1`. |
| `app` | Nombre, versión y descripción de la aplicación. Se muestran en la documentación y en OpenAPI. `app.name` es obligatorio. |
| `output` | Directorio del paquete generado. El valor por defecto es `internal/dovelagen`. |
| `layers` | Patrones de paquetes de cada capa, relativos a la raíz del módulo. Un patrón de la forma `dir/...` incluye los subpaquetes. Cada capa necesita al menos un patrón. Cada patrón debe coincidir con algún paquete (DOV003). Cada paquete pertenece a una sola capa (DOV004). |
| `security.default` | Seguridad de los endpoints que no tienen la directiva `//dovela:security`. Los valores son `apikey` (el valor por defecto), `bearer`, `apikey bearer` (cualquiera de los dos) y `none`. Consulta [AUTHENTICATION.md](AUTHENTICATION.md). |
| `security.apiKeyHeader` | Cabecera que lleva las claves de API. El valor por defecto es `X-API-Key`. |
| `rules.allowUndocumented` | Informa como advertencias, en lugar de errores, los comentarios de documentación que faltan en endpoints, puertos y métodos de puertos (DOV108). |
| `simulation.disabled` | Desactiva las simulaciones. También desactiva las comprobaciones de la unidad de trabajo que mantienen seguras las simulaciones (DOV500, DOV501 y DOV502). |
| `database.outages` | Documenta `503 database_unavailable` en cada endpoint que llega a la base de datos. Actívalo cuando abras la base de datos con `Open` o `Setup` de `gormdovela` o `sqldovela`, porque estas funciones devuelven esa respuesta (consulta [CONFIGURATION.md](CONFIGURATION.md)). Desactivado por defecto. |
| `database.conflicts` | Documenta `503 transaction_conflict` en cada endpoint que llega a la base de datos. Actívalo cuando abras la base de datos con `gormdovela` o `sqldovela` y un paquete de dialecto. Estos paquetes devuelven esa respuesta cuando el servidor de base de datos aborta una transacción por un conflicto con otra transacción (consulta [DATABASES.md](DATABASES.md#conflictos)). Desactivado por defecto. |
| `resilience.breakers` | Genera un circuit breaker alrededor de cada llamada a un puerto de salida. También documenta `503 dependency_unavailable` en los endpoints que llaman a un puerto de salida. Consulta [RESILIENCE.md](RESILIENCE.md). Desactivado por defecto. Cuando está desactivado, el código generado no cambia. |
| `resilience.overload` | Documenta `503 overloaded` en cada endpoint. Úsalo en los servicios que configuran `HTTP_MAX_IN_FLIGHT` o que se ejecutan con un límite de memoria, porque la guarda de memoria también devuelve esta respuesta. Solo cambia la documentación. Desactivado por defecto. |
| `http.idempotency` | Documenta la cabecera `Idempotency-Key` en cada endpoint `POST` y `PATCH` que la acepta. También documenta la cabecera de respuesta `Idempotent-Replayed` y los errores `400 invalid_idempotency_key`, `409 idempotency_in_progress`, `422 idempotency_key_reused` y `503 dependency_unavailable`. Actívalo cuando el servicio se ejecuta con `HTTP_IDEMPOTENCY` activada (consulta [IDEMPOTENCY.md](IDEMPOTENCY.md#en-la-documentación-y-en-openapi)). Solo cambia la documentación. Desactivado por defecto. |
| `schemas.responseRequired` | Enumera como obligatorias, en los tipos struct que el servicio solo envía, todas las propiedades que siempre se escriben. Consulta [Campos obligatorios y anulables de las respuestas](#campos-obligatorios-y-anulables-de-las-respuestas). Solo cambia la documentación. Desactivado por defecto. |
| `schemas.responseNullable` | Indica, en los mismos tipos, exactamente qué propiedades pueden ser `null`: una lista o un mapa nil se envía como `null`. Solo cambia la documentación. Desactivado por defecto. |
| `schemas.errorExamples` | Agrega al documento OpenAPI un ejemplo de cada código de error de cada respuesta, y enumera en el catálogo de errores los nombres de las [extensiones](#extensiones-de-error) de cada error. Solo cambia la documentación. Desactivado por defecto. |

Los campos desconocidos se rechazan. Así se evita que una errata desactive una configuración sin aviso. El archivo se comprueba antes que nada, y sus problemas se informan como DOV001. El archivo debe cumplir estas reglas:

- `version` no puede ser más nueva que la versión de Dovela que lee el archivo.
- `app.name` contiene solo letras, dígitos, espacios, `.`, `_` y `-`. Empieza con una letra o un dígito y tiene como máximo 64 caracteres.
- `output` y los patrones de las capas son rutas limpias dentro del módulo. Son relativas a la raíz del módulo y usan barras normales (`/`).
- El último directorio de `output` da el nombre al paquete generado. Se pasa a minúsculas y se quitan los caracteres que un nombre de paquete no admite. Por ejemplo, `internal/dovela-gen` da `dovelagen`. El resultado no debe ser una palabra reservada de Go.
- `security.apiKeyHeader` tiene de 1 a 64 caracteres. Solo se admiten letras, dígitos y `-`.

`go tool dovela init` escribe un `dovela.json` inicial. La aplicación toma el nombre del último elemento de la ruta del módulo, sin el sufijo `/vN`, o el de la opción `-name`. Las capas son `internal/domain/...`, `internal/ports/...`, `internal/app/...`, `internal/adapters/http/...` e `internal/adapters/db/...`. Ajusta los patrones a tus paquetes.

## Capas e importaciones

Las dependencias apuntan hacia adentro. La tabla muestra qué capas puede importar cada capa.

| Capa | Puede importar |
|---|---|
| dominio | ninguna otra capa |
| puertos | dominio |
| aplicación | puertos, dominio |
| adaptadores de entrada | puertos, dominio |
| adaptadores de salida | puertos, dominio |

Un paquete siempre puede importar otros paquetes de su propia capa. Ninguna capa puede importar el paquete generado. Solo la raíz de composición (`main`) lo importa. Los paquetes que están fuera de las capas, como `cmd/` y las utilidades compartidas, no se comprueban. Sin embargo, una capa que llega a una capa prohibida a través de uno de esos paquetes sigue siendo un error. Todas estas infracciones se informan como DOV010.

## Errores

Declara cada error que un cliente puede ver como una variable de nivel de paquete. El lugar habitual es la capa de dominio.

```go
var (
	// ErrBookNotFound se devuelve cuando ningún libro tiene el ID pedido.
	ErrBookNotFound = fault.NotFound("book_not_found", "The book does not exist.")
	// ErrOutOfStock se devuelve cuando una venta pide más ejemplares de los disponibles.
	ErrOutOfStock = fault.Conflict("out_of_stock", "There are not enough copies in stock.")
)
```

El código y el mensaje deben ser cadenas constantes (DOV400). Los códigos deben ser únicos (DOV401). Un código usa snake_case. Empieza con una letra minúscula, contiene solo letras minúsculas, dígitos y `_`, y tiene como máximo 64 caracteres. Los códigos forman parte del contrato de tu API. No reutilices los códigos que devuelve el propio framework, como `invalid_input`. Reutilizar uno de ellos produce una advertencia DOV401. El constructor determina el estado HTTP.

| Constructor | Estado |
|---|---|
| `fault.Invalid` | 400 |
| `fault.Unauthenticated` | 401 |
| `fault.Forbidden` | 403 |
| `fault.NotFound` | 404 |
| `fault.Conflict` | 409 |
| `fault.PreconditionFailed` | 412 |
| `fault.TooLarge` | 413 |
| `fault.Unprocessable` | 422 |
| `fault.PreconditionRequired` | 428 |
| `fault.RateLimited` | 429 |
| `fault.NotImplemented` | 501 |
| `fault.Unavailable` | 503 |
| `fault.Internal` | 500 |

`fault.New(kind, code, message)` hace lo mismo con una constante `fault.Kind`, como `fault.KindNotFound`.

Usa `fault.NotImplemented` cuando este despliegue no ofrece la operación en absoluto, para ningún llamador. Por ejemplo, una funcionalidad desactivada o una funcionalidad cuyas tablas faltan en la base de datos. Los clientes no deberían reintentar un `501`. No lo uses para una caída: una dependencia que está caída por ahora es `fault.Unavailable`. Marca una funcionalidad como no ofrecida solo a partir de una respuesta definitiva, como "la tabla no existe". Una comprobación que falla, como un timeout o un error de inicio de sesión, debe hacer fallar `/readyz` en su lugar. De lo contrario, una caída breve al arrancar desactiva la funcionalidad durante toda la vida de la réplica. Un `501` se registra en el nivel `WARN`, como un `4xx`, y nunca lo guarda la [idempotencia](IDEMPOTENCY.md) ni lo cuentan los [circuit breakers](RESILIENCE.md). Un consumidor de [messaging](TRANSPORTS.md#consumir) mueve el mensaje a los mensajes muertos en lugar de reintentarlo.

Devuelve la variable tal cual, o una copia con más contexto. Estos métodos crean esa copia:

- `ErrBookNotFound.WithDetail("book 42")` agrega un detalle que el cliente ve después del mensaje.
- `.WithField("isbn", "is taken")` agrega un error para un campo. `.WithFieldErrors(...)` agrega varios.
- `.Wrap(err)` agrega una causa. La causa nunca se envía al cliente. Queda en la cadena de errores y se registra en el log cuando la respuesta es un 5xx. Para un `501`, se registra solo en el nivel `DEBUG`.
- `.WithRetryAfter(5 * time.Second)` envía una cabecera `Retry-After`, redondeada hacia arriba a segundos enteros. Está pensada para `fault.Unavailable` y `fault.RateLimited`. Una duración de cero o menos quita la cabecera.
- `.WithExtension("legacy_code", "204")` agrega un miembro al objeto `extensions` del documento de problema. Consulta [extensiones de error](#extensiones-de-error).

También puedes construir una variable a partir de otra, como en `var ErrSoldOut = ErrOutOfStock.WithDetail("…")`. La nueva variable comparte el código de la original. Una variable que es otro error, como en `var ErrMissing = domain.ErrBookNotFound`, o que lo envuelve, como en `var ErrMissing = fmt.Errorf("catalog: %w", domain.ErrBookNotFound)`, también representa ese error. Con varios verbos `%w`, representa el error del primero. Una variable que el código asigna otra vez no es una copia: los endpoints que la devuelven documentan cada error guardado en ella. `errors.Is(err, ErrBookNotFound)` coincide con todas estas copias, porque compara códigos. Para las pruebas y los logs, `fault.CodeOf(err)` devuelve el código del primer error de `fault` en la cadena, o `""` si no hay ninguno. `fault.KindOf(err)` devuelve su tipo, o `fault.KindInternal` si no hay ninguno. `fault.As(err)` devuelve ese error de `fault` en sí, y `false` si no hay ninguno.

El analizador sigue las llamadas desde cada handler hacia los casos de uso, los puertos y el dominio. Registra qué errores puede devolver cada endpoint. Esos errores aparecen en las respuestas del endpoint, en OpenAPI (`x-dovela-errors`) y como salidas en el diagrama de flujo. Una comparación, como `errors.Is(err, ErrBookNotFound)` o `err == ErrBookNotFound`, no cuenta como devolver el error, salvo que la rama devuelva el error comparado. El analizador también sigue las funciones y los errores guardados en tablas y en campos de structs, y las llamadas a través de interfaces y de parámetros de tipo (ver [DOV403](RULES.md) y [DOV404](RULES.md)). Un error creado dentro de una función, como en `return fault.NotFound("x", "…")`, se documenta con su estado cuando su código es constante, y se informa una advertencia DOV400. Cualquier otro error se convierte en un `500 internal_error`. La respuesta muestra solo un mensaje genérico, y el error se registra en el log con el ID de la solicitud. El análisis no depende de los valores. [Errores del código compartido](#errores-del-código-compartido) explica qué significa esto para el código que atiende a muchos recursos.

### Extensiones de error

Una extensión lleva un valor que los clientes leen por nombre, como el código de un sistema heredado. `WithExtension(name, value)` devuelve una copia del error con un miembro más en el objeto `extensions` del documento de problema (RFC 9457). Definir otra vez un nombre reemplaza su valor. `Extensions()` devuelve una copia de los miembros.

```go
// ErrRuleFailed se devuelve cuando el sistema heredado rechaza una operación.
var ErrRuleFailed = fault.Unprocessable("rule_failed", "A business rule of the legacy system failed.")

func legacyError(code int) error {
	return ErrRuleFailed.WithExtension("legacy_code", strconv.Itoa(code))
}
```

El cliente recibe este documento:

```json
{"type":"about:blank","title":"Unprocessable Entity","status":422,"detail":"A business rule of the legacy system failed.","instance":"/api/v1/orders","code":"rule_failed","request_id":"8f2c…","extensions":{"legacy_code":"204"}}
```

Se aplican estas reglas:

- Un nombre está en snake_case y tiene como máximo 60 bytes, como `legacy_code`. Un valor es UTF-8 válido y tiene como máximo 256 bytes. Los valores son cadenas, así que envía un número como texto, como `"204"`.
- Un error tiene como máximo 16 extensiones.
- Un nombre o un valor que no cumple estas reglas queda fuera, y también un nombre número 17. El error se envía igual, y el runtime registra en el nivel `DEBUG` los nombres que dejó fuera. El analizador informa los nombres y valores constantes que no cumplen las reglas (DOV405).
- Una extensión no cambia la identidad del error. `errors.Is` sigue comparando códigos, y el endpoint documenta el código de la variable.
- Un documento sin extensiones no tiene el miembro `extensions`.

Las extensiones se muestran a los clientes. Son un canal que controla la aplicación, igual que el detalle. Nunca pongas en ellas secretos, `err.Error()` ni el texto de un driver de base de datos. `dovela check` advierte cuando el texto de un error entra en una extensión, un detalle, un mensaje de campo o el mensaje de un error fault (DOV706). Los streams de eventos, los WebSockets y las repeticiones idempotentes envían el mismo documento. `dovela.Problem.Extensions` entrega los miembros a los transportes, y `grpcdovela` los agrega a `ErrorInfo` como `ext_<name>` ([transportes](TRANSPORTS.md#llamadas)). El esquema `DovelaProblem` de OpenAPI describe el objeto `extensions`.

Con `schemas.errorExamples` en `dovela.json`, el catálogo de errores de la documentación enumera los nombres de las extensiones de cada error, y el ejemplo del error en OpenAPI los nombra. El analizador encuentra un nombre cuando es una constante y `WithExtension` se llama sobre una variable de error o sobre un constructor de `fault`, también después de otros métodos como `WithDetail`. No encuentra un nombre que se fija sobre una variable local o sobre el parámetro de una función auxiliar. Los valores nunca se registran, tampoco cuando son constantes. El manifiesto y el documento OpenAPI llegan a todos los lectores de la documentación, y un valor puede ser una dirección interna u otro detalle que solo deberían ver quienes llaman al endpoint.

## Puertos

Los puertos son interfaces exportadas de la capa de puertos.

```go
// Catalog administra los libros a la venta.
type Catalog interface {
	// AddBook agrega un libro al catálogo.
	AddBook(ctx context.Context, cmd CreateBook) (*domain.Book, error)
}

// BookRepository guarda libros.
type BookRepository interface {
	// Save inserta un libro nuevo y le asigna su ID.
	Save(ctx context.Context, b *domain.Book) error
}
```

- Un puerto implementado por un tipo de la capa de aplicación es un puerto **de entrada**. Representa un caso de uso.
- Un puerto implementado por un adaptador de salida es un puerto **de salida**. Un puerto que devuelve un constructor de salida también es de salida. Esto vale tanto si el tipo devuelto pertenece a la capa de salida como si pertenece a otro paquete.
- Cada puerto necesita una implementación (DOV200). Un puerto de entrada puede tener como máximo una implementación en la capa de aplicación (DOV201). Cuando varios adaptadores de salida implementan el mismo puerto, marca con `//dovela:primary` el constructor que se debe usar (DOV301). Un puerto no puede ser genérico, y todos sus métodos deben ser exportados (DOV202).
- Los puertos y sus métodos necesitan comentarios de documentación (DOV108). Esos comentarios se convierten en la documentación.

Cada puerto que recibe un constructor se envuelve en un decorador de trazas generado. Cada método cuyo primer parámetro es un `context.Context` abre un span llamado `<Puerto>.<Método>`. El span registra la capa y la implementación. La capa es aplicación para los puertos de entrada y salida para los puertos de salida. Los demás métodos pasan sin span. Como resultado, las simulaciones muestran cada llamada con su capa, implementación, duración y error, y tu aplicación no necesita código de trazas.

## Unidad de trabajo

Un método de puerto que recibe una `func(context.Context) error` es una unidad de trabajo.

```go
// UnitOfWork ejecuta una función de forma atómica.
type UnitOfWork interface {
	// WithinTx ejecuta fn en una transacción.
	WithinTx(ctx context.Context, fn func(ctx context.Context) error) error
}
```

Los casos de uso que la llaman se marcan como *transaccionales*. El diagrama de flujo dibuja el marco de la transacción alrededor de ellos. Con GORM, el adaptador de salida incrusta `gormdovela.TxManager`.

```go
// UnitOfWork implementa ports.UnitOfWork con transacciones de la base de datos.
type UnitOfWork struct{ *gormdovela.TxManager }

// NewUnitOfWork crea la unidad de trabajo.
func NewUnitOfWork(db *gorm.DB) *UnitOfWork { return &UnitOfWork{gormdovela.NewTxManager(db)} }
```

**Los adaptadores de salida deben acceder a la base de datos a través del contexto de la solicitud**, con `gormdovela.Conn(ctx, r.db)`. Así, cada consulta se une a la transacción en curso. Esto incluye la transacción de una simulación, que siempre se revierte. Si un adaptador usa `r.db` directamente, el build falla con DOV500, porque una simulación escribiría datos reales. El mismo acceso en el código de otra capa es una advertencia (DOV501), y también lo es una sentencia en un handle de sqlx o de pgx (DOV502). Estas advertencias no desactivan las simulaciones. La consola de la documentación nombra los lugares que una simulación no revierte.

La misma regla se aplica a `database/sql`, con `sqldovela.Conn(ctx, r.db)`. Usa `sqldovela.WithinTx` o `sqldovela.TxManager` para implementar la unidad de trabajo. Consulta [Bases de datos](DATABASES.md).

### Funciones auxiliares de repositorio

`gormdovela` convierte los resultados habituales de GORM en errores del dominio. Esto mantiene breves los repositorios.

```go
// Get carga un libro, o devuelve domain.ErrBookNotFound.
func (r *BookStore) Get(ctx context.Context, id int64) (domain.Book, error) {
	row, err := gormdovela.Get[bookRow](gormdovela.Conn(ctx, r.db).Where("id = ?", id), domain.ErrBookNotFound)
	return row.toDomain(), err
}

// Update guarda un libro que sigue en la versión from.
func (r *BookStore) Update(ctx context.Context, b domain.Book, from int64) error {
	res := gormdovela.Conn(ctx, r.db).Model(&bookRow{}).
		Where("id = ? AND version = ?", b.ID, from).
		Updates(map[string]any{"title": b.Title, "version": gorm.Expr("version + 1")})
	return gormdovela.Applied(res, domain.ErrBookChanged, domain.ErrDuplicateISBN)
}
```

- `Get[M](q, notFound)` ejecuta `Take` y devuelve `notFound` cuando no existe ninguna fila. Cuenta como una lectura de la tabla de `M`.
- `Applied(res, notFound, duplicate)` devuelve `notFound` cuando una escritura no modificó ninguna fila. Devuelve `duplicate` ante una clave duplicada, que GORM informa como `gorm.ErrDuplicatedKey`. Esto requiere la opción `TranslateError`, que `gormdovela.Open` activa. En cualquier otro caso, devuelve el error de la sentencia. Pasa `nil` para un resultado que no esperas.
- Ambas funciones reciben los errores del dominio como argumentos. Por eso, el analizador sigue viendo esos errores y los documenta en cada endpoint que llega al repositorio.

## Constructores y cableado

Cada handler, caso de uso y adaptador que participa en una solicitud necesita un constructor exportado llamado `NewXxx`. El constructor debe estar en la capa de aplicación, de entrada o de salida. Un constructor devuelve `T`, `*T` o un puerto, seguido opcionalmente de un `error`. No puede ser variádico. Cuando los métodos del handler tienen un receptor puntero, el constructor debe devolver el puntero (DOV300, DOV303). Las funciones genéricas no se consideran constructores. Los parámetros de los constructores se resuelven de la siguiente manera:

- Un parámetro de tipo **puerto** recibe la implementación del puerto, envuelta en el decorador de trazas.
- Un parámetro cuyo tipo devuelve otro constructor recibe el resultado de ese constructor.
- Cualquier otro parámetro, como `*gorm.DB` o una struct de configuración, se convierte en un campo de la struct generada `Deps`. El comentario del campo indica qué constructor lo necesita. Los campos que pueden ser nil (punteros, interfaces y maps) se comprueban. Un valor nil hace fallar `New` con `<paquete>: Deps.<Campo> is required`.

Cada campo de `Deps` toma el nombre del tipo del parámetro. Por ejemplo, `*gorm.DB` da `DB`, y `Config` da `Config`. Cuando dos tipos tienen el mismo nombre, se antepone el nombre del paquete (`GormDB`). Si ese nombre sigue ocupado, se agrega un número al final. Un parámetro de un tipo sin nombre, como `string` o `[]string`, recibe un campo con el nombre del parámetro. Los parámetros del mismo tipo con nombre comparten un campo y reciben el mismo valor. Para los tipos cuyo tipo subyacente es básico, como `time.Duration`, eso suele ser un error, y DOV305 lo advierte.

Si varios constructores pueden satisfacer una dependencia, marca con `//dovela:primary` el que se debe usar (DOV301). Los ciclos de dependencias se informan como DOV302. Los parámetros de tipo `context.Context`, `error`, func o chan se rechazan (DOV304), porque los constructores se ejecutan una sola vez, al arrancar. Si un constructor devuelve un error, `New` devuelve ese error. El error va precedido por el paquete generado y el constructor, como en `dovelagen: store.NewBookStore: …`.

## Handlers

Un handler es un método de un tipo de la capa de entrada. Tiene un comentario de documentación y una ruta.

```go
// GetBook devuelve un libro.
//
//dovela:route GET /api/v1/books/{id}
//dovela:security none
func (h *BookHandler) GetBook(ctx context.Context, in GetBookInput) (Book, error)
```

Estas son las firmas permitidas (DOV101):

```go
func (h *H) M(ctx context.Context) error
func (h *H) M(ctx context.Context) (Out, error)
func (h *H) M(ctx context.Context, in In) error
func (h *H) M(ctx context.Context, in In) (Out, error)
func (h *H) M(ctx context.Context, in In) (dovela.Response[Out], error)
func (h *H) M(ctx context.Context, in In) (dovela.File, error)                  // un archivo, consulta Archivos
func (h *H) M(ctx context.Context, in In) (dovela.Response[dovela.File], error) // un archivo con su estado y cabeceras
func (h *H) M(ctx context.Context, in In) (live.Events[Out], error)             // un stream de eventos, consulta REALTIME.md
func (h *H) M(ctx context.Context, in In) (live.Socket[Msg, Out], error)        // un WebSocket, consulta REALTIME.md
```

La entrada es un tipo struct con nombre, pasado por valor. El tipo del handler, el tipo de la entrada y el tipo de los mensajes de un WebSocket deben ser exportados. Esto permite que el paquete generado haga referencia a ellos.

- El **método** es `GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD` u `OPTIONS`. No importa si está en mayúsculas o en minúsculas.
- La **ruta** usa los patrones de `net/http`. Estos incluyen `{id}`, `{path...}` (solo como último segmento) y `{$}` (solo al final). Un comodín debe ocupar un segmento entero, y su nombre debe ser un identificador de Go. No se admiten espacios, `?` ni `#`.
- La **primera oración** del comentario de documentación se convierte en el resumen, sin el nombre del método al principio. Por ejemplo, `GetBook devuelve un libro.` da `Devuelve un libro.` El resto del comentario se convierte en la descripción. Las líneas en blanco separan párrafos.
- El **estado por defecto** es 204 cuando el handler no tiene salida, 201 para los métodos `POST` llamados `Create…` y 200 en todos los demás casos. Un stream de eventos siempre responde con 200, y un WebSocket con 101. Puedes cambiar el valor por defecto con `//dovela:status 202`. Con 204 o 205, la salida no se envía. Para elegir el estado o las cabeceras en cada solicitud, devuelve un `dovela.Response[Out]`. Por ejemplo, puedes usarlo para enviar una cabecera `Location`. Un `Status` cero mantiene el valor por defecto. Cada cabecera que fija el handler reemplaza la cabecera que enviaría el framework, como `Cache-Control`. Hay dos excepciones. Los valores de `Vary` se agregan a los propios del framework, así que se mantienen los valores que este necesita. `Content-Type` y `Content-Length` siempre describen el cuerpo JSON, así que los valores que fija el handler se reemplazan (DOV115). Para enviar el JSON con un tipo de contenido propio, decláralo con `//dovela:produces`, como en `//dovela:produces application/vnd.acme.book+json`. El tipo tiene la forma `application/<subtipo>+json`, en minúsculas y sin parámetros, y las respuestas de éxito con cuerpo lo llevan entonces en lugar de `application/json; charset=utf-8`. Los errores conservan `application/problem+json`. Para enviar otro tipo de contenido, devuelve un [archivo](#archivos). Los estados 204, 205 y 304 se envían sin cuerpo. Un 3xx cuyo `Body` es el valor cero también se envía sin cuerpo. Una respuesta así se envía sin el `Content-Length` que fija el handler, porque no la sigue ningún cuerpo. Un `304` lo mantiene, porque allí puede describir la representación. Un `Status` menor que 200 o mayor que 999 no es un estado HTTP final: el cliente recibe `500 internal_error`, y el log dice por qué. Documenta lo que fija un handler así con dos directivas. `//dovela:response` declara otro estado, como `304`. `//dovela:header` declara una cabecera de la respuesta, como `ETag`. Ambas aparecen en la documentación y en OpenAPI. Las cabeceras declaradas también quedan expuestas a los navegadores que hacen solicitudes desde otros orígenes.
- **IDs y etiquetas.** El ID del endpoint tiene la forma `<recurso>.<acción>`. El recurso sale del nombre del tipo sin `Handler`, en plural y en snake case. La acción sale del nombre del método sin el recurso. Por ejemplo, `BookHandler.CreateBook` se convierte en `books.create`, y `BookHandler.ListBooks` se convierte en `books.list`. El ID es estable y aparece en OpenAPI, en las trazas y en los logs. Para cambiarlo, usa `//dovela:id books.add`. La etiqueta es el grupo del endpoint en la documentación. Por defecto, es el recurso en plural (`Books`). Para cambiarla, usa `//dovela:tag Name`.
- Un método exportado de un tipo handler cuyo primer parámetro es un `context.Context` debe tener una ruta. Si no la tiene, se informa el error DOV102. Si el método no es un endpoint, márcalo con `//dovela:ignore`.

### Directivas

Una directiva es una línea de comentario que empieza con `//dovela:`, sin espacio después de `//`. Las directivas de un handler o de un constructor van en su comentario de documentación.

| Directiva | Efecto |
|---|---|
| `//dovela:route METHOD /path` | Declara el endpoint. |
| `//dovela:security apikey\|bearer\|apikey bearer\|none` | Reemplaza `security.default`. `apikey bearer` acepta tanto una clave de API como un token bearer. |
| `//dovela:scope orders:write` | Enumera los alcances (scopes) que necesita la solicitud. Un token bearer, o una clave de API con nombre que tenga alcances, debe conceder todos ellos. Si no, la respuesta es `403 insufficient_scope`. Repite la directiva, o enumera varios alcances separados por espacios. Un alcance es ASCII imprimible sin espacios, comillas ni barras invertidas, de hasta 128 caracteres. Requiere seguridad `apikey`, `bearer` o `apikey bearer`. |
| `//dovela:anyscope orders:read orders:admin` | Enumera de 2 a 16 alcances de los que la solicitud necesita al menos uno, además de todos los alcances de `//dovela:scope`. Se escribe una sola vez por handler. Consulta [Alcances y roles](AUTHENTICATION.md#alcances-y-roles). |
| `//dovela:status 202` | Fija el estado de éxito por defecto (2xx). |
| `//dovela:response 304 Description` | Declara otro estado que devuelve el handler. Es un estado 2xx o 3xx, distinto del estado por defecto. Los estados 2xx distintos de 204 y 205 llevan la salida. Los estados 204, 205 y 304 nunca tienen cuerpo. Los demás estados 3xx solo tienen cuerpo cuando el handler lo fija. Repite la directiva para cada estado. Requiere un handler que devuelva `dovela.Response[T]`. |
| `//dovela:header ETag Description` | Declara una cabecera de las respuestas de éxito. Repite la directiva para cada cabecera. Requiere un handler que devuelva `dovela.Response[T]`. |
| `//dovela:file text/csv application/pdf` | Declara los tipos de contenido del archivo con el que responde el handler. Es obligatoria con `dovela.File`. Ver [Archivos](#archivos). |
| `//dovela:accepts text/csv application/pdf` | Declara los tipos de contenido del archivo que el handler recibe como cuerpo. Es obligatoria con `dovela.Upload`. Ver [Subidas de archivos](#subidas-de-archivos). |
| `//dovela:id resource.action` | Reemplaza el ID del endpoint. El ID tiene al menos dos palabras separadas por puntos. Cada palabra empieza con una letra minúscula y contiene solo letras minúsculas, dígitos y `_`. |
| `//dovela:tag Name` | Reemplaza el grupo de la documentación. El nombre empieza con una letra, seguida de hasta 40 letras, dígitos, espacios, `_` o `-`. |
| `//dovela:deprecated` | Marca el endpoint como obsoleto en la documentación y en OpenAPI. |
| `//dovela:deprecation 2026-06-01` | Marca el endpoint como obsoleto desde esa fecha, y envía la fecha en la cabecera `Deprecation` de sus respuestas. Consulta [Declarar obsoleto un endpoint](#declarar-obsoleto-un-endpoint). |
| `//dovela:sunset 2027-01-01` | Envía la fecha a partir de la cual el endpoint puede dejar de funcionar en la cabecera `Sunset` de sus respuestas. |
| `//dovela:produces application/vnd.acme.book+json` | Fija el tipo de contenido de las respuestas JSON del endpoint, en lugar de `application/json`. |
| `//dovela:nosimulate` | Impide cualquier simulación de este endpoint. Úsala cuando el endpoint tiene efectos fuera de la base de datos, como correos, pagos o webhooks. |
| `//dovela:noidempotency [reason]` | Se usa en un handler `POST` o `PATCH`. El encabezado `Idempotency-Key` se ignora, y cada solicitud se ejecuta. Úsala cuando una repetición sería incorrecta, como una respuesta que establece una cookie. Consulta [IDEMPOTENCY.md](IDEMPOTENCY.md#endpoints-sin-claves-de-idempotencia). |
| `//dovela:timeout 2m [read=1m] [write=3m]` | Fija el tiempo máximo de este endpoint, en lugar de `HTTP_REQUEST_TIMEOUT`. `read=` y `write=` fijan el tiempo para leer el cuerpo y para escribir la respuesta. Consulta [Límites de un endpoint](RESILIENCE.md#tiempo-máximo). |
| `//dovela:maxbody 10MiB` | Fija el cuerpo de solicitud más grande de este endpoint, en lugar de `HTTP_MAX_BODY_BYTES`. El tamaño va en bytes, o en `KiB`, `MiB` o `GiB`. Consulta [Límites de un endpoint](RESILIENCE.md#tamaño-del-cuerpo). |
| `//dovela:ratelimit 5/m` | Limita las solicitudes a este endpoint, por dirección del cliente o por llamador, además de los límites del servidor. Opciones: `burst=` y `by=ip` o `by=caller`. Puede aparecer una vez por cada `by`. Consulta [Límites de un endpoint](RESILIENCE.md#límite-de-solicitudes). |
| `//dovela:ignore` | Indica que el método no es un endpoint. |
| `//dovela:primary` | Se usa en un constructor. Elige este constructor cuando varios constructores encajan. |
| `//dovela:step Text` | Se usa en una sentencia de un caso de uso. Agrega un paso con etiqueta al diagrama de flujo. Sin esta directiva, la etiqueta es la primera oración de un comentario común ubicado justo encima de la sentencia. |
| `//dovela:shared` | Se usa en un handler. Declara que cualquier llamador autenticado puede acceder a cualquier recurso que el handler direcciona. Silencia DOV700. |
| `//dovela:csrfsafe [reason]` | Se usa en un handler. Declara que una solicitud desde una página de otro sitio es aceptable en este endpoint, o que la aplicación la rechaza por otros medios. No cambia CORS ni el tratamiento de la solicitud. Silencia DOV705. |
| `//dovela:trustedsql reason` | Se usa en una sentencia, una función o una variable de paquete. Declara que el texto SQL se construye solo con partes de confianza, como una columna de una lista permitida. Silencia DOV701. |
| `//dovela:public` | Se usa en un campo de struct. Declara que el cliente debe recibir este valor, aunque parezca un secreto. Silencia DOV702. Se usa en una sentencia o una función, con un motivo opcional. Declara que el texto del error que hay en ella está escrito para el cliente. Silencia DOV706. |
| `//dovela:logsafe reason` | Se usa en una sentencia, una función o un campo de struct. Declara que el valor registrado en el log no es un secreto. En un campo, declara que el campo no es un secreto cuando se registra un valor de su struct. Silencia DOV703. |
| `//dovela:returns code...` | Se usa en una sentencia o una función. Indica los errores que devuelve una llamada que el analizador no puede seguir. Los endpoints que alcanzan la sentencia los documentan. Silencia DOV403. |
| `//dovela:unreached reason` | Se usa en una variable de error. Declara que ningún endpoint devuelve este error, a propósito. Silencia DOV404. |
| `//dovela:schema string format=decimal` | Se usa en la declaración de un tipo. Declara el tipo JSON que escribe un tipo con `MarshalJSON` o `MarshalText`. Consulta [Tipos que se codifican a sí mismos](#tipos-que-se-codifican-a-sí-mismos). |
| `//dovela:enum [value...]` | Se usa en la declaración de un tipo. Enumera los valores del tipo en la documentación. Sin valores, los valores son sus constantes exportadas. Consulta [Enumeraciones](#enumeraciones). |
| `//dovela:noenum` | Se usa en la declaración de un tipo. Declara que las constantes del tipo no son una lista cerrada de valores. |

Las directivas desconocidas en el comentario de documentación de una función son errores (DOV100). Así, una errata se detecta en el build. En una sentencia, un campo o un tipo, las directivas desconocidas son advertencias. La versión v1.1.0 agregó `//dovela:file`, `//dovela:noidempotency`, `//dovela:returns` y `//dovela:unreached`. La versión v1.2.0 agregó `//dovela:accepts`. La versión v1.3.0 agregó `//dovela:timeout`, `//dovela:maxbody`, `//dovela:ratelimit`, `//dovela:anyscope`, `//dovela:csrfsafe`, `//dovela:deprecation`, `//dovela:sunset`, `//dovela:produces`, `//dovela:schema`, `//dovela:enum` y `//dovela:noenum`. Una versión anterior las informa como directivas desconocidas, lo que es un error en el comentario de documentación de una función. En un tipo, una versión anterior solo advierte e ignora `//dovela:schema`, `//dovela:enum` y `//dovela:noenum`.

### Entrada

La entrada es una struct. Cada campo exportado tiene exactamente una etiqueta de enlace (DOV106).

```go
// ListBooksInput es la entrada de ListBooks.
type ListBooksInput struct {
	// Page es el número de página, empezando en 1.
	Page int `query:"page" default:"1" validate:"min=1"`
	// Size es el tamaño de la página.
	Size int `query:"size" default:"20" validate:"min=1,max=100"`
	// Author filtra por el nombre exacto del autor.
	Author string `query:"author" validate:"max=120"`
	// RequestedBy es el llamador, para auditoría.
	RequestedBy string `header:"X-Caller"`
}

// SellBookInput es la entrada de SellBook.
type SellBookInput struct {
	ID   int64       `path:"id" validate:"min=1"`
	Body SaleRequest `body:""`
}
```

| Etiqueta | Origen | Tipos |
|---|---|---|
| `path:"name"` | segmento de la ruta `{name}` | cadenas, booleanos, números, `time.Time`, tipos con `UnmarshalText` |
| `query:"name"` | parámetro de consulta | los mismos tipos, más punteros (valores opcionales) y slices (`?tag=a&tag=b`) |
| `header:"Name"` | cabecera de la solicitud | los mismos tipos que query; un slice lee una cabecera de lista (`X-Tags: a, b`) |
| `cookie:"name"` | una cookie de la solicitud | los mismos tipos que query, salvo slices |
| `body:""` | cuerpo JSON (uno por entrada) | cualquier tipo que se pueda decodificar desde JSON, o `dovela.Upload` para un archivo (ver [Subidas de archivos](#subidas-de-archivos)) |

Los números son los tipos enteros y de coma flotante de Go. Los valores `time.Time` usan el formato RFC 3339. También sirven los tipos con nombre basados en estos tipos. Los nombres de query y de path son identificadores formados por letras, dígitos y `_`. Los nombres de query también pueden contener `-`. Después del primer carácter, también pueden contener `.`, `[` y `]`, como en `filter[name]`, `ids[]` y `page.size`. Un nombre así es un solo parámetro, que se compara tal como está escrito, y no una estructura. En gRPC, un parámetro es un campo con nombre en snake_case (`filter[name]` pasa a ser `filter_name`), y dos parámetros de una operación que dan el mismo campo impiden que el servidor gRPC arranque ([TRANSPORTS.md](TRANSPORTS.md#el-contrato)). Los nombres de cabecera se comparan sin distinguir mayúsculas de minúsculas. Cada parámetro se enlaza a un solo campo. Una struct incrustada sin etiqueta de enlace agrega sus campos a la entrada. Los campos no exportados sin etiqueta se ignoran. Los nombres de cookie son tokens (letras, dígitos y ``!#$%&'*+-.^_`|~``) y distinguen mayúsculas de minúsculas. Una cookie enviada más de una vez con valores distintos se rechaza con la regla `duplicate`. Una cookie con valor vacío cuenta como ausente. La consola de la documentación envía solo las cookies que el lector escribe en los campos de cookies del endpoint ([SECURITY.md](SECURITY.md#interfaz-de-documentación-_dovela)), y los transportes nunca las llevan ([TRANSPORTS.md](TRANSPORTS.md)). Lee las cookies con esta etiqueta, no con `header:"Cookie"` (DOV116).

También hay otras etiquetas:

- `default:"v"` fija un valor para un parámetro de query, una cabecera o una cookie que falta. Una cabecera vacía cuenta como ausente. El valor debe poder interpretarse como el tipo del campo. Los campos puntero y los campos de path no pueden tener un valor por defecto.
- `example:"v"` aporta un ejemplo para la documentación y la consola de prueba.
- `doc:"…"` fija la documentación del campo. Un comentario en el campo también sirve.
- `validate:"…"` agrega reglas de validación. Una lista admite reglas para sí misma y, después de `each`, para sus elementos, como en `validate:"max=20,unique,each,uuid"`. Consulta [VALIDATION.md](VALIDATION.md).

Cada `{param}` de la ruta necesita exactamente un campo `path`, y cada campo `path` necesita un `{param}` en la ruta (DOV105). Los parámetros de path siempre son obligatorios. Los endpoints `GET`, `HEAD` y `DELETE` no pueden tener cuerpo (DOV109).

El cuerpo JSON debe enviarse con el tipo de contenido `application/json` u otro tipo `+json`. Cualquier otro tipo, o la falta de `Content-Type`, recibe `400 unsupported_media_type`. Un cuerpo vacío recibe `400 body_required`. Lo mismo ocurre con `null` cuando el cuerpo es un puntero. Un cuerpo que supera el límite de tamaño recibe `413 body_too_large`. Un cuerpo que no llega dentro de `HTTP_READ_TIMEOUT` recibe `400 body_timeout`. Los campos desconocidos, los nombres duplicados, el UTF-8 inválido, los datos sobrantes y el JSON mal formado se rechazan con `400 invalid_json`. La respuesta nombra el campo cuando lo hay. Los nombres que solo difieren en mayúsculas y minúsculas, como `{"role":"user","Role":"admin"}`, cuentan como duplicados. El motivo es que `encoding/json` asocia los campos sin distinguir mayúsculas de minúsculas. La opción `dovela.WithJSONCaseSensitiveNames()` permite esos nombres. Los parámetros que no se pueden interpretar y todos los problemas de validación se informan juntos, en una única respuesta `400 invalid_input`.

#### Opciones

Una etiqueta `path`, `query` o `cookie` puede llevar opciones después del nombre, separadas por comas.

| Opción | Dónde | Efecto |
|---|---|---|
| `comma` | `query`, en un slice | Los elementos pueden llegar en un solo valor, separados por comas (`?ids=1,2,3`). |
| `date` | `path`, `query` y `cookie`, en un `time.Time` | El valor es una fecha sin hora (`2024-02-29`). |

```go
// ListVisitsInput is the input of ListVisits.
type ListVisitsInput struct {
	// IDs are the visits to return.
	IDs []int64 `query:"ids,comma" validate:"max=100"`
	// Day is the day of the visits.
	Day time.Time `query:"day,date"`
	// Tags are the labels that the client accepts.
	Tags []string `header:"X-Tags" validate:"max=10"`
	// From is the address of the visitor.
	From *netip.Addr `query:"from"`
}
```

- **`comma`.** `?ids=1,2&ids=3` y `?ids=1,,2, 3` son la misma lista: 1, 2, 3. El parámetro se puede seguir repitiendo. Los espacios y las tabulaciones alrededor de un elemento se quitan, y los elementos vacíos se descartan. Un elemento no puede contener una coma. Sin la opción, un slice de query toma un elemento de cada parámetro repetido y no separa sus valores, como antes.
- **`date`.** El valor es una fecha completa de RFC 3339: cuatro dígitos para el año, dos para el mes y dos para el día. El campo guarda la medianoche UTC de ese día. Una fecha con hora se rechaza, y también un día que no existe, como `2024-02-30`. El `default` y el `example` del campo usan la misma forma. En el documento OpenAPI, el parámetro tiene el formato `date`. Un slice de `time.Time` puede combinar las dos opciones (`query:"days,comma,date"`).
- **Listas en cabeceras.** Un slice en una etiqueta `header` lee la cabecera como una lista de HTTP (RFC 9110). `X-Tags: a, b` y dos líneas `X-Tags` son la misma lista. Una coma dentro de una cadena entre comillas dobles no separa elementos, y un elemento entre comillas conserva sus comillas.
- **Las etiquetas `header` no llevan opciones.** Toda la etiqueta es el nombre de la cabecera. Por eso, `header:"X-Day,date"` nombra una cabecera que ninguna solicitud HTTP puede llevar, y el analizador lo informa con una advertencia (DOV106). Para una fecha en una cabecera, usa un tipo que la lea:

```go
// Day is a day, written as 2006-01-02.
type Day struct{ time.Time }

// UnmarshalText reads a day.
func (d *Day) UnmarshalText(text []byte) error {
	t, err := time.Parse(time.DateOnly, string(text))
	d.Time = t
	return err
}

// ReportInput is the input of Report.
type ReportInput struct {
	// Since is the first day of the report.
	Since Day `header:"X-Since"`
}
```

Una lista con `comma`, una lista de cabecera y un slice de tipos con `UnmarshalText` deben indicar cuántos elementos admiten, con `validate:"max=n"` o `len=n` (DOV106). El cliente elige cuántos elementos envía. El código generado los cuenta antes de convertir alguno. Una lista que supera su límite se informa con la regla `max` o `len`, y no se lee ninguno de sus elementos. El `default` de una lista con `comma` o de una lista de cabecera se escribe como lo envía un cliente (`default:"1, 2"`), y su cantidad de elementos debe cumplir el `min`, el `max` y el `len` de la lista. Un slice de query repetido de los tipos básicos no necesita ninguna regla, como antes, así que nada limita su longitud. Se recomienda declarar `max` en todas las listas.

Una lista con `comma` y una lista de cabecera no admiten un slice de bytes, ni un slice de un tipo basado en un número o en un booleano que se codifica a sí mismo (`MarshalText`, `MarshalJSON`), como `slog.Level` (DOV106). Los documentos describen estos tipos como cadenas, no como la lista que leería el endpoint. Usa un slice de un tipo básico, o de un tipo con `UnmarshalText`.

#### Tipos con `UnmarshalText`

Un parámetro puede tener un tipo con nombre cuyo puntero tiene el método `UnmarshalText([]byte) error`, como `netip.Addr`, un UUID o un decimal. El método recibe el valor tal como lo envió el cliente, con sus espacios. Esto vale para los tipos que no se basan en un tipo básico. Un tipo con nombre basado en una cadena, un booleano o un número se lee como ese tipo básico aunque tenga el método, y `time.Time` conserva el formato RFC 3339, como antes.

- Un valor de más de 1024 bytes se rechaza antes de ejecutar el método.
- Un valor que el método rechaza se informa con la regla `type`. El error del método no se envía al cliente ni se registra, porque puede citar el valor. Si el método entra en pánico, el valor se rechaza de la misma manera, y el primer pánico de cada tipo se registra con nivel `ERROR` y el nombre del tipo.
- `required` es la única regla que se aplica al valor: debe estar presente y no debe ser el valor cero del tipo. Un slice de estos tipos admite las reglas de una lista (`required`, `min`, `max`, `len`).
- `default` no está disponible, porque el analizador no puede ejecutar el método. Usa un puntero y fija el valor en el handler.
- En el documento OpenAPI, el parámetro es un `string`, y con un puntero también admite `null`, como con los demás tipos. Su formato es `uuid` para el `UUID` de `github.com/google/uuid` y de `github.com/gofrs/uuid`, `date` para el `Date` de `cloud.google.com/go/civil`, `decimal` para el `Decimal` de `github.com/shopspring/decimal`, y `date-time` para un tipo que incrusta `time.Time` y lee el texto como él.

Dentro de un cuerpo JSON, estos tipos se decodifican con `encoding/json` y conservan el esquema que tenían.

La versión v1.3.0 agregó las opciones y estos tipos. Una versión anterior los informa con DOV106.

### Salida

La salida puede ser cualquier tipo que se pueda codificar como JSON (DOV111). No se admiten los siguientes tipos: canales, funciones, números complejos, `uintptr`, punteros unsafe y maps cuyas claves no sean cadenas, enteros o tipos que se codifican como texto. Los comentarios de los campos y las etiquetas `example` se convierten en el esquema de la respuesta en la documentación y en OpenAPI. Para responder con un archivo en lugar de JSON, consulta [Archivos](#archivos). Una salida que es un lector, como `io.Reader` o `*os.File`, la informa DOV114, porque JSON la escribe como `{}`.

Los tipos genéricos funcionan como salidas y como cuerpos. El esquema toma su nombre del tipo y de sus argumentos de tipo. Por ejemplo, `Item[Book]` se convierte en `ItemOfBook`. Los alias de tipo genéricos también funcionan, como en `type Page[T any] = page.Result[T]`. El alias debe declarar los parámetros de tipo. Sin ellos, como en `type Page = page.Result`, el código no compila (DOV002). El esquema conserva el nombre del tipo que el alias representa (`ResultOfBook`), no el nombre del alias. `page.Result` no tiene etiquetas JSON, así que sus campos aparecen como `Items`, `Total` y `Page`. Para otros nombres, declara un tipo genérico propio (consulta [Muchos endpoints parecidos](#muchos-endpoints-parecidos)).

#### Tipos que se codifican a sí mismos

Un tipo con un método `MarshalJSON` o `MarshalText` escribe su propio JSON, así que su definición en Go no dice lo que recibe un cliente. Sin más información, la documentación describe un struct de esta clase que no tiene campos JSON como cualquier valor JSON, o como una cadena cuando solo tiene `MarshalText`. Describe cualquier otro tipo de esta clase como una cadena. `//dovela:schema` en el comentario de documentación del tipo declara lo que el tipo escribe:

```go
// Money is an amount with two decimals, sent as text: "12.50".
//
//dovela:schema string format=decimal
type Money struct{ cents int64 }

// MarshalJSON writes the amount as a string.
func (m Money) MarshalJSON() ([]byte, error) {
	return []byte(strconv.Quote(strconv.FormatInt(m.cents/100, 10) + "." + fmt.Sprintf("%02d", m.cents%100))), nil
}
```

La forma es `//dovela:schema TYPE [format=NAME] [nullable]`. El tipo es `string`, `integer`, `number`, `boolean`, `object`, `array` o `any`. `format=` va con `string`, `integer` y `number`, y `nullable` agrega `null` al tipo. Se aplican estas reglas:

- La directiva solo cambia la documentación. La codificación, la decodificación y la validación siguen el tipo de Go. gRPC es la excepción, como se describe más abajo.
- `object` declara un objeto cuyos miembros no se describen: puede tener cualquier nombre, con valores de cualquier tipo. `array` declara una lista de valores de cualquier tipo, y `any` un valor de cualquier tipo.
- Declara el método de codificación en el valor, como en el ejemplo. Cuando solo el puntero lo tiene, como en `func (m *Money) MarshalJSON`, `encoding/json` no lo llama para un valor cuya dirección no puede tomar. Algunos ejemplos son un campo de una respuesta que el handler devuelve por valor, y un valor de un mapa. Allí escribe la definición de Go, no lo que declara la directiva. DOV142 advierte sobre un tipo así, y la directiva se aplica igual.
- La directiva describe JSON. Un parámetro de path, de query, de cabecera o de cookie no es JSON: el servidor lo lee como su tipo subyacente de Go. Por eso, un parámetro de un tipo con la directiva se documenta con ese tipo subyacente, y sus etiquetas `example`, `default` y `validate` se leen del mismo modo. Por ejemplo, un parámetro `query:"min"` de `type Cents int64` es un entero, también cuando `Cents` se declara como cadena.
- Un struct sigue siendo un componente con el nombre que tenía, y cualquier otro tipo sigue en línea en los esquemas que lo usan.
- En un campo de un tipo así, las etiquetas `example` y `default` se leen como el tipo declarado. Una regla de `validate` aparece en el esquema solo cuando es una regla del tipo declarado: `min=1` en un campo cuyo tipo se declara como cadena no agrega nada, porque limita el valor de Go. La regla se sigue aplicando.
- El tipo de otro módulo no puede llevar la directiva. Declara un tipo propio que lo incruste o que se convierta a él, con su propio método de codificación, y pon la directiva en ese tipo.
- Con [grpcdovela](TRANSPORTS.md), el tipo del campo en el `.proto` generado sigue el tipo declarado. Por eso, agregar la directiva a un tipo cambia el contrato gRPC de las operaciones que lo usan. Un `object` se convierte en `map<string, google.protobuf.Value>`, y un `array` o `any` se convierte en `google.protobuf.Value`, así que el valor completo viaja en los dos sentidos. Consulta [el contrato](TRANSPORTS.md#el-contrato).
- Una directiva que no se puede usar se informa como advertencia (DOV142) y se ignora.

#### Enumeraciones

Un tipo con nombre cuyo tipo subyacente es una cadena o un entero recibe una lista de valores en la documentación (`enum` en OpenAPI) cuando su paquete declara constantes exportadas de ese tipo. Los valores se ordenan como texto. Una sola constante entera no es una lista: suele ser un límite, como `const MaxPrice Cents = 1000000`. Un tipo que se codifica a sí mismo no recibe lista, porque sus constantes no son lo que lleva el JSON. Dos directivas en el comentario de documentación del tipo cambian esta regla:

```go
// Status is the state of an order. JSON carries its name.
//
//dovela:enum pending paid shipped
type Status int

// MarshalText writes the name of the state.
func (s Status) MarshalText() ([]byte, error) {
	return []byte([...]string{"pending", "paid", "shipped"}[s]), nil
}

// Priority is a number from 1 to 5. Its constants name two of the values.
//
//dovela:noenum
type Priority int
```

- `//dovela:enum` con valores enumera exactamente esos valores, en ese orden. Escríbelos como aparecen en el JSON. Úsala para un tipo que se codifica a sí mismo, como un número que `MarshalText` escribe como una palabra. Necesita un tipo que sea una cadena o un número en JSON. En el ejemplo, `Status` es una cadena en JSON porque tiene `MarshalText`. Sin ese método es un entero, y la directiva se rechaza porque `pending` no es un entero.
- `//dovela:enum` sin valores enumera las constantes exportadas, también cuando hay una sola constante entera. También enumera las constantes de un tipo cuyo tipo subyacente es un número de coma flotante, que de otro modo no recibe lista.
- Los valores describen JSON. Un parámetro de path, de query, de cabecera o de cookie de un tipo que se codifica a sí mismo no recibe los valores de `//dovela:enum`, porque el servidor lee el parámetro como su tipo subyacente de Go y no con los métodos del tipo.
- `//dovela:noenum` quita la lista, para un tipo cuyas constantes son solo algunos de sus valores.

Una regla `validate:"oneof=..."` en un campo sigue reemplazando la lista en ese campo. Las directivas solo cambian la documentación. Una directiva que no se puede usar se informa como advertencia (DOV142) y se ignora.

#### Campos obligatorios y anulables de las respuestas

Por defecto, una propiedad de un esquema es obligatoria solo cuando su campo tiene `validate:"required"`, y solo un puntero se documenta como anulable. Esto describe bien los cuerpos de las solicitudes. Dice menos de lo que podría sobre las respuestas: `encoding/json` siempre escribe un campo sin `omitempty`, y escribe una lista o un mapa nil como `null`. Dos opciones de `dovela.json` hacen exactos los esquemas de las respuestas:

```json
"schemas": { "responseRequired": true, "responseNullable": true }
```

Las dos se aplican a los tipos struct que el servicio solo envía. Un tipo que también se lee del cuerpo de una solicitud o de los mensajes de un WebSocket conserva su esquema, y DOV141 lo nombra. Lo mismo ocurre con un tipo que se codifica a sí mismo. Para documentar una respuesta con exactitud, declara un tipo para la solicitud y otro para la respuesta.

Con `schemas.responseRequired`:

- Una propiedad es obligatoria cuando la etiqueta `json` de su campo no tiene `omitempty` ni `omitzero`.
- Los campos de un struct incrustado por valor siguen la misma regla. Los campos de un struct incrustado por puntero nunca son obligatorios, porque un puntero nil los omite todos.

Con `schemas.responseNullable`:

- Un campo que es un puntero, una lista o un mapa puede ser `null` cuando su etiqueta no tiene `omitempty` ni `omitzero`. Con una de ellas no puede: un valor nil se omite, así que un valor presente no es `null`.
- Los elementos de una lista y los valores de un mapa que son punteros, listas o mapas pueden ser `null`.
- Una salida que es una lista o un mapa puede ser `null`: el handler puede devolver nil.
- Un puntero a un tipo que se codifica a sí mismo sigue siendo anulable en los dos casos, porque el tipo puede escribir `null`.

En esos tipos, cada opción decide sola su parte, diga lo que diga `validate:"required"`, porque nada valida lo que envía un servicio. Con `schemas.responseRequired`, un campo con `validate:"required"` y `omitempty` no es obligatorio: el servicio lo omite cuando está vacío. Con `schemas.responseNullable`, una lista con `validate:"required"` y sin `omitempty` puede ser `null`. Mientras una opción está desactivada, `validate:"required"` conserva su efecto en esa parte: la propiedad es obligatoria, o no es anulable. Las dos opciones cambian el manifiesto, la documentación y OpenAPI. Nunca cambian lo que envía el servicio. Para enviar `[]` en lugar de `null`, devuelve una lista vacía que no sea nil.

### Archivos

Un handler puede responder con un archivo en lugar de JSON, como una exportación CSV, un PDF o una hoja de cálculo. Devuelve un `dovela.File`, que contiene el nombre, el tipo de contenido y los bytes del archivo. El handler arma el archivo en memoria. La directiva `//dovela:file` enumera los tipos de contenido que envía el handler (DOV113).

```go
// ExportBooks returns the catalog as a CSV file.
//
//dovela:route GET /api/v1/books/export
//dovela:file text/csv
func (h *BookHandler) ExportBooks(ctx context.Context, in ExportBooksInput) (dovela.File, error) {
	books, err := h.catalog.Books(ctx, in.Author)
	if err != nil {
		return dovela.File{}, err
	}
	var buf bytes.Buffer
	buf.WriteString("\ufeff") // una marca de orden de bytes, para que las hojas de cálculo lean los acentos
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"id", "title", "author"})
	for _, b := range books {
		_ = w.Write([]string{strconv.FormatInt(b.ID, 10), cell(b.Title), cell(b.Author)})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return dovela.File{}, err
	}
	return dovela.File{Name: "books.csv", ContentType: "text/csv; charset=utf-8", Data: buf.Bytes()}, nil
}

// cell evita que una hoja de cálculo lea el texto como una fórmula.
func cell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
```

Un archivo CSV que contiene texto de los usuarios no debe dejar que una hoja de cálculo lea ese texto como una fórmula. La función `cell` de arriba pone una comilla antes de cada valor que empieza con `=`, `+`, `-`, `@`, un tabulador o un retorno de carro, como hace el ejemplo bookstore.

Para elegir el estado o agregar cabeceras, devuelve un `dovela.Response[dovela.File]`. El siguiente handler envía una factura grande desde un almacenamiento de objetos con una redirección `303`. El `ETag` permite que el cliente vuelva a pedirla con `If-None-Match` y reciba `304 Not Modified` (consulta [Solicitudes condicionales](#solicitudes-condicionales-etag)). `Cache-Control: private, no-cache` permite que el navegador guarde el archivo, pero lo obliga a volver a preguntar antes de usarlo.

```go
// GetInvoicePDF returns the PDF of an invoice.
//
//dovela:route GET /api/v1/invoices/{id}/pdf
//dovela:file application/pdf
//dovela:response 303 The invoice is in object storage: follow Location.
//dovela:header ETag Version of the invoice.
//dovela:header Location Where to download a large invoice.
func (h *InvoiceHandler) GetInvoicePDF(ctx context.Context, in GetInvoiceInput) (dovela.Response[dovela.File], error) {
	inv, err := h.invoices.Invoice(ctx, in.ID)
	if err != nil {
		return dovela.Response[dovela.File]{}, err
	}
	if inv.Large {
		url, err := h.storage.SignedURL(ctx, inv.FileKey, 5*time.Minute)
		if err != nil {
			return dovela.Response[dovela.File]{}, err
		}
		return dovela.Response[dovela.File]{Status: http.StatusSeeOther, Header: http.Header{"Location": {url}}}, nil
	}
	return dovela.Response[dovela.File]{
		Header: http.Header{"Etag": {etag.Version(inv.Version)}, "Cache-Control": {"private, no-cache"}},
		Body:   dovela.File{Name: "invoice-" + strconv.FormatInt(inv.ID, 10) + ".pdf", ContentType: "application/pdf", Data: inv.PDF},
	}, nil
}
```

- **Cabeceras.** `Content-Type` es `File.ContentType`. Su tipo de contenido debe ser uno de los que declara `//dovela:file`, y puede ir seguido de parámetros como un charset. `Content-Length` es el tamaño de `Data`. `Content-Disposition` se arma a partir de `File.Name`. Como en toda respuesta, `X-Content-Type-Options: nosniff` impide que el navegador adivine otro tipo, y se envía `Cache-Control: no-store` salvo que el handler fije otro valor. Dovela escribe por sí mismo `Content-Type`, `Content-Length` y `Content-Disposition`. Un handler que fija una de ellas con `dovela.Response`, o que devuelve un tipo que no declaró, recibe `500 internal_error`, y el log explica la causa.
- **Nombre.** Dovela conserva solo la parte del nombre que sigue a la última `/` o `\`. Los caracteres de control y de formato, y los caracteres `<>:"|?*`, se convierten en `_`. Nunca se eliminan, así que `report.pdf\x00.html` no se convierte en `report.pdf.html`. Se quitan los espacios y los puntos de los extremos, y un nombre de más de 255 bytes se recorta, conservando su extensión. Un nombre con caracteres fuera de ASCII se envía dos veces: como un nombre ASCII con `_` en su lugar, y como `filename*` en UTF-8 (RFC 8187). Un nombre vacío no envía nombre, y el navegador elige uno. Dovela no comprueba que la extensión del nombre coincida con el tipo de contenido.
- **Mostrado o guardado.** Un archivo es un adjunto, que el navegador guarda. Con `Inline: true`, el navegador lo muestra, pero solo para PDF, texto plano, CSV e imágenes PNG, JPEG, GIF, WebP y AVIF. El navegador decide igual: Chrome y Firefox guardan un archivo CSV aunque sea en línea. No uses `Inline` para un PDF que subió un usuario: el navegador lo mostraría bajo la dirección de la API.
- **Tipos activos.** Cualquier otro tipo, como HTML, SVG, XML o JavaScript, es siempre un adjunto, aun con `Inline`. Además recibe `Content-Security-Policy: default-src 'none'; frame-ancestors 'none'; base-uri 'none'; sandbox` y `X-Frame-Options: DENY`. Un navegador que muestra un archivo así de todos modos no ejecuta ningún script en él. Un handler que fija alguna de esas cabeceras en un archivo así recibe `500 internal_error`. El handler de un PDF, texto, CSV o imagen puede fijar las dos cabeceras, para mostrar el archivo en un marco de su propio front end. Conserva el resto de la política de la API y cambia solo `frame-ancestors`: envía `Content-Security-Policy: default-src 'none'; frame-ancestors 'self'; base-uri 'none'` con `X-Frame-Options: SAMEORIGIN`. Para un PDF en línea, conserva también `object-src 'self'`: `default-src 'none'; object-src 'self'; frame-ancestors 'self'; base-uri 'none'`. Dovela envía tal cual la política que fija el handler, así que una política sin `default-src 'none'` pierde esa protección. Un PDF en línea sin política propia recibe `default-src 'none'; object-src 'self'; frame-ancestors 'none'; base-uri 'none'`, porque algunos navegadores muestran un PDF como un objeto de la página.
- **Tamaño y tiempo.** `HTTP_MAX_FILE_BYTES` (16 MiB por defecto) es el archivo más grande con el que puede responder un handler. Un archivo más grande no se envía: el cliente recibe `500 internal_error`, y el log nombra el archivo y su tamaño. El handler arma el archivo dentro de `HTTP_REQUEST_TIMEOUT`. Cuando la guarda de memoria limita los cuerpos de las solicitudes (`HTTP_BODY_MEMORY`), el tamaño del archivo se toma de ese presupuesto mientras se escribe. El espacio que ocupa el cuerpo de la misma solicitud cuenta para el archivo, así que un `POST` que responde con un archivo necesita espacio solo para el mayor de los dos. Cuando el presupuesto está lleno, el cliente recibe `503 overloaded` con `Retry-After`. Un cliente que se desconecta mientras su archivo espera espacio queda en el log con `499`, y una solicitud cuyo `HTTP_REQUEST_TIMEOUT` vence mientras espera recibe `503 timeout`. Ninguno de los dos cuenta como un rechazo por memoria. Toda la respuesta debe escribirse dentro de `HTTP_WRITE_TIMEOUT` (35 segundos), que también cuenta el tiempo del handler. A 1 MB por segundo, 16 MiB tardan unos 17 segundos. Estos tiempos son los valores por defecto de todos los endpoints, y `//dovela:timeout` da a un endpoint más tiempo para armar y enviar su archivo ([Límites de un endpoint](RESILIENCE.md#tiempo-máximo)). Para archivos más grandes o clientes lentos, guarda el archivo en un almacenamiento de objetos y responde con una redirección `303`, como arriba.
- **Solicitudes.** Una solicitud `HEAD` recibe las cabeceras sin los bytes. `Range` se ignora: el cliente siempre recibe el archivo completo con `200`. `Accept` se ignora, como en JSON. Para que el cliente elija un formato, usa un campo de entrada, como ``Format string `query:"format" validate:"oneof=csv xlsx"` ``. Cuando `Data` ya está comprimido, el handler puede fijar `Content-Encoding`. `Content-Length` es entonces el tamaño de los bytes comprimidos.
- **Documentación.** OpenAPI y la documentación describen la respuesta de éxito por tipo de contenido, como contenido binario, con su cabecera `Content-Disposition`. La consola de la documentación y las simulaciones muestran el nombre, el tipo y el tamaño de un archivo, no sus bytes, sea cual sea el estado de la respuesta. Los errores son documentos de problema, y la consola los muestra como siempre.
- **Transportes.** gRPC lleva archivos cuando `GRPC_FILES` está definida (consulta [Archivos y subidas](TRANSPORTS.md#archivos-y-subidas)). Un `Content-Encoding` que define el handler llega a un cliente gRPC en el campo `content_encoding` del primer mensaje. La mensajería no los lleva. Consulta [TRANSPORTS.md](TRANSPORTS.md#el-núcleo-operaciones-invoke-y-transport).

Dovela acepta cualquier tipo de contenido: envía los bytes, y la aplicación los arma. Sirve cualquier biblioteca para PDF, hojas de cálculo o códigos de barras. Estos son los tipos habituales:

| Formato | `ContentType` | Se puede mostrar |
|---|---|---|
| CSV | `text/csv; charset=utf-8` (una marca de orden de bytes UTF-8 ayuda a las hojas de cálculo) | sí |
| Texto plano | `text/plain; charset=utf-8` | sí |
| PDF | `application/pdf` | sí |
| Excel (XLSX) | `application/vnd.openxmlformats-officedocument.spreadsheetml.sheet` | no |
| Word (DOCX) | `application/vnd.openxmlformats-officedocument.wordprocessingml.document` | no |
| Hoja de cálculo OpenDocument | `application/vnd.oasis.opendocument.spreadsheet` | no |
| ZIP (un lote de archivos) | `application/zip` | no |
| PNG, JPEG, WebP | `image/png`, `image/jpeg`, `image/webp` | sí |
| JSON como descarga | `application/json` | no |
| Lenguajes de impresoras de etiquetas (ZPL) | el tipo que espera el software de la impresora, como `application/octet-stream` | no |
| HTML, SVG, XML, JavaScript | `text/html`, `image/svg+xml`, `application/xml`, `text/javascript` | nunca |

Evita servir HTML o SVG para que un navegador los muestre, porque pueden ejecutar scripts. Evita archivos de más de unas decenas de megabytes en memoria, y generadores que necesitan un navegador dentro del proceso de la API.

Un navegador que envía un token bearer no puede abrir directamente la URL del archivo. El front end descarga el archivo, lee el cuerpo como un `Blob` y toma el nombre de `Content-Disposition`. Lee primero `filename*`, porque el nombre ASCII tiene `_` en lugar de los demás caracteres. Revoca la URL del `Blob` más tarde, porque algunos navegadores cancelan una descarga cuya URL se revoca de inmediato. Para un front end en otro origen, Dovela expone `Content-Disposition` por CORS cuando un endpoint responde con archivos.

```js
const res = await fetch("/api/v1/books/export", { headers: { Authorization: `Bearer ${token}` } });
if (!res.ok) throw new Error(`export failed: ${res.status}`);
const disposition = res.headers.get("Content-Disposition") ?? "";
const utf8 = /filename\*=UTF-8''([^;]+)/i.exec(disposition)?.[1];
const name = utf8 ? decodeURIComponent(utf8) : /filename="([^"]*)"/.exec(disposition)?.[1] ?? "export";
const link = Object.assign(document.createElement("a"), { href: URL.createObjectURL(await res.blob()), download: name });
link.click();
setTimeout(() => URL.revokeObjectURL(link.href), 60_000);
```

### Subidas de archivos

Un handler puede recibir un archivo como cuerpo de la solicitud, como un CSV para importar, un PDF o una imagen. Su entrada vincula un campo de tipo `dovela.Upload` con `body:""`. Una subida contiene el nombre, el tipo de contenido y los bytes del archivo. La directiva `//dovela:accepts` enumera los tipos de contenido que acepta el handler (DOV117).

```go
// ImportBooksInput is the input of ImportBooks.
type ImportBooksInput struct {
	// File is the CSV file of the books.
	File dovela.Upload `body:""`
}

// ImportBooks adds the books of a CSV file to the catalog.
//
//dovela:route POST /api/v1/books/import
//dovela:accepts text/csv
func (h *BookHandler) ImportBooks(ctx context.Context, in ImportBooksInput) (ImportResult, error) {
	rows, err := csv.NewReader(bytes.NewReader(in.File.Data)).ReadAll()
	if err != nil {
		return ImportResult{}, ErrInvalidBookList
	}
	n, err := h.catalog.ImportBooks(ctx, rows)
	if err != nil {
		return ImportResult{}, err
	}
	return ImportResult{Imported: n}, nil
}
```

El cliente envía los bytes del archivo como cuerpo, con el tipo de contenido del archivo en `Content-Type`. El nombre del archivo es opcional. Va en `Content-Disposition`.

```sh
curl -X POST https://api.example.com/api/v1/books/import \
  -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: text/csv' \
  -H 'Content-Disposition: attachment; filename="books.csv"' \
  --data-binary @books.csv
```

- **Tipo.** `Content-Type` debe ser uno de los tipos que declara `//dovela:accepts`, enviado una sola vez. La comparación no distingue mayúsculas de minúsculas, y el tipo puede ir seguido de parámetros como un charset. `Upload.ContentType` contiene el tipo con sus parámetros, en una forma normalizada. Un tipo ausente, mal formado o no declarado recibe `415 unsupported_upload_type` antes de que se lea el cuerpo. La respuesta enumera los tipos aceptados en su cabecera `Accept` y en el detalle del problema. Un cuerpo JSON mantiene `400 unsupported_media_type`.
- **Nombre.** `Upload.Name` es el parámetro `filename` de `Content-Disposition`. Un nombre en UTF-8 se puede enviar como `filename*` (RFC 8187). Dovela limpia el nombre como limpia `File.Name`: conserva solo la parte que sigue a la última `/` o `\`, y los caracteres de control y los caracteres `<>:"|?*` se convierten en `_`. También quita los espacios y los puntos del principio y del final, así que un nombre como `..` queda vacío. Un nombre de más de 255 bytes se acorta, y se conserva una extensión de hasta 16 bytes. El nombre queda vacío cuando el cliente no envía ninguno o cuando no queda nada. El nombre es solo una etiqueta: nunca lo uses como ruta, y nunca confíes en su extensión.
- **Contenido.** Dovela comprueba el tipo que declara el cliente, no los bytes. Comprueba el contenido antes de confiar en él: analiza el CSV, decodifica la imagen o abre el PDF con una biblioteca pensada para archivos de usuarios. No devuelvas un archivo subido tal como llegó, porque puede contener HTML o un script. Si la aplicación debe devolver el archivo, responde con un `dovela.File` sin `Inline`, o guarda el archivo en un almacenamiento de objetos de otro dominio. Consulta [Archivos](#archivos).
- **Tamaño y tiempo.** El archivo se lee en memoria, como un cuerpo JSON. `HTTP_MAX_BODY_BYTES` (1 MiB por defecto) es el archivo más grande, y uno más grande recibe `413 body_too_large`. Este valor es el valor por defecto de todos los endpoints. `//dovela:maxbody` lo cambia para un endpoint, y `//dovela:timeout` con `read=` da a un archivo grande más tiempo para llegar ([Límites de un endpoint](RESILIENCE.md#límites-de-un-endpoint)). Cuando la guarda de memoria limita los cuerpos de las solicitudes (`HTTP_BODY_MEMORY`), el archivo ocupa lugar en ese presupuesto, y una solicitud que no encuentra lugar a tiempo recibe `503 overloaded`. Un archivo que no llega dentro de `HTTP_READ_TIMEOUT` recibe `400 body_timeout`. Un cuerpo vacío recibe `400 body_required`. Un cuerpo que termina antes de su `Content-Length` recibe `400 invalid_input`, así que el handler nunca recibe una parte de un archivo.
- **Formularios.** Dovela no lee formularios (`multipart/form-data` ni `application/x-www-form-urlencoded`), y `//dovela:accepts` no puede declararlos. Una página de otro sitio puede enviar un formulario sin consultar antes al navegador, con las cookies del usuario. Un cuerpo crudo con su propio tipo no se puede enviar de esa forma, salvo `text/plain`. Por eso, DOV117 advierte cuando un endpoint que lee una cookie acepta `text/plain`.
- **Idempotencia.** Con un `Idempotency-Key`, la huella de una subida cubre su tipo y su nombre, además de sus bytes. Una solicitud con un tipo no aceptado, un cuerpo vacío o un cuerpo demasiado grande o demasiado lento se rechaza antes de reservar la clave, así que la clave queda libre para un reintento corregido. Consulta [IDEMPOTENCY.md](IDEMPOTENCY.md).
- **Reglas.** DOV117 informa una subida sin `//dovela:accepts`, la directiva sin una subida, un campo `*dovela.Upload`, reglas `validate` en una subida y tipos de contenido que no son exactos, como `text/*` o `text/csv; charset=utf-8`. Una subida junto a otro campo de cuerpo es un segundo cuerpo, que informa DOV106. Una subida en un endpoint `GET`, `HEAD` o `DELETE` es un cuerpo no permitido (DOV109). Un `dovela.Upload` dentro de un cuerpo JSON, como un campo de un struct, es una advertencia de DOV117: se decodifica desde JSON con sus datos en base64, y no recibe nombre ni tipo de contenido de la solicitud. Consulta [RULES.md](RULES.md#endpoints).
- **Documentación.** OpenAPI describe el cuerpo de la solicitud por tipo de contenido, como contenido binario, con la cabecera opcional `Content-Disposition`. La consola de la documentación tiene un campo de archivo y una lista de los tipos aceptados. Envía archivos de hasta 700 KiB, y muestra su nombre, su tipo y su tamaño, nunca sus bytes. Las simulaciones hacen lo mismo.
- **Transportes.** gRPC lleva subidas cuando `GRPC_FILES` está definida (consulta [Archivos y subidas](TRANSPORTS.md#archivos-y-subidas)). La mensajería no las lleva. Consulta [TRANSPORTS.md](TRANSPORTS.md#el-núcleo-operaciones-invoke-y-transport).

Un front end envía el objeto de archivo de un `<input type="file">` como cuerpo de `fetch`. Fija `Content-Type` en el tipo que acepta el endpoint: los navegadores adivinan el tipo a partir de la extensión, y Windows puede informar un archivo CSV como `application/vnd.ms-excel`. Para un front end en otro origen, Dovela permite la cabecera de solicitud `Content-Disposition` por CORS cuando un endpoint recibe subidas.

```js
const file = document.querySelector("#books").files[0];
const name = encodeURIComponent(file.name).replace(/['()*]/g, (c) => "%" + c.charCodeAt(0).toString(16).toUpperCase());
const res = await fetch("/api/v1/books/import", {
  method: "POST",
  headers: {
    Authorization: `Bearer ${token}`,
    "Content-Type": "text/csv",
    "Content-Disposition": `attachment; filename*=UTF-8''${name}`,
  },
  body: file,
});
if (!res.ok) throw new Error(`import failed: ${res.status}`);
```

### Respuestas documentadas

Cada endpoint documenta su respuesta de éxito y los errores de tu código. También documenta los errores que el propio framework devuelve para ese endpoint.

| Código | Estado | Cuándo |
|---|---|---|
| `invalid_input` | 400 | El endpoint tiene parámetros o un cuerpo, o es un WebSocket que recibe mensajes. |
| `invalid_json`, `body_required` | 400 | El endpoint tiene un cuerpo, o es un WebSocket que recibe mensajes. |
| `unsupported_media_type`, `body_timeout` | 400 | El endpoint tiene un cuerpo. |
| `unsupported_upload_type` | 415 | El endpoint recibe una [subida de archivo](#subidas-de-archivos). |
| `body_too_large` | 413 | El endpoint tiene un cuerpo. |
| `invalid_api_key` | 401 | El endpoint acepta claves de API. |
| `invalid_token` / `auth_unavailable` | 401 / 503 | El endpoint acepta tokens bearer. |
| `insufficient_scope` | 403 | El endpoint exige alcances. |
| `invalid_cursor` | 400 | El endpoint lee un cursor de paginación (consulta [Paginación por cursor](#paginación-por-cursor)). |
| `rate_limited`, `internal_error`, `timeout` | 429, 500, 503 | Siempre. |
| `database_unavailable`, `transaction_conflict` | 503 | Con `database.outages` y `database.conflicts`, en los endpoints que llegan a la base de datos. |
| `dependency_unavailable` | 503 | Con `resilience.breakers`, en los endpoints que llaman a un puerto de salida. |
| `overloaded` | 503 | Con `resilience.overload`, y en cada stream de eventos, WebSocket y endpoint que responde con un archivo. |
| `too_many_streams` | 429 | Streams de eventos y WebSockets. |
| `upgrade_required`, `cors_origin_not_allowed` | 426, 403 | WebSockets. |

Con [certificados de cliente](CONFIGURATION.md#certificados-de-cliente), cada endpoint también puede responder `403 client_certificate_required`, y una solicitud que cambia algo puede responder `403 cors_origin_not_allowed`. La documentación y OpenAPI no los listan, porque dependen de un ajuste del despliegue.

Con claves de idempotencia y `HTTP_MAX_RESPONSE_BYTES` o `HTTP_RESPONSE_BUDGET`, un endpoint `POST` o `PATCH` también puede responder `409 idempotency_response_unavailable` (consulta [Idempotencia](IDEMPOTENCY.md#límites)). La documentación y OpenAPI tampoco lo listan.

Un endpoint que responde con un [archivo](#archivos) documenta los mismos errores. Su respuesta de éxito enumera los tipos de contenido que declara `//dovela:file`. Un endpoint que recibe una [subida de archivo](#subidas-de-archivos) documenta `invalid_input`, `body_required`, `body_timeout`, `body_too_large` y `unsupported_upload_type`, pero no `invalid_json` ni `unsupported_media_type`.

Con `schemas.errorExamples` en `dovela.json`, cada respuesta de error en OpenAPI tiene un ejemplo por cada uno de sus códigos. El ejemplo es el documento de problema con el que responde el servicio: `type`, `title`, `status`, `detail` y `code`. Deja fuera los miembros que cambian con cada solicitud. Los ejemplos se guardan una sola vez, en `components.examples`, con el nombre `problem.<code>`.

#### Declarar obsoleto un endpoint

`//dovela:deprecated` marca un endpoint como obsoleto en la documentación. Otras dos directivas avisan a los clientes en ejecución:

```go
// GetOrderV1 returns one order in the first format.
//
//dovela:route GET /api/v1/orders/{id}
//dovela:deprecation 2026-06-01
//dovela:sunset 2027-01-01
func (h *OrderHandler) GetOrderV1(ctx context.Context, in GetOrderInput) (OrderV1, error)
```

- `//dovela:deprecation DATE` marca el endpoint como obsoleto, igual que `//dovela:deprecated`, y envía `Deprecation: @1780272000` (RFC 9745): la fecha en segundos Unix.
- `//dovela:sunset DATE` envía `Sunset: Fri, 01 Jan 2027 00:00:00 GMT` (RFC 8594): la fecha a partir de la cual el endpoint puede dejar de funcionar. Por sí sola no marca el endpoint como obsoleto.
- Una fecha es un día, como `2027-01-01`, que significa la medianoche UTC, o una hora RFC 3339 con su zona, como `2027-01-01T09:00:00-03:00`. La fecha de retiro no puede ser anterior a la fecha de obsolescencia (DOV142).

Todas las respuestas del endpoint llevan las cabeceras: las respuestas de éxito, los errores como `401`, `400` y `429`, un `304`, el inicio de un stream de eventos, la respuesta al handshake de un WebSocket y las repeticiones idempotentes. Las respuestas que se envían antes de que una solicitud llegue al endpoint no las llevan: los límites de solicitudes del servidor, los preflights de CORS, `404` y `405`. Un handler que fija una de las dos cabeceras en `dovela.Response` reemplaza el valor. Con CORS, las dos cabeceras quedan expuestas a los clientes de navegador. OpenAPI muestra las fechas como `x-dovela-deprecation` y `x-dovela-sunset`, y documenta las cabeceras en las respuestas de éxito.

Las fechas solo se anuncian. El endpoint sigue funcionando después de su fecha de retiro hasta que lo quites.

### Solicitudes condicionales (ETag)

El paquete `etag` implementa la concurrencia optimista para recursos que tienen una versión numérica, como una versión de fila o un contador.

```go
// GetBook devuelve un libro. La cabecera ETag lleva su versión.
//
//dovela:route GET /api/v1/books/{id}
//dovela:header ETag Version of the book: send it back in If-Match to change it.
func (h *BookHandler) GetBook(ctx context.Context, in GetBookInput) (dovela.Response[Book], error) {
	b, err := h.catalog.Book(ctx, in.ID)
	if err != nil {
		return dovela.Response[Book]{}, err
	}
	return dovela.Response[Book]{Header: http.Header{"Etag": {etag.Version(b.Version)}}, Body: toBook(b)}, nil
}

// UpdateBookInput es la entrada de UpdateBook.
type UpdateBookInput struct {
	ID      int64       `path:"id" validate:"min=1"`
	Body    BookRequest `body:""`
	IfMatch string      `header:"If-Match" validate:"max=1000"` // el ETag que leyó el cliente
}

versions, conditional := etag.Versions[domain.Version](in.IfMatch)
```

- **Etiquetas.** `etag.Version(v)` escribe una etiqueta fuerte de 16 dígitos hexadecimales entre comillas, como `"00000000000007d1"`. Acepta cualquier tipo cuyo tipo subyacente sea `uint64`.
- **Lecturas.** El framework atiende las solicitudes condicionales de un endpoint `GET` que documenta `//dovela:header ETag`. Cuando `If-None-Match` nombra el ETag que devuelve el handler, el cliente recibe `304 Not Modified` sin cuerpo. La respuesta `304` se documenta de forma automática. Los endpoints que no documentan un ETag no cambian.
- **Escrituras.** `etag.Versions` lee la cabecera `If-Match`. Un valor vacío o `*` no fija ninguna condición. Una lista de etiquetas nombra las versiones que acepta el cliente. Las etiquetas débiles o mal formadas nunca coinciden. Cuando ninguna etiqueta es válida, la lista queda vacía y la escritura se debe rechazar. El adaptador de salida aplica el cambio solo si la fila sigue teniendo una de esas versiones. Lo comprueba en la misma sentencia (`WHERE version = ?`). Si no, devuelve un error `fault.PreconditionFailed` (412). Para que la condición sea obligatoria, devuelve un error `fault.PreconditionRequired` (428) cuando `conditional` es false.
- **Compresión.** Con `HTTP_COMPRESSION`, una respuesta con una etiqueta fuerte, como las de este paquete, nunca se comprime. Por lo tanto, la etiqueta que lee el cliente es la que `If-Match` acepta. Consulta [Compresión](CONFIGURATION.md#compresión).

### Paginación

El paquete `page` describe la paginación. Solo depende de `fault`, así que el dominio y los casos de uso pueden usarlo. Admite dos tipos de paginación.

| | Por desplazamiento: `page.Request`, `page.Result[T]` | Por cursor: `page.After`, `page.Window[T]` |
|---|---|---|
| El cliente pide | un número de página y un tamaño | los elementos que siguen a un cursor, y un tamaño |
| La respuesta tiene | los elementos, el total y el número de páginas | los elementos y el cursor de la página siguiente (`Next`, vacío en la última página) |
| Una página profunda cuesta | más cuanto más profunda es, porque la base de datos salta cada fila anterior (`FindPageByKeys` reduce este costo en algunas bases de datos) | lo mismo que la primera página, con un índice sobre las claves de orden |
| Las filas agregadas o quitadas mientras tanto | desplazan las páginas, así que un elemento puede aparecer dos veces o faltar | no desplazan las páginas |
| Úsala para | listas cortas con números de página | listas largas, feeds, exportaciones y scroll infinito |

Cada ejemplo usa un tipo. [bookstore](../../examples/bookstore) pagina por número con `gormdovela.FindPage`. [bookstore-sql](../../examples/bookstore-sql) pagina por cursor, con `page.EncodeCursor` y `page.DecodeCursor` en SQL directo.

#### Paginación por desplazamiento

`page.Request` tiene un `Number`, que empieza en 1, y un `Size`. `Normalize(defaultSize, maxSize)` ajusta esos valores. Convierte un número menor que 1 en 1, un tamaño menor que 1 en `defaultSize` y un tamaño mayor que `maxSize` en `maxSize`. `Offset()` devuelve la cantidad de filas anteriores a la página. `page.Result[T]` tiene los `Items`, la `Page` pedida y el `Total`. `Pages()` devuelve el número de páginas. Con GORM, `gormdovela.FindPage` cuenta las filas que coinciden y carga una página.

```go
q := filter(gormdovela.Conn(ctx, r.db), f) // Model y Where
total, err := gormdovela.FindPage(q, f.Page, &rows, func(q *gorm.DB) *gorm.DB {
	return q.Joins("Author").Order("title").Order("id") // una columna única al final: un orden estable
})
```

La consulta que se pasa a `FindPage` debe empezar en `gormdovela.Conn`, como cualquier otra consulta (DOV500). Sus tablas aparecen en la documentación como leídas. El JSON de una página es el DTO propio de la aplicación, así que los nombres de sus campos son los de tu API.

#### Paginación por cursor

El cliente envía el cursor que recibió con la página anterior. Para la primera página, no envía ningún cursor. `page.After` tiene el `Cursor` y el `Size`. Su método `Normalize(defaultSize, maxSize)` limita el tamaño de la misma forma que el de `page.Request`.

```go
type ListBooksInput struct {
	// After es el cursor de la página anterior: su campo next.
	After string `query:"after" validate:"max=1024"`
	// Size es la cantidad de libros por página.
	Size int `query:"size" default:"20" validate:"min=1,max=100"`
}

a := page.After{Cursor: in.After, Size: in.Size}.Normalize(20, 100)
```

Con GORM, `gormdovela.FindAfter` ordena por las claves, carga la página y devuelve el cursor de la página siguiente.

```go
q := filter(gormdovela.Conn(ctx, r.db), f) // Model y Where
next, err := gormdovela.FindAfter(q, f.After, &rows, []gormdovela.Key{
	{Column: "price", Desc: true},
	{Column: "id"}, // una columna única al final
})
return page.Window[Book]{Items: toBooks(rows), Next: next}, err
```

Las claves deben identificar una sola fila. La última clave debe ser única, normalmente la clave primaria, y ninguna clave puede admitir nulos. FindAfter fija el orden y el límite por sí mismo, así que sus scopes solo pueden agregar joins y preloads. Un índice sobre las claves, en el mismo orden, hace que cada página sea tan rápida como la primera.

Un endpoint puede ofrecer los dos tipos. `gormdovela.CursorAfter` devuelve el cursor que sigue a una fila de una página numerada. Así, un cliente que empieza con números de página puede continuar con cursores. La página numerada debe estar ordenada por las mismas claves.

```go
total, err := gormdovela.FindPage(q, p, &rows, sortedByKeys)
if err == nil && len(rows) > 0 && int64(p.Offset()+len(rows)) < total {
	next, err = gormdovela.CursorAfter(q, rows[len(rows)-1], keys)
}
```

Las páginas numeradas profundas son lentas con `FindPage`. Con `OFFSET`, la base de datos lee completas todas las filas anteriores a la página. `gormdovela.FindPageByKeys` carga la misma página, ordenada por claves, y lee solo claves de índice para las filas que salta. Además del conteo, ejecuta dos consultas. La primera consulta lee solo las columnas clave de la fila anterior a la página. Un índice sobre las claves que cubra las condiciones de `q` puede responder esta consulta sin leer la tabla. La segunda consulta carga la página que sigue a esa fila, de la misma forma que `FindAfter`. La función también devuelve el total y el cursor de la página siguiente.

```go
q := filter(gormdovela.Conn(ctx, r.db), f) // Model y Where
total, next, err := gormdovela.FindPageByKeys(q, f.Page, &rows, keys, withAuthor)
```

Las claves siguen las reglas de `FindAfter`. Los scopes solo pueden agregar joins y preloads. Las condiciones de `q` no deben depender de los scopes, porque el conteo y la consulta de claves se ejecutan solo sobre `q`. Cuando una página tiene menos filas después que antes, la función la lee desde el final, en orden inverso. Como resultado, la página del medio es la más costosa, y la última cuesta más o menos lo mismo que la primera. La función igual salta filas, así que el ahorro depende de la base de datos. Estas mediciones usan 150.000 filas y saltan 100.000 de ellas para llegar a una página:

- MySQL 8.0: 127 ms con `FindPage` y 9 ms con `FindPageByKeys`.
- PostgreSQL 16: 3 ms y 2 ms.
- SQL Server: de 36 a 85 ms con cualquiera de las dos funciones, porque SQL Server ya salta filas sobre un índice que cubre el orden.

Como la función lee desde el final, ninguna página salta más de la mitad de las filas. Solo un cursor (`FindAfter`) hace que una página profunda cueste lo mismo que la primera. Ofrece páginas numeradas para las primeras páginas, y el cursor para avanzar más.

En SQL escrito a mano (`sqldovela`), `page.EncodeCursor` y `page.DecodeCursor` hacen el mismo trabajo. `EncodeCursor(order, values...)` escribe los valores de las claves de orden de la última fila. `DecodeCursor(cursor, order, &dst...)` los vuelve a leer en punteros de los mismos tipos, en el mismo orden. El argumento `order` nombra el orden. Un cursor creado para un orden distinto se rechaza. Mantén constantes las dos sentencias, para que la documentación muestre sus tablas. Escribe la condición completa, porque SQL Server no tiene comparación de valores de fila. Empieza la condición con la primera clave sola (`price <= $2`). Esto repite parte de la condición que sigue. Sin embargo, permite que la base de datos vaya directo al cursor en lugar de leer el índice desde el principio.

```go
const (
	order     = "-price,id" // nombra el orden: se rechaza un cursor de otro orden
	firstPage = `SELECT id, title, price FROM books ORDER BY price DESC, id LIMIT $1`
	nextPage  = `SELECT id, title, price FROM books WHERE price <= $2 AND (price < $2 OR (price = $2 AND id > $3)) ORDER BY price DESC, id LIMIT $1`
)

var rows *sql.Rows
if a.Cursor == "" {
	rows, err = q.QueryContext(ctx, firstPage, a.Size+1)
} else {
	var price, id int64
	if err := page.DecodeCursor(a.Cursor, order, &price, &id); err != nil {
		return page.Window[Book]{}, err // page.ErrInvalidCursor: 400 invalid_cursor
	}
	rows, err = q.QueryContext(ctx, nextPage, a.Size+1, price, id)
}
// ... lee las filas en books. Una fila más de las que caben en la página indica que sigue otra:
var next string
if len(books) > a.Size {
	books = books[:a.Size]
	last := books[len(books)-1]
	next, err = page.EncodeCursor(order, last.Price, last.ID)
}
```

**Borrados lógicos en SQL Server.** Un índice filtrado por `deleted_at IS NULL` también debe incluir la columna, como en `CREATE INDEX … ON books (price) INCLUDE (deleted_at) WHERE deleted_at IS NULL`. Sin la columna, SQL Server comprueba la condición en la tabla por cada fila que lee del índice, aunque el filtro ya la garantiza. Saltar 50.000 filas tomó 28 ms sin la columna y 4 ms con ella.

Un cursor que no se puede leer, que tiene más de 8 KiB o que se creó para un orden distinto recibe `400 invalid_cursor`, en inglés o en español. `EncodeCursor` falla con una clave nula y cuando el cursor tendría más de 8 KiB. El analizador documenta `invalid_cursor` en cada endpoint que llama a `FindAfter` o `DecodeCursor`, o que devuelve `page.ErrInvalidCursor`. `FindPageByKeys` nunca lee un cursor, así que no agrega este error. Como en `FindPage` y `FindAfter`, su consulta debe empezar en `gormdovela.Conn` (DOV500), y sus tablas aparecen como leídas.

Un cursor es texto base64 que contiene los valores de las claves de orden del último elemento. Los clientes pueden leerlo y falsificarlo. Un cursor falsificado solo mueve el inicio de la página, dentro de las filas que la consulta ya permite. Sin embargo, cualquiera puede leer los valores de un cursor. Ordena solo por columnas que el cliente tiene permitido ver, y nunca por un valor secreto. Si el orden necesita un valor que el cliente no debe ver, sella el cursor.

#### Cursores sellados

`page.Sealer` cifra un cursor (AES-256-GCM), para que los clientes no puedan leerlo ni cambiarlo. Crea uno al arrancar con `page.NewSealer(keys...)`, sella el cursor que envías y abre el que recibes:

```go
cursor, err := h.cursors.Open("books.list", in.After) // antes de decodificarlo
if err != nil {
	return BookPage{}, err // page.ErrInvalidCursor: 400 invalid_cursor
}
w, err := h.catalog.Books(ctx, page.After{Cursor: cursor, Size: in.Size}.Normalize(20, 100))
if err != nil {
	return BookPage{}, err
}
next, err := h.cursors.Seal("books.list", w.Next)
if err != nil {
	return BookPage{}, err
}
return BookPage{Items: toBooks(w.Items), Next: next}, nil
```

- **Claves.** Cada clave tiene al menos 32 bytes aleatorios, por ejemplo de `openssl rand -base64 32`, decodificados. Cárgala desde una variable marcada con `secret:"true"`, y usa las mismas claves en todas las réplicas. La primera clave sella, y todas las claves abren, hasta 8. Para reemplazar una clave, agrega la nueva después de la actual en todas las réplicas, luego ponla primera, y quita la vieja cuando ningún cliente pueda tener cursores suyos.
- **Propósito.** El primer argumento nombra la lista, como el ID del endpoint. Un cursor sellado para un propósito se rechaza para cualquier otro, así que da a cada lista el suyo. Escríbelo como una constante, y nunca lo tomes de la solicitud. Para impedir que un llamador use el cursor de otro, agrégale el sujeto del llamador.
- **No es un permiso, y no vence.** La consulta debe seguir seleccionando solo las filas que el llamador puede ver.
- **Al activarlo se rechazan los cursores que los clientes ya tienen.** Un cursor sin sellar recibe `400 invalid_cursor`, y el cliente vuelve a empezar desde la primera página. Lo mismo ocurre cuando se quita una clave.
- Un cursor sellado es alrededor de un tercio más largo que el original, más 44 caracteres. Comprueba que la regla `max` del parámetro deje lugar para él. Un cursor vacío sigue vacío.

## Muchos endpoints parecidos

Algunos servicios exponen muchos recursos con las mismas operaciones. Un ejemplo son los datos maestros de un sistema de gestión, con operaciones para listar, obtener, crear, modificar y dar de baja en cien tablas. Esta sección explica cómo escribir un servicio así con Dovela.

### Handlers explícitos

Cada endpoint es un método handler con su propia ruta. Es una decisión de diseño. Ninguna directiva declara varios endpoints a la vez. Así, cada endpoint conserva un ID estable, su propia seguridad y sus alcances, su propio tipo de entrada y su propia documentación. Un cambio en un recurso nunca cambia el contrato de otro recurso.

El tipo del handler, el tipo del caso de uso y el puerto deben ser tipos concretos:

- Un tipo de handler no puede tener parámetros de tipo, como `CRUD[T]`, y su constructor tampoco. El código generado los nombra sin argumentos de tipo. La compilación falla con DOV300.
- Un tipo genérico de la capa de aplicación no cuenta como implementación de un puerto. La compilación falla con DOV200.
- Una interfaz genérica no puede ser un puerto (DOV202).

El código genérico funciona en los demás lugares, que se describen en la sección siguiente.

### Código genérico

Estas partes genéricas funcionan, y la documentación las describe:

- Los tipos genéricos, como `Item[T]` o `page.Result[T]`, como salidas y cuerpos. Los alias de tipo genéricos también funcionan (consulta [Salida](#salida)).
- Las funciones auxiliares genéricas. Los errores que devuelven se documentan en cada endpoint que las llama.
- Los adaptadores de salida genéricos. Un constructor de la capa de salida devuelve una instancia, como `&Repo[domain.Book]{}`, como el puerto.
- Un tipo concreto que incrusta una instancia de un struct genérico, como un caso de uso. La lógica compartida está en los métodos del struct.

El handler sigue siendo explícito, y una función genérica hace el trabajo compartido:

```go
// Page es una página de resultados, con los nombres de campo de esta API.
type Page[T any] struct {
	// Items son los resultados de la página.
	Items []T `json:"items"`
	// Total es la cantidad de resultados de todas las páginas.
	Total int64 `json:"total"`
}

// pageOf convierte una página del caso de uso en una página de la API.
func pageOf[T, D any](r page.Result[T], conv func(T) D) Page[D] {
	out := Page[D]{Items: make([]D, 0, len(r.Items)), Total: r.Total}
	for _, v := range r.Items {
		out.Items = append(out.Items, conv(v))
	}
	return out
}

// ListBooks devuelve una página de libros.
//
//dovela:route GET /api/v1/books
//dovela:id books.list
func (h *BookHandler) ListBooks(ctx context.Context, in ListBooksInput) (Page[Book], error) {
	r, err := h.catalog.Books(ctx, page.Request{Number: in.Page, Size: in.Size})
	if err != nil {
		return Page[Book]{}, err
	}
	return pageOf(r, toBook), nil
}
```

Un caso de uso incrusta el struct genérico y llama al puerto en su propio método:

```go
// lister contiene la lógica de paginación que comparten los casos de uso de todos los recursos.
type lister[T any] struct{ defaultSize, maxSize int }

// request ajusta la página que pidió el cliente.
func (l lister[T]) request(p page.Request) page.Request {
	return p.Normalize(l.defaultSize, l.maxSize)
}

// result arma la página de resultados.
func (l lister[T]) result(p page.Request, rows []T, total int64) page.Result[T] {
	return page.Result[T]{Items: rows, Page: p, Total: total}
}

// BookService implementa los casos de uso de los libros.
type BookService struct {
	lister[domain.Book]
	store ports.BookStore
}

// Books devuelve una página de libros.
func (s *BookService) Books(ctx context.Context, p page.Request) (page.Result[domain.Book], error) {
	p = s.request(p)
	rows, total, err := s.store.List(ctx, p) // el puerto se llama en código concreto
	if err != nil {
		return page.Result[domain.Book]{}, err
	}
	return s.result(p, rows, total), nil
}
```

Dos reglas mantienen la documentación completa y exacta:

- **Dentro del código genérico, llega a un puerto a través de un parámetro de tipo.** El analizador sigue una llamada a través de un parámetro de tipo en cada instancia. Con `type getter[T any, S finder[T]] struct{ store S }`, donde `finder` es una interfaz genérica de la capa de aplicación, la instancia `getter[domain.Book, ports.BookStore]` documenta los errores del almacén de libros. Un campo cuyo tipo es una interfaz genérica con parámetros de tipo como argumentos, como en `store finder[T]`, puede contener cualquier implementación. El analizador no sigue una llamada a través de él, y DOV403 informa la llamada. Una llamada al puerto desde código concreto, como arriba, siempre se sigue.
- **Devuelve la variable del error en lugar de un campo.** Un error guardado en un campo de un struct, como en `&repo[domain.Book]{notFound: domain.ErrBookNotFound}`, cuenta para cada lectura del campo, como en `return nil, r.notFound`. Cuando las instancias de un mismo tipo genérico guardan errores distintos en el mismo campo, cada endpoint que lee el campo los documenta todos. Devuelve la variable del error, o pásala como argumento, como hace `gormdovela.Get`, para que cada endpoint documente solo sus propios errores.

### Un generador propio

Una herramienta propia puede escribir los handlers, sus entradas y los casos de uso a partir de una definición, como un archivo JSON. Dovela lee los archivos que escribe como cualquier otro código. Sigue estas reglas:

- **Escribe `//dovela:id` y `//dovela:tag` en cada handler.** El ID predeterminado sale de nombres en inglés. El recurso es el nombre del tipo del handler sin `Handler`, en snake case y con un plural del inglés. Por ejemplo, `ClienteHandler` da `clientes`, `ClientesHandler` da `clienteses` y `SucursalHandler` da `sucursals`. La acción quita el recurso solo cuando el nombre del método lo contiene en esa forma. Por eso, `SucursalHandler.ListarSucursales` recibe el ID `sucursals.listar_sucursales`. Un ID explícito tampoco cambia cuando la herramienta renombra un tipo.
- **Escribe los comentarios de documentación** de los handlers, de las entradas y de sus campos (DOV108, DOV600). Se convierten en la documentación.
- **Declara la seguridad de cada endpoint**, con `//dovela:security` y `//dovela:scope`. Los endpoints que modifican datos maestros conservan sus alcances. Escribe `//dovela:shared` solo para los recursos que cualquier llamador autenticado puede leer, y hazlo un ajuste de cada recurso en la definición. Nunca lo escribas para todos los recursos, porque silencia DOV700 en todos los endpoints que escribe la herramienta.
- **Mantén constante el SQL.** Escribe una sentencia para cada recurso, con los valores en marcadores (`?`, `$1` o `@p1`, según el driver). Si el código compartido arma el texto SQL a partir del nombre de una tabla o de una columna, toma el nombre solo de la definición, que así funciona como lista permitida, y marca la sentencia con `//dovela:trustedsql`. Los valores siguen yendo en marcadores.
- **Ejecuta la herramienta antes de `dovela generate`.** `go generate` ejecuta las directivas de un archivo en el orden en que aparecen. Escribe las dos líneas en el archivo de `main`, o llama a los dos comandos desde un script:

```go
//go:generate go run ./tools/crudgen -in resources.json
//go:generate go tool dovela generate

func main() { ... }
```

- **Comprueba la salida de la herramienta en CI.** `dovela check` comprueba solo el paquete que genera Dovela. No comprueba los archivos que escribe tu herramienta. Ejecuta la herramienta en CI, y haz que falle cuando un archivo cambia o aparece un archivo nuevo:

```sh
go generate ./...
test -z "$(git status --porcelain)" || { git status --short; exit 1; }
```

### Errores del código compartido

La documentación de los errores no depende de los valores. El analizador reúne todos los errores que una función puede devolver, sean cuales sean sus argumentos. Esto tiene cuatro consecuencias para el código compartido:

- **Un puerto compartido documenta los errores de todos los recursos.** Un puerto como `Masters.Create(ctx, resource, values)` atiende a todos los recursos. Cada endpoint que lo llama documenta los errores de todos los recursos. La documentación está completa, pero un endpoint puede listar errores que su recurso nunca devuelve.
- **Una tabla de funciones documenta los errores de todas sus funciones.** El analizador sigue las funciones que las capas guardan en una variable de nivel de paquete o en un campo de un struct, como un `map[string]func(context.Context) error` con una función para cada recurso. Cada endpoint que lee la tabla documenta los errores de todas las funciones que contiene. DOV403 informa un valor de función que el analizador no puede seguir, como uno que fija `main`. Indica los errores de esa llamada con `//dovela:returns`. Un valor de función que no devuelve un error, como `conv` más arriba, nunca se informa.
- **Una tabla de errores documenta todos sus errores.** Un error que las capas guardan en una variable de nivel de paquete o en un campo de un struct cuyo tipo contiene errores, como en `var byCode = map[int]error{1: ErrTooBig}`, cuenta para cada lectura de la variable o del campo. Una comparación con la tabla no cuenta, ni tampoco un bucle que solo compara sus valores, como en `for _, e := range retryable { if errors.Is(err, e) { return true } }`.
- **Para los errores exactos de cada recurso, da a cada recurso su propio camino por el código.** Escribe un método de puerto, o un método de caso de uso, para cada recurso. Un generador puede escribir estos métodos.

Una violación de una clave única o de una clave foránea que el adaptador de salida no traduce se convierte en `500 internal_error`. Tradúcela a un error del dominio declarado como variable de nivel de paquete. Así, cada endpoint que llega al adaptador lo documenta. Con GORM, `gormdovela.Applied` traduce las claves duplicadas (consulta [Funciones auxiliares de repositorio](#funciones-auxiliares-de-repositorio)), y `gorm.ErrForeignKeyViolated` informa una violación de clave foránea. Con `database/sql`, lee el número de error del driver. Estos números son 2601 y 2627 (clave duplicada) y 547 (clave foránea o restricción check) en SQL Server, 23505 y 23503 en PostgreSQL, y 1062, 1451 y 1452 en MySQL.

```go
var (
	// ErrDuplicate se devuelve cuando otro registro tiene la misma clave.
	ErrDuplicate = fault.Conflict("duplicate_record", "Another record has the same key.")
	// ErrConstraint se devuelve cuando un cambio rompe una referencia o una comprobación.
	ErrConstraint = fault.Conflict("constraint_violated", "The change breaks a reference to another record or a check of the data.")
)

// constraintError traduce las violaciones de restricciones de SQL Server.
func constraintError(err error) error {
	var se interface{ SQLErrorNumber() int32 }
	if !errors.As(err, &se) {
		return err
	}
	switch se.SQLErrorNumber() {
	case 2601, 2627:
		return ErrDuplicate.Wrap(err)
	case 547:
		return ErrConstraint.Wrap(err)
	}
	return err
}
```

`Wrap` conserva el error del driver como causa. El cliente nunca lo recibe. El SQL armado en tiempo de ejecución y marcado con `//dovela:trustedsql` sigue funcionando y, con `database.outages`, sus endpoints documentan las caídas de la base de datos. Sin embargo, la página del endpoint lista solo las tablas cuyo nombre es constante por completo en el texto (consulta [Qué comprueba el analizador](DATABASES.md#qué-comprueba-el-analizador)).

## Paquete generado

`go tool dovela generate` escribe el paquete que nombra `output`. No edites este paquete. Vuelve a generarlo después de cambiar handlers, casos de uso, puertos, adaptadores o `dovela.json`. En CI, ejecuta `go tool dovela check`. Este comando falla cuando el paquete falta, está desactualizado o contiene archivos obsoletos. Si agregas una línea `//go:generate go tool dovela generate` en `main`, `go generate ./...` vuelve a generar el paquete.

| Archivo | Contenido |
|---|---|
| `zz_dovela_app.go` | `Deps`, `New(deps Deps, opts ...dovela.Option) (*dovela.Server, error)`, `OpenAPI()` y `Manifest()`. Las dos últimas devuelven copias de los documentos incrustados. El archivo también contiene las comprobaciones de generación (consulta [COMPATIBILITY.md](COMPATIBILITY.md#generaciones-del-código-generado)). |
| `zz_dovela_routes.go` | Un adaptador por endpoint. Cada adaptador enlaza y valida la entrada, llama al handler y escribe la respuesta. El archivo se escribe cuando la aplicación tiene endpoints. |
| `zz_dovela_trace.go` | Los decoradores de trazas de los puertos. Con `resilience.breakers`, también contiene los circuit breakers. El archivo se escribe cuando un constructor recibe un puerto. |
| `dovela.manifest.json`, `dovela.openapi.json` | El manifiesto que muestra la interfaz de documentación (bajo `/_dovela` por defecto) y el documento OpenAPI 3.1. Los dos archivos van incrustados en el binario. |

`New` llama a cada constructor una vez, en orden de dependencias, y devuelve el servidor. `main` le pasa `Deps` y las opciones. Con `dovela.Run`, las opciones salen de `svc.Options()` (consulta [CONFIGURATION.md](CONFIGURATION.md)). Un tipo que el paquete generado necesita y al que no puede hacer referencia se informa como DOV140. Esto ocurre con un tipo de handler, de entrada, de mensaje o de `Deps` no exportado. También ocurre con un tipo de un paquete `internal` que el paquete generado no puede importar. Para resolverlo, exporta el tipo o muévelo.

## Seguridad por defecto

- Los endpoints requieren una clave de API, salvo que `security.default` o el endpoint indiquen otra cosa. Usa `//dovela:security bearer` para tokens de acceso (consulta [AUTHENTICATION.md](AUTHENTICATION.md)) o `//dovela:security none`.
- Entre sus otras comprobaciones, `dovela.New` se niega a arrancar en dos casos. El primer caso es cuando un endpoint necesita una clave o un token y no hay nada configurado para comprobarlo. El segundo caso es cuando la documentación está activada con una clave de acceso de menos de 32 caracteres, o sin clave de acceso ni inicio de sesión único (SSO).

Consulta [SECURITY.md](SECURITY.md) para conocer el modelo de seguridad completo.
