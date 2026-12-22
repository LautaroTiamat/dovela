package ui

import (
	"net/http"
	"testing"

	"github.com/LautaroTiamat/dovela/internal/model"
)

// TestMayRead: a reader of single sign-on reads the docs only with one of
// the read roles, or when they list "*".
func TestMayRead(t *testing.T) {
	for _, c := range []struct {
		name             string
		roles, readRoles []string
		want             bool
	}{
		{"holds a read role", []string{"viewer", "docs"}, []string{"docs"}, true},
		{"holds none", []string{"customer"}, []string{"docs", "admin"}, false},
		{"no roles", nil, []string{"docs"}, false},
		{"anyone", nil, []string{AnyReader}, true},
		{"anyone among others", []string{"x"}, []string{"docs", AnyReader}, true},
		{"a role named like the wildcard is not one", []string{AnyReader}, []string{"docs"}, false},
		{"nothing listed", []string{"docs"}, nil, false},
	} {
		if got := mayRead(c.roles, c.readRoles); got != c.want {
			t.Errorf("%s: mayRead(%q, %q) = %v, want %v", c.name, c.roles, c.readRoles, got, c.want)
		}
	}
}

// TestSignInNeedsReadRoles: the docs refuse a sign-in without the roles
// that may read them.
func TestSignInNeedsReadRoles(t *testing.T) {
	m := &model.Manifest{App: model.AppInfo{Name: "x"}}
	if _, err := New(Config{Prefix: "/_dovela", SignIn: nopSignIn{}}, m, nil); err == nil {
		t.Fatal("a sign-in without read roles was accepted")
	}
	if _, err := New(Config{Prefix: "/_dovela", SignIn: nopSignIn{}, ReadRoles: []string{AnyReader}}, m, nil); err != nil {
		t.Fatal(err)
	}
}

// nopSignIn is a SignIn that is never used.
type nopSignIn struct{}

func (nopSignIn) Start(http.ResponseWriter, *http.Request, string) (string, error) { return "", nil }
func (nopSignIn) Finish(http.ResponseWriter, *http.Request) (Reader, string, error) {
	return Reader{}, "", nil
}
