package sqlserver_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela"
	"github.com/LautaroTiamat/dovela/contrib/gormdovela/sqlserver"
	"github.com/LautaroTiamat/dovela/env"
)

func TestSettingsFromEnvironment(t *testing.T) {
	vars := map[string]string{"DB_HOST": "db", "DB_NAME": "shop", "DB_USER": "app", "DB_PASSWORD_FILE": "/run/pw"}
	var s sqlserver.Settings
	err := env.Load(&s, env.WithLookup(func(k string) (string, bool) { v, ok := vars[k]; return v, ok }),
		env.WithReadFile(func(string) ([]byte, error) { return []byte("p@ss:w/rd?x=1&y\n"), nil }))
	if err != nil {
		t.Fatal(err)
	}
	if s.Port != 1433 || s.Encrypt != "true" || s.TrustServerCertificate || s.ConnectTimeout != 10*time.Second || s.Password != "p@ss:w/rd?x=1&y" {
		t.Errorf("defaults: %+v", s)
	}
	err = env.Load(&sqlserver.Settings{}, env.WithLookup(func(string) (string, bool) { return "", false }))
	for _, v := range []string{"DB_HOST", "DB_NAME", "DB_USER", "DB_PASSWORD"} {
		if err == nil || !strings.Contains(err.Error(), v+" is required") {
			t.Errorf("%s must be required: %v", v, err)
		}
	}
}

func TestDSN(t *testing.T) {
	s := sqlserver.Settings{Host: "db.example", Port: 14333, Name: "shop", User: "app", Password: "p@ss:w/rd?x=1&y",
		Encrypt: "strict", CACertFile: "/ca.pem", HostNameInCertificate: "sql.example", ConnectTimeout: 5 * time.Second}
	u, err := url.Parse(s.DSN("Shop API"))
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	q := u.Query()
	if u.Scheme != "sqlserver" || u.Host != "db.example:14333" || u.User.Username() != "app" || pw != s.Password {
		t.Errorf("DSN: %s", u.Redacted())
	}
	want := map[string]string{"database": "shop", "encrypt": "strict", "TrustServerCertificate": "false", "certificate": "/ca.pem",
		"hostNameInCertificate": "sql.example", "app name": "Shop API", "dial timeout": "5"}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if len(q) != len(want) {
		t.Errorf("the password must not add parameters: %v", q)
	}
	if d := (sqlserver.Settings{Host: "h"}).Dialector("x"); d.Name() != "sqlserver" {
		t.Errorf("dialector %s", d.Name())
	}
}

func TestProductionRules(t *testing.T) {
	unsafe := sqlserver.Settings{Encrypt: "false", TrustServerCertificate: true}
	if err := unsafe.Check(dovela.Settings{Env: "development"}); err != nil {
		t.Errorf("development allows local shortcuts: %v", err)
	}
	err := unsafe.Check(dovela.Settings{Env: "production", Language: "es"})
	if err == nil || !strings.Contains(err.Error(), "DB_ENCRYPT debe ser true o strict") || !strings.Contains(err.Error(), "DB_TRUST_SERVER_CERTIFICATE debe ser false") {
		t.Errorf("production rules: %v", err)
	}
	if err := (sqlserver.Settings{Encrypt: "true"}).Check(dovela.Settings{Env: "production"}); err != nil {
		t.Errorf("TLS with a validated certificate passes: %v", err)
	}
}

// The driver reads a CA only as .pem or .der, so another extension fails at
// startup, in every environment, not on the first connection.
func TestCACertExtension(t *testing.T) {
	for file, ok := range map[string]bool{"/ca.pem": true, "/ca.PEM": true, "/ca.der": true, "": true, "/ca.crt": false, "/ca": false} {
		err := (sqlserver.Settings{Encrypt: "true", CACertFile: file}).Check(dovela.Settings{Env: "development"})
		if (err == nil) != ok || (!ok && !strings.Contains(err.Error(), ".pem")) {
			t.Errorf("%q: %v", file, err)
		}
	}
}

// An IPv6 host is written in brackets, so its colons are not read as a port.
func TestIPv6Host(t *testing.T) {
	s := sqlserver.Settings{Host: "fd00::5", Name: "shop", User: "app", Password: "secret"}
	u, err := url.Parse(s.DSN("orders"))
	if err != nil || u.Hostname() != "fd00::5" || u.Port() != "1433" {
		t.Fatalf("dsn host %q port %q: %v", u.Hostname(), u.Port(), err)
	}
}
