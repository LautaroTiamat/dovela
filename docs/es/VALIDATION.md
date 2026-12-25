# Validación

[English](../VALIDATION.md) · **Español**

Puedes agregar una etiqueta `validate` a los campos de entrada y a los campos de los tipos del cuerpo, a cualquier profundidad. Esto incluye los elementos de listas y arreglos, los valores de mapas, los tipos recursivos, como un árbol cuyos nodos contienen a sus hijos, y los structs anónimos. Por ejemplo:

```go
type NewBookRequest struct {
	Title string   `json:"title" validate:"required,max=200"`
	ISBN  string   `json:"isbn"  validate:"required,pattern=^[0-9]{13}$"`
	Price int64    `json:"price_cents" validate:"min=1,max=10000000"`
	Tags  []string `json:"tags"  validate:"max=10"`
	Kind  string   `json:"kind"  validate:"oneof=paperback hardcover ebook"`
}
```

Dovela genera código Go simple para estas comprobaciones. Estas comprobaciones no usan reflexión mientras se atiende una solicitud. La única excepción es comprobar si un struct o un arreglo `required` que no se puede comparar con `==` es cero. En tiempo de build, el analizador comprueba cada regla contra el tipo de su campo. Si una regla no puede aplicarse, `dovela generate` falla con DOV107. Esto incluye los números que no caben en el campo, como `max=300` en un `int8`, `min=1.5` en un `int` o `Inf` en un float.

