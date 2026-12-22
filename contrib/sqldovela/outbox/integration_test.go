//go:build integration

// Integration tests against real servers, with the variables of
// contrib/sqldovela's integration tests:
//
//	SQLDOVELA_PG_HOST, SQLDOVELA_PG_PASSWORD         (user postgres, database dovela_test)
//	SQLDOVELA_MYSQL_HOST, SQLDOVELA_MYSQL_PASSWORD   (user root, database dovela_test)
//	SQLDOVELA_MSSQL_HOST, SQLDOVELA_MSSQL_PASSWORD   (user sa, database master)
package outbox_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/mysql"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/outbox"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/postgres"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/sqlserver"
	"github.com/LautaroTiamat/dovela/messaging"
)

func TestIntegration(t *testing.T) {
	for _, d := range []struct {
		name    string
		dialect outbox.Dialect
		source  func(host, pw string) (sqldovela.Source, error)
		notes   string
		insert  string
	}{
		{"PG", outbox.Postgres, func(host, pw string) (sqldovela.Source, error) {
			return postgres.Settings{Host: host, Port: 5432, Name: "dovela_test", User: "postgres", Password: pw, SSLMode: "disable"}.Source("outbox-it")
		}, `CREATE TABLE notes (id BIGSERIAL PRIMARY KEY, body TEXT NOT NULL)`, `INSERT INTO notes (body) VALUES ($1)`},
		{"MYSQL", outbox.MySQL, func(host, pw string) (sqldovela.Source, error) {
			return mysql.Settings{Host: host, Port: 3306, Name: "dovela_test", User: "root", Password: pw, TLS: "skip-verify"}.Source("outbox-it")
		}, `CREATE TABLE notes (id BIGINT AUTO_INCREMENT PRIMARY KEY, body TEXT NOT NULL)`, `INSERT INTO notes (body) VALUES (?)`},
		{"MSSQL", outbox.SQLServer, func(host, pw string) (sqldovela.Source, error) {
			return sqlserver.Settings{Host: host, Port: 1433, Name: "master", User: "sa", Password: pw, Encrypt: "true", TrustServerCertificate: true}.Source("outbox-it")
		}, `CREATE TABLE notes (id BIGINT IDENTITY PRIMARY KEY, body NVARCHAR(100) NOT NULL)`, `INSERT INTO notes (body) VALUES (@p1)`},
	} {
		t.Run(d.name, func(t *testing.T) {
			host, pw := os.Getenv("SQLDOVELA_"+d.name+"_HOST"), os.Getenv("SQLDOVELA_"+d.name+"_PASSWORD")
			if host == "" {
				t.Skip("SQLDOVELA_" + d.name + "_HOST is not set")
			}
			src, err := d.source(host, pw)
			if err != nil {
				t.Fatal(err)
			}
			db, err := sqldovela.Open(t.Context(), src, sqldovela.Settings{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			_, _ = db.Exec("DROP TABLE notes")
			if _, err := db.Exec(d.notes); err != nil {
				t.Fatal(err)
			}
			defer db.Exec("DROP TABLE notes")
			suite(t, db, d.dialect, d.insert)
			t.Run("open transaction", func(t *testing.T) { openTransaction(t, db, d.dialect) })
			t.Run("migrations at once", func(t *testing.T) { migrationsAtOnce(t, db, d.dialect) })
		})
	}
}

// openTransaction: the relay does not wait for a transaction that published and
// is still open, whatever the size of the table.
func openTransaction(t *testing.T, db *sql.DB, d outbox.Dialect) {
	store, err := outbox.New(db, d, outbox.WithTables("open_outbox", "open_inbox"))
	if err != nil {
		t.Fatal(err)
	}
	drop := func() { _, _ = db.Exec("DROP TABLE open_outbox"); _, _ = db.Exec("DROP TABLE open_inbox") }
	for _, size := range []struct{ sent, due int }{{0, 2}, {0, 20}, {3000, 5}, {3000, 100}} {
		drop()
		if err := store.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		publish := func(ctx context.Context, prefix string, n int) {
			msgs := make([]messaging.Message, n)
			for i := range msgs {
				msgs[i] = messaging.Message{ID: prefix + strconv.Itoa(i), Topic: "t", Payload: []byte("1")}
			}
			if err := store.Add(ctx, msgs...); err != nil {
				t.Fatal(err)
			}
		}
		if size.sent > 0 {
			publish(t.Context(), "sent-", size.sent)
			if _, err := db.Exec("UPDATE open_outbox SET sent_ms = created_ms"); err != nil {
				t.Fatal(err)
			}
		}
		publish(t.Context(), "due-", size.due)
		_ = sqldovela.WithinTx(t.Context(), db, func(tx context.Context) error {
			publish(tx, "open-", 1)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			got, err := store.Claim(ctx, "relay", 100, time.Minute)
			if err != nil || len(got) != size.due {
				t.Errorf("%+v: claimed %d: %v", size, len(got), err)
				return errors.New("rollback")
			}
			ids := make([]string, len(got))
			for i, p := range got {
				ids[i] = p.ID
			}
			if err := store.Sent(ctx, "relay", ids[1:]); err != nil {
				t.Errorf("%+v: sent: %v", size, err)
			}
			if err := store.Fail(ctx, "relay", ids[0], "refused"); err != nil {
				t.Errorf("%+v: fail: %v", size, err)
			}
			if b, err := store.Backlog(ctx); err != nil || b.Pending != 0 || b.Failed != 1 {
				t.Errorf("%+v: backlog %+v: %v", size, b, err)
			}
			if n, err := store.RetryFailed(ctx, ids[0], "unknown"); err != nil || n != 1 {
				t.Errorf("%+v: retry failed %d: %v", size, n, err)
			}
			return errors.New("rollback")
		})
	}
	drop()
}

// migrationsAtOnce: several replicas starting together all migrate.
func migrationsAtOnce(t *testing.T, db *sql.DB, d outbox.Dialect) {
	store, err := outbox.New(db, d, outbox.WithTables("race_outbox", "race_inbox"))
	if err != nil {
		t.Fatal(err)
	}
	drop := func() { _, _ = db.Exec("DROP TABLE race_outbox"); _, _ = db.Exec("DROP TABLE race_inbox") }
	for round := range 10 {
		drop()
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				if err := store.Migrate(t.Context()); err != nil {
					t.Errorf("round %d: %v", round, err)
				}
			})
		}
		wg.Wait()
	}
	drop()
}

// TestIntegrationMySQLFoundRows checks the inbox on a MySQL connection with
// CLIENT_FOUND_ROWS, under which an unchanged duplicate counts as an
// affected row: a message delivered twice must still run once.
func TestIntegrationMySQLFoundRows(t *testing.T) {
	host, pw := os.Getenv("SQLDOVELA_MYSQL_HOST"), os.Getenv("SQLDOVELA_MYSQL_PASSWORD")
	if host == "" {
		t.Skip("SQLDOVELA_MYSQL_HOST is not set")
	}
	src := sqldovela.Source{Driver: "mysql", DSN: "root:" + pw + "@tcp(" + host + ":3306)/dovela_test?clientFoundRows=true&tls=skip-verify"}
	db, err := sqldovela.Open(t.Context(), src, sqldovela.Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := outbox.New(db, outbox.MySQL, outbox.WithTables("found_outbox", "found_inbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Exec("DROP TABLE found_outbox")
	defer db.Exec("DROP TABLE found_inbox")
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	runs := 0
	for range 3 {
		if err := store.Once(t.Context(), "billing:invoices.create", "m1", func(context.Context) error { runs++; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if runs != 1 {
		t.Fatalf("a message delivered 3 times ran %d times", runs)
	}
}
