# Ejecutar un servicio

[English](../CONFIGURATION.md) · **Español**

`dovela.Run` inicia un servicio a partir de variables de entorno. Lee y comprueba la configuración, construye el logger y llama a tu función de inicio. Después atiende solicitudes y se detiene de forma ordenada. Con `Run`, el cuerpo de `main` ocupa dos líneas:

```go
//go:generate go tool dovela generate

type Config struct {
	dovela.Settings                      // APP_*, API_KEYS*, HTTP_*, MEMORY_*, BREAKER_*, DOCS_*, LOG_*, AUDIT_LOG, AUDIT_USER_AGENT
	DB   sqlserver.Settings              // DB_HOST, DB_NAME, DB_USER, DB_PASSWORD…
	Pool gormdovela.Settings             // DB_MAX_OPEN_CONNS, DB_SLOW_QUERY_THRESHOLD…
	RequireIfMatch bool `env:"HTTP_REQUIRE_IF_MATCH"` // tus propias variables
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	db, err := gormdovela.Setup(svc, c.DB.Dialector(c.Name), c.Pool)
	if err != nil {
		return nil, err
	}
	return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
}

func main() {
	cfg := Config{Settings: dovela.Settings{Name: "shop"}}
	dovela.Run(&cfg, cfg.Start)
}
```

