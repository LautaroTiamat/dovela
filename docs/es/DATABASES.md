# Bases de datos

[English](../DATABASES.md) · **Español**

Dovela funciona con cualquier base de datos a través de sus puertos. Un adaptador de salida es código Go común. Las integraciones de bases de datos agregan funciones que el framework solo puede ofrecer cuando tiene acceso a la base de datos:

- **Unidades de trabajo**: una transacción por caso de uso. Cada repositorio se une a esa transacción.
- **Simulaciones**: la interfaz de documentación (`/_dovela`) ejecuta un endpoint contra la base de datos real y siempre deshace (rollback) la transacción. Las simulaciones solo se ofrecen cuando el analizador no encuentra ninguna sentencia fuera de la transacción de la solicitud en un adaptador de salida (regla DOV500). Cuando encuentra una en otra capa (DOV501) o en un handle de sqlx o de pgx (DOV502), las simulaciones siguen disponibles, y la consola de la documentación nombra los lugares que una simulación no deshace. Durante una simulación, la base de datos instrumentada también rechaza cualquier sentencia que lleve el contexto de la solicitud pero que se ejecutaría fuera de su transacción. El trabajo iniciado sin ese contexto no está cubierto, por ejemplo una goroutine o una llamada de GORM sin `WithContext`. Consulta [Varias bases de datos](#varias-bases-de-datos) más abajo.
- **Trazas**: cada sentencia SQL aparece en la traza de la solicitud con su operación, sus tablas, sus filas y su duración. En las simulaciones, la traza también muestra una muestra de las filas devueltas.
- **Logs**: las sentencias fallidas y las lentas se registran con sus marcadores de posición (placeholders). Los valores de los argumentos nunca se registran. Consulta [Logs](#logs).
- **Caídas**: cuando no se puede acceder a la base de datos, el servicio responde `503 database_unavailable` con `Retry-After: 5` en lugar de `500`. La excepción es una escritura cuyo resultado se desconoce. Consulta [Escrituras en duda](#escrituras-en-duda).
- **Conflictos**: el servidor puede abortar una transacción por un conflicto con otra transacción, como un deadlock o un fallo de serialización. En ese caso, el servicio responde `503 transaction_conflict` con `Retry-After: 1`. El servidor ya deshizo la transacción, así que el cliente puede enviar la solicitud de nuevo. Consulta [Conflictos](#conflictos).
- **Tablas por endpoint**: la documentación muestra qué tablas lee y escribe cada endpoint.

Dos integraciones ofrecen todas estas funciones. Elige la que corresponda a la forma en que tu aplicación accede a la base de datos:

| | `contrib/gormdovela` | `contrib/sqldovela` |
|---|---|---|
| Para | GORM | `database/sql`: SQL escrito a mano, sqlc, sqlx, squirrel o cualquier driver |
| Handle en los adaptadores | `gormdovela.Conn(ctx, r.db)` | `sqldovela.Conn(ctx, r.db)` |
| Unidad de trabajo | `gormdovela.WithinTx`, `TxManager` | `sqldovela.WithinTx`, `TxManager` |
| Tablas en la documentación | Se obtienen de los modelos y del SQL crudo | Se obtienen de las constantes SQL de cada llamada |
| Filas en las simulaciones | Se obtienen del destino de `Find`, `First`… | Se obtienen de las filas leídas |
| Dialectos | `gormdovela/sqlserver`, `gormdovela/postgres`, `gormdovela/mysql` o cualquier dialector de GORM | `sqldovela/sqlserver`, `sqldovela/postgres`, `sqldovela/mysql` o cualquier driver de `database/sql` |

Ambas integraciones son módulos separados, así que las aplicaciones que no las usan no descargan nada. Además, ambas son opcionales. La regla de unidad de trabajo (DOV500) y las listas de tablas cubren el código de `database/sql` solo en los módulos que importan `sqldovela`. La regla DOV701 (SQL construido a partir de texto) revisa todos los módulos.

## database/sql: sqldovela

```sh
go get github.com/LautaroTiamat/dovela/contrib/sqldovela
```

### Abrir la base de datos

Con `dovela.Run`, el struct de configuración lee del entorno la conexión y la configuración del pool:

```go
import (
	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/postgres"
)

type Config struct {
	dovela.Settings
	DB   postgres.Settings  // DB_HOST, DB_NAME, DB_USER, DB_PASSWORD, DB_SSLMODE…
	Pool sqldovela.Settings // DB_MAX_OPEN_CONNS, DB_SLOW_QUERY_THRESHOLD…
}

func main() {
	var cfg Config
	dovela.Run(&cfg, func(svc *dovela.Service) (*dovela.Server, error) {
		src, err := cfg.DB.Source(cfg.Name)
		if err != nil {
			return nil, err
		}
		db, err := sqldovela.Setup(svc, src, cfg.Pool) // pool, readiness, simulador, cierre
		if err != nil {
			return nil, err
		}
		return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
	})
}
```

`sqldovela.Settings` lee las variables del pool `DB_MAX_OPEN_CONNS`, `DB_MAX_IDLE_CONNS`, `DB_CONN_MAX_LIFETIME`, `DB_CONN_MAX_IDLE_TIME`, `DB_CONNECT_TIMEOUT` y `DB_SLOW_QUERY_THRESHOLD`. Son las mismas variables que usa `gormdovela`. [Configuración](CONFIGURATION.md#bases-de-datos-gormdovela) lista sus valores por defecto. Si construyes la configuración en código, parte de `sqldovela.DefaultSettings()`. En un literal `sqldovela.Settings{}`, los valores cero no mantienen conexiones inactivas, nunca reciclan conexiones y no registran sentencias lentas.

`sqldovela.Setup` realiza los siguientes pasos:
- Abre el pool a través de un driver instrumentado y define el tamaño del pool.
- Agrega la comprobación de disponibilidad (readiness) `database`.
- Agrega el simulador cuando las simulaciones están activadas.
- Cierra el pool cuando el servicio se detiene.

Si la base de datos está caída al arrancar, el servicio arranca de todos modos. Registra una advertencia e informa que no está disponible hasta que la base de datos responde. La comprobación de disponibilidad hace ping a la base de datos con un timeout de dos segundos. Cuando el servidor cierra sus sesiones, por ejemplo durante un reinicio o un failover, la comprobación descarta las conexiones inactivas que quedaron obsoletas. No informa que la base de datos está caída por causa de ellas. `sqldovela.Open(ctx, src, settings, logger)` abre el pool de la misma forma sin un `Service`. Úsalo para herramientas y tests. Si necesitas `sqldovela.HealthCheck(db)`, `sqldovela.Simulator(db)` o `db.Close`, agrégalos tú mismo.

Cualquier otro driver funciona a través de un `Source`:

```go
import _ "modernc.org/sqlite"

src := sqldovela.Source{Driver: "sqlite", DSN: "file:app.db?_pragma=foreign_keys(1)"}
```

| Campo de `Source` | |
|---|---|
| `Driver`, `DSN` | El nombre con el que el driver se registró en `database/sql`, y su nombre de origen de datos. El DSN nunca se registra en los logs. |
| `Connector` | Un `driver.Connector`. Se usa en lugar de `Driver` y `DSN`. |
| `System` | El nombre de la base de datos en las trazas y las métricas (`postgres`, `mysql`, `sqlserver`, `sqlite`…). El valor por defecto es `Driver`. |
| `Unavailable` | Identifica los errores del servidor que indican que el servidor no está disponible por el momento. Las conexiones rechazadas, las conexiones rotas y los errores de red siempre se reconocen. |
| `Conflict` | Identifica los errores del servidor que indican que la transacción se abortó por un conflicto con otra transacción y se deshizo. Consulta [Conflictos](#conflictos). |
| `ErrorText` | Devuelve el texto de un error para los logs y las trazas. Está pensado para servidores cuyos mensajes repiten valores. Los dialectos de abajo quitan ese valor desde su comilla de apertura hasta el texto que lo sigue en el mensaje, o hasta el final del mensaje. Los servidores no escapan las comillas dentro de un valor, así que una comilla dentro del valor no puede terminar antes el recorte. |

`Open` y `Setup` fallan cuando un `Source` no indica ningún `Driver` ni tiene `Connector`, o cuando el driver rechaza su DSN.

### Adaptadores

Cada sentencia de un adaptador de salida empieza con `sqldovela.Conn(ctx, r.db)`. Esta función devuelve la transacción de la unidad de trabajo que hay en `ctx`. Cuando no hay ninguna transacción, devuelve el pool:

```go
type BookStore struct{ db *sql.DB }

func NewBookStore(db *sql.DB) *BookStore { return &BookStore{db: db} }

const selectBook = `SELECT id, title, stock FROM books WHERE id = $1`

func (s *BookStore) FindByID(ctx context.Context, id int64) (*domain.Book, error) {
	var b domain.Book
	err := sqldovela.Conn(ctx, s.db).QueryRowContext(ctx, selectBook, id).Scan(&b.ID, &b.Title, &b.Stock)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrBookNotFound
	}
	return &b, err
}
```

`Conn` devuelve un `sqldovela.Querier`. Tiene los métodos que comparten `*sql.DB` y `*sql.Tx`: `ExecContext`, `QueryContext`, `QueryRowContext` y `PrepareContext`. Son los métodos de la interfaz `DBTX` del código que genera [sqlc](https://sqlc.dev), así que las consultas de sqlc lo aceptan directamente:

```go
func (s *BookStore) FindByID(ctx context.Context, id int64) (*domain.Book, error) {
	row, err := queries.New(sqldovela.Conn(ctx, s.db)).GetBook(ctx, id)
	…
}
```

Mantén las consultas generadas en la capa de salida para que la documentación pueda mostrar sus tablas.

Las listas y las escrituras condicionales siguen las [Convenciones](CONVENTIONS.md). Para las listas, `page.EncodeCursor` y `page.DecodeCursor` ofrecen paginación por cursor en SQL plano. Consulta [Paginación](CONVENTIONS.md#paginación). Para las escrituras condicionales, `etag.Versions` devuelve las versiones a las que puede aplicarse una escritura. El adaptador las comprueba en su cláusula `WHERE version = …` y confirma el resultado con `RowsAffected`. Consulta [Solicitudes condicionales](CONVENTIONS.md#solicitudes-condicionales-etag).

Para probar el SQL que envía un adaptador, grábalo. Crea un grabador con `rec := trace.NewRecorder()`, llama al adaptador con `trace.WithRecorder(ctx, rec)` y luego revisa `rec.Queries()`. Cada consulta grabada incluye su texto, sus argumentos, sus tablas y sus filas. La grabación funciona con bases de datos abiertas por `sqldovela` o instrumentadas por `gormdovela.Instrument`. Con el `DryRun` de GORM activado, no hace falta una base de datos. Solo se graban las sentencias que se ejecutan, o las sentencias que construye tu dry run. Una subconsulta escrita dentro de otra sentencia aparece como parte de esa sentencia, no como una entrada separada. `db.ToSQL` no graba nada.

### Unidades de trabajo

Implementa el puerto de unidad de trabajo con `sqldovela.WithinTx` o con un `sqldovela.TxManager` (`sqldovela.NewTxManager(db)`). Los adaptadores pueden embeber el `TxManager`:

```go
func (u *UnitOfWork) WithinTx(ctx context.Context, fn func(context.Context) error) error {
	return sqldovela.WithinTx(ctx, u.db, fn)
}
```

`fn` se ejecuta dentro de una transacción. La transacción se confirma (commit) si `fn` devuelve nil y se deshace en caso contrario, también cuando `fn` hace panic. Un `WithinTx` anidado se une a la transacción externa, y la transacción externa decide el resultado. Cada transacción pertenece a su `*sql.DB`, así que las unidades de trabajo de dos bases de datos distintas nunca se mezclan. `sqldovela.InTx(ctx, db)` indica si `ctx` lleva una transacción. Durante una simulación, una llamada a `WithinTx` sobre una base de datos que no tiene simulador falla. No abre una transacción que se confirmaría.

### Qué comprueba el analizador

En los módulos que importan `sqldovela`, la regla DOV500 rechaza un adaptador de salida que haga alguna de estas cosas:

- Llama a un método de `*sql.DB` que ejecuta sentencias o abre su propia transacción o conexión. Estos métodos son `Exec`, `Query`, `QueryRow`, `Prepare` y sus formas `Context`, `Begin`, `BeginTx` y `Conn`.
- Entrega un `*sql.DB` como handle de consultas. Esto incluye un argumento, un campo, una variable o un resultado de un tipo interfaz con métodos de consulta, como en `queries.New(r.db)`.

`Ping`, `Stats` y otros métodos que no ejecutan sentencias están permitidos. Como con GORM, una función que no es un método puede recibir el `*sql.DB` como parámetro, como en `func Migrate(ctx context.Context, db *sql.DB) error`. Sus llamadores son responsables de ese uso, así que la regla informa un adaptador que le pasa `r.db`. Las funciones auxiliares que llaman los adaptadores deben aceptar un `sqldovela.Querier` y recibir `sqldovela.Conn(ctx, r.db)`.

El contexto que se pasa a `Conn` y a `WithinTx` debe ser el contexto de la solicitud o un contexto derivado de él. Con `context.Background()`, la sentencia se ejecutaría fuera de la transacción, y la regla lo informa.

Las simulaciones quedan desactivadas mientras algún adaptador incumpla la regla. La documentación lista los lugares que hay que corregir.

El mismo acceso en el código de otra capa, como un caso de uso o un handler, es una advertencia (DOV501). Una sentencia en un `*sqlx.DB`, un `*pgxpool.Pool` o un `*pgx.Conn` también es una advertencia (DOV502), en todas las capas, porque esos handles nunca se unen a la unidad de trabajo. Estas advertencias no desactivan las simulaciones. En su lugar, la consola de la documentación nombra los lugares, porque una simulación no deshace lo que escribe ese código. Consulta [RULES.md](RULES.md#datos).

Las tablas de cada endpoint se obtienen del texto SQL que se pasa a `ExecContext`, `QueryContext`, `QueryRowContext` o `PrepareContext`, o a sus formas cortas. Esto incluye las constantes de consulta de sqlc. La documentación lista las tablas de las sentencias `SELECT`, `INSERT`, `UPDATE`, `DELETE` y `MERGE`. Un nombre se muestra como está escrito, con su esquema, como en `dbo.Books`. Un alias no es una tabla, y tampoco lo es un nombre definido con `WITH`, así que la documentación no los lista.

Cada tabla tiene su propia operación. `INSERT INTO archive SELECT * FROM notes` muestra `INSERT` para `archive` y `SELECT` para `notes`. `UPDATE b SET … FROM books b JOIN authors a …` muestra `UPDATE` para `books` y `SELECT` para `authors`. Una tabla que una sentencia escribe muestra solo la escritura, también cuando la misma sentencia la lee. Cuando el analizador no puede saber qué tabla escribe una sentencia, como en `DELETE TOP (10) FROM notes`, las tablas de esa sentencia muestran su operación. Cuando una sentencia escribe a través del alias de una subconsulta o de un nombre definido con `WITH`, como en `DELETE x FROM (SELECT … FROM notes) x`, las tablas que están bajo ese nombre muestran la escritura. Un `UPDATE` con uniones antes de `SET`, como `UPDATE notes n JOIN tags t ON … SET …`, muestra `UPDATE` para cada tabla unida, porque la lista de `SET` no se lee. `DELETE FROM books, tags USING …` muestra `DELETE` para cada tabla de la lista. Un texto con varias sentencias separadas por `;` lista las tablas de cada una.

El texto SQL que se arma en tiempo de ejecución se lee en parte. El analizador lee las partes constantes que la función une, y lista una tabla solo cuando todo su nombre es constante. Sigue estas formas:

- Constantes unidas con `+`, y `fmt.Sprintf` con un formato constante. Para `%s`, `%v` y `%d` usa el valor de un argumento constante, o el texto de una variable de tipo string de la función.
- Una variable local, que se sigue en el orden en que se ejecuta la función. Después de un `if` o de un `switch`, la variable tiene un texto posible por cada rama. Con `q += "notes "` en una rama y `q += "tags "` en la otra, la documentación lista las dos tablas. Cuando un `if` o un `switch` posterior agrega texto a una variable que ya tiene varios textos posibles, el analizador toma una parte desconocida entre el texto anterior y lo agregado, porque las dos condiciones pueden excluirse. Con `q += "notes"` en un `if` y `q += "tags"` en el siguiente, la documentación no lista `notestags`.
- Un bucle. El texto que agrega un bucle puede estar cualquier número de veces, así que es una parte desconocida después del texto que la variable tenía antes del bucle. Una variable que un bucle asigna no se conoce después de él.
- Un `strings.Builder` o un `bytes.Buffer` local, con lo que `WriteString`, `WriteByte`, `WriteRune`, `Write` y las funciones `fmt.Fprint` escriben en él, y con `Reset`. Un builder que la función usa de cualquier otra manera no se conoce, por ejemplo cuando pasa un puntero a él, lo copia o llama a `Truncate`.
- Una llamada a una función de las capas que devuelve el texto, solo o como primer resultado. Los parámetros de esa función no se conocen, y tampoco una función que se llama a sí misma.
- Una variable de paquete que no está exportada, se declara con una constante y nunca cambia.

Todo lo demás no se conoce: un parámetro, un campo, un elemento de una lista o de un mapa, el resultado de una función de otro paquete, y una llamada a través de una interfaz o de un valor de función. Tampoco se conoce una variable que una función literal cambia o cuya dirección se toma, ni una constante cuyo tipo tiene un método `String`, `Error` o `Format` cuando un formato la imprime. Una función con `goto` o `fallthrough` no se sigue. Con `"SELECT * FROM notes WHERE " + filter`, la documentación lista `notes`. Con `"SELECT * FROM " + table` o `"SELECT * FROM notes_" + suffix`, no lista ninguna tabla, porque el nombre solo se conoce en tiempo de ejecución. Después de una parte desconocida, una coma no continúa una lista de tablas: con `"SELECT * FROM notes " + order + ", id"`, la documentación lista solo `notes`. Una sentencia cuya primera palabra no se conoce no lista ninguna tabla. El analizador no compara condiciones. Cuando dos variables distintas cambian bajo condiciones que se excluyen y la función las une, la documentación puede listar un nombre que ninguna solicitud usa. El analizador conserva como máximo 8 textos posibles para una sentencia. Cuando hay más, conserva el comienzo que comparten y toma el resto como desconocido. Lee como máximo 64 KiB para un texto y 4 funciones llamadas una dentro de otra, y limita el trabajo para una sentencia y para una función. Pasados estos límites, la sentencia no lista ninguna tabla. Una sentencia así se ejecuta igual, y las trazas y las simulaciones muestran las tablas que usa.

### Dialectos

Cada paquete de dialecto ofrece `Settings`, una función `Source(appName)` y los errores de su servidor. `dovela.Run` lee la configuración del entorno y la valida. `appName` identifica la conexión en el servidor, para que un DBA pueda reconocer el servicio. `DB_HOST`, `DB_NAME`, `DB_USER` y `DB_PASSWORD` son obligatorias. `DB_PORT` debe estar entre 1 y 65535. La contraseña puede venir de un archivo indicado por `DB_PASSWORD_FILE`, que tiene prioridad sobre `DB_PASSWORD`. Todos los valores se escapan, así que una contraseña puede contener cualquier carácter. Los mensajes de error nunca contienen la contraseña. Cada paquete también exporta las funciones `Unavailable`, `Conflict` y `ErrorText`, y su nombre `System`, para usarlos en un `Source` propio.

En producción (`APP_ENV=production`), todos los dialectos exigen un certificado de servidor validado. De lo contrario, el servicio no arranca y muestra un mensaje que indica la variable.

**PostgreSQL** (`sqldovela/postgres`, driver pgx). Las consultas usan `$1`, `$2`… `Settings.DSN(appName)` devuelve la URL de conexión, con `appName` como `application_name`.

| Variable | Valor por defecto | |
|---|---|---|
| `DB_HOST`, `DB_NAME`, `DB_USER`, `DB_PASSWORD` | obligatorias | |
| `DB_PORT` | `5432` | |
| `DB_SSLMODE` | `verify-full` | Uno de `disable`, `allow`, `prefer`, `require`, `verify-ca` o `verify-full`. Producción exige `verify-full` o `verify-ca`. |
| `DB_SSL_ROOT_CERT` | | Certificado de la CA que se usa para validar el servidor. Sin él, se usan las CA del sistema. Si no se puede leer el archivo, `Source` falla al arrancar. |
| `DB_CONNECT_TIMEOUT` | `10s` | Tiempo permitido para conectar e iniciar sesión. No limita las sentencias. El mínimo es `1s`, en segundos enteros. |

Errores que se tratan como caídas: SQLSTATE de clase `08`, `57P01`, `57P02`, `57P03`, `53300` y `58030`, y los fallos de conexión. Una contraseña incorrecta (`28P01`) o una base de datos inexistente no se trata como caída. En los errores de datos (clase `22`, como una sintaxis de entrada inválida), los logs omiten el valor que el servidor repite en el mensaje. Hacen lo mismo cuando pgx rechaza un argumento que no puede codificar (`failed to encode args[0]: (…)`). Los detalles de una clave duplicada nunca se registran.

**MySQL y MariaDB** (`sqldovela/mysql`, driver go-sql-driver/mysql). Las consultas usan `?`. Los tiempos se leen como `time.Time` en UTC. `RowsAffected` cuenta las filas que cumplieron la condición, no solo las filas cuyos valores cambiaron. Es el mismo comportamiento que en las otras bases de datos. Las versiones admitidas son MySQL 8.0 o posterior y MariaDB 10.5 o posterior. `appName` se envía como el atributo de conexión `program_name`. `Settings.Config(appName)` devuelve la configuración del driver. `mysql.NewConnector(cfg)` devuelve un conector en el que `DB_CONNECT_TIMEOUT` limita tanto la conexión como el inicio de sesión.

| Variable | Valor por defecto | |
|---|---|---|
| `DB_HOST`, `DB_NAME`, `DB_USER`, `DB_PASSWORD` | obligatorias | |
| `DB_PORT` | `3306` | |
| `DB_TLS` | `true` | `true` cifra la conexión y valida el certificado y el nombre del host, con TLS 1.2 o posterior. Los otros valores son `skip-verify`, `preferred` y `false`. Producción exige `true`. |
| `DB_CA_CERT_FILE` | | Certificado de la CA (PEM) que se usa para validar el servidor cuando `DB_TLS` es `true`. Sin él, se usan las CA del sistema. Si no se puede leer el archivo o no contiene ningún certificado, `Source` falla al arrancar. |
| `DB_CONNECT_TIMEOUT` | `10s` | Tiempo permitido para conectar e iniciar sesión. No limita las sentencias. El mínimo es `1s`. |

Errores que se tratan como caídas: errores 1040, 1053, 1077, 1079, 1152, 1927, 3032 y 4031, y las conexiones rotas. Las credenciales incorrectas no se tratan como caída. Los logs omiten los valores que MySQL repite en sus mensajes, como la clave en `Duplicate entry '…'`.

**SQL Server** (`sqldovela/sqlserver`, driver go-mssqldb). Las consultas usan `@p1`, `@p2`… o `sql.Named`. La configuración es la misma que la de `gormdovela/sqlserver`, así que un mismo entorno sirve para ambos. Las variables son `DB_PORT` (por defecto `1433`), `DB_ENCRYPT`, `DB_TRUST_SERVER_CERTIFICATE`, `DB_CA_CERT_FILE` y `DB_HOSTNAME_IN_CERTIFICATE`, que se listan en [Configuración](CONFIGURATION.md#sql-server-gormdovelasqlserver), y `DB_CONNECT_TIMEOUT`, que limita todo el inicio de sesión de cada conexión. Producción exige `DB_ENCRYPT` con el valor `true` o `strict` y `DB_TRUST_SERVER_CERTIFICATE` con el valor false. En todos los entornos, el servicio no arranca si `DB_CA_CERT_FILE` no termina en `.pem` o `.der`. `Settings.DSN(appName)` devuelve la cadena de conexión, con `appName` como nombre de aplicación de la sesión.

Errores que se tratan como caídas: errores 233, 942, 952, 4060, 4063, 10053, 10054, 10060, 40197, 40501 y 40613, un inicio de sesión rechazado mientras la base de datos cambia de estado (se describe más abajo) y las conexiones rotas. Los logs omiten los valores que SQL Server repite en sus mensajes. Son la clave duplicada, el valor truncado y el valor de una conversión fallida (`the varchar value (…) to data type int`). El valor de una conversión fallida puede venir de otra fila. Las tablas del outbox, del inbox, de la [cola](JOBS.md) y de las [tareas programadas](SCHEDULING.md) usan `NVARCHAR`, así que pueden guardar cualquier carácter.

SQL Server rechaza los inicios de sesión nuevos durante unos segundos mientras una base de datos cambia de estado. Esto ocurre con `ALTER DATABASE … SET READ_COMMITTED_SNAPSHOT … WITH ROLLBACK IMMEDIATE`, durante un failover y durante una restauración. El servidor responde con el error 18456, que es el mismo error que devuelve para una contraseña incorrecta. `Source` y el `Dialector` de `gormdovela/sqlserver` se conectan a través de `sqlserver.NewConnector`. Este conector reintenta ese inicio de sesión cuando un inicio de sesión anterior del mismo conector tuvo éxito, porque ese éxito demuestra que las credenciales son correctas. También reintenta los errores de caída listados arriba. Espera 50 ms antes del primer reintento y duplica la espera cada vez, hasta 500 ms. Reintenta durante 5 segundos como máximo y nunca más allá del contexto de la solicitud. Si el inicio de sesión sigue rechazado después de eso, el servicio responde `503 database_unavailable` con `Retry-After` en lugar de `500`. Por eso, si rotas la contraseña sin reiniciar el servicio, las solicitudes reciben un 503 hasta que el servicio obtiene la contraseña nueva.

Este comportamiento se midió en una prueba. Ocho workers abrieron conexiones nuevas de forma continua mientras `READ_COMMITTED_SNAPSHOT` se activaba y desactivaba (unos 3 segundos cada vez). Sin el reintento, fallaron 2902 inicios de sesión. Con el reintento no falló ninguno, y la solicitud más lenta esperó 3,4 segundos. El cambio de estado sigue cortando las sesiones que estaban dentro de una transacción (13 en esa prueba). Esas solicitudes responden `503 database_unavailable`, o conservan su error cuando son [escrituras en duda](#escrituras-en-duda). Usa `NewConnector` para un `Source` propio.

**SQLite** no tiene paquete de dialecto. Usa un `Source` con el driver que prefieras, como se muestra arriba (`modernc.org/sqlite` registra `sqlite`), o un dialector de GORM como `github.com/glebarez/sqlite`. SQLite admite un solo escritor a la vez. Define `_pragma=busy_timeout(…)` en el DSN para que los escritores se esperen entre sí en lugar de fallar de inmediato.

### Funciones del driver

El driver instrumentado conserva todas las interfaces opcionales del driver original. Entre ellas están las sentencias con contexto, los parámetros con nombre y los verificadores de argumentos, el reinicio de sesión, la validación de conexiones, los tipos de columna, los múltiples conjuntos de resultados y el escaneo directo de columnas de Go 1.27. Dentro de `sql.Conn.Raw`, `sqldovela.DriverConn` devuelve la conexión propia del driver. Úsala para funciones específicas del driver, como `CopyFrom` de pgx. Las sentencias que se ejecutan de esta forma no se trazan.

## GORM: gormdovela

`gormdovela` ofrece las mismas funciones para GORM. Consulta [Configuración](CONFIGURATION.md#bases-de-datos-gormdovela) y [Convenciones](CONVENTIONS.md). Sus paquetes de dialecto usan la misma configuración que los paquetes de dialecto de `sqldovela`:

```go
import (
	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/postgres"
)

type Config struct {
	dovela.Settings
	DB   postgres.Settings   // las variables de sqldovela/postgres
	Pool gormdovela.Settings // las variables del pool, como arriba
}

db, err := gormdovela.Setup(svc, cfg.DB.Dialector(cfg.Name), cfg.Pool)
```

| Paquete | Dialector | |
|---|---|---|
| `gormdovela/sqlserver` | `Dialector(appName)` | Sus `Settings` tienen los mismos campos que los de `sqldovela/sqlserver`. Se conecta a través de `sqlserver.NewConnector`. |
| `gormdovela/postgres` | `Dialector(appName)` | |
| `gormdovela/mysql` | `Dialector(appName) (gorm.Dialector, error)` | Falla cuando no se puede leer el archivo de la CA. No le pide su versión al servidor al arrancar, así que una base de datos caída no detiene el servicio. |

Importar un paquete de dialecto también registra en `gormdovela` los errores de caída y de conflicto de su servidor, y los valores que repiten sus mensajes. Cualquier otro dialector de GORM funciona con `Setup` y `Open`. En ese caso, solo se reconocen los errores de caída comunes a todos los drivers.

`gormdovela.Setup` hace lo mismo que `sqldovela.Setup`. `gormdovela.Open(ctx, dialector, settings, logger)` abre la base de datos sin un `Service`. Parte de `gormdovela.DefaultSettings()` para su configuración. `Open` también configura GORM de la siguiente forma:

- No abre una transacción implícita alrededor de las escrituras individuales (`SkipDefaultTransaction`). Las unidades de trabajo son explícitas.
- Traduce los errores del driver. Por ejemplo, una clave duplicada se convierte en `gorm.ErrDuplicatedKey`.
- Usa UTC para los tiempos.

`gormdovela.HealthCheck(db)`, `gormdovela.Simulator(db)` y `gormdovela.Close(db)` son las piezas que agrega `Setup`. Para un `*gorm.DB` abierto de otra forma, `gormdovela.Instrument(db)` agrega las trazas y la protección de las simulaciones. No agrega los errores de caída y de conflicto, que requieren `Open` o `Setup`.

La unidad de trabajo es `gormdovela.WithinTx(ctx, db, fn)`, o un `gormdovela.TxManager` (`gormdovela.NewTxManager(db)`) embebido en el adaptador. Se aplican las mismas reglas que en `sqldovela`. Cada consulta empieza con `gormdovela.Conn(ctx, r.db)`. Una consulta sobre el handle directo en un adaptador es un error (DOV500), y en otra capa, como un caso de uso, es una advertencia (DOV501). Consulta [Unidad de trabajo](CONVENTIONS.md#unidad-de-trabajo). `gormdovela.Get` y `gormdovela.Applied` convierten los errores "ninguna fila" y "clave duplicada" en errores de dominio. Consulta [Helpers de repositorio](CONVENTIONS.md#funciones-auxiliares-de-repositorio).

Para las listas, `gormdovela` ofrece estas funciones:

- `gormdovela.FindPage` carga una página numerada y cuenta las filas que coinciden.
- `gormdovela.FindAfter` carga la página que sigue a un cursor. Su costo es el mismo sin importar qué tan profunda sea la página.
- `gormdovela.CursorAfter` devuelve el cursor que sigue a una fila de una página numerada.
- `gormdovela.FindPageByKeys` carga una página numerada ordenada por claves. Para las filas que salta, lee solo las columnas de las claves. Un índice sobre las claves puede entregarlas sin leer la tabla. Esto ayuda sobre todo en las bases de datos donde `OFFSET` lee completas las filas que salta, como MySQL.

Consulta [Paginación](CONVENTIONS.md#paginación). Para la concurrencia optimista con `If-Match`, consulta [Solicitudes condicionales](CONVENTIONS.md#solicitudes-condicionales-etag).

La documentación obtiene las tablas de un adaptador de los modelos que usa y del texto SQL que se pasa a `Raw` y `Exec`. Este texto se lee como se describe en [Qué comprueba el analizador](#qué-comprueba-el-analizador): los nombres se muestran con su esquema, cada tabla tiene su propia operación, y el texto que se arma en tiempo de ejecución lista las tablas cuyo nombre es constante por completo. Para GORM, la documentación lista las tablas de todas las sentencias, sea cual sea su primera palabra.

El modelo de datos se obtiene de los modelos de GORM de la capa de salida. El analizador lee lo siguiente:

- El nombre que devuelve `TableName`, cuando es una constante, una variable local que contiene una sola constante, o una variable de paquete que no está exportada, se declara con una constante y nunca cambia. En cualquier otro caso, la tabla tiene el nombre por defecto: el nombre del tipo en snake case y en plural.
- Las columnas, a partir de los campos y de sus etiquetas `gorm`. Los campos de un struct incrustado son columnas de la misma tabla.
- La clave primaria, a partir de la etiqueta `primaryKey`, o de `primary_key`, como la escribían las versiones anteriores de GORM.
- Las relaciones entre modelos. Un campo con la etiqueta `many2many` agrega su tabla de unión, con una columna de clave para cada lado. La tabla y sus columnas tienen los nombres que GORM les da con su nomenclatura por defecto, o los nombres indicados con `joinForeignKey` y `joinReferences`. Por ejemplo, `many2many:AccountRoles` da a la tabla el nombre `account_roles`, y un campo `Children` de un modelo que apunta a sí mismo recibe la columna `child_id`. Cuando un modelo ya declara la tabla, la documentación no la agrega de nuevo y enlaza ese modelo con los dos lados. Un campo `many2many` de un struct incrustado es una relación del modelo que lo incrusta.

El modelo de datos tiene estos límites. No se lee una `NamingStrategy`, así que los nombres de tablas y columnas son los nombres por defecto. El analizador agrega una tabla de unión solo cuando está seguro de su nombre y de sus columnas. No agrega ninguna cuando la aplicación configura una `NamingStrategy` o cambia las reglas de plural de `github.com/jinzhu/inflection`, cuando un nombre que GORM convierte en el nombre de la tabla o de una columna tiene caracteres que no son letras ASCII, dígitos o `_`, o cuando una clave de la relación no es una columna de su modelo. La documentación enlaza entonces los dos modelos directamente, como en las versiones anteriores. El plural del nombre de la tabla de un modelo sigue reglas simples del inglés, así que debes indicar un plural irregular como `people` con `TableName`. Un struct es un modelo solo cuando tiene un método `TableName`, una etiqueta `gorm` en uno de sus propios campos, o un `gorm.Model` incrustado.

## Simulaciones

Una simulación ejecuta un endpoint desde la interfaz de documentación (`/_dovela`). Se ejecuta dentro de una transacción en cada base de datos que tiene un simulador. Cuando la simulación termina, todas esas transacciones se deshacen, sea cual sea la respuesta del endpoint. Cerrar la página también las deshace. `Setup` agrega el simulador cuando las simulaciones están activadas. La traza de una simulación muestra las sentencias con sus argumentos y una muestra de las filas que devolvió cada sentencia. Los límites son 500 filas y 40 columnas por sentencia, y 50.000 celdas y 4 MiB de texto por simulación. Los valores de las columnas cuyos nombres parecen credenciales (`password`, `secret`, `token`, `api_key`, `salt`, `cookie`, `session`…) se muestran como `••••••`. Los exportadores como `contrib/oteldovela` nunca reciben argumentos ni filas.

Los handlers pueden llamar a `dovela.Simulating(ctx)` para desactivar otros efectos secundarios, como correos o pagos. Los trabajos publicados en la [cola](JOBS.md) y los mensajes guardados en el outbox se deshacen junto con todo lo demás.

Una simulación solo deshace lo que se ejecuta en la unidad de trabajo. El analizador puede encontrar accesos a la base de datos que la unidad de trabajo no cubre: una consulta fuera de la capa de salida (regla DOV501) o una sentencia en un handle de sqlx o de pgx (regla DOV502). En ese caso, la página de inicio de la documentación lista esos lugares. La página de cada endpoint que llega a uno de ellos muestra un aviso con los lugares, y el resultado de su simulación lleva una advertencia cuando la solicitud llegó al handler. Para quitar el aviso, mueve el acceso a un adaptador de salida e inícialo con `Conn(ctx, db)`. Para que el endpoint no se pueda simular, marca su handler con `//dovela:nosimulate`.

## Varias bases de datos

Una aplicación puede usar varias bases de datos, con cualquiera de las dos integraciones o con ambas. Las transacciones se registran por base de datos. `Conn(ctx, db)` devuelve la transacción de esa base de datos, e `InTx(ctx, db)` indica si hay una. Un `WithinTx` sobre una base de datos nunca se une a una transacción de otra base de datos.

Cada base de datos necesita su propio simulador. `Setup` lo agrega. Con `Open`, pasa `dovela.WithSimulator(gormdovela.Simulator(db))` o `dovela.WithSimulator(sqldovela.Simulator(db))` una vez por cada base de datos. Una simulación inicia una transacción en cada base de datos y las deshace todas.

Durante una simulación, una base de datos abierta con `Setup` u `Open` rechaza cualquier sentencia fuera de la transacción de la simulación. Esto también se aplica a una base de datos de GORM instrumentada con `Instrument`. El error indica la llamada que falta. Una base de datos sin simulador rechaza todas las sentencias, así que un simulador faltante hace fallar la simulación en lugar de escribir datos reales. La protección identifica una sentencia por su contexto. Algunas sentencias se ejecutan sin ese contexto, por ejemplo `db.Exec(…)` en lugar de `ExecContext`, GORM sin `WithContext` o una goroutine con su propio contexto. Estas sentencias no se rechazan, porque otras solicitudes y el trabajo en segundo plano pueden usar la base de datos al mismo tiempo. Se confirman. Mientras hay una simulación en curso, la base de datos registra una advertencia sobre estas sentencias, como máximo una vez por minuto. Un pool de pgx no está instrumentado, así que la protección no ve sus sentencias en absoluto. La regla DOV502 las informa cuando se analiza el código.

## Logs

Ambas integraciones escriben en el logger del servicio. Registran los marcadores de posición de la sentencia y nunca los valores de sus argumentos, porque esos valores pueden contener datos personales:

| Mensaje | Nivel | Cuándo |
|---|---|---|
| `sqldovela: SQL statement failed`, `gormdovela: SQL statement failed` | error | La sentencia falló. Las sentencias canceladas y el "record not found" de GORM no se registran como fallos. |
| `sqldovela: slow SQL statement`, `gormdovela: slow SQL statement` | warning | La sentencia tardó más que `DB_SLOW_QUERY_THRESHOLD`. El valor por defecto es `500ms`, y `0` desactiva este mensaje. |
| `sqldovela: SQL statement`, `gormdovela: SQL statement` | debug | Cualquier otra sentencia, cuando el logger tiene activado el nivel debug. |

Cada registro contiene `sql`, `rows`, `duration_ms` y `request_id`. El registro de una sentencia fallida también contiene `error`, y el registro de una sentencia lenta contiene `threshold_ms`. El campo `error` omite los valores que repite el servidor (consulta [Dialectos](#dialectos)).

## Escrituras en duda

La conexión puede romperse mientras se ejecuta un `COMMIT`, o mientras se ejecuta una escritura fuera de una transacción (autocommit). En ese caso, el servidor puede haber aplicado la escritura o no. Una respuesta `503` con `Retry-After` invitaría al cliente a enviar la solicitud de nuevo, y la escritura podría aplicarse dos veces. Por eso, ambas integraciones aplican la siguiente regla:

| Fallo | Respuesta |
|---|---|
| No se puede abrir la conexión, falla `BEGIN` o falla una lectura | `503 database_unavailable` con `Retry-After` |
| Una sentencia dentro de una transacción falla porque se rompió la conexión. El servidor deshace la transacción. | `503 database_unavailable` con `Retry-After` |
| `COMMIT`, o una escritura fuera de una transacción, que con seguridad nunca llegó al servidor. Es el caso cuando no se pudo abrir la conexión o el driver informó `driver.ErrBadConn`. | `503 database_unavailable` con `Retry-After` |
| `COMMIT`, o una escritura fuera de una transacción, que falló después de enviarse, por ejemplo porque la conexión se reinició o el servidor se apagó durante la sentencia | El error original, respondido con `500` |

Una escritura fuera de una transacción es cualquier llamada a `Exec` y cualquier consulta que no sea un `SELECT`, como `INSERT … RETURNING`. Una consulta que empieza como lectura y puede escribir también es una escritura: un `WITH` que contiene un `INSERT`, `UPDATE`, `DELETE` o `MERGE`, un `SELECT … INTO` y un texto con una segunda sentencia que no es una lectura. También lo es un lote que ejecuta otra sentencia después de un `SELECT` sin `;`, como permite SQL Server, con `TRUNCATE`, `DROP`, `ALTER`, `CREATE`, `EXEC` o una palabra similar. Un texto sin ninguna de esas palabras y sin una segunda sentencia es una lectura. Un texto que tiene una es una lectura solo cuando la palabra está dentro de una cadena, de un nombre entre comillas o de un comentario para todas las bases de datos. El texto que las bases de datos leen de formas distintas cuenta como escritura: una barra invertida antes de la comilla de cierre, `--` sin un espacio después, `#`, o un nombre entre corchetes que contiene una comilla. La comprobación no ve una función que escribe cuando un `SELECT` la llama. Con GORM, esto incluye `Create`, `Update`, `Delete` y `Exec`. Si un cliente debe poder reintentar una solicitud así sin riesgo, haz que la operación sea idempotente, por ejemplo con una clave de idempotencia.

El error es `sqldovela.ErrUnavailable` o `gormdovela.ErrUnavailable`. Ambos comparten el código `database_unavailable`, así que `errors.Is` reconoce cada uno como equivalente al otro. El error original queda en el log. Una solicitud que se canceló o se quedó sin tiempo conserva su propia respuesta.

## Conflictos

Cuando dos transacciones bloquean las mismas filas en orden opuesto, el servidor aborta una de ellas y la deshace. Esa transacción se llama víctima del deadlock. Con aislamiento serializable o snapshot, el servidor hace lo mismo con una transacción que no se puede serializar. No se aplicó ninguna parte de la transacción abortada. Por eso, a diferencia de una [escritura en duda](#escrituras-en-duda), es seguro ejecutarla de nuevo. Ambas integraciones convierten estos errores en `ErrTransactionConflict`, que responde `503 transaction_conflict` con `Retry-After: 1`. El error original queda en el log.

| Servidor | Errores |
|---|---|
| SQL Server | 1205 (víctima de deadlock), 3960 (conflicto de actualización con aislamiento snapshot) |
| PostgreSQL | `40001` (fallo de serialización), `40P01` (deadlock) |
| MySQL | 1213 (deadlock). Un timeout de espera de bloqueo (1205) no es un conflicto, porque InnoDB deshace solo la sentencia. |

Los paquetes de dialecto reconocen estos errores. Su `Source` define `sqldovela.Source.Conflict`. Importar `gormdovela/sqlserver`, `gormdovela/postgres` o `gormdovela/mysql` hace lo mismo para GORM. Un `Source` propio no informa conflictos salvo que defina `Conflict`. Los circuit breakers no cuentan un conflicto como fallo, porque la base de datos sí respondió.

Los conflictos frecuentes indican un problema en la aplicación, como transacciones que tocan las mismas filas en órdenes distintos o transacciones que duran mucho tiempo. En SQL Server, `READ_COMMITTED_SNAPSHOT` evita que los lectores bloqueen a los escritores y elimina los deadlocks entre ellos.

## Caídas en la documentación

Define `"database": {"outages": true}` en `dovela.json` para documentar `503 database_unavailable` en cada endpoint que usa la base de datos. Define `"conflicts": true` en el mismo objeto para documentar `503 transaction_conflict`. Ambos ajustes funcionan con cualquiera de las dos integraciones.

Un endpoint usa la base de datos cuando su flujo toca una tabla o abre una unidad de trabajo. También la usa cuando algo que alcanza ejecuta sentencias con `database/sql`, GORM, `sqldovela` o `gormdovela`, aunque el analizador no pueda saber las tablas, como con un nombre de tabla que se arma en tiempo de ejecución.

## Ejemplos

- [`examples/bookstore`](../../examples/bookstore): GORM con SQLite.
- [`examples/bookstore-sql`](../../examples/bookstore-sql): la misma aplicación sobre `database/sql` con SQL escrito a mano.
