# Trabajos en segundo plano

[English](../JOBS.md) · **Español**

`contrib/sqldovela/queue` mantiene una cola de trabajos en la propia base de datos de la aplicación. `contrib/gormdovela/queue` ofrece la misma cola para GORM. Algunos ejemplos de trabajos son enviar un correo, generar un informe o llamar a un servicio externo lento. Una solicitud agrega el trabajo a la cola y devuelve su respuesta. Una réplica ejecuta el trabajo poco después y lo vuelve a intentar si falla. No necesitas desplegar ningún broker.

La cola es un broker de [mensajería](TRANSPORTS.md#mensajería-outbox-relay-y-consumidor) que guarda sus mensajes en una tabla. Por eso, el consumidor, los reintentos, los mensajes muertos, su página en la documentación y las métricas son los mismos que con Kafka. La cola es opcional. Una aplicación que no la usa no recibe ninguna tabla ni dependencia adicional.

| Quieres | Usa |
|---|---|
| Trabajo que esta aplicación hace después de la solicitud, o más tarde | Esta cola |
| Avisar a otras aplicaciones, o a varios consumidores, sobre lo que ocurrió | El [outbox](TRANSPORTS.md#mensajería-outbox-relay-y-consumidor) (bandeja de salida), con un broker |
| Trabajo hecho en momentos fijos | [Tareas programadas](SCHEDULING.md), que pueden publicar trabajos en esta cola |

## Primeros pasos

```go
import (
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/queue" // o contrib/sqldovela/queue
	sqlqueue "github.com/LautaroTiamat/dovela/contrib/sqldovela/queue"
	"github.com/LautaroTiamat/dovela/messaging"
)

type Config struct {
	dovela.Settings
	DB    postgres.Settings
	Pool  gormdovela.Settings
	Queue sqlqueue.Settings // QUEUE_*
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	db, err := gormdovela.Setup(svc, c.DB.Dialector(c.Name), c.Pool)
	if err != nil {
		return nil, err
	}

	// Con database/sql: queue.New(db, queue.Postgres, c.Queue, queue.WithLogger(svc.Logger))
	jobs, err := queue.New(db, c.Queue, sqlqueue.WithLogger(svc.Logger))
	if err != nil {
		return nil, err
	}
	if err := jobs.Migrate(svc.Context()); err != nil { // o aplica jobs.Schema() con tus migraciones
		return nil, err
	}

	invoices := app.NewInvoiceService(repo.NewInvoiceRepository(db), mail, jobs)
	worker, err := messaging.NewConsumer(jobs, "shop", []messaging.Route{
		{Topic: "invoice.send", Handle: messaging.HandleJSON(invoices.Send)},
	}, messaging.WithInbox(jobs), messaging.WithConsumerLogger(svc.Logger))
	if err != nil {
		return nil, err
	}

	svc.Use(
		dovela.WithTransport(worker), // los trabajos arrancan y se detienen con el servidor
		dovela.WithDeadLetters(messaging.DeadLetterConsole(jobs, "invoice.send")), // la página de la documentación, opcional
	)
	return dovelagen.New(dovelagen.Deps{Invoices: invoices}, svc.Options()...)
}
```

`sqlqueue.New` recibe un `*sql.DB` y el dialecto: `sqlqueue.Postgres`, `sqlqueue.MySQL`, `sqlqueue.SQLServer` o `sqlqueue.SQLite`. La versión de `queue.New` para GORM recibe un `*gorm.DB` y lee el dialecto de su dialector. Sus opciones (`WithLogger`, `WithTable`) y su configuración son las de `contrib/sqldovela/queue`. Ambas funciones devuelven el mismo `*sqlqueue.Queue`.

El caso de uso depende de un puerto que la cola implementa. Publica el trabajo **dentro de la transacción de sus cambios**:

```go
type Jobs interface {
	Publish(ctx context.Context, msgs ...messaging.Message) error
}

func (s *InvoiceService) Create(ctx context.Context, in NewInvoice) error {
	return s.tx.WithinTx(ctx, func(ctx context.Context) error {
		id, err := s.invoices.Create(ctx, in)
		if err != nil {
			return err
		}
		m, err := messaging.NewMessage("invoice.send", SendInvoice{ID: id})
		if err != nil {
			return err
		}
		return s.jobs.Publish(ctx, m)
	})
}

// Send es el trabajo.
func (s *InvoiceService) Send(ctx context.Context, in SendInvoice) error { ... }
```

El trabajo existe solo si la transacción se confirma (commit), y una confirmación siempre crea el trabajo. Una [simulación](DATABASES.md#simulaciones) no publica nada.

Como con cualquier broker, una ruta también puede nombrar una `Operation` de la API en lugar de una función.

## Qué garantiza

- **No se pierde ningún trabajo.** El trabajo se guarda en la base de datos desde que el cambio se confirma hasta que su trabajo termina. Si la réplica que lo ejecuta se detiene, otra réplica toma el trabajo cuando vence su concesión (lease, `QUEUE_LEASE`, un minuto).
- **Los cambios que un trabajo hace en la base de datos ocurren una sola vez.** Con `messaging.WithInbox(jobs)`, el trabajo se ejecuta en una transacción que además lo saca de la cola. Ambas cosas se confirman, o no se confirma ninguna. Un fallo, un panic o un proceso detenido no deja nada a medias ni nada hecho dos veces.
- **Solo una réplica ejecuta un trabajo a la vez.** Mientras el trabajo se ejecuta, la concesión se renueva cada vez que pasa una quinta parte de ella, sin importar cuánto tarde el trabajo. Una réplica que pierde el contacto con la base de datos cancela sus trabajos cuando pasaron tres cuartos de la concesión. Esto ocurre antes de que otras réplicas puedan tomar esos trabajos. Si un trabajo continúa de todos modos, su transacción no puede confirmarse.

**Las acciones fuera de la base de datos ocurren al menos una vez.** Ninguna cola puede cambiar esto. Por ejemplo, si el proceso se detiene después de que el servidor de correo aceptó el mensaje, pero antes de que la transacción se confirme, el trabajo se ejecuta de nuevo. Cuando el otro sistema acepta una clave de idempotencia, como hacen los proveedores de pagos, pasa el ID del mensaje como esa clave. El ID es el mismo en todos los intentos. Para obtener el ID, usa un `Handle` que reciba el `messaging.Message`.

Dos notas sobre `WithInbox(jobs)` (inbox, bandeja de entrada):

- La transacción permanece abierta mientras el trabajo se ejecuta. Para un trabajo que tarda minutos, o que pasa la mayor parte de su tiempo en una llamada de red, no uses el inbox. El trabajo se ejecuta entonces fuera de toda transacción y puede repetirse completo. Haz que ese trabajo sea idempotente, o que abra sus propias transacciones cortas.
- El inbox requiere el nivel de aislamiento por defecto de la base de datos. Con `REPEATABLE READ` en PostgreSQL o `SNAPSHOT` en SQL Server, un trabajo que dura más que la quinta parte de la concesión no podría confirmarse. SQLite permite un solo escritor a la vez, así que un trabajo en ejecución bloquea todas las demás escrituras. Mantén los trabajos cortos en SQLite.

La cola puede funcionar como inbox solo para su propio consumidor. Si se la das a otro consumidor, `Once` devuelve un error.

Los trabajos no tienen orden. Varios trabajos se ejecutan al mismo tiempo, y un trabajo que falla espera mientras los demás continúan.

## Publicar

- `jobs.Publish(ctx, msgs...)` ejecuta los trabajos lo antes posible. Una réplica que publica trabajos los arranca pocos milisegundos después de la confirmación. Una réplica inactiva revisa la cola cada `QUEUE_INTERVAL`.
- `jobs.PublishAt(ctx, at, msgs...)` ejecuta los trabajos en un momento dado, por ejemplo un recordatorio dentro de 24 horas. Un momento que ya pasó significa lo antes posible.
- `jobs.Cancel(ctx, ids...)` saca de la cola los trabajos que todavía esperan, ya sea su hora o un nuevo intento. Devuelve la cantidad de trabajos que sacó. Un uso típico es el recordatorio de una factura que ya se pagó. No saca los trabajos que se están ejecutando ni los mensajes muertos.

Los tres métodos usan la unidad de trabajo de `ctx`, si la hay. Igual que el outbox, `Publish` y `PublishAt` completan el `ID` y el `Time` de los mensajes que no los tienen. También agregan el ID de solicitud de `ctx` como el header `X-Request-Id`, para que los logs del trabajo puedan relacionarse con la solicitud. Todo mensaje necesita un topic. Cuando una llamada contiene más de 200 mensajes y `ctx` no tiene una transacción, los mensajes se guardan en una transacción propia.

**Trabajos únicos.** Si un trabajo tiene el mismo ID que un trabajo que ya está en la cola (en espera, en ejecución o muerto), se omite sin error. Si usas un ID propio, como `"reminder-" + invoiceID`, publicar el trabajo dos veces lo ejecuta una sola vez. El ID vuelve a estar disponible cuando el trabajo termina. Un ID puede tener como máximo 100 bytes.

**Desde una tarea programada.** Una tarea que publica muchos trabajos debe usar [`schedule.InTransaction()`](SCHEDULING.md#una-vez-en-la-base-de-datos). Así, cada ocurrencia de la tarea publica los trabajos exactamente una vez:

```go
s.Cron("remind", "0 9 * * *", func(ctx context.Context) error {
	return reminders.PublishAll(ctx) // un trabajo por cada cliente
}, schedule.InTransaction())
```

## Fallos

| Lo que devuelve el trabajo | Qué pasa |
|---|---|
| `nil` | El trabajo sale de la cola. |
| Un error | El trabajo espera `QUEUE_RETRY_DELAY` antes del siguiente intento. La espera se duplica después de cada fallo, hasta `QUEUE_MAX_RETRY_DELAY`. Se suma un extra al azar de hasta una cuarta parte, para que los trabajos que fallaron juntos no se reintenten juntos. |
| Un error de `fault` con `WithRetryAfter(d)` | Lo mismo que un error, pero el trabajo espera al menos `d`. |
| `messaging.Permanent(err)`, o un error de `fault` sin `RetryAfter` cuyo tipo atribuye la culpa al trabajo. Esto incluye todos los tipos salvo interno, límite de solicitudes y no disponible, por ejemplo inválido, no encontrado o conflicto. | El trabajo pasa a los mensajes muertos de inmediato. Con `messaging.HandleJSON`, ocurre lo mismo con un payload que no es un JSON válido para su tipo. |
| Un error en el intento `QUEUE_MAX_ATTEMPTS` | El trabajo pasa a los mensajes muertos. |
| Un panic, o más de `QUEUE_TIMEOUT` | Lo mismo que un error. El proceso sigue funcionando. |
| El proceso se detiene | Otra réplica ejecuta el trabajo cuando vence su concesión. Después de `QUEUE_MAX_ATTEMPTS` intentos y tres más, el trabajo pasa a los mensajes muertos sin ejecutarse. Esto evita que un trabajo que hace caer el proceso lo haga de forma indefinida. |

Los mensajes muertos permanecen en la tabla hasta que alguien los reencola o los descarta, o hasta que pasa `QUEUE_DEAD_RETENTION`. Puedes reencolarlos o descartarlos desde [la página de la documentación](TRANSPORTS.md#la-página-de-mensajes-muertos) o en código (`Requeue`, `Discard`). Un trabajo reencolado se ejecuta lo antes posible, de nuevo con todos sus intentos. El último error (sus primeros 500 caracteres) se guarda y se muestra en esa página. No incluyas secretos ni datos personales en los mensajes de error.

Durante el apagado, no arranca ningún trabajo nuevo. Los trabajos en curso tienen el timeout de apagado del servidor para terminar. El apagado no cancela su contexto. Si un trabajo no termina a tiempo, otra réplica lo repite cuando vence su concesión.

Mientras no se puede acceder a la base de datos, un consumidor registra `queue: taking jobs failed; retrying` y lo vuelve a intentar. La espera se duplica cada vez, hasta 30 segundos. El consumidor también sigue intentándolo si la base de datos no está disponible al arrancar.

## Configuración

| Variable | Valor por defecto | |
|---|---|---|
| `QUEUE_INTERVAL` | `1s` | Cada cuánto revisa la cola una réplica inactiva. Cada revisión es una consulta pequeña por topic (al menos 10ms). |
| `QUEUE_CONCURRENCY` | `10` | La cantidad de trabajos que cada consumidor ejecuta al mismo tiempo (de 1 a 256). |
| `QUEUE_LEASE` | `1m` | Cuánto tiempo puede pasar una réplica sin responder antes de que otra réplica repita sus trabajos (al menos 1s). |
| `QUEUE_TIMEOUT` | `15m` | El contexto de un trabajo termina después de este tiempo (al menos 1s). |
| `QUEUE_RETRY_DELAY` | `10s` | La espera después del primer fallo. Se duplica después de cada fallo (al menos 10ms). |
| `QUEUE_MAX_RETRY_DELAY` | `1h` | La espera más larga entre intentos (al menos 10ms, y nunca menor que `QUEUE_RETRY_DELAY`). |
| `QUEUE_MAX_ATTEMPTS` | `10` | La cantidad de intentos antes de que un trabajo pase a los mensajes muertos (al menos 1). Con los valores por defecto, esto lleva alrededor de una hora y media. |
| `QUEUE_DEAD_RETENTION` | `0` | Se borran los mensajes muertos más antiguos que este valor. 0 los conserva. El consumidor de cada topic lo comprueba cada minuto, o cada décima parte de este valor si es menor. |

**Conexiones.** Los trabajos comparten el pool de conexiones con las solicitudes. Con el inbox, cada trabajo retiene una conexión mientras se ejecuta. Mantén `DB_MAX_OPEN_CONNS` por encima de `QUEUE_CONCURRENCY` más las conexiones que necesitan las solicitudes. Mantén `DB_MAX_IDLE_CONNS` al menos igual a `QUEUE_CONCURRENCY`. De lo contrario, las conexiones se abren y se cierran todo el tiempo.

**Trabajos lentos.** Los topics de un consumidor comparten sus lugares y se turnan. Por eso, un topic con muchos trabajos pendientes no detiene a los demás topics. Sin embargo, los trabajos lentos pueden ocupar todos los lugares. Dales a los trabajos lentos un consumidor propio, con un segundo `queue.New` que tenga su propia `Concurrency` y use la misma tabla.

**Réplicas dedicadas a trabajos.** Despliega la misma imagen dos veces. Registra el consumidor solo donde lo habilite una configuración propia. Las réplicas sin el consumidor pueden publicar trabajos de todos modos.

## La tabla

La tabla `dovela_queue` tiene una fila por trabajo. La fila se borra cuando el trabajo termina. La tabla tiene un índice nombrado según ella (`dovela_queue_due`). `Migrate` crea la tabla y el índice, y no hace nada si ya existen. Varias réplicas pueden llamarlo al mismo tiempo. Para crearlos con tus propias migraciones, aplica las sentencias de `Schema()`. Se admiten PostgreSQL, MySQL, SQL Server y SQLite. Si dos aplicaciones comparten una base de datos, cada una necesita su propia tabla, por ejemplo `queue.WithTable("billing.queue")`.

Cada topic tiene un único grupo de consumidores. El mismo `Queue` rechaza un segundo grupo para el mismo topic. Si necesitas dos acciones distintas, publica dos trabajos. El grupo solo identifica al consumidor en los logs y en los mensajes muertos.

Las concesiones y las esperas usan los relojes de las réplicas. Mantén los relojes sincronizados con NTP, con unos pocos segundos de diferencia como máximo.

Con GORM, las sentencias de la cola se ejecutan en la conexión de GORM, pero fuera de sus callbacks. Por eso, no aparecen en las trazas. Sus errores siguen siendo los de `gormdovela` (`ErrUnavailable`, `ErrTransactionConflict`).

No le pases `messaging.WithSigning` al consumidor de la cola. Los trabajos de la cola no van firmados, porque quien puede escribir en esa tabla también puede escribir en el resto de tus datos.

**Capacidad.** En los tests de este repositorio, dos procesos con 16 lugares cada uno procesaron varios miles de trabajos vacíos por segundo en PostgreSQL y MySQL, y unos dos mil en SQL Server, todo en una sola máquina. El límite es la base de datos, y es la misma base de datos que usa tu aplicación. Para decenas de miles de trabajos por segundo, o para muchos consumidores de los mismos eventos, usa un broker. El código de los consumidores no cambia.

## Métricas

Con [`contrib/oteldovela`](OBSERVABILITY.md):

```go
worker, err := messaging.NewConsumer(jobs, "shop", routes, messaging.WithInbox(jobs), messaging.WithConsumerHooks(tel.ConsumerHooks()))
err = tel.ObserveQueue(jobs)
err = tel.ObserveDeadLetters(jobs, "invoice.send")
```

Cada trabajo tiene su propia traza, llamada `process <topic>`. La traza incluye las sentencias y las llamadas que hace el trabajo.

| Métrica (nombre en Prometheus) | |
|---|---|
| `dovela_messaging_queue_oldest_age_seconds` | El retraso del trabajo que más tiempo lleva esperando. El valor es 0 cuando no hay trabajos. Configura una alerta sobre esta métrica. Crece de forma continua cuando los consumidores no alcanzan a procesar los trabajos o están caídos. |
| `dovela_messaging_queue_pending`, `dovela_messaging_queue_failed` | Trabajos en espera o en ejecución, incluidos los diferidos, y mensajes muertos. |
| `dovela_messaging_handled_total`, `dovela_messaging_handle_duration_seconds`, `dovela_messaging_dead_letters…` | Lo mismo que [con cualquier broker](TRANSPORTS.md#métricas). |

Todas las réplicas informan la misma cola. Por eso, agrega los gauges con `max` en lugar de `sum`.
