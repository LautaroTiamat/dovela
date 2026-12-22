# Tareas programadas

[English](../SCHEDULING.md) · **Español**

El paquete `schedule` ejecuta tareas de la aplicación en momentos fijos, como una purga cada noche o una sincronización cada diez minutos. Cuando hay varias réplicas, cada ocurrencia se ejecuta en una sola de ellas. Si esa réplica muere, otra réplica toma su lugar. No necesitas desplegar nada más. Las réplicas se coordinan a través de una tabla en la propia base de datos de la aplicación.

El paquete es opcional. Una aplicación que no lo usa no recibe por su causa ninguna tabla, página ni dependencia adicional.

| Quieres | Usa |
|---|---|
| Algo hecho en momentos fijos | `schedule` (esta página) |
| Algo hecho después de una solicitud, o un trabajo por cada cliente | [Trabajos en segundo plano](JOBS.md), que una tarea puede publicar |
| Informar a otras aplicaciones lo que pasó | [Mensajería](TRANSPORTS.md#mensajería-outbox-relay-y-consumidor), con su outbox |
| Algo que se ejecuta una vez al desplegar una versión | Tus migraciones, o un job de la plataforma |

## Primeros pasos

```go
import (
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/tasks" // o contrib/sqldovela/tasks
	"github.com/LautaroTiamat/dovela/schedule"
)

type Config struct {
	dovela.Settings
	DB       postgres.Settings
	Pool     gormdovela.Settings
	Schedule schedule.Settings // SCHEDULE_*
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	db, err := gormdovela.Setup(svc, c.DB.Dialector(c.Name), c.Pool)
	if err != nil {
		return nil, err
	}

	store, err := tasks.New(db) // con database/sql: tasks.New(db, tasks.Postgres)
	if err != nil {
		return nil, err
	}
	if err := store.Migrate(svc.Context()); err != nil { // o aplica store.Schema() con tus migraciones
		return nil, err
	}

	history := app.NewHistoryService(repo.NewHistoryRepository(db))
	s := schedule.New(store, c.Schedule, schedule.WithLogger(svc.Logger))
	s.Cron("purge-history", "0 3 * * *", history.Purge,
		schedule.Description("Deletes the prices older than two years."))
	s.Every("sync-stock", 10*time.Minute, history.SyncStock, schedule.Timeout(2*time.Minute))

	svc.Use(
		dovela.WithTransport(s), // las tareas arrancan y se detienen con el servidor
		dovela.WithTasks(s),     // la página de la documentación, opcional
	)
	return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
}
```

`contrib/sqldovela/tasks` construye el almacén sobre un `*sql.DB` y recibe el dialecto como argumento: `tasks.Postgres`, `tasks.MySQL`, `tasks.SQLServer` o `tasks.SQLite`. `contrib/gormdovela/tasks` construye el mismo almacén sobre un `*gorm.DB` y lee el dialecto de su dialector.

Una tarea es una `func(ctx context.Context) error`, normalmente el método de un caso de uso. Debe retornar poco después de que termine su contexto. El contexto termina al vencer el timeout de la tarea, en el apagado y cuando la réplica ya no puede demostrar que tiene la tarea.

El nombre de una tarea la identifica para todas las réplicas y versiones. Si cambias el nombre de una tarea, se convierte en otra tarea. Un nombre tiene hasta 100 caracteres, que pueden ser letras minúsculas, dígitos, puntos, guiones y guiones bajos. Empieza con una letra o un dígito. Agrega las tareas antes de que arranque el servidor.

Si una tarea tiene un error, el servicio se detiene al arrancar. Los errores posibles incluyen una expresión incorrecta, un nombre inválido o repetido, una zona horaria desconocida y una opción fuera de rango. Un solo mensaje enumera todos los errores. `s.Err()` devuelve el mismo resultado, lo cual es útil en un test.

`schedule.NewMemoryStore()` guarda el estado en el proceso en lugar de la base de datos. Está pensado para tests, y para un servicio con una sola réplica que puede olvidar el trabajo pendiente al reiniciarse. Después de un reinicio, este almacén no recuerda nada. Las ocurrencias que vencieron mientras tanto no se ejecutan, y una ejecución interrumpida no se repite.

## Qué garantiza

- **Una réplica por ocurrencia.** Una réplica toma una ocurrencia actualizando la fila de la tarea, y solo si ninguna otra réplica la actualizó antes. Esto no depende de comparar los relojes de las réplicas.
- **Una tarea nunca se solapa consigo misma.** Mientras una ejecución está en curso, la tarea no vuelve a arrancar, ni en la misma réplica ni en otra. Esto también se aplica a las ejecuciones iniciadas a mano. Las ocurrencias que pasan durante una ejecución programada se omiten. Si pasan durante una ejecución iniciada a mano, la tarea se ejecuta una vez cuando esa ejecución termina.
- **Una réplica muerta no pierde la ejecución.** La réplica que ejecuta una tarea renueva su concesión (lease, `SCHEDULE_LEASE`, un minuto) cada quinta parte de la concesión. Si deja de renovarla, otra réplica registra la ejecución como `lost` y vuelve a ejecutar la tarea. Una réplica que pierde la conexión con la base de datos termina el contexto de sus propias ejecuciones a los tres cuartos de la concesión. Esto ocurre antes de que las demás réplicas puedan tomar esas ejecuciones.
- **Las ocurrencias perdidas se ejecutan una vez.** Si ninguna réplica estaba en marcha a las 3:00, la tarea se ejecuta cuando arranca una réplica. Se ejecuta una sola vez, sin importar cuántas ocurrencias se hayan perdido.

Una tarea que se registra por primera vez, o cuyo horario cambió, no recupera las ocurrencias anteriores. Su primera ocurrencia es la siguiente a ese momento.

Por lo tanto, una tarea se ejecuta **al menos una vez**. Si su réplica muere justo antes de que la tarea termine, la tarea se ejecuta de nuevo. Hay dos formas de lograr que una ejecución repetida no cause daño.

### Una vez, en la base de datos

`schedule.InTransaction()` ejecuta la tarea dentro de una transacción de la base de datos de la aplicación. La misma transacción también registra el fin de la ejecución:

```go
s.Cron("close-month", "0 6 1 * *", billing.CloseMonth, schedule.InTransaction())
```

Pase lo que pase con la réplica, los cambios de cada ocurrencia se aplican **una vez o ninguna**. Una ejecución que falla o muere no deja cambios. Una ejecución que otra réplica tomó no puede confirmar (commit). Los repositorios participan a través del contexto, como en cualquier unidad de trabajo. Lo mismo ocurre con los mensajes que la tarea publica por el [outbox](TRANSPORTS.md#mensajería-outbox-relay-y-consumidor) (bandeja de salida) y con los [trabajos](JOBS.md) que agrega a la cola.

- **Los otros sistemas no son parte de la transacción.** Para enviar un correo o llamar a otro servicio, haz que la tarea publique un trabajo por cada uno.
- **Mantén corta la tarea.** La transacción retiene una conexión y sus bloqueos hasta que la tarea termina. Para una gran cantidad de trabajo, haz que la tarea publique un trabajo por cada parte.
- Esta opción necesita un almacén en la base de datos de la aplicación (un `schedule.TxStore`), como uno de los almacenes de `contrib` que se muestran arriba. `NewMemoryStore` acepta la opción para tests, pero no tiene nada que deshacer. SQLite admite un solo escritor a la vez, así que con SQLite la tarea debe durar menos que la concesión.
- La tarea no puede ejecutarse ni pausarse a sí misma (`s.RunTask`, `s.PauseTask`) con el contexto de su propia ejecución. Esa llamada devuelve un error.

### Seguras de repetir

Una tarea que no puede ejecutarse en una transacción debe poder ejecutarse dos veces sin causar daño. Por ejemplo, borra las filas anteriores a una fecha en lugar de las primeras mil filas, o envía las solicitudes con una clave de idempotencia. `schedule.FromContext(ctx)` devuelve la ejecución actual. Su `Key()` identifica la ocurrencia como `<tarea>@<hora prevista en UTC>`, por ejemplo `close-month@20270101T060000.000Z`. La clave es la misma en todos los intentos, así que sirve bien como clave de idempotencia. La ejecución también tiene `Number`, `Attempt`, `Trigger` (`schedule` o `manual`) y `Due`.

Una tarea que no debe ejecutarse dos veces debe usar `schedule.Retries(0)`. Con esta opción no se repite nada, ni siquiera una ejecución que una réplica muerta dejó sin terminar. La tarea se ejecuta entonces como máximo una vez.

Solo en un caso dos réplicas pueden ejecutar la misma tarea durante un tiempo breve. Ocurre cuando una ejecución ignora su contexto. Su réplica perdió la base de datos y le pidió que se detuviera, pero la ejecución siguió. Con `InTransaction`, esa ejecución no puede confirmar.

## Cuándo se ejecutan las tareas

`s.Cron(name, expression, fn)` recibe los cinco campos clásicos de cron: minuto (0-59), hora (0-23), día del mes (1-31), mes (1-12) y día de la semana (0-7, donde 0 y 7 son domingo). Cada campo es `*`, un valor, un rango (`1-5`), un paso (`*/15`, `10-50/5`) o una lista de estos (`1,15,30-40`). Los meses y los días también aceptan sus nombres en inglés (`jan`, `mon`). También funcionan los atajos `@hourly`, `@daily` (o `@midnight`), `@weekly`, `@monthly` y `@yearly` (o `@annually`). Como en todo cron, cuando se restringen tanto el día del mes como el día de la semana, cuenta un día que coincida con cualquiera de los dos. Una expresión que nunca puede coincidir, como el 30 de febrero, se rechaza.

`s.Every(name, d, fn)` ejecuta la tarea cada `d`, con un mínimo de un segundo. El momento exacto dentro del intervalo depende del nombre de la tarea, en segundos enteros. Así, las tareas con el mismo intervalo no arrancan todas al mismo tiempo. La primera ejecución ocurre dentro de `d`. Ni un despliegue ni la duración de una ejecución cambian el ritmo. Para una hora concreta del día, usa `Cron`.

`s.Add(name, schedule, fn)` recibe cualquier `schedule.Schedule`. Se trata de un tipo con un método `Next(after time.Time) time.Time`, que devuelve el tiempo cero cuando no hay más ocurrencias. Si el tipo también tiene un método `String`, un cambio en ese texto hace que la tarea empiece de nuevo, igual que un cambio en una expresión cron.

**Zonas horarias.** Las expresiones usan `SCHEDULE_TIME_ZONE` (UTC por defecto). Una tarea puede usar su propia zona con `schedule.TimeZone("Europe/Madrid")`, indicada por su nombre IANA. `Local` se rechaza porque depende de la máquina. Los nombres de zona funcionan en imágenes de contenedor que no tienen base de datos de zonas horarias.

**Horario de verano.** Una ocurrencia en la hora que no existe se ejecuta en el momento del cambio. Una ocurrencia en la hora que se repite se ejecuta una vez, la primera. Las expresiones que coinciden con todas las horas (`*/10 * * * *`) mantienen su ritmo real en ambos cambios.

Cambiar el horario de una tarea (su expresión, intervalo o zona) hace que la tarea empiece de nuevo. Lo mismo ocurre al desplegar una versión que lo cambia. La siguiente ocurrencia es entonces la primera del horario nuevo. Durante un despliegue gradual, las réplicas de ambas versiones funcionan al mismo tiempo.

## Opciones de una tarea

| Opción | Valor por defecto | |
|---|---|---|
| `Timeout(d)` | `SCHEDULE_TIMEOUT`, 1 hora | El contexto de la ejecución termina cuando vence este tiempo. Si la tarea devuelve entonces un error, la ejecución cuenta como `timeout`. Una tarea que ignora su contexto conserva su lugar hasta que retorna. 30 segundos después, se registra un error sobre ella. |
| `Retries(n)` | 2 | Cuántas veces se repite una ejecución que no tuvo éxito, tanto si fue programada como si se hizo a mano. Los reintentos se detienen si antes llega la siguiente ocurrencia. Con 0, la tarea se ejecuta como máximo una vez. |
| `Backoff(d)` | 30 segundos | La espera antes del primer reintento. Cada reintento siguiente espera el doble, hasta 15 minutos (o hasta `d`, si es mayor). Una ejecución interrumpida por un apagado, o que se perdió, se repite enseguida. |
| `InTransaction()` | | La tarea y el registro de su fin se confirman juntos. Cada ocurrencia cambia la base de datos [una vez o ninguna](#una-vez-en-la-base-de-datos). |
| `StartWithin(d)` | | Omite las ocurrencias que no pudieron arrancar dentro de `d` desde su hora prevista, porque ninguna réplica estaba en marcha o todas estaban ocupadas. Estas ocurrencias se registran como `skipped` en lugar de ejecutarse con retraso. También descarta los reintentos de una ejecución programada que arrancarían más tarde. Un reintento descartado no se registra como ejecución. |
| `TimeZone(name)` | `SCHEDULE_TIME_ZONE` | La zona de la expresión cron de la tarea. |
| `Description(text)` | | Una descripción de lo que hace la tarea, que se muestra en la página de la documentación. |

Una ejecución programada no se reintenta si falla mientras su tarea está en pausa. Tampoco se reintenta si su tarea se pausa mientras la ejecución espera un reintento. Cuando varias tareas vencen a la vez y no hay lugar para todas, arrancan primero las que más tiempo esperaron.

## Configuración

Lee `schedule.Settings` junto con el resto de la configuración.

| Variable | Valor por defecto | |
|---|---|---|
| `SCHEDULE_TIME_ZONE` | `UTC` | La zona de las expresiones cron, por su nombre IANA. |
| `SCHEDULE_INTERVAL` | `10s` | Cada cuánto lee el estado cada réplica, con una consulta pequeña. Las tareas arrancan a tiempo sea cual sea este valor. Define cuánto puede tardar en arrancar una ejecución pedida en otra réplica (de 1s a 1m). |
| `SCHEDULE_LEASE` | `1m` | Cuánto tiempo puede pasar una réplica sin responder antes de que otra réplica repita lo que estaba ejecutando (al menos 10s). |
| `SCHEDULE_TIMEOUT` | `1h` | El timeout de las tareas que no definen uno propio (al menos 1s). |
| `SCHEDULE_MAX_RUNNING` | `10` | La cantidad de tareas que una réplica ejecuta a la vez (al menos 1). Las demás tareas esperan, u otra réplica las toma. |
| `SCHEDULE_HISTORY` | `100` | La cantidad de ejecuciones que se guardan de cada tarea (de 1 a 10000). |
| `SCHEDULE_DISABLED` | `false` | Esta réplica no ejecuta tareas. Aun así las muestra en la documentación, y una ejecución pedida allí va a las demás réplicas. Para ejecutar las tareas por separado de la API, despliega la misma imagen dos veces y activa esta variable en las réplicas de la API. |

En el apagado no arranca ninguna ejecución nueva. Las ejecuciones en curso tienen el timeout de apagado del servidor para terminar. Poco antes de que venza ese timeout, su contexto termina. Una ejecución que retorna en ese momento se registra como `interrupted`, y otra réplica la repite enseguida, salvo que la tarea tenga `Retries(0)`. Si una ejecución no retorna a tiempo, otra réplica la repite cuando vence su concesión.

Mientras no se puede acceder a la base de datos, no arranca ninguna tarea. Cada réplica registra `schedule: reading or saving the state of the tasks failed; retrying` y lo vuelve a intentar, con esperas de entre un segundo y un minuto.

Las tareas comparten con las solicitudes el pool de conexiones de la base de datos. Tenlas en cuenta al dimensionar el pool (`DB_MAX_OPEN_CONNS`).

## Las tablas

El almacén guarda una fila por tarea en `dovela_tasks`, y las últimas ejecuciones de cada tarea en `dovela_task_runs`. Los tiempos se guardan como milisegundos Unix (`BIGINT`). `Migrate` crea las tablas y no hace nada si ya existen. Varias réplicas pueden llamarlo al mismo tiempo. Para crear las tablas con tus propias migraciones, aplica las sentencias que devuelve `Schema()`. Luego dale al servicio una cuenta de base de datos sin permiso para cambiar el esquema. Se admiten PostgreSQL, MySQL, SQL Server y SQLite.

Dos aplicaciones que comparten una base de datos necesitan tablas separadas: `tasks.New(db, tasks.Postgres, tasks.WithTables("billing.tasks", "billing.task_runs"))`. Con GORM, la opción viene de `contrib/sqldovela/tasks`: `tasks.New(db, sqltasks.WithTables(…))`, con ese paquete importado como `sqltasks`. Cuando quitas una tarea del código, su fila queda en la tabla. La fila no causa ningún problema, y puedes borrarla. Si borras la fila de una tarea que todavía existe, la tarea empieza de nuevo. Sus ejecuciones conservan sus números.

Con GORM, las sentencias del almacén se ejecutan en la conexión de GORM pero fuera de sus callbacks. Por eso no aparecen en las trazas.

Mantén sincronizados los relojes de las réplicas (NTP). Cada réplica usa su propio reloj para decidir que llegó la hora de una tarea.

## La página de la documentación

Con `dovela.WithTasks(s)`, la documentación muestra una página **Tareas programadas** en `DOCS_PREFIX/tasks`. La página muestra el horario de cada tarea, sus próximas y últimas ejecuciones, cuánto tardaron y sus errores. También muestra qué réplica ejecuta cada tarea, identificada por el nombre del host seguido de un sufijo aleatorio. Para la tarea seleccionada, la página lista sus últimas 50 ejecuciones. Desde esta página, un lector puede **ejecutar una tarea ahora**, además de su horario, y **pausarla**. Una tarea en pausa mantiene detenido su horario hasta que se reanuda, incluso después de reinicios y despliegues. Aun así, se puede ejecutar a mano. Las ocurrencias que vencieron mientras la tarea estaba en pausa no se ejecutan, y una ejecución en curso continúa. Pedir que se ejecute una tarea que ya está en curso no tiene efecto. Cada acción, incluso una rechazada, se [audita](OBSERVABILITY.md#log-de-auditoría) como `docs.task_run`, `docs.task_pause` o `docs.task_resume`.

`DOCS_TASK_ROLES` limita la página a los lectores del inicio de sesión único (SSO) que tienen uno de los roles indicados. Los demás lectores reciben `403`. Si la variable no está definida, cualquier lector de la documentación puede usar la página. En ese caso, el servicio registra una advertencia al arrancar cuando se ejecuta en producción o usa inicio de sesión único.

Los errores de las tareas se guardan (sus primeros 500 bytes) y se muestran en esta página tal como se devolvieron. No incluyas en ellos secretos ni datos personales.

Las mismas funciones están disponibles en código a través de `dovela.TaskAdmin`: `s.ScheduledTasks(ctx)`, `s.TaskRuns(ctx, name, limit)`, `s.RunTask(ctx, name)` y `s.PauseTask(ctx, name, paused)`. Devuelven `dovela.ErrTaskUnknown` para un nombre que no corresponde a ninguna tarea. `RunTask` devuelve `dovela.ErrTaskRunning` mientras la tarea está en ejecución. Cuando `RunTask` y `PauseTask` se llaman dentro de una unidad de trabajo, forman parte de ella.

## Logs, trazas y métricas

Cada ejecución se registra en el log al terminar, con `task`, `run`, `run_id`, `trigger`, `due`, `attempt`, `outcome` y `duration`. Los campos `error` y `retry_at` se agregan cuando corresponden:

| Mensaje | Nivel |
|---|---|
| `schedule: a task ended` | info: la ejecución tuvo éxito |
| `schedule: a task was interrupted; it will be repeated` | info |
| `schedule: a task failed; it will be retried` | warning |
| `schedule: a task failed; it waits for its next occurrence` | error |
| `schedule: a task was skipped` | warning (`StartWithin`) |

Con [`contrib/oteldovela`](OBSERVABILITY.md):

```go
s := schedule.New(store, c.Schedule, schedule.WithLogger(svc.Logger), schedule.WithHooks(tel.ScheduleHooks()))
...
if err := tel.ObserveTasks(s); err != nil {
	return nil, err
}
```

Cada ejecución es una traza aparte llamada `schedule <task>`. La traza contiene las sentencias y las llamadas que hace la ejecución. Tiene los atributos `dovela.task`, `dovela.task.trigger`, `dovela.task.run_id`, `dovela.task.attempt` y `outcome`. Una ejecución que no tuvo éxito marca su span como fallido. Con `schedule.Hooks` (`Started`, `Finished`), otro código puede observar las ejecuciones de la misma forma.

| Métrica (nombre en Prometheus) | |
|---|---|
| `dovela.schedule.runs` (`dovela_schedule_runs_total`) | Ejecuciones, por `dovela.task`, `outcome` (`success`, `failed`, `timeout`, `interrupted`, `lost`, `skipped`) y `dovela.task.retry` (si la ejecución se va a repetir). |
| `dovela.schedule.run.duration` (`dovela_schedule_run_duration_seconds`) | Cuánto tardaron las ejecuciones, por `dovela.task` y `outcome`. |
| `dovela.schedule.last_success_age` (`dovela_schedule_last_success_age_seconds`) | Segundos desde el último éxito de la tarea. No aparece hasta que la tarea tiene éxito por primera vez. |
| `dovela.schedule.delay` (`dovela_schedule_delay_seconds`) | Segundos de retraso de la tarea para arrancar. 0 cuando no le toca o está en ejecución. |
| `dovela.schedule.paused` (`dovela_schedule_paused`) | 1 mientras la tarea está en pausa. |

Configura una alerta sobre `dovela.schedule.last_success_age`, con un umbral para cada tarea. Para una tarea diaria, usa 26 horas. El valor crece sin importar la causa. La tarea puede fallar, estar en pausa o no tener ninguna réplica que la ejecute. Cada réplica lee de la base de datos las tres últimas métricas, así que agrégalas con `max`. No uses `sum`.

## Tests

Prueba la función de una tarea como cualquier otro caso de uso. Para comprobar el registro (nombres, expresiones y zonas) sin base de datos, usa este código:

```go
s := schedule.New(schedule.NewMemoryStore(), schedule.Settings{})
registerTasks(s, history)
if err := s.Err(); err != nil {
	t.Fatal(err)
}
```

`schedule.ParseCron(expression, location)` devuelve un horario. Su método `Next` indica cuándo se ejecutaría ese horario.
