# Databases

**English** · [Español](es/DATABASES.md)

Dovela works with any database through its ports. An outbound adapter is ordinary Go code. The database integrations add features that the framework can provide only when it has access to the database:

- **Units of work**: one transaction per use case. Every repository joins that transaction.
- **Simulations**: the docs UI (`/_dovela`) runs an endpoint against the real database and always rolls the transaction back. Simulations are offered only when the analyzer finds no statement outside the request's transaction in an outbound adapter (rule DOV500). When it finds one in another layer (DOV501) or on a sqlx or pgx handle (DOV502), simulations stay available, and the docs console names the places that a simulation does not roll back. During a simulation, the instrumented database also refuses any statement that carries the request's context but would run outside its transaction. Work started without that context is not covered, for example a goroutine or a GORM call without `WithContext`. See [Several databases](#several-databases) below.
- **Traces**: every SQL statement appears in the request's trace with its operation, tables, rows and duration. In simulations, the trace also shows a sample of the rows returned.
- **Logs**: failed and slow statements are logged with their placeholders. Argument values are never logged. See [Logs](#logs).
- **Outages**: when the database cannot be reached, the service answers `503 database_unavailable` with `Retry-After: 5` instead of `500`. The exception is a write whose outcome is unknown. See [Writes in doubt](#writes-in-doubt).
- **Conflicts**: the server may abort a transaction because of a conflict with another transaction, such as a deadlock or a serialization failure. In that case the service answers `503 transaction_conflict` with `Retry-After: 1`. The server has already rolled the transaction back, so the client can send the request again. See [Conflicts](#conflicts).
- **Tables per endpoint**: the docs show which tables each endpoint reads and writes.

Two integrations provide all of these features. Choose the one that matches how your application accesses the database:

| | `contrib/gormdovela` | `contrib/sqldovela` |
|---|---|---|
| For | GORM | `database/sql`: hand-written SQL, sqlc, sqlx, squirrel or any driver |
| Handle in adapters | `gormdovela.Conn(ctx, r.db)` | `sqldovela.Conn(ctx, r.db)` |
| Unit of work | `gormdovela.WithinTx`, `TxManager` | `sqldovela.WithinTx`, `TxManager` |
| Tables in the docs | Taken from the models and from raw SQL | Taken from the SQL constants of each call |
| Rows in simulations | Taken from the destination of `Find`, `First`… | Taken from the rows read |
| Dialects | `gormdovela/sqlserver`, `gormdovela/postgres`, `gormdovela/mysql`, or any GORM dialector | `sqldovela/sqlserver`, `sqldovela/postgres`, `sqldovela/mysql`, or any `database/sql` driver |

Both integrations are separate modules, so applications that do not use them download nothing. Both are also optional. The unit-of-work rule (DOV500) and the table lists cover `database/sql` code only in modules that import `sqldovela`. Rule DOV701 (SQL built from text) checks every module.

## database/sql: sqldovela

```sh
go get github.com/LautaroTiamat/dovela/contrib/sqldovela
```

### Opening the database

With `dovela.Run`, the configuration struct reads the connection and pool settings from the environment:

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
		db, err := sqldovela.Setup(svc, src, cfg.Pool) // pool, readiness, simulator, close
		if err != nil {
			return nil, err
		}
		return dovelagen.New(dovelagen.Deps{DB: db}, svc.Options()...)
	})
}
```

`sqldovela.Settings` reads the pool variables `DB_MAX_OPEN_CONNS`, `DB_MAX_IDLE_CONNS`, `DB_CONN_MAX_LIFETIME`, `DB_CONN_MAX_IDLE_TIME`, `DB_CONNECT_TIMEOUT` and `DB_SLOW_QUERY_THRESHOLD`. These are the same variables that `gormdovela` uses. [Configuration](CONFIGURATION.md#databases-gormdovela) lists their defaults. If you build the settings in code, start from `sqldovela.DefaultSettings()`. In a `sqldovela.Settings{}` literal, the zero values keep no idle connections, never recycle connections and log no slow statements.

`sqldovela.Setup` performs the following steps:
- It opens the pool through an instrumented driver and sets the pool size.
- It adds the readiness check `database`.
- It adds the simulator when simulations are enabled.
- It closes the pool when the service stops.

If the database is down at startup, the service still starts. It logs a warning and reports that it is not ready until the database answers. The readiness check pings the database with a timeout of two seconds. When the server closes its sessions, for example during a restart or a failover, the check skips the idle connections that became stale. It does not report the database as down because of them. `sqldovela.Open(ctx, src, settings, logger)` opens the pool in the same way without a `Service`. Use it for tools and tests. If you need `sqldovela.HealthCheck(db)`, `sqldovela.Simulator(db)` or `db.Close`, add them yourself.

Any other driver works through a `Source`:

```go
import _ "modernc.org/sqlite"

src := sqldovela.Source{Driver: "sqlite", DSN: "file:app.db?_pragma=foreign_keys(1)"}
```

| `Source` field | |
|---|---|
| `Driver`, `DSN` | The name under which the driver registered with `database/sql`, and its data source name. The DSN is never logged. |
| `Connector` | A `driver.Connector`. It is used instead of `Driver` and `DSN`. |
| `System` | The name of the database in traces and metrics (`postgres`, `mysql`, `sqlserver`, `sqlite`…). The default is `Driver`. |
| `Unavailable` | Identifies the server errors that mean the server is temporarily unavailable. Refused connections, broken connections and network errors are always recognized. |
| `Conflict` | Identifies the server errors that mean the transaction was aborted because of a conflict with another transaction and was rolled back. See [Conflicts](#conflicts). |
| `ErrorText` | Returns the text of an error for logs and traces. It is meant for servers whose messages repeat values. The dialects below remove such a value from its opening quote up to the text that follows it in the message, or up to the end of the message. Servers do not escape quotes inside a value, so a quote within the value cannot end the removal early. |

`Open` and `Setup` fail when a `Source` names no `Driver` and has no `Connector`, or when the driver refuses its DSN.

### Adapters

Every statement in an outbound adapter starts with `sqldovela.Conn(ctx, r.db)`. This function returns the transaction of the unit of work in `ctx`. When there is no transaction, it returns the pool:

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

`Conn` returns a `sqldovela.Querier`. It has the methods that `*sql.DB` and `*sql.Tx` share: `ExecContext`, `QueryContext`, `QueryRowContext` and `PrepareContext`. These are the methods of the `DBTX` interface in code generated by [sqlc](https://sqlc.dev), so sqlc queries accept it directly:

```go
func (s *BookStore) FindByID(ctx context.Context, id int64) (*domain.Book, error) {
	row, err := queries.New(sqldovela.Conn(ctx, s.db)).GetBook(ctx, id)
	…
}
```

Keep the generated queries in the outbound layer so that the docs can show their tables.

Lists and conditional writes follow the [Conventions](CONVENTIONS.md). For lists, `page.EncodeCursor` and `page.DecodeCursor` provide cursor pagination in plain SQL. See [Pagination](CONVENTIONS.md#pagination). For conditional writes, `etag.Versions` returns the versions that a write may apply to. The adapter checks them in its `WHERE version = …` clause and confirms the result with `RowsAffected`. See [Conditional requests](CONVENTIONS.md#conditional-requests-etag).

To test the SQL that an adapter sends, record it. Create a recorder with `rec := trace.NewRecorder()`, call the adapter with `trace.WithRecorder(ctx, rec)`, and then check `rec.Queries()`. Each recorded query includes its text, arguments, tables and rows. Recording works with databases opened by `sqldovela` or instrumented by `gormdovela.Instrument`. With GORM's `DryRun` enabled, no database is needed. Only the statements that run are recorded, or the statements that your dry run builds. A subquery written inside another statement appears as part of that statement, not as a separate entry. `db.ToSQL` records nothing.

### Units of work

Implement the unit-of-work port with `sqldovela.WithinTx` or with a `sqldovela.TxManager` (`sqldovela.NewTxManager(db)`). Adapters can embed the `TxManager`:

```go
func (u *UnitOfWork) WithinTx(ctx context.Context, fn func(context.Context) error) error {
	return sqldovela.WithinTx(ctx, u.db, fn)
}
```

`fn` runs inside a transaction. The transaction is committed if `fn` returns nil and rolled back otherwise, including when `fn` panics. A nested `WithinTx` joins the outer transaction, and the outer transaction decides the outcome. Each transaction belongs to its `*sql.DB`, so units of work on two different databases never mix. `sqldovela.InTx(ctx, db)` reports whether `ctx` carries a transaction. During a simulation, a `WithinTx` call on a database that has no simulator fails. It does not open a transaction that would be committed.

### What the analyzer checks

In modules that import `sqldovela`, rule DOV500 rejects an outbound adapter that does either of the following:

- It calls a method of `*sql.DB` that runs statements or opens its own transaction or connection. These methods are `Exec`, `Query`, `QueryRow`, `Prepare` and their `Context` forms, `Begin`, `BeginTx` and `Conn`.
- It passes a `*sql.DB` as a query handle. This includes an argument, field, variable or result of an interface type with query methods, as in `queries.New(r.db)`.

`Ping`, `Stats` and other methods that run no statements are allowed. As with GORM, a function that is not a method may take the `*sql.DB` as a parameter, as in `func Migrate(ctx context.Context, db *sql.DB) error`. Its callers are responsible for that use, so the rule reports an adapter that passes `r.db` to it. Helper functions called by adapters should take a `sqldovela.Querier` and receive `sqldovela.Conn(ctx, r.db)`.

The context passed to `Conn` and `WithinTx` must be the request's context or a context derived from it. With `context.Background()`, the statement would run outside the transaction, and the rule reports it.

Simulations stay disabled while any adapter breaks the rule. The docs list the places to fix.

The same access in code of another layer, such as a use case or a handler, is a warning (DOV501). A statement on a `*sqlx.DB`, a `*pgxpool.Pool` or a `*pgx.Conn` is also a warning (DOV502), in every layer, because those handles never join the unit of work. These warnings do not disable simulations. The docs console names the places instead, because a simulation does not roll back what that code writes. See [RULES.md](RULES.md#data).

The tables of each endpoint come from the SQL text passed to `ExecContext`, `QueryContext`, `QueryRowContext` or `PrepareContext`, or to their short forms. This includes sqlc's query constants. The docs list the tables of `SELECT`, `INSERT`, `UPDATE`, `DELETE` and `MERGE` statements. A name is shown as it is written, with its schema, as in `dbo.Books`. An alias is not a table, and neither is a name defined by `WITH`, so the docs do not list them.

Each table has its own operation. `INSERT INTO archive SELECT * FROM notes` shows `INSERT` for `archive` and `SELECT` for `notes`. `UPDATE b SET … FROM books b JOIN authors a …` shows `UPDATE` for `books` and `SELECT` for `authors`. A table that a statement writes shows only the write, also when the same statement reads it. When the analyzer cannot tell which table a statement writes, as in `DELETE TOP (10) FROM notes`, the tables of that statement show its operation. When a statement writes through the alias of a subquery or through a name defined by `WITH`, as in `DELETE x FROM (SELECT … FROM notes) x`, the tables under that name show the write. An `UPDATE` with joins before `SET`, as in `UPDATE notes n JOIN tags t ON … SET …`, shows `UPDATE` for every joined table, because the `SET` list is not read. `DELETE FROM books, tags USING …` shows `DELETE` for each table of the list. A text with several statements separated by `;` lists the tables of each one.

SQL text built at run time is read in part. The analyzer reads the constant parts that the function puts together, and it lists a table only when the whole name is constant. It follows these forms:

- Constants joined with `+`, and `fmt.Sprintf` with a constant format. For `%s`, `%v` and `%d`, it uses the value of a constant argument, or the text of a string variable of the function.
- A local variable, followed in the order in which the function runs. After an `if` or a `switch`, the variable has one possible text for each branch. With `q += "notes "` in one branch and `q += "tags "` in the other, the docs list both tables. When a later `if` or `switch` adds to a variable that already has several possible texts, the analyzer takes an unknown part between the earlier text and the addition, because the two conditions may exclude each other. With `q += "notes"` in one `if` and `q += "tags"` in the next one, the docs do not list `notestags`.
- A loop. Text that a loop adds can be there any number of times, so it is an unknown part after the text that the variable had before the loop. A variable that a loop assigns is unknown after it.
- A local `strings.Builder` or `bytes.Buffer`, with what `WriteString`, `WriteByte`, `WriteRune`, `Write` and the `fmt.Fprint` functions write into it, and with `Reset`. A builder that the function uses in any other way is unknown, for example when it passes a pointer to it, copies it or calls `Truncate`.
- A call of a function of the layers that returns the text, alone or as its first result. The parameters of that function are unknown, and so is a function that calls itself.
- A package-level variable that is not exported, is declared with a constant and is never changed.

Everything else is unknown: a parameter, a field, an element of a list or a map, the result of a function of another package, and a call through an interface or a function value. A variable that a function literal changes, or whose address is taken, is unknown too, and so is a constant whose type has a `String`, `Error` or `Format` method when a format prints it. A function with `goto` or `fallthrough` is not followed. With `"SELECT * FROM notes WHERE " + filter`, the docs list `notes`. With `"SELECT * FROM " + table` or `"SELECT * FROM notes_" + suffix`, they list no table, because the name is known only at run time. After an unknown part, a comma does not continue a list of tables: with `"SELECT * FROM notes " + order + ", id"`, the docs list only `notes`. A statement whose first word is unknown lists no table. The analyzer does not compare conditions. When two different variables change under conditions that exclude each other and the function joins them, the docs can list a name that no request uses. The analyzer keeps at most 8 possible texts for one statement. When there are more, it keeps the start that they share and takes the rest as unknown. It reads at most 64 KiB for one text and 4 functions called one inside another, and it bounds the work for one statement and for one function. Past these limits, the statement lists no table. Such a statement still runs, and traces and simulations show the tables that it uses.

### Dialects

Each dialect package provides `Settings`, a `Source(appName)` function and the errors of its server. `dovela.Run` reads the settings from the environment and validates them. `appName` names the connection on the server, so that a DBA can identify the service. `DB_HOST`, `DB_NAME`, `DB_USER` and `DB_PASSWORD` are required. `DB_PORT` must be between 1 and 65535. The password can come from a file named by `DB_PASSWORD_FILE`, which takes precedence over `DB_PASSWORD`. Every value is escaped, so a password can contain any character. Error messages never contain the password. Each package also exports the functions `Unavailable`, `Conflict` and `ErrorText`, and its `System` name, for use in a `Source` of your own.

In production (`APP_ENV=production`), every dialect requires a validated server certificate. Otherwise the service refuses to start and shows a message that names the variable.

**PostgreSQL** (`sqldovela/postgres`, pgx driver). Queries use `$1`, `$2`… `Settings.DSN(appName)` returns the connection URL, with `appName` as `application_name`.

| Variable | Default | |
|---|---|---|
| `DB_HOST`, `DB_NAME`, `DB_USER`, `DB_PASSWORD` | required | |
| `DB_PORT` | `5432` | |
| `DB_SSLMODE` | `verify-full` | One of `disable`, `allow`, `prefer`, `require`, `verify-ca` or `verify-full`. Production requires `verify-full` or `verify-ca`. |
| `DB_SSL_ROOT_CERT` | | CA certificate used to validate the server. Without it, the system CAs are used. If the file cannot be read, `Source` fails at startup. |
| `DB_CONNECT_TIMEOUT` | `10s` | Time allowed to connect and log in. It does not limit statements. The minimum is `1s`, in whole seconds. |

Errors treated as outages: SQLSTATE class `08`, `57P01`, `57P02`, `57P03`, `53300` and `58030`, and connection failures. A wrong password (`28P01`) or a missing database is not treated as an outage. For data errors (class `22`, such as invalid input syntax), the logs omit the value that the server repeats in the message. They do the same when pgx refuses an argument that it cannot encode (`failed to encode args[0]: (…)`). Duplicate key details are never logged.

**MySQL and MariaDB** (`sqldovela/mysql`, go-sql-driver/mysql driver). Queries use `?`. Times are read as `time.Time` in UTC. `RowsAffected` counts the rows that matched the condition, not only the rows whose values changed. This is the same behavior as on the other databases. The supported versions are MySQL 8.0 or newer and MariaDB 10.5 or newer. `appName` is sent as the `program_name` connection attribute. `Settings.Config(appName)` returns the driver's configuration. `mysql.NewConnector(cfg)` returns a connector in which `DB_CONNECT_TIMEOUT` limits the login as well as the dialing.

| Variable | Default | |
|---|---|---|
| `DB_HOST`, `DB_NAME`, `DB_USER`, `DB_PASSWORD` | required | |
| `DB_PORT` | `3306` | |
| `DB_TLS` | `true` | `true` encrypts the connection and validates the certificate and the host name, with TLS 1.2 or newer. The other values are `skip-verify`, `preferred` and `false`. Production requires `true`. |
| `DB_CA_CERT_FILE` | | CA certificate (PEM) used to validate the server when `DB_TLS` is `true`. Without it, the system CAs are used. If the file cannot be read or contains no certificate, `Source` fails at startup. |
| `DB_CONNECT_TIMEOUT` | `10s` | Time allowed to connect and log in. It does not limit statements. The minimum is `1s`. |

Errors treated as outages: errors 1040, 1053, 1077, 1079, 1152, 1927, 3032 and 4031, and broken connections. Wrong credentials are not treated as an outage. The logs omit the values that MySQL repeats in its messages, such as the key in `Duplicate entry '…'`.

**SQL Server** (`sqldovela/sqlserver`, go-mssqldb driver). Queries use `@p1`, `@p2`… or `sql.Named`. The settings are the same as those of `gormdovela/sqlserver`, so one environment works for both. They are `DB_PORT` (default `1433`), `DB_ENCRYPT`, `DB_TRUST_SERVER_CERTIFICATE`, `DB_CA_CERT_FILE` and `DB_HOSTNAME_IN_CERTIFICATE`, which are listed in [Configuration](CONFIGURATION.md#sql-server-gormdovelasqlserver), and `DB_CONNECT_TIMEOUT`, which limits the whole login of each connection. Production requires `DB_ENCRYPT` set to `true` or `strict` and `DB_TRUST_SERVER_CERTIFICATE` set to false. In every environment, the service refuses to start if `DB_CA_CERT_FILE` does not end in `.pem` or `.der`. `Settings.DSN(appName)` returns the connection string, with `appName` as the application name of the session.

Errors treated as outages: errors 233, 942, 952, 4060, 4063, 10053, 10054, 10060, 40197, 40501 and 40613, a login refused while the database changes state (described below), and broken connections. The logs omit the values that SQL Server repeats in its messages. These are the duplicate key, the truncated value and the value of a failed conversion (`the varchar value (…) to data type int`). The value of a failed conversion may come from another row. The tables of the outbox, the inbox, the [queue](JOBS.md) and the [scheduled tasks](SCHEDULING.md) use `NVARCHAR`, so they can store any character.

SQL Server refuses new logins for a few seconds while a database changes state. This happens with `ALTER DATABASE … SET READ_COMMITTED_SNAPSHOT … WITH ROLLBACK IMMEDIATE`, during a failover and during a restore. The server answers with error 18456, which is the same error it returns for a wrong password. `Source` and the `Dialector` of `gormdovela/sqlserver` connect through `sqlserver.NewConnector`. This connector retries such a login after an earlier login through the same connector has succeeded, because that success shows that the credentials are correct. It also retries the outage errors listed above. It waits 50 ms before the first retry and doubles the wait each time, up to 500 ms. It retries for at most 5 seconds and never beyond the request's context. If the login is still refused after that, the service answers `503 database_unavailable` with `Retry-After` instead of `500`. For this reason, if you rotate the password without restarting the service, requests receive a 503 until the service gets the new password.

This behavior was measured in a test. Eight workers opened new connections continuously while `READ_COMMITTED_SNAPSHOT` was switched on and off (about 3 seconds each time). Without the retry, 2,902 logins failed. With the retry, no login failed, and the slowest request waited 3.4 seconds. The switch still ends the sessions that were inside a transaction (13 in that test). Those requests answer `503 database_unavailable`, or keep their error when they are [writes in doubt](#writes-in-doubt). Use `NewConnector` for a `Source` of your own.

**SQLite** has no dialect package. Use a `Source` with the driver of your choice, as shown above (`modernc.org/sqlite` registers `sqlite`), or a GORM dialector such as `github.com/glebarez/sqlite`. SQLite allows only one writer at a time. Set `_pragma=busy_timeout(…)` in the DSN so that writers wait for each other instead of failing immediately.

### Driver features

The instrumented driver keeps every optional interface of the original driver. These include context-aware statements, named parameters and argument checkers, session reset, connection validation, column types, multiple result sets, and the direct column scanning of Go 1.27. Inside `sql.Conn.Raw`, `sqldovela.DriverConn` returns the driver's own connection. Use it for driver-specific features such as pgx's `CopyFrom`. Statements run this way are not traced.

## GORM: gormdovela

`gormdovela` provides the same features for GORM. See [Configuration](CONFIGURATION.md#databases-gormdovela) and [Conventions](CONVENTIONS.md). Its dialect packages use the same settings as the dialect packages of `sqldovela`:

```go
import (
	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/postgres"
)

type Config struct {
	dovela.Settings
	DB   postgres.Settings   // the variables of sqldovela/postgres
	Pool gormdovela.Settings // the pool variables, as above
}

db, err := gormdovela.Setup(svc, cfg.DB.Dialector(cfg.Name), cfg.Pool)
```

| Package | Dialector | |
|---|---|---|
| `gormdovela/sqlserver` | `Dialector(appName)` | Its `Settings` have the same fields as those of `sqldovela/sqlserver`. It connects through `sqlserver.NewConnector`. |
| `gormdovela/postgres` | `Dialector(appName)` | |
| `gormdovela/mysql` | `Dialector(appName) (gorm.Dialector, error)` | Fails when the CA file cannot be read. It does not ask the server for its version at startup, so a database that is down does not stop the service. |

Importing a dialect package also registers with `gormdovela` the outage and conflict errors of its server, and the values that its messages repeat. Any other GORM dialector works with `Setup` and `Open`. In that case, only the outage errors common to all drivers are recognized.

`gormdovela.Setup` does the same as `sqldovela.Setup`. `gormdovela.Open(ctx, dialector, settings, logger)` opens the database without a `Service`. Start its settings from `gormdovela.DefaultSettings()`. `Open` also configures GORM in the following ways:

- It opens no implicit transaction around single writes (`SkipDefaultTransaction`). Units of work are explicit.
- It translates driver errors. For example, a duplicate key becomes `gorm.ErrDuplicatedKey`.
- It uses UTC for times.

`gormdovela.HealthCheck(db)`, `gormdovela.Simulator(db)` and `gormdovela.Close(db)` are the pieces that `Setup` adds. For a `*gorm.DB` opened elsewhere, `gormdovela.Instrument(db)` adds traces and the simulation guard. It does not add the outage and conflict errors, which require `Open` or `Setup`.

The unit of work is `gormdovela.WithinTx(ctx, db, fn)`, or a `gormdovela.TxManager` (`gormdovela.NewTxManager(db)`) embedded in the adapter. The same rules apply as for `sqldovela`. Every query starts with `gormdovela.Conn(ctx, r.db)`. A query on the raw handle in an adapter is an error (DOV500), and in another layer, such as a use case, it is a warning (DOV501). See [Unit of work](CONVENTIONS.md#unit-of-work). `gormdovela.Get` and `gormdovela.Applied` turn "no row" and "duplicate key" errors into domain errors. See [Repository helpers](CONVENTIONS.md#repository-helpers).

For lists, `gormdovela` provides these functions:

- `gormdovela.FindPage` loads one numbered page and counts the matching rows.
- `gormdovela.FindAfter` loads the page after a cursor. Its cost is the same no matter how deep the page is.
- `gormdovela.CursorAfter` returns the cursor that follows a row of a numbered page.
- `gormdovela.FindPageByKeys` loads a numbered page sorted by keys. For the rows it skips, it reads only the key columns. An index on the keys can provide them without reading the table. This helps most on databases where `OFFSET` reads the skipped rows in full, such as MySQL.

See [Pagination](CONVENTIONS.md#pagination). For optimistic concurrency with `If-Match`, see [Conditional requests](CONVENTIONS.md#conditional-requests-etag).

The docs take the tables of an adapter from the models that it uses and from the SQL text passed to `Raw` and `Exec`. This text is read as described in [What the analyzer checks](#what-the-analyzer-checks): names are shown with their schema, each table has its own operation, and text built at run time lists the tables whose whole name is constant. For GORM, the docs list the tables of every statement, whatever its first word.

The data model comes from the GORM models of the outbound layer. The analyzer reads the following:

- The name that `TableName` returns, when it is a constant, a local variable that holds one constant, or a package-level variable that is not exported, is declared with a constant and is never changed. In any other case, the table has the default name: the name of the type in snake case and in plural.
- The columns, from the fields and their `gorm` tags. The fields of an embedded struct are columns of the same table.
- The primary key, from the `primaryKey` tag, or `primary_key` as older versions of GORM wrote it.
- The relations between models. A field with the `many2many` tag adds its join table, with a key column for each side. The table and its columns have the names that GORM gives them with its default naming, or the names set with `joinForeignKey` and `joinReferences`. For example, `many2many:AccountRoles` names the table `account_roles`, and a field `Children` of a model that points at itself gets the column `child_id`. When a model already declares the table, the docs do not add it again, and they link that model to both sides. A `many2many` field of an embedded struct is a relation of the model that embeds it.

The data model has these limits. A `NamingStrategy` is not read, so table and column names are the default ones. The analyzer adds a join table only when it is sure of its name and its columns. It adds none when the application sets a `NamingStrategy` or changes the plural rules of `github.com/jinzhu/inflection`, when a name that GORM turns into the name of the table or of a column has characters other than ASCII letters, digits and `_`, or when a key of the relation is not a column of its model. The docs then link the two models directly, as earlier versions did. The plural of the table name of a model follows simple English rules, so set an irregular plural such as `people` with `TableName`. A struct is a model only when it has a `TableName` method, a `gorm` tag on one of its own fields, or an embedded `gorm.Model`.

## Simulations

A simulation runs an endpoint from the docs UI (`/_dovela`). It runs inside a transaction on every database that has a simulator. When the simulation ends, all those transactions are rolled back, whatever the endpoint returned. Closing the page also rolls them back. `Setup` adds the simulator when simulations are enabled. The trace of a simulation shows the statements with their arguments and a sample of the rows that each statement returned. The limits are 500 rows and 40 columns per statement, and 50,000 cells and 4 MiB of text per simulation. Values of columns whose names look like credentials (`password`, `secret`, `token`, `api_key`, `salt`, `cookie`, `session`…) are shown as `••••••`. Exporters such as `contrib/oteldovela` never receive arguments or rows.

Handlers can call `dovela.Simulating(ctx)` to disable other side effects, such as e-mails or payments. Jobs published to the [queue](JOBS.md) and messages stored in the outbox are rolled back with everything else.

A simulation rolls back only what runs in the unit of work. The analyzer can find database access that the unit of work does not cover: a query outside the outbound layer (rule DOV501) or a statement on a sqlx or pgx handle (rule DOV502). The overview page of the docs then lists those places. The page of each endpoint that reaches one of them shows a notice with the places, and the result of its simulation carries a warning when the request reached the handler. To remove the notice, move the access to an outbound adapter and start it with `Conn(ctx, db)`. To keep a simulation away from the endpoint, mark its handler with `//dovela:nosimulate`.

## Several databases

An application can use several databases, with either integration or with both. Transactions are tracked per database. `Conn(ctx, db)` returns the transaction of that database, and `InTx(ctx, db)` reports whether there is one. A `WithinTx` on one database never joins a transaction on another database.

Each database needs its own simulator. `Setup` adds it. With `Open`, pass `dovela.WithSimulator(gormdovela.Simulator(db))` or `dovela.WithSimulator(sqldovela.Simulator(db))` once for each database. A simulation begins a transaction on every database and rolls all of them back.

During a simulation, a database opened with `Setup` or `Open` refuses any statement outside the simulation's transaction. This also applies to a GORM database instrumented with `Instrument`. The error names the missing call. A database without a simulator refuses all statements, so a missing simulator makes the simulation fail instead of writing real data. The guard identifies a statement by its context. Some statements run without that context, for example `db.Exec(…)` instead of `ExecContext`, GORM without `WithContext`, or a goroutine with its own context. These statements are not refused, because other requests and background work may use the database at the same time. They are committed. While a simulation is in progress, the database logs a warning about such statements, at most once a minute. A pgx pool is not instrumented, so the guard does not see its statements at all. Rule DOV502 reports them when the code is analyzed.

## Logs

Both integrations write to the service's logger. They log the statement's placeholders and never the values of its arguments, because those values may contain personal data:

| Message | Level | When |
|---|---|---|
| `sqldovela: SQL statement failed`, `gormdovela: SQL statement failed` | error | The statement failed. Canceled statements and GORM's "record not found" are not logged as failures. |
| `sqldovela: slow SQL statement`, `gormdovela: slow SQL statement` | warning | The statement took longer than `DB_SLOW_QUERY_THRESHOLD`. The default is `500ms`, and `0` turns this message off. |
| `sqldovela: SQL statement`, `gormdovela: SQL statement` | debug | Every other statement, when the logger has the debug level enabled. |

Each record contains `sql`, `rows`, `duration_ms` and `request_id`. The record of a failed statement also contains `error`, and the record of a slow statement contains `threshold_ms`. The `error` field leaves out the values that the server repeats (see [Dialects](#dialects)).

## Writes in doubt

The connection may break while a `COMMIT` runs, or while a write runs outside a transaction (autocommit). In that case, the server may or may not have applied the write. An answer of `503` with `Retry-After` would invite the client to send the request again, and the write might then be applied twice. For this reason, both integrations apply the following rule:

| Failure | Answer |
|---|---|
| The connection cannot be opened, `BEGIN` fails, or a read fails | `503 database_unavailable` with `Retry-After` |
| A statement inside a transaction fails because the connection broke. The server rolls the transaction back. | `503 database_unavailable` with `Retry-After` |
| `COMMIT`, or a write outside a transaction, that certainly never reached the server. This is the case when the connection could not be opened or the driver reported `driver.ErrBadConn`. | `503 database_unavailable` with `Retry-After` |
| `COMMIT`, or a write outside a transaction, that failed after it was sent, for example because the connection was reset or the server shut down during the statement | The original error, answered with `500` |

A write outside a transaction is any `Exec` call and any query that is not a `SELECT`, such as `INSERT … RETURNING`. A query that starts as a read and may write is a write too: a `WITH` that holds an `INSERT`, `UPDATE`, `DELETE` or `MERGE`, a `SELECT … INTO`, and a text with a second statement that is not a read. So is a batch that runs another statement after a `SELECT` without a `;`, as SQL Server allows, with `TRUNCATE`, `DROP`, `ALTER`, `CREATE`, `EXEC` or a similar word. A text with none of those words and no second statement is a read. A text that has one is a read only when the word is inside a string, a quoted name or a comment for every database. Text that databases read in different ways counts as a write: a backslash before a closing quote, `--` without a space after it, `#`, or a name in brackets with a quote in it. The check does not see a function that writes when a `SELECT` calls it. With GORM, this includes `Create`, `Update`, `Delete` and `Exec`. If a client must be able to retry such a request safely, make the operation idempotent, for example with an idempotency key.

The error is `sqldovela.ErrUnavailable` or `gormdovela.ErrUnavailable`. Both share the code `database_unavailable`, so `errors.Is` matches each one against the other. The original error is kept in the log. A request that was canceled or ran out of time keeps its own answer.

## Conflicts

When two transactions lock the same rows in opposite order, the server aborts one of them and rolls it back. That transaction is called the deadlock victim. Under serializable or snapshot isolation, the server does the same with a transaction that cannot be serialized. No part of the aborted transaction was applied. Unlike a [write in doubt](#writes-in-doubt), it is therefore safe to run it again. Both integrations turn these errors into `ErrTransactionConflict`, which answers `503 transaction_conflict` with `Retry-After: 1`. The original error is kept in the log.

| Server | Errors |
|---|---|
| SQL Server | 1205 (deadlock victim), 3960 (update conflict under snapshot isolation) |
| PostgreSQL | `40001` (serialization failure), `40P01` (deadlock) |
| MySQL | 1213 (deadlock). A lock wait timeout (1205) is not a conflict, because InnoDB rolls back only the statement. |

The dialect packages recognize these errors. Their `Source` sets `sqldovela.Source.Conflict`. Importing `gormdovela/sqlserver`, `gormdovela/postgres` or `gormdovela/mysql` does the same for GORM. A `Source` of your own reports no conflicts unless it sets `Conflict`. The circuit breakers do not count a conflict as a failure, because the database did answer.

Frequent conflicts indicate a problem in the application, such as transactions that touch the same rows in different orders or transactions that last a long time. On SQL Server, `READ_COMMITTED_SNAPSHOT` prevents readers from blocking writers and removes the deadlocks between them.

## Outages in the docs

Set `"database": {"outages": true}` in `dovela.json` to document `503 database_unavailable` on every endpoint that uses the database. Set `"conflicts": true` in the same object to document `503 transaction_conflict`. Both settings work with either integration.

An endpoint uses the database when its flow touches a table or opens a unit of work. It also uses it when anything it reaches runs statements through `database/sql`, GORM, `sqldovela` or `gormdovela`, even if the analyzer cannot tell the tables, as with a table name built at run time.

## Examples

- [`examples/bookstore`](../examples/bookstore): GORM with SQLite.
- [`examples/bookstore-sql`](../examples/bookstore-sql): the same application on `database/sql` with hand-written SQL.