Usar `Run` es opcional. También puedes escribir tu propio `main` con `dovelagen.New` y `ListenAndServe`. Consulta [Settings y opciones](#settings-y-opciones).

## Qué hace Run

1. Si pasas el argumento `healthcheck`, `Run` llama a `/healthz` en `127.0.0.1`. Usa el puerto de `HTTP_PORT`, o el puerto definido en código, o `8080`. Termina con el código 0 si el endpoint responde `200` en un plazo de 3 segundos, y con el código 1 en otro caso. Cuando `HTTP_TLS_CERT_FILE` está definida, la sonda usa HTTPS y no verifica el certificado. El comando solo lee esas dos variables, así que un problema de configuración no hace fallar la sonda. Por eso, una imagen de contenedor no necesita shell ni curl: `HEALTHCHECK CMD ["/app/api", "healthcheck"]`.
2. Carga la configuración con `env.Load`. Después aplica las reglas de `Settings` y llama a `Check(dovela.Settings)` en cada struct anidado que implemente `dovela.Checker`.
3. Si la configuración tiene errores, imprime **todos** juntos bajo "configuración inválida:" y termina con el código 1. Una configuración sin `Settings` es un error de programación, y el proceso termina con el código 2. `Run(nil, start)` carga solo `Settings`.
4. Construye el logger (`Settings.Logger`), lo establece como logger predeterminado de `slog` y llama a tu función de inicio con un `*dovela.Service`. Si la función de inicio devuelve un error, `Run` lo registra y termina con el código 1.
5. Atiende solicitudes hasta recibir SIGINT o SIGTERM. Entonces se detiene y ejecuta las funciones de `OnStop` en orden inverso. Si el servidor se detiene con un error, el proceso termina con el código 1.

Los mensajes usan el idioma definido en `APP_LANGUAGE`, o el `Language` definido en código.

## Cargar variables: el paquete env

`env.Load(&cfg)` llena cualquier struct a partir del entorno. Run lo llama por ti. También puedes llamarlo directamente, por ejemplo en pruebas junto con `env.WithLookup`.

| Etiqueta | Significado |
|---|---|
| `env:"NAME"` | La variable que define el campo. Los structs anidados sin esta etiqueta también se llenan. |
| `default:"30s"` | El valor que se usa cuando la variable no está definida y el campo sigue en cero. Si el código asigna un valor distinto de cero antes de cargar, ese valor pasa a ser el predeterminado. Un cero asignado en código no puede funcionar como predeterminado, porque Go no lo distingue de un campo que nunca se asignó. Por ejemplo, `RateLimitRPS: 0` se convierte en `20`. Para desactivar un ajuste así, define la variable (`HTTP_RATE_LIMIT_RPS=0`). También puedes cambiar el campo después de cargar, en la función de inicio antes de `svc.Options()`. |
| `required:"true"` | El campo debe tener un valor distinto de cero después de cargar. El valor puede venir de su variable o del código. |
| `secret:"true"` | `NAME_FILE` puede indicar un archivo que contiene el valor. El archivo tiene prioridad sobre `NAME`. El valor nunca aparece en un mensaje. Consulta [Secretos en archivos](#secretos-en-archivos). |
| `oneof:"a\|b"` | Los valores permitidos. Un `\|` al principio también permite un valor vacío. |
| `min:"1"`, `max:"10"` | Límites para números y duraciones. |

Se quitan los espacios al principio y al final de los valores, y una variable vacía cuenta como no definida. Las duraciones usan el formato de Go (`500ms`, `10s`, `1h30m`). Los booleanos aceptan `true`, `false`, `1` y `0`, y las demás formas de `strconv.ParseBool` de Go, como `TRUE` y `t`. Los números de punto flotante deben ser finitos. `NaN`, `Inf` e `-Inf` se rechazan, porque ninguna comparación con un límite funcionaría con ellos.

Los tipos admitidos son cadenas, booleanos, enteros, números de punto flotante, `time.Duration`, slices de cadenas (valores separados por comas) y punteros a estos tipos. Un puntero sin valor predeterminado queda en nil cuando su variable no está definida. Esto permite distinguir "sin definir" de "false".

Si un struct tiene un método `Validate() error`, se valida después de cargar. Lo mismo ocurre con cada struct que contenga. Load reúne todos los problemas antes de terminar, así que una sola ejecución los informa todos.

### Secretos en archivos

Una variable marcada con `secret:"true"` puede leerse desde un archivo. Así es como Docker y Kubernetes entregan los secretos. Con `NAME_FILE=/run/secrets/name`, se lee el archivo, se quitan los espacios y saltos de línea al principio y al final, y se usa el contenido en lugar de `NAME`. Si el archivo no se puede leer, se produce un error de configuración (`NAME_FILE: cannot read the file`). Los mensajes nunca incluyen un valor secreto.

| Variable | Variante de archivo | Paquete |
|---|---|---|
| `API_KEYS` | `API_KEYS_FILE` (claves separadas por comas) | `dovela` |
| `API_KEYS_NAMED` | `API_KEYS_NAMED_FILE` (una entrada por línea) | `dovela` |
| `DOCS_ACCESS_KEY` | `DOCS_ACCESS_KEY_FILE` | `dovela` |
| `DB_PASSWORD` | `DB_PASSWORD_FILE` | los paquetes de dialecto de `gormdovela` y `sqldovela` |
| `DOCS_OIDC_CLIENT_SECRET` | `DOCS_OIDC_CLIENT_SECRET_FILE` | `oidcdovela` |
| `OIDC_INTROSPECTION_CLIENT_SECRET` | `OIDC_INTROSPECTION_CLIENT_SECRET_FILE` | `oidcdovela` |
| `OIDC_CLIENT_SECRET` | `OIDC_CLIENT_SECRET_FILE` | `oidcdovela` (`ClientSettings`) |
| `REDIS_URL` | `REDIS_URL_FILE` | `redisdovela` |
| `RABBITMQ_URL` | `RABBITMQ_URL_FILE` | `rabbitdovela` |
| `KAFKA_PASSWORD` | `KAFKA_PASSWORD_FILE` | `kafkadovela` |
| `MESSAGING_SIGNING_KEYS` | `MESSAGING_SIGNING_KEYS_FILE` | `messaging` |

Tus propios campos tienen el mismo comportamiento si les agregas `secret:"true"`. Cuando `API_KEYS_RELOAD` está definida, los archivos de `API_KEYS_FILE` y `API_KEYS_NAMED_FILE` se vuelven a leer mientras el servicio funciona. Los demás archivos se leen una sola vez, al iniciar.

## Variables estándar

Todas estas variables son opcionales. Los valores predeterminados los define el framework.

| Variable | Valor por defecto | |
|---|---|---|
| `APP_NAME` | | El nombre del servicio. Aparece como el atributo `service` en los logs y como el título de la documentación. Pásalo a los paquetes de dialecto (`Dialector(c.Name)`, `Source(c.Name)`) para dar nombre a la conexión con la base de datos. |
| `APP_VERSION` | `dev` | El atributo `version` en los logs. |
| `APP_ENV` | `development` | `development`, `test` o `production`. En producción, la documentación y las simulaciones están desactivadas por defecto, y se aplican las [reglas de producción](#reglas-de-producción). |
| `APP_LANGUAGE` | `en` | `en` o `es`. Define el idioma de los mensajes del framework a los clientes y de sus errores de configuración. |
| `API_KEYS` | | Claves de API separadas por comas. Cada clave debe tener al menos 24 caracteres, y una misma clave no puede aparecer dos veces. Tener varias claves permite rotarlas. |
| `API_KEYS_NAMED` | | Claves de API con nombre, alcances (scopes) y fecha de vencimiento, con el formato `name\|scope1 scope2\|YYYY-MM-DD\|key`, separadas por comas. Los alcances y la fecha pueden quedar vacíos. Una clave sigue siendo válida hasta el final de esa fecha (UTC). Consulta [Autenticación](AUTHENTICATION.md#claves-de-api-con-nombre). |
| `API_KEYS_FILE`, `API_KEYS_NAMED_FILE` | | Archivos que contienen las claves en lugar de las variables. En el primer archivo, las claves van separadas por comas. En el segundo, cada línea contiene una entrada. Consulta [Secretos en archivos](#secretos-en-archivos). |
| `API_KEYS_RELOAD` | `0` (desactivada) | Con qué frecuencia máxima el servicio comprueba si cambiaron los archivos de `API_KEYS_FILE` y `API_KEYS_NAMED_FILE`. La comprobación ocurre cuando una solicitud presenta una clave, y los cambios se aplican sin reiniciar. El valor es `0` o al menos `1s`. Si el contenido nuevo no es válido, el error se registra en el log y se siguen usando las claves actuales. Las claves indicadas directamente en las variables no pueden cambiar. Consulta [Autenticación](AUTHENTICATION.md#rotar-y-revocar-claves). |
| `HTTP_PORT` | `8080` | De `1` a `65535`. |
| `HTTP_READ_HEADER_TIMEOUT`, `HTTP_READ_TIMEOUT`, `HTTP_WRITE_TIMEOUT`, `HTTP_IDLE_TIMEOUT` | `5s`, `15s`, `35s`, `60s` | Tiempos límite para leer los encabezados, leer la solicitud completa, escribir la respuesta y mantener abierta una conexión inactiva. Cada uno debe ser de al menos `1ms`. `HTTP_READ_TIMEOUT` y `HTTP_WRITE_TIMEOUT` son los valores por defecto de todos los endpoints. Consulta [Límites de un endpoint](RESILIENCE.md#límites-de-un-endpoint). |
| `HTTP_REQUEST_TIMEOUT` | `30s` | El tiempo límite de cada solicitud, incluidas sus consultas a la base de datos. Debe ser menor que `HTTP_WRITE_TIMEOUT`, para que la respuesta de tiempo agotado todavía pueda escribirse. Es el valor por defecto de todos los endpoints. Consulta [Límites de un endpoint](RESILIENCE.md#límites-de-un-endpoint). |
| `HTTP_SHUTDOWN_TIMEOUT` | `20s` | Cuánto tiempo tienen las solicitudes en curso para terminar después de una señal de parada. Al menos `1ms`. Las conexiones que siguen ocupadas después de ese tiempo se cierran. Una segunda señal detiene el servicio de inmediato. |
| `HTTP_READY_TIMEOUT`, `HTTP_READY_CACHE` | `3s`, `1s` | La primera variable define cuánto pueden tardar las comprobaciones de salud de una ejecución de `/readyz`, de `100ms` a `5m`. Debe ser menor que `HTTP_WRITE_TIMEOUT`. La segunda define durante cuánto tiempo `/readyz` reutiliza un resultado, de `100ms` a `1m`. Consulta [Observabilidad](OBSERVABILITY.md#salud-y-disponibilidad). |
| `HTTP_MAX_BODY_BYTES` | `1048576` (1 MiB) | El cuerpo de solicitud más grande permitido. Al menos `1`. Un cuerpo mayor recibe `413 body_too_large`. También limita los archivos que los endpoints reciben como [subidas](CONVENTIONS.md#subidas-de-archivos). Es el valor por defecto de todos los endpoints. Consulta [Límites de un endpoint](RESILIENCE.md#límites-de-un-endpoint). |
| `HTTP_MAX_FILE_BYTES` | `16777216` (16 MiB) | El archivo más grande con el que puede responder un handler (`dovela.File`, consulta [Archivos](CONVENTIONS.md#archivos)). Al menos `1`. Un archivo mayor no se envía: el cliente recibe `500 internal_error`, y el log nombra el archivo y su tamaño. |
| `HTTP_MAX_RESPONSE_BYTES` | `0` (sin tope) | El cuerpo JSON más grande que el servidor envía como respuesta, en bytes. El valor es `0` o al menos `65536`. Un cuerpo mayor no se envía: el cliente recibe `500 internal_error`, y el log indica su tamaño. Para entonces el handler ya se ejecutó. Consulta [Resiliencia](RESILIENCE.md#memoria). |
| `HTTP_RESPONSE_BUDGET` | `false` | Cuenta cada respuesta JSON de más de 64 KiB en `HTTP_BODY_MEMORY` mientras se escribe. Una respuesta que no encuentra espacio espera hasta `HTTP_QUEUE_TIMEOUT`, y luego recibe `503 overloaded`. Necesita una cota de cuerpos de solicitud. Consulta [Resiliencia](RESILIENCE.md#memoria). |
| `HTTP_COMPRESSION`, `HTTP_COMPRESSION_MIN_BYTES` | `false`, `1024` | La primera variable comprime las respuestas JSON con gzip para los clientes que lo aceptan. La segunda define el cuerpo más pequeño que se comprime, de `256` a `1048576`. Algunas solicitudes nunca se responden comprimidas, y algunas respuestas siempre se envían como están. Consulta [Compresión](#compresión). |
| `HTTP_TRUSTED_PROXIES` | | Direcciones o rangos CIDR de los proxies de confianza, separados por comas. Los encabezados `X-Forwarded-For` y `X-Forwarded-Proto` solo se usan cuando vienen de estos proxies. El valor `unix` confía en los pares de un socket unix. Consulta [Detrás de un proxy inverso](#detrás-de-un-proxy-inverso). |
| `HTTP_CLIENT_IP_HEADER` | `X-Forwarded-For` | El encabezado en el que los proxies de confianza nombran al cliente: `X-Forwarded-For`, `X-Real-IP` o `Forwarded`. Solo se lee este encabezado, y solo cuando viene de los proxies de `HTTP_TRUSTED_PROXIES`. Los otros dos se ignoran. Con `Forwarded`, el esquema también sale de ese encabezado, y `X-Forwarded-Proto` se ignora. Consulta [Detrás de un proxy inverso](#detrás-de-un-proxy-inverso). |
| `HTTP_CORS_ORIGINS` | | Orígenes de navegador separados por comas (`https://app.example.com`). El valor `*` solo se permite fuera de producción. |
| `HTTP_CORS_ORIGIN_PATTERNS` | | Orígenes de los subdominios directos de un dominio, separados por comas (`https://*.example.com`). El `*` representa exactamente una etiqueta. Como máximo 64 patrones. Consulta [Patrones de origen](#patrones-de-origen). |
| `HTTP_CORS_MAX_AGE` | `10m` | Durante cuánto tiempo un navegador puede reutilizar la respuesta a una solicitud preflight (`Access-Control-Max-Age`), de `1s` a `24h`. Los navegadores aplican su propio máximo: 2 horas en Chromium y 24 horas en Firefox. Un origen que quitas sigue permitido en un navegador durante ese tiempo como máximo. |
| `HTTP_CORS_PRIVATE_NETWORK` | `false` | Responde las solicitudes preflight de Private Network Access de los orígenes que `HTTP_CORS_ORIGINS` lista por nombre. Consulta [Patrones de origen](#patrones-de-origen). |
| `HTTP_RATE_LIMIT_RPS`, `HTTP_RATE_LIMIT_BURST` | `20`, `40` | El límite para cada IP de cliente. Un RPS de `0` desactiva el límite. Cuando el límite está activo, la ráfaga debe ser al menos 1. |
| `HTTP_CALLER_RATE_LIMIT_RPS`, `HTTP_CALLER_RATE_LIMIT_BURST` | `0`, `0` | El límite para cada llamador autenticado (clave de API o sujeto del token), sin importar su IP. `0` desactiva el límite. Cuando el límite está activo, la ráfaga debe ser al menos 1. `dovela.WithCallerRateLimits` elige en código el límite de cada llamador. Consulta [Límites de solicitudes](RESILIENCE.md#límites-de-solicitudes). |
| `HTTP_RATE_LIMIT_IPV6_PREFIX` | `64` | El tamaño en bits del bloque IPv6 que los límites por dirección cuentan como un solo cliente, de `48` a `64`. Usa `56` o `48` cuando los proveedores dan a cada abonado un bloque de ese tamaño. Las direcciones IPv4 siempre se cuentan una por una. Consulta [Límites de solicitudes](RESILIENCE.md#límites-de-solicitudes). |
| `HTTP_ENDPOINT_RATE_LIMITS` | activado | `false` desactiva los límites que los endpoints declaran con `//dovela:ratelimit`. Está pensado para entornos de prueba. En producción, el servidor registra una advertencia al arrancar cuando está desactivado. Consulta [Límites de un endpoint](RESILIENCE.md#límite-de-solicitudes). |
| `HTTP_MAX_IN_FLIGHT` | `0` | La cantidad de solicitudes de la API atendidas al mismo tiempo. Una solicitud por encima de esa cantidad espera hasta `HTTP_QUEUE_TIMEOUT` a que haya un lugar libre, y después recibe `503 overloaded`. `0` desactiva el límite. |
| `HTTP_QUEUE_TIMEOUT` | `100ms` | Cuánto espera una solicitud a que haya un lugar libre cuando se alcanza `HTTP_MAX_IN_FLIGHT`. Con `HTTP_MAX_IN_FLIGHT` definida, también es cuánto espera el cuerpo de una solicitud o un archivo a que haya espacio cuando se alcanza `HTTP_BODY_MEMORY`. Sin ella, no esperan. Una respuesta que cuenta `HTTP_RESPONSE_BUDGET` espera ese tiempo en los dos casos. Cuando `HTTP_MAX_IN_FLIGHT` está definida, este valor debe ser menor que `HTTP_REQUEST_TIMEOUT`. |
| `HTTP_MAX_IN_FLIGHT_PER_CLIENT` | `0` | La cantidad de solicitudes de la API de un mismo cliente atendidas al mismo tiempo, en cada réplica. Un cliente es el llamador autenticado, o la dirección del cliente cuando la solicitud no está autenticada. Una solicitud por encima de esa cantidad recibe `429 rate_limited` de inmediato. `0` desactiva el límite. Consulta [Límites de solicitudes](RESILIENCE.md#límites-de-solicitudes). |
| `HTTP_MAX_STREAMS`, `HTTP_MAX_STREAMS_PER_CLIENT` | `1000`, `100` | La cantidad de streams de eventos y WebSockets abiertos al mismo tiempo, en total y por cada llamador autenticado (o por cada IP de cliente si no hay llamador). Por encima de estos límites, el cliente recibe `503 overloaded` o `429 too_many_streams`. `0` desactiva un límite. Cuando la protección de memoria fija el tope de conexiones, los streams pueden usar como máximo tres cuartas partes de ese tope, también cuando `HTTP_MAX_STREAMS` es `0`. Consulta [Tiempo real](REALTIME.md#límites-y-configuración). |
| `HTTP_STREAM_MAX_DURATION`, `HTTP_STREAM_HEARTBEAT` | `1h`, `15s` | La primera variable define cuánto dura un stream de eventos antes de que el cliente tenga que reconectarse. `0` significa sin límite. La segunda define cada cuánto el servidor envía datos en un stream sin actividad. Debe ser de al menos `1s`. Mantenla por debajo del tiempo de inactividad de cualquier proxy. |
| `HTTP_STREAM_RECHECK` | `30s` | Cada cuánto se vuelven a comprobar las credenciales de un stream de eventos o un WebSocket abierto, de `1s` a `5m`. Una clave o un token revocado conserva sus streams abiertos hasta este tiempo y un décimo, más un segundo, más `OIDC_INTROSPECTION_CACHE` o `REDIS_APIKEY_REFRESH` cuando corresponden ([detalles](REALTIME.md#seguridad)). Con la [introspección de tokens](AUTHENTICATION.md#tokens-opacos-introspección), comprobar un token que no está en la caché es una llamada al proveedor. |
| `HTTP_STREAM_WRITE_TIMEOUT` | `15s` | Cuánto puede tardar el cliente de un stream de eventos o de un WebSocket en leer lo que se le envió, o en responder un ping, de `1s` a `2m`. Después de ese tiempo, se desconecta. Mantenlo menor que `HTTP_SHUTDOWN_TIMEOUT`. |
| `HTTP_STREAM_PENDING_BYTES` | `65536` (64 KiB) | Cuántos bytes de eventos pueden esperar a un cliente, de `4096` a `1048576` (1 MiB). Un valor mayor que el valor por defecto necesita un tope de streams (`HTTP_MAX_STREAMS`) y un límite de memoria que lo cubra. De lo contrario, el servicio no arranca. Consulta [Tiempo real](REALTIME.md#más-bytes-en-espera-para-cada-cliente). |
| `HTTP_IDEMPOTENCY`, `HTTP_IDEMPOTENCY_TTL` | `false`, `24h` | Activa el soporte de `Idempotency-Key` para `POST` y `PATCH`, y define cuánto tiempo se repiten las respuestas (al menos `1s`). Consulta [IDEMPOTENCY.md](IDEMPOTENCY.md). Para listar el encabezado en la documentación y en OpenAPI, define también `http.idempotency` en `dovela.json` (consulta [IDEMPOTENCY.md](IDEMPOTENCY.md#en-la-documentación-y-en-openapi)). |
| `HTTP_IDEMPOTENCY_MAX_BYTES` | `1048576` (1 MiB) | La respuesta más grande que se guarda para repetirla, de `1024` a `16777216` (16 MiB). Una respuesta más grande se envía y no se guarda. Un valor mayor que 1 MiB necesita una cota de cuerpos de solicitud (`HTTP_BODY_MEMORY`) de al menos el doble del valor. Consulta [IDEMPOTENCY.md](IDEMPOTENCY.md#límites). |
| `HTTP_ALLOWED_HOSTS` | cualquier host | Los valores de `Host` que el servidor atiende, separados por comas. Los demás hosts reciben `421`. Consulta [más abajo](#https-hosts-y-conexiones). |
| `HTTP_TLS_CERT_FILE`, `HTTP_TLS_KEY_FILE` | | La cadena de certificados y la clave en formato PEM. Define ambas para servir HTTPS. Los archivos se recargan cuando cambian. |
| `HTTP_TLS_CLIENT_CA_FILE` | | Un archivo PEM con las autoridades de certificación que firman los certificados de los clientes. Cuando está definida, el servidor pide un certificado a cada cliente (TLS mutuo). Requiere `HTTP_TLS_CERT_FILE` y `HTTP_TLS_KEY_FILE`. La ruta debe ser un archivo regular o un enlace a uno. Consulta [Certificados de cliente](#certificados-de-cliente). |
| `HTTP_TLS_CLIENT_AUTH` | `required` | `required` u `optional`. Con `required`, una solicitud sin un certificado de cliente verificado recibe `403 client_certificate_required`. Con `optional`, decide la aplicación. Solo se lee cuando `HTTP_TLS_CLIENT_CA_FILE` está definida. |
| `HTTP_TLS_CLIENT_CA_RELOAD` | `0` (desactivada) | Cada cuánto, como máximo, el servidor comprueba si cambió el archivo de `HTTP_TLS_CLIENT_CA_FILE`. El valor es `0` o al menos `1s`. Con `0`, el archivo se lee una sola vez, al iniciar. Si el contenido nuevo no es válido, se registra el error y las autoridades actuales siguen en uso. |
| `HTTP_MAX_CONNECTIONS` | `0` | La cantidad de conexiones abiertas al mismo tiempo. Con `0`, si la protección de memoria está activa y hay un límite de memoria, el tope es una conexión por cada 2 MiB del límite (al menos 32). En otro caso no hay tope. Un valor mayor de `HTTP_MAX_HEADER_BYTES` o de `HTTP_H2_MAX_CONCURRENT_STREAMS` hace que cada conexión cuente por más de 2 MiB. |
| `HTTP_CONNECTIONS_DRAIN_AT` | `0` (desactivada) | Un porcentaje del tope de conexiones: `0`, o de `50` a `99`. A partir de esa proporción, el servidor cierra las conexiones que nadie usa y, si no alcanza, termina las conexiones HTTP/1.1 después de sus respuestas, antes de que se llegue al tope. Las conexiones que llevan streams de eventos o WebSockets no se cuentan. Consulta [más abajo](#https-hosts-y-conexiones). |
| `HTTP_MAX_HEADER_BYTES` | `32768` (32 KiB) | El tamaño máximo de los encabezados de una solicitud, de `4096` a `262144` (256 KiB). Un valor mayor que el predeterminado necesita un tope de conexiones, y sin él el servicio no inicia. En un servidor que habla HTTP/2, el tope debe cubrir los encabezados de todas las solicitudes de una conexión, así que un valor aumentado suele necesitar un `HTTP_H2_MAX_CONCURRENT_STREAMS` más bajo. Consulta [Resiliencia](RESILIENCE.md#memoria). Los tokens bearer siguen limitados a 8 KiB. |
| `HTTP_H2_MAX_CONCURRENT_STREAMS` | `100` | La cantidad de solicitudes que una conexión HTTP/2 lleva al mismo tiempo, de `1` a `250`. Un valor mayor que el predeterminado necesita un tope de conexiones que cubra los encabezados de todas esas solicitudes, y sin él el servicio no inicia. Consulta [Resiliencia](RESILIENCE.md#memoria). Esta variable no es `HTTP_MAX_STREAMS`, que limita los streams de eventos. |
| `HTTP_H2C` | `false` | Sirve HTTP/2 sin TLS (h2c) junto con HTTP/1.1, para un proxy que habla HTTP/2 con el servicio. No tiene efecto cuando `HTTP_TLS_CERT_FILE` está definida. Consulta [Detrás de un proxy inverso](#detrás-de-un-proxy-inverso). |
| `HTTP_BODY_MEMORY` | `0` | La cantidad de bytes de cuerpos de solicitud que se leen al mismo tiempo. Una solicitud por encima de esa cantidad recibe `503 overloaded`. Con `HTTP_MAX_IN_FLIGHT` definida, primero espera hasta `HTTP_QUEUE_TIMEOUT` a que haya espacio. Con `0`, si la protección de memoria está activa y hay un límite de memoria, el límite es un octavo del límite de memoria (al menos `HTTP_MAX_BODY_BYTES`). En otro caso no hay límite. Un valor fijado a mano debe ser al menos `HTTP_MAX_BODY_BYTES`. Los archivos con los que responden los handlers ocupan espacio de ese mismo límite mientras se escriben. Debe ser al menos el doble del mayor límite de cuerpo que un endpoint sube con `//dovela:maxbody`. |
| `HTTP_SOCKET_BUFFER` | `0` | El tamaño en bytes de los búferes de recepción y envío que el sistema operativo mantiene para cada conexión. Al menos `4096`. Con `0`, si la protección de memoria está activa y hay un límite de memoria, el tamaño es de 64 KiB. En otro caso se usan los valores del sistema, y esos búferes pueden crecer hasta varios MiB. |
| `MEMORY_GUARD` | `true` | Mantiene el servicio dentro de su límite de memoria. El límite de memoria de Go, las conexiones, sus búferes y los cuerpos de solicitud reciben cada uno una parte de ese límite. Mientras la memoria está casi agotada, las solicitudes nuevas reciben `503 overloaded`. Sin un límite de memoria, este ajuste no tiene efecto. Consulta [Resiliencia](RESILIENCE.md#memoria). |
| `MEMORY_LIMIT` | `0` | La memoria que puede usar el servicio, en bytes. Al menos `16777216` (16 MiB). Con `0`, se aplica el límite del contenedor, si lo tiene. |
| `BREAKER_ENABLED`, `BREAKER_FAILURE_RATIO`, `BREAKER_MIN_CALLS`, `BREAKER_WINDOW`, `BREAKER_OPEN_FOR`, `BREAKER_HALF_OPEN_CALLS` | `true`, `0.5`, `20`, `10s`, `15s`, `3` | Configuración de los circuit breakers de los puertos de salida, cuando `dovela.json` los activa. La proporción va de `0.01` a `1`. Las ventanas de tiempo deben ser de al menos `1s`, y los recuentos de al menos `1`. Consulta [Resiliencia](RESILIENCE.md#circuit-breakers). |
| `BREAKER_PORTS` | ninguno | Valores propios para algunos puertos, como en `PaymentGateway failure_ratio=0.3 open_for=10s, Mailer enabled=false`. Como máximo 64 puertos. Consulta [Resiliencia](RESILIENCE.md#valores-para-un-puerto). |
| `DOCS_ENABLED` | activada, salvo en producción | |
| `DOCS_PREFIX` | `/_dovela` | La ruta bajo la que se sirve la documentación. Las rutas de la aplicación que estén bajo esta ruta se rechazan. |
| `DOCS_ACCESS_KEY` | | La clave para iniciar sesión en la documentación. Al menos 32 caracteres. Debe ser distinta de todas las claves de API, incluidas las que tienen nombre. Es opcional cuando hay inicio de sesión único configurado (`DOCS_OIDC_*`, consulta [Autenticación](AUTHENTICATION.md#iniciar-sesión-en-la-documentación)). La documentación necesita una de las dos opciones. |
| `DOCS_SIMULATION` | activada, salvo en producción | Solo se aplica mientras la documentación está activada. Necesita un simulador. `gormdovela.Setup` y `sqldovela.Setup` agregan uno. |
| `DOCS_INSECURE_COOKIE` | `false` | Quita la marca `Secure` de la cookie de sesión. Úsala solo para HTTP sin cifrar durante el desarrollo local. |
| `DOCS_LANGUAGE` | el idioma del servicio | `en` o `es`. El idioma en el que se abre la documentación. |
| `DOCS_READ_ROLES` | | **Obligatoria con inicio de sesión único** (`DOCS_OIDC_CLIENT_ID`) en todos los entornos. Indica los roles que pueden leer la documentación, separados por comas. Usa `*` para permitir que la lea cualquier cuenta del proveedor. Un lector sin ninguno de estos roles no obtiene sesión. Las sesiones abiertas con la clave de acceso no se ven afectadas. Consulta [Autenticación](AUTHENTICATION.md#iniciar-sesión-en-la-documentación). |
| `DOCS_SEND_ROLES`, `DOCS_SIMULATE_ROLES` | | Los roles que pueden enviar solicitudes reales y ejecutar simulaciones desde la documentación, separados por comas. Si no están definidas, puede hacerlo cualquier lector con sesión iniciada. Si están definidas, solo pueden hacerlo los lectores del inicio de sesión único que tengan alguno de los roles. Las sesiones abiertas con la clave de acceso no tienen roles. Consulta [Autenticación](AUTHENTICATION.md#iniciar-sesión-en-la-documentación). |
| `DOCS_SIMULATE_AS_ROLES` | | Los roles que pueden elegir el llamador con el que se ejecuta una simulación (su sujeto, sus alcances y sus claims), separados por comas. Cuando no está definida, nadie puede. `*` permite a cualquier lector de inicio de sesión único que pueda simular. Las sesiones abiertas con la clave de acceso nunca pueden. Consulta [Seguridad](SECURITY.md#simulaciones). |
| `DOCS_DEAD_LETTER_ROLES` | | Los roles que pueden ver, reencolar y descartar mensajes muertos en la documentación (con `WithDeadLetters`), separados por comas. Si no está definida, puede hacerlo cualquier lector de la documentación. Si está definida, solo pueden hacerlo los lectores del inicio de sesión único que tengan alguno de los roles. Consulta [Transportes](TRANSPORTS.md#la-página-de-mensajes-muertos). |
| `DOCS_TASK_ROLES` | | Lo mismo para las tareas programadas (con `WithTasks`). Indica los roles que pueden verlas, ejecutarlas y pausarlas. Consulta [Tareas programadas](SCHEDULING.md#la-página-de-la-documentación). |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` o `error`. |
| `LOG_FORMAT` | `json` | `json` o `text`. |
| `AUDIT_LOG` | `false` | Escribe un registro `audit` por cada solicitud que cambia el estado y por cada respuesta `401`/`403`. Consulta [Observabilidad](OBSERVABILITY.md#log-de-auditoría). |
| `AUDIT_USER_AGENT` | `false` | Agrega el `User-Agent` del cliente a los registros de auditoría. Necesita `AUDIT_LOG` o `WithAuditSink`; sin ellos, se registra una advertencia al arrancar. Consulta [Observabilidad](OBSERVABILITY.md#tus-propios-registros-de-auditoría). |

### Patrones de origen

`HTTP_CORS_ORIGINS` lista orígenes completos. `HTTP_CORS_ORIGIN_PATTERNS` permite los subdominios directos de un dominio con una sola entrada. Úsala cuando cada cliente o cada entorno tiene su propio subdominio.

- Una entrada tiene la forma `https://*.example.com` o `https://*.example.com:8443`. El esquema es `https` o `http`. El `*` es toda la primera etiqueta del host. El dominio se escribe en minúsculas, tiene al menos un punto y no es una dirección IP. Escribe un nombre internacional en su forma `xn--`. El puerto predeterminado del esquema (`:443` con `https`, `:80` con `http`) cuenta como si no hubiera puerto, porque los navegadores no lo envían. Cualquier otra entrada impide que el servicio inicie.
- El `*` representa exactamente una etiqueta, como en un certificado TLS. `https://*.example.com` permite `https://app.example.com`. No permite `https://example.com`, `https://a.b.example.com`, `http://app.example.com` ni `https://app.example.com:8443`. Esto difiere de `HTTP_ALLOWED_HOSTS`, donde `*.example.com` coincide con un subdominio de cualquier profundidad.
- Un origen que un patrón permite recibe los mismos encabezados CORS que un origen listado por nombre.
- Un patrón confía en todos los subdominios. Esto incluye un subdominio olvidado que controla otra persona, por ejemplo mediante un registro DNS que todavía apunta a un servicio que ya no usas. Nunca escribas un patrón sobre un sufijo público como `*.co.uk` o `*.github.io`. Dovela no puede detectarlo.
- Por este motivo, un patrón no concede lo que requiere un origen listado por nombre. Un WebSocket cuyo handshake lleva una cookie o un certificado de cliente solo se abre desde el mismo host o desde un origen de `HTTP_CORS_ORIGINS` (consulta [Tiempo real](REALTIME.md#seguridad)). Lo mismo se aplica a `HTTP_CORS_PRIVATE_NETWORK`.
- Una entrada de `HTTP_CORS_ORIGINS` que contiene un `*` y no es solo `*`, como `https://*.example.com`, no coincide con ningún origen. El servicio registra una advertencia al iniciar.

Con `HTTP_CORS_PRIVATE_NETWORK=true`, una solicitud preflight que lleva `Access-Control-Request-Private-Network: true` recibe `Access-Control-Allow-Private-Network: true`, pero solo cuando `HTTP_CORS_ORIGINS` lista su origen por nombre. El encabezado permite que una página pública llegue a un servicio de una red privada, así que `*` y los patrones no bastan. Los navegadores están reemplazando este mecanismo por una solicitud de permiso (Local Network Access), así que el ajuste puede no tener efecto en los navegadores actuales.

`contrib/redisdovela` agrega dos variables más. `REDIS_DOCS_STATE` comparte las sesiones de la documentación entre réplicas. `REDIS_APIKEY_REVOCATION` revoca claves de API con nombre en todas las réplicas. Consulta [más abajo](#límites-de-solicitudes-compartidos-redisdovela).

### Reglas de producción

En producción (`APP_ENV=production`), el servicio se niega a iniciar en cualquiera de estos casos:
- Las simulaciones están activadas. Esto significa `DOCS_SIMULATION=true` con la documentación activada, o un simulador agregado en código con `WithSimulator`.
- `DOCS_INSECURE_COOKIE` es true mientras la documentación está activada.
- `LOG_LEVEL` es `debug`.
- `HTTP_CORS_ORIGINS` es `*`.
- `HTTP_TRUSTED_PROXIES` contiene un rango más amplio que `/8` (IPv4) o `/16` (IPv6), como `0.0.0.0/0` o `::/0`. Un rango así confiaría en el `X-Forwarded-For` de casi cualquier origen. Cualquier cliente podría entonces elegir su propia IP y evitar el límite de solicitudes (rate limit) por IP.

Las integraciones agregan sus propias reglas. `Run` las comprueba junto con las demás:

| Paquete | Obligatorio en producción |
|---|---|
| `gormdovela/sqlserver`, `sqldovela/sqlserver` | `DB_ENCRYPT` es `true` o `strict`, y `DB_TRUST_SERVER_CERTIFICATE` es false. |
| `gormdovela/postgres`, `sqldovela/postgres` | `DB_SSLMODE` es `verify-full` o `verify-ca`. |
| `gormdovela/mysql`, `sqldovela/mysql` | `DB_TLS` es `true`. |
| `oidcdovela` | `OIDC_ISSUER`, `OIDC_EXTRA_ISSUERS`, `OIDC_JWKS_URL`, `OIDC_INTROSPECTION_URL`, `OIDC_TOKEN_URL`, `DOCS_OIDC_ISSUER` y `DOCS_OIDC_REDIRECT_URL` usan `https`. |
| `redisdovela` | `REDIS_URL` incluye credenciales. Además usa `rediss://`, salvo con `REDIS_PLAINTEXT=true`. |
| `grpcdovela` | `GRPC_TLS_CERT_FILE` y `GRPC_TLS_KEY_FILE` están definidas, o `grpcdovela.WithTLSConfig` aporta una configuración TLS, salvo con `GRPC_PLAINTEXT=true`. Esta comprobación la hace `grpcdovela.Setup`, porque solo esa función ve las opciones. |
| `rabbitdovela` | `RABBITMQ_URL` incluye una cuenta distinta de `guest`, con contraseña. Además usa `amqps://`, salvo con `RABBITMQ_PLAINTEXT=true`. |
| `kafkadovela` | `KAFKA_TLS=true`, salvo con `KAFKA_PLAINTEXT=true`. Una conexión sin credenciales se registra como advertencia. |

### Advertencias al iniciar

Algunos ajustes funcionan, pero requieren atención. El servicio los registra como advertencias al iniciar, en lugar de negarse a iniciar:
- Producción sin TLS (`HTTP_TLS_CERT_FILE`) y sin proxy de confianza (`HTTP_TRUSTED_PROXIES`). En este caso, el tráfico puede viajar sin cifrar.
- Un rango amplio de proxies de confianza fuera de producción.
- Una clave de `API_KEYS` fácil de adivinar. Esto significa menos de 8 caracteres distintos, o un patrón corto que se repite.
- Una clave de API con nombre que ya venció o que vence en los próximos 14 días. Una clave vencida se rechaza. Las claves se comprueban de nuevo después de cada recarga.
- Claves de API con nombre que tienen alcances mientras ningún endpoint declara `//dovela:scope` ni `//dovela:anyscope`. En este caso, los alcances no restringen nada.
- Un listener de socket unix sin `unix` en `HTTP_TRUSTED_PROXIES`.
- `HTTP_ENDPOINT_RATE_LIMITS=false` en producción, cuando un endpoint declara `//dovela:ratelimit`.
- Un certificado TLS que vence en los próximos 14 días. Un certificado vencido se registra como error.
- `API_KEYS_RELOAD` sin archivos de claves.
- Revocación de claves de API sin claves con nombre.
- Roles de la documentación (`DOCS_READ_ROLES`, `DOCS_SEND_ROLES`, `DOCS_SIMULATE_ROLES`, `DOCS_DEAD_LETTER_ROLES`, `DOCS_TASK_ROLES`) sin inicio de sesión único.
- `DOCS_SIMULATE_AS_ROLES` sin inicio de sesión único, donde no tiene efecto, o definida como `*`, que permite elegir el llamador a todos los lectores que pueden simular.
- La página de mensajes muertos (`WithDeadLetters`) sin `DOCS_DEAD_LETTER_ROLES`, o la página de tareas programadas (`WithTasks`) sin `DOCS_TASK_ROLES`, en producción o con inicio de sesión único.
- Endpoints de streams de eventos mientras `HTTP_MAX_CONNECTIONS` está definida y `HTTP_MAX_STREAMS` es `0` o no está por debajo de ella. En este caso, los streams podrían ocupar todas las conexiones. Cuando la protección de memoria fija el tope, el límite de streams se reduce solo, así que no hace falta la advertencia.
- `AUDIT_USER_AGENT` mientras el registro de auditoría está apagado (`AUDIT_LOG` o `WithAuditSink`).
- `HTTP_MAX_FILE_BYTES` por encima de un octavo del límite de memoria, cuando un endpoint responde con un archivo. Unos pocos archivos grandes a la vez podrían agotar la memoria.
- `HTTP_RESPONSE_BUDGET` sin una cota de cuerpos de solicitud (`HTTP_BODY_MEMORY`, o la protección de memoria con un límite de memoria). El ajuste no tiene efecto.
- `HTTP_CONNECTIONS_DRAIN_AT` sin un tope de conexiones (`HTTP_MAX_CONNECTIONS`, o la protección de memoria con un límite de memoria). El ajuste no tiene efecto.
- Una entrada de `HTTP_CORS_ORIGINS` que contiene un `*` y no es solo `*`. No coincide con ningún origen. Usa `HTTP_CORS_ORIGIN_PATTERNS`.
- `HTTP_H2C` junto con `HTTP_TLS_CERT_FILE`, donde no tiene efecto, o sin `HTTP_TRUSTED_PROXIES`. HTTP/2 sin TLS está pensado para un proxy delante del servicio.
- En producción, `HTTP_H2_MAX_CONCURRENT_STREAMS` por encima de 100 mientras `HTTP_MAX_IN_FLIGHT` es `0`. Una conexión puede entonces ejecutar esa cantidad de solicitudes a la vez, y nada limita las solicitudes en curso.
- `HTTP_TLS_CLIENT_CA_RELOAD` sin `HTTP_TLS_CLIENT_CA_FILE`.
- `HTTP_IDEMPOTENCY_MAX_BYTES` por encima de 1 MiB con un almacén de idempotencia compartido, que no tiene un tope propio (consulta [IDEMPOTENCY.md](IDEMPOTENCY.md#límites)).
- Una diferencia entre `dovela.json` y los ajustes. La documentación muestra `Idempotency-Key` mientras `HTTP_IDEMPOTENCY` está desactivada. `HTTP_IDEMPOTENCY` está activada mientras la documentación no muestra el encabezado. `HTTP_MAX_IN_FLIGHT` está definida mientras ningún endpoint lista `503 overloaded` (`resilience.overload`).

## HTTPS, hosts y conexiones

**HTTPS.** Cuando `HTTP_TLS_CERT_FILE` y `HTTP_TLS_KEY_FILE` están definidas, el servidor sirve HTTPS y HTTP/2 en `HTTP_PORT`. Define ambas variables o ninguna. La versión mínima es TLS 1.2. Con TLS 1.2, el servidor ofrece solo suites de cifrado AEAD con secreto perfecto hacia adelante (ECDHE con AES-GCM o ChaCha20-Poly1305, sin CBC). Con TLS 1.3, usa las suites que elige Go. Los archivos se leen al iniciar, y un par ausente o inválido impide que el servicio inicie. Después, el servidor vuelve a comprobar los archivos como máximo una vez por minuto. Por eso, un certificado renovado por cert-manager o certbot se sirve sin reiniciar. Si el par nuevo no se puede cargar, por ejemplo porque la clave se escribió antes que su certificado, el servidor sigue usando el par anterior y registra un error. El servidor envía `Strict-Transport-Security` en las respuestas HTTPS. En las respuestas HTTP sin cifrar, solo envía este encabezado cuando un proxy de confianza informa `X-Forwarded-Proto: https` (o `proto=https` en `Forwarded`, cuando `HTTP_CLIENT_IP_HEADER` es `Forwarded`). El comando `healthcheck` usa HTTPS cuando `HTTP_TLS_CERT_FILE` está definida. Si no defines estas variables, termina TLS en un proxy o ingress y agrega ese proxy a `HTTP_TRUSTED_PROXIES`.

**Hosts permitidos.** `HTTP_ALLOWED_HOSTS` lista los valores de `Host` que atiende el servidor. Cada entrada puede ser un nombre (`api.example.com`) o una dirección IP (`10.0.0.7`, `[2001:db8::1]`). Ambos tipos pueden incluir un puerto (`api.example.com:8443`). Sin puerto, cualquier puerto coincide. Una entrada con el puerto `443` o `80` también coincide con un `Host` sin puerto, porque los clientes omiten el puerto predeterminado de su esquema. `*.example.com` coincide con todos los subdominios, pero no con `example.com`. Las comparaciones no distinguen mayúsculas de minúsculas e ignoran un punto final. Las solicitudes para otros hosts reciben `421 misdirected_request`. Este ajuste protege contra el DNS rebinding. En este ataque, una página hostil hace que un navegador de la red del lector llame al servicio con el nombre de host del atacante. La protección es más importante para la interfaz de documentación. `/healthz` y `/readyz` responden a cualquier host, porque las sondas usan las IP de los pods. Las llamadas hechas con `Server.Invoke` no tienen host y no se comprueban.

**Conexiones.** `HTTP_MAX_CONNECTIONS` limita la cantidad de conexiones abiertas. Con la [protección de memoria](RESILIENCE.md#memoria) y un límite de memoria, se aplica un tope aunque la variable no esté definida. Cuando se alcanza el tope y se conecta un cliente nuevo, el servidor cierra la conexión keep-alive que lleva más tiempo inactiva y le da su lugar al cliente nuevo. Esto impide que los clientes que mantienen conexiones inactivas dejen fuera a los demás. Si no hay ninguna conexión inactiva, el servidor cierra la conexión que lleva más tiempo esperando su solicitud, una vez que esperó más de un segundo. Esa conexión todavía está recibiendo sus encabezados. Esto impide que los clientes que envían encabezados lentamente acaparen el tope. Cuando no se puede cerrar ninguna conexión, el servidor deja de aceptar conexiones hasta que una se cierre, quede inactiva o supere esa espera. Mientras tanto, los clientes nuevos esperan en la cola del sistema operativo, así el servicio no se queda sin descriptores de archivo. Detrás de un proxy o un balanceador de carga, que envía solicitudes completas, no se da ninguno de los dos casos. Una solicitud en curso nunca se interrumpe, porque los tiempos límite de la solicitud ya la acotan. Sin embargo, una solicitud que llega a una conexión inactiva justo cuando el servidor la cierra falla. Lo mismo ocurre cuando `HTTP_IDLE_TIMEOUT` cierra una conexión. Los clientes HTTP reintentan esas solicitudes cuando son idempotentes. Por debajo del tope, una conexión que todavía no envió ninguna solicitud se cierra después de `HTTP_READ_HEADER_TIMEOUT`. `HTTP_MAX_IN_FLIGHT` define el tope de solicitudes.

**Cierre anticipado.** En el tope, el servidor cierra cualquier conexión que esté inactiva en ese momento, incluso una que quedó inactiva hace un instante y que su cliente está por usar. `HTTP_CONNECTIONS_DRAIN_AT` hace que las conexiones terminen antes y en orden. Su valor es un porcentaje del tope, de `50` a `99`. Empieza con `90`. Cuando las conexiones abiertas llegan a esa proporción, el servidor hace dos cosas cada vez que empieza una respuesta:

1. Cierra conexiones que nadie está esperando. Primero cierra las que llevan más de un segundo inactivas, empezando por la que lleva más tiempo. Después cierra las que llevan más de un segundo abiertas sin enviar una solicitud. Cierra solo las necesarias para quedar por debajo del umbral, y revisa las conexiones como máximo cada 100 ms. Una conexión que lleva menos de un segundo inactiva no se toca, porque es probable que su cliente la use otra vez. Tampoco se toca una conexión que recibió bytes durante el último segundo, porque por ella está llegando una solicitud.
2. Si la cantidad sigue en el umbral, las respuestas por HTTP/1.1 llevan `Connection: close`. La conexión termina después de su respuesta, y el cliente abre una nueva para su siguiente solicitud, así que ninguna solicitud se pierde. Las respuestas por HTTP/2 no se marcan. Una conexión HTTP/2 lleva muchas solicitudes a la vez, y terminarla descartaría las solicitudes que el cliente acaba de enviar por ella. Un cliente no siempre puede enviarlas otra vez. Por eso, una conexión HTTP/2 termina solo en el paso 1, cuando no lleva ninguna solicitud.

El handshake de un WebSocket y una respuesta que ya tiene un encabezado `Connection` se dejan como están. Mientras se aplica el paso 2, cada solicitud HTTP/1.1 paga una conexión nueva, así que mantén alto el umbral. Las conexiones que las solicitudes mantienen ocupadas cuentan hasta que sus propios tiempos límite las terminan (`HTTP_READ_HEADER_TIMEOUT`, `HTTP_READ_TIMEOUT`, `HTTP_REQUEST_TIMEOUT`). Una conexión que lleva un [stream de eventos o un WebSocket](REALTIME.md) sigue abierta mientras su cliente quiera, y el servidor no puede terminarla aquí. Esa conexión no se cuenta: se descuenta del tope y de la cantidad, y el porcentaje se aplica al resto. Con un tope de 1000 y 400 conexiones con streams, un valor de `90` empieza el cierre anticipado a partir de 940 conexiones. El servidor nunca lo empieza con menos de dos conexiones del otro tipo. Una solicitud cuyos primeros bytes llegan en el mismo momento en que el paso 1 cierra su conexión falla igual, como ocurre con `HTTP_IDLE_TIMEOUT`. El ajuste necesita un tope de conexiones y un listener que el servidor envuelve (`ListenAndServe` o `Serve`). Sin un tope no hace nada, y el servicio registra una advertencia al iniciar. Está desactivado por defecto.

**Límites del protocolo** (siempre activos). Los encabezados de la solicitud se limitan a 32 KiB (`HTTP_MAX_HEADER_BYTES`). Una conexión HTTP/2 lleva como máximo 100 solicitudes al mismo tiempo (`HTTP_H2_MAX_CONCURRENT_STREAMS`). El servidor lee los encabezados antes de comprobar nada de una solicitud, así que cada conexión abierta puede hacer que retenga esa cantidad de memoria. Por eso, un valor mayor que cualquiera de los dos predeterminados necesita un tope de conexiones, y la [protección de memoria](RESILIENCE.md#memoria) lo cuenta. Con HTTP/2, la protección no cuenta por completo los valores predeterminados (consulta la misma sección). Aumentar el tamaño de los encabezados no aumenta el límite de los tokens bearer, que sigue en 8 KiB. `OPTIONS *` pasa por el middleware (encabezados de seguridad, logs, límites de solicitudes), y el servidor lo responde con `204` y un encabezado `Allow`. Un cuerpo de solicitud con un `Content-Encoding` distinto de `identity` se rechaza con `415 unsupported_content_encoding`. Go nunca descomprime los cuerpos de solicitud, así que sin esta regla un cuerpo comprimido llegaría al decodificador JSON. `Server.Invoke` rechaza esos cuerpos de la misma manera.

**Tu propio listener.** `srv.Serve(ctx, listener)` funciona como `ListenAndServe`, pero usa un listener que abriste tú. Algunos ejemplos son la activación por socket de systemd, un socket unix o el puerto `0` en pruebas. Aplica el mismo TLS, los mismos límites y la misma parada ordenada. Las conexiones de un socket unix no llevan dirección de cliente. Si un proxy se conecta por un socket unix, agrega `unix` a `HTTP_TRUSTED_PROXIES` para que se usen sus encabezados `X-Forwarded-For` y `X-Forwarded-Proto`. Si no lo haces, todos los clientes comparten un mismo límite de solicitudes y se registran como `@`, y el servidor registra una advertencia al iniciar.

### Certificados de cliente

Con `HTTP_TLS_CLIENT_CA_FILE`, el servidor pide un certificado a cada cliente durante el handshake TLS (TLS mutuo). El archivo contiene, en formato PEM, las autoridades de certificación que firman los certificados de tus clientes. El ajuste requiere `HTTP_TLS_CERT_FILE` y `HTTP_TLS_KEY_FILE`. Un archivo sin un certificado válido impide que el servicio inicie.

- Un certificado que no encadena con el archivo, que venció o que no está destinado a la autenticación de clientes hace fallar el handshake. Un cliente sin certificado completa el handshake.
- Con `HTTP_TLS_CLIENT_AUTH=required`, el valor predeterminado, toda solicitud sin un certificado verificado recibe `403 client_certificate_required`, y el servidor cierra la conexión. Las únicas excepciones son `GET` y `HEAD` en `/healthz` y `/readyz`, para que las sondas y el comando `healthcheck` funcionen sin certificado. La comprobación se ejecuta antes de CORS, de los límites de solicitudes y de la autenticación, y cubre la documentación.
- Esto difiere de los servidores que rechazan a ese cliente en el handshake. Aquí, un cliente sin certificado llega al servidor y puede leer los dos endpoints de salud, y nada más. Si necesitas el rechazo en el handshake, termina TLS en un proxy.
- Con `HTTP_TLS_CLIENT_AUTH=optional`, ninguna solicitud se rechaza por falta de certificado. La aplicación decide con `dovela.ClientCertificate(ctx)`, que devuelve el certificado verificado o nil. Consulta [Autenticación](AUTHENTICATION.md#notas-de-seguridad).
- Un cliente TLS que solo tiene un certificado de una autoridad que el archivo no lista normalmente no envía ninguno. Se lo trata entonces como a un cliente sin certificado.
- Los navegadores no envían certificado con las solicitudes preflight de CORS. Usa `optional` para una API a la que llaman páginas de otros orígenes.
- Las llamadas hechas con `Server.Invoke`, y los transportes construidos sobre él, no se comprueban. gRPC tiene su propio ajuste. Las solicitudes que la consola de la documentación ejecuta para un lector no se comprueban de nuevo, porque la solicitud del propio lector ya se comprobó.
- El certificado no forma parte de la identidad del llamador (`Principal`), y OpenAPI y la documentación no describen el requisito. El log de acceso muestra el sujeto del certificado como `client_cert`.
- Un navegador adjunta un certificado de cliente por sí solo, como hace con una cookie. Consulta las reglas que se derivan de esto en [Seguridad](SECURITY.md#api).
- No se comprueban listas de revocación (CRL, OCSP). Usa certificados de vida corta, o reemplaza la autoridad.

**Cambiar las autoridades sin reiniciar.** Con `HTTP_TLS_CLIENT_CA_RELOAD`, el servidor comprueba si el archivo cambió, como máximo una vez por intervalo, cuando se conecta un cliente o llega una solicitud por una conexión que presentó un certificado.

- Una versión nueva se acepta solo cuando todo el archivo es válido: como máximo 1 MiB, al menos un certificado, todos los certificados legibles y ningún bloque cortado. En otro caso, las autoridades actuales siguen en uso. El error se registra de inmediato y después como máximo cada 10 minutos mientras el archivo siga siendo inválido. El log nunca contiene el contenido del archivo. Una versión aceptada se registra en `INFO` como `dovela: client CA reloaded`.
- Una conexión abierta antes del cambio se comprueba de nuevo en su siguiente solicitud. Si su certificado ya no encadena con el archivo, la solicitud recibe `403 client_certificate_required` y la conexión se cierra, en ambos modos. Un stream de eventos o un WebSocket abierto se comprueba junto con sus credenciales, cada `HTTP_STREAM_RECHECK` (30 segundos).
- Por lo tanto, una autoridad eliminada sigue siendo utilizable durante el intervalo como máximo, más aproximadamente `HTTP_STREAM_RECHECK` para los streams abiertos.
- Esto se aplica a las conexiones cuyo TLS configura el servidor (`ListenAndServe` y `Serve`). Una aplicación que sirve `Handler()` con su propia configuración de TLS la recarga por su cuenta.
- Quien puede escribir el archivo decide en quién se confía, y con la recarga el cambio se aplica dentro del intervalo en lugar de en el siguiente reinicio. Monta el archivo como solo lectura, y reemplázalo de forma atómica (escribe un archivo nuevo y renómbralo), como hace Kubernetes con los secretos.

## Compresión

`HTTP_COMPRESSION=true` hace que el servidor comprima las respuestas JSON con gzip. Está desactivada por defecto. Un proxy delante del servicio puede comprimir en su lugar, y es donde conviene comprimir todo lo que no es JSON.

Una respuesta se comprime cuando se cumplen todas estas condiciones:

- Su cuerpo es JSON que escribió el servidor: el resultado de un handler, un documento de problema o la repetición de una respuesta guardada. Los archivos, los streams de eventos, los WebSockets y los bytes que un handler escribe por su cuenta nunca se comprimen.
- El cuerpo tiene al menos `HTTP_COMPRESSION_MIN_BYTES` bytes (1024 por defecto).
- La solicitud acepta gzip en `Accept-Encoding`, con un peso mayor que 0.
- La respuesta no tiene `Content-Encoding` ni `Content-Range`, y su estado no es `206`.
- La respuesta no tiene un `ETag` fuerte, ni un resumen de su cuerpo (`Content-Digest`, `Repr-Digest`, `Digest` o `Content-MD5`), ni `Cache-Control: no-transform`.
- La solicitud no tiene el encabezado `Range` y no es un `HEAD`. La respuesta a un `HEAD` tiene la longitud del cuerpo sin comprimir.
- La solicitud no lleva una credencial que un navegador adjunta por sí solo (consulta más abajo).
- La solicitud viene de un cliente HTTP. Las llamadas hechas con `Server.Invoke`, gRPC y mensajería, y las solicitudes de la consola de la documentación, nunca se comprimen.

Una respuesta comprimida tiene `Content-Encoding: gzip`, el `Content-Length` de los bytes comprimidos y `Vary: Accept-Encoding`. Una respuesta que otro cliente habría recibido comprimida también tiene el encabezado `Vary`. También lo tiene el `304` que responde a una solicitud condicional por una respuesta así. Si la compresión no reduce el cuerpo, el cuerpo se envía como está. El log de acceso cuenta los bytes que se enviaron.

**ETag y resúmenes.** Una respuesta con un `ETag` fuerte nunca se comprime. Una etiqueta fuerte nombra los bytes exactos del cuerpo, y los clientes la devuelven en `If-Match`. Un cuerpo comprimido necesitaría otra etiqueta, que `If-Match` no aceptaría. Las etiquetas del paquete `etag` son fuertes, así que las respuestas de las [solicitudes condicionales](CONVENTIONS.md#solicitudes-condicionales-etag) se envían como están, e `If-Match` e `If-None-Match` funcionan igual que sin compresión. Una respuesta con una etiqueta débil (`W/"abc"`) se comprime, y su etiqueta no cambia. Una respuesta con un resumen de su cuerpo tampoco se comprime, porque el resumen dejaría de coincidir con los bytes que se envían. Una respuesta con `Cache-Control: no-transform` se envía como está, así que un handler puede usar ese encabezado para que una respuesta no se comprima. El servidor no agrega `Vary: Accept-Encoding` a estas respuestas, porque son iguales para todos los clientes.

**Credenciales.** Cuando una respuesta contiene un secreto junto a un texto que eligió un atacante, su tamaño comprimido revela el secreto poco a poco (el ataque BREACH). El atacante necesita que el navegador de la víctima envíe solicitudes con una credencial que el navegador adjunta por sí solo. Por eso, el servidor nunca comprime la respuesta a una solicitud en un endpoint que lee una cookie, por una conexión que presentó un certificado de cliente, o con un encabezado `Authorization` cuyo esquema no es `Bearer`. Un navegador nunca adjunta por sí solo una clave de API ni un token bearer, así que esas respuestas se comprimen. [Seguridad](SECURITY.md#api) lista lo que estas reglas no cubren.

**Costo.** La compresión consume tiempo de procesador por cada respuesta, y cerca de 1,25 MiB de memoria por cada respuesta que se está comprimiendo. El servidor comprime como máximo una respuesta por procesador al mismo tiempo, y nunca más de 16. Con un límite de memoria, los compresores ocupan como máximo un dieciseisavo de él, la [protección de memoria](RESILIENCE.md#memoria) los descuenta de la parte de las conexiones, y el servicio no inicia cuando el límite no alcanza para un compresor (un límite menor que 20 MiB). Cuando todos los compresores están ocupados, o mientras la memoria está casi agotada, las respuestas se envían como están. Una copia comprimida cuyo búfer supera 64 KiB toma el tamaño de ese búfer de `HTTP_BODY_MEMORY` mientras se escribe. Todas estas copias juntas toman como máximo un cuarto de `HTTP_BODY_MEMORY`, así que los clientes que leen despacio respuestas comprimidas no pueden agotar el espacio de los cuerpos de solicitud. Cuando no hay espacio, el cuerpo se envía como está. Las páginas de la documentación tienen su propia compresión, que este ajuste no cambia.

## Detrás de un proxy inverso

Sin `HTTP_TRUSTED_PROXIES`, el servicio ve la dirección del proxy como el cliente de cada solicitud. Entonces todos los clientes comparten un mismo límite de solicitudes, los logs y los registros de auditoría muestran solo el proxy, y los llamadores anónimos comparten un único scope de [claves de idempotencia](IDEMPOTENCY.md). Lista la dirección o la subred del proxy en `HTTP_TRUSTED_PROXIES`, pero solo si ese proxy sobrescribe o agrega `X-Forwarded-For`. El servidor usa `X-Forwarded-For` y `X-Forwarded-Proto` solo cuando vienen de esas direcciones. Cuando un par con una dirección privada, de loopback, link-local o compartida (`100.64.0.0/10`) envía `X-Forwarded-For` y no está listado, el servidor registra una advertencia, como mucho una vez por hora. La advertencia nombra al par y nunca al encabezado.

El servidor lee `X-Forwarded-For` desde la derecha y se detiene en la primera dirección que no es de confianza. Por eso, un valor que el propio cliente envió delante de la entrada del proxy no puede cambiar el resultado.

**Otros encabezados.** De forma predeterminada, `X-Real-IP` y `Forwarded` no se leen. Si tu proxy nombra al cliente en uno de ellos, define `HTTP_CLIENT_IP_HEADER`. El servidor lee entonces solo ese encabezado, e ignora por completo los otros dos. Por eso, no se puede engañar a un proxy que define un encabezado y deja pasar los demás tal como los envió el cliente.

| El proxy | Define | `HTTP_CLIENT_IP_HEADER` |
|---|---|---|
| nginx con `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for`, HAProxy con `option forwardfor`, Traefik, Caddy, Envoy y la mayoría de los balanceadores de carga en la nube | `X-Forwarded-For`, agregado a lo que envió el cliente | `X-Forwarded-For` (el valor predeterminado) |
| nginx con `proxy_set_header X-Real-IP $remote_addr` | `X-Real-IP`, sobrescrito | `X-Real-IP` |
| HAProxy con `option forwarded`, o un proxy que sigue el RFC 7239 | `Forwarded`, agregado | `Forwarded` |

- `X-Real-IP` debe aparecer una sola vez y contener una sola dirección. Describe un único salto. Úsalo solo cuando el proxy de confianza lo sobrescribe. Si el proxy deja pasar el encabezado del propio cliente, el cliente elige su dirección. Una dirección con zona (`fe80::1%eth0`) no se acepta en `X-Real-IP` ni en `Forwarded`.
- `Forwarded` se lee desde la derecha, como `X-Forwarded-For`. El servidor lee el parámetro `for` de cada elemento y se detiene en la primera dirección que no es de confianza. Un elemento sin dirección (`for=unknown`, `for=_hidden`, o un texto que no es un elemento) termina la lectura. Se examinan como máximo los últimos 64 elementos. El esquema es el `proto` del último elemento.
- Las llamadas hechas con `Server.Invoke` siguen el mismo ajuste: conservan el encabezado configurado y descartan los otros dos.
- La advertencia sobre un par que no está listado también cubre el encabezado configurado.

**HTTP/2 desde el proxy.** Con `HTTP_H2C=true`, el servidor también acepta HTTP/2 sin TLS en `HTTP_PORT`, junto con HTTP/1.1. El proxy puede entonces enviar muchas solicitudes por una sola conexión. El cliente debe empezar directamente con HTTP/2 (prior knowledge). No se ofrece el handshake `Upgrade: h2c`. En Traefik, esto es una URL de servidor con el esquema `h2c://`. En Envoy, es un cluster con opciones de protocolo HTTP/2.

- Actívalo solo detrás de un proxy en una red privada. Quien puede llegar al puerto puede usar HTTP/2 sin TLS, y el servicio registra una advertencia cuando `HTTP_TRUSTED_PROXIES` está vacía.
- Una conexión del proxy lleva las solicitudes de muchos clientes. Los límites por cliente dependen de la dirección del cliente que envía el proxy, como con HTTP/1.1. El tope de conexiones cuenta la conexión una sola vez, y `HTTP_H2_MAX_CONCURRENT_STREAMS` limita sus solicitudes.
- El handshake de un WebSocket necesita HTTP/1.1. Por HTTP/2 recibe `426`, así que haz que el proxy use HTTP/1.1 para esas rutas. Los streams de eventos funcionan por HTTP/2.
- Cuando un cliente se va, el proxy cancela su solicitud en la conexión compartida. El servicio lo ve como un cliente que se desconectó: el contexto de la solicitud se cancela, y el log de acceso muestra `499`.

En Docker Compose, asigna a la red una subred fija y lístala. Deja en esa red solo el proxy y el servicio, porque cada miembro de la subred es de confianza.

```nginx
location /api/ {
    proxy_pass         http://api:8080;
    proxy_set_header   Host              $host;
    proxy_set_header   X-Forwarded-For   $proxy_add_x_forwarded_for;
    proxy_set_header   X-Forwarded-Proto $scheme;
}
```

```yaml
services:
  api:
    environment:
      HTTP_TRUSTED_PROXIES: 172.30.0.0/24
    networks: [edge]
networks:
  edge:
    ipam:
      config:
        - subnet: 172.30.0.0/24
```

Cuando el proxy sirve las páginas y la API en el mismo origen, los navegadores no hacen llamadas entre orígenes. Deja `HTTP_CORS_ORIGINS` vacía.

## Bases de datos: gormdovela

`gormdovela.Settings` configuran el pool de conexiones:

| Variable | Valor por defecto |
|---|---|
| `DB_MAX_OPEN_CONNS` | `20`. Al menos `1` |
| `DB_MAX_IDLE_CONNS` | `10`. Como máximo `DB_MAX_OPEN_CONNS` |
| `DB_CONN_MAX_LIFETIME` | `30m`. Con `0`, las conexiones se conservan sin importar su antigüedad |
| `DB_CONN_MAX_IDLE_TIME` | `5m`. Con `0`, las conexiones inactivas se conservan sin importar cuánto esperen |
| `DB_CONNECT_TIMEOUT` | `10s`. Al menos `1s`. Limita el primer ping. Los paquetes de dialecto también la leen, en segundos enteros, para limitar la conexión y el inicio de sesión. No limita las sentencias |
| `DB_SLOW_QUERY_THRESHOLD` | `500ms`. Las sentencias más lentas se registran como advertencias. `0` lo desactiva |

`gormdovela.Setup(svc, dialector, settings)` hace lo siguiente:
- abre la base de datos y define el tamaño del pool;
- instrumenta la base de datos para trazas y simulaciones;
- registra los errores de SQL y las sentencias lentas sin los valores de sus argumentos;
- agrega la comprobación de disponibilidad `database`, y agrega el simulador cuando las simulaciones están activadas;
- cierra el pool cuando el servicio se detiene.

Si la base de datos está caída al iniciar, el servicio inicia de todos modos. Informa que no está listo hasta que se pueda acceder a la base de datos.

Mientras no se puede acceder a la base de datos, cada sentencia y transacción de una base de datos abierta con `Open` o `Setup` falla con `gormdovela.ErrUnavailable`. Hay una excepción. Un COMMIT, o una escritura fuera de una transacción, que pueda haber llegado al servidor conserva su propio error (`500`). Esto evita que un reintento la aplique dos veces. Consulta [Escrituras en duda](DATABASES.md#escrituras-en-duda). Este comportamiento cubre una base de datos caída o que se está reiniciando, una conexión fallida y una red caída. Los clientes reciben `503 database_unavailable` con `Retry-After: 5` en lugar de `500 internal_error`, para que sepan que deben reintentar. El error original queda en el log. Una solicitud cancelada o que agotó su tiempo conserva su propia respuesta. Cuando importas un paquete de dialecto (`gormdovela/sqlserver`, `gormdovela/postgres` o `gormdovela/mysql`), también se reconocen los errores propios del servidor que indican "no disponible por el momento". Algunos ejemplos son el error 4060 de SQL Server y el error `57P03` de PostgreSQL. Para documentar la respuesta 503 en cada endpoint que usa la base de datos, define `"database": {"outages": true}` en `dovela.json`. Una transacción que el servidor aborta por un conflicto con otra transacción, como un deadlock, recibe una respuesta distinta. Recibe `503 transaction_conflict` con `Retry-After: 1`, porque el servidor ya la revirtió. `"conflicts": true` documenta esta respuesta. Consulta [Conflictos](DATABASES.md#conflictos).

`gormdovela.Open` hace lo mismo sin un `Service`. Está pensado para herramientas y pruebas. Construye sus settings con `gormdovela.DefaultSettings()` y cambia lo que necesites. Un valor `gormdovela.Settings{}` escrito en código tiene valores cero. Con `MaxIdleConns` en cero, el pool no conserva conexiones inactivas, así que cada sentencia abre una nueva. `sqldovela.DefaultSettings()` hace lo mismo para `sqldovela`.

### SQL Server: gormdovela/sqlserver

| Variable | Valor por defecto | |
|---|---|---|
| `DB_HOST`, `DB_NAME`, `DB_USER`, `DB_PASSWORD` | obligatorias | `DB_PASSWORD_FILE` puede indicar, en su lugar, un archivo que contiene la contraseña. |
| `DB_PORT` | `1433` | De `1` a `65535`. |
| `DB_ENCRYPT` | `true` | `strict`, `true`, `false` o `disable`. |
| `DB_TRUST_SERVER_CERTIFICATE` | `false` | Omite la validación del certificado. Úsala solo para desarrollo local. |
| `DB_CA_CERT_FILE` | | El certificado de la CA que se usa para validar el servidor, en un archivo `.pem` (texto) o `.der` (binario). El driver elige el formato según la extensión del archivo y rechaza cualquier otra extensión, como `.crt`. Por eso, el servicio rechaza ese archivo al iniciar. |
| `DB_HOSTNAME_IN_CERTIFICATE` | | El nombre esperado en el certificado del servidor, cuando es distinto de `DB_HOST`. |
| `DB_CONNECT_TIMEOUT` | `10s` | El tiempo permitido para conectar e iniciar sesión, en segundos enteros. Al menos `1s`. No limita las sentencias. |

En producción, `DB_ENCRYPT` debe ser `true` o `strict`, y `DB_TRUST_SERVER_CERTIFICATE` debe ser false. `Settings.DSN(appName)` escapa todos los valores, así que las contraseñas pueden contener cualquier carácter. `sqldovela/sqlserver` lee las mismas variables, así que un mismo entorno sirve para ambos paquetes.

### PostgreSQL y MySQL: gormdovela/postgres, gormdovela/mysql

Sus `Settings` son los de `sqldovela/postgres` (`DB_SSLMODE`, `DB_SSL_ROOT_CERT`…) y `sqldovela/mysql` (`DB_TLS`, `DB_CA_CERT_FILE`…). TLS se verifica por defecto y es obligatorio en producción. [Bases de datos](DATABASES.md#dialectos) lista sus variables.

## Bases de datos: sqldovela

`sqldovela` ofrece las mismas funciones para `database/sql`. Puedes usarlo con SQL escrito a mano, sqlc, sqlx o cualquier driver. `sqldovela.Settings` leen las variables del pool descritas arriba. Los paquetes de dialecto `sqldovela/postgres`, `sqldovela/mysql` y `sqldovela/sqlserver` leen la configuración de la conexión. `sqldovela.Setup(svc, source, settings)` hace lo mismo que `gormdovela.Setup`. [Bases de datos](DATABASES.md) lo explica en detalle.

## Tokens bearer: oidcdovela

`oidcdovela.Settings` verifican los tokens de acceso enviados a los endpoints marcados con `//dovela:security bearer`. Funcionan con cualquier proveedor de OpenID Connect (`OIDC_ISSUER`, `OIDC_AUDIENCE`, `OIDC_SCOPES_CLAIM`…). La función está desactivada mientras `OIDC_ISSUER` no esté definida. Llama a `oidcdovela.Setup(svc, settings)` en la función de inicio. Los mismos settings también permiten que los lectores inicien sesión en la interfaz de documentación con sus propias cuentas (`DOCS_OIDC_CLIENT_ID`, `DOCS_OIDC_CLIENT_SECRET`, `DOCS_OIDC_REDIRECT_URL`…), uses o no tokens bearer. [Autenticación](AUTHENTICATION.md#tokens-bearer-con-openid-connect) lista todas las variables y la configuración para los proveedores habituales.

Tres settings opcionales amplían la verificación. `OIDC_EXTRA_ISSUERS` acepta los tokens de más proveedores. `OIDC_AUDIENCE_CLAIM` lee la audiencia de un claim distinto de `aud`. `OIDC_INTROSPECTION_URL` verifica los tokens opacos preguntando al proveedor, con `OIDC_INTROSPECTION_CLIENT_ID`, `OIDC_INTROSPECTION_CLIENT_SECRET` y `OIDC_INTROSPECTION_CACHE`. Todos están desactivados por defecto, y no tienen efecto mientras `OIDC_ISSUER` no esté definida.

## Tokens del servicio: oidcdovela.ClientSettings

`oidcdovela.ClientSettings` configuran el cliente que el propio servicio usa en el proveedor (`OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_TOKEN_URL`, `OIDC_CLIENT_SCOPES`, `OIDC_CLIENT_AUDIENCE`). Son un struct aparte, que `oidcdovela.Settings` no contiene. Agrega un campo de este tipo a tu configuración para leer estas variables. Sin el campo, no se leen. Después, `oidcdovela.NewTokenSource(settings, client)` obtiene tokens de acceso para las llamadas que hace el servicio, por ejemplo en una ruta de mensajería. La función está desactivada mientras `OIDC_CLIENT_ID` no esté definida. Consulta [Autenticación](AUTHENTICATION.md#tokens-para-las-llamadas-del-propio-servicio).

## Límites de solicitudes compartidos: redisdovela

`redisdovela.Settings` guardan en Redis o Valkey los límites de solicitudes de todas las réplicas (`REDIS_URL`, `REDIS_TIMEOUT`…). Así, un cliente tiene el mismo límite sin importar cuántas réplicas estén en funcionamiento. La función está desactivada mientras `REDIS_URL` no esté definida. Llama a `redisdovela.Setup(svc, settings)` en la función de inicio. Si Redis falla, cada réplica vuelve a usar sus propios límites. Cuando `HTTP_IDEMPOTENCY` está activada, `Setup` también guarda en Redis las `Idempotency-Key` (consulta [IDEMPOTENCY.md](IDEMPOTENCY.md)). [Resiliencia](RESILIENCE.md#límites-compartidos-redisdovela) lista todas las variables. `Setup` también envía al log del servicio los mensajes que la biblioteca go-redis escribe por su cuenta, como un fallo al conectar. Cada tipo de mensaje se registra como máximo una vez por minuto. La biblioteca tiene un único logger por proceso.

La interfaz de documentación guarda sus sesiones, el recuento de inicios de sesión fallidos y los inicios de sesión único en curso en la memoria de cada proceso. Por eso, con varias réplicas, un lector debe permanecer en una misma réplica (sesiones persistentes). `REDIS_DOCS_STATE=true` guarda este estado en Redis, bajo `REDIS_DOCS_PREFIX` (por defecto `dovela:docs:`). Así, cualquier réplica puede atender a cualquier lector. Este ajuste está desactivado por defecto y necesita `REDIS_URL`. Si falta `REDIS_URL`, el servicio se niega a iniciar. Con este ajuste, la documentación depende de Redis. Mientras Redis falla, nadie puede iniciar sesión, y las páginas que requieren sesión responden `503`. El tope de dos simulaciones al mismo tiempo sigue aplicándose por proceso. Consulta [Resiliencia](RESILIENCE.md#estado-de-la-documentación-compartido-por-las-réplicas).

`REDIS_APIKEY_REVOCATION=true` rechaza, en todas las réplicas, las claves de API con nombre que figuran en el conjunto `dovela:apikeys:revoked` (`REDIS_APIKEY_PREFIX` + `revoked`). Este ajuste está desactivado por defecto y necesita `REDIS_URL`. Una revocación se aplica en un plazo de `REDIS_APIKEY_REFRESH` (por defecto `10s`, al menos `1s`). Por ejemplo, `redis-cli SADD dovela:apikeys:revoked billing` revoca `apikey:billing` sin reiniciar. Si Redis falla, el servicio sigue usando la última lista que obtuvo. Consulta [Autenticación](AUTHENTICATION.md#rotar-y-revocar-claves) y [Resiliencia](RESILIENCE.md#claves-de-api-revocadas-compartidas-por-las-réplicas).

## gRPC y mensajería

`grpcdovela.Settings` también sirven las operaciones por gRPC (`GRPC_PORT`, `GRPC_TLS_CERT_FILE`…). La función está desactivada mientras `GRPC_PORT` sea `0`, que es el valor por defecto. Llama a `grpcdovela.Setup(svc, settings)` en la función de inicio. [Transportes](TRANSPORTS.md#grpc-grpcdovela) lista sus variables.

Para la mensajería, carga los siguientes settings junto con el resto de la configuración. Después registra los transportes con `svc.Use(dovela.WithTransport(…))`.
- `messaging.RelaySettings` (`OUTBOX_INTERVAL`, `OUTBOX_BATCH`, `OUTBOX_MAX_ATTEMPTS`…) configuran el relay que publica el outbox. Consulta [Relay](TRANSPORTS.md#retransmitir).
- `messaging.SigningSettings` (`MESSAGING_SIGNING_KEYS`, `MESSAGING_SIGNATURE_MAX_AGE`, `MESSAGING_ALLOW_UNSIGNED`) firman y verifican mensajes. La firma está desactivada mientras `MESSAGING_SIGNING_KEYS` no esté definida. Consulta [Firmar mensajes](TRANSPORTS.md#firmar-mensajes).
- `streams.Settings` (paquete `contrib/redisdovela/streams`, con `STREAMS_PREFIX`, `STREAMS_RETRY_DELAY`, `STREAMS_DEAD_MAX_LEN`, `STREAMS_DEAD_RETENTION`…) configuran el broker sobre Valkey o Redis Streams. Consulta [Valkey y Redis Streams](TRANSPORTS.md#valkey-y-redis-streams).
- `rabbitdovela.Settings` (paquete `contrib/rabbitdovela`, con `RABBITMQ_URL`, `RABBITMQ_CA_FILE`, `RABBITMQ_RETRY_DELAY`, `RABBITMQ_MAX_ATTEMPTS`…) configuran, como alternativa, el broker sobre RabbitMQ. Consulta [RabbitMQ](TRANSPORTS.md#rabbitmq).
- `kafkadovela.Settings` (paquete `contrib/kafkadovela`, con `KAFKA_BROKERS`, `KAFKA_USER`, `KAFKA_TLS`, `KAFKA_RETRY_DELAY`, `KAFKA_MAX_ATTEMPTS`…) configuran el broker sobre Kafka. Consulta [Kafka](TRANSPORTS.md#kafka).
- `wsdovela.Settings` (paquete `contrib/wsdovela`, con `WS_MAX_MESSAGE_BYTES`, `WS_MESSAGE_RPS`, `WS_MESSAGE_BURST`, `WS_COMPRESSION`) limitan los mensajes enviados por [WebSockets](REALTIME.md#límites-y-configuración).

## Trabajos en segundo plano

`queue.Settings` (paquete `contrib/sqldovela/queue`, con `QUEUE_CONCURRENCY`, `QUEUE_TIMEOUT`, `QUEUE_RETRY_DELAY`, `QUEUE_MAX_ATTEMPTS`…) configuran la cola de trabajos guardada en la base de datos de la aplicación. [Trabajos en segundo plano](JOBS.md#configuración) lista estas variables.

## Tareas programadas

`schedule.Settings` (`SCHEDULE_TIME_ZONE`, `SCHEDULE_TIMEOUT`, `SCHEDULE_LEASE`, `SCHEDULE_DISABLED`…) configuran las tareas que el servicio ejecuta en momentos fijados. [Tareas programadas](SCHEDULING.md#configuración) lista estas variables.

## Trazas y métricas: oteldovela

`oteldovela.Settings` eligen a dónde se envían las trazas y las métricas. Usan las variables estándar de OpenTelemetry (`OTEL_TRACES_EXPORTER`, `OTEL_METRICS_EXPORTER`, `OTEL_EXPORTER_OTLP_ENDPOINT`…). Todo está desactivado por defecto. Llama a `oteldovela.Setup(svc, settings)` como primera llamada de la función de inicio. [Trazas y métricas](OBSERVABILITY.md#variables) lista todas las variables y describe lo que se exporta.

`OTEL_PROPAGATORS` también acepta los formatos B3 (`b3`, `b3multi`), descritos en [otros formatos de traza](OBSERVABILITY.md#otros-formatos-de-traza). `OTEL_DOVELA_OMIT_URL_PATH=true` omite el path de cada solicitud en su span.

## Dónde se documenta cada variable

| Variables | Settings | Documentadas en |
|---|---|---|
| `APP_*`, `API_KEYS*`, `HTTP_*`, `MEMORY_*`, `BREAKER_*`, `DOCS_*` (salvo `DOCS_OIDC_*`), `LOG_*`, `AUDIT_LOG`, `AUDIT_USER_AGENT` | `dovela.Settings` | [Variables estándar](#variables-estándar) |
| `DB_MAX_OPEN_CONNS`, `DB_MAX_IDLE_CONNS`, `DB_CONN_MAX_LIFETIME`, `DB_CONN_MAX_IDLE_TIME`, `DB_CONNECT_TIMEOUT`, `DB_SLOW_QUERY_THRESHOLD` | `gormdovela.Settings`, `sqldovela.Settings` | [Bases de datos: gormdovela](#bases-de-datos-gormdovela) |
| `DB_*` de SQL Server | `gormdovela/sqlserver.Settings`, `sqldovela/sqlserver.Settings` | [SQL Server](#sql-server-gormdovelasqlserver) |
| `DB_*` de PostgreSQL y MySQL | `sqldovela/postgres.Settings`, `sqldovela/mysql.Settings` y sus equivalentes de `gormdovela` | [Bases de datos](DATABASES.md#dialectos) |
| `OIDC_*` (salvo las de la fila siguiente), `DOCS_OIDC_*` | `oidcdovela.Settings` | [Autenticación](AUTHENTICATION.md#tokens-bearer-con-openid-connect) |
| `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_TOKEN_URL`, `OIDC_CLIENT_SCOPES`, `OIDC_CLIENT_AUDIENCE` | `oidcdovela.ClientSettings` | [Autenticación](AUTHENTICATION.md#tokens-para-las-llamadas-del-propio-servicio) |
| `REDIS_*` | `redisdovela.Settings` | [Resiliencia](RESILIENCE.md#límites-compartidos-redisdovela) |
| `GRPC_*` | `grpcdovela.Settings` | [Transportes](TRANSPORTS.md#grpc-grpcdovela) |
| `OUTBOX_*` | `messaging.RelaySettings` | [Transportes](TRANSPORTS.md#retransmitir) |
| `MESSAGING_*` | `messaging.SigningSettings` | [Transportes](TRANSPORTS.md#firmar-mensajes) |
| `STREAMS_*` | `streams.Settings` | [Transportes](TRANSPORTS.md#valkey-y-redis-streams) |
| `RABBITMQ_*` | `rabbitdovela.Settings` | [Transportes](TRANSPORTS.md#rabbitmq) |
| `KAFKA_*` | `kafkadovela.Settings` | [Transportes](TRANSPORTS.md#kafka) |
| `WS_*` | `wsdovela.Settings` | [Tiempo real](REALTIME.md#límites-y-configuración) |
| `QUEUE_*` | `queue.Settings` | [Trabajos en segundo plano](JOBS.md#configuración) |
| `SCHEDULE_*` | `schedule.Settings` | [Tareas programadas](SCHEDULING.md#configuración) |
| `OTEL_*` | `oteldovela.Settings` | [Trazas y métricas](OBSERVABILITY.md#variables) |

## Tus propias variables y reglas

Agrega campos con etiquetas `env` junto a `Settings`. Para las reglas que involucran varios campos, usa uno de estos dos métodos:
- `Validate() error`, para reglas que solo involucran tu configuración.
- `Check(dovela.Settings) error`, para reglas que dependen del entorno. Por ejemplo, un ajuste puede estar permitido solo fuera de producción.

```go
func (c Config) Validate() error {
	if c.RequireIfMatch && c.Env == "development" {
		return errors.New("HTTP_REQUIRE_IF_MATCH is meant for shared environments")
	}
	return nil
}
```

## El Service

Tu función de inicio recibe un `*dovela.Service`. Este ofrece lo siguiente:

- `Settings` y `Logger`.
- `Context()`, el contexto con el que inicia el servicio. Este contexto no se cancela cuando el servicio se detiene. Usa `OnStop` para detener el trabajo en segundo plano.
- `Use(opts...)` agrega opciones del servidor, como comprobaciones de salud. `/readyz` ejecuta las comprobaciones como máximo una vez por segundo. Las solicitudes concurrentes comparten una misma ejecución, y las que llegan dentro del mismo segundo reciben su resultado. Así, una ráfaga de sondas no puede sobrecargar la base de datos. `(*Server).Ready` comparte una ejecución en curso, pero nunca reutiliza un resultado anterior.
- `Options(extra...)` devuelve todas las opciones para `dovelagen.New`, en este orden: el logger, las opciones de `Settings`, las opciones agregadas con `Use` y `extra`. Una opción que fija un valor único, como el almacén de idempotencia, reemplaza el valor fijado por una opción anterior. Así es como `redisdovela.Setup` reemplaza el almacén en memoria de `HTTP_IDEMPOTENCY`.
- `OnStop(fn)` ejecuta `fn` cuando el servicio se detiene, después de que el servidor terminó sus solicitudes. Estas funciones se ejecutan en orden inverso al de registro.

En pruebas, `dovela.NewService(ctx, settings, logger)` construye un servicio, y `Stop` ejecuta sus funciones de `OnStop`. Construye esos settings con `dovela.DefaultSettings()` y cambia solo lo que la prueba necesite. Un valor `dovela.Settings{}` escrito en código tiene valores cero. Estos valores cero desactivan funciones que las variables activan por defecto. Por ejemplo, un límite de solicitudes en cero desactiva la limitación.

## Settings y opciones

Cada valor de un servidor se define mediante `dovela.Settings`, ya sea desde el entorno o en código. Esto incluye las claves, los límites, los tiempos límite, los proxies, CORS, TLS, la documentación y el idioma. Las opciones (`dovela.With…`) agregan solo lo que tiene que venir del código. Son el logger, los observadores, un verificador de tokens, un método de inicio de sesión o un almacén para la documentación, los simuladores, las comprobaciones de salud, los transportes, un limitador de solicitudes, un almacén de idempotencia, un destino de auditoría, las revocaciones de claves, los mensajes muertos y las tareas programadas de la documentación, los WebSockets y `WithJSONCaseSensitiveNames`. Esta última opción cambia el contrato de los cuerpos de solicitud.

Si no usas `dovela.Run`, por ejemplo en una herramienta, una prueba o tu propio `main`, construye los settings en código y pasa sus opciones a `New`. `New` aplica las mismas reglas que `Run`, incluidas las de producción:

```go
s := dovela.DefaultSettings()
s.APIKeys = []string{key}
s.Docs.AccessKey = docsKey
srv, err := dovelagen.New(deps, append(s.Options(), dovela.WithLogger(log))...)
```