Las mismas comprobaciones se ejecutan en todas las formas en que un handler recibe entrada. Esto abarca las solicitudes HTTP, las llamadas hechas con `Server.Invoke` (gRPC, mensajería, trabajos) y los mensajes de un [WebSocket](REALTIME.md#websockets).

- [Reglas](#reglas)
- [Semántica](#semántica)
- [JSON estricto](#json-estricto)
- [Respuestas de error](#respuestas-de-error)
- [La validación y el documento OpenAPI](#la-validación-y-el-documento-openapi)
- [Las reglas de negocio van en el dominio](#las-reglas-de-negocio-van-en-el-dominio)

## Reglas

| Regla | Se aplica a | Significado |
|---|---|---|
| `required` | cualquier tipo | El valor debe estar presente y no ser cero. Esto significa una cadena, lista o mapa no vacíos, un puntero o `any` distinto de nil, un número distinto de cero, `true` para un booleano, un `time.Time` distinto de cero, o un arreglo o struct en el que al menos un campo o elemento no sea cero. |
| `min=n` | números | El valor es ≥ n. |
|  | cadenas | Al menos n caracteres (puntos de código Unicode, no bytes). |
|  | listas, mapas | Al menos n elementos. |
| `max=n` | números | El valor es ≤ n. |
|  | cadenas | Como máximo n caracteres. |
|  | listas, mapas | Como máximo n elementos. |
| `len=n` | cadenas, listas, mapas | Exactamente n caracteres o elementos. |
| `oneof=a b c` | cadenas, números | Uno de los valores de la lista separada por espacios. |
| `email` | cadenas | Una dirección de e-mail simple, como `ana@example.com`, sin nombre visible. |
| `url` | cadenas | Una URL `http` o `https` absoluta con host. |
| `pattern=re` | cadenas | El valor coincide con la expresión regular RE2. Debe ser la **última** regla, porque todo lo que sigue a `pattern=` se lee como la expresión, incluidas las comas. Ancla la expresión (`^…$`) para que coincida con el valor completo. |

Separa las reglas con comas. `required`, `email` y `url` no llevan argumento. Las demás reglas necesitan uno. En cadenas, listas y mapas, `min`, `max` y `len` llevan un entero no negativo. En números, el argumento debe caber en el tipo del campo. El análisis falla ante una regla desconocida, ante una regla vacía (`required,,max=5`) y ante un patrón que no compila.

Una regla en una lista o un mapa se aplica a la colección, no a sus elementos. Por ejemplo, `max=10` en un `[]string` permite como máximo 10 elementos. Los elementos se comprueban con las etiquetas de su propio tipo. Para una lista de structs, pon las reglas en los campos del struct.

Algunas reglas no pueden aplicarse al tipo del propio campo del cuerpo, como en ``Body Book `body:"" validate:"email"` ``. Una regla así nunca se comprueba. El análisis la informa como advertencia y no falla.

## Semántica

- **Valores opcionales.** Las reglas distintas de `required` no se aplican cuando una cadena, lista o mapa está vacío. Por ejemplo, `validate:"email"` acepta un valor ausente y comprueba el valor cuando está presente. Agrega `required` para que el campo sea obligatorio. Los números siempre se comprueban, así que `min=1` sin `required` rechaza `0`.
- **Punteros.** Un puntero nil se acepta, salvo que el campo sea `required`. Cuando el puntero tiene valor, las reglas se aplican al valor al que apunta, aunque ese valor esté vacío. Por ejemplo, un `*string` que apunta a `""` no cumple `min=3`. Usa punteros para los números opcionales cuando `0` es un valor con significado.
- **Números obligatorios.** Con `required`, el valor `0` se rechaza y se informa una sola vez, como `required`. Las demás reglas se aplican a cualquier otro valor.
- **Parámetros.** Los valores de ruta, query, encabezado y cookie se convierten primero al tipo del campo. Los enteros deben estar en decimal y caber en el tipo. Los floats deben ser finitos. Los booleanos se leen como los lee `strconv.ParseBool` de Go (`true`, `false`, `1`, `0`…). Las fechas y horas usan RFC 3339, o la forma `2006-01-02` cuando la etiqueta tiene la opción `date`. Los espacios alrededor de un número, booleano o fecha se ignoran. Un tipo con `UnmarshalText` lee el valor tal como se envió, y un valor de más de 1024 bytes se rechaza. Si un valor no se puede convertir, se informa con la regla `type` (`must be an integer`), y las demás reglas del campo no se comprueban. Un valor de query, encabezado o cookie vacío cuenta como ausente, así que se aplica su `default`. Una cookie enviada más de una vez con valores distintos se informa con la regla `duplicate`. Un slice de query toma cada parámetro repetido (`?tag=a&tag=b`) y no separa los valores por comas, salvo que su etiqueta tenga la opción `comma`. Un slice de encabezado lee un encabezado de lista. Los problemas de un elemento se informan con un índice, como `tag[1]`. Una lista con `comma`, una lista de encabezado y un slice de tipos con `UnmarshalText` declaran `max` o `len`. Cuando una solicitud envía más elementos, la lista se informa con esa regla y no se convierte ningún elemento. [CONVENTIONS.md](CONVENTIONS.md#entrada) enumera las etiquetas de enlace, sus opciones y sus tipos.
- **Un problema por campo.** Cada campo informa solo su primer problema. Así se evita una serie de errores derivados para el mismo campo.
- **Longitudes y columnas de base de datos.** `min`, `max` y `len` cuentan caracteres (puntos de código). `maxLength` de JSON Schema, `varchar(n)` de PostgreSQL y las columnas `utf8mb4` de MySQL cuentan de la misma manera. En cambio, `NVARCHAR(n)` de SQL Server cuenta unidades de código UTF-16. Un carácter fuera del plano multilingüe básico, como un emoji, ocupa dos unidades. Por eso, `max=200` acepta 200 emojis, que ocupan 400 unidades. La inserción en una columna `NVARCHAR(200)` falla entonces con el error 2628, y el cliente recibe `500 internal_error`. En SQL Server, vuelve a comprobar la longitud en el dominio sumando `utf16.RuneLen` de cada carácter, y devuelve un error de validación. El proyecto que crea `dovela new` lo hace con sus títulos.
- **Todos los campos a la vez.** Todos los problemas de la solicitud, tanto de los parámetros como del cuerpo, se devuelven en una sola respuesta `400 invalid_input`. Así, un cliente puede corregir todo en una sola ida y vuelta. Una respuesta enumera los primeros 100 problemas. Una solicitud con más problemas se rechaza de la misma forma. Por ejemplo:

```json
{
  "type": "about:blank",
  "title": "Bad Request",
  "status": 400,
  "detail": "The request input is not valid.",
  "instance": "/api/v1/orders",
  "code": "invalid_input",
  "request_id": "8f2c4b1e9a7d3c60e5f1a2b4",
  "errors": [
    { "field": "title", "rule": "required", "message": "is required" },
    { "field": "items[2].quantity", "rule": "min", "message": "must be greater than or equal to 1" }
  ]
}
```

Los mensajes están en inglés por defecto. Con `APP_LANGUAGE=es`, se escriben en español. Los valores de `rule` y `field` nunca cambian.

Las rutas de los campos usan los nombres JSON de los campos del cuerpo, por ejemplo `items[2].quantity`, o `tags[blue].name` para el valor de un mapa. Para los valores de ruta, query y encabezado, usan el nombre del parámetro.

- **Un cuerpo `null`.** Si un cuerpo puntero (`Body *NewBook` con `body:""`) recibe el literal JSON `null`, la solicitud se rechaza con `body_required`, igual que con un cuerpo vacío. El handler nunca recibe un cuerpo nil.
- **Structs embebidos.** Los campos de un struct embebido se comprueban donde los ubica `encoding/json`, es decir, en el objeto exterior. Esto también funciona con structs embebidos no exportados. Si el mismo campo se promueve desde dos structs embebidos a la misma profundidad, el campo es ambiguo y el análisis falla. Un cuerpo no puede embeber un puntero a un struct no exportado, porque `encoding/json` no puede decodificar en él.

## JSON estricto

Antes de que se aplique cualquier regla, el cuerpo debe ser un JSON que todos los parsers lean de la misma manera. Dovela ya rechaza los errores de sintaxis, los campos desconocidos, los valores de tipo incorrecto, los datos sobrantes y el cuerpo vacío. Además, rechaza los siguientes casos con `400 invalid_json`:

- **Un nombre repetido en un objeto**, a cualquier profundidad, como `{"role":"user","role":"admin"}`. `encoding/json` conserva el último valor, pero otros parsers conservan el primero. Por eso, un gateway, una verificación de firma o un log de auditoría ubicados delante del servicio podrían ver una solicitud distinta de la que ve el handler. Los nombres se comparan después de resolver los escapes (`"r\u006fle"` es `"role"`) e **ignorando mayúsculas y minúsculas**. Así es como `encoding/json` asocia los nombres con los campos del struct. Por ejemplo, `{"role":"user","Role":"admin"}` asignaría `"admin"` a `Role`.
- **UTF-8 inválido** en una cadena, y **escapes de surrogate sin par** como `"\ud800"`. `encoding/json` los reemplazaría por `U+FFFD` sin informarlo. [I-JSON, RFC 7493](https://www.rfc-editor.org/rfc/rfc7493) exige rechazarlos.

El miembro `detail` describe qué se encontró y dónde. Por ejemplo:

```json
{ "status": 400, "code": "invalid_json", "detail": "The request body is not valid JSON for this operation. (duplicate name in an object at byte 15)" }
```

Los otros detalles son `syntax error at byte N`, `unexpected data after the JSON value` e `invalid UTF-8 or unpaired surrogate in a string at byte N`. Los campos desconocidos y los valores de tipo incorrecto se informan en cambio en `errors`, sin `rule`. Un ejemplo es `{"field": "price_cents", "message": "must be of type integer"}`. Para un campo desconocido, el mensaje es `is not a known field`. Un nombre de campo tomado del cuerpo se recorta a 64 bytes.

El framework también rechaza un cuerpo que contiene un mapa cuyas claves solo difieren en mayúsculas y minúsculas, como `{"tags":{"a":1,"A":2}}`. El motivo es que el runtime no puede distinguir un mapa de un struct. Si tu API necesita claves así, usa `dovela.WithJSONCaseSensitiveNames()` para comparar los nombres de forma exacta. Los duplicados exactos se siguen rechazando.

La comprobación recorre el cuerpo una sola vez, antes de decodificarlo. No reserva memoria para objetos de hasta 16 nombres. Agrega alrededor de un microsegundo para un cuerpo de 1 KiB.

## Respuestas de error

Cada problema de entrada recibe un documento de problema (`application/problem+json`) con un `code` estable. Si el cuerpo no se puede decodificar, la respuesta informa solo ese problema, aunque un parámetro también sea incorrecto. Los problemas de los parámetros y de las reglas se informan cuando el cuerpo ya se puede decodificar.

| Estado | Código | Cuándo |
|---|---|---|
| 400 | `invalid_input` | Parámetros que no se pueden convertir y reglas que fallan. Se enumeran en `errors`. |
| 400 | `invalid_json` | El cuerpo no es JSON válido para la operación (ver [JSON estricto](#json-estricto)). |
| 400 | `body_required` | El cuerpo está vacío, o es `null` en un cuerpo puntero. |
| 400 | `unsupported_media_type` | El cuerpo se envía sin `Content-Type`, o con un tipo distinto de `application/json` o de otro tipo `+json`. |
| 400 | `body_timeout` | El cuerpo no llegó dentro de `HTTP_READ_TIMEOUT` porque el cliente lo envió demasiado lento. |
| 413 | `body_too_large` | El cuerpo supera `HTTP_MAX_BODY_BYTES`. |
| 415 | `unsupported_content_encoding` | El cuerpo tiene un `Content-Encoding` distinto de `identity`. |
| 415 | `unsupported_upload_type` | El cuerpo de una [subida de archivo](CONVENTIONS.md#subidas-de-archivos) se envía sin `Content-Type`, o con un tipo que `//dovela:accepts` no declara. La cabecera `Accept` enumera los tipos aceptados. |
| 503 | `overloaded` | Los cuerpos que se están leyendo ya ocupan todo `HTTP_BODY_MEMORY` (ver [Resiliencia](RESILIENCE.md#memoria)). |

[CONVENTIONS.md](CONVENTIONS.md#errores) explica cómo tus propios errores se convierten en documentos de problema.

## La validación y el documento OpenAPI

Las reglas también aparecen en `dovela.openapi.json` como palabras clave de JSON Schema. Algunos ejemplos son `minLength`, `maxItems`, `minProperties` para mapas, `enum`, `pattern`, `format: email` y `format: uri`. JSON Schema no puede expresar todos los detalles del comportamiento descrito antes. En tres casos, el documento es un poco más permisivo o un poco más estricto que el servicio:

- **Valores opcionales.** Las reglas distintas de `required` no se aplican a una cadena, lista o mapa vacíos, pero el esquema igual declara `minLength` o `minItems`. Un cliente que sigue el esquema envía un valor válido o no envía el campo, y ambos casos se aceptan.
- **Obligatorio significa presente y distinto de cero.** En JSON Schema, `required` solo significa que la propiedad está presente. Dovela además rechaza `""`, `[]`, `{}`, `null`, `false` y, en los números, `0`.
- **Rutas comodín.** OpenAPI no tiene notación para `{$}` ni para `{name...}`. `GET /files/{$}` se documenta como `/files/`, y `GET /files/{path...}` se documenta como `/files/{path}`. Si dos rutas con el mismo método tuvieran la misma ruta documentada, el análisis falla (DOV103).

## Las reglas de negocio van en el dominio

Las etiquetas `validate` comprueban la forma de la entrada. Las reglas que dependen del estado, como "el ISBN es único" o "hay stock suficiente", van en el dominio o en el caso de uso. Ese código devuelve un error `fault` declarado. Dovela también documenta esos errores, siguiendo las llamadas desde el handler.
