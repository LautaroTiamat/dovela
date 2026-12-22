package postgres

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela/internal/outage"
	sqlpostgres "github.com/LautaroTiamat/dovela/contrib/sqldovela/postgres"
)

func TestDialector(t *testing.T) {
	s := Settings{sqlpostgres.Settings{Host: "db", Name: "shop", User: "app", Password: "secret"}}
	d := s.Dialector("orders")
	if d.Name() != "postgres" {
		t.Errorf("name %q", d.Name())
	}
	if dsn := s.DSN("orders"); !strings.Contains(dsn, "application_name=orders") || !strings.Contains(dsn, "sslmode=verify-full") {
		t.Errorf("dsn must come from sqldovela/postgres")
	}
}

func TestOutagesAreRegistered(t *testing.T) {
	if !outage.Down(t.Context(), "postgres", fmt.Errorf("x: %w", &pgconn.PgError{Code: "57P03"})) {
		t.Error("cannot_connect_now must be an outage")
	}
	if outage.Down(t.Context(), "postgres", &pgconn.PgError{Code: "23505"}) {
		t.Error("a unique violation is not an outage")
	}
}

// Logs and traces of GORM use the text of sqldovela/postgres, which leaves
// out the argument pgx could not encode.
func TestErrorTextIsRegistered(t *testing.T) {
	err := fmt.Errorf("failed to encode args[1]: unable to encode 4111111111111111 into binary format for int4 (OID 23): too large")
	if got := outage.Text("postgres", err); strings.Contains(got, "4111") {
		t.Errorf("text %q", got)
	}
}
