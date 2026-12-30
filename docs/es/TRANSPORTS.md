# Transportes: gRPC y mensajería

[English](../TRANSPORTS.md) · **Español**

Además de HTTP, una aplicación puede servir sus operaciones por gRPC y puede iniciarlas con mensajes que llegan de un broker. No hace falta código generado, y no hay nada que mantener sincronizado. Cada transporte construye su contrato a partir de las operaciones que encontró el analizador. Luego las ejecuta por la misma cadena que una solicitud HTTP, que incluye:

- autenticación;
- límites de solicitudes (rate limits) y descarte de carga;
- validación;
- trazas, métricas y logs.

Por eso, una operación se comporta igual sin importar qué la inició. Todo lo que describe esta página es opcional y está desactivado por defecto. Una aplicación que no agrega nada de esto sirve HTTP exactamente igual que antes.

| Quieres | Usa | Módulo |
|---|---|---|
| Que clientes gRPC llamen a la API | `grpcdovela` | `contrib/grpcdovela` |
| Publicar lo que ocurrió, sin perder mensajes | `messaging.Outbox` y `messaging.Relay`, con un store y un broker | `dovela/messaging` (un módulo aparte), `contrib/sqldovela/outbox` o `contrib/gormdovela/outbox`, `contrib/redisdovela/streams`, `contrib/rabbitdovela` o `contrib/kafkadovela` |
| Ejecutar operaciones cuando llegan mensajes | `messaging.Consumer`, con un inbox | Los mismos módulos |
| Trabajos en segundo plano de esta aplicación, sin broker | [Una cola en su base de datos](JOBS.md) | `contrib/sqldovela/queue` o `contrib/gormdovela/queue` |
| Otro transporte (una cola propia, una CLI...) | `dovela.Transport` y `Server.Invoke` | El tuyo |

## El núcleo: operaciones, Invoke y Transport

`Server.Operations()` describe cada operación. Indica su ID, su método y su ruta, su seguridad y sus alcances (scopes: `Operation.Scopes`, y `Operation.AnyScopes` para los alcances de `//dovela:anyscope`, de los que basta uno), sus parámetros, los esquemas JSON de su cuerpo y de su salida, su estado de éxito y sus códigos de error. Es la misma información que contiene el documento OpenAPI, expresada como valores de Go.

`Server.Invoke(ctx, call)` ejecuta una operación sin pasar por la red. Por ejemplo:

```go
res, err := srv.Invoke(ctx, dovela.Call{
	Operation: "books.get",
	Path:      map[string]string{"id": "42"},
	Header:    http.Header{"X-Api-Key": {key}},
	Transport: "cli",
})
if err != nil { ... }              // operación desconocida o llamada inválida: no se ejecutó nada
if p := res.Problem(); p != nil {  // la operación respondió con un problema
	log.Print(p.Status, p.Code, p.Detail)
}
```

