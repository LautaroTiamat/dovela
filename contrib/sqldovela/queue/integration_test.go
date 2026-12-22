//go:build integration

// Integration tests against real servers, with the variables of
// contrib/sqldovela's integration tests:
//
//	SQLDOVELA_PG_HOST, SQLDOVELA_PG_PASSWORD         (user postgres, database dovela_test)
//	SQLDOVELA_MYSQL_HOST, SQLDOVELA_MYSQL_PASSWORD   (user root, database dovela_test)
//	SQLDOVELA_MSSQL_HOST, SQLDOVELA_MSSQL_PASSWORD   (user sa, database master)
package queue_test

import (
	"os"
	"testing"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/mysql"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/postgres"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/queue"
	"github.com/LautaroTiamat/dovela/contrib/sqldovela/sqlserver"
)

func TestIntegration(t *testing.T) {
	for _, d := range []struct {
		name    string
		dialect queue.Dialect
		source  func(host, pw string) (sqldovela.Source, error)
	}{
		{"PG", queue.Postgres, func(host, pw string) (sqldovela.Source, error) {
			return postgres.Settings{Host: host, Port: 5432, Name: "dovela_test", User: "postgres", Password: pw, SSLMode: "disable"}.Source("queue-it")
		}},
		{"MYSQL", queue.MySQL, func(host, pw string) (sqldovela.Source, error) {
			return mysql.Settings{Host: host, Port: 3306, Name: "dovela_test", User: "root", Password: pw, TLS: "skip-verify"}.Source("queue-it")
		}},
		{"MSSQL", queue.SQLServer, func(host, pw string) (sqldovela.Source, error) {
			return sqlserver.Settings{Host: host, Port: 1433, Name: "master", User: "sa", Password: pw, Encrypt: "true", TrustServerCertificate: true}.Source("queue-it")
		}},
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
			db, err := sqldovela.Open(t.Context(), src, sqldovela.Settings{MaxOpenConns: 60, MaxIdleConns: 60}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			suite(t, db, d.dialect)
		})
	}
}
