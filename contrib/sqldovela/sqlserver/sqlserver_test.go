package sqlserver

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/LautaroTiamat/dovela"
)

func TestDSN(t *testing.T) {
	s := Settings{Host: "db", Name: "shop", User: "app", Password: "p@ss;w/rd?&encrypt=disable", CACertFile: "/ca.pem", HostNameInCertificate: "db.local"}
	u, err := url.Parse(s.DSN("orders"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	pw, _ := u.User.Password()
	if u.Host != "db:1433" || pw != s.Password || q.Get("database") != "shop" || q.Get("encrypt") != "true" ||
		q.Get("certificate") != "/ca.pem" || q.Get("hostNameInCertificate") != "db.local" || q.Get("app name") != "orders" ||
		q.Get("dial timeout") != "10" || q.Has("connection timeout") || len(q["encrypt"]) != 1 {
		t.Errorf("dsn query %v", q)
	}
}

func TestSource(t *testing.T) {
	s := Settings{Host: "db", Port: 14330, Name: "shop", User: "app", Password: "secret"}
	src, err := s.Source("orders")
	if err != nil {
		t.Fatal(err)
	}
	if src.Connector == nil || src.System != "sqlserver" || src.Unavailable == nil || src.ErrorText == nil {
		t.Errorf("source %+v", src)
	}
	s.Encrypt = "maybe"
	if _, err := s.Source(""); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("invalid settings must fail without the password: %v", err)
	}
	if redact("a secret b", "") != "a secret b" || redact("a s%40c b", "s@c") != "a xxxxx b" {
		t.Error("redact")
	}
}

func TestCheck(t *testing.T) {
	prod := dovela.Settings{Env: "production"}
	if err := (Settings{Encrypt: "true"}).Check(prod); err != nil {
		t.Error(err)
	}
	if err := (Settings{Encrypt: "false", TrustServerCertificate: true}).Check(dovela.Settings{}); err != nil {
		t.Error(err)
	}
	err := Settings{Encrypt: "false", TrustServerCertificate: true}.Check(prod)
	if err == nil || !strings.Contains(err.Error(), "DB_ENCRYPT") || !strings.Contains(err.Error(), "DB_TRUST_SERVER_CERTIFICATE") {
		t.Error(err)
	}
	prod.Language = "es"
	if err := (Settings{Encrypt: "disable", TrustServerCertificate: true}).Check(prod); err == nil || !strings.Contains(err.Error(), "producción") {
		t.Error(err)
	}
	// The driver reads a CA only as .pem or .der: another extension fails at
	// startup, in every environment.
	for file, ok := range map[string]bool{"/ca.pem": true, "/ca.der": true, "/ca.crt": false} {
		if err := (Settings{CACertFile: file}).Check(dovela.Settings{}); (err == nil) != ok {
			t.Errorf("%q: %v", file, err)
		}
	}
}

type numbered int32

func (n numbered) Error() string         { return "numbered" }
func (n numbered) SQLErrorNumber() int32 { return int32(n) }

func TestUnavailable(t *testing.T) {
	if !Unavailable(fmt.Errorf("x: %w", mssql.Error{Number: 4060})) || Unavailable(mssql.Error{Number: 2627}) {
		t.Error("by number")
	}
	login := mssql.Error{Number: 18456, All: []mssql.Error{{Number: 4060}, {Number: 18456}}}
	if !Unavailable(login) || Unavailable(mssql.Error{Number: 18456, All: []mssql.Error{{Number: 18456}}}) {
		t.Error("every error of a failed login is checked")
	}
	if !Unavailable(numbered(40613)) || Unavailable(numbered(1)) || Unavailable(errors.New("x")) {
		t.Error("SQLErrorNumber")
	}
	// A cancellation the server never confirmed: the connection is broken.
	if !Unavailable(fmt.Errorf("query: %w", mssql.StreamError{InnerError: fmt.Errorf("did not get cancellation confirmation from the server: %w", context.DeadlineExceeded)})) {
		t.Error("a broken TDS stream")
	}
}

func TestErrorText(t *testing.T) {
	dup := mssql.Error{Number: 2627, Message: "Violation of UNIQUE KEY constraint 'UQ_users_email'. Cannot insert duplicate key in object 'dbo.users'. The duplicate key value is (alice@example.com)."}
	if got := ErrorText(dup); strings.Contains(got, "alice") || !strings.Contains(got, "UQ_users_email") || !strings.Contains(got, "value is (…).") {
		t.Errorf("text %q", got)
	}
	trunc := mssql.Error{Number: 2628, Message: "String or binary data would be truncated in table 'shop.dbo.users', column 'name'. Truncated value: 'O''Brien long'."}
	if got := ErrorText(trunc); strings.Contains(got, "Brien") || !strings.Contains(got, "Truncated value: (…).") {
		t.Errorf("text %q", got)
	}
	// A failed conversion repeats the value, which may belong to another row.
	conv := mssql.Error{Number: 245, Message: "Conversion failed when converting the varchar value 'alice@example.com' to data type int."}
	if got := ErrorText(conv); strings.Contains(got, "alice") || !strings.Contains(got, "the varchar value (…) to data type int.") {
		t.Errorf("text %q", got)
	}
	over := mssql.Error{Number: 248, Message: "The conversion of the nvarchar value 'O''Brien 99999999999' overflowed an int column."}
	if got := ErrorText(over); strings.Contains(got, "Brien") || strings.Contains(got, "9999") || !strings.Contains(got, "overflowed an int column") {
		t.Errorf("text %q", got)
	}
	plain := mssql.Error{Number: 208, Message: "Invalid object name 'dbo.books'."}
	if got := ErrorText(plain); got != plain.Error() {
		t.Errorf("other messages keep their text: %q", got)
	}
}

// SQL Server quotes a value without escaping the quotes inside it: the value
// runs to the text that follows it in the message, wherever its quotes are.
func TestErrorTextQuotesInValues(t *testing.T) {
	const dup = "Violation of UNIQUE KEY constraint 'UQ_t_k'. Cannot insert duplicate key in object 'dbo.t'. The duplicate key value is "
	const trunc = "String or binary data would be truncated in table 'shop.dbo.t', column 'k'. Truncated value: "
	for msg, want := range map[string]string{
		dup + `(bob"o'SECRET-4111).`:   dup + "(…).",
		dup + `(a). SECRET-4111).`:     dup + "(…).",
		dup + "(a\nSECRET-4111, b\\).": dup + "(…).",
		dup + `(a) SECRET-4111`:        dup + "(…)",
		trunc + `'bob"o'SECRET-4111'.`: trunc + "(…).",
		trunc + `'a'. SECRET-4111'.`:   trunc + "(…).",
		trunc + `'a\' SECRET-4111`:     trunc + "(…)",
		"Conversion failed when converting the nvarchar value 'x\"y'SECRET-4111' to data type int.":         "Conversion failed when converting the nvarchar value (…) to data type int.",
		"Conversion failed when converting the varchar value 'a' to data type x' SECRET' to data type int.": "Conversion failed when converting the varchar value (…) to data type int.",
		"The conversion of the varchar value 'a'b\\'SECRET-4111' overflowed an int column.":                 "The conversion of the varchar value (…) overflowed an int column.",
		"The conversion of the varchar value 'a' to data type SECRET-4111' overflowed an int column.":       "The conversion of the varchar value (…) overflowed an int column.",
		"Conversion failed when converting the varchar value 'a' SECRET-4111":                               "Conversion failed when converting the varchar value (…)",
		// The start of another template inside the value.
		"Conversion failed when converting the varchar value 'SECRET The duplicate key value is (x' to data type int.": "Conversion failed when converting the varchar value (…) to data type int.",
		dup + "(SECRET Truncated value: 'x).": dup + "(…).",
	} {
		got := ErrorText(fmt.Errorf("query: %w", mssql.Error{Number: 245, Message: msg}))
		// The driver adds the number after the message.
		if !strings.HasPrefix(got, "query: mssql: "+want) || strings.Contains(got, "SECRET") {
			t.Errorf("%q:\n got %q\nwant %q", msg, got, want)
		}
	}
}

// An IPv6 host is written in brackets, so its colons are not read as a port.
func TestIPv6Host(t *testing.T) {
	s := Settings{Host: "fd00::5", Name: "shop", User: "app", Password: "secret"}
	u, err := url.Parse(s.DSN("orders"))
	if err != nil || u.Hostname() != "fd00::5" || u.Port() != "1433" {
		t.Fatalf("dsn host %q port %q: %v", u.Hostname(), u.Port(), err)
	}
	if _, err := s.Source("orders"); err != nil {
		t.Errorf("source: %v", err)
	}
}
