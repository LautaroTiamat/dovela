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
- [Reglas para los elementos de listas y mapas](#reglas-para-los-elementos-de-listas-y-mapas)
- [Qué aceptan las reglas de formato](#qué-aceptan-las-reglas-de-formato)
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
| `gt=n` | números | El valor es > n. |
| `lt=n` | números | El valor es < n. |
| `maxutf16=n` | cadenas | Como máximo n unidades de código UTF-16. Es lo que cuenta una columna `NVARCHAR(n)` de SQL Server (ver [Semántica](#semántica)). |
| `oneof=a b c` | cadenas, números | Uno de los valores de la lista separada por espacios. |
| `email` | cadenas | Una dirección de e-mail simple, como `ana@example.com`, sin nombre visible. |
| `url` | cadenas | Una URL `http` o `https` absoluta con host. |
| `uuid` | cadenas | Un UUID en su forma de texto, como `123e4567-e89b-12d3-a456-426614174000`. |
| `date` | cadenas | Una fecha con la forma `2006-01-02` que existe en el calendario. |
| `ip` | cadenas | Una dirección IPv4 o IPv6. |
| `ipv4` | cadenas | Una dirección IPv4, como `192.0.2.1`. |
| `ipv6` | cadenas | Una dirección IPv6, como `2001:db8::1`. |
| `hostname` | cadenas | Un nombre de host, como `api.example.com`. |
| `alpha` | cadenas | Una o más letras ASCII (de `A` a `Z` y de `a` a `z`). |
| `alnum` | cadenas | Una o más letras y dígitos ASCII. |
| `unique` | listas de cadenas, números o booleanos | No hay dos elementos iguales. La lista también debe tener `max` o `len`. |
| `each` | listas, mapas | Las reglas que le siguen se aplican a cada elemento de la lista, o a cada valor del mapa. |
| `pattern=re` | cadenas | El valor coincide con la expresión regular RE2. Debe ser la **última** regla, porque todo lo que sigue a `pattern=` se lee como la expresión, incluidas las comas. Ancla la expresión (`^…$`) para que coincida con el valor completo. |

Separa las reglas con comas. `min`, `max`, `len`, `gt`, `lt`, `maxutf16`, `oneof` y `pattern` necesitan un argumento. Las demás reglas no llevan ninguno. En cadenas, listas y mapas, `min`, `max` y `len` llevan un entero no negativo, y también `maxutf16`. En números, el argumento debe caber en el tipo del campo. El análisis falla ante una regla desconocida, ante una regla vacía (`required,,max=5`) y ante un patrón que no compila.

La versión v1.3.0 agregó las reglas `gt`, `lt`, `maxutf16`, `uuid`, `date`, `ip`, `ipv4`, `ipv6`, `hostname`, `alpha`, `alnum`, `unique` y `each`. Una versión anterior las informa como reglas desconocidas. Una etiqueta que usa alguna de ellas se comprueba completa: cada regla de la etiqueta debe corresponder a su campo, y una regla que no corresponde es un error (DOV107).

Algunas reglas de las versiones anteriores no pueden aplicarse al tipo del propio campo del cuerpo, como en ``Body Book `body:"" validate:"email"` ``. Una regla así nunca se comprueba. El análisis la informa como advertencia y no falla, siempre que la etiqueta no use ninguna regla de la v1.3.0.

**Dónde cuentan las reglas.** Las reglas se comprueban en lo que trae una solicitud: los parámetros, el cuerpo y los mensajes de un WebSocket. Un tipo que solo se envía, como la salida de un handler o los datos de un evento, nunca se comprueba. Sus etiquetas `validate` de las versiones anteriores siguen apareciendo en su esquema. Una etiqueta que allí usa una regla de la v1.3.0 se ignora completa, como la ignoraban las versiones anteriores. Así, una aplicación cuyos tipos de salida llevan las etiquetas de otra biblioteca de validación conserva sus documentos como estaban. Cuando una solicitud también lee ese mismo tipo, sus reglas se comprueban y se documentan.

## Reglas para los elementos de listas y mapas

Una regla en una lista o un mapa se aplica a la colección. Por ejemplo, `max=10` en un `[]string` permite como máximo 10 elementos. La regla `each` da comienzo a las reglas de los elementos. Las reglas que siguen a `each` se aplican a cada elemento de la lista, o a cada valor del mapa, al que se aplican las reglas anteriores:

```go
type NewArticle struct {
	// Como máximo 10 etiquetas, todas distintas, cada una de 1 a 20 letras minúsculas o guiones.
	Tags []string `json:"tags" validate:"max=10,unique,each,max=20,pattern=^[a-z-]+$"`
	// Como máximo 50 precios, cada uno mayor que cero.
	Prices map[string]int64 `json:"prices" validate:"max=50,each,gt=0"`
	// Nueve filas de nueve dígitos.
	Grid [][]int `json:"grid" validate:"len=9,each,len=9,each,min=1,max=9"`
}
```

- Una etiqueta puede usar `each` una vez por cada nivel de listas y mapas. Las reglas anteriores al primer `each` pueden faltar (`each,uuid`). Las posteriores al último no pueden faltar.
- `pattern` es la última regla de la etiqueta, así que pertenece al último nivel.
- **Cada elemento se comprueba, esté vacío o no.** Un elemento presente no es un valor ausente. `each,uuid` y `each,min=3` rechazan `""`, y `each,len=9` rechaza una lista interior vacía. Solo se omite un elemento `null`, en una lista de punteros, salvo que el nivel tenga `required`. Con `required`, un elemento vacío se informa una sola vez, como `required`.
- Un elemento que es un struct se comprueba con las etiquetas de sus propios campos, como siempre. Al struct en sí solo se le aplica `required`.
- Un problema se informa en su elemento: `tags[2]`, `prices[eur]`, `grid[0][3]`. Allí, la clave de un mapa se corta a 64 bytes.
- **Una lista o un mapa que supera su límite no se comprueba más.** Cuando tiene más elementos de los que permite el `max` o el `len` de su nivel, se informa ese problema, y las reglas que siguen a `each` no se comprueban para sus elementos. El límite que declaras también limita el trabajo, así que declara `max` en cada lista. Una etiqueta sin `each` se comporta como en las versiones anteriores: los structs de una lista se comprueban con sus propias etiquetas, sea cual sea el largo de la lista.
- `each` funciona en los tipos del cuerpo a cualquier profundidad, en el propio campo del cuerpo, en los parámetros que son listas y en los mensajes de un WebSocket. No se aplica a `[]byte`, que en JSON es una sola cadena en base64.
- No hay reglas para las claves de un mapa.

El recorrido de los elementos de un nivel de `each` se detiene cuando ya hay 100 problemas registrados. Los problemas se cuentan por su ruta, y allí una clave se corta a 64 bytes, así que los valores de un mapa cuyas claves empiezan con los mismos 64 bytes cuentan como un solo problema. El recorrido también se detiene cuando 100 elementos tuvieron un problema que no se registró porque su ruta ya tenía uno. Un elemento válido que no es un struct solo cuesta sus reglas: no se arma ningún texto para él. Para un elemento que es un struct, su ruta se arma antes de comprobar sus campos. Una lista de structs en una etiqueta sin `each` se comprueba hasta el final, como en las versiones anteriores.

**`unique` necesita un límite.** La comparación mantiene los elementos en memoria, así que una lista con `unique` debe declarar `max` o `len` en el mismo nivel. Una lista más larga que su límite se informa con esa regla y no se compara. Un arreglo no necesita límite. Dos cadenas son iguales cuando sus bytes son iguales, así que `"a"` y `"A"` son distintas.

Un tipo con nombre que escribe su propio JSON (`MarshalJSON` o `MarshalText`) y no se basa en una cadena solo admite `required` en una etiqueta que usa una regla de la v1.3.0, y lo mismo vale para `json.Number`. Los documentos describen un tipo así tal como se escribe, y cualquier otra regla se comprobaría sobre el valor de Go. El análisis lo informa (DOV107).

## Qué aceptan las reglas de formato

Las reglas `uuid`, `date`, `ip`, `ipv4`, `ipv6` y `hostname` aceptan exactamente lo siguiente. No puede haber nada antes ni después del valor, ni siquiera un espacio. El valor no se modifica: el handler recibe lo que envió el cliente.

- **`uuid`.** La forma de texto de la [RFC 9562](https://www.rfc-editor.org/rfc/rfc9562): 36 caracteres, en grupos de 8, 4, 4, 4 y 12 dígitos hexadecimales separados por un guion. Se aceptan mayúsculas y minúsculas. Se aceptan todas las versiones y variantes, y también el UUID nulo y el UUID máximo. No se aceptan las llaves, el prefijo `urn:uuid:` ni la forma sin guiones.
- **`date`.** La fecha completa de la [RFC 3339](https://www.rfc-editor.org/rfc/rfc3339): cuatro dígitos de año, dos de mes y dos de día (`2006-01-02`). El día debe existir en el calendario gregoriano, así que `2023-02-29` se rechaza. Se aceptan los años `0000` a `9999`. No se acepta una hora ni una zona.
- **`ipv4`.** Cuatro números decimales de 0 a 255 separados por un punto, sin ceros a la izquierda (`192.0.2.1`). Las formas más cortas (`127.1`) y los números en octal o hexadecimal se rechazan.
- **`ipv6`.** Una forma de texto de la [RFC 4291](https://www.rfc-editor.org/rfc/rfc4291): grupos de dígitos hexadecimales en mayúsculas o minúsculas, con o sin `::`. Los últimos 32 bits pueden escribirse como una dirección IPv4, lo que incluye las direcciones IPv4 mapeadas (`::ffff:192.0.2.1`). Una zona (`fe80::1%eth0`) y los corchetes se rechazan.
- **`ip`.** Lo que acepta `ipv4` o `ipv6`. Una longitud de prefijo (`192.0.2.0/24`) y un puerto se rechazan.
- **`hostname`.** Un nombre de host de la [RFC 1123](https://www.rfc-editor.org/rfc/rfc1123): como máximo 253 caracteres, en etiquetas de 1 a 63 letras ASCII, dígitos y guiones separadas por un punto. Una etiqueta no empieza ni termina con un guion. Se aceptan mayúsculas y minúsculas. Un punto final, un guion bajo y los caracteres fuera de ASCII se rechazan. Escribe un nombre internacionalizado en su forma ASCII (`xn--…`); la regla no comprueba que una etiqueta así se pueda decodificar. También se rechaza un nombre cuya última etiqueta es un número, en decimal (`127.0.0.1`, `2130706433`) o como `0x` con dígitos hexadecimales (`0x7f.1`). Los clientes HTTP y los resolvedores leen un nombre así como una dirección IPv4. Por eso, ningún valor cumple a la vez `hostname` e `ip`.

**Estas reglas solo comprueban la forma.** `ip`, `ipv4` e `ipv6` aceptan direcciones de loopback, privadas, de enlace local y no especificadas, también en la forma IPv4 mapeada (`::ffff:127.0.0.1`, `::ffff:169.254.169.254`). `hostname` acepta `localhost` y cualquier nombre que resuelva a una dirección así. Un valor que cumple la regla puede nombrar la interfaz de loopback, una red privada o la dirección de metadatos de una nube. El código que se conecta a un host o a una dirección que envió un cliente debe comprobar la dirección resuelta en el momento de conectarse, y no solo el texto.

## Semántica

- **Valores opcionales.** Las reglas distintas de `required` no se aplican cuando una cadena, lista o mapa está vacío. Por ejemplo, `validate:"email"` acepta un valor ausente y comprueba el valor cuando está presente. Agrega `required` para que el campo sea obligatorio. Los números siempre se comprueban, así que `min=1` sin `required` rechaza `0`.
- **Punteros.** Un puntero nil se acepta, salvo que el campo sea `required`. Cuando el puntero tiene valor, las reglas se aplican al valor al que apunta, aunque ese valor esté vacío. Por ejemplo, un `*string` que apunta a `""` no cumple `min=3`. Usa punteros para los números opcionales cuando `0` es un valor con significado.
- **Números obligatorios.** Con `required`, el valor `0` se rechaza y se informa una sola vez, como `required`. Las demás reglas se aplican a cualquier otro valor.
- **Parámetros.** Los valores de ruta, query, encabezado y cookie se convierten primero al tipo del campo. Los enteros deben estar en decimal y caber en el tipo. Los floats deben ser finitos. Los booleanos se leen como los lee `strconv.ParseBool` de Go (`true`, `false`, `1`, `0`…). Las fechas y horas usan RFC 3339, o la forma `2006-01-02` cuando la etiqueta tiene la opción `date`. Los espacios alrededor de un número, booleano o fecha se ignoran. Un tipo con `UnmarshalText` lee el valor tal como se envió, y un valor de más de 1024 bytes se rechaza. Si un valor no se puede convertir, se informa con la regla `type` (`must be an integer`), y las demás reglas del campo no se comprueban. Un valor de query, encabezado o cookie vacío cuenta como ausente, así que se aplica su `default`. Una cookie enviada más de una vez con valores distintos se informa con la regla `duplicate`. Un slice de query toma cada parámetro repetido (`?tag=a&tag=b`) y no separa los valores por comas, salvo que su etiqueta tenga la opción `comma`. Un slice de encabezado lee un encabezado de lista. Los problemas de un elemento se informan con un índice, como `tag[1]`. Un parámetro que es una lista admite `unique` y las reglas de sus elementos después de `each`. Cuando un elemento no se puede convertir, los elementos que le siguen tienen índices distintos de los que envió el cliente, así que `unique` y las reglas de los elementos no se comprueban en esa lista. Un elemento con `UnmarshalText` solo admite `each,required`. Una lista con `comma`, una lista de encabezado y un slice de tipos con `UnmarshalText` declaran `max` o `len`. Cuando una solicitud envía más elementos, la lista se informa con esa regla y no se convierte ningún elemento. [CONVENTIONS.md](CONVENTIONS.md#entrada) enumera las etiquetas de enlace, sus opciones y sus tipos.
- **Un problema por campo.** Cada campo informa solo su primer problema. Así se evita una serie de errores derivados para el mismo campo.
- **Longitudes y columnas de base de datos.** `min`, `max` y `len` cuentan caracteres (puntos de código). `maxLength` de JSON Schema, `varchar(n)` de PostgreSQL y las columnas `utf8mb4` de MySQL cuentan de la misma manera. En cambio, `NVARCHAR(n)` de SQL Server cuenta unidades de código UTF-16. Un carácter fuera del plano multilingüe básico, como un emoji, ocupa dos unidades. Por eso, `max=200` acepta 200 emojis, que ocupan 400 unidades. La inserción en una columna `NVARCHAR(200)` falla entonces con el error 2628, y el cliente recibe `500 internal_error`. Para una columna de SQL Server, usa `maxutf16=200`, que cuenta las mismas unidades que la columna. Un byte que no es UTF-8 válido cuenta como una unidad, el carácter de reemplazo en que se convierte en UTF-16. Un cuerpo JSON nunca tiene un byte así (ver [JSON estricto](#json-estricto)).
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

Un `field` tiene un largo acotado. La clave de un mapa se corta a 64 bytes y termina con `…`. Una ruta que llega a 1024 bytes no se extiende: termina con `…` y representa todo lo que está debajo de ella. Solo un valor anidado a mucha profundidad, en un tipo que se contiene a sí mismo, recibe una ruta así.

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

Las reglas también aparecen en `dovela.openapi.json` como palabras clave de JSON Schema. Algunos ejemplos son `minLength`, `maxItems`, `minProperties` para mapas, `enum`, `pattern`, `format: email` y `format: uri`. Las reglas de la v1.3.0 se escriben así:

| Regla | Palabra clave |
|---|---|
| `gt=n`, `lt=n` | `exclusiveMinimum: n`, `exclusiveMaximum: n` |
| `uuid`, `date`, `ipv4`, `ipv6`, `hostname` | `format` con el nombre de la regla |
| `ip` | Ninguna. JSON Schema tiene un formato para cada familia y ninguno para las dos. |
| `alpha`, `alnum` | `pattern: ^[A-Za-z]+$`, `pattern: ^[A-Za-z0-9]+$`. Una regla `pattern` en el mismo nivel lo reemplaza en el documento, y las dos reglas se comprueban. |
| `maxutf16=n` | `maxLength: n`, salvo que `max` o `len` hayan dado uno menor |
| `unique` | `uniqueItems: true` |
| `each` | Las reglas que le siguen se escriben un nivel más abajo: en `items` para una lista y en `additionalProperties` para un mapa. Allí, `required` quita `null` del tipo del elemento. |

JSON Schema no puede expresar todos los detalles del comportamiento descrito antes. En estos casos, el documento es un poco más permisivo o un poco más estricto que el servicio:

- **Valores opcionales.** Las reglas distintas de `required` no se aplican a una cadena, lista o mapa vacíos, pero el esquema igual declara `minLength` o `minItems`. Un cliente que sigue el esquema envía un valor válido o no envía el campo, y ambos casos se aceptan.
- **Obligatorio significa presente y distinto de cero.** En JSON Schema, `required` solo significa que la propiedad está presente. Dovela además rechaza `""`, `[]`, `{}`, `null`, `false` y, en los números, `0`. En un tipo que el servicio solo envía, `required` también puede venir de `schemas.responseRequired` de `dovela.json`, donde significa que la propiedad siempre se escribe ([Campos obligatorios y anulables de las respuestas](CONVENTIONS.md#campos-obligatorios-y-anulables-de-las-respuestas)).
- **`maxutf16`.** `maxLength` cuenta caracteres. Una cadena de n unidades de código UTF-16 tiene como máximo n caracteres, así que el esquema acepta todo valor que acepta el servicio. También acepta una cadena de n caracteres que ocupa más unidades, como n emojis, que el servicio rechaza.
- **`hostname`.** El formato no excluye un nombre cuya última etiqueta es un número, como `127.0.0.1`, que el servicio rechaza.
- **`ip`.** El esquema solo dice que el valor es una cadena.
- **Rutas comodín.** OpenAPI no tiene notación para `{$}` ni para `{name...}`. `GET /files/{$}` se documenta como `/files/`, y `GET /files/{path...}` se documenta como `/files/{path}`. Si dos rutas con el mismo método tuvieran la misma ruta documentada, el análisis falla (DOV103).

## Las reglas de negocio van en el dominio

Las etiquetas `validate` comprueban la forma de la entrada. Las reglas que dependen del estado, como "el ISBN es único" o "hay stock suficiente", van en el dominio o en el caso de uso. Ese código devuelve un error `fault` declarado. Dovela también documenta esos errores, siguiendo las llamadas desde el handler.
