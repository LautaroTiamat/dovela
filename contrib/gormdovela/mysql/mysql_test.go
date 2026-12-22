package mysql

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	driver "github.com/go-sql-driver/mysql"
	gormmysql "gorm.io/driver/mysql"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	sqlmysql "github.com/LautaroTiamat/dovela/contrib/sqldovela/mysql"
)

func TestDialector(t *testing.T) {
	s := Settings{sqlmysql.Settings{Host: "db", Name: "shop", User: "app", Password: "secret"}}
	d, err := s.Dialector("orders")
	if err != nil {
		t.Fatal(err)
	}
	if d.Name() != "mysql" {
		t.Errorf("name %q", d.Name())
	}
	md := d.(*gormmysql.Dialector)
	if !md.SkipInitializeWithVersion || md.DSNConfig == nil || !md.DSNConfig.ParseTime || md.DSNConfig.TLS == nil {
		t.Errorf("config %+v", md.Config)
	}
	if db, ok := md.Conn.(*sql.DB); !ok {
		t.Error("the pool must be a *sql.DB")
	} else {
		_ = db.Close()
	}
	s.CACertFile = filepath.Join(t.TempDir(), "missing.pem")
	if _, err := s.Dialector(""); err == nil {
		t.Error("a missing CA must fail")
	}
}

func TestOutagesAreRegistered(t *testing.T) {
	if !outage.Down(t.Context(), "mysql", fmt.Errorf("x: %w", &driver.MySQLError{Number: 1040})) {
		t.Error("too many connections must be an outage")
	}
	if outage.Down(t.Context(), "mysql", &driver.MySQLError{Number: 1062}) {
		t.Error("a duplicate entry is not an outage")
	}
}
