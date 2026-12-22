package postgres

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LautaroTiamat/dovela"
)

func TestDSN(t *testing.T) {
	s := Settings{Host: "db", Name: "shop", User: "app", Password: "p@ss:w/rd?&sslmode=disable", SSLRootCert: "/ca.pem"}
	u, err := url.Parse(s.DSN("orders"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	pw, _ := u.User.Password()
	if u.Host != "db:5432" || u.Path != "/shop" || u.User.Username() != "app" || pw != s.Password {
		t.Errorf("dsn %v", u.Redacted())
	}
	if q.Get("sslmode") != "verify-full" || q.Get("sslrootcert") != "/ca.pem" || q.Get("application_name") != "orders" || q.Get("connect_timeout") != "10" {
		t.Errorf("query %v", q)
	}
	if len(q["sslmode"]) != 1 {
		t.Error("the password must not add parameters")
	}
}

func TestSource(t *testing.T) {
	s := Settings{Host: "db", Port: 5433, Name: "shop", User: "app", Password: "secret", SSLMode: "disable"}
	src, err := s.Source("orders")
	if err != nil {
		t.Fatal(err)
	}
	if src.Connector == nil || src.System != "postgres" || src.Unavailable == nil || src.ErrorText == nil {
		t.Errorf("source %+v", src)
	}
	s.SSLMode, s.SSLRootCert = "verify-full", "/does/not/exist.pem"
	_, err = s.Source("orders")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("an unreadable CA must fail without the password: %v", err)
	}
}

func TestCheck(t *testing.T) {
	prod := dovela.Settings{Env: "production"}
	for mode, ok := range map[string]bool{"verify-full": true, "verify-ca": true, "require": false, "disable": false} {
		err := Settings{SSLMode: mode}.Check(prod)
		if (err == nil) != ok {
			t.Errorf("%s: %v", mode, err)
		}
	}
	if err := (Settings{SSLMode: "disable"}).Check(dovela.Settings{Env: "development"}); err != nil {
		t.Error(err)
	}
	prod.Language = "es"
	if err := (Settings{SSLMode: "disable"}).Check(prod); err == nil || !strings.Contains(err.Error(), "producción") {
		t.Error(err)
	}
}

func TestUnavailable(t *testing.T) {
	for code, want := range map[string]bool{"08006": true, "57P03": true, "53300": true, "23505": false, "28P01": false, "3D000": false} {
		if got := Unavailable(fmt.Errorf("x: %w", &pgconn.PgError{Code: code})); got != want {
			t.Errorf("%s: %v", code, got)
		}
	}
	if !Unavailable(&pgconn.ConnectError{}) {
		t.Error("a connection error is an outage")
	}
	if Unavailable(errors.New("other")) {
		t.Error("other errors are not")
	}
}

func TestErrorText(t *testing.T) {
	bad := &pgconn.PgError{Severity: "ERROR", Code: "22P02", Message: `invalid input syntax for type integer: "4111 1111"`}
	if got := ErrorText(bad); strings.Contains(got, "4111") || !strings.Contains(got, "22P02") {
		t.Errorf("text %q", got)
	}
	dup := &pgconn.PgError{Severity: "ERROR", Code: "23505", Message: `duplicate key value violates unique constraint "users_email_key"`, Detail: "Key (email)=(a@b.c) already exists."}
	if got := ErrorText(dup); !strings.Contains(got, "users_email_key") || strings.Contains(got, "a@b.c") {
		t.Errorf("text %q", got)
	}
	if ErrorText(errors.New("x")) != "x" {
		t.Error("other errors keep their text")
	}
	// pgx refuses an argument it cannot encode before sending it, and quotes it.
	enc := fmt.Errorf("failed to encode args[0]: %w", errors.New("unable to encode 4111111111111111 into binary format for int4 (OID 23): 4111111111111111 is greater than maximum value for int4"))
	if got := ErrorText(fmt.Errorf("query: %w", enc)); strings.Contains(got, "4111") || got != "query: failed to encode args[0]: (…)" {
		t.Errorf("text %q", got)
	}
	bare := errors.New(`unable to encode "4111 1111 1111 1111" into text format for int8 (OID 20): invalid syntax`)
	if got := ErrorText(bare); strings.Contains(got, "4111") || got != "unable to encode (…)" {
		t.Errorf("text %q", got)
	}
	if redact("a secret b", "") != "a secret b" || redact("a s%40c b", "s@c") != "a xxxxx b" {
		t.Error("redact")
	}
}

// PostgreSQL quotes a value without escaping the quotes inside it: everything
// between the first and the last double quote of the message goes.
func TestErrorTextQuotesInValues(t *testing.T) {
	for msg, want := range map[string]string{
		`invalid input syntax for type bigint: "x"y'SECRET-4111"`:    `invalid input syntax for type bigint: "…"`,
		`invalid input syntax for type bigint: "x" SECRET-4111 "y"`:  `invalid input syntax for type bigint: "…"`,
		`invalid input syntax for type integer: "a\"SECRET-4111\\"`:  `invalid input syntax for type integer: "…"`,
		"invalid input syntax for type uuid: \"a\nSECRET-4111\"":     `invalid input syntax for type uuid: "…"`,
		`value "9" SECRET-4111 "9" is out of range for type integer`: `value "…" is out of range for type integer`,
		`invalid value for parameter "TimeZone": "x"SECRET-4111"`:    `invalid value for parameter "…"`,
		`date/time field value out of range: "SECRET-4111`:           `date/time field value out of range: "…"`,
		`invalid input syntax for type integer: ""`:                  `invalid input syntax for type integer: "…"`,
		`numeric field overflow`:                                     `numeric field overflow`,
	} {
		err := fmt.Errorf("query: %w", &pgconn.PgError{Severity: "ERROR", Code: "22P02", Message: msg})
		if got := ErrorText(err); got != "query: ERROR: "+want+" (SQLSTATE 22P02)" || strings.Contains(got, "SECRET") {
			t.Errorf("%q: %q", msg, got)
		}
	}
}

// An IPv6 host is written in brackets, so its colons are not read as a port.
func TestIPv6Host(t *testing.T) {
	s := Settings{Host: "fd00::5", Name: "shop", User: "app", Password: "secret", SSLMode: "disable"}
	u, err := url.Parse(s.DSN("orders"))
	if err != nil || u.Hostname() != "fd00::5" || u.Port() != "5432" {
		t.Fatalf("dsn host %q port %q: %v", u.Hostname(), u.Port(), err)
	}
	if _, err := s.Source("orders"); err != nil {
		t.Errorf("source: %v", err)
	}
}
