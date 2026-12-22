//go:build integration

// Integration tests against real servers. They run with -tags integration
// and the connection of each server in the environment; a server whose
// variables are missing is skipped:
//
//	SQLDOVELA_PG_HOST, SQLDOVELA_PG_PASSWORD         (user postgres, database dovela_test)
//	SQLDOVELA_MYSQL_HOST, SQLDOVELA_MYSQL_PASSWORD   (user root, database dovela_test)
//	SQLDOVELA_MSSQL_HOST, SQLDOVELA_MSSQL_PASSWORD   (user sa, database master)
package sqldovela_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/mysql"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/postgres"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/sqlserver"
	"github.com/LautaroTiamat/dovela/trace"
)

type dialect struct {
	name   string
	system string
	source func(host string, port int, password string) (sqldovela.Source, error)
	create string
	insert string // title, price
	sel    string // by price
	update string // price by title
	bad    string // fails with the value of its one argument in the server's message
}

var dialects = []dialect{
	{
		name: "PG", system: "postgres",
		source: func(host string, port int, pw string) (sqldovela.Source, error) {
			return postgres.Settings{Host: host, Port: port, Name: "dovela_test", User: "postgres", Password: pw, SSLMode: "disable"}.Source("sqldovela-it")
		},
		create: `CREATE TABLE books (id BIGSERIAL PRIMARY KEY, title TEXT NOT NULL UNIQUE, price NUMERIC(10,2) NOT NULL, secret_token TEXT)`,
		insert: `INSERT INTO books (title, price, secret_token) VALUES ($1, $2, 'tok')`,
		sel:    `SELECT id, title, price, secret_token FROM books WHERE price >= $1 ORDER BY id`,
		update: `UPDATE books SET price = $1 WHERE title = $2`,
		bad:    `SELECT CAST($1::text AS bigint)`,
	},
	{
		name: "MYSQL", system: "mysql",
		source: func(host string, port int, pw string) (sqldovela.Source, error) {
			return mysql.Settings{Host: host, Port: port, Name: "dovela_test", User: "root", Password: pw, TLS: "skip-verify"}.Source("sqldovela-it")
		},
		create: `CREATE TABLE books (id BIGINT AUTO_INCREMENT PRIMARY KEY, title VARCHAR(200) NOT NULL UNIQUE, price DECIMAL(10,2) NOT NULL, secret_token TEXT)`,
		insert: `INSERT INTO books (title, price, secret_token) VALUES (?, ?, 'tok')`,
		sel:    `SELECT id, title, price, secret_token FROM books WHERE price >= ? ORDER BY id`,
		update: `UPDATE books SET price = ? WHERE title = ?`,
		bad:    `INSERT INTO books (title, price) VALUES ('x', ?)`,
	},
	{
		name: "MSSQL", system: "sqlserver",
		source: func(host string, port int, pw string) (sqldovela.Source, error) {
			return sqlserver.Settings{Host: host, Port: port, Name: "master", User: "sa", Password: pw, Encrypt: "true", TrustServerCertificate: true}.Source("sqldovela-it")
		},
		create: `CREATE TABLE books (id BIGINT IDENTITY PRIMARY KEY, title NVARCHAR(200) NOT NULL UNIQUE, price DECIMAL(10,2) NOT NULL, secret_token NVARCHAR(100))`,
		insert: `INSERT INTO books (title, price, secret_token) VALUES (@p1, @p2, 'tok')`,
		sel:    `SELECT id, title, price, secret_token FROM books WHERE price >= @p1 ORDER BY id`,
		update: `UPDATE books SET price = @p1 WHERE title = @p2`,
		bad:    `INSERT INTO books (title, price) VALUES (REPLICATE(@p1, 20), 1)`,
	},
}

func TestIntegration(t *testing.T) {
	for _, d := range dialects {
		t.Run(d.name, func(t *testing.T) {
			host, pw := os.Getenv("SQLDOVELA_"+d.name+"_HOST"), os.Getenv("SQLDOVELA_"+d.name+"_PASSWORD")
			if host == "" || pw == "" {
				t.Skip("no server configured")
			}
			runDialect(t, d, host, pw)
		})
	}
}

// A statement may take longer than the time to connect.
func TestIntegrationSlowStatement(t *testing.T) {
	host, pw := os.Getenv("SQLDOVELA_MSSQL_HOST"), os.Getenv("SQLDOVELA_MSSQL_PASSWORD")
	if host == "" {
		t.Skip("no server configured")
	}
	src, err := sqlserver.Settings{Host: host, Name: "master", User: "sa", Password: pw, TrustServerCertificate: true, ConnectTimeout: 2 * time.Second}.Source("slow-it")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqldovela.Open(t.Context(), src, sqldovela.Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), "WAITFOR DELAY '00:00:04'"); err != nil {
		t.Error(err)
	}
}

