package mysql

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	driver "github.com/go-sql-driver/mysql"

	"github.com/LautaroTiamat/dovela"
)

func TestConfig(t *testing.T) {
	s := Settings{Host: "db", Name: "shop", User: "app", Password: "p@ss:w/rd?x=1"}
	cfg, err := s.Config("orders")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Addr != "db:3306" || cfg.DBName != "shop" || cfg.Passwd != s.Password || !cfg.ParseTime || cfg.Loc != time.UTC ||
		cfg.Timeout != 10*time.Second || cfg.ConnectionAttributes != "program_name:orders" {
		t.Errorf("config %+v", cfg)
	}
	if cfg.TLS == nil || cfg.TLS.ServerName != "db" || cfg.TLS.InsecureSkipVerify {
		t.Error("TLS must be verified by default")
	}
	for mode, want := range map[string]string{"skip-verify": "skip-verify", "preferred": "preferred"} {
		s.TLS = mode
		cfg, _ := s.Config("")
		if cfg.TLSConfig != want || cfg.ConnectionAttributes != "" {
			t.Errorf("%s: %q", mode, cfg.TLSConfig)
		}
	}
	s.TLS = "false"
	if cfg, _ := s.Config(""); cfg.TLS != nil || cfg.TLSConfig != "" {
		t.Error("TLS false must turn TLS off")
	}
	s.Host = "::1"
	if cfg, _ := s.Config(""); cfg.Addr != "[::1]:3306" {
		t.Errorf("addr %q", cfg.Addr)
	}
}

func TestConfigCA(t *testing.T) {
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, selfSigned(t), 0o600); err != nil {
		t.Fatal(err)
	}
	s := Settings{Host: "db", Name: "shop", User: "app", Password: "secret", CACertFile: ca}
	cfg, err := s.Config("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TLS == nil || cfg.TLS.RootCAs == nil || cfg.TLS.ServerName != "db" {
		t.Error("the CA must validate the server")
	}
	src, err := s.Source("orders")
	if err != nil || src.Connector == nil || src.System != "mysql" || src.Unavailable == nil || src.ErrorText == nil {
		t.Errorf("source %+v %v", src, err)
	}
	s.CACertFile = filepath.Join(dir, "missing.pem")
	if _, err := s.Source(""); err == nil {
		t.Error("a missing CA must fail")
	}
	empty := filepath.Join(dir, "empty.pem")
	_ = os.WriteFile(empty, []byte("nothing"), 0o600)
	s.CACertFile = empty
	if _, err := s.Config(""); err == nil {
		t.Error("a CA file without certificates must fail")
	}
}

func selfSigned(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ca"}, NotBefore: time.Now(),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestCheck(t *testing.T) {
	prod := dovela.Settings{Env: "production"}
	for mode, ok := range map[string]bool{"true": true, "": true, "skip-verify": false, "preferred": false, "false": false} {
		if err := (Settings{TLS: mode}).Check(prod); (err == nil) != ok {
			t.Errorf("%q: %v", mode, err)
		}
	}
	if err := (Settings{TLS: "false"}).Check(dovela.Settings{}); err != nil {
		t.Error(err)
	}
	prod.Language = "es"
	if err := (Settings{TLS: "false"}).Check(prod); err == nil || !strings.Contains(err.Error(), "producción") {
		t.Error(err)
	}
}

func TestUnavailable(t *testing.T) {
	for n, want := range map[uint16]bool{1040: true, 1053: true, 3032: true, 1062: false, 1045: false} {
		if got := Unavailable(fmt.Errorf("x: %w", &driver.MySQLError{Number: n})); got != want {
			t.Errorf("%d: %v", n, got)
		}
	}
	if !Unavailable(driver.ErrInvalidConn) || Unavailable(errors.New("x")) {
		t.Error("ErrInvalidConn is an outage, other errors are not")
	}
}

func TestErrorText(t *testing.T) {
	cases := map[string]string{
		"Duplicate entry 'alice@example.com' for key 'users.email'":         "Duplicate entry '…' for key 'users.email'",
		"Incorrect integer value: 'it''s \\' 42' for column 'age' at row 1": "Incorrect integer value: '…' for column 'age' at row 1",
		"Table 'shop.nope' doesn't exist":                                   "Table 'shop.nope' doesn't exist",
		// MySQL quotes a value without escaping the quotes inside it.
		`Duplicate entry 'bob"o'SECRET-4111' for key 'users.email'`:                     "Duplicate entry '…' for key 'users.email'",
		`Duplicate entry 'a' for key 'b' SECRET-4111' for key 'users.email'`:            "Duplicate entry '…' for key 'users.email'",
		"Duplicate entry 'a\nSECRET-4111' for key 'users.email'":                        "Duplicate entry '…' for key 'users.email'",
		"Duplicate entry '' for key 'users.email'":                                      "Duplicate entry '…' for key 'users.email'",
		`Incorrect integer value: 'x"y'SECRET-4111' for column 'n' at row 1`:            "Incorrect integer value: '…' for column 'n' at row 1",
		`Incorrect integer value: 'x\' SECRET-4111' for column 'n' at row 1`:            "Incorrect integer value: '…' for column 'n' at row 1",
		`Incorrect integer value: 'a' for key 'k' SECRET-4111' for column 'n' at row 1`: "Incorrect integer value: '…' for column 'n' at row 1",
		`Truncated incorrect INTEGER value: 'x"y'SECRET-4111'`:                          "Truncated incorrect INTEGER value: '…'",
		`Incorrect datetime value: 'a'b SECRET-4111' for function str_to_date`:          "Incorrect datetime value: '…' for function str_to_date",
		// Without the text that follows it, the value runs to the end.
		`Incorrect DATE value: 'x' SECRET-4111`: "Incorrect DATE value: '…'",
	}
	for msg, want := range cases {
		err := &driver.MySQLError{Number: 1062, Message: msg}
		if got := ErrorText(fmt.Errorf("insert: %w", err)); !strings.HasSuffix(got, want) || strings.Contains(got, "SECRET") {
			t.Errorf("%q: %q", msg, got)
		}
	}
}
