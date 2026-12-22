//go:build integration

// Integration tests against real servers, with the variables of
// contrib/sqldovela's integration tests; a server whose variables are missing
// is skipped:
//
//	SQLDOVELA_PG_HOST, SQLDOVELA_PG_PASSWORD         (user postgres, database dovela_test)
//	SQLDOVELA_MYSQL_HOST, SQLDOVELA_MYSQL_PASSWORD   (user root, database dovela_test)
//	SQLDOVELA_MSSQL_HOST, SQLDOVELA_MSSQL_PASSWORD   (user sa, database master)
package aftertest_test

import (
	"context"
	"os"
	"testing"

	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/aftertest"
	gmysql "github.com/LautaroTiamat/dovela/contrib/gormdovela/mysql"
	gpostgres "github.com/LautaroTiamat/dovela/contrib/gormdovela/postgres"
	gsqlserver "github.com/LautaroTiamat/dovela/contrib/gormdovela/sqlserver"
	smysql "github.com/LautaroTiamat/dovela/contrib/sqldovela/mysql"
	spostgres "github.com/LautaroTiamat/dovela/contrib/sqldovela/postgres"
)

// TestIntegrationFindAfter walks every order of aftertest.Orders on each server, so
// the keyset condition, the quoting and the decoded cursor types hold beyond
// SQLite.
func TestIntegrationFindAfter(t *testing.T) {
	servers := []struct {
		name string
		open func(host, pw string) (gorm.Dialector, error)
	}{
		{"PG", func(host, pw string) (gorm.Dialector, error) {
			return gpostgres.Settings{Settings: spostgres.Settings{Host: host, Port: 5432, Name: "dovela_test", User: "postgres", Password: pw, SSLMode: "disable"}}.Dialector("gormdovela-it"), nil
		}},
		{"MYSQL", func(host, pw string) (gorm.Dialector, error) {
			return gmysql.Settings{Settings: smysql.Settings{Host: host, Port: 3306, Name: "dovela_test", User: "root", Password: pw, TLS: "skip-verify"}}.Dialector("gormdovela-it")
		}},
		{"MSSQL", func(host, pw string) (gorm.Dialector, error) {
			return gsqlserver.Settings{Host: host, Port: 1433, Name: "master", User: "sa", Password: pw, Encrypt: "true", TrustServerCertificate: true}.Dialector("gormdovela-it"), nil
		}},
	}
	for _, s := range servers {
		t.Run(s.name, func(t *testing.T) {
			host, pw := os.Getenv("SQLDOVELA_"+s.name+"_HOST"), os.Getenv("SQLDOVELA_"+s.name+"_PASSWORD")
			if host == "" || pw == "" {
				t.Skip("server not configured")
			}
			dial, err := s.open(host, pw)
			if err != nil {
				t.Fatal(err)
			}
			db, err := gormdovela.Open(context.Background(), dial, gormdovela.Settings{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer gormdovela.Close(db)
			aftertest.Seed(t, db)
			defer db.Migrator().DropTable(&aftertest.Item{})
			for _, keys := range aftertest.Orders {
				for _, size := range []int{1, 7, 45} {
					aftertest.Walk(t, db, keys, size)
					aftertest.Pages(t, db, keys, size)
				}
			}
		})
	}
}