- La llamada recorre toda la cadena de handlers, pero solo ejecuta la operación que nombra. Las comprobaciones de salud, la comprobación de disponibilidad (readiness) y la documentación no se pueden invocar.
- Los encabezados de la solicitud pasan tal cual. La excepción son los encabezados que solo tienen sentido en una conexión de red, como `Host`, `Cookie`, `Origin` y `X-Forwarded-Proto`. De los tres encabezados que pueden nombrar al cliente (`X-Forwarded-For`, `X-Real-IP` y `Forwarded`), solo se mantiene el que elige `HTTP_CLIENT_IP_HEADER`, y los otros dos se descartan. De forma predeterminada, es `X-Forwarded-For`. Igual que por HTTP, solo cuenta cuando `RemoteAddr` es un proxy de confianza (`HTTP_TRUSTED_PROXIES`). Por eso, los parámetros de cookie (`cookie:"name"`) siempre están vacíos a través de `Invoke`, y `Operations` los deja fuera, así que una solicitud gRPC no tiene campo para ellos. Una operación que exige una cookie responde `400 invalid_input`. Una entrada `header:"Cookie"` es un parámetro de encabezado, pero su valor se descarta igualmente.
- El `User-Agent` de `Call.Header` es lo que [`dovela.UserAgent`](OBSERVABILITY.md#tus-propios-registros-de-auditoría) informa a la operación. Déjalo fuera salvo que el transporte conozca el del usuario final. `grpcdovela` pasa uno solo cuando la operación declara un parámetro de encabezado `User-Agent`, desde el campo del mensaje de la solicitud. `messaging` pasa uno solo cuando la ruta lo define, o cuando la operación declara un parámetro de encabezado `User-Agent` (consulta [Consumir](#consumir)).
- Un valor de ruta que el router reescribiría se rechaza con un error. Algunos ejemplos son `a//b`, `./a` y un valor con una barra final. Los valores vacíos, `.` y `..` se rechazan de la misma forma.
- Una operación que tiene cuerpo siempre recibe uno. Si se llama sin `Body`, responde `400 body_required`, igual que por HTTP.
- `Result.Header` contiene los encabezados de la respuesta sin `Content-Length`. El cuerpo completo está en `Result.Body`.
- Un cuerpo enviado con un encabezado `Content-Encoding` distinto de `identity` se rechaza con `415 unsupported_content_encoding`, igual que por HTTP. Envía el cuerpo sin comprimir. `HTTP_ALLOWED_HOSTS` no se aplica, porque una llamada no tiene host.
- Una operación que transmite eventos o que es un WebSocket (`Operation.Stream`, consulta [Tiempo real](REALTIME.md)) no se puede llamar con `Invoke`. La llamada devuelve `ErrStreamOperation`. `Server.InvokeStream` ejecuta una operación que transmite eventos (consulta [más abajo](#streams-de-eventos-con-invokestream)). Un WebSocket solo funciona por HTTP. `grpcdovela` lleva los streams de eventos cuando `GRPC_EVENTS` está definida (consulta [Streams de eventos](#streams-de-eventos)). Si no, los deja fuera de su contrato. Una ruta de mensajería hacia cualquiera de estas operaciones se rechaza al arrancar.
- Una operación que responde con un [archivo](CONVENTIONS.md#archivos) (`Operation.FileTypes` enumera sus tipos de contenido) solo se puede llamar con `Call.FileSink`, una función que recibe el archivo. Sin ella, la llamada devuelve `ErrFileOperation`, y no se ejecuta nada.
  - La función se llama como mucho una vez, cuando la operación responde un archivo con un estado 2xx. Recibe los encabezados de la respuesta y el archivo. `File.Data` solo es válido durante la llamada, y `Result.Body` es nil.
  - Mientras la función se ejecuta, el archivo cuenta en el presupuesto de memoria para cuerpos (`HTTP_BODY_MEMORY`), igual que mientras se escribe una respuesta HTTP. Termina cuando el archivo esté enviado, y limita ese tiempo. Si no hay lugar en el presupuesto, la operación responde `503 overloaded` y la función no se llama.
  - El error de la función no cambia el resultado. Si la función entra en pánico, el resultado es un `500`.
  - Una llamada con una `Idempotency-Key` que la operación respeta no depende de cuánto tarda la función. Cuando el archivo es uno que el almacén de idempotencia guarda (hasta `HTTP_IDEMPOTENCY_MAX_BYTES`), la respuesta se guarda primero. Después, la función recibe una copia del archivo cuando la solicitud ya terminó. La copia cuenta en el mismo presupuesto. Un reintento con la misma clave recibe la respuesta guardada, y la operación no se ejecuta otra vez. Si no hay lugar para la copia, el resultado es `503 overloaded`, y el reintento recibe el archivo.
  - Un archivo más grande que `HTTP_MAX_FILE_BYTES` se responde con el mismo `500` que por HTTP. Los encabezados `Range` e `If-Range` de la llamada se descartan, así que la función siempre recibe el archivo completo.
- Una operación que recibe una [subida de archivo](CONVENTIONS.md#subidas-de-archivos) como cuerpo (`Operation.UploadTypes` enumera sus tipos de contenido) solo se puede llamar con `Call.Upload`, que contiene el tipo de contenido, el nombre y el contenido del archivo. Sin él, la llamada devuelve `ErrUploadOperation`, y no se ejecuta nada. `Operation.Body` es nil en estas operaciones, porque el cuerpo no es JSON, y `Call.Body` se ignora.
  - El archivo se comprueba y se lee igual que por HTTP. Primero se comprueba su tipo de contenido (`415 unsupported_upload_type`). Después se lee su contenido, dentro de `HTTP_MAX_BODY_BYTES` y del presupuesto de memoria para cuerpos. Un archivo vacío responde `400 body_required`.
  - El tipo de contenido y el nombre salen solo de `Call.Upload`. Un `Content-Type` o un `Content-Disposition` en `Call.Header` se ignora. Un tipo de contenido de más de 255 bytes no se acepta, y de un nombre solo se usan los últimos 1024 bytes.
  - Un transporte que recibe el archivo en partes define `Call.UploadBody`, un lector que ocupa el lugar de `Upload.Data`. Se lee solo después de autenticar a quien llama y de aceptar el tipo de contenido, así que el transporte no retiene nada de una llamada rechazada. Su `Read` debe terminar cuando termina el contexto de la llamada. Un error que envuelve `os.ErrDeadlineExceeded` se responde con `400 body_timeout`.
- `grpcdovela` lleva archivos y subidas cuando `GRPC_FILES` está definida (consulta [Archivos y subidas](#archivos-y-subidas)). Si no, deja estas operaciones fuera de su contrato. Una ruta de mensajería hacia una de ellas se rechaza al arrancar. Actualiza `grpcdovela` y `messaging` junto con el módulo raíz. Un `grpcdovela` anterior lista una operación así, y cada llamada a ella falla con `InvalidArgument`. Un `messaging` anterior acepta la ruta, y sus mensajes van a los mensajes muertos.
- Cuando el log de auditoría está activado (`AUDIT_LOG`), las llamadas se registran como las solicitudes HTTP, junto con su `transport`.
- Cuando `RemoteAddr` está vacío, como ocurre con quien llama desde el mismo proceso, el límite por IP no se aplica. El límite por llamante sí se aplica. Lo mismo vale para los límites que `//dovela:ratelimit` agrega a un endpoint.
- Los [límites de un endpoint](RESILIENCE.md#límites-de-un-endpoint) se aplican en parte. El tiempo de `//dovela:timeout` limita el handler. Sus `read=` y `write=` no hacen nada, porque una llamada no tiene conexión. `//dovela:maxbody` limita `Body`. `HTTP_MAX_IN_FLIGHT_PER_CLIENT` cuenta una llamada para su llamante, o para `RemoteAddr` cuando no tiene llamante.
- `Transport` nombra el transporte que llevó la llamada. Aparece en el log de acceso (`transport`), en `RequestEvent.Transport` para los observadores, y como el atributo `dovela.transport` de los spans y las métricas de `oteldovela`. Las solicitudes HTTP lo dejan vacío.

La siguiente función llama a una operación que recibe un archivo y responde con otro:

```go
func convert(ctx context.Context, server *dovela.Server, csv []byte) ([]byte, error) {
	var pdf []byte
	res, err := server.Invoke(ctx, dovela.Call{
		Operation: "reports.convert",
		Upload:    &dovela.Upload{ContentType: "text/csv", Name: "report.csv", Data: csv},
		FileSink: func(_ http.Header, f dovela.File) error {
			pdf = bytes.Clone(f.Data) // f.Data solo es válido durante la llamada
			return nil
		},
		Transport: "cli",
	})
	if err != nil {
		return nil, err // la llamada no se puede hacer: no se ejecutó nada
	}
	if p := res.Problem(); p != nil {
		return nil, fmt.Errorf("%d %s: %s", p.Status, p.Code, p.Detail)
	}
	return pdf, nil
}
```

### Streams de eventos con InvokeStream

`Server.InvokeStream(ctx, call, sink)` ejecuta una operación que transmite eventos y vuelve cuando el stream terminó. Los eventos van a las funciones de un `dovela.EventSink`:

```go
func follow(ctx context.Context, server *dovela.Server, last string) (string, error) {
	res, err := server.InvokeStream(ctx, dovela.Call{
		Operation: "books.watchStock",
		Header:    http.Header{"Last-Event-Id": {last}},
		Transport: "cli",
	}, dovela.EventSink{
		Event: func(ctx context.Context, e live.Event[json.RawMessage]) error {
			if e.ID != "" {
				last = e.ID // desde dónde continuar
			}
			if e.Kind != live.Data {
				return nil // una posición, un latido o un reinicio
			}
			_, err := fmt.Printf("%s\n", e.Data)
			return err
		},
	})
	if err != nil {
		return last, err // la llamada no se puede hacer: no se ejecutó nada
	}
	if p := res.Problem(); p != nil {
		return last, fmt.Errorf("%d %s: %s", p.Status, p.Code, p.Detail)
	}
	return last, nil // res.StreamEnd indica por qué terminó
}
```

- `Start` es opcional. Se llama una vez, con los encabezados de la respuesta, antes del primer evento. Una llamada rechazada, por ejemplo por sus credenciales o su entrada, nunca llega al sink. Su `Result` es el mismo problema que da `Invoke`.
- `Event` se llama con cada evento, en orden y de a uno. `e.Kind` es `live.Data` para un evento, `live.Position` para una posición desde la que se puede continuar, y `live.Reset` cuando se perdieron eventos. Un `live.Position` sin ID es un latido. Ignora los tipos que no conoces. `e.Data` es el JSON del evento y solo es válido durante la llamada.
- `Event` debe volver cuando termina su contexto. Eso ocurre cuando el cliente tarda demasiado en leer, o cuando se cancela la llamada. Los eventos que esperaban cuando se canceló la llamada igual llegan, con un contexto que ya terminó. Cuando termina el acceso del llamador (`credentials`, `ended`), no llega ningún evento más, y el contexto de un `Event` en curso termina después de un segundo.
- Un error de `Start` o de `Event` termina el stream como `client`. Si es o envuelve un `fault.Error`, el stream termina como `error`, y ese error es el problema del `Result`. Un panic también termina el stream como `error`, y el resultado es un `500`.
- Los encabezados, la ruta y la consulta de la llamada están limitados en conjunto a 32 KiB, igual que por HTTP. Una llamada más grande recibe `431 headers_too_large`. Un valor de encabezado con caracteres de control recibe `400 invalid_input`.
- `Result.StreamEnd` es el motivo por el que terminó el stream, con los [mismos valores que por HTTP](REALTIME.md#cómo-termina-un-stream). Solo `done` significa que se entregaron todos los eventos. Cuando una falla terminó el stream (`error`, `credentials`), el `Result` es ese problema.
- El stream sigue las mismas reglas que por HTTP, incluidos sus límites, sus latidos y la comprobación de las credenciales cada `HTTP_STREAM_RECHECK`. [`Server.EndStreams`](REALTIME.md#terminar-los-streams-de-un-llamador) también lo termina, con el motivo `ended`. Cuenta para `HTTP_MAX_STREAMS` y `HTTP_MAX_STREAMS_PER_CLIENT`. Con `HTTP_MAX_STREAMS=0`, como máximo puede haber 1000 streams de `InvokeStream` abiertos a la vez en cada réplica.
- Cuando el servidor se detiene, estos streams terminan primero, con `shutdown`. Después de que termina un `ListenAndServe` o un `Serve` de un `Server`, su `InvokeStream` ya no inicia streams, aunque lo sirvas otra vez: terminan enseguida con `shutdown`. Crea un `Server` nuevo en su lugar.

### Registrar un transporte

Un `dovela.Transport` es cualquier tipo con los métodos `Name`, `Serve(ctx, srv)` y `Shutdown(ctx)`. Regístralo con `dovela.WithTransport(t)`, o con `svc.Use(dovela.WithTransport(t))` en la función de arranque. Después, `ListenAndServe` hace lo siguiente:

- Arranca cada transporte junto a HTTP.
- Si un transporte falla, los detiene a todos.
- Al apagarse, detiene HTTP y los transportes al mismo tiempo, dentro del plazo de apagado.

`Server.Ready(ctx)` ejecuta las comprobaciones de disponibilidad. Está pensado para los transportes que tienen su propio protocolo de salud.

## gRPC: grpcdovela

```sh
go get github.com/LautaroTiamat/dovela/contrib/grpcdovela
```

```go
type Config struct {
	dovela.Settings
	GRPC grpcdovela.Settings
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	if _, err := grpcdovela.Setup(svc, c.GRPC); err != nil { // no hace nada mientras GRPC_PORT no esté definido
		return nil, err
	}
	...
```

| Variable | Valor por defecto | |
|---|---|---|
| `GRPC_PORT` | `0` | Puerto del servidor gRPC, de `0` a `65535`. `0` desactiva el servidor. |
| `GRPC_TLS_CERT_FILE`, `GRPC_TLS_KEY_FILE` | | Certificado y clave en PEM. Deben definirse juntos. Son obligatorios en producción, salvo que uses `GRPC_PLAINTEXT` o `grpcdovela.WithTLSConfig`. |
| `GRPC_CLIENT_CA_FILE` | | Autoridades de certificación de los certificados de cliente. Cuando está definida, los clientes deben presentar un certificado (TLS mutuo). Requiere las dos variables anteriores. |
| `GRPC_CLIENT_CA_RELOAD` | `0` | Cada cuánto, como mucho, se comprueba si cambió el archivo de `GRPC_CLIENT_CA_FILE` cuando se conecta un cliente. `0` lee el archivo una sola vez, al arrancar. Cualquier otro valor debe ser de al menos `1s`. Con la recarga activada, el archivo debe ser uno que una recarga acepte, también al arrancar, y el servidor cierra cada conexión después de aproximadamente una hora (consulta [más abajo](#el-contrato)). |
| `GRPC_PLAINTEXT` | `false` | Sirve sin TLS en producción. Úsala detrás de un proxy o una malla de servicios que termine TLS. |
| `GRPC_REFLECTION` | activado en desarrollo | Reflexión del servidor, que usan `grpcurl`, Postman y otras herramientas. Está activada por defecto solo con `APP_ENV=development`, porque muestra cada operación a cualquiera que pueda conectarse. |
| `GRPC_PACKAGE` | `<app>.v<major>` | Paquete protobuf, escrito como palabras en minúsculas separadas por puntos, por ejemplo `bookstore.v1`. El valor por defecto usa el nombre y la versión mayor de la aplicación (`dovela.json`). Si no hay versión, o la versión es `0.x`, el valor por defecto usa `v1`. |
| `GRPC_SERVICE` | `<App>Service` | Nombre del servicio en UpperCamelCase, por ejemplo `BookstoreService`. |
| `GRPC_MAX_MESSAGE_BYTES` | `1048576` | Tamaño máximo de un mensaje de solicitud. Es el equivalente en gRPC de `HTTP_MAX_BODY_BYTES`. `//dovela:maxbody` no lo aumenta. El límite del endpoint se aplica después a la forma JSON del mensaje. |
| `GRPC_MAX_MESSAGE_ELEMENTS` | `100000` | Cantidad máxima de campos, elementos de listas y entradas de mapas en una solicitud, incluidos los anidados. Las solicitudes más grandes reciben `RESOURCE_EXHAUSTED` antes de decodificarse. |
| `GRPC_DECODE_MEMORY_BYTES` | `268435456` | Memoria disponible para decodificar solicitudes antes de la autenticación. El servidor decodifica a la vez tantas solicitudes como quepan en esta memoria, y cuenta `GRPC_MAX_MESSAGE_ELEMENTS` para cada una (unos 256 bytes por elemento). Con los valores por defecto, esta memoria alcanza para 10 solicitudes. La cantidad es como mínimo 1. Nunca supera la cantidad de CPU, o 4 en equipos con menos CPU. Las demás solicitudes esperan. |
| `GRPC_MAX_CONCURRENT_STREAMS` | `100` | Cantidad máxima de llamadas en curso en una conexión. |
| `GRPC_READ_TIMEOUT` | `15s` | Tiempo que tiene una llamada para enviar su mensaje completo. El mensaje se lee antes de la autenticación. Cuando se agota el tiempo, la llamada termina con `CANCELLED`. Con `GRPC_FILES`, también es el tiempo que tiene para llegar el resto de una subida. |
| `GRPC_FILES` | `false` | Publica las operaciones que reciben una subida de archivo o que responden con un archivo, como métodos de streaming. Los interceptores unarios no se ejecutan para estos métodos. Consulta [Archivos y subidas](#archivos-y-subidas). |
| `GRPC_WRITE_TIMEOUT` | `35s` | Tiempo que tiene un cliente para recibir el archivo con el que responde una llamada, de `1ms` a `5m`. Cuando se agota el tiempo, la llamada termina con `CANCELLED`. Solo se usa con `GRPC_FILES`. |
| `GRPC_EVENTS` | `false` | Publica las operaciones que transmiten eventos, como métodos de streaming del servidor. Los interceptores unarios no se ejecutan para estos métodos. Consulta [Streams de eventos](#streams-de-eventos). |

Al arrancar, el servicio comprueba esta configuración y se detiene si no puede funcionar. Por ejemplo, falla en producción sin TLS. El mensaje de error usa el idioma definido en `APP_LANGUAGE`.

El servidor también limita lo que puede usar cualquier conexión, sin importar quién la abra. Los metadatos de la solicitud pueden ocupar como máximo 64 KiB. Una conexión tiene 10 segundos para completar su handshake. Una conexión que queda inactiva durante 5 minutos se cierra. Una conexión cuyos pings de keepalive llegan con más frecuencia que una vez cada 10 segundos también se cierra.

`GRPC_FILES` y `GRPC_EVENTS` mantienen llamadas abiertas mientras sus clientes todavía pueden enviar. Por eso, cualquiera de las dos también hace que el servidor sea más estricto con lo que recibe, en todos los métodos:

- La ventana de control de flujo de cada llamada queda fija en 64 KiB. Sin esta opción, gRPC deja que la ventana crezca con la velocidad de la conexión, hasta 16 MiB. Así, un cliente no puede hacer que el servidor retenga más de 64 KiB que la operación no leyó.
- `GRPC_READ_TIMEOUT` también cubre el tiempo que un mensaje espera para decodificarse. Un mensaje que espera más se descarta junto con su llamada.
- La cantidad de solicitudes que se decodifican a la vez también cuenta tres veces `GRPC_MAX_MESSAGE_BYTES` para cada solicitud. Con el valor por defecto de `GRPC_MAX_MESSAGE_ELEMENTS`, esto solo puede cambiar la cantidad cuando `GRPC_MAX_MESSAGE_BYTES` supera unos 8 MiB.

Las opciones que se pasan con `grpcdovela.WithServerOptions` se aplican después y siguen teniendo prioridad, igual que antes.

### El contrato

Cada operación se convierte en un método unario, con el nombre de su ID. Por ejemplo, `books.get` se convierte en `BooksGet`. Los WebSockets quedan fuera. Las operaciones que responden con archivos o que reciben subidas de archivos también quedan fuera, salvo que `GRPC_FILES` esté definida, igual que las operaciones que transmiten eventos, salvo que `GRPC_EVENTS` esté definida. En esos casos se convierten en métodos de streaming (consulta [Archivos y subidas](#archivos-y-subidas) y [Streams de eventos](#streams-de-eventos)). Una operación obsoleta se convierte en un método con `option deprecated = true`, también cuando es `//dovela:deprecation` la que la marca. El tipo de un campo sigue el esquema de la operación, así que un tipo con [`//dovela:schema`](CONVENTIONS.md#tipos-que-se-codifican-a-sí-mismos) tiene el tipo declarado en el contrato.

- **Mensaje de solicitud.** `<Method>Request` contiene los parámetros de ruta, de consulta y de encabezado como campos. El cuerpo JSON va en un campo llamado `body`. Un parámetro cuyo esquema es un objeto o un mapa se convierte en un campo `string`. Un parámetro con la opción `date` es un campo `string` (`2024-02-29`). También lo es un parámetro de un tipo con `UnmarshalText`, salvo uno que incrusta `time.Time`, que es un `Timestamp` como el propio `time.Time`. Un parámetro de lista es un campo repetido, sin importar si HTTP lo lleva como valores repetidos, como una lista con `comma` o como un encabezado de lista. Un elemento de una lista con `comma` tampoco puede contener una coma aquí. Dos parámetros cuyos nombres dan el mismo campo, como `filter[name]` y `filter_name`, hacen que el contrato no se pueda construir.
- **Mensaje de respuesta.** El mensaje de respuesta es el tipo con nombre de la salida. Para un objeto sin nombre, es `<Method>Response`. Una salida que es un array se envuelve en un mensaje con un campo `items`. Cualquier otra salida se envuelve en un mensaje con un campo `value`. Una operación sin salida devuelve `google.protobuf.Empty`. Cuando una operación responde `null` y su salida lo permite, la operación devuelve el mensaje sin campos.
- **Nombres de campos.** Los nombres de los campos son los nombres JSON en snake_case. Por ejemplo, `createdAt` se convierte en `created_at`, y el encabezado `X-Tenant` se convierte en `x_tenant`. Cada campo conserva su nombre JSON como su `json_name`.
- **Tipos.** Los esquemas JSON se corresponden con tipos protobuf de esta forma:
  - Los enteros se convierten en `int64`. Se convierten en `int32` cuando su formato lo indica, y en `uint64` para un `uint` o `uint64` de Go.
  - Los números se convierten en `double`, o en `float` cuando su formato lo indica. Los booleanos se convierten en `bool`.
  - Las cadenas `byte` (base64) se convierten en `bytes`. Las cadenas `date-time` se convierten en `google.protobuf.Timestamp`, que admite fechas de 0001-01-01 a 9999-12-31. Una operación que responde con una fecha fuera de ese rango falla.
  - Los objetos de forma libre se convierten en `google.protobuf.Struct`. Los valores de cualquier tipo JSON se convierten en `google.protobuf.Value`, igual que las listas y los mapas cuyos elementos son listas o mapas.
  - Los mapas se convierten en `map<string, T>`. Un tipo que declara [`//dovela:schema object`](CONVENTIONS.md#tipos-que-se-codifican-a-sí-mismos) es un mapa de valores de cualquier tipo, `map<string, google.protobuf.Value>`. Protobuf no distingue un mapa sin entradas de un mapa ausente, así que un objeto sin miembros llega como un campo omitido.
  - Los escalares son `optional`. Por eso, un campo que el cliente omite está ausente, como lo estaría en JSON. Los campos obligatorios se validan de la misma forma que por HTTP.
- **Números de campo.** Los números de campo se obtienen de un hash del nombre del campo. Agregar, quitar o reordenar campos nunca cambia los números de los demás campos. Por eso, el contrato sigue siendo compatible a medida que la aplicación crece, igual que la API HTTP. Es poco común que dos nombres de campo de un mismo mensaje reciban el mismo número. Ocurre en alrededor de un mensaje de cada 600 con 30 campos. Cuando ocurre, el servidor no arranca, y el error nombra los dos campos. Para corregirlo, cambia el nombre del campo nuevo. Un campo nuevo nunca puede tomar el número de un campo que los clientes ya usan. El servidor tampoco arranca cuando dos IDs de operación producen el mismo nombre de método, o cuando dos campos de un mismo mensaje producen el mismo nombre de campo.
- **Nombres de mensajes.** Los objetos anidados que no tienen nombre propio se convierten en mensajes con el nombre de su posición, por ejemplo `CreateBookRequestBody`. Cuando dos esquemas distintos recibirían el mismo nombre, el segundo recibe un número, por ejemplo `Book2`. Los nombres no viajan por la red, así que los clientes existentes siguen funcionando. Sin embargo, el código generado a partir de un archivo `.proto` nuevo puede dar a ese mensaje otro nombre. Para evitarlo, da a los esquemas nombres distintos.

Los archivos de certificado se vuelven a leer cuando cambian. El servidor los comprueba como mucho cada 10 segundos. Por eso, un certificado renovado, por ejemplo uno escrito por cert-manager o por un secreto montado, se sirve sin reiniciar. Si los archivos nuevos no se pueden cargar, el servidor mantiene el certificado anterior. Para servir TLS con tu propio `tls.Config`, usa `grpcdovela.WithTLSConfig(cfg)`.

El archivo de CA de `GRPC_CLIENT_CA_FILE` se lee una sola vez, al arrancar, salvo que `GRPC_CLIENT_CA_RELOAD` esté definida. Está desactivada por defecto porque ese archivo decide quién puede conectarse. Con `GRPC_CLIENT_CA_RELOAD=1m`, por ejemplo:

- El servidor comprueba el archivo cuando se conecta un cliente, como mucho una vez por minuto. Un archivo que cambió se aplica a las conexiones que se abren después de la comprobación.
- Un archivo que cambió se usa solo cuando se puede leer completo. Debe ser un archivo normal de 1 MiB como máximo. Debe contener al menos un certificado, todos los certificados deben poder leerse, y ningún bloque PEM puede estar cortado. Si no, el servidor mantiene las autoridades que tiene y registra un error en el log. El error se repite cada 10 minutos mientras el archivo en disco no sea el que está en uso.
- Las mismas reglas se aplican al archivo con el que arranca el servidor. Un archivo que una recarga rechazaría detiene el arranque, y el error dice por qué. Sin esto, el servidor arrancaría y después rechazaría todas las versiones posteriores del archivo que tuvieran el mismo defecto, así que una autoridad que quitas seguiría siendo de confianza. Dos causas frecuentes son un certificado antiguo que Go no puede leer, y un comentario que contiene el texto `-----BEGIN`. Sin `GRPC_CLIENT_CA_RELOAD`, el arranque lee el archivo como antes y omite lo que no puede leer.
- Un FIFO, un dispositivo o un directorio en esa ruta nunca se abre ni se lee. Si la lectura del archivo no termina, por ejemplo en un montaje de red que no responde, las conexiones que llegan la esperan 2 segundos como máximo. Después se aceptan con las autoridades en uso, y el servidor registra un error en el log.
- Reemplaza el archivo con un renombrado, como hace Kubernetes con los secretos, y móntalo en modo de solo lectura.
- Una conexión que ya está abierta no se vuelve a verificar. Por eso, el servidor cierra cada conexión después de una hora, a la que gRPC suma hasta un 10 % al azar, y da 30 segundos a sus llamadas para terminar. Los clientes se vuelven a conectar solos. Así, una autoridad que quitas deja de poder usarse después de, como mucho, el intervalo de recarga más 66 minutos y 30 segundos.
- Ese límite es el `MaxConnectionAge` de los parámetros de keepalive de gRPC. **Si tu aplicación pasa sus propios `grpc.KeepaliveParams` con `grpcdovela.WithServerOptions`, ese valor reemplaza por completo los parámetros del transporte.** En ese caso, las conexiones se cierran solo si tu valor define `MaxConnectionAge` y `MaxConnectionAgeGrace`. Define ahí también `MaxConnectionIdle`, que el transporte fija en 5 minutos. El transporte no puede ver esa opción, así que no registra nada en el log. Para cortar todas las conexiones a la vez, reinicia el servicio.
- Las sesiones TLS no se reanudan, así que cada conexión nueva se verifica con el archivo actual.

Esta opción no tiene efecto con `grpcdovela.WithTLSConfig`, ni sin `GRPC_CLIENT_CA_FILE`. El servicio registra una advertencia en los dos casos.

`grpcdovela.New` es el constructor de bajo nivel. No conoce el servicio, así que no aplica la configuración que `Setup` obtiene del servicio. No exige TLS en producción. Trata un `GRPC_REFLECTION` sin definir como desactivado. Escribe sus errores en inglés. Usa `Setup` siempre que sea posible.

Los clientes pueden obtener el contrato de dos formas:

- **Reflexión.** La reflexión está activada en desarrollo, por ejemplo `grpcurl -plaintext localhost:9090 list`. Sirve el contrato, los tipos conocidos (well-known types) y los servicios propios de gRPC. Nunca sirve otros archivos `.proto` enlazados en el binario. Esto vale para las búsquedas por nombre, por símbolo y mediante las consultas de extensiones. Las consultas de extensiones solo listan las extensiones que declaran los archivos públicos.
- **Un archivo `.proto`.** `grpcdovela.Proto(srv, settings)` devuelve un archivo `.proto` para `protoc` o `buf`. La reflexión sirve el mismo archivo como `bookstore/v1/service.proto`, que es el nombre del paquete con barras. Escribe el archivo desde un test o un comando pequeño, y genera los clientes a partir de él.

El servicio de salud estándar (`grpc.health.v1.Health`) responde con el resultado de las comprobaciones de disponibilidad. Responde para el servicio `""` y para el nombre completo del servicio, por ejemplo `bookstore.v1.BookstoreService`. Un `Check` para otro nombre recibe `NOT_FOUND`, y un `Watch` para otro nombre recibe el estado `SERVICE_UNKNOWN`. El servicio de salud no necesita credenciales. Por eso, todas sus llamadas comparten un mismo resultado, que se actualiza como mucho una vez por segundo. Como máximo puede haber 100 streams `Watch` abiertos a la vez. Quienes observan se enteran de los cambios en unos 6 segundos, porque el estado se comprueba cada 5 segundos a partir de un resultado que tiene como mucho un segundo. Quienes observan reciben `NOT_SERVING` cuando el servidor se apaga.

#### Archivos y subidas

Con `GRPC_FILES=true`, una operación que recibe una [subida de archivo](CONVENTIONS.md#subidas-de-archivos) o que responde con un [archivo](CONVENTIONS.md#archivos) se convierte en un método de streaming. El archivo viaja en partes, así que su tamaño no depende de `GRPC_MAX_MESSAGE_BYTES`. Publicar estas operaciones nunca cambia el método ni los mensajes de otra operación.

```proto
// Una operación que recibe una subida: el cliente envía uno o más mensajes.
rpc ReportsImport(stream ReportsImportRequest) returns (Report);
// Una operación que responde con un archivo: el servidor envía uno o más mensajes.
rpc ReportsExport(ReportsExportRequest) returns (stream ReportsExportResponse);
// Las dos cosas a la vez.
rpc ReportsConvert(stream ReportsConvertRequest) returns (stream ReportsConvertResponse);

message ReportsImportRequest {
  // ... los parámetros, como en cualquier operación ...
  ReportsImportRequestBody body = 176224;
}

message ReportsImportRequestBody {
  optional bytes data = 202946;          // el contenido, o una parte
  optional string content_type = 129257; // uno de los tipos de contenido de la operación
  optional string name = 123189;         // el nombre del archivo, opcional
}

message ReportsExportResponse {
  optional bytes data = 202946;          // una parte del contenido
  optional string content_type = 129257; // en el primer mensaje
  optional string name = 123189;         // en el primer mensaje, cuando el archivo tiene nombre
  optional string content_encoding = 106144; // en el primer mensaje, cuando el contenido está codificado
}
```

- **Enviar una subida.** Envía los parámetros, `body.content_type` y `body.name` en el primer mensaje. Envía el contenido en `body.data` del primer mensaje, o en los mensajes siguientes, en orden. De los mensajes posteriores al primero solo se lee `body.data`. Las partes de 16 a 64 KiB funcionan bien, y cada mensaje debe caber en `GRPC_MAX_MESSAGE_BYTES`. Cierra el envío cuando el archivo esté completo. Una operación que recibe una subida y responde con JSON devuelve su mensaje de respuesta habitual.
- **Recibir un archivo.** El primer mensaje contiene `content_type` y, cuando el archivo tiene nombre, `name`. Cada mensaje contiene una parte del contenido. Une las partes en orden. Hoy una parte tiene como máximo 32 KiB, pero no dependas de ese tamaño. Un archivo vacío es un mensaje sin `data`. El archivo está completo solo cuando la llamada termina con `OK`. Descarta lo que recibiste cuando la llamada termina con otro estado. Una respuesta sin archivo, como `204`, termina con `OK` y sin mensajes. Los encabezados de la respuesta llegan como metadatos de encabezado antes de la primera parte.
- **Contenido codificado.** Un handler puede responder contenido que ya está comprimido y definir `Content-Encoding` (consulta [Archivos](CONVENTIONS.md#archivos)). En ese caso, el primer mensaje contiene ese valor en `content_encoding`, por ejemplo `gzip`. El contenido unido está codificado con él, así que decodifícalo antes de usarlo. El campo no está cuando el contenido no está codificado. Esto es independiente de la compresión de mensajes de gRPC, que no requiere nada de tu parte. El mensaje de una subida no tiene este campo: una subida codificada se rechaza, igual que por HTTP.
- **Límites.** Los límites son los de HTTP, y no hay una opción de tamaño para gRPC. Una subida está limitada por `HTTP_MAX_BODY_BYTES` (`RESOURCE_EXHAUSTED`, con el motivo `body_too_large`), y un archivo por `HTTP_MAX_FILE_BYTES`. Los dos cuentan en el presupuesto de memoria para cuerpos (`HTTP_BODY_MEMORY`), que comparten con los cuerpos y los archivos de HTTP. Si no hay lugar en él, la llamada termina con `UNAVAILABLE` (`overloaded`). Fuera del presupuesto, gRPC retiene una parte de una subida que está llegando y, por un momento, una segunda copia de esa parte, las dos después de la autenticación. También retiene como máximo 96 KiB de un archivo que está saliendo. `GRPC_MAX_MESSAGE_BYTES` limita cada parte, no el archivo, así que no hace falta aumentarla.
- **Velocidad de una subida.** La ventana de una llamada está fija en 64 KiB, así que un cliente envía como máximo 64 KiB de una subida por cada ida y vuelta al servidor, sin importar su ancho de banda. El resto de una subida tiene un solo `GRPC_READ_TIMEOUT` en total. Por eso, la subida más grande es aproximadamente `GRPC_READ_TIMEOUT` dividido por el tiempo de ida y vuelta, por 64 KiB. Con el valor por defecto de 15 segundos, son unos 19 MiB con 50 ms (300 idas y vueltas) y unos 6 MiB con 150 ms (100 idas y vueltas). Una subida más grande termina con `CANCELLED` y `400 body_timeout`, incluso cuando `HTTP_MAX_BODY_BYTES` la permite y HTTP la acepta. Para subidas más grandes desde clientes lejanos, aumenta `GRPC_READ_TIMEOUT`. También es el tiempo que tiene cada llamada para enviar su primer mensaje antes de la autenticación, así que auméntalo solo lo necesario. La misma ventana se aplica a la solicitud de todos los demás métodos cuando `GRPC_FILES` está activada. Esto importa solo para mensajes de más de 64 KiB.
- **Claves de idempotencia.** Una `idempotency-key` funciona igual que por HTTP (consulta [Idempotencia](IDEMPOTENCY.md)). Para un archivo que el almacén guarda, hasta `HTTP_IDEMPOTENCY_MAX_BYTES`, la respuesta se guarda antes de enviar el archivo. Así, un cliente que lee despacio, o al que `GRPC_WRITE_TIMEOUT` corta, recibe el archivo guardado cuando reintenta con la misma clave, y la operación no se ejecuta otra vez. Ese archivo se envía desde una copia que cuenta en el presupuesto de memoria. Si no hay lugar para la copia, la llamada termina con `UNAVAILABLE` (`overloaded`), y el reintento recibe el archivo. Un archivo más grande no se guarda, ni por gRPC ni por HTTP, y un reintento ejecuta la operación otra vez.
- **Un límite de memoria.** Define `MEMORY_LIMIT` o `HTTP_BODY_MEMORY`. Sin un límite de memoria conocido no hay presupuesto, ni por gRPC ni por HTTP, y el transporte registra una advertencia al arrancar.
- **Antes de la autenticación.** El servidor lee solo el primer mensaje antes de autenticar a quien llama, dentro de los límites de cualquier llamada. Pide el resto de la subida después de los límites de solicitudes, de la autenticación y de la comprobación del tipo de contenido. Una llamada rechazada nunca hace que el servidor reciba un segundo mensaje.
- **Plazos.** El resto de una subida debe llegar dentro de `GRPC_READ_TIMEOUT`, contado desde el momento en que el servidor lo pide. Si no, la operación registra `400 body_timeout`. Un cliente tiene `GRPC_WRITE_TIMEOUT` para recibir un archivo. En los dos casos, la llamada termina con `CANCELLED`. Hasta entonces, un cliente que se detiene conserva el lugar de su archivo en el presupuesto y su lugar entre las solicitudes en curso: 15 y 35 segundos por defecto. Una conexión puede tener `GRPC_MAX_CONCURRENT_STREAMS` llamadas así, igual que por HTTP/2. Protege estas operaciones como proteges los endpoints de archivos por HTTP, con autenticación, límites de solicitudes y `HTTP_MAX_IN_FLIGHT`.
- **Metadatos.** El tipo de contenido y el nombre de una subida salen solo del primer mensaje. Los metadatos, como `content-disposition`, nunca los definen. El tipo de contenido y el nombre de un archivo viajan en los mensajes, no como metadatos. `File.Inline` no se envía.
- **Interceptores.** Para gRPC, estos métodos son streams, así que **los interceptores unarios no se ejecutan para ellos**. Si un interceptor unario de tu aplicación impone algo, como una autorización propia o un registro de auditoría, agrega un interceptor de streams que imponga lo mismo antes de definir `GRPC_FILES`. Si no, los métodos de subida y de archivo se publican sin eso. La autenticación, los scopes y los límites de solicitudes de Dovela no se ven afectados, porque se ejecutan dentro de la operación. gRPC informa al servidor de los interceptores unarios solo cuando llega una llamada unaria, así que el servidor registra un aviso en su primera llamada unaria, y no al arrancar. Los interceptores de streams que se pasan con `grpcdovela.WithServerOptions` se ejecutan para estos métodos. Un interceptor debe conservar el contexto de la llamada, o uno derivado de él. El transporte usa ese contexto para terminar una llamada cuyo cliente se detiene, y rechaza la llamada con `INTERNAL` cuando encuentra otro.

#### Streams de eventos

Con `GRPC_EVENTS=true`, una operación que [transmite eventos](REALTIME.md) se convierte en un método de streaming del servidor. El cliente envía un mensaje con los parámetros, y el servidor envía un mensaje por cada evento. Publicar estas operaciones nunca cambia el método ni los mensajes de otra operación, y activar o desactivar `GRPC_FILES` no cambia el nombre de sus mensajes.

```proto
rpc BooksWatchStock(BooksWatchStockRequest) returns (stream BooksWatchStockEvent);

message BooksWatchStockRequest {
  optional string last_event_id = 249492 [json_name = "Last-Event-ID"]; // el parámetro de la operación
}

message BooksWatchStockEvent {
  optional string id = 30895;    // la posición del evento
  optional string event = 69676; // su nombre
  StockChange data = 202946;     // con el tipo de la salida de la operación
}
```

| Mensaje | Significado |
|---|---|
| Con `event`, y con `data` cuando el evento tiene datos | Un evento. `event` es `message` cuando el evento no tiene nombre. |
| Solo con `id` | Una posición desde la que se puede continuar. Guárdala, igual que el `id` de un evento. |
| Con `event` igual a `dovela.reset` | Se perdieron eventos. Carga el estado otra vez, y guarda el `id` si lo hay. |
| Sin campos | Un latido, que se envía cada `HTTP_STREAM_HEARTBEAT` cuando no hay eventos. Ignóralo. |

- **Reconexión.** Los clientes gRPC no reconectan un stream por sí mismos. Guarda el último `id` que recibes. Cuando la llamada termina con `UNAVAILABLE`, o porque se perdió la conexión, espera un tiempo al azar entre 1 y 5 segundos. Después llama otra vez con el valor guardado en `last_event_id`. Espera más después de cada intento que falla. Para que funcione, la operación debe declarar el parámetro `Last-Event-ID` (consulta [Reanudación y reinicios](REALTIME.md#reanudación-y-reinicios)).
- **Finales previstos.** Un stream termina con `UNAVAILABLE` después de aproximadamente `HTTP_STREAM_MAX_DURATION` y cuando el servidor se detiene. Con `GRPC_CLIENT_CA_RELOAD`, el servidor también cierra cada conexión después de aproximadamente una hora, y sus streams terminan con ella.
- **Límites.** Cada stream ocupa uno de los `HTTP_MAX_STREAMS` y de los `HTTP_MAX_STREAMS_PER_CLIENT`, que comparte con los streams por HTTP. También ocupa una de las `GRPC_MAX_CONCURRENT_STREAMS` de su conexión mientras está abierto. Por eso, un cliente con muchos streams en una conexión tiene menos llamadas disponibles en ella. Aumenta ese valor, o usa otra conexión para los streams.
- **Clientes lentos.** Un cliente que no lee solo demora su propio stream. En el servidor esperan como máximo `HTTP_STREAM_PENDING_BYTES` de eventos (64 KiB), y gRPC retiene como máximo 64 KiB y un mensaje más. El servidor envía de una vez todo lo que espera y le da a gRPC `HTTP_STREAM_WRITE_TIMEOUT` (15 segundos) para tomarlo por completo. Si gRPC no puede, la llamada se cancela. Por eso, con los valores por defecto, un cliente que lee menos de unos 64 KiB en 15 segundos mientras siguen llegando eventos también se corta, aunque nunca deje de leer. Lo que retiene gRPC se libera cuando el cliente lo lee o cuando se cierra su conexión.
- **Apagado.** Los streams terminan en cuanto el servidor se detiene, pero gRPC espera a que cada cliente lea lo que ya se le envió. Por eso, un cliente que no lee puede hacer que el apagado dure todo `HTTP_SHUTDOWN_TIMEOUT`. Después, el transporte cierra las conexiones, y `ListenAndServe` devuelve un error.
- **Parámetros.** Los parámetros y los metadatos de una llamada están limitados en conjunto a 32 KiB, igual que por HTTP, porque un stream abierto los conserva. Una llamada más grande termina con `RESOURCE_EXHAUSTED` (`headers_too_large`). Un parámetro de encabezado con caracteres de control, como un salto de línea, la termina con `INVALID_ARGUMENT` (`invalid_input`). Los métodos que no son streams de eventos no tienen estos dos límites.
- **Credenciales.** Se comprueban antes de enviar nada, y otra vez cada `HTTP_STREAM_RECHECK` (30 segundos). Un stream cuya clave o cuyo token ya no es válido termina con `UNAUTHENTICATED`, o con `PERMISSION_DENIED` cuando una clave con nombre perdió un alcance que exige la operación.
- **Datos que no caben.** Un evento que no se puede escribir como dice el contrato, por ejemplo con una fecha fuera del rango de `Timestamp` o un ID que no es UTF-8 válido, termina la llamada con `INTERNAL`, y el stream se registra como `error`. El log dice qué campo está mal, sin su valor.
- **Interceptores.** Todo lo que [Archivos y subidas](#archivos-y-subidas) dice sobre los interceptores también vale para estos métodos. **Los interceptores unarios no se ejecutan para ellos.** Agrega un interceptor de streams para lo que imponga tu aplicación antes de definir `GRPC_EVENTS`. Si un interceptor le da un plazo al contexto, la llamada termina con `DEADLINE_EXCEEDED` cuando se agota, o con `CANCELLED` hasta un segundo después cuando el cliente no lee.

### Llamadas

- **Metadatos de la solicitud.** Los metadatos de la solicitud se convierten en los encabezados de la solicitud, por ejemplo `authorization`, el encabezado de la clave de API, `x-request-id`, `accept-language`, `if-match` y `traceparent`. Las claves propias de gRPC se descartan. Son las claves que empiezan con `:`, `grpc-*`, `content-type`, `te` y `user-agent`. Los valores binarios (`-bin`) también se descartan, y también `if-none-match`, porque gRPC no tiene una respuesta "no modificado".
- **Encabezados de la respuesta.** Los encabezados `x-request-id`, `etag`, `location`, `last-modified`, `retry-after`, `content-language`, `deprecation`, `sunset` e `idempotent-replayed` se devuelven como metadatos de encabezado. `//dovela:deprecation` y `//dovela:sunset` llenan `deprecation` y `sunset` ([Declarar obsoleto un endpoint](CONVENTIONS.md#declarar-obsoleto-un-endpoint)).
- **Problemas.** Un problema se convierte en un estado gRPC. El mensaje del estado es el detalle del problema, o su título cuando no tiene detalle. El estado lleva estos detalles de error estándar:
  - `ErrorInfo`, con el código del problema como motivo, el nombre de la aplicación como dominio y el ID de la solicitud. Cada [extensión](CONVENTIONS.md#extensiones-de-error) del problema se agrega a sus metadatos como `ext_<name>`, como `ext_legacy_code`. El prefijo evita que una extensión reemplace a `request_id`.
  - `BadRequest`, con los errores de los campos.
  - `RetryInfo`, que se obtiene de `Retry-After`.

| Estado HTTP | Código gRPC |
|---|---|
| 400, 415, 422 | `INVALID_ARGUMENT` |
| 401 | `UNAUTHENTICATED` |
| 403 | `PERMISSION_DENIED` |
| 404, 410 | `NOT_FOUND` |
| 409 | `ABORTED` |
| 412, 428, otros 4xx | `FAILED_PRECONDITION` |
| 413, 429 | `RESOURCE_EXHAUSTED` |
| 499 (el cliente se desconectó) | `CANCELLED` |
| 405, 501 | `UNIMPLEMENTED` |
| 502, 503 | `UNAVAILABLE` |
| 504 | `DEADLINE_EXCEEDED` |
| otros 5xx | `INTERNAL` |

El plazo (deadline) del cliente se convierte en el plazo de la solicitud. Cuando el cliente cancela una llamada, la operación también se cancela.

Algunas llamadas no pueden convertirse en una solicitud, por ejemplo cuando un parámetro no es válido o falta un parámetro de ruta. Estas llamadas terminan con `INVALID_ARGUMENT` antes de que se ejecute la operación. Un panic, o una respuesta que no coincide con el esquema de la operación, termina la llamada con `INTERNAL`. El error se registra en el log junto con la operación. La conexión sigue atendiendo las demás llamadas.

Un método con una subida o con un archivo ([`GRPC_FILES`](#archivos-y-subidas)) termina así:

| Resultado | Código gRPC |
|---|---|
| El archivo se envió, o la respuesta no tiene archivo (`204`) | `OK` |
| Un problema, también después de enviar partes de un archivo | El código de su estado, con los mismos detalles de error |
| El envío del archivo falló en el servidor, por ejemplo por un pánico en un interceptor | `INTERNAL` |
| Una parte de una subida supera `GRPC_MAX_MESSAGE_BYTES` | `RESOURCE_EXHAUSTED`. La operación registra `413 body_too_large`. |
| La llamada terminó sin ningún mensaje | `INVALID_ARGUMENT`. En un método sin subida, gRPC mismo responde `INTERNAL`. |
| El cliente se fue, no envió a tiempo el resto de su subida, o no leyó a tiempo su archivo | `CANCELLED` |
| El servidor no deja que el transporte llame a la operación | `UNIMPLEMENTED` |

Un método que transmite eventos ([`GRPC_EVENTS`](#streams-de-eventos)) termina así. La primera columna tiene el valor de `stream_end` en el log de acceso:

| Resultado | Código gRPC |
|---|---|
| `done`: la operación envió todos sus eventos | `OK` |
| El stream no empezó: un problema, como `429 too_many_streams` o `503 overloaded` | El código de su estado, con los mismos detalles de error |
| `error`, `credentials` | El código del problema, con los mismos detalles de error |
| `max_duration`, `shutdown`, `ended` | `UNAVAILABLE`. Llama otra vez para continuar. |
| `slow`: el cliente no leyó a tiempo | `CANCELLED` |
| `client`: el cliente canceló la llamada, o se agotó su plazo | `CANCELLED` o `DEADLINE_EXCEEDED` |
| `error`: un evento no coincide con el contrato, o un interceptor entró en pánico al enviar un evento | `INTERNAL` |

## Mensajería: outbox, relay y consumidor

El paquete `dovela/messaging` conecta la aplicación con un broker sin perder mensajes. Es un módulo aparte, que se instala con `go get github.com/LautaroTiamat/dovela/messaging`. Tiene tres partes:

1. **Outbox (bandeja de salida).** Un caso de uso publica mensajes a través de un puerto de salida. El outbox guarda cada mensaje **en la misma transacción** que el cambio que lo causó. Así, el mensaje existe cuando el cambio hace commit, y no existe cuando el cambio no hace commit. Una solicitud que se revierte no publica nada, y una simulación tampoco.
2. **Relay.** Un transporte que envía al broker los mensajes guardados. Mientras el broker está caído, el relay reintenta con espera exponencial (backoff), y los mensajes esperan en la base de datos.
3. **Consumidor.** Un transporte que recibe mensajes y ejecuta operaciones con ellos mediante `Invoke`. Con un inbox (bandeja de entrada), un mensaje que se entrega dos veces se ejecuta una sola vez.

Cada parte funciona a través de interfaces pequeñas:

- **Store.** `contrib/sqldovela/outbox` y `contrib/gormdovela/outbox` guardan el outbox y el inbox en la base de datos de la propia aplicación (PostgreSQL, MySQL, SQL Server, SQLite).
- **Broker.** `contrib/redisdovela/streams` implementa `Publisher` y `Subscriber` sobre [Valkey o Redis Streams](#valkey-y-redis-streams). `contrib/rabbitdovela` los implementa sobre [RabbitMQ](#rabbitmq), y `contrib/kafkadovela` sobre [Kafka](#kafka). `contrib/sqldovela/queue` los implementa sobre una tabla de la base de datos de la propia aplicación, para sus [trabajos en segundo plano](JOBS.md).

Estas interfaces nunca reciben métodos nuevos, así que un store o un broker que escribas tú sigue compilando. Las capacidades nuevas se agregan como interfaces opcionales, que el relay, el consumidor y `oteldovela` detectan. Son `Failer` y `BacklogReader` para los stores, `InboxPurger` para los inbox, y `DeadLetterQueue` y `HookedBroker` para los brokers. Los stores y los brokers de este repositorio implementan todas.

**Orden.** No se garantiza que los mensajes lleguen en orden, ni por tópico (topic) ni por `Message.Key`. Un mensaje que falla espera su siguiente intento mientras los mensajes posteriores siguen avanzando. Además, el relay publica un mensaje reintentado después de otros más nuevos. Cuando el orden importa, haz que los consumidores ordenen los mensajes según un valor del payload, por ejemplo una versión o una hora.

### Publicar

El caso de uso depende de un puerto, como con cualquier otra llamada de salida:

```go
// internal/ports
type Events interface {
	BookSold(ctx context.Context, bookID int64, quantity int) error
}

// internal/adapters/events
func NewOutbox(db *sql.DB) (*Outbox, error) {
	store, err := outbox.New(db, outbox.Postgres) // gormdovela/outbox: outbox.New(gormDB)
	if err != nil {
		return nil, err
	}
	return &Outbox{out: messaging.NewOutbox(store)}, nil
}

func (o *Outbox) BookSold(ctx context.Context, bookID int64, quantity int) error {
	m, err := messaging.NewMessage("books.sold", BookSold{BookID: bookID, Quantity: quantity})
	if err != nil {
		return err
	}
	m.Key = strconv.FormatInt(bookID, 10)
	return o.out.Publish(ctx, m)
}
```

Llama al puerto dentro de la unidad de trabajo, junto con el cambio:

```go
return s.uow.WithinTx(ctx, func(ctx context.Context) error {
	if err := s.books.RecordSale(ctx, id, qty); err != nil {
		return err
	}
	return s.events.BookSold(ctx, id, qty)
})
```

Cada mensaje recibe un ID UUIDv7 (`messaging.NewID`). También recibe el ID de la solicitud en su encabezado `X-Request-Id`, para que los logs del consumidor permitan llegar a la solicitud original. Todo mensaje necesita un tópico. Un mensaje publicado fuera de una transacción igualmente se guarda, pero por separado. En ese caso, puede existir para un cambio que falló, o faltar para un cambio que hizo commit.

Las tablas se llaman `dovela_outbox` y `dovela_inbox`. Puedes elegir otros nombres con `outbox.WithTables`, y se admite un prefijo de esquema como `events.outbox`. Las horas se guardan como milisegundos Unix en todas las bases de datos. Puedes crear las tablas de dos formas:

- Llama a `store.Migrate(ctx)` al arrancar. Crea las tablas, o actualiza las más antiguas a la versión actual (`outbox.SchemaVersion`). Puede ejecutarse en cada arranque y en varias réplicas a la vez, porque las réplicas se turnan.
- Agrega `store.Schema()` a tus propias migraciones. Crea las tablas en la versión `outbox.SchemaVersion`, así que anota ese número. Cuando una versión del framework lo aumente, el changelog lo indicará. En ese caso, agrega `store.Upgrade(from)` como una migración nueva, con la versión que tienen tus tablas.

Estas son las columnas del outbox que un operador puede querer consultar:

| Columna | |
|---|---|
| `id`, `topic`, `msg_key` | El ID del mensaje (como máximo 100 bytes), su tópico y su clave (como máximo 255 caracteres cada uno). |
| `payload`, `headers` | El payload, y los encabezados como un objeto JSON. |
| `created_ms`, `available_ms` | Cuándo se guardó el mensaje, y cuándo le toca su siguiente intento. |
| `attempts`, `last_error` | La cantidad de reservas hasta ahora, y el último error que devolvió el broker (como máximo 500 caracteres). |
| `owner`, `locked_ms` | El relay que tiene el mensaje, y hasta cuándo. |
| `sent_ms` | Cuándo se publicó el mensaje. `NULL` mientras espera. |
| `failed_ms` | Cuándo se apartó el mensaje (consulta [Retransmitir](#retransmitir)). `NULL` en otro caso. |

El inbox tiene una fila por mensaje procesado, con las columnas `consumer`, `id` y `processed_ms`. La columna `consumer` contiene el grupo y la operación o el tópico, con un máximo de 200 caracteres. Un ID de mensaje de otro productor que supera los 100 bytes se registra como su hash SHA-256 (`sha256:<hex>`).

En SQL Server, las columnas de texto son `NVARCHAR`. Son los IDs, los tópicos, las claves, los encabezados, los errores y los consumidores del inbox. Por eso, los caracteres que están fuera de la página de códigos de la base de datos se guardan sin cambios. Con `VARCHAR`, un mensaje firmado cuyo tópico o clave contiene esos caracteres no pasaría la verificación. Además, claves distintas podrían convertirse en la misma clave, por ejemplo `Ł` y `L`, o `東京` y `??`. Las tablas que crees tú también deben usar `NVARCHAR`. `store.Schema()` ya lo hace.

### Retransmitir

```go
broker, err := streams.Setup(svc, c.Redis, c.Streams) // el servidor de REDIS_URL
if err != nil {
	return nil, err
}
svc.Use(dovela.WithTransport(messaging.NewRelay(store, broker, c.Outbox, messaging.WithRelayLogger(svc.Logger))))
```

`c.Outbox` es un valor `messaging.RelaySettings`. Se lee junto con el resto de la configuración:

| Variable | Valor por defecto | |
|---|---|---|
| `OUTBOX_INTERVAL` | `1s` | Pausa entre consultas mientras el outbox está vacío. Mínimo `10ms`. |
| `OUTBOX_BATCH` | `100` | Cantidad de mensajes que se publican a la vez, de `1` a `1000`. |
| `OUTBOX_LEASE` | `30s` | Tiempo durante el cual un relay retiene los mensajes que reservó (lease). Pasado ese tiempo, otra réplica puede publicarlos. Mínimo `1s`. |
| `OUTBOX_MAX_BACKOFF` | `5m` | Espera más larga antes de volver a publicar un mensaje que falló. La espera crece de forma exponencial desde un segundo, con una variación aleatoria de entre la mitad y el total de la espera. Mínimo `1s`. |
| `OUTBOX_MAX_ATTEMPTS` | `20` | Cantidad de reservas después de la cual se aparta un mensaje que el broker rechaza por sí mismo. |
| `OUTBOX_RETENTION` | `168h` | Tiempo durante el cual se conservan los mensajes enviados y los registros del inbox. El relay los purga como mucho una vez por hora. `0` los conserva. Los mensajes apartados se conservan. |

Cada réplica puede ejecutar un relay. Los relays se reservan los mensajes entre sí, así que normalmente un mensaje se publica una sola vez. Si un relay muere mientras tiene una reserva vigente, otra réplica publica sus mensajes cuando la reserva vence. En ese caso, los mensajes pueden enviarse dos veces. Las reservas comparan los relojes de las réplicas. Mantén los relojes sincronizados con NTP, con una diferencia muy inferior a `OUTBOX_LEASE`.

Mientras el broker está caído, el relay espera más después de cada fallo consecutivo. Tras el primer fallo espera el doble de `OUTBOX_INTERVAL`, y luego duplica la espera hasta `OUTBOX_MAX_BACKOFF`. Así, una caída del broker no se convierte en carga para la base de datos. Para tests y herramientas, `relay.Flush(ctx)` publica un lote. Devuelve la cantidad de mensajes que reservó y el error de una publicación fallida. `relay.Wake()` hace que el relay revise el outbox de inmediato, en vez de esperar al final de `OUTBOX_INTERVAL`. Llámalo después de guardar un mensaje que debe salir pronto.

**Feeds.** Puedes pasar `messaging.PublishFeeds(broker, feeds...)` en lugar del broker. Así, el mismo relay envía los eventos de un `messaging.Feed` al hub en vivo de la aplicación, y los demás mensajes al broker. Consulta [Tiempo real](REALTIME.md#cuándo-publicar). Los tópicos que empiezan con `dovela.live.` pertenecen a los feeds.

**Mensajes que el broker rechaza.** Cada lote se envía en una sola llamada al broker. El broker puede aceptar algunos mensajes y rechazar otros, por ejemplo un mensaje para un stream de un tipo incorrecto o un mensaje sin tópico. En ese caso, devuelve un `*messaging.PublishError` que nombra los mensajes rechazados. Los demás mensajes se marcan como enviados de inmediato, y el relay continúa sin esperar. Cada mensaje rechazado se reintenta con su propia espera. El store aparta un mensaje cuando se rechaza de forma permanente (`messaging.Permanent`), o cuando se sigue rechazando después de `OUTBOX_MAX_ATTEMPTS` reservas. Un mensaje apartado queda en la tabla con su error y nunca vuelve a reservarse, así que no puede bloquear el outbox. El relay lo registra como error. Una caída, en la que falla toda la llamada, nunca aparta mensajes, porque los mensajes no son la causa. Los brokers también informan una caída cuando el servidor está lleno, cargando o en solo lectura. Hacen lo mismo cuando no se puede establecer la conexión por su certificado, sus credenciales o su base de datos. Las reservas hechas durante una caída sí cuentan para `OUTBOX_MAX_ATTEMPTS`. Una fila cuyos encabezados no se pueden leer, por ejemplo porque alguien la modificó a mano, también se aparta. El store lo registra en el log (`outbox.WithLogger`).

`store.Failed(ctx, limit)` lista hasta 1000 mensajes apartados, del más antiguo al más nuevo. Incluye su tópico, su error, sus intentos y sus horas. Una vez corregida la causa, `store.RetryFailed(ctx, ids...)` hace que vuelvan a estar pendientes y pone sus intentos en cero. Devuelve cuántos mensajes encontró. Un store que no implementa `Failer` reintenta esos mensajes para siempre y registra cada intento como error.

`Shutdown` deja que un lote en curso termine dentro de `OUTBOX_LEASE`. Si antes se cumple el plazo de apagado, `Shutdown` retorna y el lote termina en segundo plano.

### Consumir

```go
consumer, err := messaging.NewConsumer(broker, "billing", []messaging.Route{
	{Topic: "books.sold", Operation: "invoices.create", Header: http.Header{"X-Api-Key": {c.EventsKey}}},
}, messaging.WithInbox(store))
if err != nil {
	return nil, err
}
svc.Use(dovela.WithTransport(consumer))
```

Así es como un mensaje se convierte en una llamada:

- **Grupo.** Cada mensaje llega a una réplica del grupo. Nombra el grupo según la aplicación que consume los mensajes.
- **Cuerpo.** El payload del mensaje es el cuerpo de la operación.
- **Parámetros.** Los parámetros de ruta, de consulta y de encabezado toman sus valores de los encabezados del mensaje con el mismo nombre. Un encabezado de un mensaje tiene un solo valor. Una lista con `comma` y una lista de encabezado leen sus elementos de ese valor (`ids: 1,2,3`), y un slice de consulta repetido recibe un solo elemento. Por eso, un parámetro de encabezado `User-Agent` toma el encabezado del mensaje. [`dovela.UserAgent`](OBSERVABILITY.md#tus-propios-registros-de-auditoría) lo informa entonces, así que los registros de auditoría guardan el valor que eligió quien publicó el mensaje. Los encabezados de credenciales son la excepción, como explica el punto siguiente.
- **Encabezados.** `Route.Header` agrega encabezados de solicitud a cada llamada, por ejemplo la clave de API de una operación protegida. `Route.Credentials` es una función que devuelve encabezados adicionales para cada mensaje. Estos encabezados reemplazan los de `Route.Header` que tienen el mismo nombre. Así, las credenciales que rotan, como una clave de API leída de un archivo o un token que vence, se aplican sin reiniciar. Para una operación `bearer`, `oidcdovela.NewTokenSource` aporta esta función. Su método `Credentials` obtiene un token de acceso para el servicio y lo renueva antes de que venza (consulta [Autenticación](AUTHENTICATION.md#tokens-para-las-llamadas-del-propio-servicio)). Si la función falla, el mensaje se reintenta. Si el error es `messaging.Permanent`, el mensaje se mueve a los mensajes muertos. Los demás encabezados del mensaje llegan a la operación solo cuando sirven para trazar o localizar la llamada (`X-Request-Id`, `traceparent`, `tracestate`, `Accept-Language`). Un mensaje nunca trae sus propias credenciales: Dovela nunca copia a la llamada sus encabezados `Authorization`, `Proxy-Authorization` o `Cookie`, ni el encabezado de la clave de API (`security.api_key_header`). Esto vale incluso cuando la operación declara ese encabezado como parámetro. Solo `Route.Header` y `Route.Credentials` establecen estos encabezados.

La respuesta de la operación decide qué pasa con el mensaje. La tabla usa las variables de Valkey y Redis. Con RabbitMQ, las variables empiezan con `RABBITMQ_` en lugar de `STREAMS_`. Con Kafka, empiezan con `KAFKA_`.

| Respuesta | Mensaje |
|---|---|
| Éxito | Se confirma (ack). |
| 408, 425, 429, 499, 5xx salvo 501 (una dependencia caída, o el servidor sobrecargado o deteniéndose) | Se reintenta después de `STREAMS_RETRY_DELAY`, en cualquier réplica. |
| 501 (el despliegue no ofrece la operación) | Se mueve a los mensajes muertos de inmediato. Reencólalos cuando el despliegue la ofrezca. |
| Cualquier otro problema (payload inválido, no encontrado, conflicto) | Se mueve a los mensajes muertos de inmediato. |
| Entregado `STREAMS_MAX_ATTEMPTS` veces | Se mueve a los mensajes muertos. |
| Un panic en la operación o a su alrededor | Se trata como una respuesta 5xx. El mensaje se reintenta y luego se mueve a los mensajes muertos. El proceso sigue funcionando. |
| El proceso muere mientras lo procesa | Otra réplica lo reintenta. Después de `STREAMS_MAX_ATTEMPTS` entregas y tres más, se mueve a los mensajes muertos sin ejecutarse. Esto evita que un mensaje que hace caer el proceso lo haga para siempre. Los mensajes que se procesaron junto con él cada vez también pueden moverse. Reprocésalos. |

Un consumidor de `messaging` v1.0.x reintenta un `501` como cualquier otro `5xx`, hasta que se agotan los intentos. Actualiza `messaging` junto con el módulo raíz.

`NewConsumer` necesita un grupo y al menos una ruta. Cada ruta necesita un tópico y exactamente uno de `Operation` y `Handle`. Un tópico solo puede tener una ruta. `Header` y `Credentials` solo se aplican a operaciones, y `NewConsumer` rechaza una ruta con `Handle` que los define. Al arrancar, `Serve` comprueba que cada ruta nombre una operación existente que no sea un stream, no responda con un archivo y no reciba una subida de archivo. Un mensaje cuyos encabezados no permiten armar una llamada va a los mensajes muertos, por ejemplo cuando falta un parámetro de ruta o su valor es `.` o `..`. Lo mismo ocurre con un mensaje cuyo tópico no tiene ruta.

El consumidor es el transporte llamado `messaging`. Sus llamadas llevan ese nombre en los logs, las métricas y el log de auditoría. `messaging.WithConsumerLogger` define su logger. Sin esta opción, el consumidor usa `slog.Default`. Con `HTTP_MAX_IN_FLIGHT_PER_CLIENT`, las rutas que envían la misma credencial cuentan como un solo cliente ([Límites de solicitudes](RESILIENCE.md#límites-de-solicitudes)). Las rutas sin credencial no se cuentan.

Un límite por llamador, del servidor o de un `//dovela:ratelimit`, cuenta todos los mensajes que envían la misma credencial como un solo llamador. Un mensaje que supera el límite recibe `429` y se reintenta como cualquier otra falla temporal, sin esperar lo que indica `Retry-After`. Después de su último intento pasa a los mensajes muertos. Por ejemplo, con `//dovela:ratelimit 10/h`, la mayoría de los mensajes de una ráfaga de 50 terminan allí. No pongas un límite con una ventana larga en una operación que llama un consumidor. Da al consumidor una operación propia sin el límite, o procesa el mensaje con `Route.Handle`, que no tiene límites de solicitudes. Si ya hay mensajes en los mensajes muertos por este motivo, quita el límite y vuelve a encolarlos.

**Una función en lugar de una operación.** Usa `Route.Handle` para el trabajo que no es una operación de la API:

```go
{Topic: "books.sold", Handle: messaging.HandleJSON(stats.BookSold)}, // func(ctx context.Context, e BookSold) error
```

`HandleJSON` decodifica el payload. Una función `Handle` que escribas tú recibe el `messaging.Message` completo. No hay una solicitud alrededor de la función, así que no hay credenciales, límites de solicitudes ni validación. Comprueba lo que recibes. El error de la función se trata igual que la respuesta de una operación. Estos errores envían el mensaje a los mensajes muertos: un `fault` que atribuye la culpa al mensaje (inválido, no encontrado, conflicto), un `fault.NotImplemented`, un error `messaging.Permanent` y un payload que no es el JSON esperado. Cualquier otro error se reintenta, y también un `fault` con `WithRetryAfter`. El inbox funciona de la misma forma, con el tópico en lugar de la operación.

**El inbox.** La entrega es al menos una vez. Un mensaje puede llegar dos veces, por ejemplo después de un timeout o del reinicio de una réplica. Con `WithInbox(store)`, el consumidor registra cada mensaje que procesó. El registro se escribe en la misma transacción que los cambios de la operación. Ambos hacen commit juntos, y un mensaje repetido se omite. Sin un inbox, haz que las operaciones sean idempotentes.

Los registros se guardan por grupo y operación (`billing:invoices.create`). Para una función, se guardan por grupo y tópico. Si cambias el nombre de la operación de una ruta, o el del grupo, los mensajes entregados después del cambio se vuelven a procesar. Donde corre un relay, el `OUTBOX_RETENTION` del relay purga los registros antiguos. Un servicio que solo consume purga sus propios registros con `messaging.WithInboxRetention(d)`. La purga ocurre durante el primer minuto después del arranque y luego cada hora. Para esto, el inbox debe implementar `messaging.InboxPurger`, como lo hacen los stores de este repositorio. Un mensaje que se entrega de nuevo después de que se purgó su registro se vuelve a ejecutar, por ejemplo un mensaje muerto que se reprocesa mucho tiempo después. La excepción es un mensaje cuya firma es más antigua que `MESSAGING_SIGNATURE_MAX_AGE`. Mantén la retención por encima del tiempo que esperan los mensajes muertos, y no por debajo de esa antigüedad de firma. `OUTBOX_RETENTION` y `MESSAGING_SIGNATURE_MAX_AGE` valen 7 días por defecto. De lo contrario, un mensaje reproducido en ese intervalo se vuelve a ejecutar. Cuando el consumidor verifica firmas, `WithInboxRetention` registra una advertencia si la retención es menor que la antigüedad de firma. Para `OUTBOX_RETENTION`, debes comprobarlo tú. Los IDs de mensaje se comparan con la intercalación (collation) de la base de datos. Donde la intercalación ignora mayúsculas y minúsculas, que es lo predeterminado en MySQL y SQL Server, dos IDs que solo difieren en eso cuentan como uno. El outbox usa UUID como IDs. Tenlo en cuenta para otros productores.

### Firmar mensajes

Sin firma, cualquiera que pueda escribir en el broker o en la tabla del outbox puede iniciar las operaciones enrutadas desde un tópico. La firma es opcional y evita este problema. Los productores firman cada mensaje con HMAC-SHA256, y los consumidores solo procesan mensajes firmados con una clave que conocen.

```go
// Productor: firma lo que guarda el outbox.
sg, err := c.Signing.Signer() // nil mientras MESSAGING_SIGNING_KEYS esté vacío: no se firma nada
if err != nil {
	return nil, err
}
events := messaging.NewSignedOutbox(store, sg)

// Consumidor: verifica antes de ejecutar la operación.
consumer, err := messaging.NewConsumer(broker, "billing", routes,
	messaging.WithInbox(store), messaging.WithSigning(c.Signing))
```

`c.Signing` es un valor `messaging.SigningSettings`. Se lee junto con el resto de la configuración:

| Variable | Valor por defecto | |
|---|---|---|
| `MESSAGING_SIGNING_KEYS` | | Secreto. Claves con la forma `id:secreto`, separadas por comas. El ID tiene de 1 a 64 letras, dígitos, `.`, `_` o `-` (por ejemplo `2026-12`). El secreto está en base64, con el alfabeto estándar o el de URL, y tiene al menos 32 bytes aleatorios (por ejemplo, `openssl rand -base64 32`). La primera clave firma, y todas las claves verifican. Un valor vacío desactiva la firma. `MESSAGING_SIGNING_KEYS_FILE` lee las claves de un archivo. |
| `MESSAGING_SIGNATURE_MAX_AGE` | `168h` | Antigüedad máxima de una firma que aceptan los consumidores, contada desde que se guardó el mensaje. Mínimo `1m`. Mantenla por encima de la caída más larga del broker más el retraso de los consumidores. |
| `MESSAGING_ALLOW_UNSIGNED` | `false` | Los consumidores también aceptan mensajes sin firmar. Úsala mientras despliegas la firma. Las firmas inválidas se rechazan de todos modos. |

La firma cubre el ID del mensaje, el tópico, la clave, el payload y cada encabezado, incluidos los encabezados que se convierten en parámetros y los de trazas. También cubre el ID de la clave y la hora de la firma. Cada campo va precedido por su longitud. La firma viaja en el encabezado `Dovela-Signature` (`v1;kid=…;t=…;sig=…`). La hora está en milisegundos Unix, y el HMAC está en base64url sin relleno. Por eso, los brokers y los stores no necesitan cambios. `Message.Time` no está cubierto, pero la hora de la firma sí. Una firma fechada más de 5 minutos en el futuro también se rechaza, así que mantén sincronizados los relojes de los servicios. Los nombres y los valores de los encabezados de un mensaje firmado deben ser UTF-8 válido.

El outbox firma un mensaje cuando lo **guarda**, no cuando el relay lo publica. Por eso, una fila que alguien sin la clave modifica o agrega en la tabla del outbox tampoco pasa la verificación. El relay nunca tiene la clave.

Un consumidor con claves nunca procesa un mensaje sin firmar, firmado con una clave desconocida, alterado o más antiguo que la ventana permitida. Registra el rechazo con el tópico, el ID del mensaje y el motivo, pero nunca con el payload. El mensaje va a los mensajes muertos de inmediato, como cualquier otro fallo permanente, y nunca se reintenta. Dentro de la ventana, el inbox omite un mensaje reproducido, porque su ID está firmado.

Sin claves, nada cambia. Los mensajes no llevan firma, y los consumidores no verifican nada.

**Despliegue.** Da a todos los servicios las mismas claves. Luego sigue estos pasos:

1. Despliega los consumidores con `MESSAGING_SIGNING_KEYS` y `MESSAGING_ALLOW_UNSIGNED=true`.
2. Despliega los productores con `MESSAGING_SIGNING_KEYS` y `NewSignedOutbox`.
3. Cuando se hayan consumido los mensajes guardados antes del paso 2, quita `MESSAGING_ALLOW_UNSIGNED` de los consumidores.

**Rotar una clave.** Primero, agrega la clave nueva al final de la lista de claves de cada servicio, y despliega. Después, mueve la clave nueva al primer lugar y despliega. Desde ese momento, la clave nueva firma los mensajes. Por último, quita la clave anterior cuando sus últimos mensajes sean más antiguos que `MESSAGING_SIGNATURE_MAX_AGE`.

También puedes firmar sin los ayudantes de configuración. `messaging.NewSigner(keys...)` firma y verifica mensajes (`Sign`, `Verify`), para mensajes publicados sin outbox. `messaging.ParseSigningKey` lee una clave escrita como `id:secreto`. `Verify` devuelve `messaging.ErrUnsigned`, o un error que envuelve `messaging.ErrInvalidSignature`. Las opciones del consumidor `WithSigningKeys`, `WithSignatureMaxAge` y `WithUnsignedMessages` configuran lo mismo que `WithSigning`.

### Valkey y Redis Streams

El paquete `contrib/redisdovela/streams` lee estas variables en `streams.Settings`. `REDIS_URL` viene de `redisdovela.Settings`.

| Variable | Valor por defecto | |
|---|---|---|
| `REDIS_URL` | | Secreto. El servidor, con la misma forma que para los [límites compartidos](RESILIENCE.md#límites-compartidos-redisdovela): `rediss://usuario:clave@host:puerto/db`. Obligatorio. En producción, debe incluir credenciales y usar `rediss://` (TLS), salvo que `REDIS_PLAINTEXT=true` permita `redis://`. `REDIS_CA_FILE` agrega las autoridades de certificación de una CA privada. |
| `STREAMS_PREFIX` | `dovela:stream:` | Prefijo del nombre de cada stream. Por ejemplo, el tópico `books.sold` usa el stream `dovela:stream:books.sold`. En Redis Cluster, usa una hash tag (`{dovela}:stream:`) para que los streams y los mensajes muertos de un consumidor compartan slot. |
| `STREAMS_MAX_LEN` | `1000000` | Longitud aproximada de cada stream. Las entradas más antiguas se recortan. Mantenla muy por encima de lo que pueden atrasarse los consumidores. Un mensaje que se recorta mientras espera otro intento se pierde, y la pérdida se registra como error. |
| `STREAMS_BATCH` | `16` | Cantidad de mensajes que se leen a la vez, de `1` a `1000`. |
| `STREAMS_CONCURRENCY` | `4` | Cantidad de mensajes que cada réplica procesa a la vez, de `1` a `256`. Incluso con `1` no se mantiene el orden, porque un mensaje que falló espera `STREAMS_RETRY_DELAY` mientras se procesan los siguientes. |
| `STREAMS_RETRY_DELAY` | `30s` | Espera antes de volver a intentar un mensaje que falló (mínimo `10ms`). También es el tiempo durante el cual una réplica detenida retiene sus mensajes. **Mantenlo por encima del tiempo que necesita una réplica para procesar lo que leyó.** Ese tiempo es aproximadamente tu operación más lenta × `STREAMS_BATCH` × los tópicos del consumidor ÷ `STREAMS_CONCURRENCY`. Un mensaje que sigue esperando o ejecutándose después de esta espera puede entregarse también a otra réplica, pero nunca dos veces a la misma réplica. En ese caso, la réplica que lo tomó por última vez decide si va a los mensajes muertos. |
| `STREAMS_MAX_ATTEMPTS` | `10` | Cantidad de entregas antes de que un mensaje vaya a los mensajes muertos. Cada entrega cuenta, incluidas las que ocurren mientras una dependencia está caída. Por ejemplo, 10 intentos separados por 30 segundos duran unos cinco minutos. |
| `STREAMS_DEAD_MAX_LEN` | `100000` | Cantidad exacta de mensajes muertos que se conservan por tópico. Cuando se supera, los más antiguos se descartan. Cada descarte se registra como error y se informa con el motivo `dropped`, para que una alerta pueda detectarlo. |
| `STREAMS_DEAD_RETENTION` | | Se eliminan los mensajes muertos más antiguos que este valor. Cada consumidor lo comprueba cada décima parte de este valor, y al menos una vez por minuto. Si está vacío, los mensajes muertos se conservan hasta que se reprocesan, se descartan o se pierden por el límite. |

Cada grupo de consumidores es un grupo de consumidores del stream. La primera vez, se crea desde el inicio del stream, así que recibe los mensajes publicados antes de que existiera, dentro de `STREAMS_MAX_LEN`. Una réplica que se detiene de forma ordenada se quita del grupo, salvo que deje mensajes para que otras réplicas los tomen. Los mensajes se confirman en grupos de hasta 256 por comando, sin esperar a que lleguen más. Por eso, una réplica que muere puede dejar hasta 512 mensajes que ya había procesado, y esos mensajes se vuelven a entregar. [El inbox](#consumir) resuelve este caso.

**Cuando el servidor está caído**, incluso cuando el servicio arranca, los consumidores siguen intentando conectarse y el resto del servicio sigue funcionando. El servicio solo se detiene si el servidor rechaza a los consumidores, por ejemplo por credenciales, permisos o una clave de otro tipo. **Si el servidor pierde sus datos**, por ejemplo tras un reinicio sin persistencia o un `FLUSHALL`, los grupos se vuelven a crear y el consumo continúa. Sin embargo, los mensajes que solo existían en el servidor se pierden. Ejecuta el servidor con persistencia (`appendonly yes`). Los mensajes que aún no se publicaron siguen a salvo en el outbox.

Los mensajes de otros productores también funcionan. Agrega una entrada al stream del tópico con los campos `id` (único) y `payload`. También puedes agregar `key`, `headers` (un objeto JSON de cadenas) y `time` (milisegundos Unix). Sin `id`, el ID del mensaje es `<topic>/<entry ID>`, que es el mismo en cada entrega. Los campos `group`, `entry`, `attempts`, `error` y `for_group` están reservados para el broker.

Los mensajes muertos van al stream `dovela:stream:dead:<topic>`. Cada entrada tiene los campos del mensaje original más `group`, `entry` (su ID en el stream del tópico), `attempts` y `error`. El broker ofrece estos métodos para gestionarlos:

| Método | |
|---|---|
| `DeadLetters(ctx, topic, after, count)` | Lista hasta `count` mensajes muertos de un tópico, del más antiguo al más nuevo, a partir del que sigue al ID `after`. Usa `""` para la primera página. Cada `DeadLetter` tiene su `ID`, el `Group` que se rindió con él, `Attempts`, `Error` y el `Message` original. |
| `Requeue(ctx, topic, ids...)` | Devuelve mensajes muertos a su tópico, **pero solo para el grupo que se rindió con ellos**. Los demás grupos del tópico los confirman sin entregarlos. El mensaje conserva su ID, así que un consumidor con inbox lo ejecuta una sola vez. Cada mensaje muerto sale de los mensajes muertos en el mismo paso atómico, mediante un script que procesa 100 a la vez. Por eso, dos llamadas a `Requeue` con el mismo mensaje muerto lo envían una sola vez. Corrige la causa primero, porque un mensaje que vuelve a fallar regresa. |
| `Discard(ctx, topic, ids...)` | Elimina mensajes muertos de forma definitiva. |
| `DeadLetterStats(ctx, topics...)` | Devuelve, en un solo viaje de ida y vuelta, cuántos mensajes muertos tiene cada tópico, desde cuándo espera el más antiguo y el límite. Úsalo para una métrica o una alerta. Todas las réplicas ven los mismos streams, así que agrega los valores con `max`, no con `sum`. |
| `AddHooks(hooks)` | Informa de cada mensaje que pasa a los mensajes muertos, y de cada uno que sale de ellos sin procesarse (reprocesado, descartado, vencido o perdido por el límite). Úsalo para contadores (`messaging.BrokerHooks`). `streams.WithHooks` hace lo mismo al crear el broker. |

Estos métodos forman las interfaces `messaging.DeadLetterQueue` y `messaging.HookedBroker`. Por eso, las herramientas y las métricas pueden trabajar con cualquier broker que las implemente. Los brokers de RabbitMQ y Kafka también las implementan. `Requeue` y `Discard` devuelven cuántos mensajes muertos procesaron, y omiten los IDs que ya no son mensajes muertos. Un mensaje muerto tiene su propio `ID`, que es distinto del ID del mensaje. En Valkey y Redis, es el ID de la entrada en el stream de mensajes muertos. Un ID con cualquier otra forma es un error.

Permisos en Valkey o Redis. Un servicio que solo publica necesita `XADD`. Un servicio que consume también necesita los comandos de los grupos de consumidores y de los scripts sobre los streams. Sobre los streams de mensajes muertos, y solo sobre ellos, necesita algunos comandos más. Son `XLEN` para contar los mensajes muertos antes de agregar uno, `XTRIM` para `STREAMS_DEAD_RETENTION`, y `XRANGE` y `XDEL` para los métodos anteriores. Con Valkey o Redis 7+, un selector de ACL mantiene esos comandos adicionales fuera de los streams de los tópicos:

```text
user app on >PASSWORD ~dovela:stream:* resetchannels -@all +@connection +xadd +xgroup|create +xgroup|delconsumer +xreadgroup +xack +xpending +xclaim +eval +evalsha (~dovela:stream:dead:* +xrange +xdel +xlen +xtrim)
```

Sin `xgroup|delconsumer`, todo funciona igual, pero los consumidores de las réplicas detenidas siguen apareciendo en el grupo. Expón los métodos de mensajes muertos solo a los operadores, porque muestran payloads y pueden volver a iniciar operaciones.

### RabbitMQ

El paquete `contrib/rabbitdovela` reemplaza a `streams`. Instálalo con `go get github.com/LautaroTiamat/dovela/contrib/rabbitdovela`. Requiere RabbitMQ 3.13 o posterior. El outbox, el relay, el consumidor y el inbox no cambian:

```go
type Config struct {
	dovela.Settings
	Rabbit rabbitdovela.Settings
	// ...
}

broker, err := rabbitdovela.Setup(svc, c.Rabbit) // el servidor de RABBITMQ_URL
```

`Setup` comprueba la configuración, escribe en el logger del servicio y se desconecta cuando el servicio se detiene. `rabbitdovela.New` no hace nada de esto. Si lo usas, llama a `Close` después de detener los relays y los consumidores que usan el broker. El broker se conecta la primera vez que se usa, no al arrancar.

| Variable | Valor por defecto | |
|---|---|---|
| `RABBITMQ_URL` | | Secreto. Por ejemplo, `amqps://usuario:clave@host:5671/vhost`. Los caracteres reservados de la clave deben codificarse con `%`. Sin ruta, el host virtual es `/`. El único parámetro de consulta que admite es `heartbeat` (en segundos). Obligatorio. En producción, debe usar una cuenta distinta de `guest` y usar `amqps://` (TLS). |
| `RABBITMQ_CA_FILE` | | Autoridades de certificación del servidor, en PEM, que se agregan a las del sistema. Para certificados de cliente, usa `rabbitdovela.WithTLSConfig`. |
| `RABBITMQ_PLAINTEXT` | `false` | Permite `amqp://` en producción. Úsala solo para un servidor al que se llega por una red privada o por un sidecar que cifra el tráfico. |
| `RABBITMQ_PREFIX` | `dovela.` | Prefijo del nombre de todo lo que declara el broker, como máximo 100 bytes. Los productores y los consumidores deben usar el mismo prefijo. |
| `RABBITMQ_DROP_UNROUTED` | `false` | Permite que RabbitMQ descarte los mensajes de un tópico para el que ningún grupo tiene cola. Cuando está desactivada, publicar un mensaje así se rechaza. El outbox conserva el mensaje y el relay lo vuelve a intentar, hasta `OUTBOX_MAX_ATTEMPTS`. |
| `RABBITMQ_PREFETCH` | `32` | Cantidad de mensajes de cada tópico que retiene una réplica, incluidos los que se están procesando. De `1` a `10000`, y nunca menos que `RABBITMQ_CONCURRENCY`. |
| `RABBITMQ_CONCURRENCY` | `4` | Cantidad de mensajes que cada réplica procesa a la vez, de `1` a `256`. Incluso con `1` no se mantiene el orden. |
| `RABBITMQ_RETRY_DELAY` | `30s` | Espera antes de volver a intentar un mensaje que falló, de `1ms` a `24h`. Si la reduces, los mensajes que ya están esperando retienen a los nuevos hasta que salen. Los mensajes de una réplica que se detuvo se vuelven a entregar de inmediato. |
| `RABBITMQ_MAX_ATTEMPTS` | `10` | Cantidad de entregas antes de que un mensaje vaya a los mensajes muertos, de `1` a `100000`. Si las últimas entregas de un mensaje terminaron sin resultado porque el proceso murió, el mensaje va a los mensajes muertos después de tres entregas más, sin ejecutarse. |
| `RABBITMQ_DEAD_MAX_LEN` | `100000` | Cantidad de mensajes muertos que se conservan por tópico. Cuando se supera, los más antiguos se descartan. Cada descarte se registra como error y se informa con el motivo `dropped`. |
| `RABBITMQ_DEAD_RETENTION` | | Se eliminan los mensajes muertos más antiguos que este valor. Cada consumidor lo comprueba cada décima parte de este valor, y al menos una vez por minuto. Si está vacío, los mensajes muertos se conservan. |

El broker declara los objetos que necesita, y todos son duraderos. Para el grupo `billing` y el tópico `books.sold`, son estos:

| Nombre | |
|---|---|
| `dovela.events` | Un exchange de tipo topic. Cada mensaje se envía allí con su tópico como routing key. |
| `dovela.q:billing:books.sold` | Una cola quorum que contiene los mensajes del tópico para el grupo. |
| `dovela.retry:billing:books.sold` | Una cola quorum que contiene los mensajes que fallaron durante `RABBITMQ_RETRY_DELAY`. Los mensajes vuelven solo a la cola del grupo. Un mensaje sale de esta cola solo cuando ya está en la cola del grupo. |
| `dovela.dead:books.sold` | Una cola clásica que contiene los mensajes muertos del tópico, de todos los grupos. |
| `dovela.lock:books.sold` | Solo existe mientras una réplica lee o modifica los mensajes muertos, para que lo haga una sola réplica a la vez. |

Un mensaje cuenta como publicado cuando RabbitMQ confirma que lo guardó en todas las colas de su tópico. El mensaje se confirma (ack) cuando termina la operación. Cuando se pierde la conexión, incluso al arrancar, los consumidores siguen intentando conectarse y el resto del servicio sigue funcionando. El servicio solo se detiene si el servidor rechaza a los consumidores al arrancar. Las causas posibles son las credenciales, un permiso o una cola que ya existe con otros argumentos. Cuando al servidor le falta memoria o disco, deja de aceptar mensajes. En ese caso, `Publish` falla de inmediato, el outbox conserva los mensajes y los consumidores siguen funcionando.

En un clúster, `RABBITMQ_URL` sigue admitiendo una sola dirección. Usa un nombre DNS o un balanceador de carga que llegue a todos los nodos. Las colas quorum guardan una copia en tres nodos. Perder un nodo interrumpe el consumo y la publicación durante unos segundos, y no se pierde ningún mensaje.

Diferencias con Valkey Streams:

- **Un grupo recibe lo que se publica después de que existe su cola**, y nada de lo publicado antes. Arranca los consumidores de un tópico una vez antes que sus productores, o confía en el outbox, que conserva los mensajes de un tópico que no tiene cola. Un segundo grupo que se agrega después recibe mensajes desde ese momento.
- **Las colas de un grupo siguen existiendo después de que el grupo deja de usarse.** Cuando una aplicación deja de consumir un tópico de forma definitiva, elimina su cola y su cola de reintentos. De lo contrario, llenarán el disco.
- **`Requeue` no es un único paso atómico.** El mensaje primero se guarda en la cola de su grupo y luego se elimina de los mensajes muertos. Dos llamadas a `Requeue` con el mismo mensaje lo envían una sola vez. Sin embargo, si el proceso muere entre los dos pasos, el mensaje queda en ambos lugares. Conserva su ID, así que un consumidor con inbox lo ejecuta una sola vez.
- **Leer los mensajes muertos los saca de la cola por un momento.** AMQP no puede inspeccionar una cola, así que los mensajes se reciben y luego se devuelven a su lugar. Mientras tanto, `DeadLetterStats` en otra réplica puede contar menos mensajes. Una página lejos del inicio también tarda más. Por ejemplo, 20.000 mensajes tardan alrededor de medio segundo. No leas esa cola con otras herramientas al mismo tiempo.
- **Los mensajes muertos están en una cola clásica**, que es el único tipo de cola que mantiene en su lugar un mensaje devuelto. Sobrevive a un reinicio, pero en un clúster vive en un solo nodo. Mientras ese nodo está caído, los mensajes que deberían ir allí se vuelven a intentar cada `RABBITMQ_RETRY_DELAY`, y los métodos de los mensajes muertos fallan. Todo lo demás sigue funcionando, porque las otras colas están replicadas.
- **Las operaciones deben terminar dentro del `consumer_timeout` del servidor** (30 minutos por defecto). Pasado ese tiempo, RabbitMQ cierra el canal y vuelve a entregar el mensaje.

Límites. Un tópico no puede contener `*` ni `#`. El nombre de su cola de mensajes muertos, incluido el prefijo, puede ocupar como máximo 255 bytes. Un ID de mensaje puede ocupar como máximo 255 bytes, y los encabezados y la clave juntos como máximo 64 KiB. Los encabezados `CC` y `BCC` están reservados. También lo están los encabezados que empiezan con `dovela.`, `x-death`, `x-first-death`, `x-last-death`, `x-delivery-count`, `x-acquired-count` o `x-opt-`. `Publish` rechaza de forma permanente un mensaje que no cumple estas reglas (`messaging.Permanent`), y el relay lo aparta. Un grupo de consumidores no puede contener `:`, y los nombres de sus colas de reintentos también pueden ocupar como máximo 255 bytes. De lo contrario, el consumidor no arranca.

Los mensajes de otros productores también funcionan. Publícalos en `dovela.events` con el tópico como routing key, como mensajes persistentes y con un `message_id` único. El inbox necesita ese ID. Sin él, un mensaje que se entrega de nuevo después de una caída recibe otro ID. Los encabezados que no son cadenas se ignoran.

Permisos. Una cuenta que consume, reintenta y gestiona los mensajes muertos necesita los siguientes permisos en su host virtual. El exchange por defecto es la forma en que un mensaje se envía a una sola cola.

```sh
rabbitmqctl set_permissions -p prod billing '^dovela\.' '^(dovela\.|amq\.default$)' '^dovela\.'
```

Una cuenta que solo publica necesita `'^dovela\.events$' '^dovela\.events$' '^$'`. Con `amq.default`, una cuenta puede escribir en cualquier cola del host virtual. Da a cada aplicación que no deba tener ese acceso su propio host virtual, y [firma los mensajes](#firmar-mensajes).

### Kafka

El paquete `contrib/kafkadovela` reemplaza a `streams`. Instálalo con `go get github.com/LautaroTiamat/dovela/contrib/kafkadovela`. Requiere Apache Kafka 3.9 o posterior. El outbox, el relay, el consumidor y el inbox no cambian:

```go
type Config struct {
	dovela.Settings
	Kafka kafkadovela.Settings
	// ...
}

broker, err := kafkadovela.Setup(svc, c.Kafka) // el clúster de KAFKA_BROKERS
```

Igual que con RabbitMQ, `Setup` comprueba la configuración, escribe en el logger del servicio y se desconecta cuando el servicio se detiene. Con `kafkadovela.New`, debes llamar tú a `Close`. `kafkadovela.WithClientOptions` agrega opciones del cliente de Kafka (`franz-go`). Quedan excluidas las opciones de las que depende el broker, como el grupo y la forma en que se confirman los offsets.

| Variable | Valor por defecto | |
|---|---|---|
| `KAFKA_BROKERS` | | Los servidores a los que conectarse primero, como valores `host:puerto` separados por comas. El clúster informa los demás servidores. Obligatorio. |
| `KAFKA_USER`, `KAFKA_PASSWORD` | | La cuenta (SASL). Deben definirse juntas. La contraseña es secreta. Sin ellas, la conexión no tiene credenciales. En producción, esto se registra como advertencia, salvo que un certificado de cliente o `WithClientOptions` den otras credenciales. |
| `KAFKA_SASL_MECHANISM` | `SCRAM-SHA-512` | También puede ser `SCRAM-SHA-256` o `PLAIN`. Para otros mecanismos, usa `kafkadovela.WithClientOptions(kgo.SASL(…))`. |
| `KAFKA_TLS` | `false` | Cifra las conexiones. Obligatorio en producción, salvo con `KAFKA_PLAINTEXT=true`. |
| `KAFKA_CA_FILE` | | Autoridades de certificación de los servidores, en PEM, que se agregan a las del sistema. Requiere `KAFKA_TLS=true`. Para certificados de cliente, usa `kafkadovela.WithTLSConfig`. |
| `KAFKA_PLAINTEXT` | `false` | Permite conexiones sin TLS en producción. Úsala solo para servidores a los que se llega por una red privada o por un sidecar que cifra el tráfico. |
| `KAFKA_PREFIX` | | Prefijo del nombre de cada tópico de Kafka, grupo e ID transaccional. Puede tener como máximo 100 letras, dígitos, `.`, `_` o `-`. Los productores y los consumidores deben usar el mismo prefijo. |
| `KAFKA_MANUAL_TOPICS` | `false` | El broker nunca crea tópicos de Kafka, y un tópico que falta es un error. |
| `KAFKA_PARTITIONS`, `KAFKA_REPLICATION_FACTOR` | `0` | Particiones y factor de replicación de los tópicos que crea el broker, hasta `10000` y `100`. `0` usa los valores por defecto del clúster (`num.partitions`, `default.replication.factor`). |
| `KAFKA_PREFETCH` | `128` | Cantidad de mensajes que retiene una réplica. Incluye los que se están procesando y no cuenta los que esperan otro intento. De `1` a `100000`, y nunca menos que `KAFKA_CONCURRENCY`. |
| `KAFKA_CONCURRENCY` | `4` | Cantidad de mensajes que cada réplica procesa a la vez, incluidos los mensajes de una misma partición. De `1` a `256`. Incluso con `1` no se mantiene el orden. |
| `KAFKA_RETRY_DELAY` | `30s` | Espera antes de volver a intentar un mensaje que falló, de `1ms` a `24h`. Si la reduces, los mensajes que ya están esperando esperan como mucho el tiempo nuevo. |
| `KAFKA_MAX_ATTEMPTS` | `10` | Cantidad de entregas antes de que un mensaje vaya a los mensajes muertos, de `1` a `100000`. Si las últimas entregas de un mensaje terminaron sin resultado porque el proceso murió, el mensaje va a los mensajes muertos después de tres entregas más, sin ejecutarse. |
| `KAFKA_DEAD_MAX_LEN` | `100000` | Cantidad de mensajes muertos que se conservan por tópico. Cuando se supera, los más antiguos se descartan. Cada descarte se registra como error y se informa con el motivo `dropped`. |
| `KAFKA_DEAD_RETENTION` | | Se eliminan los mensajes muertos más antiguos que este valor. Cada consumidor lo comprueba cada décima parte de este valor, y al menos una vez por minuto. Si está vacío, los mensajes muertos se conservan. |

El broker usa los siguientes tópicos de Kafka y crea los que faltan. Para el grupo `billing` y el tópico `books.sold`, sin prefijo, son estos:

| Nombre | |
|---|---|
| `books.sold` | Los mensajes del tópico, para todos los grupos. |
| `dovela.retry.billing.books.sold` | Los mensajes que fallaron, retenidos durante `KAFKA_RETRY_DELAY`. Solo ese grupo lee este tópico. |
| `dovela.dead.books.sold` | Los mensajes muertos del tópico, de todos los grupos. Tiene una partición y está compactado. Cada mensaje muerto es una clave, y eliminar un mensaje muerto escribe la clave sin valor. |

El nombre de un tópico puede contener letras, dígitos, `.`, `_` y `-`. El nombre de un grupo puede contener los mismos caracteres, salvo el punto. Un tópico no puede empezar con `dovela.`, que está reservado. El nombre de su tópico de mensajes muertos (`<prefix>dovela.dead.<topic>`) puede tener como máximo 249 caracteres, y el mismo límite se aplica a los nombres de los tópicos de reintentos. Kafka no admite dos tópicos cuyos nombres solo difieren en `.` y `_`.

Un mensaje cuenta como publicado cuando lo tienen todas las réplicas sincronizadas (in-sync). Con un factor de replicación de 3 y `min.insync.replicas=2` en el clúster, perder un servidor no hace perder ningún mensaje. La publicación se interrumpe durante algunos segundos, hasta que Kafka elige otro líder. Cuando se pierde la conexión, incluso al arrancar, los consumidores siguen intentando conectarse y el resto del servicio sigue funcionando. El servicio solo se detiene si el clúster rechaza a los consumidores al arrancar. Las causas posibles son las credenciales, un permiso, el certificado o un tópico que falta con `KAFKA_MANUAL_TOPICS`.

Diferencias con Valkey Streams:

- **La retención de Kafka decide cuánto puede atrasarse un grupo** (`retention.ms`, 7 días por defecto). Esto también se aplica a los mensajes que esperan otro intento. Lo que Kafka elimina antes de que el grupo lo lea se pierde. La pérdida se registra como error cuando el grupo llega a ese punto.
- **Un grupo empieza con el mensaje más antiguo que tiene Kafka.** Lo mismo ocurre con un grupo que estuvo detenido más tiempo que `offsets.retention.minutes` (7 días por defecto), porque Kafka olvida la posición del grupo. El inbox omite los mensajes que recuerda, así que mantén la retención del inbox por encima de la retención de los tópicos.
- **Las particiones limitan cuántas réplicas pueden compartir un tópico.** Con más réplicas que particiones, algunas réplicas quedan inactivas. `KAFKA_CONCURRENCY` también se aplica dentro de una partición, así que unas pocas particiones son suficientes.
- **Un mensaje lento retiene a su réplica** después de otros `KAFKA_PREFETCH` mensajes, porque Kafka solo registra hasta qué punto se terminó una partición. Si el proceso muere en ese momento, los mensajes posteriores al lento se vuelven a entregar, incluidos los que ya se procesaron. Usa [el inbox](#consumir).
- **Las particiones se vuelven a repartir cuando llegan o se van réplicas.** Una réplica que se detiene de forma ordenada cede sus particiones de inmediato. Una réplica que muere retiene sus mensajes de 20 a 30 segundos. Mientras esto ocurre, un mensaje que tarda más de 20 segundos puede entregarse también a otra réplica.
- **`Requeue` y `Discard` son un único paso atómico.** Usan una transacción de Kafka de hasta 500 mensajes muertos. Dos llamadas a `Requeue` con el mismo mensaje lo envían una sola vez, incluso si el proceso muere. Un mensaje reprocesado espera detrás de los mensajes que esperan otro intento, así que llega dentro de `KAFKA_RETRY_DELAY`.
- **Los mensajes muertos eliminados quedan en el disco por un tiempo.** Ya no se listan, pero Kafka borra su contenido solo cuando compacta el tópico, un día o más después. La primera consulta de los mensajes muertos de un tópico los lee todos, para saber cuáles quedan. Las consultas siguientes solo leen lo nuevo, y cualquier página tarda lo mismo.

**Mensajes grandes.** Por defecto, Kafka acepta mensajes de alrededor de 1 MB. Para mensajes más grandes, aumenta `max.message.bytes` en el tópico y agrega `kafkadovela.WithClientOptions(kgo.ProducerBatchMaxBytes(n))`. Los tópicos de reintentos y de mensajes muertos aceptan hasta 16 MiB. Mantén los mensajes por debajo de ese tamaño. De lo contrario, un mensaje que falla no puede moverse y retiene su partición.

Los mensajes de otros productores también funcionan. El valor del registro es el payload, y los encabezados del registro son los encabezados del mensaje. Define un encabezado `dovela.id` único. Sin él, el ID es la posición del mensaje en Kafka (`topic/partition/offset`), que es la misma en cada entrega. Los demás encabezados que empiezan con `dovela.` están reservados.

Permisos, con `KAFKA_PREFIX=prod.`. Una cuenta que consume, reintenta y gestiona los mensajes muertos necesita las siguientes ACL:

```sh
kafka-acls.sh … --add --allow-principal User:billing --operation Read --operation Write --operation Describe --operation Create --topic prod. --resource-pattern-type prefixed
kafka-acls.sh … --add --allow-principal User:billing --operation Read --group prod.billing
kafka-acls.sh … --add --allow-principal User:billing --operation Write --operation Describe --transactional-id prod.dovela.dead. --resource-pattern-type prefixed
```

Una cuenta que solo publica necesita `Write`, `Describe` y `Create` sobre sus propios tópicos, indicados por sus nombres completos. Con estos permisos sobre todo el prefijo, también podría escribir en los tópicos de reintentos y de mensajes muertos. [Firma los mensajes](#firmar-mensajes) si otros pueden escribir en los tópicos.

Sin `Create`, define `KAFKA_MANUAL_TOPICS=true` y crea los tópicos de antemano. El tópico de mensajes muertos necesita exactamente una partición y compactación:

```sh
kafka-topics.sh … --create --topic books.sold --partitions 12
kafka-topics.sh … --create --topic dovela.retry.billing.books.sold --partitions 12 --config max.message.bytes=16777216
kafka-topics.sh … --create --topic dovela.dead.books.sold --partitions 1 --config cleanup.policy=compact --config max.message.bytes=16777216 --config min.cleanable.dirty.ratio=0.1 --config segment.ms=86400000
```

### La página de mensajes muertos

La interfaz de la documentación puede mostrar los mensajes muertos y reprocesarlos o eliminarlos. La página está en `DOCS_PREFIX/dead-letters` (**Mensajes muertos** en el menú):

```go
svc.Use(dovela.WithDeadLetters(messaging.DeadLetterConsole(broker, "books.sold", "orders.paid")))
```

`messaging.DeadLetterConsole` adapta cualquier `messaging.DeadLetterQueue`. Solo muestra los tópicos que le pasas, y la página no puede leer ni modificar ningún otro tópico. Para cada tópico, la página muestra la cantidad, el límite y la antigüedad del mensaje muerto más antiguo. Para el tópico elegido, muestra 25 mensajes muertos por página, con el grupo, los intentos, el error, el ID del mensaje, la clave, los encabezados y el payload. La página muestra los primeros 8 KiB del payload. Un payload JSON que cabe en ese límite se muestra indentado. Los encabezados y los campos largos también se recortan. La página lee los mensajes completos del broker, así que una página de mensajes muy grandes ocupa esa misma cantidad de memoria. Cada llamada al broker tiene un límite de 5 segundos. Los operadores seleccionan algunos mensajes muertos y los **reprocesan** o **descartan**, después de una confirmación. Un mensaje muerto cuyo ID ocupa más de 64 bytes se muestra, pero no se puede seleccionar. Otras implementaciones de administración pueden implementar `dovela.DeadLetterAdmin` directamente.

El acceso a la página depende de `DOCS_DEAD_LETTER_ROLES`. Cuando está definida, solo ven la página los lectores del inicio de sesión único (SSO) que tienen uno de los roles. Los demás lectores reciben `403`, y también una sesión abierta con la clave de acceso compartida. Cuando no está definida, cualquier lector de la documentación puede usar la página, así que defínela donde el inicio de sesión único esté activado. Cada reprocesamiento o descarte, incluido cada intento rechazado, se registra como `docs.dead_letters_requeue` o `docs.dead_letters_discard`, con el tópico y la cantidad (consulta [Autenticación](AUTHENTICATION.md#iniciar-sesión-en-la-documentación)). Cada acción procesa como máximo 50 mensajes.

### Métricas

Para informar métricas con `oteldovela` (consulta [Trazas y métricas](OBSERVABILITY.md)), conéctalo de esta forma:

```go
relay := messaging.NewRelay(store, broker, c.Outbox, messaging.WithRelayLogger(svc.Logger), messaging.WithRelayHooks(tel.RelayHooks()))
consumer, err := messaging.NewConsumer(broker, "billing", routes, messaging.WithInbox(store), messaging.WithConsumerHooks(tel.ConsumerHooks()))
err = tel.ObserveOutbox(store)
err = tel.ObserveDeadLetters(broker, "books.sold")
```

| Métrica (nombre en Prometheus) | |
|---|---|
| `dovela_messaging_relayed_total{messaging_destination_name, outcome}` | Mensajes que procesó el relay, por resultado: `published`, `retry`, `set_aside`. Configura una alerta ante cualquier `set_aside`. |
| `dovela_messaging_handled_total{messaging_destination_name, outcome}` y `dovela_messaging_handle_duration_seconds` | Entregas que procesó un consumidor, y cuánto tardaron, por resultado: `acknowledged`, `duplicate`, `retry`, `rejected`. |
| `dovela_messaging_outbox_pending`, `dovela_messaging_outbox_failed`, `dovela_messaging_outbox_oldest_age_seconds` | Los mensajes pendientes del outbox. Si la antigüedad del mensaje pendiente más antiguo no deja de crecer, el relay no está publicando. |
| `dovela_messaging_dead_letters{messaging_destination_name}`, `…_oldest_age_seconds`, `…_limit` | Los mensajes muertos de cada tópico. |
| `dovela_messaging_dead_letters_added_total{messaging_destination_name, messaging_consumer_group_name}` | Mensajes movidos a los mensajes muertos. Configura la alerta según la tasa, no solo según el total. |
| `dovela_messaging_dead_letters_removed_total{messaging_destination_name, reason}` | Mensajes muertos que salieron, por motivo: `requeued`, `discarded`, `expired`, `dropped`. Configura una alerta ante cualquier `dropped`, porque esos mensajes se pierden. |

Cuando las trazas están activadas, `tel.ConsumerHooks()` también crea un span llamado `process <topic>` para cada ejecución de una ruta con función (`Route.Handle`). El span sigue el `traceparent` del mensaje. Las operaciones reciben los mismos spans que cualquier solicitud. Los hooks están vacíos mientras las métricas y las trazas están desactivadas.

Los indicadores (gauges) se leen en cada scrape, en menos de un segundo. Cuando la base de datos o el broker no responden, sus series faltan en ese scrape, y se registra una advertencia como mucho una vez cada cinco minutos. Cada réplica informa del mismo outbox y de los mismos mensajes muertos, así que agrégalos con `max`.

### Escribir otro broker

Para usar otro broker, implementa `messaging.Publisher` (`Publish(ctx, msgs...)`) y `messaging.Subscriber`. El suscriptor debe comportarse así:

- `Subscribe(ctx, group, topics, handler)` bloquea hasta que termina `ctx`.
- Confirma un mensaje cuando el handler devuelve nil.
- Vuelve a entregar el mensaje, con `Delivery.Attempt` incrementado, cuando el handler devuelve un error.
- Se rinde con el mensaje cuando `messaging.IsPermanent(err)` es verdadero.

Cuando `Publish` acepta algunos mensajes y rechaza otros, devuelve un `*messaging.PublishError`, para que el relay reintente solo los rechazados. Envuelve con `messaging.Permanent` un rechazo que otro intento no puede resolver. Para que funcionen las herramientas y las métricas de mensajes muertos, implementa también `messaging.DeadLetterQueue` y `messaging.HookedBroker`. El outbox, el relay, el consumidor y el inbox no necesitan cambios.

## Seguridad

- **gRPC.** gRPC requiere TLS en producción, mediante los archivos de certificado o `grpcdovela.WithTLSConfig`. `Setup` no arranca sin uno de ellos. La alternativa es `GRPC_PLAINTEXT=true` detrás de un proxy o una malla de servicios que termine TLS. Fuera de desarrollo, la reflexión está desactivada salvo con `GRPC_REFLECTION=true`. Usa `GRPC_CLIENT_CA_FILE` para aceptar solo clientes que presenten un certificado.
- **Trabajo antes de la autenticación.** Una solicitud se decodifica antes de comprobar sus credenciales, de la misma forma que se lee un cuerpo HTTP. `GRPC_MAX_MESSAGE_BYTES` y `GRPC_MAX_MESSAGE_ELEMENTS` limitan ese trabajo en cada llamada. Solo unas pocas llamadas se decodifican y convierten a la vez. Su cantidad es la que cabe en `GRPC_DECODE_MEMORY_BYTES` (256 MiB) con el límite de elementos para cada una. Nunca supera la cantidad de CPU, o 4 en equipos con menos CPU. Una solicitud conserva su lugar hasta que se convierte. La excepción es un interceptor agregado con `WithServerOptions` que se ejecuta entre medio, porque en ese caso el interceptor retiene la solicitud decodificada. Una solicitud que el decodificador de protobuf no puede manejar recibe `INVALID_ARGUMENT` y nunca detiene el servidor. `GRPC_READ_TIMEOUT` termina las llamadas que nunca terminan de enviar su mensaje. Estas llamadas no ocupan lugar mientras se leen.
- **Credenciales por gRPC.** Las credenciales vienen de los metadatos (`authorization`, el encabezado de la clave de API). Se comprueban exactamente igual que por HTTP.
- **Dirección del cliente.** El límite por IP usa la dirección del par. Detrás de un proxy, agrega el proxy a `HTTP_TRUSTED_PROXIES` para que su encabezado `x-forwarded-for` identifique al cliente. De lo contrario, todos los clientes comparten el límite del proxy. Un par en un socket Unix cuenta como `127.0.0.1`.
- **Mensajes.** Los mensajes no llevan credenciales. Da a cada consumidor su propia clave de API, una que no use ningún cliente HTTP. Una clave con nombre (`API_KEYS_NAMED`) aparece como `apikey:<name>` en los logs, el log de auditoría y los límites de solicitudes. Con su propia clave, el tráfico del consumidor tiene su propio límite por llamante, y la clave puede revocarse por separado. Un consumidor puede usar un token de acceso en lugar de una clave de API. Registra el consumidor como cliente en tu proveedor de identidad y asigna a `Route.Credentials` el método `Credentials` de `oidcdovela.NewTokenSource` (consulta [Autenticación](AUTHENTICATION.md#tokens-para-las-llamadas-del-propio-servicio)). El sujeto del token identifica entonces al consumidor de la misma manera. El broker forma parte de tu perímetro de confianza. Cualquiera que pueda escribir en un stream, un exchange o un tópico de Kafka puede iniciar las operaciones enrutadas desde él. Protege el broker con credenciales y TLS (`rediss://`, `amqps://`, `KAFKA_TLS`). Además, firma los mensajes (`MESSAGING_SIGNING_KEYS`, consulta [Firmar mensajes](#firmar-mensajes)), para que los consumidores rechacen los mensajes que no se produjeron con la clave.
- **Payloads.** Los payloads se validan como cualquier cuerpo de solicitud. Un mensaje que no pasa la validación va a los mensajes muertos. No se reintenta de forma indefinida.
