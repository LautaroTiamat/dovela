# Observabilidad: logs, salud, trazas y métricas

[English](../OBSERVABILITY.md) · **Español**

Todo servicio de Dovela escribe logs estructurados y responde a las sondas de salud sin configuración adicional. El framework también registra la estructura de cada solicitud. Esto incluye el endpoint, el handler, cada llamada a un puerto con su capa y cada sentencia SQL. El paquete `contrib/oteldovela` exporta esta información con [OpenTelemetry](https://opentelemetry.io), para que las trazas y las métricas lleguen al backend que uses. Las trazas y las métricas son opcionales y están desactivadas por defecto.

- [Logs](#logs)
- [Salud y disponibilidad](#salud-y-disponibilidad)
- [Activar trazas y métricas](#activar-trazas-y-métricas)
- [Qué se exporta](#qué-se-exporta)
- [Qué nunca se exporta](#qué-nunca-se-exporta)
- [Variables](#variables)
- [Recetas](#recetas)
- [Tu propio exportador](#tu-propio-exportador)
- [Log de auditoría](#log-de-auditoría)

## Logs

Dovela escribe sus logs con `log/slog`. `dovela.Run` crea el logger a partir de la configuración de abajo. El logger escribe en la salida estándar, se convierte en el logger por defecto de `slog` y se pasa a la función de arranque como `svc.Logger`. Si no usas `Run`, crea el logger con `settings.Logger(w)` y pásalo con `dovela.WithLogger(l)`. Un servidor sin `WithLogger` usa `slog.Default()`.

| Variable | Campo de `dovela.Settings` | Valor por defecto | |
|---|---|---|---|
| `LOG_LEVEL` | `Log.Level` | `info` | El nivel más bajo que se escribe: `debug`, `info`, `warn` o `error`. `debug` no está permitido en producción. |
| `LOG_FORMAT` | `Log.Format` | `json` | `json` (un objeto JSON por línea) o `text` (pares `key=value`). |
| `AUDIT_LOG` | `Log.Audit` | `false` | Activa el [log de auditoría](#log-de-auditoría). |
| `AUDIT_USER_AGENT` | `Log.AuditUserAgent` | `false` | Agrega el `User-Agent` del cliente a los registros de auditoría (`user_agent`). |

Cada registro incluye `service` (`APP_NAME`, cuando está definido), `version` (`APP_VERSION`, `dev` por defecto) y `env` (`APP_ENV`). Mientras las [trazas](#activar-trazas-y-métricas) están activas, los registros escritos durante una solicitud también incluyen `trace_id` y `span_id`.

El framework nunca escribe en el log cuerpos de solicitudes o respuestas, encabezados, query strings, claves de API ni tokens. La única excepción es el `User-Agent` en los registros de auditoría, y solo con `AUDIT_USER_AGENT=true`.

### El log de acceso

Se escribe un registro por cada solicitud cuando termina su respuesta. El registro tiene el mensaje `request`:

```json
{"time":"2026-12-15T10:04:05.123Z","level":"INFO","msg":"request","service":"shop","version":"1.4.2","env":"production",
 "method":"GET","path":"/api/v1/books/42","route":"books.get","status":200,"bytes":312,"duration_ms":3.214,
 "ip":"203.0.113.7","request_id":"8f2c…","auth":"apikey","subject":"apikey:billing"}
```

| Campo | |
|---|---|
| `method`, `path` | El método HTTP y la ruta (path), sin la query string. |
| `route` | El ID del endpoint (`books.get`). Está vacío cuando ninguna ruta coincidió. |
| `status` | El estado de la respuesta. Es `499` cuando el cliente se desconectó antes de recibir la respuesta. |
| `bytes` | El tamaño del cuerpo de la respuesta. |
| `duration_ms` | El tiempo que tardó la solicitud, en milisegundos. |
| `ip` | La dirección del cliente. Tiene en cuenta `HTTP_TRUSTED_PROXIES`. |
| `request_id` | El `X-Request-ID` de la solicitud, si tiene hasta 64 caracteres y estos son letras, dígitos, `-`, `_` o `.`. En otro caso, un ID nuevo de 24 dígitos hexadecimales. La respuesta lo devuelve en `X-Request-ID`, y los documentos de problema lo incluyen en `request_id`. |
| `auth`, `subject` | Cómo se autenticó quien llama (`apikey`, `bearer`) y quién es. No aparecen en las solicitudes anónimas. |
| `auth_error` | El motivo por el que se rechazaron las credenciales (`expired API key apikey:billing`, `missing scope orders:write`…). Nunca contiene la credencial. |
| `client_cert` | El sujeto del certificado de cliente que la conexión presentó y el servidor verificó, como `CN=billing,O=Example`. Solo aparece con [certificados de cliente](CONFIGURATION.md#certificados-de-cliente). Es una identidad, como `subject`, y se recorta a 256 bytes. |
| `limit` | El límite que rechazó la solicitud con `429`, cuando el servidor usa `HTTP_MAX_IN_FLIGHT_PER_CLIENT`, `//dovela:ratelimit` o `dovela.WithCallerRateLimits`: `ip` y `caller` para los límites del servidor, `endpoint_ip` y `endpoint_caller` para los del endpoint, e `in_flight` para `HTTP_MAX_IN_FLIGHT_PER_CLIENT`. |
| `transport` | `grpc`, `messaging` o `websocket` para las llamadas que no llegaron como una solicitud HTTP ([Transportes](TRANSPORTS.md), [WebSockets](REALTIME.md#websockets)). No aparece en HTTP. |
| `events`, `stream_end`, `messages` | Para [streams de eventos y WebSockets](REALTIME.md#logs-métricas-y-herramientas): los eventos enviados, el motivo por el que terminó el stream y los mensajes recibidos. |

El nivel del registro indica cómo terminó la solicitud:

- `INFO`: las solicitudes exitosas, las redirecciones y `499`. Un `499` significa que el cliente se desconectó, lo cual no es un problema de la solicitud.
- `WARN`: las respuestas `4xx`, y las respuestas `501` de un error `fault.NotImplemented` (una operación que el despliegue no ofrece). También incluye tres tipos de respuesta `503`. Son las solicitudes descartadas por carga (`overloaded`), las solicitudes rechazadas por un circuit breaker abierto (`dependency_unavailable`) y los tokens que no se pueden verificar mientras el proveedor de identidad no está disponible (`auth_unavailable`). Estas respuestas son esperables mientras dura la situación.
- `ERROR`: cualquier otro `5xx`, incluido un `501` que un handler escribe por su cuenta.

Con `LOG_LEVEL=warn`, las solicitudes exitosas no se registran. Las sondas de salud (`/healthz`, `/readyz`) y las simulaciones de la documentación nunca se registran.

**Tus propios campos.** `dovela.LogAttrs` agrega campos al registro de la solicitud actual. Aparecen después de los campos de la tabla:

```go
// ListOrders lists the orders of a tenant.
func (h *OrderHandler) ListOrders(ctx context.Context, in ListOrdersInput) ([]Order, error) {
	orders, err := h.orders.List(ctx, in.Tenant)
	if err != nil {
		return nil, err
	}
	dovela.LogAttrs(ctx, slog.String("tenant", in.Tenant), slog.Int("orders", len(orders)))
	return orders, nil
}
```

El registro de esa solicitud termina con `"tenant":"acme","orders":42`. Se aplican estas reglas:

- Una solicitud conserva como máximo 16 campos, en el orden en que sus claves se agregaron por primera vez. La misma clave otra vez, en mayúsculas o minúsculas, reemplaza su valor.
- Una clave tiene de 1 a 64 caracteres, que son letras, dígitos, `_`, `.` o `-`. No puede ser un campo que escriben Dovela, `log/slog` o `Settings.Logger`: los campos de la tabla, `time`, `level`, `msg`, `source`, `error`, `code`, `limit`, `trace_id`, `span_id`, `service`, `version` y `env`. Tampoco puede ser `timestamp`, `severity` ni `message`, que son los nombres que los recolectores de logs dan a la hora, al nivel y al mensaje. Estos nombres se rechazan en todas las formas de escribirlos que los almacenes de logs tratan como el mismo campo: en mayúsculas o minúsculas, y con o sin `_`, `-` y `.` (`requestId`, `Request-ID`, `request.id`). También se rechaza una clave que empieza con uno de estos nombres y un punto (`status.code`). Por lo tanto, un handler no puede cambiar lo que el registro dice del estado, de quien llama ni de la dirección.
- Un valor es un texto, un número, un booleano, una duración o una fecha y hora. Un texto se corta a 256 bytes. Un `slog.LogValuer` se resuelve primero. Los grupos y los demás valores se omiten.
- Un campo que incumple una regla se omite. La primera vez que esto ocurre en un proceso, un registro `DEBUG` nombra la clave y el motivo, nunca el valor.

La función no hace nada fuera de una solicitud, y se puede llamar desde varias goroutines de una solicitud. Cada mensaje de un WebSocket es una solicitud propia, con sus propios campos. Los campos llegan solo al log de acceso. Los observadores, las trazas, las métricas y el registro de auditoría no los reciben. No agregues credenciales, ni datos personales que tus logs no puedan conservar.

### Otros registros

| Mensaje | Nivel | |
|---|---|---|
| `dovela: request failed` | `ERROR` | Una respuesta `5xx`, con `route`, `status`, `error` y `request_id`. El campo `error` contiene la causa interna, que el cliente nunca ve. Los errores `overloaded`, `dependency_unavailable` y `auth_unavailable` se registran en su lugar como `dovela: request refused`, en nivel `DEBUG`. |
| `dovela: operation not offered` | `DEBUG` | Un error `fault.NotImplemented` (`501`), con `route`, `code`, `error` (la causa, si el fault envuelve una) y `request_id`. |
| `dovela: error extensions left out` | `DEBUG` | Un error cuyas [extensiones](CONVENTIONS.md#extensiones-de-error) no cumplían las reglas, con `code`, `names` y `request_id`. |
| `dovela: panic` | `ERROR` | Un handler entró en pánico. El registro incluye `panic`, `request_id`, `route` y `stack`. El cliente recibe `500 internal_error`. |
| `dovela: client canceled the request` | `DEBUG` | El cliente se desconectó antes de que se pudiera enviar una respuesta de error. |
| `dovela: readiness check failed` | `WARN` | Falló una [comprobación de disponibilidad](#salud-y-disponibilidad). El registro incluye `check` y `error`. |
| `dovela: listening`, `dovela: shutting down` | `INFO` | El servidor arrancó (`addr`, `tls`, `app`, `endpoints`) o se está deteniendo. |
| `dovela: memory guard on` | `INFO` | El [control de memoria](RESILIENCE.md#memoria) al arrancar, con el límite y los topes que eligió. |
| `docs action` | `INFO` | Una acción en la interfaz de documentación (inicio de sesión, envío, simulación…) mientras el log de auditoría está desactivado. Cuando el log de auditoría está activo, la acción se escribe en su lugar como un [registro de auditoría](#log-de-auditoría). |

Al arrancar, el framework también advierte sobre configuraciones permitidas pero riesgosas, como producción sin TLS ni un proxy de confianza. Las integraciones empiezan sus mensajes con su nombre (`oteldovela:`, `live:`).

## Salud y disponibilidad

Todo servidor responde a dos sondas. Se atienden antes que las rutas de la aplicación, y la regla [DOV112](RULES.md) rechaza rutas en estos paths:

| Solicitud | Respuesta |
|---|---|
| `GET /healthz` | Vida (liveness). Devuelve `200` con `{"status":"ok"}` mientras el proceso atiende solicitudes. No comprueba nada más. |
| `GET /readyz` | Disponibilidad (readiness). Ejecuta las comprobaciones y devuelve `200` con `{"status":"ok","checks":[{"name":"database","status":"ok"}]}`. Si una comprobación falla, devuelve `503` con `"status":"unavailable"`, y cada comprobación fallida muestra `"failed"`. Sin comprobaciones, devuelve `{"status":"ok"}`. |

- Las sondas no necesitan credenciales y responden a cualquier `Host`, incluso cuando `HTTP_ALLOWED_HOSTS` está definida. No tienen límite de solicitudes (rate limit), y ni `HTTP_MAX_IN_FLIGHT` ni el control de memoria las frenan. Así se evita que el orquestador reinicie un servicio ocupado pero sano. Las sondas no se registran en el log, no se trazan y no se auditan.
- `/readyz` informa los nombres de las comprobaciones que fallaron, pero nunca sus errores. Los errores se escriben en el log.
- Las comprobaciones se ejecutan a la vez, y cada una tiene hasta 3 segundos (`HTTP_READY_TIMEOUT`). Este tiempo debe ser menor que `HTTP_WRITE_TIMEOUT`, porque después ya no se puede escribir la respuesta de `/readyz`. Una comprobación falla si entra en pánico o si no terminó en ese tiempo. Esto puede ocurrir, por ejemplo, con un driver que espera a un servidor que dejó de responder. El servidor no espera a esa comprobación y no la vuelve a iniciar hasta que termine. Los resultados se reutilizan durante 1 segundo (`HTTP_READY_CACHE`). Las solicitudes que llegan mientras se ejecutan las comprobaciones esperan a esa ejecución. Por eso, las sondas frecuentes no pueden sobrecargar una base de datos. Las sondas no necesitan credenciales, así que este tiempo no puede ser menor que 100 ms.
- Con [certificados de cliente](CONFIGURATION.md#certificados-de-cliente), `GET` y `HEAD` en ambas sondas se responden sin certificado.
- `Server.Ready(ctx)` ejecuta las mismas comprobaciones para un transporte que tiene su propio protocolo de salud, como el [servicio de salud de gRPC](TRANSPORTS.md). Comparte una ejecución en curso, pero nunca reutiliza un resultado anterior.

Agrega una comprobación con `dovela.WithHealthCheck(name, fn)`. `gormdovela.Setup` y `sqldovela.Setup` agregan una comprobación `database`. `oidcdovela` agrega una comprobación `oidc`, que falla hasta que se cargan las claves del proveedor. El siguiente ejemplo agrega una comprobación propia:

```go
svc.Use(dovela.WithHealthCheck("pricing", func(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://pricing:8080/healthz", nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("pricing answered %d", res.StatusCode)
	}
	return nil
}))
```

Una comprobación que falla saca a la réplica de servicio para todos los endpoints. Comprueba solo aquello sin lo cual el servicio no puede funcionar. Para una dependencia que solo usan algunos endpoints, un [circuit breaker](RESILIENCE.md) es una mejor opción.

En Kubernetes:

```yaml
livenessProbe:
  httpGet: { path: /healthz, port: 8080 }
readinessProbe:
  httpGet: { path: /readyz, port: 8080 }
  periodSeconds: 5
```

Algunos contenedores no tienen shell ni curl para un health check. En ese caso, el binario creado con `dovela.Run` puede sondearse a sí mismo. El comando `/app/api healthcheck` termina con 0 cuando `/healthz` devuelve `200` en 3 segundos como máximo. Usa el puerto definido en `HTTP_PORT`, y usa HTTPS cuando `HTTP_TLS_CERT_FILE` está definida. Consulta [Qué hace Run](CONFIGURATION.md#qué-hace-run).

## Activar trazas y métricas

```sh
go get github.com/LautaroTiamat/dovela/contrib/oteldovela
```

Agrega esta configuración a la tuya. Luego llama primero a `Setup` en la función de arranque, para que los logs que se escriban después incluyan el ID de traza:

```go
type Config struct {
	dovela.Settings
	DB        sqlserver.Settings
	Pool      gormdovela.Settings
	Telemetry oteldovela.Settings // OTEL_TRACES_EXPORTER, OTEL_METRICS_EXPORTER…
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	tel, err := oteldovela.Setup(svc, c.Telemetry)
	if err != nil {
		return nil, err
	}
	db, err := gormdovela.Setup(svc, c.DB.Dialector(c.Name), c.Pool)
	if err != nil {
		return nil, err
	}
	if sqlDB, err := db.DB(); err == nil {
		_ = tel.ObservePool("main", sqlDB) // métricas del pool; no hace nada mientras las métricas están apagadas
	}
	return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
}
```

Después elige los exportadores con variables de entorno. No necesitas regenerar código. El código generado ya abre un span alrededor de cada handler y de cada llamada a un puerto.

```sh
OTEL_TRACES_EXPORTER=otlp                              # trazas por OTLP
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector:4318 # hacia dónde
OTEL_METRICS_EXPORTER=prometheus                       # métricas en :9464/metrics
```

Cuando ambos exportadores están en `none` (el valor por defecto), `Setup` no hace nada. Devuelve un `*Telemetry` cuyos métodos no hacen nada, y una solicitud cuesta lo mismo que antes. En otro caso, `Setup` hace lo siguiente:

- Arranca los exportadores, con el nombre, la versión y el entorno del servicio como atributos del recurso, y registra `oteldovela: telemetry on`.
- Registra un observador para cada solicitud (`dovela.WithObserver`).
- Agrega `trace_id` y `span_id` a `svc.Logger` mientras las trazas están activas.
- Define los proveedores y el propagador globales de OpenTelemetry. Así, las bibliotecas que los usan, como un cliente HTTP instrumentado, se suman a las trazas. El propagador escribe los formatos de `OTEL_PROPAGATORS` (consulta [otros formatos de traza](#otros-formatos-de-traza)).
- Envía los datos pendientes cuando el servicio se detiene, en 5 segundos como máximo.

Para medir la mensajería, las tareas programadas y los pools de conexiones, pásalos al `*Telemetry` que devuelve `Setup`. Usa `tel.RelayHooks()`, `tel.ConsumerHooks()`, `tel.ObserveOutbox`, `tel.ObserveQueue`, `tel.ObserveDeadLetters`, `tel.ScheduleHooks()`, `tel.ObserveTasks` y `tel.ObservePool`. Las páginas de [Transportes](TRANSPORTS.md#métricas), [trabajos en segundo plano](JOBS.md#métricas) y [tareas programadas](SCHEDULING.md#logs-trazas-y-métricas) muestran dónde se usa cada uno.

## Qué se exporta

Los nombres siguen las convenciones semánticas de OpenTelemetry. Por eso, los dashboards creados para esas convenciones funcionan sin cambios.

### Trazas

Cada solicitud produce una traza:

```
GET /api/v1/books/{id}            server   http.route, http.response.status_code, dovela.endpoint, dovela.request_id
└─ BookHandler.Get                internal dovela.layer=inbound
   └─ Catalog.Get                 internal dovela.layer=application
      └─ BookRepository.Get       internal dovela.layer=outbound
         └─ SELECT books          client   db.system.name, db.operation.name, db.collection.name, db.query.text
```

| Span | Tipo | Nombre | Atributos |
|---|---|---|---|
| Solicitud | server | El método y la ruta (`GET /api/v1/books/{id}`). Solo el método cuando ninguna ruta coincidió. | `http.request.method` (`_OTHER` para métodos desconocidos), `url.path` (salvo con `OTEL_DOVELA_OMIT_URL_PATH=true`), `url.scheme`, `http.route`, `http.response.status_code`, `dovela.endpoint`, `dovela.request_id`, `dovela.error.code`, `error.type` (con `5xx`), `dovela.transport`. Los streams también tienen `dovela.stream.end`, `dovela.stream.events` y `dovela.stream.messages`. |
| Handler o llamada a un puerto | internal | El componente (`BookRepository.Get`) | `dovela.layer`, `code.function.name`, `dovela.error.code`, `error.type`, y los atributos definidos con `Span.Set` |
| Sentencia SQL | client | La operación y las tablas (`SELECT books`) | `db.system.name` (`microsoft.sql_server`, `postgresql`, `mysql`, `sqlite`, `other_sql`), `db.operation.name`, `db.collection.name` (la primera tabla), `db.query.text`, `db.response.returned_rows` (para `SELECT`), `error.type=database_error` |
| Mensaje consumido, con `ConsumerHooks` | consumer | `process <topic>` | `messaging.destination.name`, `messaging.operation.type=process`, `messaging.message.id`, `dovela.messaging.attempt`, `outcome` |
| Ejecución de una tarea programada, con `ScheduleHooks` | internal | `schedule <task>`, en una traza aparte | `dovela.task`, `dovela.task.trigger`, `dovela.task.run_id`, `dovela.task.attempt`, `outcome` |

- El span de servidor continúa la traza de quien llama cuando la solicitud tiene un encabezado de traza en un formato que figura en `OTEL_PROPAGATORS` (por defecto, el encabezado W3C `traceparent`). Un mensaje consumido continúa la traza indicada en su encabezado `traceparent`.
- Un error de dominio (`book_not_found`) es un resultado esperado. El span recibe `dovela.error.code`, pero no se marca como fallido. Los errores inesperados, los timeouts y las fallas `5xx` se marcan como fallidos, con `error.type`. Un `501` marca como fallido el span de la solicitud, como exigen las convenciones HTTP, pero no los spans del handler y de los puertos. Si una funcionalidad está desactivada a propósito, deja `http.response.status_code=501` fuera de las alertas de solicitudes fallidas. Un mensaje consumido se marca como fallido salvo que se haya confirmado (acknowledged). Una ejecución de tarea se marca como fallida salvo que haya tenido éxito.
- Cuando un circuit breaker cambia de estado, agrega el evento `circuit_breaker.state_change` al span de la llamada que provocó el cambio.
- Para crear tus propios spans, llama a `ctx, span := trace.Start(ctx, trace.LayerDomain, "Pricing.Quote")` del paquete `github.com/LautaroTiamat/dovela/trace`. Luego llama a `span.Set(key, value)` para agregar un atributo, y a `span.End(err)` para terminar el span. Los valores de los atributos se formatean con `fmt` y se recortan a 512 bytes. Cuando nada registra los spans, cada uno cuesta una sola búsqueda en el contexto.
- Las sondas de salud, la documentación y las simulaciones no se trazan.
- Las llamadas desde otro transporte, como gRPC o mensajería, se trazan y se miden como las solicitudes HTTP (consulta [Transportes](TRANSPORTS.md)). Lo mismo ocurre con los mensajes de un [WebSocket](REALTIME.md#websockets). Llevan el atributo `dovela.transport` (`grpc`, `messaging`, `websocket`). Las solicitudes HTTP no tienen este atributo, así que sus series no cambian.

### Otros formatos de traza

`OTEL_PROPAGATORS` lista los formatos en los que el span de servidor lee la traza de quien llama. El valor por defecto, `tracecontext`, es el encabezado W3C `traceparent`. Otros dos valores leen los encabezados B3 de Zipkin, que envían algunos proxies y mallas de servicios:

| Valor | Lee | Escribe |
|---|---|---|
| `b3` | El encabezado `b3` y los encabezados `X-B3-*` | El encabezado `b3` |
| `b3multi` | Los mismos encabezados | `X-B3-TraceId`, `X-B3-SpanId` y `X-B3-Sampled` |

El span de servidor lee los encabezados de los formatos de la lista en cada solicitud. Los escribe el propagador global que define `Setup`: un cliente instrumentado lo usa para las llamadas que hace tu código.

- **Varios formatos.** Cuando una solicitud tiene encabezados válidos de más de un formato de la lista, gana el último formato de la lista. Con `tracecontext,b3` deciden los encabezados B3, y con `b3,tracecontext` decide el encabezado `traceparent`. Los encabezados que faltan o que no son válidos dejan en su lugar el formato anterior. Se escriben todos los formatos de la lista, y todos llevan el mismo ID de traza, el mismo ID de span y la misma decisión de muestreo. `tracestate` pertenece al contexto W3C, así que no se conserva cuando gana el contexto B3.
- **Qué se lee de B3.** Solo el ID de traza, el ID de span y si la traza está muestreada. Un ID de traza de 64 bits se completa con ceros hasta 128 bits. Los encabezados que no contienen un ID de traza y un ID de span válidos se ignoran, y la solicitud empieza una traza nueva.
- **Muestreo.** B3 le da a quien llama la misma influencia sobre el muestreo que `traceparent`, y no más. La marca de depuración (`b3: …-d`, `X-B3-Flags: 1`) se lee como muestreada, y no se reenvía como depuración. Un contexto sin decisión de muestreo se lee como no muestreado. Con las trazas activadas, lo que recibe el servicio siguiente es siempre la decisión del muestreador de este servicio. Por eso, quien llama no puede hacer que los servicios que están detrás de este registren una traza que este descartó. Con solo las métricas activadas, este servicio no tiene muestreador: los ID y la decisión de muestreo de quien llama pasan sin cambios, igual que con `traceparent`. Sin una traza, no se escribe ningún encabezado B3.
- **Otros transportes.** Los encabezados B3 que llegan como metadatos de gRPC se leen de la misma manera. La traza de un mensaje se lee siempre de su encabezado W3C `traceparent`, sin importar lo que diga `OTEL_PROPAGATORS`. Por eso, con las trazas activadas, una ruta a una función (`Route.Handle`) de un consumidor con `ConsumerHooks` continúa la traza de su mensaje, sin importar lo que contenga la lista. Una ruta a una operación la continúa solo cuando `tracecontext` está en la lista, porque la operación lee el encabezado como cualquier solicitud. Con `OTEL_PROPAGATORS=b3` solo, esa operación empieza una traza nueva.
- **Navegadores.** Una página de otro origen no puede enviar `traceparent` ni los encabezados B3, porque Dovela no los incluye entre los encabezados que permite CORS.

Para cualquier otro formato, como AWS X-Ray, Jaeger u OpenTracing, agrega un propagador en código. `Settings.ExtraPropagators` acepta cualquier `propagation.TextMapPropagator` de OpenTelemetry: el de otro módulo, o uno que hayas escrito. Ninguna variable de entorno llena este campo.

```go
// own es el propagador del otro formato.
c.Telemetry.ExtraPropagators = append(c.Telemetry.ExtraPropagators, own)
tel, err := oteldovela.Setup(svc, c.Telemetry)
```

Los propagadores adicionales van después de los de `OTEL_PROPAGATORS`. Por eso ganan sobre ellos, y también se aplican con `OTEL_PROPAGATORS=none`. Las entradas nil y los punteros nil se ignoran. Un panic en un propagador adicional no detiene la solicitud. La llamada continúa sin ese formato, y un error en el log indica el tipo del propagador, como máximo una vez por minuto. El error nunca incluye valores de encabezados. Dovela no revisa lo que lee o escribe un propagador adicional. Trátalo con el mismo cuidado que a `baggage`: un propagador que reenvía datos de quien llama (`uberctx-*`, `ot-baggage-*`) envía esos datos a todos los servicios que llama tu código.

### Métricas

| Métrica | Tipo | Unidad | Atributos | Se registra |
|---|---|---|---|---|
| `http.server.request.duration` | histograma | `s` | `http.request.method`, `http.route`, `http.response.status_code`, `dovela.error.code`, `error.type`, `dovela.transport` | Para cada solicitud. No para los [streams de eventos](REALTIME.md) ni las conexiones WebSocket, porque su duración es el tiempo que el cliente se quedó conectado. |
| `http.server.active_requests` | contador up-down | `{request}` | `http.request.method` | Solicitudes en curso, incluidos los streams abiertos. |
| `dovela.operation.duration` | histograma | `s` | `dovela.layer`, `dovela.component`, `dovela.error.code`, `error.type` | Para cada handler y cada llamada a un puerto. |
| `db.client.operation.duration` | histograma | `s` | `db.system.name`, `db.operation.name`, `db.collection.name`, `error.type` | Para cada sentencia SQL. |
| `dovela.circuit.transitions` | contador | `{transition}` | `dovela.port`, `dovela.circuit.from`, `dovela.circuit.state` | Cuando un [circuit breaker](RESILIENCE.md) cambia de estado. |
| `dovela.stream.open` | contador up-down | `{stream}` | `http.route` | Streams de eventos y WebSockets abiertos. |
| `dovela.stream.ended` | contador | `{stream}` | `http.route`, `dovela.stream.end` (el [motivo](REALTIME.md#cómo-termina-un-stream)) | Cuando termina un stream. |
| `dovela.stream.events` | contador | `{event}` | `http.route` | Los eventos que envió un stream, contados cuando el stream termina. |
| `dovela.stream.messages` | contador | `{message}` | `http.route` | Los mensajes que recibió un WebSocket, contados cuando termina. |
| `dovela.memory.limit` | gauge | `By` | | La memoria que puede usar el proceso. Es el límite de su contenedor, o `MEMORY_LIMIT`. |
| `dovela.memory.used` | gauge | `By` | | La memoria en uso en la última comprobación, según la mide el contenedor. |
| `dovela.memory.pressure` | gauge | | | `1` mientras la memoria en uso supera el 90 % del límite y las solicitudes nuevas reciben `503 overloaded`. `0` en otro caso. |
| `dovela.memory.bodies` | gauge | `By` | | La memoria que ocupan los cuerpos de solicitud que se están leyendo. |
| `dovela.memory.refused` | contador | `{request}` | | Solicitudes rechazadas por falta de memoria desde que arrancó el proceso. No cuenta una solicitud cuyo cliente se fue, o cuyo tiempo venció, mientras esperaba espacio, cuando el servidor puede saberlo (consulta [memoria](RESILIENCE.md#memoria)). |
| `db.client.connection.count` | contador up-down | `{connection}` | `db.client.connection.pool.name`, `db.client.connection.state` (`used`, `idle`) | Con `ObservePool(name, db)`. |
| `db.client.connection.max` | contador up-down | `{connection}` | `db.client.connection.pool.name` | La cantidad máxima de conexiones del pool (`0` significa sin límite). |
| `db.client.connection.waits` | contador | `{wait}` | `db.client.connection.pool.name` | La cantidad de veces que una consulta esperó una conexión libre. |
| `db.client.connection.wait_duration` | contador | `s` | `db.client.connection.pool.name` | El tiempo total que se pasó esperando una conexión. |
| `dovela.messaging.relayed` | contador | `{message}` | `messaging.destination.name`, `outcome` (`published`, `retry`, `set_aside`) | Con `RelayHooks`. |
| `dovela.messaging.handled` | contador | `{message}` | `messaging.destination.name`, `outcome` (`acknowledged`, `duplicate`, `retry`, `rejected`) | Con `ConsumerHooks`. |
| `dovela.messaging.handle.duration` | histograma | `s` | `messaging.destination.name`, `outcome` | Con `ConsumerHooks`. |
| `dovela.messaging.outbox.pending` | contador up-down | `{message}` | | Con `ObserveOutbox`: los mensajes que esperan ser publicados. |
| `dovela.messaging.outbox.failed` | contador up-down | `{message}` | | Los mensajes apartados, que esperan a un operador. |
| `dovela.messaging.outbox.oldest_age` | gauge | `s` | | La antigüedad del mensaje en espera más viejo (`0` si no hay ninguno). |
| `dovela.messaging.queue.pending` | contador up-down | `{message}` | | Con `ObserveQueue`: los trabajos de la [cola](JOBS.md#métricas) que están en espera o en ejecución, incluidos los demorados. |
| `dovela.messaging.queue.failed` | contador up-down | `{message}` | | Los mensajes muertos de la cola. |
| `dovela.messaging.queue.oldest_age` | gauge | `s` | | Cuán atrasado está el trabajo que más tiempo esperó (`0` si no hay ninguno). |
| `dovela.messaging.dead_letters` | contador up-down | `{message}` | `messaging.destination.name` | Con `ObserveDeadLetters(q, topics...)`: los mensajes muertos de cada tema. |
| `dovela.messaging.dead_letters.oldest_age` | gauge | `s` | `messaging.destination.name` | La antigüedad del mensaje muerto más viejo (`0` si no hay ninguno). |
| `dovela.messaging.dead_letters.limit` | contador up-down | `{message}` | `messaging.destination.name` | La cantidad de mensajes muertos que el broker guarda por tema antes de descartar los más viejos (`0` significa sin límite). |
| `dovela.messaging.dead_letters.added` | contador | `{message}` | `messaging.destination.name`, `messaging.consumer.group.name` | Mensajes movidos a mensajes muertos, con un broker que los informa (`messaging.HookedBroker`). |
| `dovela.messaging.dead_letters.removed` | contador | `{message}` | `messaging.destination.name`, `reason` (`requeued`, `discarded`, `expired`, `dropped`) | Mensajes muertos que se quitaron sin procesarse, con los mismos brokers. |
| `dovela.schedule.runs` | contador | `{run}` | `dovela.task`, `outcome` (`success`, `failed`, `timeout`, `interrupted`, `lost`, `skipped`), `dovela.task.retry` | Con `ScheduleHooks`. |
| `dovela.schedule.run.duration` | histograma | `s` | `dovela.task`, `outcome` | Con `ScheduleHooks`. No se registra para las ejecuciones omitidas. |
| `dovela.schedule.last_success_age` | gauge | `s` | `dovela.task` | Con `ObserveTasks`: el tiempo desde el último éxito de la tarea. No aparece hasta que la tarea tiene éxito por primera vez. |
| `dovela.schedule.delay` | gauge | `s` | `dovela.task` | Cuán atrasada está la tarea para arrancar (`0` cuando no le toca o está en ejecución). |
| `dovela.schedule.paused` | gauge | | `dovela.task` | `1` mientras la tarea está en pausa, `0` en otro caso. |
| `go.memory.used`, `go.memory.limit`, `go.memory.allocated`, `go.memory.allocations`, `go.memory.gc.goal`, `go.goroutine.count`, `go.processor.limit`, `go.config.gogc` | runtime de Go | | | Con `Setup`. |

- Las métricas de solicitudes, `dovela.operation.duration`, `db.client.operation.duration`, `dovela.circuit.transitions` y `dovela.stream.*` vienen del observador. Se obtienen con `Setup` o con `NewObserver`. Las métricas `dovela.memory.*` y las del runtime de Go solo se obtienen con `Setup`. De ellas, `dovela.memory.limit`, `.used` y `.pressure` solo aparecen mientras el [control de memoria](RESILIENCE.md#memoria) conoce un límite.
- Los gauges del outbox, de la cola, de los mensajes muertos y de las tareas se leen en cada recolección, en 1 segundo como máximo. Cuando una lectura falla, las series no aparecen en esa recolección. Una alerta con `absent()` permite distinguir este caso de un outbox vacío. Se registra un warning como máximo una vez cada 5 minutos. Todas las réplicas leen las mismas tareas, así que agrega sus gauges con `max`. No uses `sum`.
- Cada atributo tiene un conjunto acotado de valores, porque las rutas, los componentes y los códigos de error vienen de tu código. Por eso, la cantidad de series se mantiene acotada. [Transportes](TRANSPORTS.md#métricas) explica las métricas de mensajería y sobre qué conviene alertar.

**En Prometheus**, los puntos se convierten en guiones bajos y la unidad pasa a ser un sufijo (`_seconds`, `_bytes`). Una unidad entre llaves se omite. Los contadores terminan en `_total`. Algunos ejemplos son `http_server_request_duration_seconds` (con `_bucket`, `_sum` y `_count`), `dovela_memory_used_bytes`, `dovela_memory_refused_total` y `dovela_stream_open`. Los atributos se convierten en etiquetas del mismo modo, por ejemplo `http_route` y `messaging_destination_name`.

### IDs de traza en los logs

Mientras las trazas están activas, cada registro de log escrito con un contexto que lleva un span recibe `trace_id` y `span_id`. Esto incluye los logs de acceso y de errores de Dovela, y tus propias llamadas como `logger.InfoContext(ctx, …)`. Con estos campos puedes ir de una línea de log a su traza. `oteldovela.LogHandler(h)` hace lo mismo para un `slog.Handler` propio.

El recurso incluye `service.name` (`APP_NAME`), `service.version` (`APP_VERSION`) y `deployment.environment.name` (`APP_ENV`). `OTEL_SERVICE_NAME` y `OTEL_RESOURCE_ATTRIBUTES` reemplazan estos valores.

## Qué nunca se exporta

- Los valores de los argumentos SQL y las filas que devolvió una sentencia. Las sentencias conservan sus placeholders (`@p1`, `$1`, `?`). Define `OTEL_DOVELA_SQL_TEXT=false` para quitar también el texto de la sentencia.
- Los cuerpos de solicitudes y respuestas, los encabezados, las claves de API y las direcciones de los clientes. El span de una solicitud sí incluye su path (`url.path`, recortado a 512 bytes), junto con los identificadores que contenga. Define `OTEL_DOVELA_OMIT_URL_PATH=true` para omitirlo. Las métricas incluyen solo el patrón de la ruta.
- Los mensajes de error. Un span fallido incluye el código del error (`dovela.error.code`, `error.type`). La descripción de su estado también es un código. Es el código del error, `internal` para un error sin código, o `database_error` para una sentencia SQL. El motivo es que los mensajes pueden repetir datos, como la clave de un duplicado. Los logs incluyen el mensaje, con el mismo `trace_id`.

El núcleo garantiza el primer punto. Los hooks que recibe un exportador (`trace.Hooks`) nunca reciben argumentos ni filas, sin importar lo que haga el exportador. Sí reciben errores. `gormdovela` y `sqldovela` pasan el error de una sentencia con el mismo texto que usan en sus logs. Ese texto omite los valores que SQL Server, PostgreSQL y MySQL repiten en sus mensajes. Sin embargo, los errores de los spans provienen de la propia aplicación. Por eso, un exportador propio debe tratar los mensajes de error como datos, como hace `oteldovela`.

**El path de una solicitud.** `url.path` es el único lugar donde `oteldovela` exporta el path que envió el cliente. Es un atributo del span de la solicitud, tanto en las solicitudes HTTP como en las llamadas de otros transportes, cuyo path contiene los parámetros de ruta. Con `OTEL_DOVELA_OMIT_URL_PATH=true`, el atributo no se define, y un muestreador propio tampoco lo recibe. Todo lo demás se mantiene. El nombre del span y `http.route` contienen el patrón de la ruta (`/api/v1/books/{id}`), nunca los valores. El método, el esquema, el estado, el endpoint y el ID de la solicitud no cambian. Una solicitud que no coincidió con ninguna ruta queda entonces sin path en su span, solo con su método y su estado. Los nombres de los demás spans, los eventos, las descripciones de estado y las métricas nunca contuvieron el path, con la opción o sin ella. La opción no cambia los atributos que tu código agrega con `Span.Set`, ni el log de acceso, que registra el path junto al `trace_id`. Tampoco cambia los spans de las bibliotecas que usan el proveedor de trazas global, como un cliente HTTP instrumentado. Esos spans pueden contener la URL de las llamadas que hacen.

## Variables

`oteldovela.Settings` se lee junto con el resto de la configuración:

| Variable | Campo | Valor por defecto | |
|---|---|---|---|
| `OTEL_TRACES_EXPORTER` | `Traces` | `none` | `none`, `otlp` o `console` (salida estándar, para depurar). |
| `OTEL_METRICS_EXPORTER` | `Metrics` | `none` | `none`, `otlp`, `prometheus` o `console`. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `Protocol` | `http/protobuf` | `http/protobuf` (puerto 4318) o `grpc` (puerto 4317). |
| `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL`, `OTEL_EXPORTER_OTLP_METRICS_PROTOCOL` | `TracesProtocol`, `MetricsProtocol` | vacío | Reemplazan a `OTEL_EXPORTER_OTLP_PROTOCOL` para una sola señal. |
| `OTEL_PROPAGATORS` | `Propagators` | `tracecontext` | Una lista separada por comas con `tracecontext`, `baggage`, `b3` y `b3multi`, o `none` para empezar una traza nueva en cada solicitud. Cuando una solicitud trae varios formatos, gana el último de la lista (consulta [otros formatos de traza](#otros-formatos-de-traza)). Acepta `baggage` solo de quienes llaman y son de confianza. Cualquier otro valor, o `none` junto con otros valores, detiene el arranque. |
| `OTEL_EXPORTER_PROMETHEUS_HOST` | `PrometheusHost` | todas las interfaces | La dirección de `/metrics` cuando el exportador es `prometheus`. |
| `OTEL_EXPORTER_PROMETHEUS_PORT` | `PrometheusPort` | `9464` | De 1 a 65535. Debe ser distinto de `HTTP_PORT`, o se detiene el arranque. Solo el scraper debería poder alcanzarlo. |
| `OTEL_DOVELA_SQL_TEXT` | `SQLText` | `true` | Agrega el texto de la sentencia (con placeholders) a los spans SQL. |
| `OTEL_DOVELA_OMIT_URL_PATH` | `OmitURLPath` | `false` | Omite el path de la solicitud (`url.path`) en su span. El patrón de la ruta (`http.route`) se mantiene. Consulta [qué nunca se exporta](#qué-nunca-se-exporta). |

La configuración creada en código recibe estos valores por defecto en sus campos vacíos. La excepción es `SQLText`, que queda desactivado si no lo defines. `OmitURLPath` también queda desactivado si no lo defines. `ExtraPropagators` no tiene variable: defínelo en código antes de llamar a `Setup`.

El SDK de OpenTelemetry lee por sí mismo el resto de sus variables estándar:
- El endpoint, los encabezados, el timeout, la compresión y los certificados de OTLP: `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_HEADERS`…
- El muestreo: `OTEL_TRACES_SAMPLER=parentbased_traceidratio`, `OTEL_TRACES_SAMPLER_ARG=0.1`.
- El intervalo de exportación de métricas: `OTEL_METRIC_EXPORT_INTERVAL`.

Las fallas de exportación, como un collector que no responde, nunca hacen fallar las solicitudes. Se registran como warnings como máximo una vez por minuto. Con `prometheus`, un servidor aparte responde `GET /metrics`, y los demás métodos reciben `405`. Este servidor atiende como máximo 4 scrapes a la vez, cada uno en 10 segundos como máximo. Registra `oteldovela: serving metrics` con su dirección. Si el puerto ya está en uso, el arranque falla.

## Recetas

| Backend | Variables |
|---|---|
| OpenTelemetry Collector | `OTEL_TRACES_EXPORTER=otlp`, `OTEL_METRICS_EXPORTER=otlp`, `OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318` |
| Jaeger | `OTEL_TRACES_EXPORTER=otlp`, `OTEL_EXPORTER_OTLP_ENDPOINT=http://jaeger:4318` |
| Grafana Tempo + Prometheus | `OTEL_TRACES_EXPORTER=otlp` hacia Tempo, y `OTEL_METRICS_EXPORTER=prometheus` leído en `:9464/metrics` |
| Un SaaS (Honeycomb, Datadog, Grafana Cloud…) | `OTEL_TRACES_EXPORTER=otlp`, el endpoint del proveedor, y su clave en `OTEL_EXPORTER_OTLP_HEADERS` (un secreto) |
| Kubernetes / OpenShift | Un collector como sidecar o DaemonSet, al que se llega en `http://localhost:4318` o en la dirección del nodo. |

## Tu propio exportador

`oteldovela` se basa en dos pequeños puntos de extensión del núcleo. Cualquier integración puede usarlos:

- `dovela.WithObserver(dovela.Observer{…})` ve cada solicitud a la API. Tiene estos campos opcionales:
  - `RequestStart(r)` se llama cuando llega una solicitud, antes del enrutamiento y la autenticación. Devuelve el contexto de la solicitud, así que puede iniciar un span a partir de los encabezados de la solicitud.
  - `RequestEnd(ctx, e)` recibe un `dovela.RequestEvent` después de que se escribe la respuesta. El evento contiene el método, la ruta, el endpoint, el estado, el código de error, el tamaño, el inicio, la duración, el ID de solicitud, el transporte y si la solicitud fue un stream. Si el cliente se desconectó antes de que se pudiera enviar una respuesta de error, la solicitud informa el estado `499` y el código `client_closed_request`, como hace nginx. El log de acceso la registra en nivel Info y no como un error del servidor. Si un handler cierra su conexión a propósito entrando en pánico con `http.ErrAbortHandler`, la solicitud informa el código `response_aborted`.
  - `StreamStart` y `StreamEnd` reciben un `dovela.StreamEvent` cuando un stream de eventos o un WebSocket empieza y termina.
  - `CircuitChange` recibe un `dovela.CircuitEvent` cuando un circuit breaker cambia de estado.
  - `Spans` es un `*trace.Hooks`.
- `trace.Hooks` ve cada span (`SpanStart`, `SpanAttribute`, `SpanEnd`) y cada sentencia SQL (`Query`), sin valores.

Ambos son structs de funciones opcionales, como `net/http/httptrace.ClientTrace`. Por eso se pueden agregar campos nuevos sin romper tu código. Puedes pasar `WithObserver` más de una vez. Los observadores se llaman en el orden en que se agregaron, y en orden inverso al final. Las sondas de salud, la documentación y las simulaciones no se observan.

Una aplicación que ya configura OpenTelemetry puede usar `oteldovela.NewObserver(oteldovela.Config{TracerProvider: tp, MeterProvider: mp, Propagator: p})` en lugar de llamar a `Setup`. Regístralo con `svc.Use(dovela.WithObserver(obs))`. Un proveedor nil desactiva esa señal. Este observador proporciona los spans y las métricas de solicitudes, operaciones, sentencias, circuit breakers y streams. `dovela.memory.*`, las métricas del runtime de Go y los métodos de `*Telemetry` solo están disponibles con `Setup`. `Config.Propagator` acepta cualquier propagador, como `oteldovela.Propagator("tracecontext", "b3")` o el que tu aplicación ya usa. Este propagador no debe entrar en pánico: lee cada solicitud antes de que el servidor pueda recuperarse de un panic, y solo los propagadores adicionales de `Setup` están protegidos. `Config.OmitURLPath` omite `url.path` en los spans de las solicitudes. `NewObserver` no define el propagador global.

## Log de auditoría

El log de acceso registra cada solicitud. El log de auditoría registra quién cambió algo o fue rechazado. Usa un formato estable pensado para la retención y para un SIEM. El log de auditoría está desactivado por defecto. `AUDIT_LOG=true` lo escribe en el logger del servicio. `dovela.WithAuditSink(func(ctx context.Context, e dovela.AuditEvent))` lo envía a tu propio código, como una cola o una tabla de auditoría, en lugar del logger o además de él. Puedes pasar `WithAuditSink` más de una vez.

Dovela escribe un registro por cada solicitud relevante para la seguridad. Esto incluye cada solicitud con un método distinto de `GET`, `HEAD`, `OPTIONS` o `TRACE`, como `POST`, `PUT`, `PATCH` y `DELETE`, sea cual sea el resultado. También incluye cada respuesta `401` o `403` con cualquier método, y cada mensaje de un [WebSocket](REALTIME.md#websockets). Las lecturas exitosas, las sondas de salud, los preflights de CORS y las simulaciones no se registran. Las solicitudes hechas con `Server.Invoke` (gRPC, mensajería) se registran como las solicitudes HTTP, junto con su transporte. También se registra cada acción en la interfaz de documentación.

En el logger, el registro de auditoría es un registro de nivel Info con el mensaje `audit`. Su hora es la hora en que llegó la solicitud, y sus campos están en un grupo `audit`:

```json
{"time":"2026-12-15T10:04:05.123Z","level":"INFO","msg":"audit","service":"shop","version":"1.4.2","env":"production","audit":{
  "action":"request","actor":"apikey:billing","scheme":"apikey","method":"POST","operation":"orders.create",
  "route":"/api/v1/orders","status":201,"request_id":"8f2c…","ip":"203.0.113.7","duration_ms":12.4}}
```

| Campo (`AuditEvent`) | |
|---|---|
| `action` (`Action`) | `request` para una solicitud. Para las acciones de la interfaz de documentación, uno de `docs.send` (una solicitud real enviada desde la documentación), `docs.simulate`, `docs.signin`, `docs.signin_failed`, `docs.signout`, `docs.dead_letters_requeue`, `docs.dead_letters_discard`, `docs.task_run`, `docs.task_pause` o `docs.task_resume`. Las acciones de la documentación dejan vacíos `method`, `route` y `duration_ms`. |
| `actor` (`Actor`) | El sujeto de quien llama (`apikey:billing`, `apikey:2`, el `sub` del token), o `anonymous`. En un `403`, nombra a quien llamó sin tener un alcance. En las acciones de la documentación, es el sujeto del lector con inicio de sesión único (SSO), `docs-key` con la clave de acceso compartida, o `anonymous` para un inicio de sesión que falló por una clave incorrecta. |
| `scheme` (`Scheme`) | `apikey`, `bearer`, `docs-key`, `docs-sso`, o vacío. |
| `method`, `operation`, `route` | El método HTTP, el ID del endpoint y el patrón de la ruta (`/api/v1/orders/{id}`). La ruta nunca es el path con sus valores. `operation` y `route` quedan vacíos cuando ninguna ruta coincidió. |
| `status` (`Status`) | El estado de la respuesta. Es `499` cuando el cliente se desconectó. |
| `request_id`, `ip` (`RequestID`, `ClientIP`) | Igual que en el log de acceso. La IP tiene en cuenta `HTTP_TRUSTED_PROXIES`. |
| `duration_ms` (`Duration`) | El tiempo que tardó la solicitud. |
| `transport` (`Transport`) | El transporte de una llamada de `Server.Invoke` (`grpc`, `messaging`), o `websocket`. No aparece en HTTP. |
| `reason` (`Reason`) | El motivo por el que falló un inicio de sesión en la documentación: `invalid_key`, `sso_failed` o `no_read_role`. En un registro `docs.simulate`, `no_simulate_as_role` significa que la documentación rechazó el llamador que eligió el lector (consulta `simulated_as`). No aparece en otros casos. |
| `topic`, `ids`, `count` (`Topic`, `IDs`, `Count`) | Para mensajes muertos reencolados o descartados desde la documentación: el tema, los IDs pedidos (como máximo 50) y la cantidad de mensajes muertos reencolados o descartados. No aparecen en otros casos. También se registran los intentos rechazados o fallidos, con su `status` (`400`, `403`, `404`, `503`) y la cantidad alcanzada, que normalmente es `0`. |
| `task` (`Task`) | Para una tarea programada que se ejecutó, pausó o reanudó desde la documentación (estado `303`): el nombre de la tarea. No aparece en otros casos. También se registran los intentos rechazados o fallidos, con su `status`, como `409` para una tarea que ya estaba en ejecución. |
| `user_agent` (`UserAgent`) | El `User-Agent` del cliente, tal como lo devuelve [`dovela.UserAgent`](#tus-propios-registros-de-auditoría). Aparece solo con `AUDIT_USER_AGENT=true`, y queda vacío en otros casos. Para las acciones de la documentación, es el navegador del lector. |
| `simulated_as` (`SimulatedAs`) | El sujeto que un lector de la documentación eligió como llamador de una simulación (`DOCS_SIMULATE_AS_ROLES`), en los registros `docs.simulate`. `actor` sigue siendo el lector. Sin `reason`, la simulación se ejecutó como ese llamador y `status` es la respuesta del endpoint. Un `403` es entonces la respuesta de la aplicación, y `500` es también el estado de un handler que entró en pánico o no retornó. Con el motivo `no_simulate_as_role`, la documentación rechazó la elección con `403` y no se ejecutó nada. En los demás casos no aparece, tampoco cuando la documentación respondió sin ejecutar la simulación por otra causa. Los alcances y los claims que eligió el lector nunca se registran. |
| (`Time`) | La hora en que llegó la solicitud. Es el `time` del registro. |

El log de auditoría nunca contiene cuerpos de solicitudes o respuestas, encabezados, la query string, tokens ni claves de API. La única excepción es el `User-Agent`, y solo con `AUDIT_USER_AGENT=true`. El log de auditoría registra el patrón de la ruta en lugar del path, así que los identificadores de las URL también quedan fuera.

Un sink se ejecuta en la goroutine de la solicitud después de que se escribe la respuesta. Mantenlo rápido, y pasa el trabajo lento a una cola propia. El sink también debe ser seguro para el uso concurrente.

### Tus propios registros de auditoría

Una aplicación puede escribir sus propias filas de auditoría, como una fila por cada cambio en una venta. Estas funciones del paquete `dovela` leen la solicitud de `ctx`:

```go
func (s *AuditStore) Record(ctx context.Context, action string) error {
	p, _ := dovela.PrincipalFrom(ctx)
	_, err := sqldovela.Conn(ctx, s.db).ExecContext(ctx,
		"INSERT INTO audit (action, actor, request_id, ip, user_agent) VALUES (@p1, @p2, @p3, @p4, @p5)",
		action, p.Subject, dovela.RequestID(ctx), dovela.ClientIP(ctx), dovela.UserAgent(ctx))
	return err
}
```

`dovela.UserAgent(ctx)` devuelve el `User-Agent` de la solicitud, o `""` cuando no tiene uno:

- Solo cuenta el primer encabezado `User-Agent`. Se quitan los caracteres de control, los caracteres de formato (como los bidireccionales y los de ancho cero), los separadores de línea y de párrafo y el UTF-8 inválido. Se quitan los espacios de ambos extremos. El valor se corta a 512 bytes como máximo, nunca en medio de un carácter. Una columna `VARCHAR(512)` en UTF-8, o `NVARCHAR(512)` en SQL Server, siempre lo contiene.
- Los mensajes de un [WebSocket](REALTIME.md#websockets) tienen el `User-Agent` de la solicitud que lo abrió.
- Una solicitud enviada o simulada desde la documentación tiene el `User-Agent` del navegador del lector, nunca uno que el lector escribió. Una entrada declarada con `header:"User-Agent"` igual recibe el valor escrito.
- Una llamada hecha con `Server.Invoke` tiene el `User-Agent` de `Call.Header`, también cuando se hace con el contexto de una solicitud enviada desde la documentación. Una llamada gRPC tiene uno solo cuando la operación declara un parámetro `header:"User-Agent"`. Su valor es entonces un campo del mensaje de la solicitud, que eligió el cliente. `grpcdovela` nunca pasa los metadatos `user-agent` del cliente. Una llamada de `messaging` tiene uno solo cuando la ruta lo define en `Route.Header` o `Route.Credentials`, o cuando la operación declara un parámetro `header:"User-Agent"`. En el último caso, el valor es el encabezado `User-Agent` del mensaje, que eligió quien lo publicó. Las tareas programadas y los trabajos de la cola no tienen uno.

Un sink de `WithAuditSink` recibe el contexto de la solicitud, así que también puede llamar a estas funciones, sea cual sea el valor de `AUDIT_USER_AGENT`.

Los clientes eligen el `User-Agent` libremente. Regístralo, pero nunca confíes en él ni bases una decisión en él. Un `User-Agent` puede ayudar a identificar el dispositivo de una persona, así que leyes de privacidad como el RGPD o la Ley 25.326 de Argentina pueden alcanzarlo. Regístralo solo cuando lo necesites, indícalo en tu aviso de privacidad, y no lo conserves más tiempo que el resto de los datos de auditoría. Lo mismo vale para `AUDIT_USER_AGENT`.
