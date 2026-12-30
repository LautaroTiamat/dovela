# Dovela

[English](README.md) · **Español**

[![CI](https://github.com/LautaroTiamat/dovela/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/LautaroTiamat/dovela/actions/workflows/ci.yml) [![Go Reference](https://pkg.go.dev/badge/github.com/LautaroTiamat/dovela.svg)](https://pkg.go.dev/github.com/LautaroTiamat/dovela) [![Release](https://img.shields.io/github/v/release/LautaroTiamat/dovela)](https://github.com/LautaroTiamat/dovela/releases/latest) [![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/LautaroTiamat/dovela/badge)](https://scorecard.dev/viewer/?uri=github.com/LautaroTiamat/dovela) [![OpenSSF Best Practices](https://www.bestpractices.dev/projects/18578/badge)](https://www.bestpractices.dev/projects/18578) [![Coverage](https://codecov.io/gh/LautaroTiamat/dovela/graph/badge.svg)](https://codecov.io/gh/LautaroTiamat/dovela) [![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](https://github.com/LautaroTiamat/dovela/blob/main/LICENSE)

*Una dovela es una de las piedras en forma de cuña que forman un arco. Cada piedra sostiene a las demás, y la clave las mantiene en su lugar.*

Dovela es un framework para aplicaciones de Go escritas con estilo hexagonal, es decir, con dominio, puertos, casos de uso y adaptadores. Convierte una aplicación de ese tipo en un servicio HTTP documentado y seguro. Tú escribes el código de negocio, y el framework genera el resto al compilar la aplicación:

- **Rutas, enlazado de la entrada y validación.** Los handlers son métodos comunes. Para cada handler se genera un adaptador que lee los valores de la ruta, de la query, de las cabeceras, de las cookies y del cuerpo JSON. El adaptador valida los valores y escribe la respuesta. Un handler también puede responder con un archivo que arma en memoria, como una descarga CSV, PDF o XLSX, y puede recibir un archivo como cuerpo de la solicitud, como un CSV para importar. No se usa reflexión mientras se atienden las solicitudes.
- **Conexión de dependencias.** El grafo de objetos se construye a partir de tus constructores `NewXxx` y se comprueba al compilar.
- **Reglas de arquitectura.** El generador comprueba los imports entre capas, las firmas de los handlers, las declaraciones de errores, la documentación y el uso de la unidad de trabajo. Un error detiene la compilación con un mensaje al estilo del compilador de Go y una sugerencia para corregirlo. Algunas reglas, como las comprobaciones de seguridad, solo emiten advertencias.
- **Documentación.** El framework genera un documento OpenAPI 3.1 y sirve una interfaz de documentación protegida con una clave. Para cada endpoint, la interfaz muestra sus entradas, respuestas y códigos de error, junto con un diagrama de flujo y un diagrama de secuencia de las llamadas que realiza. También muestra el modelo de datos, un mapa de la arquitectura y un catálogo de errores.
- **Simulaciones.** Un operador puede ejecutar un endpoint desde la interfaz de documentación contra el código y la base de datos reales. La interfaz dibuja el camino que siguió la solicitud por el handler, el caso de uso, los adaptadores y las sentencias SQL. Cada paso muestra su duración, su error, sus atributos y su SQL formateado. La transacción **siempre se revierte**. El botón **Enviar** muestra el mismo flujo para una solicitud real, que se ejecuta con autenticación completa y conserva sus cambios.
- **Otros transportes (opcional).** Las mismas operaciones se pueden servir por gRPC e iniciar con mensajes de Kafka, RabbitMQ, o Valkey o Redis Streams. Cada contrato se construye a partir de las operaciones, y todas las llamadas pasan por la misma autenticación, los mismos límites y la misma validación. Los mensajes se publican mediante un outbox (bandeja de salida) transaccional. Así, ningún mensaje se pierde y ningún mensaje se envía por un cambio que se revirtió.
- **Tiempo real.** Un handler que devuelve `live.Events` sirve un stream de eventos enviados por el servidor (server-sent events). Los clientes reciben los cambios en el momento en que ocurren, continúan desde donde se detuvieron después de una desconexión y pueden conectarse a cualquier réplica. Un handler que devuelve `live.Socket` sirve un WebSocket, cuyos mensajes se validan, se trazan y se responden igual que las solicitudes. El soporte de WebSocket es opcional y se encuentra en un módulo aparte.
- **Trabajos en segundo plano (opcional).** Los trabajos se guardan en una cola dentro de la propia base de datos de la aplicación. Un trabajo existe solo si el cambio que lo creó se confirmó. Sus cambios en la base de datos ocurren una sola vez, aunque el proceso se detenga mientras el trabajo se ejecuta. La cola admite reintentos con espera exponencial (backoff) y trabajos diferidos, y la documentación incluye una página para los trabajos que fallaron.
- **Tareas programadas (opcional).** El paquete `schedule` ejecuta tareas en momentos fijos, según una expresión cron o un intervalo. Cuando hay varias réplicas, cada ejecución ocurre en una sola de ellas, y otra réplica toma el relevo si esa se detiene. Esto no requiere más infraestructura que la propia base de datos de la aplicación. La documentación muestra cuándo se ejecutó cada tarea y su resultado, y permite ejecutar una tarea de inmediato o pausarla.
- **Un runtime reforzado.** El runtime ofrece claves de API, límite de solicitudes (rate limit), límites de tamaño para el cuerpo y las cabeceras, tiempos máximos y cabeceras de seguridad. También ofrece respuestas de problema según RFC 9457 que nunca exponen detalles internos, recuperación de panics, ID de solicitud, comprobaciones de salud y apagado ordenado.

```go
// CreateBook agrega un libro al catálogo.
//
//dovela:route POST /api/v1/books
func (h *BookHandler) CreateBook(ctx context.Context, in CreateBookInput) (Book, error) {
	b, err := h.catalog.AddBook(ctx, ports.CreateBook{Title: in.Body.Title, ISBN: in.Body.ISBN})
	if err != nil {
		return Book{}, err
	}
	return toBook(b), nil
}
```

Este método es el endpoint completo. El framework genera el resto:

- La autenticación.
- La decodificación y la validación de `CreateBookInput`.
- La respuesta `201 Created`.
- La respuesta de problema `409 duplicate_isbn`. Este error se encuentra siguiendo la llamada hasta el dominio.
- La operación de OpenAPI, los diagramas y los spans de la traza.

## Requisitos

- Go 1.26 o posterior. El framework admite las dos versiones más recientes de Go, y la CI prueba ambas.
- Para un proyecto creado con `dovela new`, Docker con Compose. Go, SQL Server y las herramientas se ejecutan en contenedores.
- Para las simulaciones, GORM con `contrib/gormdovela`, o `database/sql` con `contrib/sqldovela` (SQL escrito a mano, sqlc o sqlx). SQL Server, PostgreSQL y MySQL tienen una configuración predefinida. Las demás bases de datos funcionan con su driver de `database/sql` o su dialector de GORM.

## Inicio rápido

La forma más rápida de empezar es crear un proyecto nuevo. El comando `dovela new` crea un servicio completo que sigue todas las convenciones. El servicio es una API de lista de tareas sobre SQL Server, con migraciones, pruebas y Docker:

```sh
go run github.com/LautaroTiamat/dovela/cmd/dovela@latest new -module example.com/tasks tasks
cd tasks && cp .env.example .env   # completa los secretos
docker compose run --rm generate   # dependencias + código generado
docker compose up -d --build       # SQL Server, migraciones y la API en :8080
```

Si Go no está instalado en tu equipo, ejecuta el primer comando en un contenedor:

```sh
docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -v "$PWD:/w" -w /w golang:1.27-alpine \
  go run github.com/LautaroTiamat/dovela/cmd/dovela@latest new -module example.com/tasks tasks
```

El archivo `.env.example` explica cómo generar cada secreto. Los secretos son la contraseña del administrador de SQL Server, la contraseña de la cuenta de base de datos de la aplicación, las claves de API (`API_KEYS`, de al menos 24 caracteres cada una) y la clave de acceso a la documentación (`DOCS_ACCESS_KEY`, de al menos 32 caracteres). Los contenedores reciben los secretos como archivos, nunca como variables de entorno. Con el servicio en marcha:

- La API responde en `http://localhost:8080/api/v1/tasks`. Envía una de las `API_KEYS` en la cabecera `X-API-Key`.
- La documentación está disponible en `http://localhost:8080/_dovela`. Ábrela con `DOCS_ACCESS_KEY`.
- `docker compose run --rm test` ejecuta `dovela check`, `go vet` y las pruebas.

El archivo `README.md` del proyecto nuevo describe su estructura y explica cómo agregar un recurso.

Para agregar Dovela a un módulo existente:

```sh
go get -tool github.com/LautaroTiamat/dovela/cmd/dovela
go get github.com/LautaroTiamat/dovela
go get github.com/LautaroTiamat/dovela/contrib/gormdovela   # si usas GORM
go get github.com/LautaroTiamat/dovela/contrib/sqldovela    # si usas database/sql
go tool dovela init          # escribe dovela.json; ajusta las rutas de las capas
```

Organiza el módulo en capas. Estas son las rutas que propone `init`. Puedes cambiarlas en `dovela.json`:

```
internal/domain/...         entidades, reglas de negocio, errores   (no importa ninguna otra capa)
internal/ports/...          interfaces: de entrada (casos de uso) y de salida (repositorios)
internal/app/...            casos de uso que implementan los puertos de entrada
internal/adapters/http/...  handlers: métodos con //dovela:route
internal/adapters/db/...    adaptadores de salida que implementan los puertos de salida
```

Genera el código y luego inicia el servicio desde `main`. `dovela.Run` lee la configuración de las variables de entorno, la valida, configura los logs, atiende las solicitudes y se apaga de forma ordenada:

```go
//go:generate go tool dovela generate

type Config struct {
	dovela.Settings                // APP_*, HTTP_*, API_KEYS, DOCS_*, LOG_*
	DB   sqlserver.Settings        // DB_HOST, DB_NAME, DB_USER, DB_PASSWORD…
	Pool gormdovela.Settings       // tamaños del pool, umbral de consultas lentas…
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	db, err := gormdovela.Setup(svc, c.DB.Dialector(c.Name), c.Pool) // pool, readiness, simulador, cierre
	if err != nil {
		return nil, err
	}
	return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
}

func main() {
	cfg := Config{Settings: dovela.Settings{Name: "bookstore"}}
	dovela.Run(&cfg, cfg.Start)
}
```

[Ejecutar un servicio](docs/es/CONFIGURATION.md) lista todas las variables. También puedes iniciar el servicio sin `dovela.Run`. En ese caso, crea la configuración en código con `s := dovela.DefaultSettings()`, cambia los valores que necesites y pásala a `dovelagen.New(deps, s.Options()...)`. Después llama a `srv.ListenAndServe(ctx, ":8080")`. Los valores, como las claves, los límites, los tiempos máximos y la configuración de la documentación, siempre se definen mediante `Settings`. Las opciones (`dovela.With…`) agregan lo que solo el código puede proporcionar, como un logger, un verificador de tokens o comprobaciones de salud.

```sh
go generate ./... && go build ./...   # o: go tool dovela build ./...
go tool dovela check                  # en CI: las reglas pasan y el código generado está al día
```

La interfaz de documentación se sirve en `/_dovela/`. La variable `DOCS_PREFIX` cambia esta ruta. Inicia sesión con la clave de acceso a la documentación. La interfaz se adapta a cualquier tamaño de pantalla, sigue el tema claro u oscuro del sistema y está disponible en inglés y en español. Cada lector puede cambiar el tema y el idioma desde la barra superior, y el navegador recuerda la elección. Las páginas se cargan sin recargar toda la vista y siguen funcionando sin JavaScript.

El framework escribe en inglés sus propios mensajes para los clientes de la API. Esto incluye los títulos de los problemas, los errores integrados y los mensajes de validación. Con `APP_LANGUAGE=es`, esos mensajes se escriben en español. Los códigos de error y los mensajes de tu aplicación no cambian.

La interfaz de documentación se abre en el idioma definido por `APP_LANGUAGE`, salvo que `DOCS_LANGUAGE` defina otro:

```sh
APP_LANGUAGE=en    # mensajes de la API en inglés
DOCS_LANGUAGE=es   # la documentación se abre en español
```

Los diagramas, incluidas las descargas en SVG y Mermaid, usan el idioma del lector. El texto que proviene de tu código, como los resúmenes, las descripciones y los mensajes de error, se muestra tal como está escrito.

[`examples/bookstore`](examples/bookstore) es una aplicación completa con ocho endpoints, entre ellos un stream de eventos, un WebSocket y una exportación CSV. Usa transacciones, SQLite y simulaciones. [`examples/bookstore-sql`](examples/bookstore-sql) construye el mismo catálogo sobre `database/sql` con SQL escrito a mano. Tiene cinco endpoints, sin el stream de eventos, el WebSocket ni la exportación CSV.

## Comandos

| Comando | Qué hace |
|---|---|
| `dovela new [-module path] <dir>` | Crea un proyecto nuevo con un servicio que tiene un recurso, SQL Server y Docker. Por defecto, la ruta del módulo es el nombre del directorio. |
| `dovela init [-name name]` | Crea `dovela.json` para el módulo. Por defecto, el nombre es el último elemento de la ruta del módulo. |
| `dovela generate [-q]` | Comprueba las reglas y escribe el paquete generado. Falla si alguna regla informa un error. Con `-q`, no imprime nada cuando termina bien. |
| `dovela check` | Comprueba las reglas y verifica que el código generado esté al día, sin escribir archivos. Úsalo en la CI. |
| `dovela build [go build flags]` | Genera el código y luego ejecuta `go build` con los argumentos indicados, o con `./...` si no hay ninguno. |
| `dovela openapi [-o file]` | Imprime el documento OpenAPI 3.1. |
| `dovela asyncapi [-o file]` | Imprime el documento AsyncAPI 3.0 de los streams de eventos y los WebSockets. |
| `dovela diagram [-format svg\|mermaid] [-o file] flow\|sequence <endpoint-id>` | Imprime un diagrama de un endpoint. |
| `dovela diagram [-format svg\|mermaid] [-o file] er\|architecture` | Imprime el modelo de datos o el mapa de la arquitectura. |
| `dovela rules` | Lista cada regla con su ID. |
| `dovela version` | Imprime la versión de Dovela. |

Los comandos `init`, `generate`, `check`, `openapi`, `asyncapi` y `diagram` aceptan `-C <dir>` para ejecutarse en otro directorio del módulo. El comando `build` lo acepta como primer argumento. Los diagramas se generan en SVG, salvo que se indique `-format mermaid`.

Cada versión también publica el comando como imagen de contenedor, `ghcr.io/lautarotiamat/dovela`, para los proyectos que no instalan herramientas de Go. Ejecútala en el directorio del módulo, por ejemplo `docker run --rm -v "$PWD:/src" ghcr.io/lautarotiamat/dovela:1.3.2 check`.

## Módulos

Todos los módulos se publican juntos, con el mismo número de versión. El módulo del framework contiene el núcleo. Cada integración es un módulo aparte, por lo que una aplicación descarga solo las dependencias de las integraciones que usa.

| Módulo o paquete | Qué es |
|---|---|
| `github.com/LautaroTiamat/dovela` | El framework. Incluye `Settings`, `Run`, el servidor, la autenticación, los límites, la interfaz de documentación y las simulaciones. |
| `…/dovela/cmd/dovela` | La herramienta de línea de comandos, con los comandos `new`, `init`, `generate`, `check`, `build`, `openapi`, `asyncapi`, `diagram`, `rules` y `version`. |
| `…/dovela/fault` | Errores de aplicación con un tipo y un código estable. El framework los convierte en respuestas de problema. |
| `…/dovela/page` | Paginación por número de página o por cursor. El dominio y los casos de uso pueden usarla. |
| `…/dovela/etag` | Etiquetas de entidad para la concurrencia optimista (`ETag`, `If-Match`). |
| `…/dovela/live` | Streams de eventos (`live.Events`), WebSockets (`live.Socket`) y hubs que envían cada evento a los clientes suscritos a él. |
| `…/dovela/schedule` | Tareas programadas, por expresión cron o por intervalo, compartidas entre las réplicas. |
| `…/dovela/env` | Llena structs de configuración a partir de variables de entorno, y lee los secretos desde archivos `_FILE`. Lo usa `dovela.Run`. |
| `…/dovela/trace` | Registra lo que ocurrió dentro de una solicitud (componentes, errores y SQL) para la documentación y los exportadores. |
| `…/dovela/rt` | El runtime del código generado. Las aplicaciones no lo llaman. |
| `…/dovela/messaging` | Outbox transaccional, relay, consumidores, inbox (bandeja de entrada), mensajes muertos y firma de mensajes. Funciona con cualquier broker. |
| `…/dovela/contrib/gormdovela` | Soporte para GORM. Ofrece la unidad de trabajo, las simulaciones y la paginación, la configuración de `sqlserver`, `postgres` y `mysql`, y los almacenes `outbox`, `queue` y `tasks`. |
| `…/dovela/contrib/sqldovela` | Soporte para `database/sql` (SQL escrito a mano, sqlc o sqlx). Ofrece las mismas funciones y los mismos subpaquetes que `gormdovela`. |
| `…/dovela/contrib/oidcdovela` | Tokens bearer de cualquier proveedor de OpenID Connect, e inicio de sesión único (SSO) para la documentación. |
| `…/dovela/contrib/redisdovela` | Soporte para Redis o Valkey. Comparte entre las réplicas los límites de solicitudes, las claves de idempotencia, las sesiones de la documentación y las claves de API revocadas. También incluye `streams`, un broker, y `broadcast`, que entrega los eventos de un hub en todas las réplicas. |
| `…/dovela/contrib/rabbitdovela` | Un broker de `messaging` sobre RabbitMQ 3.13 o posterior. |
| `…/dovela/contrib/kafkadovela` | Un broker de `messaging` sobre Apache Kafka 3.9 o posterior. |
| `…/dovela/contrib/oteldovela` | Trazas y métricas de OpenTelemetry, exportadas por OTLP o a Prometheus. |
| `…/dovela/contrib/grpcdovela` | Sirve las operaciones por gRPC, sin un archivo `.proto` que mantener. |
| `…/dovela/contrib/wsdovela` | El protocolo WebSocket para los handlers que devuelven `live.Socket`. |

## Documentación

[docs/es/README.md](docs/es/README.md) es el índice de la documentación. Todos los documentos también están disponibles en [inglés](docs/README.md). La documentación completa también se puede leer y consultar con un buscador en el [sitio web](https://lautarotiamat.github.io/dovela/es/).

- [Convenciones](docs/es/CONVENTIONS.md): los patrones que reconoce Dovela. Lee este documento primero.
- [Ejecutar un servicio](docs/es/CONFIGURATION.md): `dovela.Run`, variables de entorno y configuración de la base de datos.
- [Bases de datos](docs/es/DATABASES.md): GORM (`contrib/gormdovela`) o `database/sql` (`contrib/sqldovela`), SQL Server, PostgreSQL y MySQL, unidades de trabajo, simulaciones y caídas.
- [Validación](docs/es/VALIDATION.md): la etiqueta `validate`.
- [Autenticación](docs/es/AUTHENTICATION.md): claves de API y tokens bearer de OpenID Connect (`contrib/oidcdovela`), alcances (scopes) y el llamador en los handlers.
- [Resiliencia](docs/es/RESILIENCE.md): descarte de carga, una protección de memoria que mantiene el servicio dentro del límite de memoria de su contenedor, límites de solicitudes por dirección IP y por llamador compartidos entre réplicas (`contrib/redisdovela`), y circuit breakers alrededor de los puertos de salida.
- [Idempotencia](docs/es/IDEMPOTENCY.md): reintentos seguros de POST y PATCH con `Idempotency-Key`, guardados en memoria o en Redis.
- [Trazas y métricas](docs/es/OBSERVABILITY.md): soporte opcional para OpenTelemetry y Prometheus con `contrib/oteldovela`, los logs y el registro de auditoría.
- [Transportes](docs/es/TRANSPORTS.md): gRPC (`contrib/grpcdovela`) y mensajería con un outbox transaccional, un relay y consumidores (`dovela/messaging`, con Kafka, RabbitMQ, o Valkey o Redis Streams).
- [Tiempo real](docs/es/REALTIME.md): streams de eventos (server-sent events) y WebSockets hacia navegadores y otros clientes, compartidos entre réplicas mediante Valkey o Redis.
- [Trabajos en segundo plano](docs/es/JOBS.md): una cola en la base de datos de la aplicación (`contrib/sqldovela/queue`, `contrib/gormdovela/queue`), con los consumidores de `messaging`.
- [Tareas programadas](docs/es/SCHEDULING.md): expresiones cron e intervalos (`schedule`), compartidas por las réplicas a través de la base de datos de la aplicación, con una página en la documentación.
- [Reglas](docs/es/RULES.md): cada comprobación, con ejemplos de cómo corregir cada infracción.
- [Arquitectura](docs/es/ARCHITECTURE.md): cómo funciona el framework internamente.
- [Compatibilidad](docs/es/COMPATIBILITY.md): qué cubre la promesa de compatibilidad y cómo se garantiza.
- [Seguridad](docs/es/SECURITY.md): el modelo de seguridad y la lista de verificación del operador.
- [Modelo de amenazas](docs/es/THREAT_MODEL.md): qué protege el framework, frente a quién, y qué sigue siendo responsabilidad de la aplicación.
- [Publicación de versiones](docs/es/RELEASING.md): cómo se versionan, etiquetan y publican los módulos.

## Contribuir y seguridad

Haz tus preguntas y comparte tus ideas en [GitHub Discussions](https://github.com/LautaroTiamat/dovela/discussions), en inglés o en español. Informa los errores como [issues](https://github.com/LautaroTiamat/dovela/issues).

[CONTRIBUTING.md](docs/es/CONTRIBUTING.md) explica cómo compilar y probar el repositorio y qué requiere un cambio. Informa las vulnerabilidades de forma privada, como se describe en la [política de seguridad](.github/SECURITY.md). No las informes en un issue público.

## Estado

Dovela sigue el [versionado semántico](https://semver.org/lang/es/). Dentro de v1, una actualización nunca rompe una aplicación que funciona. Consulta [COMPATIBILITY.md](docs/es/COMPATIBILITY.md) para más detalles.

El framework, `messaging` y los módulos de `contrib` se publican juntos, con el mismo número de versión. Cada módulo de `contrib` requiere el framework de la misma versión, así que `go get` los mantiene compatibles. Cada versión admite las dos versiones más recientes de Go.

## Licencia

[MIT](LICENSE)