// An UPDATE that changes nothing found its row all the same: a client that
// repeats a request must not get "not found".
func TestIntegrationUnchangedRowCounts(t *testing.T) {
	for _, d := range dialects {
		host, pw := os.Getenv("SQLDOVELA_"+d.name+"_HOST"), os.Getenv("SQLDOVELA_"+d.name+"_PASSWORD")
		if host == "" {
			continue
		}
		src, err := d.source(host, 0, pw)
		if err != nil {
			t.Fatal(err)
		}
		db, err := sqldovela.Open(t.Context(), src, sqldovela.Settings{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = db.Exec("DROP TABLE books")
		if _, err := db.Exec(d.create); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(d.insert, "Dune", 10); err != nil {
			t.Fatal(err)
		}
		res, err := db.Exec(d.update, 10, "Dune")
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Errorf("%s: %d rows affected, want 1", d.name, n)
		}
		_, _ = db.Exec("DROP TABLE books")
		_ = db.Close()
	}
}

func runDialect(t *testing.T, d dialect, host, pw string) {
	ctx := context.Background()
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	src, err := d.source(host, 0, pw)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqldovela.Open(ctx, src, sqldovela.Settings{MaxOpenConns: 4, MaxIdleConns: 2}, log)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The server may still be starting.
	deadline := time.Now().Add(3 * time.Minute)
	for {
		err := sqldovela.HealthCheck(db)(ctx)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server does not answer: %v", err)
		}
		if !errors.Is(err, sqldovela.ErrUnavailable) {
			t.Logf("waiting (not an outage error yet): %v", err)
		}
		time.Sleep(2 * time.Second)
	}
	_, _ = db.ExecContext(ctx, `DROP TABLE books`)
	if _, err := db.ExecContext(ctx, d.create); err != nil {
		t.Fatal(err)
	}
	defer db.ExecContext(ctx, `DROP TABLE books`)

	insert := func(ctx context.Context, title string, price float64) error {
		_, err := sqldovela.Conn(ctx, db).ExecContext(ctx, d.insert, title, price)
		return err
	}
	count := func() int {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM books`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Units of work commit, roll back and nest.
	err = sqldovela.WithinTx(ctx, db, func(ctx context.Context) error {
		if err := insert(ctx, "Dune", 10); err != nil {
			return err
		}
		return sqldovela.WithinTx(ctx, db, func(ctx context.Context) error { return insert(ctx, "Emma", 20) })
	})
	if err != nil || count() != 2 {
		t.Fatalf("commit: %v, %d rows", err, count())
	}
	boom := errors.New("boom")
	if err := sqldovela.WithinTx(ctx, db, func(ctx context.Context) error {
		if err := insert(ctx, "Lost", 1); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) || count() != 2 {
		t.Fatalf("rollback: %v, %d rows", err, count())
	}

	// A simulation always rolls back and records statements with their rows.
	rec := trace.NewRecorder()
	sctx, rollback, err := sqldovela.Simulator(db).BeginSimulation(trace.WithRecorder(ctx, rec))
	if err != nil {
		t.Fatal(err)
	}
	if err := insert(sctx, "Simulated", 30); err != nil {
		t.Fatal(err)
	}
	if _, err := sqldovela.Conn(sctx, db).ExecContext(sctx, d.update, 99, "Dune"); err != nil {
		t.Fatal(err)
	}
	rows, err := sqldovela.Conn(sctx, db).QueryContext(sctx, d.sel, 15)
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for rows.Next() {
		var id int64
		var title string
		var price float64
		var secret sql.NullString
		if err := rows.Scan(&id, &title, &price, &secret); err != nil {
			t.Fatal(err)
		}
		titles = append(titles, title)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	if count() != 2 {
		t.Fatalf("the simulation left %d rows", count())
	}
	var price float64
	if err := db.QueryRowContext(ctx, `SELECT price FROM books WHERE title = 'Dune'`).Scan(&price); err != nil || price != 10 {
		t.Errorf("the simulated update must be rolled back: %v %v", price, err)
	}
	if !slices.Equal(titles, []string{"Dune", "Emma", "Simulated"}) {
		t.Errorf("titles %q", titles)
	}
	qs := rec.Queries()
	if len(qs) != 3 {
		t.Fatalf("recorded %d statements", len(qs))
	}
	ins, upd, sel := qs[0], qs[1], qs[2]
	if ins.Operation != "insert" || ins.Rows != 1 || !slices.Equal(ins.Tables, []string{"books"}) {
		t.Errorf("insert %+v", ins)
	}
	if upd.Operation != "update" || upd.Rows != 1 {
		t.Errorf("update %+v", upd)
	}
	if sel.Operation != "select" || sel.Rows != 3 || sel.Result == nil || len(sel.Result.Rows) != 3 {
		t.Fatalf("select %+v", sel)
	}
	if got := *sel.Result.Rows[0][1]; got != "Dune" {
		t.Errorf("sampled title %q", got)
	}
	if got := *sel.Result.Rows[0][3]; got != trace.Redacted {
		t.Errorf("secret_token must be redacted, got %q", got)
	}

	// Errors are logged without the values the server repeats.
	if err := insert(ctx, "Dune", 5); err == nil {
		t.Error("a duplicate title must fail")
	}
	if _, err := db.ExecContext(ctx, d.bad, "card 4111-1111 "); err == nil {
		t.Error("the invalid statement must fail")
	}
	out := logs.String()
	if !strings.Contains(out, "SQL statement failed") {
		t.Errorf("logs:\n%s", out)
	}
	// Whole values: a part as short as "4111" also turns up in the digits of a
	// timestamp of the logs.
	for _, leak := range []string{"4111-1111", pw} {
		if strings.Contains(out, leak) {
			t.Errorf("the logs must not contain %q:\n%s", "…", out)
		}
	}
	if d.name != "PG" && strings.Contains(out, "Dune") {
		t.Errorf("a duplicate key must be logged without its value:\n%s", out)
	}

	// A server that cannot be reached is ErrUnavailable.
	down, err := d.source("127.0.0.1", 1, pw) // nothing listens on port 1
	if err != nil {
		t.Fatal(err)
	}
	ddb, err := sqldovela.Open(ctx, down, sqldovela.Settings{ConnectTimeout: 2 * time.Second}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer ddb.Close()
	if _, err := ddb.ExecContext(ctx, `SELECT 1`); !errors.Is(err, sqldovela.ErrUnavailable) {
		t.Errorf("unreachable server: %v", err)
	}
}
