# Cómo funciona Dovela

[English](../ARCHITECTURE.md) · **Español**

Dovela tiene dos partes. Una parte trabaja en el build y la otra en ejecución. Un manifiesto conecta las dos partes.

```
           en el build                                   en ejecución
┌───────────────────────────────┐            ┌─────────────────────────────────┐
│ tus paquetes + dovela.json    │            │ dovelagen.New(Deps, options)    │
│        │                      │            │   arma el grafo de dependencias │
│        ▼                      │            │   envuelve puertos en trazas    │
│ analyzer (go/packages, types) │            │   dovela.New(App{...})          │
│   reglas → diagnósticos       │            │        │                        │
│   modelo → manifiesto         │  paquete   │        ▼                        │
│        │                      │  generado  │ middleware → rutas → handlers   │
│        ▼                      │ ─────────► │ docs (/_dovela) ← manifiesto    │
│ codegen → rutas, cableado,    │            │ simulaciones: tx + traza,       │
│   trazas, OpenAPI, manifiesto │            │   siempre revertidas            │
└───────────────────────────────┘            └─────────────────────────────────┘
```

## En el build

El comando `go tool dovela generate` (`cmd/dovela`) ejecuta estos pasos:

1. **Configuración** (`internal/config`). El comando lee y valida `dovela.json` (DOV001).
2. **Carga** (`internal/analyzer`). El analizador carga los paquetes de las capas con la información de tipos completa, usando `golang.org/x/tools/go/packages`. Luego asigna cada paquete a su capa (DOV002 a DOV004). Como `go build`, solo ve los archivos del build por defecto de la plataforma en la que se ejecuta. No analiza los archivos excluidos por restricciones de build (DOV005, consulta [RULES.md](RULES.md#restricciones-de-build)).
3. **Análisis.** Cada paso trabaja sobre objetos de `go/types`. Solo DOV702 y DOV703 juzgan un valor por su nombre. Los pasos se ejecutan en este orden:
   - Las importaciones entre capas, directas o a través de paquetes fuera de las capas (DOV010).
   - Las directivas sueltas en sentencias, campos y tipos (DOV100).
   - Las declaraciones de errores de `fault` (DOV4xx).
   - Los puertos, sus implementaciones y su dirección (DOV2xx).
   - Los modelos de GORM, que se convierten en las tablas del modelo de datos, y las comprobaciones de la unidad de trabajo para GORM y `database/sql` (DOV500 en los adaptadores de salida, DOV501 en las demás capas), y para los handles de sqlx y de pgx (DOV502).
   - Los handlers, las entradas, las reglas de validación, las salidas y los comentarios de documentación de los endpoints (DOV1xx).
   - Los casos de uso.
   - Los **flujos**. El analizador recorre cada handler y cada caso de uso. Registra las llamadas a puertos, las guardas (`if cond { return ErrX }`), las llamadas al dominio, las transacciones y las tablas que usa cada adaptador. También sigue las llamadas de forma transitiva para encontrar cada error que puede devolver un endpoint.
   - El **grafo de dependencias**, construido a partir de los constructores `NewXxx` (DOV3xx).
   - Los comentarios de documentación de los puertos y de los demás tipos exportados (DOV108, DOV600).
   - Las comprobaciones de seguridad (DOV7xx).
4. **Manifiesto** (`internal/model`). Los resultados del análisis se convierten en una descripción JSON versionada de la aplicación. Esta descripción contiene los endpoints con sus flujos y respuestas, los casos de uso, los puertos, las tablas, los errores y el mapa de arquitectura. El manifiesto también contiene un digest de las fuentes analizadas, de `dovela.json` y de la versión de la herramienta. Por eso, cualquier cambio en estos datos, o una nueva versión de la herramienta, cambia el código generado.
5. **Generación de código** (`internal/codegen`, con `internal/openapi`). El generador escribe los siguientes archivos y les da formato a los archivos Go con `gofmt`:
   - `zz_dovela_routes.go`, cuando hay endpoints. Contiene un adaptador por endpoint. Cada adaptador enlaza los parámetros y el cuerpo, ejecuta la validación, llama al handler y escribe la respuesta. El enlace y la validación son código generado común que llama a las funciones auxiliares del paquete `rt`. No se usa reflexión para decidir qué enlazar o comprobar.
   - `zz_dovela_app.go`. Contiene `Deps`, `New` y las llamadas a los constructores en orden de dependencias, `OpenAPI` y `Manifest`, y las comprobaciones de generación del código (consulta [COMPATIBILITY.md](COMPATIBILITY.md#generaciones-del-código-generado)).
   - `zz_dovela_trace.go`, cuando un constructor recibe un puerto. Contiene un decorador para cada uno de esos puertos. El decorador abre un span en cada llamada a un método cuyo primer parámetro es un `context.Context`. Cuando `resilience.breakers` está activado, también contiene los circuit breakers de los puertos de salida.
   - `dovela.manifest.json` y `dovela.openapi.json`, incrustados con `go:embed`.

   La generación solo se ejecuta cuando no hay errores. Cada ejecución produce la misma salida. El generador solo reescribe los archivos que cambiaron y elimina los archivos generados que ya no se necesitan. Nunca modifica los archivos del directorio de salida que no le pertenecen. El comando `dovela check` ejecuta los mismos pasos en memoria y compara los bytes, sin tener en cuenta los finales de línea. [CONVENTIONS.md](CONVENTIONS.md#paquete-generado) describe el paquete generado desde el punto de vista de la aplicación.

Los comandos `dovela openapi`, `dovela asyncapi` y `dovela diagram` ejecutan el mismo análisis. En lugar de escribir el paquete, muestran el documento OpenAPI, el documento AsyncAPI o un diagrama. El comando `dovela new` crea un proyecto a partir de la plantilla de `internal/scaffold`.

## En ejecución

La función `dovela.New` (paquete `dovela`) realiza estas tareas:

- Aplica las opciones y rechaza las configuraciones inválidas.
- Decodifica el manifiesto.
- Registra las rutas generadas en un mux de `net/http`. Las solicitudes que no coinciden con ninguna ruta reciben documentos de problema. La respuesta es `404 route_not_found`, o `405 method_not_allowed` con una cabecera `Allow`.
- Sirve `GET /healthz`, `GET /readyz` y la interfaz de documentación bajo `DOCS_PREFIX` (`/_dovela` por defecto). Estos paths se sirven antes que las rutas de la aplicación.
- Rechaza las configuraciones inseguras. Algunos ejemplos son los endpoints que necesitan una clave o un token cuando no hay nada configurado para comprobarlo, y las rutas bajo el prefijo de la documentación. Otro ejemplo es una documentación que no tiene una clave de acceso de 32 caracteres o más ni inicio de sesión único (SSO).
- Envuelve todo en la cadena de middleware.

Cada solicitud pasa por la cadena de middleware en este orden:

1. El ID de la solicitud y la IP del cliente.
2. Los observadores.
3. Las cabeceras de seguridad.
4. Los hosts permitidos (`421`).
5. CORS. Una solicitud preflight se responde después del límite de solicitudes, por lo que cuenta para ese límite.
6. El límite de solicitudes (rate limit) por dirección del cliente (`429`).
7. El guardián de memoria y el descarte de carga (`HTTP_MAX_IN_FLIGHT`, `503 overloaded`).
8. Las comprobaciones de `Content-Encoding` y del tamaño del cuerpo.

Después se ejecuta la ruta. El límite de solicitudes del endpoint por dirección, la autenticación, los límites de solicitudes por llamador, el timeout del handler, las solicitudes `GET` condicionales y las claves de idempotencia se ejecutan alrededor del adaptador generado. La recuperación de panics, el log de acceso y el log de auditoría envuelven la solicitud completa. Los health checks no tienen límite de solicitudes y no se registran en el log. Los observadores no ven los health checks ni la documentación, y el descarte de carga no los cuenta.

Los errores se convierten en documentos de problema RFC 9457 (`application/problem+json`). Un documento de problema contiene `type`, `title`, `status`, `detail`, `instance`, un `code` estable y el `request_id`. Para una entrada inválida, también contiene `errors`, con una entrada por campo. Un error con [extensiones](CONVENTIONS.md#extensiones-de-error) también contiene `extensions`, un objeto de valores de texto que define la aplicación. El framework escribe sus propios títulos y mensajes en el idioma configurado en `APP_LANGUAGE`. Un handler que se queda sin tiempo responde `503 timeout`. Los errores que no son de `fault` se convierten en `500 internal_error` y se registran en el log. Ningún detalle interno llega al cliente.

### Interfaz de documentación

La interfaz de documentación (`internal/ui`) muestra el manifiesto con `html/template`, en inglés o en español. Incluye sus propios estilos, scripts e íconos incrustados. Los lectores inician sesión con la clave de acceso de la documentación o con inicio de sesión único (SSO) (consulta [AUTHENTICATION.md](AUTHENTICATION.md#iniciar-sesión-en-la-documentación)). Estos son los paths principales que la interfaz sirve bajo el prefijo:

| Path | Contenido |
|---|---|
| `/` | Resumen de la aplicación: sus capas, sus totales y cómo autenticarse. El menú lateral enumera los endpoints por etiqueta. |
| `/endpoints/{id}` | Un endpoint: sus parámetros, cuerpo, respuestas, errores, diagramas de flujo y de secuencia, y la consola para probarlo. |
| `/model` | El modelo de datos: las tablas y sus relaciones. Un buscador encuentra una tabla o una columna en el diagrama. |
| `/architecture` | El mapa de arquitectura: capas, puertos y adaptadores. |
| `/errors` | El catálogo de errores. |
| `/openapi.json`, `/manifest.json` | El documento OpenAPI y el manifiesto. |
| `/asyncapi.json` | El documento AsyncAPI de los streams de eventos y los WebSockets, cuando la aplicación tiene alguno (consulta [REALTIME.md](REALTIME.md#logs-métricas-y-herramientas)). |
| `/diagrams/{name}` | Un diagrama en formato SVG o Mermaid, para descargar. |
| `/dead-letters`, `/tasks` | Los mensajes muertos y las tareas programadas, cuando el servidor los tiene (`WithDeadLetters`, `WithTasks`). |

Los diagramas (`internal/diagram`) son imágenes SVG generadas en el servidor. Usan estilos por clases, por lo que siguen el tema claro u oscuro. También se pueden exportar a Mermaid. En la interfaz, un diagrama se abre ajustado a su recuadro. El lector puede hacer zoom con los botones, con Ctrl y la rueda del mouse, pellizcando la pantalla, o con las teclas + − 0. Puede moverse por el diagrama arrastrando o desplazándose, y puede mostrarlo en pantalla completa. Un modelo de datos grande se distribuye en más columnas, para que su ancho se mantenga cerca de su alto.

### Simulaciones y envíos con traza

Desde la página de un endpoint, un lector puede ejecutar una **simulación** o hacer un **envío** de una solicitud real.

Una simulación (`internal/sim`) funciona en estos pasos:

1. Cada `Simulator` configurado inicia una transacción y la pone en el contexto de la solicitud. Hay un `Simulator` por base de datos. Si uno de ellos falla, se revierten las transacciones que ya se iniciaron.
2. Se agrega un registrador de trazas a la solicitud.
3. La cadena real de handlers se ejecuta con una solicitud en memoria y una cadena de middleware reducida. La cadena reducida no tiene log de acceso, CORS ni límite de solicitudes.
4. La simulación recoge los spans de los decoradores de trazas. También recoge el SQL de `gormdovela.Instrument` o del driver instrumentado de `sqldovela`.
5. Las transacciones siempre se revierten, también después de panics y errores.

La interfaz de documentación ofrece simulaciones solo cuando se cumplen todas estas condiciones:

- El analizador no encontró accesos a la base de datos fuera de la transacción del contexto de la solicitud en un adaptador de salida (DOV500). Un acceso así en otra capa, o en un handle de sqlx o de pgx, deja activas las simulaciones (DOV501 y DOV502), y la página del endpoint nombra los lugares.
- El servidor tiene un `Simulator`.
- `DOCS_SIMULATION` permite las simulaciones. Están desactivadas en producción.
- El endpoint no está marcado con `//dovela:nosimulate`.

En ejecución, las bases de datos instrumentadas rechazan las sentencias de una simulación que no se ejecutan en su transacción. Como máximo se ejecutan dos simulaciones al mismo tiempo.

Un envío es una solicitud real. Pasa por la cadena de middleware completa, como si viniera de la dirección del lector, y sus cambios se confirman. Un registrador de trazas muestra lo que ocurrió dentro de la solicitud. Como máximo se ejecutan cuatro envíos al mismo tiempo.

## Estructura del repositorio

| Path | Contenido |
|---|---|
| `dovela.go`, `options.go`, `middleware.go`, `hardening.go` | Runtime: el servidor, las opciones, el middleware y las comprobaciones del protocolo |
| `ratelimit.go`, `endpointrates.go`, `resilience.go`, `memory.go` | Límites de solicitudes, descarte de carga y circuit breakers, y el guardián de memoria |
| `hosts.go`, `listener.go`, `tls.go` | Hosts permitidos, el límite de conexiones, y HTTPS con certificados que se recargan desde archivos |
| `auth.go`, `apikeys.go`, `apikeys_rotation.go` | Autenticación: claves de API (con nombre, cargadas desde archivos, revocadas), tokens bearer, el llamador y sus alcances |
| `idempotency.go` | Claves de idempotencia |
| `audit.go` | El log de auditoría |
| `docs_signin.go`, `docs_store.go`, `docs_audit.go` | La interfaz de documentación: inicio de sesión único, estado compartido entre réplicas, y el registro de las acciones de los lectores |
| `deadletters.go`, `tasks.go` | Las páginas de la documentación para los mensajes muertos y las tareas programadas |
| `events.go`, `live/` | Streams de eventos: cómo se envían, y el hub que entrega a los suscriptores los eventos publicados (público) |
| `sockets.go` | WebSockets: el handshake, los mensajes y sus respuestas. El protocolo está en `contrib/wsdovela` |
| `transport.go` | Operaciones, `Invoke` y `Transport`: ejecutar operaciones desde otros transportes |
| `settings.go`, `run.go` | `Settings`, `Run` y `Service`: arrancar un servicio a partir de variables de entorno |
| `schedule/` | Tareas programadas: el planificador (público) |
| `env/` | Carga de structs a partir de variables de entorno (público) |
| `etag/`, `page/` | Etiquetas de entidad para la concurrencia optimista, y paginación por desplazamiento y por cursor (público) |
| `fault/` | Errores tipados con códigos estables (público) |
| `rt/` | Funciones auxiliares que llama el código generado: interpretación, validación, JSON, las comprobaciones de generación y las llamadas a los circuit breakers (público) |
| `trace/` | Spans y registros de SQL (público) |
| `messaging/` | Outbox (bandeja de salida) transaccional, relay, consumidor e inbox (bandeja de entrada), para cualquier broker (módulo aparte) |
| `cmd/dovela/` | La CLI |
| `build/` | El `Dockerfile` de la imagen de contenedor de la CLI, fuera de los directorios de paquetes que copia `go mod vendor` |
| `internal/config/` | `dovela.json` |
| `internal/analyzer/` | Reglas y extracción del modelo |
| `internal/codegen/` | Generación de código |
| `internal/model/` | Tipos del manifiesto (versionados) |
| `internal/openapi/` | Generación de OpenAPI 3.1 |
| `internal/diagram/` | Diagramas SVG y Mermaid |
| `internal/ui/` | Interfaz de documentación: plantillas, recursos, sesiones y traducciones |
| `internal/sim/` | Simulaciones y envíos con traza |
| `internal/scaffold/` | La plantilla de proyecto de `dovela new` |
| `internal/kinds/` | El estado HTTP de cada tipo de `fault`, compartido por el analizador y el runtime |
| `internal/lang/` | Los mensajes que el framework escribe a los clientes, en inglés y en español |
| `internal/resil/` | Los circuit breakers |
| `internal/respond/`, `internal/membody/`, `internal/jsonopt/` | Escritura de respuestas JSON, lectura de cuerpos de solicitud, y las opciones de decodificación de JSON |
| `internal/clientkey/`, `internal/reason/`, `internal/tracehook/` | Funciones auxiliares pequeñas: cómo agrupan los límites de solicitudes las direcciones de los clientes, los motivos de las ejecuciones fallidas de tareas, y los hooks del paquete `trace` |
| `internal/apicheck/`, `internal/testmod/` | Pruebas: la comprobación de la API pública, y las aplicaciones de prueba del analizador y del generador |
| `contrib/gormdovela/` | Integración con GORM (módulo aparte). Las carpetas `sqlserver/`, `postgres/` y `mysql/` contienen la configuración de cada dialecto |
| `contrib/sqldovela/` | Integración con `database/sql` (módulo aparte): unidad de trabajo, simulador y un driver instrumentado. Las carpetas `postgres/`, `mysql/` y `sqlserver/` contienen la configuración de cada dialecto |
| `contrib/sqldovela/outbox/`, `contrib/gormdovela/outbox/` | El outbox y el inbox de `messaging`, guardados en la base de datos de la aplicación |
| `contrib/sqldovela/queue/`, `contrib/gormdovela/queue/` | Una cola de trabajos en segundo plano en la base de datos de la aplicación. Es un broker de mensajes para `messaging` que usa una tabla |
| `contrib/sqldovela/tasks/`, `contrib/gormdovela/tasks/` | El estado de las tareas programadas, guardado en la base de datos de la aplicación |
| `contrib/grpcdovela/` | Transporte gRPC (módulo aparte): un contrato construido al arrancar a partir de las operaciones, además de reflexión y health |
| `contrib/oidcdovela/` | OpenID Connect (módulo aparte): tokens bearer mediante un `dovela.TokenVerifier`, e inicio de sesión único en la documentación mediante un `dovela.DocsSignIn` |
| `contrib/rabbitdovela/` | RabbitMQ (módulo aparte): un broker de mensajes para `messaging` que usa colas quorum |
| `contrib/kafkadovela/` | Apache Kafka (módulo aparte): un broker de mensajes para `messaging` que usa grupos de consumidores |
| `contrib/redisdovela/` | Redis o Valkey (módulo aparte): límites de solicitudes compartidos entre réplicas (un `dovela.RateLimiter`), Idempotency-Keys, el estado de la documentación y las revocaciones de claves de API. La carpeta `streams/` es un broker de mensajes para `messaging` que usa Streams, y `broadcast/` comparte un `live.Hub` entre réplicas |
| `contrib/wsdovela/` | WebSockets (módulo aparte): el protocolo para los handlers que devuelven un `live.Socket` |
| `contrib/oteldovela/` | Trazas y métricas de OpenTelemetry (módulo aparte), construidas sobre `dovela.Observer` y `trace.Hooks` |
| `examples/bookstore/` | Ejemplo completo que usa GORM (módulo aparte) |
| `examples/bookstore-sql/` | El mismo ejemplo con `database/sql` y `sqldovela` (módulo aparte) |
| `api/`, `messaging/api/`, `contrib/*/api/` | Instantáneas de la API pública de cada módulo (consulta [COMPATIBILITY.md](COMPATIBILITY.md)) |
| `scripts/` | Herramientas de la CI y del repositorio. `docs/` compila los ejemplos Go de la documentación. `wiki/` comprueba los enlaces y las traducciones de la documentación y genera la wiki. `load/` ejecuta la prueba de memoria. `security/` ejecuta los analizadores de seguridad. `scaffold-check.sh` comprueba el proyecto que crea `dovela new`. `github/setup.sh` aplica la configuración del repositorio de GitHub |
| `site/` | El sitio web (módulo aparte). Es un generador de sitios estáticos que construye las páginas publicadas en GitHub Pages, en inglés y en español. Usa los README, `docs/`, el registro de cambios y los diagramas de `examples/bookstore`. Los archivos de `site/static/`, como los de verificación de los buscadores, se publican tal como están |
| `testdata/`, `.clusterfuzzlite/` | El corpus de fuzzing, y la configuración del fuzzing continuo |
| `docs/`, `docs/es/` | La documentación, en inglés y en español. También se publica como sitio web y como wiki |
| `.github/` | Workflows, la guía para contribuir, la política de seguridad, el código de conducta, y las plantillas de issues y pull requests |
